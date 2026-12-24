package tryout

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// Inspection is what a config holds that an input can be tried against: its Bindings, for a picker, and the fields of their
// connections, for hints.
type Inspection struct {
	Bindings []BindingInfo `json:"bindings"`
	// Warnings are what the config holds that the broker accepts and that is not finished: a string that holds a placeholder, and a
	// webhookEvent trigger with no match. Each is a Problem of PartConfig with its file, document and path. [] for none.
	Warnings []Problem `json:"warnings"`
}

// BindingInfo is one Binding of a config, as the broker would read it.
type BindingInfo struct {
	// Name is the Binding's "namespace/name".
	Name string `json:"name"`
	// Connection is its ChatConnection's "namespace/name", and Platform the connection's platform: empty when the config does not
	// hold the connection.
	Connection string `json:"connection"`
	Platform   string `json:"platform"`
	// Channel is the Binding's spec.chat.channel.
	Channel string `json:"channel"`
	// Backend is its AgentBackend's "namespace/name": empty when the config does not hold the backend.
	Backend string `json:"backend"`
	// SecretFiles are the files of the Secrets that CheckAgent reads for the Binding, laid out as AgentReport.TokenFile is: its token's,
	// then each header Secret of its AgentBackend, in order, as the config names them. Empty when it reads none.
	SecretFiles []string `json:"secretFiles"`
	// Fields are the names of the fields its connection decodes from an event, in order: a webhook connection's. Null for another
	// platform.
	Fields []string `json:"fields"`
	// Rejected is the broker's refusal of the Binding, which Run reports as a problem of the request: null for a Binding the broker
	// would serve. When set, it is the first of Rejections.
	Rejected *Problem `json:"rejected"`
	// Rejections are every rejection the broker's reference check gives the Binding, in the order of its fields: those of a Binding it
	// refuses, or the one of the report of a Binding it serves without its report, which Run gives as a note. Empty for a Binding that
	// has none.
	Rejections []Problem `json:"rejections"`
}

// Inspect loads files as Run does and lists their Bindings, sorted by name, each with its connection and backend and, when the broker
// would refuse it or withhold its report, why; and the config's warnings, which do not stop it loading. A config that does not load
// is an *InputError; any other error is a cancellation of ctx. It is safe to call from several goroutines at once.
func Inspect(ctx context.Context, files []config.File) (*Inspection, error) {
	set, problems, err := loadConfig(ctx, files)
	if err != nil {
		return nil, err
	}
	if err := inputError(problems); err != nil {
		return nil, err
	}
	warned, err := warnings(set, files)
	if err != nil {
		return nil, err
	}
	snap, rejections := config.ResolvePartial(set)
	out := &Inspection{Bindings: make([]BindingInfo, 0, len(set.Bindings)), Warnings: warned}
	for _, b := range set.Bindings {
		ref := b.Spec.Chat.ConnectionRef
		info := BindingInfo{Name: nameOf(b.Namespace, b.Name), Channel: b.Spec.Chat.Channel, Rejections: []Problem{}}
		backend := b.Spec.Agent.BackendRef
		backendNS := cmp.Or(backend.Namespace, b.Namespace)
		var be *v1alpha1.AgentBackend
		if i := slices.IndexFunc(set.AgentBackends, func(a v1alpha1.AgentBackend) bool { return a.Namespace == backendNS && a.Name == backend.Name }); i >= 0 {
			be = &set.AgentBackends[i]
			info.Backend = nameOf(backendNS, backend.Name)
		}
		info.SecretFiles = secretFiles(&b, be)
		connNS := cmp.Or(ref.Namespace, b.Namespace)
		if i := slices.IndexFunc(set.ChatConnections, func(c v1alpha1.ChatConnection) bool {
			return c.Namespace == connNS && c.Name == ref.Name
		}); i >= 0 {
			c := set.ChatConnections[i]
			info.Connection, info.Platform = nameOf(c.Namespace, c.Name), c.Spec.Platform
			if c.Spec.Webhook != nil {
				info.Fields = make([]string, 0, len(c.Spec.Webhook.Fields))
				for _, f := range c.Spec.Webhook.Fields {
					info.Fields = append(info.Fields, f.Name)
				}
			}
		}
		_, served := snap.Binding(b.Namespace, b.Name) // one that is served may have a Rejection, of its report alone
		for _, r := range rejections {
			if r.Namespace == b.Namespace && r.Name == b.Name {
				info.Rejections = append(info.Rejections, rejectionProblem(r))
			}
		}
		if len(info.Rejections) > 0 && !served {
			p := info.Rejections[0]
			info.Rejected = &p
		}
		out.Bindings = append(out.Bindings, info)
	}
	slices.SortFunc(out.Bindings, func(a, b BindingInfo) int { return cmp.Compare(a.Name, b.Name) })
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("inspect the config: %w", err)
	}
	return out, nil
}

