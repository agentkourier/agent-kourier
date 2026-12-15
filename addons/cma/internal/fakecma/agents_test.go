package fakecma_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// agentsAPI runs fake behind an HTTP server until the test ends, and returns its URL and a raw SDK client of it.
func agentsAPI(t *testing.T, fake *fakecma.Server) (string, anthropic.Client) {
	t.Helper()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	t.Cleanup(fake.Close)
	return srv.URL, anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0))
}

// newAgent is a create of an agent named name on model, with a system prompt and one tag.
func newAgent(name, model string) anthropic.BetaAgentNewParams {
	return anthropic.BetaAgentNewParams{
		Name:     name,
		Model:    anthropic.BetaManagedAgentsModelConfigParams{ID: anthropic.BetaManagedAgentsModel(model)},
		System:   anthropic.String("be brief"),
		Metadata: map[string]string{"kourier_owner": "team-a/one/uid-1"},
	}
}

// statusOf is the HTTP status and error type of an SDK error, or 0 and "" when err is not one.
func statusOf(err error) (int, string) {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode, string(apiErr.Type())
	}
	return 0, ""
}

// httpStatus is the HTTP status of an SDK error, or 0 when err is not one.
func httpStatus(err error) int {
	status, _ := statusOf(err)
	return status
}

// An agent created is kept with what the create named, at version 1, and read back as the SDK reads it.
func TestAgentCreateAndGet(t *testing.T) {
	fake := fakecma.New()
	_, client := agentsAPI(t, fake)
	ctx := t.Context()
	params := newAgent("one", "claude-sonnet-5-5")
	params.Description = anthropic.String("reviews")
	params.Model.Effort.OfBetaManagedAgentsModelConfigEffortBetaManagedAgentsEffortLevel = anthropic.String("high")
	params.MCPServers = []anthropic.BetaManagedAgentsURLMCPServerParams{{Name: "github", URL: "https://mcp.example.com/mcp"}}
	params.Tools = []anthropic.BetaAgentNewParamsToolUnion{{OfMCPToolset: &anthropic.BetaManagedAgentsMCPToolsetParams{MCPServerName: "github"}}}
	created, err := client.Beta.Agents.New(ctx, params)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if created.ID == "" || created.Version != 1 || created.Name != "one" || created.Metadata["kourier_owner"] != "team-a/one/uid-1" ||
		created.Model.Effort.Type != "high" || created.Model.Speed != "standard" || created.CreatedAt.IsZero() {
		t.Fatalf("created %s", created.RawJSON())
	}
	got, ok := fake.Agent(created.ID)
	want := fakecma.Agent{ID: created.ID, Name: "one", Description: "reviews", System: "be brief",
		Model:      fakecma.AgentModel{ID: "claude-sonnet-5-5", Effort: "high", Speed: "standard"},
		MCPServers: []fakecma.MCPServer{{Name: "github", URL: "https://mcp.example.com/mcp"}}}
	if !ok || got.Name != want.Name || got.Description != want.Description || got.System != want.System || got.Model != want.Model ||
		len(got.MCPServers) != 1 || got.MCPServers[0] != want.MCPServers[0] || got.Version != 1 {
		t.Fatalf("the fake keeps %+v, %v; want %+v", got, ok, want)
	}
	assertJSON(t, "tools", got.Tools, `[{"type":"mcp_toolset","mcp_server_name":"github"}]`)
	read, err := client.Beta.Agents.Get(ctx, created.ID, anthropic.BetaAgentGetParams{})
	if err != nil || read.ID != created.ID || read.System != "be brief" || len(read.Tools) != 1 || read.Tools[0].Type != "mcp_toolset" {
		t.Fatalf("Get = %v, %v", read, err)
	}
	if _, err := client.Beta.Agents.Get(ctx, "agent_unknown", anthropic.BetaAgentGetParams{}); httpStatus(err) != http.StatusNotFound {
		t.Fatalf("Get of an unknown agent = %v, want a 404", err)
	}
}

// A create without a name or a model is refused, as the API refuses it.
func TestAgentCreateNeedsNameAndModel(t *testing.T) {
	fake := fakecma.New()
	_, client := agentsAPI(t, fake)
	for _, params := range []anthropic.BetaAgentNewParams{newAgent("", "claude-sonnet-5-5"), newAgent("one", "")} {
		if _, err := client.Beta.Agents.New(t.Context(), params); httpStatus(err) != http.StatusBadRequest {
			t.Errorf("New(%q, %q) = %v, want a 400", params.Name, params.Model.ID, err)
		}
	}
	if len(fake.Agents()) != 0 {
		t.Fatalf("the fake holds %+v after refused creates", fake.Agents())
	}
}

