package tryout_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// prefixed is files with each name prefixed, so that two directories' files can be one config.
func prefixed(prefix string, files []config.File) []config.File {
	out := make([]config.File, len(files))
	for i, f := range files {
		out[i] = config.File{Name: prefix + f.Name, Data: f.Data}
	}
	return out
}

// Inspect lists a config's Bindings with their connections, the fields of a webhook connection, and the broker's refusal of one.
func TestInspect(t *testing.T) {
	files := append(prefixed("github-", configFiles(t, githubRecipe)), prefixed("sre-", configFiles(t, sreRecipe))...)
	got, err := tryout.Inspect(t.Context(), files)
	if err != nil {
		t.Fatal(err)
	}
	want := &tryout.Inspection{Bindings: []tryout.BindingInfo{
		{Name: "acme-webhooks/github-reviews", Connection: "acme-webhooks/github", Platform: "webhook", Channel: "acme/widgets",
			Fields:  []string{"event", "action", "number", "prNumber", "draft", "repo", "headSHA", "baseSHA", "title", "body", "headRef", "url", "comment"},
			Backend: "acme-webhooks/github-agent", SecretFiles: []string{githubToken}, Rejections: []tryout.Problem{}},
		{Name: "agent-kourier/sre-triage", Connection: "agent-kourier/slack", Platform: "slack", Channel: "CREPLACESRE",
			Backend: "agent-kourier/agents", SecretFiles: []string{"agent-kourier/sre-triage-token/token"}, Rejections: []tryout.Problem{}},
	}, Warnings: []tryout.Problem{
		{Part: tryout.PartConfig, File: "sre-binding.yaml", Document: 1, Path: "spec.chat.channel", Message: placeholderMessage("REPLACE"),
			Reason: tryout.WarningPlaceholder},
		{Part: tryout.PartConfig, File: "sre-binding.yaml", Document: 1, Path: "spec.chat.triggers[0].from.id", Message: placeholderMessage("REPLACE"),
			Reason: tryout.WarningPlaceholder},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Inspect = %+v;\nwant %+v", got, want)
	}

	got, err = tryout.Inspect(t.Context(), configFiles(t, "testdata/my-bindings"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bindings) != 1 || got.Bindings[0].Rejected == nil || got.Bindings[0].Rejected.Reason != "UnsupportedOnPlatform" ||
		got.Bindings[0].Rejected.Path != "spec.chat.triggers[0].match.evnt" {
		t.Errorf("Inspect of a refused Binding = %+v", got)
	}

	if b := got.Bindings[0]; len(b.Rejections) != 1 || !reflect.DeepEqual(b.Rejections[0], *b.Rejected) {
		t.Errorf("rejections of a refused Binding = %+v; want its one, the same as Rejected", b.Rejections)
	}

	_, err = tryout.Inspect(t.Context(), []config.File{{Name: "z.yaml", Data: []byte("kind: Nope\n")}})
	var ie *tryout.InputError
	if !errors.As(err, &ie) || len(ie.Problems) != 1 || ie.Problems[0].File != "z.yaml" {
		t.Errorf("Inspect of a config that does not load = %v; want its problem", err)
	}
}

// A Binding whose references all fail has every rejection, in the order of its fields, and Rejected is the first; a backend and a
// connection the config does not hold are empty.
func TestInspectListsEveryRejection(t *testing.T) {
	files := prefixed("github-", configFiles(t, githubRecipe))
	for i, f := range files {
		if f.Name == "github-binding.yaml" {
			text := strings.Replace(string(f.Data), "backendRef: {name: github-agent}", "backendRef: {name: nope}", 1)
			files[i].Data = []byte(strings.Replace(text, "connectionRef: {name: github}", "connectionRef: {name: gone}", 1))
		}
	}
	got, err := tryout.Inspect(t.Context(), files)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bindings) != 1 {
		t.Fatalf("Inspect = %+v; want one Binding", got)
	}
	b := got.Bindings[0]
	var paths []string
	for _, r := range b.Rejections {
		paths = append(paths, r.Reason+" "+r.Path)
	}
	if want := []string{"BackendNotFound spec.agent.backendRef", "ConnectionNotFound spec.chat.connectionRef"}; !reflect.DeepEqual(paths, want) {
		t.Errorf("rejections = %q; want %q", paths, want)
	}
	if b.Rejected == nil || !reflect.DeepEqual(*b.Rejected, b.Rejections[0]) {
		t.Errorf("Rejected = %+v; want the first rejection", b.Rejected)
	}
	if b.Backend != "" || b.Connection != "" {
		t.Errorf("backend %q, connection %q; want both empty for objects the config does not hold", b.Backend, b.Connection)
	}
}

// A Binding that the broker serves without its report, since a Binding of another namespace holds the report's channel, is one that try
// runs and does not call refused. The report's notes say that its reports would not be posted.
func TestABindingWhoseReportIsWithheldCanBeTried(t *testing.T) {
	files := append(prefixed("github-", configFiles(t, githubRecipe)), prefixed("sre-", configFiles(t, sreRecipe))...)
	edit := func(name, from, to string) {
		i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == name })
		if i < 0 || !strings.Contains(string(files[i].Data), from) {
			t.Fatalf("%s is not there, or has no %q", name, from)
		}
		files[i].Data = []byte(strings.Replace(string(files[i].Data), from, to, 1))
	}
	edit("github-binding.yaml", "    output: none\n", "    output: none\n    report: {connectionRef: {namespace: agent-kourier, name: slack}, channel: CREPLACESRE}\n")
	edit("sre-chatconnection.yaml", "  platform: slack\n", "  platform: slack\n  allowedNamespaces: [acme-webhooks]\n")

	got, err := tryout.Inspect(t.Context(), files)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range got.Bindings {
		if b.Rejected != nil {
			t.Errorf("Inspect calls %s refused: %+v", b.Name, b.Rejected)
		}
	}
	// The withheld report is still one of the Binding's rejections: the broker's reference check finds it.
	if b := got.Bindings[0]; b.Name != "acme-webhooks/github-reviews" || len(b.Rejections) != 1 || b.Rejections[0].Reason != "ChannelConflict" ||
		b.Rejections[0].Path != "spec.chat.report.channel" {
		t.Errorf("rejections of %s = %+v; want the one of its report", b.Name, b.Rejections)
	}
	r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Binding: "acme-webhooks/github-reviews", Input: body(t, "pr.json", eventHeader...)})
	if err != nil || r.Outcome.Word != "matched" {
		t.Fatalf("Run = %+v, %v; want the event matched", r, err)
	}
	const note = "the Binding's reports would not be posted: spec.chat.report.channel: CREPLACESRE on ChatConnection agent-kourier/slack is already bound by Binding agent-kourier/sre-triage"
	if !slices.Contains(r.Notes, note) {
		t.Errorf("notes = %q; want one that says %q", r.Notes, note)
	}
}

