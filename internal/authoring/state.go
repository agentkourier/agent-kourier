package authoring

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// CheckPause is how long the page is to wait after a change in the text before it asks for a check, so that typing does not ask for
// one on every key. The page reads it from State.PauseMS.
const CheckPause = 300 * time.Millisecond

// State is what the page shows of a session's set after a check. Every problem, verdict and report in it is the engine's
// (tryout.Inspect, tryout.Run); it holds the text of the files, the names of the objects and those reports, and no Secret value.
type State struct {
	// Revision is the revision of the set that was checked.
	Revision int64 `json:"revision"`
	// Dirty says a file of the set differs from the directory as it was read or last saved: changed, or not in it; or that the files of
	// its kept example events do (a save writes or removes one under ExamplesDir).
	Dirty bool `json:"dirty"`
	// OnDisk says a file of the set was read from the directory or saved to it: false for a recipe or an empty start that no save has
	// written yet, so that the page says such a set is not saved yet, rather than changed.
	OnDisk bool `json:"onDisk"`
	// Empty says the set has no file.
	Empty bool `json:"empty"`
	// Experimental is always true: the page is.
	Experimental bool `json:"experimental"`
	// AgentCheck says the agent check is offered: the session was given Options.Agent.
	AgentCheck bool `json:"agentCheck"`
	// PauseMS is CheckPause in milliseconds.
	PauseMS int64 `json:"pauseMs"`
	// Files are the set's files, sorted by name.
	Files []FileState `json:"files"`
	// Objects are the documents of the files, in the order of the files and then of the documents.
	Objects []ObjectState `json:"objects"`
	// Problems are every problem the broker's loader finds in the set or, when it loads, every rejection its reference check gives a
	// Binding, in the engine's order. That includes the rejection of the report of a Binding the broker serves without its report
	// (spec.chat.report): the Binding is marked ObjectProblem, while its events run and count as any served Binding's, and their
	// reports carry the note that agent-kourier try prints for it. After them come the problems of the kept example events that did
	// not read when the command started (tryout.PartExamples, of no file of the set): no event is kept until they are fixed.
	Problems []Problem `json:"problems"`
	// Warnings are the engine's warnings of a set that loads (tryout.Inspection.Warnings), each placed as a problem is: what the set
	// holds that the broker accepts and that is not finished. They block nothing. [] while the set does not load.
	Warnings []Problem `json:"warnings"`
	// Blocked says the set does not load: its problems are the loader's, and no event runs until they are fixed.
	Blocked bool `json:"blocked"`
	// Replaceable says a recipe or an empty start may take the set's place (Change.UseRecipe, Change.EmptySet): while the set is
	// empty, or the directory holds no file that the session read or saved.
	Replaceable bool `json:"replaceable"`
	// Recipes are the recipes carried in the binary, to start from: while the set may be replaced, null otherwise.
	Recipes []RecipeState `json:"recipes"`
	// Recipe is the name of the recipe whose files the set is, byte for byte and no file more, while it may be replaced: nothing of
	// the set would be lost by another taking its place. Empty otherwise.
	Recipe string `json:"recipe"`
	// Start counts the changes that took the set's place in this run: 0 for the files the command read, and one more for each recipe
	// or empty start taken. Every recipe has the same file names, so the page drops what it keeps of a set by file name, place or ID
	// when Start changes.
	Start int64 `json:"start"`
	// Add is what can be added to the set now (Add), each kind in each variant with the inputs it takes: a ChatConnection and an
	// AgentBackend always, and a Binding of each dialect that a backend of the set has, while the set has a connection it can be
	// added on.
	Add []AddOffer `json:"add"`
	// Open is the object the check was asked for: null when none was, or the set has no object of that ID.
	Open   *OpenState `json:"open"`
	Counts Counts     `json:"counts"`
	// KeptNote is what the last change said besides making it, until the next change: the headers Keep left out of the event it
	// kept. Empty for none.
	KeptNote string `json:"keptNote"`
	// KeptEvent is the name of the kept example event the last change made of the person's own event (Keep), until the next change:
	// the own event is gone once kept, and the page chooses this one in its place. Empty for none.
	KeptEvent string `json:"keptEvent"`
}

