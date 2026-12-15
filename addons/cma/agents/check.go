package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentkourier/agent-kourier/addons/cma/config"
)

// An agent that a ClaudeManagedAgent references is made and edited outside the add-on, so what it may do is not in the
// object, as it is for one that defines its agent. The leader reads it in the workspace and holds it to the operator's
// allowlist before it serves it, and again every Resync:
//
//   - What is kept is what was read, not a verdict: each pass of the loop decides from the allowlist as it is then
//     (references.check), so that a change of it applies with no read.
//   - One read is made for an ID, whatever number of objects reference it, and only for an object that is served, or
//     that would be if its agent were allowed: one for which there is a place (selection.reads). One refused for what
//     was read takes no place, and is read again too, so that a change of the agent lets it in (selection.again): of
//     those, the leader reads no more than MaxAgents every Resync, the least recently read first. So what it goes by may
//     be older than Resync: when the allowlist then lets the agent in, it is read again before it is served
//     (finding.stale).
//   - Each read is a goroutine of its own, at most checksAtOnce of them call the workspace together, and each is cut at
//     workspaceTimeout, so the loop waits for none.
//   - A read that fails says nothing of the agent: what was last read counts, however old, and the read is tried again
//     after writeBackoff, then twice as long each time, up to writeBackoffCap. An agent never read is not served, and
//     the sessions it may have are kept (refusal.held).
//   - A single 404 of the API (notFoundType) is not taken for an agent that is gone, since letting go of its sessions
//     cannot be undone: a second one, SweepGap later or more with no answer in between that has the agent, is. An agent
//     that is archived says so in its answer, and is gone at once.
//   - A reading that no object goes by is forgotten once it is Resync old, or, while the reads of it fail, once no
//     object has gone by it for Resync: so no object is served on one that had gone stale while nothing read it again.
//
// A standby reads nothing, and takes a referenced agent for one that passes. It serves no request itself, and a lead
// starts with no reading: the takeover waits for those it needs (Manager.Restore).

// checksAtOnce is how many referenced agents the leader reads at one time, at most.
const checksAtOnce = 10

// notFoundType is the API's error type of a 404 that says that the workspace does not hold the agent. Any other 404 is
// not the API's answer, but that of a proxy in front of it, or of a path that is not the API's.
const notFoundType = "not_found_error"

// checker reads the agents that the ClaudeManagedAgents reference, for one lead.
type checker struct {
	ctx     context.Context // the lead's: its end stops every read
	ws      Workspace
	t       Timings
	log     *slog.Logger
	spawn   func(func()) // runs a read on a goroutine that the Manager's Close waits for
	changed func()       // told of each read that ends
	slots   chan struct{}
	most    int // how many refused agents are read again every Resync, at most

	mu       sync.Mutex
	readings map[string]*reading // by agent ID
}

// finding is what the reads of an agent have come to.
type finding struct {
	agent *AgentDetail // as last read; nil before a read that had it, and once it is gone. It does not change.
	// missing is set once the workspace has answered that it does not hold the agent, until it answers otherwise; gone
	// once that is believed.
	missing, gone bool
	// stale is set when agent was read Resync ago or more while no object was served on it: it is read again before one is.
	stale bool
	tried bool // a read has ended, well or not
}

// reading is what the checker keeps of one agent.
type reading struct {
	finding
	wanted   bool      // an object needs it to be served (selection.reads)
	refused  bool      // an object is refused for it, and none needs it (selection.again)
	left     time.Time // when neither was first so, while neither is
	calling  bool      // a read of it runs, or waits for a slot
	started  time.Time // when the last read of it was started
	at       time.Time // when the last read that answered began
	next     time.Time // when it is read again
	since    time.Time // when the first answer of the run that it does not exist came; zero when the last one had the agent
	failures int       // reads that failed in a row
}

// newChecker is the checker of the lead whose context is lead. Its reads end with the lead, or with the Manager.
func (m *Manager) newChecker(lead context.Context) *checker {
	ctx, cancel := context.WithCancel(lead)
	stop := context.AfterFunc(m.ctx, cancel) //nolint:contextcheck // the reads end with whichever of the two contexts ends first
	// So that m.ctx, which outlives the lead, keeps nothing of it.
	context.AfterFunc(ctx, func() { stop() })
	return &checker{ctx: ctx, ws: m.opts.Workspace, t: m.opts.Timings, log: m.log, spawn: m.wg.Go, changed: m.nudge,
		slots: make(chan struct{}, checksAtOnce), most: m.opts.MaxAgents, readings: map[string]*reading{}}
}

