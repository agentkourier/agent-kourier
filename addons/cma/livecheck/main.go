// Command livecheck drives a running CMA A2A adapter with Agent Kourier's own A2A client and a2a dialect, the code a
// Binding uses, and checks a text turn, a tool approval allowed and denied, context continuity, and a cancel.
//
//	ADAPTER_URL=http://127.0.0.1:8090/a2a ADAPTER_TOKEN=... go run .
//
// ADAPTER_TOKEN is one of the adapter's accepted tokens, sent as Authorization: Bearer, as a Binding's token is.
// Unset, the checker sends X-User-Id instead, which only an adapter with AUTH_DISABLED=true accepts.
//
// The agent behind the adapter must have bash set to always_ask. Each scenario spends model tokens.
//
// The define scenario runs only when ONLY names it. It needs no adapter: it drives the workspace's agents API through
// the add-on's own client (adapter.SDKAgents), as the leader does for a ClaudeManagedAgent that defines its agent, with a
// throwaway install tag that no cluster's add-on has, so no add-on ever writes or archives the agent it makes:
//
//	ANTHROPIC_API_KEY=... DEFINE_ENVIRONMENT_ID=env_... DEFINE_MODEL=claude-haiku-4-5 ONLY=define go run .
//
// It refuses to start, before any call, unless all three are set. It makes one agent, runs one turn of it in the
// environment, makes two sessions, and archives all three, even when a check fails.
//
// The budget scenario, also run only when ONLY names it, needs the same three variables. It checks the calls the
// add-on makes for a ClaudeManagedAgent's turn limits (budget.go): it makes one agent and three sessions, runs one short
// turn in the first, then up to 5 longer ones (about 600 words each) while its list cost is under a cent, and up to 10
// short ones in the third, and archives them all, even when a check fails. With a small model such as Haiku the
// scenario spends a few cents of list cost, and the session that runs the longer turns has a budget of a dollar.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/dialect"
	"github.com/agentkourier/agent-kourier/internal/dialect/generic"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

func main() {
	url := os.Getenv("ADAPTER_URL")
	if url == "" {
		url = "http://127.0.0.1:8090/a2a"
	}
	only := os.Getenv("ONLY")
	c := newChecker(url, os.Getenv("ADAPTER_TOKEN"))
	failed := 0
	for _, s := range []struct {
		name string
		run  func(context.Context) error
		// explicit is set for a scenario that runs only when ONLY names it.
		explicit bool
	}{
		{"text", c.text, false},
		{"allowed", c.allowed, false},
		{"approve", c.approve, false},
		{"continuity", c.continuity, false},
		{"deny", c.deny, false},
		{"cancel", c.cancel, false},
		{"define", func(ctx context.Context) error { return runDefine(ctx, os.Getenv, nil) }, true},
		{"budget", func(ctx context.Context) error { return runBudget(ctx, os.Getenv, nil) }, true},
	} {
		if !selected(only, s.name, s.explicit) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		start := time.Now()
		err := s.run(ctx)
		cancel()
		if err != nil {
			failed++
			fmt.Printf("FAIL %-10s %6.1fs  %v\n", s.name, time.Since(start).Seconds(), err)
		} else {
			fmt.Printf("ok   %-10s %6.1fs\n", s.name, time.Since(start).Seconds())
		}
	}
	if failed > 0 {
		os.Exit(1)
	}
}

// selected reports whether the scenario name runs under ONLY, a comma-separated list of names: every scenario but an
// explicit one when ONLY is empty, and otherwise those it names.
func selected(only, name string, explicit bool) bool {
	named := strings.Contains(","+only+",", ","+name+",")
	return named || (only == "" && !explicit)
}

type checker struct {
	d     *generic.Dialect
	agent *agent.Agent
	// contextID carries the approve scenario's context into continuity.
	contextID string
	hostname  string
}

