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

// fakeWorkspace is a workspace in memory that records each call in the journal ("ws list", "ws create <owner>", "ws
// update <id>", "ws archive <id>"). A call fails with its error while one is set. An update that changes the definition
// makes a new version.
type fakeWorkspace struct {
	j     *journal
	clock *fakeClock

	mu                                        sync.Mutex
	seq                                       int
	agents                                    map[string]WorkspaceAgent // not archived
	defs                                      map[string]Definition
	archived                                  map[string]bool
	listErr, createErr, updateErr, archiveErr error
	foreign                                   int
}

func newFakeWorkspace(j *journal, clock *fakeClock, seed ...WorkspaceAgent) *fakeWorkspace {
	w := &fakeWorkspace{j: j, clock: clock, agents: map[string]WorkspaceAgent{}, defs: map[string]Definition{}, archived: map[string]bool{},
		foreign: -1}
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
	return slices.Collect(maps.Values(w.agents)), nil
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
	defer w.mu.Unlock()
	if w.updateErr != nil {
		return WorkspaceAgent{}, w.updateErr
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
	defer w.mu.Unlock()
	if w.archiveErr != nil {
		return w.archiveErr
	}
	delete(w.agents, id)
	w.archived[id] = true
	return nil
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
	if got := r.agentOf("team-a/one"); got != (agentStatus{id: "agent_w1", version: 1, defined: true, syncReason: ReasonSynced, syncMessage: syncedText}) {
		t.Fatalf("status %+v, want agent_w1, version 1, Synced", got)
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
	want := agentStatus{defined: true, syncReason: ReasonAgentRefused,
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
	want := agentStatus{id: "agent_w1", version: 1, defined: true, syncReason: ReasonAgentRefused,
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
	r := newManagerRig(t, object("team-a", "one", t0, definedSpec(modelOK)))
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
	if got := r.agentOf("team-a/one"); got != (agentStatus{id: "agent_a1"}) {
		t.Fatalf("status %+v, want agent_a1 and no Synced", got)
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
	r.clock.advance(DefaultResync * 2)
	time.Sleep(10 * 20 * time.Millisecond) // ten ticks
	r.settled(t)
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
