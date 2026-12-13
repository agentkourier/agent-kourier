package agents

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// statusRig is a status writer on a fake client whose applies fail with fail, if set, at a clock the test moves.
type statusRig struct {
	w     *statusWriter
	obj   *unstructured.Unstructured
	snap  *snapshot
	now   time.Time
	calls int
	fail  error
}

func newStatusRig(t *testing.T) *statusRig {
	t.Helper()
	r := &statusRig{obj: object("team-a", "one", t0, spec("agent_a1", "env_a")), now: t0}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(),
		map[schema.GroupVersionResource]string{GVR: "ClaudeManagedAgentList"})
	dyn.PrependReactor("patch", "claudemanagedagents", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		r.calls++
		return true, r.obj, r.fail
	})
	sel := selectServed([]*unstructured.Unstructured{r.obj}, allowlist(t, teamAAllowlist).Current(), references{}, false, 100, nil)
	r.snap = &snapshot{verdicts: sel.verdicts, routed: map[string]bool{"team-a/one": true}, url: func(k string) string { return "http://x/a2a/agents/" + k }}
	r.w = newStatusWriter(dyn, func(string) *unstructured.Unstructured { return r.obj }, func() *snapshot { return r.snap }, nil,
		Timings{StatusGap: 10 * time.Second, Now: func() time.Time { return r.now }}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return r
}

// pass is one reconcile at the rig's clock, then the clock moved on by d.
func (r *statusRig) pass(d time.Duration) {
	r.w.reconcile(context.Background())
	r.now = r.now.Add(d)
}

// A failed write is tried again after the gap, then after twice that, and so on up to the cap; a success resets it.
func TestStatusWriteBacksOff(t *testing.T) {
	r := newStatusRig(t)
	r.fail = apierrors.NewInternalError(errors.New("etcd is away"))
	var at []time.Duration
	for range 3000 { // a second at a time, for 50 minutes
		before := r.calls
		r.pass(time.Second)
		if r.calls > before {
			at = append(at, r.now.Sub(t0)-time.Second)
		}
	}
	want := []time.Duration{0, 10 * time.Second, 30 * time.Second, 70 * time.Second, 150 * time.Second, 310 * time.Second, 610 * time.Second}
	for i, w := range want {
		if i >= len(at) || at[i] != w {
			t.Fatalf("writes at %v, want them to start %v", at, want)
		}
	}
	if gap := at[len(at)-1] - at[len(at)-2]; gap != statusBackoffCap {
		t.Fatalf("the last wait is %v, want the cap %v", gap, statusBackoffCap)
	}
	r.fail = nil
	r.now = r.now.Add(statusBackoffCap)
	r.pass(0)
	if st := r.w.state["team-a/one"]; st.failures != 0 || st.failed {
		t.Fatalf("after a success, failures %d and failed %v, want both reset", st.failures, st.failed)
	}
}

// A status the object already holds is not written again, and a condition whose status is unchanged keeps the time of
// its transition.
func TestStatusAlreadyHeldIsNotWritten(t *testing.T) {
	r := newStatusRig(t)
	earlier := metav1.NewTime(t0.Add(-time.Hour))
	held := desired(r.snap.verdicts["team-a/one"], r.snap, status{}, earlier)
	r.obj.Object["status"] = held.object("team-a", "one").Object["status"]
	r.pass(time.Minute)
	if r.calls != 0 {
		t.Fatalf("%d writes of a status the object holds, want none", r.calls)
	}
	want := desired(r.snap.verdicts["team-a/one"], r.snap, currentStatus(r.obj), metav1.NewTime(t0))
	for _, c := range want.conditions {
		if !c.LastTransitionTime.Equal(&earlier) {
			t.Fatalf("%s's transition at %v, want it kept at %v", c.Type, c.LastTransitionTime, earlier)
		}
	}
	// Not routed any more: Ready changes, and is dated now; Accepted keeps its time.
	r.snap.routed = map[string]bool{}
	want = desired(r.snap.verdicts["team-a/one"], r.snap, currentStatus(r.obj), metav1.NewTime(t0))
	for _, c := range want.conditions {
		if wantTime := map[string]metav1.Time{ConditionAccepted: earlier, ConditionReady: metav1.NewTime(t0)}[c.Type]; !c.LastTransitionTime.Equal(&wantTime) {
			t.Fatalf("%s's transition at %v, want %v", c.Type, c.LastTransitionTime, wantTime)
		}
	}
	r.pass(0)
	if r.calls != 1 {
		t.Fatalf("%d writes after Ready changed, want 1", r.calls)
	}
}

func TestDoubling(t *testing.T) {
	for _, tc := range []struct {
		tries int
		want  time.Duration
	}{{1, 10 * time.Second}, {2, 20 * time.Second}, {5, 160 * time.Second}, {6, statusBackoffCap}, {1000, statusBackoffCap}} {
		if got := doubling(10*time.Second, statusBackoffCap, tc.tries); got != tc.want {
			t.Errorf("doubling after %d tries = %v, want %v", tc.tries, got, tc.want)
		}
	}
}

