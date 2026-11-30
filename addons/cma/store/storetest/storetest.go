// Package storetest is the conformance suite of what the adapter's store adds to the kit's task state, which the kit's
// own suite (addons/kit/store/storetest) covers: each context's CMA session, kept as the context's ref, and the tasks
// of an archived session forgotten. The adapter's SQLite and Postgres stores both run it, so that the adapter can rely
// on the same behaviour from either.
package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
)

// Harness opens a backend's stores.
type Harness struct {
	// New returns a fresh, empty location (a file path, a schema), removed when the test ends.
	New func(t *testing.T) string
	// Open opens the store at location with the clock now. Opening a location again, after Close, finds what the
	// last store wrote there. The harness closes the store when the test ends; a test may close it first.
	Open func(t *testing.T, location string, now func() time.Time) *store.Store
}

// Clock is a settable time.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

// NewClock returns a clock at a fixed instant.
func NewClock() *Clock { return &Clock{t: time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)} }

// Now returns the clock's time.
func (c *Clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

// Advance moves the clock on by d.
func (c *Clock) Advance(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

// Run runs the suite against h.
func Run(t *testing.T, h Harness) {
	for _, tc := range []struct {
		name string
		fn   func(*testing.T, Harness)
	}{
		{"Sessions", testSessions},
		{"ForgetSession", testForgetSession},
		{"ForgetPaused", testForgetPaused},
		{"Owners", testOwners},
		{"Reopen", testReopen},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, h) })
	}
}

func open(t *testing.T, h Harness) (*store.Store, *Clock) {
	t.Helper()
	clk := NewClock()
	return h.Open(t, h.New(t), clk.Now), clk
}

// AsKourier is a context whose call runs as the legacy agent's caller, as the caller check runs its calls.
func AsKourier() context.Context { return As(auth.Caller) }

// As is a context whose call runs as owner, as the caller check runs the calls of the agent owner names.
func As(owner string) context.Context {
	ctx, callCtx := a2asrv.NewCallContext(context.Background(), nil)
	callCtx.User = a2asrv.NewAuthenticatedUser(owner, nil)
	return ctx
}

// otherOwner is a ClaudeManagedAgent's owner, beside the legacy agent's auth.Caller.
const otherOwner = "claudemanagedagent:team-a/reviewer"

// task is a task with a user message, as the adapter's server creates one.
func task(id, contextID string, state a2a.TaskState) *a2a.Task {
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hello "+id))
	msg.ID, msg.TaskID, msg.ContextID = "msg-"+id, a2a.TaskID(id), contextID
	return &a2a.Task{ID: a2a.TaskID(id), ContextID: contextID, Status: a2a.TaskStatus{State: state}, History: []*a2a.Message{msg}}
}

func mustCreate(t *testing.T, s *store.Store, tk *a2a.Task) {
	t.Helper()
	mustCreateAs(AsKourier(), t, s, tk)
}

func mustCreateAs(ctx context.Context, t *testing.T, s *store.Store, tk *a2a.Task) {
	t.Helper()
	if _, err := s.Create(ctx, tk); err != nil {
		t.Fatalf("Create %s: %v", tk.ID, err)
	}
}

// sessions are the legacy agent's sessions, by context ID.
func sessions(t *testing.T, s *store.Store) map[string]store.Session {
	t.Helper()
	return sessionsOf(t, s, auth.Caller)
}

// sessionsOf are owner's sessions, by context ID.
func sessionsOf(t *testing.T, s *store.Store, owner string) map[string]store.Session {
	t.Helper()
	all, err := s.Sessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.Session{}
	for _, ss := range all {
		if ss.Owner == owner {
			out[ss.ContextID] = ss
		}
	}
	return out
}

