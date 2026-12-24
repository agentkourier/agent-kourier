package authoring

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files under testdata")

// idOf returns the ID of the only object of kind in st, and fails the test when there is not exactly one.
func idOf(t *testing.T, st *State, kind string) string {
	t.Helper()
	var ids []string
	for _, o := range st.Objects {
		if o.Kind == kind {
			ids = append(ids, o.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("objects of kind %s: %q; want one", kind, ids)
	}
	return ids[0]
}

// What each webhook recipe's connection reads, as its spec writes it, is the golden one; an open Binding carries its connection's,
// and an open backend none. go test -run TestReadsOfWebhookRecipes -update rewrites the golden file.
func TestReadsOfWebhookRecipes(t *testing.T) {
	got := map[string]*Reads{}
	for _, r := range recipes.All() {
		name := r.Name
		if !strings.HasPrefix(name, webhookRecipes) {
			continue
		}
		s := newSession(t, r.Files)
		st := stateOf(t, s, "", "")
		conn := stateOf(t, s, idOf(t, st, kindChatConnection), "").Open.Reads
		if conn == nil {
			t.Fatalf("%s: the connection reads nothing", name)
		}
		if b := stateOf(t, s, idOf(t, st, kindBinding), "").Open.Reads; asJSON(t, b) != asJSON(t, conn) {
			t.Errorf("%s: the Binding's reads %s; want its connection's %s", name, asJSON(t, b), asJSON(t, conn))
		}
		if a := stateOf(t, s, idOf(t, st, kindAgentBackend), "").Open.Reads; a != nil {
			t.Errorf("%s: the backend's reads %+v; want none", name, a)
		}
		got[name] = conn
	}
	if len(got) != 4 {
		t.Errorf("reads of %d webhook recipes; want the four", len(got))
	}
	path := filepath.Join("testdata", "reads-webhook-recipes.json")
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
		t.Errorf("the reads differ from %s (run with -update to rewrite it, and read the diff):\n%s", path, data)
	}
}

// The reads keep the spec's order and say each source as written: a field of a header, a field of pointers tried in order, its kind
// (text when left out), and a fixed channel.
func TestReadsAsWritten(t *testing.T) {
	files := slices.Clone(recipeFiles(t, "webhook-github"))
	text := replace(t, files, "chatconnection.yaml", "channel: {from: [/repository/full_name]}", "channel: {value: OPS}")
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "chatconnection.yaml" })
	files[i] = config.File{Name: "chatconnection.yaml", Data: []byte(text)}
	r := stateOf(t, newSession(t, files), githubConnection, "").Open.Reads
	if r == nil {
		t.Fatal("no reads")
	}
	if r.Channel.Value != "OPS" || r.Channel.From == nil || len(r.Channel.From) != 0 {
		t.Errorf("channel %+v; want the value OPS and no pointer", r.Channel)
	}
	if r.Signature != "X-Hub-Signature-256" || r.Delivery != "X-GitHub-Delivery" {
		t.Errorf("signature %q, delivery %q", r.Signature, r.Delivery)
	}
	if r.Thread == nil || *r.Thread != (ThreadRead{Field: "number", Prefix: "pr-"}) {
		t.Errorf("thread %+v", r.Thread)
	}
	if !slices.Equal(r.Actor, []string{"/sender/login", "/comment/user/login", "/review/user/login"}) {
		t.Errorf("actor %q", r.Actor)
	}
	for _, want := range []FieldRead{
		{Name: "event", Header: "X-GitHub-Event", From: []string{}, Kind: "id"},
		{Name: "number", From: []string{"/pull_request/number", "/issue/number"}, Kind: "id"},
		{Name: "title", From: []string{"/pull_request/title", "/issue/title"}, Kind: "text"},
	} {
		j := slices.IndexFunc(r.Fields, func(f FieldRead) bool { return f.Name == want.Name })
		if j < 0 || !reflect.DeepEqual(r.Fields[j], want) {
			t.Errorf("field %s: %+v; want %+v", want.Name, r.Fields, want)
		}
	}
	if r.Fields[0].Name != "event" || r.Fields[len(r.Fields)-1].Name != "comment" {
		t.Errorf("fields out of the spec's order: %+v", r.Fields)
	}
}

