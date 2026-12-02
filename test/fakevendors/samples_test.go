package fakevendors_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/samples"
	"github.com/agentkourier/agent-kourier/test/fakevendors"
)

var update = flag.Bool("update", false, "rewrite the webhook sample bodies of internal/samples from the builders")

// samplesDir is internal/samples, from this package's directory.
var samplesDir = filepath.Join("..", "..", "internal", "samples")

// deliverer is a builder of this package.
type deliverer interface{ Delivery() fakevendors.Delivery }

// build decodes args into a T, strictly, and returns its delivery.
func build[T deliverer](args json.RawMessage) (fakevendors.Delivery, error) {
	var v T
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return fakevendors.Delivery{}, fmt.Errorf("the args of %T: %w", v, err)
	}
	return v.Delivery(), nil
}

// builders are the builders a sample's index entry may name, by their type's name.
var builders = map[string]func(json.RawMessage) (fakevendors.Delivery, error){
	"GitHubPR":         build[fakevendors.GitHubPR],
	"GitHubComment":    build[fakevendors.GitHubComment],
	"GitHubReview":     build[fakevendors.GitHubReview],
	"BitbucketPR":      build[fakevendors.BitbucketPR],
	"BitbucketComment": build[fakevendors.BitbucketComment],
	"JiraIssue":        build[fakevendors.JiraIssue],
	"JiraComment":      build[fakevendors.JiraComment],
	"LinearIssue":      build[fakevendors.LinearIssue],
	"LinearComment":    build[fakevendors.LinearComment],
}

// Each webhook sample's body is, byte for byte, the body of the delivery its builder makes, and its headers are that
// delivery's, with the delivery ID fixed (a builder makes a new one each time). With -update, the bodies are rewritten
// from the builders instead; a new sample needs its file (any JSON object, such as {}) before -update fills it.
func TestSamplesAreTheBuildersDeliveries(t *testing.T) {
	all, err := samples.All()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range all {
		if s.Kind != samples.KindWebhook {
			continue
		}
		n++
		b, ok := builders[s.Builder.Type]
		if !ok {
			t.Errorf("%s: no builder %q", s.Name, s.Builder.Type)
			continue
		}
		d, err := b(s.Builder.Args)
		if err != nil {
			t.Errorf("%s: %v", s.Name, err)
			continue
		}
		if d.Vendor != s.Integration {
			t.Errorf("%s: the builder is %s's; want %s's", s.Name, d.Vendor, s.Integration)
		}
		checkHeaders(t, s, d)
		switch {
		case string(s.Data) == d.Body:
		case *update:
			if err := os.WriteFile(filepath.Join(samplesDir, filepath.FromSlash(s.File)), []byte(d.Body), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("rewrote %s", s.File)
		default:
			t.Errorf("%s: %s is not the body its builder makes; run go test ./test/fakevendors -update\n got: %s\nwant: %s",
				s.Name, s.File, s.Data, d.Body)
		}
	}
	if n == 0 {
		t.Fatal("internal/samples has no webhook sample")
	}
}

// checkHeaders requires the sample's headers to be the delivery's: the same names, each once, with the same values, but
// for the delivery ID's, which only has to be set.
func checkHeaders(t *testing.T, s samples.Sample, d fakevendors.Delivery) {
	t.Helper()
	got := map[string]string{}
	for _, h := range s.Headers {
		if _, dup := got[h.Name]; dup {
			t.Errorf("%s: header %s is given twice", s.Name, h.Name)
		}
		got[h.Name] = h.Value
	}
	for name, want := range d.Header {
		v, ok := got[name]
		switch {
		case !ok:
			t.Errorf("%s: no header %s; the vendor sends it", s.Name, name)
		case want == d.ID() && v == "":
			t.Errorf("%s: header %s, the delivery ID, is empty", s.Name, name)
		case want != d.ID() && v != want:
			t.Errorf("%s: header %s is %q; the vendor sends %q", s.Name, name, v, want)
		}
		delete(got, name)
	}
	for name := range got {
		t.Errorf("%s: header %s is not one the vendor sends", s.Name, name)
	}
}
