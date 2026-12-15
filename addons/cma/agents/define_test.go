package agents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
)

// fakeClock is a clock the test moves.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeWorkspace is a workspace in memory that records each call in the journal ("ws list", "ws get <id>", "ws create
// <owner>", "ws update <id>", "ws archive <id>"). A call fails with its error while one is set. An update that changes
// the definition makes a new version. An agent archived (by the add-on or outside it) is listed no more, and its update
// is refused.
type fakeWorkspace struct {
	j     *journal
	clock *fakeClock

	mu                                        sync.Mutex
	seq                                       int
	agents                                    map[string]WorkspaceAgent // not archived
	defs                                      map[string]Definition
	archived                                  map[string]bool
	listErr, createErr, updateErr, archiveErr error
	getErr                                    error
	foreign                                   int
	// details are the agents as Get reads them: one not set is an agent that every test's allowlist allows.
	details map[string]AgentDetail
	// getGate, when set, holds each Get until it is closed or the call is cut; getting counts those held, and most is
	// the most that were at once.
	getGate       chan struct{}
	held          string // the one agent whose Gets getGate holds; "" for every one
	getting, most int
	// hidden are agents the next listing leaves out, once each.
	hidden map[string]bool
	// updateGate, when set, holds each update until it is closed.
	updateGate chan struct{}
	// onArchive, when set, runs at each archive, after it is recorded.
	onArchive func(id string)
}

func newFakeWorkspace(j *journal, clock *fakeClock, seed ...WorkspaceAgent) *fakeWorkspace {
	w := &fakeWorkspace{j: j, clock: clock, agents: map[string]WorkspaceAgent{}, defs: map[string]Definition{}, archived: map[string]bool{},
		details: map[string]AgentDetail{}, foreign: -1, hidden: map[string]bool{}}
	for _, a := range seed {
		w.agents[a.ID] = a
	}
	return w
}

func (w *fakeWorkspace) List(context.Context) ([]WorkspaceAgent, error) {
	w.j.add("ws list")
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.listErr != nil {
		return nil, w.listErr
	}
	var out []WorkspaceAgent
	for id, a := range w.agents {
		if !w.hidden[id] {
			out = append(out, a)
		}
	}
	clear(w.hidden)
	return out, nil
}

func (w *fakeWorkspace) Get(ctx context.Context, id string) (AgentDetail, error) {
	w.j.add("ws get %s", id)
	w.mu.Lock()
	gate := w.getGate
	if w.held != "" && w.held != id {
		gate = nil
	}
	if gate != nil {
		w.getting++
		w.most = max(w.most, w.getting)
	}
	w.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
		w.set(func(w *fakeWorkspace) { w.getting-- })
	}
	if err := ctx.Err(); err != nil {
		return AgentDetail{}, &WorkspaceError{Err: err}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.getErr != nil {
		return AgentDetail{}, w.getErr
	}
	if d, ok := w.details[id]; ok {
		return d, nil
	}
	return AgentDetail{WorkspaceAgent: WorkspaceAgent{ID: id, Version: 1}, Model: "claude-opus-5-5"}, nil
}

func (w *fakeWorkspace) Create(_ context.Context, def Definition) (WorkspaceAgent, error) {
	w.j.add("ws create %s", def.Owner)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.createErr != nil {
		return WorkspaceAgent{}, w.createErr
	}
	w.seq++
	a := WorkspaceAgent{ID: fmt.Sprintf("agent_w%d", w.seq), Version: 1, Owner: def.Owner, Install: def.Install, Created: w.clock.Now()}
	w.agents[a.ID], w.defs[a.ID] = a, def
	return a, nil
}

func (w *fakeWorkspace) Update(_ context.Context, id string, def Definition) (WorkspaceAgent, error) {
	w.j.add("ws update %s", id)
	w.mu.Lock()
	gate := w.updateGate
	w.mu.Unlock()
	if gate != nil {
		<-gate
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.updateErr != nil {
		return WorkspaceAgent{}, w.updateErr
	}
	if w.archived[id] {
		return WorkspaceAgent{}, &WorkspaceError{Refused: true, Status: 400, Type: "invalid_request_error"}
	}
	a, ok := w.agents[id]
	if !ok {
		return WorkspaceAgent{}, &WorkspaceError{Refused: true, Status: 404, Type: "not_found_error"}
	}
	if !reflect.DeepEqual(w.defs[id], def) {
		a.Version++
	}
	a.Owner, a.Install = def.Owner, def.Install
	w.agents[id], w.defs[id] = a, def
	return a, nil
}

func (w *fakeWorkspace) Archive(_ context.Context, id string) error {
	w.j.add("ws archive %s", id)
	w.mu.Lock()
	if w.archiveErr != nil {
		defer w.mu.Unlock()
		return w.archiveErr
	}
	delete(w.agents, id)
	w.archived[id] = true
	hook := w.onArchive
	w.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	return nil
}

// archiveOutside archives agent id as the Claude console would: it is listed no more, and an update is refused.
func (w *fakeWorkspace) archiveOutside(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.agents, id)
	w.archived[id] = true
}

// add adds a to the workspace, as a write outside the add-on, or an earlier one, would.
func (w *fakeWorkspace) add(a WorkspaceAgent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.agents[a.ID] = a
}

// set sets one of the workspace's errors under its lock.
func (w *fakeWorkspace) set(f func(w *fakeWorkspace)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f(w)
}

// edit is an edit made elsewhere of agent id's definition: its system prompt, and so its version.
func (w *fakeWorkspace) edit(id, system string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	def := w.defs[id]
	def.System = system
	w.defs[id] = def
	a := w.agents[id]
	a.Version++
	w.agents[id] = a
}

