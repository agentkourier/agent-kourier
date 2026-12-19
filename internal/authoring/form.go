package authoring

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// Form is the form of a Binding: what it shows of the Binding's document, read from the document's YAML so that triggers, rules
// and extract entries keep the file's order and the form works while another object of the set has a problem; what it offers to
// choose from (Choices); and, beside each rule, what the report of the chosen event says of it. Each value carries the path that an
// Edit takes for it and its line. Nothing in it is decided here: the values are the file's, the choices the API's own lists, and
// the values and misses beside the rules the engine's report.
type Form struct {
	// Backend is spec.agent.backendRef, and Connection spec.chat.connectionRef.
	Backend    Ref `json:"backend"`
	Connection Ref `json:"connection"`
	// Channel is spec.chat.channel.
	Channel Scalar `json:"channel"`
	// ChannelSource is where the Binding's connection takes the channel from, for the form to say under Channel: null when the set
	// has no ChatConnection that the Binding names, or its platform is not known, as Choices.Types.
	ChannelSource *ChannelSource `json:"channelSource"`
	// Triggers is spec.chat.triggers, with each of its items in the file's order.
	Triggers Triggers `json:"triggers"`
	Choices  Choices  `json:"choices"`
	// PerBounds are the API's bounds on a trigger's limits.rateLimit.per, which the form says beside the window's field.
	PerBounds DurationBounds `json:"perBounds"`
	// FieldsForm is the ID of the Binding's connection when the set has it and it is a webhook connection, whose fields have a form of
	// their own (ConnectionForm): the page offers, beside a rule's fields, to add one there. Empty otherwise.
	FieldsForm string `json:"fieldsForm"`
	// ReadOnly says why the form takes no edit, and is empty when it takes them. It is set when the document holds what an Edit
	// refuses for the whole document, by the same check (Edit.Apply): a merge key, whose entries the form does not show; a tagged,
	// complex or null key, or two keys the loader reads as one; a carriage return inside a line, a byte order mark, or a line break
	// other than a line feed; or a document the loader does not read. The page shows the form, sends no edit from it, and points to
	// the YAML view. An anchor, an alias or a tag on a value is not here: it refuses only the edits whose path goes through it.
	ReadOnly string `json:"readOnly"`
}

// Ref is a reference to another object of the set: its name and its namespace, which is the Binding's own when it is left out.
type Ref struct {
	Name      Scalar `json:"name"`
	Namespace Scalar `json:"namespace"`
}

// Section is a mapping or a sequence of the document: where an Edit adds an entry (AddEntry) or an item (AppendItem).
type Section struct {
	// Path is the section's path, as an Edit takes it. It is empty for an entry whose key cannot be written in a path (one with a
	// "." or a "[" in it, which no field of the API has): the form does not edit that entry.
	Path string `json:"path"`
	// Line is the line of the file that holds the section's key or item, from 1; when the document does not have it, the line of the
	// nearest part of its path that it has, as Locate gives it.
	Line int `json:"line"`
	// Set says the document has the section. When it does not, an Edit adds it to the section that holds it, by its last key.
	Set bool `json:"set"`
}

// Scalar is one value of the form: a Section whose value is a scalar, with its text.
type Scalar struct {
	Section
	// Text is the scalar's text as the YAML reads it: empty for a null, and for a value that is not a scalar.
	Text string `json:"text"`
}

// Triggers is spec.chat.triggers and its items.
type Triggers struct {
	Section
	Items []Trigger `json:"items"`
	// NoMove says why no trigger moves (MoveItem), in the words of the edit's refusal: FlowMove for a list written in flow style
	// ([{...}, {...}]). Empty when they move.
	NoMove string `json:"noMove"`
}

// Trigger is one item of spec.chat.triggers.
type Trigger struct {
	// Path is the item's path, spec.chat.triggers[<index>], and Line its line.
	Path string `json:"path"`
	Line int    `json:"line"`
	Type Scalar `json:"type"`
	// From is the trigger's from, the sender a botMessage trigger takes.
	From Sender `json:"from"`
	// Match and Exclude are the trigger's match and exclude rules.
	Match   Rules `json:"match"`
	Exclude Rules `json:"exclude"`
	// Extract is the trigger's extract entries.
	Extract        Extract `json:"extract"`
	PromptTemplate Scalar  `json:"promptTemplate"`
	Limits         Limits  `json:"limits"`
	// Thread is the trigger's thread, which the form shows and does not edit: it is edited as YAML.
	Thread Section `json:"thread"`
	// TemplateNames are what the trigger's template may read beyond the offers of its type (Choices.Types): the .Fields entries of its
	// extract names, for a botMessage trigger. The page offers the two together. Empty for another type, and when the platform does
	// not take the type or is not known.
	TemplateNames []string `json:"templateNames"`
}

