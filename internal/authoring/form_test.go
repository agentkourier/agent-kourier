package authoring

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// formOf returns the form of the open Binding of st, and fails the test when it has none.
func formOf(t *testing.T, st *State) *Form {
	t.Helper()
	if st.Open == nil || st.Open.Form == nil {
		t.Fatalf("no form: %+v", st.Open)
	}
	return st.Open.Form
}

// placed calls fn with the path and line of each value of f, a form, that has a path: each object of its JSON with a "path" and a
// "line".
func placed(t *testing.T, f any, fn func(path string, line int)) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(asJSON(t, f)), &v); err != nil {
		t.Fatal(err)
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if p, ok := v["path"].(string); ok && p != "" {
				fn(p, int(v["line"].(float64)))
			}
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(v)
}

// inFileOrder fails the test unless the keys are found in text in their order, each on its line: the order of the file, read from
// its bytes.
func inFileOrder(t *testing.T, what string, text []byte, keys []string, lines []int) {
	t.Helper()
	cursor := 0
	for i, k := range keys {
		start := lineStart(text, lines[i])
		from := max(cursor, start)
		at := strings.Index(string(text[from:]), k)
		end := strings.IndexByte(string(text[start:]), '\n')
		if at < 0 || (end >= 0 && from+at >= start+end) {
			t.Errorf("%s: %q is not on line %d after the entry before it: the entries %q are not in the file's order", what, k, lines[i], keys)
			return
		}
		cursor = from + at + len(k)
	}
}

// lineStart is the offset in text of the line n, from 1.
func lineStart(text []byte, n int) int {
	off := 0
	for range n - 1 {
		off += strings.IndexByte(string(text[off:]), '\n') + 1
	}
	return off
}

// The form of every recipe Binding has what the loader reads from it: its references and channel, and each trigger with its rules,
// extract entries, template, limits and thread, the entries in the file's order. Every path in it, given to Locate, is the line it
// gives; and each trigger has the offers of its type on the recipe's platform.
func TestTheFormOfEveryRecipeBinding(t *testing.T) {
	forms := 0
	for _, r := range recipes.All() {
		t.Run(r.Name, func(t *testing.T) {
			set, err := config.LoadFiles(context.Background(), r.Files)
			if err != nil {
				t.Fatal(err)
			}
			s := newSession(t, r.Files)
			for _, b := range set.Bindings {
				id := kindBinding + "/" + b.Namespace + "/" + b.Name
				o := Objects(r.Files)[slices.IndexFunc(Objects(r.Files), func(o Object) bool { return o.ID == id })]
				text := r.Files[slices.IndexFunc(r.Files, func(f config.File) bool { return f.Name == o.File })].Data
				f := formOf(t, stateOf(t, s, id, ""))
				forms++
				checkForm(t, f, b, text)
				placed(t, f, func(path string, line int) {
					if got := Locate(text, o.Document, path); got != line {
						t.Errorf("%s: line %d, Locate gives %d", path, line, got)
					}
				})
			}
		})
	}
	if forms < len(recipes.All()) {
		t.Errorf("%d forms for %d recipes", forms, len(recipes.All()))
	}
}

