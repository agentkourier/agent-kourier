package authoring

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The errors of a Session.
var (
	// ErrStale is the error of a change made against a revision of the set that is not the current one: the change is refused,
	// and the set is as it was.
	ErrStale = errors.New("the set has changed since that revision")
	// ErrRefused is wrapped by the error of a change, or of a set given to New, that the session does not take: the error says why,
	// and the set is as it was.
	ErrRefused = errors.New("refused")
	// ErrSuperseded is the cause of a check that a newer one replaced (Session.State): its answer is not given. A change, a preview
	// or a save that was refused as stale, and whose check was replaced, is still refused: Session.Current says where the set is.
	ErrSuperseded = errors.New("a newer check replaced this one")
)

// Options are what a Session is told of the command that runs it.
type Options struct {
	// Agent is what the agent check (Session.CheckAgent) reads and calls. Nil when the command was not given both, and the check is
	// not offered (State.AgentCheck).
	Agent *AgentOptions
	// Dir is the directory the files were read from, and the one Preview reads and Save writes: the command's --config. Empty for
	// none, and then neither runs.
	Dir string
	// Create says the directory did not exist when the files were read: Save makes it.
	Create bool
	// Examples are the kept example events of the directory, as the command read them at start: none for a directory with none.
	Examples Examples
}

// Session is the set of config files a person is writing, held in memory, with the checks of it: the broker's own, through the
// engine of agent-kourier try (tryout). A change names the revision it was made against and advances it. The session also holds at
// most one event of the person's own, for the run.
//
// It is safe for concurrent use. A change is applied whole or not at all, and a check (State) reads the set as it was when the check
// began, so that a change made meanwhile, or the cancellation of the check, leaves nothing half done. One check runs at a time: a
// newer one cancels the one in flight, with the cause ErrSuperseded, and starts once it has stopped.
type Session struct {
	opts Options
	// samples are the built-in samples, read once: they are fixed in the binary.
	samples []tryout.BuiltinSample
	// fs is what Preview and Save read and write the directory with: the system's, or a test's that fails a step.
	fs fileSystem

	mu sync.Mutex
	// files are the set, sorted by name. The bytes of a file are never changed in place: a change gives the file new ones, so
	// that a check may read them without the lock.
	files    []config.File
	revision int64
	// disk is the hash of each file as it was read from the directory, or as the last save wrote it, by name. It is never changed in
	// place, for the same reason: a save gives the session a new map. While it is empty, a recipe or an empty start may take the set's
	// place (replaceable).
	disk map[string][sha256.Size]byte
	// start counts the changes that took the set's place (State.Start).
	start int64
	// added is the recipe that each file the add form wrote a ChatConnection to was added from, by the file's name, for the run: it is
	// in no file, so a set read from the directory again has none. A change that takes the set's place empties it. As disk, it is
	// never changed in place.
	added map[string]string
	own   *Event
	// examples are the files of the set's kept example events (ExamplesDir), sorted by name, and kept the events they hold, in their
	// index's order (tryout.Kept). examplesSaved are those files as the directory had them when they were read, or as the last save
	// wrote them. None of the three is changed in place: a change gives the session new ones.
	examples      []keptFile
	kept          []tryout.BuiltinSample
	examplesSaved []keptFile
	// examplesProblems are why the kept example events did not read at start (Options.Examples): while there are any, the session holds
	// no kept event, takes no change of them, and a save writes nothing under ExamplesDir.
	examplesProblems []tryout.Problem
	// keptNote is what the last change said besides making it (State.KeptNote), and keptEvent the name of the event it kept
	// (State.KeptEvent): set by a Keep, and emptied by every change.
	keptNote  string
	keptEvent string
	// check is the check in flight, nil when there is none.
	check *inFlight
	// agentChecks are the AgentBackends, by ID, whose agent is being checked: at most MaxAgentChecks.
	agentChecks map[string]bool
}

