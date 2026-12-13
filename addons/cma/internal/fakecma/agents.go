package fakecma

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// speedStandard is the speed of a model that names none, as the API stores it.
const speedStandard = "standard"

// The values an agent holds when no write named its skills, execution identity or multiagent, or a write sent null:
// no skills, the service account (the API's documented default) and no multiagent.
var (
	noSkills       = json.RawMessage(`[]`)
	serviceAccount = json.RawMessage(`{"type":"service_account"}`)
	noMultiagent   = json.RawMessage(`null`)
)

// Agent is what the fake keeps of an agent of the workspace.
type Agent struct {
	ID          string
	Name        string
	Description string
	System      string
	Model       AgentModel
	MCPServers  []MCPServer
	// Tools are the agent's tools as the client sent them, in canonical JSON (an array, object keys sorted); the fake
	// reads nothing in them.
	Tools json.RawMessage
	// Skills, ExecutionIdentity and Multiagent are as the client last sent them, in canonical JSON, which the fake
	// reads nothing in: [], {"type":"service_account"} and null when no write named them or one sent null.
	Skills, ExecutionIdentity, Multiagent json.RawMessage
	Metadata                              map[string]string
	// Version is 1 at create, and one more at each update or EditAgent that changes the definition: every field above
	// but the ID and Metadata. That metadata alone makes no version is the fake's choice; the API documents neither.
	Version   int64
	CreatedAt time.Time
	UpdatedAt time.Time
	// Archived is set once the agent is archived: it is listed no more unless asked, and takes no update and no new
	// session.
	Archived bool
}

// AgentModel is an agent's model, in the API's object form.
type AgentModel struct {
	ID string
	// Effort is the level the client last named; empty if it never named one.
	Effort string
	// Speed is standard unless the client named fast.
	Speed string
}

// MCPServer is an MCP server of an agent, by URL.
type MCPServer struct {
	Name string
	URL  string
}

// clone is a copy of a that shares nothing with it.
func (a Agent) clone() Agent {
	a.MCPServers = slices.Clone(a.MCPServers)
	a.Tools = slices.Clone(a.Tools)
	a.Skills = slices.Clone(a.Skills)
	a.ExecutionIdentity = slices.Clone(a.ExecutionIdentity)
	a.Multiagent = slices.Clone(a.Multiagent)
	a.Metadata = maps.Clone(a.Metadata)
	if a.Metadata == nil {
		a.Metadata = map[string]string{}
	}
	return a
}

// sameDefinition reports whether a and b define the same agent, whatever their IDs, metadata, versions and times.
func sameDefinition(a, b Agent) bool {
	return a.Name == b.Name && a.Description == b.Description && a.System == b.System && a.Model == b.Model &&
		slices.Equal(a.MCPServers, b.MCPServers) && bytes.Equal(a.Tools, b.Tools) && bytes.Equal(a.Skills, b.Skills) &&
		bytes.Equal(a.ExecutionIdentity, b.ExecutionIdentity) && bytes.Equal(a.Multiagent, b.Multiagent)
}

// RefuseAgents makes refuse decide, from the next create or update on, which models the fake refuses: such a write is
// answered 400 invalid_request_error and changes nothing, as the API refuses a definition. Nil refuses none. refuse
// runs with the fake locked, so it must not call the fake.
func (s *Server) RefuseAgents(refuse func(model string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseAgents = refuse
}

// SeedAgent adds agent as if it existed before the client started. An empty ID gets one, a version below 1 is 1, nil
// tools and skills are none, a nil execution identity is the service account and a nil multiagent is none, an empty
// speed is standard, and zero times are now. It returns the ID.
func (s *Server) SeedAgent(agent Agent) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addAgent(agent)
}

// addAgent stores a copy of agent, as SeedAgent says. The caller holds s.mu.
func (s *Server) addAgent(agent Agent) string {
	agent = agent.clone()
	if agent.ID == "" {
		s.seq++
		agent.ID = fmt.Sprintf("agent_fake%d", s.seq)
	}
	agent.Version = max(agent.Version, 1)
	if len(agent.Tools) == 0 {
		agent.Tools = json.RawMessage("[]")
	}
	agent.Skills = orDefault(agent.Skills, noSkills)
	agent.ExecutionIdentity = orDefault(agent.ExecutionIdentity, serviceAccount)
	agent.Multiagent = orDefault(agent.Multiagent, noMultiagent)
	if agent.Model.Speed == "" {
		agent.Model.Speed = speedStandard
	}
	now := s.now().UTC()
	if agent.CreatedAt.IsZero() {
		agent.CreatedAt = now
	}
	if agent.UpdatedAt.IsZero() {
		agent.UpdatedAt = agent.CreatedAt
	}
	s.agents[agent.ID] = &agent
	s.agentOrder = append(s.agentOrder, agent.ID)
	return agent.ID
}

