package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
)

// journal is what the fake owners and endpoints did, in order.
type journal struct {
	mu     sync.Mutex
	events []string
}

func (j *journal) add(format string, args ...any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, fmt.Sprintf(format, args...))
}

func (j *journal) all() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.events)
}

// count is how many events are event.
func (j *journal) count(event string) int {
	n := 0
	for _, e := range j.all() {
		if e == event {
			n++
		}
	}
	return n
}

// fakeOwners records each owner call, by agent key and uid. A Remove waits on gate when it is set; a Purge fails with
// purgeErr while it is set, and a RestoreAgents with restoreErr.
type fakeOwners struct {
	j          *journal
	mu         sync.Mutex
	gate       chan struct{}
	entered    chan context.Context
	purgeErr   error
	restoreErr error
	limits     map[string]TurnLimits // the limits each agent was last served with, by key
}

func (o *fakeOwners) Serve(a Agent) {
	o.mu.Lock()
	if o.limits == nil {
		o.limits = map[string]TurnLimits{}
	}
	o.limits[a.Key()] = a.Limits
	o.mu.Unlock()
	o.j.add("serve %s %s", a.Key(), a.UID)
}

// servedLimits are the limits agent key was last served with.
func (o *fakeOwners) servedLimits(key string) TurnLimits {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.limits[key]
}

func (o *fakeOwners) Restore(context.Context) error {
	o.j.add("restore")
	return nil
}

func (o *fakeOwners) RestoreAgents(_ context.Context, _ bool, as ...Agent) error {
	for _, a := range as {
		o.j.add("restore %s %s", a.Key(), a.UID)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.restoreErr
}

// failRestores makes each RestoreAgents from now on fail with err, or succeed when err is nil.
func (o *fakeOwners) failRestores(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.restoreErr = err
}

func (o *fakeOwners) Remove(ctx context.Context, a Agent) error {
	o.j.add("remove %s %s", a.Key(), a.UID)
	o.mu.Lock()
	gate, entered := o.gate, o.entered
	o.mu.Unlock()
	if gate != nil {
		entered <- ctx
		<-gate
	}
	return nil
}

func (o *fakeOwners) Retire(_ context.Context, a Agent) error {
	o.j.add("retire %s %s", a.Key(), a.UID)
	return nil
}

func (o *fakeOwners) Purge(_ context.Context, a Agent) error {
	o.mu.Lock()
	err := o.purgeErr
	o.mu.Unlock()
	o.j.add("purge %s %s", a.Key(), a.UID)
	return err
}

// hold makes each Remove from now on wait until the returned release is called, and returns the channel each Remove
// sends its context on as it starts.
func (o *fakeOwners) hold() (entered chan context.Context, release func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.gate, o.entered = make(chan struct{}), make(chan context.Context, 10)
	gate := o.gate
	return o.entered, sync.OnceFunc(func() { close(gate) })
}

// fakeEndpoint records its digests and its closing, and whether the dispatcher still routed to it when it closed.
type fakeEndpoint struct {
	key string
	j   *journal
	m   *Manager
}

func (e *fakeEndpoint) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (e *fakeEndpoint) SetDigests(auth.Digests) { e.j.add("digests %s", e.key) }

func (e *fakeEndpoint) Close() {
	_, routed := (*e.m.routes.Load())[e.key]
	e.j.add("close %s routed=%v", e.key, routed)
}

// logBuffer is what a Manager logged.
type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// watchCounts counts the watches that the fake API server has opened, by resource.
type watchCounts struct {
	mu sync.Mutex
	n  map[schema.GroupVersionResource]int
}

func (w *watchCounts) add(gvr schema.GroupVersionResource) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n[gvr]++
}

func (w *watchCounts) all() map[schema.GroupVersionResource]int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.n)
}