// inFlight is a check that is running: how to cancel it, and a channel closed when it has stopped.
type inFlight struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// New returns a session over files, the config files as they were read from the directory (nil for a directory with none), at
// revision 1, and the kept example events of opts.Examples. It keeps copies of them. Two files of one name, files past the engine's
// bounds (tryout.MaxConfigFiles and tryout.MaxConfigBytes), and kept example event files that do not read as such (tryout.Kept), are
// refused with an error that wraps ErrRefused. Agent options with no reader, or whose URL is not a loopback URL
// (tryout.LoopbackProblem), are an error.
func New(files []config.File, opts Options) (*Session, error) {
	if err := opts.Agent.valid(); err != nil {
		return nil, fmt.Errorf("start a session: %w", err)
	}
	all, err := tryout.Samples()
	if err != nil {
		return nil, fmt.Errorf("start a session: %w", err)
	}
	s := &Session{opts: opts, samples: all, fs: osFS{}, revision: 1, disk: map[string][sha256.Size]byte{}, agentChecks: map[string]bool{}}
	for _, f := range files {
		if _, dup := s.disk[f.Name]; dup {
			return nil, fmt.Errorf("start a session: %w: file %s is given more than once", ErrRefused, f.Name)
		}
		s.disk[f.Name] = sha256.Sum256(f.Data)
		s.files = append(s.files, config.File{Name: f.Name, Data: slices.Clone(f.Data)})
	}
	if err := withinBounds(s.files); err != nil {
		return nil, fmt.Errorf("start a session: %w", err)
	}
	slices.SortFunc(s.files, func(a, b config.File) int { return cmp.Compare(a.Name, b.Name) })
	if s.examples, s.kept, err = newExamples(opts.Examples); err != nil {
		return nil, fmt.Errorf("start a session: %w", err)
	}
	s.examplesProblems = slices.Clone(opts.Examples.Problems)
	if p, ok := rewrittenIndexProblem(s.kept); !ok {
		// Every kept change writes the index anew: one that would not fit is no change the page can make, so none is offered.
		s.examples, s.kept, s.examplesProblems = nil, nil, []tryout.Problem{p}
	}
	s.examplesSaved = s.examples
	s.opts.Examples = Examples{}
	return s, nil
}

// Change is one change to the set. Exactly one of its fields is set.
type Change struct {
	// ReplaceFile replaces the text of a file of the set.
	ReplaceFile *ReplaceFile `json:"replaceFile,omitempty"`
	// UseRecipe makes the files of the recipe of this name (recipes.Lookup) the set, in place of all its files. Only a set that may be
	// replaced takes it (replaceable).
	UseRecipe string `json:"useRecipe,omitempty"`
	// EmptySet makes the set empty: it has no file after it. As UseRecipe, only a set that may be replaced takes it.
	EmptySet bool `json:"emptySet,omitempty"`
	// Edit is an edit of a Binding's form, or of the form of a webhook connection's fields. It is not read from JSON as it stands, since its value is a Go value (Edit.Value): the
	// page's handler builds it.
	Edit *EditChange `json:"-"`
	// Add adds an object to the set, in a new file (Add).
	Add *Add `json:"add,omitempty"`
	// Keep keeps the person's own event as a kept example event of a Binding, Unkeep removes a kept example event, and Rekeep writes
	// a kept example event's expectation anew from what it comes to now. Each runs the event through the engine, and each changes the
	// kept example events' files (ExamplesDir) alone.
	Keep   *Keep   `json:"keep,omitempty"`
	Unkeep *Unkeep `json:"unkeep,omitempty"`
	Rekeep *Rekeep `json:"rekeep,omitempty"`
}

// EditChange is the change that makes Edit in the document of the object whose ID is Object (Object.ID): the first object of the
// set with that ID, the one whose form State gives. The object is a Binding, or a webhook ChatConnection whose edit is in its
// spec.webhook.fields (hasForm); any other is refused with ErrBadEdit. Edit.Document is that document's number, whatever the edit gives. An edit with an
// empty path is refused with ErrBadEdit: that path is the document's root, which holds no value of the form, and the form gives it to
// an entry whose key cannot be written in a path.
type EditChange struct {
	Object string
	Edit   Edit
}

