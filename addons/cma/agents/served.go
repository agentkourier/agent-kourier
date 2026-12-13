package agents

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/addons/cma/config"
)

// The reasons of a ClaudeManagedAgent's Accepted condition when it is False, and the states of the agents gauge they
// map to. An agent is refused for the first of them that it meets, in this order.
const (
	// ReasonInvalidSpec: the object fails Default and Validate, or does not decode.
	ReasonInvalidSpec = "InvalidSpec"
	// ReasonIDNotAllowed: the operator's allowlist does not name the namespace, or does not let it name an ID the spec
	// names, or, for an agent the spec defines, does not let it define agents, or use the model or an MCP server host
	// the definition names, or, for one that references, does not let it reference agents, or the Environment it names in
	// another namespace.
	ReasonIDNotAllowed = "IDNotAllowed"
	// ReasonIDClaimed: the object that spec.agentRef or spec.environmentRef names carries an ID that is not the
	// namespace's: another namespace holds it, or it is a tie (claims.go).
	ReasonIDClaimed = "IDClaimed"
	// ReasonReferenceNotReady: spec.agentRef or spec.environmentRef gives no ID to serve: the provider's kind, or the
	// object, is not there or cannot be read, or the object carries no ID yet, or has never been Ready with it.
	ReasonReferenceNotReady = "ReferenceNotReady"
	// ReasonAgentLimitReached: the agents already served, then the oldest, hold every place CMA_MAX_AGENTS gives.
	ReasonAgentLimitReached = "AgentLimitReached"
)

// maxMessage is the most bytes of a condition's message; a longer one is cut at a rune boundary and marked.
const maxMessage = 1024

// ellipsis marks a message that was cut.
const ellipsis = "…"

// Agent is a ClaudeManagedAgent as the add-on serves it: decoded, valid, allowed and within the cap.
type Agent struct {
	// Namespace and Name are the object's: the agent's path is /a2a/agents/<Namespace>/<Name>.
	Namespace, Name string
	// UID is the object's: an object deleted and made again under the name is another agent.
	UID types.UID
	// Generation is the object's metadata.generation.
	Generation int64
	// AgentID and EnvironmentID are the CMA agent each new session runs, and the environment it runs in: the spec's, or
	// those its references resolve to now (references.resolve). For an agent the spec defines, AgentID is the agent the
	// leader made for it (define.go), and empty until there is one.
	AgentID, EnvironmentID string
	// Referenced is whether AgentID is the one that spec.agentRef resolved to.
	Referenced bool
	// Definition is the agent the spec defines (spec.agent), with its name defaulted and its Owner tag set; nil for an
	// agent the spec names or references. It shares nothing with the object it was read from.
	Definition *Definition
	// VaultIDs are the vaults each new session is created with, in order.
	VaultIDs []string
	// Digests are the caller token digests, sorted.
	Digests []string
	// Limits bound each turn of the agent's sessions (spec.turnLimits).
	Limits TurnLimits
}

// TurnLimits bound each turn of an agent's sessions, as spec.turnLimits sets them: a zero field bounds nothing. It is
// comparable, so that a change of either is seen.
type TurnLimits struct {
	// MaxListCostCents is the most one turn may spend, in US cents at list price.
	MaxListCostCents int64
	// Timeout is how long one turn may run.
	Timeout time.Duration
}

// Key is the agent's namespace and name, "<namespace>/<name>".
func (a Agent) Key() string { return a.Namespace + "/" + a.Name }

// verdict is what the served set made of one ClaudeManagedAgent.
type verdict struct {
	namespace, name string
	uid             types.UID
	generation      int64
	created         time.Time
	agent           *Agent // nil when the object is not valid
	// reason is "" for an agent served, else the Accepted condition's reason, with message.
	reason, message string
	// held and waits are the refusal's of a reference (refusal), and held is set too for an object past the limit while
	// one before it is not read; placed is set for an object that waits and holds its place in the served set meanwhile.
	held, waits, placed bool
	// read is the ID of the agent it references, when the leader reads that agent to tell whether it may be served; ""
	// otherwise.
	read string
}

func (v verdict) key() string { return v.namespace + "/" + v.name }

// selection is the served set: the agents served, by key, the verdict of every object, and the IDs of the referenced
// agents that the leader reads in the workspace.
type selection struct {
	served   map[string]Agent
	verdicts map[string]verdict
	// reads are the agents that the objects need read to be served, and again those whose agent was read, and refused.
	reads, again map[string]bool
	// mayKeep is references.mayKeep, by the references and the allowlist the selection was made with.
	mayKeep func(Agent) bool
}

