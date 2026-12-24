package authoring

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// connectionFormOf returns the form of the fields of the open ChatConnection of st, and fails the test when it has none.
func connectionFormOf(t *testing.T, st *State) *ConnectionForm {
	t.Helper()
	if st.Open == nil || st.Open.ConnectionForm == nil {
		t.Fatalf("no connection form: %+v", st.Open)
	}
	return st.Open.ConnectionForm
}

// fieldRow returns the row of f whose name is name.
func fieldRow(t *testing.T, f *ConnectionForm, name string) FieldRow {
	t.Helper()
	i := slices.IndexFunc(f.Items, func(r FieldRow) bool { return r.Name.Text == name })
	if i < 0 {
		t.Fatalf("no field %q among %+v", name, f.Items)
	}
	return f.Items[i]
}

// The form of each webhook recipe's connection holds its fields as the loader reads them, in the file's order, with no value while
// no event is chosen, and its thread: the field, the prefix, what happens to an event without it, and the id fields it may be;
// every path in it, given to Locate, is the line it gives. The forms are the golden ones: go test -run
// TestTheConnectionFormOfEveryWebhookRecipe -update rewrites the golden file.
func TestTheConnectionFormOfEveryWebhookRecipe(t *testing.T) {
	got := map[string]*ConnectionForm{}
	for _, r := range recipes.All() {
		if !strings.HasPrefix(r.Name, webhookRecipes) {
			continue
		}
		set, err := config.LoadFiles(t.Context(), r.Files)
		if err != nil {
			t.Fatal(err)
		}
		s := newSession(t, r.Files)
		id := idOf(t, stateOf(t, s, "", ""), kindChatConnection)
		f := connectionFormOf(t, stateOf(t, s, id, ""))
		o := Objects(r.Files)[slices.IndexFunc(Objects(r.Files), func(o Object) bool { return o.ID == id })]
		text := r.Files[slices.IndexFunc(r.Files, func(f config.File) bool { return f.Name == o.File })].Data
		fields := set.ChatConnections[0].Spec.Webhook.Fields
		if f.ReadOnly != "" || !f.Fields.Set || f.Fields.Path != "spec.webhook.fields" || len(f.Items) != len(fields) {
			t.Fatalf("%s: read-only %q, fields %+v with %d rows; want %d", r.Name, f.ReadOnly, f.Fields, len(f.Items), len(fields))
		}
		for i, row := range f.Items {
			want := fields[i]
			var from []string
			for _, p := range row.From.Items {
				from = append(from, p.Text)
			}
			if row.Path != "spec.webhook.fields["+strconv.Itoa(i)+"]" || row.Name.Text != want.Name || row.Header.Text != want.Header ||
				!slices.Equal(from, want.From) || row.Kind.Text != string(want.Kind) || row.From.Set != (len(want.From) > 0) ||
				row.Header.Set != (want.Header != "") || row.Value != nil || row.Reads {
				t.Errorf("%s: row %d is %+v; want %+v and no value", r.Name, i, row, want)
			}
		}
		if !slices.Equal(f.Kinds, []string{string(v1alpha1.WebhookKindID), string(v1alpha1.WebhookKindText)}) ||
			f.DefaultKind != string(v1alpha1.WebhookKindText) ||
			f.Limits != (FieldLimits{Fields: v1alpha1.MaxWebhookFields, From: v1alpha1.MaxWebhookFrom}) {
			t.Errorf("%s: kinds %q, default %q, limits %+v; want the API's", r.Name, f.Kinds, f.DefaultKind, f.Limits)
		}
		thread := set.ChatConnections[0].Spec.Webhook.Thread
		var ids []string
		for _, fd := range fields {
			if fd.Kind == v1alpha1.WebhookKindID {
				ids = append(ids, fd.Name)
			}
		}
		if th := f.Thread; th.Path != "spec.webhook.thread" || !th.Set || th.Field.Text != thread.Field || th.Prefix.Text != thread.Prefix ||
			th.Prefix.Set != (thread.Prefix != "") || th.WhenMissing.Text != string(thread.WhenMissing) || !slices.Equal(th.IDFields, ids) {
			t.Errorf("%s: thread %+v; want %+v with the id fields %q", r.Name, th, thread, ids)
		}
		if !slices.Equal(f.WhenMissings, []string{string(v1alpha1.WebhookMissingDrop), string(v1alpha1.WebhookMissingKeep)}) ||
			f.DefaultWhenMissing != string(v1alpha1.WebhookMissingDrop) {
			t.Errorf("%s: whenMissings %q, default %q; want the API's", r.Name, f.WhenMissings, f.DefaultWhenMissing)
		}
		if f.Channel.Path != "spec.webhook.channel" || !f.Channel.Set {
			t.Errorf("%s: channel %+v; want spec.webhook.channel, set", r.Name, f.Channel)
		}
		placed(t, f, func(path string, line int) {
			if at := Locate(text, o.Document, path); at != line {
				t.Errorf("%s: %s at line %d, Locate gives %d", r.Name, path, line, at)
			}
		})
		got[r.Name] = f
	}
	if len(got) != 4 {
		t.Errorf("forms of %d webhook recipes; want the four", len(got))
	}
	path := filepath.Join("testdata", "connection-forms-webhook-recipes.json")
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if *updateGolden {
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	if !bytes.Equal(append(data, '\n'), want) {
		t.Errorf("the forms differ from %s (run with -update to rewrite it, and read the diff):\n%s", path, data)
	}
}

// Only a webhook ChatConnection has a form of its fields: a Binding, a backend, and a Slack or Teams connection have none, nor does a
// connection whose document does not parse. A webhook Binding's form names its connection, whose form adds a field; on Slack it names
// none.
func TestWhereThereIsAConnectionForm(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	for _, id := range []string{githubBindingID, "AgentBackend/acme-webhooks/github-agent"} {
		if st := stateOf(t, s, id, ""); st.Open == nil || st.Open.ConnectionForm != nil {
			t.Errorf("%s: open %+v; want it open with no connection form", id, st.Open)
		}
	}
	if f := formOf(t, stateOf(t, s, githubBindingID, "")); f.FieldsForm != githubConnection {
		t.Errorf("the webhook Binding's form names %q for its connection's fields; want %s", f.FieldsForm, githubConnection)
	}
	for _, name := range []string{"prompt-agent", "prompt-agent-teams"} {
		s := newSession(t, recipeFiles(t, name))
		st := stateOf(t, s, "", "")
		if st := stateOf(t, s, idOf(t, st, kindChatConnection), ""); st.Open == nil || st.Open.ConnectionForm != nil {
			t.Errorf("%s: the connection's open %+v; want it open with no form", name, st.Open)
		}
		if f := formOf(t, stateOf(t, s, idOf(t, st, kindBinding), "")); f.FieldsForm != "" {
			t.Errorf("%s: the Binding's form names %q for its connection's fields; want none", name, f.FieldsForm)
		}
	}

	files := slices.Clone(recipeFiles(t, "webhook-github"))
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "chatconnection.yaml" })
	files[i] = config.File{Name: "chatconnection.yaml", Data: []byte(replace(t, files, "chatconnection.yaml", "  webhook:\n", "  webhook: [\n"))}
	if st := stateOf(t, newSession(t, files), githubConnection, ""); st.Open == nil || st.Open.ConnectionForm != nil {
		t.Errorf("a connection that does not parse: open %+v; want no form", st.Open)
	}
}