// ReplaceFile is the change that gives the file Name the text Text.
type ReplaceFile struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Apply applies c to the set when revision is the set's current one, and returns the new revision. A revision that is not the
// current one is ErrStale. A change the session does not take is an error that wraps ErrRefused: a change that is not exactly one
// change, a file the set does not have, a recipe that is no recipe, a recipe or an empty start on a set that may not be replaced
// (replaceable), and a set past the engine's bounds on config files (tryout.MaxConfigFiles, tryout.MaxConfigBytes). An edit that cannot be made in place is an error that wraps
// ErrNotLocal, and one that does not fit the document, or names an object or a path of the set that no form edits (hasForm), wraps ErrBadEdit.
// A change of the kept example events (Keep, Unkeep, Rekeep) the session does not take wraps ErrRefused and says why. A trigger moved
// (a MoveItem of a Binding's spec.chat.triggers[i]) rewrites, in the same change, the expectation of each kept example event of the
// Binding that names either of the two triggers, so that it names its trigger's new place (followMove); a move made while the kept
// events do not read, or whose rewrite they would not read back, is refused, and wraps ErrRefused. On any error the
// set, its kept example events and its revision are as they were. A recipe or an empty start that takes the set's place puts the
// kept example events back as the directory had them when they were read or last saved: those kept or removed since are of the set
// replaced. A recipe then keeps a copy of each of its built-in samples beside them (recipeExamples); one whose copies do not fit is
// refused, and wraps ErrRefused.
func (s *Session) Apply(ctx context.Context, revision int64, c Change) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("apply a change: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if revision != s.revision {
		return 0, fmt.Errorf("apply a change against revision %d, the set is at %d: %w", revision, s.revision, ErrStale)
	}
	s.keptNote, s.keptEvent = "", ""
	if countSet(c) == 1 && (c.Keep != nil || c.Unkeep != nil || c.Rekeep != nil) {
		if err := s.applyKept(ctx, c); err != nil {
			return 0, fmt.Errorf("apply a change: %w", err)
		}
		s.revision++
		return s.revision, nil
	}
	// The disk is read under the lock that a save holds to change it: a save that came first is seen, and one that comes after is of
	// the revision before this change, and stale.
	files, err := applied(s.files, c, replaceable(s.files, s.disk))
	if err != nil {
		return 0, fmt.Errorf("apply a change: %w", err)
	}
	if err := withinBounds(files); err != nil {
		return 0, fmt.Errorf("apply a change: %w", err)
	}
	examples, kept := s.examples, s.kept
	if c.Edit != nil {
		// A trigger moved takes the kept example events of its Binding with it, in this change or not at all.
		if examples, kept, err = s.followMove(*c.Edit, files); err != nil {
			return 0, fmt.Errorf("apply a change: %w", err)
		}
	}
	switch {
	case c.UseRecipe != "" || c.EmptySet:
		// The kept events are read first, so that a failure leaves the session as it was.
		kept, err := loadKept(s.examplesSaved) // they read when they were read or saved
		if err != nil {
			return 0, fmt.Errorf("apply a change: read the kept example events again: %w", err)
		}
		examples := s.examplesSaved
		if c.UseRecipe != "" {
			if examples, kept, err = s.recipeExamples(c.UseRecipe, kept); err != nil {
				return 0, fmt.Errorf("apply a change: %w", err)
			}
		}
		s.start++
		s.added = nil
		s.examples, s.kept = examples, kept
	case c.Add != nil:
		s.added = addedFrom(s.added, s.files, files, c.Add.recipe())
	case c.Edit != nil:
		s.examples, s.kept = examples, kept
	}
	s.files = files
	s.revision++
	return s.revision, nil
}

