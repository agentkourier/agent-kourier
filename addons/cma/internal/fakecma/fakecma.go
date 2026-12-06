// Package fakecma is a Managed Agents API in memory, over HTTP, for tests: the calls the adapter makes through the
// Anthropic Go SDK (adapter.SDK) to create a session, open its event stream, send it events, list the workspace's
// sessions, read a session and update its budget, and archive one; and those it makes to define agents (adapter.SDKAgents): create, get, list, update and
// archive an agent (agents.go). A test points the SDK at it with ANTHROPIC_BASE_URL (or option.WithBaseURL); a later
// binary may wrap it for a kind cluster.
//
// It holds sessions and agents and nothing else: no environments or vaults, whose IDs it records as a session names
// them and never checks. A session may name an agent the fake does not hold, but not one it holds archived. An event
// stream delivers only the events published after it opened, as the real one does. A session's budget is kept as the
// API documents it: set at create, raised above the consumed list cost (which a test sets with SetListCost), or
// removed, never added afterwards; the fake stops no session for reaching it, which a Script does with
// Idle("budget_reached"). What runs a session is a Script,
// which answers each event the client sends with the events the session then publishes. It checks no API key and logs
// nothing.
package fakecma

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The event types the fake publishes and reads.
const (
	TypeUserMessage      = "user.message"
	TypeUserConfirmation = "user.tool_confirmation"
	TypeUserInterrupt    = "user.interrupt"
	TypeAgentMessage     = "agent.message"
	TypeStatusRunning    = "session.status_running"
	TypeStatusIdle       = "session.status_idle"
)

// The session statuses the fake keeps.
const (
	StatusIdle    = "idle"
	StatusRunning = "running"
)

// DefaultPageSize is how many sessions one page of the listing holds when the request names no limit.
const DefaultPageSize = 20

// Session is what the fake keeps of a session.
type Session struct {
	ID            string
	AgentID       string
	EnvironmentID string
	VaultIDs      []string
	Title         string
	Metadata      map[string]string
	Status        string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// Archived is set once the session is archived: it is listed no more, and takes no event.
	Archived bool
	// Budget is the session's spend ceiling in US cents, nil for none.
	Budget *int64
	// ListCost is the list cost the session has consumed, in US cents, nil while the API reports none.
	ListCost *int64
}

// clone is a copy of s that shares nothing with it.
func (s Session) clone() Session {
	s.VaultIDs = slices.Clone(s.VaultIDs)
	m := make(map[string]string, len(s.Metadata))
	for k, v := range s.Metadata {
		m[k] = v
	}
	s.Metadata = m
	s.Budget = cloneCents(s.Budget)
	s.ListCost = cloneCents(s.ListCost)
	return s
}

// cloneCents is a copy of c.
func cloneCents(c *int64) *int64 {
	if c == nil {
		return nil
	}
	v := *c
	return &v
}

// Event is a session event the fake publishes, in the API's JSON. ID is set on publish when it is empty.
type Event struct {
	ID                  string          `json:"id"`
	Type                string          `json:"type"`
	Content             []Block         `json:"content,omitempty"`
	StopReason          *StopReason     `json:"stop_reason,omitempty"`
	Name                string          `json:"name,omitempty"`
	Input               json.RawMessage `json:"input,omitempty"`
	EvaluatedPermission string          `json:"evaluated_permission,omitempty"`
	ToolUseID           string          `json:"tool_use_id,omitempty"`
	ProcessedAt         *time.Time      `json:"processed_at,omitempty"`
}

// Block is a text block of an event's content.
type Block struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// StopReason says why a session went idle.
type StopReason struct {
	Type     string   `json:"type"`
	EventIDs []string `json:"event_ids,omitempty"`
}

// Running is a session.status_running event.
func Running() Event { return Event{Type: TypeStatusRunning} }

// Say is an agent.message event of text.
func Say(text string) Event {
	return Event{Type: TypeAgentMessage, Content: []Block{{Type: "text", Text: text}}}
}

// Idle is a session.status_idle event for reason, such as end_turn, naming the events ids.
func Idle(reason string, ids ...string) Event {
	return Event{Type: TypeStatusIdle, StopReason: &StopReason{Type: reason, EventIDs: ids}}
}

