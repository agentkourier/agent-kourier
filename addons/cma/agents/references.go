package agents

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/addons/cma/config"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
)

// references is what one pass of the loop resolves the references of the ClaudeManagedAgents with: the provider's
// objects, and the claims of their IDs.
type references struct {
	agents, environments kindView
	held                 map[claimKey]store.Claim
	ties                 map[claimKey]bool
	// current is whether held and ties are as the store and the objects say now (registry.current).
	current bool
	// single is the ID of the add-on's single agent; "" when there is none.
	single string
	// checks is set on the leader, which serves a referenced agent only by what it has read of it in the workspace:
	// findings, by agent ID (check.go).
	checks   bool
	findings map[string]finding
}

func (r references) views() []kindView { return []kindView{r.agents, r.environments} }

// refusal is why an object's references resolve to no IDs it may be served on.
type refusal struct {
	reason, message string
	// held is set when nothing but what the add-on could not read is in the way: a kind it has not read, the claims, or
	// the agent in the workspace. The object may have been served until now, so the sessions it has are kept, at a
	// takeover (Manager.takeOver) as in a lead (Manager.apply).
	held bool
	// waits is set when nothing is in the way but that, or an ID that the object named has not been Ready with yet, as
	// while Crossplane replaces what it stands for: the object keeps the place it holds at the cap.
	waits bool
}

// The messages of a reference that does not resolve: each is put after the field and the object it names. None quotes an
// ID, or names the namespace that holds one.
const (
	absentText   = "and the provider's kinds are not installed: the cluster has no CustomResourceDefinition %s"
	deniedText   = "and the API server denies the add-on the right to read the provider's kinds"
	unservedText = "and the API server does not serve the provider's kinds at the version the add-on reads, " + providerVersion
	unreadText   = "which the add-on has not read yet; it keeps trying"
	missingText  = "which does not exist"
	deletingText = "which is being deleted"
	noIDText     = "whose external name is not an %s yet"
	// unclaimedText: the namespace holds the ID once the object is Ready with it.
	unclaimedText = "which has not been Ready with the ID it has now"
	uncheckedText = "and the add-on cannot read which namespace holds its ID; it keeps trying"

	claimedText = "This namespace does not hold the ID of the object named by %s: another namespace does, " +
		"or several carry it and the add-on cannot tell which was the first. " +
		"The operator can let this namespace use the ID by listing it in the allowlist."
)

// lookup is a reference to resolve: the field that makes it, the object it names, and who may use its ID.
type lookup struct {
	view            kindView
	field           string
	own             string // the namespace of the object that references
	namespace, name string // of the object referenced
	// granted is set when the operator lets the namespace reference this very object, whatever its ID.
	granted bool
}

// found is what a lookup came to: the ID, or why there is none, and whether that is only for want of reading (held).
type found struct {
	id       string
	claimed  bool   // the ID is another namespace's, or a tie
	notReady string // why the object gives no ID
	held     bool
	waits    bool // held, or the object has not been Ready with the ID it has
}

// resolve are the IDs of the agent and the environment that a, whose namespace and spec allow lets in, is served on:
// those its spec names, or those its references resolve to; the agent's is "" for one that defines its agent. It
// returns a refusal instead when a reference does not resolve. An ID claimed by another comes before an object that is
// not ready, since waiting does not mend it.
func (r references) resolve(a v1alpha1.ClaudeManagedAgent, allow config.Entries) (agentID, environmentID string, refused *refusal) {
	ns, _ := allow.Namespace(a.Namespace)
	agentID, environmentID = a.Spec.AgentID, a.Spec.EnvironmentID
	var claimed, notReady []string
	held, waits := true, true
	take := func(q lookup) string {
		f := r.find(q, allow)
		switch {
		case f.claimed:
			claimed = append(claimed, q.field)
		case f.notReady != "":
			notReady = append(notReady, f.notReady)
		default:
			return f.id
		}
		held, waits = held && f.held, waits && f.waits
		return ""
	}
	if ref := a.Spec.AgentRef; ref != nil {
		agentID = take(lookup{view: r.agents, field: "spec.agentRef", own: a.Namespace, namespace: a.Namespace, name: ref.Name})
	}
	if ref := a.Spec.EnvironmentRef; ref != nil {
		namespace := cmp.Or(ref.Namespace, a.Namespace)
		environmentID = take(lookup{view: r.environments, field: "spec.environmentRef", own: a.Namespace, namespace: namespace, name: ref.Name,
			granted: namespace != a.Namespace && ns.AllowsEnvironmentRef(namespace, ref.Name)})
	}
	switch {
	case len(claimed) > 0:
		refused = &refusal{reason: ReasonIDClaimed, message: fmt.Sprintf(claimedText, strings.Join(claimed, ", ")), held: held, waits: waits}
	case len(notReady) > 0:
		refused = &refusal{reason: ReasonReferenceNotReady, message: strings.Join(notReady, ". ") + ".", held: held, waits: waits}
	}
	return agentID, environmentID, refused
}

