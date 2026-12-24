package adapter

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// turnTimeout is a turn that waited ToolResultTimeout for a sandbox tool's result, or for the session to resume after an
// ignored requires_action idle that came straight after that result; turnTimeLimitReached is a turn that ran past its
// agent's time limit; and turnBudgetReached is a turn whose session reached its budget, its agent's spend limit. All
// three are outcomes of agentkourier_cma_turns_total that only this adapter has, and fail the turn's span.
const (
	turnTimeout          telemetry.TurnOutcome = "timeout"
	turnTimeLimitReached telemetry.TurnOutcome = "time_limit_reached"
	turnBudgetReached    telemetry.TurnOutcome = "budget_reached"
)

// TelemetrySpec names the adapter's telemetry: metrics agentkourier_cma_*, spans agentkourier.cma.* (a call to the
// Managed Agents API is agentkourier.cma.backend.<operation>), and the help of the metrics whose words are the
// adapter's.
func TelemetrySpec() telemetry.Spec {
	return telemetry.Spec{
		Name:            "cma",
		Calls:           "backend",
		TurnsHelp:       "Turns of a CMA session the adapter ran, by how they ended: completed, input_required (paused on a tool approval), failed, canceled, timeout (no session event for TOOL_RESULT_TIMEOUT while the turn waited on a sandbox tool's result, or on the session to resume after a requires_action idle that came straight after one), time_limit_reached (past the agent's turn time limit), budget_reached (the session reached its budget, the agent's turn spend limit) or interrupted (failed by the leader after a restart or a takeover).",
		OperationHelp:   "Duration of the adapter's calls to the Managed Agents API (create_session, stream (opening it), send, list_sessions, archive; get_session and update_session, which read and set a session's budget for turn limits; for the agents it defines, create_agent, update_agent, list_agents, archive_agent; and get_agent, which reads an agent that a ClaudeManagedAgent references), by outcome: success, cancelled, timeout, the HTTP status the API answered, or error.",
		AuthRefusedHelp: "A2A requests the caller check refused (401), by reason: missing (no token in the header) or invalid (not an accepted token, or an Authorization header that is not Bearer).",
		ErrorTurns:      []telemetry.TurnOutcome{turnTimeout, turnTimeLimitReached, turnBudgetReached},
	}
}

// ArchiveReason is why a session was archived or let go: the label of agentkourier_cma_sessions_archived_total.
type ArchiveReason string

// The reasons, a closed set.
const (
	// ArchiveIdle is a session archived after SESSION_IDLE_TTL without a turn.
	ArchiveIdle ArchiveReason = "idle"
	// ArchiveSuperseded is a context's extra session, or one on an agent or environment its owner no longer runs,
	// archived when the leader reconciled the store with CMA.
	ArchiveSuperseded ArchiveReason = "superseded"
	// ArchiveGone is a stored session that CMA no longer lists, forgotten when the leader reconciled.
	ArchiveGone ArchiveReason = "gone"
	// ArchiveRemoved is a session of an agent the adapter stopped serving (RemoveOwner), or no longer serves.
	ArchiveRemoved ArchiveReason = "removed"
	// ArchiveRetired is a session of an agent whose agent ID or environment changed (RetireOwner).
	ArchiveRetired ArchiveReason = "retired"
)

// archiveReasonsHelp names the reasons, for the help of both archive counters.
const archiveReasonsHelp = "idle (archived after SESSION_IDLE_TTL), superseded (a context's extra session, or one on an agent or environment its agent no longer runs, archived at reconciliation), gone (a stored session CMA no longer lists, forgotten at reconciliation), removed (a session of an agent the adapter stopped serving) or retired (a session of an agent whose agent or environment changed)."

// Metrics are the adapter's own metrics, beside the kit's: the sessions it let go of, the contexts that have a session,
// by agent (agentLabel) the turns, the uncapped turns, the sessions, the archives, the busy answers, the refused
// requests and the agents served, and the writes to the workspace's agents and the agents other installs left there. A
// nil *Metrics records nothing.
type Metrics struct {
	archived      *prometheus.CounterVec
	agentArchived *prometheus.CounterVec
	agentTurns    *prometheus.CounterVec
	agentBusy     *prometheus.CounterVec
	agentRefused  *prometheus.CounterVec
	agentWrites   *prometheus.CounterVec
	foreignAgents *prometheus.GaugeVec
	uncapped      *prometheus.CounterVec
}

