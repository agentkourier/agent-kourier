package tryout

import (
	"strconv"
	"strings"
)

// Schema is the name and version of the report's JSON form. A field added later keeps it; a field renamed or removed is try/v2.
const Schema = "try/v1"

// Report is what Run makes of one input against one Binding: the JSON document agent-kourier try prints with --json, and what its
// text is written from. A section that does not apply is null, never left out, and a list that is empty is [], never null, unless
// its doc says null means something.
type Report struct {
	// Schema is always Schema.
	Schema string `json:"schema"`
	// Binding is the Binding tried, "namespace/name"; Connection is its ChatConnection, and Platform the connection's spec.platform.
	// Each is empty when the run ended before it was known.
	Binding    string `json:"binding"`
	Connection string `json:"connection"`
	Platform   string `json:"platform"`
	// Input says what was tried. Null on a report of problems only.
	Input *InputInfo `json:"input"`
	// SignatureChecked is always false: try reads a file, which carries no signature to verify.
	SignatureChecked bool `json:"signatureChecked"`
	// Problems are the problems with the request that stopped the run (InputError). The other sections are then null.
	Problems []Problem `json:"problems"`
	// Warnings are what the config holds that the broker accepts and that is not finished (Inspection.Warnings). They change no
	// section and no outcome. [] on a report of problems, which outrank them.
	Warnings []Problem `json:"warnings"`
	// Message is the message a message input carries, as the Slack adapter hands it on. Null for a webhook input.
	Message *MessageReport `json:"message"`
	// Decode is what the webhook connection made of a webhook input. Null for a message input.
	Decode *DecodeReport `json:"decode"`
	// Verdict is what the Binding's triggers made of the input. Null when no trigger saw it: a webhook event the connection dropped,
	// or one of a channel other than the Binding's.
	Verdict *VerdictReport `json:"verdict"`
	// FirstTurn is the turn a match starts, or why it does not. Null when nothing matched, and for a close (ThreadReport.Closes), whose
	// prompt the broker never renders.
	FirstTurn *FirstTurnReport `json:"firstTurn"`
	// Outcome is what the input came to, in the word an expect names: the one answer of the run. Null on a report of problems only.
	Outcome *OutcomeReport `json:"outcome"`
	// Agent is the agent check (CheckAgent), which Run does not make: null in Run's report, for the caller to fill.
	Agent *AgentReport `json:"agent"`
	// Expect compares the input's outcome with the expect it was given. Null when none was.
	Expect *ExpectReport `json:"expect"`
	// Notes are lines that hold for the whole run, such as that the signature was not checked.
	Notes []string `json:"notes"`
}

// The input kinds and formats a report names.
const (
	// KindMessage is a Slack message; KindWebhook is a webhook event's body and headers.
	KindMessage = "message"
	KindWebhook = "webhook"
	// FormatCase is a message case (samples.Case), FormatSlackJSON a message as Slack's API returns it, and FormatJSON a webhook body.
	FormatCase      = "case"
	FormatSlackJSON = "slack-json"
	FormatJSON      = "json"
)

// InputInfo says what was tried.
type InputInfo struct {
	// Kind is KindMessage or KindWebhook; Format is FormatCase or FormatSlackJSON for a message and FormatJSON for a webhook body.
	Kind   string `json:"kind"`
	Format string `json:"format"`
	// Source names the input as the caller named it (Input.Source): a file, "stdin", a sample's name.
	Source string `json:"source"`
}

