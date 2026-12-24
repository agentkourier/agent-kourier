// Package tryout is the engine of agent-kourier try: it runs one sample input (a Slack bot's message, or a webhook body with its
// headers) against one Binding of a config given as files, through the code the broker runs, and says what would happen. Every step
// is a call into the live path: config.LoadFiles and config.ResolvePartial for the config, the webhook platform's DecodeOffline (steps
// 2 to 5, never the signature) or the Slack adapter's conversion of a message, the intake's matcher through trigger.Replay, and the
// trigger start's own render (trigger.Match.FirstTurn). CheckAgent fetches the agent card as the Binding's BackendReachable check does.
//
// It is shaped for more than one caller: it takes bytes and never reads a file or the network (but for CheckAgent, which asks the
// agent for its card), it keeps no state, every call is bounded by the limits of limits.go, and every problem with a request is
// gathered into one InputError. The command prints a Report, and a page could show the same one.
package tryout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/broker"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/chat/slack"
	"github.com/agentkourier/agent-kourier/internal/chat/webhook"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/samples"
	"github.com/agentkourier/agent-kourier/internal/secret"
	"github.com/agentkourier/agent-kourier/internal/trigger"
)

// RunRequest is one input to try against one Binding.
type RunRequest struct {
	// Config is the config, as files: what the broker would load from its directory.
	Config []config.File
	// Binding is the Binding to try, "namespace/name". Empty, it is the one the input names (Input.Binding, or a case's binding), and
	// otherwise the config's only Binding.
	Binding string
	Input   Input
	// Expect, when set, is the verdict the input should get, in place of the input's own.
	Expect *samples.Expect
	// WorkspaceURL is the Slack workspace's address, https://<name>.slack.com, from which the permalink of a message (.Link) is made.
	// Empty, the permalink is empty, as it is live when the adapter knows no workspace address.
	WorkspaceURL string
}

// Input is the input: a message case, or a body. Exactly one of Case and Body is set.
type Input struct {
	// Source names the input in the report: a file name, "stdin", a sample's name.
	Source string
	// Case is a message case (samples.ParseCase), YAML. It is tried against a Binding on a Slack connection.
	Case []byte
	// Body is a body: on a webhook connection the event's body, as the service sends it, and on a Slack connection one message as
	// Slack's conversations.history returns it. Headers go with a webhook body alone.
	Body    []byte
	Headers []samples.Header
	// Webhook says the Body is a webhook event's, as a built-in webhook sample's is, so that it is refused on a connection of another
	// platform. A body of no known kind leaves it false, and is read as the connection's platform reads one.
	Webhook bool
	// Binding and Expect are a built-in sample's Binding and expect, for a body, which carries none. A case's own are used in their
	// place, and Expect then says only that the case is a sample's (ExpectFromSample).
	Binding string
	Expect  *samples.Expect

	// example says the input is a kept example event's (BuiltinSample.Input of one Kept returns), whose expect comes from
	// ExpectFromExample.
	example bool
}

// The fixed ts of a message case, and of the thread of one in a thread: valid ts, so that a permalink can be made.
const (
	fixedTS       = "1700000000.000100"
	fixedThreadTS = "1700000000.000000"
)

// The words of the outcomes the engine adds to the trigger verdict's and the webhook decode's.
const (
	outcomeMatched      = string(trigger.ReplayMatched)
	outcomeClosed       = string(samples.OutcomeClosed)
	outcomeRefused      = string(samples.OutcomeRefused)
	outcomeAccepted     = "accepted"
	outcomeOtherChannel = string(samples.OutcomeOtherChannel)
)

// The notes of a report.
const (
	noteSignature = "signature not checked: the event did not arrive as a webhook request"
	noteEdited    = "the message was edited: the Slack adapter drops an edit (message_changed), so the broker never saw this text"
	// noteWithheld starts the note of a Binding that is served without its report; the broker's reason follows it.
	noteWithheld = "the Binding's reports would not be posted: "
)

