package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// serve serves exec on st as the kit's runtime serves a backend on the leader (Addon.Handler, behind telemetry.Extract),
// with the caller check off, so that every request runs as the legacy agent's caller, and returns an A2A client of it.
// tel counts the turns, and may be nil. The server stops when the test ends.
func serve(t *testing.T, exec *Executor, st *store.Store, tel *telemetry.Telemetry) *a2aclient.Client {
	t.Helper()
	return dial(t, serveURL(t, exec, st, tel), nil)
}

// serveURL serves exec as serve does and returns the endpoint's URL.
func serveURL(t *testing.T, exec *Executor, st *store.Store, tel *telemetry.Telemetry) string {
	t.Helper()
	return serveSeen(t, exec, st, tel, nil)
}

// serveSeen serves exec as serveURL does, and hands the server's context of each request to requests, when it is not
// nil, before it serves it.
func serveSeen(t *testing.T, exec *Executor, st *store.Store, tel *telemetry.Telemetry, requests chan<- context.Context) string {
	t.Helper()
	return serveAs(t, exec, st, tel, auth.Open{}, requests)
}

// serveAs serves exec as serveSeen does, with verifier as the caller check.
func serveAs(t *testing.T, exec *Executor, st *store.Store, tel *telemetry.Telemetry, verifier auth.Verifier, requests chan<- context.Context) string {
	t.Helper()
	srv := httptest.NewServer(nil)
	t.Cleanup(srv.Close)
	url := srv.URL + runtime.A2APath
	check := &auth.Check{Verifier: verifier, Log: slog.New(slog.DiscardHandler)}
	endpoint := telemetry.Extract(Addon("9.9.9-test", API{}).Handler(exec, st, check, url, tel))
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests != nil {
			requests <- r.Context()
		}
		endpoint.ServeHTTP(w, r)
	})
	return url
}