// Agents are every agent the fake holds, archived ones too, oldest first.
func (s *Server) Agents() []Agent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Agent, 0, len(s.agentOrder))
	for _, id := range s.agentOrder {
		out = append(out, s.agents[id].clone())
	}
	return out
}

// Agent is the agent id, and whether the fake holds it.
func (s *Server) Agent(id string) (Agent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	agent, ok := s.agents[id]
	if !ok {
		return Agent{}, false
	}
	return agent.clone(), true
}

// EditAgent sets agent id's system prompt as an edit in the Claude console would, and returns its version afterwards:
// one more if the prompt changed. It reports false, and changes nothing, for an agent the fake does not hold or one
// that is archived.
func (s *Server) EditAgent(id, system string) (int64, bool) {
	return s.ChangeAgent(id, func(a *Agent) { a.System = system })
}

// ChangeAgent is EditAgent for any field of the definition and the metadata: change sets them on a copy of agent id. It
// runs with the fake locked, so it must not call the fake.
func (s *Server) ChangeAgent(id string, change func(*Agent)) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	agent, ok := s.agents[id]
	if !ok || agent.Archived {
		return 0, false
	}
	next := agent.clone()
	change(&next)
	s.commit(agent, next)
	return agent.Version, true
}

// commit makes next the state of agent, a version on if its definition changed. The caller holds s.mu.
func (s *Server) commit(agent *Agent, next Agent) {
	if !sameDefinition(*agent, next) {
		next.Version = agent.Version + 1
	}
	next.UpdatedAt = s.now().UTC()
	*agent = next
}

// agentArchived reports whether id is an agent the fake holds archived. The caller holds s.mu.
func (s *Server) agentArchived(id string) bool {
	agent, ok := s.agents[id]
	return ok && agent.Archived
}

// serveAgents answers the API's agent calls under /v1/agents; rest is the path after it.
func (s *Server) serveAgents(w http.ResponseWriter, r *http.Request, rest string) {
	switch {
	case rest == "" && r.Method == http.MethodPost:
		s.createAgent(w, r)
	case rest == "" && r.Method == http.MethodGet:
		s.listAgents(w, r)
	case strings.HasPrefix(rest, "/"):
		id, action, _ := strings.Cut(rest[1:], "/")
		switch {
		case action == "" && r.Method == http.MethodGet:
			s.getAgent(w, id)
		case action == "" && r.Method == http.MethodPost:
			s.updateAgent(w, r, id)
		case action == "archive" && r.Method == http.MethodPost:
			s.archiveAgent(w, id)
		default:
			apiError(w, http.StatusNotFound, "not_found_error", "no such path")
		}
	default:
		apiError(w, http.StatusNotFound, "not_found_error", "no such path")
	}
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body is not an agent")
		return
	}
	var agent Agent
	if err := patchAgent(&agent, body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if agent.Name == "" || agent.Model.ID == "" {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "name and model are required")
		return
	}
	s.mu.Lock()
	if s.refuseAgents != nil && s.refuseAgents(agent.Model.ID) {
		s.mu.Unlock()
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the model is refused")
		return
	}
	id := s.addAgent(agent)
	out := wireAgentOf(*s.agents[id])
	s.mu.Unlock()
	writeJSON(w, out)
}

func (s *Server) getAgent(w http.ResponseWriter, id string) {
	s.mu.Lock()
	agent, ok := s.agents[id]
	var out wireWorkspaceAgent
	if ok {
		out = wireAgentOf(*agent)
	}
	s.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, "not_found_error", "agent not found")
		return
	}
	writeJSON(w, out)
}

