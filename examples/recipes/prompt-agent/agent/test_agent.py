"""Tests for agent.py, driven through the a2a-sdk's own client over an in-process ASGI transport: no port, no network.

The model is scripted and the MCP server is the real one in mcp_server.py (see harness.py). Each test names the row of
docs/reference/agent-contract.md or the rule of agent.py it proves.
"""

import asyncio
import json
import time
from pathlib import Path

import pytest
import yaml
from a2a.types.a2a_pb2 import CancelTaskRequest, ListTasksRequest
from pydantic_ai.agent.spec import AgentSpec
from pydantic_ai.messages import ToolReturnPart, UserPromptPart
from pydantic_ai.models.function import DeltaToolCall, FunctionModel
from pydantic_ai.settings import ModelSettings

import agent
from harness import (
    CANCELED,
    DONE,
    FAILED,
    HERE,
    INPUT,
    TOKEN,
    URL,
    artifact_text,
    asgi,
    running_task,
    say,
    serve,
    spec_file,
    until,
    working,
)

ACTOR = "agentkourier.dev/actor"
CALLS = {  # what the prompt makes the scripted model call
    "runbook": ("runbook", {"alert": "DiskFull"}),
    "slow": ("slow_check", {"seconds": 30}),
    "ask": ("ask_user", {"question": "Which cluster?"}),
    "blank": ("ask_user", {"question": " \n "}),
    "inject": ("restart_cluster", {}),
}


def scripted(seen: list | None = None, release: asyncio.Event | None = None):
    """A model that streams text in pieces, or calls the tool CALLS names for the prompt.

    `seen` gets one entry per model call: the tools the model was offered. A prompt of `hold` waits for `release`.
    """

    async def stream(messages, info):
        if seen is not None:
            seen.append(sorted(t.name for t in info.function_tools))
        last = messages[-1].parts[-1]
        if isinstance(last, ToolReturnPart) and last.retry is None:
            yield f"Tool said: {last.content}"
        elif isinstance(last, ToolReturnPart):  # a call refused before it ran, or one the tool asked to retry
            yield f"Refused: {last.content}"
        elif last.content == "boom":
            raise RuntimeError("model exploded")
        elif last.content == "leak":
            raise RuntimeError(f"rejected Bearer {TOKEN}")
        elif last.content == "hold":
            await release.wait()
            yield "held"
        elif last.content in CALLS:
            name, args = CALLS[last.content]
            yield {0: DeltaToolCall(name=name, json_args=json.dumps(args))}
        else:
            turn = sum(isinstance(p, UserPromptPart) for m in messages for p in m.parts)
            for piece in ["Turn ", str(turn), ". You said: ", last.content]:
                yield piece

    return FunctionModel(stream_function=stream)


@pytest.fixture
def spec(tmp_path, server):
    return spec_file(tmp_path, server.url)


@pytest.mark.anyio
async def test_card_is_served_with_streaming_a_jsonrpc_interface_and_the_specs_name(spec):
    """Contract, Discovery and transport: card at the well-known path, streaming on, JSON-RPC, no required extension."""
    async with asgi(spec, scripted()) as http:
        card = (await http.get("/.well-known/agent-card.json")).json()
    assert (card["name"], card["description"]) == ("ops-helper", "Answers questions about alerts.")
    assert card["capabilities"]["streaming"] is True
    assert [(i["protocolBinding"], i["protocolVersion"]) for i in card["supportedInterfaces"]] == [("JSONRPC", "1.0")]
    assert not [e for e in card["capabilities"].get("extensions", []) if e.get("required")]


@pytest.mark.anyio
async def test_text_streams_as_artifact_appends_and_the_task_completes(spec):
    """Contract, Replies: events name the task and its contextId, the answer is artifact text, the end is terminal."""
    async with serve(spec, scripted()) as client:
        events, task = await say(client, "hello")
    assert events[0].HasField("task"), "the first event names the task"
    pieces = [e.artifact_update for e in events if e.HasField("artifact_update")]
    assert len(pieces) == 4 and [p.append for p in pieces] == [False, True, True, True]
    assert all((p.task_id, p.context_id) == (task.id, task.context_id) and task.context_id for p in pieces)
    assert task.status.state == DONE and artifact_text(task) == "Turn 1. You said: hello"
    assert "".join(part.text for p in pieces for part in p.artifact.parts) == artifact_text(task)
    # a2a-sdk 1.4.1 ends the stream with a status update, which the broker settles with one GetTask: no patch needed
    assert events[-1].HasField("status_update") and events[-1].status_update.status.state == DONE


@pytest.mark.anyio
async def test_text_after_a_tool_call_is_a_new_paragraph_of_the_same_artifact(spec):
    """Contract, Replies: one artifact, appended to; the text of a later model response starts after a blank line."""

    async def stream(messages, info):
        if isinstance(messages[-1].parts[-1], ToolReturnPart):
            yield "Done."
        else:
            yield "Checking. "
            yield {0: DeltaToolCall(name="runbook", json_args=json.dumps({"alert": "x"}))}

    async with serve(spec, FunctionModel(stream_function=stream)) as client:
        _, task = await say(client, "go")
    assert artifact_text(task) == "Checking. \n\nDone." and len(task.artifacts) == 1


@pytest.mark.anyio
async def test_a_second_turn_in_the_context_sees_the_first_and_another_context_does_not(spec):
    """Contract, Replies: a thread keeps its contextId, and what was said in it is remembered."""
    async with serve(spec, scripted()) as client:
        _, first = await say(client, "one")
        _, second = await say(client, "two", context_id=first.context_id)
        _, other = await say(client, "elsewhere")
    assert second.context_id == first.context_id and second.id != first.id
    assert artifact_text(second) == "Turn 2. You said: two"
    assert artifact_text(other) == "Turn 1. You said: elsewhere"


@pytest.mark.anyio
async def test_the_actor_prefix_and_a_bot_mention_are_not_part_of_the_prompt(spec):
    """Contract, What Agent Kourier sends: a person's turn has a prefix line and the actor in its metadata."""
    actor = {ACTOR: {"id": "U123", "platform": "slack", "name": "Ada"}}
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "[Slack: Ada (U123)]\n<@UBOT> help me", metadata=actor)
        _, plain = await say(client, "no actor here\nsecond line")  # no metadata: nothing is stripped
    assert artifact_text(task) == "Turn 1. You said: help me"
    assert artifact_text(plain) == "Turn 1. You said: no actor here\nsecond line"