// dial is an A2A client of the endpoint at url, over transport (nil is a plain one).
func dial(t *testing.T, url string, transport http.RoundTripper) *a2aclient.Client {
	t.Helper()
	if transport == nil {
		transport = &http.Transport{}
	}
	card := &a2a.AgentCard{Name: "test", Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: true},
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(url, a2a.TransportProtocolJSONRPC)}}
	c, err := a2aclient.NewFromCard(t.Context(), card, a2aclient.WithDefaultsDisabled(),
		a2aclient.WithJSONRPCTransport(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// kourier is a context whose call runs as the legacy agent's caller, for a test that reads the store itself.
func kourier(ctx context.Context) context.Context { return as(ctx, auth.Caller) }

// as is a context whose call runs as owner.
func as(ctx context.Context, owner string) context.Context {
	ctx, callCtx := a2asrv.NewCallContext(ctx, nil)
	callCtx.User = a2asrv.NewAuthenticatedUser(owner, nil)
	return ctx
}

// The agent and environment the fake's legacy agent runs, which the kit's tests configure as CMA_AGENT_ID and
// CMA_ENVIRONMENT_ID.
const (
	fakeAgentID       = "agent_fake"
	fakeEnvironmentID = "env_fake"
)

// legacyExec is e, on b's sessions, serving the legacy agent with b's sessions created on the fake's legacy agent and
// environment, as Addon builds it.
func legacyExec(b Backend, e *Executor) *Executor {
	e.Sessions = b
	e.ServeOwner(auth.Caller, Agent{AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID, Creator: b})
	return e
}

// newStore is a SQLite store in the test's directory, stamped by now (nil is time.Now), closed when the test ends.
func newStore(t *testing.T, now func() time.Time) *store.Store {
	t.Helper()
	return openStore(t, filepath.Join(t.TempDir(), "cma.db"), now)
}

// openStore opens the SQLite store at path; the test closes it when it ends, or before to reopen the file.
func openStore(t *testing.T, path string, now func() time.Time) *store.Store {
	t.Helper()
	s, err := store.OpenSQLite(context.Background(), path, store.Options{Now: now})
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// corrupt overwrites the stored record of task id with one that does not decode, as a damaged or foreign write leaves it.
func corrupt(t *testing.T, s *store.Store, id string) {
	t.Helper()
	if err := s.Write(context.Background(), func(q kitstore.Querier) error {
		_, err := q.Exec(context.Background(), `UPDATE a2a_tasks SET payload = ? WHERE id = ?`, []byte(`[1]`), id)
		return err
	}); err != nil {
		t.Fatalf("corrupt %s: %v", id, err)
	}
}

// fakeBackend is a Managed Agents workspace in memory. A stream receives only the events published after it opened,
// as the real one does. respond scripts the agents: it returns the events that follow an outbound event, which the fake
// publishes after the event's echo for a user.message or a user.interrupt, unless they hold that echo already. As a Creator
// it creates the legacy agent's sessions (fakeAgentID, in fakeEnvironmentID); agent is the Agent of another.
type fakeBackend struct {
	mu         sync.Mutex
	sessions   []string
	records    map[string]*fakeSession
	archived   []string
	archiveErr error // returned, once, by the next Archive
	createErr  error // returned, once, by the next CreateSession
	sendErr    error // returned by every Send, which then sends nothing
	spendErr   error // returned, once, by the next Spend
	// budgetErrs are returned, one each, by the next SetBudget calls, which then change nothing.
	budgetErrs []error
	// refused runs, under mu, when SetBudget answers ErrBudgetRefused, with the session's record: what a test changes
	// there, the next Spend reads.
	refused func(f *fakeBackend, r *fakeSession)
	// budgets are the budgets SetBudget was called with, in order, by session; a removal is -1.
	budgets map[string][]int64
	// spendReads counts the Spend calls.
	spendReads int
	sent       []sentEvent
	streams    map[string][]*fakeStream
	respond    func(session string, out Outbound) []Event
	seq        int
	// beforeCreate, beforeSend and beforeArchive, when set, run before the call does anything, outside the fake's
	// lock: a test blocks in them to hold a call open.
	beforeCreate  func(contextID string)
	beforeSend    func(session string, events []Outbound)
	beforeArchive func(session string)
}

// fakeSession is what the fake keeps of a session for AllSessions and Archive.
type fakeSession struct {
	contextID, owner       string
	agentID, environmentID string
	lastActive             time.Time
	archived               bool
	// budget and consumed are the session's budget and the list cost it has consumed, in cents; nil for none, or
	// not yet tracked. A budget once removed never comes back, as the API keeps it.
	budget, consumed *int64
}

type sentEvent struct {
	session string
	out     Outbound
}

func newFake(respond func(session string, out Outbound) []Event) *fakeBackend {
	return &fakeBackend{streams: map[string][]*fakeStream{}, records: map[string]*fakeSession{}, respond: respond,
		budgets: map[string][]int64{}}
}

func (f *fakeBackend) CreateSession(ctx context.Context, title string, metadata map[string]string, budget *int64) (string, error) {
	return fakeCreator{f, fakeAgentID, fakeEnvironmentID}.CreateSession(ctx, title, metadata, budget)
}

// agent is the Agent whose sessions the fake creates on agentID, in environmentID.
func (f *fakeBackend) agent(agentID, environmentID string) Agent {
	return Agent{AgentID: agentID, EnvironmentID: environmentID, Creator: fakeCreator{f, agentID, environmentID}}
}

// fakeCreator creates the fake's sessions of one agent.
type fakeCreator struct {
	f                      *fakeBackend
	agentID, environmentID string
}

func (c fakeCreator) CreateSession(_ context.Context, _ string, metadata map[string]string, budget *int64) (string, error) {
	f := c.f
	if f.beforeCreate != nil {
		f.beforeCreate(metadata[contextMetadataKey])
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.createErr; err != nil {
		f.createErr = nil
		return "", err
	}
	id := fmt.Sprintf("sesn_%d", len(f.sessions)+1)
	f.sessions = append(f.sessions, id)
	f.records[id] = &fakeSession{contextID: metadata[contextMetadataKey], owner: metadata[ownerMetadataKey],
		agentID: c.agentID, environmentID: c.environmentID, budget: copyCents(budget)}
	return id, nil
}

// copyCents is a copy of c that shares nothing with it.
func copyCents(c *int64) *int64 {
	if c == nil {
		return nil
	}
	v := *c
	return &v
}

// cents is c as a pointer, for a test's budget.
func cents(c int64) *int64 { return &c }

func (f *fakeBackend) Spend(_ context.Context, session string) (Spend, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spendReads++
	if err := f.spendErr; err != nil {
		f.spendErr = nil
		return Spend{}, err
	}
	r, ok := f.records[session]
	if !ok {
		return Spend{}, fmt.Errorf("no session %s", session)
	}
	return Spend{Ceiling: copyCents(r.budget), Consumed: copyCents(r.consumed)}, nil
}

// SetBudget sets the session's budget as the API does: it refuses, with ErrBudgetRefused alone as the API names no
// reason, one for a session with no budget, and one at or below what the session has consumed.
func (f *fakeBackend) SetBudget(_ context.Context, session string, budget *int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	record := int64(-1)
	if budget != nil {
		record = *budget
	}
	f.budgets[session] = append(f.budgets[session], record)
	r, ok := f.records[session]
	err := f.setBudget(r, ok, session, budget)
	if errors.Is(err, ErrBudgetRefused) && f.refused != nil && ok {
		f.refused(f, r)
	}
	return err
}

// setBudget is SetBudget's answer for r, the record of session (ok if there is one), under mu.
func (f *fakeBackend) setBudget(r *fakeSession, ok bool, session string, budget *int64) error {
	if len(f.budgetErrs) > 0 {
		err := f.budgetErrs[0]
		f.budgetErrs = f.budgetErrs[1:]
		return err
	}
	switch {
	case !ok:
		return fmt.Errorf("no session %s", session)
	case budget == nil:
		r.budget = nil
	case r.budget == nil, r.consumed != nil && *budget <= *r.consumed:
		return ErrBudgetRefused
	default:
		r.budget = copyCents(budget)
	}
	return nil
}

// spent sets what session has consumed, in cents, and its budget (nil for none).
func (f *fakeBackend) spent(session string, consumed, budget *int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.records[session]
	r.consumed, r.budget = copyCents(consumed), copyCents(budget)
}

// budgetCalls are the budgets SetBudget was called with for session, in order; a removal is -1.
func (f *fakeBackend) budgetCalls(session string) []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.budgets[session]...)
}

// seed adds a session of the legacy agent that exists before the adapter starts, with no owner, as an earlier release
// created it.
func (f *fakeBackend) seed(id, contextID string, lastActive time.Time) {
	f.seedAs(id, contextID, "", fakeAgentID, fakeEnvironmentID, lastActive)
}

// seedAs adds a session of owner ("" for none) on agentID, in environmentID, that exists before the adapter starts.
func (f *fakeBackend) seedAs(id, contextID, owner, agentID, environmentID string, lastActive time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records[id] = &fakeSession{contextID: contextID, owner: owner, agentID: agentID, environmentID: environmentID, lastActive: lastActive}
}

// created is what the fake keeps of session id, which it must have.
func (f *fakeBackend) created(t *testing.T, id string) fakeSession {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.records[id]
	if !ok {
		t.Fatalf("the fake has no session %s", id)
	}
	return *r
}

func (f *fakeBackend) AllSessions(_ context.Context) ([]SessionInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []SessionInfo
	for id, r := range f.records {
		if !r.archived && r.contextID != "" {
			out = append(out, SessionInfo{ID: id, ContextID: r.contextID, Owner: r.owner, AgentID: r.agentID,
				EnvironmentID: r.environmentID, LastActive: r.lastActive})
		}
	}
	return out, nil
}

func (f *fakeBackend) Archive(_ context.Context, session string) error {
	if f.beforeArchive != nil {
		f.beforeArchive(session)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.archiveErr; err != nil {
		f.archiveErr = nil
		return err
	}
	if r, ok := f.records[session]; ok {
		r.archived = true
	}
	f.archived = append(f.archived, session)
	return nil
}

func (f *fakeBackend) archivedSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.archived...)
}

func (f *fakeBackend) Stream(ctx context.Context, session string) (EventStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := &fakeStream{ch: make(chan Event, 64), done: make(chan struct{})}
	f.streams[session] = append(f.streams[session], s)
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-s.done:
		}
	}()
	return s, nil
}