func testSessions(t *testing.T, h Harness) {
	s, clk := open(t, h)
	ctx := context.Background()
	t0 := clk.Now()
	for _, ss := range []store.Session{
		{Owner: auth.Caller, ContextID: "c1", SessionID: "sesn_1", LastActive: t0},
		{Owner: auth.Caller, ContextID: "c2", SessionID: "sesn_2", LastActive: t0.Add(time.Minute)},
	} {
		if err := s.PutSession(ctx, ss); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutSession(ctx, store.Session{Owner: auth.Caller, ContextID: "c1", SessionID: "sesn_3", LastActive: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// A task's create leaves its context's activity alone, and a context with no session is none of Sessions'.
	clk.Advance(5 * time.Hour)
	mustCreate(t, s, task("t1", "c2", a2a.TaskStateWorking))
	mustCreate(t, s, task("t2", "c3", a2a.TaskStateWorking))
	got := sessions(t, s)
	if len(got) != 2 || got["c1"].SessionID != "sesn_3" || !got["c1"].LastActive.Equal(t0.Add(time.Hour)) ||
		got["c2"].SessionID != "sesn_2" || !got["c2"].LastActive.Equal(t0.Add(time.Minute)) {
		t.Fatalf("sessions = %+v", got)
	}
	// A touch for a session the context no longer has is dropped.
	if err := s.TouchSession(ctx, auth.Caller, "c1", "sesn_1", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSession(ctx, auth.Caller, "c2", "sesn_2", t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got = sessions(t, s)
	if !got["c1"].LastActive.Equal(t0.Add(time.Hour)) || !got["c2"].LastActive.Equal(t0.Add(3*time.Hour)) {
		t.Fatalf("after touches: %+v", got)
	}
}

func testForgetSession(t *testing.T, h Harness) {
	s, clk := open(t, h)
	ctx := context.Background()
	start := clk.Now()
	clk.Advance(time.Second)
	for _, ss := range []store.Session{{Owner: auth.Caller, ContextID: "c1", SessionID: "sesn_1"}, {Owner: auth.Caller, ContextID: "c2", SessionID: "sesn_2"}} {
		ss.LastActive = clk.Now()
		if err := s.PutSession(ctx, ss); err != nil {
			t.Fatal(err)
		}
	}
	for _, tk := range []*a2a.Task{task("c1-done", "c1", a2a.TaskStateCompleted), task("c1-paused", "c1", a2a.TaskStateInputRequired), task("c2-done", "c2", a2a.TaskStateCompleted)} {
		mustCreate(t, s, tk)
	}
	cutoff := clk.Now().Add(time.Nanosecond)
	clk.Advance(time.Minute)
	mustCreate(t, s, task("c1-after", "c1", a2a.TaskStateSubmitted)) // a turn that started after the archive

	// A context whose session was replaced keeps its new session, and the tasks since.
	if err := s.ForgetSession(ctx, auth.Caller, "c2", "sesn_old", start); err != nil {
		t.Fatal(err)
	}
	if got := sessions(t, s); got["c2"].SessionID != "sesn_2" {
		t.Fatalf("forgetting a replaced session removed the context's current one: %+v", got)
	}

	if err := s.ForgetSession(ctx, auth.Caller, "c1", "sesn_1", cutoff); err != nil {
		t.Fatal(err)
	}
	if got := sessions(t, s); len(got) != 1 || got["c2"].SessionID != "sesn_2" {
		t.Fatalf("sessions = %+v, want c2's alone", got)
	}
	kourier := AsKourier()
	for id, kept := range map[string]bool{"c1-done": false, "c1-paused": false, "c1-after": true, "c2-done": true} {
		_, err := s.Get(kourier, a2a.TaskID(id))
		if kept != (err == nil) {
			t.Errorf("%s: %v, want kept %v", id, err, kept)
		}
	}
	if got, _ := s.MessageTask(kourier, "msg-c1-done"); got != nil {
		t.Error("the message of a forgotten task is kept")
	}
	if got, _ := s.MessageTask(kourier, "msg-c2-done"); got == nil {
		t.Error("the message of another context's task is gone")
	}
}

// Two owners' contexts with one context ID are two contexts: each owner's session, touch and forget leave the other's
// alone. A session with no owner is refused.
func testOwners(t *testing.T, h Harness) {
	s, clk := open(t, h)
	ctx := context.Background()
	t0 := clk.Now()
	for _, ss := range []store.Session{
		{Owner: auth.Caller, ContextID: "c1", SessionID: "sesn_legacy", LastActive: t0},
		{Owner: otherOwner, ContextID: "c1", SessionID: "sesn_other", LastActive: t0},
	} {
		if err := s.PutSession(ctx, ss); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutSession(ctx, store.Session{ContextID: "c2", SessionID: "sesn_none"}); err == nil {
		t.Fatal("PutSession stored a session with no owner")
	}
	mustCreateAs(AsKourier(), t, s, task("legacy-done", "c1", a2a.TaskStateCompleted))
	mustCreateAs(As(otherOwner), t, s, task("other-done", "c1", a2a.TaskStateCompleted))
	clk.Advance(time.Minute)

	if err := s.TouchSession(ctx, otherOwner, "c1", "sesn_other", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSession(ctx, otherOwner, "c1", "sesn_legacy", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	legacy, other := sessions(t, s), sessionsOf(t, s, otherOwner)
	if len(legacy) != 1 || legacy["c1"].SessionID != "sesn_legacy" || !legacy["c1"].LastActive.Equal(t0) ||
		len(other) != 1 || other["c1"].SessionID != "sesn_other" || !other["c1"].LastActive.Equal(t0.Add(time.Hour)) {
		t.Fatalf("legacy sessions %+v, other's %+v; want one each, touched only by its own owner's touch", legacy, other)
	}

	if err := s.ForgetSession(ctx, otherOwner, "c1", "sesn_other", clk.Now()); err != nil {
		t.Fatal(err)
	}
	if got := sessionsOf(t, s, otherOwner); len(got) != 0 {
		t.Fatalf("the other owner's sessions after its forget = %+v, want none", got)
	}
	if got := sessions(t, s); got["c1"].SessionID != "sesn_legacy" {
		t.Fatalf("the legacy agent's sessions after another owner's forget = %+v, want sesn_legacy kept", got)
	}
	if _, err := s.Get(AsKourier(), "legacy-done"); err != nil {
		t.Errorf("the legacy agent's task after another owner's forget: %v, want kept", err)
	}
	if _, err := s.Get(As(otherOwner), "other-done"); err == nil {
		t.Error("the forgotten owner's task is kept")
	}
}

func testReopen(t *testing.T, h Harness) {
	clk := NewClock()
	loc := h.New(t)
	s := h.Open(t, loc, clk.Now)
	kourier := AsKourier()
	mustCreate(t, s, task("t1", "c1", a2a.TaskStateInputRequired))
	if err := s.PutSession(context.Background(), store.Session{Owner: auth.Caller, ContextID: "c1", SessionID: "sesn_1", LastActive: clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("a second Close: %v", err)
	}

	again := h.Open(t, loc, clk.Now)
	if got, err := again.Get(kourier, "t1"); err != nil || got.Task.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("Get after reopen: %+v, %v", got, err)
	}
	if got, err := again.MessageTask(kourier, "msg-t1"); err != nil || got == nil || got.ID != "t1" {
		t.Fatalf("MessageTask after reopen: %+v %v", got, err)
	}
	if got := sessions(t, again); got["c1"].SessionID != "sesn_1" || !got["c1"].LastActive.Equal(clk.Now()) {
		t.Fatalf("sessions after reopen: %+v", got)
	}
}

// The paused tasks of an archived session are forgotten, with their message IDs, while the context keeps its other
// tasks: by context, those paused before a cutoff, and by task, a task while it is paused.
func testForgetPaused(t *testing.T, h Harness) {
	s, clk := open(t, h)
	ctx := context.Background()
	for _, tk := range []*a2a.Task{task("c1-paused", "c1", a2a.TaskStateInputRequired), task("c1-working", "c1", a2a.TaskStateWorking),
		task("c1-done", "c1", a2a.TaskStateCompleted), task("c2-paused", "c2", a2a.TaskStateInputRequired),
		task("c2-resumed", "c2", a2a.TaskStateInputRequired), task("c3-resumed", "c3", a2a.TaskStateInputRequired)} {
		mustCreate(t, s, tk)
	}
	mustCreateAs(As(otherOwner), t, s, task("other-paused", "c1", a2a.TaskStateInputRequired))
	cutoff := clk.Now().Add(time.Nanosecond)
	clk.Advance(time.Minute)
	mustCreate(t, s, task("c1-paused-after", "c1", a2a.TaskStateInputRequired))
	kourier := AsKourier()
	noMessage := func(what, messageID string) {
		t.Helper()
		if got, err := s.MessageTask(kourier, messageID); err != nil || got != nil {
			t.Errorf("the message of %s: %+v, %v, want none", what, got, err)
		}
	}

	if err := s.ForgetPausedBefore(ctx, auth.Caller, cutoff, "c2-resumed", "c3-resumed"); err != nil {
		t.Fatal(err)
	}
	for id, kept := range map[string]bool{"c1-paused": false, "c2-paused": false, "c1-working": true, "c1-done": true,
		"c2-resumed": true, "c3-resumed": true, "c1-paused-after": true} {
		_, err := s.Get(kourier, a2a.TaskID(id))
		if kept != (err == nil) {
			t.Errorf("%s after ForgetPausedBefore: %v, want kept %v", id, err, kept)
		}
	}
	noMessage("a forgotten paused task", "msg-c1-paused")
	noMessage("a forgotten paused task", "msg-c2-paused")
	if _, err := s.Get(As(otherOwner), "other-paused"); err != nil {
		t.Errorf("another owner's paused task: %v, want kept", err)
	}
	if err := s.ForgetPausedBefore(ctx, auth.Caller, cutoff); err != nil {
		t.Fatal(err)
	}
	for _, id := range []a2a.TaskID{"c2-resumed", "c3-resumed"} {
		if _, err := s.Get(kourier, id); err == nil {
			t.Errorf("%s after a ForgetPausedBefore that keeps none: kept", id)
		}
	}

	for _, id := range []a2a.TaskID{"c1-working", "c1-paused-after"} {
		if err := s.ForgetPausedTask(ctx, auth.Caller, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Get(kourier, "c1-working"); err != nil {
		t.Errorf("a working task after ForgetPausedTask: %v, want kept", err)
	}
	if _, err := s.Get(kourier, "c1-paused-after"); err == nil {
		t.Error("a paused task after ForgetPausedTask is kept")
	}
	noMessage("a task ForgetPausedTask forgot", "msg-c1-paused-after")
	if err := s.ForgetPausedTask(ctx, auth.Caller, "other-paused"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(As(otherOwner), "other-paused"); err != nil {
		t.Errorf("another owner's paused task after ForgetPausedTask of its ID: %v, want kept", err)
	}
}
