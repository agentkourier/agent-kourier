package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
)

// The provider's kinds and their CRDs.
var (
	agentsGVR       = schema.GroupVersionResource{Group: providerGroup, Version: providerVersion, Resource: "agents"}
	environmentsGVR = schema.GroupVersionResource{Group: providerGroup, Version: providerVersion, Resource: "environments"}
)

const (
	agentsCRD       = "agents.managedagents.anthropic.m.agentkourier.dev"
	environmentsCRD = "environments.managedagents.anthropic.m.agentkourier.dev"
)

// crd is the CustomResourceDefinition name.
func crd(name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition"}}
	u.SetName(name)
	return u
}

// managed is a managed resource of the provider, ns/name of kind, whose external name is id, unless id is "".
func managed(kind, ns, name, id string, ready bool) *unstructured.Unstructured {
	status := "False"
	if ready {
		status = "True"
	}
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": providerGroup + "/" + providerVersion, "kind": kind,
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": status}}}}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID("uid-" + kind + "-" + ns + "-" + name))
	if id != "" {
		u.SetAnnotations(map[string]string{externalNameAnnotation: id})
	}
	return u
}

func equalObjects(a, b *unstructured.Unstructured) bool {
	return equality.Semantic.DeepEqual(a.Object, b.Object)
}

// rigClaims are the claims of a rig, on a SQLite store, whose calls are counted. Each read fails while readErr is set,
// and each Claim while writeErr is; a lapse never does. While broken is set, each Claim goes to it, and not to st.
type rigClaims struct {
	st *store.Store

	mu                sync.Mutex
	readErr, writeErr error
	broken            *store.Store
	reads, writes     int
}