@pytest.mark.anyio
async def test_an_mcp_tool_is_called_with_the_expanded_token_and_only_allowed_tools_are_offered(spec, server):
    """agent.yaml's ${OPS_MCP_TOKEN} reaches the server as the bearer; restart_cluster is on the server, not offered."""
    seen = []
    async with serve(spec, scripted(seen)) as client:
        _, task = await say(client, "runbook")
    assert task.status.state == DONE and "Runbook for DiskFull" in artifact_text(task)
    assert seen[0] == ["ask_user", "runbook", "slow_check"]
    assert [(c["tool"], c["phase"]) for c in server.calls()] == [("runbook", "call")]


@pytest.mark.anyio
async def test_headers_expand_the_variable_too(tmp_path, server):
    spec = spec_file(
        tmp_path, server.url, authorization_token=None, headers={"Authorization": "Bearer ${OPS_MCP_TOKEN}"}
    )
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "runbook")
    assert task.status.state == DONE and [c["tool"] for c in server.calls()] == ["runbook"]


def test_an_unset_variable_stops_the_agent_at_start_and_names_it(spec, monkeypatch):
    monkeypatch.delenv("OPS_MCP_TOKEN")
    with pytest.raises(SystemExit, match="OPS_MCP_TOKEN"):
        agent.load_agent(spec, scripted())


@pytest.mark.anyio
async def test_the_variable_is_not_expanded_in_the_prompt_so_a_prompt_cannot_pull_in_a_secret(tmp_path, server):
    """Only MCP authorization_token and headers are expanded: an expanded prompt would send the secret to the model."""
    spec = spec_file(tmp_path, server.url)
    text = Path(spec).read_text().replace("You help on-call engineers.", "You help. ${OPS_MCP_TOKEN}")
    Path(spec).write_text(text)
    instructions = []

    async def stream(messages, info):
        instructions.append(messages[-1].instructions)
        yield "ok"

    async with serve(spec, FunctionModel(stream_function=stream)) as client:
        await say(client, "hi")
    assert "${OPS_MCP_TOKEN}" in instructions[0] and TOKEN not in instructions[0]


def test_the_example_agent_yaml_passes_the_policy(monkeypatch):
    monkeypatch.setenv("RUNBOOKS_MCP_TOKEN", TOKEN)
    loaded, secrets = agent.load_agent(str(HERE / "agent.yaml"), scripted())
    assert loaded.name and secrets == {TOKEN}


@pytest.mark.anyio
async def test_a_token_with_a_trailing_newline_works(spec, server, monkeypatch):
    """A Secret made from a file often ends in a newline, which is not a legal header value."""
    monkeypatch.setenv("OPS_MCP_TOKEN", f"  {TOKEN}\n")
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "runbook")
    assert task.status.state == DONE and [c["tool"] for c in server.calls()] == ["runbook"]


@pytest.mark.parametrize("value", ["", " \n", "fake\nmore", "fake\x07", "fake\tmore"])
def test_a_variable_that_is_empty_or_holds_a_control_character_stops_the_agent_without_showing_it(
    spec, monkeypatch, value
):
    monkeypatch.setenv("OPS_MCP_TOKEN", value)
    with pytest.raises(SystemExit, match="OPS_MCP_TOKEN") as stopped:
        agent.load_agent(spec, scripted())
    assert "fake" not in str(stopped.value)


@pytest.mark.anyio
async def test_the_token_is_redacted_from_the_failed_message_that_GetTask_serves(spec):
    """An exception can quote the header it was sent with; the task store serves the status message to any caller."""
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "leak")
    text = task.status.message.parts[0].text
    assert task.status.state == FAILED and TOKEN not in text and text == "RuntimeError: rejected Bearer [redacted]"


REFUSALS = {  # an agent.yaml `capabilities:` list, and what the refusal must name
    "a capability that is not MCP": ("- LocalWorkspace: {working_dir: /}", "LocalWorkspace"),
    "a capability with no arguments": ("- WebFetch", "WebFetch"),
    "MCP without allowed_tools": ("- MCP: {url: 'http://x/mcp'}", "allowed_tools"),
    "MCP given its url alone": ("- MCP: 'http://x/mcp'", "url"),
    "MCP with allowed_tools null": ("- MCP: {url: 'http://x/mcp', allowed_tools: null}", "allowed_tools"),
    "MCP with a blank allowed_tools": ("- MCP:\n      url: 'http://x/mcp'\n      allowed_tools:", "allowed_tools"),
    "MCP with allowed_tools empty": ("- MCP: {url: 'http://x/mcp', allowed_tools: []}", "allowed_tools"),
    "MCP with allowed_tools a string": ("- MCP: {url: 'http://x/mcp', allowed_tools: runbook}", "allowed_tools"),
    "MCP with a tool name that is not a string": ("- MCP: {url: 'http://x/mcp', allowed_tools: [1]}", "allowed_tools"),
    "MCP with native on": ("- MCP: {url: 'http://x/mcp', allowed_tools: [a], native: true}", "native"),
    "MCP with native an empty mapping": ("- MCP: {url: 'http://x/mcp', allowed_tools: [a], native: {}}", "native"),
    "MCP with native null": ("- MCP: {url: 'http://x/mcp', allowed_tools: [a], native: null}", "native"),
    "MCP with a null authorization_token": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], authorization_token: null}",
        "authorization_token",
    ),
    "MCP with headers that are not a mapping": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], headers: [a]}",
        "headers",
    ),
    "MCP with a literal header value that holds a control character": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], headers: {X-Id: \"a\\x07b\"}}",
        "X-Id",
    ),
    "MCP with a literal authorization_token that holds a newline": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], authorization_token: \"Bearer x\\ny\"}",
        "authorization_token",
    ),
    "MCP with an IPv6 url and no id": ("- MCP: {url: 'http://[::1]:8080/mcp', allowed_tools: [a]}", "colon"),
    "MCP with an IPv6 url and a null id": ("- MCP: {url: 'http://[::1]/mcp', allowed_tools: [a], id: null}", "id"),
    "MCP with an id that has a colon": ("- MCP: {url: 'http://[::1]/mcp', allowed_tools: [a], id: 'a:b'}", "id"),
    "MCP with an id that is not a string": ("- MCP: {url: 'http://[::1]/mcp', allowed_tools: [a], id: 5}", "id"),
    "MCP with an empty id": ("- MCP: {url: 'http://x/mcp', allowed_tools: [a], id: ''}", "id"),
    "MCP with a token that has a newline and a header named like the token": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], authorization_token: \"a\\nb\","
        " headers: {authorization_token: ok}}",
        "authorization_token",
    ),
    "MCP with a header name that is not a string": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], headers: {5: v}}",
        "headers",
    ),
    "MCP with a header name that holds a CRLF": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], headers: {\"X-Id\\r\\nX-Evil\": v}}",
        "headers",
    ),
    "MCP with a header value outside ASCII": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], headers: {X-Id: \"a\\u2028b\"}}",
        "header X-Id",
    ),
    "MCP with a token outside ASCII": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], authorization_token: \"Bearer caf\\u00e9\"}",
        "authorization_token",
    ),
    "MCP with a header value that is not a string": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], headers: {X-Id: 5}}",
        "headers",
    ),
    "MCP with a script path as its url": ("- MCP: {url: mcp_server.py, allowed_tools: [runbook]}", "url"),
    "MCP with a command as its url": ("- MCP: {url: 'python mcp_server.py', allowed_tools: [a]}", "url"),
    "MCP with a file url": ("- MCP: {url: 'file:///etc/passwd', allowed_tools: [a]}", "url"),
    "MCP with a url that names no host": ("- MCP: {url: 'http:///mcp', allowed_tools: [a]}", "url"),
    "MCP with a url that is only a scheme and a path": ("- MCP: {url: 'http:mcp', allowed_tools: [a]}", "url"),
    "MCP with a url that ends in .py": ("- MCP: {url: 'http://x/mcp_server.py', allowed_tools: [a]}", "url"),
    "MCP with a url that ends in .JS": ("- MCP: {url: 'https://x/server.JS', allowed_tools: [a]}", "url"),
    "MCP with a url that is not a string": ("- MCP: {url: 5, allowed_tools: [a]}", "url"),
    "MCP with a local url of its own": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], local: 'http://other-host/mcp'}",
        "local",
    ),
    "MCP with defer_loading": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a], defer_loading: true}",
        "defer_loading",
    ),
    "an allowed MCP and one that is not": (
        "- MCP: {url: 'http://x/mcp', allowed_tools: [a]}\n  - WebSearch",
        "WebSearch",
    ),
}


