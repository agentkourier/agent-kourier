package authoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// addOf is the add of the offer o with the values its inputs start with, and those of set in place of theirs.
func addOf(t *testing.T, o AddOffer, set map[string]string) Add {
	t.Helper()
	values := map[string]string{"kind": o.Kind, "variant": o.Variant}
	for _, in := range o.Inputs {
		values[in.Name] = in.Value
	}
	for k, v := range set {
		values[k] = v
	}
	data, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	var a Add
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // an input is a field of Add, by its JSON name
	if err := dec.Decode(&a); err != nil {
		t.Fatalf("the inputs of %s %s are not fields of Add: %v", o.Kind, o.Variant, err)
	}
	return a
}

// mustAdd applies the add a to s and returns the State that opens the added object, failing the test when the add is refused, or
// the set then has a problem, or does not hold the new file.
func mustAdd(t *testing.T, s *Session, a Add, what string) *State {
	t.Helper()
	s.mu.Lock()
	revision := s.revision
	s.mu.Unlock()
	c := Change{Add: &a}
	if _, err := s.Apply(t.Context(), revision, c); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	st := stateOf(t, s, c.Opens(""), "")
	if !slices.ContainsFunc(st.Files, func(f FileState) bool { return f.Name == fileName(a.Kind, a.Name) }) {
		t.Fatalf("%s: no file %s after the add", what, fileName(a.Kind, a.Name))
	}
	if st.Blocked || len(st.Problems) > 0 {
		t.Fatalf("%s: the set has problems after the add: %+v\n%s", what, st.Problems, textOf(t, st, fileName(a.Kind, a.Name)))
	}
	if st.Open == nil || st.Open.Object != c.Opens("") {
		t.Fatalf("%s: the State opens %+v, want %s", what, st.Open, c.Opens(""))
	}
	return st
}

// addOffersOf returns the offers of st of kind.
func addOffersOf(st *State, kind string) []AddOffer {
	var out []AddOffer
	for _, o := range st.Add {
		if o.Kind == kind {
			out = append(out, o)
		}
	}
	return out
}

// inputOf returns the input called name of o.
func inputOf(t *testing.T, o AddOffer, name string) AddInput {
	t.Helper()
	i := slices.IndexFunc(o.Inputs, func(in AddInput) bool { return in.Name == name })
	if i < 0 {
		t.Fatalf("%s %s has no input %s: %+v", o.Kind, o.Variant, name, o.Inputs)
	}
	return o.Inputs[i]
}

// Every variant that State.Add offers, added with the values its inputs start with to each recipe and to an empty set, gives a set
// that loads and resolves with no problem: each ChatConnection and AgentBackend in turn, each beside those before it, and then, beside
// all of them and the Bindings added before it, a Binding of each variant on each connection it offers and with each backend it
// offers, which has a form that takes edits. The variants are the production list, so a variant added without a working starting
// text fails here.
func TestAddEveryVariantToEverySet(t *testing.T) {
	sets := map[string][]config.File{"empty": nil}
	for _, r := range recipes.All() {
		sets[r.Name] = r.Files
	}
	for name, files := range sets {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := stateOf(t, newSession(t, files), "", "")
			if len(first.Problems) > 0 {
				t.Fatalf("the set has problems before any add: %+v", first.Problems)
			}
			all := newSession(t, files)
			for _, o := range first.Add {
				if o.Kind == kindBinding {
					continue
				}
				what := o.Kind + " " + o.Variant
				st := mustAdd(t, all, addOf(t, o, nil), what)
				if objectState(t, st, st.Open.Object) != ObjectUnused {
					t.Errorf("%s: the new object is %s, want unused", what, objectState(t, st, st.Open.Object))
				}
			}
			st := stateOf(t, all, "", "")
			bindings := addOffersOf(st, kindBinding)
			if len(bindings) != len(dialects) {
				t.Fatalf("%d Binding offers once there is a backend of each dialect, want %d", len(bindings), len(dialects))
			}
			platforms := map[string]bool{}
			for _, b := range bindings {
				for _, input := range []string{inputConnection, inputBackend} {
					for _, c := range inputOf(t, b, input).Choices {
						o := offer(t, stateOf(t, all, "", ""), kindBinding, b.Variant) // its name is free beside the Bindings added
						set := map[string]string{input: c.Value}
						if o.Variant == string(v1alpha1.DialectKagentV1) {
							set[inputAgentName], set[inputAgentNamespace] = "agent", "agents"
						}
						st := mustAdd(t, all, addOf(t, o, set), "Binding "+o.Variant+" with "+c.Value)
						if st.Open.Form == nil || st.Open.Form.ReadOnly != "" {
							t.Errorf("Binding %s with %s: form %+v, want one that takes edits", o.Variant, c.Value, st.Open.Form)
						}
						if input == inputConnection {
							platforms[objectOf(t, st, c.Value).Platform] = true
						}
					}
				}
			}
			for _, p := range bindingPlatforms {
				if !platforms[p] {
					t.Errorf("no Binding was added on a %s connection", p)
				}
			}
		})
	}
}

