package agents

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
)

var (
	// ErrCRDsAbsent is wrapped by Start's error when the API server does not serve ClaudeManagedAgents: the CRD is not
	// installed. It is the operator's to fix.
	ErrCRDsAbsent = errors.New("the ClaudeManagedAgent custom resource definition is not installed")
	// ErrAccessDenied is wrapped by Start's error when the API server denies the add-on the right to get the CRD, or to
	// list or watch ClaudeManagedAgents. It is the operator's to fix: the RBAC of the add-on's ServiceAccount.
	ErrAccessDenied = errors.New("the API server denied the add-on access to ClaudeManagedAgents")
)

// GVR is the ClaudeManagedAgent resource; crdGVR the resource of its definition, which the probe gets by name.
var (
	GVR    = schema.GroupVersionResource{Group: v1alpha1.Group, Version: v1alpha1.Version, Resource: v1alpha1.Resource}
	crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
)

// probeTimeout bounds each call of the probe at start, so that an API server that does not answer holds the start for
// no longer than that.
const probeTimeout = 10 * time.Second

// probe gets the CRD by name, lists one ClaudeManagedAgent and opens and closes a watch, each within probeTimeout, so
// that a CRD that is not installed or a right that is missing is an error at start and not an informer that retries
// for ever. It needs exactly what the chart grants: get on the one CRD, and list and watch on claudemanagedagents. It
// returns the CRD's uid, the install's ID (define.go). Any other failure, such as an API server that does not answer,
// is no reason to stop: it is returned wrapped in errProbeInconclusive, with no uid, and the informer retries.
func probe(ctx context.Context, client dynamic.Interface) (string, error) {
	call := func(f func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		return f(ctx)
	}
	uid, err := crdUID(ctx, client)
	var listed string
	if err == nil {
		err = call(func(ctx context.Context) error {
			list, err := client.Resource(GVR).List(ctx, metav1.ListOptions{Limit: 1})
			if err == nil {
				listed = list.GetResourceVersion()
			}
			return err
		})
	}
	if err == nil {
		err = call(func(ctx context.Context) error {
			// From the listing's resourceVersion, so that the watch does not send every object as it opens.
			one := int64(1)
			w, err := client.Resource(GVR).Watch(ctx, metav1.ListOptions{ResourceVersion: listed, TimeoutSeconds: &one})
			if err == nil {
				w.Stop()
			}
			return err
		})
	}
	switch {
	case err == nil:
		return uid, nil
	case apierrors.IsNotFound(err):
		return "", fmt.Errorf("%w: the API server does not serve %s; install the chart's CRD first: %w", ErrCRDsAbsent, v1alpha1.CRDName, err)
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		return "", fmt.Errorf("%w: the ServiceAccount needs get on the customresourcedefinition %s, and list and watch on %s in every namespace: %w",
			ErrAccessDenied, v1alpha1.CRDName, v1alpha1.Resource, err)
	}
	return "", fmt.Errorf("%w: %w", errProbeInconclusive, err)
}

// crdUID gets the ClaudeManagedAgent CRD by name, within probeTimeout, and returns its uid.
func crdUID(ctx context.Context, client dynamic.Interface) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	crd, err := client.Resource(crdGVR).Get(ctx, v1alpha1.CRDName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return string(crd.GetUID()), nil
}

// errProbeInconclusive wraps a probe failure that says nothing of the CRD or the rights: the add-on starts, and its
// informer keeps trying.
var errProbeInconclusive = errors.New("the API server did not answer the probe of ClaudeManagedAgents")

// watcher is an informer on every namespace's ClaudeManagedAgents, which every replica runs.
type watcher struct {
	store  cache.Store
	synced cache.InformerSynced
	done   chan struct{} // closed once the informer has stopped
}

// startWatch starts the informer on client until stop closes, telling changed of every event it delivers, and log of
// each failure of its list or watch. It does not wait for the cache to sync.
//
// It is the informer dynamicinformer.NewFilteredDynamicInformer makes, without that package, which links client-go's
// typed clientset and every built-in API type into the binary.
func startWatch(client dynamic.Interface, changed func(), log *slog.Logger, stop <-chan struct{}) *watcher {
	res := client.Resource(GVR)
	lw := cache.ToListWatcherWithWatchListSemantics(&cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) { return res.List(ctx, o) },
		WatchFuncWithContext: func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			return res.Watch(ctx, o)
		},
	}, client)
	inf := cache.NewSharedIndexInformerWithOptions(lw, &unstructured.Unstructured{},
		cache.SharedIndexInformerOptions{ObjectDescription: GVR.String()})
	// The informer holds each object for as long as it runs, so what the add-on never reads is dropped as it comes.
	_ = inf.SetTransform(slim)
	// The handler replaces client-go's, which logs through klog. The only error is an informer that has started.
	_ = inf.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
		log.Warn("the ClaudeManagedAgent informer cannot list or watch; the agents last read are kept", "error", err)
	})
	_, _ = inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(any) { changed() }, UpdateFunc: func(any, any) { changed() }, DeleteFunc: func(any) { changed() },
	})
	w := &watcher{store: inf.GetStore(), synced: inf.HasSynced, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		inf.Run(stop)
	}()
	return w
}

// list is every ClaudeManagedAgent in the cache, by namespace and name.
func (w *watcher) list() []*unstructured.Unstructured {
	items := w.store.List()
	out := make([]*unstructured.Unstructured, 0, len(items))
	for _, item := range items {
		if u, ok := item.(*unstructured.Unstructured); ok {
			out = append(out, u)
		}
	}
	slices.SortFunc(out, func(a, b *unstructured.Unstructured) int {
		return cmp.Or(strings.Compare(a.GetNamespace(), b.GetNamespace()), strings.Compare(a.GetName(), b.GetName()))
	})
	return out
}

// get is the cached object of key, "<namespace>/<name>", or nil.
func (w *watcher) get(key string) *unstructured.Unstructured {
	item, ok, err := w.store.GetByKey(key)
	if err != nil || !ok {
		return nil
	}
	u, _ := item.(*unstructured.Unstructured)
	return u
}

// shutdown waits for the informer to stop, once the stop channel startWatch was given has closed.
func (w *watcher) shutdown() { <-w.done }

// slimmed are the metadata fields the add-on never reads: the fingerprint is the uid and generation, an object is
// read by namespace, name, uid, generation and creation time, and its status by the status writer.
var slimmed = []string{"managedFields", "annotations", "labels", "ownerReferences", "finalizers"}

// slim is the informer's transform: it drops slimmed from each object.
func slim(obj any) (any, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return obj, nil
	}
	if meta, ok := u.Object["metadata"].(map[string]any); ok {
		for _, f := range slimmed {
			delete(meta, f)
		}
	}
	return obj, nil
}

// fingerprint digests the namespace, name, uid and generation of each object, and not resourceVersion: a status write
// moves that, and not the generation, and the served set reads no status.
func fingerprint(objs []*unstructured.Unstructured) string {
	h := sha256.New()
	for _, u := range objs {
		_, _ = fmt.Fprintf(h, "%s/%s %s %d\n", u.GetNamespace(), u.GetName(), u.GetUID(), u.GetGeneration())
	}
	return hex.EncodeToString(h.Sum(nil))
}