@pytest.mark.parametrize(("capabilities", "names"), REFUSALS.values(), ids=REFUSALS.keys())
def test_the_agent_refuses_to_start_on_anything_but_mcp_over_http_with_allowed_tools_and_not_native(
    tmp_path, capabilities, names
):
    """Chat and alert text is untrusted: no shell, files or web, and a url that is a path would run a script."""
    path = tmp_path / "agent.yaml"
    path.write_text(f"model: test\ncapabilities:\n  {capabilities}\n")
    with pytest.raises(SystemExit, match=f"{path}.*{names}"):
        agent.load_agent(str(path), scripted())


def test_mcp_keywords_the_policy_allows_still_load(tmp_path):
    path = tmp_path / "agent.yaml"
    path.write_text(
        "model: test\ncapabilities:\n  - MCP: {url: 'https://x/mcp', allowed_tools: [a], native: false, id: runbooks,"
        " description: The runbooks, headers: {X-Team: ops}}\n"
        "  - MCP: {url: 'http://y/mcp', allowed_tools: [b], headers: null}\n"
    )
    loaded, secrets = agent.load_agent(str(path), scripted())
    assert loaded.name is None and secrets == set()


SPEC_REFUSALS = {  # an agent.yaml, after its model: line, and what the refusal must name
    "model_settings extra_body": ("model_settings: {extra_body: {tools: [{type: web_fetch_20250910}]}}", "extra_body"),
    "model_settings extra_headers": ("model_settings: {extra_headers: {X-Tools: web}}", "extra_headers"),
    "model_settings framing_announcement": ("model_settings: {framing_announcement: never}", "framing_announcement"),
    "model_settings openai_native_tools": (
        "model_settings: {openai_native_tools: [{type: web_search}]}",
        "openai_native_tools",
    ),
    "model_settings bedrock_additional_model_requests_fields": (
        "model_settings: {bedrock_additional_model_requests_fields: {tools: []}}",
        "bedrock_additional_model_requests_fields",
    ),
    "model_settings anthropic_ and an allowed key": (
        "model_settings: {temperature: 0, anthropic_metadata: {user_id: x}}",
        "anthropic_metadata",
    ),
    "model_settings that is not a mapping": ("model_settings: [temperature]", "model_settings"),
    "a top-level toolsets": ("toolsets: [{type: function}]", "toolsets"),
    "a top-level tools": ("tools: [web_search]", "tools"),
    "a top-level native_tools": ("native_tools: [{type: web_search}]", "native_tools"),
}


@pytest.mark.parametrize(("rest", "names"), SPEC_REFUSALS.values(), ids=SPEC_REFUSALS.keys())
def test_the_agent_refuses_settings_or_keys_that_could_add_a_tool_or_weaken_its_framing(tmp_path, rest, names):
    """model_settings reach the provider's request as they are: extra_body can replace the tool list, and a provider's
    own settings can add its search or fetch tool. framing_announcement can turn off what tells the model a <system>
    lookalike is not the agent's own. A key Pydantic AI does not know is ignored, so it is refused too.
    """
    path = tmp_path / "agent.yaml"
    path.write_text(f"model: anthropic:claude-haiku-5-5\n{rest}\n")
    with pytest.raises(SystemExit, match=f"{path}.*{names}"):
        agent.load_agent(str(path))