func newRigClaims(t *testing.T) *rigClaims {
	t.Helper()
	return &rigClaims{st: openStore(t)}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "claims.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// breakWrites makes each Claim from now on go to a store that is closed, and so fail with the store's own error.
func (c *rigClaims) breakWrites(t *testing.T) {
	t.Helper()
	st := openStore(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broken = st
}

func (c *rigClaims) fail(read, write error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readErr, c.writeErr = read, write
}

func (c *rigClaims) counts() (reads, writes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads, c.writes
}

func (c *rigClaims) read() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.readErr
}

func (c *rigClaims) write() (*store.Store, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	return cmp.Or(c.broken, c.st), c.writeErr
}

func (c *rigClaims) Claims(ctx context.Context) ([]store.Claim, error) {
	if err := c.read(); err != nil {
		return nil, err
	}
	return c.st.Claims(ctx)
}

func (c *rigClaims) Claim(ctx context.Context, kind store.ClaimKind, id, ns string, now time.Time) (string, error) {
	st, err := c.write()
	if err != nil {
		return "", err
	}
	return st.Claim(ctx, kind, id, ns, now)
}

func (c *rigClaims) LapseClaims(ctx context.Context, kind store.ClaimKind, before time.Time) (int, error) {
	_, _ = c.write()
	return c.st.LapseClaims(ctx, kind, before)
}

// holder is the namespace that claims id in the store, or "".
func (c *rigClaims) holder(t *testing.T, id string) string {
	t.Helper()
	list, err := c.st.Claims(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, cl := range list {
		if cl.ID == id {
			return cl.Namespace
		}
	}
	return ""
}

// seed claims id for ns in the store, as a leader did at.
func (c *rigClaims) seed(t *testing.T, kind store.ClaimKind, id, ns string, at time.Time) {
	t.Helper()
	if _, err := c.st.Claim(context.Background(), kind, id, ns, at); err != nil {
		t.Fatal(err)
	}
}

var errStore = errors.New("the store is away")

// apply makes obj what the rig's cluster holds under its name.
func (r *managerRig) apply(t *testing.T, gvr schema.GroupVersionResource, obj *unstructured.Unstructured) {
	t.Helper()
	err := r.dyn.Tracker().Update(gvr, obj, obj.GetNamespace())
	if apierrors.IsNotFound(err) {
		err = r.dyn.Tracker().Create(gvr, obj, obj.GetNamespace())
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (r *managerRig) delete(t *testing.T, gvr schema.GroupVersionResource, ns, name string) {
	t.Helper()
	if err := r.dyn.Tracker().Delete(gvr, ns, name); err != nil {
		t.Fatal(err)
	}
}

// reason is the last verdict's of key; "unknown" before there is one.
func (r *managerRig) reason(key string) string {
	if s := r.m.snap.Load(); s != nil {
		if v, ok := s.verdicts[key]; ok {
			return v.reason
		}
	}
	return "unknown"
}

// servedOn is the agent and the environment that the status shows for key.
func (r *managerRig) servedOn(key string) string {
	a := r.m.snap.Load().agents[key]
	return a.id + " " + a.environmentID
}

// waitReason waits until key's verdict has reason.
func (r *managerRig) waitReason(t *testing.T, key, reason string) {
	t.Helper()
	r.waitFor(t, key+"'s verdict to be "+reason, func() bool { return r.reason(key) == reason })
}

// passed makes the loop pass once at the rig's clock, with the claims due to be read again.
func (r *managerRig) passed(t *testing.T) {
	t.Helper()
	r.clock.advance(claimsRefresh)
	done := make(chan struct{})
	if !r.m.do(t.Context(), func() { r.m.pass(true); close(done) }) {
		t.Fatal("the loop did not take the pass")
	}
	<-done
}

// hours moves the rig's clock on by n hours, a pass at each.
func (r *managerRig) hours(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.clock.advance(time.Hour)
		r.passed(t)
	}
}

// readErrors are what each get and list of a resource fails with, by resource, while it is set.
type readErrors struct {
	mu     sync.Mutex
	err    map[schema.GroupVersionResource]error
	failed map[schema.GroupVersionResource]int // the calls that failed
}

// set makes each get and list of gvr fail with err from now on, or succeed when err is nil.
func (l *readErrors) set(gvr schema.GroupVersionResource, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err == nil {
		l.err, l.failed = map[schema.GroupVersionResource]error{}, map[schema.GroupVersionResource]int{}
	}
	l.err[gvr] = err
}

// react is the fake client's reactor of every get and list.
func (l *readErrors) react(a k8stesting.Action) (bool, k8sruntime.Object, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.err[a.GetResource()]
	if err != nil {
		l.failed[a.GetResource()]++
	}
	return err != nil, nil, err
}

// failures is how many gets and lists of gvr have failed.
func (l *readErrors) failures(gvr schema.GroupVersionResource) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed[gvr]
}

var (
	errAway      = apierrors.NewServiceUnavailable("the API server is starting")
	errNotServed = apierrors.NewGenericServerResponse(404, "list", agentsGVR.GroupResource(), "", "the server could not find the requested resource", 0, true)
	errDenied    = apierrors.NewForbidden(agentsGVR.GroupResource(), "", errors.New("RBAC: access denied"))
)

// provided are the options of a rig whose cluster has the provider's CRDs.
func provided() rigOptions { return rigOptions{provider: true, allowlist: referencesAllowlist} }

// providedOwn is provided with team-a let reference its own Environments.
func providedOwn() rigOptions {
	return rigOptions{provider: true, allowlist: ownEnvironments(referencesAllowlist)}
}

// unwanted fails the test when an event of the journal is one of events, or starts with one that ends in a space.
func (r *managerRig) unwanted(t *testing.T, events ...string) {
	t.Helper()
	for _, e := range r.j.all() {
		for _, p := range events {
			if e == p || strings.HasSuffix(p, " ") && strings.HasPrefix(e, p) {
				t.Fatalf("events %q, want no %q", r.j.all(), p)
			}
		}
	}
}

// A reference is served on the ID its managed resource carries, claimed for the namespace, and its sessions are retired
// when that ID changes, as they are when an agentId does.
func TestAReferenceIsServedAndFollowsItsID(t *testing.T) {
	r := newManagerRigWith(t, providedOwn(), object("team-a", "one", t0, refSpec("supervisor", "sandbox")),
		managed("Agent", "team-a", "supervisor", "agent_x1", true), managed("Environment", "team-a", "sandbox", "env_x1", true))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.settled(t) // the status is published just after the route
	if got := r.servedOn("team-a/one"); got != "agent_x1 env_x1" {
		t.Fatalf("served on %q, want agent_x1 env_x1", got)
	}
	if a, e := r.claims.holder(t, "agent_x1"), r.claims.holder(t, "env_x1"); a != "team-a" || e != "team-a" {
		t.Fatalf("the agent is claimed by %q and the environment by %q, want team-a", a, e)
	}
	r.unwanted(t, "retire ", "remove ")

	const retire = "retire team-a/one uid-team-a-one"
	r.apply(t, agentsGVR, managed("Agent", "team-a", "supervisor", "agent_x2", true))
	r.waitFor(t, "a retirement", func() bool { return r.j.count(retire) == 1 })
	r.settled(t)
	if got := r.servedOn("team-a/one"); got != "agent_x2 env_x1" || !r.routed("team-a/one") {
		t.Fatalf("served on %q, routed %v; want agent_x2 env_x1, routed", got, r.routed("team-a/one"))
	}
	r.apply(t, environmentsGVR, managed("Environment", "team-a", "sandbox", "env_x2", true))
	r.waitFor(t, "a second retirement", func() bool { return r.j.count(retire) == 2 })
	r.unwanted(t, "remove ", "purge ")
}

// A namespace references its own Environments only while the operator lets it: one refused is served once it may, with no
// edit of the resource, and one served is removed, as any agent refused is, once it may no longer. The right says nothing
// of which namespace holds the ID: an Environment's namespace claims it all the same.
func TestAnEnvironmentOfItsOwnIsTheOperatorsToAllow(t *testing.T) {
	const uid, refused = "team-a/one uid-team-a-one", "The operator's allowlist does not let this namespace reference its own Environments (spec.environmentRef)."
	r := newManagerRigWith(t, provided(), object("team-a", "one", t0, refSpec("supervisor", "sandbox")),
		managed("Agent", "team-a", "supervisor", "agent_x1", true), managed("Environment", "team-a", "sandbox", "env_x1", true))
	refusedNow := func(when string) {
		t.Helper()
		r.waitReason(t, "team-a/one", ReasonIDNotAllowed)
		if got := r.m.snap.Load().verdicts["team-a/one"].message; got != refused || r.routed("team-a/one") {
			t.Fatalf("%s: the message is %q, and the agent routed %v; want %q, and not routed", when, got, r.routed("team-a/one"), refused)
		}
		r.waitFor(t, "the claim", func() bool { return r.claims.holder(t, "env_x1") == "team-a" })
	}
	refusedNow("never allowed")
	r.unwanted(t, "serve "+uid)

	for round := 1; round <= 2; round++ {
		r.relist(t, ownEnvironments(referencesAllowlist))
		r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
		r.settled(t) // the status is published just after the route
		if got := r.servedOn("team-a/one"); got != "agent_x1 env_x1" {
			t.Fatalf("served on %q, want agent_x1 env_x1", got)
		}
		r.relist(t, referencesAllowlist)
		if got := r.j.count("remove " + uid); got != round {
			t.Fatalf("%d removals, want %d; events %q", got, round, r.j.all())
		}
		refusedNow("allowed no longer")
	}
}

// An ID that the operator lists needs no claim, so its change alone, in an object that is not Ready, moves the agent.
func TestAReferenceFollowsAListedID(t *testing.T) {
	r := newManagerRigWith(t, provided(), object("team-a", "one", t0, refSpec("listed", "env_a")), managed("Agent", "team-a", "listed", "agent_listed", false))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.apply(t, agentsGVR, managed("Agent", "team-a", "listed", "agent_a1", false))
	r.waitFor(t, "a retirement", func() bool { return r.j.count("retire team-a/one uid-team-a-one") == 1 })
	r.settled(t)
	if got := r.servedOn("team-a/one"); got != "agent_a1 env_a" {
		t.Fatalf("served on %q, want agent_a1 env_a", got)
	}
}

// An agent served through a reference stays served while its managed resource is not Ready, and is let go of when the
// managed resource is deleted.
func TestAReferenceOutlivesReadyAndNotItsObject(t *testing.T) {
	r := newManagerRigWith(t, provided(), object("team-a", "one", t0, refSpec("supervisor", "env_a")),
		managed("Agent", "team-a", "supervisor", "agent_x1", true))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.apply(t, agentsGVR, managed("Agent", "team-a", "supervisor", "agent_x1", false))
	r.waitFor(t, "the informer to read it", func() bool { return !r.m.provider.agents.view().objects["team-a/supervisor"].ready })
	r.passed(t)
	if !r.routed("team-a/one") {
		t.Fatal("the agent is not served while its managed resource is not Ready")
	}
	r.delete(t, agentsGVR, "team-a", "supervisor")
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	r.waitFor(t, "the agent removed", func() bool { return r.j.count("remove team-a/one uid-team-a-one") == 1 })
}

// newCluster is a cluster with the provider's CRDs and objs, the store of a replica on it, and a clock, for rigs made
// after it; its own Manager is closed.
func newCluster(t *testing.T, objs ...*unstructured.Unstructured) *managerRig {
	t.Helper()
	r := newStandbyRigWith(t, provided(), objs...)
	r.m.Close()
	return r
}

// served are team-a's agents as a leader that served them left them: literal, and one, which references the Agent name,
// not Ready now, whose ID is agent_x1.
func served(name string) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{accepted(object("team-a", "one", t0, refSpec(name, "env_a"))),
		accepted(object("team-a", "literal", t0, spec("agent_a1", "env_a"))), managed("Agent", "team-a", name, "agent_x1", false)}
}

// seen waits until the informer of the provider's Agents has key.
func (r *managerRig) seen(t *testing.T, key string) {
	t.Helper()
	r.waitFor(t, "the informer to read "+key, func() bool { _, ok := r.m.provider.agents.view().objects[key]; return ok })
}

// A takeover waits for the provider's kinds when an object references them: the agents served through references are
// restored with the others in one full restore, which lets go of none of their sessions.
func TestATakeoverWaitsForTheProvidersKinds(t *testing.T) {
	cluster := newCluster(t, served("supervisor")...)
	cluster.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", cluster.clock.Now())
	cluster.reads.set(agentsGVR, errAway)
	r := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist, after: cluster})
	time.AfterFunc(200*time.Millisecond, func() { cluster.reads.set(agentsGVR, nil) })
	r.takeOver(t)
	if serve, restore := r.index("serve team-a/one uid-team-a-one"), r.index("restore"); serve < 0 || restore < serve {
		t.Fatalf("events %q, want the agent served, then one full restore", r.j.all())
	}
	if !r.routed("team-a/one") {
		t.Fatal("the agent is not routed after the takeover")
	}
}