// objectOf returns the first object of st whose ID is id.
func objectOf(t *testing.T, st *State, id string) ObjectState {
	t.Helper()
	i := slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.ID == id })
	if i < 0 {
		t.Fatalf("no object %s in %+v", id, st.Objects)
	}
	return st.Objects[i]
}

// objectState returns the state of the object of st whose ID is id.
func objectState(t *testing.T, st *State, id string) string {
	t.Helper()
	return objectOf(t, st, id).State
}

// What State.Add offers: a ChatConnection of each variant and a backend of each dialect, named with a name the set does not have, in
// the namespace the set already uses, else default; a Binding of a dialect only once there are a connection and a backend of it to
// choose, with those as its choices.
func TestAddOffers(t *testing.T) {
	empty := stateOf(t, newSession(t, nil), "", "")
	var variants []string
	for _, o := range empty.Add {
		variants = append(variants, o.Kind+"/"+o.Variant)
		if inputOf(t, o, inputNamespace).Value != "default" {
			t.Errorf("%s %s: namespace %q on an empty set, want default", o.Kind, o.Variant, inputOf(t, o, inputNamespace).Value)
		}
	}
	want := []string{"ChatConnection/slack", "ChatConnection/teams"}
	for _, r := range recipes.All() {
		if strings.HasPrefix(r.Name, "webhook-") {
			want = append(want, "ChatConnection/"+r.Name)
		}
	}
	want = append(want, "ChatConnection/webhook", "AgentBackend/a2a", "AgentBackend/kagent-v1")
	if !slices.Equal(variants, want) || len(want) != 9 {
		t.Errorf("the offers of an empty set are %q, want %q", variants, want)
	}

	st := stateOf(t, newSession(t, recipeFiles(t, "webhook-github")), "", "")
	github := st.Add[slices.IndexFunc(st.Add, func(o AddOffer) bool { return o.Variant == "webhook-github" })]
	if inputOf(t, github, inputName).Value != "github-2" || inputOf(t, github, inputNamespace).Value != "acme-webhooks" {
		t.Errorf("the GitHub connection is offered as %+v, want the name github-2 in acme-webhooks", github.Inputs)
	}
	bindings := addOffersOf(st, kindBinding)
	if len(bindings) != 1 || bindings[0].Variant != "a2a" {
		t.Fatalf("the Binding offers of webhook-github are %+v, want one, on its a2a backend", bindings)
	}
	b := bindings[0]
	var names []string
	for _, in := range b.Inputs {
		names = append(names, in.Name)
	}
	if !slices.Equal(names, []string{"name", "connection", "backend", "channel"}) {
		t.Errorf("a Binding on an a2a backend takes %q", names)
	}
	if conn := inputOf(t, b, inputConnection); conn.Value != githubConnection || len(conn.Choices) != 1 ||
		conn.Choices[0] != (AddChoice{Value: githubConnection, Label: "acme-webhooks/github (webhook)", Name: "github"}) {
		t.Errorf("the connection input is %+v", conn)
	}
	if be := inputOf(t, b, inputBackend); be.Value != "AgentBackend/acme-webhooks/github-agent" || len(be.Choices) != 1 ||
		be.Choices[0].Name != "" {
		t.Errorf("the backend input is %+v", be)
	}
	if inputOf(t, b, inputName).Value != "github" {
		t.Errorf("a Binding is offered the name %q, want its connection's, github", inputOf(t, b, inputName).Value)
	}

	sre := stateOf(t, newSession(t, recipeFiles(t, "sre-triage")), "", "")
	k := addOffersOf(sre, kindBinding)
	if len(k) != 1 || k[0].Variant != "kagent-v1" {
		t.Fatalf("the Binding offers of sre-triage are %+v, want one on its kagent-v1 backend", k)
	}
	inputOf(t, k[0], inputAgentName)
	inputOf(t, k[0], inputAgentNamespace)

	// A set that does not load still offers what its files hold.
	broken := append(recipeFiles(t, "webhook-github"), config.File{Name: "broken.yaml", Data: []byte("kind: [\n")})
	if st := stateOf(t, newSession(t, broken), "", ""); !st.Blocked || len(addOffersOf(st, kindBinding)) != 1 {
		t.Errorf("a set that does not load: blocked %v, Binding offers %+v", st.Blocked, addOffersOf(st, kindBinding))
	}
}