// Samples are the built-in samples in their index's order, each with what a picker shows; Sample finds one by name.
func TestSamples(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	index, err := samples.All()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(index) {
		t.Fatalf("%d samples, the index has %d", len(all), len(index))
	}
	for i, s := range all {
		ix := index[i]
		if s.Name != ix.Name || s.Integration != ix.Integration || s.Recipe != ix.Recipe || s.Summary != ix.Summary || s.Event != ix.Event || s.Event == "" ||
			!reflect.DeepEqual(s.Expect, ix.Expect) {
			t.Errorf("sample %d = %+v; the index has %+v", i, s, ix)
		}
		in := s.Input()
		switch ix.Kind {
		case samples.KindMessage:
			if s.Platform != "slack" || s.Case == nil || s.Body != nil || s.Headers != nil || string(in.Case) != string(ix.Data) || in.Body != nil {
				t.Errorf("message sample %s = %+v, input %+v", s.Name, s, in)
			}
		case samples.KindWebhook:
			if s.Platform != "webhook" || s.Case != nil || string(s.Body) != string(ix.Data) || !reflect.DeepEqual(s.Headers, ix.Headers) ||
				string(in.Body) != string(ix.Data) || !reflect.DeepEqual(in.Headers, ix.Headers) || in.Case != nil {
				t.Errorf("webhook sample %s = %+v, input %+v", s.Name, s, in)
			}
		}
		if s.Binding == "" || in.Binding != s.Binding || in.Source != s.Name || !reflect.DeepEqual(*in.Expect, s.Expect) {
			t.Errorf("sample %s: binding %q, input %+v", s.Name, s.Binding, in)
		}
	}

	one, err := tryout.Sample("github/pull_request.opened")
	if err != nil || one.Name != "github/pull_request.opened" {
		t.Errorf("Sample = %+v, %v", one, err)
	}
	// An input is the caller's: changing it changes no other.
	in := one.Input()
	in.Body[0], in.Expect.Outcome = 'x', "unmatched"
	if again := one.Input(); again.Body[0] != '{' || again.Expect.Outcome != "matched" {
		t.Errorf("an input shares its bytes or its expect with the sample")
	}
	// Nor its expect's trigger and fields, nor its headers, in any sample: the expect of a report is the input's. want is read before
	// anything is changed.
	want, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range all {
		in := s.Input()
		if in.Expect.Trigger != nil {
			*in.Expect.Trigger = 99
		}
		for k := range in.Expect.Fields {
			in.Expect.Fields[k] = "changed"
		}
		if in.Expect.Fields != nil {
			in.Expect.Fields["added"] = "x"
		}
		for i := range in.Headers {
			in.Headers[i].Value = "changed"
		}
		if again := s.Input(); !reflect.DeepEqual(*again.Expect, want[i].Expect) || !reflect.DeepEqual(again.Headers, want[i].Headers) {
			t.Errorf("sample %s: a change to one input's expect or headers is in the next: %+v, %+v", s.Name, *again.Expect, again.Headers)
		}
	}
	// Two calls of Samples share nothing either.
	for _, s := range all {
		if s.Expect.Fields != nil {
			s.Expect.Fields["added"] = "x"
		}
		if s.Expect.Trigger != nil {
			*s.Expect.Trigger = 99
		}
	}
	again, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, want) {
		t.Error("a change to one call's samples is in the next call's")
	}
	if _, err := tryout.Sample("github/nope"); !errors.Is(err, samples.ErrNotFound) {
		t.Errorf("Sample of no sample = %v; want samples.ErrNotFound", err)
	}
}