// Received is an event the client sent to a session.
type Received struct {
	// Type is the event's type, such as user.message.
	Type string
	// Text is a user.message's text blocks, joined.
	Text string
	// ToolUseID, Result and DenyMessage are a user.tool_confirmation's.
	ToolUseID, Result, DenyMessage string
}

// Script is the agent: it answers in, an event the client sent to session, with the events the session publishes
// next, in order. It runs on a goroutine of its own, once Send has answered, and may block, until ctx ends when the
// fake is closed.
type Script func(ctx context.Context, session Session, in Received) []Event

// Echo is the Script a fake starts with: a user.message is answered with status_running, an agent.message that says
// the text back after "echo: ", and status_idle with end_turn; a user.interrupt with status_idle and end_turn; any
// other event with nothing.
func Echo(_ context.Context, _ Session, in Received) []Event {
	switch in.Type {
	case TypeUserMessage:
		return []Event{Running(), Say("echo: " + in.Text), Idle("end_turn")}
	case TypeUserInterrupt:
		return []Event{Idle("end_turn")}
	}
	return nil
}

// Server is the fake Managed Agents API. Its zero value is not usable: make one with New. It is an http.Handler;
// Close it before the HTTP server that serves it, so that the event streams it holds open end.
type Server struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	script   Script
	pageSize int
	order    []string // session IDs, oldest first
	sessions map[string]*Session
	received map[string][]Received
	streams  map[string][]*stream
	seq      int
	now      func() time.Time

	agentOrder   []string // agent IDs, oldest first
	agents       map[string]*Agent
	refuseAgents func(model string) bool
}

// New is a fake with no session, whose agent is Echo.
func New() *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{ctx: ctx, cancel: cancel, script: Echo, pageSize: DefaultPageSize, sessions: map[string]*Session{},
		received: map[string][]Received{}, streams: map[string][]*stream{}, now: time.Now, agents: map[string]*Agent{}}
}

// SetScript makes script the agent from the next event sent on; nil is Echo.
func (s *Server) SetScript(script Script) {
	if script == nil {
		script = Echo
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = script
}

// SetPageSize makes n the size of a page of the listing when the request names no limit; n below 1 is
// DefaultPageSize.
func (s *Server) SetPageSize(n int) {
	if n < 1 {
		n = DefaultPageSize
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pageSize = n
}

// Close ends every open event stream and the scripts' contexts. The fake answers nothing afterwards but errors.
func (s *Server) Close() { s.cancel() }

// Seed adds session as if it existed before the client started. An empty ID gets one, an empty status is idle, and
// zero times are now. It returns the ID.
func (s *Server) Seed(session Session) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.add(session)
}

// add stores a copy of session, as Seed says. The caller holds s.mu.
func (s *Server) add(session Session) string {
	session = session.clone()
	if session.ID == "" {
		s.seq++
		session.ID = fmt.Sprintf("sesn_fake%d", s.seq)
	}
	if session.Status == "" {
		session.Status = StatusIdle
	}
	now := s.now().UTC()
	if session.CreatedAt.IsZero() {
		session.CreatedAt = now
	}
	if session.UpdatedAt.IsZero() {
		session.UpdatedAt = session.CreatedAt
	}
	s.sessions[session.ID] = &session
	s.order = append(s.order, session.ID)
	return session.ID
}

// Sessions are every session the fake holds, archived ones too, oldest first.
func (s *Server) Sessions() []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Session, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.sessions[id].clone())
	}
	return out
}

// Session is the session id, and whether the fake holds it.
func (s *Server) Session(id string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	if !ok {
		return Session{}, false
	}
	return session.clone(), true
}

// Received are the events the client has sent to session id, in order.
func (s *Server) Received(id string) []Received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.received[id])
}

// Streams is how many event streams of session id are open.
func (s *Server) Streams(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams[id])
}

// Publish delivers events to every open stream of session id, in order, and keeps the session's status in step: a
// status_running event makes it running, and a status_idle one idle.
func (s *Server) Publish(id string, events ...Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	if !ok {
		return
	}
	for _, ev := range events {
		if ev.ID == "" {
			s.seq++
			ev.ID = fmt.Sprintf("sevt_fake%d", s.seq)
		}
		switch ev.Type {
		case TypeStatusRunning:
			session.Status = StatusRunning
		case TypeStatusIdle:
			session.Status = StatusIdle
		}
		session.UpdatedAt = s.now().UTC()
		raw, err := json.Marshal(ev)
		if err != nil {
			continue // an Event always marshals
		}
		for _, st := range s.streams[id] {
			st.push(raw)
		}
	}
}

