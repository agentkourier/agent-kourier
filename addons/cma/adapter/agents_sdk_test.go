package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// The tags every definition of these tests carries.
const (
	testOwner   = "team-a/pr-reviewer/uid-1"
	testInstall = "crd-uid-1"
)

// agentWrites is a handler in front of the fake API that records the body of each write to /v1/agents.
type agentWrites struct {
	next   http.Handler
	mu     sync.Mutex
	bodies []map[string]json.RawMessage
}

func (a *agentWrites) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/agents") {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var body map[string]json.RawMessage
		_ = json.Unmarshal(raw, &body)
		a.mu.Lock()
		a.bodies = append(a.bodies, body)
		a.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(raw))
	}
	a.next.ServeHTTP(w, r)
}

// last is the body of the last write.
func (a *agentWrites) last(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.bodies) == 0 {
		t.Fatal("no write reached the API")
	}
	return a.bodies[len(a.bodies)-1]
}

// count is how many writes reached the API.
func (a *agentWrites) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.bodies)
}

// clientOf is an SDK client of the API at url that does not retry.
func clientOf(url string) anthropic.Client {
	return anthropic.NewClient(option.WithBaseURL(url), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0))
}

// workspace is an SDKAgents over a new fake API, the fake, and the record of the writes that reached it.
func workspace(t *testing.T) (*SDKAgents, *fakecma.Server, *agentWrites) {
	t.Helper()
	fake := fakecma.New()
	writes := &agentWrites{next: fake}
	srv := httptest.NewServer(writes)
	t.Cleanup(srv.Close)
	t.Cleanup(fake.Close)
	return &SDKAgents{Client: clientOf(srv.URL)}, fake, writes
}

func ptr[T any](v T) *T { return &v }

// fullDefinition sets every field a definition has: the spec's PR reviewer, with a second MCP server.
func fullDefinition() agents.Definition {
	return agents.Definition{
		Name:        "team-a PR reviewer",
		Description: "Reviews pull requests for team-a's services.",
		Model:       agents.Model{ID: "claude-sonnet-5-5", Effort: "high", Speed: "fast"},
		System:      "You review pull requests for team-a.",
		MCPServers: []agents.MCPServer{
			{Name: "github", URL: "https://mcp.github.example.com/mcp"},
			{Name: "docs", URL: "https://mcp.docs.example.com/mcp"},
		},
		Tools: []agents.Tool{
			{
				Type: agents.ToolTypeAgentToolset,
				DefaultConfig: &agents.ToolDefaults{Enabled: ptr(true),
					PermissionPolicy: &agents.PermissionPolicy{Type: "always_allow"}},
				Configs: []agents.ToolConfig{
					{Name: "bash", PermissionPolicy: &agents.PermissionPolicy{Type: "always_ask"}},
					{Name: "edit", Enabled: ptr(false)},
					{Name: "read", PermissionPolicy: &agents.PermissionPolicy{Type: "auto"}},
					{Name: "write", Enabled: ptr(true)},
					{Name: "glob", Enabled: ptr(true)},
					{Name: "grep", Enabled: ptr(true)},
					{Name: "web_fetch", AllowedDomains: []string{"docs.example.com", "pkg.go.dev"}},
					{Name: "web_search", BlockedDomains: []string{"ads.example.com"}},
				},
			},
			{
				Type: agents.ToolTypeMCPToolset, MCPServerName: "github",
				DefaultConfig: &agents.ToolDefaults{PermissionPolicy: &agents.PermissionPolicy{Type: "always_ask"}},
				Configs: []agents.ToolConfig{
					{Name: "get_pull_request", PermissionPolicy: &agents.PermissionPolicy{Type: "always_allow"}},
					{Name: "merge_pull_request", Enabled: ptr(false)},
				},
			},
			{Type: agents.ToolTypeMCPToolset, MCPServerName: "docs"},
		},
		Owner:   testOwner,
		Install: testInstall,
	}
}

