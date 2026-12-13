package agents

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
)

// checkAllowlist is referencesAllowlist with MCP hosts for referenced agents, and with the IDs that list grants what a
// listed ID does.
const checkAllowlist = `{"team-a": {"agentIds": ["agent_listed"], "environmentIds": ["env_a"],
		"agentReferences": {"models": ["claude-opus-5-5"], "mcpServerHosts": ["mcp.example.com"]}},
	"team-b": {"agentIds": ["agent_b"], "environmentIds": ["env_b"], "agentReferences": {"models": ["claude-opus-5-5"]}}}`

// claimedBy are the claims of agents ids for namespace.
func claimedBy(namespace string, ids ...string) map[claimKey]store.Claim {
	out := map[claimKey]store.Claim{}
	for _, id := range ids {
		out[claimKey{store.ClaimAgent, id}] = store.Claim{Kind: store.ClaimAgent, ID: id, Namespace: namespace}
	}
	return out
}

// detail is agent id as the workspace holds it, on a model that every allowlist of these tests allows, changed by edit.
func detail(id string, edit func(*AgentDetail)) AgentDetail {
	d := AgentDetail{WorkspaceAgent: WorkspaceAgent{ID: id, Version: 1}, Model: "claude-opus-5-5"}
	if edit != nil {
		edit(&d)
	}
	return d
}

// holds makes the workspace hold agent id, changed by edit.
func (w *fakeWorkspace) holds(id string, edit func(*AgentDetail)) {
	w.set(func(w *fakeWorkspace) { w.details[id] = detail(id, edit) })
}

// gate makes each Get from now on wait until the returned release is called.
func (w *fakeWorkspace) gate() (release func()) {
	gate := make(chan struct{})
	w.set(func(w *fakeWorkspace) { w.getGate = gate })
	return func() {
		w.set(func(w *fakeWorkspace) { w.getGate = nil })
		close(gate)
	}
}

// waiting is how many calls the gate holds now, and the most it has held.
func (w *fakeWorkspace) waiting() (now, most int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.getting, w.most
}

var (
	errWorkspace = &WorkspaceError{Status: 503, Type: "overloaded_error"}
	errNoAgent   = &WorkspaceError{Refused: true, Status: 404, Type: "not_found_error"}
	errNoPath    = &WorkspaceError{Refused: true, Status: 404}
)

