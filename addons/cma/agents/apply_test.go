package agents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	dynamicfake "k8s.io/client-go/dynamic/fake"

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
// purgeErr while it is set.
type fakeOwners struct {
	j        *journal
	mu       sync.Mutex
	gate     chan struct{}
	entered  chan context.Context
	purgeErr error
}

func (o *fakeOwners) Serve(a Agent) { o.j.add("serve %s %s", a.Key(), a.UID) }

func (o *fakeOwners) Restore(context.Context) error {
	o.j.add("restore")
	return nil
}

func (o *fakeOwners) RestoreAgents(_ context.Context, _ bool, as ...Agent) error {
	for _, a := range as {
		o.j.add("restore %s %s", a.Key(), a.UID)
	}
	return nil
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

// managerRig is a Manager on a fake API server holding objs, with fake owners and endpoints, that has taken over with
// lead.
type managerRig struct {
	m          *Manager
	dyn        *dynamicfake.FakeDynamicClient
	owners     *fakeOwners
	j          *journal
	lead       context.Context
	cancelLead context.CancelFunc
}

func newManagerRig(t *testing.T, objs ...*unstructured.Unstructured) *managerRig {
	t.Helper()
	crd := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition"}}
	crd.SetName(v1alpha1.CRDName)
	all := []k8sruntime.Object{crd}
	for _, o := range objs {
		all = append(all, o)
	}
	r := &managerRig{j: &journal{}}
	r.dyn = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(),
		map[schema.GroupVersionResource]string{GVR: v1alpha1.Kind + "List", crdGVR: "CustomResourceDefinitionList"}, all...)
	r.owners = &fakeOwners{j: r.j}
	m, err := New(Options{Client: r.dyn, Allowlist: allowlist(t, teamAAllowlist), MaxAgents: 100, PublicBase: "http://kourier.test",
		Owners: r.owners, OwnerOf: func(ns, name string) string { return ns + "/" + name },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Timings: Timings{Retry: 20 * time.Millisecond, SyncWait: 5 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	r.m = m
	t.Cleanup(m.Close)
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	m.mount(func(string, http.Handler) {}, func(spec runtime.EndpointSpec) (endpoint, error) {
		return &fakeEndpoint{key: spec.Card.Name, j: r.j, m: m}, nil
	})
	r.lead, r.cancelLead = context.WithCancel(context.Background())
	t.Cleanup(r.cancelLead)
	if err := m.Restore(r.lead); err != nil {
		t.Fatalf("Restore: %v", err)
	}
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

// An agent re-made under the name of one removed during the lead (another uid) is purged before it is served: while
// the purge fails it is neither served nor routed, and it is tried again.
func TestAnAgentRemadeIsPurgedBeforeItIsServed(t *testing.T) {
	r := newManagerRig(t, object("team-a", "one", t0, spec("agent_a1", "env_a")))
	r.waitFor(t, "routed", func() bool { return r.routed("team-a/one") })
	r.owners.mu.Lock()
	r.owners.purgeErr = errors.New("a session is still held")
	r.owners.mu.Unlock()
	obj, err := r.dyn.Tracker().Get(GVR, "team-a", "one")
	if err != nil {
		t.Fatal(err)
	}
	u := obj.(*unstructured.Unstructured).DeepCopy()
	u.SetUID(types.UID("uid-new"))
	if err := r.dyn.Tracker().Update(GVR, u, "team-a"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "a second purge", func() bool { return r.j.count("purge team-a/one uid-new") >= 2 })
	if r.routed("team-a/one") || r.index("serve team-a/one uid-new") >= 0 {
		t.Fatalf("the re-made agent is served or routed while its purge fails; events %q", r.j.all())
	}
	r.owners.mu.Lock()
	r.owners.purgeErr = nil
	r.owners.mu.Unlock()
	r.waitFor(t, "routed again", func() bool { return r.routed("team-a/one") })
	remove, purge := r.index("remove team-a/one uid-team-a-one"), r.index("purge team-a/one uid-new")
	serve, restore := r.index("serve team-a/one uid-new"), r.index("restore team-a/one uid-new")
	if remove < 0 || remove > purge || purge > serve || serve > restore {
		t.Fatalf("events %q, want the old agent removed, then the new one purged, served and restored", r.j.all())
	}
}
