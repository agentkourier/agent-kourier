// Package samples holds the inputs built into agent-kourier try, and the case format a person writes. There is a message
// case or a webhook body for each botMessage and webhookEvent trigger of the shipped recipes, with a near miss beside it,
// and each carries the verdict its recipe's Binding gives it.
//
// index.yaml lists the samples. A message sample is a case, cases/<name>.yaml, which carries its Binding and expect. A
// webhook sample is the body as the service sends it, cases/<name>.json, and its entry carries the headers the service
// sends beside it, its Binding and expect, and the test/fakevendors builder whose delivery the body is, which a test of
// that package holds the body to.
//
// The same format, read by LoadKept from a directory, holds a set's kept example events: inputs a person kept with the outcome
// they came to, which `agent-kourier try --examples` checks. A kept event names no recipe and no builder, and its summary is made
// from its event and expect (Summary).
package samples

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"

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
	// Recipe names the directory under examples/recipes whose Binding the sample is for. Empty for a kept example event.
	Recipe string
	// Binding is "namespace/name" of that Binding.
	Binding string
	// Summary says, in one line, what the sample shows: what the event is (Event), then what its recipe's Binding does with it, which
	// is true of that Binding only. A kept example event's is Summary(Event, Expect).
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
	// Builder is how test/fakevendors builds a webhook sample's body. Nil for a message sample and a kept example event.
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

// sampleName is the shape of a sample's name: an integration (a kept example event's Binding), a slash, and an event of letters,
// digits, '_', '.' and '-' that is not a path.
var sampleName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

// The bounds of a set's kept example events. Each is a constant: no setting changes it.
const (
	// MaxKept is the most kept example events a set may hold.
	MaxKept = 64
	// MaxKeptEvent is the longest description of a kept example event (its Event), in bytes. It is one line, of at least one byte.
	MaxKeptEvent = 120
)

// KeptEventProblem says what is wrong with event as the description of a kept example event (its Event), or nil when nothing is: it
// is one line of 1 to MaxKeptEvent bytes, not only white space, with no control or format character.
func KeptEventProblem(event string) error {
	switch {
	case strings.TrimSpace(event) == "":
		return errors.New("it is required")
	case len(event) > MaxKeptEvent:
		return fmt.Errorf("at most %d bytes, and it has %d", MaxKeptEvent, len(event))
	case strings.ContainsFunc(event, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Cf) }):
		return errors.New("one line, with no control or format character")
	}
	return nil
}

// options say which samples a tree holds: the built-in ones, or a set's kept example events (kept).
type options struct {
	kept bool
}

// All returns every built-in sample, in the index's order.
func All() ([]Sample, error) {
	out, err := loadFS(embedded, options{})
	if err != nil {
		return nil, fmt.Errorf("samples: %w", err)
	}
	return out, nil
}