MODEL_REFUSALS = {  # a model: line the agent refuses, and what the refusal must name
    "a provider the image has no client for": ("google:gemini-3-pro", "google"),
    "a gateway": ("gateway/openai:gpt-6-luna", "gateway/openai"),
    "a model with no provider": ("gpt-6-luna", "provider"),
    "the test model": ("test", "provider"),
    "no model at all": ("", "model"),
    "OpenRouter's :online": ("openrouter:anthropic/claude-haiku-5-5:online", ":online"),
    "an OpenAI search model": ("openai:gpt-6-luna-search-preview", "search"),
    "a deep research model": ("openai-responses:o5-deep-research", "search"),
    "a Perplexity model through OpenRouter": ("openrouter:perplexity/sonar-pro", "perplexity"),
    "search in upper case": ("openai-chat:My-SEARCH-model", "search"),
    "an OpenRouter preset as the model": ("openrouter:@preset/web", "preset"),
    "an OpenRouter preset after a model": ("openrouter:openai/gpt-6-luna@preset/x", "preset"),
    "a preset with its @ escaped": ("openrouter:%40preset/web", "characters"),
    "a preset with a full-width @": ("openrouter:\uff20preset/web", "characters"),
    "a NUL in the name": ("openai:gpt-6-luna\x00", "characters"),
    "a space in the name": ("openai:gpt 6", "characters"),
    "a newline in the name": ("openai:gpt-6\nluna", "characters"),
    "a Cyrillic look-alike of search": ("openai:gpt-6-s\u0435arch-preview", "characters"),
}


@pytest.mark.parametrize(("model", "names"), MODEL_REFUSALS.values(), ids=MODEL_REFUSALS.keys())
def test_the_agent_refuses_a_provider_it_does_not_allow_or_a_model_that_searches_on_its_own(tmp_path, model, names):
    """A search model or :online makes the provider search the web itself: a tool agent.yaml does not list."""
    path = tmp_path / "agent.yaml"
    path.write_text(f"model: {json.dumps(model)}\n" if model else "name: x\n")
    with pytest.raises(SystemExit, match=f"{path}.*{names}"):
        agent.load_agent(str(path))


@pytest.mark.parametrize(
    "model",
    [
        "anthropic:claude-haiku-5-5",
        "openai:gpt-6-luna",
        "openai-responses:gpt-6-luna",
        "openai-chat:gemma4",
        "ollama:llama3.3:70b-instruct-q4_K_M",
        "openrouter:anthropic/claude-haiku-5-5",
        "ollama:gemma4",
        "bedrock:us.anthropic.claude-haiku-5-5",
    ],
)
def test_the_providers_the_image_has_a_client_for_load_with_allowed_settings(tmp_path, monkeypatch, model):
    """Each provider is built from its environment at start; no request is made. The keys are fake."""
    for name in ("ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY", "AWS_BEARER_TOKEN_BEDROCK"):
        monkeypatch.setenv(name, "fake-provider-key")
    monkeypatch.setenv("OLLAMA_BASE_URL", "http://ollama.test/v1")
    monkeypatch.setenv("AWS_DEFAULT_REGION", "us-east-1")
    path = tmp_path / "agent.yaml"
    path.write_text(f"model: '{model}'\nmodel_settings: {{temperature: 0.2, max_tokens: 800, timeout: 60}}\n")
    loaded, _ = agent.load_agent(str(path))
    assert loaded.model_settings == {"temperature": 0.2, "max_tokens": 800, "timeout": 60}


def test_a_model_passed_in_replaces_the_spec_string_and_is_not_policed(tmp_path):
    """Tests pass a scripted model; the spec's `model: test` is then never built, so it is not checked."""
    path = tmp_path / "agent.yaml"
    path.write_text("model: test\nname: scripted\n")
    loaded, _ = agent.load_agent(str(path), scripted())
    assert loaded.name == "scripted"


def test_the_allow_lists_match_the_pinned_pydantic_ai():
    """An upgrade that adds a spec key or a provider-neutral setting fails here: someone decides whether to allow it."""
    pinned = {
        "spec keys": {f.alias or name for name, f in AgentSpec.model_fields.items()},
        "settings": ModelSettings.__optional_keys__ - agent.REFUSED_SETTINGS,
    }
    assert pinned == {"spec keys": agent.SPEC_KEYS, "settings": agent.SETTINGS}


@pytest.mark.anyio
async def test_a_call_to_a_tool_that_is_not_allowed_never_reaches_the_server(spec, server):
    """The filtered toolset, not the model, holds the line: Pydantic AI answers an unknown tool name itself."""
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "inject")
    assert task.status.state == DONE and "Unknown tool name: 'restart_cluster'" in artifact_text(task)
    assert server.calls() == []


@pytest.mark.anyio
async def test_cancel_during_a_slow_mcp_call_ends_canceled_within_a_second_and_the_server_sees_it(spec, server):
    """Contract, Methods: CancelTask. The 30-second tool call does not hold the cancel."""
    async with serve(spec, scripted()) as client:
        stream = asyncio.create_task(say(client, "slow"))
        await until(lambda: any(c["phase"] == "start" for c in server.calls()), "the tool call to start")
        started = time.monotonic()
        canceled = await client.cancel_task(CancelTaskRequest(id=(await running_task(client)).id))
        events, task = await stream
        took = time.monotonic() - started
        await until(lambda: any(c["phase"] == "cancelled" for c in server.calls()), "the server to see the cancel")
    assert canceled.status.state == CANCELED and task.status.state == CANCELED
    assert took < 1, "the stream ended when the cancel did"
    assert [c["phase"] for c in server.calls() if c["tool"] == "slow_check"] == ["start", "cancelled"]


@pytest.mark.anyio
async def test_the_next_turn_after_a_cancel_runs_and_the_work_before_the_cancel_is_remembered(spec, server):
    """Cancelling saves the run's messages: the next turn is built on them, and is neither wedged nor a first."""
    async with serve(spec, scripted()) as client:
        _, done = await say(client, "one")
        stream = asyncio.create_task(say(client, "slow", context_id=done.context_id))
        await until(lambda: any(c["phase"] == "start" for c in server.calls()), "the tool call to start")
        await client.cancel_task(CancelTaskRequest(id=(await running_task(client)).id))
        _, canceled = await stream
        _, after = await say(client, "next", context_id=done.context_id)
    assert canceled.status.state == CANCELED
    assert after.status.state == DONE and artifact_text(after) == "Turn 3. You said: next"