// managerRig is a Manager on a fake API server holding objs, with fake owners and endpoints, a fake workspace and a
// clock the test moves, that has taken over with lead.
type managerRig struct {
	m          *Manager
	dyn        *dynamicfake.FakeDynamicClient
	reads      *readErrors
	watches    *watchCounts
	claims     *rigClaims
	log        *logBuffer
	allowFile  string // the allowlist's file
	owners     *fakeOwners
	ws         *fakeWorkspace
	clock      *fakeClock
	j          *journal
	lead       context.Context
	cancelLead context.CancelFunc
}

// rigInstall is the uid of the rig's CRD: the install's ID.
const rigInstall = "uid-crd-install"

// rigOptions are what a rig is made with beside its objects.
type rigOptions struct {
	maxAgents int
	noInstall bool // the CRD has no uid
	// seed are agents the workspace holds before the rig starts.
	seed []WorkspaceAgent
	// allowlist is the allowlist's content: teamAAllowlist when empty.
	allowlist string
	// retry is the loop's tick: 20ms when zero.
	retry time.Duration
	// provider installs the provider's two CRDs, and syncWait bounds the takeover's wait for them: 5s when zero.
	provider bool
	syncWait time.Duration
	// after, when set, makes the rig another replica, or a restart, of after's: on its cluster, its claims and its clock.
	after *managerRig
}

func newManagerRig(t *testing.T, objs ...*unstructured.Unstructured) *managerRig {
	t.Helper()
	return newManagerRigAt(t, 100, objs...)
}

// newManagerRigAt is newManagerRig serving at most maxAgents.
func newManagerRigAt(t *testing.T, maxAgents int, objs ...*unstructured.Unstructured) *managerRig {
	t.Helper()
	return newManagerRigWith(t, rigOptions{maxAgents: maxAgents}, objs...)
}

// newManagerRigWith is a rig made with o that has taken over.
func newManagerRigWith(t *testing.T, o rigOptions, objs ...*unstructured.Unstructured) *managerRig {
	t.Helper()
	r := newStandbyRigWith(t, o, objs...)
	r.takeOver(t)
	return r
}

// takeOver makes the rig's Manager take over, with the rig's lead.
func (r *managerRig) takeOver(t *testing.T) {
	t.Helper()
	if err := r.m.Restore(r.lead); err != nil {
		t.Fatalf("Restore: %v", err)
	}
}

// newStandbyRig is a rig whose Manager has not taken over: a standby.
func newStandbyRig(t *testing.T, maxAgents int, objs ...*unstructured.Unstructured) *managerRig {
	t.Helper()
	return newStandbyRigWith(t, rigOptions{maxAgents: maxAgents}, objs...)
}