// fullTools are fullDefinition's tools as the API reads them.
const fullTools = `[
	{"type":"agent_toolset_20260401",
	 "default_config":{"enabled":true,"permission_policy":{"type":"always_allow"}},
	 "configs":[
		{"name":"bash","permission_policy":{"type":"always_ask"}},
		{"name":"edit","enabled":false},
		{"name":"read","permission_policy":{"type":"auto"}},
		{"name":"write","enabled":true},
		{"name":"glob","enabled":true},
		{"name":"grep","enabled":true},
		{"name":"web_fetch","allowed_domains":["docs.example.com","pkg.go.dev"]},
		{"name":"web_search","blocked_domains":["ads.example.com"]}]},
	{"type":"mcp_toolset","mcp_server_name":"github",
	 "default_config":{"permission_policy":{"type":"always_ask"}},
	 "configs":[
		{"name":"get_pull_request","permission_policy":{"type":"always_allow"}},
		{"name":"merge_pull_request","enabled":false}]},
	{"type":"mcp_toolset","mcp_server_name":"docs"}]`

// sameJSON reports whether a and b are the same JSON value.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	ca, _ := json.Marshal(va)
	cb, _ := json.Marshal(vb)
	return bytes.Equal(ca, cb)
}

// A definition is created field for field, tagged with its owner and install, and the agent comes back at version 1
// with its tags.
func TestSDKAgentsCreateWritesEveryField(t *testing.T) {
	ws, fake, _ := workspace(t)
	got, err := ws.Create(t.Context(), fullDefinition())
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.ID == "" || got.Version != 1 || got.Owner != testOwner || got.Install != testInstall || got.Created.IsZero() {
		t.Fatalf("Create = %+v", got)
	}
	agent, ok := fake.Agent(got.ID)
	if !ok {
		t.Fatalf("the fake holds no agent %s", got.ID)
	}
	if agent.Name != "team-a PR reviewer" || agent.Description != "Reviews pull requests for team-a's services." ||
		agent.System != "You review pull requests for team-a." ||
		agent.Model != (fakecma.AgentModel{ID: "claude-sonnet-5-5", Effort: "high", Speed: "fast"}) ||
		!slices.Equal(agent.MCPServers, []fakecma.MCPServer{{Name: "github", URL: "https://mcp.github.example.com/mcp"},
			{Name: "docs", URL: "https://mcp.docs.example.com/mcp"}}) {
		t.Errorf("the fake keeps %+v", agent)
	}
	if !sameJSON(t, agent.Tools, []byte(fullTools)) {
		t.Errorf("tools = %s, want %s", agent.Tools, fullTools)
	}
	if want := map[string]string{"kourier_owner": testOwner, "kourier_install": testInstall}; !maps.Equal(agent.Metadata, want) {
		t.Errorf("metadata = %v, want %v", agent.Metadata, want)
	}
}

