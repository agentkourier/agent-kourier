package adapter

import (
	"testing"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry/telemetrytest"
)

// The adapter's metric families are the ones it has always served, with the same names, types and label names, beside
// the families by agent and those of the agents it defines: the archive reasons gain removed and retired, the
// operations gain the five calls to the workspace's agents and the two to a session's budget, the turns gain
// budget_reached and time_limit_reached, uncapped turns are counted by agent, and nothing else changes. The registry is
// built as the adapter builds it, and every family it registers must count here.
func TestMetricFamiliesAreUnchanged(t *testing.T) {
	tel, err := telemetry.New(TelemetrySpec(), nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := &Executor{}
	exec.ServeOwner(auth.Caller, Agent{})
	exec.sessions = map[sessionKey]*contextSession{{auth.Caller, "c1"}: {id: "sesn_1"}}
	if exec.Metrics, err = NewMetrics(tel, exec, nil); err != nil {
		t.Fatal(err)
	}
	for _, o := range []telemetry.TurnOutcome{telemetry.TurnCompleted, telemetry.TurnInputRequired, telemetry.TurnFailed,
		telemetry.TurnCanceled, turnTimeout, turnTimeLimitReached, turnBudgetReached} {
		_, turn := tel.StartTurn(t.Context(), "t", "c")
		turn.End(o)
		exec.Metrics.Turn(auth.Caller, o)
	}
	exec.Metrics.Turn(auth.Caller, telemetry.TurnInterrupted)
	exec.Metrics.Busy(auth.Caller)
	exec.Metrics.UncappedTurn(auth.Caller)
	for _, op := range []telemetry.Operation{opCreateSession, opStream, opSend, opListSessions, opArchive, opCreateAgent,
		opUpdateAgent, opListAgents, opGetAgent, opArchiveAgent, opGetSession, opUpdateSession} {
		_, call := tel.StartCall(t.Context(), op)
		call.End("success")
	}
	// The adapter's check verifies tokens alone, so it never refuses for want of an issuer (auth.ReasonUnavailable).
	for _, r := range []auth.Reason{auth.ReasonMissing, auth.ReasonInvalid} {
		tel.AuthRefused(string(r))
		exec.Metrics.AuthRefused(auth.Caller, r)
	}
	for _, r := range []ArchiveReason{ArchiveIdle, ArchiveSuperseded, ArchiveGone, ArchiveRemoved, ArchiveRetired} {
		exec.Metrics.SessionArchived(auth.Caller, r)
	}
	for _, op := range []string{agents.WriteCreate, agents.WriteUpdate, agents.WriteArchive} {
		for _, outcome := range []string{agents.OutcomeOK, agents.OutcomeRefused, agents.OutcomeError} {
			exec.Metrics.AgentWrite(op, outcome)
		}
	}
	exec.Metrics.ForeignAgents(2)
	tel.MessageReplay()
	tel.TasksInterrupted(1)
	tel.SetLeader(true)
	tel.Takeover()
	for _, o := range []telemetry.ForwardOutcome{telemetry.Forwarded, telemetry.ForwardFailed, telemetry.ForwardCancelled,
		telemetry.ForwardNoLeader, telemetry.ForwardLoop} {
		tel.Forward(o)
	}
	telemetrytest.Families(t, tel.Registry(), "agentkourier_cma_", "testdata/metrics.golden")
}

// An agent removed has its series by agent forgotten, so that the agents that come and go do not grow the scrape for
// good; another agent's stay, and so do the totals not by agent.
func TestARemovedAgentsSeriesAreForgotten(t *testing.T) {
	tel := newTelemetry(t, nil)
	exec := &Executor{}
	var err error
	if exec.Metrics, err = NewMetrics(tel, exec, nil); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{ownerA, ownerB} {
		exec.Metrics.Turn(owner, telemetry.TurnCompleted)
		exec.Metrics.Busy(owner)
		exec.Metrics.AuthRefused(owner, auth.ReasonInvalid)
		exec.Metrics.SessionArchived(owner, ArchiveRemoved)
	}
	exec.Metrics.ForgetAgent(ownerA)
	wantSeries(t, tel, map[string]string{
		`agentkourier_cma_agent_turns_total{agent="team-a/reviewer",outcome="completed"}`:          "",
		`agentkourier_cma_agent_busy_total{agent="team-a/reviewer"}`:                               "",
		`agentkourier_cma_agent_auth_refused_total{agent="team-a/reviewer",reason="invalid"}`:      "",
		`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="removed"}`: "",
		`agentkourier_cma_agent_turns_total{agent="team-b/reviewer",outcome="completed"}`:          "1",
		`agentkourier_cma_agent_busy_total{agent="team-b/reviewer"}`:                               "1",
		`agentkourier_cma_agent_auth_refused_total{agent="team-b/reviewer",reason="invalid"}`:      "1",
		`agentkourier_cma_agent_sessions_archived_total{agent="team-b/reviewer",reason="removed"}`: "1",
		`agentkourier_cma_sessions_archived_total{reason="removed"}`:                               "2",
	})
}
