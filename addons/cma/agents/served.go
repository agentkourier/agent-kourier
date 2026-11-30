package agents

import (
	"cmp"
	"errors"
	"fmt"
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
	// ReasonInvalidSpec: the object fails Default and Validate, or does not decode, or defines its agent (spec.agent),
	// which the add-on does not serve yet.
	ReasonInvalidSpec = "InvalidSpec"
	// ReasonIDNotAllowed: the operator's allowlist does not name the namespace, or does not let it name an ID the spec
	// names.
	ReasonIDNotAllowed = "IDNotAllowed"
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
	// AgentID and EnvironmentID are the CMA agent each new session runs, and the environment it runs in.
	AgentID, EnvironmentID string
	// VaultIDs are the vaults each new session is created with, in order.
	VaultIDs []string
	// Digests are the caller token digests, sorted.
	Digests []string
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
}

func (v verdict) key() string { return v.namespace + "/" + v.name }

// selection is the served set: the agents served, by key, and the verdict of every object.
type selection struct {
	served   map[string]Agent
	verdicts map[string]verdict
}

// selectServed decides which of objs, the ClaudeManagedAgents of the cluster, are served: each must decode, pass Default
// and Validate (else InvalidSpec), and name only IDs that allow lets its namespace name (else IDNotAllowed). Of those,
// maxAgents in all with the single agent, which takes the first place when legacy is set, are served, and the rest are
// AgentLimitReached. An agent served keeps its place: holding are the agents served now, by key and uid, and each of
// them still accepted is served first. The places left go to the oldest by creationTimestamp (then namespace and name,
// as creationTimestamp has a resolution of a second). One object's refusal changes nothing for another. An object being
// deleted is left out, as if it were gone: it has no verdict, and no status is written to it.
func selectServed(objs []*unstructured.Unstructured, allow config.Entries, legacy bool, maxAgents int, holding map[string]types.UID) selection {
	sel := selection{served: map[string]Agent{}, verdicts: make(map[string]verdict, len(objs))}
	var accepted []verdict
	for _, obj := range objs {
		if obj.GetDeletionTimestamp() != nil {
			continue
		}
		v := decide(obj, allow)
		if v.reason == "" {
			accepted = append(accepted, v)
			continue
		}
		sel.verdicts[v.key()] = v
	}
	held := func(v verdict) bool { uid, ok := holding[v.key()]; return ok && uid == v.uid }
	slices.SortStableFunc(accepted, func(a, b verdict) int {
		return cmp.Or(compareBool(held(b), held(a)), a.created.Compare(b.created), cmp.Compare(a.namespace, b.namespace),
			cmp.Compare(a.name, b.name))
	})
	places := maxAgents
	if legacy {
		places--
	}
	for i, v := range accepted {
		if i >= places {
			v.agent = nil
			v.reason = ReasonAgentLimitReached
			v.message = fmt.Sprintf("The add-on serves at most %d agents, the single agent included, and the agents already served, then the oldest, hold every place.", maxAgents)
		} else {
			sel.served[v.key()] = *v.agent
		}
		sel.verdicts[v.key()] = v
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

// decide decodes obj and checks it against allow, alone.
func decide(obj *unstructured.Unstructured, allow config.Entries) verdict {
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
	// The add-on does not make the agents that resources define yet: one is refused, so that none is served on an
	// empty agent ID.
	if cma.Spec.Agent != nil {
		v.reason, v.message = ReasonInvalidSpec, problemText(errors.New("spec.agent: defined agents are not served yet"))
		return v
	}
	if text := notAllowed(cma, allow); text != "" {
		v.reason, v.message = ReasonIDNotAllowed, text
		return v
	}
	digests := slices.Clone(cma.Spec.CallerTokenDigests)
	slices.Sort(digests)
	v.agent = &Agent{Namespace: v.namespace, Name: v.name, UID: v.uid, Generation: v.generation, AgentID: cma.Spec.AgentID,
		EnvironmentID: cma.Spec.EnvironmentID, VaultIDs: slices.Clone(cma.Spec.VaultIDs), Digests: digests}
	return v
}

// notAllowed names each field of a's spec that the allowlist does not let a's namespace name, or says that it does not
// name the namespace; "" when every ID is allowed. It names fields, never an ID.
func notAllowed(a v1alpha1.ClaudeManagedAgent, allow config.Entries) string {
	ns, ok := allow.Namespace(a.Namespace)
	if !ok {
		return "The operator's allowlist does not name this namespace."
	}
	var fields []string
	if !ns.AllowsAgent(a.Spec.AgentID) {
		fields = append(fields, "spec.agentId")
	}
	if !ns.AllowsEnvironment(a.Spec.EnvironmentID) {
		fields = append(fields, "spec.environmentId")
	}
	for i, id := range a.Spec.VaultIDs {
		if !ns.AllowsVault(id) {
			fields = append(fields, fmt.Sprintf("spec.vaultIds[%d]", i))
		}
	}
	if len(fields) == 0 {
		return ""
	}
	return "The operator's allowlist does not let this namespace name the ID in " + strings.Join(fields, ", ") + "."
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