// Past the wait, a takeover serves the agents that need no reference, and lets go of nothing of one whose reference it
// could not read: no full restore runs, which would archive its sessions. The agent is restored, and served, once the
// reference can be read. What cannot be read is the provider's kind, or the claims in the store.
func TestATakeoverKeepsTheSessionsOfAReferenceItCannotRead(t *testing.T) {
	lists := func(failure error) func(*managerRig) func() {
		return func(r *managerRig) func() {
			r.reads.set(agentsGVR, failure)
			return func() { r.reads.set(agentsGVR, nil) }
		}
	}
	for _, tc := range []struct {
		name  string
		spoil func(r *managerRig) (mend func())
	}{
		{"the API server does not list the kind", lists(errAway)},
		{"the kind is denied", lists(errDenied)},
		{"the kind is not served at the version read", lists(errNotServed)},
		{"the claims cannot be read", func(r *managerRig) func() {
			r.claims.fail(errStore, nil)
			return func() { r.claims.fail(nil, nil) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newCluster(t, served("supervisor")...)
			cluster.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", cluster.clock.Now())
			mend := tc.spoil(cluster)
			r := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist, syncWait: time.Second, after: cluster})
			r.takeOver(t)
			r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
			if !r.routed("team-a/literal") || r.routed("team-a/one") {
				t.Fatalf("the literal agent routed %v, the referencing one %v; want only the literal one", r.routed("team-a/literal"), r.routed("team-a/one"))
			}
			if r.index("restore team-a/literal uid-team-a-literal") < 0 || r.index("restore") >= 0 {
				t.Fatalf("events %q, want the literal agent restored alone", r.j.all())
			}
			mend()
			r.waitFor(t, "the referencing agent routed", func() bool { r.clock.advance(time.Second); return r.routed("team-a/one") })
			if r.index("restore team-a/one uid-team-a-one") < 0 {
				t.Fatalf("events %q, want the referencing agent restored", r.j.all())
			}
			r.unwanted(t, "remove ", "purge ", "retire ", "restore")
		})
	}
}

// The wait for the provider's kinds is only for a reference: with none, a takeover does not wait for them.
func TestATakeoverWithNoReferenceDoesNotWait(t *testing.T) {
	cluster := newCluster(t, object("team-a", "literal", t0, spec("agent_a1", "env_a")))
	cluster.reads.set(agentsGVR, errAway)
	r := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist, syncWait: time.Hour, after: cluster})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := r.m.Restore(ctx); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if r.index("restore") < 0 || !r.routed("team-a/literal") {
		t.Fatalf("events %q, want a full restore", r.j.all())
	}
}

// Claims that cannot be read keep those last read: an agent served through a reference stays served, and a reference to
// an ID never seen is held back, not decided.
func TestClaimsThatCannotBeReadAreKept(t *testing.T) {
	r := newManagerRigWith(t, provided(), served("supervisor")...)
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady) // not Ready, so not claimed
	r.apply(t, agentsGVR, managed("Agent", "team-a", "supervisor", "agent_x1", true))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.claims.fail(errStore, errStore)
	r.hours(t, 30)
	if !r.routed("team-a/one") {
		t.Fatal("the agent is not served while the claims cannot be read")
	}
	if n := strings.Count(r.log.String(), "read the claims"); n != 1 {
		t.Fatalf("the failure is logged %d times, want once", n)
	}
	r.claims.fail(nil, nil)
	r.hours(t, 2)
	if got := r.claims.holder(t, "agent_x1"); got != "team-a" {
		t.Fatalf("agent_x1 is claimed by %q, want team-a", got)
	}
	r.unwanted(t, "remove ", "retire ", "purge ")
}

// A write of a claim as seen that fails lets no claim lapse in that pass: the claim just carried would be among them.
func TestNoClaimLapsesWhileTheWritesFail(t *testing.T) {
	r := newManagerRigWith(t, provided(), served("supervisor")...)
	r.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", r.clock.Now())
	r.hours(t, 2)
	r.claims.fail(nil, errStore)
	r.hours(t, 48)
	if got := r.claims.holder(t, "agent_x1"); got != "team-a" {
		t.Fatalf("agent_x1 is claimed by %q, want team-a", got)
	}
	r.claims.fail(nil, nil)
	r.passed(t)
	if got := r.claims.holder(t, "agent_x1"); got != "team-a" || !r.routed("team-a/one") {
		t.Fatalf("after the writes succeed again, agent_x1 is claimed by %q, and the agent routed %v", got, r.routed("team-a/one"))
	}
}

// After more than a day with no leader, the next one lets nothing lapse that is carried, and nothing at all in its first
// hour: an ID whose managed resource is made again in that time is still its namespace's. Past it, what nothing carries
// lapses.
func TestNothingLapsesStraightAfterALeaderGap(t *testing.T) {
	cluster := newCluster(t, served("supervisor")...)
	gap := cluster.clock.Now().Add(-72 * time.Hour)
	cluster.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", gap)
	cluster.claims.seed(t, store.ClaimAgent, "agent_late", "team-a", gap)
	cluster.claims.seed(t, store.ClaimAgent, "agent_gone", "team-a", gap)
	cluster.claims.seed(t, store.ClaimEnvironment, "env_gone", "team-a", gap)
	r := newManagerRigWith(t, rigOptions{allowlist: referencesAllowlist, after: cluster})
	if !r.routed("team-a/one") || r.index("restore") < 0 {
		t.Fatalf("events %q, want the referencing agent served by the takeover", r.j.all())
	}
	for range 50 {
		r.passed(t)
	}
	for _, id := range []string{"agent_x1", "agent_late", "agent_gone", "env_gone"} {
		if got := r.claims.holder(t, id); got != "team-a" {
			t.Fatalf("%s is claimed by %q within an hour of the takeover, want team-a", id, got)
		}
	}
	r.apply(t, agentsGVR, managed("Agent", "team-a", "late", "agent_late", false))
	r.seen(t, "team-a/late")
	r.hours(t, 1)
	want := map[string]string{"agent_x1": "team-a", "agent_late": "team-a", "agent_gone": "", "env_gone": ""}
	for id, ns := range want {
		if got := r.claims.holder(t, id); got != ns {
			t.Fatalf("%s is claimed by %q an hour later, want %q", id, got, ns)
		}
	}
	r.unwanted(t, "remove ", "retire ", "purge ")
}