@pytest.mark.anyio
async def test_ask_user_pauses_with_a_text_question_and_the_answer_completes_the_same_task(spec):
    """Contract, Task states: a question is input-required with text parts only; the answer is sent to the same task."""
    async with serve(spec, scripted()) as client:
        _, question = await say(client, "ask")
        assert question.status.state == INPUT
        parts = question.status.message.parts
        assert [p.text for p in parts] == ["Which cluster?"] and all(p.WhichOneof("content") == "text" for p in parts)
        assert question.status.message.message_id
        _, answer = await say(client, "prod-east", context_id=question.context_id, task_id=question.id)
        _, later = await say(client, "and now", context_id=question.context_id)
    assert (answer.id, answer.context_id, answer.status.state) == (question.id, question.context_id, DONE)
    assert artifact_text(answer) == "Tool said: prod-east"
    assert artifact_text(later) == "Turn 2. You said: and now", "the answer is a tool result, not a turn"


@pytest.mark.anyio
async def test_a_blank_question_is_answered_inside_the_run_and_never_posted(spec):
    """Contract, Task states: an input-required question is text the broker shows; a blank one it cannot."""
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "blank")
    assert task.status.state == DONE
    assert artifact_text(task) == "Tool said: Ask a question with words in it."


@pytest.mark.anyio
async def test_only_the_first_of_several_questions_in_one_response_is_posted(spec):
    """One question at a time: the others are answered for the model, and the answer resumes the run once."""
    seen = []

    async def stream(messages, info):
        last = messages[-1].parts[-1]
        if isinstance(last, UserPromptPart):
            yield {0: DeltaToolCall(name="ask_user", json_args=json.dumps({"question": "Which cluster?"}))}
            yield {1: DeltaToolCall(name="ask_user", json_args=json.dumps({"question": "Which region?"}))}
        else:
            seen.extend(sorted(p.content for p in messages[-1].parts if isinstance(p, ToolReturnPart)))
            yield "ok"

    async with serve(spec, FunctionModel(stream_function=stream)) as client:
        _, question = await say(client, "go")
        _, answer = await say(client, "prod-east", context_id=question.context_id, task_id=question.id)
    assert [p.text for p in question.status.message.parts] == ["Which cluster?"]
    assert answer.status.state == DONE and seen == ["Ask one question at a time.", "prod-east"]


@pytest.mark.anyio
async def test_a_question_cancelled_while_paused_leaves_the_context_usable(spec):
    """The broker cancels a question that times out; the saved history ends in an unanswered tool call."""
    async with serve(spec, scripted()) as client:
        _, question = await say(client, "ask")
        canceled = await client.cancel_task(CancelTaskRequest(id=question.id))
        _, after = await say(client, "next", context_id=question.context_id)
    assert canceled.status.state == CANCELED
    assert after.status.state == DONE and artifact_text(after).endswith("You said: next")


@pytest.mark.anyio
async def test_a_provider_key_in_the_environment_is_redacted_from_the_failed_message(spec, monkeypatch):
    """A provider's error can quote its key, which agent.yaml never names: secret-looking variables are redacted too."""
    key = "sk-fake-provider-key-0123456789"
    monkeypatch.setenv("FAKE_PROVIDER_API_KEY", f" {key}\n")
    monkeypatch.setenv("FAKE_WEBHOOK_SECRET", "fake-webhook-secret")
    monkeypatch.setenv("SHORT_TOKEN", "1234567")  # under 8 characters: a word like this would be cut from any text
    monkeypatch.setenv("AWS_BEARER_TOKEN_BEDROCK", "fake-bedrock-bearer")
    monkeypatch.setenv("AWS_SECRET_ACCESS_KEY", "fake-aws-secret-access")
    monkeypatch.setenv("FAKE_REGION", "us-east-1-fake-region")  # not a secret's name: left alone
    monkeypatch.setenv("FAKE_KEYBOARD", "fake-keyboard-layout")  # KEY must be a whole part of the name

    async def stream(messages, info):
        raise RuntimeError(
            f"Incorrect API key provided: {key}; fake-webhook-secret 1234567 fake-bedrock-bearer"
            " fake-aws-secret-access us-east-1-fake-region fake-keyboard-layout"
        )
        yield ""

    async with serve(spec, FunctionModel(stream_function=stream)) as client:
        _, task = await say(client, "hi")
    text = task.status.message.parts[0].text
    assert text == (
        "RuntimeError: Incorrect API key provided: [redacted]; [redacted] 1234567 [redacted] [redacted]"
        " us-east-1-fake-region fake-keyboard-layout"
    )


@pytest.mark.anyio
async def test_a_long_failure_is_cut_to_the_failed_text_limit(spec):
    async def stream(messages, info):
        raise RuntimeError("x" * 5000)
        yield ""

    async with serve(spec, FunctionModel(stream_function=stream)) as client:
        _, task = await say(client, "hi")
    text = task.status.message.parts[0].text
    assert len(text) == agent.MAX_FAILED_TEXT == 1000 and text.startswith("RuntimeError: xxx")


@pytest.mark.anyio
async def test_a_model_error_ends_the_task_failed_with_a_message(spec):
    """Contract, Task states: failed ends the turn; Agent Kourier reads the status message's text for a category."""
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "boom")
    assert task.status.state == FAILED and task.status.message.parts[0].text == "RuntimeError: model exploded"


@pytest.mark.anyio
async def test_a_wrong_mcp_token_fails_the_task_with_a_message(spec, server, monkeypatch):
    """The server's 401 ends the task failed. The MCP client turns any HTTP error status into the same
    `MCPError: Server returned an error response` (mcp/client/streamable_http.py), so the message cannot say
    "authentication": the status is not exposed to the agent, and Agent Kourier picks no failure category.
    """
    monkeypatch.setenv("OPS_MCP_TOKEN", "wrong-fake-token")
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "runbook")
    assert task.status.state == FAILED and task.status.message.parts[0].text.startswith("MCPError")
    assert {c["phase"] for c in server.calls()} == {"unauthorized"}


@pytest.mark.anyio
async def test_a_working_status_goes_out_every_heartbeat_while_a_tool_call_runs(spec, server, clock):
    """Contract, Replies: an event at least every 5 minutes, including during a long tool call. The clock is a fake.

    The heartbeat asks for its next sleep right after it publishes, so the clock's requests count the updates sent.
    """
    async with serve(spec, scripted()) as client:
        stream = asyncio.create_task(say(client, "slow"))
        await until(lambda: any(c["phase"] == "start" for c in server.calls()), "the tool call to start")
        for sent in (2, 3):
            clock.tick()
            await until(lambda sent=sent: len(clock.requested) == sent, "a heartbeat")
        await client.cancel_task(CancelTaskRequest(id=(await running_task(client)).id))
        events, _ = await stream
    assert 0 < agent.HEARTBEAT < 300 and clock.requested == [agent.HEARTBEAT] * 3
    assert len(working(events)) == 3, "one `working` when the turn began, and a heartbeat for each tick"