// A Binding is offered its connection's name, made free as any added name is (freeName): with the defaults its file is
// binding-<connection>.yaml, and the next on the connection is <connection>-2. Each connection the offer can name gives, as its
// choice's Name, the name the Binding is offered with that connection chosen; the name input starts with the first's.
func TestABindingIsNamedAfterItsConnection(t *testing.T) {
	s := newSession(t, nil)
	for _, v := range []struct{ kind, variant string }{
		{kindChatConnection, "webhook-github"}, {kindChatConnection, variantSlack}, {kindAgentBackend, "a2a"},
	} {
		mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), v.kind, v.variant), nil), v.kind+" "+v.variant)
	}
	github, slack := "ChatConnection/default/github", "ChatConnection/default/slack"
	for _, step := range []struct {
		connection string // the connection chosen
		names      []string
		name, file string
		opens      string
	}{
		{github, []string{"github", "slack"}, "github", "binding-github.yaml", "Binding/default/github"},
		{github, []string{"github-2", "slack"}, "github-2", "binding-github-2.yaml", "Binding/default/github-2"},
		{slack, []string{"github-3", "slack"}, "slack", "binding-slack.yaml", "Binding/default/slack"},
	} {
		o := offer(t, stateOf(t, s, "", ""), kindBinding, "a2a")
		conn := inputOf(t, o, inputConnection)
		var names []string
		for _, c := range conn.Choices {
			names = append(names, c.Name)
		}
		if conn.Choices[0].Value != github || !slices.Equal(names, step.names) {
			t.Fatalf("the connections are offered as %+v, want github then slack, named %q", conn.Choices, step.names)
		}
		if got := inputOf(t, o, inputName).Value; got != step.names[0] {
			t.Errorf("the name input starts with %q, want the first connection's, %q", got, step.names[0])
		}
		i := slices.IndexFunc(conn.Choices, func(c AddChoice) bool { return c.Value == step.connection })
		a := addOf(t, o, map[string]string{inputConnection: step.connection, inputName: conn.Choices[i].Name})
		st := mustAdd(t, s, a, "a Binding on "+step.connection)
		if a.Name != step.name || fileName(a.Kind, a.Name) != step.file || st.Open.Object != step.opens {
			t.Errorf("the Binding on %s is %s in %s, open %s; want %s in %s", step.connection, a.Name, fileName(a.Kind, a.Name),
				st.Open.Object, step.name, step.file)
		}
	}
}

// A Binding's default name is free of every file and Binding of the set, as freeName makes any added name free: a file of the name,
// in any case, or a Binding of it in any namespace, takes the connection's name, and the Binding is offered the next. A connection
// whose name makes no Binding name the add takes (the API's check of it, or a file name past MaxFileNameBytes) gives the starter's
// name, binding.
func TestABindingsDefaultNameIsFree(t *testing.T) {
	long := func(n int) string { // labels of 60 bytes, as the API's check takes them
		b := bytes.Repeat([]byte("a"), n)
		for i := 60; i < n-1; i += 61 {
			b[i] = '.'
		}
		return string(b)
	}
	// renamed is the webhook-github recipe with its connection called name, in its file and in its Binding's connectionRef.
	renamed := func(name string) []config.File {
		var out []config.File
		for _, f := range recipeFiles(t, "webhook-github") {
			data := bytes.Replace(f.Data, []byte("{name: github, namespace: acme-webhooks}"), []byte("{name: "+name+", namespace: acme-webhooks}"), 1)
			data = bytes.Replace(data, []byte("connectionRef: {name: github}"), []byte("connectionRef: {name: "+name+"}"), 1)
			out = append(out, config.File{Name: f.Name, Data: data})
		}
		return out
	}
	other := "apiVersion: agentkourier.dev/v1alpha1\nkind: Binding\nmetadata: {name: github, namespace: elsewhere}\n"
	for _, tc := range []struct {
		name  string
		files []config.File
		want  string
	}{
		{"free", recipeFiles(t, "webhook-github"), "github"},
		{"a file of the name, in another case", append(recipeFiles(t, "webhook-github"),
			config.File{Name: "Binding-GitHub.yaml", Data: []byte("# taken\n")}), "github-2"},
		{"a Binding of the name in another namespace", append(recipeFiles(t, "webhook-github"),
			config.File{Name: "other.yaml", Data: []byte(other)}), "github-2"},
		{"the longest name whose file fits", renamed(long(242)), long(242)},
		{"a name whose file is a byte too long", renamed(long(243)), "binding"},
		{"a name the API refuses", renamed("Not_A_Name"), "binding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := stateOf(t, newSession(t, tc.files), "", "")
			bindings := addOffersOf(st, kindBinding)
			if len(bindings) != 1 {
				t.Fatalf("Binding offers %+v, want one", bindings)
			}
			conn := inputOf(t, bindings[0], inputConnection)
			if got := inputOf(t, bindings[0], inputName).Value; got != tc.want || len(conn.Choices) != 1 || conn.Choices[0].Name != tc.want {
				t.Errorf("a Binding is offered the name %q, its connection's choice %+v; want %q", got, conn.Choices, tc.want)
			}
		})
	}
}