// An update sends every field, every time, and no version: absent text as null, absent lists as empty, so that what
// the definition no longer has is cleared, whatever the agent holds.
func TestSDKAgentsUpdateSendsEveryField(t *testing.T) {
	ws, _, writes := workspace(t)
	ctx := t.Context()
	created, err := ws.Create(ctx, fullDefinition())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Update(ctx, created.ID, agents.Definition{Name: "bare", Model: agents.Model{ID: "claude-haiku-5-5"},
		Owner: testOwner, Install: testInstall}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	body := writes.last(t)
	want := map[string]string{
		"name":               `"bare"`,
		"description":        `null`,
		"system":             `null`,
		"model":              `{"id":"claude-haiku-5-5","speed":"standard"}`,
		"mcp_servers":        `[]`,
		"tools":              `[]`,
		"metadata":           `{"kourier_owner":"` + testOwner + `","kourier_install":"` + testInstall + `"}`,
		"skills":             `[]`,
		"execution_identity": `{"type":"service_account"}`,
		"multiagent":         `null`,
	}
	for field, w := range want {
		if got, ok := body[field]; !ok || !sameJSON(t, got, []byte(w)) {
			t.Errorf("%s = %s (sent %v), want %s", field, got, ok, w)
		}
	}
	if v, ok := body["version"]; ok {
		t.Errorf("the update sent version %s; it must be unconditional", v)
	}
}

// A create sends what the definition has and the defaults of what it cannot have (no skills, the service account),
// and leaves out an empty description or system prompt, and multiagent, so that the API stores none.
func TestSDKAgentsCreateSendsDefaults(t *testing.T) {
	ws, _, writes := workspace(t)
	if _, err := ws.Create(t.Context(), agents.Definition{Name: "bare", Model: agents.Model{ID: "claude-haiku-5-5"},
		Owner: testOwner, Install: testInstall}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	body := writes.last(t)
	want := map[string]string{
		"name":               `"bare"`,
		"model":              `{"id":"claude-haiku-5-5","speed":"standard"}`,
		"mcp_servers":        `[]`,
		"tools":              `[]`,
		"skills":             `[]`,
		"execution_identity": `{"type":"service_account"}`,
		"metadata":           `{"kourier_owner":"` + testOwner + `","kourier_install":"` + testInstall + `"}`,
	}
	for field, w := range want {
		if got, ok := body[field]; !ok || !sameJSON(t, got, []byte(w)) {
			t.Errorf("%s = %s (sent %v), want %s", field, got, ok, w)
		}
	}
	for _, field := range []string{"description", "system", "multiagent"} {
		if v, ok := body[field]; ok {
			t.Errorf("the create sent %s %s; want it left out", field, v)
		}
	}
}

// An update resets what an edit made elsewhere set and a definition cannot have: skills, the execution identity and
// multiagent go back to the API's defaults.
func TestSDKAgentsUpdateResetsWhatADefinitionCannotHave(t *testing.T) {
	ws, fake, _ := workspace(t)
	ctx := t.Context()
	def := fullDefinition()
	created, err := ws.Create(ctx, def)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Client.Beta.Agents.Update(ctx, created.ID, anthropic.BetaAgentUpdateParams{
		Skills: []anthropic.BetaManagedAgentsSkillParamsUnion{{OfAnthropic: &anthropic.BetaManagedAgentsAnthropicSkillParams{SkillID: "xlsx"}}},
		ExecutionIdentity: anthropic.BetaManagedAgentsExecutionIdentityParamsUnion{
			OfAWSRole: &anthropic.BetaManagedAgentsAWSRoleExecutionIdentityParams{RoleARN: "arn:aws:iam::123456789012:role/runner"}},
	}, option.WithJSONSet("multiagent", map[string]any{"type": "coordinator", "agents": []any{}})); err != nil {
		t.Fatalf("the console-style edit: %v", err)
	}
	if edited, _ := fake.Agent(created.ID); edited.Version != 2 || string(edited.Skills) == "[]" ||
		!strings.Contains(string(edited.ExecutionIdentity), "aws_role") || string(edited.Multiagent) == "null" {
		t.Fatalf("the console-style edit left %+v", edited)
	}
	restored, err := ws.Update(ctx, created.ID, def)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	agent, _ := fake.Agent(created.ID)
	if !sameJSON(t, agent.Skills, []byte(`[]`)) || !sameJSON(t, agent.ExecutionIdentity, []byte(`{"type":"service_account"}`)) ||
		!sameJSON(t, agent.Multiagent, []byte(`null`)) {
		t.Errorf("after the update: skills %s, execution identity %s, multiagent %s; want the defaults", agent.Skills,
			agent.ExecutionIdentity, agent.Multiagent)
	}
	if restored.Version != 3 {
		t.Errorf("version = %d, want 3", restored.Version)
	}
}

// Each field a definition loses is cleared in the workspace by the next update, and the agent moves to a new version.
func TestSDKAgentsUpdateClearsWhatIsRemoved(t *testing.T) {
	cases := []struct {
		name   string
		change func(*agents.Definition)
		check  func(fakecma.Agent) bool
	}{
		{"description", func(d *agents.Definition) { d.Description = "" }, func(a fakecma.Agent) bool { return a.Description == "" }},
		{"system", func(d *agents.Definition) { d.System = "" }, func(a fakecma.Agent) bool { return a.System == "" }},
		{"speed", func(d *agents.Definition) { d.Model.Speed = "" }, func(a fakecma.Agent) bool { return a.Model.Speed == "standard" }},
		{"tools and MCP servers", func(d *agents.Definition) { d.Tools, d.MCPServers = nil, nil },
			func(a fakecma.Agent) bool { return string(a.Tools) == "[]" && len(a.MCPServers) == 0 }},
		{"one MCP server and its toolset", func(d *agents.Definition) { d.MCPServers, d.Tools = d.MCPServers[:1], d.Tools[:2] },
			func(a fakecma.Agent) bool {
				return len(a.MCPServers) == 1 && a.MCPServers[0].Name == "github" && !strings.Contains(string(a.Tools), `"docs"`)
			}},
		{"a tool's domains", func(d *agents.Definition) { d.Tools[0].Configs[6].AllowedDomains = nil },
			func(a fakecma.Agent) bool { return !strings.Contains(string(a.Tools), "pkg.go.dev") }},
		{"a toolset's default", func(d *agents.Definition) { d.Tools[1].DefaultConfig = nil },
			func(a fakecma.Agent) bool { return strings.Count(string(a.Tools), "default_config") == 1 }},
		{"a tool's policy", func(d *agents.Definition) { d.Tools[0].Configs[0].PermissionPolicy = nil },
			func(a fakecma.Agent) bool { return strings.Contains(string(a.Tools), `{"name":"bash"}`) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, fake, _ := workspace(t)
			ctx := t.Context()
			created, err := ws.Create(ctx, fullDefinition())
			if err != nil {
				t.Fatal(err)
			}
			def := fullDefinition()
			tc.change(&def)
			updated, err := ws.Update(ctx, created.ID, def)
			if err != nil {
				t.Fatalf("Update: %v", err)
			}
			agent, _ := fake.Agent(created.ID)
			if !tc.check(agent) {
				t.Errorf("after the update the fake keeps %+v, tools %s", agent, agent.Tools)
			}
			if updated.Version != 2 || agent.Version != 2 {
				t.Errorf("version = %d (fake %d), want 2", updated.Version, agent.Version)
			}
		})
	}
}

// Writing the definition an agent already holds makes no new version; a change does, and a console edit is
// overwritten by the next write.
func TestSDKAgentsUnchangedUpdateKeepsTheVersion(t *testing.T) {
	ws, fake, _ := workspace(t)
	ctx := t.Context()
	def := fullDefinition()
	created, err := ws.Create(ctx, def)
	if err != nil {
		t.Fatal(err)
	}
	same, err := ws.Update(ctx, created.ID, def)
	if err != nil || same.Version != 1 {
		t.Fatalf("an unchanged update = %+v, %v; want version 1", same, err)
	}
	if v, ok := fake.EditAgent(created.ID, "edited in the console"); !ok || v != 2 {
		t.Fatalf("EditAgent = %d, %v", v, ok)
	}
	restored, err := ws.Update(ctx, created.ID, def)
	if err != nil || restored.Version != 3 {
		t.Fatalf("the update after a console edit = %+v, %v; want version 3", restored, err)
	}
	if agent, _ := fake.Agent(created.ID); agent.System != def.System {
		t.Errorf("the console edit was kept: system %q", agent.System)
	}
}

// List pages through every agent of the workspace that is not archived, the add-on's and others', with their tags.
func TestSDKAgentsList(t *testing.T) {
	ws, fake, _ := workspace(t)
	fake.SetPageSize(2)
	created := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	model := fakecma.AgentModel{ID: "claude-sonnet-5-5"}
	ours := fake.SeedAgent(fakecma.Agent{Name: "ours", Model: model, Version: 4, CreatedAt: created,
		Metadata: map[string]string{"kourier_owner": testOwner, "kourier_install": testInstall}})
	foreign := fake.SeedAgent(fakecma.Agent{Name: "foreign", Model: model, CreatedAt: created.Add(time.Minute),
		Metadata: map[string]string{"kourier_owner": "team-b/x/uid-2", "kourier_install": "another-crd"}})
	untagged := fake.SeedAgent(fakecma.Agent{Name: "console", Model: model, CreatedAt: created.Add(2 * time.Minute)})
	fake.SeedAgent(fakecma.Agent{Name: "archived", Model: model, Archived: true,
		Metadata: map[string]string{"kourier_owner": testOwner, "kourier_install": testInstall}})
	got, err := ws.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := map[string]agents.WorkspaceAgent{
		ours:     {ID: ours, Version: 4, Owner: testOwner, Install: testInstall, Created: created},
		foreign:  {ID: foreign, Version: 1, Owner: "team-b/x/uid-2", Install: "another-crd", Created: created.Add(time.Minute)},
		untagged: {ID: untagged, Version: 1, Created: created.Add(2 * time.Minute)},
	}
	if len(got) != len(want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
	for _, a := range got {
		if w, ok := want[a.ID]; !ok || a.Version != w.Version || a.Owner != w.Owner || a.Install != w.Install || !a.Created.Equal(w.Created) {
			t.Errorf("listed %+v, want %+v", a, w)
		}
	}
}

// List asks for full pages without the archived agents, and drops an archived agent should the API list one anyway.
func TestSDKAgentsListAsksForUnarchivedPages(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/agents" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[
			{"id":"agent_live","type":"agent","version":2,"metadata":{"kourier_owner":"o","kourier_install":"i"},"archived_at":null},
			{"id":"agent_archived","type":"agent","version":1,"metadata":{},"archived_at":"2026-11-30T10:00:00Z"}
		],"next_page":null}`)
	}))
	t.Cleanup(srv.Close)
	got, err := (&SDKAgents{Client: clientOf(srv.URL)}).List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].ID != "agent_live" || got[0].Version != 2 || got[0].Owner != "o" || got[0].Install != "i" {
		t.Errorf("List = %+v, want agent_live alone", got)
	}
	if query != "limit=100" {
		t.Errorf("the listing's query is %q, want limit=100", query)
	}
}

// A definition the workspace refuses fails with a refused WorkspaceError that names the status and the API's error
// type, on a create and on an update, and the agent stays as it was.
func TestSDKAgentsRefusedWrite(t *testing.T) {
	ws, fake, _ := workspace(t)
	ctx := t.Context()
	fake.RefuseAgents(func(model string) bool { return model == "claude-refused" })
	refused := fullDefinition()
	refused.Model.ID = "claude-refused"
	_, err := ws.Create(ctx, refused)
	want := agents.WorkspaceError{Refused: true, Status: http.StatusBadRequest, Type: "invalid_request_error"}
	if wsErr := (*agents.WorkspaceError)(nil); !errors.As(err, &wsErr) || *wsErr != want {
		t.Fatalf("a refused create = %#v, want %+v", err, want)
	}
	if len(fake.Agents()) != 0 {
		t.Fatalf("a refused create left %+v", fake.Agents())
	}
	created, err := ws.Create(ctx, fullDefinition())
	if err != nil {
		t.Fatal(err)
	}
	_, err = ws.Update(ctx, created.ID, refused)
	if wsErr := (*agents.WorkspaceError)(nil); !errors.As(err, &wsErr) || *wsErr != want {
		t.Fatalf("a refused update = %#v, want %+v", err, want)
	}
	if agent, _ := fake.Agent(created.ID); agent.Model.ID != "claude-sonnet-5-5" || agent.Version != 1 {
		t.Fatalf("after a refused update the agent is %+v", agent)
	}
}

// A 404 that is not the API's, such as that of a proxy in front of it, has no error type, so that a caller can tell it
// from the API's answer that the agent does not exist.
func TestSDKAgentsGetOfA404ThatIsNotTheAPIs(t *testing.T) {
	for name, body := range map[string]string{"HTML": "<html>404 page not found</html>", "nothing": "", "other JSON": `{"message":"no Route matched"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, body)
		}))
		_, err := (&SDKAgents{Client: clientOf(srv.URL)}).Get(t.Context(), "agent_1")
		srv.Close()
		want := agents.WorkspaceError{Refused: true, Status: http.StatusNotFound}
		if wsErr := (*agents.WorkspaceError)(nil); !errors.As(err, &wsErr) || *wsErr != want {
			t.Errorf("%s: Get = %#v, want %+v", name, err, want)
		}
	}
}

