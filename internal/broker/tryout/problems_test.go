package tryout_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// A problem's file, document and path are the values the loader gives, not a reading of its text: a message that holds ": " after its
// path keeps all of itself, and a path that holds one (a field named "a: b") keeps all of itself too.
func TestRunPlacesAProblemByItsValues(t *testing.T) {
	files := configFiles(t, githubRecipe)
	for i, f := range files {
		if f.Name == "binding.yaml" {
			text := strings.Replace(string(f.Data), "event: '^pull_request$'", "event: 'a: (', 'a: b': x", 1)
			if text == string(f.Data) {
				t.Fatal("the recipe's Binding no longer matches on event: '^pull_request$'")
			}
			files[i] = config.File{Name: f.Name, Data: []byte(text)}
		}
	}
	got := problems(t, tryout.RunRequest{Config: files, Input: body(t, "pr.json", eventHeader...)})
	at := func(path, message string) tryout.Problem {
		return tryout.Problem{Part: tryout.PartConfig, File: "binding.yaml", Document: 1, Path: path, Message: message}
	}
	want := []tryout.Problem{
		at("spec.chat.triggers[0].match.a: b", `invalid field name "a: b": a lower-case letter, then letters and digits`),
		at("spec.chat.triggers[0].match.event", "invalid regular expression: error parsing regexp: missing closing ): `a: (`"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("problems = %#v;\nwant %#v", got, want)
	}
}

// A problem that names no field has no path, and its message is the whole problem, though it starts with a word and ": ".
func TestRunGivesNoPathToAProblemOfNoField(t *testing.T) {
	files := append(configFiles(t, githubRecipe), config.File{Name: "z.yaml",
		Data: []byte("apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: x, namespace: ns}\nspec: {headers: x}\n")})
	got := problems(t, tryout.RunRequest{Config: files, Input: body(t, "pr.json", eventHeader...)})
	want := []tryout.Problem{{Part: tryout.PartConfig, File: "z.yaml", Document: 1,
		Message: "json: cannot unmarshal string into Go struct field AgentBackendSpec.spec.headers of type []v1alpha1.Header"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("problems = %#v;\nwant %#v", got, want)
	}
	got = problems(t, tryout.RunRequest{Config: configFiles(t, sreRecipe), Input: tryout.Input{Case: []byte("message: [\n")}})
	if len(got) != 1 || got[0].Path != "" || !strings.HasPrefix(got[0].Message, "does not parse as YAML, so it is not read: ") {
		t.Errorf("problems = %+v; want one with no path whose message is the whole parse error", got)
	}
}