// checkForm fails the test unless f holds what the loader read of b, whose file's text is text.
func checkForm(t *testing.T, f *Form, b v1alpha1.Binding, text []byte) {
	t.Helper()
	spec := b.Spec
	if f.ReadOnly != "" {
		t.Errorf("the form is read-only: %s", f.ReadOnly)
	}
	if f.Backend.Name.Text != spec.Agent.BackendRef.Name || f.Connection.Name.Text != spec.Chat.ConnectionRef.Name ||
		f.Channel.Text != spec.Chat.Channel || f.Backend.Namespace.Text != spec.Agent.BackendRef.Namespace {
		t.Errorf("references %+v %+v and channel %+v; want %+v", f.Backend, f.Connection, f.Channel, spec)
	}
	if len(f.Triggers.Items) != len(spec.Chat.Triggers) || !f.Triggers.Set {
		t.Fatalf("%d triggers, want %d", len(f.Triggers.Items), len(spec.Chat.Triggers))
	}
	for i, ft := range f.Triggers.Items {
		tr := spec.Chat.Triggers[i]
		offered := slices.ContainsFunc(f.Choices.Types, func(o TypeOffers) bool { return o.Type == ft.Type.Text })
		if ft.Path != "spec.chat.triggers["+strconv.Itoa(i)+"]" || ft.Type.Text != string(tr.Type) || !offered {
			t.Errorf("trigger %d: %s, type %q, offered %v", i, ft.Path, ft.Type.Text, offered)
		}
		wantNames := []string{}
		for _, e := range ft.Extract.Entries {
			if tr.Type == v1alpha1.TriggerBotMessage {
				wantNames = append(wantNames, ".Fields."+e.Name)
			}
		}
		if !slices.Equal(ft.TemplateNames, wantNames) {
			t.Errorf("%s: template names %q beside its type's; want %q", ft.Path, ft.TemplateNames, wantNames)
		}
		if ft.From.Set != (tr.From != nil) || (tr.From != nil && ft.From.ID.Text != tr.From.ID) {
			t.Errorf("%s: from %+v, want %+v", ft.Path, ft.From, tr.From)
		}
		for _, rules := range []struct {
			got  Rules
			want map[v1alpha1.MessageField]string
		}{{ft.Match, tr.Match}, {ft.Exclude, tr.Exclude}} {
			got := map[v1alpha1.MessageField]string{}
			var keys []string
			var lines []int
			for _, r := range rules.got.Rules {
				got[v1alpha1.MessageField(r.Field)] = r.Pattern
				keys, lines = append(keys, r.Field), append(lines, r.Line)
				if r.Path != rules.got.Path+"."+r.Field || r.Value != nil || r.Missed {
					t.Errorf("%s: rule %+v", rules.got.Path, r)
				}
			}
			if len(rules.want) > 0 && !maps.Equal(got, rules.want) || rules.got.Set != (rules.want != nil) {
				t.Errorf("%s: rules %v, set %v; want %v", rules.got.Path, got, rules.got.Set, rules.want)
			}
			inFileOrder(t, rules.got.Path, text, keys, lines)
		}
		got := map[string]v1alpha1.Extract{}
		var keys []string
		var lines []int
		for _, e := range ft.Extract.Entries {
			got[e.Name] = v1alpha1.Extract{Field: v1alpha1.MessageField(e.Field.Text), Regex: e.Regex.Text}
			keys, lines = append(keys, e.Name), append(lines, e.Line)
		}
		if len(tr.Extract) > 0 && !maps.Equal(got, tr.Extract) || ft.Extract.Set != (tr.Extract != nil) {
			t.Errorf("%s: extract %v, want %v", ft.Extract.Path, got, tr.Extract)
		}
		inFileOrder(t, ft.Extract.Path, text, keys, lines)
		if ft.PromptTemplate.Text != tr.PromptTemplate || ft.Thread.Set != !reflect.ValueOf(tr.Thread).IsZero() {
			t.Errorf("%s: template %q, thread %+v", ft.Path, ft.PromptTemplate.Text, ft.Thread)
		}
		if l := tr.Limits; l.RateLimit != nil &&
			(ft.Limits.MaxRuns.Text != strconv.Itoa(int(l.RateLimit.MaxRuns)) || ft.Limits.MaxConcurrent.Text != strconv.Itoa(int(l.RateLimit.MaxConcurrent)) ||
				ft.Limits.MaxRunsPerDay.Text != strconv.Itoa(int(*l.MaxRunsPerDay)) || !ft.Limits.RateLimit.Set || ft.Limits.Per.Text == "") {
			t.Errorf("%s: limits %+v, want %+v", ft.Path, ft.Limits, l)
		}
	}
}