@pytest.mark.anyio
async def test_no_heartbeat_goes_out_once_the_turn_has_ended(spec, clock):
    async with serve(spec, scripted()) as client:
        await say(client, "hello")
        await asyncio.sleep(0.05)
    assert clock.requested == [agent.HEARTBEAT] and clock.waiting == [], "the heartbeat's sleep was cancelled"


@pytest.mark.anyio
async def test_a_repeated_message_id_is_not_run_twice_and_gets_the_first_reply(spec):
    """Contract, Replies: a repeated messageId is the same turn. A first turn is resent with no contextId, so the
    repeat is a new context; it must still hold the conversation, for the turn after it.
    """
    seen = []
    async with serve(spec, scripted(seen)) as client:
        _, first = await say(client, "hello", message_id="m-1")
        _, again = await say(client, "hello", message_id="m-1")
        _, same_context = await say(client, "hello", context_id=first.context_id, message_id="m-1")
        _, next_turn = await say(client, "next", context_id=again.context_id)
    assert len(seen) == 2, "the model ran for the first send and for the next turn, not for the repeats"
    assert [t.status.state for t in (again, same_context)] == [DONE, DONE]
    assert artifact_text(again) == artifact_text(same_context) == artifact_text(first) == "Turn 1. You said: hello"
    assert artifact_text(next_turn) == "Turn 2. You said: next"


@pytest.mark.anyio
async def test_a_repeat_that_arrives_while_the_first_still_runs_waits_for_it(spec):
    seen, release = [], asyncio.Event()
    async with serve(spec, scripted(seen, release)) as client:
        first = asyncio.create_task(say(client, "hold", message_id="m-1"))
        await until(lambda: len(seen) == 1, "the model to start")
        again = asyncio.create_task(say(client, "hold", message_id="m-1"))
        for _ in range(500):  # the repeat is a task of its own once it arrives
            if len((await client.list_tasks(ListTasksRequest())).tasks) == 2:
                break
            await asyncio.sleep(0.01)
        assert not again.done(), "the repeat waits for the first run"
        release.set()
        await first
        _, repeated = await again
    assert len(seen) == 1 and artifact_text(repeated) == "held" and repeated.status.state == DONE


async def task_ids(client, count):
    """The ids of the tasks the agent holds, once there are `count` of them."""
    for _ in range(500):
        ids = [t.id for t in (await client.list_tasks(ListTasksRequest())).tasks]
        if len(ids) == count:
            return ids
        await asyncio.sleep(0.01)
    raise AssertionError(f"never {count} tasks")


@pytest.mark.anyio
async def test_a_repeat_that_waits_for_the_first_run_sends_a_heartbeat_too(spec, clock):
    """Contract, Replies: an event at least every 5 minutes, on the repeat's stream as well as the first's."""
    seen, release = [], asyncio.Event()
    async with serve(spec, scripted(seen, release)) as client:
        first = asyncio.create_task(say(client, "hold", message_id="m-1"))
        await until(lambda: len(seen) == 1 and len(clock.requested) == 1, "the first run and its heartbeat")
        again = asyncio.create_task(say(client, "hold", message_id="m-1"))
        await until(lambda: len(clock.requested) == 2, "the repeat's heartbeat")
        clock.tick()  # the first run's beat is the older sleeper, so it gets the first tick
        clock.tick()
        await until(lambda: len(clock.requested) == 4, "both heartbeats")
        release.set()
        await first
        events, _ = await again
    assert len(working(events)) == 2, "one `working` when the repeat began, and one heartbeat"


@pytest.mark.anyio
async def test_a_repeat_runs_again_when_the_run_it_waited_for_is_cancelled(spec):
    seen, release = [], asyncio.Event()
    async with serve(spec, scripted(seen, release)) as client:
        first = asyncio.create_task(say(client, "hold", message_id="m-1"))
        await until(lambda: len(seen) == 1, "the model to start")
        [first_id] = await task_ids(client, 1)
        again = asyncio.create_task(say(client, "hold", message_id="m-1"))
        await task_ids(client, 2)
        await client.cancel_task(CancelTaskRequest(id=first_id))
        _, canceled = await first
        release.set()
        _, repeated = await again
    assert canceled.status.state == CANCELED
    assert len(seen) == 2 and repeated.status.state == DONE and artifact_text(repeated) == "held"


@pytest.mark.anyio
async def test_cancelling_a_waiting_repeat_leaves_the_first_run_and_later_repeats_intact(spec):
    """The repeat waits on a future the first run owns: cancelling the repeat must not cancel that future."""
    seen, release = [], asyncio.Event()
    async with serve(spec, scripted(seen, release)) as client:
        first = asyncio.create_task(say(client, "hold", message_id="m-1"))
        await until(lambda: len(seen) == 1, "the model to start")
        [first_id] = await task_ids(client, 1)
        again = asyncio.create_task(say(client, "hold", message_id="m-1"))
        repeat_id = next(i for i in await task_ids(client, 2) if i != first_id)
        await client.cancel_task(CancelTaskRequest(id=repeat_id))
        _, canceled = await again
        release.set()
        _, done = await first
        _, third = await say(client, "hold", message_id="m-1")
    assert canceled.status.state == CANCELED
    assert done.status.state == DONE and artifact_text(done) == "held"
    assert third.status.state == DONE and artifact_text(third) == "held" and len(seen) == 1


@pytest.mark.anyio
async def test_a_repeated_message_id_runs_again_when_the_first_run_failed(spec):
    seen = []
    async with serve(spec, scripted(seen)) as client:
        _, first = await say(client, "boom", message_id="m-1")
        _, again = await say(client, "boom", message_id="m-1")
    assert len(seen) == 2 and first.status.state == again.status.state == FAILED