// FileState is one file of the set.
type FileState struct {
	Name string `json:"name"`
	Text string `json:"text"`
	// Changed says the text differs from the file as it was read from the directory, or that the directory did not have it.
	Changed bool `json:"changed"`
}

// The states of an object, ObjectState.State.
const (
	// ObjectOK is an object with no problem.
	ObjectOK = "ok"
	// ObjectProblem is an object that a problem is about.
	ObjectProblem = "problem"
	// ObjectUnused is a ChatConnection or AgentBackend with no problem that no Binding of the set names, by the engine's reading.
	// While the set does not load it is not known, and no object is unused; nor is one whose kind, namespace or name the node tree
	// does not give (one that comes through a merge key), since it cannot be matched with what the engine read.
	ObjectUnused = "unused"
)

// ObjectState is one document of a file of the set, with its state.
type ObjectState struct {
	Object
	// Platform is the platform of a ChatConnection, and of a Binding's connection, as the engine reads it when the set loads and a
	// Binding names the connection; else a ChatConnection's spec.platform as its file writes it (empty when it comes through a merge
	// key, "<<", which the node tree is not read through), and a Binding's is empty. Empty for an AgentBackend.
	Platform string `json:"platform"`
	// State is ObjectOK, ObjectProblem or ObjectUnused.
	State string `json:"state"`
	// Problems is how many of State.Problems are about the object, Warnings how many of State.Warnings, and Placeholders how many of
	// those warnings are placeholders left to fill (reason tryout.WarningPlaceholder).
	Problems     int `json:"problems"`
	Warnings     int `json:"warnings"`
	Placeholders int `json:"placeholders"`
	// Route is a Binding's route, its connection, itself and its backend, for the page to draw the way of an event along. Null for
	// another kind, while the set does not load, when the Binding's connection or backend is not in the set, and when the connection
	// or backend is no object of State.Objects by its ID: one whose identity comes through a merge key ("<<"), which the node tree is
	// not read through.
	Route *Route `json:"route"`
}

// Problem is a problem or a warning of the engine (tryout.Problem) with where it is in the set. A rejection of a Binding is given the
// Binding's file and document.
type Problem struct {
	tryout.Problem
	// Line is the line of the file that the problem marks, from 1: the line of its path, or of the nearest part of it the text has;
	// for one with no path, the line its YAML error names, else the document's first line. It is 1 for a problem of a whole file,
	// and 0 for one of no file.
	Line int `json:"line"`
	// Object is the ID of the object of the problem's document (Object.ID), empty for a problem of no document.
	Object string `json:"object"`
	// Value is, for a placeholder (reason tryout.WarningPlaceholder), the text of the string at Path that holds it, for the page to
	// show what is to be replaced. Empty for any other problem or warning, and when the text has no string at Path: one that comes
	// through a merge key ("<<"), which the node tree is not read through.
	Value string `json:"value"`
}

// RecipeState is a recipe to start from, with the built-in samples for its Binding.
type RecipeState struct {
	Name string `json:"name"`
	// Platform is the platform of its ChatConnection, as its file writes it.
	Platform string        `json:"platform"`
	Events   []RecipeEvent `json:"events"`
}

// RecipeEvent is a built-in sample of a recipe.
type RecipeEvent struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

