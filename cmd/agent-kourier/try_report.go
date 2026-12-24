package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/agentkourier/agent-kourier/internal/bindingcheck"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	chatwebhook "github.com/agentkourier/agent-kourier/internal/chat/webhook"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The layout of try's text report.
const (
	// tryValueWidth is the most characters of a value the text shows: a longer one is cut, with an ellipsis. The JSON report and
	// the first turn have every value whole.
	tryValueWidth = 80
	// tryLineWidth is where the expect, and the line that says a message is a close, are wrapped.
	tryLineWidth = 120
	// sectionIndent is the indent of what follows a section's word (no turn, expect, agent), and labelWidth that of a value after
	// a label in a section.
	sectionIndent = "         "
	labelWidth    = 8
)

// writeTryJSON writes r as the try/v1 JSON document, with nothing escaped for HTML: the first turn's tags stay as the agent gets them.
func writeTryJSON(w io.Writer, r any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// writeTryText writes r for a person: what the input is, what the connection and the triggers make of it, the first turn whole or why
// there is none, the outcome, the expect and the agent check when there are any, and last the config's warnings. It is a function of r
// alone. Every value from the input is cleaned of control and format characters and cut to tryValueWidth; the first turn is cleaned and
// not cut.
func writeTryText(w io.Writer, r *tryout.Report) error {
	b := bufio.NewWriter(w)
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(b, format+"\n", args...) }
	p("try %s against Binding %s", cleanText(r.Input.Source), r.Binding)
	connection := fmt.Sprintf("connection %s (%s)", r.Connection, r.Platform)
	switch r.Input.Format {
	case tryout.FormatCase:
		connection += ": the message as the Slack adapter hands it on"
	case tryout.FormatSlackJSON:
		connection += ": the message as the Slack adapter reads it (top-level text and the first attachment)"
	}
	p("%s", connection)
	for _, note := range r.Notes {
		p("%s", note)
	}
	p("")
	if r.Message != nil {
		writeMessage(b, r.Message)
	}
	if r.Decode != nil {
		writeDecode(b, r.Decode)
	}
	if r.Verdict != nil {
		p("")
		writeVerdict(b, r)
	}
	turn := r.TurnStarts()
	if turn {
		p("")
		writeFirstTurn(b, r.FirstTurn)
	}
	p("")
	switch {
	case turn: // the first turn is above
	case r.Verdict != nil && r.Verdict.Thread != nil && r.Verdict.Thread.Closes:
		wrapped(b, closeText(r.Verdict.Thread))
	case r.FirstTurn != nil && r.FirstTurn.Refused != nil:
		p("%s", refusedText(r.FirstTurn.Refused))
	case r.Agent != nil:
		p("no turn: the input starts none")
	default:
		p("no turn: the agent is not called")
	}
	p("outcome  %s", outcomeText(r.Outcome))
	if r.Expect != nil {
		writeExpect(b, r)
	}
	if r.Agent != nil {
		p("no turn was sent: --agent checks the agent card only")
		writeAgent(b, r.Agent)
	} else if turn {
		p("not sent: add --agent to check the agent")
	}
	writeWarnings(b, r.Warnings)
	return b.Flush()
}

// writeWarnings writes the config's warnings, after the rest of the report, each where it is and what it says: nothing when there are
// none. A file's name and a path can quote whatever the directory holds, so they are cleaned.
func writeWarnings(w io.Writer, warnings []tryout.Problem) {
	if len(warnings) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "\nwarnings (%d), which Agent Kourier accepts as written\n", len(warnings))
	for _, p := range warnings {
		where := cleanText(p.File)
		if p.Document > 0 {
			where += fmt.Sprintf("#%d", p.Document)
		}
		if p.Path != "" {
			where += ": " + cleanText(p.Path)
		}
		wrapped(w, "  "+where+": "+cleanText(p.Message))
	}
}

// outcomeText is the outcome's word, and the trigger that took the input when one did.
func outcomeText(o *tryout.OutcomeReport) string {
	if o.Trigger == nil {
		return o.Word
	}
	return fmt.Sprintf("%s by trigger %d", o.Word, *o.Trigger)
}