// A standby that watched for days with no leader takes over as a replica just started does: it reads the claims at once,
// the last leader's latest included, and lets nothing lapse in its first hour, though it has read the kind for longer.
func TestAStandbyTakesOverAfterALeaderGap(t *testing.T) {
	r := newStandbyRigWith(t, provided(), served("supervisor")...)
	r.claims.seed(t, store.ClaimAgent, "agent_gone", "team-a", r.clock.Now())
	r.hours(t, 72)
	r.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", r.clock.Now())
	r.takeOver(t)
	if !r.routed("team-a/one") || r.index("restore") < 0 {
		t.Fatalf("events %q, want the agent served and fully restored by the claim made since the standby's last read", r.j.all())
	}
	r.passed(t)
	if got := r.claims.holder(t, "agent_gone"); got != "team-a" {
		t.Fatalf("agent_gone is claimed by %q straight after the takeover, want team-a", got)
	}
	r.hours(t, 1)
	if got := r.claims.holder(t, "agent_gone"); got != "" {
		t.Fatalf("agent_gone is claimed by %q an hour later, want no claim", got)
	}
}

// While a kind cannot be observed none of its claims lapses, however long, and the other kind's still do.
func TestNothingLapsesWhileAKindCannotBeObserved(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, r *managerRig)
	}{
		{"its CRD is deleted", func(t *testing.T, r *managerRig) {
			r.delete(t, crdGVR, "", agentsCRD)
			r.waitFor(t, "the kind found absent", func() bool { return r.m.provider.agents.view().state == kindAbsent })
		}},
		{"its informer fails", func(_ *testing.T, r *managerRig) {
			r.m.provider.agents.watch.failing.Store(true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newManagerRigWith(t, provided(), object("team-a", "literal", t0, spec("agent_a1", "env_a")))
			r.claims.seed(t, store.ClaimAgent, "agent_gone", "team-a", r.clock.Now())
			r.claims.seed(t, store.ClaimEnvironment, "env_gone", "team-a", r.clock.Now())
			r.hours(t, 2)
			tc.spoil(t, r)
			r.hours(t, 72)
			if a, e := r.claims.holder(t, "agent_gone"), r.claims.holder(t, "env_gone"); a != "team-a" || e != "" {
				t.Fatalf("the agent is claimed by %q and the environment by %q; want team-a, and the environment's lapsed", a, e)
			}
		})
	}
}

// A claim outlives its last carrier by at least a day, and then lapses, and the ID is the next namespace's to claim.
func TestAClaimLapsesADayAfterItsLastCarrier(t *testing.T) {
	r := newManagerRigWith(t, provided(), managed("Agent", "team-a", "supervisor", "agent_x1", true))
	r.waitFor(t, "the claim", func() bool { return r.claims.holder(t, "agent_x1") == "team-a" })
	r.hours(t, 3)
	r.delete(t, agentsGVR, "team-a", "supervisor")
	r.waitFor(t, "the informer to see it", func() bool { return len(r.m.provider.agents.view().objects) == 0 })
	r.apply(t, agentsGVR, managed("Agent", "team-b", "adopted", "agent_x1", true))
	r.seen(t, "team-b/adopted")
	r.hours(t, 23)
	if got := r.claims.holder(t, "agent_x1"); got != "team-a" {
		t.Fatalf("within a day the ID is claimed by %q, want team-a", got)
	}
	r.hours(t, 3)
	r.passed(t) // the pass after the one that let it lapse
	if got := r.claims.holder(t, "agent_x1"); got != "team-b" {
		t.Fatalf("past a day the ID is claimed by %q, want team-b", got)
	}
}

// A carried claim is written as seen once an hour, and not at each pass.
func TestACarriedClaimIsWrittenHourly(t *testing.T) {
	r := newManagerRigWith(t, provided(), managed("Agent", "team-a", "supervisor", "agent_x1", true))
	r.waitFor(t, "the claim", func() bool { return r.claims.holder(t, "agent_x1") == "team-a" })
	r.settled(t)
	_, before := r.claims.counts()
	for range 59 {
		r.passed(t)
	}
	if _, n := r.claims.counts(); n != before {
		t.Fatalf("%d writes within the hour, want none", n-before)
	}
	r.passed(t)
	if _, n := r.claims.counts(); n != before+1 {
		t.Fatalf("%d writes at the hour, want 1", n-before)
	}
}

// A namespace that writes another's ID into its own managed resource's external name is refused with IDClaimed, though
// the resource is Ready, and after a restart too, when the holder's own is not Ready or gone. The holder stays served.
func TestAnAdoptedIDIsRefused(t *testing.T) {
	r := newManagerRigWith(t, provided(), object("team-a", "one", t0, refSpec("supervisor", "env_a")),
		managed("Agent", "team-a", "supervisor", "agent_x1", true))
	r.waitFor(t, "the holder routed", func() bool { return r.routed("team-a/one") })
	r.apply(t, agentsGVR, managed("Agent", "team-b", "adopted", "agent_x1", true))
	r.apply(t, GVR, object("team-b", "thief", t0, refSpec("adopted", "env_b")))
	r.waitReason(t, "team-b/thief", ReasonIDClaimed)
	r.passed(t)
	if r.routed("team-b/thief") || !r.routed("team-a/one") {
		t.Fatalf("the adopter routed %v, the holder %v; want only the holder", r.routed("team-b/thief"), r.routed("team-a/one"))
	}

	// The holder's is not Ready at the restart, and then gone: the adopter is the only one Ready.
	r.apply(t, agentsGVR, managed("Agent", "team-a", "supervisor", "agent_x1", false))
	r.m.Close()
	again := newManagerRigWith(t, rigOptions{allowlist: referencesAllowlist, after: r})
	if got := again.reason("team-b/thief"); got != ReasonIDClaimed || again.routed("team-b/thief") || !again.routed("team-a/one") {
		t.Fatalf("after a restart the adopter's reason is %q, routed %v, the holder routed %v", got, again.routed("team-b/thief"), again.routed("team-a/one"))
	}
	again.delete(t, agentsGVR, "team-a", "supervisor")
	again.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	again.hours(t, 12)
	if got := again.reason("team-b/thief"); got != ReasonIDClaimed {
		t.Fatalf("with the holder's resource gone the adopter's reason is %q, want %s", got, ReasonIDClaimed)
	}
	for _, rig := range []*managerRig{r, again} {
		if msg := rig.m.snap.Load().verdicts["team-b/thief"].message; strings.Contains(msg, "team-a") || strings.Contains(msg, "agent_x1") {
			t.Fatalf("the message %q names the holder or the ID", msg)
		}
		for line := range strings.Lines(rig.log.String()) {
			if strings.Contains(line, "agent_x1") && strings.Contains(line, "team-a") {
				t.Fatalf("the log names the holder of an ID: %s", line)
			}
		}
	}
}

