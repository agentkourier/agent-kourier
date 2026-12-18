package authoring

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// ExamplesDir is the directory of a set's kept example events, inside the set's own: its index, ExamplesIndex, and the files under
// cases/ that the index names. The broker's load reads only the files directly inside the set's directory, so it never reads this
// one; agent-kourier try --examples does.
const ExamplesDir = "examples"

// ExamplesIndex is the name of the index of the kept example events among the set's files: ExamplesDir/index.yaml.
const ExamplesIndex = ExamplesDir + "/index.yaml"

// Examples are the kept example events of the set's directory as the command read them at start (Options.Examples): the index and
// each file it names, each Name under ExamplesDir ("examples/index.yaml", "examples/cases/<name>.json"); or, when they did not read,
// the problems that say why, each of tryout.PartExamples. A directory with no examples directory has neither.
type Examples struct {
	Files    []config.File
	Problems []tryout.Problem
}

// Keep keeps the person's own event as a kept example event of a Binding, with the expectation the engine's report of it gives
// (Change.Keep).
type Keep struct {
	// Object is the ID of the Binding (Object.ID) the event is kept on.
	Object string `json:"object"`
	// Description says what the event is ("a release published"): the event of its index entry, and the start of its name.
	Description string `json:"description"`
}

// Unkeep removes the kept example event called Name (Change.Unkeep).
type Unkeep struct {
	Name string `json:"name"`
}

// Rekeep writes the expectation of the kept example event called Name anew, from what it comes to now (Change.Rekeep).
type Rekeep struct {
	Name string `json:"name"`
}

// keptFile is a file of the examples directory as the session holds it, with its hash. Its bytes are never changed in place.
type keptFile struct {
	config.File
	hash [sha256.Size]byte
}

// newKeptFile is the keptFile of name and data.
func newKeptFile(name string, data []byte) keptFile {
	return keptFile{File: config.File{Name: name, Data: data}, hash: sha256.Sum256(data)}
}

// keptIndexHead is the comment at the top of the index the page writes.
const keptIndexHead = "# The example events kept for the Bindings of this directory, each with the outcome it should come to. agent-kourier try\n" +
	"# --examples checks them; the broker does not read this directory. agent-kourier ui writes this file whole when an event is kept,\n" +
	"# removed, or kept again on its page.\n"

// keptIndex is the index of kept example events as the page writes it: the built-in samples' format, less what a kept entry has none
// of (samples.LoadKept).
type keptIndex struct {
	Samples []keptEntry `yaml:"samples"`
}

// keptEntry is one entry of a keptIndex. A message case's entry has its name, kind and event alone: its case holds the rest.
type keptEntry struct {
	Name    string       `yaml:"name"`
	Kind    samples.Kind `yaml:"kind"`
	Event   string       `yaml:"event"`
	Binding string       `yaml:"binding,omitempty"`
	Headers []keptHeader `yaml:"headers,omitempty"`
	Expect  *keptExpect  `yaml:"expect,omitempty"`
}

// keptHeader is a header of a kept webhook event.
type keptHeader struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
	Read  bool   `yaml:"read,omitempty"`
}

// keptExpect is an expectation as the page writes it: samples.Expect, whose fields are written when they are set, as {} when there
// are none, so that "no field resolves" is not read as "fields are not compared".
type keptExpect struct {
	Outcome samples.Outcome `yaml:"outcome"`
	Trigger *int            `yaml:"trigger,omitempty"`
	Fields  keptFields      `yaml:"fields,omitempty"`
}

// keptFields are the fields of a keptExpect: left out only when nil.
type keptFields map[string]string

// IsZero says the fields are not set, for yaml's omitempty: an empty map is written.
func (f keptFields) IsZero() bool { return f == nil }

// keptCase is a kept message case as the page writes it: samples.Case with a keptExpect.
type keptCase struct {
	Name    string           `yaml:"name,omitempty"`
	Binding string           `yaml:"binding"`
	Message *samples.Message `yaml:"message"`
	Expect  *keptExpect      `yaml:"expect"`
}

// expectOf is s's expectation as the page writes it.
func expectOf(e samples.Expect) *keptExpect {
	out := &keptExpect{Outcome: e.Outcome, Fields: keptFields(maps.Clone(e.Fields))}
	if e.Trigger != nil {
		out.Trigger = new(*e.Trigger)
	}
	return out
}

