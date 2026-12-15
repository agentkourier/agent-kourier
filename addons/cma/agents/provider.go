package agents

import (
	"context"
	"log/slog"
	"regexp"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/addons/cma/config"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
)

// A ClaudeManagedAgent may reference an Agent and an Environment of provider-claude-managed-agents (spec.agentRef,
// spec.environmentRef), the Crossplane provider that makes both in the workspace. Every replica reads the two kinds in
// every namespace, each with an informer of its own, and never writes them. It reads them as unstructured objects and
// no more of one than crossplane-runtime's contract: the external name, an annotation that holds the object's ID, and
// the Ready condition.
//
// Either kind may be missing: the add-on runs without Crossplane. Each is probed at start and every DefaultProbeInterval
// after it, on a goroutine of its own: its informer starts when its CRD is found, and stops when the CRD is gone.

// The provider's API group and version, and what the add-on reads of its objects.
const (
	providerGroup          = "managedagents.anthropic.m.agentkourier.dev"
	providerVersion        = "v1alpha1"
	externalNameAnnotation = "crossplane.io/external-name"
	readyCondition         = "Ready"
)

// DefaultProbeInterval is how often the provider's two CRDs are looked for: the longest a kind just installed waits to
// be read, and a kind just removed to be let go of.
const DefaultProbeInterval = time.Minute

// kindState is what a replica can read of one of the provider's kinds.
type kindState int

const (
	// kindUnknown: the kind has not been probed yet.
	kindUnknown kindState = iota
	// kindUnanswered: the API server did not answer the last probe.
	kindUnanswered
	// kindAbsent: its CRD is not installed.
	kindAbsent
	// kindDenied: the API server denies the add-on the right to get its CRD, or to list its objects.
	kindDenied
	// kindUnserved: its CRD is installed, and the API server does not serve it at providerVersion: it does not yet, or
	// the CRD has no such version.
	kindUnserved
	// kindSyncing: its informer runs, and has not read every object yet.
	kindSyncing
	// kindRead: its informer has read every object, and follows them. What it read last is kept while it cannot.
	kindRead
)

// providerKind is one of the provider's two kinds, as this replica reads it.
type providerKind struct {
	name  string          // the kind
	claim store.ClaimKind // the kind of the claims of its objects' IDs
	gvr   schema.GroupVersionResource
	id    *regexp.Regexp // the shape of an ID, at most v1alpha1.MaxIDLength characters
	what  string         // an ID, in a message
	// allows and lists report whether the operator's allowlist lists an ID of the kind for a namespace, and for any.
	allows func(config.Namespace, string) bool
	lists  func(config.Entries, string) bool

	mu    sync.Mutex
	state kindState // never kindRead: kindSyncing is, once watch has synced
	watch *watcher  // its informer, in kindSyncing
	stop  context.CancelFunc
}

// crd is the name of the kind's CRD.
func (k *providerKind) crd() string { return k.gvr.GroupResource().String() }

// current is the kind's state now, and its informer, when it runs.
func (k *providerKind) current() (kindState, *watcher) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.state == kindSyncing && k.watch.synced() {
		return kindRead, k.watch
	}
	return k.state, k.watch
}

// provider reads the provider's two kinds.
type provider struct {
	client               dynamic.Interface
	log                  *slog.Logger
	changed              func() // told of each change of a kind's state and of its objects
	agents, environments *providerKind
	wg                   sync.WaitGroup
}

func newProvider(client dynamic.Interface, changed func(), log *slog.Logger) *provider {
	kind := func(name, resource string, claim store.ClaimKind, pattern, what string) *providerKind {
		return &providerKind{name: name, claim: claim, id: regexp.MustCompile(pattern), what: what,
			gvr: schema.GroupVersionResource{Group: providerGroup, Version: providerVersion, Resource: resource}}
	}
	p := &provider{client: client, changed: changed, log: log,
		agents:       kind("Agent", "agents", store.ClaimAgent, v1alpha1.AgentIDPattern, "agent ID"),
		environments: kind("Environment", "environments", store.ClaimEnvironment, v1alpha1.EnvironmentIDPattern, "environment ID")}
	p.agents.allows, p.agents.lists = config.Namespace.AllowsAgent, config.Entries.ListsAgent
	p.environments.allows, p.environments.lists = config.Namespace.AllowsEnvironment, config.Entries.ListsEnvironment
	return p
}

