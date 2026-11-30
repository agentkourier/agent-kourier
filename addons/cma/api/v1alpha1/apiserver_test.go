package v1alpha1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// apiServerKubeconfig names the kubeconfig of the API server TestAPIServerAgreesWithValidate sends its objects to.
// Unset, the test skips: hack/kind/cma/run.sh (make e2e-cma) sets it, once the CRD is installed and the namespace team-a
// is there.
const apiServerKubeconfig = "CMA_APISERVER_KUBECONFIG"

// apiServerWorkers is how many dry-run creates the test has in flight at once.
const apiServerWorkers = 8

// sample is one object the test sends: where it comes from, the object, and, for a refused corpus file, the field its
// header names.
type sample struct {
	name      string
	object    map[string]any
	goErr     error
	refusedAt string
}

// TestAPIServerAgreesWithValidate holds a real API server, with the ClaudeManagedAgent CRD installed, to Validate, both
// ways: every object Validate accepts, the API server accepts, and every one Validate refuses, it refuses. It is the only
// place the schema's CEL rule and the API server's own reading of the schema are evaluated (TestSchemaAgreesWithValidate
// evaluates the test's copy of them). It sends, as server-side dry-run creates that store nothing, the cases of
// TestValidate, the corpus under testdata/corpus, and the probes of TestSchemaAgreesWithValidate.
//
// At least one refusal must be the CEL rule's own, by its message: the API server checks a CEL rule only once the object
// passes the schema's other keywords ("some validation rules were not checked because the object was invalid").
//
// A refusal must be the API server's validation (422 Invalid) and name a field that Validate names, or a corpus file's
// header names, but for the two cases of metadata.namespace in TestValidate: a namespaced object is written to the
// namespace its request's path names, so an object with no namespace, or with one that is not a DNS label and so cannot
// exist, is refused before its fields are validated. Those two must be refused, by any error.
func TestAPIServerAgreesWithValidate(t *testing.T) {
	path := os.Getenv(apiServerKubeconfig)
	if path == "" {
		t.Skipf("%s is unset: no API server to send the objects to (make e2e-cma sets it)", apiServerKubeconfig)
	}
	client := apiServerClient(t, path)
	ctx := t.Context()
	if err := create(ctx, client, toObject(t, valid())); err != nil {
		t.Fatalf("a dry-run create of a valid agent in team-a failed: is the CRD installed, and the namespace team-a there? %v", err)
	}

	var samples []sample
	for _, tc := range validateCases {
		a := valid()
		tc.mutate(a)
		a.Default()
		samples = append(samples, sample{name: "TestValidate/" + tc.name, object: toObject(t, a), goErr: a.Validate()})
	}
	for _, dir := range []string{"accepted", "refused"} {
		files := yamlFiles(t, filepath.Join(corpusDir, dir))
		for _, name := range sortedKeys(files) {
			raw := files[name]
			a := decodeStrict(t, raw)
			a.Default()
			s := sample{name: "corpus/" + dir + "/" + name, object: yamlObject(t, raw), goErr: a.Validate()}
			if dir == "refused" {
				m := refusedAt.FindSubmatch(raw)
				if m == nil {
					t.Fatalf("%s: a refused object's first line must be %q", s.name, "# refused at: <field path>")
				}
				s.refusedAt = string(m[1])
			}
			samples = append(samples, s)
		}
	}
	for i, probe := range agreementProbes() {
		a := valid()
		probe(a)
		a.Default()
		samples = append(samples, sample{name: fmt.Sprintf("probe %d %s", i, specText(t, a)), object: toObject(t, a), goErr: a.Validate()})
	}

	errs := createAll(ctx, client, samples)
	// The API server checks a CEL rule only once the object passes the schema's other keywords, so the refusals that
	// carry the vault rule's message are those that prove the rule itself ran there.
	celMessage := crdSchema(t).at(t, "spec.vaultIds").rules()[0].Message
	var accepted, refused, byCEL int
	for i, s := range samples {
		err := errs[i]
		switch {
		case s.goErr == nil && err != nil:
			t.Errorf("%s: Validate accepts it, and the API server refuses it: %v", s.name, err)
		case s.goErr != nil && err == nil:
			t.Errorf("%s: Validate refuses it (%v), and the API server accepts it", s.name, s.goErr)
		case s.goErr == nil:
			accepted++
		default:
			refused++
			checkRefusal(t, s, err)
			if strings.Contains(err.Error(), celMessage) {
				byCEL++
			}
		}
	}
	t.Logf("%d objects: %d accepted and %d refused by both, %d of those by the CEL rule", len(samples), accepted, refused, byCEL)
	if accepted < 20 || refused < 100 || byCEL == 0 {
		t.Errorf("only %d objects accepted, %d refused and %d refused by the CEL rule: the samples no longer reach every side", accepted, refused, byCEL)
	}
}