// value is a value of the input as the text shows it: cleaned, cut, and a dash when it is empty.
func value(s string) string {
	return orDash(cut(cleanText(s), tryValueWidth))
}

// quoted is a value of the input in double quotes, cleaned and cut.
func quoted(s string) string { return `"` + cut(cleanText(s), tryValueWidth) + `"` }

// labelled writes a line of a section: two spaces, the label, and the value after it.
func labelled(w io.Writer, label, text string) {
	_, _ = fmt.Fprintf(w, "  %-*s  %s\n", labelWidth, label, text)
}

// writeMessage writes the message a message input carries, as the Slack adapter hands it on: the fields a botMessage trigger
// reads that it has.
func writeMessage(w io.Writer, m *tryout.MessageReport) {
	_, _ = fmt.Fprintln(w, "message")
	labelled(w, "sender", value(m.Sender))
	for _, f := range []struct{ label, value string }{
		{"title", m.Title}, {"link", m.Link}, {"fallback", m.Fallback}, {"footer", m.Footer}, {"body", m.Body}, {"text", m.Text},
	} {
		if f.value != "" {
			labelled(w, f.label, value(f.value))
		}
	}
	if m.InThread {
		labelled(w, "thread", "a reply in a thread")
	}
	if len(m.Unread) > 0 {
		labelled(w, "unread", strings.Join(m.Unread, ", ")+": the Slack adapter does not read these, so no trigger sees them")
	}
}

// writeDecode writes what the webhook connection made of the input: its outcome, the channel, the thread, the actor, the delivery,
// and each field, with where it came from.
func writeDecode(w io.Writer, d *tryout.DecodeReport) {
	switch d.Outcome {
	case "accepted":
		_, _ = fmt.Fprintln(w, "decode   accepted")
	case "self":
		_, _ = fmt.Fprintf(w, "decode   self: the actor %s is the connection's identity, so the connection drops the event\n", value(d.Actor))
	default:
		_, _ = fmt.Fprintf(w, "decode   %s (%s): the connection drops the event%s\n", d.Outcome, d.Reason, droppedOnText(d))
	}
	switch {
	case d.Channel == "":
	case d.ChannelMatched:
		labelled(w, "channel", value(d.Channel)+"  (the Binding's channel)")
	default:
		labelled(w, "channel", fmt.Sprintf("%s  NOT the Binding's channel %s: no trigger of this Binding sees this event", value(d.Channel), d.BindingChannel))
	}
	if d.Thread != "" {
		labelled(w, "thread", value(d.Thread))
	}
	switch {
	case d.Actor == "":
	case d.Outcome == "self":
		labelled(w, "actor", fmt.Sprintf("%s  (from %s)", value(d.Actor), d.ActorFrom))
	default:
		labelled(w, "actor", value(d.Actor))
	}
	if d.Outcome == "accepted" {
		labelled(w, "delivery", deliveryText(d))
	}
	if d.Fields == nil {
		labelled(w, "fields", "not read: the event was dropped at the "+droppedAt(d)+" step")
		return
	}
	_, _ = fmt.Fprintln(w, "  fields")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "    NAME\tKIND\tSOURCE\tVALUE")
	for _, f := range d.Fields {
		from := "-"
		if h, ok := strings.CutPrefix(f.From, "header:"); ok {
			from = "header " + h
		} else if f.From != "" {
			from = f.From
		}
		_, _ = fmt.Fprintf(tw, "    %s\t%s\t%s\t%s\n", f.Name, f.Kind, from, fieldValue(f))
	}
	_ = tw.Flush()
}

// deliveryText is the delivery ID, or why there is none.
func deliveryText(d *tryout.DecodeReport) string {
	switch {
	case d.Delivery != "":
		return value(d.Delivery)
	case d.DeliveryHeader == "":
		return "-  (the connection reads no delivery header)"
	case d.DeliveryInvalid:
		return "-  (the " + d.DeliveryHeader + " header failed the id check: the broker only logs and traces it)"
	}
	return "-  (no " + d.DeliveryHeader + " header: the broker only logs and traces it)"
}