// ServeHTTP answers the API's session calls under /v1/sessions, its agent calls under /v1/agents, and 404 for any
// other path.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.ctx.Err() != nil {
		apiError(w, http.StatusServiceUnavailable, "overloaded_error", "the fake is closed")
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/agents"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
		s.serveAgents(w, r, rest)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/sessions")
	switch {
	case !ok:
		apiError(w, http.StatusNotFound, "not_found_error", "no such path")
	case rest == "" && r.Method == http.MethodPost:
		s.create(w, r)
	case rest == "" && r.Method == http.MethodGet:
		s.list(w, r)
	case strings.HasPrefix(rest, "/"):
		id, action, _ := strings.Cut(rest[1:], "/")
		switch {
		case action == "archive" && r.Method == http.MethodPost:
			s.archive(w, id)
		case action == "events" && r.Method == http.MethodPost:
			s.send(w, r, id)
		case action == "events/stream" && r.Method == http.MethodGet:
			s.stream(w, r, id)
		case action == "" && r.Method == http.MethodGet:
			s.get(w, id)
		case action == "" && r.Method == http.MethodPost:
			s.update(w, r, id)
		default:
			apiError(w, http.StatusNotFound, "not_found_error", "no such path")
		}
	default:
		apiError(w, http.StatusNotFound, "not_found_error", "no such path")
	}
}

// createBody is the part of a session create the fake reads. The agent is an ID, or an object with one.
type createBody struct {
	Agent         json.RawMessage   `json:"agent"`
	EnvironmentID string            `json:"environment_id"`
	Title         string            `json:"title"`
	Metadata      map[string]string `json:"metadata"`
	VaultIDs      []string          `json:"vault_ids"`
	Budget        *wireBudget       `json:"budget"`
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var body createBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body is not a session")
		return
	}
	agent := agentID(body.Agent)
	if agent == "" || body.EnvironmentID == "" {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "agent and environment_id are required")
		return
	}
	s.mu.Lock()
	if s.agentArchived(agent) {
		s.mu.Unlock()
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the agent is archived")
		return
	}
	var budget *int64
	if body.Budget != nil {
		c, err := body.Budget.cents()
		if err != nil {
			s.mu.Unlock()
			apiError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		budget = &c
	}
	id := s.add(Session{AgentID: agent, EnvironmentID: body.EnvironmentID, Title: body.Title, Metadata: body.Metadata,
		VaultIDs: body.VaultIDs, Budget: budget})
	out := wire(*s.sessions[id])
	s.mu.Unlock()
	writeJSON(w, out)
}

// agentID reads a create's agent: a string, or an object with an id.
func agentID(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return id
	}
	var obj struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.ID
	}
	return ""
}

func (s *Server) get(w http.ResponseWriter, id string) {
	s.mu.Lock()
	session, ok := s.sessions[id]
	var out wireSession
	if ok {
		out = wire(*session)
	}
	s.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, "not_found_error", "session not found")
		return
	}
	writeJSON(w, out)
}