func (f *fakeBackend) Send(_ context.Context, session string, events ...Outbound) error {
	if f.beforeSend != nil {
		f.beforeSend(session, events)
	}
	f.mu.Lock()
	if f.sendErr != nil {
		f.mu.Unlock()
		return f.sendErr
	}
	var follow []Event
	for _, ev := range events {
		f.sent = append(f.sent, sentEvent{session: session, out: ev})
		var answer []Event
		if f.respond != nil {
			answer = f.respond(session, ev)
		}
		follow = append(follow, echoed(ev, answer)...)
	}
	f.mu.Unlock()
	f.publish(session, follow...)
	return nil
}

// echoed is answer, the events that follow out, with out's echo first when out is a user.message or a user.interrupt
// and answer holds none: the API publishes each as the session takes it. A script that places the echo itself, after
// a stale idle for one, keeps its order, and one that begins with leftQueued gets none.
func echoed(out Outbound, answer []Event) []Event {
	var echo Event
	switch {
	case out.Message != nil:
		echo = Event{Type: evUserMessage, Content: []ContentBlock{{Type: "text", Text: *out.Message}}}
	case out.Interrupt:
		echo = Event{Type: evUserInterrupt}
	default:
		return answer
	}
	if len(answer) > 0 && answer[0].Type == leftQueued {
		return answer[1:]
	}
	if slices.ContainsFunc(answer, func(ev Event) bool { return ev.Type == echo.Type }) {
		return answer
	}
	return append([]Event{echo}, answer...)
}