// Run tries the input of req against its Binding and reports what would happen. It makes no request: the agent check is
// CheckAgent's. A request that cannot be run as it is (a config that does not load, a Binding that is not there or that the broker
// refuses, an input that does not parse, is past a limit, or is of the wrong kind for the connection, a workspace URL that is not
// one) is an *InputError that holds every problem found. Any other error is a cancellation of ctx. It is safe to call from several
// goroutines at once.
func Run(ctx context.Context, req RunRequest) (*Report, error) {
	rs, loadProblems, err := resolveSet(ctx, req.Config)
	if err != nil {
		return nil, err
	}
	return run(ctx, rs, loadProblems, req)
}

// run is Run on the config rs, which resolveSet loaded and resolved from req.Config, or on none when it did not load: loadProblems
// are then its problems, which join those of the input. req.Config is not read again.
func run(ctx context.Context, rs *resolvedSet, loadProblems []Problem, req RunRequest) (*Report, error) {
	in := req.Input
	problems := inputShapeProblems(in)
	if req.WorkspaceURL != "" && !workspaceURL(req.WorkspaceURL) {
		problems = append(problems, Problem{Part: PartWorkspaceURL, Message: "it must be an https URL with a host and no path, query, fragment or credentials"})
	}
	var c *samples.Case
	if in.Case != nil && len(in.Case) <= MaxCaseBytes {
		var err error
		if c, err = samples.ParseCase(in.Case); err != nil {
			problems = append(problems, problemsOf(PartInput, err)...)
		}
	}
	problems = append(problems, loadProblems...)
	if err := inputError(problems); err != nil {
		return nil, err
	}
	named, expect, from := in.Binding, in.Expect, ExpectFromSample
	if c != nil {
		named, expect = c.Binding, c.Expect
		if in.Expect == nil {
			from = ExpectFromCase
		}
	}
	if in.example {
		from = ExpectFromExample
	}
	if req.Binding != "" {
		named = req.Binding
	}
	if req.Expect != nil {
		expect, from = req.Expect, ExpectFromFlag
	}
	rb, _, notes, err := rs.binding(named)
	if err != nil {
		return nil, err
	}
	r := &Report{Schema: Schema, Binding: nameOf(rb.Binding.Namespace, rb.Binding.Name), Connection: nameOf(rb.Connection.Namespace, rb.Connection.Name),
		Platform: rb.Connection.Spec.Platform, Problems: []Problem{}, Warnings: slices.Clone(rs.warnings), Notes: append([]string{}, notes...)}
	replay, err := trigger.NewReplay(rb.Binding)
	if err != nil { // the loader compiles every trigger, so a config that loaded never gets here
		return nil, fmt.Errorf("compile the triggers of Binding %s: %w", r.Binding, err)
	}
	var verdict trigger.ReplayOutcome
	switch platform := rb.Connection.Spec.Platform; {
	case platform == v1alpha1.PlatformWebhook && in.Body != nil:
		verdict, err = r.runWebhook(rb, replay, in)
	case platform == v1alpha1.PlatformSlack && (c != nil || in.Body != nil && !in.Webhook):
		verdict, err = r.runMessage(rb, replay, in, c, req.WorkspaceURL)
	case in.Body == nil:
		err = &InputError{Problems: []Problem{{Part: PartInput, Message: fmt.Sprintf("the input is a Slack message, and ChatConnection %s is platform %s", r.Connection, platform)}}}
	case in.Webhook:
		err = &InputError{Problems: []Problem{{Part: PartInput, Message: fmt.Sprintf("the input is a webhook event, and ChatConnection %s is platform %s", r.Connection, platform)}}}
	default:
		err = &InputError{Problems: []Problem{{Part: PartInput, Message: fmt.Sprintf("ChatConnection %s is platform %s; try takes a message on a slack connection and a body on a webhook connection", r.Connection, platform)}}}
	}
	if err != nil {
		return nil, err
	}
	r.Outcome = r.outcome(verdict)
	if expect != nil {
		r.expect(*expect, from)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("try: %w", err)
	}
	return r, nil
}