// updateAgent applies an update: each field the body names replaces the agent's, and each it leaves out stays.
func (s *Server) updateAgent(w http.ResponseWriter, r *http.Request, id string) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body is not an agent update")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	agent, ok := s.agents[id]
	switch {
	case !ok:
		apiError(w, http.StatusNotFound, "not_found_error", "agent not found")
		return
	case agent.Archived:
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the agent is archived")
		return
	}
	next := agent.clone()
	if err := patchAgent(&next, body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if s.refuseAgents != nil && s.refuseAgents(next.Model.ID) {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the model is refused")
		return
	}
	s.commit(agent, next)
	writeJSON(w, wireAgentOf(*agent))
}

// listAgents answers a page of the agents, newest first (the fake's choice, as its session listing's; the API documents
// no order), archived ones only with include_archived=true. The cursor is the offset of the page's first agent.
func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	limit := s.pageSize
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		limit = n
	}
	var all []wireWorkspaceAgent
	for _, id := range slices.Backward(s.agentOrder) {
		if agent := s.agents[id]; !agent.Archived || q.Get("include_archived") == "true" {
			all = append(all, wireAgentOf(*agent))
		}
	}
	s.mu.Unlock()
	start := 0
	if p := q.Get("page"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > len(all) {
			apiError(w, http.StatusBadRequest, "invalid_request_error", "bad page cursor")
			return
		}
		start = n
	}
	end := min(start+limit, len(all))
	page := struct {
		Data     []wireWorkspaceAgent `json:"data"`
		NextPage *string              `json:"next_page"`
		PrevPage *string              `json:"prev_page"`
	}{Data: append([]wireWorkspaceAgent{}, all[start:end]...)}
	if end < len(all) {
		next := strconv.Itoa(end)
		page.NextPage = &next
	}
	writeJSON(w, page)
}

// archiveAgent archives the agent. An agent already archived is answered 200 as it is: the fake's choice, as the API
// documents no answer for an archive again.
func (s *Server) archiveAgent(w http.ResponseWriter, id string) {
	s.mu.Lock()
	agent, ok := s.agents[id]
	var out wireWorkspaceAgent
	if ok {
		if !agent.Archived {
			agent.Archived = true
			agent.UpdatedAt = s.now().UTC()
		}
		out = wireAgentOf(*agent)
	}
	s.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, "not_found_error", "agent not found")
		return
	}
	writeJSON(w, out)
}

// patchAgent applies the fields of a create's or an update's body to agent. A field left out keeps agent's; a null
// description or system prompt is empty, null tools, MCP servers or skills are none, a null execution identity is the
// service account and a null multiagent none; metadata merges key by key, and a null value deletes its key; the name
// and the model cannot be cleared (all as the SDK's doc comments say). The fake's choices, which the API documents
// only in part: a model that names no effort (or a null one) keeps agent's, and one that names no speed is standard,
// on an update too.
func patchAgent(agent *Agent, body map[string]json.RawMessage) error {
	for field, raw := range body {
		if (field == "name" || field == "model") && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: cannot be cleared", field)
		}
		var err error
		switch field {
		case "name":
			if err = json.Unmarshal(raw, &agent.Name); err == nil && agent.Name == "" {
				err = errors.New("empty")
			}
		case "description":
			agent.Description = ""
			err = json.Unmarshal(raw, &agent.Description)
		case "system":
			agent.System = ""
			err = json.Unmarshal(raw, &agent.System)
		case "model":
			err = patchModel(&agent.Model, raw)
		case "mcp_servers":
			agent.MCPServers, err = mcpServers(raw)
		case "tools":
			agent.Tools, err = canonicalTools(raw)
		case "skills":
			agent.Skills, err = canonicalTools(raw)
		case "execution_identity":
			agent.ExecutionIdentity, err = canonicalObject(raw, serviceAccount)
		case "multiagent":
			agent.Multiagent, err = canonicalObject(raw, noMultiagent)
		case "metadata":
			err = patchMetadata(agent, raw)
		default:
			continue // a field the fake does not keep
		}
		if err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
	}
	return nil
}