// MessageReport is a message as the Slack adapter hands it on: the fields a botMessage trigger reads.
type MessageReport struct {
	// Sender is "bot <id>", the message's bot_id, whether or not the adapter drops the message. Empty for a dropped message
	// that has none: try refuses any other message without a bot_id, since it is a person's.
	Sender string `json:"sender"`
	// Title, Link, Fallback, Footer and Body are the fields of the bot's first attachment, and Text the message's own text.
	Title    string `json:"title"`
	Link     string `json:"link"`
	Fallback string `json:"fallback"`
	Footer   string `json:"footer"`
	Body     string `json:"body"`
	Text     string `json:"text"`
	// InThread says the message is a reply inside a thread.
	InThread bool `json:"inThread"`
	// Permalink is the message's permalink as the Slack adapter would make it, what a template reads as .Link: empty when the request
	// gave no workspace URL, as it is live when the adapter knows no workspace address.
	Permalink string `json:"permalink"`
	// Unread lists what the adapter's conversion of a Slack message did not read: "attachments[1]" (or "attachments[1..N]") for the
	// attachments after the first, and "blocks" for the blocks of a bot's post. Empty for a message that has none, and null for a case,
	// which holds only what is read.
	Unread []string `json:"unread"`
}

// DecodeReport is what the webhook connection made of a body and its headers: steps 2 to 5 of the webhook platform, without the
// signature (step 1).
type DecodeReport struct {
	// Outcome is "accepted", or the drop of the step that ended the request (malformed, unmapped, self, ignored), and Reason that
	// step's reason (schema, depth, duplicate_key, no_channel, no_actor, bad_id, no_thread); empty for accepted and self.
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	// DroppedOn is what the step that dropped the event read, as the connection's spec names it: the JSON Pointers of channel.from
	// (no_channel) or actor.from (no_actor), in order, or the name of the thread's field (no_thread, bad_id). Null for any other
	// outcome and reason.
	DroppedOn []string `json:"droppedOn"`
	// DroppedFrom is, for no_thread and bad_id, where the thread's field reads its value: its JSON Pointers, in order, or "header" and
	// its header's name. Null for any other outcome and reason.
	DroppedFrom []string `json:"droppedFrom"`
	// Channel is the event's channel, once the connection found one, and BindingChannel the Binding's chat.channel. ChannelMatched
	// says they are the same, so that the Binding's triggers see the event.
	Channel        string `json:"channel"`
	BindingChannel string `json:"bindingChannel"`
	ChannelMatched bool   `json:"channelMatched"`
	// Thread is the thread the connection derived (prefix and field), empty when the request was dropped or the connection names no thread.
	Thread string `json:"thread"`
	// Actor is who caused the event and ActorFrom the pointer it came from (on self, the one that is the identity); Identity is the
	// connection's spec.webhook.identity.
	Actor     string `json:"actor"`
	ActorFrom string `json:"actorFrom"`
	Identity  string `json:"identity"`
	// Delivery is the delivery ID, read from DeliveryHeader. When it is empty, DeliveryAbsent says the header has no value in the
	// input, and DeliveryInvalid that its value failed the id check. The broker only logs and traces the delivery ID.
	Delivery        string `json:"delivery"`
	DeliveryHeader  string `json:"deliveryHeader"`
	DeliveryAbsent  bool   `json:"deliveryAbsent"`
	DeliveryInvalid bool   `json:"deliveryInvalid"`
	// Fields are the connection's fields in its order, once the decode read them. Null when it ended before that step.
	Fields []FieldReport `json:"fields"`
}

// FieldReport is one field of a webhook connection, as the decode read it from the input.
type FieldReport struct {
	Name string `json:"name"`
	// Kind is "id" or "text".
	Kind string `json:"kind"`
	// From is where the value came from: "header:<Name>" for a header field; for a field of pointers, the pointer of the value the
	// field took or, for an Invalid field, the first that resolved; empty when none resolved.
	From string `json:"from"`
	// Value is the value, whole: empty when the field is absent or invalid.
	Value string `json:"value"`
	// Invalid says the id field had values and none passed the id check; Tried lists them.
	Invalid bool `json:"invalid"`
	// AbsentHeader says the field reads a header that the input does not have.
	AbsentHeader bool `json:"absentHeader"`
	// Tried lists, in order, each value of an id field that failed the id check and was passed over, for the value after them or, when
	// Invalid, for none.
	Tried []TriedValue `json:"tried"`
}

// TriedValue is a value of an id field that failed the id check.
type TriedValue struct {
	// From is where it came from, as FieldReport.From names it; Raw is the value, whole and untrusted.
	From string `json:"from"`
	Raw  string `json:"raw"`
	// Problem is the check it failed: too_long or character.
	Problem string `json:"problem"`
}