// BuiltinSample is one input built into try, with what a picker shows of it.
type BuiltinSample struct {
	// Name is "<integration>/<event>", and Integration the part before the slash.
	Name        string `json:"name"`
	Integration string `json:"integration"`
	// Platform is the platform of the connection the sample is tried on: slack for a message, webhook for an event's body.
	Platform string `json:"platform"`
	// Recipe names the recipe under examples/recipes whose Binding, "namespace/name", the sample is for.
	Recipe  string `json:"recipe"`
	Binding string `json:"binding"`
	// Summary says in one line what the sample shows: what the event is, then what its recipe's Binding does with it.
	Summary string `json:"summary"`
	// Event says what the event is, alone: the start of Summary, and true of any Binding. It is left out of try --samples --json,
	// whose entries keep their shape: their summary already starts with it.
	Event string `json:"-"`
	// Expect is the verdict the recipe's Binding gives the sample.
	Expect samples.Expect `json:"expect"`
	// Case is a message sample's case, parsed. Nil for a webhook sample.
	Case *samples.Case `json:"case"`
	// Body and Headers are a webhook sample's body and the headers its service sends beside it. Nil for a message sample.
	Body    []byte           `json:"-"`
	Headers []samples.Header `json:"headers"`

	// data is the sample's own bytes: the case, or the body.
	data []byte
	// example says the sample is a kept example event of a set (Kept), not a built-in one.
	example bool
}

// Input is the sample as the input of a RunRequest, with its Binding and expect. It shares no memory with s or with another input:
// a report's expect is its input's, so a caller that keeps samples and changes a report changes neither.
func (s BuiltinSample) Input() Input {
	want := s.Expect
	want.Fields = maps.Clone(want.Fields)
	if want.Trigger != nil {
		want.Trigger = new(*want.Trigger)
	}
	in := Input{Source: s.Name, Binding: s.Binding, Expect: &want, example: s.example}
	if s.Case != nil {
		in.Case = slices.Clone(s.data)
	} else {
		in.Body, in.Headers, in.Webhook = slices.Clone(s.data), slices.Clone(s.Headers), true
	}
	return in
}

// Samples returns every built-in sample, in the order try lists them.
func Samples() ([]BuiltinSample, error) {
	all, err := samples.All()
	if err != nil {
		return nil, fmt.Errorf("read the built-in samples: %w", err)
	}
	out := make([]BuiltinSample, 0, len(all))
	for _, s := range all {
		out = append(out, builtin(s))
	}
	return out, nil
}

// Sample returns the built-in sample called name, or an error that wraps samples.ErrNotFound.
func Sample(name string) (BuiltinSample, error) {
	s, err := samples.Lookup(name)
	if err != nil {
		return BuiltinSample{}, fmt.Errorf("read the built-in samples: %w", err)
	}
	return builtin(s), nil
}

// builtin is the BuiltinSample of s.
func builtin(s samples.Sample) BuiltinSample {
	out := BuiltinSample{Name: s.Name, Integration: s.Integration, Platform: v1alpha1.PlatformSlack, Recipe: s.Recipe, Binding: s.Binding,
		Summary: s.Summary, Event: s.Event, Expect: s.Expect, Case: s.Case, data: s.Data}
	if s.Kind == samples.KindWebhook {
		out.Platform, out.Body, out.Headers = v1alpha1.PlatformWebhook, s.Data, s.Headers
	}
	if s.Case != nil && out.Binding == "" {
		out.Binding = s.Case.Binding
	}
	return out
}