// reportExpect is the expectation an event's report r gives: its outcome's word, the trigger that took it when the outcome names one
// (samples.Outcome.TriggerTook), and its fields as the engine compares them (tryout.Report.ExpectedFields): a webhook event's every
// field that resolved, and a message's the values its trigger extracted, when one took it.
func reportExpect(r *tryout.Report, message bool) *keptExpect {
	out := &keptExpect{Outcome: samples.Outcome(r.Outcome.Word)}
	if out.Outcome.TriggerTook() && r.Outcome.Trigger != nil {
		out.Trigger = new(*r.Outcome.Trigger)
	}
	if !message || out.Outcome.TriggerTook() {
		out.Fields = keptFields(r.ExpectedFields())
	}
	return out
}

// entryOf is the index entry of the kept event s.
func entryOf(s tryout.BuiltinSample) keptEntry {
	if s.Case != nil {
		return keptEntry{Name: s.Name, Kind: samples.KindMessage, Event: s.Event}
	}
	e := keptEntry{Name: s.Name, Kind: samples.KindWebhook, Event: s.Event, Binding: s.Binding, Expect: expectOf(s.Expect)}
	for _, h := range s.Headers {
		e.Headers = append(e.Headers, keptHeader(h))
	}
	return e
}

// caseFile is the name of the file of the kept event called name among the set's examples files: its body, or its message case.
func caseFile(name string, message bool) string {
	if message {
		return ExamplesDir + "/cases/" + name + ".yaml"
	}
	return ExamplesDir + "/cases/" + name + ".json"
}

// indexText is the text of the index of entries.
func indexText(entries []keptEntry) ([]byte, error) {
	data, err := yamlText(keptIndex{Samples: entries})
	if err != nil {
		return nil, fmt.Errorf("write the index of kept example events: %w", err)
	}
	return append([]byte(keptIndexHead), data...), nil
}

// yamlText is v as YAML, indented by two spaces.
func yamlText(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// loadKept reads the kept example events of files, the examples files of a set, as agent-kourier try --examples reads them
// (tryout.Kept): an error that is an *tryout.InputError when they do not read.
func loadKept(files []keptFile) ([]tryout.BuiltinSample, error) {
	if len(files) == 0 {
		return nil, nil
	}
	m := memFS{}
	for _, f := range files {
		m[strings.TrimPrefix(f.Name, ExamplesDir+"/")] = f.Data
	}
	return tryout.Kept(m)
}

// memFS is files in memory, by their names, for tryout.Kept to read. It reads files and lists no directory.
type memFS map[string][]byte

// Open opens the file name.
func (m memFS) Open(name string) (fs.File, error) {
	data, ok := m[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &memFile{name: name, r: bytes.NewReader(data), size: int64(len(data))}, nil
}

// ReadFile returns a copy of the bytes of the file name.
func (m memFS) ReadFile(name string) ([]byte, error) {
	data, ok := m[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return slices.Clone(data), nil
}

// memFile is a file of a memFS, open.
type memFile struct {
	name string
	r    *bytes.Reader
	size int64
}

func (f *memFile) Stat() (fs.FileInfo, error) { return memInfo{f}, nil }
func (f *memFile) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *memFile) Close() error               { return nil }

// memInfo is what Stat says of a memFile: a regular file of its size.
type memInfo struct{ f *memFile }

func (i memInfo) Name() string       { return i.f.name[strings.LastIndex(i.f.name, "/")+1:] }
func (i memInfo) Size() int64        { return i.f.size }
func (i memInfo) Mode() fs.FileMode  { return 0o444 }
func (i memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool        { return false }
func (i memInfo) Sys() any           { return nil }

var _ fs.ReadFileFS = memFS{}

// newExamples returns the examples files of e, sorted by name, with their kept events: none when e holds problems, which the session
// keeps in their place. Files that do not read as kept example events are an error.
func newExamples(e Examples) ([]keptFile, []tryout.BuiltinSample, error) {
	if len(e.Problems) > 0 || len(e.Files) == 0 {
		return nil, nil, nil
	}
	files := make([]keptFile, 0, len(e.Files))
	for _, f := range e.Files {
		if err := examplesName(f.Name); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrRefused, err)
		}
		if slices.ContainsFunc(files, func(k keptFile) bool { return k.Name == f.Name }) {
			return nil, nil, fmt.Errorf("%w: the kept example event's file %s is given twice", ErrRefused, f.Name)
		}
		files = append(files, newKeptFile(f.Name, slices.Clone(f.Data)))
	}
	slices.SortFunc(files, func(a, b keptFile) int { return cmp.Compare(a.Name, b.Name) })
	kept, err := loadKept(files)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: the kept example events do not read: %w", ErrRefused, err)
	}
	return files, kept, nil
}