// find resolves q. The operator comes first: an ID it lists for the namespace, or an object it lets the namespace
// reference, needs no claim, and an ID it lists for others alone is theirs, whatever the claims say. Otherwise the ID is
// the namespace's while the namespace claims it, whether or not the object is Ready now.
func (r references) find(q lookup, allow config.Entries) found {
	v := q.view
	ns, _ := allow.Namespace(q.own)
	at := fmt.Sprintf("%s names the %s %s", q.field, v.kind.name, q.name)
	if q.namespace != q.own {
		at += " in the namespace " + q.namespace
	}
	not := func(held bool, why string) found { return found{notReady: at + ", " + why, held: held, waits: held} }
	switch v.state {
	case kindAbsent:
		return not(false, fmt.Sprintf(absentText, v.kind.crd()))
	case kindDenied:
		return not(true, deniedText)
	case kindUnserved:
		return not(true, unservedText)
	case kindUnknown, kindUnanswered, kindSyncing:
		return not(true, unreadText)
	case kindRead:
	}
	obj, ok := v.objects[q.namespace+"/"+q.name]
	switch {
	case !ok:
		return not(false, missingText)
	case obj.deleting:
		return not(false, deletingText)
	case obj.id == "":
		return not(false, fmt.Sprintf(noIDText, v.kind.what))
	case q.granted || v.kind.allows(ns, obj.id):
		return found{id: obj.id}
	case v.kind.othersAlone(allow, q.own, obj.id):
		return found{claimed: true}
	}
	key := claimKey{v.kind.claim, obj.id}
	switch c, claimed := r.held[key]; {
	case claimed && c.Namespace == q.own:
		return found{id: obj.id}
	case claimed || r.ties[key]:
		return found{claimed: true, held: !r.current, waits: !r.current}
	case !r.current:
		return not(true, uncheckedText)
	}
	unclaimed := not(false, unclaimedText)
	unclaimed.waits = true
	return unclaimed
}

// mayKeep reports whether allow still lets a's namespace use what a was last served on, so that a may keep its sessions
// and running turns while its references cannot be read (Manager.apply): each of its IDs is listed for the namespace, or
// claimed by it while the operator lets it reference its own objects of the kind, or an Environment's of another namespace
// that the operator lets it reference, whatever ID that Environment has now; the agent it defines, if any, is one it may
// define; and the agent it references, if any, is one that check allows, or cannot tell of.
func (r references) mayKeep(a Agent, allow config.Entries) bool {
	ns, _ := allow.Namespace(a.Namespace)
	claims := func(v kindView, id string) bool {
		c, held := r.held[claimKey{v.kind.claim, id}]
		return held && c.Namespace == a.Namespace && !v.kind.othersAlone(allow, a.Namespace, id)
	}
	environment := ns.AllowsEnvironment(a.EnvironmentID) || ns.AllowsOwnEnvironmentRefs() && claims(r.environments, a.EnvironmentID) ||
		ns.AllowsEnvironmentRef(a.EnvironmentRef.Namespace, a.EnvironmentRef.Name)
	agent := ns.AllowsAgent(a.AgentID) || ns.AllowsReferences() && claims(r.agents, a.AgentID)
	if d := a.Definition; d != nil {
		agent = ns.AllowsModel(d.Model.ID) && !slices.ContainsFunc(d.MCPServers, func(s MCPServer) bool {
			u, err := url.Parse(s.URL)
			return err != nil || !ns.AllowsMCPHost(u.Hostname())
		})
	}
	if a.Referenced && agent {
		_, refused := r.check(a.AgentID, "", a.Namespace, allow)
		agent = refused == nil || refused.held
	}
	return agent && environment && !slices.ContainsFunc(a.VaultIDs, func(id string) bool { return !ns.AllowsVault(id) })
}

// digest writes to w everything resolve and check read, so that a change of any of it moves the fingerprint.
func (r references) digest(w io.Writer) {
	for _, v := range r.views() {
		_, _ = fmt.Fprintf(w, "state %d\n", v.state)
		for _, key := range slices.Sorted(maps.Keys(v.objects)) {
			obj := v.objects[key]
			_, _ = fmt.Fprintf(w, "%s %s %t\n", key, obj.id, obj.deleting)
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.held), claimKey.compare) {
		_, _ = fmt.Fprintf(w, "claim %s %s %s\n", key.kind, key.id, r.held[key].Namespace)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.ties), claimKey.compare) {
		_, _ = fmt.Fprintf(w, "tie %s %s\n", key.kind, key.id)
	}
	_, _ = fmt.Fprintf(w, "current %t checks %t\n", r.current, r.checks)
	for _, id := range slices.Sorted(maps.Keys(r.findings)) {
		r.findings[id].digest(w, id)
	}
}

// anyReference reports whether an object of objs references one of the provider's, whatever else its spec holds.
func anyReference(objs []*unstructured.Unstructured) bool {
	return slices.ContainsFunc(objs, func(u *unstructured.Unstructured) bool {
		for _, field := range []string{"agentRef", "environmentRef"} {
			if ref, ok, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", field); ok && ref != nil {
				return true
			}
		}
		return false
	})
}
