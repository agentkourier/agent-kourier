package agents

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
)

// The status writer tells each ClaudeManagedAgent's team what became of it: status.url, status.agentId,
// status.environmentId and status.agentVersion, and the conditions Accepted, Ready and, for an agent the spec defines,
// Synced, which only the leader writes, by server-side apply of the status subresource. Each message is fixed text the
// add-on composes, naming fields and never a value of the spec but the object that a reference names (references.go),
// cut to maxMessage bytes.
const (
	// FieldManager is the field manager of every status write. It is fixed, so that every replica that ever led owns
	// the same fields, and a write by the next leader is an update and not a conflict.
	FieldManager = "agent-kourier-cma"

	// The defaults of Timings' status fields. An object's status is written at most once each statusGap, counted from
	// the end of its last write; the writer looks at what moved once each statusTick, and when the Manager tells it;
	// a call to the API server is cut at statusTimeout. After failed writes of one object the wait starts at the gap
	// and doubles, up to statusBackoffCap.
	statusGap        = 10 * time.Second
	statusTick       = time.Second
	statusTimeout    = 3 * time.Second
	statusBackoffCap = 5 * time.Minute
)

// The condition types, and the reasons of Ready. Accepted's reasons are ReasonAccepted and the reasons of refusal.
const (
	ConditionAccepted = "Accepted"
	ConditionReady    = "Ready"

	// ReasonAccepted: the object is valid, its namespace may use every ID it names or references, and it holds a place.
	ReasonAccepted = "Accepted"
	// ReasonServed: the leader serves the agent at status.url.
	ReasonServed = "Served"
	// ReasonPending: the agent is accepted, and the leader has not yet restored its sessions; it is tried again.
	ReasonPending = "Pending"
	// ReasonNotAccepted: the agent is not served, as Accepted says.
	ReasonNotAccepted = "NotAccepted"
)

// The messages of the conditions the writer composes beside the reasons of refusal (served.go).
const (
	acceptedText    = "The spec is valid, this namespace may use each ID it names or references, and the agent holds a place."
	servedText      = "The add-on serves the agent at status.url."
	pendingText     = "The add-on has not yet restored the agent's sessions; it tries again, and serves the agent once it has."
	unmadeText      = "The add-on has not yet made the agent in the workspace: see the Synced condition. It serves the agent once it has."
	notAcceptedText = "The add-on does not serve the agent: see the Accepted condition."
)

// statusWriter writes the status of each ClaudeManagedAgent the Manager has a verdict of, while the leader runs it.
type statusWriter struct {
	client dynamic.Interface
	get    func(key string) *unstructured.Unstructured // the object in the informer's cache, or nil
	snap   func() *snapshot
	wake   <-chan struct{}
	gap    time.Duration
	tick   time.Duration
	limit  time.Duration // a call's timeout
	now    func() time.Time
	log    *slog.Logger
	state  map[string]*statusState
}

// statusState is what the writer keeps of one object.
type statusState struct {
	uid       types.UID
	written   *status // the last status written, for as long as the cache shows the resourceVersion it was written over
	seenRV    string
	notBefore time.Time
	failures  int
	failed    bool // a failure was logged, and no write has succeeded since
}

// status is what the writer writes of an object.
type status struct {
	url           string
	agentID       string
	environmentID string
	agentVersion  int64
	conditions    []metav1.Condition // Accepted, Ready and, for a defined agent, Synced, by type
}

func newStatusWriter(client dynamic.Interface, get func(string) *unstructured.Unstructured, snap func() *snapshot,
	wake <-chan struct{}, t Timings, log *slog.Logger) *statusWriter {
	return &statusWriter{client: client, get: get, snap: snap, wake: wake, gap: cmp.Or(t.StatusGap, statusGap),
		tick: cmp.Or(t.StatusTick, statusTick), limit: cmp.Or(t.StatusTimeout, statusTimeout), now: t.Now, log: log,
		state: map[string]*statusState{}}
}

// run writes the statuses at each tick, and when the Manager has a new verdict, until ctx ends.
func (w *statusWriter) run(ctx context.Context) {
	tick := time.NewTicker(w.tick)
	defer tick.Stop()
	for {
		w.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-w.wake:
		}
	}
}