// newChecker drives the adapter at url with Agent Kourier's a2a dialect. A token is sent as a Binding's token is;
// with none, the dialect sends X-User-Id.
func newChecker(url, token string) *checker {
	d := generic.New(30 * time.Second)
	backend := &v1alpha1.AgentBackend{Spec: v1alpha1.AgentBackendSpec{Dialect: v1alpha1.DialectA2A, URL: url}}
	ref := v1alpha1.AgentRef{Name: "cma"}
	creds := dialect.Credentials{UserID: "livecheck"}
	if token != "" {
		creds = dialect.Credentials{Token: secret.New(token)}
	}
	source := func(ctx context.Context) (agent.Conn, error) {
		return d.Connect(ctx, backend, ref, creds)
	}
	return &checker{d: d, agent: agent.New(source, agent.Config{ParseInteraction: d.ParseInteraction})}
}

// result is what a send delivered to the handler.
type result struct {
	text    map[a2a.ArtifactID]string
	order   []a2a.ArtifactID
	calls   []agent.ToolCallEvent
	results []agent.ToolResultEvent
	final   *agent.FinalEvent
}

func (r *result) allText() string {
	var b strings.Builder
	for _, id := range r.order {
		b.WriteString(r.text[id])
		b.WriteString("\n")
	}
	return b.String()
}

func (c *checker) send(ctx context.Context, msg *a2a.Message, answer bool) (*result, error) {
	r := &result{text: map[a2a.ArtifactID]string{}}
	h := func(ev agent.Event) {
		switch e := ev.(type) {
		case agent.TextEvent:
			if _, ok := r.text[e.ArtifactID]; !ok {
				r.order = append(r.order, e.ArtifactID)
			}
			r.text[e.ArtifactID] = e.Text
		case agent.ToolCallEvent:
			r.calls = append(r.calls, e)
		case agent.ToolResultEvent:
			r.results = append(r.results, e)
		case agent.FinalEvent:
			r.final = &e
		}
	}
	var err error
	if answer {
		err = c.agent.Answer(ctx, msg, h)
	} else {
		err = c.agent.Send(ctx, msg, h)
	}
	if err != nil {
		return r, err
	}
	if r.final == nil || r.final.Task == nil {
		return r, errors.New("no final event")
	}
	return r, nil
}

func userMessage(contextID, text string) *a2a.Message {
	m := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
	m.ContextID = contextID
	return m
}

func want(state a2a.TaskState, r *result) error {
	if got := r.final.Task.Status.State; got != state {
		return fmt.Errorf("task state %s, want %s; text: %q", got, state, r.allText())
	}
	return nil
}

func (c *checker) text(ctx context.Context) error {
	r, err := c.send(ctx, userMessage("", "Reply with exactly the word pong and nothing else. Do not use any tools."), false)
	if err != nil {
		return err
	}
	if err := want(a2a.TaskStateCompleted, r); err != nil {
		return err
	}
	if !strings.Contains(strings.ToLower(r.allText()), "pong") {
		return fmt.Errorf("text %q has no pong", r.allText())
	}
	return nil
}

// allowed runs a tool the agent may use without asking: on a self-hosted environment it runs in the sandbox, the
// session idles on it until the worker posts the result, and the turn must complete without a pause. What the tool
// finds does not matter (the worker may refuse paths outside its allowed ones); its call and result must both arrive.
func (c *checker) allowed(ctx context.Context) error {
	r, err := c.send(ctx, userMessage("", "Use the glob tool (not bash) once to list the files matching *, then say how many there are."), false)
	if err != nil {
		return err
	}
	if err := want(a2a.TaskStateCompleted, r); err != nil {
		return err
	}
	if len(r.calls) == 0 || len(r.results) == 0 {
		return fmt.Errorf("tool calls %d, results %d; want a call and its result", len(r.calls), len(r.results))
	}
	return nil
}