// A referenced agent is served when what was read of it is within the operator's bounds, and refused with what is wrong
// otherwise: an ID listed in agentIds lets in an agent that is multiagent, is another namespace's or is the single
// agent, and neither a model nor an MCP server. The message never quotes what was read, an ID, or another namespace.
func TestAReferencedAgentIsHeldToTheBounds(t *testing.T) {
	const prefix = "The operator's allowlist does not let this namespace use the agent of the object named by spec.agentRef: "
	const names = "spec.agentRef names the Agent mine, "
	model := func(d *AgentDetail) { d.Model = "claude-secret-model" }
	hosts := func(hosts ...string) func(*AgentDetail) { return func(d *AgentDetail) { d.MCPHosts = hosts } }
	multi := func(d *AgentDetail) { d.Multiagent = true }
	owner := func(tag string) func(*AgentDetail) {
		return func(d *AgentDetail) { d.Owner, d.Install = tag, "uid-install" }
	}
	for _, tc := range []struct {
		name    string
		id      string // agent_x1 when empty; agent_listed is in the namespace's agentIds
		edit    func(*AgentDetail)
		finding *finding // in place of the agent that edit makes
		single  string
		standby bool
		reason  string
		message string
		held    bool
		unread  bool // no read is asked for
	}{
		{name: "within the bounds", edit: hosts("mcp.example.com", "MCP.Example.com")},
		{name: "no MCP server"},
		{name: "a model not listed", edit: model, reason: ReasonIDNotAllowed, message: prefix + modelBound + "."},
		{name: "no model", edit: func(d *AgentDetail) { d.Model = "" }, reason: ReasonIDNotAllowed, message: prefix + modelBound + "."},
		{name: "a host not listed", edit: hosts("mcp.example.com", "secret.example.org"), reason: ReasonIDNotAllowed, message: prefix + hostBound + "."},
		{name: "an MCP server that cannot be told", edit: func(d *AgentDetail) { d.UnknownMCP = true }, reason: ReasonIDNotAllowed, message: prefix + unknownBound + "."},
		{name: "multiagent", edit: multi, reason: ReasonIDNotAllowed, message: prefix + multiBound + "."},
		{name: "made for another namespace", edit: owner("team-b/reviewer/uid-2"), reason: ReasonIDNotAllowed, message: prefix + ownerBound + "."},
		{name: "made for a namespace whose name starts with this one's", edit: owner("team-a-2/reviewer/uid-2"), reason: ReasonIDNotAllowed, message: prefix + ownerBound + "."},
		{name: "an owner that cannot be told", edit: owner("team-b"), reason: ReasonIDNotAllowed, message: prefix + ownerBound + "."},
		{name: "made for this namespace", edit: owner("team-a/reviewer/uid-2")},
		{name: "the single agent", single: "agent_x1", reason: ReasonIDNotAllowed, message: prefix + singleBound + ".", unread: true},
		{name: "the single agent, for a standby", single: "agent_x1", standby: true, reason: ReasonIDNotAllowed, message: prefix + singleBound + ".", unread: true},
		{name: "each bound at once", edit: func(d *AgentDetail) {
			model(d)
			hosts("secret.example.org")(d)
			d.UnknownMCP = true
			multi(d)
			owner("team-b/reviewer/uid-2")(d)
		}, reason: ReasonIDNotAllowed, message: prefix + strings.Join([]string{modelBound, hostBound, unknownBound, multiBound, ownerBound}, "; ") + "."},
		{name: "listed: multiagent", id: "agent_listed", edit: multi},
		{name: "listed: made for another namespace", id: "agent_listed", edit: owner("team-b/reviewer/uid-2")},
		{name: "listed: the single agent", id: "agent_listed", single: "agent_listed"},
		{name: "listed: the single agent, on a model not listed", id: "agent_listed", single: "agent_listed", edit: model, reason: ReasonIDNotAllowed, message: prefix + modelBound + "."},
		{name: "listed: a model not listed", id: "agent_listed", edit: model, reason: ReasonIDNotAllowed, message: prefix + modelBound + "."},
		{name: "listed: a host not listed", id: "agent_listed", edit: hosts("secret.example.org"), reason: ReasonIDNotAllowed, message: prefix + hostBound + "."},
		{name: "listed: an MCP server that cannot be told", id: "agent_listed", edit: func(d *AgentDetail) { d.UnknownMCP = true }, reason: ReasonIDNotAllowed, message: prefix + unknownBound + "."},
		{name: "archived", edit: func(d *AgentDetail) { d.Archived = true }, reason: ReasonReferenceNotReady, message: names + archivedText + "."},
		{name: "archived and on a model not listed", edit: func(d *AgentDetail) { d.Archived = true; model(d) }, reason: ReasonReferenceNotReady, message: names + archivedText + "."},
		{name: "not read yet", finding: &finding{}, reason: ReasonReferenceNotReady, message: names + checkingText + ".", held: true},
		{name: "one answer of 404", finding: &finding{missing: true}, reason: ReasonReferenceNotReady, message: names + noAgentText + ".", held: true},
		{name: "within the bounds by an old read", finding: &finding{agent: ptr(detail("agent_x1", nil)), stale: true}, reason: ReasonReferenceNotReady, message: names + staleText + ".", held: true},
		{name: "refused by an old read", finding: &finding{agent: ptr(detail("agent_x1", model)), stale: true}, reason: ReasonIDNotAllowed, message: prefix + modelBound + "."},
		{name: "gone", finding: &finding{missing: true, gone: true}, reason: ReasonReferenceNotReady, message: names + noAgentText + "."},
		{name: "not read, for a standby", finding: &finding{}, standby: true, unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			if id == "" {
				id = "agent_x1"
			}
			d := detail(id, tc.edit)
			f := finding{agent: &d}
			if tc.finding != nil {
				f = *tc.finding
			}
			kinds := newProvider(nil, nil, nil)
			refs := references{agents: readView(kinds.agents, managedObject{namespace: "team-a", name: "mine", id: id, ready: true}),
				environments: readView(kinds.environments), current: true, held: claimedBy("team-a", id),
				single: tc.single, checks: !tc.standby, findings: map[string]finding{id: f}}
			sel := selectServed([]*unstructured.Unstructured{object("team-a", "one", t0, refSpec("mine", "env_a"))},
				allowlist(t, checkAllowlist).Current(), refs, false, 100, nil)
			v := sel.verdicts["team-a/one"]
			if v.reason != tc.reason || v.message != tc.message || v.held != tc.held {
				t.Fatalf("verdict %q %q, held %v; want %q %q, held %v", v.reason, v.message, v.held, tc.reason, tc.message, tc.held)
			}
			if _, served := sel.served["team-a/one"]; served != (tc.reason == "") {
				t.Fatalf("served = %v with the reason %q", served, v.reason)
			}
			if read := sel.reads[id] || sel.again[id]; read == tc.unread {
				t.Fatalf("%s is read: %v, want %v", id, read, !tc.unread)
			}
			for _, secret := range []string{"agent_", "claude-", "example", "team-", "uid-"} {
				if strings.Contains(v.message, secret) {
					t.Fatalf("the message %q shows %q", v.message, secret)
				}
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// What check reads of an agent moves the fingerprint, so that a pass follows a change of it; the version alone does not.
func TestWhatWasReadMovesTheFingerprint(t *testing.T) {
	kinds := newProvider(nil, nil, nil)
	digest := func(single string, checks bool, f finding) string {
		return fingerprint(nil, references{agents: readView(kinds.agents), environments: readView(kinds.environments),
			single: single, checks: checks, findings: map[string]finding{"agent_x1": f}})
	}
	of := func(edit func(*AgentDetail)) finding { d := detail("agent_x1", edit); return finding{agent: &d} }
	base := digest("", true, of(nil))
	if digest("", true, of(func(d *AgentDetail) { d.Version = 9 })) != base {
		t.Error("a new version alone moves the fingerprint")
	}
	for name, f := range map[string]finding{
		"model":       of(func(d *AgentDetail) { d.Model = "other" }),
		"hosts":       of(func(d *AgentDetail) { d.MCPHosts = []string{"mcp.example.com"} }),
		"unknown":     of(func(d *AgentDetail) { d.UnknownMCP = true }),
		"multiagent":  of(func(d *AgentDetail) { d.Multiagent = true }),
		"owner":       of(func(d *AgentDetail) { d.Owner = "team-b/one/uid" }),
		"archived":    of(func(d *AgentDetail) { d.Archived = true }),
		"not read":    {},
		"one 404":     {missing: true},
		"gone":        {missing: true, gone: true},
		"404 on read": {agent: of(nil).agent, missing: true},
		"staleness":   {agent: of(nil).agent, stale: true},
	} {
		if digest("", true, f) == base {
			t.Errorf("a change of the %s does not move the fingerprint", name)
		}
	}
	if digest("", false, of(nil)) == base {
		t.Error("the check's start does not move the fingerprint")
	}
}

// No more agents are read to be served than there are places: those of the objects that hold one, then of the oldest
// whose agent is not read, one read for an ID however many objects reference it. An object past them whose agent is not
// read is at the limit. One whose agent is refused takes no place, and is apart. An object that only waits for a read
// takes no place from one that can be served, unless the last leader left it waiting for its reference: then it comes
// before each that holds no place, and after those that do.
func TestTheReadsAreWithinThePlaces(t *testing.T) {
	kinds := newProvider(nil, nil, nil)
	build := func(ages map[string]int, findings map[string]finding) ([]*unstructured.Unstructured, references) {
		refs := references{environments: readView(kinds.environments), current: true, checks: true, findings: findings}
		var objs []*unstructured.Unstructured
		var mine []managedObject
		var ids []string
		for _, name := range slices.Sorted(maps.Keys(ages)) {
			id := "agent_" + strings.TrimRight(name, "0123456789")
			objs = append(objs, object("team-a", name, t0.Add(time.Duration(ages[name])*time.Minute), refSpec(name, "env_a")))
			mine, ids = append(mine, managedObject{namespace: "team-a", name: name, id: id, ready: true}), append(ids, id)
		}
		refs.agents, refs.held = readView(kinds.agents, mine...), claimedBy("team-a", ids...)
		return objs, refs
	}
	ok, refused := detail("", nil), detail("", func(d *AgentDetail) { d.Model = "other" })
	findings := map[string]finding{"agent_ok": {agent: &ok}, "agent_refused": {agent: &refused}, "agent_gone": {missing: true, gone: true}}
	for _, tc := range []struct {
		name      string
		ages      map[string]int // by object, whose agent is agent_<name without its digits>
		places    int
		legacy    bool
		holding   []string
		waited    []string // the last leader refused them for a reference
		wantReads []string
		wantAgain []string
		reasons   map[string]string
	}{
		{name: "everything fits", ages: map[string]int{"ok": 1, "new": 2, "refused": 3, "gone": 4}, places: 4,
			wantReads: []string{"agent_new", "agent_ok"}, wantAgain: []string{"agent_gone", "agent_refused"}},
		{name: "one ID for several", ages: map[string]int{"new1": 1, "new2": 2, "new3": 3}, places: 3, wantReads: []string{"agent_new"}},
		{name: "the oldest come first, and the refused take no place", ages: map[string]int{"refused": 1, "newa": 2, "newb": 3}, places: 1,
			wantReads: []string{"agent_newa"}, wantAgain: []string{"agent_refused"},
			reasons: map[string]string{"newa": ReasonReferenceNotReady, "newb": ReasonAgentLimitReached, "refused": ReasonIDNotAllowed}},
		{name: "an unread one takes no place from one read", ages: map[string]int{"newa": 1, "ok": 2}, places: 1, wantReads: []string{"agent_ok"},
			reasons: map[string]string{"ok": "", "newa": ReasonAgentLimitReached}},
		{name: "an unread one that holds a place keeps it", ages: map[string]int{"ok": 1, "newa": 2}, places: 1, holding: []string{"newa"},
			wantReads: []string{"agent_newa"}, reasons: map[string]string{"ok": ReasonAgentLimitReached, "newa": ReasonReferenceNotReady}},
		{name: "one left waiting comes before one that holds none", ages: map[string]int{"ok": 1, "newa": 2}, places: 1, waited: []string{"newa"},
			wantReads: []string{"agent_newa"}, reasons: map[string]string{"ok": ReasonAgentLimitReached, "newa": ReasonReferenceNotReady}},
		{name: "one left waiting, and read since", ages: map[string]int{"newa": 1, "ok1": 2, "ok2": 3}, places: 1, waited: []string{"ok2"},
			wantReads: []string{"agent_ok"}, reasons: map[string]string{"newa": ReasonAgentLimitReached, "ok1": ReasonAgentLimitReached, "ok2": ""}},
		{name: "one left waiting comes after one that holds a place", ages: map[string]int{"newa": 1, "ok": 2}, places: 1, holding: []string{"ok"}, waited: []string{"newa"},
			wantReads: []string{"agent_ok"}, reasons: map[string]string{"ok": "", "newa": ReasonAgentLimitReached}},
		{name: "one left waiting, and refused", ages: map[string]int{"refused": 1, "ok": 2}, places: 1, waited: []string{"refused"},
			wantReads: []string{"agent_ok"}, wantAgain: []string{"agent_refused"}, reasons: map[string]string{"ok": "", "refused": ReasonIDNotAllowed}},
		{name: "the single agent has a place", ages: map[string]int{"newa": 1, "newb": 2}, places: 2, legacy: true, wantReads: []string{"agent_newa"}},
		{name: "no place left", ages: map[string]int{"newa": 1}, places: 1, legacy: true, reasons: map[string]string{"newa": ReasonAgentLimitReached}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs, refs := build(tc.ages, findings)
			seats := map[string]seat{}
			for _, name := range tc.holding {
				seats["team-a/"+name] = seat{uid: types.UID("uid-team-a-" + name)}
			}
			for _, name := range tc.waited {
				seats["team-a/"+name] = seat{uid: types.UID("uid-team-a-" + name), waiting: true}
			}
			sel := selectServed(objs, allowlist(t, checkAllowlist).Current(), refs, tc.legacy, tc.places, seats)
			if got := slices.Sorted(maps.Keys(sel.reads)); !slices.Equal(got, tc.wantReads) {
				t.Errorf("reads %v, want %v", got, tc.wantReads)
			}
			if got := slices.Sorted(maps.Keys(sel.again)); !slices.Equal(got, tc.wantAgain) {
				t.Errorf("reads again %v, want %v", got, tc.wantAgain)
			}
			for name, want := range tc.reasons {
				v := sel.verdicts["team-a/"+name]
				if v.reason != want {
					t.Errorf("%s's reason is %q, want %q", name, v.reason, want)
				}
				if v.held != (want == ReasonReferenceNotReady) {
					t.Errorf("%s is held back: %v, with the reason %q", name, v.held, v.reason)
				}
				if placed := v.held && (slices.Contains(tc.holding, name) || slices.Contains(tc.waited, name)); v.placed != placed {
					t.Errorf("%s keeps its place: %v, want %v", name, v.placed, placed)
				}
			}
		})
	}
}

// A served set waits for a read while an agent to read has none that ended, well or not, by the findings it was made
// with, whatever has ended since.
func TestASelectionIsUnread(t *testing.T) {
	agent := detail("agent_a", nil)
	for _, tc := range []struct {
		name     string
		reads    []string
		findings map[string]finding
		want     bool
	}{
		{"nothing to read", nil, map[string]finding{"agent_a": {}}, false},
		{"no reading", []string{"agent_a"}, nil, true},
		{"a read that has not ended", []string{"agent_a"}, map[string]finding{"agent_a": {}}, true},
		{"a read that failed", []string{"agent_a"}, map[string]finding{"agent_a": {tried: true}}, false},
		{"one read, and one not", []string{"agent_a", "agent_b"}, map[string]finding{"agent_a": {agent: &agent, tried: true}, "agent_b": {}}, true},
		{"each read", []string{"agent_a", "agent_b"}, map[string]finding{"agent_a": {agent: &agent, tried: true}, "agent_b": {missing: true, tried: true}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sel := selection{reads: map[string]bool{}}
			for _, id := range tc.reads {
				sel.reads[id] = true
			}
			if got := sel.unread(tc.findings); got != tc.want {
				t.Fatalf("unread = %v, want %v", got, tc.want)
			}
		})
	}
}

// A survey goes by the findings it made the served set with: a read that ends between the two, here as it starts, leaves
// the takeover another survey to do, or it would be served without what the read found.
func TestASurveyCountsAReadThatEndedSince(t *testing.T) {
	r := newStandbyRigWith(t, checked(), referencing()...)
	r.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", r.clock.Now())
	r.passed(t)
	surveyed := make(chan [2]bool, 2)
	if !r.m.do(t.Context(), func() {
		c := r.m.newChecker(t.Context())
		c.spawn = func(func()) { // called with c.mu held
			d := detail("agent_x1", nil)
			c.readings["agent_x1"].finding, c.readings["agent_x1"].calling = finding{agent: &d, tried: true}, false
		}
		for range 2 {
			waits := r.m.survey(c)
			surveyed <- [2]bool{waits, c.pending()}
		}
	}) {
		t.Fatal("the loop did not take the surveys")
	}
	if first, second := <-surveyed, <-surveyed; first != [2]bool{true, false} || second != [2]bool{false, false} {
		t.Fatalf("waits and pending are %v, then %v; want another survey after the first alone", first, second)
	}
}

// Each end of a read is told to the next pass: an answer, an answer that there is no agent, and a failure.
func TestARecordedReadIsTried(t *testing.T) {
	m := &Manager{ctx: t.Context(), opts: Options{Timings: Timings{Now: func() time.Time { return t0 }, Resync: DefaultResync, SweepGap: DefaultSweepGap}},
		log: slog.New(slog.DiscardHandler)}
	for name, err := range map[string]error{"an answer": nil, "a 404": errNoAgent, "a failure": errWorkspace} {
		c := m.newChecker(t.Context())
		c.spawn = func(func()) {}
		c.want(map[string]bool{"agent_a": true}, nil)
		if c.findings()["agent_a"].tried || !c.pending() {
			t.Fatalf("%s: the read counts as ended before it has", name)
		}
		c.record("agent_a", t0, detail("agent_a", nil), err)
		if !c.findings()["agent_a"].tried || c.pending() {
			t.Fatalf("%s: the read does not count as ended", name)
		}
	}
}

// watchedContext counts the functions registered to run at its end.
type watchedContext struct {
	context.Context
	done       chan struct{}
	registered atomic.Int32
}

func (c *watchedContext) Done() <-chan struct{} { return c.done }

// AfterFunc is what context.AfterFunc calls on a context that has it.
func (c *watchedContext) AfterFunc(func()) func() bool {
	c.registered.Add(1)
	return func() bool { c.registered.Add(-1); return true }
}

// The Manager's context, which outlives each lead, keeps nothing of a checker whose lead has ended.
func TestAnEndedLeadLeavesNothingOnTheManager(t *testing.T) {
	parent := &watchedContext{Context: context.Background(), done: make(chan struct{})}
	m := &Manager{ctx: parent}
	lead, end := context.WithCancel(t.Context())
	c := m.newChecker(lead)
	if n := parent.registered.Load(); n != 1 {
		t.Fatalf("%d functions wait for the Manager's end, want one", n)
	}
	end()
	<-c.ctx.Done()
	for deadline := time.Now().Add(5 * time.Second); parent.registered.Load() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the Manager's context still holds the checker of a lead that has ended")
		}
	}
}

// checked are the options of a rig whose referenced agents are held to checkAllowlist.
func checked() rigOptions { return rigOptions{provider: true, allowlist: checkAllowlist} }

// referencing is team-a's agent one, on the Agent mine, whose ID is agent_x1, and extra.
func referencing(extra ...*unstructured.Unstructured) []*unstructured.Unstructured {
	return append([]*unstructured.Unstructured{object("team-a", "one", t0, refSpec("mine", "env_a")), managed("Agent", "team-a", "mine", "agent_x1", true)}, extra...)
}

const oneUID = "team-a/one uid-team-a-one"

// reread moves the clock on by d, and waits until agent id has been read again since, and its answer recorded.
func (r *managerRig) reread(t *testing.T, id string, d time.Duration) {
	t.Helper()
	r.recorded(t)
	before := r.calls("ws get " + id)
	r.clock.advance(d)
	r.waitFor(t, "another read of "+id, func() bool { return r.calls("ws get "+id) > before })
	r.recorded(t)
}

// recorded waits until no read runs.
func (r *managerRig) recorded(t *testing.T) {
	t.Helper()
	r.waitFor(t, "the reads to end", func() bool {
		ended := make(chan bool, 1)
		return r.m.do(t.Context(), func() {
			c := r.m.check
			if c == nil { // a standby
				ended <- true
				return
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			calling := false
			for _, reading := range c.readings {
				calling = calling || reading.calling
			}
			ended <- !calling
		}) && <-ended
	})
}

// notReread moves the clock on by d, and fails the test when an agent is read again at several ticks of the loop.
func (r *managerRig) notReread(t *testing.T, d time.Duration) {
	t.Helper()
	r.recorded(t)
	before := r.calls("ws get")
	r.clock.advance(d)
	time.Sleep(100 * time.Millisecond)
	r.settled(t)
	if n := r.calls("ws get") - before; n != 0 {
		t.Fatalf("%d reads within %v of the last, want none; events %q", n, d, r.j.all())
	}
}

// A referenced agent is not served before it has been read once, and nothing is let go of while it has not been: a
// takeover that cannot read it in time serves the others, and it is restored and routed once the read succeeds.
func TestAReferencedAgentIsReadBeforeItIsServed(t *testing.T) {
	o := checked()
	o.syncWait = 300 * time.Millisecond
	r := newStandbyRigWith(t, o, referencing(object("team-a", "literal", t0, spec("agent_listed", "env_a")))...)
	r.waitFor(t, "the claim's reference", func() bool { return r.reason("team-a/one") != "unknown" })
	release := r.ws.gate()
	r.takeOver(t)
	r.passed(t)
	if r.routed("team-a/one") || r.reason("team-a/one") != ReasonReferenceNotReady || !r.routed("team-a/literal") {
		t.Fatalf("one routed %v, its reason %q, the literal agent routed %v; want only the literal one", r.routed("team-a/one"), r.reason("team-a/one"), r.routed("team-a/literal"))
	}
	if v := r.m.snap.Load().verdicts["team-a/one"]; !strings.Contains(v.message, "checking") {
		t.Fatalf("the message %q does not say that the agent is being checked", v.message)
	}
	r.unwanted(t, "restore", "serve "+oneUID)
	release()
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	if get, serve := r.index("ws get agent_x1"), r.index("serve "+oneUID); get < 0 || serve < get {
		t.Fatalf("events %q, want the agent read before it is served", r.j.all())
	}
	r.unwanted(t, "restore", "remove ", "purge ")
}

// A takeover waits for the reads, within its one wait, so that an agent that a slow workspace answers for in time is
// restored with the others in one full restore. The reads run at most checksAtOnce together, one for each ID.
func TestATakeoverWaitsForTheReads(t *testing.T) {
	const n = 3 * checksAtOnce
	objs := []*unstructured.Unstructured{}
	for i := range n {
		name := fmt.Sprintf("a%02d", i)
		objs = append(objs, accepted(object("team-a", name, t0, refSpec(name, "env_a"))), managed("Agent", "team-a", name, "agent_"+name, true))
	}
	objs = append(objs, accepted(object("team-a", "again", t0, refSpec("a00", "env_a"))))
	cluster := newCluster(t, objs...)
	for i := range n {
		cluster.claims.seed(t, store.ClaimAgent, fmt.Sprintf("agent_a%02d", i), "team-a", cluster.clock.Now())
	}
	r := newStandbyRigWith(t, rigOptions{allowlist: checkAllowlist, after: cluster})
	release := r.ws.gate()
	done := make(chan error, 1)
	go func() { done <- r.m.Restore(r.lead) }()
	r.waitFor(t, "the slots to fill", func() bool { now, _ := r.ws.waiting(); return now == checksAtOnce })
	time.Sleep(50 * time.Millisecond)
	if _, most := r.ws.waiting(); most != checksAtOnce {
		t.Fatalf("%d reads at once, want at most %d", most, checksAtOnce)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r.index("restore") < 0 || r.calls("ws get") != n || r.calls("ws get agent_a00") != 1 {
		t.Fatalf("a full restore %v, %d reads, want one, and %d reads; events %q", r.index("restore") >= 0, r.calls("ws get"), n, r.j.all())
	}
	for _, name := range []string{"a00", "again", fmt.Sprintf("a%02d", n-1)} {
		if !r.routed("team-a/" + name) {
			t.Fatalf("%s is not routed after the takeover", name)
		}
	}
}

// A takeover with one place reads the older object's agent, and, once it is refused, the other's, which it serves: a
// refused agent takes no place.
func TestATakeoverReadsForThePlacesThatRefusalsLeave(t *testing.T) {
	cluster := newCluster(t, referencing(object("team-a", "two", t0.Add(time.Hour), refSpec("other", "env_a")), managed("Agent", "team-a", "other", "agent_x2", true))...)
	for _, id := range []string{"agent_x1", "agent_x2"} {
		cluster.claims.seed(t, store.ClaimAgent, id, "team-a", cluster.clock.Now())
	}
	r := newStandbyRigWith(t, rigOptions{allowlist: checkAllowlist, maxAgents: 1, after: cluster})
	r.ws.holds("agent_x1", func(d *AgentDetail) { d.Multiagent = true })
	r.takeOver(t)
	if one, two := r.reason("team-a/one"), r.reason("team-a/two"); one != ReasonIDNotAllowed || two != "" || !r.routed("team-a/two") {
		t.Fatalf("the reasons are %q and %q, two routed %v; want one refused and two served", one, two, r.routed("team-a/two"))
	}
	if r.index("restore") < 0 {
		t.Fatalf("events %q, want a full restore", r.j.all())
	}
	r.unwanted(t, "serve "+oneUID)
}

// However many objects are refused for their agent, the leader reads no more than MaxAgents of those agents every
// resync, each in its turn, and the agent served on time.
func TestTheRefusedAreReadInTurn(t *testing.T) {
	const refused, most = 7, 3
	objs := referencing()
	o := checked()
	o.maxAgents = most
	for i := range refused {
		name := fmt.Sprintf("bad%d", i)
		objs = append(objs, object("team-a", name, t0.Add(time.Minute), refSpec(name, "env_a")), managed("Agent", "team-a", name, "agent_"+name, true))
	}
	r := newStandbyRigWith(t, o, objs...)
	for i := range refused {
		r.ws.holds(fmt.Sprintf("agent_bad%d", i), func(d *AgentDetail) { d.Model = "other" })
	}
	r.takeOver(t)
	r.waitFor(t, "each read once", func() bool { return r.calls("ws get") == refused+1 })
	r.recorded(t)
	r.passed(t)
	for round := range refused {
		before, one := r.calls("ws get agent_bad"), r.calls("ws get agent_x1")
		r.clock.advance(DefaultResync)
		r.waitFor(t, "the reads of the round", func() bool { return r.calls("ws get agent_bad") == before+most && r.calls("ws get agent_x1") == one+1 })
		time.Sleep(60 * time.Millisecond)
		r.recorded(t)
		if n := r.calls("ws get agent_bad") - before; n != most {
			t.Fatalf("round %d: %d refused agents read, want %d", round, n, most)
		}
	}
	for i := range refused {
		if n := r.calls(fmt.Sprintf("ws get agent_bad%d", i)); n < 3 {
			t.Errorf("agent_bad%d is read %d times in %d rounds, want each in its turn", i, n, refused)
		}
	}
	for i := range refused {
		if got := r.reason(fmt.Sprintf("team-a/bad%d", i)); got != ReasonIDNotAllowed {
			t.Errorf("bad%d's reason is %q", i, got)
		}
	}
}

// A leader change while the workspace does not answer archives nothing: the referenced agents wait for a read, the
// others are served, and no full restore runs. The agents are restored once the workspace answers.
func TestATakeoverWithTheWorkspaceDownArchivesNothing(t *testing.T) {
	for name, err := range map[string]error{"503": errWorkspace, "401": &WorkspaceError{Refused: true, Status: 401, Type: "authentication_error"},
		"429": &WorkspaceError{Status: 429, Type: "rate_limit_error"}, "a timeout": &WorkspaceError{Err: context.DeadlineExceeded}, "one 404": errNoAgent, "a 404 of a proxy": errNoPath} {
		t.Run(name, func(t *testing.T) {
			cluster := newCluster(t, served("supervisor")...)
			cluster.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", cluster.clock.Now())
			r := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist, after: cluster})
			r.ws.set(func(w *fakeWorkspace) { w.getErr = err })
			r.takeOver(t)
			if r.routed("team-a/one") || !r.routed("team-a/literal") || r.reason("team-a/one") != ReasonReferenceNotReady {
				t.Fatalf("one routed %v (%q), the literal agent routed %v", r.routed("team-a/one"), r.reason("team-a/one"), r.routed("team-a/literal"))
			}
			if !r.m.snap.Load().verdicts["team-a/one"].placed {
				t.Fatal("the agent lost its place")
			}
			r.ws.set(func(w *fakeWorkspace) { w.getErr = nil })
			r.clock.advance(DefaultSweepGap)
			r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
			r.unwanted(t, "restore", "remove ", "purge ", "retire ")
		})
	}
}

// An object that lost its Accepted condition since a reference of it could not be read keeps its place, and its sessions,
// at every later takeover while that lasts, whatever waits for a place, and gets its agent back once it is read. It is
// the same for an agent not read in the workspace, for a kind that is denied, and for claims that cannot be read.
func TestATakeoverKeepsThePlaceOfAnAgentLeftWaiting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		claims bool              // the namespace holds the IDs
		getErr error             // the workspace's
		broken func(*managerRig) // breaks the cluster, before the replica starts
		mended func(*managerRig) // nil when nothing is broken
	}{
		{"the workspace is down", true, errWorkspace, nil, func(r *managerRig) {
			r.ws.set(func(w *fakeWorkspace) { w.getErr = nil })
			r.clock.advance(writeBackoffCap)
		}},
		{"the kind is denied", true, nil, func(cluster *managerRig) { cluster.reads.set(agentsGVR, errDenied) },
			func(r *managerRig) { r.reads.set(agentsGVR, nil) }},
		{"the claims cannot be read", false, nil, func(cluster *managerRig) { cluster.claims.fail(errStore, errStore) }, func(r *managerRig) {
			r.claims.fail(nil, nil)
			r.clock.advance(claimsRefresh)
		}},
		{"nothing is wrong any more", true, nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newCluster(t, rejected(object("team-a", "one", t0.Add(time.Hour), refSpec("supervisor", "env_a")), ReasonReferenceNotReady),
				managed("Agent", "team-a", "supervisor", "agent_x1", true),
				rejected(object("team-a", "literal", t0, spec("agent_listed", "env_a")), ReasonAgentLimitReached),
				object("team-a", "unread", t0, refSpec("other", "env_a")), managed("Agent", "team-a", "other", "agent_x2", true))
			if tc.claims {
				cluster.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", cluster.clock.Now())
				cluster.claims.seed(t, store.ClaimAgent, "agent_x2", "team-a", cluster.clock.Now())
			}
			if tc.broken != nil {
				tc.broken(cluster)
			}
			r := newStandbyRigWith(t, rigOptions{allowlist: checkAllowlist, maxAgents: 1, after: cluster})
			r.ws.set(func(w *fakeWorkspace) { w.getErr = tc.getErr })
			r.takeOver(t)
			if got := r.reason("team-a/literal"); got != ReasonAgentLimitReached || r.routed("team-a/literal") {
				t.Fatalf("the literal agent's reason is %q, want %q: it took the place", got, ReasonAgentLimitReached)
			}
			if tc.mended == nil {
				if !r.routed("team-a/one") || r.index("restore") < 0 {
					t.Fatalf("one routed %v; events %q, want it served by a full restore", r.routed("team-a/one"), r.j.all())
				}
				return
			}
			if got := r.reason("team-a/one"); got != ReasonReferenceNotReady {
				t.Fatalf("one's reason is %q, want %q", got, ReasonReferenceNotReady)
			}
			r.passed(t)
			r.recorded(t) // a read that fails later would be tried again by the clock as it is then
			tc.mended(r)
			r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
			r.unwanted(t, "restore", "remove ", "purge ", "serve team-a/literal")
		})
	}
}