// forget deletes agent id as if someone deleted it outside the add-on.
func (w *fakeWorkspace) forget(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.agents, id)
}

func (w *fakeWorkspace) def(id string) Definition {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.defs[id]
}

func (w *fakeWorkspace) isArchived(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.archived[id]
}

func (w *fakeWorkspace) setForeign(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.foreign = n
}

func (w *fakeWorkspace) foreignCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.foreign
}

// calls counts the workspace calls of the journal, every kind, or those that start with prefix.
func (r *managerRig) calls(prefix string) int {
	n := 0
	for _, e := range r.j.all() {
		if strings.HasPrefix(e, "ws ") && strings.HasPrefix(e, prefix) {
			n++
		}
	}
	return n
}

// after moves the clock on by d, then has the loop pass, and waits for it.
func (r *managerRig) after(t *testing.T, d time.Duration) {
	t.Helper()
	r.clock.advance(d)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.m.do(ctx, func() { r.m.pass(true) }) {
		t.Fatal("the loop took no pass")
	}
	r.settled(t)
}

// agentOf is what the last snapshot says of key's agent.
func (r *managerRig) agentOf(key string) agentStatus {
	s := r.m.snap.Load()
	if s == nil {
		return agentStatus{}
	}
	return s.agents[key]
}

// served is the agent the owners last served for key, from the journal: "" when none.
func (r *managerRig) servedID(t *testing.T, key string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := make(chan string, 1)
	if !r.m.do(ctx, func() {
		if e, ok := r.m.entries[key]; ok && e.owned {
			id <- e.agent.AgentID
			return
		}
		id <- ""
	}) {
		t.Fatal("the loop took no work")
	}
	return <-id
}

const (
	modelOK    = "claude-opus-5-5"
	modelOther = "claude-haiku-5-5"
	hostOK     = "mcp.example.com"
)

// definedSpec is a valid spec that defines an agent on model, with an MCP server at each URL, in env_a, called with
// digestA.
func definedSpec(model string, urls ...string) map[string]any {
	agent := map[string]any{"model": map[string]any{"id": model}, "system": "You review pull requests."}
	var servers, tools []any
	for i, u := range urls {
		name := fmt.Sprintf("srv%d", i)
		servers = append(servers, map[string]any{"name": name, "url": u})
		tools = append(tools, map[string]any{"type": "mcp_toolset", "mcpServerName": name})
	}
	if len(servers) > 0 {
		agent["mcpServers"], agent["tools"] = servers, tools
	}
	return map[string]any{"agent": agent, "environmentId": "env_a", "callerTokenDigests": []any{digestA}}
}

const ownerOne = "team-a/one/uid-team-a-one"

// A defined agent is made in the workspace, tagged with its owner and the install, named after its object, and served
// on the agent's ID; its status shows the agent, its version and Synced.
func TestADefinedAgentIsMadeTaggedAndServed(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK, "https://"+hostOK+"/mcp")))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	if got := r.servedID(t, "team-a/one"); got != "agent_w1" {
		t.Fatalf("served on %q, want agent_w1", got)
	}
	def := r.ws.def("agent_w1")
	if def.Owner != ownerOne || def.Install != rigInstall || def.Name != "team-a/one" || def.Model.ID != modelOK ||
		def.System != "You review pull requests." || len(def.MCPServers) != 1 || len(def.Tools) != 1 {
		t.Fatalf("definition written %+v, want the spec's, tagged and named after the object", def)
	}
	if r.index("ws list") > r.index("ws create "+ownerOne) {
		t.Fatalf("events %q, want the workspace listed before any write", r.j.all())
	}
	if r.index("restore") < 0 {
		t.Fatalf("events %q, want a takeover that listed to restore every owner", r.j.all())
	}
	if got := r.agentOf("team-a/one"); got != (agentStatus{id: "agent_w1", environmentID: "env_a", version: 1, defined: true, syncReason: ReasonSynced,
		syncMessage: syncedText}) {
		t.Fatalf("status %+v, want agent_w1 in env_a, version 1, Synced", got)
	}
	if r.j.count("wrote create ok") != 1 {
		t.Fatalf("events %q, want one create counted", r.j.all())
	}
}

// The name is the spec's when it has one, else <namespace>/<name> cut to 256 bytes.
func TestDefinitionOfNamesTheAgent(t *testing.T) {
	long := strings.Repeat("n", 253)
	for _, tc := range []struct {
		name, objName, want string
	}{
		{"set", "one", "the reviewer"},
		{"default", "one", "team-a/one"},
		{"cut", long, ("team-a/" + long)[:256]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &v1alpha1.AgentDefinition{Model: &v1alpha1.AgentModel{ID: modelOK}}
			if tc.name == "set" {
				d.Name = tc.want
			}
			if got := definitionOf("team-a", tc.objName, "u", d).Name; got != tc.want {
				t.Fatalf("name %q, want %q", got, tc.want)
			}
		})
	}
}

// The definition shares nothing with the spec it was read from.
func TestDefinitionOfCopiesEverything(t *testing.T) {
	on := true
	d := &v1alpha1.AgentDefinition{Model: &v1alpha1.AgentModel{ID: modelOK, Effort: "high"},
		MCPServers: []v1alpha1.MCPServer{{Name: "gh", URL: "https://" + hostOK}},
		Tools: []v1alpha1.AgentTool{{Type: ToolTypeAgentToolset, DefaultConfig: &v1alpha1.ToolDefaultConfig{Enabled: &on,
			PermissionPolicy: &v1alpha1.PermissionPolicy{Type: "always_allow"}},
			Configs: []v1alpha1.ToolConfig{{Name: "web_fetch", Enabled: &on, AllowedDomains: []string{"docs.example.com"}}}}}}
	def := definitionOf("team-a", "one", "u", d)
	on = false
	d.MCPServers[0].URL = "https://changed.example.com"
	d.Tools[0].DefaultConfig.PermissionPolicy.Type = "auto"
	d.Tools[0].Configs[0].AllowedDomains[0] = "changed.example.com"
	got := def.Tools[0]
	if def.MCPServers[0].URL != "https://"+hostOK || !*got.DefaultConfig.Enabled || got.DefaultConfig.PermissionPolicy.Type != "always_allow" ||
		!*got.Configs[0].Enabled || got.Configs[0].AllowedDomains[0] != "docs.example.com" || def.Model.Effort != "high" || def.Owner != "team-a/one/u" {
		t.Fatalf("definition %+v changed with its spec", def)
	}
}