// Every failure is a WorkspaceError: a 4xx is refused, but for 408, 409 and 429, which a retry may get past, as it may
// a 5xx or no answer at all. The error type is kept only when it is a plain identifier.
func TestSDKAgentsErrorClasses(t *testing.T) {
	cases := []struct {
		status  int
		kind    string
		refused bool
		keep    bool
	}{
		{http.StatusBadRequest, "invalid_request_error", true, true},
		{http.StatusUnauthorized, "authentication_error", true, true},
		{http.StatusForbidden, "permission_error", true, true},
		{http.StatusNotFound, "not_found_error", true, true},
		{http.StatusRequestEntityTooLarge, "request_too_large", true, true},
		{http.StatusRequestTimeout, "timeout_error", false, true},
		{http.StatusConflict, "conflict_error", false, true},
		{http.StatusTooManyRequests, "rate_limit_error", false, true},
		{http.StatusInternalServerError, "api_error", false, true},
		{http.StatusServiceUnavailable, "overloaded_error", false, true},
		{http.StatusBadRequest, "Not A Type: quoted from the definition", true, false},
		{http.StatusBadRequest, strings.Repeat("a", 65), true, false},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": tc.kind, "message": "the system prompt is secret"}})
		}))
		ws := &SDKAgents{Client: clientOf(srv.URL)}
		want := agents.WorkspaceError{Refused: tc.refused, Status: tc.status}
		if tc.keep {
			want.Type = tc.kind
		}
		calls := map[string]error{"create": nil, "update": nil, "list": nil, "get": nil, "archive": nil}
		_, calls["create"] = ws.Create(t.Context(), fullDefinition())
		_, calls["update"] = ws.Update(t.Context(), "agent_1", fullDefinition())
		_, calls["list"] = ws.List(t.Context())
		_, calls["get"] = ws.Get(t.Context(), "agent_1")
		if tc.status != http.StatusNotFound { // an archive of an agent that is gone is done
			calls["archive"] = ws.Archive(t.Context(), "agent_1")
		} else {
			delete(calls, "archive")
		}
		for call, err := range calls {
			wsErr := (*agents.WorkspaceError)(nil)
			if !errors.As(err, &wsErr) || *wsErr != want {
				t.Errorf("HTTP %d %q: %s = %#v, want %+v", tc.status, tc.kind, call, err, want)
				continue
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("HTTP %d: %s error %q quotes the API's answer", tc.status, call, err)
			}
		}
		srv.Close()
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing answers
	_, err := (&SDKAgents{Client: clientOf(srv.URL)}).Create(t.Context(), fullDefinition())
	if wsErr := (*agents.WorkspaceError)(nil); !errors.As(err, &wsErr) || wsErr.Refused || wsErr.Status != 0 || wsErr.Err == nil {
		t.Fatalf("a create nothing answers = %#v, want an unrefused WorkspaceError with its cause", err)
	}
}