// One leader change is enough to lose the condition: the external name of the agent served changes while the workspace
// does not answer, its leader writes that it waits, and the next leader finds another object waiting for the place.
func TestATakeoverAfterARenameKeepsThePlace(t *testing.T) {
	o := checked()
	o.maxAgents = 1
	r := newManagerRigWith(t, o, accepted(object("team-a", "one", t0.Add(time.Hour), refSpec("mine", "env_a"))), managed("Agent", "team-a", "mine", "agent_x1", true),
		object("team-a", "literal", t0, spec("agent_listed", "env_a")))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	r.apply(t, agentsGVR, managed("Agent", "team-a", "mine", "agent_x2", true))
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	r.hours(t, 1) // past the hour after which the namespace holds the new ID
	r.unwanted(t, "remove ", "close ")
	r.setStatus(t, "team-a", "one", func(u *unstructured.Unstructured) *unstructured.Unstructured {
		return rejected(u, r.reason("team-a/one"))
	})
	r.cancelLead()
	r.m.Close()

	next := newStandbyRigWith(t, rigOptions{allowlist: checkAllowlist, maxAgents: 1, after: r})
	next.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	next.takeOver(t)
	if one, literal := next.reason("team-a/one"), next.reason("team-a/literal"); one != ReasonReferenceNotReady || literal != ReasonAgentLimitReached {
		t.Fatalf("the reasons are %q and %q, want %q and %q", one, literal, ReasonReferenceNotReady, ReasonAgentLimitReached)
	}
	next.unwanted(t, "restore", "serve ")
}