// From an empty set, the connection of a webhook recipe, a backend and a Binding on a channel of the recipe's make a set whose Binding
// runs each sample of that integration: every webhook recipe. None of the samples carries an expect for this Binding (theirs are for
// the recipe's), so the test asserts that each sample runs to an outcome with no problem in the request, and that one of them reaches
// the Binding's trigger and starts a turn. The channel is the one the recipe's own Binding takes, which its samples carry.
func TestAddFromAnEmptySetRunsEachWebhookRecipesSamples(t *testing.T) {
	n := 0
	for _, r := range recipes.All() {
		if !strings.HasPrefix(r.Name, webhookRecipes) {
			continue
		}
		n++
		t.Run(r.Name, func(t *testing.T) {
			t.Parallel()
			set, err := config.LoadFiles(t.Context(), r.Files)
			if err != nil || len(set.Bindings) == 0 || set.Bindings[0].Spec.Chat.Channel == "" {
				t.Fatalf("the recipe's Bindings: %v", err)
			}
			channel := set.Bindings[0].Spec.Chat.Channel
			s := newSession(t, nil)
			mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindChatConnection, r.Name), nil), "the connection")
			mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindAgentBackend, "a2a"), nil), "the backend")
			st := mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindBinding, "a2a"), map[string]string{inputChannel: channel}), "the Binding")
			id := st.Open.Object
			prefix := strings.TrimPrefix(r.Name, webhookRecipes) + "/"
			ran, started := 0, 0
			for _, e := range st.Open.Events {
				if !strings.HasPrefix(e.Name, prefix) {
					continue
				}
				ran++
				ev := eventOf(t, stateOf(t, s, id, e.Name), e.Name)
				if !ev.Ran || ev.Report == nil || len(ev.Report.Problems) > 0 || ev.Report.Outcome == nil {
					t.Errorf("%s: ran %v, report %+v; want an outcome", e.Name, ev.Ran, ev.Report)
					continue
				}
				if ev.Report.FirstTurn != nil {
					started++
				}
			}
			if ran == 0 || started == 0 {
				t.Errorf("%d samples of %s ran, %d started a turn of the new Binding on %s", ran, prefix, started, channel)
			}
		})
	}
	if n < 4 {
		t.Errorf("%d webhook recipes", n)
	}
}