// A Binding whose document does not parse has no form, and no other kind has one. The form of a Binding is there while another
// object of the set has a problem, even one that stops the loader, and offers what the connection's YAML gives.
func TestWhereThereIsAForm(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	s := newSession(t, files)
	for _, id := range []string{githubConnection, "AgentBackend/acme-webhooks/github-agent"} {
		if st := stateOf(t, s, id, ""); st.Open == nil || st.Open.Form != nil {
			t.Errorf("%s: open %+v; want it open with no form", id, st.Open)
		}
	}
	apply := func(name, text string) {
		t.Helper()
		st := stateOf(t, s, "", "")
		if _, err := s.Apply(t.Context(), st.Revision, Change{ReplaceFile: &ReplaceFile{Name: name, Text: text}}); err != nil {
			t.Fatal(err)
		}
	}
	original := func(name string) string {
		return string(files[slices.IndexFunc(files, func(f config.File) bool { return f.Name == name })].Data)
	}

	// the backend does not parse, and the connection has a field the loader refuses but YAML reads
	apply("agentbackend.yaml", "kind: AgentBackend\nmetadata: {name: [\n")
	apply("chatconnection.yaml", replace(t, files, "chatconnection.yaml", "  webhook:\n", "  webhook:\n    unknown: 1\n"))
	st := stateOf(t, s, githubBindingID, "")
	f := formOf(t, st)
	if !st.Blocked || len(f.Triggers.Items) != 2 || len(f.Choices.Backends) != 0 || len(f.Choices.Connections) != 1 {
		t.Errorf("blocked %v, form %d triggers, choices %+v; want the form, no backend to choose and the connection", st.Blocked,
			len(f.Triggers.Items), f.Choices)
	}
	if len(f.Choices.Types) != 1 || f.Choices.Types[0].Type != string(v1alpha1.TriggerWebhookEvent) ||
		!slices.Contains(f.Choices.Types[0].RuleFields, "headSHA") {
		t.Errorf("types %+v; want webhookEvent with the connection's fields", f.Choices.Types)
	}

	// the connection names no platform: nothing to offer, the form is still there
	apply("chatconnection.yaml", strings.Replace(original("chatconnection.yaml"), "platform: webhook", "platform: fax", 1))
	f = formOf(t, stateOf(t, s, githubBindingID, ""))
	if len(f.Choices.Types) != 0 || len(f.Triggers.Items) != 2 {
		t.Errorf("a connection of no platform: types %+v", f.Choices.Types)
	}

	// the Binding does not parse, or repeats a key
	for _, text := range []string{
		replace(t, files, "binding.yaml", "    output: none\n", "    output: none\n      oops: 1\n"),
		replace(t, files, "binding.yaml", "    output: none\n", "    output: none\n    output: none\n"),
	} {
		apply("binding.yaml", text)
		if st := stateOf(t, s, githubBindingID, ""); st.Open == nil || st.Open.Form != nil {
			t.Errorf("a Binding that does not parse: open %+v; want it open with no form", st.Open)
		}
	}
}

// Each message field has its value in a message's report: the report's field of the same name.
func TestEveryMessageFieldHasAValue(t *testing.T) {
	m := tryout.MessageReport{Sender: "s", Title: "1", Link: "2", Fallback: "3", Footer: "4", Body: "5", Text: "6", Permalink: "7"}
	var byName map[string]any
	if err := json.Unmarshal([]byte(asJSON(t, m)), &byName); err != nil {
		t.Fatal(err)
	}
	for _, f := range v1alpha1.MessageFields() {
		if v, ok := messageValue(&m, f); !ok || v != byName[string(f)] {
			t.Errorf("message field %s: %q, %v; want the report's %q", f, v, ok, byName[string(f)])
		}
	}
	if _, ok := messageValue(&m, "sender"); ok {
		t.Error("a name that is no message field has a value")
	}
}