// findings are what the reads have come to, by agent ID, for one pass of the loop, once the old readings that no object
// goes by are forgotten, and those that only refused objects go by are stale (finding.stale).
func (c *checker) findings() map[string]finding {
	now := c.t.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]finding, len(c.readings))
	for id, r := range c.readings {
		if !r.wanted && !r.refused && !r.calling && now.Sub(r.at) >= c.t.Resync && (r.failures == 0 || now.Sub(r.left) >= c.t.Resync) {
			delete(c.readings, id)
			continue
		}
		if !r.wanted && r.agent != nil && now.Sub(r.at) >= c.t.Resync {
			r.stale = true
		}
		out[id] = r.finding
	}
	return out
}

// want makes reads the agents that are read, and again the refused ones that are, and starts the reads that are due.
func (c *checker) want(reads, again map[string]bool) {
	now := c.t.Now()
	c.mu.Lock()
	for id, r := range c.readings {
		needed := r.wanted || r.refused
		r.wanted, r.refused = reads[id], again[id] && !reads[id]
		if needed && !r.wanted && !r.refused {
			r.left = now
		}
	}
	for id := range reads {
		if c.readings[id] == nil {
			c.readings[id] = &reading{wanted: true}
		}
	}
	c.mu.Unlock()
	c.start()
}

// start starts the reads that are due, the least recent first, and of the refused agents no more than most within
// Resync. The loop alone calls it.
func (c *checker) start() {
	now := c.t.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	recent := func(r *reading) bool { return now.Sub(r.started) < c.t.Resync }
	refused := 0
	for _, r := range c.readings {
		if r.refused && recent(r) {
			refused++
		}
	}
	ids := slices.SortedFunc(maps.Keys(c.readings), func(a, b string) int {
		return cmp.Or(c.readings[a].started.Compare(c.readings[b].started), cmp.Compare(a, b))
	})
	for _, id := range ids {
		r := c.readings[id]
		if !r.wanted && !r.refused || r.calling || now.Before(r.next) {
			continue
		}
		if r.refused && !recent(r) {
			if refused >= c.most {
				continue
			}
			refused++
		}
		r.calling, r.started = true, now
		c.spawn(func() { c.read(id) })
	}
}

// read reads agent id once a slot is free, and records what came of it, unless the lead has ended.
func (c *checker) read(id string) {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-c.ctx.Done():
		return
	}
	began := c.t.Now()
	ctx, cancel := context.WithTimeout(c.ctx, workspaceTimeout)
	defer cancel()
	agent, err := c.ws.Get(ctx, id)
	if c.ctx.Err() != nil {
		return
	}
	c.record(id, began, agent, err)
	c.changed()
}

// record records the answer to a read of id that began at began.
func (c *checker) record(id string, began time.Time, agent AgentDetail, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.readings[id]
	r.calling, r.tried = false, true
	var wsErr *WorkspaceError
	switch {
	case err == nil:
		r.finding, r.at, r.next, r.since, r.failures = finding{agent: &agent, tried: true}, began, began.Add(c.t.Resync), time.Time{}, 0
	case errors.As(err, &wsErr) && wsErr.Status == http.StatusNotFound && wsErr.Type == notFoundType:
		r.failures, r.missing = 0, true
		if r.since.IsZero() {
			r.since = began
		}
		if began.Sub(r.since) < c.t.SweepGap {
			r.next = r.since.Add(c.t.SweepGap)
			return
		}
		r.finding, r.at, r.next = finding{missing: true, gone: true, tried: true}, began, began.Add(c.t.Resync)
	default:
		r.failures++
		r.next = c.t.Now().Add(doubling(writeBackoff, writeBackoffCap, r.failures))
		if r.failures == 1 {
			c.log.Warn("read an agent that a ClaudeManagedAgent references; what was last read of it counts until a read succeeds, "+
				"it is read again with a growing wait, and this is said once until then", "id", id, "error", err)
		}
	}
}