// A refused add leaves the set as it was: its revision, its files and its State, byte for byte. Its error names the input it is
// about (RefusedInput), for the page to give it the focus, and echoes no value that is the person's choice of an object or a variant.
func TestARefusedAddChangesNothing(t *testing.T) {
	github := recipeFiles(t, "webhook-github")
	clash := append(slices.Clone(github), config.File{Name: "chatconnection-other.yaml", Data: []byte("# not an object\n")})
	caseClash := append(slices.Clone(github), config.File{Name: "ChatConnection-Other.yaml", Data: []byte("# not an object\n")})
	full := make([]config.File, tryout.MaxConfigFiles)
	for i := range full {
		full[i] = config.File{Name: fmt.Sprintf("f%03d.yaml", i), Data: []byte("# x\n")}
	}
	big := []config.File{{Name: "big.yaml", Data: append([]byte("#"), append(bytes.Repeat([]byte("x"), tryout.MaxConfigBytes-200), '\n')...)}}
	// A name the API takes (at most 253 bytes, labels of letters and digits) whose file name is past MaxFileNameBytes.
	long := strings.Repeat(strings.Repeat("a", 60)+".", 3) + strings.Repeat("b", 60)
	if checkIdentity(kindChatConnection, long, "acme-webhooks") != nil || len(fileName(kindChatConnection, long)) <= MaxFileNameBytes {
		t.Fatalf("the long name is %d bytes and its file name %d", len(long), len(fileName(kindChatConnection, long)))
	}
	conn := Add{Kind: kindChatConnection, Variant: "webhook-github", Name: "other", Namespace: "acme-webhooks"}
	binding := Add{Kind: kindBinding, Variant: "a2a", Name: "other", Connection: githubConnection, Backend: "AgentBackend/acme-webhooks/github-agent"}
	with := func(a Add, f func(*Add)) Change {
		f(&a)
		return Change{Add: &a}
	}
	same := func(*Add) {}
	edit := &EditChange{Object: githubBindingID, Edit: Edit{Op: SetScalar, Path: "spec.chat.channel", Value: "x"}}
	for _, tc := range []struct {
		name  string
		files []config.File
		c     Change
		want  string
		input string
	}{
		{"a name the set has", github, with(conn, func(a *Add) { a.Name = "github" }), "the set has a ChatConnection acme-webhooks/github already", inputName},
		{"a file name the set has", clash, with(conn, same), "the set has a file chatconnection-other.yaml already", inputName},
		{"a file name the set has in another case", caseClash, with(conn, same), "the set has a file ChatConnection-Other.yaml already", inputName},
		{"a file name past the bound", github, with(conn, func(a *Add) { a.Name = long }),
			"the file of the new object would have a name of 263 bytes, and a file name has at most 255", inputName},
		{"a name the API refuses", github, with(conn, func(a *Add) { a.Name = "Other_One" }), `metadata.name: invalid name "Other_One"`, inputName},
		{"no name", github, with(conn, func(a *Add) { a.Name = "" }), "metadata.name: required", inputName},
		{"a name past the API's bound", github, with(conn, func(a *Add) { a.Name = strings.Repeat("A", 5000) }), "metadata.name: a name has at most 253 bytes", inputName},
		{"a namespace past the API's bound", github, with(conn, func(a *Add) { a.Namespace = strings.Repeat("A", 5000) }),
			"metadata.namespace: a namespace has at most 63 bytes", inputNamespace},
		{"a namespace the API refuses", github, with(conn, func(a *Add) { a.Namespace = "a.b" }), `metadata.namespace: invalid namespace "a.b"`, inputNamespace},
		{"a kind that is not added", github, with(conn, func(a *Add) { a.Kind = "Secret" }), "there is no such kind to add: ChatConnection, AgentBackend and Binding are", ""},
		{"a variant there is not", github, with(conn, func(a *Add) { a.Variant = "irc" }), "there is no ChatConnection of that variant to add", ""},
		{"an input the variant does not take", github, with(conn, func(a *Add) { a.Channel = "x" }), "takes a name and a namespace alone", ""},
		{"a Binding's connection not in the set", github, with(binding, func(a *Add) { a.Connection = "ChatConnection/acme-webhooks/none" }),
			"the set has no ChatConnection of the ID given", inputConnection},
		{"a Binding's backend not in the set", github, with(binding, func(a *Add) { a.Backend = "AgentBackend/acme-webhooks/none" }),
			"the set has no AgentBackend of the ID given", inputBackend},
		{"a backend named as a connection", github, with(binding, func(a *Add) { a.Connection = a.Backend }), "the set has no ChatConnection", inputConnection},
		{"a Binding of another dialect than its backend", github, with(binding, func(a *Add) { a.Variant = "kagent-v1"; a.AgentName, a.AgentNamespace = "a", "b" }),
			`has the dialect "a2a", not kagent-v1`, inputBackend},
		{"a Binding of a variant there is not", github, with(binding, func(a *Add) { a.Variant = strings.Repeat("v", 5000) }),
			"there is no Binding of that variant to add", ""},
		{"a Binding given a namespace", github, with(binding, func(a *Add) { a.Namespace = "other" }), "takes its ChatConnection's namespace", ""},
		{"a Binding on an a2a backend given an agent", github, with(binding, func(a *Add) { a.AgentName = "x" }), "is given no agent", ""},
		{"a Binding with a name the set has", github, with(binding, func(a *Add) { a.Name = "github-reviews" }), "the set has a Binding acme-webhooks/github-reviews already", inputName},
		{"a channel that cannot be written", github, with(binding, func(a *Add) { a.Channel = "a\x00b" }), "spec.chat.channel cannot be written in the Binding", inputChannel},
		{"one file past the engine's bound", full, Change{Add: &Add{Kind: kindAgentBackend, Variant: "a2a", Name: "x", Namespace: "y"}}, "the most a config may have is 256", ""},
		{"bytes past the engine's bound", big, Change{Add: &Add{Kind: kindAgentBackend, Variant: "a2a", Name: "x", Namespace: "y"}}, "the most a config may hold is 16 MiB", ""},
		{"an add and an edit", github, Change{Add: &conn, Edit: edit}, "a change makes exactly one change", ""},
		{"an add and a file's text", github, Change{Add: &conn, ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: "# x\n"}}, "a change makes exactly one change", ""},
		{"an add and a recipe", nil, Change{Add: &conn, UseRecipe: "webhook-github"}, "a change makes exactly one change", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, tc.files)
			before, err := json.Marshal(stateOf(t, s, "", ""))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Apply(t.Context(), 1, tc.c)
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Apply = %v; want ErrRefused saying %q", err, tc.want)
			}
			if err != nil && len(err.Error()) > 400 {
				t.Errorf("the refusal is %d bytes long", len(err.Error()))
			}
			if got := RefusedInput(err); got != tc.input {
				t.Errorf("RefusedInput = %q, want %q", got, tc.input)
			}
			after, err := json.Marshal(stateOf(t, s, "", ""))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Error("a refused add changed the State")
			}
		})
	}
	// A kagent-v1 Binding needs its agent: the input left empty is the one the refusal is about.
	s := newSession(t, recipeFiles(t, "sre-triage"))
	for _, tc := range []struct{ name, namespace, input string }{{"", "b", inputAgentName}, {"a", "", inputAgentNamespace}} {
		a := Add{Kind: kindBinding, Variant: "kagent-v1", Name: "x", Connection: "ChatConnection/agent-kourier/slack", Backend: "AgentBackend/agent-kourier/agents",
			AgentName: tc.name, AgentNamespace: tc.namespace}
		_, err := s.Apply(t.Context(), 1, Change{Add: &a})
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "its name and its namespace are required") || RefusedInput(err) != tc.input {
			t.Errorf("a kagent-v1 Binding with the agent %q/%q: %v, input %q", tc.namespace, tc.name, err, RefusedInput(err))
		}
	}
	if RefusedInput(errors.New("x")) != "" || RefusedInput(nil) != "" {
		t.Error("RefusedInput names an input for an error that is no add's")
	}
}