// withFile is files with f in place of the file of its name, or added in name order: a new slice.
func withFile(files []keptFile, f keptFile) []keptFile {
	out := slices.DeleteFunc(slices.Clone(files), func(k keptFile) bool { return k.Name == f.Name })
	i, _ := slices.BinarySearchFunc(out, f.Name, func(k keptFile, name string) int { return cmp.Compare(k.Name, name) })
	return slices.Insert(out, i, f)
}

// withoutFile is files without the file name: a new slice.
func withoutFile(files []keptFile, name string) []keptFile {
	return slices.DeleteFunc(slices.Clone(files), func(k keptFile) bool { return k.Name == name })
}

// applyKept makes the change c of the kept example events (Keep, Unkeep or Rekeep), whose files and events it replaces. The caller
// holds the session's lock. A change the session does not take is an error that wraps ErrRefused; any other is a cancellation.
func (s *Session) applyKept(ctx context.Context, c Change) error {
	if len(s.examplesProblems) > 0 {
		return fmt.Errorf("%w: the kept example events in %s/ do not read, so none is kept, removed or kept again until they are "+
			"fixed: %s", ErrRefused, ExamplesDir, problemsText(s.examplesProblems))
	}
	var files []keptFile
	var note, name string
	var err error
	switch {
	case c.Keep != nil:
		files, name, note, err = s.keep(ctx, *c.Keep)
	case c.Unkeep != nil:
		files, err = s.unkeep(c.Unkeep.Name)
	default:
		files, err = s.rekeep(ctx, c.Rekeep.Name)
	}
	if err != nil {
		return err
	}
	if err := keptBound(files); err != nil {
		return err
	}
	kept, err := loadKept(files)
	if err != nil {
		return fmt.Errorf("%w: the event cannot be kept: %s", ErrRefused, problemsText(problemsOf(err)))
	}
	s.examples, s.kept, s.keptNote, s.keptEvent = files, kept, note, name
	if c.Keep != nil {
		// The own event is the kept one now: listed once, as kept, and the page chooses it (State.KeptEvent).
		s.own = nil
	}
	return nil
}

// rewrittenIndexProblem is the problem of kept, the kept events read at start, when the index the page writes of them anew would be
// past tryout.MaxKeptIndex, and false; or true when it would not.
func rewrittenIndexProblem(kept []tryout.BuiltinSample) (tryout.Problem, bool) {
	if len(kept) == 0 {
		return tryout.Problem{}, true
	}
	index, err := indexText(keptEntries(kept))
	if err == nil && len(index) <= tryout.MaxKeptIndex {
		return tryout.Problem{}, true
	}
	return tryout.Problem{Part: tryout.PartExamples, Message: fmt.Sprintf("index.yaml: written as the page writes it, the index would be "+
		"larger than %d MiB, the most it may be, so the page keeps, removes and keeps again no event: make it smaller (its headers, fields or descriptions)",
		tryout.MaxKeptIndex>>20)}, false
}

