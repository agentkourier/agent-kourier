package broker

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/session"
	"github.com/agentkourier/agent-kourier/internal/store"
	"github.com/agentkourier/agent-kourier/internal/store/postgres"
	"github.com/agentkourier/agent-kourier/internal/store/sqlite/sqlitetest"
	"github.com/agentkourier/agent-kourier/internal/testutil"
)

// failingStartAgent answers every send of the turns whose message ID ends in bad with a JSON-RPC -32603 and names no task, and completes
// every other turn.
type failingStartAgent struct {
	stopTestAgent
	bad string
}

func (a *failingStartAgent) Send(ctx context.Context, msg *a2a.Message, h agent.Handler) error {
	if strings.HasSuffix(msg.ID, a.bad) {
		return fmt.Errorf("send message: %w", a2a.NewError(a2a.ErrInternalError, "FAKE-ERROR-TEXT"))
	}
	return a.stopTestAgent.Send(ctx, msg, h)
}

// From the Intake through the session manager to the store and back: with maxConcurrent 1, a webhook event's start whose send the agent
// answers with an error holds the trigger's one place while it is tried again, is given up on, and then holds it no more: the next event
// for another thread is admitted, with no new message in the thread that failed and no restart.
func TestAStartTheAgentAnswersWithAnErrorFreesItsPlaceWhenItIsGivenUpOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(t *testing.T) store.Store
	}{
		{"SQLite", func(t *testing.T) store.Store { return sqlitetest.Open(t) }},
		{"Postgres", openPostgres},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.open(t)
			s := newWebhookStarter(t)

			// The manager's clock moves on by every wait, so that the default backoff passes at once, and the first wait is held until the
			// test has seen the place taken.
			var clock atomic.Int64
			began := time.Now().UnixNano()
			clock.Store(began)
			now := func() time.Time { return time.Unix(0, clock.Load()) }
			waiting, goOn := make(chan struct{}), make(chan struct{})
			var once sync.Once
			release := sync.OnceFunc(func() { close(goOn) })
			after := func(d time.Duration) <-chan time.Time {
				clock.Add(int64(d))
				once.Do(func() { close(waiting) })
				passed := make(chan time.Time, 1)
				go func() { <-goOn; passed <- now() }()
				return passed
			}
			var mu sync.Mutex
			var reports []session.TurnReport
			reported := func(thread string) (out []session.TurnReport) {
				mu.Lock()
				defer mu.Unlock()
				for _, r := range reports {
					if r.Key.Thread == thread {
						out = append(out, r)
					}
				}
				return out
			}
			var ended atomic.Int32
			mgr, err := session.New(session.Config{
				Context: s.tel.Ctx, Store: st, Questions: st, Audit: stopTestAudit{}, Users: stopTestUsers{}, Sink: &stopTestSink{},
				Bindings:  stopTestBindings{b: session.Backend{ThreadTTL: time.Hour, Agent: &failingStartAgent{bad: ":e1"}}},
				TextReply: session.NoTextReply, ThreadContext: session.NoThreadContext, Logger: testutil.DiscardLogger(),
				OnTurnEnd: func(string, session.TurnOutcome) { ended.Add(1) },
				OnTurnReport: func(_ context.Context, r session.TurnReport) {
					mu.Lock()
					defer mu.Unlock()
					reports = append(reports, r)
				},
				Now: now, After: after,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				release()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := mgr.Close(ctx); err != nil {
					t.Error(err)
				}
			})
			s.submit, s.takes = mgr, mgr.Takes
			in := webhookWorldOn(t, s, v1alpha1.TriggerLimits{RateLimit: &v1alpha1.RateLimit{MaxRuns: 10, Per: metav1.Duration{Duration: time.Hour}, MaxConcurrent: 1}, MaxRunsPerDay: new(int32(0))}, st)
			event := func(id, thread string) chat.Inbound {
				m := webhookMatch(id).Message
				m.At.Thread = thread
				return m
			}
			decisions := func(want map[string]float64) {
				t.Helper()
				for decision, n := range want {
					if got := s.tel.Counter(t, "agentkourier_trigger_decisions_total", map[string]string{"binding": startBinding, "decision": decision}); got != n {
						t.Errorf("decisions %s = %v; want %v", decision, got, n)
					}
				}
			}

			if err := in.Message(s.tel.Ctx, event("e1", "pr-42")); err != nil {
				t.Fatalf("Message e1 = %v", err)
			}
			select {
			case <-waiting: // its first send failed
			case <-time.After(30 * time.Second):
				t.Fatal("the failed send was not tried again")
			}
			if err := in.Message(s.tel.Ctx, event("e2", "pr-43")); err != nil {
				t.Fatalf("Message e2 = %v", err)
			}
			decisions(map[string]float64{"started": 1, "limited": 1}) // e1 is still to be sent, so it holds the one place

			release()
			testutil.Eventually(t, "the failed start to end", func() bool { return ended.Load() == 1 })
			if held := time.Duration(clock.Load() - began); held != 3*time.Second { // the backoffs of 1 and 2 seconds between three sends
				t.Errorf("the start held its place for %v of backoff; want 3s", held)
			}
			if got := reported("pr-42"); len(got) != 1 || got[0].Outcome != session.TurnAgentError || got[0].NoticeKind != session.NoticeFailed {
				t.Errorf("reports of the failed start = %+v; want one, %s", got, session.TurnAgentError)
			}

			if err := in.Message(s.tel.Ctx, event("e3", "pr-44")); err != nil {
				t.Fatalf("Message e3 = %v", err)
			}
			decisions(map[string]float64{"started": 2, "limited": 1})
			testutil.Eventually(t, "the next start to end", func() bool { return ended.Load() == 2 })
			if got := reported("pr-44"); len(got) != 1 || got[0].Outcome != session.TurnCompleted {
				t.Errorf("reports of the next start = %+v; want one, %s", got, session.TurnCompleted)
			}
		})
	}
}

// openPostgres opens a Postgres store that leads, in a schema of the test's own, and skips the test when no database is named.
func openPostgres(t *testing.T) store.Store {
	t.Helper()
	dsn, _ := freshSchema(t)
	st, err := postgres.Open(t.Context(), dsn, postgres.WithLogger(testutil.DiscardLogger()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Lead(t.Context(), "test"); err != nil { // only the leader may write
		t.Fatal(err)
	}
	return st
}