// Bindings added one after another on one connection, each with the values its offer starts with, make a set with no problem: each
// is given a placeholder channel that no Binding on the connection holds yet, in the platform's shape, which the offer's hint says.
// Each added Binding has a form that takes edits, and an edit of it applies. Every platform a Binding is added on, with a backend of
// each dialect.
func TestAddBindingsWithTheDefaults(t *testing.T) {
	for _, p := range bindingPlatforms {
		for _, d := range dialects {
			t.Run(p+"/"+string(d), func(t *testing.T) {
				t.Parallel()
				s := newSession(t, nil)
				st := stateOf(t, s, "", "")
				variant := p
				if p == v1alpha1.PlatformWebhook {
					variant = variantWebhook
				}
				conn := mustAdd(t, s, addOf(t, offer(t, st, kindChatConnection, variant), nil), "the connection").Open.Object
				mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindAgentBackend, string(d)), nil), "the backend")
				var channels []string
				var id string
				for i := range 3 {
					o := offer(t, stateOf(t, s, "", ""), kindBinding, string(d))
					set := map[string]string{inputConnection: conn}
					if d == v1alpha1.DialectKagentV1 {
						set[inputAgentName], set[inputAgentNamespace] = "agent", "agents"
					}
					st := mustAdd(t, s, addOf(t, o, set), fmt.Sprintf("Binding %d", i+1))
					id = st.Open.Object
					if st.Open.Form == nil || st.Open.Form.ReadOnly != "" {
						t.Fatalf("Binding %d: form %+v, want one that takes edits", i+1, st.Open.Form)
					}
					channels = append(channels, st.Open.Form.Channel.Text)
				}
				want := map[string][]string{
					v1alpha1.PlatformSlack:   {"CREPLACEME", "CREPLACEME2", "CREPLACEME3"},
					v1alpha1.PlatformTeams:   {"19:REPLACE-ME@thread.tacv2", "19:REPLACE-ME-2@thread.tacv2", "19:REPLACE-ME-3@thread.tacv2"},
					v1alpha1.PlatformWebhook: {"REPLACE-ME", "REPLACE-ME-2", "REPLACE-ME-3"},
				}[p]
				if !slices.Equal(channels, want) {
					t.Errorf("the channels are %q, want %q", channels, want)
				}
				st = stateOf(t, s, id, "")
				channel := map[string]string{
					v1alpha1.PlatformSlack: "C0123ABCD", v1alpha1.PlatformTeams: "19:abc@thread.tacv2", v1alpha1.PlatformWebhook: "acme/widgets",
				}[p]
				if _, err := s.Apply(t.Context(), st.Revision, editOf(id, Edit{Op: SetScalar, Path: "spec.chat.channel", Value: channel})); err != nil {
					t.Fatalf("an edit of an added Binding: %v", err)
				}
				if st := stateOf(t, s, id, ""); st.Open.Form == nil || st.Open.Form.Channel.Text != channel || len(st.Problems) > 0 {
					t.Errorf("after the edit: form %+v, problems %+v", st.Open.Form, st.Problems)
				}
			})
		}
	}
}

// offer returns the offer of st of kind and variant.
func offer(t *testing.T, st *State, kind, variant string) AddOffer {
	t.Helper()
	i := slices.IndexFunc(st.Add, func(o AddOffer) bool { return o.Kind == kind && o.Variant == variant })
	if i < 0 {
		t.Fatalf("no offer of %s %s in %+v", kind, variant, st.Add)
	}
	return st.Add[i]
}

