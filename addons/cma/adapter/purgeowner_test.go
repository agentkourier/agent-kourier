package adapter

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
)

// A purge archives every session CMA lists for an unserved owner, and forgets each of its stored contexts, those with
// no session too; a stored session CMA no longer lists is forgotten without an archive, and counted as gone. It leaves
// every other owner alone.
func TestPurgeOwnerLetsGoOfEverythingAnUnservedOwnerHas(t *testing.T) {
	fake := newFake(nil)
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seedAs("sesn_c1", "c1", ownerUnserved, "agent_c", "env_c", now)
	fake.seedAs("sesn_c_unstored", "c9", ownerUnserved, "agent_c", "env_c", now)
	fake.seedAs("sesn_b", "c1", ownerB, "agent_b", "env_b", now)
	o.put(t, ownerUnserved, "c1", "sesn_c1")
	o.put(t, ownerUnserved, "c2", "sesn_c2_unlisted")
	o.put(t, ownerB, "c1", "sesn_b")
	if err := o.st.TouchContext(as(t.Context(), ownerUnserved), "c3"); err != nil {
		t.Fatal(err)
	}

	if err := o.PurgeOwner(t.Context(), ownerUnserved); err != nil {
		t.Fatalf("PurgeOwner: %v", err)
	}
	got := fake.archivedSessions()
	slices.Sort(got)
	if want := []string{"sesn_c1", "sesn_c_unstored"}; !slices.Equal(got, want) {
		t.Fatalf("archived %v, want the listed sessions %v alone", got, want)
	}
	if c := o.contextsOf(t, ownerUnserved); len(c) != 0 {
		t.Fatalf("the purged owner's contexts = %+v, want none", c)
	}
	if got := o.sessionOf(t, ownerB, "c1"); got != "sesn_b" {
		t.Fatalf("ownerB's c1 = %q, want it kept", got)
	}
	wantSeries(t, o.tel, map[string]string{
		`agentkourier_cma_agent_sessions_archived_total{agent="team-c/gone",reason="removed"}`: "2",
		`agentkourier_cma_agent_sessions_archived_total{agent="team-c/gone",reason="gone"}`:    "1",
	})
}

// A purge of an owner that is served, or one of whose sessions is held (being let go of, or being created), fails and
// archives nothing; so does one whose archive fails, which keeps that session's context for a later purge.
func TestPurgeOwnerFailsAndKeepsWhatItCannotLetGoOf(t *testing.T) {
	fake := newFake(nil)
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seedAs("sesn_c1", "c1", ownerUnserved, "agent_c", "env_c", now)
	o.put(t, ownerUnserved, "c1", "sesn_c1")

	if err := o.PurgeOwner(t.Context(), ownerA); err == nil {
		t.Fatal("the purge of a served owner succeeded")
	}
	for _, hold := range []struct {
		name string
		set  func()
	}{
		{"a session being let go of", func() { o.leave(sessionKey{ownerUnserved, "c5"}, &contextSession{id: "sesn_held"}) }},
		{"a session being created", func() { o.creating = map[sessionKey]chan struct{}{{ownerUnserved, "c6"}: make(chan struct{})} }},
	} {
		o.mu.Lock()
		hold.set()
		o.mu.Unlock()
		if err := o.PurgeOwner(t.Context(), ownerUnserved); !errors.Is(err, ErrOwnerBusy) {
			t.Fatalf("%s: PurgeOwner = %v, want ErrOwnerBusy", hold.name, err)
		}
		o.mu.Lock()
		clear(o.leaving)
		clear(o.creating)
		o.mu.Unlock()
	}
	if got := fake.archivedSessions(); len(got) != 0 {
		t.Fatalf("archived %v by purges that failed, want nothing", got)
	}

	fake.mu.Lock()
	fake.archiveErr = errors.New("CMA is away")
	fake.mu.Unlock()
	if err := o.PurgeOwner(t.Context(), ownerUnserved); err == nil {
		t.Fatal("a purge whose archive failed succeeded")
	}
	if got := o.sessionOf(t, ownerUnserved, "c1"); got != "sesn_c1" {
		t.Fatalf("c1 = %q after its archive failed, want it kept", got)
	}
	if err := o.PurgeOwner(t.Context(), ownerUnserved); err != nil {
		t.Fatalf("PurgeOwner, tried again: %v", err)
	}
	if c := o.contextsOf(t, ownerUnserved); len(c) != 0 {
		t.Fatalf("contexts = %+v after the purge tried again, want none", c)
	}
}

// A restore leaves a session being let go of to its holder: a served owner's is not adopted, nor archived, and its
// stored context is not kept in the map; an unserved owner's is not archived.
func TestRestoreLeavesASessionBeingLetGoOf(t *testing.T) {
	fake := newFake(nil)
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seedAs("sesn_a_old", "c1", ownerA, "agent_a", "env_a", now)
	fake.seedAs("sesn_a_unstored", "c2", ownerA, "agent_a", "env_a", now)
	fake.seedAs("sesn_c1", "c1", ownerUnserved, "agent_c", "env_c", now)
	o.put(t, ownerA, "c1", "sesn_a_old")
	o.put(t, ownerUnserved, "c1", "sesn_c1")
	o.mu.Lock()
	for key, id := range map[sessionKey]string{{ownerA, "c1"}: "sesn_a_old", {ownerA, "c2"}: "sesn_a_unstored", {ownerUnserved, "c1"}: "sesn_c1"} {
		o.leave(key, &contextSession{id: id})
	}
	o.mu.Unlock()

	if err := o.RestoreOwners(t.Context(), ownerA); err != nil {
		t.Fatalf("RestoreOwners: %v", err)
	}
	if err := o.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := fake.archivedSessions(); len(got) != 0 {
		t.Fatalf("archived %v, want the sessions being let go of left to their holders", got)
	}
	if n := o.Contexts(); n != 0 {
		t.Fatalf("contexts mapped = %d, want none: a session being let go of is not adopted", n)
	}
	if got := o.sessionOf(t, ownerA, "c1"); got != "sesn_a_old" {
		t.Fatalf("ownerA's c1 = %q, want it left for the holder to forget", got)
	}
}

// While a purge archives a session, the upkeep's release of the session's context is refused as busy.
func TestTheUpkeepWaitsForAPurge(t *testing.T) {
	fake := newFake(nil)
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seedAs("sesn_c1", "c1", ownerUnserved, "agent_c", "env_c", now)
	o.put(t, ownerUnserved, "c1", "sesn_c1")
	entered, release := make(chan struct{}), make(chan struct{})
	fake.beforeArchive = func(string) {
		close(entered)
		<-release
	}
	purged := make(chan error, 1)
	go func() { purged <- o.PurgeOwner(context.WithoutCancel(t.Context()), ownerUnserved) }()
	<-entered
	err := o.ReleaseContext(t.Context(), kitstore.Context{Owner: ownerUnserved, ContextID: "c1", Ref: "sesn_c1", LastActive: now})
	close(release)
	if !errors.Is(err, runtime.ErrContextBusy) {
		t.Fatalf("the upkeep's release during the purge = %v, want ErrContextBusy", err)
	}
	if err := <-purged; err != nil {
		t.Fatalf("PurgeOwner: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{"sesn_c1"}) {
		t.Fatalf("archived %v, want the purge's archive alone", got)
	}
}