// Sender is a trigger's from.
type Sender struct {
	Section
	// ID is from.id.
	ID Scalar `json:"id"`
	// Missed says the report of the chosen event names the sender as where the trigger turned the event away.
	Missed bool `json:"missed"`
}

// Rules are a trigger's match or exclude: a mapping of a field to a regular expression.
type Rules struct {
	Section
	Rules []Rule `json:"rules"`
}

// Rule is one entry of a match or an exclude.
type Rule struct {
	// Field is the entry's key, the field the rule reads, and Pattern its regular expression as the YAML reads it.
	Field   string `json:"field"`
	Pattern string `json:"pattern"`
	// Path is the entry's path, which an Edit takes to set its pattern (SetScalar), rename its field (RenameEntry) or remove it
	// (RemoveEntry); empty when the key cannot be written in a path (Section.Path). Line is the line of its key.
	Path string `json:"path"`
	Line int    `json:"line"`
	// Value is the chosen event's value of the field, as its report gives it (decode.fields, or message); null when no event is
	// chosen, the chosen one did not run, or its report has no such field.
	Value *string `json:"value"`
	// Missed says the report of the chosen event names this rule as where the trigger turned the event away. The report names at
	// most one rule of a trigger, and no other is marked: the report does not say whether the others held.
	Missed bool `json:"missed"`
}

// Extract is a trigger's extract: a mapping of a name to the field and the regular expression that extract it.
type Extract struct {
	Section
	Entries []ExtractEntry `json:"entries"`
}

// ExtractEntry is one entry of an extract.
type ExtractEntry struct {
	// Name is the entry's key. Path and Line are as a Rule's.
	Name string `json:"name"`
	Path string `json:"path"`
	Line int    `json:"line"`
	// Field and Regex are the entry's field and regex.
	Field Scalar `json:"field"`
	Regex Scalar `json:"regex"`
	// Value and Missed are as a Rule's, for the entry's field.
	Value  *string `json:"value"`
	Missed bool    `json:"missed"`
}

// Limits are a trigger's limits.
type Limits struct {
	Section
	// RateLimit is limits.rateLimit, which holds MaxRuns, Per and MaxConcurrent.
	RateLimit     Section `json:"rateLimit"`
	MaxRuns       Scalar  `json:"maxRuns"`
	Per           Scalar  `json:"per"`
	MaxConcurrent Scalar  `json:"maxConcurrent"`
	MaxRunsPerDay Scalar  `json:"maxRunsPerDay"`
}

// DurationBounds are the shortest and the longest duration a field takes, written as the API's durations are (durationText). The
// broker refuses a value past them.
type DurationBounds struct {
	Min string `json:"min"`
	Max string `json:"max"`
}