// inputShapeProblems are the problems of the input that need no config: one input, within its bounds, and headers a webhook body may
// carry.
func inputShapeProblems(in Input) []Problem {
	var out []Problem
	add := func(format string, args ...any) {
		out = append(out, Problem{Part: PartInput, Message: fmt.Sprintf(format, args...)})
	}
	switch {
	case (in.Case == nil) == (in.Body == nil):
		add("give one input: a message case or a body")
	case len(in.Case) > MaxCaseBytes:
		add("the case is larger than %s, the most a message case may be", size(MaxCaseBytes))
	case len(in.Body) > MaxBody:
		add("the body is larger than %s, the most a body may be", size(MaxBody))
	}
	if in.Case != nil && len(in.Headers) > 0 {
		add("headers go only with a webhook body")
	}
	if len(in.Headers) > MaxHeaders {
		add("there are %d headers; the most an input may carry is %d", len(in.Headers), MaxHeaders)
	}
	for _, h := range in.Headers {
		switch {
		case !headerName(h.Name):
			add("header %q: the name is not a header name", h.Name)
		case samples.CredentialHeader(h.Name):
			add("header %s: credential headers are refused (%s)", h.Name, strings.Join(samples.CredentialHeaders(), ", "))
		case len(h.Value) > MaxHeaderValue:
			add("header %s: the value is longer than %s", h.Name, size(MaxHeaderValue))
		case strings.ContainsFunc(h.Value, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }):
			add("header %s: the value holds a control character", h.Name)
		}
	}
	return out
}

// headerName says whether s is a header field name: one or more token characters (RFC 9110, section 5.1).
func headerName(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("!#$%&'*+-.^_`|~", r)
	})
}

// workspaceURL says whether s is a workspace address: an https URL with a host, no credentials, and no path (but "/"), query or
// fragment. The adapter's own check takes any https host and drops a path, so the rest is checked here.
func workspaceURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Path == "" || u.Path == "/") &&
		u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == ""
}

// size writes a size in bytes as the limits page does: MiB or KiB when it is a whole number of them.
func size(n int) string {
	switch {
	case n%(1<<20) == 0:
		return strconv.Itoa(n>>20) + " MiB"
	case n%(1<<10) == 0:
		return strconv.Itoa(n>>10) + " KiB"
	}
	return strconv.Itoa(n) + " bytes"
}

// loadConfig loads files as the broker loads its directory, within the engine's bounds on the files. A problem with the config is
// returned as Problems; the error is a cancellation.
func loadConfig(ctx context.Context, files []config.File) (*config.Set, []Problem, error) {
	total := 0
	for _, f := range files {
		total += len(f.Data)
	}
	switch {
	case len(files) > MaxConfigFiles:
		return nil, []Problem{{Part: PartConfig, Message: fmt.Sprintf("there are %d files; the most a config may have is %d", len(files), MaxConfigFiles)}}, nil
	case total > MaxConfigBytes:
		return nil, []Problem{{Part: PartConfig, Message: fmt.Sprintf("the files hold %d bytes; the most a config may hold is %s", total, size(MaxConfigBytes))}}, nil
	}
	set, err := config.LoadFiles(ctx, files)
	switch {
	case err == nil:
		return set, nil, nil
	case errors.Is(err, config.ErrInvalid):
		return nil, problemsOf(PartConfig, err), nil
	}
	return nil, nil, err
}

// resolvedSet is a config that loaded, resolved as the broker resolves it, with its warnings: several inputs can be tried on it, each
// against a Binding of its own. It is read only once made.
type resolvedSet struct {
	set        *config.Set
	warnings   []Problem
	snap       *config.Snapshot
	rejections []config.Rejection
}