// keep is the examples files with the person's own event kept on the Binding k.Object as k says, the name of the kept event, and the
// note that says which headers it left out (State.KeptNote).
func (s *Session) keep(ctx context.Context, k Keep) ([]keptFile, string, string, error) {
	description := strings.TrimSpace(k.Description)
	switch {
	case s.own == nil:
		return nil, "", "", fmt.Errorf("%w: there is no event of your own to keep: try one first", ErrRefused)
	case len(s.kept) >= samples.MaxKept:
		return nil, "", "", fmt.Errorf("%w: at most %d kept example events", ErrRefused, samples.MaxKept)
	}
	if err := s.own.keepRefusal(); err != nil {
		return nil, "", "", err
	}
	if err := samples.KeptEventProblem(description); err != nil {
		return nil, "", "", fmt.Errorf("%w: what the event is: %w", ErrRefused, err)
	}
	binding, ok := bindingOf(s.files, k.Object)
	if !ok {
		return nil, "", "", fmt.Errorf("%w: the set has no Binding %s", ErrRefused, k.Object)
	}
	message := s.own.Kind == EventCase
	in := tryout.Input{Source: OwnEvent}
	if message {
		in.Case = []byte(s.own.Body)
	} else {
		body, _ := compactObject(s.own.Body) // keepRefusal held it to one JSON object
		in.Body, in.Headers, in.Webhook = body, slices.Clone(s.own.Headers), true
	}
	r, err := s.runKept(ctx, binding, in)
	if err != nil {
		return nil, "", "", err
	}
	note := ""
	if !message {
		// Only the headers the connection reads are kept, marked read: any other may carry what a real delivery sent, and none
		// changes what the event comes to. The signature header is left out too, since try does not check a signature.
		read, verify := connectionHeaders(s.files, r.Connection)
		var kept []samples.Header
		var dropped []string
		for _, h := range in.Headers {
			reads := slices.ContainsFunc(read, func(n string) bool { return strings.EqualFold(n, h.Name) })
			if !reads || verify != "" && strings.EqualFold(h.Name, verify) {
				dropped = append(dropped, h.Name)
				continue
			}
			h.Read = true
			kept = append(kept, h)
		}
		if len(dropped) > 0 {
			before := reportExpect(r, false)
			in.Headers = kept
			if r, err = s.runKept(ctx, binding, in); err != nil {
				return nil, "", "", err
			}
			if after := reportExpect(r, false); !reflect.DeepEqual(before, after) {
				return nil, "", "", fmt.Errorf("%w: a kept event keeps only the headers its connection reads for a field or the delivery, never "+
					"the signature, and without %s the event does not come to what it comes to with %s: %s", ErrRefused,
					strings.Join(dropped, ", "), them(dropped), expectChange(before, after))
			}
			note = "Kept without " + strings.Join(dropped, ", ") + ": a kept event keeps only the headers its connection reads " +
				"for a field or the delivery, and never the signature."
		}
	}
	name := samples.KeptName(binding, description, s.takenNames())
	expect := reportExpect(r, message)
	entries := keptEntries(s.kept)
	var file keptFile
	if message {
		c, err := samples.ParseCase(in.Case)
		if err != nil { // the run parsed it
			return nil, "", "", fmt.Errorf("%w: the case does not parse: %w", ErrRefused, err)
		}
		data, err := yamlText(keptCase{Name: c.Name, Binding: binding, Message: c.Message, Expect: expect})
		if err != nil {
			return nil, "", "", fmt.Errorf("write the case of %s: %w", name, err)
		}
		file = newKeptFile(caseFile(name, true), data)
		entries = append(entries, keptEntry{Name: name, Kind: samples.KindMessage, Event: description})
	} else {
		e := keptEntry{Name: name, Kind: samples.KindWebhook, Event: description, Binding: binding, Expect: expect}
		for _, h := range in.Headers {
			e.Headers = append(e.Headers, keptHeader(h))
		}
		file = newKeptFile(caseFile(name, false), in.Body)
		entries = append(entries, e)
	}
	index, err := indexText(entries)
	if err != nil {
		return nil, "", "", err
	}
	out := withFile(withFile(s.examples, newKeptFile(ExamplesIndex, index)), file)
	if err := readsBack(out, name, description, expect); err != nil {
		return nil, "", "", err
	}
	return out, name, note, nil
}

// keepRefusal is why Keep never keeps e, whatever the set: an error that wraps ErrRefused for a Slack message's JSON, a credential
// header, or a webhook body that is not one JSON object; nil for an event Keep may keep.
func (e Event) keepRefusal() error {
	if e.Kind == EventSlackJSON {
		return fmt.Errorf("%w: a Slack message's JSON is not kept: write it as a message case to keep it", ErrRefused)
	}
	for _, h := range e.Headers {
		if samples.CredentialHeader(h.Name) {
			return fmt.Errorf("%w: %s is a credential header, which a kept event may not carry (%s): take it out of the event", ErrRefused,
				h.Name, strings.Join(samples.CredentialHeaders(), ", "))
		}
	}
	if _, ok := compactObject(e.Body); e.Kind != EventCase && !ok {
		return fmt.Errorf("%w: the body is not one JSON object, which a kept webhook event's body must be", ErrRefused)
	}
	return nil
}

// compactObject is body written compact, and true, when it is one JSON object; false otherwise.
func compactObject(body string) ([]byte, bool) {
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(body)); err != nil || !jsonObject(b.Bytes()) {
		return nil, false
	}
	return b.Bytes(), true
}