// pending reports whether an agent that the last selection needs has not been read once in this lead, well or not.
func (c *checker) pending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.readings {
		if r.wanted && !r.tried {
			return true
		}
	}
	return false
}

// The messages of a referenced agent that is not served for what the workspace says of it, or has not said yet: each is
// put after the field and the object it names.
const (
	checkingText = "and the add-on is checking its agent, which it has not read in the workspace yet; it keeps trying"
	staleText    = "and the add-on is checking its agent, which it has to read in the workspace again first; it keeps trying"
	noAgentText  = "whose agent does not exist in the workspace"
	archivedText = "whose agent is archived in the workspace"
)

// boundsText is the message of a referenced agent that the allowlist does not let its namespace use, with each reason.
// None quotes the agent's ID, its model, a host, or the namespace it was made for.
const (
	boundsText = "The operator's allowlist does not let this namespace use the agent of the object named by spec.agentRef: %s."

	modelBound   = "its model is not in agentReferences.models"
	hostBound    = "the host of one of its MCP servers is not in agentReferences.mcpServerHosts"
	unknownBound = "one of its MCP servers is of a type, or has a URL, that the add-on does not recognize"
	multiBound   = "it is multiagent, and its ID is not in agentIds"
	ownerBound   = "the add-on made it for another namespace, and its ID is not in agentIds"
	singleBound  = "it is the add-on's single agent, and its ID is not in agentIds"
)

// check holds agent id, which the object named name gives to a resource of namespace, to the operator's bounds, by what
// was last read of it. It returns nil when the agent may be served. An ID listed in the namespace's agentIds lets it use
// an agent that is multiagent, was made for another namespace or is the single agent; its model and its MCP servers
// must be allowed all the same. reads is whether it takes a read of the agent to tell.
func (r references) check(id, name, namespace string, allow config.Entries) (reads bool, refused *refusal) {
	ns, _ := allow.Namespace(namespace)
	listed := ns.AllowsAgent(id)
	if id == r.single && !listed {
		return false, &refusal{reason: ReasonIDNotAllowed, message: fmt.Sprintf(boundsText, singleBound)}
	}
	if !r.checks {
		return false, nil
	}
	not := func(held bool, why string) *refusal {
		return &refusal{reason: ReasonReferenceNotReady, held: held, waits: held,
			message: fmt.Sprintf("spec.agentRef names the %s %s, %s.", r.agents.kind.name, name, why)}
	}
	f := r.findings[id]
	a := f.agent
	switch {
	case a == nil && f.missing:
		return true, not(!f.gone, noAgentText)
	case a == nil:
		return true, not(true, checkingText)
	case a.Archived:
		return true, not(false, archivedText)
	}
	var why []string
	if !ns.AllowsReferenceModel(a.Model) {
		why = append(why, modelBound)
	}
	if slices.ContainsFunc(a.MCPHosts, func(host string) bool { return !ns.AllowsReferenceMCPHost(host) }) {
		why = append(why, hostBound)
	}
	if a.UnknownMCP {
		why = append(why, unknownBound)
	}
	if a.Multiagent && !listed {
		why = append(why, multiBound)
	}
	if owner, _, _ := strings.Cut(a.Owner, "/"); a.Owner != "" && owner != namespace && !listed {
		why = append(why, ownerBound)
	}
	switch {
	case len(why) == 0 && f.stale:
		return true, not(true, staleText)
	case len(why) == 0:
		return true, nil
	}
	return true, &refusal{reason: ReasonIDNotAllowed, message: fmt.Sprintf(boundsText, strings.Join(why, "; "))}
}

// digest writes to w what check reads of f, the finding of agent id.
func (f finding) digest(w io.Writer, id string) {
	_, _ = fmt.Fprintf(w, "read %s %t %t %t\n", id, f.missing, f.gone, f.stale)
	if a := f.agent; a != nil {
		_, _ = fmt.Fprintf(w, "agent %t %q %q %t %t %q\n", a.Archived, a.Model, a.MCPHosts, a.UnknownMCP, a.Multiagent, a.Owner)
	}
}