// OpenState is the object the check was asked for: what is shown of it, the events that can be tried on it with their reports, and
// what the page says of what it does not cover.
type OpenState struct {
	// Object is the object's ID.
	Object  string  `json:"object"`
	Summary Summary `json:"summary"`
	// Form is the form of a Binding, null for another kind and for a Binding whose document does not parse. Beside its rules it shows
	// what the report of the chosen event says of them.
	Form *Form `json:"form"`
	// ConnectionForm is the form of a webhook ChatConnection's fields, null for another object, a connection on another platform, and
	// one whose document does not parse. Beside each field it shows what the decode of the chosen event read for it.
	ConnectionForm *ConnectionForm `json:"connectionForm"`
	// Events are, for a Binding, its kept example events, then the built-in samples of its connection's platform, those that carry an
	// expect for it first, and then the person's own event; for a webhook ChatConnection, the webhook samples, those for a Binding that uses it first, and the
	// person's own event, tried on a Binding of the connection. Empty for any other object.
	Events []EventState `json:"events"`
	// Notes say what the preview does not cover for the object, or what it needs.
	Notes []string `json:"notes"`
	// Reads are what the open webhook ChatConnection, or the open Binding's connection, reads from a request, for the form of an
	// event of the person's own: null for another object, a connection on another platform, and one whose document does not decode.
	Reads *Reads `json:"reads"`
	// Agent is what the agent check of an open AgentBackend would do: null for another kind, when the check is not offered, and while
	// the set does not load.
	Agent *AgentPlan `json:"agent"`
}

// Summary is what is shown of an open object beside its YAML.
type Summary struct {
	// Kind is the object's kind.
	Kind string `json:"kind"`
	// Binding is a Binding as the engine reads it; null for another kind, and while the set does not load.
	Binding *tryout.BindingInfo `json:"binding"`
	// Platform is a ChatConnection's spec.platform, and a Binding's connection's, as State.Objects gives it.
	Platform string `json:"platform"`
	// Dialect and URL are an AgentBackend's spec.dialect and spec.url as its file writes them.
	Dialect string `json:"dialect"`
	URL     string `json:"url"`
	// UsedBy are the Bindings that name a ChatConnection or an AgentBackend, "namespace/name", by the engine's reading; null for a
	// Binding, and while the set does not load.
	UsedBy []string `json:"usedBy"`
}

// The sources of an event, EventState.Source.
const (
	// SourceSample is a built-in sample.
	SourceSample = "sample"
	// SourceKept is a kept example event of the set (ExamplesDir).
	SourceKept = "kept"
	// SourceOwn is the person's own event.
	SourceOwn = "own"
)

// EventState is one event that can be tried on the open object.
type EventState struct {
	// Name is a sample's name, a kept example event's, or OwnEvent.
	Name string `json:"name"`
	// Summary says what a sample's event is and, on the Binding it carries an expect for, what that Binding does with it; elsewhere,
	// what the event is alone, since the rest is true of that Binding only. A kept example event's says what it is and what it should
	// come to (samples.Summary). For the person's own event, its kind.
	Summary string `json:"summary"`
	// Event is what a kept example event is, as the person described it when they kept it; empty for any other.
	Event string `json:"event"`
	// Source is SourceSample, SourceKept or SourceOwn.
	Source string `json:"source"`
	// Expected says the event carries an expect for the open Binding, a sample's or a kept example event's: it runs on every check, and
	// its report compares its outcome.
	Expected bool `json:"expected"`
	// ForConnection says the sample is of the open object's connection, a webhook connection: the open ChatConnection, or the open
	// Binding's. It is, when the Binding the sample is for uses that connection, by the Binding it names; when the add form added
	// the connection in this run from the sample's recipe; or when the connection reads every header the sample marks read, and it
	// marks one. Such samples are listed first, after a Binding's expected ones. Unlike Expected, it says nothing of the outcome: the
	// sample carries no expect for the object, and runs only when it is chosen. On a Binding, false for its expected samples; false
	// for the person's own event.
	ForConnection bool `json:"forConnection"`
	// Report is the engine's report of the run, as agent-kourier try --json gives it: tryout.ProblemReport for a request the engine
	// does not run. Null when the event did not run.
	Report *tryout.Report `json:"report"`
	// Way is how far the event went along the route and what each stop did with it, read from Report alone. Null when the event did
	// not run, and when Report is a report of problems: a request the engine did not run.
	Way *Way `json:"way"`
	// Ran says the event ran in this check: it is expected, or it was chosen, and the set loads.
	Ran bool `json:"ran"`
	// Input is what the event is, for the page to show beside its report, and to copy into the form of an event of the person's own:
	// set for the event chosen (State's event), whether or not it ran, and null for every other.
	Input *EventInput `json:"input"`
	// KeepAs is what Keep would record of the person's own event on the open Binding, read from its report: set while it is chosen
	// there and its run came to an outcome, and null for every other event, for one tried on a ChatConnection, and for a request the
	// engine did not run.
	KeepAs *KeepAs `json:"keepAs"`
}