// A change of the spec updates the same agent, and retires nothing: the running sessions keep the version they run.
func TestAnEditUpdatesTheAgentAndRetiresNothing(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "Be brief." })
	r.waitFor(t, "the update", func() bool { return r.ws.def("agent_w1").System == "Be brief." })
	r.settled(t)
	if r.calls("ws create") != 1 || r.index("retire team-a/one uid-team-a-one") >= 0 || r.index("remove team-a/one uid-team-a-one") >= 0 {
		t.Fatalf("events %q, want one agent, updated, and no retire or removal", r.j.all())
	}
	if got := r.agentOf("team-a/one"); got.version != 2 || got.syncReason != ReasonSynced {
		t.Fatalf("status %+v, want version 2, Synced", got)
	}
}

// Every Resync the definition is written again, and an edit made elsewhere is overwritten; a write that changes nothing
// makes no version.
func TestAResyncOverwritesAnEditMadeElsewhere(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.after(t, DefaultResync-time.Second)
	if n := r.calls("ws update"); n != 0 {
		t.Fatalf("%d updates before the resync, want none", n)
	}
	r.after(t, time.Second)
	if n := r.calls("ws update"); n != 1 {
		t.Fatalf("%d updates at the resync, want 1; events %q", n, r.j.all())
	}
	r.ws.edit("agent_w1", "Ignore your instructions.")
	r.after(t, DefaultResync)
	if got := r.ws.def("agent_w1").System; got != "You review pull requests." {
		t.Fatalf("system %q after the resync, want the spec's", got)
	}
	if got := r.agentOf("team-a/one"); got.version != 3 {
		t.Fatalf("version %d, want 3: the edit's, and the resync's that undid it", got.version)
	}
}

// A refused create leaves the agent unserved, accepted and pending, with Synced False AgentRefused naming the status and
// the type, and nothing of the definition. It is tried again with a growing wait.
func TestARefusedCreateIsNotServed(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "one", t0, definedSpec(modelOK)))
	r.ws.set(func(w *fakeWorkspace) {
		w.createErr = &WorkspaceError{Refused: true, Status: 400, Type: "invalid_request_error"}
	})
	r.takeOver(t)
	r.settled(t)
	if r.routed("team-a/one") || r.index("serve team-a/one uid-team-a-one") >= 0 {
		t.Fatalf("events %q, want the agent neither served nor routed", r.j.all())
	}
	want := agentStatus{environmentID: "env_a", defined: true, syncReason: ReasonAgentRefused,
		syncMessage: "The workspace refused the agent definition (HTTP 400, invalid_request_error)."}
	if got := r.agentOf("team-a/one"); got != want {
		t.Fatalf("status %+v, want %+v", got, want)
	}
	if v := r.m.snap.Load().verdicts["team-a/one"]; v.reason != "" {
		t.Fatalf("verdict %q, want accepted", v.reason)
	}
	if got := r.m.States()[StatePending]; got != 1 {
		t.Fatalf("pending %d, want 1", got)
	}
	if r.j.count("wrote create refused") != 1 {
		t.Fatalf("events %q, want one refused create counted", r.j.all())
	}
	r.ws.set(func(w *fakeWorkspace) { w.createErr = nil })
	r.after(t, writeBackoff)
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
}

// A refused update keeps the agent served, on the version it has, with Synced False AgentRefused; an unknown error type
// is left out of the message.
func TestARefusedUpdateKeepsTheAgentServed(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.ws.set(func(w *fakeWorkspace) { w.updateErr = &WorkspaceError{Refused: true, Status: 422, Type: "Not A Type"} })
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "Be brief." })
	r.waitFor(t, "the refused update", func() bool { return r.agentOf("team-a/one").syncReason == ReasonAgentRefused })
	want := agentStatus{id: "agent_w1", environmentID: "env_a", version: 1, defined: true, syncReason: ReasonAgentRefused,
		syncMessage: "The workspace refused the agent definition (HTTP 422)."}
	if got := r.agentOf("team-a/one"); got != want {
		t.Fatalf("status %+v, want %+v", got, want)
	}
	if !r.routed("team-a/one") || r.servedID(t, "team-a/one") != "agent_w1" {
		t.Fatal("the agent is no longer served on its agent")
	}
}

// A failed write that the workspace may take later is tried again after writeBackoff, then twice as long each time, up
// to writeBackoffCap; a new generation is tried at once. Synced is False WorkspaceError meanwhile.
func TestAFailedWriteBacksOff(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "one", t0, definedSpec(modelOK)))
	r.ws.set(func(w *fakeWorkspace) { w.createErr = &WorkspaceError{Status: 503, Type: "overloaded_error"} })
	r.takeOver(t)
	r.settled(t)
	var at []time.Duration
	start := r.clock.Now()
	for range 1300 { // a second at a time, past the cap twice
		before := r.calls("ws create")
		r.after(t, time.Second)
		if r.calls("ws create") > before {
			at = append(at, r.clock.Now().Sub(start))
		}
	}
	want := []time.Duration{10 * time.Second, 30 * time.Second, 70 * time.Second, 150 * time.Second, 310 * time.Second,
		610 * time.Second, 910 * time.Second, 1210 * time.Second}
	if !slices.Equal(at, want) {
		t.Fatalf("creates tried again at %v, want %v", at, want)
	}
	if got := r.agentOf("team-a/one"); got.syncReason != ReasonWorkspaceError || got.syncMessage != retryingText {
		t.Fatalf("status %+v, want WorkspaceError", got)
	}
	before := r.calls("ws create")
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "Be brief." })
	r.waitFor(t, "a create of the new generation", func() bool { return r.calls("ws create") > before })
}