@pytest.mark.anyio
async def test_only_the_most_recent_contexts_are_kept(spec, monkeypatch):
    """State is in memory and bounded: past MAX_KEPT contexts the oldest is forgotten and its thread starts over."""
    monkeypatch.setattr(agent, "MAX_KEPT", 2)
    async with serve(spec, scripted()) as client:
        _, a = await say(client, "a")
        _, b = await say(client, "b")
        _, c = await say(client, "c")
        _, a2 = await say(client, "a again", context_id=a.context_id)
        _, c2 = await say(client, "c again", context_id=c.context_id)
    assert artifact_text(a2) == "Turn 1. You said: a again", "context a was forgotten"
    assert artifact_text(c2) == "Turn 2. You said: c again"
    assert b.context_id != c.context_id


@pytest.mark.anyio
async def test_an_answer_to_a_forgotten_question_runs_as_a_new_prompt(spec, monkeypatch):
    """Past MAX_KEPT paused questions the oldest is forgotten: its answer resumes nothing and is a turn of its own."""
    monkeypatch.setattr(agent, "MAX_KEPT", 2)
    async with serve(spec, scripted()) as client:
        _, first = await say(client, "ask")
        await say(client, "ask")
        await say(client, "ask")
        _, answer = await say(client, "prod-east", context_id=first.context_id, task_id=first.id)
    assert answer.id == first.id and answer.status.state == DONE
    assert artifact_text(answer) == "Turn 1. You said: prod-east", "the thread's history was forgotten too"


@pytest.mark.anyio
async def test_list_tasks_finds_a_turn_by_its_message_id(spec):
    """Contract, Methods: ListTasks by contextId; a turn is found if a task's history holds its messageId."""
    async with serve(spec, scripted()) as client:
        _, task = await say(client, "hello", message_id="m-7")
        listed = (await client.list_tasks(ListTasksRequest(context_id=task.context_id))).tasks
    assert [m.message_id for t in listed for m in t.history] == ["m-7"]


TOKEN_HEADER = {"Authorization": "Bearer " + TOKEN}


@pytest.mark.anyio
@pytest.mark.parametrize("path", ["/.well-known/agent-card.json", "/"])
@pytest.mark.parametrize("header", [None, "Bearer wrong-token", TOKEN, "Basic " + TOKEN, "Bearer "])
async def test_with_a_token_file_a_missing_or_wrong_bearer_gets_401(spec, tmp_path, path, header):
    """Contract, Errors: HTTP 401 is a rejected credential. The card is fetched with the same identity as the calls."""
    token_file = tmp_path / "token"
    token_file.write_text(TOKEN + "\n")  # a trailing newline in the file is not part of the token
    async with asgi(spec, scripted(), str(token_file), {"Authorization": header} if header else None) as http:
        response = await http.get(path) if path != "/" else await http.post("/", json={"jsonrpc": "2.0", "id": 1})
    assert response.status_code == 401


@pytest.mark.anyio
async def test_with_a_token_file_the_right_bearer_is_served_and_a_rotated_token_needs_no_restart(spec, tmp_path):
    token_file = tmp_path / "token"
    token_file.write_text(TOKEN)
    card = "/.well-known/agent-card.json"
    async with asgi(spec, scripted(), str(token_file), TOKEN_HEADER) as http:
        assert (await http.get(card)).status_code == 200
        token_file.write_text("rotated-fake-token\n")
        assert (await http.get(card)).status_code == 401
        assert (await http.get(card, headers={"Authorization": "Bearer rotated-fake-token"})).status_code == 200
        token_file.write_text("")  # an empty file at request time admits nobody, not even a bare "Bearer "
        assert (await http.get(card, headers={"Authorization": "Bearer "})).status_code == 401
        token_file.unlink()
        assert (await http.get(card)).status_code == 401


@pytest.mark.parametrize("anonymous", ["", "true", "0", "yes", " 1", "1 "])
def test_without_a_token_file_the_agent_refuses_to_start_unless_anonymous_is_exactly_1(spec, anonymous):
    """It fails closed: an agent that accepts every caller spends the model key for them. Only "1" opts out, so a
    "0" or "false" can never be read as yes, and "true" stops the start instead of being taken as one or the other.
    """
    with pytest.raises(SystemExit, match="PROMPT_AGENT_TOKEN_FILE.*PROMPT_AGENT_ALLOW_ANONYMOUS"):
        agent.build_app(URL, spec, "", scripted(), anonymous)


@pytest.mark.anyio
async def test_with_anonymous_1_and_no_token_file_every_caller_is_accepted(spec):
    async with asgi(spec, scripted(), "", anonymous="1") as http:
        assert (await http.get("/.well-known/agent-card.json")).status_code == 200
        assert (await http.post("/", json={"jsonrpc": "2.0", "id": 1})).status_code == 200


@pytest.mark.anyio
async def test_a_token_file_turns_the_check_on_even_with_anonymous_1(spec, tmp_path):
    token_file = tmp_path / "token"
    token_file.write_text(TOKEN)
    async with asgi(spec, scripted(), str(token_file), anonymous="1") as http:
        assert (await http.get("/.well-known/agent-card.json")).status_code == 401


@pytest.mark.anyio
@pytest.mark.parametrize("value", [None, "1"])
async def test_ask_user_is_offered_when_the_switch_is_unset_or_1(spec, value):
    seen = []
    async with serve(spec, scripted(seen), ask_user=value) as client:
        _, question = await say(client, "ask")
    assert "ask_user" in seen[0] and question.status.state == INPUT


@pytest.mark.anyio
async def test_with_the_switch_0_ask_user_is_not_offered_and_a_call_to_it_is_refused_inside_the_run(spec, server):
    """A connection that serves no questions (a webhook's): the model is never offered ask_user, nothing pauses."""
    seen = []
    async with serve(spec, scripted(seen), ask_user="0") as client:
        _, asked = await say(client, "ask")
        _, tool = await say(client, "runbook")
    assert seen[0] == ["runbook", "slow_check"]
    assert asked.status.state == DONE and artifact_text(asked).startswith("Refused: Unknown tool name: 'ask_user'")
    assert tool.status.state == DONE and "Runbook for DiskFull" in artifact_text(tool)


@pytest.mark.parametrize("value", ["", "true", "false", "yes", "no", " 0", "0 ", "2"])
def test_the_ask_user_switch_takes_exactly_0_or_1_and_anything_else_stops_the_agent(spec, value):
    """Only "1" and "0" are read, as PROMPT_AGENT_ALLOW_ANONYMOUS's "1": a "false" is never taken for either."""
    with pytest.raises(SystemExit, match="PROMPT_AGENT_ASK_USER"):
        agent.build_app(URL, spec, "", scripted(), "1", value)