// KeepAs is what Keep would record of the person's own event: the expectation its report gives (the one Keep writes), in a kept
// event's summary words.
type KeepAs struct {
	// Summary says what the event comes to, as a kept event's summary does (samples.Summary), with the own event's kind for what it is:
	// "your webhook event, which trigger 0 matches".
	Summary string `json:"summary"`
	// StartsRun says a trigger takes the event (samples.Outcome.TriggerTook: matched, closed or refused); false for a drop
	// (unmapped, malformed, ignored, self) and for no trigger (unmatched, excluded, other_channel, other_bot).
	StartsRun bool `json:"startsRun"`
}

// EventInput is an event as it is given to the engine: a webhook sample's body and headers, a message sample's case, or the person's
// own event.
type EventInput struct {
	// Kind is EventWebhook for a webhook sample and EventCase for a message sample; the person's own event's Kind for it.
	Kind string `json:"kind"`
	// Body is the body, the case or the message's JSON, as text.
	Body string `json:"body"`
	// Headers are a webhook event's headers: [] for an event that has none.
	Headers []samples.Header `json:"headers"`
}

// Counts are the numbers the page's header shows.
type Counts struct {
	// Problems is len(State.Problems), and Warnings len(State.Warnings).
	Problems int `json:"problems"`
	Warnings int `json:"warnings"`
	// Placeholders is how many of State.Warnings are placeholders left to fill (reason tryout.WarningPlaceholder).
	Placeholders int `json:"placeholders"`
	// EventsExpected is how many events of the open Binding carry an expect for it, its kept example events among them, and
	// EventsMissed how many of those ran and did not come to it: their report's expect did not hold, or the engine did not run them.
	EventsExpected int `json:"eventsExpected"`
	EventsMissed   int `json:"eventsMissed"`
}

// check is one check of a set: the session's set as it was when the check began, and what the check has read of it.
type check struct {
	opts     Options
	samples  []tryout.BuiltinSample
	files    []config.File
	revision int64
	disk     map[string][sha256.Size]byte
	start    int64
	own      *Event
	// added is Session.added as the check began.
	added map[string]string
	// kept, examples, examplesSaved and examplesProblems are the session's kept example events, their files, those files as the
	// directory has them, and why they did not read, as the check began.
	kept             []tryout.BuiltinSample
	examples         []keptFile
	examplesSaved    []keptFile
	examplesProblems []tryout.Problem
	// keptNote and keptEvent are Session.keptNote and Session.keptEvent as the check began.
	keptNote  string
	keptEvent string

	// docs are the documents of each file, by its name, each parsed once.
	docs map[string][]parsedDocument
	// objects are the objects of the documents, in State's order.
	objects []ObjectState
	// inspection is the engine's reading of the set, nil while it does not load.
	inspection *tryout.Inspection
}

