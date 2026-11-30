package adapter

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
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

// createSession runs SDK.CreateSession with vaults against a recording API, and returns the request body it sent.
func createSession(t *testing.T, vaults []string) map[string]json.RawMessage {
	t.Helper()
	api := &sessionCreates{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	sdk := &SDK{
		Client:  anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0)),
		AgentID: "agent_test", EnvironmentID: "env_test", VaultIDs: vaults,
	}
	id, err := sdk.CreateSession(t.Context(), "a title", map[string]string{contextMetadataKey: "ctx-1"})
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

// With no vaults the request carries no vault_ids at all, as it did before the setting existed.
func TestCreateSessionWithoutVaults(t *testing.T) {
	if v, ok := createSession(t, nil)["vault_ids"]; ok {
		t.Errorf("vault_ids = %s, want it left out", v)
	}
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