// durationText writes d as a duration of the API is written, with no zero unit after the first: 10s, 24h, 1h30m.
func durationText(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// NewTrigger is a trigger that the form adds to a Binding: its type, and, for a type that takes them, a prompt to fill and limits.
// Its fields are in the order an Edit writes them.
type NewTrigger struct {
	Type string `json:"type"`
	// PromptTemplate is NewTriggerPrompt, and Limits the limits newTriggerOf chose; neither is set for a mention trigger, which the API
	// refuses either on.
	PromptTemplate string            `json:"promptTemplate,omitempty"`
	Limits         *NewTriggerLimits `json:"limits,omitempty"`
}

// NewTriggerLimits are a new trigger's limits: limits.rateLimit and limits.maxRunsPerDay.
type NewTriggerLimits struct {
	RateLimit     NewRateLimit `json:"rateLimit"`
	MaxRunsPerDay int64        `json:"maxRunsPerDay"`
}

// NewRateLimit is a new trigger's limits.rateLimit.
type NewRateLimit struct {
	MaxRuns       int64  `json:"maxRuns"`
	Per           string `json:"per"`
	MaxConcurrent int64  `json:"maxConcurrent"`
}

// NewTriggerPrompt is the prompt a new trigger starts with: a placeholder, which the engine's check warns of until it is replaced.
const NewTriggerPrompt = "REPLACE-ME: say what the agent should do with this event."

// The limits a new trigger starts with when no trigger of its Binding has limits to copy (newTriggerOf): ten runs in an hour, one at a
// time, and forty a day, the limits of the webhook Binding's starting text (starters/binding-webhook.yaml), which the GitHub and
// Bitbucket recipes give their first trigger too.
const (
	newTriggerMaxRuns       = 10
	newTriggerPer           = "1h"
	newTriggerMaxConcurrent = 1
	newTriggerMaxRunsPerDay = 40
)

// newTriggerOf returns the trigger of type t that the form adds to a Binding whose triggers are items. A mention trigger is its type
// alone: the API refuses a template and limits on one. Any other type takes both, as the API requires, and gets NewTriggerPrompt and
// the limits of the last of items whose limits set a rate limit and a cap for a day, each value readable as the API's type, else the
// limits the recipes use. A botMessage trigger needs a sender too, which only the person can name: the check says it is required.
func newTriggerOf(t v1alpha1.TriggerType, items []Trigger) NewTrigger {
	if t == v1alpha1.TriggerMention {
		return NewTrigger{Type: string(t)}
	}
	limits := &NewTriggerLimits{
		RateLimit:     NewRateLimit{MaxRuns: newTriggerMaxRuns, Per: newTriggerPer, MaxConcurrent: newTriggerMaxConcurrent},
		MaxRunsPerDay: newTriggerMaxRunsPerDay,
	}
	for _, it := range slices.Backward(items) {
		if l, ok := copiedLimits(it.Limits); ok {
			limits = l
			break
		}
	}
	return NewTrigger{Type: string(t), PromptTemplate: NewTriggerPrompt, Limits: limits}
}

// copiedLimits returns l as a new trigger's limits, and whether l holds all four values: each count a whole number, not negative, that
// an int32 holds, as the API's are, and per a non-empty text.
func copiedLimits(l Limits) (*NewTriggerLimits, bool) {
	number := func(s Scalar) (int64, bool) {
		n, err := strconv.ParseInt(s.Text, 10, 32)
		return n, err == nil && n >= 0
	}
	runs, okRuns := number(l.MaxRuns)
	concurrent, okConcurrent := number(l.MaxConcurrent)
	day, okDay := number(l.MaxRunsPerDay)
	if !okRuns || !okConcurrent || !okDay || l.Per.Text == "" {
		return nil, false
	}
	return &NewTriggerLimits{RateLimit: NewRateLimit{MaxRuns: runs, Per: l.Per.Text, MaxConcurrent: concurrent}, MaxRunsPerDay: day}, true
}

// form returns the form of the Binding o, with what the report chosen, of the event chosen, says beside each rule; nil when o's
// document does not parse.
func (c *check) form(o *ObjectState, chosen *tryout.Report) *Form {
	r := formReader{d: c.document(o)}
	if r.d.root == nil {
		return nil
	}
	f := &Form{
		Backend:    Ref{Name: r.scalar("spec.agent.backendRef.name"), Namespace: r.scalar("spec.agent.backendRef.namespace")},
		Connection: Ref{Name: r.scalar("spec.chat.connectionRef.name"), Namespace: r.scalar("spec.chat.connectionRef.namespace")},
		Channel:    r.scalar("spec.chat.channel"),
		Triggers:   Triggers{Section: r.section("spec.chat.triggers"), Items: []Trigger{}},
		PerBounds:  DurationBounds{Min: durationText(v1alpha1.MinRateWindow), Max: durationText(v1alpha1.MaxLimitWindow)},
	}
	connObject := c.connectionObject(o, r.d)
	conn := c.specOf(connObject)
	platform, known := platformOf(conn)
	if connObject != nil && connObject.Platform == v1alpha1.PlatformWebhook {
		f.FieldsForm = connObject.ID
	}
	f.Choices = c.choices(platform, known)
	f.ChannelSource = channelSource(conn, platform, known)
	f.ReadOnly = c.readOnly(o)
	var decoded []v1alpha1.Trigger // the triggers that decode, for the duplicate rule, and their paths
	var decodedPaths []string
	if seq := r.lookup(f.Triggers.Path); seq != nil && seq.Kind == yaml.SequenceNode {
		if isFlow(seq) {
			f.Triggers.NoMove = FlowMove
		}
		for i, item := range seq.Content {
			t := r.trigger(fmt.Sprintf("%s[%d]", f.Triggers.Path, i))
			if d, ok := decodedTrigger(item); ok {
				decoded = append(decoded, d)
				decodedPaths = append(decodedPaths, t.Path)
			}
			names := make([]string, 0, len(t.Extract.Entries))
			for _, e := range t.Extract.Entries {
				names = append(names, e.Name)
			}
			t.TemplateNames = templateNamesOf(platform, v1alpha1.TriggerType(t.Type.Text), names)
			f.Triggers.Items = append(f.Triggers.Items, t)
		}
	}
	for i := range f.Choices.Types {
		ty := &f.Choices.Types[i]
		ty.NewTrigger = newTriggerOf(v1alpha1.TriggerType(ty.Type), f.Triggers.Items)
		added := v1alpha1.Trigger{Type: v1alpha1.TriggerType(ty.Type)}
		if j := slices.IndexFunc(decoded, func(d v1alpha1.Trigger) bool { return v1alpha1.SameTrigger(&d, &added) }); j >= 0 {
			ty.NewTriggerDuplicates = decodedPaths[j]
		}
	}
	f.mark(chosen)
	return f
}

// decodedTrigger returns the item n of spec.chat.triggers as the loader's parser decodes it, not defaulted or validated, and whether
// it decodes: a trigger that does not cannot be compared, and its own problem says why.
func decodedTrigger(n *yaml.Node) (v1alpha1.Trigger, bool) {
	var t v1alpha1.Trigger
	data, err := yaml.Marshal(n)
	if err != nil || sigsyaml.Unmarshal(data, &t) != nil {
		return v1alpha1.Trigger{}, false
	}
	return t, true
}

// readOnly returns why no Edit can be made in the document of o, which parses, or "" when edits can be: the error of the check that
// Edit.Apply makes of the whole document first (openDocument), without the words that every such error starts with.
func (c *check) readOnly(o *ObjectState) string {
	i := slices.IndexFunc(c.files, func(f config.File) bool { return f.Name == o.File })
	if _, err := openDocument(c.files[i].Data, o.Document); err != nil {
		return strings.TrimPrefix(err.Error(), ErrNotLocal.Error()+": ")
	}
	return ""
}

// mark sets, beside each rule and extract entry of f, the value of its field in report, the report of the chosen event, and marks
// what the report's verdict names as where each trigger turned the event away. A nil report marks nothing.
func (f *Form) mark(report *tryout.Report) {
	if report == nil {
		return
	}
	items := f.Triggers.Items
	for i := range items {
		t := &items[i]
		for _, rules := range [][]Rule{t.Match.Rules, t.Exclude.Rules} {
			for j := range rules {
				rules[j].Value = eventValue(report, rules[j].Field)
			}
		}
		for j := range t.Extract.Entries {
			t.Extract.Entries[j].Value = eventValue(report, t.Extract.Entries[j].Field.Text)
		}
	}
	if report.Verdict == nil {
		return
	}
	for _, m := range report.Verdict.Why {
		if m.Trigger < 0 || m.Trigger >= len(items) {
			continue
		}
		t := &items[m.Trigger]
		switch m.Step {
		case "sender":
			t.From.Missed = true
		case "match":
			markRule(t.Match.Rules, m.Detail)
		case "exclude":
			markRule(t.Exclude.Rules, m.Detail)
		case "extract":
			for j := range t.Extract.Entries {
				if t.Extract.Entries[j].Name == m.Detail {
					t.Extract.Entries[j].Missed = true
					break
				}
			}
		}
	}
}

// markRule marks the rule of rules whose field is field as missed.
func markRule(rules []Rule, field string) {
	for i := range rules {
		if rules[i].Field == field {
			rules[i].Missed = true
			return
		}
	}
}

// eventValue returns the value of the field name in report, as the engine read it from the event: a webhook connection's field from
// its decode, or a message field from the message; nil when the report has no such field.
func eventValue(report *tryout.Report, name string) *string {
	switch {
	case report.Decode != nil:
		for _, f := range report.Decode.Fields {
			if f.Name == name {
				return &f.Value
			}
		}
	case report.Message != nil:
		if v, ok := messageValue(report.Message, v1alpha1.MessageField(name)); ok {
			return &v
		}
	}
	return nil
}

// messageValue returns the field f of the message m, and whether f is a message field.
func messageValue(m *tryout.MessageReport, f v1alpha1.MessageField) (string, bool) {
	switch f {
	case v1alpha1.FieldText:
		return m.Text, true
	case v1alpha1.FieldTitle:
		return m.Title, true
	case v1alpha1.FieldLink:
		return m.Link, true
	case v1alpha1.FieldFallback:
		return m.Fallback, true
	case v1alpha1.FieldFooter:
		return m.Footer, true
	case v1alpha1.FieldBody:
		return m.Body, true
	}
	return "", false
}

// formReader reads the values of a form from a document that parses.
type formReader struct {
	d parsedDocument
}

// lookup returns the node at path in the document, followed to what it names when it is an alias, or nil when the document does
// not have it.
func (r formReader) lookup(path string) *yaml.Node {
	n := r.d.root
	for _, s := range steps(path) {
		if n, _ = child(n, s); n == nil {
			return nil
		}
	}
	return deref(n)
}

// section returns the Section at path.
func (r formReader) section(path string) Section {
	return Section{Path: path, Line: r.d.line(path), Set: r.lookup(path) != nil}
}

// scalar returns the Scalar at path.
func (r formReader) scalar(path string) Scalar {
	return Scalar{Section: r.section(path), Text: scalarText(r.lookup(path))}
}

// scalarText returns the text of n when it is a scalar that is not null, else "".
func scalarText(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() == "!!null" {
		return ""
	}
	return n.Value
}

// trigger returns the Trigger at path, an item of spec.chat.triggers, without its offers.
func (r formReader) trigger(path string) Trigger {
	return Trigger{
		Path: path, Line: r.d.line(path),
		Type:           r.scalar(path + ".type"),
		From:           Sender{Section: r.section(path + ".from"), ID: r.scalar(path + ".from.id")},
		Match:          Rules{Section: r.section(path + ".match"), Rules: r.rules(path + ".match")},
		Exclude:        Rules{Section: r.section(path + ".exclude"), Rules: r.rules(path + ".exclude")},
		Extract:        Extract{Section: r.section(path + ".extract"), Entries: r.extract(path + ".extract")},
		PromptTemplate: r.scalar(path + ".promptTemplate"),
		Limits: Limits{
			Section:       r.section(path + ".limits"),
			RateLimit:     r.section(path + ".limits.rateLimit"),
			MaxRuns:       r.scalar(path + ".limits.rateLimit.maxRuns"),
			Per:           r.scalar(path + ".limits.rateLimit.per"),
			MaxConcurrent: r.scalar(path + ".limits.rateLimit.maxConcurrent"),
			MaxRunsPerDay: r.scalar(path + ".limits.maxRunsPerDay"),
		},
		Thread: r.section(path + ".thread"),
	}
}

// entries calls fn with the path, line, key and value of each entry of the mapping at path, in the file's order. A key that is not
// a scalar, or is a merge key ("<<"), is passed over: the loader refuses the one, and the other is not followed, as Locate does not
// follow it.
func (r formReader) entries(path string, fn func(path string, line int, key string, value *yaml.Node)) {
	m := r.lookup(path)
	if m == nil || m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		if k.Kind != yaml.ScalarNode || k.ShortTag() == "!!merge" {
			continue
		}
		fn(entryPath(path, k.Value), r.d.Line-1+k.Line, k.Value, deref(m.Content[i+1]))
	}
}