// newStandbyRigWith is a standby rig made with o.
func newStandbyRigWith(t *testing.T, o rigOptions, objs ...*unstructured.Unstructured) *managerRig {
	t.Helper()
	own := crd(v1alpha1.CRDName)
	if !o.noInstall {
		own.SetUID(rigInstall)
	}
	all := []k8sruntime.Object{own}
	if o.provider {
		all = append(all, crd(agentsCRD), crd(environmentsCRD))
	}
	for _, o := range objs {
		all = append(all, o)
	}
	r := &managerRig{j: &journal{}, log: &logBuffer{}, clock: &fakeClock{now: t0.Add(24 * time.Hour)}}
	if o.after != nil {
		r.dyn, r.reads, r.watches, r.claims, r.clock = o.after.dyn, o.after.reads, o.after.watches, o.after.claims, o.after.clock
	} else {
		r.reads, r.watches, r.claims = &readErrors{}, &watchCounts{n: map[schema.GroupVersionResource]int{}}, newRigClaims(t)
		r.dyn = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(),
			map[schema.GroupVersionResource]string{GVR: v1alpha1.Kind + "List", crdGVR: "CustomResourceDefinitionList",
				agentsGVR: "AgentList", environmentsGVR: "EnvironmentList"}, all...)
		r.dyn.PrependReactor("get", "*", r.reads.react)
		r.dyn.PrependReactor("list", "*", r.reads.react)
		r.dyn.PrependWatchReactor("*", func(a k8stesting.Action) (bool, watch.Interface, error) {
			w, err := r.dyn.Tracker().Watch(a.GetResource(), a.GetNamespace())
			r.watches.add(a.GetResource())
			return true, w, err
		})
	}
	r.ws = newFakeWorkspace(r.j, r.clock, o.seed...)
	r.owners = &fakeOwners{j: r.j}
	allow, path := allowlistFile(t, cmp.Or(o.allowlist, teamAAllowlist))
	r.allowFile = path
	m, err := New(Options{Client: r.dyn, Allowlist: allow, Claims: r.claims, MaxAgents: cmp.Or(o.maxAgents, 100), PublicBase: "http://kourier.test",
		Owners: r.owners, OwnerOf: func(a Agent) string { return a.Key() + "/" + string(a.UID) }, Workspace: r.ws,
		Wrote: func(op, outcome string) { r.j.add("wrote %s %s", op, outcome) }, Foreign: func(n int) { r.ws.setForeign(n) },
		Log: slog.New(slog.NewTextHandler(r.log, nil)), Timings: Timings{Retry: cmp.Or(o.retry, 20*time.Millisecond), SyncWait: cmp.Or(o.syncWait, 5*time.Second),
			Probe: 30 * time.Millisecond, Now: r.clock.Now}})
	if err != nil {
		t.Fatal(err)
	}
	r.m = m
	t.Cleanup(m.Close)
	before := r.watches.all()
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	m.mount(func(string, http.Handler) {}, func(spec runtime.EndpointSpec) (endpoint, error) {
		return &fakeEndpoint{key: spec.Card.Name, j: r.j, m: m}, nil
	})
	r.lead, r.cancelLead = context.WithCancel(context.Background())
	t.Cleanup(r.cancelLead)
	// The fake loses a change made between an informer's list and its watch, so the rig is ready once every informer that
	// can run watches: the ClaudeManagedAgents', after the probe's watch, and those of the provider's kinds that are there.
	r.waitFor(t, "the informers to watch", func() bool {
		now := r.watches.all()
		for _, k := range m.provider.kinds() {
			if state, w := k.current(); state == kindUnknown || w != nil && now[k.gvr] == before[k.gvr] {
				return false
			}
		}
		return now[GVR] >= before[GVR]+2
	})
	return r
}

// settled waits for the loop to finish what it is doing: it takes work only between passes.
func (r *managerRig) settled(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.m.do(ctx, func() {}) {
		t.Fatal("the loop did not finish its pass")
	}
}

func (r *managerRig) routed(key string) bool {
	_, ok := (*r.m.routes.Load())[key]
	return ok
}

func (r *managerRig) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; events %q", what, r.j.all())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// index is the position of event in the journal, or -1.
func (r *managerRig) index(event string) int { return slices.Index(r.j.all(), event) }

// When the lead ends in the middle of a pass, the pass makes no further owner call: the agents removed after that are
// only taken out of the dispatcher. The owner calls it made had the lead's context.
func TestALeaseLostMidPassStopsTheOwnerCalls(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, spec("agent_a1", "env_a")), object("team-a", "two", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/one") && r.routed("team-a/two") })
	entered, release := r.owners.hold()
	defer release()
	for _, name := range []string{"one", "two"} {
		if err := r.dyn.Tracker().Delete(GVR, "team-a", name); err != nil {
			t.Fatal(err)
		}
	}
	var ctx context.Context
	select {
	case ctx = <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no Remove")
	}
	r.cancelLead()
	release()
	r.waitFor(t, "both unrouted", func() bool { return !r.routed("team-a/one") && !r.routed("team-a/two") })
	r.settled(t)
	if ctx.Err() == nil {
		t.Fatal("Remove ran on a context that the lead's end did not cancel")
	}
	removes := 0
	for _, e := range r.j.all() {
		if strings.HasPrefix(e, "remove ") {
			removes++
		}
	}
	if removes != 1 {
		t.Fatalf("%d Removes, want only the one before the lead ended; events %q", removes, r.j.all())
	}
}