// droppedOnText says what the step that dropped an event read, or "" for a step that reads no one value (the parse).
func droppedOnText(d *tryout.DecodeReport) string {
	on := strings.Join(d.DroppedOn, ", ")
	if len(d.DroppedFrom) > 0 {
		on += " (" + strings.Join(d.DroppedFrom, ", ") + ")"
	}
	switch {
	case on == "":
		return ""
	case d.Reason == "no_channel":
		return "; it reads the channel from " + on
	case d.Reason == "no_actor":
		return "; it reads the actor from " + on
	case d.Reason == "bad_id":
		return "; it reads the thread from the field " + on + ", whose value must pass the id check and hold no colon"
	}
	return "; it reads the thread from the field " + on + ", which has no value in the event (with thread.whenMissing: keep, the connection" +
		" takes it as a thread of its own)"
}

// droppedAt is the step of the webhook platform that dropped an event before its fields were read.
func droppedAt(d *tryout.DecodeReport) string {
	switch {
	case d.Outcome == "malformed":
		return "parse"
	case d.Reason == "no_channel":
		return "channel"
	}
	return "actor"
}

// fieldValue is a field's value as the text shows it: the value, that its header is absent, or that the id field is invalid. Each value
// that failed the id check is there, with the check it failed, and where it came from when a later one took its place.
func fieldValue(f tryout.FieldReport) string {
	tried := make([]string, len(f.Tried))
	for i, t := range f.Tried {
		tried[i] = quoted(t.Raw) + " " + problemWords(t.Problem)
		if !f.Invalid {
			tried[i] = t.From + ": " + tried[i]
		}
	}
	switch {
	case f.Invalid:
		return "invalid: " + strings.Join(tried, "; ")
	case f.AbsentHeader:
		return "-   " + absentHeaderText(strings.TrimPrefix(f.From, "header:"))
	case len(tried) > 0:
		return value(f.Value) + "  (passed over " + strings.Join(tried, "; ") + ")"
	}
	return value(f.Value)
}

// absentHeaderText says that the header called name, which a field of the connection reads, is not in the input, and how to give it. The
// name is the config's, and a header's name may hold a quote.
func absentHeaderText(name string) string {
	return "header " + name + " is absent from the input (add --header " + shellQuote(name+": <value>") + " to a --body)"
}

// The characters besides ASCII letters and digits that a value may hold, as the text names them when one is refused: an id field and
// .Key; .State, .Channel and a .Fields value of a message; and .Link. They are the renderer's rules and the id check of the webhook
// platform, which a test holds them to.
const (
	idExtra   = "_.-:/"
	nameExtra = "_.-:"
	linkExtra = "-._~:/?#=&"
)

// refusedCharacters is the characters besides ASCII letters and digits that the value ref of a template may hold.
func refusedCharacters(ref string) string {
	switch ref {
	case "Key":
		return idExtra
	case "Link":
		return linkExtra
	}
	return nameExtra
}

// problemWords says what an id value that failed the check is.
func problemWords(problem string) string {
	switch problem {
	case chatwebhook.ProblemTooLong:
		return "is longer than 128 bytes"
	case chatwebhook.ProblemCharacter:
		return "holds a character other than ASCII letters, digits and " + idExtra
	}
	return "failed the id check (" + problem + ")"
}