// With an event chosen, each field shows the value the engine's decode read from it, or that it read none: the GitHub connection's
// fields for a pull request opened, and for a comment, whose header field and body fields come from the request the sample is. The
// person's own event is read as a sample is.
func TestTheValueOfEachFieldInTheEventShown(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	opened := connectionFormOf(t, stateOf(t, s, githubConnection, "github/pull_request.opened"))
	for name, want := range map[string]string{"event": "pull_request", "action": "opened", "repo": "acme/widgets"} {
		if row := fieldRow(t, opened, name); row.Value == nil || *row.Value != want || !row.Reads {
			t.Errorf("pull_request.opened, field %s: value %v, reads %v; want %q", name, row.Value, row.Reads, want)
		}
	}
	if row := fieldRow(t, opened, "comment"); row.Value == nil || *row.Value != "" || row.Reads {
		t.Errorf("pull_request.opened, field comment: value %v, reads %v; want that it reads nothing", row.Value, row.Reads)
	}
	mention := connectionFormOf(t, stateOf(t, s, githubConnection, "github/issue_comment.mention"))
	if row := fieldRow(t, mention, "comment"); row.Value == nil || *row.Value == "" || !row.Reads {
		t.Errorf("issue_comment.mention, field comment: value %v, reads %v; want the comment", row.Value, row.Reads)
	}
	if row := fieldRow(t, mention, "headSHA"); row.Reads {
		t.Errorf("issue_comment.mention, field headSHA: reads %v; want none", row.Reads)
	}

	body := `{"action":"published","release":{"tag_name":"v1.2.0"},"repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"}}`
	if err := s.SetEvent(Event{Kind: EventWebhook, Body: body}); err != nil {
		t.Fatal(err)
	}
	own := connectionFormOf(t, stateOf(t, s, githubConnection, OwnEvent))
	if row := fieldRow(t, own, "action"); row.Value == nil || *row.Value != "published" || !row.Reads {
		t.Errorf("the own event, field action: value %v, reads %v; want published", row.Value, row.Reads)
	}
	if row := fieldRow(t, own, "event"); row.Reads {
		t.Errorf("the own event, field event: reads %v; want none, the event has no X-GitHub-Event header", row.Reads)
	}
}