// An archive is final: the agent is listed no more and takes no update. An archive again, or of an agent that is
// gone, is done.
func TestSDKAgentsArchiveIsFinal(t *testing.T) {
	ws, fake, _ := workspace(t)
	ctx := t.Context()
	created, err := ws.Create(ctx, fullDefinition())
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Archive(ctx, created.ID); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if agent, _ := fake.Agent(created.ID); !agent.Archived {
		t.Fatal("the agent is not archived")
	}
	if listed, err := ws.List(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("List after the archive = %+v, %v; want none", listed, err)
	}
	_, err = ws.Update(ctx, created.ID, fullDefinition())
	if wsErr := (*agents.WorkspaceError)(nil); !errors.As(err, &wsErr) || !wsErr.Refused {
		t.Fatalf("an update of an archived agent = %v, want refused", err)
	}
	if err := ws.Archive(ctx, created.ID); err != nil {
		t.Fatalf("a second Archive: %v", err)
	}
	if err := ws.Archive(ctx, "agent_gone"); err != nil {
		t.Fatalf("Archive of an agent that is gone: %v", err)
	}
}

// A definition SDKAgents cannot write as it is (without a name or its tags, or with a tool, a tool config or a policy
// the API does not have) fails before any call, so that no agent is made the add-on could not find again or that
// differs from the resource. The error names the field's position, never the value.
func TestSDKAgentsRefusesADefinitionItCannotWrite(t *testing.T) {
	const leak = "leaked-value"
	cases := map[string]func(*agents.Definition){
		"no name":             func(d *agents.Definition) { d.Name = "" },
		"no owner":            func(d *agents.Definition) { d.Owner = "" },
		"no install":          func(d *agents.Definition) { d.Install = "" },
		"a custom tool":       func(d *agents.Definition) { d.Tools[0].Type = "custom-" + leak },
		"an unknown tool":     func(d *agents.Definition) { d.Tools[0].Configs[0].Name = "shell-" + leak },
		"an unknown policy":   func(d *agents.Definition) { d.Tools[1].DefaultConfig.PermissionPolicy.Type = "never-" + leak },
		"an unknown policy 2": func(d *agents.Definition) { d.Tools[1].Configs[0].PermissionPolicy.Type = "never-" + leak },
		"domains on bash":     func(d *agents.Definition) { d.Tools[0].Configs[0].AllowedDomains = []string{leak + ".example.com"} },
		"domains on mcp tool": func(d *agents.Definition) { d.Tools[1].Configs[0].BlockedDomains = []string{leak + ".example.com"} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			ws, _, writes := workspace(t)
			def := fullDefinition()
			change(&def)
			_, createErr := ws.Create(t.Context(), def)
			_, updateErr := ws.Update(t.Context(), "agent_1", def)
			for call, err := range map[string]error{"Create": createErr, "Update": updateErr} {
				if err == nil {
					t.Fatalf("%s took it", call)
				}
				if wsErr := (*agents.WorkspaceError)(nil); errors.As(err, &wsErr) {
					t.Errorf("%s = %v, a WorkspaceError; want an error of the definition", call, err)
				}
				if strings.Contains(err.Error(), leak) {
					t.Errorf("%s = %q quotes the definition", call, err)
				}
			}
			if writes.count() != 0 {
				t.Errorf("%d writes reached the API", writes.count())
			}
		})
	}
}