// Two namespaces whose Ready resources carry an ID that nobody holds, first seen at once, are both refused, and stay so
// while both carry it, though one is no longer Ready. The ID is the other's once one lets go of it.
func TestATieRefusesBoth(t *testing.T) {
	r := newManagerRigWith(t, provided(), tied(true, true)...)
	r.settled(t)
	r.refusesBoth(t, "at first")
	r.ready(t, "team-b", false)
	r.hours(t, 3)
	r.refusesBoth(t, "with one not Ready")
	r.apply(t, agentsGVR, managed("Agent", "team-b", "mine", "agent_x2", true))
	r.waitFor(t, "both routed", func() bool { return r.routed("team-a/one") && r.routed("team-b/two") })
	r.settled(t) // the status is published just after the route
	if a, b := r.servedOn("team-a/one"), r.servedOn("team-b/two"); a != "agent_x1 env_a" || b != "agent_x2 env_b" {
		t.Fatalf("served on %q and %q, want each on its own", a, b)
	}
}

// tied are two namespaces that each reference an Agent of their own, mine, with the ID agent_x1.
func tied(readyA, readyB bool) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{object("team-a", "one", t0, refSpec("mine", "env_a")), object("team-b", "two", t0, refSpec("mine", "env_b")),
		managed("Agent", "team-a", "mine", "agent_x1", readyA), managed("Agent", "team-b", "mine", "agent_x1", readyB)}
}

// refusesBoth fails the test unless tied's two are refused with IDClaimed, and nothing holds the ID.
func (r *managerRig) refusesBoth(t *testing.T, when string) {
	t.Helper()
	a, b, holder := r.reason("team-a/one"), r.reason("team-b/two"), r.claims.holder(t, "agent_x1")
	if a != ReasonIDClaimed || b != ReasonIDClaimed || holder != "" {
		t.Fatalf("%s the reasons are %q and %q, and the ID is claimed by %q; want both %s, and no claim", when, a, b, holder, ReasonIDClaimed)
	}
}

// ready makes ns's Agent mine, whose ID is agent_x1, Ready or not, and waits until the rig's informer has read it.
func (r *managerRig) ready(t *testing.T, ns string, ready bool) {
	t.Helper()
	r.apply(t, agentsGVR, managed("Agent", ns, "mine", "agent_x1", ready))
	r.waitFor(t, "the informer to read it", func() bool { return r.m.provider.agents.view().objects[ns+"/mine"].ready == ready })
}

// A tie is not in the store, and yet a replica that reads the kind for the first time once one side alone is Ready
// gives the ID to neither: one that has restarted, one that was started as a standby beside the leader, and one that
// saw neither side Ready at first. The ID is the side's left once the other lets go of it.
func TestATieOutlivesItsLeader(t *testing.T) {
	for _, tc := range []struct {
		name string
		next func(t *testing.T, r *managerRig) *managerRig
	}{
		{"the leader restarts", func(t *testing.T, r *managerRig) *managerRig {
			r.ready(t, "team-a", false)
			r.m.Close()
			return newManagerRigWith(t, rigOptions{allowlist: referencesAllowlist, after: r})
		}},
		{"a standby that started after the change takes over", func(t *testing.T, r *managerRig) *managerRig {
			r.ready(t, "team-a", false)
			standby := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist, after: r})
			standby.seen(t, "team-b/mine")
			standby.hours(t, 2)
			r.m.Close()
			standby.takeOver(t)
			return standby
		}},
		{"the leader restarts with neither Ready", func(t *testing.T, r *managerRig) *managerRig {
			r.ready(t, "team-a", false)
			r.ready(t, "team-b", false)
			r.m.Close()
			again := newManagerRigWith(t, rigOptions{allowlist: referencesAllowlist, after: r})
			again.passed(t)
			again.ready(t, "team-b", true)
			return again
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newManagerRigWith(t, provided(), tied(true, true)...)
			r.passed(t)
			r.refusesBoth(t, "at first")
			next := tc.next(t, r)
			next.hours(t, 3)
			next.refusesBoth(t, "under the next leader")
			next.delete(t, agentsGVR, "team-a", "mine")
			next.waitFor(t, "the side left routed", func() bool { return next.routed("team-b/two") })
			if got := next.claims.holder(t, "agent_x1"); got != "team-b" {
				t.Fatalf("agent_x1 is claimed by %q once team-a lets go of it, want team-b", got)
			}
		})
	}
}

// A tie ends when one side lets go of the ID, though the side left is not Ready: that one then waits to be.
func TestATieEndsWhenOneSideLetsGo(t *testing.T) {
	r := newManagerRigWith(t, provided(), tied(true, false)...)
	r.refusesBoth(t, "at first")
	r.delete(t, agentsGVR, "team-a", "mine")
	r.waitReason(t, "team-b/two", ReasonReferenceNotReady)
	r.ready(t, "team-b", true)
	r.waitFor(t, "the side left routed", func() bool { return r.routed("team-b/two") })
}

// A kind that was not read for a time is read as at first: an ID that two namespaces carry by then is a tie, though one
// alone is Ready.
func TestATieIsFoundWhenAKindIsReadAgain(t *testing.T) {
	r := newManagerRigWith(t, provided(), object("team-a", "one", t0, refSpec("mine", "env_a")), object("team-b", "two", t0, refSpec("mine", "env_b")))
	r.passed(t)
	r.delete(t, crdGVR, "", agentsCRD)
	r.waitFor(t, "the kind found absent", func() bool { return r.m.provider.agents.view().state == kindAbsent })
	r.passed(t)
	r.apply(t, agentsGVR, managed("Agent", "team-a", "mine", "agent_x1", false))
	r.apply(t, agentsGVR, managed("Agent", "team-b", "mine", "agent_x1", true))
	r.apply(t, crdGVR, crd(agentsCRD))
	r.waitFor(t, "the kind read", func() bool { return r.m.provider.agents.view().state == kindRead })
	r.hours(t, 3)
	r.refusesBoth(t, "once the kind is read again")
}

// Two namespaces whose resources become Ready with an ID between two passes, long after the first, are a tie too, also
// once one alone is Ready.
func TestTwoReadyInOnePassAreATie(t *testing.T) {
	r := newManagerRigWith(t, provided(), object("team-a", "one", t0, refSpec("mine", "env_a")), object("team-b", "two", t0, refSpec("mine", "env_b")))
	r.passed(t)
	// The loop is held while both changes reach the informer, so that one pass reads them both.
	held, proceed := make(chan struct{}), make(chan struct{})
	go r.m.do(context.Background(), func() { close(held); <-proceed })
	<-held
	r.ready(t, "team-a", true)
	r.ready(t, "team-b", true)
	close(proceed)
	r.passed(t)
	r.refusesBoth(t, "at first")
	r.ready(t, "team-a", false)
	r.hours(t, 3)
	r.refusesBoth(t, "with one not Ready")
}