// connectionText returns the text of chatconnection.yaml in st.
func connectionText(t *testing.T, st *State) string {
	t.Helper()
	return textOf(t, st, "chatconnection.yaml")
}

// Each edit the connection's form makes of a field is made in place on the recipe's one-line flow mappings and proven: the name, a
// pointer set, appended and removed, a kind added, the source changed from a header to pointers, a field appended in the style of the
// fields before it, and one removed. Each changes the field's line alone, or adds or removes one line, and the loader reads the change.
func TestConnectionFieldEdits(t *testing.T) {
	const fields = "spec.webhook.fields"
	for _, tc := range []struct {
		name  string
		edits []Edit
		from  string // the field's line before
		to    string // its lines after; "" for none
	}{
		{"rename a field", []Edit{{Op: SetScalar, Path: fields + "[12].name", Value: "note"}},
			"      - {name: comment, from: [/comment/body]}\n", "      - {name: note, from: [/comment/body]}\n"},
		{"set a pointer", []Edit{{Op: SetScalar, Path: fields + "[2].from[1]", Value: "/issue/id"}},
			"      - {name: number, from: [/pull_request/number, /issue/number], kind: id}\n",
			"      - {name: number, from: [/pull_request/number, /issue/id], kind: id}\n"},
		{"append a pointer", []Edit{{Op: AppendItem, Path: fields + "[12].from", Value: "/review/body"}},
			"      - {name: comment, from: [/comment/body]}\n", "      - {name: comment, from: [/comment/body, /review/body]}\n"},
		{"remove a pointer", []Edit{{Op: RemoveItem, Path: fields + "[2].from[0]"}},
			"      - {name: number, from: [/pull_request/number, /issue/number], kind: id}\n",
			"      - {name: number, from: [/issue/number], kind: id}\n"},
		{"add a kind", []Edit{{Op: AddEntry, Path: fields + "[12]", Key: "kind", Value: "text"}},
			"      - {name: comment, from: [/comment/body]}\n", "      - {name: comment, from: [/comment/body], kind: text}\n"},
		{"set a kind", []Edit{{Op: SetScalar, Path: fields + "[1].kind", Value: "text"}},
			"      - {name: action, from: [/action], kind: id}\n", "      - {name: action, from: [/action], kind: text}\n"},
		{"a header to pointers", []Edit{
			{Op: AddEntry, Path: fields + "[0]", Key: "from", Value: []any{Quoted("")}},
			{Op: RemoveEntry, Path: fields + "[0].header"},
		}, "      - {name: event, header: X-GitHub-Event, kind: id}\n", "      - {name: event, kind: id, from: ['']}\n"},
		{"append a field", []Edit{{Op: AppendItem, Path: fields, Value: Map{{"name", "release"}, {"from", []any{"/release/tag_name"}}, {"kind", "id"}}}},
			"      - {name: comment, from: [/comment/body]}\n",
			"      - {name: comment, from: [/comment/body]}\n      - {name: release, from: [/release/tag_name], kind: id}\n"},
		{"remove a field", []Edit{{Op: RemoveItem, Path: fields + "[3]"}},
			"      - {name: prNumber, from: [/pull_request/number], kind: id}\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := recipeFiles(t, "webhook-github")
			s := newSession(t, files)
			rev := int64(1)
			for _, e := range tc.edits {
				var err error
				if rev, err = s.Apply(t.Context(), rev, editOf(githubConnection, e)); err != nil {
					t.Fatalf("%s at %s: %v", e.Op, e.Path, err)
				}
			}
			st := stateOf(t, s, githubConnection, "")
			if want := replace(t, files, "chatconnection.yaml", tc.from, tc.to); connectionText(t, st) != want {
				t.Errorf("the file after the edit:\n%s\nwant:\n%s", connectionText(t, st), want)
			}
			if _, err := config.LoadFiles(t.Context(), []config.File{{Name: "c.yaml", Data: []byte(connectionText(t, st))}}); err != nil &&
				tc.name != "a header to pointers" {
				t.Errorf("the loader does not read the connection after the edit: %v", err)
			}
		})
	}
}