// A removal takes the agent out of the dispatcher, then closes its endpoint, then lets go of its sessions; a change of
// another agent's digests in the same pass applies before the removal.
func TestARemovalUnroutesClosesThenRemoves(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, spec("agent_a1", "env_a")), object("team-a", "two", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/one") && r.routed("team-a/two") })
	entered, release := r.owners.hold()
	defer release()
	// The loop is held while both changes reach the informer, so that one pass reads them both.
	proceed := make(chan struct{})
	go r.m.do(context.Background(), func() { <-proceed })
	obj, err := r.dyn.Tracker().Get(GVR, "team-a", "two")
	if err != nil {
		t.Fatal(err)
	}
	u := obj.(*unstructured.Unstructured).DeepCopy()
	u.Object["spec"].(map[string]any)["callerTokenDigests"] = []any{digestA, digestB}
	u.SetGeneration(2)
	if err := r.dyn.Tracker().Update(GVR, u, "team-a"); err != nil {
		t.Fatal(err)
	}
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "one"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the informer to read both", func() bool {
		two := r.m.watch.get("team-a/two")
		return r.m.watch.get("team-a/one") == nil && two != nil && two.GetGeneration() == 2
	})
	close(proceed)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no Remove")
	}
	events := r.j.all()
	release()
	closed, removed := slices.Index(events, "close team-a/one routed=false"), slices.Index(events, "remove team-a/one uid-team-a-one")
	if closed < 0 || removed < 0 || closed > removed {
		t.Fatalf("events %q, want one closed, unrouted, before it is removed", events)
	}
	digests := 0
	for _, e := range events[:removed] {
		if e == "digests team-a/two" {
			digests++
		}
	}
	if digests != 2 {
		t.Fatalf("events %q, want two's new digests applied before one's removal", events)
	}
}

// editSpec changes ns/name's spec with change, and its generation, as the API server does.
func (r *managerRig) editSpec(t *testing.T, ns, name string, change func(spec map[string]any)) {
	t.Helper()
	obj, err := r.dyn.Tracker().Get(GVR, ns, name)
	if err != nil {
		t.Fatal(err)
	}
	u := obj.(*unstructured.Unstructured).DeepCopy()
	change(u.Object["spec"].(map[string]any))
	u.SetGeneration(u.GetGeneration() + 1)
	if err := r.dyn.Tracker().Update(GVR, u, ns); err != nil {
		t.Fatal(err)
	}
}

// A change of an agent's turn limits serves it again with them, as a change of its vaults does: its sessions are kept,
// and the turns it starts from then on read the new limits. A removal of the limits serves it with none.
func TestATurnLimitsChangeServesTheAgentAgain(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	const serve = "serve team-a/one uid-team-a-one"
	r.editSpec(t, "team-a", "one", func(spec map[string]any) {
		spec["turnLimits"] = map[string]any{"maxListCost": "20", "timeout": "60m"}
	})
	r.waitFor(t, "served again", func() bool { return r.j.count(serve) == 2 })
	if got, want := r.owners.servedLimits("team-a/one"), (TurnLimits{MaxListCostCents: 2000, Timeout: time.Hour}); got != want {
		t.Fatalf("served with limits %+v, want %+v", got, want)
	}
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { delete(spec, "turnLimits") })
	r.waitFor(t, "served a third time", func() bool { return r.j.count(serve) == 3 })
	if got := r.owners.servedLimits("team-a/one"); got != (TurnLimits{}) {
		t.Fatalf("served with limits %+v once they were removed, want none", got)
	}
	for _, e := range r.j.all() {
		if strings.HasPrefix(e, "retire ") || strings.HasPrefix(e, "remove ") {
			t.Fatalf("events %q: a limits change retired or removed the agent", r.j.all())
		}
	}
}