// leftQueued is the type of the event an answer begins with when the session leaves the event it answers in its queue:
// the fake publishes the rest, and no echo.
const leftQueued = "fake.left_queued"

// queued is the events that follow a message the session does not take.
func queued(events ...Event) []Event { return append([]Event{{Type: leftQueued}}, events...) }

// echoOf is the echo of a user.message of text, where a script places it itself.
func echoOf(text string) Event {
	return Event{Type: evUserMessage, ProcessedAt: processed(), Content: []ContentBlock{{Type: "text", Text: text}}}
}

// publish delivers events to every open stream of the session, giving each an ID if it has none.
func (f *fakeBackend) publish(session string, events ...Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ev := range events {
		if ev.ID == "" {
			f.seq++
			ev.ID = fmt.Sprintf("sevt_%d", f.seq)
		}
		for _, s := range f.streams[session] {
			s.push(ev)
		}
	}
}

// endStreams ends every open stream of the session, as a lost connection does; the session runs on.
func (f *fakeBackend) endStreams(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.streams[session] {
		_ = s.Close()
	}
}

func (f *fakeBackend) sentEvents() []sentEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentEvent(nil), f.sent...)
}

func (f *fakeBackend) sessionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

type fakeStream struct {
	ch     chan Event
	done   chan struct{}
	once   sync.Once
	cur    Event
	closed bool
	mu     sync.Mutex
}

func (s *fakeStream) push(ev Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.ch <- ev
}

func (s *fakeStream) Next() bool {
	select {
	case ev := <-s.ch:
		s.cur = ev
		return true
	case <-s.done:
		return false
	}
}

func (s *fakeStream) Current() Event { return s.cur }
func (s *fakeStream) Err() error     { return nil }
func (s *fakeStream) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		close(s.done)
	})
	return nil
}

// Event builders for scripts.

func processed() *time.Time { t := time.Now(); return &t }

func running() Event { return Event{Type: evStatusRunning} }

func idle(reason string, ids ...string) Event {
	return Event{Type: evStatusIdle, StopReason: &StopReason{Type: reason, EventIDs: ids}}
}

func say(text string) Event {
	return Event{Type: evAgentMessage, Content: []ContentBlock{{Type: "text", Text: text}}}
}

func toolUse(id, name string, input map[string]any, permission string) Event {
	raw, _ := json.Marshal(input)
	return Event{ID: id, Type: evAgentToolUse, Name: name, Input: raw, EvaluatedPermission: permission}
}

func toolResult(useID, text string) Event {
	return Event{Type: evAgentToolResult, ToolUseID: useID, Content: []ContentBlock{{Type: "text", Text: text}}}
}
