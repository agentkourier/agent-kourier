// Package samples holds the inputs built into agent-kourier try, and the case format a person writes. There is a message
// case or a webhook body for each botMessage and webhookEvent trigger of the shipped recipes, with a near miss beside it,
// and each carries the verdict its recipe's Binding gives it.
//
// index.yaml lists the samples. A message sample is a case, cases/<name>.yaml, which carries its Binding and expect. A
// webhook sample is the body as the service sends it, cases/<name>.json, and its entry carries the headers the service
// sends beside it, its Binding and expect, and the test/fakevendors builder whose delivery the body is, which a test of
// that package holds the body to.
package samples

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/agentkourier/agent-kourier/internal/config"
)

//go:embed index.yaml cases
var embedded embed.FS

// ErrNotFound is the error of Lookup for a name that is no sample.
var ErrNotFound = errors.New("no such sample")

// Kind is what a sample is: a message or a webhook event.
type Kind string

// The kinds of a sample.
const (
	// KindMessage is a bot's message on a Slack connection: a Case.
	KindMessage Kind = "message"
	// KindWebhook is an event on a webhook connection: a body and its headers.
	KindWebhook Kind = "webhook"
)

// Sample is one built-in input. Each call that returns one returns a copy of its own.
type Sample struct {
	// Name is "<integration>/<event>": alertmanager/firing, github/pull_request.opened.
	Name string
	// Integration is the part of Name before the slash: the service that sends the input.
	Integration string
	Kind        Kind
	// Recipe names the directory under examples/recipes whose Binding the sample is for.
	Recipe string
	// Binding is "namespace/name" of that Binding.
	Binding string
	// Summary says, in one line, what the sample shows: what the event is (Event), then what its recipe's Binding does with it, which
	// is true of that Binding only.
	Summary string
	// Event says what the event is, alone, as "a draft pull request": Summary starts with it.
	Event string
	// Expect is the verdict the sample gets from its recipe.
	Expect Expect
	// File is the sample's file in the package's tree, cases/<name>.yaml or cases/<name>.json, and Data its bytes: the
	// case of a message sample, or the body of a webhook sample.
	File string
	Data []byte
	// Case is a message sample's case, parsed from Data. Nil for a webhook sample.
	Case *Case
	// Headers are the headers a webhook sample's service sends beside the body, in order. Nil for a message sample.
	Headers []Header
	// Builder is how test/fakevendors builds a webhook sample's body. Nil for a message sample.
	Builder *Builder
}

// Header is one header of a webhook delivery.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Read says a field of the recipe's connection reads the header, so that a run of the sample's body needs it. The delivery
	// header is not read in this sense: the broker only logs and traces it. A header of a run's own input leaves it false.
	Read bool `json:"read"`
}

// Builder names the test/fakevendors type whose Delivery().Body a webhook sample's body is, and that type's fields as a
// JSON object. Only that package's tests read it.
type Builder struct {
	Type string          `json:"type"`
	Args json.RawMessage `json:"args"`
}

// index is the content of index.yaml.
type index struct {
	Samples []entry `json:"samples"`
}

// entry is one sample of the index. A message sample has only the first five fields: the rest are in its case.
type entry struct {
	Name    string   `json:"name"`
	Kind    Kind     `json:"kind"`
	Recipe  string   `json:"recipe"`
	Event   string   `json:"event"`
	Summary string   `json:"summary"`
	Binding string   `json:"binding,omitempty"`
	Headers []Header `json:"headers,omitempty"`
	Expect  *Expect  `json:"expect,omitempty"`
	Builder *Builder `json:"builder,omitempty"`
}

// sampleName is the shape of a sample's name: an integration, a slash, and an event of letters, digits, '_', '.' and '-'
// that is not a path.
var sampleName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

// All returns every built-in sample, in the index's order.
func All() ([]Sample, error) {
	return loadFS(embedded)
}

// Lookup returns the built-in sample called name, or an error that wraps ErrNotFound.
func Lookup(name string) (Sample, error) {
	all, err := All()
	if err != nil {
		return Sample{}, err
	}
	i := slices.IndexFunc(all, func(s Sample) bool { return s.Name == name })
	if i < 0 {
		return Sample{}, fmt.Errorf("sample %s: %w", name, ErrNotFound)
	}
	return all[i], nil
}

// loadFS reads and checks the samples of fsys, which is laid out as the package's own tree: index.yaml and cases/. Every
// problem is reported, joined.
func loadFS(fsys fs.FS) ([]Sample, error) {
	data, err := fs.ReadFile(fsys, "index.yaml")
	if err != nil {
		return nil, fmt.Errorf("samples: %w", err)
	}
	var idx index
	if err := config.DecodeStrict(data, &idx); err != nil {
		return nil, fmt.Errorf("samples: index.yaml: %w", err)
	}
	if len(idx.Samples) == 0 {
		return nil, errors.New("samples: index.yaml: samples: at least one sample is required")
	}
	var errs []error
	seen := map[string]bool{}
	out := make([]Sample, 0, len(idx.Samples))
	for i, e := range idx.Samples {
		where := fmt.Sprintf("index.yaml: samples[%d]", i)
		if seen[e.Name] {
			errs = append(errs, fmt.Errorf("%s: name %q is used by an earlier sample", where, e.Name))
			continue
		}
		seen[e.Name] = true
		s, err := load(fsys, e)
		if err != nil {
			errs = append(errs, prefixEach(where, err))
			continue
		}
		out = append(out, s)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("samples: %w", errors.Join(errs...))
	}
	return out, nil
}