// reconcile writes the status of each object whose status in the cache differs from its verdict's, when its gap or
// back-off has passed. An object the cache no longer has, or has under another uid than the verdict's, waits for the
// next verdict.
func (w *statusWriter) reconcile(ctx context.Context) {
	s := w.snap()
	if s == nil {
		return
	}
	now := w.now()
	for key := range w.state {
		if _, ok := s.verdicts[key]; !ok {
			delete(w.state, key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(s.verdicts)) {
		if ctx.Err() != nil {
			return
		}
		v := s.verdicts[key]
		obj := w.get(key)
		if obj == nil || obj.GetUID() != v.uid {
			continue
		}
		st := w.state[key]
		if st == nil || st.uid != v.uid {
			st = &statusState{uid: v.uid}
			w.state[key] = st
		}
		cur := currentStatus(obj)
		want := desired(v, s, cur, metav1.NewTime(now.UTC().Truncate(time.Second)))
		switch {
		case want.same(cur):
			st.written = nil
			continue
		case st.written != nil && want.same(*st.written) && obj.GetResourceVersion() == st.seenRV:
			continue // written, and the cache has not caught up
		case now.Before(st.notBefore):
			continue
		}
		w.write(ctx, key, st, want, obj.GetResourceVersion())
	}
}

// write applies want as the status of the object key, and records what came of it.
func (w *statusWriter) write(ctx context.Context, key string, st *statusState, want status, seenRV string) {
	namespace, name, _ := strings.Cut(key, "/")
	callCtx, cancel := context.WithTimeout(ctx, w.limit)
	defer cancel()
	_, err := w.client.Resource(GVR).Namespace(namespace).ApplyStatus(callCtx, name, want.object(namespace, name),
		metav1.ApplyOptions{FieldManager: FieldManager, Force: true})
	now := w.now() // after the call: the gap is from the end of a write
	switch {
	case err == nil:
		st.written, st.seenRV, st.failures, st.failed = &want, seenRV, 0, false
		st.notBefore = now.Add(w.gap)
		w.log.Debug("ClaudeManagedAgent status written", "agent", key)
	case apierrors.IsNotFound(err): // deleted since the cache was read; the next verdict drops it
		st.notBefore = now.Add(w.gap)
	default:
		st.failures++
		st.notBefore = now.Add(doubling(w.gap, statusBackoffCap, st.failures))
		if !st.failed {
			st.failed = true
			w.log.Warn("a ClaudeManagedAgent status write failed; it is tried again with a growing wait, and this is said once until one succeeds",
				"agent", key, "error", err)
		}
	}
}

// desired is the status of the object of v: once it is accepted, status.url, the agent and environment it is served on
// and, for an agent the spec defines, its version and the Synced condition; and always Accepted and Ready. Each
// condition keeps the lastTransitionTime cur gives it when its status is the same, else it is at. An object not
// accepted has no agent, no environment and no Synced condition: Accepted says why.
func desired(v verdict, s *snapshot, cur status, at metav1.Time) status {
	accepted := metav1.Condition{Type: ConditionAccepted, Status: metav1.ConditionTrue, Reason: ReasonAccepted, Message: acceptedText}
	ready := metav1.Condition{Type: ConditionReady, Status: metav1.ConditionFalse, Reason: ReasonNotAccepted, Message: notAcceptedText}
	var out status
	agent := s.agents[v.key()]
	switch {
	case v.reason != "":
		accepted.Status, accepted.Reason, accepted.Message = metav1.ConditionFalse, v.reason, cut(v.message)
	case s.routed[v.key()]:
		out.url = s.url(v.key())
		ready.Status, ready.Reason, ready.Message = metav1.ConditionTrue, ReasonServed, servedText
	case agent.defined && agent.id == "":
		out.url = s.url(v.key())
		ready.Reason, ready.Message = ReasonPending, unmadeText
	default:
		out.url = s.url(v.key())
		ready.Reason, ready.Message = ReasonPending, pendingText
	}
	out.conditions = []metav1.Condition{accepted, ready}
	if v.reason == "" {
		out.agentID, out.environmentID = agent.id, agent.environmentID
		if agent.defined {
			out.agentVersion = agent.version
			synced := metav1.Condition{Type: ConditionSynced, Status: metav1.ConditionFalse, Reason: agent.syncReason, Message: agent.syncMessage}
			if agent.syncReason == ReasonSynced {
				synced.Status = metav1.ConditionTrue
			}
			out.conditions = append(out.conditions, synced)
		}
	}
	old := byType(cur.conditions)
	for i := range out.conditions {
		c := &out.conditions[i]
		c.ObservedGeneration = v.generation
		c.LastTransitionTime = at
		if was, ok := old[c.Type]; ok && was.Status == c.Status && !was.LastTransitionTime.IsZero() {
			c.LastTransitionTime = was.LastTransitionTime
		}
	}
	return out
}

// same reports whether s says what o says of the writer's fields: the url, the agent, its environment and its version,
// and every field of Accepted, Ready and Synced but the time of the transition, which is kept when the status is the
// same. A condition of another type is not the writer's to compare.
func (s status) same(o status) bool {
	if s.url != o.url || s.agentID != o.agentID || s.environmentID != o.environmentID || s.agentVersion != o.agentVersion {
		return false
	}
	mine, theirs := byType(s.conditions), byType(o.conditions)
	for _, t := range []string{ConditionAccepted, ConditionReady, ConditionSynced} {
		x, okX := mine[t]
		y, okY := theirs[t]
		if okX != okY || x.Status != y.Status || x.Reason != y.Reason || x.Message != y.Message || x.ObservedGeneration != y.ObservedGeneration {
			return false
		}
	}
	return true
}

// object is the body of the apply: the kind and the name, status.url, agentId, environmentId and agentVersion when
// there are, and the conditions.
func (s status) object(namespace, name string) *unstructured.Unstructured {
	items := make([]any, 0, len(s.conditions))
	for _, c := range s.conditions {
		items = append(items, map[string]any{
			"type": c.Type, "status": string(c.Status), "reason": c.Reason, "message": c.Message,
			"observedGeneration": c.ObservedGeneration, "lastTransitionTime": c.LastTransitionTime.UTC().Format(time.RFC3339),
		})
	}
	st := map[string]any{"conditions": items}
	if s.url != "" {
		st["url"] = s.url
	}
	if s.agentID != "" {
		st["agentId"] = s.agentID
	}
	if s.environmentID != "" {
		st["environmentId"] = s.environmentID
	}
	if s.agentVersion != 0 {
		st["agentVersion"] = s.agentVersion
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": v1alpha1.APIVersion, "kind": v1alpha1.Kind,
		"metadata": map[string]any{"name": name, "namespace": namespace},
		"status":   st,
	}}
}

// currentStatus is the status obj holds: its url, its agent, environment and version, and its conditions. A field that
// does not decode reads as absent, and is written over.
func currentStatus(obj *unstructured.Unstructured) status {
	var out status
	out.url, _, _ = unstructured.NestedString(obj.Object, "status", "url")
	out.agentID, _, _ = unstructured.NestedString(obj.Object, "status", "agentId")
	out.environmentID, _, _ = unstructured.NestedString(obj.Object, "status", "environmentId")
	switch v, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "agentVersion"); n := v.(type) {
	case int64:
		out.agentVersion = n
	case float64:
		out.agentVersion = int64(n)
	}
	items, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		c := metav1.Condition{}
		c.Type, _ = m["type"].(string)
		s, _ := m["status"].(string)
		c.Status = metav1.ConditionStatus(s)
		c.Reason, _ = m["reason"].(string)
		c.Message, _ = m["message"].(string)
		switch g := m["observedGeneration"].(type) {
		case int64:
			c.ObservedGeneration = g
		case float64:
			c.ObservedGeneration = int64(g)
		}
		if ts, ok := m["lastTransitionTime"].(string); ok {
			if t, err := time.Parse(time.RFC3339, ts); err == nil {
				c.LastTransitionTime = metav1.NewTime(t)
			}
		}
		out.conditions = append(out.conditions, c)
	}
	return out
}

// byType maps each condition to its type.
func byType(conds []metav1.Condition) map[string]metav1.Condition {
	out := make(map[string]metav1.Condition, len(conds))
	for _, c := range conds {
		out[c.Type] = c
	}
	return out
}

// doubling is the wait after tries failures in a row: base, then twice that, and so on, never more than ceiling.
func doubling(base, ceiling time.Duration, tries int) time.Duration {
	d := base
	for i := 1; i < tries && d < ceiling; i++ {
		d *= 2
	}
	return min(d, ceiling)
}
