package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// sessionCreates is a Managed Agents API that records the body of each POST /v1/sessions and answers it with a
// session.
type sessionCreates struct {
	mu     sync.Mutex
	bodies []map[string]json.RawMessage
}

func (s *sessionCreates) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/sessions" {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(r.Body)
	var body map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(raw, &body)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.bodies = append(s.bodies, body)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"sesn_test","type":"session"}`)
}

// createSession runs SDK.CreateSession with vaults and no budget against a recording API, and returns the request body
// it sent.
func createSession(t *testing.T, vaults []string) map[string]json.RawMessage {
	t.Helper()
	return createBudgeted(t, vaults, nil)
}

// createBudgeted runs SDK.CreateSession with vaults and budget against a recording API, and returns the request body
// it sent.
func createBudgeted(t *testing.T, vaults []string, budget *int64) map[string]json.RawMessage {
	t.Helper()
	api := &sessionCreates{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	sdk := &SDK{
		Client:  anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0)),
		AgentID: "agent_test", EnvironmentID: "env_test", VaultIDs: vaults,
	}
	id, err := sdk.CreateSession(t.Context(), "a title", map[string]string{contextMetadataKey: "ctx-1"}, budget)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if id != "sesn_test" {
		t.Errorf("session ID = %q, want sesn_test", id)
	}
	if len(api.bodies) != 1 {
		t.Fatalf("%d session creates, want 1", len(api.bodies))
	}
	return api.bodies[0]
}

// A session is created with the vaults the adapter was given, in their order, beside the agent and environment.
func TestCreateSessionSendsVaultIDs(t *testing.T) {
	body := createSession(t, []string{"vlt_b", "vlt_a"})
	var got []string
	if err := json.Unmarshal(body["vault_ids"], &got); err != nil {
		t.Fatalf("vault_ids %s: %v", body["vault_ids"], err)
	}
	if want := []string{"vlt_b", "vlt_a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("vault_ids = %q, want %q", got, want)
	}
	if string(body["agent"]) != `"agent_test"` || string(body["environment_id"]) != `"env_test"` {
		t.Errorf("agent %s, environment_id %s: want the adapter's", body["agent"], body["environment_id"])
	}
}

// With no vaults the request carries no vault_ids at all, as it did before the setting existed; with no budget, no
// budget, so that the session is uncapped as before.
func TestCreateSessionWithoutVaults(t *testing.T) {
	body := createSession(t, nil)
	if v, ok := body["vault_ids"]; ok {
		t.Errorf("vault_ids = %s, want it left out", v)
	}
	if v, ok := body["budget"]; ok {
		t.Errorf("budget = %s, want it left out", v)
	}
}

// A budget is sent as the API takes it: the amount in cents as a string of digits, never a float, in USD.
func TestCreateSessionSendsTheBudget(t *testing.T) {
	body := createBudgeted(t, nil, cents(2050))
	if got, want := string(body["budget"]), `{"max_list_cost":{"amount":"2050","currency":"USD"},"type":"limit"}`; got != want {
		t.Errorf("budget = %s, want %s", got, want)
	}
}

// sessionUpdates is a Managed Agents API that answers GET /v1/sessions/sesn_1 with get, and records the body of each
// POST /v1/sessions/sesn_1, which it answers with status and reply.
type sessionUpdates struct {
	get    string
	status int
	reply  string

	mu     sync.Mutex
	bodies []string
}

func (s *sessionUpdates) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Should-Retry", "false")
	switch {
	case r.URL.Path != "/v1/sessions/sesn_1":
		http.NotFound(w, r)
	case r.Method == http.MethodGet:
		_, _ = io.WriteString(w, s.get)
	case r.Method == http.MethodPost:
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, string(raw))
		s.mu.Unlock()
		w.WriteHeader(s.status)
		_, _ = io.WriteString(w, s.reply)
	default:
		http.NotFound(w, r)
	}
}

// sdkAt is an SDK of the API api serves.
func sdkAt(t *testing.T, api http.Handler) *SDK {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return &SDK{Client: anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0))}
}

// A budget update sends the new ceiling as a create does, and a removal sends budget null, which the API reads as
// remove; neither sends any other field.
func TestSetBudgetSendsTheCeilingOrNull(t *testing.T) {
	api := &sessionUpdates{status: http.StatusOK, reply: `{"id":"sesn_1","type":"session"}`}
	sdk := sdkAt(t, api)
	if err := sdk.SetBudget(t.Context(), "sesn_1", cents(4000)); err != nil {
		t.Fatalf("SetBudget: %v", err)
	}
	if err := sdk.SetBudget(t.Context(), "sesn_1", nil); err != nil {
		t.Fatalf("SetBudget(nil): %v", err)
	}
	want := []string{`{"budget":{"max_list_cost":{"amount":"4000","currency":"USD"},"type":"limit"}}`, `{"budget":null}`}
	if !reflect.DeepEqual(api.bodies, want) {
		t.Errorf("update bodies = %q, want %q", api.bodies, want)
	}
}

// liveRefusal is the body the API answered a budget update it refused with, in a live run (2026-12-06): an
// invalid_request_error whose reason is in its message alone.
const liveRefusal = `{"type":"error","error":{"type":"invalid_request_error","message":"` + "`budget`" + ` can only be attached when a session is created: a session that has no budget cannot gain one, and removing a budget is permanent. A session's existing budget may be raised, lowered, or removed."},"request_id":"req_test"}`

// Any 400 the API answers a budget update with is a refusal of that budget, ErrBudgetRefused, whatever its body says
// or leaves out: the adapter does not read the reason from the error. Any other failure is not, and every one keeps the API's error
// for the metrics.
func TestSetBudgetRefusalIsA400(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		reply   string
		refused bool
	}{
		{"the live body", http.StatusBadRequest, liveRefusal, true},
		{"a reason in the details", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"no","details":{"error_code":"model_not_budgetable"}}}`, true},
		{"no body", http.StatusBadRequest, `{}`, true},
		{"a server error", http.StatusInternalServerError, `{"type":"error","error":{"type":"api_error","message":"budget_not_raised"}}`, false},
		{"unauthorized", http.StatusUnauthorized, `{"type":"error","error":{"type":"authentication_error","message":"no"}}`, false},
		{"forbidden", http.StatusForbidden, `{"type":"error","error":{"type":"permission_error","message":"no"}}`, false},
		{"not found", http.StatusNotFound, `{"type":"error","error":{"type":"not_found_error","message":"no"}}`, false},
		{"rate limited", http.StatusTooManyRequests, `{"type":"error","error":{"type":"rate_limit_error","message":"no"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sdk := sdkAt(t, &sessionUpdates{status: tc.status, reply: tc.reply})
			err := sdk.SetBudget(t.Context(), "sesn_1", cents(100))
			if err == nil {
				t.Fatal("SetBudget succeeded, want the API's error")
			}
			if got := errors.Is(err, ErrBudgetRefused); got != tc.refused {
				t.Errorf("errors.Is(%v, ErrBudgetRefused) = %v, want %v", err, got, tc.refused)
			}
			if status, ok := statusOf(err); !ok || status != tc.status {
				t.Errorf("statusOf = %d, %v; want the API's %d kept for the metrics", status, ok, tc.status)
			}
		})
	}
}

// A network failure is no refusal.
func TestSetBudgetNetworkFailureIsNoRefusal(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	sdk := &SDK{Client: anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0))}
	if err := sdk.SetBudget(t.Context(), "sesn_1", cents(100)); err == nil || errors.Is(err, ErrBudgetRefused) {
		t.Fatalf("SetBudget = %v, want an error that is not ErrBudgetRefused", err)
	}
}

// The spend of a session is its budget and its consumed list cost, in cents; either may be absent.
func TestSpendReadsTheBudgetAndTheListCost(t *testing.T) {
	for _, tc := range []struct {
		name              string
		get               string
		ceiling, consumed *int64
	}{
		{"both", `{"id":"sesn_1","budget":{"type":"limit","max_list_cost":{"amount":"2000","currency":"USD"}},"usage":{"list_cost":{"amount":"137","currency":"USD"}}}`, cents(2000), cents(137)},
		{"no budget", `{"id":"sesn_1","budget":null,"usage":{"list_cost":{"amount":"5","currency":"USD"}}}`, nil, cents(5)},
		{"no list cost yet", `{"id":"sesn_1","budget":{"type":"limit","max_list_cost":{"amount":"1","currency":"USD"}},"usage":{}}`, cents(1), nil},
		{"neither", `{"id":"sesn_1"}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sdkAt(t, &sessionUpdates{get: tc.get}).Spend(t.Context(), "sesn_1")
			if err != nil {
				t.Fatalf("Spend: %v", err)
			}
			if !reflect.DeepEqual(got, Spend{Ceiling: tc.ceiling, Consumed: tc.consumed}) {
				t.Errorf("spend = %s, want ceiling %s consumed %s", spendText(got), centsText(tc.ceiling), centsText(tc.consumed))
			}
		})
	}
	for _, get := range []string{
		`{"id":"sesn_1","budget":{"type":"limit","max_list_cost":{"amount":"20.00","currency":"USD"}}}`,
		`{"id":"sesn_1","usage":{"list_cost":{"amount":"5","currency":"EUR"}}}`,
	} {
		if got, err := sdkAt(t, &sessionUpdates{get: get}).Spend(t.Context(), "sesn_1"); err == nil {
			t.Errorf("Spend of %s = %s, want an error: an amount that is not whole US cents", get, spendText(got))
		}
	}
}