// An edit of a ChatConnection outside its spec.webhook.fields and spec.webhook.thread is refused as before, and so is any edit of a
// Slack connection; a fields list the connection does not have yet is added to its spec.webhook.
func TestConnectionEditsOutsideTheFields(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	before := asJSON(t, stateOf(t, s, githubConnection, ""))
	for _, tc := range []struct {
		name string
		e    Edit
	}{
		{"the identity", Edit{Op: SetScalar, Path: "spec.webhook.identity", Value: "x"}},
		{"the platform", Edit{Op: SetScalar, Path: "spec.platform", Value: "slack"}},
		{"a key beside the fields", Edit{Op: AddEntry, Path: "spec.webhook", Key: "fieldsX", Value: "x"}},
		{"a path that only starts as the fields'", Edit{Op: SetScalar, Path: "spec.webhook.fieldsX", Value: "x"}},
		{"a key beside the thread", Edit{Op: AddEntry, Path: "spec.webhook", Key: "threadX", Value: "x"}},
		{"a path that only starts as the thread's", Edit{Op: SetScalar, Path: "spec.webhook.threadX", Value: "x"}},
		{"the thread renamed", Edit{Op: RenameEntry, Path: "spec.webhook.thread", Key: "threadz"}},
		{"the thread set whole", Edit{Op: SetScalar, Path: "spec.webhook.thread", Value: "x"}},
		{"the channel", Edit{Op: SetScalar, Path: "spec.webhook.channel.from[0]", Value: "/x"}},
		{"the actor", Edit{Op: AddEntry, Path: "spec.webhook.actor", Key: "whenMissing", Value: "keep"}},
		{"a dotted key whose joined path is the fields'", Edit{Op: AddEntry, Path: "spec", Key: "webhook.fields", Value: "x"}},
		{"the fields renamed", Edit{Op: RenameEntry, Path: "spec.webhook.fields", Key: "fieldz"}},
		{"the fields removed", Edit{Op: RemoveEntry, Path: "spec.webhook.fields"}},
		{"the fields set whole", Edit{Op: SetScalar, Path: "spec.webhook.fields", Value: "x"}},
		{"a key under the list", Edit{Op: SetScalar, Path: "spec.webhook.fields.x", Value: "x"}},
	} {
		_, err := s.Apply(t.Context(), 1, editOf(githubConnection, tc.e))
		if !errors.Is(err, ErrBadEdit) || !strings.Contains(err.Error(), "only a Binding and a webhook connection's fields and thread have a form") {
			t.Errorf("%s: %v; want ErrBadEdit saying what has a form", tc.name, err)
		}
	}
	if after := asJSON(t, stateOf(t, s, githubConnection, "")); after != before {
		t.Error("a refused edit changed the State")
	}

	slack := newSession(t, recipeFiles(t, "prompt-agent"))
	id := idOf(t, stateOf(t, slack, "", ""), kindChatConnection)
	if _, err := slack.Apply(t.Context(), 1, editOf(id, Edit{Op: AddEntry, Path: "spec", Key: "webhook", Value: Map{{"fields", []any{}}}})); !errors.Is(err, ErrBadEdit) ||
		!strings.Contains(err.Error(), "only a Binding and a webhook connection's fields and thread have a form") {
		t.Errorf("an edit of a Slack connection: %v; want ErrBadEdit saying what has a form", err)
	}

	// The gate reads the platform of the document, not the path: a connection that is not on webhook has no form even when its text
	// holds webhook fields.
	for _, tc := range []struct{ name, from, to string }{
		{"on slack", "  platform: webhook\n", "  platform: slack\n"},
		{"with no platform", "  platform: webhook\n", ""},
	} {
		files := slices.Clone(recipeFiles(t, "webhook-github"))
		i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "chatconnection.yaml" })
		files[i] = config.File{Name: "chatconnection.yaml", Data: []byte(replace(t, files, "chatconnection.yaml", tc.from, tc.to))}
		other := newSession(t, files)
		_, err := other.Apply(t.Context(), 1, editOf(githubConnection, Edit{Op: SetScalar, Path: "spec.webhook.fields[0].name", Value: "kind"}))
		if !errors.Is(err, ErrBadEdit) || !strings.Contains(err.Error(), "only a Binding and a webhook connection's fields and thread have a form") {
			t.Errorf("a field's name on a connection %s: %v; want ErrBadEdit saying what has a form", tc.name, err)
		}
	}

	files := slices.Clone(recipeFiles(t, "webhook-github"))
	text := replace(t, files, "chatconnection.yaml", "    fields:\n", "    xfields:\n")
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "chatconnection.yaml" })
	files[i] = config.File{Name: "chatconnection.yaml", Data: []byte(text)}
	none := newSession(t, files)
	f := connectionFormOf(t, stateOf(t, none, githubConnection, ""))
	if f.Fields.Set || len(f.Items) != 0 {
		t.Fatalf("a connection with no fields: %+v", f)
	}
	if _, err := none.Apply(t.Context(), 1, editOf(githubConnection, Edit{Op: AddEntry, Path: "spec.webhook", Key: "fields",
		Value: []any{Map{{"name", "release"}, {"from", []any{"/release/tag_name"}}}}})); err != nil {
		t.Errorf("adding the fields to spec.webhook: %v", err)
	}
	if f := connectionFormOf(t, stateOf(t, none, githubConnection, "")); len(f.Items) != 1 || f.Items[0].Name.Text != "release" {
		t.Errorf("the form after the fields were added: %+v", f.Items)
	}
}