// update answers a session update. The fake reads its budget alone: an object replaces the budget of a session
// created with one if it is above the consumed list cost, null removes it, and a body without it changes nothing. A
// refusal names its reason (budget_not_raised or budget_create_only) in error.details.error_code.
func (s *Server) update(w http.ResponseWriter, r *http.Request, id string) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body is not a session update")
		return
	}
	raw, set := body["budget"]
	var budget *wireBudget
	if set {
		if err := json.Unmarshal(raw, &budget); err != nil {
			apiError(w, http.StatusBadRequest, "invalid_request_error", "the budget is not a budget")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	switch {
	case !ok:
		apiError(w, http.StatusNotFound, "not_found_error", "session not found")
		return
	case !set:
	case budget == nil:
		session.Budget = nil // and, with none, the session never takes one again
	default:
		c, err := budget.cents()
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		if session.Budget == nil {
			refuse(w, "budget_create_only", "a budget cannot be added to a session created without one")
			return
		}
		if session.ListCost != nil && c <= *session.ListCost {
			refuse(w, "budget_not_raised", "the budget must be above the session's consumed list cost")
			return
		}
		session.Budget = &c
	}
	session.UpdatedAt = time.Now()
	writeJSON(w, wire(*session))
}

// SetListCost makes c US cents the list cost session id has consumed, as the API reports it from then on.
func (s *Server) SetListCost(id string, c int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if session, ok := s.sessions[id]; ok {
		session.ListCost = &c
	}
}

// list answers a page of the sessions, newest first unless order=asc, archived ones only with include_archived=true,
// of one agent with agent_id. The cursor is the offset of the page's first session.
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	limit := s.pageSize
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		limit = n
	}
	var all []Session
	for _, id := range s.order {
		session := s.sessions[id]
		if session.Archived && q.Get("include_archived") != "true" {
			continue
		}
		if agent := q.Get("agent_id"); agent != "" && session.AgentID != agent {
			continue
		}
		all = append(all, *session)
	}
	s.mu.Unlock()
	if q.Get("order") != "asc" {
		slices.Reverse(all)
	}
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
		Data     []wireSession `json:"data"`
		NextPage *string       `json:"next_page"`
		PrevPage *string       `json:"prev_page"`
	}{Data: []wireSession{}}
	for _, session := range all[start:end] {
		page.Data = append(page.Data, wire(session))
	}
	if end < len(all) {
		next := strconv.Itoa(end)
		page.NextPage = &next
	}
	writeJSON(w, page)
}

// archive archives the session and ends its streams.
func (s *Server) archive(w http.ResponseWriter, id string) {
	s.mu.Lock()
	session, ok := s.sessions[id]
	var out wireSession
	if ok {
		session.Archived = true
		session.Status = StatusIdle
		session.UpdatedAt = s.now().UTC()
		for _, st := range s.streams[id] {
			st.end()
		}
		out = wire(*session)
	}
	s.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, "not_found_error", "session not found")
		return
	}
	writeJSON(w, out)
}

// sentEvent is the part of a sent event the fake reads.
type sentEvent struct {
	Type        string  `json:"type"`
	Content     []Block `json:"content"`
	ToolUseID   string  `json:"tool_use_id"`
	Result      string  `json:"result"`
	DenyMessage string  `json:"deny_message"`
}

// send records the events sent to the session and hands them to the script, which answers them once the call has.
func (s *Server) send(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		Events []sentEvent `json:"events"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Events) == 0 {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body is not a list of events")
		return
	}
	in := make([]Received, 0, len(body.Events))
	for _, ev := range body.Events {
		var text []string
		for _, b := range ev.Content {
			if b.Type == "text" {
				text = append(text, b.Text)
			}
		}
		in = append(in, Received{Type: ev.Type, Text: strings.Join(text, ""), ToolUseID: ev.ToolUseID, Result: ev.Result,
			DenyMessage: ev.DenyMessage})
	}
	s.mu.Lock()
	session, ok := s.sessions[id]
	switch {
	case !ok:
		s.mu.Unlock()
		apiError(w, http.StatusNotFound, "not_found_error", "session not found")
		return
	case session.Archived:
		s.mu.Unlock()
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the session is archived")
		return
	}
	s.received[id] = append(s.received[id], in...)
	session.UpdatedAt = s.now().UTC()
	script, snapshot := s.script, session.clone()
	s.mu.Unlock()
	writeJSON(w, map[string]any{"data": []any{}})
	go func() {
		for _, ev := range in {
			if s.ctx.Err() != nil {
				return
			}
			s.Publish(id, script(s.ctx, snapshot, ev)...)
		}
	}()
}

// stream opens an event stream of the session, which delivers each event published from now on as a server-sent
// event, until the client goes, the session is archived or the fake is closed.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, id string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiError(w, http.StatusInternalServerError, "api_error", "the response cannot stream")
		return
	}
	st := &stream{wake: make(chan struct{}, 1), ended: make(chan struct{})}
	s.mu.Lock()
	session, found := s.sessions[id]
	switch {
	case !found:
		s.mu.Unlock()
		apiError(w, http.StatusNotFound, "not_found_error", "session not found")
		return
	case session.Archived:
		s.mu.Unlock()
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the session is archived")
		return
	}
	s.streams[id] = append(s.streams[id], st)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.streams[id] = slices.DeleteFunc(s.streams[id], func(o *stream) bool { return o == st })
		if len(s.streams[id]) == 0 {
			delete(s.streams, id)
		}
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	for {
		if !writeEvents(w, st.take()) {
			return
		}
		flusher.Flush()
		select {
		case <-st.wake:
		case <-st.ended:
			writeEvents(w, st.take()) // what was published before the end
			flusher.Flush()
			return
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		}
	}
}

// writeEvents writes each event as a server-sent event named by its type, and reports whether every write went out.
func writeEvents(w http.ResponseWriter, events [][]byte) bool {
	for _, raw := range events {
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(raw, &head)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, raw); err != nil {
			return false
		}
	}
	return true
}

// stream is one open event stream: the events published to it that it has not yet written.
type stream struct {
	mu      sync.Mutex
	queue   [][]byte
	wake    chan struct{}
	ended   chan struct{}
	endOnce sync.Once
}

func (st *stream) push(raw []byte) {
	st.mu.Lock()
	st.queue = append(st.queue, raw)
	st.mu.Unlock()
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

func (st *stream) take() [][]byte {
	st.mu.Lock()
	defer st.mu.Unlock()
	q := st.queue
	st.queue = nil
	return q
}

func (st *stream) end() { st.endOnce.Do(func() { close(st.ended) }) }

// wireSession is a session in the API's JSON, with the fields the SDK reads.
type wireSession struct {
	ID            string            `json:"id"`
	Type          string            `json:"type"`
	Status        string            `json:"status"`
	Agent         wireAgent         `json:"agent"`
	EnvironmentID string            `json:"environment_id"`
	Metadata      map[string]string `json:"metadata"`
	Title         string            `json:"title"`
	VaultIDs      []string          `json:"vault_ids"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	ArchivedAt    *time.Time        `json:"archived_at"`
	Budget        *wireBudget       `json:"budget"`
	Usage         wireUsage         `json:"usage"`
}