// An object left waiting takes no place from one that the last leader served, and does not keep the takeover from
// letting go of what is not served any more.
func TestATakeoverWithEveryPlaceHeldIsAFullRestore(t *testing.T) {
	cluster := newCluster(t, rejected(object("team-a", "one", t0, refSpec("supervisor", "env_a")), ReasonReferenceNotReady),
		managed("Agent", "team-a", "supervisor", "agent_x1", true), accepted(object("team-a", "literal", t0.Add(time.Hour), spec("agent_listed", "env_a"))))
	cluster.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", cluster.clock.Now())
	r := newStandbyRigWith(t, rigOptions{allowlist: checkAllowlist, maxAgents: 1, after: cluster})
	r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	r.takeOver(t)
	if !r.routed("team-a/literal") || r.reason("team-a/one") != ReasonAgentLimitReached || r.index("restore") < 0 {
		t.Fatalf("the literal agent routed %v, one's reason %q; events %q, want a full restore", r.routed("team-a/literal"), r.reason("team-a/one"), r.j.all())
	}
}

// An agent served stays served, with its sessions, while the workspace does not answer, however long, on what was last
// read of it; the read is tried again with a growing wait, and what it finds then counts.
func TestAWorkspaceErrorKeepsAServedAgent(t *testing.T) {
	r := newManagerRigWith(t, checked(), referencing()...)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	r.notReread(t, DefaultResync-time.Second)
	r.reread(t, "agent_x1", time.Second)
	for _, wait := range []time.Duration{writeBackoff, 2 * writeBackoff, 4 * writeBackoff} {
		r.notReread(t, wait-time.Second)
		r.reread(t, "agent_x1", time.Second)
	}
	for range 12 {
		r.reread(t, "agent_x1", writeBackoffCap)
		r.passed(t)
	}
	if !r.routed("team-a/one") || r.reason("team-a/one") != "" {
		t.Fatalf("routed %v, reason %q; want the agent served still", r.routed("team-a/one"), r.reason("team-a/one"))
	}
	if n := strings.Count(r.log.String(), "read an agent that"); n != 1 {
		t.Fatalf("the failure is logged %d times, want once:\n%s", n, r.log)
	}
	r.unwanted(t, "remove ", "retire ", "purge ", "close ")
	r.ws.set(func(w *fakeWorkspace) { w.getErr = nil })
	r.ws.holds("agent_x1", func(d *AgentDetail) { d.Model = "claude-haiku-4-5" })
	r.clock.advance(writeBackoffCap)
	r.waitFor(t, "the removal", func() bool { return r.j.count("remove "+oneUID) == 1 })
	r.settled(t)
}