// A namespace that becomes Ready with an ID, and then another, while nothing can be claimed contend for it, though one
// alone is Ready once something can: while the store fails, and while a standby watches with no leader.
func TestWhatWasReadyWhileNothingCouldBeClaimedIsATie(t *testing.T) {
	objs := []*unstructured.Unstructured{object("team-a", "one", t0, refSpec("mine", "env_a")), object("team-b", "two", t0, refSpec("mine", "env_b"))}
	inTurn := func(t *testing.T, r *managerRig) {
		t.Helper()
		r.ready(t, "team-a", true)
		r.passed(t)
		r.ready(t, "team-a", false)
		r.passed(t)
		r.ready(t, "team-b", true)
		r.passed(t)
	}
	for _, tc := range []struct {
		name        string
		read, write error
	}{
		{"the store fails", errStore, errStore},
		{"the writes alone fail", nil, errStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newManagerRigWith(t, provided(), objs...)
			r.passed(t)
			r.claims.fail(tc.read, tc.write)
			inTurn(t, r)
			r.claims.fail(nil, nil)
			r.hours(t, 3)
			r.refusesBoth(t, "once the store answers")
		})
	}
	t.Run("no leader", func(t *testing.T) {
		r := newStandbyRigWith(t, provided(), objs...)
		r.passed(t)
		inTurn(t, r)
		r.takeOver(t)
		r.hours(t, 3)
		r.refusesBoth(t, "after the takeover")
	})
}

// What a namespace holds stays its own across a takeover and a failure of the store, though another carries it on a
// Ready resource and its own is not Ready.
func TestAHeldIDIsNoTieAtAFirstPass(t *testing.T) {
	r := newStandbyRigWith(t, provided(), tied(false, true)...)
	r.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", r.clock.Now())
	r.passed(t)
	check := func(when string) {
		t.Helper()
		r.passed(t)
		if !r.routed("team-a/one") || r.reason("team-b/two") != ReasonIDClaimed || r.claims.holder(t, "agent_x1") != "team-a" {
			t.Fatalf("%s the holder is routed %v, and the other's reason is %q; want the holder served alone", when, r.routed("team-a/one"), r.reason("team-b/two"))
		}
	}
	r.takeOver(t)
	check("after the takeover")
	r.claims.fail(errStore, errStore)
	check("while the store fails")
	r.claims.fail(nil, nil)
	check("once the store answers")
	r.unwanted(t, "remove ", "purge ", "retire ")
}

// After the first pass an ID is the one namespace's that carries it on a Ready resource, though another carries it on
// one that is not: only Ready resources contend.
func TestAnIDIsTheReadyNamespacesAfterTheFirstPass(t *testing.T) {
	r := newManagerRigWith(t, provided(), object("team-b", "two", t0, refSpec("mine", "env_b")))
	r.passed(t)
	r.ready(t, "team-a", false)
	r.passed(t)
	r.ready(t, "team-b", true)
	r.waitFor(t, "the ready one routed", func() bool { return r.routed("team-b/two") })
	if got := r.claims.holder(t, "agent_x1"); got != "team-b" {
		t.Fatalf("agent_x1 is claimed by %q, want team-b", got)
	}
}

// An operator ends a tie by listing the ID for one of the two namespaces, which is served on it and claims it.
func TestAListedIDIsNoTie(t *testing.T) {
	cluster := newStandbyRigWith(t, provided(), tied(true, true)...)
	cluster.m.Close()
	listed := strings.Replace(referencesAllowlist, `"agent_listed"`, `"agent_listed", "agent_x1"`, 1)
	r := newManagerRigWith(t, rigOptions{allowlist: listed, after: cluster})
	r.waitFor(t, "the one listed routed", func() bool { return r.routed("team-a/one") })
	r.passed(t)
	if got := r.claims.holder(t, "agent_x1"); got != "team-a" || r.reason("team-b/two") != ReasonIDClaimed {
		t.Fatalf("agent_x1 is claimed by %q, and the other's reason is %q; want team-a, and %s", got, r.reason("team-b/two"), ReasonIDClaimed)
	}
}

// A Ready resource that is being deleted claims nothing.
func TestAResourceBeingDeletedClaimsNothing(t *testing.T) {
	going := managed("Agent", "team-a", "mine", "agent_x1", true)
	now := metav1.NewTime(t0)
	going.SetDeletionTimestamp(&now)
	going.SetFinalizers([]string{"finalizer.managedresource.crossplane.io"})
	r := newManagerRigWith(t, provided(), going)
	r.seen(t, "team-a/mine")
	r.hours(t, 2)
	if got := r.claims.holder(t, "agent_x1"); got != "" {
		t.Fatalf("agent_x1 is claimed by %q, want no claim", got)
	}
}

// The log of a claim that the store could not write has neither the ID nor the namespace.
func TestAFailedClaimIsLoggedWithoutTheID(t *testing.T) {
	r := newStandbyRigWith(t, provided(), managed("Agent", "team-a", "mine", "agent_x1", true))
	r.claims.breakWrites(t)
	r.takeOver(t)
	const failed = "write the claims of Claude Managed Agents IDs"
	r.waitFor(t, "the failure logged", func() bool { return strings.Contains(r.log.String(), failed) })
	for line := range strings.Lines(r.log.String()) {
		if strings.Contains(line, failed) && (strings.Contains(line, "agent_x1") || strings.Contains(line, "team-a") || !strings.Contains(line, "closed")) {
			t.Fatalf("the log of the failed write is %s, want the store's error, with no ID and no namespace", line)
		}
	}
}

// Once a kind is read, a probe of its CRD that fails, or is denied, changes nothing: the agents served through it stay
// routed, with their sessions.
func TestAFailedProbeKeepsWhatIsServed(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"the API server does not answer", errAway},
		{"the CRD is denied", apierrors.NewForbidden(crdGVR.GroupResource(), agentsCRD, errors.New("RBAC: access denied"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newManagerRigWith(t, providedOwn(), object("team-a", "one", t0, refSpec("supervisor", "sandbox")),
				managed("Agent", "team-a", "supervisor", "agent_x1", true), managed("Environment", "team-a", "sandbox", "env_x1", true))
			r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
			r.reads.set(crdGVR, tc.err)
			r.waitFor(t, "three probes of each kind to fail", func() bool { return r.reads.failures(crdGVR) >= 8 })
			r.passed(t)
			if !r.routed("team-a/one") || strings.Contains(r.log.String(), "stopped serving") {
				t.Fatalf("the agent is routed %v; want it served throughout; log:\n%s", r.routed("team-a/one"), r.log.String())
			}
			r.unwanted(t, "close ", "remove ", "retire ", "purge ")
		})
	}
}