// entryPath returns the path of the entry key of the mapping at parent, or "" when key cannot be written in a path: an empty key,
// and one with a "." or a "[", which a path reads as the start of another part (steps). Any other character, a "]", a quote or a
// space among them, is read as part of the key.
func entryPath(parent, key string) string {
	if key == "" || strings.ContainsAny(key, ".[") {
		return ""
	}
	return parent + "." + key
}

// rules returns the entries of the match or exclude at path.
func (r formReader) rules(path string) []Rule {
	out := []Rule{}
	r.entries(path, func(p string, line int, key string, v *yaml.Node) {
		out = append(out, Rule{Field: key, Pattern: scalarText(v), Path: p, Line: line})
	})
	return out
}

// extract returns the entries of the extract at path.
func (r formReader) extract(path string) []ExtractEntry {
	out := []ExtractEntry{}
	r.entries(path, func(p string, line int, key string, v *yaml.Node) {
		e := ExtractEntry{Name: key, Path: p, Line: line}
		if p != "" {
			e.Field, e.Regex = r.scalar(p+".field"), r.scalar(p+".regex")
		} else {
			e.Field, e.Regex = r.member(v, "field", line), r.member(v, "regex", line)
		}
		out = append(out, e)
	})
	return out
}

// member returns the Scalar of key in the mapping m, whose own path cannot be written, so that the Scalar has no path: its line is
// the key's, else line, the line of m's own key.
func (r formReader) member(m *yaml.Node, key string, line int) Scalar {
	v, at := child(m, step{key: key})
	if v == nil {
		return Scalar{Section: Section{Line: line}}
	}
	return Scalar{Section: Section{Line: r.d.Line - 1 + at, Set: true}, Text: scalarText(deref(v))}
}

