package adapter

import (
	"slices"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/auth"
)

// A restore of some owners reconciles theirs alone: ownerA's context keeps its session and its session on another
// agent is archived as superseded, while ownerB's context, whose session CMA does not list, the legacy agent's and an
// unserved owner's are left as they are, for a restore of their own.
func TestRestoreOwnersReconcilesThoseOwnersAlone(t *testing.T) {
	fake := newFake(script(say("ok"), idle(stopEndTurn)))
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seed("sesn_legacy", "c1", now)
	fake.seedAs("sesn_a", "c1", ownerA, "agent_a", "env_a", now)
	fake.seedAs("sesn_a_old", "c2", ownerA, "agent_old", "env_a", now)
	fake.seedAs("sesn_unserved", "c1", ownerUnserved, "agent_c", "env_c", now)
	o.put(t, auth.Caller, "c1", "sesn_legacy")
	o.put(t, ownerA, "c1", "sesn_a")
	o.put(t, ownerB, "c1", "sesn_b_gone")
	o.put(t, ownerUnserved, "c1", "sesn_unserved")

	if err := o.RestoreOwners(t.Context(), ownerA); err != nil {
		t.Fatalf("RestoreOwners: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{"sesn_a_old"}) {
		t.Fatalf("archived %v, want ownerA's session on another agent alone", got)
	}
	if n := o.Contexts(); n != 1 {
		t.Fatalf("contexts mapped = %d, want ownerA's alone", n)
	}
	if got := o.sessionOf(t, ownerB, "c1"); got != "sesn_b_gone" {
		t.Errorf("ownerB's c1 = %q, want it kept for ownerB's own restore", got)
	}
	if got := o.sessionOf(t, ownerUnserved, "c1"); got != "sesn_unserved" {
		t.Errorf("the unserved owner's c1 = %q, want it kept", got)
	}
	turn(t, o.client(t, ownerA), userText("c1", "again"))
	if sent := fake.sentEvents(); len(sent) != 1 || sent[0].session != "sesn_a" {
		t.Fatalf("sent = %+v, want ownerA's message in its restored session", sent)
	}

	// The legacy agent's restore, later, finds its untagged session.
	if err := o.RestoreOwners(t.Context(), auth.Caller); err != nil {
		t.Fatalf("RestoreOwners: %v", err)
	}
	if n := o.Contexts(); n != 2 {
		t.Fatalf("contexts mapped = %d, want ownerA's and the legacy agent's", n)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{"sesn_a_old"}) {
		t.Fatalf("archived %v after the legacy agent's restore, want nothing more", got)
	}
}

// A restore of an owner the executor does not serve does nothing to its contexts: only a whole Restore lets go of an
// unserved owner's.
func TestRestoreOwnersLeavesAnUnservedOwner(t *testing.T) {
	fake := newFake(nil)
	o := newOwnersExec(t, fake)
	fake.seedAs("sesn_unserved", "c1", ownerUnserved, "agent_c", "env_c", o.clk.now())
	o.put(t, ownerUnserved, "c1", "sesn_unserved")
	if err := o.RestoreOwners(t.Context(), ownerUnserved); err != nil {
		t.Fatalf("RestoreOwners: %v", err)
	}
	if got := fake.archivedSessions(); len(got) != 0 {
		t.Fatalf("archived %v, want nothing", got)
	}
	if got := o.sessionOf(t, ownerUnserved, "c1"); got != "sesn_unserved" {
		t.Fatalf("the unserved owner's c1 = %q, want it kept", got)
	}
}