// resolveSet loads files as loadConfig does and resolves them, with their warnings taken before the resolution, which may change the
// set. A config that does not load gives its problems and no set; the error is a cancellation, or a failure to find the warnings.
func resolveSet(ctx context.Context, files []config.File) (*resolvedSet, []Problem, error) {
	set, problems, err := loadConfig(ctx, files)
	if err != nil || len(problems) > 0 {
		return nil, problems, err
	}
	warned, err := warnings(set, files)
	if err != nil {
		return nil, nil, err
	}
	snap, rejections := config.ResolvePartial(set)
	return &resolvedSet{set: set, warnings: warned, snap: snap, rejections: rejections}, nil, nil
}

// resolveBinding resolves set as the broker does and picks the Binding named "namespace/name" of it, as resolvedSet.binding does.
// set is the caller's no more.
func resolveBinding(set *config.Set, named string) (config.ResolvedBinding, *config.Snapshot, []string, error) {
	snap, rejections := config.ResolvePartial(set)
	return (&resolvedSet{set: set, snap: snap, rejections: rejections}).binding(named)
}

// binding picks the Binding named "namespace/name", or the set's only one when named is empty. A config with no resource, a Binding
// that is not there, a choice that cannot be made, and the broker's refusal of the Binding are an InputError. The strings are the notes
// of a Binding that is served without its report.
func (rs *resolvedSet) binding(named string) (config.ResolvedBinding, *config.Snapshot, []string, error) {
	set := rs.set
	fail := func(format string, args ...any) (config.ResolvedBinding, *config.Snapshot, []string, error) {
		return config.ResolvedBinding{}, nil, nil, &InputError{Problems: []Problem{{Part: PartBinding, Message: fmt.Sprintf(format, args...)}}}
	}
	if len(set.Bindings)+len(set.ChatConnections)+len(set.AgentBackends) == 0 {
		return config.ResolvedBinding{}, nil, nil, &InputError{Problems: []Problem{{Part: PartConfig,
			Message: "it holds no resource: only the .yaml and .yml files directly in it are read, not those of its subdirectories"}}}
	}
	var names []string
	for _, b := range set.Bindings {
		names = append(names, nameOf(b.Namespace, b.Name))
	}
	slices.Sort(names)
	switch {
	case named == "" && len(names) == 0:
		return fail("the config holds no Binding")
	case named == "" && len(names) > 1:
		return fail("the config holds %d Bindings; name one: %s", len(names), strings.Join(names, ", "))
	case named == "":
		named = names[0]
	case !slices.Contains(names, named):
		if len(names) == 0 {
			return fail("Binding %s is not in the config, which holds no Binding", named)
		}
		return fail("Binding %s is not in the config; it holds %s", named, strings.Join(names, ", "))
	}
	ns, name, _ := strings.Cut(named, "/")
	snap := rs.snap
	rb, served := snap.Binding(ns, name)
	var problems []Problem
	var notes []string
	for _, rej := range rs.rejections {
		switch {
		case rej.Namespace != ns || rej.Name != name:
		case served: // a Binding that is served has a Rejection of its report alone
			notes = append(notes, noteWithheld+rej.Message)
		default:
			problems = append(problems, rejectionProblem(rej))
		}
	}
	if served {
		return rb, snap, notes, nil
	}
	if len(problems) > 0 {
		return config.ResolvedBinding{}, nil, nil, &InputError{Binding: named, Problems: problems}
	}
	// ResolvePartial gives a Rejection for each Binding it leaves out.
	return config.ResolvedBinding{}, nil, nil, fmt.Errorf("resolve Binding %s: it is not served and has no rejection", named)
}

func nameOf(namespace, name string) string { return v1alpha1.NamespacedName(namespace, name) }