// load reads the file of the sample e lists and checks both.
func load(fsys fs.FS, e entry) (Sample, error) {
	var problems []error
	if !sampleName.MatchString(e.Name) {
		problems = append(problems, fmt.Errorf("name %q must be <integration>/<event>", e.Name))
	}
	if e.Recipe == "" {
		problems = append(problems, errors.New("recipe is required"))
	}
	if e.Summary == "" {
		problems = append(problems, errors.New("summary is required"))
	}
	switch {
	case e.Event == "":
		problems = append(problems, errors.New("event is required"))
	case e.Summary != "" && !strings.HasPrefix(e.Summary, e.Event):
		problems = append(problems, fmt.Errorf("summary %q must start with the event, %q", e.Summary, e.Event))
	}
	integration, _, _ := strings.Cut(e.Name, "/")
	s := Sample{Name: e.Name, Integration: integration, Kind: e.Kind, Recipe: e.Recipe, Summary: e.Summary, Event: e.Event}
	switch e.Kind {
	case KindMessage:
		s.File = "cases/" + e.Name + ".yaml"
		if e.Binding != "" || e.Headers != nil || e.Expect != nil || e.Builder != nil {
			problems = append(problems, errors.New("a message sample's binding, headers, expect and builder are in its case, not in the index"))
		}
	case KindWebhook:
		s.File = "cases/" + e.Name + ".json"
		s.Binding, s.Headers, s.Builder = e.Binding, e.Headers, e.Builder
		problems = append(problems, webhookProblems(e)...)
		if e.Expect != nil {
			s.Expect = *e.Expect
		}
	default:
		problems = append(problems, fmt.Errorf("kind %q must be message or webhook", e.Kind))
	}
	if len(problems) > 0 {
		return Sample{}, errors.Join(problems...)
	}
	data, err := fs.ReadFile(fsys, s.File)
	if err != nil {
		return Sample{}, err
	}
	s.Data = data
	if s.Kind == KindWebhook {
		if err := bodyProblem(data); err != nil {
			return Sample{}, fmt.Errorf("%s: %w", s.File, err)
		}
		return s, nil
	}
	c, err := sampleCase(data)
	if err != nil {
		return Sample{}, prefixEach(s.File, err)
	}
	s.Case, s.Binding, s.Expect = c, c.Binding, *c.Expect
	return s, nil
}

// sampleCase parses a message sample's case, which needs, beyond what ParseCase needs of any case, a name, a Binding and
// an expect.
func sampleCase(data []byte) (*Case, error) {
	c, err := ParseCase(data)
	if err != nil {
		return nil, err
	}
	var problems []error
	if c.Name == "" {
		problems = append(problems, fieldProblem("name", "is required"))
	}
	if c.Binding == "" {
		problems = append(problems, fieldProblem("binding", "is required"))
	}
	if c.Expect == nil {
		problems = append(problems, fieldProblem("expect", "is required"))
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return c, nil
}

// webhookProblems lists what is wrong with a webhook sample's entry: each that is about one field is a *v1alpha1.FieldError.
func webhookProblems(e entry) []error {
	var out []error
	if !namespacedName(e.Binding) {
		out = append(out, fmt.Errorf("binding %q must be namespace/name", e.Binding))
	}
	if len(e.Headers) == 0 {
		out = append(out, fieldProblem("headers", "at least one is required"))
	}
	for i, h := range e.Headers {
		at := fmt.Sprintf("headers[%d]", i)
		if !headerName(h.Name) {
			out = append(out, fieldProblem(at, "%q is not a header name", h.Name))
		}
		if strings.ContainsFunc(h.Value, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			out = append(out, fieldProblem(at, "the value of %s holds a control character", h.Name))
		}
	}
	if e.Expect == nil {
		out = append(out, fieldProblem("expect", "is required"))
	} else {
		out = append(out, e.Expect.problems(false)...)
	}
	if e.Builder == nil || e.Builder.Type == "" || len(e.Builder.Args) == 0 {
		out = append(out, fieldProblem("builder", "a type and its args are required"))
	}
	return out
}

// bodyProblem says what is wrong with a webhook sample's body: it must be one JSON object, compact, with nothing after it,
// as the builders of test/fakevendors write it.
func bodyProblem(data []byte) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return errors.New("the body must be one JSON object")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil || !bytes.Equal(compact.Bytes(), data) {
		return errors.New("the body must be compact: one line, with no space between tokens and no newline after it")
	}
	return nil
}

// headerName says whether s is a header field name: one or more token characters (RFC 9110, section 5.1).
func headerName(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

// prefixEach puts where before each of the joined problems of err.
func prefixEach(where string, err error) error {
	var j interface{ Unwrap() []error }
	if !errors.As(err, &j) {
		return fmt.Errorf("%s: %w", where, err)
	}
	parts := j.Unwrap()
	out := make([]error, len(parts))
	for i, e := range parts {
		out[i] = fmt.Errorf("%s: %w", where, e)
	}
	return errors.Join(out...)
}