// Current returns where the set is now, read under the session's lock with no check of it: its revision, and its start (State.Start).
// It is what the page is told of a change, a preview or a save of an old revision whose check a newer one replaced (ErrSuperseded),
// in place of the State that check did not give.
func (s *Session) Current() (revision, start int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revision, s.start
}

// replaceable says whether a recipe or an empty start may take the place of files, the set, whose files on disk are disk: while the
// set is empty, or the directory holds no file that the session read or saved. Every recipe has the same file names, so another one
// over files on disk would be saved over them, and files added beside the first would stay with it as a mixed set. No file on disk is
// ever removed.
func replaceable(files []config.File, disk map[string][sha256.Size]byte) bool {
	return len(files) == 0 || len(disk) == 0
}

// applied returns the files that c makes of files, a new slice, sorted by name, which leaves files as they are. replace says whether a
// recipe or an empty start may take the place of files (replaceable).
func applied(files []config.File, c Change, replace bool) ([]config.File, error) {
	switch {
	case countSet(c) != 1:
		return nil, fmt.Errorf("%w: a change makes exactly one change", ErrRefused)
	case c.Edit != nil:
		return edited(files, *c.Edit)
	case c.Add != nil:
		return added(files, *c.Add)
	case c.ReplaceFile != nil:
		i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == c.ReplaceFile.Name })
		if i < 0 {
			return nil, fmt.Errorf("%w: the set has no file %s", ErrRefused, quoted(c.ReplaceFile.Name))
		}
		out := slices.Clone(files)
		out[i] = config.File{Name: c.ReplaceFile.Name, Data: []byte(c.ReplaceFile.Text)}
		return out, nil
	}
	// What is left takes the set's place: a recipe, or an empty start.
	if !replace {
		return nil, fmt.Errorf("%w: the directory holds these files, which this run read or saved, and a recipe or an empty start "+
			"replaces only a set that no directory holds: for another set, start agent-kourier ui with another --config directory", ErrRefused)
	}
	if c.EmptySet {
		return []config.File{}, nil
	}
	r, ok := recipes.Lookup(c.UseRecipe)
	if !ok {
		return nil, fmt.Errorf("%w: there is no recipe %s", ErrRefused, quoted(c.UseRecipe))
	}
	return r.Files, nil // sorted by name, and a copy of their own
}

// addedFrom returns added with the file that an add made, the one of after that before does not have, as added from recipe, or with
// no entry for it when recipe is "": a new map, which leaves added as it is.
func addedFrom(added map[string]string, before, after []config.File, recipe string) map[string]string {
	out := maps.Clone(added)
	if out == nil {
		out = map[string]string{}
	}
	for _, f := range after {
		if !slices.ContainsFunc(before, func(b config.File) bool { return b.Name == f.Name }) {
			if recipe == "" {
				delete(out, f.Name)
			} else {
				out[f.Name] = recipe
			}
		}
	}
	return out
}

// countSet is how many of c's changes are set.
func countSet(c Change) int {
	n := 0
	for _, set := range []bool{c.ReplaceFile != nil, c.UseRecipe != "", c.EmptySet, c.Edit != nil, c.Add != nil, c.Keep != nil, c.Unkeep != nil,
		c.Rekeep != nil} {
		if set {
			n++
		}
	}
	return n
}

