package authoring

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The notes of an open object.
const (
	// noteTeams is the note of a Binding or a ChatConnection on Teams, for which there is no built-in sample and no input.
	noteTeams = "the preview does not cover Teams: its files are still checked"
	// noteUnread is the note of a Binding with a mention or personMessage trigger, which try runs no input against.
	noteUnread = "the preview does not cover mention and personMessage triggers: they are still checked"
	// noteNoBinding is the note of a webhook ChatConnection that no Binding names: an event is decoded for a Binding.
	noteNoBinding = "what the connection decodes from an event is shown once a Binding uses it"
)

// open is the OpenState of the object whose ID is id, with the events tried on it, or nil when id is empty or names no object of the
// set. event is the event chosen.
func (c *check) open(ctx context.Context, id, event string) (*OpenState, error) {
	if id == "" {
		return nil, nil
	}
	o := c.object(id)
	if o == nil {
		return nil, nil
	}
	out := &OpenState{Object: id, Summary: Summary{Kind: o.Kind, Platform: o.Platform}, Events: []EventState{}, Notes: []string{}}
	spec := value(c.document(o).readable, "spec")
	var err error
	switch o.Kind {
	case kindBinding:
		out.Reads = readsOf(c.connectionOf(o, c.document(o)))
		err = c.openBinding(ctx, out, o, spec, event)
	case kindChatConnection:
		out.Reads = readsOf(c.specOf(o))
		out.Summary.UsedBy = c.usedBy(func(b tryout.BindingInfo) string { return b.Connection }, o)
		err = c.openConnection(ctx, out, o, event)
	case kindAgentBackend:
		out.Summary.UsedBy = c.usedBy(func(b tryout.BindingInfo) string { return b.Backend }, o)
		out.Summary.Dialect, out.Summary.URL = text(spec, "dialect"), text(spec, "url")
		out.Agent = c.agentPlan(o.ID)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// usedBy are the Bindings, "namespace/name", whose ref names o, by the engine's reading; nil while the set does not load.
func (c *check) usedBy(ref func(tryout.BindingInfo) string, o *ObjectState) []string {
	if c.inspection == nil {
		return nil
	}
	out := []string{}
	for _, b := range c.inspection.Bindings {
		if ref(b) == v1alpha1.NamespacedName(o.Namespace, o.Name) {
			out = append(out, b.Name)
		}
	}
	return out
}

// openBinding fills in the summary, notes and events of the open Binding o, whose spec is spec. Its events are the built-in
// samples for its connection's platform and the person's own event. A sample carries its expect only for the Binding it names: those
// run on every check, and are listed first. The others run when chosen, with no expect. While the set does not load nothing runs, and
// the platform is not known, so only the samples that name the Binding are listed.
func (c *check) openBinding(ctx context.Context, out *OpenState, o *ObjectState, spec *yaml.Node, event string) error {
	name := v1alpha1.NamespacedName(o.Namespace, o.Name)
	var info *tryout.BindingInfo
	if c.inspection != nil {
		if i := slices.IndexFunc(c.inspection.Bindings, func(b tryout.BindingInfo) bool { return b.Name == name }); i >= 0 {
			info = &c.inspection.Bindings[i]
		}
	}
	out.Summary.Binding = info
	if o.Platform == v1alpha1.PlatformTeams {
		out.Notes = append(out.Notes, noteTeams)
	}
	if hasUnreadTrigger(spec) {
		out.Notes = append(out.Notes, noteUnread)
	}
	var expected, others []EventState
	for _, s := range c.samples {
		ev := EventState{Name: s.Name, Summary: s.Summary, Source: SourceSample, Expected: s.Binding == name}
		if !ev.Expected && (o.Platform == "" || s.Platform != o.Platform) {
			continue
		}
		if s.Name == event {
			ev.Input = sampleInput(s)
		}
		if info != nil && (ev.Expected || s.Name == event) {
			if err := c.run(ctx, &ev, name, s.Input()); err != nil {
				return err
			}
		}
		if ev.Expected {
			expected = append(expected, ev)
		} else {
			others = append(others, ev)
		}
	}
	out.Events = append(append(out.Events, expected...), others...)
	return c.ownEvent(ctx, out, name, info != nil, event)
}

// hasUnreadTrigger says whether spec, a Binding's, has a trigger of a type that try runs no input against: mention or personMessage.
func hasUnreadTrigger(spec *yaml.Node) bool {
	triggers := value(value(spec, "chat"), "triggers")
	if triggers == nil || deref(triggers).Kind != yaml.SequenceNode {
		return false
	}
	for _, t := range deref(triggers).Content {
		switch v1alpha1.TriggerType(text(t, "type")) {
		case v1alpha1.TriggerMention, v1alpha1.TriggerPersonMessage:
			return true
		}
	}
	return false
}

// openConnection fills in the notes and events of the open ChatConnection o. A webhook connection's events are the webhook samples
// and the person's own event, none with an expect, and the one chosen runs against a Binding of the connection: the first by name
// that the broker serves, else the first by name. Its report holds the decode of the event. The samples whose Binding uses the
// connection, served or not, are listed first, each in the index's order; while the set does not load no Binding is known to use
// it, and the samples are one list.
func (c *check) openConnection(ctx context.Context, out *OpenState, o *ObjectState, event string) error {
	switch o.Platform {
	case v1alpha1.PlatformTeams:
		out.Notes = append(out.Notes, noteTeams)
		return nil
	case v1alpha1.PlatformWebhook:
	default:
		return nil
	}
	binding, served := "", false
	var uses []string // the Bindings that use the connection
	if c.inspection != nil {
		name := v1alpha1.NamespacedName(o.Namespace, o.Name)
		for _, b := range c.inspection.Bindings {
			if b.Connection != name {
				continue
			}
			uses = append(uses, b.Name)
			if !served && (binding == "" || b.Rejected == nil) {
				binding, served = b.Name, b.Rejected == nil
			}
		}
		if binding == "" {
			out.Notes = append(out.Notes, noteNoBinding)
		}
	}
	var first, others []EventState
	for _, s := range c.samples {
		if s.Platform != v1alpha1.PlatformWebhook {
			continue
		}
		ev := EventState{Name: s.Name, Summary: s.Summary, Source: SourceSample, ForConnection: slices.Contains(uses, s.Binding)}
		if s.Name == event {
			ev.Input = sampleInput(s)
		}
		if binding != "" && s.Name == event {
			if err := c.run(ctx, &ev, binding, s.Input()); err != nil {
				return err
			}
		}
		if ev.ForConnection {
			first = append(first, ev)
		} else {
			others = append(others, ev)
		}
	}
	out.Events = append(append(out.Events, first...), others...)
	return c.ownEvent(ctx, out, binding, binding != "", event)
}

// ownEvent adds the person's own event, when there is one, to out's events, and runs it against binding when it is chosen and runs
// is true.
func (c *check) ownEvent(ctx context.Context, out *OpenState, binding string, runs bool, event string) error {
	if c.own == nil {
		return nil
	}
	ev := EventState{Name: OwnEvent, Summary: c.own.summary(), Source: SourceOwn}
	if event == OwnEvent {
		ev.Input = &EventInput{Kind: c.own.Kind, Body: c.own.Body, Headers: append([]samples.Header{}, c.own.Headers...)}
	}
	if runs && event == OwnEvent {
		if err := c.run(ctx, &ev, binding, c.own.input()); err != nil {
			return err
		}
	}
	out.Events = append(out.Events, ev)
	return nil
}

// sampleInput is the EventInput of the sample s: a copy of its body and headers, or of its case. Input already copies the sample's
// bytes and headers.
func sampleInput(s tryout.BuiltinSample) *EventInput {
	in := s.Input()
	if in.Case != nil {
		return &EventInput{Kind: EventCase, Body: string(in.Case), Headers: []samples.Header{}}
	}
	if in.Headers == nil {
		in.Headers = []samples.Header{}
	}
	return &EventInput{Kind: EventWebhook, Body: string(in.Body), Headers: in.Headers}
}

// summary says in one line what the person's own event is.
func (e Event) summary() string {
	switch e.Kind {
	case EventCase:
		return "your message case"
	case EventSlackJSON:
		return "your Slack message"
	}
	return "your webhook event"
}

// run runs in against the Binding binding as agent-kourier try runs an input, and sets ev's report, the engine's or its report of
// the problems of a request it does not run, and the way read from it. A sample that does not carry an expect for the Binding runs
// with none: its report's expect is left out. Run compares the expect a sample's input or its message case carries, and that
// comparison fills Report.Expect alone, so leaving it out is running with none. The error is a cancellation.
func (c *check) run(ctx context.Context, ev *EventState, binding string, in tryout.Input) error {
	r, err := tryout.Run(ctx, tryout.RunRequest{Config: c.files, Binding: binding, Input: in})
	var ie *tryout.InputError
	switch {
	case errors.As(err, &ie):
		r = tryout.ProblemReport(ie)
	case err != nil:
		return fmt.Errorf("try %s: %w", ev.Name, err)
	case !ev.Expected && ev.Source == SourceSample:
		r.Expect = nil
	}
	ev.Report, ev.Way, ev.Ran = r, wayOf(r), true
	return nil
}