// writeVerdict writes what the Binding's triggers made of the input: the trigger that matches it, what it extracted, the thread and what
// try cannot evaluate; or, when none does, where each trigger turned the input away or why none was tried. What the input came to is the
// outcome line's to say, since an input that a trigger matches may start no turn.
func writeVerdict(w io.Writer, r *tryout.Report) {
	v := r.Verdict
	_, _ = fmt.Fprintf(w, "triggers (%d), first match wins\n", v.TriggerCount)
	if v.Trigger == nil {
		if why := noTriggerText(r); why != "" {
			_, _ = fmt.Fprintln(w, "  "+why)
		}
		for _, m := range v.Why {
			_, _ = fmt.Fprintf(w, "  trigger %d: %s\n", m.Trigger, missText(m))
		}
		return
	}
	_, _ = fmt.Fprintf(w, "  trigger %d (%s) matches it\n", *v.Trigger, *v.Type)
	names := slices.Sorted(maps.Keys(v.Fields))
	width := len("thread")
	for _, n := range names {
		width = max(width, len(n))
	}
	line := func(label, text string) { _, _ = fmt.Fprintf(w, "  %-*s  %s\n", width, label, text) }
	for _, n := range names {
		line(n, value(v.Fields[n]))
	}
	if v.Thread != nil {
		line("thread", threadText(v.Thread))
	}
	if r.Message != nil {
		link := r.Message.Permalink
		if link == "" {
			link = "empty: the workspace URL is unknown offline (--workspace-url sets it)"
		}
		_, _ = fmt.Fprintf(w, "  permalink (.Link)  %s\n", link)
	}
	if v.NotEvaluated != nil {
		_, _ = fmt.Fprintf(w, "  not evaluated: %s\n", strings.Join(v.NotEvaluated, ", "))
	}
}

// noTriggerText says why no trigger was tried on the input, or "" when one was.
func noTriggerText(r *tryout.Report) string {
	switch v := r.Verdict; {
	case v.Reason == tryout.ReasonThreadReply:
		return "a bot's reply in a thread, on which no botMessage trigger is tried"
	case v.Reason == tryout.ReasonDropped:
		return "the Slack adapter drops the message before any trigger sees it (a subtype it does not read, or nothing to read)"
	case r.Outcome.Word == string(samples.OutcomeOtherBot) && v.TriggerCount == 0:
		return "the Binding has no botMessage trigger"
	case r.Outcome.Word == string(samples.OutcomeOtherBot):
		return "no botMessage trigger names the sender"
	}
	return ""
}

// missText says where a trigger turned the input away: the step, the rule's regex and the value it was tested against.
func missText(m tryout.Miss) string {
	rule := fmt.Sprintf("%s %s '%s'", m.Step, cleanText(m.Detail), cleanText(m.Pattern))
	switch {
	case m.Step == "sender" && m.Detail == "kind":
		return "sender: a sender of the trigger's ID, of another kind"
	case m.Step == "sender":
		return "sender: not the trigger's sender"
	case m.AbsentHeader != "":
		return rule + ": " + absentHeaderText(m.AbsentHeader)
	case m.Step == "exclude":
		return rule + " matched " + quoted(m.Value)
	}
	return rule + " did not match " + quoted(m.Value)
}

// threadText is the thread a match's turn would belong to.
func threadText(t *tryout.ThreadReport) string {
	switch t.By {
	case "connection":
		switch {
		case t.Missing:
			return fmt.Sprintf("%s (the event's own: it has no value in the thread's field %s, and the connection's thread.whenMissing is keep)",
				value(t.Value), t.Field)
		case t.Field == "":
			return value(t.Value) + " (the event's own: the connection names no thread)"
		case t.Prefix == "":
			return fmt.Sprintf("%s (the connection's thread: field %s)", value(t.Value), t.Field)
		}
		return fmt.Sprintf("%s (the connection's thread: prefix %s, field %s)", value(t.Value), t.Prefix, t.Field)
	case "key":
		text := "by key: " + value(t.Key)
		if len(t.CloseWhen) > 0 {
			text += " (closes on " + closeWhenText(t) + ")"
		}
		return text
	}
	return "by message: " + value(t.Value) + " (the message opens a thread of its own)"
}

// closeWhenText is the fields and values of a thread's closeWhen, in the order of the fields' names.
func closeWhenText(t *tryout.ThreadReport) string {
	var on []string
	for _, k := range slices.Sorted(maps.Keys(t.CloseWhen)) {
		on = append(on, k+" "+t.CloseWhen[k])
	}
	return strings.Join(on, ", ")
}

// closeText says why a close starts no turn, and what the broker does with the thread of its key: one of two things, by the state of that
// thread, which try cannot know (trigger.DecisionClosed and trigger.DecisionCloseUnknown).
func closeText(t *tryout.ThreadReport) string {
	text := "no turn: the message is a close: its fields satisfy closeWhen (" + closeWhenText(t) + "), so the broker starts no turn"
	if t.Key == "" {
		return text + ". Its key is empty, so there is no thread to close, and the broker posts nothing."
	}
	return text + ". If the key's thread is open and its turn started, the broker posts \"Resolved at <time>.\" in it and closes it;" +
		" otherwise it posts nothing. try does not know which."
}