// A connection with no thread, no delivery and no actor (actor.none) reads none of them, and a half-written one, with no verify and a
// field with no source, reads what it writes and no more: the lists are empty, not null, and nothing is filled in.
func TestReadsOfASparseConnection(t *testing.T) {
	const head = "apiVersion: agentkourier.dev/v1alpha1\nkind: ChatConnection\nmetadata: {name: hook, namespace: ns}\n" +
		"spec:\n  platform: webhook\n  credentialsSecretRef: {name: s}\n  webhook:\n"
	for _, tc := range []struct{ name, webhook, want string }{
		{"no thread, delivery or actor", "    verify: {scheme: token, header: X-Token}\n    channel: {value: OPS}\n    actor: {none: true}\n",
			`{"fields":[],"delivery":"","signature":"X-Token","channel":{"from":[],"value":"OPS","shape":""},"actor":[],"thread":null}`},
		{"no verify, a field with no source", "    channel: {from: [/repo]}\n    fields:\n      - {name: event}\n",
			`{"fields":[{"name":"event","header":"","from":[],"kind":"text"}],"delivery":"","signature":"",` +
				`"channel":{"from":["/repo"],"value":"","shape":""},"actor":[],"thread":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := stateOf(t, newSession(t, []config.File{{Name: "c.yaml", Data: []byte(head + tc.webhook)}}), "ChatConnection/ns/hook", "")
			if st.Open.Reads == nil {
				t.Fatal("no reads")
			}
			if got := asJSON(t, st.Open.Reads); got != tc.want {
				t.Errorf("reads %s; want %s", got, tc.want)
			}
		})
	}
}

// Slack and Teams connections, and their Bindings, read nothing that the form lists; nor does a webhook connection whose document
// does not decode, which adds no problem of its own: the set's problems are the engine's.
func TestNoReads(t *testing.T) {
	for _, tc := range []struct{ recipe, open string }{
		{"prompt-agent", "Binding/agent-kourier/prompt-chat"},
		{"prompt-agent", "ChatConnection/agent-kourier/slack"},
		{"prompt-agent-teams", "Binding/agent-kourier/teams-prompt-chat"},
		{"prompt-agent-teams", "ChatConnection/agent-kourier/teams"},
	} {
		t.Run(tc.open, func(t *testing.T) {
			if r := stateOf(t, newSession(t, recipeFiles(t, tc.recipe)), tc.open, "").Open.Reads; r != nil {
				t.Errorf("reads %+v; want none", r)
			}
		})
	}

	files := slices.Clone(recipeFiles(t, "webhook-github"))
	text := replace(t, files, "chatconnection.yaml", "channel: {from: [/repository/full_name]}", "channel: {from: /repository/full_name}")
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "chatconnection.yaml" })
	files[i] = config.File{Name: "chatconnection.yaml", Data: []byte(text)}
	s := newSession(t, files)
	for _, open := range []string{githubConnection, githubBindingID} {
		st := stateOf(t, s, open, "")
		if st.Open.Reads != nil {
			t.Errorf("%s: reads %+v of a connection that does not decode; want none", open, st.Open.Reads)
		}
		_, err := tryout.Inspect(t.Context(), files)
		var ie *tryout.InputError
		if !errors.As(err, &ie) || len(st.Problems) != len(ie.Problems) {
			t.Errorf("%s: problems %+v; want the engine's alone (%v)", open, st.Problems, err)
		}
	}
}

// The form's channel says where the connection takes the channel from: a webhook connection's pointers or value, as its spec writes
// them, or what a channel ID looks like on Slack or Teams, in the broker's own words. With no connection known, nothing.
func TestChannelSource(t *testing.T) {
	slack, _ := v1alpha1.ChatPlatformOf(v1alpha1.ChatConnectionSpec{Platform: v1alpha1.PlatformSlack})
	teams, _ := v1alpha1.ChatPlatformOf(v1alpha1.ChatConnectionSpec{Platform: v1alpha1.PlatformTeams, Teams: &v1alpha1.TeamsConnectionSpec{}})
	for _, tc := range []struct {
		recipe, open string
		want         ChannelSource
	}{
		{"webhook-github", githubBindingID, ChannelSource{From: []string{"/repository/full_name"}}},
		{"webhook-linear", "Binding/acme-webhooks/linear-plans", ChannelSource{From: []string{"/data/team/key", "/data/issue/team/key"}}},
		{"prompt-agent", "Binding/agent-kourier/prompt-chat", ChannelSource{From: []string{}, Shape: slack.Channel.Fix}},
		{"prompt-agent-teams", "Binding/agent-kourier/teams-prompt-chat", ChannelSource{From: []string{}, Shape: teams.Channel.Fix}},
	} {
		t.Run(tc.open, func(t *testing.T) {
			f := stateOf(t, newSession(t, recipeFiles(t, tc.recipe)), tc.open, "").Open.Form
			if f == nil || f.ChannelSource == nil || !reflect.DeepEqual(*f.ChannelSource, tc.want) {
				t.Errorf("channel source %+v; want %+v", f.ChannelSource, tc.want)
			}
		})
	}
	if slack.Channel.Fix == "" || teams.Channel.Fix == "" {
		t.Fatal("the platforms say nothing of a channel ID")
	}

	files := slices.Clone(recipeFiles(t, "webhook-github"))
	text := replace(t, files, "binding.yaml", "connectionRef: {name: github}", "connectionRef: {name: nope}")
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "binding.yaml" })
	files[i] = config.File{Name: "binding.yaml", Data: []byte(text)}
	st := stateOf(t, newSession(t, files), githubBindingID, "")
	if st.Open.Form == nil || st.Open.Form.ChannelSource != nil || st.Open.Reads != nil {
		t.Errorf("a Binding of no connection of the set: form %+v, reads %+v; want neither", st.Open.Form, st.Open.Reads)
	}
	if !strings.Contains(asJSON(t, st.Open.Form), `"channelSource":null`) {
		t.Errorf("form %s; want channelSource null", asJSON(t, st.Open.Form))
	}
}