// state checks the set and builds its State.
func (c *check) state(ctx context.Context, open, event string) (*State, error) {
	st := &State{Revision: c.revision, Empty: len(c.files) == 0, Experimental: true, AgentCheck: c.opts.Agent != nil,
		PauseMS: CheckPause.Milliseconds(), Files: make([]FileState, 0, len(c.files)), Problems: []Problem{}, Warnings: []Problem{},
		Replaceable: replaceable(c.files, c.disk), OnDisk: len(c.disk) > 0, Start: c.start, KeptNote: c.keptNote, KeptEvent: c.keptEvent}
	c.docs = map[string][]parsedDocument{}
	c.objects = []ObjectState{}
	for _, f := range c.files {
		hash, read := c.disk[f.Name]
		fs := FileState{Name: f.Name, Text: string(f.Data), Changed: !read || hash != sha256.Sum256(f.Data)}
		st.Files = append(st.Files, fs)
		st.Dirty = st.Dirty || fs.Changed
		c.docs[f.Name] = parseFile(f.Data)
		for _, d := range c.docs[f.Name] {
			o := ObjectState{Object: d.object(f.Name), State: ObjectOK}
			if o.Kind == kindChatConnection {
				o.Platform = text(value(d.readable, "spec"), "platform")
			}
			c.objects = append(c.objects, o)
		}
	}

	var problems []tryout.Problem
	inspection, err := tryout.Inspect(ctx, c.files)
	var ie *tryout.InputError
	switch {
	case errors.As(err, &ie):
		st.Blocked, problems = true, ie.Problems
	case err != nil:
		return nil, fmt.Errorf("inspect the set: %w", err)
	default:
		c.inspection = inspection
		for i, b := range inspection.Bindings {
			o := c.object(kindBinding + "/" + b.Name)
			for _, p := range b.Rejections {
				if o != nil && p.File == "" {
					p.File, p.Document = o.File, o.Document
				}
				problems = append(problems, p)
			}
			if o != nil {
				o.Platform, o.Route = b.Platform, c.routeOf(o, &inspection.Bindings[i])
			}
		}
	}
	problems = append(problems, c.examplesProblems...)
	for _, p := range problems {
		placed, o := c.place(p)
		if o != nil {
			o.Problems++
		}
		st.Problems = append(st.Problems, placed)
	}
	if c.inspection != nil {
		for _, w := range c.inspection.Warnings {
			placed, o := c.place(w)
			if w.Reason == tryout.WarningPlaceholder {
				placed.Value = c.scalar(w.File, w.Document, w.Path)
			}
			if o != nil {
				o.Warnings++
				if w.Reason == tryout.WarningPlaceholder {
					o.Placeholders++
				}
			}
			st.Warnings = append(st.Warnings, placed)
		}
	}
	st.Dirty = st.Dirty || examplesDirty(c.examples, c.examplesSaved)
	c.states()
	st.Objects = c.objects
	if st.Add, err = c.addOffers(); err != nil {
		return nil, err
	}

	if st.Replaceable {
		st.Recipes = c.recipes()
		st.Recipe = recipeOf(c.files)
	}
	if st.Open, err = c.open(ctx, open, event); err != nil {
		return nil, err
	}
	if o := c.object(open); st.Open != nil {
		switch {
		case o.Kind == kindBinding:
			st.Open.Form = c.form(o, chosenReport(st.Open.Events, event))
		case o.Kind == kindChatConnection && o.Platform == v1alpha1.PlatformWebhook:
			st.Open.ConnectionForm = c.connectionForm(o, chosenReport(st.Open.Events, event))
		}
	}
	st.Counts.Problems, st.Counts.Warnings = len(st.Problems), len(st.Warnings)
	for _, w := range st.Warnings {
		if w.Reason == tryout.WarningPlaceholder {
			st.Counts.Placeholders++
		}
	}
	if st.Open != nil {
		for _, e := range st.Open.Events {
			if !e.Expected {
				continue
			}
			st.Counts.EventsExpected++
			if e.Ran && (e.Report.Expect == nil || !e.Report.Expect.Held) {
				st.Counts.EventsMissed++
			}
		}
	}
	return st, nil
}

// chosenReport returns the report of the event called event among events, nil when it did not run.
func chosenReport(events []EventState, event string) *tryout.Report {
	for _, e := range events {
		if e.Name == event && e.Ran {
			return e.Report
		}
	}
	return nil
}