// pause sends text and returns the tool approval the turn paused on.
func (c *checker) pause(ctx context.Context, contextID, text string) (*result, *dialect.Interaction, error) {
	r, err := c.send(ctx, userMessage(contextID, text), false)
	if err != nil {
		return r, nil, err
	}
	if err := want(a2a.TaskStateInputRequired, r); err != nil {
		return r, nil, err
	}
	in, err := c.d.ParseInteraction(*r.final.Task)
	if err != nil {
		return r, nil, fmt.Errorf("agent Kourier cannot read the pause: %w", err)
	}
	if in == nil || in.Kind != dialect.ToolApproval || len(in.Tools) == 0 {
		return r, nil, fmt.Errorf("pause is not a tool approval: %+v", in)
	}
	if len(r.final.AwaitingApproval) == 0 {
		return r, nil, errors.New("final event names no calls awaiting approval")
	}
	return r, in, nil
}

func (c *checker) decide(ctx context.Context, in *dialect.Interaction, approved bool, reason string) (*result, error) {
	ans := dialect.Answer{}
	for _, t := range in.Tools {
		ans.Decisions = append(ans.Decisions, dialect.Decision{ToolID: t.ID, Approved: approved, Reason: reason})
	}
	msg, err := c.d.BuildResponse(*in, ans)
	if err != nil {
		return nil, fmt.Errorf("agent Kourier cannot build the answer: %w", err)
	}
	return c.send(ctx, &msg, true)
}

func (c *checker) approve(ctx context.Context) error {
	r, in, err := c.pause(ctx, "", "Run the shell command `hostname` with your bash tool, then tell me its output in one line.")
	if err != nil {
		return err
	}
	if in.Tools[0].Name != "bash" {
		return fmt.Errorf("approval is for %q, want bash", in.Tools[0].Name)
	}
	c.contextID = r.final.Task.ContextID
	done, err := c.decide(ctx, in, true, "")
	if err != nil {
		return err
	}
	if err := want(a2a.TaskStateCompleted, done); err != nil {
		return err
	}
	if len(done.results) == 0 {
		return errors.New("no tool result after approval")
	}
	out := fmt.Sprint(done.results[0].Response)
	fmt.Printf("     tool result: %s\n", strings.TrimSpace(out))
	fmt.Printf("     reply: %s\n", strings.TrimSpace(done.allText()))
	c.hostname = strings.TrimSpace(done.allText())
	return nil
}

func (c *checker) continuity(ctx context.Context) error {
	if c.contextID == "" {
		return errors.New("needs the approve scenario first")
	}
	r, err := c.send(ctx, userMessage(c.contextID, "What was the output of the command you just ran? Answer from memory, without tools."), false)
	if err != nil {
		return err
	}
	if err := want(a2a.TaskStateCompleted, r); err != nil {
		return err
	}
	if len(r.calls) > 0 {
		return errors.New("the agent used a tool instead of remembering")
	}
	fmt.Printf("     reply: %s\n", strings.TrimSpace(r.allText()))
	return nil
}

func (c *checker) deny(ctx context.Context) error {
	_, in, err := c.pause(ctx, "", "Run the shell command `touch /workspace/denied-marker` with your bash tool.")
	if err != nil {
		return err
	}
	done, err := c.decide(ctx, in, false, "not allowed in this test")
	if err != nil {
		return err
	}
	if err := want(a2a.TaskStateCompleted, done); err != nil {
		return err
	}
	fmt.Printf("     reply: %s\n", strings.TrimSpace(done.allText()))
	return nil
}

func (c *checker) cancel(ctx context.Context) error {
	_, in, err := c.pause(ctx, "", "Run the shell command `sleep 240` with your bash tool, then say done.")
	if err != nil {
		return err
	}
	// Approve in the background, then cancel the running turn.
	go func() { _, _ = c.decide(context.WithoutCancel(ctx), in, true, "") }()
	time.Sleep(15 * time.Second)
	task, err := c.agent.CancelTask(ctx, in.TaskID)
	if err != nil {
		return fmt.Errorf("cancel: %w", err)
	}
	if task.Status.State != a2a.TaskStateCanceled {
		return fmt.Errorf("after cancel: state %s", task.Status.State)
	}
	return nil
}