// Empty domain lists are left out, as the API refuses an empty list, and are no error on a tool that takes none.
func TestSDKAgentsLeavesOutEmptyDomainLists(t *testing.T) {
	ws, fake, _ := workspace(t)
	def := fullDefinition()
	def.Tools[0].Configs[0].AllowedDomains = []string{} // bash
	def.Tools[0].Configs[7].BlockedDomains = []string{} // web_search
	def.Tools[1].Configs[0].AllowedDomains = []string{} // an MCP tool
	created, err := ws.Create(t.Context(), def)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	agent, _ := fake.Agent(created.ID)
	if strings.Contains(string(agent.Tools), "blocked_domains") || strings.Count(string(agent.Tools), "allowed_domains") != 1 {
		t.Errorf("tools = %s, want only web_fetch's allowed_domains", agent.Tools)
	}
}

// An agent is read with its tags and what the operator's allowlist bounds: its model, its MCP servers' hosts and whether
// it is multiagent. One archived is read still, and says so.
func TestSDKAgentsGet(t *testing.T) {
	ws, fake, _ := workspace(t)
	def := fullDefinition()
	created, err := ws.Create(t.Context(), def)
	if err != nil {
		t.Fatal(err)
	}
	want := agents.AgentDetail{WorkspaceAgent: created, Model: def.Model.ID, MCPHosts: []string{"mcp.github.example.com", "mcp.docs.example.com"}}
	read := func() agents.AgentDetail {
		t.Helper()
		got, err := ws.Get(t.Context(), created.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Get = %+v, want %+v", got, want)
	}
	fake.ChangeAgent(created.ID, func(a *fakecma.Agent) {
		a.Model.ID, a.MCPServers, a.Multiagent = "claude-opus-5-5", nil, json.RawMessage(`{"type":"coordinator","agents":[]}`)
	})
	if err := ws.Archive(t.Context(), created.ID); err != nil {
		t.Fatal(err)
	}
	want.Version, want.Model, want.MCPHosts, want.Multiagent, want.Archived = 2, "claude-opus-5-5", nil, true, true
	if got := read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the change Get = %+v, want %+v", got, want)
	}
}