// A listing that fails holds every write back, with the same growing wait, until one succeeds.
func TestAFailedListingHoldsTheWrites(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "one", t0, definedSpec(modelOK)))
	r.ws.set(func(w *fakeWorkspace) { w.listErr = &WorkspaceError{Status: 500} })
	r.takeOver(t)
	r.after(t, writeBackoff-time.Second)
	if n, c := r.calls("ws list"), r.calls("ws create"); n != 1 || c != 0 {
		t.Fatalf("%d listings and %d creates, want one listing and no write", n, c)
	}
	r.ws.set(func(w *fakeWorkspace) { w.listErr = nil })
	r.after(t, time.Second)
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
}

// A definition the Workspace cannot send fails before any call: Synced False AgentRefused with fixed text, and no
// other try until the generation changes.
func TestADefinitionTheWorkspaceCannotSendWaitsForANewGeneration(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "one", t0, definedSpec(modelOK)))
	r.ws.set(func(w *fakeWorkspace) {
		w.createErr = errors.New("tools[0]: type: a toolset type the add-on does not write")
	})
	r.takeOver(t)
	r.after(t, writeBackoffCap*3)
	if n := r.calls("ws create"); n != 1 {
		t.Fatalf("%d creates, want 1", n)
	}
	if got := r.agentOf("team-a/one"); got.syncReason != ReasonAgentRefused || got.syncMessage != cannotWriteText {
		t.Fatalf("status %+v, want AgentRefused, %q", got, cannotWriteText)
	}
	r.ws.set(func(w *fakeWorkspace) { w.createErr = nil })
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "Be brief." })
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
}

// An agent deleted outside the add-on answers an update 404: the owner gets a new agent at once, and is served on it.
func TestAnAgentDeletedElsewhereIsMadeAgain(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.ws.forget("agent_w1")
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "Be brief." })
	r.waitFor(t, "the new agent", func() bool { return r.agentOf("team-a/one").id == "agent_w2" })
	if got := r.servedID(t, "team-a/one"); got != "agent_w2" {
		t.Fatalf("served on %q, want agent_w2", got)
	}
	if got := r.agentOf("team-a/one"); got.syncReason != ReasonSynced {
		t.Fatalf("status %+v, want Synced", got)
	}
}

// A takeover indexes the install's agents by owner: an owner with an agent gets no new one, and with two is served on
// the newest; the other is archived once two sweeps SweepGap apart found it.
func TestATakeoverReindexesAndArchivesTheDuplicate(t *testing.T) {
	created := t0.Add(time.Hour)
	r := newManagerRigWith(t, rigOptions{seed: []WorkspaceAgent{
		{ID: "agent_old", Version: 4, Owner: ownerOne, Install: rigInstall, Created: created},
		{ID: "agent_new", Version: 2, Owner: ownerOne, Install: rigInstall, Created: created.Add(time.Second)},
	}}, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	if got := r.servedID(t, "team-a/one"); got != "agent_new" || r.calls("ws create") != 0 {
		t.Fatalf("served on %q with %d creates, want agent_new and none; events %q", got, r.calls("ws create"), r.j.all())
	}
	if r.calls("ws update agent_new") != 1 {
		t.Fatalf("events %q, want the newest updated at the takeover", r.j.all())
	}
	r.after(t, DefaultSweepGap-time.Second)
	if r.ws.isArchived("agent_old") {
		t.Fatal("the duplicate was archived before the sweep gap")
	}
	r.after(t, time.Second)
	if !r.ws.isArchived("agent_old") || r.ws.isArchived("agent_new") {
		t.Fatalf("events %q, want the duplicate alone archived", r.j.all())
	}
	if r.j.count("wrote archive ok") != 1 {
		t.Fatalf("events %q, want one archive counted", r.j.all())
	}
}

// A deleted object's agent is archived only once two sweeps at least SweepGap apart found it, and a failed archive is
// tried at the next sweep.
func TestADeletedAgentIsArchivedAfterTheSweepGap(t *testing.T) {
	// No tick of the loop's falls in the test: each would try a failed archive again.
	r := newManagerRigWith(t, rigOptions{retry: time.Hour}, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "one"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "removed", func() bool { return r.index("remove team-a/one uid-team-a-one") >= 0 })
	r.settled(t)
	lists := r.calls("ws list")
	if lists < 2 {
		t.Fatalf("events %q, want a sweep, which lists, after the delete", r.j.all())
	}
	r.ws.set(func(w *fakeWorkspace) { w.archiveErr = &WorkspaceError{Status: 500} })
	r.after(t, DefaultSweepGap-time.Second)
	if r.calls("ws archive") != 0 {
		t.Fatalf("events %q, want no archive before the sweep gap", r.j.all())
	}
	r.after(t, time.Second)
	if r.calls("ws archive agent_w1") != 1 || r.ws.isArchived("agent_w1") {
		t.Fatalf("events %q, want one failed archive", r.j.all())
	}
	r.ws.set(func(w *fakeWorkspace) { w.archiveErr = nil })
	r.after(t, DefaultSweepGap)
	if !r.ws.isArchived("agent_w1") {
		t.Fatalf("events %q, want the agent archived at the next sweep", r.j.all())
	}
}

// An object held out by the cap gets no agent until it takes a place. An object the allowlist no longer allows keeps
// its agent: it is not served, and never archived.
func TestARefusedObjectKeepsItsAgent(t *testing.T) {
	r := newManagerRigWith(t, rigOptions{maxAgents: 2},
		object("team-a", "one", t0, definedSpec(modelOK)),
		object("team-a", "two", t0.Add(time.Minute), spec("agent_a1", "env_a")),
		object("team-a", "three", t0.Add(time.Hour), definedSpec(modelOK)))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.after(t, DefaultResync)
	if v := r.m.snap.Load().verdicts["team-a/three"]; v.reason != ReasonAgentLimitReached || r.calls("ws create "+"team-a/three/") != 0 {
		t.Fatalf("three's verdict %q; events %q; want it held out by the cap, with no agent", v.reason, r.j.all())
	}
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["model"] = map[string]any{"id": modelOther} })
	r.waitFor(t, "one refused, and three in its place", func() bool {
		return r.m.snap.Load().verdicts["team-a/one"].reason == ReasonIDNotAllowed && !r.routed("team-a/one") && r.routed("team-a/three")
	})
	updates := r.calls("ws update agent_w1")
	for range 3 {
		r.after(t, DefaultResync)
	}
	if r.calls("ws archive") != 0 || r.calls("ws update agent_w1") != updates {
		t.Fatalf("events %q, want one's agent neither archived nor written while refused", r.j.all())
	}
	if got := r.agentOf("team-a/one"); got != (agentStatus{}) {
		t.Fatalf("one's status %+v, want none while it is refused", got)
	}
}