// defineEnv are the variables the define scenario needs, each of which it refuses to start without.
var defineEnv = []string{"ANTHROPIC_API_KEY", "DEFINE_ENVIRONMENT_ID", "DEFINE_MODEL"}

// definer is the define scenario: the workspace's agents through the add-on's client, and sessions of the agent it makes.
type definer struct {
	client      anthropic.Client
	agents      *adapter.SDKAgents
	environment string
	model       string
	// install is the throwaway kourier_install tag of the agent: no cluster's CRD has it as its UID.
	install string
	// sessions are the sessions made, archived at the end.
	sessions []string
	// say prints one line of what the scenario found.
	say func(format string, args ...any)
}

// runDefine runs the define scenario with the variables getenv reads, refusing to start, before any call, unless every
// one of defineEnv is set. client is the Anthropic client to use; nil makes one from the environment, which reads
// ANTHROPIC_API_KEY (and ANTHROPIC_BASE_URL, when set). The key is never printed.
func runDefine(ctx context.Context, getenv func(string) string, client *anthropic.Client) error {
	d, err := newDefiner("define", getenv, client)
	if err != nil {
		return err
	}
	return d.run(ctx)
}

// newDefiner is the workspace of scenario, one of those that need defineEnv, as runDefine says.
func newDefiner(scenario string, getenv func(string) string, client *anthropic.Client) (*definer, error) {
	var missing []string
	for _, name := range defineEnv {
		if getenv(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the %s scenario needs %s; unset: %s", scenario, strings.Join(defineEnv, ", "), strings.Join(missing, ", "))
	}
	if client == nil {
		c := anthropic.NewClient()
		client = &c
	}
	tag := make([]byte, 8)
	if _, err := rand.Read(tag); err != nil {
		return nil, fmt.Errorf("make the install tag: %w", err)
	}
	return &definer{client: *client, agents: &adapter.SDKAgents{Client: *client}, environment: getenv("DEFINE_ENVIRONMENT_ID"),
		model: getenv("DEFINE_MODEL"), install: "livecheck-" + hex.EncodeToString(tag),
		say: func(format string, args ...any) { fmt.Printf("     "+format+"\n", args...) }}, nil
}

// run makes an agent tagged with d's install, and checks, in order: the listing shows it with its tags; a turn of a
// session of it completes, and the session runs its first version; an update that changes the definition makes a new
// version, and one that changes nothing makes none; the first session keeps its version, and a new one gets the new
// version; an update without model.effort keeps the effort set before (or the workspace refuses an effort for the
// model, which is said and not failed); and once archived, the agent is not listed and refuses an update. The agent and
// the sessions are archived at the end whatever happened.
func (d *definer) run(ctx context.Context) (err error) {
	def := agents.Definition{
		Name:    "Agent Kourier livecheck " + d.install,
		Model:   agents.Model{ID: d.model},
		System:  "Reply with exactly the word pong and nothing else. Do not use any tools.",
		Owner:   "livecheck/define/" + d.install,
		Install: d.install,
	}
	made, err := d.agents.Create(ctx, def)
	if err != nil {
		return fmt.Errorf("create the agent: %w", err)
	}
	archived := false
	defer func() { err = errors.Join(err, d.cleanup(ctx, made.ID, archived)) }()
	d.say("made agent %s, version %d, install tag %s", made.ID, made.Version, d.install)

	if err := d.listed(ctx, made.ID, def, true); err != nil {
		return err
	}
	first, reply, err := d.turn(ctx, made.ID, "Say pong.")
	if err != nil {
		return err
	}
	d.say("turn in session %s: %q", first, reply)
	if err := d.sessionVersion(ctx, first, made.Version, "the first session, before any update"); err != nil {
		return err
	}

	def.System = "Reply with exactly the word ping and nothing else. Do not use any tools."
	changed, err := d.agents.Update(ctx, made.ID, def)
	switch {
	case err != nil:
		return fmt.Errorf("update the system prompt: %w", err)
	case changed.Version <= made.Version:
		return fmt.Errorf("an update that changes the system prompt left the version at %d (was %d)", changed.Version, made.Version)
	}
	d.say("a changed system prompt made version %d", changed.Version)
	same, err := d.agents.Update(ctx, made.ID, def)
	switch {
	case err != nil:
		return fmt.Errorf("update with the same definition: %w", err)
	case same.Version != changed.Version:
		return fmt.Errorf("an update that changes nothing made version %d (was %d): the add-on's resync would make a version every 5 minutes", same.Version, changed.Version)
	}
	d.say("the same definition again kept version %d", same.Version)

	if err := d.sessionVersion(ctx, first, made.Version, "the first session, after the update"); err != nil {
		return err
	}
	second, err := d.session(ctx, made.ID)
	if err != nil {
		return err
	}
	if err := d.sessionVersion(ctx, second, changed.Version, "a session made after the update"); err != nil {
		return err
	}
	if err := d.effort(ctx, made.ID, def); err != nil {
		return err
	}

	if err := d.agents.Archive(ctx, made.ID); err != nil {
		return fmt.Errorf("archive the agent: %w", err)
	}
	archived = true
	if err := d.listed(ctx, made.ID, def, false); err != nil {
		return err
	}
	_, err = d.agents.Update(ctx, made.ID, def)
	var wsErr *agents.WorkspaceError
	switch {
	case err == nil:
		return errors.New("the workspace took an update of the archived agent, want a refusal")
	case !errors.As(err, &wsErr) || !wsErr.Refused:
		return fmt.Errorf("an update of the archived agent failed otherwise than refused: %w", err)
	}
	d.say("archived; the workspace refuses its update (HTTP %d)", wsErr.Status)
	return nil
}

// cleanup archives the sessions d made and, unless archived is set, agent, whatever happened to ctx.
func (d *definer) cleanup(ctx context.Context, agent string, archived bool) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var err error
	sessions := &adapter.SDK{Client: d.client}
	for _, id := range d.sessions {
		if aerr := sessions.Archive(cleanup, id); aerr != nil {
			err = errors.Join(err, fmt.Errorf("archive session %s: %w", id, aerr))
		}
	}
	if !archived {
		if aerr := d.agents.Archive(cleanup, agent); aerr != nil {
			err = errors.Join(err, fmt.Errorf("archive agent %s: %w", agent, aerr))
		}
	}
	return err
}