// ConnectionForm is the form of a webhook ChatConnection's thread and fields, spec.webhook.thread and spec.webhook.fields: the
// thread's field, prefix and what happens to an event without it; each field's name, where it is read from (a header, or JSON
// Pointers into the body, tried in order) and its kind. It is read from the document's YAML as a Binding's form is, so that it keeps
// the file's order and is there while another object of the set has a problem. Beside each field it shows what the engine's decode
// of the chosen event read for it. Its other settings are edited as YAML. What it offers is the API's: the kinds, what happens to an
// event without the thread, and the bounds on the fields and their pointers; the broker's own check of the set says what is wrong
// with a value.
type ConnectionForm struct {
	// Thread is spec.webhook.thread: an Edit sets its values, adds it to spec.webhook when it is not set, or removes it.
	Thread ThreadRow `json:"thread"`
	// WhenMissings are what may happen to an event without the thread, and DefaultWhenMissing what happens when the thread names
	// none.
	WhenMissings       []string `json:"whenMissings"`
	DefaultWhenMissing string   `json:"defaultWhenMissing"`
	// Channel is spec.webhook.channel, which the form does not edit: the page shows the YAML view at its line.
	Channel Section `json:"channel"`
	// Fields is spec.webhook.fields: an Edit appends a field to it, or adds it to spec.webhook when it is not set.
	Fields Section `json:"fields"`
	// Items are its fields, in the file's order.
	Items []FieldRow `json:"items"`
	// Kinds are the kinds a field may have, and DefaultKind the one a field that names none has.
	Kinds       []string    `json:"kinds"`
	DefaultKind string      `json:"defaultKind"`
	Limits      FieldLimits `json:"limits"`
	// ReadOnly is as a Binding's form's (Form.ReadOnly), for the connection's document.
	ReadOnly string `json:"readOnly"`
}