// VerdictReport is what the Binding's triggers made of the input, by the intake's own matcher: the trigger that took it or, when none
// did, why. What the input came to is Report.Outcome, since an input that a trigger takes may start no turn (ThreadReport.Closes,
// FirstTurnReport.Refused).
type VerdictReport struct {
	// Reason says why a message is ignored: ReasonThreadReply or ReasonDropped. Empty for any other outcome.
	Reason string `json:"reason"`
	// TriggerCount is how many triggers of the input's type the Binding has (botMessage for a message, webhookEvent for an event):
	// the ones tried, in order, the first match winning. It is 0 for a Binding that takes no bot's post, whose outcome is other_bot.
	TriggerCount int `json:"triggerCount"`
	// Trigger and Type are the index in chat.triggers and the type of the trigger that took the input, and Fields the values it
	// extracted. Null when none did.
	Trigger *int              `json:"trigger"`
	Type    *string           `json:"type"`
	Fields  map[string]string `json:"fields"`
	// Thread is the thread the turn would belong to. Null when no trigger took the input.
	Thread *ThreadReport `json:"thread"`
	// NotEvaluated lists what try cannot know, when a turn would start: "cooldown" (a message trigger with thread.by), "rate limits",
	// "daily cap", "session state", and "own post" (a Slack message's JSON, whose sender may be Agent Kourier itself). Null when no
	// turn would start.
	NotEvaluated []string `json:"notEvaluated"`
	// Why says, for unmatched and excluded, where each trigger of the input's type turned it away.
	Why []Miss `json:"why"`
}

// The reasons of an ignored message, VerdictReport.Reason.
const (
	// ReasonThreadReply is a bot's reply inside a thread, on which no botMessage trigger is tried.
	ReasonThreadReply = "thread_reply"
	// ReasonDropped is a message the Slack adapter drops before any trigger sees it: one of a subtype it does not read, or with nothing
	// to read in it.
	ReasonDropped = "dropped"
)

// ThreadReport is the thread a match's turn would belong to.
type ThreadReport struct {
	// By is "connection" for a webhook event (the connection's thread), "key" for a message trigger with thread.by key, and
	// "message" for one without, whose message opens a thread of its own.
	By string `json:"by"`
	// Prefix and Field are the connection's thread prefix and field, for By connection.
	Prefix string `json:"prefix"`
	Field  string `json:"field"`
	// Key is the key the trigger extracted, for By key.
	Key string `json:"key"`
	// Value is the thread: the connection's prefix and field value (or the event's own ID when the connection names no thread, or
	// when Missing), the key, or the message's ts.
	Value string `json:"value"`
	// Missing says, for By connection, that the event has no value in the connection's thread field, and the connection keeps such
	// an event (thread.whenMissing keep) as a thread of its own.
	Missing bool `json:"missing"`
	// CloseWhen is the trigger's thread.closeWhen, for By key; null otherwise.
	CloseWhen map[string]string `json:"closeWhen"`
	// Closes says the message's fields satisfy CloseWhen: the broker starts no turn for it, whatever the state of the key's thread, and
	// closes that thread if it is open, which try cannot know.
	Closes bool `json:"closes"`
}

// Miss is where one trigger turned the input away.
type Miss struct {
	// Trigger is the trigger's index in chat.triggers; Step is "sender", "match", "exclude" or "extract"; Detail is the field of a
	// match or exclude regex, the name of an extract entry, or "kind" for a sender of the trigger's ID and another kind.
	Trigger int    `json:"trigger"`
	Step    string `json:"step"`
	Detail  string `json:"detail"`
	// Pattern is the rule's regex as the Binding writes it, empty for step sender. Value is what it was tested against, whole:
	// the message field, or the event's field (empty when absent or invalid).
	Pattern string `json:"pattern"`
	Value   string `json:"value"`
	// AbsentHeader is the header that a webhook field of the rule reads and the input does not have, empty otherwise.
	AbsentHeader string `json:"absentHeader"`
}