// listed checks whether the workspace's listing, which leaves the archived out, has agent id with def's tags.
func (d *definer) listed(ctx context.Context, id string, def agents.Definition, want bool) error {
	list, err := d.agents.List(ctx)
	if err != nil {
		return fmt.Errorf("list the agents: %w", err)
	}
	for _, wa := range list {
		if wa.ID != id {
			continue
		}
		if !want {
			return fmt.Errorf("the listing still has the archived agent %s", id)
		}
		if wa.Owner != def.Owner || wa.Install != def.Install {
			return fmt.Errorf("the listing has agent %s with the tags %q and %q, want %q and %q", id, wa.Owner, wa.Install, def.Owner, def.Install)
		}
		return nil
	}
	if want {
		return fmt.Errorf("the listing (%d agents) does not have agent %s", len(list), id)
	}
	return nil
}

// session makes a session of agent in d's environment, as the add-on does, and keeps it to archive.
func (d *definer) session(ctx context.Context, agent string) (string, error) {
	return d.budgeted(ctx, agent, nil)
}

// budgeted makes a session of agent in d's environment with budget, in US cents (nil for none), as the add-on does,
// and keeps it to archive.
func (d *definer) budgeted(ctx context.Context, agent string, budget *int64) (string, error) {
	s := &adapter.SDK{Client: d.client, AgentID: agent, EnvironmentID: d.environment}
	id, err := s.CreateSession(ctx, "Agent Kourier livecheck "+d.install, map[string]string{"livecheck": d.install}, budget)
	if err != nil {
		return "", fmt.Errorf("create a session: %w", err)
	}
	d.sessions = append(d.sessions, id)
	return id, nil
}