// LoadKept reads and checks the kept example events of fsys, laid out as the built-in samples are: index.yaml, and the files under
// cases/ it names. Their rules are the built-in samples' rules, but that an entry names no recipe, builder or summary, which is
// Summary(Event, Expect); a webhook entry may carry no header; a message case needs no name; Event is one line of 1 to MaxKeptEvent
// bytes, not only white space, with no control or format character; and the index lists at most MaxKept events, none at all among
// them. As for the built-in samples, no two names may differ only in case. Every problem is reported, joined, each prefixed with
// where it is ("index.yaml: samples[2]: ...", "cases/<name>.json: ...").
func LoadKept(fsys fs.FS) ([]Sample, error) {
	return loadFS(fsys, options{kept: true})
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
func loadFS(fsys fs.FS, o options) ([]Sample, error) {
	data, err := fs.ReadFile(fsys, "index.yaml")
	if err != nil {
		return nil, err
	}
	if o.kept {
		if err := noAliases(data); err != nil {
			return nil, fmt.Errorf("index.yaml: %w", err)
		}
	}
	var idx index
	if err := config.DecodeStrict(data, &idx); err != nil {
		return nil, fmt.Errorf("index.yaml: %w", err)
	}
	switch {
	case len(idx.Samples) == 0 && !o.kept:
		return nil, errors.New("index.yaml: samples: at least one sample is required")
	case len(idx.Samples) > MaxKept && o.kept:
		return nil, fmt.Errorf("index.yaml: samples: at most %d kept example events, and it lists %d", MaxKept, len(idx.Samples))
	}
	var errs []error
	// seen holds each name, in lower case, and as the index writes it: two that differ only in case would share one file on a file
	// system that ignores case.
	seen := map[string]string{}
	out := make([]Sample, 0, len(idx.Samples))
	for i, e := range idx.Samples {
		where := fmt.Sprintf("index.yaml: samples[%d]", i)
		switch earlier, ok := seen[strings.ToLower(e.Name)]; {
		case ok && earlier == e.Name:
			errs = append(errs, fmt.Errorf("%s: name %q is used by an earlier sample", where, e.Name))
			continue
		case ok:
			errs = append(errs, fmt.Errorf("%s: name %q differs only in case from %q, an earlier sample's", where, e.Name, earlier))
			continue
		}
		seen[strings.ToLower(e.Name)] = e.Name
		s, err := load(fsys, e, o)
		if err != nil {
			errs = append(errs, prefixEach(where, err))
			continue
		}
		out = append(out, s)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// load reads the file of the sample e lists and checks both.
func load(fsys fs.FS, e entry, o options) (Sample, error) {
	problems := entryProblems(e, o)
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
		problems = append(problems, webhookProblems(e, o)...)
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
	} else {
		c, err := sampleCase(data, o)
		if err != nil {
			return Sample{}, prefixEach(s.File, err)
		}
		s.Case, s.Binding, s.Expect = c, c.Binding, *c.Expect
	}
	if o.kept {
		s.Summary = Summary(s.Event, s.Expect)
	}
	return s, nil
}

// entryProblems lists what is wrong with the name, recipe, event and summary of the entry e: a built-in sample needs a recipe and a
// summary that starts with its event, and a kept example event has neither, and an event of one line within MaxKeptEvent bytes.
func entryProblems(e entry, o options) []error {
	var problems []error
	if !sampleName.MatchString(e.Name) {
		shape := "<integration>/<event>"
		if o.kept {
			shape = "<binding>/<event>"
		}
		problems = append(problems, fmt.Errorf("name %q must be %s", e.Name, shape))
	}
	if strings.TrimSpace(e.Event) == "" {
		problems = append(problems, errors.New("event is required"))
	}
	if o.kept {
		if e.Recipe != "" {
			problems = append(problems, fieldProblem("recipe", "a kept example event has none"))
		}
		if e.Summary != "" {
			problems = append(problems, fieldProblem("summary", "a kept example event's summary is made from its event and expect; remove it"))
		}
		if e.Builder != nil {
			problems = append(problems, fieldProblem("builder", "a kept example event has none"))
		}
		if err := KeptEventProblem(e.Event); err != nil && strings.TrimSpace(e.Event) != "" { // an empty one is said above
			problems = append(problems, fieldProblem("event", "%s", err))
		}
		return problems
	}
	if e.Recipe == "" {
		problems = append(problems, errors.New("recipe is required"))
	}
	switch {
	case e.Summary == "":
		problems = append(problems, errors.New("summary is required"))
	case strings.TrimSpace(e.Event) != "" && !strings.HasPrefix(e.Summary, e.Event):
		problems = append(problems, fmt.Errorf("summary %q must start with the event, %q", e.Summary, e.Event))
	}
	return problems
}

// sampleCase parses a message sample's case, which needs, beyond what ParseCase needs of any case, a Binding, an expect and,
// for a built-in sample, a name: a kept example event's index entry says what it is.
func sampleCase(data []byte, o options) (*Case, error) {
	if o.kept {
		if err := noAliases(data); err != nil {
			return nil, err
		}
	}
	c, err := ParseCase(data)
	if err != nil {
		return nil, err
	}
	var problems []error
	if c.Name == "" && !o.kept {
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

// webhookProblems lists what is wrong with a webhook sample's entry: each that is about one field is a *v1alpha1.FieldError. A
// built-in sample carries the headers its service sends and its builder; a kept example event carries the headers it was tried
// with, none among them, and no builder (entryProblems).
func webhookProblems(e entry, o options) []error {
	var out []error
	if !namespacedName(e.Binding) {
		out = append(out, fmt.Errorf("binding %q must be namespace/name", e.Binding))
	}
	if len(e.Headers) == 0 && !o.kept {
		out = append(out, fieldProblem("headers", "at least one is required"))
	}
	for i, h := range e.Headers {
		at := fmt.Sprintf("headers[%d]", i)
		switch {
		case !headerName(h.Name):
			out = append(out, fieldProblem(at, "%q is not a header name", h.Name))
		case CredentialHeader(h.Name):
			out = append(out, fieldProblem(at, "%s is a credential header, which no input may carry (%s)", h.Name, strings.Join(CredentialHeaders(), ", ")))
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
	if !o.kept && (e.Builder == nil || e.Builder.Type == "" || len(e.Builder.Args) == 0) {
		out = append(out, fieldProblem("builder", "a type and its args are required"))
	}
	return out
}

// CredentialHeaders returns the headers no input may carry, as messages name them: the ones the webhook platform keeps out of
// fields and the delivery ID.
func CredentialHeaders() []string {
	return []string{"Authorization", "Proxy-Authorization", "Cookie"}
}

// CredentialHeader says whether name is one of CredentialHeaders, in any case.
func CredentialHeader(name string) bool {
	return slices.ContainsFunc(CredentialHeaders(), func(c string) bool { return strings.EqualFold(c, name) })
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

// errAlias is the refusal of a kept example event's file that holds a YAML anchor or alias.
var errAlias = errors.New("an anchor or an alias, which a kept example event's file may not hold: write each value out")

// noAliases is errAlias when data, a kept example event's index or case, holds a YAML anchor or alias. They are refused before the
// file is decoded, since decoding writes out every alias in full: a file of a few KiB that names one large value many times would
// take far more memory than its bound. Every document of data is read, and YAML that does not parse is refused here too: what this
// reader cannot read is not handed to another that might read it otherwise.
func noAliases(data []byte) error {
	var walk func(n *yaml.Node) bool
	walk = func(n *yaml.Node) bool {
		return n.Anchor != "" || n.Kind == yaml.AliasNode || slices.ContainsFunc(n.Content, walk)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc yaml.Node
		switch err := dec.Decode(&doc); {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("does not parse as YAML, so it is not read: %w", err)
		}
		if walk(&doc) {
			return errAlias
		}
	}
}