// An added object is a file of its own, "<kind>-<name>.yaml", that holds the starting text with only its values changed. A Binding
// takes its connection's namespace, and names a backend of another namespace with that namespace; on a kagent-v1 backend it names
// the agent it is given.
func TestAddedText(t *testing.T) {
	s := newSession(t, recipeFiles(t, "sre-triage"))
	st := mustAdd(t, s, Add{Kind: kindAgentBackend, Variant: "kagent-v1", Name: "kagent", Namespace: "other"}, "a backend in another namespace")
	text := textOf(t, st, "agentbackend-kagent.yaml")
	starter, err := starters.ReadFile("starters/agentbackend-kagent-v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(string(starter), "namespace: default}", "namespace: other}", 1); text != want {
		t.Errorf("the backend's text:\n%s\nwant:\n%s", text, want)
	}

	// The backend allows no other namespace, which the broker's check says, at the backendRef that names it.
	a := Add{Kind: kindBinding, Variant: "kagent-v1", Name: "triage", Connection: "ChatConnection/agent-kourier/slack",
		Backend: "AgentBackend/other/kagent", Channel: "C0123ABCD", AgentName: "k8s-agent", AgentNamespace: "kagent"}
	c := Change{Add: &a}
	if _, err := s.Apply(t.Context(), st.Revision, c); err != nil {
		t.Fatal(err)
	}
	st = stateOf(t, s, c.Opens(""), "")
	if st.Open == nil || st.Open.Object != "Binding/agent-kourier/triage" {
		t.Fatalf("open %+v", st.Open)
	}
	if len(st.Problems) != 1 || st.Problems[0].Path != "spec.agent.backendRef" || st.Problems[0].File != "binding-triage.yaml" {
		t.Errorf("problems %+v, want the backend's refusal of the namespace", st.Problems)
	}
	got := textOf(t, st, "binding-triage.yaml")
	for _, line := range []string{
		"metadata: {name: triage, namespace: agent-kourier}",
		"    backendRef: {name: kagent, namespace: other}",
		"    name: k8s-agent ",
		"    namespace: kagent ",
		"    connectionRef: {name: slack}",
		"    channel: C0123ABCD",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("the Binding has no line %q:\n%s", line, got)
		}
	}
}

// Every starting text, named, is an object that passes Validate on its own, and the texts the binary carries hold no value that looks
// like a secret. A text from a recipe keeps every one of its comments once it is named: the edit proves it keeps them, and this shows
// it for one.
func TestStartingTexts(t *testing.T) {
	all, err := starts()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bindingPlatforms {
		s, err := bindingStart(p)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, s)
	}
	for _, s := range all {
		text := s.text
		for _, e := range []Edit{{Op: SetScalar, Path: "metadata.name", Value: "renamed"}, {Op: SetScalar, Path: "metadata.namespace", Value: "elsewhere"}} {
			e.Document = 1
			if text, err = e.Apply(text); err != nil {
				t.Fatalf("%s %s: %v", s.kind, s.variant, err)
			}
		}
		set, err := config.LoadFiles(context.Background(), []config.File{{Name: "x.yaml", Data: text}})
		if err != nil {
			t.Errorf("%s %s does not load on its own: %v", s.kind, s.variant, err)
			continue
		}
		if n := len(set.Bindings) + len(set.ChatConnections) + len(set.AgentBackends); n != 1 {
			t.Errorf("%s %s is %d objects", s.kind, s.variant, n)
		}
	}

	secretish := regexp.MustCompile(`xox[a-z]-|xapp-|-----BEGIN|(?i)\b(password|passwd|apikey|api_key)\s*:`)
	mixed := regexp.MustCompile(`[A-Za-z0-9+/_=]{16,}`)
	entries, err := starters.ReadDir("starters")
	if err != nil || len(entries) == 0 {
		t.Fatalf("starters: %v, %d files", err, len(entries))
	}
	for _, e := range entries {
		data, err := starters.ReadFile("starters/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if m := secretish.Find(data); m != nil {
			t.Errorf("%s holds %q", e.Name(), m)
		}
		for _, w := range mixed.FindAll(data, -1) {
			if bytes.ContainsAny(w, "0123456789") && bytes.ContainsFunc(w, func(r rune) bool { return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' }) {
				t.Errorf("%s holds %q, which looks like a key", e.Name(), w)
			}
		}
	}

}