// FirstTurnReport is the turn a match starts, as the agent would get it, or the refusal that stops it.
type FirstTurnReport struct {
	// Text is the rendered prompt, whole: the template's output, then the untrusted block. Empty when refused.
	Text string `json:"text"`
	// Truncated says the template's output was cut at the instruction cap.
	Truncated bool `json:"truncated"`
	// Refused is why no turn starts, null when one does.
	Refused *Refusal `json:"refused"`
}

// Refusal is a refused first turn: the value a template reads that failed its check (Ref "Fields.headSHA", Reason "invalid"), or
// a template that failed to run (Ref "template", Reason "render_error"), as the broker logs them.
type Refusal struct {
	Ref    string `json:"ref"`
	Reason string `json:"reason"`
}

// OutcomeReport is what an input came to: the one word for it, which an expect is compared with, and the trigger that took the input.
type OutcomeReport struct {
	// Word is one of samples.Outcomes: for an input that a trigger took, matched when a turn would start, closed for a close and refused
	// for a refused first turn; for one that none took, the triggers' verdict; and for one that no trigger saw, the connection's drop, or
	// other_channel for an event of a channel other than the Binding's.
	Word string `json:"word"`
	// Trigger is the index in chat.triggers of the trigger that took the input. Null when none did.
	Trigger *int `json:"trigger"`
}

// AgentReport is the agent check: the card fetch the Binding's BackendReachable condition makes, from here.
type AgentReport struct {
	// Checked is always true: the check ran.
	Checked bool `json:"checked"`
	// TurnSent is always false: the check sends the agent no turn and no message.
	TurnSent bool `json:"turnSent"`
	// URL is the backend URL the check used, and BackendURL the AgentBackend's; URLReplaced says AgentRequest.AgentURL replaced it.
	URL         string `json:"url"`
	URLReplaced bool   `json:"urlReplaced"`
	BackendURL  string `json:"backendURL"`
	// TokenFile is where the Binding's token Secret lies under a secrets directory laid out as mounted Secrets,
	// "<namespace>/<name>/<key>". Null for a Binding with no identity.tokenSecretRef.
	TokenFile *string `json:"tokenFile"`
	// UnreadableFile is, on CredentialsUnreadable, the file of the Secret the credentials could not be read from, laid out as
	// TokenFile is: the token's or an AgentBackend header's. The check reads the token first, so the token was read when this names
	// another file. Null on any other reason, and when what failed is no Secret.
	UnreadableFile *string `json:"unreadableFile"`
	// Reason and Message are the check's: what the Binding's BackendReachable condition will say, word for word but for the pointer to
	// the operator's log that ends some of its messages, which is left out of Message. Cause is the redacted cause that log has and the
	// condition does not; empty when there is none.
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Cause   string `json:"cause"`
	// Card is the fetched card, when the check is OK; null otherwise.
	Card *CardReport `json:"card"`
}

// CardReport is the agent card the check fetched. Name is the agent's text, cleared of the Secrets' values and redacted (CheckAgent).
type CardReport struct {
	// Name is the card's name, and URL the agent's A2A endpoint that the dialect fetched it under.
	Name string `json:"name"`
	URL  string `json:"url"`
}

// ExpectReport compares the input's outcome with what was expected.
type ExpectReport struct {
	// Want is the expect: the request's, else the input's own. From says which: ExpectFromSample, ExpectFromCase, ExpectFromExample or
	// ExpectFromFlag.
	Want ExpectWant `json:"want"`
	From string     `json:"from"`
	// Held says the input came to what was expected; Mismatches says how it did not ("outcome: want matched, got refused",
	// "trigger: want 1, got 0", and a line for each field that differs, "field state: want "FIRING", got none"), and is empty when it
	// held (Report.Mismatches). What is compared is Report.Outcome, its word and its trigger, and the fields.
	Held       bool     `json:"held"`
	Mismatches []string `json:"mismatches"`
}