// NewMetrics registers the adapter's own metrics in tel: agentkourier_cma_sessions_archived_total, and
// agentkourier_cma_sessions, a gauge that reads exec's map when it is scraped (Executor.Contexts: a standby's is none);
// and, by agent, agentkourier_cma_agent_turns_total, agentkourier_cma_agent_sessions_archived_total,
// agentkourier_cma_agent_busy_total, agentkourier_cma_agent_auth_refused_total, agentkourier_cma_agent_sessions (read
// from exec's map when scraped) and agentkourier_cma_agents, by state, read from states when scraped (agents.Manager.States),
// or, when states is nil, served alone, read from exec's owners, with every other state at zero; and
// agentkourier_cma_agent_writes_total, by op and outcome, and agentkourier_cma_foreign_agents, whose one state is
// orphaned; and agentkourier_cma_uncapped_turns_total, by agent.
func NewMetrics(tel *telemetry.Telemetry, exec *Executor, states func() map[string]int) (*Metrics, error) {
	m := &Metrics{
		archived: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "agentkourier_cma_sessions_archived_total",
			Help: "Sessions the adapter let go of, by reason: " + archiveReasonsHelp}, []string{"reason"}),
		agentArchived: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "agentkourier_cma_agent_sessions_archived_total",
			Help: "Sessions the adapter let go of, by agent (legacy, or a ClaudeManagedAgent's namespace/name) and reason: " + archiveReasonsHelp},
			[]string{"agent", "reason"}),
		agentTurns: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "agentkourier_cma_agent_turns_total",
			Help: "Turns of a CMA session the adapter ran, by agent (legacy, or a ClaudeManagedAgent's namespace/name) and by how they ended, as agentkourier_cma_turns_total counts them."},
			[]string{"agent", "outcome"}),
		agentBusy: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "agentkourier_cma_agent_busy_total",
			Help: "Messages answered busy (A2A -32004) because their agent already ran as many turns as it may at once, by agent (legacy, or a ClaudeManagedAgent's namespace/name)."},
			[]string{"agent"}),
		agentRefused: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "agentkourier_cma_agent_auth_refused_total",
			Help: "A2A requests an agent's caller check refused (401), by agent (legacy, or a ClaudeManagedAgent's namespace/name) and reason: missing (no token in the header) or invalid (not an accepted token, or an Authorization header that is not Bearer)."},
			[]string{"agent", "reason"}),
		agentWrites: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "agentkourier_cma_agent_writes_total",
			Help: "Writes of the leader to the workspace's agents, for the ClaudeManagedAgents that define theirs (spec.agent), by op (create, update or archive) and outcome: ok, refused (the workspace refused it with a 4xx other than 408, 409 and 429), or error (any other failure, or a definition the add-on could not send)."},
			[]string{"op", "outcome"}),
		uncapped: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "agentkourier_cma_uncapped_turns_total",
			Help: "Turns that ran with no spend ceiling although their agent has a turn spend limit (spec.turnLimits.maxListCost), because their session has no budget: one created before the limit was set, or whose budget was removed. Claude Managed Agents takes a budget only when a session is created. By agent (a ClaudeManagedAgent's namespace/name)."},
			[]string{"agent"}),
		foreignAgents: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "agentkourier_cma_foreign_agents",
			Help: "Agents of the workspace that carry the add-on's owner tag and another install's tag, as the leader's last listing found them, by state: orphaned (left by another cluster on the same workspace, or by this one before its ClaudeManagedAgent CRD was made again). The add-on never writes or archives them."},
			[]string{"state"}),
	}
	m.foreignAgents.WithLabelValues(foreignOrphaned).Set(0)
	gauge := prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "agentkourier_cma_sessions",
		Help: "A2A contexts that have a CMA session in this replica's map: the leader's are every context the store holds; a standby's are none."},
		func() float64 { return float64(exec.Contexts()) })
	for _, c := range []prometheus.Collector{m.archived, gauge, m.agentArchived, m.agentTurns, m.agentBusy, m.agentRefused,
		agentGauges{exec, states}, m.agentWrites, m.foreignAgents, m.uncapped} {
		if err := tel.Register(c); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// agentGauges are the gauges read when they are scraped: the executor's sessions by agent, and the agents by state.
type agentGauges struct {
	exec   *Executor
	states func() map[string]int // nil: the executor's owners, all served
}

// agentStates are the states of agentkourier_cma_agents, each reported, at zero too.
var agentStates = []string{agents.StateServed, agents.StatePending, agents.StateInvalidSpec, agents.StateIDNotAllowed,
	agents.StateIDClaimed, agents.StateReferenceNotReady, agents.StateAgentLimitReached}

var (
	agentSessionsDesc = prometheus.NewDesc("agentkourier_cma_agent_sessions",
		"A2A contexts that have a CMA session in this replica's map, by agent (legacy, or a ClaudeManagedAgent's namespace/name): the leader's are every context the store holds; a standby's are none.",
		[]string{"agent"}, nil)
	agentsDesc = prometheus.NewDesc("agentkourier_cma_agents",
		"Agents by state: served (the legacy agent, and each ClaudeManagedAgent this replica routes to), pending (a ClaudeManagedAgent accepted whose sessions the leader has not yet restored, or, for one that defines its agent, whose agent it has not yet made), and invalid_spec, id_not_allowed, id_claimed, reference_not_ready and agent_limit_reached (a ClaudeManagedAgent not accepted, for the reason its Accepted condition names).",
		[]string{"state"}, nil)
)

// Describe implements prometheus.Collector.
func (g agentGauges) Describe(ch chan<- *prometheus.Desc) {
	ch <- agentSessionsDesc
	ch <- agentsDesc
}

// Collect implements prometheus.Collector.
func (g agentGauges) Collect(ch chan<- prometheus.Metric) {
	for agent, n := range g.exec.agentContexts() {
		ch <- prometheus.MustNewConstMetric(agentSessionsDesc, prometheus.GaugeValue, float64(n), agent)
	}
	counts := map[string]int{agents.StateServed: g.exec.servedCount()}
	if g.states != nil {
		counts = g.states()
	}
	for _, state := range agentStates {
		ch <- prometheus.MustNewConstMetric(agentsDesc, prometheus.GaugeValue, float64(counts[state]), state)
	}
}

// SessionArchived counts a session of owner let go of.
func (m *Metrics) SessionArchived(owner string, reason ArchiveReason) {
	if m != nil {
		m.archived.WithLabelValues(string(reason)).Inc()
		m.agentArchived.WithLabelValues(agentLabel(owner), string(reason)).Inc()
	}
}

// Turn counts a turn of owner under its outcome. The kit counts it too, in agentkourier_cma_turns_total.
func (m *Metrics) Turn(owner string, outcome telemetry.TurnOutcome) {
	if m != nil {
		m.agentTurns.WithLabelValues(agentLabel(owner), string(outcome)).Inc()
	}
}

// UncappedTurn counts a turn of owner that runs with no spend ceiling although owner has a spend limit.
func (m *Metrics) UncappedTurn(owner string) {
	if m != nil {
		m.uncapped.WithLabelValues(agentLabel(owner)).Inc()
	}
}

// Busy counts a message of owner answered busy.
func (m *Metrics) Busy(owner string) {
	if m != nil {
		m.agentBusy.WithLabelValues(agentLabel(owner)).Inc()
	}
}

// ForgetAgent drops owner's series by agent (its turns, uncapped turns, busy answers, refused requests and archives), once it is
// removed, so that the agents that come and go do not grow the scrape for good. The totals not by agent keep their
// counts. An archive counted after it, of a session a turn of the removed agent still held, starts the series anew.
func (m *Metrics) ForgetAgent(owner string) {
	if m != nil {
		label := prometheus.Labels{"agent": agentLabel(owner)}
		for _, vec := range []*prometheus.CounterVec{m.agentArchived, m.agentTurns, m.agentBusy, m.agentRefused, m.uncapped} {
			vec.DeletePartialMatch(label)
		}
	}
}

// AuthRefused counts a request to owner's endpoint its caller check refused, for reason; the kit counts it too, in
// agentkourier_cma_auth_refused_total. It is the auth.Check Refused of an agent's endpoint.
func (m *Metrics) AuthRefused(owner string, reason auth.Reason) {
	if m != nil {
		m.agentRefused.WithLabelValues(agentLabel(owner), string(reason)).Inc()
	}
}

// foreignOrphaned is the one state of agentkourier_cma_foreign_agents.
const foreignOrphaned = "orphaned"

// AgentWrite counts a write to the workspace's agents: op is agents.WriteCreate, WriteUpdate or WriteArchive, and
// outcome agents.OutcomeOK, OutcomeRefused or OutcomeError. It is agents.Options' Wrote.
func (m *Metrics) AgentWrite(op, outcome string) {
	if m != nil {
		m.agentWrites.WithLabelValues(op, outcome).Inc()
	}
}

// ForeignAgents sets the count of the workspace's agents that carry an owner tag and another install's. It is
// agents.Options' Foreign.
func (m *Metrics) ForeignAgents(n int) {
	if m != nil {
		m.foreignAgents.WithLabelValues(foreignOrphaned).Set(float64(n))
	}
}