// ThreadRow is spec.webhook.thread: the field whose value, after the prefix, is an event's thread, and what happens to an event whose
// field does not resolve or is empty. Not Set, every event is a thread of its own.
type ThreadRow struct {
	Section
	Field       Scalar `json:"field"`
	Prefix      Scalar `json:"prefix"`
	WhenMissing Scalar `json:"whenMissing"`
	// IDFields are the names of the connection's fields whose kind is id, in the file's order: the API takes only one of them as the
	// thread's field.
	IDFields []string `json:"idFields"`
}

// FieldLimits are the API's bounds on a webhook connection's fields: how many fields it names, and how many pointers a field's from
// lists. The broker refuses a connection past them.
type FieldLimits struct {
	Fields int `json:"fields"`
	From   int `json:"from"`
}

// FieldRow is one item of spec.webhook.fields.
type FieldRow struct {
	// Path is the item's path, spec.webhook.fields[<index>], and Line its line.
	Path string `json:"path"`
	Line int    `json:"line"`
	Name Scalar `json:"name"`
	// Header is the request header the field reads, and From the pointers into the body it tries in order: the broker takes one of
	// the two.
	Header Scalar   `json:"header"`
	From   Pointers `json:"from"`
	// Kind is the field's kind as the file writes it: empty, and not Set, when it names none.
	Kind Scalar `json:"kind"`
	// Value is the value the engine's decode of the chosen event read for the field, as its report gives it (decode.fields): null when
	// no event is chosen, the chosen one did not run, or its report has no decode of the fields. Reads says the field read a value
	// from the event: one of its pointers resolved, or its header is there, and the value passed the id check of an id field.
	Value *string `json:"value"`
	Reads bool    `json:"reads"`
}