func spendText(s Spend) string {
	return "ceiling " + centsText(s.Ceiling) + " consumed " + centsText(s.Consumed)
}

func centsText(c *int64) string {
	if c == nil {
		return "none"
	}
	return strconv.FormatInt(*c, 10)
}

// The workspace's listing asks for every session, with no agent filter, and keeps the ones an adapter made that can
// still take a turn, with the owner, agent and environment each carries.
func TestAllSessionsListsTheWorkspace(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"sesn_legacy","type":"session","status":"idle","agent":{"id":"agent_l"},"environment_id":"env_l",
			 "metadata":{"a2a_context_id":"c1"},"updated_at":"2026-11-29T10:00:00Z"},
			{"id":"sesn_team","type":"session","status":"running","agent":{"id":"agent_t"},"environment_id":"env_t",
			 "metadata":{"a2a_context_id":"c1","a2a_owner":"claudemanagedagent:team-a/reviewer"}},
			{"id":"sesn_foreign","type":"session","status":"idle","agent":{"id":"agent_l"},"environment_id":"env_l","metadata":{}},
			{"id":"sesn_ended","type":"session","status":"terminated","agent":{"id":"agent_l"},"environment_id":"env_l",
			 "metadata":{"a2a_context_id":"c2"}},
			{"id":"sesn_archived","type":"session","status":"idle","agent":{"id":"agent_l"},"environment_id":"env_l",
			 "archived_at":"2026-11-29T11:00:00Z","metadata":{"a2a_context_id":"c3"}}
		],"next_page":null}`)
	}))
	t.Cleanup(srv.Close)
	sdk := &SDK{Client: anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0))}
	got, err := sdk.AllSessions(t.Context())
	if err != nil {
		t.Fatalf("AllSessions: %v", err)
	}
	if strings.Contains(query, "agent_id") {
		t.Errorf("the listing's query %q filters by agent", query)
	}
	want := []SessionInfo{
		{ID: "sesn_legacy", ContextID: "c1", AgentID: "agent_l", EnvironmentID: "env_l", LastActive: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)},
		{ID: "sesn_team", ContextID: "c1", Owner: "claudemanagedagent:team-a/reviewer", AgentID: "agent_t", EnvironmentID: "env_t"},
	}
	if len(got) != len(want) {
		t.Fatalf("sessions = %+v, want %+v", got, want)
	}
	for i := range want {
		if g, w := got[i], want[i]; g.ID != w.ID || g.ContextID != w.ContextID || g.Owner != w.Owner || g.AgentID != w.AgentID ||
			g.EnvironmentID != w.EnvironmentID || !g.LastActive.Equal(w.LastActive) {
			t.Errorf("session %d = %+v, want %+v", i, g, w)
		}
	}
}

// transportFunc answers a client's requests without a network, so that a test can run them on synctest's clock.
type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// quietBody is the body of an event stream that sends nothing for quiet, and then data. A read ends early with the
// error of ctx, the request's, as a network connection's does.
type quietBody struct {
	ctx   context.Context
	quiet time.Duration
	data  io.Reader
}

func (b *quietBody) Read(p []byte) (int, error) {
	if b.quiet > 0 {
		select {
		case <-time.After(b.quiet):
			b.quiet = 0
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	return b.data.Read(p)
}

func (b *quietBody) Close() error { return nil }

// A session's stream stays open however long the session is silent. The SDK's own limit is 5 minutes, less than the
// adapter waits for a silent tool; the turn's timers (TOOL_RESULT_TIMEOUT and the turn limit) decide instead.
func TestStreamOutlivesASilentSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Request:    r,
				Body: &quietBody{ctx: r.Context(), quiet: time.Hour,
					data: strings.NewReader("event: message\ndata: {\"id\":\"sevt_1\",\"type\":\"session.status_idle\"}\n\n")},
			}, nil
		})
		sdk := &SDK{Client: anthropic.NewClient(option.WithHTTPClient(&http.Client{Transport: transport}),
			option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0))}
		stream, err := sdk.Stream(t.Context(), "sesn_test")
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		defer func() { _ = stream.Close() }()
		start := time.Now()
		if !stream.Next() {
			t.Fatalf("the stream ended after %s with no event: %v", time.Since(start), stream.Err())
		}
		if got := stream.Current(); got.ID != "sevt_1" {
			t.Errorf("event = %+v, want sevt_1", got)
		}
		if waited := time.Since(start); waited != time.Hour {
			t.Errorf("waited %s for the event, want 1h", waited)
		}
	})
}