// unkeep is the examples files without the kept event called name.
func (s *Session) unkeep(name string) ([]keptFile, error) {
	i := slices.IndexFunc(s.kept, func(k tryout.BuiltinSample) bool { return k.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("%w: there is no kept example event %s", ErrRefused, name)
	}
	index, err := indexText(slices.Delete(keptEntries(s.kept), i, i+1))
	if err != nil {
		return nil, err
	}
	return withoutFile(withFile(s.examples, newKeptFile(ExamplesIndex, index)), caseFile(name, s.kept[i].Case != nil)), nil
}

// rekeep is the examples files with the expectation of the kept event called name written from what it comes to now. A name that
// no kept event has but a built-in sample for a Binding of the set does is kept as a new kept event (rekeepBuiltin).
func (s *Session) rekeep(ctx context.Context, name string) ([]keptFile, error) {
	i := slices.IndexFunc(s.kept, func(k tryout.BuiltinSample) bool { return k.Name == name })
	if i < 0 {
		return s.rekeepBuiltin(ctx, name)
	}
	k := s.kept[i]
	r, err := s.runKept(ctx, k.Binding, k.Input())
	if err != nil {
		return nil, err
	}
	message := k.Case != nil
	expect := reportExpect(r, message)
	var out []keptFile
	if message {
		data, err := caseText(k, expect)
		if err != nil {
			return nil, err
		}
		out = withFile(s.examples, newKeptFile(caseFile(name, true), data))
	} else {
		entries := keptEntries(s.kept)
		entries[i].Expect = expect
		index, err := indexText(entries)
		if err != nil {
			return nil, err
		}
		out = withFile(s.examples, newKeptFile(ExamplesIndex, index))
	}
	if err := readsBack(out, name, k.Event, expect); err != nil {
		return nil, err
	}
	return out, nil
}

// rekeepBuiltin is the examples files with the built-in sample called name kept, under its own name, with its body and headers and
// the expectation of what it comes to now, as Keep writes one (reportExpect): the way a set that holds no copy of its recipe's samples
// (recipeExamples) keeps one that misses. Only a sample for a Binding of the set is kept, and only while the set holds fewer than
// samples.MaxKept kept events; another name is refused, as no kept event.
func (s *Session) rekeepBuiltin(ctx context.Context, name string) ([]keptFile, error) {
	i := slices.IndexFunc(s.samples, func(b tryout.BuiltinSample) bool { return b.Name == name })
	if i < 0 || !hasBinding(s.files, s.samples[i].Binding) {
		return nil, fmt.Errorf("%w: there is no kept example event %s", ErrRefused, name)
	}
	if len(s.kept) >= samples.MaxKept {
		return nil, fmt.Errorf("%w: at most %d kept example events", ErrRefused, samples.MaxKept)
	}
	b := s.samples[i]
	r, err := s.runKept(ctx, b.Binding, b.Input())
	if err != nil {
		return nil, err
	}
	expect := reportExpect(r, b.Case != nil)
	files, err := withCopies(s.examples, keptEntries(s.kept), []tryout.BuiltinSample{b}, []*keptExpect{expect})
	if err != nil {
		return nil, err
	}
	if err := readsBack(files, name, b.Event, expect); err != nil {
		return nil, err
	}
	return files, nil
}

// recipeExamples are the examples files and kept events of the set when the recipe called recipe takes its place over kept, the kept
// events the directory has, read from s.examplesSaved: those, and after them a copy of each built-in sample of the recipe, in the
// index's order, under the sample's own name, with its body, headers and expectation, so that the recipe's examples are the person's
// from then on, follow a move, and are saved with the set. A sample whose name a kept event has, in any case, or whose file the
// directory already holds, is not copied: the kept one stays as it is. While the kept events of the directory do not read the session
// holds none, and nothing is copied. Copies that would pass the bounds of kept events (keptBound, samples.MaxKept), or would not read
// back as they were written, are an error that wraps ErrRefused, and nothing is copied.
func (s *Session) recipeExamples(recipe string, kept []tryout.BuiltinSample) ([]keptFile, []tryout.BuiltinSample, error) {
	if len(s.examplesProblems) > 0 {
		return s.examplesSaved, kept, nil
	}
	var copies []tryout.BuiltinSample
	var expects []*keptExpect
	for _, b := range s.samples {
		taken := slices.ContainsFunc(kept, func(k tryout.BuiltinSample) bool { return strings.EqualFold(k.Name, b.Name) }) ||
			slices.ContainsFunc(s.examplesSaved, func(f keptFile) bool { return strings.EqualFold(f.Name, caseFile(b.Name, b.Case != nil)) })
		if b.Recipe != recipe || taken {
			continue
		}
		copies, expects = append(copies, b), append(expects, expectOf(b.Expect))
	}
	if len(copies) == 0 {
		return s.examplesSaved, kept, nil
	}
	files, err := withCopies(s.examplesSaved, keptEntries(kept), copies, expects)
	if err != nil {
		return nil, nil, fmt.Errorf("the recipe's example events cannot be kept: %w", err)
	}
	all, err := loadKept(files)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: the recipe's example events cannot be kept: %s", ErrRefused, problemsText(problemsOf(err)))
	}
	for i, b := range copies {
		j := slices.IndexFunc(all, func(k tryout.BuiltinSample) bool { return k.Name == b.Name })
		if j < 0 || all[j].Event != b.Event || !reflect.DeepEqual(expectOf(all[j].Expect), expects[i]) {
			return nil, nil, fmt.Errorf("%w: the recipe's example events cannot be kept: %s would not read back as it was written", ErrRefused, b.Name)
		}
	}
	return files, all, nil
}