// edited returns the files that the edit e makes of files, a new slice, which leaves files as they are.
func edited(files []config.File, e EditChange) ([]config.File, error) {
	objects := Objects(files)
	i := slices.IndexFunc(objects, func(o Object) bool { return o.ID == e.Object })
	switch {
	case i < 0:
		return nil, fmt.Errorf("%w: the set has no object %s", ErrBadEdit, quoted(e.Object))
	case e.Edit.Path == "":
		return nil, fmt.Errorf("%w: the form names no value at the document's root", ErrBadEdit)
	}
	o := objects[i]
	f := slices.IndexFunc(files, func(f config.File) bool { return f.Name == o.File })
	if !hasForm(o, files[f].Data, e.Edit) {
		which := "only a Binding and a webhook connection's fields and thread have a form"
		if e.Edit.Op == MoveItem {
			which = "only a Binding's triggers move"
		}
		return nil, fmt.Errorf("%w: %s at %s is in no form: %s", ErrBadEdit, e.Object, quoted(e.Edit.Path), which)
	}
	edit := e.Edit
	edit.Document = o.Document
	data, err := edit.Apply(files[f].Data)
	if err != nil {
		return nil, fmt.Errorf("edit %s in %s: %w", e.Object, o.File, err)
	}
	out := slices.Clone(files)
	out[f] = config.File{Name: o.File, Data: data}
	return out, nil
}

// hasForm says whether the edit e, of the object o in the file whose text is data, is one that a form makes: a move (MoveItem) of a
// Binding's trigger, and no other move; any other edit of a Binding; and, of a ChatConnection whose document writes
// spec.platform: webhook, an edit inside an item of spec.webhook.fields, a field removed from that list (a RemoveItem at an item's
// own path), a field appended to it, or the list added to spec.webhook as its fields key; and an edit inside spec.webhook.thread, an
// entry added to it, the thread removed, or added to spec.webhook as its thread key. Nothing renames, removes, moves or replaces the
// list itself or its fields, and nothing renames or replaces the thread.
func hasForm(o Object, data []byte, e Edit) bool {
	if e.Op == MoveItem {
		_, ok := triggerItem(e.Path)
		return o.Kind == kindBinding && ok
	}
	switch o.Kind {
	case kindBinding:
		return true
	case kindChatConnection:
	default:
		return false
	}
	docs := parseFile(data)
	if o.Document < 1 || o.Document > len(docs) || text(value(docs[o.Document-1].readable, "spec"), "platform") != string(v1alpha1.PlatformWebhook) {
		return false
	}
	switch {
	case strings.HasPrefix(e.Path, fieldsPath+"["), strings.HasPrefix(e.Path, threadPath+"."):
		return true
	case e.Path == fieldsPath:
		return e.Op == AppendItem
	case e.Path == threadPath:
		return e.Op == AddEntry || e.Op == RemoveEntry
	default:
		return e.Op == AddEntry && e.Path == webhookPath && (e.Key == fieldsKey || e.Key == threadKey)
	}
}

// withinBounds is an error that wraps ErrRefused when files are past the engine's bounds on the config files of a request, which are
// its constants: a set past them could not be checked.
func withinBounds(files []config.File) error {
	total := 0
	for _, f := range files {
		total += len(f.Data)
	}
	switch {
	case len(files) > tryout.MaxConfigFiles:
		return fmt.Errorf("%w: the set would have %d files; the most a config may have is %d", ErrRefused, len(files), tryout.MaxConfigFiles)
	case total > tryout.MaxConfigBytes:
		return fmt.Errorf("%w: the files would hold %d bytes; the most a config may hold is %d MiB", ErrRefused, total, tryout.MaxConfigBytes>>20)
	}
	return nil
}

// The kinds of an event of the person's own, Event.Kind: the inputs agent-kourier try takes.
const (
	// EventWebhook is a webhook event's body and headers, as try's --body and --header give them.
	EventWebhook = "webhook"
	// EventCase is a message case (samples.ParseCase), as try's --input gives one.
	EventCase = "case"
	// EventSlackJSON is a Slack message's JSON, as try's --body gives one on a Slack connection.
	EventSlackJSON = "slackJSON"
)

// OwnEvent is the name of the person's own event among the events of State.
const OwnEvent = "own"

// Event is an event of the person's own.
type Event struct {
	// Kind is EventWebhook, EventCase or EventSlackJSON.
	Kind string `json:"kind"`
	// Body is the body, the case or the message's JSON.
	Body string `json:"body"`
	// Headers are a webhook event's headers.
	Headers []samples.Header `json:"headers"`
}