// The status says which agent and environment an accepted object is served on: the spec's agent for one it names, with
// no version and no Synced condition; the one the leader made for one it defines, with its version and Synced; the
// spec's environment for both. A defined agent with no agent yet is Pending, with a message that points at Synced. An
// object not accepted has no agent, no environment and no Synced. The status round-trips through the object, and same
// tells each field apart, so that a change of any of them is written.
func TestStatusShowsTheAgent(t *testing.T) {
	served := map[string]bool{"team-a/one": true}
	for _, tc := range []struct {
		name         string
		reason       string
		routed       map[string]bool
		agent        agentStatus
		wantID       string
		wantEnv      string
		wantVersion  int64
		wantReady    string
		readyText    string
		wantSynced   string // "" for none, else its status
		syncedReason string
	}{
		{"named", "", served, agentStatus{id: "agent_a1", environmentID: "env_a"}, "agent_a1", "env_a", 0, ReasonServed, servedText, "", ""},
		{"named, not yet routed", "", nil, agentStatus{id: "agent_a1", environmentID: "env_a"}, "agent_a1", "env_a", 0, ReasonPending, pendingText, "", ""},
		{"defined and synced", "", served, agentStatus{id: "agent_w1", environmentID: "env_a", version: 3, defined: true, syncReason: ReasonSynced,
			syncMessage: syncedText}, "agent_w1", "env_a", 3, ReasonServed, servedText, "True", ReasonSynced},
		{"defined, an update refused", "", served, agentStatus{id: "agent_w1", environmentID: "env_a", version: 3, defined: true,
			syncReason: ReasonAgentRefused, syncMessage: cannotWriteText}, "agent_w1", "env_a", 3, ReasonServed, servedText, "False", ReasonAgentRefused},
		{"defined, not made yet", "", nil, agentStatus{environmentID: "env_a", defined: true, syncReason: ReasonWorkspaceError, syncMessage: retryingText},
			"", "env_a", 0, ReasonPending, unmadeText, "False", ReasonWorkspaceError},
		{"defined, made, not yet restored", "", nil, agentStatus{id: "agent_w1", environmentID: "env_a", version: 1, defined: true,
			syncReason: ReasonSynced, syncMessage: syncedText}, "agent_w1", "env_a", 1, ReasonPending, pendingText, "True", ReasonSynced},
		{"not accepted", ReasonIDNotAllowed, nil, agentStatus{id: "agent_w1", environmentID: "env_a", version: 1, defined: true,
			syncReason: ReasonSynced}, "", "", 0, ReasonNotAccepted, notAcceptedText, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := verdict{namespace: "team-a", name: "one", generation: 4, reason: tc.reason, message: "refused"}
			s := &snapshot{routed: tc.routed, agents: map[string]agentStatus{"team-a/one": tc.agent}, url: func(k string) string { return "u/" + k }}
			got := desired(v, s, status{}, metav1.NewTime(t0))
			if got.agentID != tc.wantID || got.environmentID != tc.wantEnv || got.agentVersion != tc.wantVersion {
				t.Fatalf("agent %q environment %q version %d, want %q %q %d", got.agentID, got.environmentID, got.agentVersion,
					tc.wantID, tc.wantEnv, tc.wantVersion)
			}
			conds := byType(got.conditions)
			if r := conds[ConditionReady]; r.Reason != tc.wantReady || r.Message != tc.readyText {
				t.Fatalf("Ready %s %q, want %s %q", r.Reason, r.Message, tc.wantReady, tc.readyText)
			}
			synced, ok := conds[ConditionSynced]
			if ok != (tc.wantSynced != "") || ok && (string(synced.Status) != tc.wantSynced || synced.Reason != tc.syncedReason ||
				synced.ObservedGeneration != 4) {
				t.Fatalf("Synced %+v (present %v), want %q %s", synced, ok, tc.wantSynced, tc.syncedReason)
			}
			obj := &unstructured.Unstructured{Object: got.object("team-a", "one").Object}
			if env, ok, _ := unstructured.NestedString(obj.Object, "status", "environmentId"); ok != (tc.wantEnv != "") || env != tc.wantEnv {
				t.Fatalf("status.environmentId %q (present %v), want %q", env, ok, tc.wantEnv)
			}
			if back := currentStatus(obj); !back.same(got) || back.environmentID != got.environmentID {
				t.Fatalf("the status read back %+v differs from the one written %+v", back, got)
			}
			for i, change := range []func(*status){
				func(s *status) { s.agentID = "agent_other" },
				func(s *status) { s.environmentID = "env_other" },
				func(s *status) { s.agentVersion++ },
				func(s *status) {
					// Synced added, or its reason changed.
					s.conditions = append(s.conditions[:2:2], metav1.Condition{Type: ConditionSynced, Reason: "Other", ObservedGeneration: 4})
				},
			} {
				other := got
				other.conditions = append([]metav1.Condition(nil), got.conditions...)
				change(&other)
				if other.same(got) {
					t.Fatalf("same misses change %d: %+v vs %+v", i, other, got)
				}
			}
		})
	}
}