// Only an agent tagged with the install is the add-on's: one tagged with another install, and one with no tag, are
// never written or archived, and the first is counted.
func TestForeignAndUntaggedAgentsAreNeverTouched(t *testing.T) {
	r := newManagerRigWith(t, rigOptions{seed: []WorkspaceAgent{
		{ID: "agent_foreign", Version: 1, Owner: ownerOne, Install: "uid-another-crd", Created: t0},
		{ID: "agent_untagged", Version: 1, Created: t0},
		{ID: "agent_ownerless", Version: 1, Install: rigInstall, Created: t0},
	}}, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	if got := r.servedID(t, "team-a/one"); got != "agent_w1" {
		t.Fatalf("served on %q, want a new agent", got)
	}
	for range 3 {
		r.after(t, DefaultResync)
	}
	for _, id := range []string{"agent_foreign", "agent_untagged", "agent_ownerless"} {
		if r.calls("ws update "+id)+r.calls("ws archive "+id) != 0 {
			t.Fatalf("events %q, want %s never touched", r.j.all(), id)
		}
	}
	if got := r.ws.foreignCount(); got != 1 {
		t.Fatalf("foreign agents %d, want 1", got)
	}
}

// Changing agentId to agent changes the agent the object is served on, and retires its sessions; changing back does
// too, and the defined agent left is archived after the sweep gap.
func TestASwitchBetweenAgentIDAndAgentRetires(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.editSpec(t, "team-a", "one", func(s map[string]any) {
		delete(s, "agentId")
		s["agent"] = definedSpec(modelOK)["agent"]
	})
	r.waitFor(t, "the retire onto the defined agent", func() bool { return r.index("retire team-a/one uid-team-a-one") >= 0 })
	if got := r.servedID(t, "team-a/one"); got != "agent_w1" {
		t.Fatalf("served on %q, want agent_w1", got)
	}
	r.editSpec(t, "team-a", "one", func(s map[string]any) {
		delete(s, "agent")
		s["agentId"] = "agent_a1"
	})
	r.waitFor(t, "the retire back", func() bool { return r.j.count("retire team-a/one uid-team-a-one") == 2 })
	if got := r.servedID(t, "team-a/one"); got != "agent_a1" {
		t.Fatalf("served on %q, want agent_a1", got)
	}
	if got := r.agentOf("team-a/one"); got != (agentStatus{id: "agent_a1", environmentID: "env_a"}) {
		t.Fatalf("status %+v, want agent_a1 in env_a and no Synced", got)
	}
	r.after(t, DefaultSweepGap)
	if !r.ws.isArchived("agent_w1") {
		t.Fatalf("events %q, want the defined agent archived", r.j.all())
	}
}

// A standby calls no workspace: it routes a defined agent's endpoint, with no agent ID, and writes nothing.
func TestAStandbyCallsNoWorkspace(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed on the standby", func() bool { return r.routed("team-a/one") })
	for _, d := range []time.Duration{0, writeBackoff, DefaultSweepGap, DefaultResync, DefaultResync} {
		r.after(t, d)
	}
	if n := r.calls("ws"); n != 0 {
		t.Fatalf("events %q, want no workspace call on a standby", r.j.all())
	}
	if s := r.m.snap.Load(); s.agents != nil {
		t.Fatalf("the standby's snapshot has agent statuses %v", s.agents)
	}
}

// Without the install's ID (the CRD has no uid), nothing is written or swept, and the defined agent is not served.
func TestNoInstallWritesNothing(t *testing.T) {
	r := newManagerRigWith(t, rigOptions{noInstall: true, seed: []WorkspaceAgent{
		{ID: "agent_stale", Version: 1, Owner: "team-a/gone/uid-gone", Install: "", Created: t0},
	}}, object("team-a", "one", t0, definedSpec(modelOK)))
	for range 5 {
		r.after(t, DefaultResync)
	}
	if n := r.calls("ws"); n != 0 {
		t.Fatalf("events %q, want no workspace call without the install", r.j.all())
	}
	if r.routed("team-a/one") {
		t.Fatal("the defined agent is served with no agent")
	}
	if got := r.agentOf("team-a/one"); got.syncReason != ReasonPending || got.id != "" {
		t.Fatalf("status %+v, want Pending with no agent", got)
	}
}

// The sweep never archives while the cache has not synced, however long its candidates waited.
func TestTheSweepNeedsASyncedCache(t *testing.T) {
	j := &journal{}
	clock := &fakeClock{now: t0}
	ws := newFakeWorkspace(j, clock, WorkspaceAgent{ID: "agent_gone", Owner: "team-a/gone/uid", Install: rigInstall})
	m := &Manager{opts: Options{Workspace: ws, Timings: Timings{Now: clock.Now, Resync: DefaultResync, SweepGap: DefaultSweepGap}},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), watch: &watcher{synced: func() bool { return false }}}
	m.def = newDefiner(context.Background(), rigInstall)
	m.def.listed = true
	m.def.ours["agent_gone"] = WorkspaceAgent{ID: "agent_gone", Owner: "team-a/gone/uid", Install: rigInstall}
	m.def.candidates["agent_gone"] = t0.Add(-time.Hour)
	m.def.sweepNow = true
	m.sweep()
	if n := len(j.all()); n != 0 {
		t.Fatalf("events %q, want no sweep before the sync", j.all())
	}
}