// An agent edited in the workspace to what the allowlist refuses is served until the next read of it, and stopped then,
// as any removal: unrouted, and its sessions let go of. One edited back is served again after the next read.
func TestAnEditIsFoundAtTheNextRead(t *testing.T) {
	for name, edit := range map[string]func(*AgentDetail){
		"model":       func(d *AgentDetail) { d.Model = "claude-haiku-4-5" },
		"MCP host":    func(d *AgentDetail) { d.MCPHosts = []string{"mcp.example.org"} },
		"MCP unknown": func(d *AgentDetail) { d.UnknownMCP = true },
		"multiagent":  func(d *AgentDetail) { d.Multiagent = true },
		"owner":       func(d *AgentDetail) { d.Owner = "team-b/one/uid-1" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newManagerRigWith(t, checked(), referencing()...)
			r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
			r.ws.holds("agent_x1", edit)
			r.notReread(t, DefaultResync-time.Second)
			if !r.routed("team-a/one") {
				t.Fatal("the agent is stopped with no read")
			}
			r.clock.advance(time.Second)
			r.waitFor(t, "the removal", func() bool { return r.j.count("remove "+oneUID) == 1 })
			r.settled(t)
			if r.routed("team-a/one") || r.reason("team-a/one") != ReasonIDNotAllowed {
				t.Fatalf("routed %v, reason %q", r.routed("team-a/one"), r.reason("team-a/one"))
			}
			r.ws.holds("agent_x1", nil)
			r.clock.advance(DefaultResync)
			r.waitFor(t, "one routed again", func() bool { return r.routed("team-a/one") })
		})
	}
}