// ruleOf returns the rule of rules whose field is field.
func ruleOf(t *testing.T, rules []Rule, field string) Rule {
	t.Helper()
	i := slices.IndexFunc(rules, func(r Rule) bool { return r.Field == field })
	if i < 0 {
		t.Fatalf("no rule %q among %+v", field, rules)
	}
	return rules[i]
}

// lineHolding returns the line, from 1, of the first line of text that holds s.
func lineHolding(t *testing.T, text, s string) int {
	t.Helper()
	before, _, ok := strings.Cut(text, s)
	if !ok {
		t.Fatalf("no %q in the text", s)
	}
	return strings.Count(before, "\n") + 1
}

// A key that a path cannot hold, one with a "." or a "[", gives its entry and the entry's values no path, so that no edit of the form
// reaches another value through it; its values are still read, at their own lines. A key with a "]", a space or a quote is held by a
// path, which reaches that entry and nothing else. An edit with no path is refused.
func TestKeysAPathCannotHold(t *testing.T) {
	const id = "Binding/agent-kourier/ci-failures"
	files := recipeFiles(t, "custom-bot-trigger")
	text := replace(t, files, "binding.yaml", "          fallback: '^\\[(?:FAILED|PASSED)\\] '\n",
		"          fallback: '^\\[(?:FAILED|PASSED)\\] '\n          'a.b': dotted\n          'a[0]': indexed\n"+
			"          'a]b': bracket\n          'a b': spaced\n          \"a'q\": quoted\n")
	text = strings.Replace(text, "          pipeline:\n", "          'state.field':\n            field: body\n            regex: '(?P<x>.)'\n          pipeline:\n", 1)
	files = slices.Clone(files)
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "binding.yaml" })
	files[i] = config.File{Name: "binding.yaml", Data: []byte(text)}
	s := newSession(t, files)
	f := formOf(t, stateOf(t, s, id, ""))
	trigger := f.Triggers.Items[0]

	for field, pattern := range map[string]string{"a.b": "dotted", "a[0]": "indexed"} {
		r := ruleOf(t, trigger.Match.Rules, field)
		if r.Path != "" || r.Pattern != pattern || r.Line != lineHolding(t, text, "'"+field+"'") {
			t.Errorf("rule %q: %+v; want no path, its pattern, its line", field, r)
		}
	}
	for field, pattern := range map[string]string{"a]b": "bracket", "a b": "spaced", "a'q": "quoted"} {
		r := ruleOf(t, trigger.Match.Rules, field)
		if r.Path != trigger.Match.Path+"."+field || r.Pattern != pattern || r.Line != Locate([]byte(text), 1, r.Path) {
			t.Fatalf("rule %q: %+v; want its path, at its line", field, r)
		}
		out, err := Edit{Op: RemoveEntry, Document: 1, Path: r.Path}.Apply([]byte(text))
		removed := strings.Split(text, "\n")
		removed = slices.Delete(removed, r.Line-1, r.Line)
		if err != nil || string(out) != strings.Join(removed, "\n") {
			t.Errorf("removing %q by its path: %v, or more than its line went", field, err)
		}
	}

	entries := trigger.Extract.Entries
	dotted := entries[slices.IndexFunc(entries, func(e ExtractEntry) bool { return e.Name == "state.field" })]
	state := entries[slices.IndexFunc(entries, func(e ExtractEntry) bool { return e.Name == "state" })]
	key := lineHolding(t, text, "'state.field':")
	if dotted.Path != "" || dotted.Line != key || dotted.Field != (Scalar{Section: Section{Line: key + 1, Set: true}, Text: "body"}) ||
		dotted.Regex != (Scalar{Section: Section{Line: key + 2, Set: true}, Text: "(?P<x>.)"}) {
		t.Errorf("the entry state.field: %+v; want no path, and its field and regex at their lines", dotted)
	}
	if state.Path != trigger.Extract.Path+".state" || state.Field.Text != "title" || state.Field.Path != state.Path+".field" {
		t.Errorf("the entry state beside it: %+v", state)
	}

	before := asJSON(t, stateOf(t, s, id, ""))
	for _, op := range []Op{SetScalar, AddEntry, RenameEntry, RemoveEntry, AppendItem, RemoveItem} {
		if _, err := s.Apply(t.Context(), 1, editOf(id, Edit{Op: op, Key: "k", Value: "v"})); !errors.Is(err, ErrBadEdit) {
			t.Errorf("%s with no path: %v; want ErrBadEdit", op, err)
		}
	}
	if after := asJSON(t, stateOf(t, s, id, "")); after != before {
		t.Error("an edit with no path changed the State")
	}
}