// runWebhook decodes the body on the connection's platform, as the handler would after verifying it, and tries the event against
// the Binding's webhookEvent triggers when the connection takes it in the Binding's channel. It returns the triggers' outcome, empty when
// none saw the event.
func (r *Report) runWebhook(rb config.ResolvedBinding, replay *trigger.Replay, in Input) (trigger.ReplayOutcome, error) {
	r.Input = &InputInfo{Kind: KindWebhook, Format: FormatJSON, Source: in.Source}
	r.Notes = append(r.Notes, noteSignature)
	spec := rb.Connection.Spec.Webhook
	h := http.Header{}
	for _, hd := range in.Headers {
		h.Add(hd.Name, hd.Value)
		if strings.EqualFold(hd.Name, spec.Verify.Header) && !slices.Contains(r.Notes, ignoredNote(spec.Verify.Header)) {
			r.Notes = append(r.Notes, ignoredNote(spec.Verify.Header))
		}
	}
	placeholder := secret.New(strings.Repeat("p", 48)) // satisfies New, which never compares it: DecodeOffline does not verify
	cfg, err := broker.WebhookConfig(broker.Connection{
		Ref: v1alpha1.ObjectRef{Namespace: rb.Connection.Namespace, Name: rb.Connection.Name}, Platform: v1alpha1.PlatformWebhook,
		Secret:      nameOf(rb.Connection.Namespace, rb.Connection.Spec.CredentialsSecretRef.Name),
		Credentials: map[string]secret.Value{v1alpha1.WebhookSecretKey: placeholder, v1alpha1.WebhookTokenKey: placeholder},
		Webhook:     spec,
	})
	if err != nil {
		return "", fmt.Errorf("map ChatConnection %s: %w", r.Connection, err)
	}
	cfg.Logger = slog.New(slog.DiscardHandler)
	p, err := webhook.New(cfg)
	if err != nil { // the loader validated the spec, and the credential is the placeholder
		return "", fmt.Errorf("build the platform of ChatConnection %s: %w", r.Connection, err)
	}
	d := p.DecodeOffline(h, in.Body)
	dec := decodeReport(d, rb, spec)
	r.Decode = dec
	if d.Outcome != outcomeAccepted || !dec.ChannelMatched {
		return "", nil
	}
	v := replay.ClassifyEvent(d.Inbound)
	r.Verdict = r.verdict(rb, v, d.Inbound, v1alpha1.TriggerWebhookEvent, fieldsOf(dec))
	if v.Outcome != trigger.ReplayMatched {
		return v.Outcome, nil
	}
	tr := rb.Binding.Spec.Chat.Triggers[v.Trigger]
	m := trigger.Match{Binding: r.Binding, Index: v.Trigger, Fields: v.Fields, Thread: tr.Thread, PromptTemplate: tr.PromptTemplate, Message: d.Inbound, Webhook: true}
	r.Verdict.Thread = &ThreadReport{By: "connection", Value: d.Inbound.At.Thread}
	if th := spec.Thread; th != nil {
		r.Verdict.Thread.Prefix, r.Verdict.Thread.Field = th.Prefix, th.Field
	}
	if d.Inbound.At.Thread == "" {
		r.Verdict.Thread.Value = d.Inbound.At.ID // each event is a thread of its own
		r.Verdict.Thread.Missing = spec.Thread != nil
	}
	r.firstTurn(m, "", []string{"rate limits", "daily cap", "session state"})
	return v.Outcome, nil
}

// ignoredNote is the note for the connection's verify header, which the input carries and try does not read. Its words are true on
// the page too, which shows the note: no event there arrives as a webhook request either.
func ignoredNote(name string) string {
	return "header " + name + " ignored: it carries the signature, which is not checked when the event did not arrive as a webhook request"
}