// place is the Problem of p, a problem or a warning, with its line and its object, and that object, for the caller to count it
// against: nil for a problem of no document. A document that does not parse says so in the page's words (parseMessage).
func (c *check) place(p tryout.Problem) (Problem, *ObjectState) {
	out := Problem{Problem: p}
	docs, ok := c.docs[p.File]
	switch {
	case !ok:
		return out, nil
	case p.Document < 1 || p.Document > len(docs):
		out.Line = 1
		return out, nil
	}
	d := docs[p.Document-1] // config.Documents numbers them from 1, one by one
	out.Line = d.problemLine(p.Path, p.Message)
	if p.Path == "" {
		out.Message, out.Line = d.parseMessage(p.Message, out.Line, len(docs) > 1)
	}
	var of *ObjectState
	for i := range c.objects {
		if o := &c.objects[i]; o.File == p.File && o.Document == p.Document {
			out.Object, of = o.ID, o
		}
	}
	return out, of
}

// scalar is the text of the scalar at path in the document of the file name numbered document, or "" when it has none there.
func (c *check) scalar(name string, document int, path string) string {
	docs := c.docs[name]
	if document < 1 || document > len(docs) {
		return ""
	}
	return docs[document-1].scalar(path)
}

// states sets the state of each object: a problem when one is about it, else unused when it is a ChatConnection or AgentBackend that
// no Binding names, as the engine reads the set. A ChatConnection that a Binding names takes the platform the engine read.
func (c *check) states() {
	used, platforms := map[string]bool{}, map[string]string{}
	if c.inspection != nil {
		for _, b := range c.inspection.Bindings {
			if b.Connection != "" {
				used[kindChatConnection+"/"+b.Connection] = true
				platforms[kindChatConnection+"/"+b.Connection] = b.Platform
			}
			if b.Backend != "" {
				used[kindAgentBackend+"/"+b.Backend] = true
			}
		}
	}
	for i := range c.objects {
		o := &c.objects[i]
		if p, ok := platforms[o.ID]; ok && o.Kind == kindChatConnection {
			o.Platform = p
		}
		read := o.Kind != "" && o.Namespace != "" && o.Name != ""
		switch {
		case o.Problems > 0:
			o.State = ObjectProblem
		case c.inspection != nil && read && (o.Kind == kindChatConnection || o.Kind == kindAgentBackend) && !used[o.ID]:
			o.State = ObjectUnused
		}
	}
}

// object returns the first object whose ID is id, or nil.
func (c *check) object(id string) *ObjectState {
	for i := range c.objects {
		if c.objects[i].ID == id {
			return &c.objects[i]
		}
	}
	return nil
}

// document returns the parsed document of o.
func (c *check) document(o *ObjectState) parsedDocument {
	return c.docs[o.File][o.Document-1]
}

// recipes are the recipes to start from, each with the platform its ChatConnection's file writes and the samples for its Binding.
func (c *check) recipes() []RecipeState {
	all := recipes.All()
	out := make([]RecipeState, 0, len(all))
	for _, r := range all {
		rs := RecipeState{Name: r.Name, Events: []RecipeEvent{}}
		for _, f := range r.Files {
			for _, d := range parseFile(f.Data) {
				if root := d.readable; rs.Platform == "" && text(root, "kind") == kindChatConnection {
					rs.Platform = text(value(root, "spec"), "platform")
				}
			}
		}
		for _, s := range c.samples {
			if s.Recipe == r.Name {
				rs.Events = append(rs.Events, RecipeEvent{Name: s.Name, Summary: s.Summary})
			}
		}
		out = append(out, rs)
	}
	return out
}

// recipeOf is the name of the recipe whose files are files, byte for byte and no file more, or "" for none. An empty set is none.
func recipeOf(files []config.File) string {
	if len(files) == 0 {
		return ""
	}
	for _, r := range recipes.All() {
		if slices.EqualFunc(files, r.Files, func(a, b config.File) bool { return a.Name == b.Name && bytes.Equal(a.Data, b.Data) }) {
			return r.Name
		}
	}
	return ""
}

// The kinds of the objects the loader reads.
const (
	kindBinding        = "Binding"
	kindChatConnection = "ChatConnection"
	kindAgentBackend   = "AgentBackend"
)