// An agent served by its ID whose spec changes, during a lead, to a reference that cannot be read keeps its sessions
// and its running turns: it is only not routed. Once the reference can be read it is routed again, with nothing restored
// or purged, and its sessions are retired when the ID is another. One refused for good meanwhile, or gone, is removed.
func TestAChangeToAReferenceThatCannotBeReadKeepsTheSessions(t *testing.T) {
	kind := func(r *managerRig, err error) { r.reads.set(agentsGVR, err) }
	const uid = "team-a/one uid-team-a-one"
	mended := func(retired int) func(*testing.T, *managerRig, func(*managerRig, error)) {
		return func(t *testing.T, r *managerRig, spoil func(*managerRig, error)) {
			spoil(r, nil)
			r.waitFor(t, "the agent routed again", func() bool { r.clock.advance(time.Second); return r.routed("team-a/one") })
			r.settled(t)
			r.unwanted(t, "close team-a/one routed=false", "close team-a/one routed=true", "remove ", "purge ", "restore "+uid)
			if got := r.j.count("retire " + uid); got != retired {
				t.Fatalf("%d retirements, want %d; events %q", got, retired, r.j.all())
			}
		}
	}
	for _, tc := range []struct {
		name, id string
		spoil    func(r *managerRig, err error)
		err      error
		then     func(t *testing.T, r *managerRig, spoil func(*managerRig, error))
	}{
		{"the kind is denied, then read with the same ID", "agent_a1", kind, errDenied, mended(0)},
		{"the kind is not answered, then read with the same ID", "agent_a1", kind, errAway, mended(0)},
		{"the kind is denied, then read with another ID", "agent_x1", kind, errDenied, mended(1)},
		{"the claims are not read, then are, with another ID", "agent_x1", func(r *managerRig, err error) { r.claims.fail(err, err) }, errStore, mended(1)},
		{"the kind is denied, and the object deleted", "agent_a1", kind, errDenied, func(t *testing.T, r *managerRig, _ func(*managerRig, error)) {
			r.delete(t, GVR, "team-a", "one")
			r.waitFor(t, "the agent removed", func() bool { return r.j.count("remove "+uid) == 1 })
			r.unwanted(t, "close team-a/one routed=true")
		}},
		{"the kind is denied, and the object made again", "agent_a1", kind, errDenied, func(t *testing.T, r *managerRig, _ func(*managerRig, error)) {
			again := object("team-a", "one", t0, refSpec("supervisor", "env_a"))
			again.SetUID("uid-again")
			r.apply(t, GVR, again)
			r.waitFor(t, "the agent removed", func() bool { return r.j.count("remove "+uid) == 1 })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist}, object("team-a", "one", t0, spec("agent_a1", "env_a")),
				managed("Agent", "team-a", "supervisor", tc.id, true))
			tc.spoil(r, tc.err)
			r.apply(t, crdGVR, crd(agentsCRD))
			r.apply(t, crdGVR, crd(environmentsCRD))
			r.takeOver(t)
			r.waitFor(t, "the kinds looked for", func() bool {
				s := r.m.provider.agents.view().state
				return s != kindUnknown && s != kindAbsent && s != kindSyncing
			})
			edited := object("team-a", "one", t0, refSpec("supervisor", "env_a"))
			edited.SetGeneration(2)
			r.apply(t, GVR, edited)
			r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
			r.passed(t)
			if r.routed("team-a/one") {
				t.Fatal("the agent is routed on a reference that was not read")
			}
			r.unwanted(t, "close ", "remove ", "purge ", "retire ")
			tc.then(t, r, tc.spoil)
		})
	}
}

// relist makes content the rig's allowlist, and passes with it.
func (r *managerRig) relist(t *testing.T, content string) {
	t.Helper()
	changed := r.m.opts.Allowlist.Changed()
	if err := os.WriteFile(r.allowFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go r.m.opts.Allowlist.Watch(ctx, 10*time.Millisecond, slog.New(slog.DiscardHandler))
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("the allowlist was not reloaded")
	}
	r.passed(t)
}

// An agent whose reference cannot be read keeps its sessions and running turns only while the allowlist lets the
// namespace use what it was served on: one whose old agent, environment or vault the operator takes away is removed.
func TestAnAgentKeptForAReferenceIsRemovedOnceItsIDsAreNotAllowed(t *testing.T) {
	const uid = "team-a/one uid-team-a-one"
	entry := func(agent, env, vault string) string {
		return ownEnvironments(fmt.Sprintf(`{"team-a": {"agentIds": [%q], "environmentIds": [%q], "vaultIds": [%q], "agentReferences": {"models": ["claude-opus-5-5"]}}}`, agent, env, vault))
	}
	for _, tc := range []struct {
		name, allowlist string
		removed         int
	}{
		{"the agent", entry("agent_a2", "env_a", "vlt_a1"), 1},
		{"the environment", entry("agent_a1", "env_b", "vlt_a1"), 1},
		{"the vault", entry("agent_a1", "env_a", "vlt_b"), 1},
		{"nothing it uses", entry("agent_a1", "env_a", "vlt_a1"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newManagerRigWith(t, rigOptions{allowlist: ownEnvironments(referencesAllowlist)}, object("team-a", "one", t0, spec("agent_a1", "env_a", "vlt_a1")))
			r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
			for gvr, name := range map[schema.GroupVersionResource]string{agentsGVR: agentsCRD, environmentsGVR: environmentsCRD} {
				r.reads.set(gvr, errDenied)
				r.apply(t, crdGVR, crd(name))
			}
			r.waitFor(t, "the kinds found denied", func() bool {
				return r.m.provider.agents.view().state == kindDenied && r.m.provider.environments.view().state == kindDenied
			})
			edited := object("team-a", "one", t0, refSpec("supervisor", "sandbox"))
			edited.SetGeneration(2)
			r.apply(t, GVR, edited)
			r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
			r.passed(t)
			r.unwanted(t, "close ", "remove ")
			r.relist(t, tc.allowlist)
			if got := r.j.count("remove " + uid); got != tc.removed || r.reason("team-a/one") != ReasonReferenceNotReady {
				t.Fatalf("%d removals, want %d; the reason is %q; events %q", got, tc.removed, r.reason("team-a/one"), r.j.all())
			}
		})
	}
}

// A standby keeps nothing of an agent whose spec changes to a reference that it cannot read, so its takeover does not
// serve the agent as it was, and keeps its sessions.
func TestAStandbyDropsAnAgentWhoseReferenceCannotBeRead(t *testing.T) {
	r := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist}, object("team-a", "one", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.reads.set(agentsGVR, errDenied)
	r.apply(t, crdGVR, crd(agentsCRD))
	r.waitFor(t, "the kind found denied", func() bool { return r.m.provider.agents.view().state == kindDenied })
	edited := object("team-a", "one", t0, refSpec("supervisor", "env_a"))
	edited.SetGeneration(2)
	r.apply(t, GVR, edited)
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	r.takeOver(t)
	if r.routed("team-a/one") {
		t.Fatal("the agent is routed on a reference that was not read")
	}
	r.unwanted(t, "serve ", "remove ", "purge ", "restore")
}