// wireBudget is a session's budget in the API's JSON.
type wireBudget struct {
	Type        string     `json:"type"`
	MaxListCost wireAmount `json:"max_list_cost"`
}

// cents reads b, which must be a limit in a whole number of US cents above zero.
func (b *wireBudget) cents() (int64, error) {
	if b.Type != "limit" || b.MaxListCost.Currency != "USD" {
		return 0, errors.New("the budget is not a limit in USD")
	}
	c, err := strconv.ParseInt(b.MaxListCost.Amount, 10, 64)
	if err != nil || c < 1 || strconv.FormatInt(c, 10) != b.MaxListCost.Amount {
		return 0, errors.New("the budget's amount is not a whole number of cents above zero")
	}
	return c, nil
}

// wireAmount is an amount of money in the API's JSON: minor units, as a string.
type wireAmount struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

// wireUsage is the part of a session's usage the fake reports.
type wireUsage struct {
	ListCost *wireAmount `json:"list_cost"`
}

// amount is c US cents in the API's JSON, nil for nil.
func amount(c *int64) *wireAmount {
	if c == nil {
		return nil
	}
	return &wireAmount{Amount: strconv.FormatInt(*c, 10), Currency: "USD"}
}

type wireAgent struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

func wire(s Session) wireSession {
	out := wireSession{ID: s.ID, Type: "session", Status: s.Status, Agent: wireAgent{ID: s.AgentID, Type: "agent"},
		EnvironmentID: s.EnvironmentID, Metadata: s.Metadata, Title: s.Title, VaultIDs: s.VaultIDs, CreatedAt: s.CreatedAt,
		UpdatedAt: s.UpdatedAt}
	if out.Metadata == nil {
		out.Metadata = map[string]string{}
	}
	if out.VaultIDs == nil {
		out.VaultIDs = []string{}
	}
	if s.Archived {
		at := s.UpdatedAt
		out.ArchivedAt = &at
	}
	if s.Budget != nil {
		out.Budget = &wireBudget{Type: "limit", MaxListCost: *amount(s.Budget)}
	}
	out.Usage.ListCost = amount(s.ListCost)
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// apiError answers status with an error body in the API's shape.
func apiError(w http.ResponseWriter, status int, kind, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": message}})
}

// refuse answers 400 with an invalid_request_error whose details name reason.
func refuse(w http.ResponseWriter, reason, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error",
		"message": message, "details": map[string]string{"error_code": reason}}})
}
