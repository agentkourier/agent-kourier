// Package adapter serves A2A agents backed by Claude Managed Agents (CMA) agents, so that an A2A client such as Agent
// Kourier can drive them. Each agent is a store owner (Executor.ServeOwner); one A2A context of an owner is one CMA
// session; one A2A task is one turn of that session.
package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Creator creates the sessions of one agent: its agent, in its environment, with its vaults. SDK implements it; tests
// use a fake.
type Creator interface {
	// CreateSession starts a session of the agent in its environment and returns its ID. A budget creates it with that
	// spend ceiling, in US cents of list cost; nil creates it with none. The API takes a budget only at create: a
	// session created with none never gets one.
	CreateSession(ctx context.Context, title string, metadata map[string]string, budget *int64) (string, error)
}

// Sessions is the part of the Managed Agents API that acts on the workspace's sessions, whichever agent created them:
// one client serves every agent, and archives the session of an agent the adapter no longer serves. SDK implements
// it; tests use a fake.
type Sessions interface {
	// Stream opens the session's live event stream. It delivers only events that happen after it opens, so the
	// adapter opens it before it sends anything.
	Stream(ctx context.Context, sessionID string) (EventStream, error)
	// Send sends client events to the session.
	Send(ctx context.Context, sessionID string, events ...Outbound) error
	// AllSessions lists the workspace's sessions that are not archived or terminated and carry an A2A context ID
	// (metadata contextMetadataKey), of every agent and environment: the ones an adapter made. The API's listing has no
	// filter by environment or metadata, so the adapter groups them itself.
	AllSessions(ctx context.Context) ([]SessionInfo, error)
	// Archive makes the session read-only and releases its sandbox. It cannot be undone.
	Archive(ctx context.Context, sessionID string) error
	// Spend reads the session's budget and the list cost it has consumed.
	Spend(ctx context.Context, sessionID string) (Spend, error)
	// SetBudget sets the session's spend ceiling to budget, in US cents of list cost, or removes it when budget is nil.
	// As the SDK documents it, the API refuses (ErrBudgetRefused) a ceiling at or below what the session has consumed
	// (though a live run saw one at the consumed cost taken), one for a session created without a budget or whose budget
	// was removed (a refusal also seen live), and one for a session that can run a model with no public list price.
	SetBudget(ctx context.Context, sessionID string, budget *int64) error
}

// Spend is a session's spend as the API reports it, in US cents of list cost.
type Spend struct {
	// Ceiling is the session's budget, the most it may spend in all; nil when it has none.
	Ceiling *int64
	// Consumed is the list cost the session has consumed across its turns; nil until the API tracks it.
	Consumed *int64
}

// reached reports whether the session may be at its budget: its consumed cost is at or above the budget. A session
// with no budget has none to reach, and one whose consumed cost the API does not report has tracked no spend, so it
// is below a budget of at least a cent.
func (s Spend) reached() bool {
	return s.Ceiling != nil && s.Consumed != nil && *s.Consumed >= *s.Ceiling
}

// ErrBudgetRefused is the API's refusal of a budget update, as SetBudget reports it: any 400 the update is answered
// with. The SDK (v2.16.0) documents the reasons budget_not_raised, budget_create_only and model_not_budgetable, but the
// refusal seen in a live run (2026-12-06) gave its reason only in the prose of its message. So the adapter does not
// read the reason from the error: it reads the session again, and a session with no budget is one that cannot take one.
var ErrBudgetRefused = errors.New("the API refused the budget")

// Backend is a Creator and the workspace's Sessions in one, as SDK is: the legacy agent's, which NewBackend builds.
type Backend interface {
	Creator
	Sessions
}

