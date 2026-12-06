package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// fakeAPIKey is the key the define scenario's tests send the fake, which checks none: an obviously fake value.
const fakeAPIKey = "fake-livecheck-api-key"

// defineVars are the variables the define scenario needs, with fake values.
var defineVars = map[string]string{"ANTHROPIC_API_KEY": fakeAPIKey, "DEFINE_ENVIRONMENT_ID": "env_livecheck", "DEFINE_MODEL": "claude-livecheck-1"}

// workspace is the fake Managed Agents API as the define scenario needs it. The fake's sessions do not say which
// version of their agent they run, so the workspace records the agent's version when it creates a session, and adds it
// to the session's answer, as the API pins it. With moving set it adds the agent's current version instead, as a
// workspace that moved sessions to a new version would; with bumping set, every update of an agent first edits it, as
// a workspace that made a version for an update that changes nothing would look to the scenario. With dropBudget set
// it creates every session without a budget; with takeLostBudget it takes, answering 200 and changing nothing, a
// budget the fake refuses on a session that has none, and with takeLowBudget one it refuses on a session that has one;
// with refuseAs set it answers each budget the fake refuses with that status in place of 400: as workspaces that
// broke the budget the add-on relies on would.
type workspace struct {
	fake *fakecma.Server

	mu             sync.Mutex
	pinned         map[string]int64 // by session ID
	moving         bool
	bumping        bool
	dropBudget     bool
	takeLostBudget bool
	takeLowBudget  bool
	refuseAs       int
	requests       int
}