// A field added on the connection is offered by its Binding's rules: the form's choices for a webhookEvent trigger name it.
func TestAFieldAddedIsOffered(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	if _, err := s.Apply(t.Context(), 1, editOf(githubConnection, Edit{Op: AppendItem, Path: "spec.webhook.fields",
		Value: Map{{"name", "release"}, {"from", []any{"/release/tag_name"}}, {"kind", "id"}}})); err != nil {
		t.Fatal(err)
	}
	f := formOf(t, stateOf(t, s, githubBindingID, ""))
	if len(f.Choices.Types) != 1 || !slices.Contains(f.Choices.Types[0].RuleFields, "release") {
		t.Errorf("the Binding's offers %+v; want release among the rule fields", f.Choices.Types)
	}
}

// Each edit the connection's form makes of the thread is made in place and proven: its field, its prefix and what happens to an event
// without it set on the recipe's one-line flow mapping, an entry added to it and one removed; the thread removed, which keeps its
// comment as a line of its own; and a thread the connection does not have yet added to spec.webhook in block style, then given a
// prefix. Each file after the edits loads.
func TestConnectionThreadEdits(t *testing.T) {
	const (
		thread = "spec.webhook.thread"
		line   = "    thread: {field: number, prefix: pr-, whenMissing: keep}   # a session per pull request (pr-42), or per event without one\n"
		last   = "      - {name: comment, from: [/comment/body]}\n"
	)
	for _, tc := range []struct {
		name     string
		edits    []Edit
		from, to string // the file's text before and after, as a replacement in the recipe's
	}{
		{"set the field", []Edit{{Op: SetScalar, Path: thread + ".field", Value: "prNumber"}},
			"{field: number, prefix", "{field: prNumber, prefix"},
		{"set the prefix", []Edit{{Op: SetScalar, Path: thread + ".prefix", Value: "pull-"}}, "prefix: pr-,", "prefix: pull-,"},
		{"set what happens to an event without it", []Edit{{Op: SetScalar, Path: thread + ".whenMissing", Value: "drop"}},
			"whenMissing: keep}", "whenMissing: drop}"},
		{"remove what happens to an event without it", []Edit{{Op: RemoveEntry, Path: thread + ".whenMissing"}},
			"prefix: pr-, whenMissing: keep}", "prefix: pr-}"},
		{"remove the prefix", []Edit{{Op: RemoveEntry, Path: thread + ".prefix"}}, "number, prefix: pr-, whenMissing", "number, whenMissing"},
		{"remove the thread", []Edit{{Op: RemoveEntry, Path: thread}},
			line, "    # a session per pull request (pr-42), or per event without one\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := recipeFiles(t, "webhook-github")
			s := newSession(t, files)
			rev := int64(1)
			for _, e := range tc.edits {
				var err error
				if rev, err = s.Apply(t.Context(), rev, editOf(githubConnection, e)); err != nil {
					t.Fatalf("%s at %s: %v", e.Op, e.Path, err)
				}
			}
			st := stateOf(t, s, githubConnection, "")
			if want := replace(t, files, "chatconnection.yaml", tc.from, tc.to); connectionText(t, st) != want {
				t.Errorf("the file after the edit:\n%s\nwant:\n%s", connectionText(t, st), want)
			}
			if _, err := config.LoadFiles(t.Context(), []config.File{{Name: "c.yaml", Data: []byte(connectionText(t, st))}}); err != nil {
				t.Errorf("the loader does not read the connection after the edit: %v", err)
			}
		})
	}

	t.Run("add a thread", func(t *testing.T) {
		files := slices.Clone(recipeFiles(t, "webhook-github"))
		i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "chatconnection.yaml" })
		files[i] = config.File{Name: "chatconnection.yaml", Data: []byte(replace(t, files, "chatconnection.yaml", line, ""))}
		s := newSession(t, files)
		if th := connectionFormOf(t, stateOf(t, s, githubConnection, "")).Thread; th.Set || th.Field.Set || th.Path != thread {
			t.Fatalf("a connection with no thread: %+v", th)
		}
		rev, err := s.Apply(t.Context(), 1, editOf(githubConnection, Edit{Op: AddEntry, Path: "spec.webhook", Key: "thread",
			Value: Map{{"field", "number"}}}))
		if err != nil {
			t.Fatalf("adding the thread: %v", err)
		}
		if _, err := s.Apply(t.Context(), rev, editOf(githubConnection, Edit{Op: AddEntry, Path: thread, Key: "prefix", Value: "pr-"})); err != nil {
			t.Fatalf("adding its prefix: %v", err)
		}
		st := stateOf(t, s, githubConnection, "")
		if want := replace(t, files, "chatconnection.yaml", last, last+"    thread:\n      field: number\n      prefix: pr-\n"); connectionText(t, st) != want {
			t.Errorf("the file after the thread was added:\n%s\nwant:\n%s", connectionText(t, st), want)
		}
		if _, err := config.LoadFiles(t.Context(), []config.File{{Name: "c.yaml", Data: []byte(connectionText(t, st))}}); err != nil {
			t.Errorf("the loader does not read the connection after the thread was added: %v", err)
		}
		th := connectionFormOf(t, st).Thread
		if !th.Set || th.Field.Text != "number" || th.Prefix.Text != "pr-" || th.WhenMissing.Set {
			t.Errorf("the thread after it was added: %+v", th)
		}
	})
}