// decodeReport is the report of d, the decode of a body on the connection whose spec is spec, for the Binding rb.
func decodeReport(d webhook.Decoded, rb config.ResolvedBinding, spec *v1alpha1.WebhookSpec) *DecodeReport {
	dec := &DecodeReport{Outcome: d.Outcome, Reason: d.Reason, Channel: d.Channel, BindingChannel: rb.Binding.Spec.Chat.Channel,
		Thread: d.Inbound.At.Thread, Actor: d.Actor, ActorFrom: d.ActorFrom, Identity: spec.Identity,
		Delivery: d.Delivery, DeliveryAbsent: d.DeliveryAbsent, DeliveryInvalid: d.DeliveryInvalid}
	switch d.Reason { // the webhook platform's words, which the reports and its metrics carry
	case "no_channel":
		dec.DroppedOn = slices.Clone(spec.Channel.From)
	case "no_actor":
		dec.DroppedOn = slices.Clone(spec.Actor.From)
	case "no_thread", "bad_id":
		dec.DroppedOn = []string{spec.Thread.Field}
		if i := slices.IndexFunc(spec.Fields, func(f v1alpha1.WebhookField) bool { return f.Name == spec.Thread.Field }); i >= 0 {
			if f := spec.Fields[i]; f.Header != "" {
				dec.DroppedFrom = []string{"header " + f.Header}
			} else {
				dec.DroppedFrom = slices.Clone(f.From)
			}
		}
	}
	dec.ChannelMatched = d.Channel != "" && d.Channel == dec.BindingChannel
	if spec.Delivery != nil {
		dec.DeliveryHeader = spec.Delivery.Header
	}
	if d.Fields == nil {
		return dec
	}
	dec.Fields = make([]FieldReport, len(d.Fields))
	for i, f := range d.Fields {
		src := d.Sources[i]
		fr := FieldReport{Name: f.Name, Kind: "text", From: src.From, Value: f.Value, Invalid: f.Invalid, Tried: make([]TriedValue, 0, len(src.Tried))}
		if f.ID {
			fr.Kind = "id"
		}
		fr.AbsentHeader = strings.HasPrefix(src.From, "header:") && !f.Present && !f.Invalid
		for _, c := range src.Tried {
			fr.Tried = append(fr.Tried, TriedValue{From: c.From, Raw: c.Raw, Problem: c.Problem})
		}
		dec.Fields[i] = fr
	}
	return dec
}

// fieldsOf indexes the decoded fields by name, for the misses.
func fieldsOf(dec *DecodeReport) map[string]FieldReport {
	out := map[string]FieldReport{}
	for _, f := range dec.Fields {
		out[f.Name] = f
	}
	return out
}