// An agent removed during the lead and accepted again with the same uid (its spec turned invalid, then valid) is the
// same owner, and is purged before it is served: while the purge fails it is neither served nor routed, and it is
// tried again.
func TestAnAgentAcceptedAgainIsPurgedBeforeItIsServed(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.owners.mu.Lock()
	r.owners.purgeErr = errors.New("a session is still held")
	r.owners.mu.Unlock()
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { delete(spec, "callerTokenDigests") })
	r.waitFor(t, "the invalid agent removed", func() bool { return r.index("remove team-a/one uid-team-a-one") >= 0 })
	r.editSpec(t, "team-a", "one", func(spec map[string]any) { spec["callerTokenDigests"] = []any{digestA} })
	r.waitFor(t, "a second purge", func() bool { return r.j.count("purge team-a/one uid-team-a-one") >= 2 })
	if r.routed("team-a/one") || r.j.count("serve team-a/one uid-team-a-one") != 1 {
		t.Fatalf("the agent accepted again is served or routed while its purge fails; events %q", r.j.all())
	}
	r.owners.mu.Lock()
	r.owners.purgeErr = nil
	r.owners.mu.Unlock()
	r.waitFor(t, "routed again", func() bool { return r.routed("team-a/one") })
	events := r.j.all()
	purges := slices.Index(events, "purge team-a/one uid-team-a-one")
	serve := slices.Index(events[purges:], "serve team-a/one uid-team-a-one")
	if purges < 0 || serve < 0 {
		t.Fatalf("events %q, want the agent purged, then served again", events)
	}
}