// An agent not restored yet when its reference cannot be read is restored before it is routed.
func TestAnAgentNotRestoredIsNotRoutedOnceItsReferenceIsRead(t *testing.T) {
	r := newManagerRigWith(t, rigOptions{allowlist: referencesAllowlist})
	r.reads.set(agentsGVR, errDenied)
	r.apply(t, crdGVR, crd(agentsCRD))
	r.waitFor(t, "the kind found denied", func() bool { return r.m.provider.agents.view().state == kindDenied })
	r.owners.failRestores(errors.New("the workspace is away"))
	r.apply(t, agentsGVR, managed("Agent", "team-a", "supervisor", "agent_a1", true))
	r.apply(t, GVR, object("team-a", "one", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "a restore that fails", func() bool { return r.index("restore team-a/one uid-team-a-one") >= 0 })
	edited := object("team-a", "one", t0, refSpec("supervisor", "env_a"))
	edited.SetGeneration(2)
	r.apply(t, GVR, edited)
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	r.reads.set(agentsGVR, nil)
	r.waitReason(t, "team-a/one", "")
	r.passed(t)
	if r.routed("team-a/one") {
		t.Fatal("the agent is routed, and its sessions were never restored")
	}
	r.owners.failRestores(nil)
	r.waitFor(t, "the agent routed", func() bool { return r.routed("team-a/one") })
}

// At the cap, an agent whose ID is replaced by one that is not Ready yet keeps its place, and is served in it once the
// object is Ready with the new ID, ahead of an older agent that waits.
func TestAReplacedIDKeepsThePlaceAtTheCap(t *testing.T) {
	o := provided()
	o.maxAgents = 1
	r := newManagerRigWith(t, o, object("team-a", "one", t0.Add(time.Hour), refSpec("supervisor", "env_a")), managed("Agent", "team-a", "supervisor", "agent_x1", true))
	r.waitFor(t, "one routed", func() bool { return r.routed("team-a/one") })
	r.apply(t, GVR, object("team-a", "older", t0, spec("agent_a1", "env_a")))
	r.waitReason(t, "team-a/older", ReasonAgentLimitReached)
	r.apply(t, agentsGVR, managed("Agent", "team-a", "supervisor", "agent_x2", false))
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	r.passed(t)
	if got := r.reason("team-a/older"); got != ReasonAgentLimitReached || r.routed("team-a/one") {
		t.Fatalf("while the new ID is not Ready the older agent's reason is %q, and the agent routed %v; want %s, and not routed", got, r.routed("team-a/one"), ReasonAgentLimitReached)
	}
	r.apply(t, agentsGVR, managed("Agent", "team-a", "supervisor", "agent_x2", true))
	r.waitFor(t, "one routed again", func() bool { return r.routed("team-a/one") })
	r.settled(t) // the status is published just after the route
	if got := r.servedOn("team-a/one"); got != "agent_x2 env_a" || r.reason("team-a/older") != ReasonAgentLimitReached {
		t.Fatalf("served on %q, and the older agent's reason is %q; want agent_x2 env_a, and %s", got, r.reason("team-a/older"), ReasonAgentLimitReached)
	}
}

// An ID that the operator lists for another namespace is not claimed by one that adopts it, so that it is not the
// adopter's once the operator lists it no longer.
func TestAnIDListedForAnotherIsNotClaimed(t *testing.T) {
	r := newManagerRigWith(t, provided(), object("team-a", "one", t0, refSpec("adopted", "env_a")),
		managed("Agent", "team-a", "adopted", "agent_b", true))
	r.hours(t, 2)
	if got := r.claims.holder(t, "agent_b"); got != "" || r.reason("team-a/one") != ReasonIDClaimed {
		t.Fatalf("the ID is claimed by %q, and the adopter's reason is %q; want no claim, and %s", got, r.reason("team-a/one"), ReasonIDClaimed)
	}
	r.apply(t, agentsGVR, managed("Agent", "team-b", "own", "agent_b", true))
	r.waitFor(t, "the claim", func() bool { return r.claims.holder(t, "agent_b") == "team-b" })
}

// Without the provider's CRDs, or the right to list its kinds, the add-on starts, takes over without waiting for them
// and serves literal agents; it reads the kinds once it can, with no restart, and lets go of them when they are removed.
func TestTheProvidersKindsComeAndGo(t *testing.T) {
	objs := []*unstructured.Unstructured{object("team-a", "one", t0, refSpec("supervisor", "env_a")), object("team-a", "literal", t0, spec("agent_a1", "env_a")),
		managed("Agent", "team-a", "supervisor", "agent_x1", true)}
	for _, tc := range []struct {
		name, text string
		provider   bool
		failure    error
	}{
		{"not installed", "are not installed: the cluster has no CustomResourceDefinition " + agentsCRD, false, nil},
		{"denied", "denies the add-on the right to read", true, errDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newStandbyRigWith(t, rigOptions{provider: tc.provider}, objs...)
			cluster.reads.set(agentsGVR, tc.failure)
			r := newStandbyRigWith(t, rigOptions{allowlist: referencesAllowlist, syncWait: time.Hour, after: cluster})
			r.takeOver(t)
			v := r.m.snap.Load().verdicts["team-a/one"]
			if !r.routed("team-a/literal") || v.reason != ReasonReferenceNotReady || !strings.Contains(v.message, tc.text) {
				t.Fatalf("the literal agent routed %v, the reference refused with %q %q", r.routed("team-a/literal"), v.reason, v.message)
			}
			if reads, writes := r.claims.counts(); !tc.provider && reads+writes > 0 {
				t.Fatalf("%d reads and %d writes of the claims without the kinds, want none", reads, writes)
			}
			cluster.reads.set(agentsGVR, nil)
			if !tc.provider {
				r.apply(t, crdGVR, crd(agentsCRD))
			}
			r.waitFor(t, "the reference served", func() bool { return r.routed("team-a/one") })
			r.delete(t, crdGVR, "", agentsCRD)
			r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
			r.waitFor(t, "the agent unrouted", func() bool { return !r.routed("team-a/one") })
			if !r.routed("team-a/literal") {
				t.Fatal("the literal agent is not served once the kinds are gone")
			}
			r.apply(t, crdGVR, crd(agentsCRD))
			r.waitFor(t, "the reference served again", func() bool { return r.routed("team-a/one") })
		})
	}
}

// The probes run each DefaultProbeInterval when nothing sets it, and it keeps to a minute.
func TestTheProbeIntervalIsAMinuteAtMost(t *testing.T) {
	m, err := New(Options{Client: newCluster(t).dyn, Allowlist: allowlist(t, teamAAllowlist), Claims: newRigClaims(t), MaxAgents: 1,
		PublicBase: "http://kourier.test", Owners: &fakeOwners{}, OwnerOf: func(Agent) string { return "" }, Workspace: &fakeWorkspace{}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.opts.Timings.Probe != DefaultProbeInterval || DefaultProbeInterval > time.Minute {
		t.Fatalf("the kinds are probed every %s, want every %s, and at most a minute", m.opts.Timings.Probe, DefaultProbeInterval)
	}
}

// A standby writes no claim, and selects from what the store holds: what the leader claimed reaches it within
// claimsRefresh, though nothing in the cluster changed since.
func TestAStandbyReadsTheClaimsAndWritesNone(t *testing.T) {
	r := newStandbyRigWith(t, provided(), object("team-a", "one", t0, refSpec("supervisor", "env_a")),
		managed("Agent", "team-a", "supervisor", "agent_x1", true))
	r.waitReason(t, "team-a/one", ReasonReferenceNotReady)
	r.waitFor(t, "the kinds read", r.m.provider.settled)
	r.passed(t)
	r.passed(t) // the pass that follows one that read the kinds and the claims
	if got := r.reason("team-a/one"); got != ReasonReferenceNotReady {
		t.Fatalf("with no claim the reason is %q, want %s", got, ReasonReferenceNotReady)
	}
	r.claims.seed(t, store.ClaimAgent, "agent_x1", "team-a", r.clock.Now())
	r.clock.advance(claimsRefresh)
	r.waitReason(t, "team-a/one", "")
	r.hours(t, 48)
	if _, writes := r.claims.counts(); writes != 0 {
		t.Fatalf("a standby wrote %d claims, want none", writes)
	}
}