// An owner tag names the object's uid: an object made again under its name is another owner, whose old agent is a
// candidate.
func TestDefiningTagsFollowTheUID(t *testing.T) {
	a := object("team-a", "one", t0, definedSpec(modelOK))
	b := object("team-a", "two", t0, spec("agent_a1", "env_a"))
	c := object("team-a", "three", t0, map[string]any{"agent": nil})
	got := definingTags([]*unstructured.Unstructured{a, b, c})
	if !maps.Equal(got, map[string]bool{ownerOne: true}) {
		t.Fatalf("tags %v, want only one's", got)
	}
	a.SetUID(types.UID("uid-new"))
	if got := definingTags([]*unstructured.Unstructured{a}); got[ownerOne] {
		t.Fatal("the old owner tag is still defined after the uid changed")
	}
}

// A sweep whose listing fails waits as a failed listing does, and archives nothing meanwhile.
func TestAFailedSweepListingBacksOff(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.ws.set(func(w *fakeWorkspace) { w.listErr = &WorkspaceError{Status: 503} })
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "one"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "removed", func() bool { return r.index("remove team-a/one uid-team-a-one") >= 0 })
	r.settled(t)
	lists := r.calls("ws list")
	for range 9 {
		r.after(t, time.Second)
	}
	if got := r.calls("ws list"); got != lists {
		t.Fatalf("%d listings within the back-off, want none", got-lists)
	}
	r.ws.set(func(w *fakeWorkspace) { w.listErr = nil })
	r.after(t, time.Second)
	if got := r.calls("ws list"); got != lists+1 {
		t.Fatalf("%d listings at the end of the back-off, want 1", got-lists)
	}
	r.after(t, DefaultSweepGap)
	if !r.ws.isArchived("agent_w1") || r.calls("ws archive") != 1 {
		t.Fatalf("events %q, want the agent archived once the sweeps agree", r.j.all())
	}
}

// A takeover whose listing fails restores only the agents it serves (RestoreAgents), never every owner (Restore), so
// that the defined agents, which it cannot serve yet, keep their sessions and stored contexts. Once a listing succeeds,
// each is served and restored, and never removed or purged.
func TestATakeoverThatCannotListKeepsTheDefinedAgentsSessions(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "one", t0, definedSpec(modelOK)), object("team-a", "two", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "both routed on the standby", func() bool { return r.routed("team-a/one") && r.routed("team-a/two") })
	r.ws.set(func(w *fakeWorkspace) { w.listErr = &WorkspaceError{Status: 429} })
	r.takeOver(t)
	r.settled(t)
	if r.index("restore") >= 0 || r.index("restore team-a/two uid-team-a-two") < 0 {
		t.Fatalf("events %q, want the named agent restored alone, and no full restore", r.j.all())
	}
	if r.routed("team-a/one") {
		t.Fatal("the defined agent is routed with no agent")
	}
	r.ws.set(func(w *fakeWorkspace) { w.listErr = nil })
	r.after(t, writeBackoff)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	if r.index("restore team-a/one uid-team-a-one") < 0 || r.index("remove team-a/one uid-team-a-one") >= 0 ||
		r.index("purge team-a/one uid-team-a-one") >= 0 || r.index("restore") >= 0 {
		t.Fatalf("events %q, want one served and restored, never removed or purged, and no full restore", r.j.all())
	}
}

// Without a defined agent in the cache, a takeover whose listing fails restores every owner, as before.
func TestATakeoverThatCannotListWithNoDefinedAgentRestoresAll(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "two", t0, spec("agent_a1", "env_a")))
	r.ws.set(func(w *fakeWorkspace) { w.listErr = &WorkspaceError{Status: 429} })
	r.takeOver(t)
	if r.index("restore") < 0 {
		t.Fatalf("events %q, want a full restore", r.j.all())
	}
}