// An agent made again under the name of one removed (another uid) is another owner: the old one is unrouted and
// removed before the new one is served, which is not purged, and the new one is routed once it is restored.
func TestAnAgentRemadeIsAnotherOwner(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	obj, err := r.dyn.Tracker().Get(GVR, "team-a", "one")
	if err != nil {
		t.Fatal(err)
	}
	u := obj.(*unstructured.Unstructured).DeepCopy()
	u.SetUID(types.UID("uid-new"))
	if err := r.dyn.Tracker().Update(GVR, u, "team-a"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the new agent restored", func() bool { return r.index("restore team-a/one uid-new") >= 0 })
	r.waitFor(t, "routed again", func() bool { return r.routed("team-a/one") })
	closed, remove := r.index("close team-a/one routed=false"), r.index("remove team-a/one uid-team-a-one")
	serve, restore := r.index("serve team-a/one uid-new"), r.index("restore team-a/one uid-new")
	if closed < 0 || closed > remove || remove > serve || serve > restore {
		t.Fatalf("events %q, want the old agent unrouted, closed and removed, then the new one served and restored", r.j.all())
	}
	if r.index("purge team-a/one uid-new") >= 0 {
		t.Fatalf("events %q, want no purge of another owner", r.j.all())
	}
}

// accepted is obj with the status a leader writes when it serves it: Accepted is True.
func accepted(obj *unstructured.Unstructured) *unstructured.Unstructured {
	obj.Object["status"] = map[string]any{"conditions": []any{
		map[string]any{"type": ConditionAccepted, "status": "True", "reason": ReasonAccepted, "observedGeneration": int64(1)}}}
	return obj
}

// A fresh Manager, after a restart or at a change of leader, keeps the place of an agent whose status says a leader
// served it: an older agent accepted beside it at the limit waits with AgentLimitReached.
func TestAServedAgentKeepsItsPlaceAcrossARestart(t *testing.T) {
	younger := accepted(object("team-a", "younger", t0.Add(time.Hour), spec("agent_a1", "env_a")))
	r := newManagerRigAt(t, 1, younger, object("team-a", "older", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "the younger agent routed", func() bool { return r.routed("team-a/younger") })
	r.settled(t)
	if r.routed("team-a/older") {
		t.Fatal("the older agent took the place of the one served")
	}
	if v := r.m.snap.Load().verdicts["team-a/older"]; v.reason != ReasonAgentLimitReached {
		t.Fatalf("the older agent's verdict = %q, want %s", v.reason, ReasonAgentLimitReached)
	}
	if r.index("serve team-a/older uid-team-a-older") >= 0 {
		t.Fatalf("events %q, want the older agent never served", r.j.all())
	}
}

// rejected is obj with the status a leader writes when it does not serve it: Accepted is False, for reason.
func rejected(obj *unstructured.Unstructured, reason string) *unstructured.Unstructured {
	obj.Object["status"] = map[string]any{"conditions": []any{
		map[string]any{"type": ConditionAccepted, "status": "False", "reason": reason, "observedGeneration": int64(1)}}}
	return obj
}

// setStatus gives ns/name in the rig's cluster the Accepted condition of status of with, as the leader writes it.
func (r *managerRig) setStatus(t *testing.T, ns, name string, with func(*unstructured.Unstructured) *unstructured.Unstructured) {
	t.Helper()
	obj, err := r.dyn.Tracker().Get(GVR, ns, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.dyn.Tracker().Update(GVR, with(obj.(*unstructured.Unstructured).DeepCopy()), ns); err != nil {
		t.Fatal(err)
	}
}

// Where to hold a place, the leader goes by its own verdict first, and the status only for an object it has not
// decided; a standby goes by the Accepted condition the leader wrote first, and by its own verdict only for an object
// that has none. An object neither decided nor accepted holds no place, and one that the last leader refused for a
// reference waits for one.
func TestHoldingPrefersTheLastSelectionToTheStatus(t *testing.T) {
	m := &Manager{}
	refused := accepted(object("team-a", "refused", t0, spec("agent_a1", "env_a")))
	servedNoStatus := object("team-a", "served-no-status", t0, spec("agent_a1", "env_a"))
	servedRejected := rejected(object("team-a", "served-rejected", t0, spec("agent_a1", "env_a")), ReasonAgentLimitReached)
	remade := accepted(object("team-a", "remade", t0, spec("agent_a1", "env_a")))
	fresh := object("team-a", "fresh", t0, spec("agent_a1", "env_a"))
	m.snap.Store(&snapshot{verdicts: map[string]verdict{
		"team-a/refused":          {namespace: "team-a", name: "refused", uid: refused.GetUID(), reason: ReasonAgentLimitReached},
		"team-a/served-no-status": {namespace: "team-a", name: "served-no-status", uid: servedNoStatus.GetUID()},
		"team-a/served-rejected":  {namespace: "team-a", name: "served-rejected", uid: servedRejected.GetUID()},
		"team-a/remade":           {namespace: "team-a", name: "remade", uid: "an-older-uid", reason: ReasonIDNotAllowed},
	}})
	// The last leader refused it for a reference, which it may have held a place in spite of.
	waited := rejected(object("team-a", "waited", t0, refSpec("mine", "env_a")), ReasonReferenceNotReady)
	objs := []*unstructured.Unstructured{refused, servedNoStatus, servedRejected, remade, fresh, waited}
	for _, tc := range []struct {
		name    string
		leading bool
		want    []*unstructured.Unstructured
	}{
		{"leading", true, []*unstructured.Unstructured{servedNoStatus, servedRejected, remade}},
		{"standby", false, []*unstructured.Unstructured{refused, servedNoStatus, remade}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := map[string]seat{"team-a/waited": {uid: waited.GetUID(), waiting: true}}
			for _, o := range tc.want {
				want[o.GetNamespace()+"/"+o.GetName()] = seat{uid: o.GetUID()}
			}
			if got := m.holding(objs, tc.leading); !maps.Equal(got, want) {
				t.Fatalf("holding = %v, want %v", got, want)
			}
		})
	}
}

// A standby whose own order of events gave a place to another agent than the leader did takes over with the leader's:
// the Accepted conditions the leader wrote decide, so the agent the leader served is served, and the one it left out
// waits.
func TestATakeoverKeepsTheLeadersPlaces(t *testing.T) {
	invalid := spec("agent_a1", "env_a")
	delete(invalid, "callerTokenDigests")
	r := newStandbyRig(t, 1,
		accepted(object("team-a", "a", t0.Add(time.Minute), spec("agent_a1", "env_a"))),
		object("team-a", "x", t0, invalid),
		object("team-a", "y", t0.Add(time.Hour), spec("agent_a1", "env_a")))
	r.waitFor(t, "a routed on the standby", func() bool { return r.routed("team-a/a") })
	// The standby sees a deleted first, and gives its place to y; then x turns valid.
	if err := r.dyn.Tracker().Delete(GVR, "team-a", "a"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "y routed on the standby", func() bool { return r.routed("team-a/y") })
	r.editSpec(t, "team-a", "x", func(spec map[string]any) { spec["callerTokenDigests"] = []any{digestA} })
	r.waitFor(t, "the standby to decide x", func() bool {
		v, ok := r.m.snap.Load().verdicts["team-a/x"]
		return ok && v.reason == ReasonAgentLimitReached
	})
	// The leader saw them in another order: it serves x, and left y out.
	r.setStatus(t, "team-a", "x", accepted)
	r.setStatus(t, "team-a", "y", func(u *unstructured.Unstructured) *unstructured.Unstructured {
		return rejected(u, ReasonAgentLimitReached)
	})
	r.waitFor(t, "the statuses read", func() bool {
		return r.m.watch.get("team-a/x").Object["status"] != nil && r.m.watch.get("team-a/y").Object["status"] != nil
	})

	r.takeOver(t)
	r.settled(t)
	if !r.routed("team-a/x") || r.routed("team-a/y") {
		t.Fatalf("routed x %v, y %v; want x alone; events %q", r.routed("team-a/x"), r.routed("team-a/y"), r.j.all())
	}
	if v := r.m.snap.Load().verdicts["team-a/y"]; v.reason != ReasonAgentLimitReached {
		t.Fatalf("y's verdict = %q, want %s", v.reason, ReasonAgentLimitReached)
	}
	if r.index("serve team-a/y uid-team-a-y") >= 0 {
		t.Fatalf("events %q, want y never served", r.j.all())
	}
}

// The leader goes by its own verdict before a status: an agent it refused, and that turns valid again while its status
// still says Accepted (not yet written), holds no place, and the agent that took its place keeps it.
func TestTheLeaderPrefersItsVerdictToAStaleStatus(t *testing.T) {
	r := newManagerRigAt(t, 1,
		accepted(object("team-a", "x", t0, spec("agent_a1", "env_a"))),
		object("team-a", "z", t0.Add(time.Hour), spec("agent_a1", "env_a")))
	r.waitFor(t, "x routed", func() bool { return r.routed("team-a/x") })
	r.editSpec(t, "team-a", "x", func(spec map[string]any) { delete(spec, "callerTokenDigests") })
	r.waitFor(t, "z routed in x's place", func() bool { return r.routed("team-a/z") && !r.routed("team-a/x") })
	r.editSpec(t, "team-a", "x", func(spec map[string]any) { spec["callerTokenDigests"] = []any{digestA} })
	r.waitFor(t, "the leader to decide x again", func() bool {
		v, ok := r.m.snap.Load().verdicts["team-a/x"]
		return ok && v.generation == 3
	})
	r.settled(t)
	if !r.routed("team-a/z") || r.routed("team-a/x") {
		t.Fatalf("routed x %v, z %v; want z alone; events %q", r.routed("team-a/x"), r.routed("team-a/z"), r.j.all())
	}
	if v := r.m.snap.Load().verdicts["team-a/x"]; v.reason != ReasonAgentLimitReached {
		t.Fatalf("x's verdict = %q, want %s", v.reason, ReasonAgentLimitReached)
	}
	if v := r.m.snap.Load().verdicts["team-a/z"]; v.reason != "" {
		t.Fatalf("z's verdict = %q, want it served", v.reason)
	}
}