// A document that holds what Edit refuses for the whole document gives a form that says so, in the words of Edit's refusal, which is
// the same check; an anchor, an alias or a tag on a value refuses only the edits through it, and leaves the form open to edits.
func TestAReadOnlyForm(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	const channel = "    channel: acme/widgets      # the repository, as /repository/full_name names it\n"
	for _, tc := range []struct {
		name, from, to string
		readOnly       bool
	}{
		{"a merge key", "  identity:\n", "  base: &b {userId: x}\n  identity:\n    <<: *b\n", true},
		{"a tagged key", "  identity:\n", "  !!str tagged: x\n  identity:\n", true},
		{"a complex key", "  identity:\n", "  ? [a, b]\n  : x\n  identity:\n", true},
		{"a null key", "  identity:\n", "  ~: x\n  identity:\n", true},
		{"two keys the loader reads as one", "  identity:\n", "  1: x\n  '1': y\n  identity:\n", true},
		{"a carriage return inside a line", "  identity:\n", "  # one\r  # two\n  identity:\n", true},
		{"a byte order mark", "  identity:\n", "  # a \ufeff mark\n  identity:\n", true},
		{"a line separator", "    userId: agent-kourier-github\n", "    userId: 'agent\u2028kourier'\n", true},
		{"a next line", "    userId: agent-kourier-github\n", "    userId: \"agent\u0085kourier\"\n", true},
		{"an anchor on a value", channel, "    channel: &c acme/widgets\n", false},
		{"an alias", "    output: none\n", "    output: none\n    copy: *o\n", false},
		{"a tag on a value", channel, "    channel: !!str acme/widgets\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := replace(t, files, "binding.yaml", tc.from, tc.to)
			if tc.name == "an alias" {
				text = strings.Replace(text, "    output: none\n", "    output: &o none\n", 1)
			}
			set := slices.Clone(files)
			set[slices.IndexFunc(set, func(f config.File) bool { return f.Name == "binding.yaml" })] = config.File{Name: "binding.yaml", Data: []byte(text)}
			f := formOf(t, stateOf(t, newSession(t, set), githubBindingID, ""))
			_, whole := Edit{Op: SetScalar, Document: 1, Path: "spec.chat.triggers[0].limits.maxRunsPerDay", Value: 41}.Apply([]byte(text))
			switch {
			case tc.readOnly && (f.ReadOnly == "" || !errors.Is(whole, ErrNotLocal) || !strings.HasSuffix(whole.Error(), ": "+f.ReadOnly)):
				t.Errorf("read-only %q; an edit gives %v: want the form read-only with the edit's reason", f.ReadOnly, whole)
			case !tc.readOnly && (f.ReadOnly != "" || whole != nil):
				t.Errorf("read-only %q; an edit elsewhere gives %v: want the form open to it", f.ReadOnly, whole)
			}
		})
	}
}