// withCopies is files, the examples files whose index lists entries, with each built-in sample of copies added after them as a kept
// event, under its own name, with its body or case, its headers, and the expectation of the same place in expects; the index is
// written anew, and the files are held to the bounds try --examples reads them to (keptBound).
func withCopies(files []keptFile, entries []keptEntry, copies []tryout.BuiltinSample, expects []*keptExpect) ([]keptFile, error) {
	for i, b := range copies {
		e := entryOf(b)
		message := b.Case != nil
		data := b.Input().Body
		if message {
			var err error
			if data, err = caseText(b, expects[i]); err != nil {
				return nil, err
			}
		} else {
			e.Expect = expects[i]
		}
		entries = append(entries, e)
		files = withFile(files, newKeptFile(caseFile(b.Name, message), data))
	}
	index, err := indexText(entries)
	if err != nil {
		return nil, err
	}
	files = withFile(files, newKeptFile(ExamplesIndex, index))
	if err := keptBound(files); err != nil {
		return nil, err
	}
	return files, nil
}

// hasBinding says whether the objects of files hold a Binding called name, "namespace/name".
func hasBinding(files []config.File, name string) bool {
	return slices.ContainsFunc(Objects(files), func(o Object) bool {
		return o.Kind == kindBinding && v1alpha1.NamespacedName(o.Namespace, o.Name) == name
	})
}

// caseText is the text of the case file of the kept message case k with the expectation expect.
func caseText(k tryout.BuiltinSample, expect *keptExpect) ([]byte, error) {
	data, err := yamlText(keptCase{Name: k.Case.Name, Binding: k.Case.Binding, Message: k.Case.Message, Expect: expect})
	if err != nil {
		return nil, fmt.Errorf("write the case of %s: %w", k.Name, err)
	}
	return data, nil
}

// followMove returns the examples files and kept events that the edit e, which made after of the set's files, leaves: those of the
// session, unless e moves a trigger of a Binding (a MoveItem of its spec.chat.triggers[i]) and changes the Binding's file. Then each kept
// event of that Binding whose expectation names one of the two triggers names the other, and the files are written anew, as a rekeep
// writes them (in the index, or a message case's own file), and held to the same bounds; nothing else of them changes, and no event
// is run. A built-in sample is not the person's and does not follow; the copy of it a recipe keeps (recipeExamples) does. A move made
// while the kept events do not read, whose expectations could not follow it, is refused, and so is one whose files would not read back
// with the new expectations.
func (s *Session) followMove(e EditChange, after []config.File) ([]keptFile, []tryout.BuiltinSample, error) {
	binding, from, to, ok := movedTrigger(s.files, e)
	if !ok || slices.EqualFunc(s.files, after, func(a, b config.File) bool { return a.Name == b.Name && bytes.Equal(a.Data, b.Data) }) {
		return s.examples, s.kept, nil
	}
	if len(s.examplesProblems) > 0 {
		return nil, nil, fmt.Errorf("%w: the kept example events in %s/ do not read, so no trigger moves until they are fixed: their "+
			"expectations name triggers by their place, which a move changes: %s", ErrRefused, ExamplesDir, problemsText(s.examplesProblems))
	}
	files, entries, index := s.examples, keptEntries(s.kept), false
	moved := map[string]*keptExpect{}
	for i, k := range s.kept {
		if k.Binding != binding || k.Expect.Trigger == nil || (*k.Expect.Trigger != from && *k.Expect.Trigger != to) {
			continue
		}
		expect := expectOf(k.Expect)
		expect.Trigger = new(from + to - *k.Expect.Trigger)
		moved[k.Name] = expect
		if k.Case == nil {
			entries[i].Expect, index = expect, true
			continue
		}
		data, err := caseText(k, expect)
		if err != nil {
			return nil, nil, err
		}
		files = withFile(files, newKeptFile(caseFile(k.Name, true), data))
	}
	if len(moved) == 0 {
		return s.examples, s.kept, nil
	}
	if index {
		data, err := indexText(entries)
		if err != nil {
			return nil, nil, err
		}
		files = withFile(files, newKeptFile(ExamplesIndex, data))
	}
	if err := keptBound(files); err != nil {
		return nil, nil, err
	}
	kept, err := loadKept(files)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: the kept example events cannot follow the trigger: %s", ErrRefused, problemsText(problemsOf(err)))
	}
	for _, k := range kept {
		if want, ok := moved[k.Name]; ok && !reflect.DeepEqual(expectOf(k.Expect), want) {
			return nil, nil, fmt.Errorf("%w: the kept example events cannot follow the trigger: %s would not read back as it was written",
				ErrRefused, k.Name)
		}
	}
	return files, kept, nil
}