// runMessage turns the input into the message the Slack adapter would hand on, in the Binding's channel, and tries it against the
// Binding's message triggers. It returns the triggers' outcome.
func (r *Report) runMessage(rb config.ResolvedBinding, replay *trigger.Replay, in Input, c *samples.Case, workspace string) (trigger.ReplayOutcome, error) {
	channel := rb.Binding.Spec.Chat.Channel
	var hm chat.HistoryMessage
	var unread []string
	var sender string
	format := FormatCase
	if c != nil {
		m := c.Message
		msg := slack.Message{Channel: channel, TS: fixedTS, Text: m.Text,
			Bot: slack.BotPost{ID: m.Bot, Title: m.Title, TitleLink: m.Link, Fallback: m.Fallback, Footer: m.Footer, Text: m.Body}}
		if m.InThread {
			msg.ThreadTS = fixedThreadTS
		}
		hm, sender = chat.HistoryMessage{Message: slack.InboundOf(r.Connection, msg)}, "bot "+m.Bot
	} else {
		if len(in.Headers) > 0 {
			return "", &InputError{Problems: []Problem{{Part: PartInput, Message: "headers go only with a webhook body, and ChatConnection " + r.Connection + " is platform slack"}}}
		}
		format = FormatSlackJSON
		res, err := slack.DecodeHistoryJSON(r.Connection, channel, in.Body)
		switch {
		case errors.Is(err, slack.ErrNotHistoryMessage):
			return "", &InputError{Problems: []Problem{{Part: PartInput, Message: "the body is " + err.Error()}}}
		case err != nil:
			return "", fmt.Errorf("decode the Slack message: %w", err)
		case res.BotID == "" && !res.Message.Ignored:
			// Offline the bot's own identity is unknown, so a person's message could not be told from Agent Kourier's own, nor its
			// mention found: it would not be decoded as the live adapter decodes it.
			return "", &InputError{Problems: []Problem{{Part: PartInput, Message: "the message is a person's (it has no bot_id); only a bot's message can be tried"}}}
		}
		hm, unread = res.Message, res.Unread
		if res.BotID != "" {
			sender = "bot " + res.BotID
		}
		if res.Edited {
			r.Notes = append(r.Notes, noteEdited)
		}
	}
	r.Input = &InputInfo{Kind: KindMessage, Format: format, Source: in.Source}
	m := hm.Message
	link, _ := slack.PermalinkOf(workspace, m.At)
	r.Message = &MessageReport{Sender: sender, Text: m.Text, InThread: m.At.Thread != "" && m.At.Thread != m.At.ID, Unread: unread, Permalink: link}
	if b := m.Bot; b != nil {
		r.Message.Title, r.Message.Link, r.Message.Fallback, r.Message.Footer, r.Message.Body = b.Title, b.Link, b.Fallback, b.Footer, b.Body
	}
	v := replay.Classify(hm)
	r.Verdict = r.verdict(rb, v, m, v1alpha1.TriggerBotMessage, nil)
	switch {
	case v.Outcome != trigger.ReplayIgnored:
	case hm.Ignored:
		r.Verdict.Reason = ReasonDropped
	default: // the intake ignores no other message of a bot
		r.Verdict.Reason = ReasonThreadReply
	}
	if v.Outcome != trigger.ReplayMatched {
		return v.Outcome, nil
	}
	tr := rb.Binding.Spec.Chat.Triggers[v.Trigger]
	match := trigger.Match{Binding: r.Binding, Index: v.Trigger, Fields: v.Fields, Thread: tr.Thread, PromptTemplate: tr.PromptTemplate, Message: m}
	if tr.Thread.By == v1alpha1.ThreadByKey {
		r.Verdict.Thread = &ThreadReport{By: "key", Key: v.Fields["key"], Value: v.Fields["key"], CloseWhen: tr.Thread.CloseWhen}
	} else {
		r.Verdict.Thread = &ThreadReport{By: "message", Value: m.At.ID}
	}
	if match.Closes() { // the intake's own rule: it starts no turn, and renders none
		r.Verdict.Thread.Closes = true
		return v.Outcome, nil
	}
	var notEvaluated []string
	if format == FormatSlackJSON {
		notEvaluated = append(notEvaluated, "own post")
	}
	if tr.Thread.By != "" {
		notEvaluated = append(notEvaluated, "cooldown")
	}
	r.firstTurn(match, link, append(notEvaluated, "rate limits", "daily cap", "session state"))
	return v.Outcome, nil
}

// verdict is the report of v, the verdict on m, whose triggers of the input's type are those of typ (no personMessage trigger is tried on
// a bot's message). fields are a webhook event's decoded fields, which say which a miss read from an absent header.
func (r *Report) verdict(rb config.ResolvedBinding, v trigger.ReplayVerdict, m chat.Inbound, typ v1alpha1.TriggerType, fields map[string]FieldReport) *VerdictReport {
	triggers := rb.Binding.Spec.Chat.Triggers
	out := &VerdictReport{Why: make([]Miss, 0, len(v.Misses))}
	for _, tr := range triggers {
		if tr.Type == typ {
			out.TriggerCount++
		}
	}
	if v.Outcome == trigger.ReplayMatched {
		i, t := v.Trigger, string(triggers[v.Trigger].Type)
		out.Trigger, out.Type, out.Fields = &i, &t, maps.Clone(v.Fields)
		if out.Fields == nil {
			out.Fields = map[string]string{}
		}
	}
	for _, miss := range v.Misses {
		out.Why = append(out.Why, missOf(triggers[miss.Trigger], miss, m, fields))
	}
	return out
}