// checkRefusal holds a refusal both sides agree on to the rules TestAPIServerAgreesWithValidate states.
func checkRefusal(t *testing.T, s sample, err error) {
	t.Helper()
	if slices.Contains(problemPaths(s.goErr), "metadata.namespace") {
		t.Logf("%s: refused before validation, as a namespaced object must be: %v", s.name, err)
		return
	}
	var status apierrors.APIStatus
	if !apierrors.IsInvalid(err) || !errors.As(err, &status) || status.Status().Details == nil {
		t.Errorf("%s: the API server refused it, but not as invalid (422 with the fields): %v", s.name, err)
		return
	}
	var fields []string
	for _, c := range status.Status().Details.Causes {
		fields = append(fields, c.Field)
	}
	want := problemPaths(s.goErr)
	if s.refusedAt != "" {
		want = []string{s.refusedAt}
	}
	// A field matches when one is the other, or one names an entry of the other (spec.vaultIds and spec.vaultIds[2]):
	// a list's CEL rule is reported at the list, and Validate reports the entry that repeats.
	match := func(f string) bool {
		return slices.ContainsFunc(want, func(w string) bool {
			return f == w || strings.HasPrefix(f, w+"[") || strings.HasPrefix(w, f+"[")
		})
	}
	if !slices.ContainsFunc(fields, match) {
		t.Errorf("%s: the API server refused it at %q, and Validate at %q", s.name, fields, want)
	}
}

// createAll dry-run creates each sample's object, apiServerWorkers at a time, and returns each one's error in order.
func createAll(ctx context.Context, client dynamic.NamespaceableResourceInterface, samples []sample) []error {
	errs := make([]error, len(samples))
	next := make(chan int)
	var wg sync.WaitGroup
	for range apiServerWorkers {
		wg.Go(func() {
			for i := range next {
				errs[i] = create(ctx, client, samples[i].object)
			}
		})
	}
	for i := range samples {
		next <- i
	}
	close(next)
	wg.Wait()
	return errs
}

// create dry-run creates object in the namespace its metadata names, so that the API server validates it and stores
// nothing.
func create(ctx context.Context, client dynamic.NamespaceableResourceInterface, object map[string]any) error {
	u := &unstructured.Unstructured{Object: object}
	_, err := client.Namespace(u.GetNamespace()).Create(ctx, u, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	return err
}

// toObject is a as the JSON object an API client sends.
func toObject(t *testing.T, a *ClaudeManagedAgent) map[string]any {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

// yamlObject is a corpus file as the JSON object an API client sends, with every field it has, unknown ones included.
func yamlObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	j, err := yaml.ToJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(j, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

// kubeconfig is the part of a kubeconfig the test reads: the current context's server and CA, and its user's client
// certificate, embedded, as kind writes them.
type kubeconfig struct {
	CurrentContext string `json:"current-context"`
	Contexts       []struct {
		Name    string
		Context struct{ Cluster, User string }
	}
	Clusters []struct {
		Name    string
		Cluster struct {
			Server                   string
			CertificateAuthorityData []byte `json:"certificate-authority-data"`
		}
	}
	Users []struct {
		Name string
		User struct {
			ClientCertificateData []byte `json:"client-certificate-data"`
			ClientKeyData         []byte `json:"client-key-data"`
		}
	}
}

// apiServerClient is a client of claudemanagedagents on the API server of the kubeconfig at path, with no client-side
// rate limit. It refuses an API server that is not on this machine, and a kubeconfig whose user has no embedded client
// certificate: the test is for a kind cluster.
func apiServerClient(t *testing.T, path string) dynamic.NamespaceableResourceInterface {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", apiServerKubeconfig, err)
	}
	var kc kubeconfig
	if err := json.Unmarshal(yamlToJSON(t, raw), &kc); err != nil {
		t.Fatalf("%s: %v", apiServerKubeconfig, err)
	}
	var cluster, user string
	for _, c := range kc.Contexts {
		if c.Name == kc.CurrentContext {
			cluster, user = c.Context.Cluster, c.Context.User
		}
	}
	cfg := &rest.Config{QPS: -1}
	for _, c := range kc.Clusters {
		if c.Name == cluster {
			cfg.Host, cfg.CAData = c.Cluster.Server, c.Cluster.CertificateAuthorityData
		}
	}
	for _, u := range kc.Users {
		if u.Name == user {
			cfg.CertData, cfg.KeyData = u.User.ClientCertificateData, u.User.ClientKeyData
		}
	}
	server, err := url.Parse(cfg.Host)
	if err != nil || server.Scheme != "https" || !slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, server.Hostname()) {
		t.Fatalf("%s: the current context's API server %q is not https on this machine; refusing to send objects to it", apiServerKubeconfig, cfg.Host)
	}
	if len(cfg.CAData) == 0 || len(cfg.CertData) == 0 || len(cfg.KeyData) == 0 {
		t.Fatalf("%s: the current context needs an embedded CA and client certificate, as kind writes them", apiServerKubeconfig)
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client.Resource(k8sschema.GroupVersionResource{Group: Group, Version: Version, Resource: Resource})
}

func yamlToJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	j, err := yaml.ToJSON(raw)
	if err != nil {
		t.Fatalf("%s: %v", apiServerKubeconfig, err)
	}
	return j
}