// movedTrigger says which triggers the edit e of files swaps: the Binding's name, "namespace/name", and the two indexes, and true;
// false when e is no MoveItem of a Binding's spec.chat.triggers[i] to an index.
func movedTrigger(files []config.File, e EditChange) (binding string, from, to int, ok bool) {
	if e.Edit.Op != MoveItem {
		return "", 0, 0, false
	}
	if from, ok = triggerItem(e.Edit.Path); !ok {
		return "", 0, 0, false
	}
	if to, ok = itemIndex(e.Edit.Value); !ok {
		return "", 0, 0, false
	}
	binding, ok = bindingOf(files, e.Object)
	return binding, from, to, ok
}

// triggerItem is the index of the trigger that path names as written, spec.chat.triggers[i], and false for any other path.
func triggerItem(path string) (int, bool) {
	p := steps(path)
	if formatPath(p) != path || len(p) != 4 || p[0].key != "spec" || p[1].key != "chat" || p[2].key != "triggers" || p[3].key != "" {
		return 0, false
	}
	return p[3].index, true
}

// keptBound is an error that wraps ErrRefused when a file of files is past the bound try --examples reads it to: the index past
// tryout.MaxKeptIndex, a body past tryout.MaxBody, a message case past tryout.MaxCaseBytes.
func keptBound(files []keptFile) error {
	for _, f := range files {
		bound, what := tryout.MaxCaseBytes, "a kept message case"
		switch {
		case f.Name == ExamplesIndex:
			bound, what = tryout.MaxKeptIndex, "the index of kept example events"
		case strings.HasSuffix(f.Name, ".json"):
			bound, what = tryout.MaxBody, "a kept webhook body"
		}
		if len(f.Data) > bound {
			return fmt.Errorf("%w: %s would be larger than %d MiB, the most it may be", ErrRefused, what, bound>>20)
		}
	}
	return nil
}

// readsBack is an error unless files read back as kept events (loadKept) among which the one called name has the event and the
// expectation it was written with: a value the YAML writer would change on the way is refused, and nothing is kept.
func readsBack(files []keptFile, name, event string, expect *keptExpect) error {
	kept, err := loadKept(files)
	if err != nil {
		return fmt.Errorf("%w: the event cannot be kept: %s", ErrRefused, problemsText(problemsOf(err)))
	}
	i := slices.IndexFunc(kept, func(k tryout.BuiltinSample) bool { return k.Name == name })
	if i < 0 || kept[i].Event != event || !reflect.DeepEqual(expectOf(kept[i].Expect), expect) {
		return fmt.Errorf("%w: the event cannot be kept: its file would not read back as it was written", ErrRefused)
	}
	return nil
}

// runKept runs in against the Binding binding, as a check runs an event. A request the engine does not run is refused with its
// problems.
func (s *Session) runKept(ctx context.Context, binding string, in tryout.Input) (*tryout.Report, error) {
	r, err := tryout.Run(ctx, tryout.RunRequest{Config: s.files, Binding: binding, Input: in})
	var ie *tryout.InputError
	switch {
	case errors.As(err, &ie):
		return nil, fmt.Errorf("%w: the event does not run on the Binding %s: %s", ErrRefused, binding, problemsText(ie.Problems))
	case err != nil:
		return nil, fmt.Errorf("try the event on %s: %w", binding, err)
	}
	return r, nil
}