// Pointers is a field's from and its items.
type Pointers struct {
	Section
	Items []Scalar `json:"items"`
}

// connectionForm returns the form of the thread and the fields of the webhook ChatConnection o, with what the report chosen, of the
// event chosen, read for each field; nil when o's document does not parse.
func (c *check) connectionForm(o *ObjectState, chosen *tryout.Report) *ConnectionForm {
	r := formReader{d: c.document(o)}
	if r.d.root == nil {
		return nil
	}
	f := &ConnectionForm{
		Thread: ThreadRow{
			Section: r.section(threadPath), IDFields: []string{},
			Field: r.scalar(threadPath + ".field"), Prefix: r.scalar(threadPath + ".prefix"), WhenMissing: r.scalar(threadPath + ".whenMissing"),
		},
		WhenMissings:       []string{string(v1alpha1.WebhookMissingDrop), string(v1alpha1.WebhookMissingKeep)},
		DefaultWhenMissing: string(v1alpha1.WebhookMissingDrop),
		Channel:            r.section(webhookPath + ".channel"),
		Fields:             r.section(fieldsPath), Items: []FieldRow{},
		Kinds:       []string{string(v1alpha1.WebhookKindID), string(v1alpha1.WebhookKindText)},
		DefaultKind: string(v1alpha1.WebhookKindText),
		Limits:      FieldLimits{Fields: v1alpha1.MaxWebhookFields, From: v1alpha1.MaxWebhookFrom},
		ReadOnly:    c.readOnly(o),
	}
	if seq := r.lookup(fieldsPath); seq != nil && seq.Kind == yaml.SequenceNode {
		for i := range seq.Content {
			row := r.field(fmt.Sprintf("%s[%d]", fieldsPath, i))
			if row.Kind.Text == string(v1alpha1.WebhookKindID) && row.Name.Text != "" {
				f.Thread.IDFields = append(f.Thread.IDFields, row.Name.Text)
			}
			f.Items = append(f.Items, row)
		}
	}
	if chosen == nil || chosen.Decode == nil || chosen.Decode.Fields == nil {
		return f
	}
	for i := range f.Items {
		row := &f.Items[i]
		for _, d := range chosen.Decode.Fields {
			if d.Name == row.Name.Text {
				row.Value, row.Reads = &d.Value, d.Present()
				break
			}
		}
	}
	return f
}

// webhookPath is the path of a webhook connection's spec.webhook; fieldsKey and threadKey are the keys in it of its fields and its
// thread, the parts of a ChatConnection that have a form, and fieldsPath and threadPath their paths.
const (
	webhookPath = "spec.webhook"
	fieldsKey   = "fields"
	fieldsPath  = webhookPath + "." + fieldsKey
	threadKey   = "thread"
	threadPath  = webhookPath + "." + threadKey
)

// field returns the FieldRow at path, an item of spec.webhook.fields, with no value.
func (r formReader) field(path string) FieldRow {
	row := FieldRow{
		Path: path, Line: r.d.line(path),
		Name:   r.scalar(path + ".name"),
		Header: r.scalar(path + ".header"),
		From:   Pointers{Section: r.section(path + ".from"), Items: []Scalar{}},
		Kind:   r.scalar(path + ".kind"),
	}
	if seq := r.lookup(row.From.Path); seq != nil && seq.Kind == yaml.SequenceNode {
		for j := range seq.Content {
			row.From.Items = append(row.From.Items, r.scalar(fmt.Sprintf("%s[%d]", row.From.Path, j)))
		}
	}
	return row
}