// writeFirstTurn writes the first turn whole, as the agent would get it, each line cleaned of control and format characters.
func writeFirstTurn(w io.Writer, t *tryout.FirstTurnReport) {
	cutNote := ""
	if t.Truncated {
		cutNote = "; the template's output was cut at 4000 UTF-16 units, as it is live"
	}
	_, _ = fmt.Fprintf(w, "first turn (%d bytes%s), as the agent would get it\n", len(t.Text), cutNote)
	for _, line := range strings.Split(strings.TrimSuffix(t.Text, "\n"), "\n") {
		if line = cleanText(line); line == "" {
			_, _ = fmt.Fprintln(w, "  │")
		} else {
			_, _ = fmt.Fprintln(w, "  │ "+line)
		}
	}
}

// refusedText says why a match starts no turn: the value the template reads that was refused, or a template that failed.
func refusedText(f *tryout.Refusal) string {
	if f.Ref == "template" {
		return "first turn refused: " + f.Reason + " (template); no turn starts"
	}
	what := map[string]string{
		"invalid": "is invalid", "too_long": "is too long", "not_link": "is not an http or https URL",
		"characters": `holds a character other than ASCII letters, digits and "` + refusedCharacters(f.Ref) + `"`,
	}[f.Reason]
	return fmt.Sprintf("first turn refused: the template reads .%s, which %s; no turn starts", f.Ref, cmp.Or(what, "is refused ("+f.Reason+")"))
}

// writeExpect writes where the expect came from, and whether the input got the outcome it was expected to.
func writeExpect(w io.Writer, r *tryout.Report) {
	e := r.Expect
	label := "expect   from " + cmp.Or(map[string]string{tryout.ExpectFromSample: "the sample", tryout.ExpectFromCase: "the case", tryout.ExpectFromFlag: "--expect"}[e.From], e.From) + ": "
	if !e.Held {
		wrapped(w, label+"mismatch: "+cleanText(strings.Join(r.Mismatches(quoted), "; ")))
		return
	}
	parts := []string{e.Want.Outcome}
	if e.Want.Trigger != nil {
		parts = append(parts, fmt.Sprintf("trigger %d", *e.Want.Trigger))
	}
	if len(e.Want.Fields) > 0 {
		parts = append(parts, "fields "+strings.Join(fieldOrder(r, e.Want.Fields), ", "))
	}
	wrapped(w, label+"as expected ("+strings.Join(parts, ", ")+")")
}

// fieldOrder is the names of fields in the order of the connection's fields, when the input is a webhook event's, and then sorted.
func fieldOrder(r *tryout.Report, fields map[string]string) []string {
	var out []string
	if r.Decode != nil {
		for _, f := range r.Decode.Fields {
			if _, ok := fields[f.Name]; ok {
				out = append(out, f.Name)
			}
		}
	}
	for _, n := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(out, n) {
			out = append(out, cleanText(n))
		}
	}
	return out
}

// wrapped writes text, wrapped at spaces to tryLineWidth, each line after the first indented under the section's word. The spaces text
// starts with stay at the start of its first line.
func wrapped(w io.Writer, text string) {
	words := strings.TrimLeft(text, " ")
	line := text[:len(text)-len(words)]
	for _, word := range strings.Split(words, " ") {
		if strings.TrimSpace(line) != "" && len([]rune(line))+1+len([]rune(word)) > tryLineWidth {
			_, _ = fmt.Fprintln(w, line)
			line = sectionIndent + word
			continue
		}
		if strings.TrimSpace(line) == "" {
			line += word
		} else {
			line += " " + word
		}
	}
	_, _ = fmt.Fprintln(w, line)
}