// patchModel replaces model with raw: a model ID, or an object with an id, an effort (a level, or an object with a
// type) and a speed.
func patchModel(model *AgentModel, raw json.RawMessage) error {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		if id == "" {
			return errors.New("id is required")
		}
		*model = AgentModel{ID: id, Effort: model.Effort, Speed: speedStandard}
		return nil
	}
	var obj struct {
		ID     string          `json:"id"`
		Effort json.RawMessage `json:"effort"`
		Speed  string          `json:"speed"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return err
	}
	if obj.ID == "" {
		return errors.New("id is required")
	}
	next := AgentModel{ID: obj.ID, Effort: model.Effort, Speed: cmp.Or(obj.Speed, speedStandard)}
	if len(obj.Effort) > 0 {
		var level struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(obj.Effort, &next.Effort) != nil {
			if err := json.Unmarshal(obj.Effort, &level); err != nil {
				return fmt.Errorf("effort: %w", err)
			}
			next.Effort = level.Type
		}
	}
	*model = next
	return nil
}

// mcpServers reads a list of MCP servers, each with a name and a URL; null is none.
func mcpServers(raw json.RawMessage) ([]MCPServer, error) {
	var list []struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	out := make([]MCPServer, 0, len(list))
	for _, srv := range list {
		if srv.Name == "" || srv.URL == "" {
			return nil, errors.New("a server needs a name and a url")
		}
		out = append(out, MCPServer{Name: srv.Name, URL: srv.URL})
	}
	return out, nil
}

// orDefault is raw, or a copy of def when raw is empty.
func orDefault(raw, def json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return slices.Clone(def)
	}
	return raw
}

// canonicalObject is raw, an object, in canonical JSON; null is def.
func canonicalObject(raw, def json.RawMessage) (json.RawMessage, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return slices.Clone(def), nil
	}
	return json.Marshal(obj)
}

// canonicalTools is raw, a list (of tools or skills), in canonical JSON; null is none.
func canonicalTools(raw json.RawMessage) (json.RawMessage, error) {
	var list []any
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	if list == nil {
		list = []any{}
	}
	return json.Marshal(list)
}

// patchMetadata merges raw, an object of strings and nulls, into agent's metadata.
func patchMetadata(agent *Agent, raw json.RawMessage) error {
	var patch map[string]*string
	if err := json.Unmarshal(raw, &patch); err != nil {
		return err
	}
	if agent.Metadata == nil {
		agent.Metadata = map[string]string{}
	}
	for k, v := range patch {
		if v == nil {
			delete(agent.Metadata, k)
		} else {
			agent.Metadata[k] = *v
		}
	}
	return nil
}

// wireWorkspaceAgent is an agent in the API's JSON, with the fields the SDK reads.
type wireWorkspaceAgent struct {
	ID                string            `json:"id"`
	Type              string            `json:"type"`
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	System            string            `json:"system"`
	Model             wireModel         `json:"model"`
	MCPServers        []wireMCPServer   `json:"mcp_servers"`
	Tools             json.RawMessage   `json:"tools"`
	Skills            json.RawMessage   `json:"skills"`
	Multiagent        json.RawMessage   `json:"multiagent"`
	ExecutionIdentity json.RawMessage   `json:"execution_identity"`
	Metadata          map[string]string `json:"metadata"`
	Version           int64             `json:"version"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
	ArchivedAt        *time.Time        `json:"archived_at"`
}

type wireModel struct {
	ID     string      `json:"id"`
	Effort *wireEffort `json:"effort"`
	Speed  string      `json:"speed"`
}

type wireEffort struct {
	Type string `json:"type"`
}

type wireMCPServer struct {
	Name string `json:"name"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

func wireAgentOf(a Agent) wireWorkspaceAgent {
	out := wireWorkspaceAgent{ID: a.ID, Type: "agent", Name: a.Name, Description: a.Description, System: a.System,
		Model: wireModel{ID: a.Model.ID, Speed: a.Model.Speed}, MCPServers: []wireMCPServer{}, Tools: a.Tools, Skills: a.Skills,
		Multiagent: a.Multiagent, ExecutionIdentity: a.ExecutionIdentity, Metadata: maps.Clone(a.Metadata), Version: a.Version,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
	if a.Model.Effort != "" {
		out.Model.Effort = &wireEffort{Type: a.Model.Effort}
	}
	for _, srv := range a.MCPServers {
		out.MCPServers = append(out.MCPServers, wireMCPServer{Name: srv.Name, Type: "url", URL: srv.URL})
	}
	if out.Metadata == nil {
		out.Metadata = map[string]string{}
	}
	if a.Archived {
		at := a.UpdatedAt
		out.ArchivedAt = &at
	}
	return out
}