// A ChatConnection added from a recipe keeps the recipe's text with only its name and namespace set: under the recipe's own name and
// namespace, the text is the recipe's file; under any other, the file starts with one comment line that says whose name and namespace
// its comments were written for, and every comment of the recipe follows it. Every recipe-derived start.
func TestARecipeConnectionSaysWhomItsCommentsAreFor(t *testing.T) {
	all, err := starts()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, st := range all {
		if st.recipe == "" {
			continue
		}
		n++
		r, ok := recipes.Lookup(st.recipe)
		if !ok {
			t.Fatalf("no recipe %s", st.recipe)
		}
		f := r.Files[slices.IndexFunc(r.Files, func(f config.File) bool { return bytes.Equal(f.Data, st.text) })]
		o := Objects([]config.File{f})[0]

		s := newSession(t, nil)
		same := mustAdd(t, s, Add{Kind: kindChatConnection, Variant: st.variant, Name: o.Name, Namespace: o.Namespace}, st.variant+" as in its recipe")
		if got := textOf(t, same, fileName(kindChatConnection, o.Name)); got != string(f.Data) {
			t.Errorf("%s under the recipe's name and namespace:\n%s\nwant the recipe's file:\n%s", st.variant, got, f.Data)
		}

		s = newSession(t, nil)
		other := mustAdd(t, s, Add{Kind: kindChatConnection, Variant: st.variant, Name: "renamed", Namespace: "elsewhere"}, st.variant+" renamed")
		got := textOf(t, other, "chatconnection-renamed.yaml")
		want := f.Data
		for _, e := range []Edit{{Op: SetScalar, Path: "metadata.name", Value: "renamed"}, {Op: SetScalar, Path: "metadata.namespace", Value: "elsewhere"}} {
			e.Document = o.Document
			if want, err = e.Apply(want); err != nil {
				t.Fatal(err)
			}
		}
		head := "# This file is the ChatConnection of the recipe " + r.Name + ": its comments are written for its name and namespace there, " +
			o.Namespace + "/" + o.Name + ".\n"
		if got != head+string(want) {
			t.Errorf("%s renamed:\n%s\nwant:\n%s%s", st.variant, got, head, want)
		}
		if c := comments(t, want); !slices.Equal(c, comments(t, f.Data)) || len(c) == 0 {
			t.Errorf("%s renamed: the comments are %q, want the recipe's", st.variant, c)
		}
	}
	if n < 6 {
		t.Errorf("%d starts from a recipe", n)
	}
}

// Opens names the object an add adds, and leaves open as it is for any other change.
func TestOpens(t *testing.T) {
	for _, tc := range []struct {
		c    Change
		want string
	}{
		{Change{UseRecipe: "webhook-github"}, "x"},
		{Change{ReplaceFile: &ReplaceFile{Name: "a.yaml"}}, "x"},
		{Change{Add: &Add{Kind: kindChatConnection, Name: "github", Namespace: "acme"}}, "ChatConnection/acme/github"},
		{Change{Add: &Add{Kind: kindBinding, Name: "reviews", Connection: "ChatConnection/acme/github"}}, "Binding/acme/reviews"},
	} {
		if got := tc.c.Opens("x"); got != tc.want {
			t.Errorf("Opens(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}

// The longest name an add takes is the one whose file name is MaxFileNameBytes long: shorter by the length of "<kind>-" and ".yaml",
// as the limits page says. One byte more is refused, about the name, with the set unchanged.
func TestTheLongestNameAnAddTakes(t *testing.T) {
	long := func(n int) string {
		b := bytes.Repeat([]byte("a"), n)
		for i := 60; i < n-1; i += 61 {
			b[i] = '.' // labels of 60 bytes, as the API's check takes them
		}
		return string(b)
	}
	for _, tc := range []struct {
		kind string
		max  int
		add  func(name string) Add
	}{
		{kindChatConnection, 235, func(n string) Add {
			return Add{Kind: kindChatConnection, Variant: "webhook", Name: n, Namespace: "acme-webhooks"}
		}},
		{kindAgentBackend, 237, func(n string) Add {
			return Add{Kind: kindAgentBackend, Variant: "a2a", Name: n, Namespace: "acme-webhooks"}
		}},
		{kindBinding, 242, func(n string) Add {
			return Add{Kind: kindBinding, Variant: "a2a", Name: n, Connection: githubConnection, Backend: "AgentBackend/acme-webhooks/github-agent"}
		}},
	} {
		s := newSession(t, recipeFiles(t, "webhook-github"))
		st := mustAdd(t, s, tc.add(long(tc.max)), tc.kind+" with the longest name")
		if n := len(fileName(tc.kind, long(tc.max))); n != MaxFileNameBytes {
			t.Errorf("%s: a file name of %d bytes", tc.kind, n)
		}
		a := tc.add(long(tc.max + 1))
		if _, err := s.Apply(t.Context(), st.Revision, Change{Add: &a}); !errors.Is(err, ErrRefused) || RefusedInput(err) != inputName {
			t.Errorf("%s with a name one byte longer: %v, input %q", tc.kind, err, RefusedInput(err))
		}
	}
}