// An update replaces the fields it names and keeps the others; null clears the system prompt and the description, an
// empty list the tools and MCP servers; a model without an effort keeps the stored effort, and one without a speed is
// standard. The version moves on only when the definition changes, and metadata merges key by key.
func TestAgentUpdate(t *testing.T) {
	fake := fakecma.New()
	_, client := agentsAPI(t, fake)
	ctx := t.Context()
	params := newAgent("one", "claude-sonnet-5-5")
	params.Description = anthropic.String("reviews")
	params.Model.Effort.OfBetaManagedAgentsModelConfigEffortBetaManagedAgentsEffortLevel = anthropic.String("high")
	params.Model.Speed = anthropic.BetaManagedAgentsModelConfigParamsSpeedFast
	params.MCPServers = []anthropic.BetaManagedAgentsURLMCPServerParams{{Name: "github", URL: "https://mcp.example.com/mcp"}}
	params.Tools = []anthropic.BetaAgentNewParamsToolUnion{{OfMCPToolset: &anthropic.BetaManagedAgentsMCPToolsetParams{MCPServerName: "github"}}}
	created, err := client.Beta.Agents.New(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	same, err := client.Beta.Agents.Update(ctx, created.ID, anthropic.BetaAgentUpdateParams{Name: anthropic.String("one"),
		System: anthropic.String("be brief"), Metadata: map[string]string{"kourier_owner": "team-a/one/uid-1"}})
	if err != nil || same.Version != 1 {
		t.Fatalf("an update that changes nothing = version %v, %v; want 1", same.Version, err)
	}
	tagged, err := client.Beta.Agents.Update(ctx, created.ID, anthropic.BetaAgentUpdateParams{Metadata: map[string]string{"kourier_install": "crd-uid"}})
	if err != nil || tagged.Version != 1 || tagged.Metadata["kourier_owner"] != "team-a/one/uid-1" || tagged.Metadata["kourier_install"] != "crd-uid" {
		t.Fatalf("a metadata update = %s, %v; want both keys at version 1", tagged.RawJSON(), err)
	}
	changed, err := client.Beta.Agents.Update(ctx, created.ID, anthropic.BetaAgentUpdateParams{
		System: param.Null[string](), Description: param.Null[string](),
		MCPServers: []anthropic.BetaManagedAgentsURLMCPServerParams{}, Tools: []anthropic.BetaAgentUpdateParamsToolUnion{},
		Model: anthropic.BetaManagedAgentsModelConfigParams{ID: "claude-haiku-5-5"},
	})
	if err != nil || changed.Version != 2 {
		t.Fatalf("an update that changes the definition = version %v, %v; want 2", changed.Version, err)
	}
	got, _ := fake.Agent(created.ID)
	if got.Name != "one" || got.System != "" || got.Description != "" || len(got.MCPServers) != 0 ||
		got.Model != (fakecma.AgentModel{ID: "claude-haiku-5-5", Effort: "high", Speed: "standard"}) || got.Version != 2 {
		t.Fatalf("after the update the fake keeps %+v", got)
	}
	assertJSON(t, "tools", got.Tools, `[]`)
}

// The fake keeps skills, the execution identity and multiagent as a write sends them; an agent no write named them on
// has none, the service account and none, and so does one a write sent null.
func TestAgentSkillsIdentityAndMultiagent(t *testing.T) {
	fake := fakecma.New()
	url, client := agentsAPI(t, fake)
	created, err := client.Beta.Agents.New(t.Context(), newAgent("one", "claude-sonnet-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := fake.Agent(created.ID)
	assertJSON(t, "skills", got.Skills, `[]`)
	assertJSON(t, "execution_identity", got.ExecutionIdentity, `{"type":"service_account"}`)
	assertJSON(t, "multiagent", got.Multiagent, `null`)
	if status, body := post(t, url+"/v1/agents/"+created.ID, `{"skills":[{"type":"anthropic","skill_id":"xlsx"}],
		"execution_identity":{"type":"aws_role","role_arn":"arn:aws:iam::123456789012:role/runner"},
		"multiagent":{"type":"coordinator","agents":[]}}`); status != http.StatusOK || !strings.Contains(body, `"skill_id":"xlsx"`) {
		t.Fatalf("edit = %d %s", status, body)
	}
	got, _ = fake.Agent(created.ID)
	assertJSON(t, "skills", got.Skills, `[{"type":"anthropic","skill_id":"xlsx"}]`)
	assertJSON(t, "execution_identity", got.ExecutionIdentity, `{"type":"aws_role","role_arn":"arn:aws:iam::123456789012:role/runner"}`)
	assertJSON(t, "multiagent", got.Multiagent, `{"type":"coordinator","agents":[]}`)
	if got.Version != 2 {
		t.Errorf("version = %d after the edit, want 2", got.Version)
	}
	if status, body := post(t, url+"/v1/agents/"+created.ID, `{"skills":null,"execution_identity":null,"multiagent":null}`); status != http.StatusOK {
		t.Fatalf("reset = %d %s", status, body)
	}
	got, _ = fake.Agent(created.ID)
	assertJSON(t, "skills", got.Skills, `[]`)
	assertJSON(t, "execution_identity", got.ExecutionIdentity, `{"type":"service_account"}`)
	assertJSON(t, "multiagent", got.Multiagent, `null`)
	if got.Version != 3 {
		t.Errorf("version = %d after the reset, want 3", got.Version)
	}
}

// Metadata set to null is deleted; the other keys stay.
func TestAgentMetadataNullDeletes(t *testing.T) {
	fake := fakecma.New()
	url, client := agentsAPI(t, fake)
	params := newAgent("one", "claude-sonnet-5-5")
	params.Metadata["other"] = "x"
	created, err := client.Beta.Agents.New(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := post(t, url+"/v1/agents/"+created.ID, `{"metadata":{"other":null}}`); status != http.StatusOK {
		t.Fatalf("update = %d %s", status, body)
	}
	got, _ := fake.Agent(created.ID)
	if _, ok := got.Metadata["other"]; ok || got.Metadata["kourier_owner"] != "team-a/one/uid-1" {
		t.Fatalf("metadata = %v, want other deleted and kourier_owner kept", got.Metadata)
	}
}

// The listing pages through the agents, newest first, and leaves the archived ones out unless include_archived asks
// for them.
func TestAgentListing(t *testing.T) {
	fake := fakecma.New()
	fake.SetPageSize(2)
	_, client := agentsAPI(t, fake)
	ctx := t.Context()
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	var ids []string
	for i := range 5 {
		ids = append(ids, fake.SeedAgent(fakecma.Agent{Name: "a", Model: fakecma.AgentModel{ID: "claude-sonnet-5-5"},
			CreatedAt: start.Add(time.Duration(i) * time.Minute)}))
	}
	if _, err := client.Beta.Agents.Archive(ctx, ids[1], anthropic.BetaAgentArchiveParams{}); err != nil {
		t.Fatal(err)
	}
	list := func(params anthropic.BetaAgentListParams) []string {
		t.Helper()
		pager := client.Beta.Agents.ListAutoPaging(ctx, params)
		var out []string
		for pager.Next() {
			out = append(out, pager.Current().ID)
		}
		if err := pager.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got, want := list(anthropic.BetaAgentListParams{}), []string{ids[4], ids[3], ids[2], ids[0]}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("listed %v, want %v", got, want)
	}
	if got := list(anthropic.BetaAgentListParams{IncludeArchived: anthropic.Bool(true)}); len(got) != 5 {
		t.Errorf("listed %v with the archived, want all 5", got)
	}
}

// An archive is final: the agent takes no update and no new session, and an archive again answers it as it is. A
// session of an agent the fake does not hold is still created, as the fake checks no agent it was not given.
func TestArchivedAgentIsFinal(t *testing.T) {
	fake := fakecma.New()
	url, client := agentsAPI(t, fake)
	ctx := t.Context()
	created, err := client.Beta.Agents.New(ctx, newAgent("one", "claude-sonnet-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	archived, err := client.Beta.Agents.Archive(ctx, created.ID, anthropic.BetaAgentArchiveParams{})
	if err != nil || archived.ArchivedAt.IsZero() {
		t.Fatalf("Archive = %v, %v", archived, err)
	}
	_, err = client.Beta.Agents.Update(ctx, created.ID, anthropic.BetaAgentUpdateParams{System: anthropic.String("again")})
	if status, kind := statusOf(err); status != http.StatusBadRequest || kind != "invalid_request_error" {
		t.Fatalf("an update of an archived agent = %v, want a 400 invalid_request_error", err)
	}
	if got, _ := fake.Agent(created.ID); got.System != "be brief" || got.Version != 1 || !got.Archived {
		t.Fatalf("the archived agent is now %+v", got)
	}
	if status, body := post(t, url+"/v1/sessions", `{"agent":"`+created.ID+`","environment_id":"env_one"}`); status != http.StatusBadRequest {
		t.Fatalf("a session of an archived agent = %d %s, want 400", status, body)
	}
	if again, err := client.Beta.Agents.Archive(ctx, created.ID, anthropic.BetaAgentArchiveParams{}); err != nil || !again.ArchivedAt.Equal(archived.ArchivedAt) {
		t.Fatalf("a second archive = %v, %v", again, err)
	}
	if status, body := post(t, url+"/v1/sessions", `{"agent":"agent_never_seen","environment_id":"env_one"}`); status != http.StatusOK {
		t.Fatalf("a session of an agent the fake does not hold = %d %s, want 200", status, body)
	}
	for _, path := range []string{"/v1/agents/agent_unknown", "/v1/agents/agent_unknown/archive"} {
		if status, _ := post(t, url+path, `{}`); status != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, status)
		}
	}
}

// RefuseAgents makes the fake refuse a create or an update whose model it names, as the API refuses a definition, and
// the agent stays as it was.
func TestRefuseAgents(t *testing.T) {
	fake := fakecma.New()
	_, client := agentsAPI(t, fake)
	ctx := t.Context()
	fake.RefuseAgents(func(model string) bool { return model == "claude-refused" })
	_, err := client.Beta.Agents.New(ctx, newAgent("one", "claude-refused"))
	if status, kind := statusOf(err); status != http.StatusBadRequest || kind != "invalid_request_error" {
		t.Fatalf("a refused create = %v, want a 400 invalid_request_error", err)
	}
	created, err := client.Beta.Agents.New(ctx, newAgent("one", "claude-sonnet-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Beta.Agents.Update(ctx, created.ID, anthropic.BetaAgentUpdateParams{
		Model: anthropic.BetaManagedAgentsModelConfigParams{ID: "claude-refused"}, System: anthropic.String("changed")})
	if httpStatus(err) != http.StatusBadRequest {
		t.Fatalf("a refused update = %v, want a 400", err)
	}
	if got, _ := fake.Agent(created.ID); got.Model.ID != "claude-sonnet-5-5" || got.System != "be brief" || got.Version != 1 {
		t.Fatalf("after a refused update the agent is %+v", got)
	}
	fake.RefuseAgents(nil)
	if _, err := client.Beta.Agents.New(ctx, newAgent("two", "claude-refused")); err != nil {
		t.Fatalf("after RefuseAgents(nil) a create = %v", err)
	}
}

// EditAgent is an edit made in the console: the system prompt changes and the version moves on, as it does for the field
// that ChangeAgent changes. An unknown or
// archived agent takes no edit.
func TestEditAgent(t *testing.T) {
	fake := fakecma.New()
	_, client := agentsAPI(t, fake)
	ctx := t.Context()
	created, err := client.Beta.Agents.New(ctx, newAgent("one", "claude-sonnet-5-5"))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := fake.EditAgent(created.ID, "edited in the console"); !ok || v != 2 {
		t.Fatalf("EditAgent = %d, %v; want 2, true", v, ok)
	}
	read, err := client.Beta.Agents.Get(ctx, created.ID, anthropic.BetaAgentGetParams{})
	if err != nil || read.System != "edited in the console" || read.Version != 2 {
		t.Fatalf("after the edit Get = %v, %v", read, err)
	}
	if v, ok := fake.ChangeAgent(created.ID, func(a *fakecma.Agent) { a.Model.ID = "claude-opus-5-5" }); !ok || v != 3 {
		t.Fatalf("ChangeAgent = %d, %v; want 3, true", v, ok)
	}
	if read, err := client.Beta.Agents.Get(ctx, created.ID, anthropic.BetaAgentGetParams{}); err != nil || read.Model.ID != "claude-opus-5-5" || read.System != "edited in the console" {
		t.Fatalf("after the change Get = %v, %v", read, err)
	}
	if _, ok := fake.EditAgent("agent_unknown", "x"); ok {
		t.Fatal("EditAgent of an unknown agent took")
	}
	if _, err := client.Beta.Agents.Archive(ctx, created.ID, anthropic.BetaAgentArchiveParams{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.EditAgent(created.ID, "x"); ok {
		t.Fatal("EditAgent of an archived agent took")
	}
}

// post sends body to url and returns the status and the body of the answer.
func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

// assertJSON fails the test unless got and want are the same JSON value.
func assertJSON(t *testing.T, what string, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s %s: %v", what, got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Errorf("%s = %s, want %s", what, gb, wb)
	}
}