// takenNames are the names a new kept event's may not be: those of the kept events, and of the built-in samples, which share the
// list of events on the page.
func (s *Session) takenNames() []string {
	out := make([]string, 0, len(s.kept)+len(s.samples))
	for _, k := range s.kept {
		out = append(out, k.Name)
	}
	for _, b := range s.samples {
		out = append(out, b.Name)
	}
	return out
}

// keptEntries are the index entries of kept, in order: a new slice.
func keptEntries(kept []tryout.BuiltinSample) []keptEntry {
	out := make([]keptEntry, 0, len(kept)+1)
	for _, k := range kept {
		out = append(out, entryOf(k))
	}
	return out
}

// jsonObject says whether data, valid JSON, is one object.
func jsonObject(data []byte) bool {
	var obj map[string]json.RawMessage
	return json.Unmarshal(data, &obj) == nil && obj != nil
}

// bindingOf is the name, "namespace/name", of the Binding whose ID is id among the objects of files, and whether there is one.
func bindingOf(files []config.File, id string) (string, bool) {
	for _, o := range Objects(files) {
		if o.ID == id && o.Kind == kindBinding && o.Namespace != "" && o.Name != "" {
			return v1alpha1.NamespacedName(o.Namespace, o.Name), true
		}
	}
	return "", false
}

// connectionHeaders are the headers the webhook ChatConnection called name, "namespace/name", in files reads, as its document writes
// them: read, those of its fields (spec.webhook.fields[].header) and of the delivery (spec.webhook.delivery.header), and verify, that
// of the signature (spec.webhook.verify.header). None when it has none, or its document does not decode.
func connectionHeaders(files []config.File, name string) (read []string, verify string) {
	for _, f := range files {
		for _, d := range parseFile(f.Data) {
			if d.object(f.Name).ID != kindChatConnection+"/"+name {
				continue
			}
			var cc v1alpha1.ChatConnection
			if d.root == nil || sigsyaml.Unmarshal(d.Data, &cc) != nil || cc.Spec.Webhook == nil {
				return nil, ""
			}
			w := cc.Spec.Webhook
			for _, field := range w.Fields {
				if field.Header != "" {
					read = append(read, field.Header)
				}
			}
			if w.Delivery != nil && w.Delivery.Header != "" {
				read = append(read, w.Delivery.Header)
			}
			return read, w.Verify.Header
		}
	}
	return nil, ""
}

// them is "it" for one of names, and "them" for more.
func them(names []string) string {
	if len(names) == 1 {
		return "it"
	}
	return "them"
}

// expectChange says how after, what an event comes to, differs from before, what it came to.
func expectChange(before, after *keptExpect) string {
	switch {
	case before.Outcome != after.Outcome:
		return fmt.Sprintf("it comes to %s, not %s", after.Outcome, before.Outcome)
	case !reflect.DeepEqual(before.Trigger, after.Trigger):
		return "another trigger takes it"
	}
	names := map[string]bool{}
	for k := range before.Fields {
		names[k] = true
	}
	for k := range after.Fields {
		names[k] = true
	}
	var differ []string
	for _, k := range slices.Sorted(maps.Keys(names)) {
		b, inBefore := before.Fields[k]
		a, inAfter := after.Fields[k]
		if inBefore != inAfter || a != b {
			differ = append(differ, k)
		}
	}
	return "the fields " + strings.Join(differ, ", ") + " differ"
}

// problemsOf are the problems of err, an *tryout.InputError, or one problem of the examples that says err.
func problemsOf(err error) []tryout.Problem {
	var ie *tryout.InputError
	if errors.As(err, &ie) {
		return ie.Problems
	}
	return []tryout.Problem{{Part: tryout.PartExamples, Message: err.Error()}}
}

// problemsText is problems in one line, each as a preview's warning says one (problemText).
func problemsText(problems []tryout.Problem) string {
	parts := make([]string, len(problems))
	for i, p := range problems {
		parts[i] = problemText(p)
	}
	return strings.Join(parts, "; ")
}

// examplesDirty says whether files, the examples files of the set, differ from saved, those the directory had when they were read or
// last saved: a file changed, added or removed.
func examplesDirty(files, saved []keptFile) bool {
	return !slices.EqualFunc(files, saved, func(a, b keptFile) bool { return a.Name == b.Name && a.hash == b.hash })
}