// What the API answers and the add-on cannot interpret counts as the most it may mean: an MCP server that is not one
// reached by an http or https URL is unknown, and any multiagent but an explicit null is one. An answer that is not the
// agent's is an error, and no agent.
func TestSDKAgentsGetOfWhatItCannotInterpret(t *testing.T) {
	const url = `{"type":"url","name":"a","url":"https://mcp.example.com:8443/mcp"}`
	for _, tc := range []struct {
		name    string
		fields  string // after the ID and the model
		hosts   []string
		unknown bool
		multi   bool
	}{
		{"plain", `"mcp_servers":[],"multiagent":null`, nil, false, false},
		{"a port is dropped", `"mcp_servers":[` + url + `],"multiagent":null`, []string{"mcp.example.com"}, false, false},
		{"servers null", `"mcp_servers":null,"multiagent":null`, nil, false, false},
		{"servers left out", `"multiagent":null`, nil, true, false},
		{"servers of another shape", `"mcp_servers":{"a":` + url + `},"multiagent":null`, nil, true, false},
		{"a server of another type", `"mcp_servers":[` + url + `,{"type":"tunnel","name":"b","tunnel_id":"t1"}],"multiagent":null`, []string{"mcp.example.com"}, true, false},
		{"a server of another type with a URL", `"mcp_servers":[{"type":"stdio","name":"b","url":"https://mcp.example.com"}],"multiagent":null`, nil, true, false},
		{"a server with no type", `"mcp_servers":[{"name":"b","url":"https://mcp.example.com"}],"multiagent":null`, nil, true, false},
		{"a server that is no object", `"mcp_servers":["https://mcp.example.com"],"multiagent":null`, nil, true, false},
		{"no URL", `"mcp_servers":[{"type":"url","name":"b"}],"multiagent":null`, nil, true, false},
		{"no host", `"mcp_servers":[{"type":"url","name":"b","url":"https:///mcp"}],"multiagent":null`, nil, true, false},
		{"another scheme", `"mcp_servers":[{"type":"url","name":"b","url":"ssh://mcp.example.com"}],"multiagent":null`, nil, true, false},
		{"a URL that does not parse", `"mcp_servers":[{"type":"url","name":"b","url":"https://%zz"}],"multiagent":null`, nil, true, false},
		{"multiagent of a known type", `"mcp_servers":[],"multiagent":{"type":"coordinator","agents":[]}`, nil, false, true},
		{"multiagent of an unknown type", `"mcp_servers":[],"multiagent":{"type":"swarm"}`, nil, false, true},
		{"multiagent of another shape", `"mcp_servers":[],"multiagent":true`, nil, false, true},
		{"multiagent left out", `"mcp_servers":[]`, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"type":"agent","id":"agent_1","version":3,"model":{"id":"claude-opus-5-5"},`+tc.fields+`}`)
			}))
			defer srv.Close()
			ws := &SDKAgents{Client: clientOf(srv.URL)}
			got, err := ws.Get(t.Context(), "agent_1")
			want := agents.AgentDetail{WorkspaceAgent: agents.WorkspaceAgent{ID: "agent_1", Version: 3}, Model: "claude-opus-5-5",
				MCPHosts: tc.hosts, UnknownMCP: tc.unknown, Multiagent: tc.multi}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Get = %+v, %v; want %+v", got, err, want)
			}
			wsErr := (*agents.WorkspaceError)(nil)
			if _, err := ws.Get(t.Context(), "agent_2"); !errors.As(err, &wsErr) || wsErr.Status != 0 {
				t.Fatalf("an answer that is another agent's = %v, want an unrefused WorkspaceError", err)
			}
		})
	}
}

// The workspace's calls are timed by operation, each under its outcome: the HTTP status the API answered when it
// failed.
func TestObserveWorkspace(t *testing.T) {
	ws, fake, _ := workspace(t)
	tel := newTelemetry(t, nil)
	observed := ObserveWorkspace(ws, tel)
	ctx := t.Context()
	created, err := observed.Create(ctx, fullDefinition())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := observed.Update(ctx, created.ID, fullDefinition()); err != nil {
		t.Fatal(err)
	}
	if _, err := observed.List(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := observed.Get(ctx, created.ID); err != nil || got.ID != created.ID {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if _, err := observed.Get(ctx, "agent_unknown"); err == nil {
		t.Fatal("a read of an unknown agent took")
	}
	if err := observed.Archive(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	fake.RefuseAgents(func(string) bool { return true })
	if _, err := observed.Create(ctx, fullDefinition()); err == nil {
		t.Fatal("a refused create took")
	}
	const name = "agentkourier_cma_operation_duration_seconds_count"
	wantSeries(t, tel, map[string]string{
		name + `{operation="create_agent",outcome="success"}`:  "1",
		name + `{operation="create_agent",outcome="400"}`:      "1",
		name + `{operation="update_agent",outcome="success"}`:  "1",
		name + `{operation="list_agents",outcome="success"}`:   "1",
		name + `{operation="get_agent",outcome="success"}`:     "1",
		name + `{operation="get_agent",outcome="404"}`:         "1",
		name + `{operation="archive_agent",outcome="success"}`: "1",
	})
}