// selectServed decides which of objs, the ClaudeManagedAgents of the cluster, are served: each must decode, pass Default
// and Validate (else InvalidSpec), name only IDs, and reference only objects, that allow lets its namespace name (else
// IDNotAllowed), and its references, if any, must resolve with refs (else IDClaimed or ReferenceNotReady). Of those,
// maxAgents in all with the single agent, which takes the first place when legacy is set, are served, and the rest are
// AgentLimitReached. An agent served keeps its place: holding are the agents served now, by key and uid, and each of
// them still accepted is served first; one whose references cannot be read now, or give an ID that is not Ready yet,
// keeps its place too, unserved. The places left go to the oldest by creationTimestamp (then namespace and name, as
// creationTimestamp has a resolution of a second). One object's refusal changes nothing for another. An
// object being deleted is left out, as if it were gone: it has no verdict, and no status is written to it.
//
// The referenced agents to read are those of the objects that hold a place, and, for the places left after them, those
// of the oldest objects whose agent is not read yet: so there are never more than places, and an object past them whose
// agent is not read is AgentLimitReached, and held still while one before it is not read, whose place it may get or have
// had. An agent that was read and is refused takes no place, and is apart (again).
func selectServed(objs []*unstructured.Unstructured, allow config.Entries, refs references, legacy bool, maxAgents int, holding map[string]types.UID) selection {
	sel := selection{served: map[string]Agent{}, verdicts: make(map[string]verdict, len(objs)),
		reads: map[string]bool{}, again: map[string]bool{}, mayKeep: func(a Agent) bool { return refs.mayKeep(a, allow) }}
	held := func(v verdict) bool { uid, ok := holding[v.key()]; return ok && uid == v.uid }
	places := maxAgents
	if legacy {
		places--
	}
	var accepted, unread []verdict // unread: accepted, but for their agent, which is not read yet
	for _, obj := range objs {
		if obj.GetDeletionTimestamp() != nil {
			continue
		}
		v := decide(obj, allow, refs)
		if v.reason == "" {
			accepted = append(accepted, v)
			continue
		}
		switch {
		case v.waits && held(v):
			v.placed = true
			places--
			if v.read != "" {
				sel.reads[v.read] = true
			}
		case v.read != "" && v.held:
			unread = append(unread, v)
		case v.read != "":
			sel.again[v.read] = true
		}
		sel.verdicts[v.key()] = v
	}
	order := func(a, b verdict) int {
		return cmp.Or(compareBool(held(b), held(a)), a.created.Compare(b.created), cmp.Compare(a.namespace, b.namespace),
			cmp.Compare(a.name, b.name))
	}
	slices.SortStableFunc(accepted, order)
	slices.SortStableFunc(unread, order)
	past := func(v verdict) {
		v.agent, v.waits = nil, false
		v.reason = ReasonAgentLimitReached
		v.message = fmt.Sprintf("The add-on serves at most %d agents, the single agent included, and the agents already served, then the oldest, hold every place.", maxAgents)
		sel.verdicts[v.key()] = v
	}
	for i, v := range accepted {
		if i >= places {
			past(v)
			continue
		}
		sel.served[v.key()], sel.verdicts[v.key()] = *v.agent, v
		if v.read != "" {
			sel.reads[v.read] = true
		}
	}
	left := places - len(sel.served)
	for i, v := range unread {
		if i >= left {
			v.held = left > 0
			past(v)
			continue
		}
		sel.reads[v.read] = true
	}
	return sel
}

// compareBool orders false before true.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// decide decodes obj, checks it against allow, resolves its references with refs, and checks the agent it references, once
// nothing else is in the way, alone. The allowlist comes first, so that a namespace it does not let reference an object
// learns nothing of that object.
func decide(obj *unstructured.Unstructured, allow config.Entries, refs references) verdict {
	v := verdict{namespace: obj.GetNamespace(), name: obj.GetName(), uid: obj.GetUID(), generation: obj.GetGeneration(),
		created: obj.GetCreationTimestamp().Time}
	var cma v1alpha1.ClaudeManagedAgent
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &cma); err != nil {
		// The converter's error quotes the value, so it is not shown.
		v.reason, v.message = ReasonInvalidSpec, "The object does not decode as a ClaudeManagedAgent: a field holds a value of the wrong type."
		return v
	}
	cma.Default()
	if err := cma.Validate(); err != nil {
		v.reason, v.message = ReasonInvalidSpec, problemText(err)
		return v
	}
	if text := notAllowed(cma, allow); text != "" {
		v.reason, v.message = ReasonIDNotAllowed, text
		return v
	}
	agentID, environmentID, refused := refs.resolve(cma, allow)
	if ref := cma.Spec.AgentRef; ref != nil && refused == nil {
		var reads bool
		if reads, refused = refs.check(agentID, ref.Name, v.namespace, allow); reads {
			v.read = agentID
		}
	}
	if refused != nil {
		v.reason, v.message, v.held, v.waits = refused.reason, refused.message, refused.held, refused.waits
		return v
	}
	digests := slices.Clone(cma.Spec.CallerTokenDigests)
	slices.Sort(digests)
	v.agent = &Agent{Namespace: v.namespace, Name: v.name, UID: v.uid, Generation: v.generation, AgentID: agentID,
		Referenced: cma.Spec.AgentRef != nil, EnvironmentID: environmentID, VaultIDs: slices.Clone(cma.Spec.VaultIDs),
		Digests: digests, Limits: turnLimitsOf(cma.Spec.TurnLimits)}
	if d := cma.Spec.Agent; d != nil {
		v.agent.Definition = definitionOf(v.namespace, v.name, v.uid, d)
	}
	return v
}