// SetEvent makes e the person's own event, in place of any before it. It is run as agent-kourier try runs its input, through the
// engine, whose bounds give a problem of the input for a body, case or headers past them. A kind that is none of the three is an
// error that wraps ErrRefused. Its body is kept to one byte past the engine's bound on its kind, as try reads a file: enough for the
// engine to say that it is past the bound. It does not change the revision: the event is not part of the set.
func (s *Session) SetEvent(e Event) error {
	limit := tryout.MaxBody
	switch e.Kind {
	case EventCase:
		limit = tryout.MaxCaseBytes
	case EventWebhook, EventSlackJSON:
	default:
		return fmt.Errorf("set the event: %w: the kind is %s, not %s, %s or %s", ErrRefused, quoted(e.Kind), EventWebhook, EventCase, EventSlackJSON)
	}
	own := Event{Kind: e.Kind, Body: e.Body[:min(len(e.Body), limit+1)], Headers: slices.Clone(e.Headers)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.own = &own
	return nil
}

// input is the event as the input of a request to the engine, as agent-kourier try builds its input: a case for a case, and a body
// with its headers for the others, of no known kind, which the engine reads as the connection's platform reads one.
func (e Event) input() tryout.Input {
	in := tryout.Input{Source: OwnEvent, Headers: slices.Clone(e.Headers)}
	if e.Kind == EventCase {
		in.Case = append([]byte{}, e.Body...)
	} else {
		in.Body = append([]byte{}, e.Body...)
	}
	return in
}

// State checks the set and returns what the page shows of it: its files, objects and problems, and, for the object whose ID is open
// (Object.ID; none when empty), its summary and its events, with the report of each that runs. event names the event chosen beside
// those that always run: a sample's name, or OwnEvent.
//
// One check runs at a time. State cancels the check in flight, with the cause ErrSuperseded, and waits for it to stop before it
// begins; a State whose ctx is already done returns its error and leaves the check in flight alone. A check that is cancelled
// returns no state, even one it had finished, and an error that wraps the cause: ErrSuperseded when a newer check replaced it, else
// the error of ctx.
func (s *Session) State(ctx context.Context, open, event string) (*State, error) {
	if err := ctx.Err(); err != nil { // before it takes the place of the check in flight
		return nil, fmt.Errorf("check the set: %w", err)
	}
	ctx, done := s.begin(ctx)
	defer done()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("check the set: %w", context.Cause(ctx))
	}
	s.mu.Lock()
	c := &check{opts: s.opts, samples: s.samples, files: s.files, revision: s.revision, disk: s.disk, start: s.start, own: s.own,
		added: s.added, kept: s.kept, examples: s.examples, examplesSaved: s.examplesSaved, examplesProblems: s.examplesProblems,
		keptNote: s.keptNote, keptEvent: s.keptEvent}
	s.mu.Unlock()
	st, err := c.state(ctx, open, event)
	return answer(ctx, st, err)
}

// answer is the answer of a check whose context is ctx, and which gave st or err: the cause of ctx when it is cancelled, even when the
// check gave a state, since the answer of a check that a newer one replaced is dropped; else st, or err.
func answer(ctx context.Context, st *State, err error) (*State, error) {
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("check the set: %w", context.Cause(ctx))
	case err != nil:
		return nil, fmt.Errorf("check the set: %w", err)
	}
	return st, nil
}

// begin makes the caller's check the one in flight: it cancels the one before, and waits for it to stop. It returns the check's
// context and the function that ends it.
func (s *Session) begin(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	mine := &inFlight{cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	before := s.check
	s.check = mine
	s.mu.Unlock()
	if before != nil {
		before.cancel(ErrSuperseded)
		<-before.done // it stops at its next look at its context; a check before it has stopped already
	}
	return ctx, func() {
		cancel(nil)
		s.mu.Lock()
		if s.check == mine {
			s.check = nil
		}
		s.mu.Unlock()
		close(mine.done)
	}
}