// turn runs one turn of a new session of agent: it opens the event stream first, as the add-on does, sends text, and
// waits for the session to idle with end_turn. It returns the session and the agent's text.
func (d *definer) turn(ctx context.Context, agent, text string) (string, string, error) {
	id, err := d.session(ctx, agent)
	if err != nil {
		return "", "", err
	}
	stop, reply, err := d.turnIn(ctx, id, text)
	switch {
	case err != nil:
		return id, "", err
	case stop != "end_turn":
		return id, "", fmt.Errorf("the session idled with %s, want end_turn", stop)
	case reply == "":
		return id, "", errors.New("the turn ended with no text")
	}
	return id, reply, nil
}

// turnIn runs one turn of session id: it opens the event stream first, as the add-on does, sends text, and waits for
// the session to idle. It returns the idle's stop reason and the agent's text.
func (d *definer) turnIn(ctx context.Context, id, text string) (string, string, error) {
	s := &adapter.SDK{Client: d.client}
	stream, err := s.Stream(ctx, id)
	if err != nil {
		return "", "", fmt.Errorf("open the session's events: %w", err)
	}
	defer func() { _ = stream.Close() }()
	if err := s.Send(ctx, id, adapter.Outbound{Message: &text}); err != nil {
		return "", "", fmt.Errorf("send the message: %w", err)
	}
	var reply strings.Builder
	for stream.Next() {
		ev := stream.Current()
		switch ev.Type {
		case "agent.message":
			for _, c := range ev.Content {
				reply.WriteString(c.Text)
			}
		case "session.status_idle":
			stop := "no stop reason"
			if ev.StopReason != nil {
				stop = ev.StopReason.Type
			}
			return stop, strings.TrimSpace(reply.String()), nil
		case "session.status_terminated":
			return "", "", errors.New("the session terminated")
		}
	}
	return "", "", fmt.Errorf("the event stream ended before the turn did: %w", stream.Err())
}

// sessionVersion checks that session runs version want of its agent.
func (d *definer) sessionVersion(ctx context.Context, session string, want int64, what string) error {
	got, err := d.client.Beta.Sessions.Get(ctx, session, anthropic.BetaSessionGetParams{})
	if err != nil {
		return fmt.Errorf("get session %s: %w", session, err)
	}
	if got.Agent.Version != want {
		return fmt.Errorf("%s runs version %d of the agent, want %d", what, got.Agent.Version, want)
	}
	d.say("%s runs version %d", what, want)
	return nil
}

// effort checks the documented limit that an effort, once set, cannot be cleared: it writes def with effort low, then
// def without one, and checks the agent still has low. A workspace that refuses low for d's model is said, not failed.
func (d *definer) effort(ctx context.Context, id string, def agents.Definition) error {
	low := def
	low.Model.Effort = "low"
	if _, err := d.agents.Update(ctx, id, low); err != nil {
		var wsErr *agents.WorkspaceError
		if errors.As(err, &wsErr) && wsErr.Refused {
			d.say("effort not checked: the workspace refused effort low for this model (HTTP %d)", wsErr.Status)
			return nil
		}
		return fmt.Errorf("update with effort low: %w", err)
	}
	if _, err := d.agents.Update(ctx, id, def); err != nil {
		return fmt.Errorf("update without effort: %w", err)
	}
	got, err := d.client.Beta.Agents.Get(ctx, id, anthropic.BetaAgentGetParams{})
	if err != nil {
		return fmt.Errorf("get the agent: %w", err)
	}
	if got.Model.Effort.Type != "low" {
		return fmt.Errorf("an update without effort left effort %q, want low: the documented limit no longer holds", got.Model.Effort.Type)
	}
	d.say("an update without effort kept effort low, as documented")
	return nil
}