// turnLimitsOf is a valid spec.turnLimits as the add-on applies it.
func turnLimitsOf(l *v1alpha1.TurnLimits) TurnLimits {
	cents, _ := l.MaxListCostCents()
	return TurnLimits{MaxListCostCents: cents, Timeout: l.TimeoutDuration()}
}

// notAllowed names each field of a's spec that the allowlist does not let a's namespace name, or says that it does not
// name the namespace; "" when everything is allowed. An agent the spec names needs its agentId listed; one the spec
// defines needs the namespace's agentDefinitions, with its model and the host of each MCP server's URL listed there; one
// it references needs the namespace's agentReferences. An environment the spec names needs its environmentId listed, and
// one it references in another namespace its namespace and name listed in environmentRefs; the IDs that references resolve
// to are references.resolve's to check, and the agent behind one is references.check's. The vaults are checked as the
// agentId is. It names fields, never a value.
func notAllowed(a v1alpha1.ClaudeManagedAgent, allow config.Entries) string {
	ns, ok := allow.Namespace(a.Namespace)
	if !ok {
		return "The operator's allowlist does not name this namespace."
	}
	var clauses, models, hosts, ids, refs []string
	switch d := a.Spec.Agent; {
	case a.Spec.AgentRef != nil:
		if !ns.AllowsReferences() {
			clauses = append(clauses, "use agent references (spec.agentRef)")
		}
	case d == nil:
		if !ns.AllowsAgent(a.Spec.AgentID) {
			ids = append(ids, "spec.agentId")
		}
	case !ns.AllowsDefinition():
		clauses = append(clauses, "define agents (spec.agent)")
	default:
		if d.Model == nil || !ns.AllowsModel(d.Model.ID) {
			models = append(models, "spec.agent.model.id")
		}
		for i, srv := range d.MCPServers {
			if u, err := url.Parse(srv.URL); err != nil || !ns.AllowsMCPHost(u.Hostname()) {
				hosts = append(hosts, fmt.Sprintf("spec.agent.mcpServers[%d].url", i))
			}
		}
	}
	switch ref := a.Spec.EnvironmentRef; {
	case ref != nil:
		if other := ref.Namespace != "" && ref.Namespace != a.Namespace; other && !ns.AllowsEnvironmentRef(ref.Namespace, ref.Name) {
			refs = append(refs, "spec.environmentRef")
		}
	case !ns.AllowsEnvironment(a.Spec.EnvironmentID):
		ids = append(ids, "spec.environmentId")
	}
	for i, id := range a.Spec.VaultIDs {
		if !ns.AllowsVault(id) {
			ids = append(ids, fmt.Sprintf("spec.vaultIds[%d]", i))
		}
	}
	for _, c := range []struct {
		what   string
		fields []string
	}{{"use the model in ", models}, {"use the host of ", hosts}, {"reference the object named by ", refs}, {"name the ID in ", ids}} {
		if len(c.fields) > 0 {
			clauses = append(clauses, c.what+strings.Join(c.fields, ", "))
		}
	}
	if len(clauses) == 0 {
		return ""
	}
	return "The operator's allowlist does not let this namespace " + strings.Join(clauses, "; ") + "."
}

// problemText is the text of Validate's error: its problems, each naming a field, one after another.
func problemText(err error) string {
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		return err.Error() + "."
	}
	parts := make([]string, 0, len(joined.Unwrap()))
	for _, p := range joined.Unwrap() {
		parts = append(parts, p.Error())
	}
	return strings.Join(parts, "; ") + "."
}

// cut is s cut to maxMessage bytes at a rune boundary, marked with ellipsis where it was cut.
func cut(s string) string {
	if len(s) <= maxMessage {
		return s
	}
	end := maxMessage - len(ellipsis)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + ellipsis
}