// Where an expect came from, ExpectReport.From.
const (
	// ExpectFromSample is the expect of a built-in sample (Input.Expect).
	ExpectFromSample = "sample"
	// ExpectFromCase is the expect block of a message case.
	ExpectFromCase = "case"
	// ExpectFromFlag is RunRequest.Expect: the --expect flag's.
	ExpectFromFlag = "flag"
	// ExpectFromExample is the expect of a kept example event of the set (Kept), from its index entry or its case.
	ExpectFromExample = "example"
)

// ExpectWant is an expect as the report shows it.
type ExpectWant struct {
	Outcome string            `json:"outcome"`
	Trigger *int              `json:"trigger"`
	Fields  map[string]string `json:"fields"`
}

// TurnStarts says whether the input would start a turn: a trigger matched, the message is no close, and its first turn was rendered.
func (r *Report) TurnStarts() bool {
	return r.Outcome != nil && r.Outcome.Word == outcomeMatched
}

// The parts of a request a Problem can be in.
const (
	// PartConfig is the config files.
	PartConfig = "config"
	// PartBinding is the choice of the Binding, and the broker's refusal of it.
	PartBinding = "binding"
	// PartInput is the input: the case, the body, the headers, and its kind against the connection's platform.
	PartInput = "input"
	// PartWorkspaceURL is RunRequest.WorkspaceURL.
	PartWorkspaceURL = "workspaceURL"
	// PartAgentURL is AgentRequest.AgentURL.
	PartAgentURL = "agentURL"
	// PartSecrets is the Secrets the agent check reads.
	PartSecrets = "secrets"
	// PartExamples is the kept example events of a set (Kept): its examples/ directory.
	PartExamples = "examples"
)

// Problem is one problem with a request: in which part, and where in it when that is known.
type Problem struct {
	// Part is one of the Part constants.
	Part string `json:"part"`
	// File and Document locate a problem of a config file (the document's 1-based number in the file, 0 when it is the file's).
	File     string `json:"file"`
	Document int    `json:"document"`
	// Path is the field the problem is about, as the loader names it ("spec.chat.triggers[0].match.evnt"), when known.
	Path string `json:"path"`
	// Message says what is wrong. It holds no value of the payload and no secret.
	Message string `json:"message"`
	// Reason is the broker's reason for refusing the Binding (config.RejectionReason, "UnsupportedOnPlatform"), for a problem the
	// resolution found; for a warning, its kind, WarningPlaceholder or WarningCatchAll; empty otherwise.
	Reason string `json:"reason"`
	// SecretFile is, for a problem of PartSecrets about one Secret, that Secret's file under the secrets directory, laid out as
	// AgentReport.TokenFile is; empty otherwise.
	SecretFile string `json:"secretFile"`
}

// InputError is a request that cannot be run as it is: every problem found with its config, Binding, input or URLs. It is a problem
// of the request, not of the input's outcome: agent-kourier try exits 2 on it.
type InputError struct {
	// Binding is the Binding the problems are of, "namespace/name", when the broker refuses it; empty otherwise.
	Binding  string
	Problems []Problem
}

// Error joins the problems, one a line.
func (e *InputError) Error() string {
	lines := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}

// String writes the problem as one line: its part, its place and its message.
func (p Problem) String() string {
	var b strings.Builder
	b.WriteString(p.Part)
	if p.File != "" {
		b.WriteString(": " + p.File)
		if p.Document > 0 {
			b.WriteString("#" + strconv.Itoa(p.Document))
		}
	}
	if p.Reason != "" {
		b.WriteString(": " + p.Reason)
	}
	if p.Path != "" {
		b.WriteString(": " + p.Path)
	}
	b.WriteString(": " + p.Message)
	return b.String()
}

// ProblemReport is the report of an InputError: its Binding, when it names one, its problems, and every other section null.
func ProblemReport(err *InputError) *Report {
	return &Report{Schema: Schema, Binding: err.Binding, Problems: err.Problems, Warnings: []Problem{}, Notes: []string{}}
}

// inputError is an InputError of problems, or nil when there are none.
func inputError(problems []Problem) error {
	if len(problems) == 0 {
		return nil
	}
	return &InputError{Problems: problems}
}