// othersAlone reports whether the operator lists id for other namespaces and not for namespace: it is theirs, whatever
// carries it.
func (k *providerKind) othersAlone(allow config.Entries, namespace, id string) bool {
	ns, _ := allow.Namespace(namespace)
	return k.lists(allow, id) && !k.allows(ns, id)
}

func (p *provider) kinds() []*providerKind { return []*providerKind{p.agents, p.environments} }

// run probes both kinds every interval, and after retry while a probe of one has had no clear answer, until ctx ends;
// it returns once both informers have stopped.
func (p *provider) run(ctx context.Context, interval, retry time.Duration) {
	defer p.wg.Wait()
	for {
		next := time.Now().Add(interval)
		for _, k := range p.kinds() {
			p.probe(ctx, k)
			if state, _ := k.current(); state == kindUnanswered || state == kindUnserved {
				next = time.Now().Add(min(interval, retry))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
	}
}

// settled reports whether each kind's state is known: its CRD is not installed or may not be read, or every object of it
// has been read. Until then a reference may yet turn out to be ready.
func (p *provider) settled() bool {
	for _, k := range p.kinds() {
		if state, _ := k.current(); state == kindUnknown || state == kindUnanswered || state == kindSyncing {
			return false
		}
	}
	return true
}

// reads reports whether either kind has been read.
func (p *provider) reads() bool {
	for _, k := range p.kinds() {
		if state, _ := k.current(); state == kindRead {
			return true
		}
	}
	return false
}

// probe looks for k's CRD, and starts or stops k's informer by what it finds. Only a CRD that is gone stops a running
// informer: while the API server does not answer, or denies the CRD, the informer keeps what it last read, and tries
// again by itself.
func (p *provider) probe(ctx context.Context, k *providerKind) {
	was, running := k.current()
	found, err := p.look(ctx, k, running != nil)
	if ctx.Err() != nil || found == was || running != nil && found != kindAbsent {
		return
	}
	switch found {
	case kindAbsent:
		p.log.Info("the provider's kind is not installed; a ClaudeManagedAgent that references one is refused until it is", "crd", k.crd())
	case kindDenied:
		p.log.Warn("the API server denies the add-on the provider's kind; a ClaudeManagedAgent that references one is refused: "+
			"its ServiceAccount needs get on the customresourcedefinition, and list and watch on the kind in every namespace",
			"crd", k.crd(), "error", err)
	case kindUnserved:
		p.log.Warn("the API server does not serve the provider's kind at the version the add-on reads; a ClaudeManagedAgent that references one is refused until it does",
			"crd", k.crd(), "version", providerVersion, "error", err)
	case kindSyncing:
		p.log.Info("the provider's kind is installed; reading its objects", "crd", k.crd())
	default:
		p.log.Warn("the API server did not answer the probe of the provider's kind; it is probed again", "crd", k.crd(), "error", err)
	}
	p.move(ctx, k, found)
	p.changed()
}

// look gets k's CRD by name and, unless k's informer already runs, lists one of its objects, each within probeTimeout. It
// returns kindSyncing when the informer can run.
func (p *provider) look(ctx context.Context, k *providerKind, running bool) (kindState, error) {
	call := func(f func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		return f(ctx)
	}
	missing := kindAbsent
	err := call(func(ctx context.Context) error {
		_, err := p.client.Resource(crdGVR).Get(ctx, k.crd(), metav1.GetOptions{})
		return err
	})
	if err == nil && !running {
		missing = kindUnserved
		err = call(func(ctx context.Context) error {
			_, err := p.client.Resource(k.gvr).List(ctx, metav1.ListOptions{Limit: 1})
			return err
		})
	}
	switch {
	case err == nil:
		return kindSyncing, nil
	case apierrors.IsNotFound(err):
		return missing, err
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		return kindDenied, err
	}
	return kindUnanswered, err
}

// move makes state k's, and starts its informer, until ctx ends, or stops it, as state says. It does not wait for either.
func (p *provider) move(ctx context.Context, k *providerKind, state kindState) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stop != nil {
		k.stop()
		k.stop, k.watch = nil, nil
	}
	k.state = state
	if state != kindSyncing {
		return
	}
	ctx, k.stop = context.WithCancel(ctx)
	w := startWatch(p.client, watchSpec{gvr: k.gvr, transform: slimManaged,
		failed: "the informer of the provider's " + k.name + "s cannot list or watch; those last read are kept"}, p.changed, p.log, ctx.Done())
	k.watch = w
	p.wg.Go(func() { w.whenSynced(ctx, p.changed) })
	p.wg.Go(w.shutdown)
}

// managedObject is an object of one of the provider's kinds: a managed resource, as Crossplane calls it.
type managedObject struct {
	namespace, name string
	// id is the ID its external name gives; "" when it has none, or one that is not of the shape of an ID of its kind
	// (crossplane-runtime may give an object its own name until the provider has made what it stands for).
	id string
	// ready is whether its Ready condition is True.
	ready bool
	// deleting is whether it is being deleted. It still carries its ID.
	deleting bool
}

// kindView is one of the provider's kinds as one pass of the loop reads it.
type kindView struct {
	kind  *providerKind
	state kindState
	// live is whether objects are the API server's now: the informer has read them, and its last call succeeded.
	live    bool
	objects map[string]managedObject // by "<namespace>/<name>"; nil but in kindRead
}

// view is k as it is now.
func (k *providerKind) view() kindView {
	state, w := k.current()
	v := kindView{kind: k, state: state}
	if state != kindRead {
		return v
	}
	v.live = !w.failing.Load()
	v.objects = map[string]managedObject{}
	for _, u := range w.list() {
		obj := managedObject{namespace: u.GetNamespace(), name: u.GetName(), deleting: u.GetDeletionTimestamp() != nil}
		if id := u.GetAnnotations()[externalNameAnnotation]; len(id) <= v1alpha1.MaxIDLength && k.id.MatchString(id) {
			obj.id = id
		}
		obj.ready = byType(currentStatus(u).conditions)[readyCondition].Status == metav1.ConditionTrue
		v.objects[obj.namespace+"/"+obj.name] = obj
	}
	return v
}

// slimManaged is the transform of the provider's informers: of each object it keeps what the add-on reads, its namespace,
// name, uid, deletion time, external name and Ready condition, and the resourceVersion, which the informer reads.
func slimManaged(obj any) (any, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return obj, nil
	}
	out := &unstructured.Unstructured{Object: map[string]any{"apiVersion": u.GetAPIVersion(), "kind": u.GetKind()}}
	out.SetNamespace(u.GetNamespace())
	out.SetName(u.GetName())
	out.SetUID(u.GetUID())
	out.SetResourceVersion(u.GetResourceVersion())
	if at := u.GetDeletionTimestamp(); at != nil {
		out.SetDeletionTimestamp(at)
	}
	if id, ok := u.GetAnnotations()[externalNameAnnotation]; ok {
		out.SetAnnotations(map[string]string{externalNameAnnotation: id})
	}
	status, _, _ := unstructured.NestedFieldNoCopy(u.Object, "status", "conditions")
	conditions, _ := status.([]any)
	for _, c := range conditions {
		if m, ok := c.(map[string]any); ok && m["type"] == readyCondition {
			out.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": readyCondition, "status": m["status"]}}}
		}
	}
	return out, nil
}