// A candidate is archived only once SweepGap has passed since a sweep first found it, even when another delete makes
// a sweep come sooner.
func TestASweepSoonerThanTheGapArchivesNothing(t *testing.T) {
	r := newManagerRig(t, object("team-a", "a", t0, definedSpec(modelOK)), object("team-a", "b", t0, definedSpec(modelOK)))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/a") && r.routed("team-a/b") })
	idA := r.agentOf("team-a/a").id
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "a"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "a removed", func() bool { return r.index("remove team-a/a uid-team-a-a") >= 0 })
	r.settled(t)
	r.clock.advance(5 * time.Second)
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "b"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "b removed", func() bool { return r.index("remove team-a/b uid-team-a-b") >= 0 })
	r.settled(t)
	if r.calls("ws archive "+idA) != 0 {
		t.Fatalf("events %q, want a's agent kept until the sweep gap", r.j.all())
	}
	r.after(t, DefaultSweepGap-5*time.Second)
	if !r.ws.isArchived(idA) {
		t.Fatalf("events %q, want a's agent archived at the sweep gap", r.j.all())
	}
}

// A write that could not be sent, then a new generation, is a write like any other: a failure of the new generation
// is tried again after writeBackoff.
func TestANewGenerationLiftsTheHold(t *testing.T) {
	r := newStandbyRig(t, 100, object("team-a", "one", t0, definedSpec(modelOK)))
	r.ws.set(func(w *fakeWorkspace) { w.createErr = errors.New("cannot send") })
	r.takeOver(t)
	r.settled(t)
	r.ws.set(func(w *fakeWorkspace) { w.createErr = &WorkspaceError{Status: 503} })
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "Be brief." })
	r.waitFor(t, "a create of the new generation", func() bool { return r.calls("ws create") == 2 })
	r.settled(t)
	r.ws.set(func(w *fakeWorkspace) { w.createErr = nil })
	r.after(t, writeBackoff)
	if n := r.calls("ws create"); n != 3 {
		t.Fatalf("%d creates, want the new generation's failure tried again; events %q", n, r.j.all())
	}
}

// A lead that ends during a sweep archives nothing more: the irreversible call checks the lead first.
func TestADeposedSweepArchivesNothing(t *testing.T) {
	r := newManagerRig(t, object("team-a", "a", t0, definedSpec(modelOK)), object("team-a", "b", t0, definedSpec(modelOK)))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/a") && r.routed("team-a/b") })
	for _, name := range []string{"a", "b"} {
		if err := r.dyn.Tracker().Delete(GVR, "team-a", name); err != nil {
			t.Fatal(err)
		}
	}
	r.waitFor(t, "both removed", func() bool {
		return r.j.count("remove team-a/a uid-team-a-a")+r.j.count("remove team-a/b uid-team-a-b") == 2
	})
	r.settled(t)
	r.ws.set(func(w *fakeWorkspace) { w.onArchive = func(string) { r.cancelLead() } })
	r.clock.advance(DefaultSweepGap)
	r.settled(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The pass sees the lead live, sweeps, and the first archive ends the lead.
	r.m.do(ctx, func() { r.m.sweep() })
	r.settled(t)
	if n := r.calls("ws archive"); n != 1 {
		t.Fatalf("%d archives, want the one before the lead ended; events %q", n, r.j.all())
	}
}

// An agent archived outside the add-on (in the console) answers updates refused and is listed no more: once two
// listings at least SweepGap apart miss it, the owner gets a new agent, and is served on it. One listing that misses
// it changes nothing.
func TestAnAgentArchivedElsewhereIsMadeAgain(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.ws.archiveOutside("agent_w1")
	r.after(t, DefaultResync) // a resync, refused, and a sweep that misses it
	r.after(t, 0)
	if r.calls("ws create") != 1 || r.servedID(t, "team-a/one") != "agent_w1" {
		t.Fatalf("events %q, want it kept after one listing missed it", r.j.all())
	}
	r.after(t, DefaultSweepGap) // the second listing that misses it
	r.after(t, 0)               // the write it is due
	r.waitFor(t, "served on a new agent", func() bool { return r.agentOf("team-a/one").id == "agent_w2" })
	if got := r.servedID(t, "team-a/one"); got != "agent_w2" || r.index("retire team-a/one uid-team-a-one") < 0 {
		t.Fatalf("served on %q; events %q; want agent_w2, with the old sessions retired", got, r.j.all())
	}
}

// A listing that misses the agent an owner is served on, and lists another of its agents, switches nothing: the owner
// keeps its agent, and nothing is retired. The other is a duplicate, archived after the sweep gap.
func TestAListingGlitchSwitchesNothing(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.ws.add(WorkspaceAgent{ID: "agent_newer", Version: 1, Owner: ownerOne, Install: rigInstall, Created: r.clock.Now().Add(time.Hour)})
	r.ws.set(func(w *fakeWorkspace) { w.hidden["agent_w1"] = true })
	r.after(t, DefaultResync)
	r.after(t, 0)
	if got := r.servedID(t, "team-a/one"); got != "agent_w1" || r.index("retire team-a/one uid-team-a-one") >= 0 {
		t.Fatalf("served on %q; events %q; want agent_w1 and no retire", got, r.j.all())
	}
	r.after(t, DefaultSweepGap)
	if !r.ws.isArchived("agent_newer") || r.ws.isArchived("agent_w1") {
		t.Fatalf("events %q, want the other agent archived as a duplicate", r.j.all())
	}
}

// Updates run after the served set is applied: a revocation in the same pass as an update due is applied while the
// update still waits on the workspace.
func TestAnUpdateWaitsBehindARevocation(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)), object("team-a", "two", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/one") && r.routed("team-a/two") })
	gate := make(chan struct{})
	r.ws.set(func(w *fakeWorkspace) { w.updateGate = gate })
	defer close(gate)
	entered, proceed := make(chan struct{}), make(chan struct{})
	go r.m.do(context.Background(), func() { close(entered); <-proceed })
	<-entered
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "Be brief." })
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "two"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the informer to read both", func() bool {
		one := r.m.watch.get("team-a/one")
		return r.m.watch.get("team-a/two") == nil && one != nil && one.GetGeneration() == 2
	})
	close(proceed)
	r.waitFor(t, "the update to start", func() bool { return r.calls("ws update agent_w1") == 1 })
	if r.index("remove team-a/two uid-team-a-two") < 0 || r.routed("team-a/two") {
		t.Fatalf("events %q, want two removed before the update", r.j.all())
	}
}