// Inspect names the files of the Secrets the agent check reads for each Binding, as CheckAgent reads them: the token's in the Binding's
// namespace, then each header Secret's in the AgentBackend's, under the key each names; only the token's when the config does not hold
// the backend, and none for a Binding that reads none.
func TestInspectNamesTheSecretFiles(t *testing.T) {
	withHeader := edit(t, configFiles(t, githubRecipe), "agentbackend.yaml", "namespace: acme-webhooks}", "namespace: agents}")
	withHeader = edit(t, withHeader, "agentbackend.yaml", "  dialect: a2a\n",
		"  dialect: a2a\n  allowedNamespaces: [acme-webhooks]\n  headers:\n    - {name: X-Team, valueSecretRef: {name: team-header, key: value}}\n")
	withHeader = edit(t, withHeader, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: github-agent, namespace: agents}")
	noToken := edit(t, configFiles(t, githubRecipe), "binding.yaml", "    tokenSecretRef: {name: github-review-agent-bearer}\n", "")
	noBackend := edit(t, configFiles(t, githubRecipe), "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: elsewhere}")
	for _, tc := range []struct {
		name  string
		files []config.File
		want  []string
	}{
		{"a token and a header", withHeader, []string{githubToken, "agents/team-header/value"}},
		{"no token", noToken, []string{}},
		{"a backend the config does not hold", noBackend, []string{githubToken}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tryout.Inspect(t.Context(), tc.files)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Bindings) != 1 || !reflect.DeepEqual(got.Bindings[0].SecretFiles, tc.want) {
				t.Errorf("Inspect = %+v; want the secret files %q", got.Bindings, tc.want)
			}
		})
	}
}