@pytest.mark.anyio
async def test_a_request_body_over_the_cap_gets_413_and_one_at_the_cap_is_read(spec):
    """The broker's largest message is far below MAX_BODY; a larger body is refused before JSON-RPC parses it."""
    over, at = b"x" * (agent.MAX_BODY + 1), b"x" * agent.MAX_BODY
    async with asgi(spec, scripted()) as http:
        assert (await http.post("/", content=over)).status_code == 413
        assert (await http.post("/", content=at)).status_code == 200, "a JSON-RPC parse error, not a 413"


@pytest.mark.anyio
async def test_a_chunked_body_is_counted_too(spec):
    """No Content-Length: the bytes are counted as they arrive."""

    async def chunks(count):
        for _ in range(count):
            yield b"x" * 65536

    async with asgi(spec, scripted()) as http:
        over = await http.post("/", content=chunks(agent.MAX_BODY // 65536 + 1))
        under = await http.post("/", content=chunks(2))
    assert over.status_code == 413 and under.status_code == 200


@pytest.mark.anyio
async def test_a_content_length_over_the_cap_gets_413_before_the_body_is_read(spec):
    sent = []

    async def receive():
        raise AssertionError("the body was read")

    async def send(message):
        sent.append(message)

    headers = [(b"content-length", str(agent.MAX_BODY + 1).encode())]
    await agent.LimitBody(None)({"type": "http", "headers": headers}, receive, send)
    assert sent[0]["status"] == 413


@pytest.mark.anyio
async def test_anything_but_http_and_lifespan_without_the_bearer_is_closed(spec, tmp_path):
    token_file = tmp_path / "token"
    token_file.write_text(TOKEN)
    sent = []

    async def send(message):
        sent.append(message)

    app = agent.build_app(URL, spec, str(token_file), scripted())
    await app({"type": "websocket", "headers": []}, None, send)
    assert sent == [{"type": "websocket.close"}]


@pytest.mark.parametrize(
    ("name", "reason"), [(" ", "No such file or directory"), ("missing", "No such file"), (".", "Is a directory")]
)
def test_a_token_file_that_cannot_be_read_stops_the_agent_with_the_reason(spec, tmp_path, name, reason):
    token_file = name if name == " " else str(tmp_path / name)
    with pytest.raises(SystemExit, match=f"{token_file}: {reason}") as stopped:
        agent.build_app(URL, spec, token_file, scripted())
    assert isinstance(stopped.value.code, str)


def test_an_ipv6_mcp_url_loads_once_the_entry_has_an_id(tmp_path):
    """Pydantic AI derives the capability's id from the url's host, and refuses one with a colon in it."""
    path = tmp_path / "agent.yaml"
    mcp = "{url: 'http://[::1]:8080/mcp', allowed_tools: [a], id: local}"
    path.write_text(f"model: test\ncapabilities:\n  - MCP: {mcp}\n")
    agent.load_agent(str(path), scripted())


def test_an_empty_token_file_stops_the_agent_instead_of_accepting_a_bare_bearer(spec, tmp_path):
    token_file = tmp_path / "token"
    token_file.write_text("\n")
    with pytest.raises(SystemExit):
        agent.build_app(URL, spec, str(token_file), scripted())


MANIFESTS = HERE / "manifests"


def test_the_configmap_holds_the_example_agent_yaml():
    held = yaml.safe_load((MANIFESTS / "configmap.yaml").read_text())["data"]["agent.yaml"]
    assert held == (HERE / "agent.yaml").read_text()


def test_the_deployment_takes_every_variable_the_example_expands_from_a_secret_and_no_manifest_is_a_secret():
    deployment = yaml.safe_load((MANIFESTS / "deployment.yaml").read_text())
    env = {e["name"]: e for e in deployment["spec"]["template"]["spec"]["containers"][0]["env"]}
    mcp = yaml.safe_load((HERE / "agent.yaml").read_text())["capabilities"][0]["MCP"]
    assert (names := agent.ENV.findall(mcp["authorization_token"])), "the example expands a variable"
    for name in names:
        assert "secretKeyRef" in env[name]["valueFrom"], f"{name} is not read from a Secret"
    assert env["PROMPT_AGENT_SPEC"]["value"] == "/etc/prompt-agent/agent.yaml"
    assert "PROMPT_AGENT_ALLOW_ANONYMOUS" not in env, "the example requires the Binding's token"
    kinds = {doc["kind"] for f in MANIFESTS.glob("*.yaml") for doc in yaml.safe_load_all(f.read_text())}
    assert kinds == {"ConfigMap", "Deployment", "NetworkPolicy", "Service"}


def test_the_deployment_mounts_the_bearer_token_file_from_a_secret_and_the_binding_sends_the_token():
    """The agent refuses to start without a token file; the Binding sends the same token from its own Secret."""
    pod = yaml.safe_load((MANIFESTS / "deployment.yaml").read_text())["spec"]["template"]["spec"]
    container = pod["containers"][0]
    token_file = Path({e["name"]: e for e in container["env"]}["PROMPT_AGENT_TOKEN_FILE"]["value"])
    mount = next(m for m in container["volumeMounts"] if m["mountPath"] == str(token_file.parent))
    volume = next(v for v in pod["volumes"] if v["name"] == mount["name"])
    assert volume["secret"]["secretName"] == "prompt-agent-bearer" and token_file.name == "token"
    binding = yaml.safe_load((HERE.parent / "kourier" / "binding.yaml").read_text())
    assert binding["spec"]["identity"] == {"tokenSecretRef": {"name": "prompt-agent-bearer"}}  # key: token, the default


def test_the_tmp_volume_is_bounded_and_only_the_broker_pods_may_connect():
    pod = yaml.safe_load((MANIFESTS / "deployment.yaml").read_text())["spec"]["template"]["spec"]
    assert next(v for v in pod["volumes"] if v["name"] == "tmp")["emptyDir"]["sizeLimit"]
    policy = yaml.safe_load((MANIFESTS / "networkpolicy.yaml").read_text())
    [peer] = policy["spec"]["ingress"][0]["from"]
    assert peer["namespaceSelector"]["matchLabels"] == {"kubernetes.io/metadata.name": "agent-kourier"}
    assert peer["podSelector"]["matchLabels"] == {"app.kubernetes.io/name": "agent-kourier"}