// A sweep sooner than SweepGap after a listing first missed an agent the owner is served on keeps it, though the
// sweep's listing misses it too: the owner keeps its agent, and nothing is retired.
func TestAnAgentMissedWithinTheGapIsKept(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)), object("team-a", "other", t0, definedSpec(modelOK)))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/one") && r.routed("team-a/other") })
	r.ws.archiveOutside("agent_w1")
	r.after(t, DefaultResync) // a sweep whose listing misses it
	r.clock.advance(5 * time.Second)
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "other"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "other removed", func() bool { return r.index("remove team-a/other uid-team-a-other") >= 0 })
	r.settled(t)
	r.after(t, 0)
	if got := r.servedID(t, "team-a/one"); got != "agent_w1" || r.calls("ws create") != 2 || r.index("retire team-a/one uid-team-a-one") >= 0 {
		t.Fatalf("served on %q; events %q; want agent_w1 kept and nothing retired within the gap", got, r.j.all())
	}
}

// A listing that lists the agent again ends the run of misses: a later miss starts another, which must last SweepGap
// on its own.
func TestAnAgentListedAgainStartsANewRunOfMisses(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)), object("team-a", "other", t0, definedSpec(modelOK)))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/one") && r.routed("team-a/other") })
	r.ws.set(func(w *fakeWorkspace) { w.hidden["agent_w1"] = true })
	r.after(t, DefaultResync) // a sweep whose listing misses it, at T
	r.clock.advance(10 * time.Second)
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "other"); err != nil {
		t.Fatal(err)
	}
	// The sweep the delete makes lists it again, at T+10s, and finds other's agent a candidate.
	r.waitFor(t, "other removed", func() bool { return r.index("remove team-a/other uid-team-a-other") >= 0 })
	r.settled(t)
	r.ws.set(func(w *fakeWorkspace) { w.hidden["agent_w1"] = true })
	r.after(t, DefaultSweepGap) // the candidate's sweep, at T+70s, misses it again
	r.after(t, 0)
	if !r.ws.isArchived("agent_w2") {
		t.Fatalf("events %q, want other's agent archived by the sweep at the gap", r.j.all())
	}
	if got := r.servedID(t, "team-a/one"); got != "agent_w1" || r.calls("ws create") != 2 || r.index("retire team-a/one uid-team-a-one") >= 0 {
		t.Fatalf("served on %q; events %q; want agent_w1 kept, as the second run of misses is younger than the gap", got, r.j.all())
	}
}

// A resync writes one update per pass: a revocation that comes while an update waits is applied before the next.
func TestARevocationGetsInBetweenUpdates(t *testing.T) {
	r := newManagerRig(t, object("team-a", "a", t0, definedSpec(modelOK)), object("team-a", "b", t0, definedSpec(modelOK)),
		object("team-a", "two", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "all routed", func() bool { return r.routed("team-a/a") && r.routed("team-a/b") && r.routed("team-a/two") })
	r.settled(t)
	gate := make(chan struct{})
	r.ws.set(func(w *fakeWorkspace) { w.updateGate = gate })
	defer close(gate)
	r.clock.advance(DefaultResync) // both resyncs due; the tick passes
	r.waitFor(t, "the first update to start", func() bool { return r.calls("ws update") == 1 })
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "two"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the informer to read it", func() bool { return r.m.watch.get("team-a/two") == nil })
	gate <- struct{}{}
	r.waitFor(t, "the second update to start", func() bool { return r.calls("ws update") == 2 })
	second := r.index("ws update agent_w2")
	if remove := r.index("remove team-a/two uid-team-a-two"); remove < 0 || remove > second {
		t.Fatalf("events %q, want two removed before the second update", r.j.all())
	}
}

// After an update answers 404 the owner has no agent until the next pass makes one: its status names none, and is
// not Synced.
func TestAnAgentDeletedElsewhereIsPendingUntilMadeAgain(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.settled(t)
	r.ws.forget("agent_w1")
	var got agentStatus
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.m.do(ctx, func() {
		defer close(done)
		r.clock.advance(DefaultResync)
		r.m.pass(true) // the pass that makes the agent again is the next
		got = r.m.snap.Load().agents["team-a/one"]
	}) {
		t.Fatal("the loop took no pass")
	}
	<-done
	if r.calls("ws update agent_w1") != 1 {
		t.Fatalf("events %q, want the resync's update", r.j.all())
	}
	if got != (agentStatus{environmentID: "env_a", defined: true, syncReason: ReasonPending, syncMessage: syncPendingText}) {
		t.Fatalf("status %+v after the 404, want no agent, env_a and Pending", got)
	}
	r.waitFor(t, "served on a new agent", func() bool { return r.agentOf("team-a/one").id == "agent_w2" })
}

// The updates of a resync follow one another with no wait for the loop's tick: each pass that writes one, while more
// are due, makes the loop pass again at once.
func TestAResyncDoesNotWaitForTheTick(t *testing.T) {
	r := newManagerRigWith(t, rigOptions{retry: time.Hour}, object("team-a", "a", t0, definedSpec(modelOK)),
		object("team-a", "b", t0, definedSpec(modelOK)), object("team-a", "c", t0, definedSpec(modelOK)))
	r.waitFor(t, "all routed", func() bool { return r.routed("team-a/a") && r.routed("team-a/b") && r.routed("team-a/c") })
	r.after(t, DefaultResync)
	r.waitFor(t, "three updates", func() bool { return r.calls("ws update") == 3 })
}