// A change of the allowlist applies to what was last read, with no read: narrowed, it stops the agent, and widened, it
// serves it.
func TestAnAllowlistChangeNeedsNoRead(t *testing.T) {
	r := newManagerRigWith(t, checked(), referencing()...)
	r.ws.holds("agent_x1", nil)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.relist(t, strings.Replace(checkAllowlist, "claude-opus-5-5", "claude-sonnet-5-5", 1))
	if r.routed("team-a/one") || r.reason("team-a/one") != ReasonIDNotAllowed || r.j.count("remove "+oneUID) != 1 {
		t.Fatalf("narrowed: routed %v, reason %q, events %q", r.routed("team-a/one"), r.reason("team-a/one"), r.j.all())
	}
	r.relist(t, checkAllowlist)
	if !r.routed("team-a/one") {
		t.Fatalf("widened: not routed, reason %q", r.reason("team-a/one"))
	}
	if n := r.calls("ws get"); n != 1 {
		t.Fatalf("%d reads, want the first alone", n)
	}
}

// One answer of 404 does not take an agent for gone, whose sessions would be archived for good: a second one, SweepGap
// after the first, does. An answer that has the agent in between starts the count again.
func TestAnAgentGoneIsBelievedTwice(t *testing.T) {
	r := newManagerRigWith(t, checked(), referencing()...)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	missing := func(err error) { r.ws.set(func(w *fakeWorkspace) { w.getErr = err }) }
	missing(errNoPath) // not the API's answer: a failed read, however often
	r.reread(t, "agent_x1", DefaultResync)
	for range 8 {
		r.reread(t, "agent_x1", writeBackoffCap)
	}
	if r.passed(t); !r.routed("team-a/one") {
		t.Fatal("answers of 404 that are not the API's stopped the agent")
	}
	missing(nil)
	r.reread(t, "agent_x1", writeBackoffCap)
	missing(errNoAgent)
	r.reread(t, "agent_x1", DefaultResync)
	r.notReread(t, DefaultSweepGap-time.Second)
	missing(nil)
	r.reread(t, "agent_x1", time.Second)
	missing(errNoAgent)
	r.reread(t, "agent_x1", DefaultResync)
	r.notReread(t, DefaultSweepGap-time.Second)
	if !r.routed("team-a/one") {
		t.Fatal("one answer of 404 stopped the agent")
	}
	r.unwanted(t, "remove ", "close ")
	r.clock.advance(time.Second)
	r.waitFor(t, "the removal", func() bool { return r.j.count("remove "+oneUID) == 1 })
	r.settled(t)
	if got := r.reason("team-a/one"); got != ReasonReferenceNotReady {
		t.Fatalf("the reason is %q", got)
	}
}

// An agent that its answer says is archived is let go of at that answer.
func TestAnArchivedAgentIsLetGoOfAtOnce(t *testing.T) {
	r := newManagerRigWith(t, checked(), referencing()...)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.ws.holds("agent_x1", func(d *AgentDetail) { d.Archived = true })
	r.clock.advance(DefaultResync)
	r.waitFor(t, "the removal", func() bool { return r.j.count("remove "+oneUID) == 1 })
	r.settled(t)
	if got := r.reason("team-a/one"); got != ReasonReferenceNotReady {
		t.Fatalf("the reason is %q", got)
	}
}