// missOf is the report of miss, a miss of tr on m: the rule's regex as the Binding writes it, and the value it was tested against.
func missOf(tr v1alpha1.Trigger, miss trigger.ReplayMiss, m chat.Inbound, fields map[string]FieldReport) Miss {
	out := Miss{Trigger: miss.Trigger, Step: miss.Step, Detail: miss.Detail}
	read := func(field string) string {
		if m.Webhook != nil {
			if f, ok := fields[field]; ok && f.AbsentHeader {
				out.AbsentHeader = strings.TrimPrefix(f.From, "header:")
			}
			return m.Webhook.Value(field)
		}
		return m.Field(v1alpha1.MessageField(field))
	}
	switch miss.Step {
	case "match":
		out.Pattern, out.Value = tr.Match[v1alpha1.MessageField(miss.Detail)], read(miss.Detail)
	case "exclude":
		out.Pattern, out.Value = tr.Exclude[v1alpha1.MessageField(miss.Detail)], read(miss.Detail)
	case "extract":
		e := tr.Extract[miss.Detail]
		out.Pattern, out.Value = e.Regex, read(string(e.Field))
	}
	return out
}

// firstTurn renders the first turn of m as the trigger start does, with link as the permalink, and says what is not evaluated when
// a turn would start.
func (r *Report) firstTurn(m trigger.Match, link string, notEvaluated []string) {
	turn, err := m.FirstTurn(link)
	if err != nil {
		refused := &Refusal{Ref: "template", Reason: "render_error"} // as the trigger start logs a template that fails to run
		var re *render.RefusedError
		if errors.As(err, &re) {
			refused = &Refusal{Ref: re.Ref, Reason: re.Reason.Code()}
		}
		r.FirstTurn = &FirstTurnReport{Refused: refused}
		return
	}
	r.FirstTurn = &FirstTurnReport{Text: turn.Text, Truncated: turn.Truncated}
	r.Verdict.NotEvaluated = notEvaluated
}

// problemsOf is a Problem for each of the joined errors of err, in part. A problem the loader places (a *config.Located) gives its
// file and document, and a problem with one field (a *v1alpha1.FieldError) gives its path; the message is what is left.
func problemsOf(part string, err error) []Problem {
	var errs []error
	var j interface{ Unwrap() []error }
	if errors.As(err, &j) {
		errs = j.Unwrap()
	} else {
		errs = []error{err}
	}
	out := make([]Problem, 0, len(errs))
	for _, e := range errs {
		p := Problem{Part: part, Message: e.Error()}
		if loc, ok := whole[*config.Located](e); ok {
			p.File, p.Document, p.Message = loc.File, loc.Document, loc.Err.Error()
			e = loc.Err
		}
		if fe, ok := whole[*v1alpha1.FieldError](e); ok {
			p.Path, p.Message = fe.Path, fe.Message
		}
		out = append(out, p)
	}
	return out
}

// whole is the T in err's chain when the T's text is all of err's: a wrapper that adds words of its own would lose them if its
// T were read in its place.
func whole[T error](err error) (T, bool) {
	var t T
	return t, errors.As(err, &t) && t.Error() == err.Error()
}

// rejectionProblem is the Problem of the broker's refusal of a Binding: the field that the rejection names, and its message less
// that field.
func rejectionProblem(r config.Rejection) Problem {
	p := Problem{Part: PartBinding, Reason: string(r.Reason), Message: r.Message}
	if r.Path != "" {
		p.Path, p.Message = r.Path, strings.TrimPrefix(r.Message, r.Path+": ")
	}
	return p
}
