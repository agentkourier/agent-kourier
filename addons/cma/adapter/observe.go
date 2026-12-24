package adapter

import (
	"context"
	"errors"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// The adapter's calls to the Managed Agents API, the operation label of agentkourier_cma_operation_duration_seconds: a
// closed set.
const (
	opCreateSession telemetry.Operation = "create_session"
	opStream        telemetry.Operation = "stream"
	opSend          telemetry.Operation = "send"
	opListSessions  telemetry.Operation = "list_sessions"
	opArchive       telemetry.Operation = "archive"
	opGetSession    telemetry.Operation = "get_session"
	opUpdateSession telemetry.Operation = "update_session"
	opCreateAgent   telemetry.Operation = "create_agent"
	opUpdateAgent   telemetry.Operation = "update_agent"
	opListAgents    telemetry.Operation = "list_agents"
	opGetAgent      telemetry.Operation = "get_agent"
	opArchiveAgent  telemetry.Operation = "archive_agent"
)

// Observe returns b with each call timed (agentkourier_cma_operation_duration_seconds) and traced
// (agentkourier.cma.backend.<operation>, a child of the turn's span). A stream is timed while it opens, not while it
// runs. Nil tel observes nothing.
func Observe(b Backend, tel *telemetry.Telemetry) Backend {
	return observed{next: b, tel: tel}
}

type observed struct {
	next Backend
	tel  *telemetry.Telemetry
}

func (o observed) CreateSession(ctx context.Context, title string, metadata map[string]string, budget *int64) (string, error) {
	return telemetry.Observe(ctx, o.tel, opCreateSession, statusOf, func(ctx context.Context) (string, error) {
		return o.next.CreateSession(ctx, title, metadata, budget)
	})
}

func (o observed) Stream(ctx context.Context, sessionID string) (EventStream, error) {
	// The call's context is ctx with the call's span, so the stream lives as long as ctx; the span ends once it is open.
	return telemetry.Observe(ctx, o.tel, opStream, statusOf, func(ctx context.Context) (EventStream, error) {
		return o.next.Stream(ctx, sessionID)
	})
}

func (o observed) Send(ctx context.Context, sessionID string, events ...Outbound) error {
	_, err := telemetry.Observe(ctx, o.tel, opSend, statusOf, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, o.next.Send(ctx, sessionID, events...)
	})
	return err
}

func (o observed) AllSessions(ctx context.Context) ([]SessionInfo, error) {
	return telemetry.Observe(ctx, o.tel, opListSessions, statusOf, func(ctx context.Context) ([]SessionInfo, error) {
		return o.next.AllSessions(ctx)
	})
}

func (o observed) Archive(ctx context.Context, sessionID string) error {
	_, err := telemetry.Observe(ctx, o.tel, opArchive, statusOf, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, o.next.Archive(ctx, sessionID)
	})
	return err
}

func (o observed) Spend(ctx context.Context, sessionID string) (Spend, error) {
	return telemetry.Observe(ctx, o.tel, opGetSession, statusOf, func(ctx context.Context) (Spend, error) {
		return o.next.Spend(ctx, sessionID)
	})
}

func (o observed) SetBudget(ctx context.Context, sessionID string, budget *int64) error {
	_, err := telemetry.Observe(ctx, o.tel, opUpdateSession, statusOf, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, o.next.SetBudget(ctx, sessionID, budget)
	})
	return err
}

// ObserveWorkspace returns w with each call timed and traced as Observe does a Backend's, under the operations
// create_agent, update_agent, list_agents, get_agent and archive_agent. Nil tel observes nothing.
func ObserveWorkspace(w agents.Workspace, tel *telemetry.Telemetry) agents.Workspace {
	return observedWorkspace{next: w, tel: tel}
}

type observedWorkspace struct {
	next agents.Workspace
	tel  *telemetry.Telemetry
}

func (o observedWorkspace) List(ctx context.Context) ([]agents.WorkspaceAgent, error) {
	return telemetry.Observe(ctx, o.tel, opListAgents, statusOf, o.next.List)
}

func (o observedWorkspace) Get(ctx context.Context, id string) (agents.AgentDetail, error) {
	return telemetry.Observe(ctx, o.tel, opGetAgent, statusOf, func(ctx context.Context) (agents.AgentDetail, error) {
		return o.next.Get(ctx, id)
	})
}

func (o observedWorkspace) Create(ctx context.Context, def agents.Definition) (agents.WorkspaceAgent, error) {
	return telemetry.Observe(ctx, o.tel, opCreateAgent, statusOf, func(ctx context.Context) (agents.WorkspaceAgent, error) {
		return o.next.Create(ctx, def)
	})
}

func (o observedWorkspace) Update(ctx context.Context, id string, def agents.Definition) (agents.WorkspaceAgent, error) {
	return telemetry.Observe(ctx, o.tel, opUpdateAgent, statusOf, func(ctx context.Context) (agents.WorkspaceAgent, error) {
		return o.next.Update(ctx, id, def)
	})
}

func (o observedWorkspace) Archive(ctx context.Context, id string) error {
	_, err := telemetry.Observe(ctx, o.tel, opArchiveAgent, statusOf, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, o.next.Archive(ctx, id)
	})
	return err
}

// statusOf reads the HTTP status the API answered, from the error the SDK returns for one, or the WorkspaceError
// SDKAgents makes of it.
func statusOf(err error) (int, bool) {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode, true
	}
	if wsErr := (*agents.WorkspaceError)(nil); errors.As(err, &wsErr) && wsErr.Status != 0 {
		return wsErr.Status, true
	}
	return 0, false
}