// A new external name is another agent: it is read before it is served, and until then the old one's sessions are kept
// and its path is not routed. Refused, it is a removal; allowed, the sessions on the old agent are retired.
func TestANewExternalNameIsCheckedFirst(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*AgentDetail)
		want string
	}{
		{"allowed", nil, "retire " + oneUID},
		{"refused", func(d *AgentDetail) { d.Multiagent = true }, "remove " + oneUID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newManagerRigWith(t, checked(), referencing()...)
			r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
			r.ws.holds("agent_x2", tc.edit)
			release := r.ws.gate()
			r.apply(t, agentsGVR, managed("Agent", "team-a", "mine", "agent_x2", true))
			r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
			r.passed(t)
			if r.routed("team-a/one") || !r.m.snap.Load().verdicts["team-a/one"].placed {
				t.Fatal("an agent not read is routed, or has lost its place")
			}
			r.unwanted(t, "remove ", "retire ", "close ")
			release()
			r.waitFor(t, tc.want, func() bool { return r.j.count(tc.want) == 1 })
			r.settled(t)
			if r.routed("team-a/one") != (tc.edit == nil) {
				t.Fatalf("routed %v, reason %q", r.routed("team-a/one"), r.reason("team-a/one"))
			}
		})
	}
}

// A refused agent whose turn to be read has not come may have been read long ago. An allowlist that lets it in by that has
// it read again first, and it is served by what that finds: while the workspace does not answer, it is not served. The
// agent served meanwhile is served on, however old its reading.
func TestAnOldReadingOfARefusedAgentIsReadAgainFirst(t *testing.T) {
	r := newStandbyRigWith(t, checked(), referencing(object("team-a", "bad", t0, refSpec("bad", "env_a")), managed("Agent", "team-a", "bad", "agent_bad", true))...)
	r.ws.holds("agent_bad", func(d *AgentDetail) { d.Model = "claude-haiku-4-5" })
	r.takeOver(t)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.waitReason(t, "team-a/bad", ReasonIDNotAllowed)
	r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	for range 4 {
		r.reread(t, "agent_bad", writeBackoffCap)
	}
	widened := strings.ReplaceAll(checkAllowlist, `["claude-opus-5-5"]`, `["claude-opus-5-5", "claude-haiku-4-5"]`)
	r.relist(t, widened)
	if got := r.reason("team-a/bad"); got != ReasonReferenceNotReady || r.routed("team-a/bad") || !r.routed("team-a/one") {
		t.Fatalf("bad's reason is %q, routed %v, one routed %v; want bad alone not served before it is read", got, r.routed("team-a/bad"), r.routed("team-a/one"))
	}
	r.unwanted(t, "serve team-a/bad uid-team-a-bad", "remove ")
	r.recorded(t)
	r.ws.set(func(w *fakeWorkspace) { w.getErr = nil })
	r.clock.advance(writeBackoffCap)
	r.waitFor(t, "bad routed", func() bool { return r.routed("team-a/bad") })
}

// An agent whose sessions are kept while its new reference cannot be read, on an Environment of another namespace that the
// operator lets it reference, keeps them when that Environment gets another ID, and not once the operator takes the
// Environment away.
func TestAnAgentKeptOutlivesItsEnvironmentsID(t *testing.T) {
	const allow = `{"team-a": {"environmentRefs": [{"namespace": "platform", "name": "shared"}], "agentReferences": {"models": ["claude-opus-5-5"]}}}`
	r := newManagerRigWith(t, rigOptions{provider: true, allowlist: allow}, object("team-a", "one", t0, refSpec("mine", "platform/shared")),
		managed("Agent", "team-a", "mine", "agent_x1", true), managed("Environment", "platform", "shared", "env_1", true))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	r.apply(t, agentsGVR, managed("Agent", "team-a", "mine", "agent_x2", true))
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	r.apply(t, environmentsGVR, managed("Environment", "platform", "shared", "env_2", true))
	r.waitFor(t, "the new environment's ID", func() bool { return r.m.provider.environments.view().objects["platform/shared"].id == "env_2" })
	r.passed(t)
	r.unwanted(t, "remove ", "close ")
	r.relist(t, strings.Replace(allow, `"shared"`, `"other"`, 1))
	if r.j.count("remove "+oneUID) != 1 {
		t.Fatalf("events %q, want the agent removed", r.j.all())
	}
}

// An agent whose sessions are kept while its new reference cannot be read, and that was last served in an Environment of
// its own namespace, is removed once the operator lets the namespace reference its own no more, though the resource has
// since turned to an environment that is listed.
func TestAnAgentKeptIsRemovedWithTheRightToItsOwnEnvironment(t *testing.T) {
	r := newManagerRigWith(t, rigOptions{provider: true, allowlist: ownEnvironments(checkAllowlist)}, object("team-a", "one", t0, refSpec("mine", "sandbox")),
		managed("Agent", "team-a", "mine", "agent_x1", true), managed("Environment", "team-a", "sandbox", "env_x1", true))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	r.apply(t, agentsGVR, managed("Agent", "team-a", "mine", "agent_x2", true))
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady) // before the edit, so that it is never served in env_a
	edited := object("team-a", "one", t0, refSpec("mine", "env_a"))
	edited.SetGeneration(2)
	r.apply(t, GVR, edited)
	r.waitFor(t, "the new spec refused", func() bool {
		v := r.m.snap.Load().verdicts["team-a/one"]
		return v.generation == 2 && v.reason == ReasonReferenceNotReady
	})
	r.passed(t)
	r.unwanted(t, "remove ", "close ")
	r.relist(t, checkAllowlist)
	if got := r.reason("team-a/one"); r.j.count("remove "+oneUID) != 1 || got != ReasonReferenceNotReady {
		t.Fatalf("the reason is %q, and the events %q; want %s, and the agent removed", got, r.j.all(), ReasonReferenceNotReady)
	}
}