// Triggers written as one flow list are not moved, and the form says why in the words of the move's refusal; triggers written one a
// line are.
func TestAFlowListOfTriggersSaysItIsNotMoved(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	if f := formOf(t, stateOf(t, newSession(t, files), githubBindingID, "")); f.Triggers.NoMove != "" {
		t.Errorf("triggers one a line: no move %q; want none", f.Triggers.NoMove)
	}
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "binding.yaml" })
	text := string(files[i].Data)
	head, _, _ := strings.Cut(text, "    triggers:\n")
	text = head + "    triggers: [{type: webhookEvent, match: {event: '^ping$'}}, {type: webhookEvent}]\n"
	set := slices.Clone(files)
	set[i] = config.File{Name: "binding.yaml", Data: []byte(text)}
	s := newSession(t, set)
	f := formOf(t, stateOf(t, s, githubBindingID, ""))
	if f.Triggers.NoMove != FlowMove || len(f.Triggers.Items) != 2 {
		t.Errorf("a flow list of triggers: no move %q, %d triggers; want %q and 2", f.Triggers.NoMove, len(f.Triggers.Items), FlowMove)
	}
	_, err := s.Apply(t.Context(), revisionOf(t, s), editOf(githubBindingID, Edit{Op: MoveItem, Path: f.Triggers.Items[1].Path, Value: 0}))
	if !errors.Is(err, ErrNotLocal) || !strings.HasSuffix(err.Error(), FlowMove) {
		t.Errorf("a move in it: %v; want the refusal that says %q", err, FlowMove)
	}
}

