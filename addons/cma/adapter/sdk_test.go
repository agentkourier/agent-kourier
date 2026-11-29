package adapter

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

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