// writeAgent writes the agent check: the broker's reason and message, the cause it keeps out of the status, where the token was
// read, where the Secret that could not be read was looked for, the URL, and that the check is not the broker's own route to the agent.
func writeAgent(w io.Writer, a *tryout.AgentReport) {
	indented := func(text string) { _, _ = fmt.Fprintln(w, sectionIndent+text) }
	if a.Reason == string(bindingcheck.ReasonOK) && a.Card != nil {
		_, _ = fmt.Fprintf(w, "agent    OK: fetched the card of %s at %s with the Binding's credentials\n", value(a.Card.Name), a.Card.URL)
	} else {
		_, _ = fmt.Fprintf(w, "agent    %s: %s\n", a.Reason, a.Message)
	}
	if a.Cause != "" {
		indented("cause: " + cleanText(a.Cause))
	}
	switch {
	case a.TokenFile == nil:
		indented("token  none: the Binding names no token Secret")
	case a.UnreadableFile == nil || *a.UnreadableFile != *a.TokenFile: // the check reads the token first
		indented("token  from " + secretsShown + "/" + *a.TokenFile)
	}
	if a.UnreadableFile != nil {
		indented("looked for " + secretsShown + "/" + *a.UnreadableFile)
	}
	if a.URLReplaced {
		indented("URL replaced by --agent-url (the AgentBackend names " + a.BackendURL + ")")
	} else {
		indented("URL    " + a.URL + ", the AgentBackend's")
	}
	indented("this checks the agent and the credentials, not the broker's own route to the agent;")
	indented("after apply, the Binding's BackendReachable condition is that check")
}

// writeExamplesText writes a run of kept example events for a person: one line for each, in the index's order, that says whether its
// expect held and its summary, how it did not, or why it could not be run; then how many did each. A set with none says so, naming dir,
// the directory it has none in. Every value is cleaned of control and format characters, and a value of the input is cut as the report
// cuts it.
func writeExamplesText(w io.Writer, r *tryout.ExamplesReport, dir string) error {
	b := bufio.NewWriter(w)
	if len(r.Examples) == 0 {
		_, _ = fmt.Fprintf(b, "No kept example events in %s.\n", cleanText(dir))
		return b.Flush()
	}
	tw := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	var held, missed, notRun int
	for _, e := range r.Examples {
		word, text := "held", e.Summary
		switch {
		case len(e.Report.Problems) > 0:
			word, text, notRun = "not run", examplesProblemText(e.Report.Problems), notRun+1
		case !e.Held:
			word, text, missed = "missed", strings.Join(e.Report.Mismatches(quoted), "; "), missed+1
		default:
			held++
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", word, cleanText(e.Name), cleanText(text))
	}
	_ = tw.Flush()
	counts := []string{fmt.Sprintf("%d held", held)}
	if missed > 0 {
		counts = append(counts, fmt.Sprintf("%d missed", missed))
	}
	if notRun > 0 {
		counts = append(counts, fmt.Sprintf("%d not run", notRun))
	}
	noun := "kept example events"
	if len(r.Examples) == 1 {
		noun = "kept example event"
	}
	_, _ = fmt.Fprintf(b, "%d %s: %s\n", len(r.Examples), noun, strings.Join(counts, ", "))
	return b.Flush()
}

// examplesProblemText is why a kept example event could not be run: each problem of its report, where it is and what it says, one
// after the other.
func examplesProblemText(problems []tryout.Problem) string {
	texts := make([]string, len(problems))
	for i, p := range problems {
		where := ""
		if p.File != "" {
			where = p.File
			if p.Document > 0 {
				where += fmt.Sprintf("#%d", p.Document)
			}
			where += ": "
		}
		if p.Path != "" {
			where += p.Path + ": "
		}
		texts[i] = where + p.Message
	}
	return strings.Join(texts, "; ")
}

// listSamples writes the built-in samples: a table for a person, or their metadata as a JSON array.
func listSamples(w io.Writer, asJSON bool) error {
	all, err := tryout.Samples()
	if err != nil {
		return err
	}
	if asJSON {
		return writeTryJSON(w, all)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tRECIPE\tKIND\tWHAT IT SHOWS")
	for _, s := range all {
		kind := "webhook"
		if s.Case != nil {
			kind = "message"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, s.Recipe, kind, s.Summary)
	}
	return tw.Flush()
}