// Each trigger type the Binding's platform offers carries the trigger that "Add a trigger" appends of it, with its keys in the order
// they are written: a mention trigger its type alone, since it takes no template and no limits; every other type the placeholder
// prompt and the limits of the Binding's last trigger whose limits hold a rate limit and a cap for a day, each value readable, else
// the limits the recipes use.
func TestTheNewTriggerOfEachType(t *testing.T) {
	const prompt = `"promptTemplate":"REPLACE-ME: say what the agent should do with this event."`
	limits := func(runs int, per string, concurrent, day int) string {
		return `"limits":{"rateLimit":{"maxRuns":` + strconv.Itoa(runs) + `,"per":"` + per + `","maxConcurrent":` + strconv.Itoa(concurrent) +
			`},"maxRunsPerDay":` + strconv.Itoa(day) + `}`
	}
	full := func(typ, limits string) string { return `{"type":"` + typ + `",` + prompt + `,` + limits + `}` }
	defaults := limits(10, "1h", 1, 40)
	const (
		first = "{rateLimit: {maxRuns: 10, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 40}"
		last  = "{rateLimit: {maxRuns: 20, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 60}"
	)
	for _, tc := range []struct {
		name, recipe string
		edits        [][2]string // replacements in binding.yaml
		want         []string    // the new trigger of each type, in the order of Choices.Types
	}{
		{"the last trigger's limits", "webhook-github", nil, []string{full("webhookEvent", limits(20, "1h", 1, 60))}},
		{"the last trigger with no cap for a day: the one before it", "webhook-github",
			[][2]string{{first, "{rateLimit: {maxRuns: 7, per: 30m, maxConcurrent: 2}, maxRunsPerDay: 9}"}, {last, "{rateLimit: {maxRuns: 20, per: 1h, maxConcurrent: 1}}"}},
			[]string{full("webhookEvent", limits(7, "30m", 2, 9))}},
		{"no trigger with a rate limit: the defaults", "webhook-github",
			[][2]string{{first, "{maxRunsPerDay: 40}"}, {last, "{maxRunsPerDay: 60}"}}, []string{full("webhookEvent", defaults)}},
		{"a value that is not a number: the defaults", "webhook-github",
			[][2]string{{first, "{rateLimit: {maxRuns: ten, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 40}"}, {last, "{rateLimit: {maxRuns: 20, per: 1h, maxConcurrent: 1}, maxRunsPerDay: lots}"}},
			[]string{full("webhookEvent", defaults)}},
		{"a negative count: the defaults", "webhook-github",
			[][2]string{{first, "{rateLimit: {maxRuns: 10, per: 1h, maxConcurrent: -1}, maxRunsPerDay: 40}"}, {last, "{rateLimit: {maxRuns: 20, per: 1h, maxConcurrent: 1}, maxRunsPerDay: -60}"}},
			[]string{full("webhookEvent", defaults)}},
		{"a mention trigger alone: the defaults", "prompt-agent", nil,
			[]string{`{"type":"mention"}`, full("botMessage", defaults), full("personMessage", defaults)}},
		{"a botMessage trigger's limits", "custom-bot-trigger", nil,
			[]string{`{"type":"mention"}`, full("botMessage", limits(3, "15m", 1, 20)), full("personMessage", limits(3, "15m", 1, 20))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := slices.Clone(recipeFiles(t, tc.recipe))
			i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "binding.yaml" })
			for _, e := range tc.edits {
				files[i] = config.File{Name: "binding.yaml", Data: []byte(replace(t, files, "binding.yaml", e[0], e[1]))}
			}
			id := Objects(files)[slices.IndexFunc(Objects(files), func(o Object) bool { return o.Kind == kindBinding })].ID
			f := formOf(t, stateOf(t, newSession(t, files), id, ""))
			var got []string
			for _, ty := range f.Choices.Types {
				got = append(got, asJSON(t, ty.NewTrigger))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("new triggers\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// The limits a new trigger starts with when the Binding has none to copy are the ones the Limits page gives, and the webhook Binding's
// starting text's.
func TestLimitsPageNewTrigger(t *testing.T) {
	text, err := starters.ReadFile("starters/binding-webhook.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := "limits: {rateLimit: {maxRuns: " + strconv.Itoa(newTriggerMaxRuns) + ", per: " + newTriggerPer + ", maxConcurrent: " +
		strconv.Itoa(newTriggerMaxConcurrent) + "}, maxRunsPerDay: " + strconv.Itoa(newTriggerMaxRunsPerDay) + "}"
	if !strings.Contains(string(text), want) {
		t.Errorf("the webhook Binding's starting text has no %q", want)
	}
	limitsdoc.Count(t, "uiNewTriggerRuns", newTriggerMaxRuns)
	limitsdoc.Text(t, "uiNewTriggerPer", newTriggerPer)
	limitsdoc.Count(t, "uiNewTriggerConcurrent", newTriggerMaxConcurrent)
	limitsdoc.Count(t, "uiNewTriggerDay", newTriggerMaxRunsPerDay)
}

// The form gives the API's bounds on a trigger's window, rateLimit.per, as a duration is written, so that the page says them beside the
// window's field and holds no copy of them.
func TestTheFormSaysTheBoundsOfAWindow(t *testing.T) {
	f := formOf(t, stateOf(t, newSession(t, recipeFiles(t, "webhook-github")), kindBinding+"/acme-webhooks/github-reviews", ""))
	if f.PerBounds != (DurationBounds{Min: "10s", Max: "24h"}) {
		t.Errorf("perBounds %+v, want 10s and 24h", f.PerBounds)
	}
	for text, want := range map[string]time.Duration{f.PerBounds.Min: v1alpha1.MinRateWindow, f.PerBounds.Max: v1alpha1.MaxLimitWindow} {
		if got, err := time.ParseDuration(text); err != nil || got != want {
			t.Errorf("%q reads as %v (%v), want %v", text, got, err, want)
		}
	}
}

// durationText writes a duration as the API's fields are written: no zero unit after the first.
func TestDurationText(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{10 * time.Second, "10s"},
		{24 * time.Hour, "24h"},
		{time.Hour, "1h"},
		{90 * time.Minute, "1h30m"},
		{90 * time.Second, "1m30s"},
		{time.Hour + time.Second, "1h0m1s"},
		{500 * time.Millisecond, "500ms"},
	} {
		if got := durationText(tc.in); got != tc.want {
			t.Errorf("durationText(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A type whose new trigger the Binding's triggers would refuse as a duplicate of one of theirs, by the API's own rule
// (v1alpha1.SameTrigger), names the first such trigger: a mention beside a mention, and a trigger of a type with no sender and no rule
// beside one; the add offers it no more. One with a sender or a rule is not one.
func TestANewTriggerThatWouldDuplicate(t *testing.T) {
	duplicates := func(f *Form) map[string]string {
		out := map[string]string{}
		for _, ty := range f.Choices.Types {
			out[ty.Type] = ty.NewTriggerDuplicates
		}
		return out
	}
	t.Run("a mention beside a mention", func(t *testing.T) {
		files := recipeFiles(t, "prompt-agent")
		id := Objects(files)[slices.IndexFunc(Objects(files), func(o Object) bool { return o.Kind == kindBinding })].ID
		got := duplicates(formOf(t, stateOf(t, newSession(t, files), id, "")))
		if want := map[string]string{"mention": "spec.chat.triggers[0]", "botMessage": "", "personMessage": ""}; !maps.Equal(got, want) {
			t.Errorf("duplicates %v, want %v", got, want)
		}
	})
	t.Run("a botMessage trigger with a sender", func(t *testing.T) {
		files := recipeFiles(t, "custom-bot-trigger")
		id := Objects(files)[slices.IndexFunc(Objects(files), func(o Object) bool { return o.Kind == kindBinding })].ID
		got := duplicates(formOf(t, stateOf(t, newSession(t, files), id, "")))
		if want := map[string]string{"mention": "", "botMessage": "", "personMessage": ""}; !maps.Equal(got, want) {
			t.Errorf("duplicates %v, want %v", got, want)
		}
	})
	t.Run("the webhook Binding's starting text, whose trigger has no rule", func(t *testing.T) {
		s := newSession(t, nil)
		mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindChatConnection, "webhook-github"), nil), "the connection")
		mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindAgentBackend, "a2a"), nil), "the backend")
		st := mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindBinding, "a2a"), nil), "the Binding")
		if got := duplicates(formOf(t, st)); !maps.Equal(got, map[string]string{"webhookEvent": "spec.chat.triggers[0]"}) {
			t.Errorf("duplicates %v, want webhookEvent's of trigger 0", got)
		}
	})
	t.Run("a second webhookEvent trigger after one with no rule is added", func(t *testing.T) {
		s := newSession(t, recipeFiles(t, "webhook-github"))
		f := formOf(t, stateOf(t, s, githubBindingID, ""))
		if got := duplicates(f); got["webhookEvent"] != "" {
			t.Fatalf("duplicates %v before the add, want none: both triggers have rules", got)
		}
		nt := f.Choices.Types[0].NewTrigger
		l := nt.Limits.RateLimit
		v := Map{{"type", nt.Type}, {"promptTemplate", nt.PromptTemplate}, {"limits", Map{{"rateLimit", Map{{"maxRuns", l.MaxRuns},
			{"per", l.Per}, {"maxConcurrent", l.MaxConcurrent}}}, {"maxRunsPerDay", nt.Limits.MaxRunsPerDay}}}}
		rev, err := s.Apply(t.Context(), 1, editOf(githubBindingID, Edit{Op: AppendItem, Path: "spec.chat.triggers", Value: v}))
		if err != nil {
			t.Fatal(err)
		}
		if got := duplicates(formOf(t, stateOf(t, s, githubBindingID, ""))); got["webhookEvent"] != "spec.chat.triggers[2]" {
			t.Errorf("duplicates %v after the add, want webhookEvent's of trigger 2", got)
		}
		// Given a rule, it is a duplicate no more.
		if _, err := s.Apply(t.Context(), rev, editOf(githubBindingID, Edit{Op: AddEntry, Path: "spec.chat.triggers[2]", Key: "match",
			Value: Map{{"event", Quoted("^release$")}}})); err != nil {
			t.Fatal(err)
		}
		if got := duplicates(formOf(t, stateOf(t, s, githubBindingID, ""))); got["webhookEvent"] != "" {
			t.Errorf("duplicates %v once the trigger has a rule, want none", got)
		}
	})
}