// The session metadata keys the adapter sets. contextMetadataKey holds the A2A context ID, so a restarted adapter can
// find each context's session again. ownerMetadataKey holds the store owner of a ClaudeManagedAgent's session, so that
// a restart reconciles each agent's contexts with that agent's sessions alone. The legacy agent's sessions carry no
// owner, as an earlier release created them: every install on a workspace runs its legacy agent as the same owner
// (auth.Caller), and a session without an owner is the legacy agent's only when it runs that agent in that
// environment.
const (
	contextMetadataKey = "a2a_context_id"
	ownerMetadataKey   = "a2a_owner"
)

// SessionInfo is what the adapter reads of an existing session.
type SessionInfo struct {
	ID        string
	ContextID string
	// Owner is the session's ownerMetadataKey, or empty for a legacy agent's session.
	Owner string
	// AgentID and EnvironmentID are the agent the session runs and the environment it runs in.
	AgentID, EnvironmentID string
	LastActive             time.Time
}

// EventStream is a session's live event stream.
type EventStream interface {
	// Next blocks for the next event and reports whether there is one.
	Next() bool
	// Current is the event Next found.
	Current() Event
	// Err is the error that ended the stream, or nil for a clean end.
	Err() error
	// Close releases the stream.
	Close() error
}

// Event is the subset of a session event the adapter reads, decoded from the event's JSON.
type Event struct {
	ID                  string          `json:"id"`
	Type                string          `json:"type"`
	ProcessedAt         *time.Time      `json:"processed_at"`
	SessionThreadID     string          `json:"session_thread_id"`
	Content             []ContentBlock  `json:"content"`
	Name                string          `json:"name"`
	Input               json.RawMessage `json:"input"`
	EvaluatedPermission string          `json:"evaluated_permission"`
	ToolUseID           string          `json:"tool_use_id"`
	MCPToolUseID        string          `json:"mcp_tool_use_id"`
	IsError             bool            `json:"is_error"`
	StopReason          *StopReason     `json:"stop_reason"`
	Error               *EventError     `json:"error"`
}

// ContentBlock is one block of an event's content. Only text is read; other blocks are counted, not shown.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// StopReason says why a session went idle.
type StopReason struct {
	Type     string   `json:"type"`
	EventIDs []string `json:"event_ids"`
}

// EventError is a session.error's error.
type EventError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// The event types the adapter acts on.
const (
	evUserMessage       = "user.message"
	evUserInterrupt     = "user.interrupt"
	evAgentMessage      = "agent.message"
	evAgentToolUse      = "agent.tool_use"
	evAgentToolResult   = "agent.tool_result"
	evUserToolResult    = "user.tool_result" // a self-hosted worker's result of a built-in tool
	evAgentMCPToolUse   = "agent.mcp_tool_use"
	evAgentMCPResult    = "agent.mcp_tool_result"
	evAgentCustomTool   = "agent.custom_tool_use"
	evSessionError      = "session.error"
	evStatusRunning     = "session.status_running"
	evStatusIdle        = "session.status_idle"
	evStatusTerminated  = "session.status_terminated"
	evThreadStatusIdle  = "session.thread_status_idle" // a thread's idle: the primary's, or a child's cross-posted
	stopEndTurn         = "end_turn"
	stopRequiresAction  = "requires_action"
	stopBudgetReached   = "budget_reached"
	permissionAsk       = "ask"
	permissionDeny      = "deny"
	maxToolResultLength = 4000
)

// Outbound is a client event the adapter sends. Exactly one field is set.
type Outbound struct {
	// Message is the text of a user.message.
	Message *string
	// Confirmation answers a tool call that waits on a person.
	Confirmation *Confirmation
	// Interrupt stops the running turn.
	Interrupt bool
}

// Confirmation is a user.tool_confirmation.
type Confirmation struct {
	ToolUseID   string // the agent.tool_use or agent.mcp_tool_use event's ID
	Allow       bool
	DenyMessage string // only with Allow false; empty sends none
}

// UserMessage returns the Outbound of a user.message.
func UserMessage(text string) Outbound { return Outbound{Message: &text} }