// An agent whose sessions are kept while its new reference cannot be read is held to the allowlist by what was last read
// of the agent it was served on: it is removed once that agent is refused, whether the allowlist changed or the agent,
// which is read on meanwhile. One that names its agent by an ID the operator listed is not held to agentReferences.
func TestAnAgentKeptIsHeldToTheBounds(t *testing.T) {
	park := func(t *testing.T, r *managerRig) {
		t.Helper()
		r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
		r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
		r.apply(t, agentsGVR, managed("Agent", "team-a", "mine", "agent_x2", true))
		r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
		r.passed(t)
		r.unwanted(t, "remove ", "close ")
	}
	narrowed := strings.Replace(checkAllowlist, "claude-opus-5-5", "claude-sonnet-5-5", 1)
	t.Run("the allowlist changes", func(t *testing.T) {
		r := newManagerRigWith(t, checked(), referencing()...)
		park(t, r)
		for range 10 { // what was read of the old agent is kept, past the age at which an unneeded reading is forgotten
			r.reread(t, "agent_x1", DefaultResync)
			r.passed(t)
		}
		r.unwanted(t, "remove ", "close ")
		r.relist(t, narrowed)
		if r.j.count("remove "+oneUID) != 1 {
			t.Fatalf("events %q, want the agent removed", r.j.all())
		}
	})
	t.Run("the agent changes", func(t *testing.T) {
		r := newManagerRigWith(t, checked(), referencing()...)
		park(t, r)
		r.ws.holds("agent_x1", func(d *AgentDetail) { d.Model = "claude-haiku-4-5" })
		release := r.ws.gate() // the new agent's read does not end
		defer release()
		r.ws.set(func(w *fakeWorkspace) { w.getErr, w.held = nil, "agent_x2" })
		r.clock.advance(2 * DefaultResync)
		r.waitFor(t, "the removal", func() bool { return r.j.count("remove "+oneUID) == 1 })
		r.settled(t)
	})
	t.Run("an agent named by its ID", func(t *testing.T) {
		r := newManagerRigWith(t, checked(), object("team-a", "one", t0, spec("agent_listed", "env_a")), managed("Agent", "team-a", "mine", "agent_x2", true))
		r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
		r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
		edited := object("team-a", "one", t0, refSpec("mine", "env_a"))
		edited.SetGeneration(2)
		r.apply(t, GVR, edited)
		r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
		r.relist(t, narrowed)
		r.unwanted(t, "remove ", "close ")
	})
}

// While reads hang, the loop goes on: another agent's digests change, one is deleted and one is added.
func TestAHangingReadDoesNotHoldTheLoop(t *testing.T) {
	r := newManagerRigWith(t, checked(), referencing(object("team-a", "two", t0, spec("agent_listed", "env_a")), object("team-a", "three", t0, spec("agent_listed", "env_a")))...)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	release := r.ws.gate()
	defer release()
	r.clock.advance(DefaultResync)
	r.waitFor(t, "the read to hang", func() bool { now, _ := r.ws.waiting(); return now == 1 })
	digests := r.j.count("digests team-a/two")
	r.editSpec(t, "team-a", "two", func(spec map[string]any) { spec["callerTokenDigests"] = []any{digestB} })
	r.delete(t, GVR, "team-a", "three")
	r.apply(t, GVR, object("team-a", "four", t0, spec("agent_listed", "env_a")))
	r.waitFor(t, "the changes to apply", func() bool {
		return r.j.count("digests team-a/two") == digests+1 && r.j.count("remove team-a/three uid-team-a-three") == 1 && r.routed("team-a/four")
	})
	if now, _ := r.ws.waiting(); now != 1 || !r.routed("team-a/one") {
		t.Fatalf("%d reads hang, one routed %v; want the read hanging still, and one served", now, r.routed("team-a/one"))
	}
}

// Several objects on one ID take one read of it, at the start and at each resync, though they are another namespace's.
func TestOneReadServesEveryObjectOnAnID(t *testing.T) {
	o := checked()
	o.allowlist = strings.Replace(checkAllowlist, `"agent_b"`, `"agent_b", "agent_x1"`, 1) // team-b may use the ID team-a claims
	o.allowlist = strings.Replace(o.allowlist, `"agent_listed"`, `"agent_listed", "agent_x1"`, 1)
	r := newManagerRigWith(t, o, referencing(object("team-a", "two", t0, refSpec("again", "env_a")), managed("Agent", "team-a", "again", "agent_x1", true),
		object("team-b", "three", t0, refSpec("theirs", "env_b")), managed("Agent", "team-b", "theirs", "agent_x1", true))...)
	all := func() bool { return r.routed("team-a/one") && r.routed("team-a/two") && r.routed("team-b/three") }
	r.waitFor(t, "all three routed", all)
	r.reread(t, "agent_x1", DefaultResync)
	r.settled(t)
	if n := r.calls("ws get"); n != 2 || !all() {
		t.Fatalf("%d reads, want the first and the resync's; events %q", n, r.j.all())
	}
}

// Nothing is read for an agent that no object references any more, and a reading that went stale meanwhile is not
// served on: the agent is read again first.
func TestAReadingNobodyNeedsIsForgotten(t *testing.T) {
	r := newManagerRigWith(t, checked(), referencing()...)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.delete(t, GVR, "team-a", "one")
	r.waitFor(t, "the removal", func() bool { return r.j.count("remove "+oneUID) == 1 })
	r.settled(t)
	r.notReread(t, 2*DefaultResync)
	r.ws.holds("agent_x1", func(d *AgentDetail) { d.Multiagent = true })
	r.apply(t, GVR, object("team-a", "two", t0, refSpec("mine", "env_a")))
	r.waitReason(t, "team-a/two", ReasonIDNotAllowed)
	r.unwanted(t, "serve team-a/two uid-team-a-two")
}

// An agent whose reads fail keeps its wait while no object references it for a moment, so an object made again and again
// does not have it read each time.
func TestAFailedReadKeepsItsWait(t *testing.T) {
	r := newManagerRigWith(t, checked(), managed("Agent", "team-a", "mine", "agent_x1", true))
	r.ws.set(func(w *fakeWorkspace) { w.getErr = errWorkspace })
	for range 3 {
		r.apply(t, GVR, object("team-a", "one", t0, refSpec("mine", "env_a")))
		r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
		r.settled(t)
		r.delete(t, GVR, "team-a", "one")
		r.waitReason(t, "team-a/one", "unknown")
	}
	r.settled(t)
	if n := r.calls("ws get"); n != 1 {
		t.Fatalf("%d reads with no time gone by, want one", n)
	}
}

// A standby reads no agent, and takes one that the leader would refuse for what it read for one that passes. Its lead
// starts with a read, and a lead after that with another.
func TestAStandbyReadsNoAgent(t *testing.T) {
	r := newStandbyRigWith(t, checked(), referencing()...)
	r.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", r.clock.Now())
	r.ws.holds("agent_x1", func(d *AgentDetail) { d.Multiagent = true })
	r.passed(t)
	r.notReread(t, 2*DefaultResync)
	if got := r.reason("team-a/one"); got != "" || r.calls("ws") != 0 {
		t.Fatalf("a standby's reason is %q, and it made %d calls", got, r.calls("ws"))
	}
	r.takeOver(t)
	if got := r.reason("team-a/one"); got != ReasonIDNotAllowed || r.routed("team-a/one") {
		t.Fatalf("the leader's reason is %q, routed %v", got, r.routed("team-a/one"))
	}
	r.cancelLead()
	r.m.RunLeader(r.lead)
	r.passed(t)
	if got := r.reason("team-a/one"); got != "" {
		t.Fatalf("a standby that led before has the reason %q, from what its lead read", got)
	}
	r.notReread(t, 2*DefaultResync)
	before := r.calls("ws get")
	r.lead, r.cancelLead = context.WithCancel(context.Background())
	t.Cleanup(r.cancelLead)
	r.takeOver(t)
	if n := r.calls("ws get") - before; n != 1 {
		t.Fatalf("the second lead made %d reads at its takeover, want one", n)
	}
}

// Close ends a read that hangs, though the lead has not ended.
func TestCloseEndsAHangingRead(t *testing.T) {
	r := newManagerRigWith(t, checked(), referencing()...)
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	release := r.ws.gate()
	defer release()
	r.clock.advance(DefaultResync)
	r.waitFor(t, "the read to hang", func() bool { now, _ := r.ws.waiting(); return now == 1 })
	closed := make(chan struct{})
	go func() { r.m.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for a read that hangs")
	}
}