func (w *workspace) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	w.requests++
	w.mu.Unlock()
	rest, isSession := strings.CutPrefix(r.URL.Path, "/v1/sessions")
	agentRest, isAgent := strings.CutPrefix(r.URL.Path, "/v1/agents/")
	switch {
	case isSession && rest == "" && r.Method == http.MethodPost:
		w.mu.Lock()
		drop := w.dropBudget
		w.mu.Unlock()
		if drop {
			withoutBudget(r)
		}
		rec := w.forward(r)
		var s struct {
			ID    string `json:"id"`
			Agent struct {
				ID string `json:"id"`
			} `json:"agent"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &s) == nil && s.ID != "" {
			agent, _ := w.fake.Agent(s.Agent.ID)
			w.mu.Lock()
			w.pinned[s.ID] = agent.Version
			w.mu.Unlock()
		}
		reply(rw, rec)
	case isSession && strings.Count(rest, "/") == 1 && r.Method == http.MethodGet:
		rec := w.forward(r)
		var body map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			reply(rw, rec)
			return
		}
		agent, _ := body["agent"].(map[string]any)
		if agent != nil {
			id, _ := agent["id"].(string)
			w.mu.Lock()
			version, moving := w.pinned[strings.TrimPrefix(rest, "/")], w.moving
			w.mu.Unlock()
			if moving {
				current, _ := w.fake.Agent(id)
				version = current.Version
			}
			agent["version"] = version
		}
		out, _ := json.Marshal(body)
		rec.Body = bytes.NewBuffer(out)
		reply(rw, rec)
	case isSession && budgetUpdate(r, rest):
		rec := w.forward(r)
		if rec.Code != http.StatusBadRequest {
			reply(rw, rec)
			return
		}
		session, _ := w.fake.Session(strings.TrimPrefix(rest, "/"))
		w.mu.Lock()
		take := w.takeLostBudget && session.Budget == nil || w.takeLowBudget && session.Budget != nil
		refuseAs := w.refuseAs
		w.mu.Unlock()
		switch {
		case take:
			rw.Header().Set("Content-Type", "application/json")
			_, _ = rw.Write([]byte("{}"))
		case refuseAs != 0:
			rec.Code = refuseAs
			reply(rw, rec)
		default:
			reply(rw, rec)
		}
	case isAgent && !strings.Contains(agentRest, "/") && r.Method == http.MethodPost:
		w.mu.Lock()
		bumping := w.bumping
		w.mu.Unlock()
		if bumping {
			w.fake.EditAgent(agentRest, "an edit made elsewhere")
		}
		w.fake.ServeHTTP(rw, r)
	default:
		w.fake.ServeHTTP(rw, r)
	}
}

// withoutBudget removes the budget from r, a session create.
func withoutBudget(r *http.Request) {
	var body map[string]json.RawMessage
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		return
	}
	delete(body, "budget")
	out, _ := json.Marshal(body)
	r.Body = io.NopCloser(bytes.NewReader(out))
	r.ContentLength = int64(len(out))
}

// forward is the fake's answer to r, recorded. Not for a stream, which must reach the client as it comes.
func (w *workspace) forward(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	w.fake.ServeHTTP(rec, r)
	return rec
}

func reply(rw http.ResponseWriter, rec *httptest.ResponseRecorder) {
	maps.Copy(rw.Header(), rec.Header())
	rw.Header().Del("Content-Length")
	rw.WriteHeader(rec.Code)
	_, _ = rw.Write(rec.Body.Bytes())
}

// newWorkspace serves a new fake behind a workspace, and returns it with a client of it.
func newWorkspace(t *testing.T) (*workspace, *anthropic.Client) {
	t.Helper()
	fake := fakecma.New()
	w := &workspace{fake: fake, pinned: map[string]int64{}}
	srv := httptest.NewServer(w)
	t.Cleanup(func() {
		fake.Close()
		srv.Close()
	})
	client := anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey(fakeAPIKey), option.WithMaxRetries(0))
	return w, &client
}

func getenv(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func defineContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// The scenario refuses to start, before any call, unless each of its variables is set, and names those unset.
func TestDefineNeedsItsVariables(t *testing.T) {
	for _, unset := range defineEnv {
		t.Run(unset, func(t *testing.T) {
			w, client := newWorkspace(t)
			vars := maps.Clone(defineVars)
			delete(vars, unset)
			err := runDefine(defineContext(t), getenv(vars), client)
			if err == nil || !strings.Contains(err.Error(), "unset: "+unset) {
				t.Fatalf("runDefine = %v, want a refusal naming %s", err, unset)
			}
			if strings.Contains(err.Error(), fakeAPIKey) {
				t.Fatalf("the refusal shows the API key: %v", err)
			}
			if w.requests != 0 {
				t.Fatalf("the workspace got %d requests, want none", w.requests)
			}
		})
	}
}

// Against a workspace that behaves as the docs say, every check passes, and the agent and the sessions it made are
// archived.
func TestDefinePassesAgainstTheFake(t *testing.T) {
	w, client := newWorkspace(t)
	if err := runDefine(defineContext(t), getenv(defineVars), client); err != nil {
		t.Fatalf("runDefine: %v", err)
	}
	made := w.fake.Agents()
	if len(made) != 1 {
		t.Fatalf("the workspace has %d agents, want the one the scenario made", len(made))
	}
	agent := made[0]
	switch {
	case !agent.Archived:
		t.Error("the agent is not archived")
	case !strings.HasPrefix(agent.Metadata["kourier_install"], "livecheck-"):
		t.Errorf("kourier_install = %q, want a throwaway livecheck- tag", agent.Metadata["kourier_install"])
	case agent.Metadata["kourier_owner"] == "":
		t.Error("the agent has no kourier_owner tag")
	}
	sessions := w.fake.Sessions()
	if len(sessions) != 2 {
		t.Fatalf("the workspace has %d sessions, want 2", len(sessions))
	}
	for _, s := range sessions {
		if !s.Archived {
			t.Errorf("session %s is not archived", s.ID)
		}
	}
}

// The scenario fails, and still archives what it made, when the workspace breaks what the docs say: a session moved to
// the agent's new version, or a version made by an update that changes nothing.
func TestDefineFailsWhenTheWorkspaceBreaksTheDocs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(*workspace)
		wants string
	}{
		{"a session moves to the new version", func(w *workspace) { w.moving = true }, "runs version"},
		{"an unchanged update makes a version", func(w *workspace) { w.bumping = true }, "changes nothing made version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client := newWorkspace(t)
			tc.set(w)
			err := runDefine(defineContext(t), getenv(defineVars), client)
			if err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("runDefine = %v, want a failure with %q", err, tc.wants)
			}
			for _, a := range w.fake.Agents() {
				if !a.Archived {
					t.Errorf("agent %s is left unarchived after the failure", a.ID)
				}
			}
			for _, s := range w.fake.Sessions() {
				if !s.Archived {
					t.Errorf("session %s is left unarchived after the failure", s.ID)
				}
			}
		})
	}
}

// The define scenario runs only when ONLY names it; the others run when ONLY is empty or names them.
func TestDefineRunsOnlyWhenNamed(t *testing.T) {
	for _, tc := range []struct {
		only, name string
		explicit   bool
		want       bool
	}{
		{"", "define", true, false},
		{"text", "define", true, false},
		{"definex", "define", true, false},
		{"define", "define", true, true},
		{"text,define", "define", true, true},
		{"", "text", false, true},
		{"define", "text", false, false},
	} {
		if got := selected(tc.only, tc.name, tc.explicit); got != tc.want {
			t.Errorf("selected(%q, %q, %v) = %v, want %v", tc.only, tc.name, tc.explicit, got, tc.want)
		}
	}
}
