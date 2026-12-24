package authoring

import (
	"slices"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// An empty start with a webhook-github connection, an a2a backend and a Binding added as the add form starts them loads with no problem
// and with the engine's warnings: the backend's url and the Binding's channel are placeholders, each with the value that holds it, and
// the Binding's trigger has no match. Each is placed as a problem is, at the line of its path (a match that is not there marks its
// trigger), with the engine's reason, and given its object, which counts it and how many of its own are placeholders; the counts give
// their number, and how many are placeholders. The objects with none count none.
func TestWarningsOfAHalfBuiltSet(t *testing.T) {
	s := newSession(t, nil)
	mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindChatConnection, "webhook-github"), nil), "the connection")
	mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindAgentBackend, "a2a"), nil), "the backend")
	st := mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindBinding, "a2a"), nil), "the Binding")
	binding := st.Open.Object
	backend := st.Objects[slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.Kind == kindAgentBackend })]
	bindingObject := st.Objects[slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.ID == binding })]
	backendText, bindingText := textOf(t, st, backend.File), textOf(t, st, bindingObject.File)

	type at struct {
		object, file, path, reason, value string
		line                              int
	}
	var got []at
	for _, w := range st.Warnings {
		got = append(got, at{w.Object, w.File, w.Path, w.Reason, w.Value, w.Line})
		if w.Part != "config" || w.Document != 1 || w.Message == "" {
			t.Errorf("warning %+v: want one of the config, in its file's first document, with a message", w)
		}
	}
	want := []at{
		{backend.ID, backend.File, "spec.url", tryout.WarningPlaceholder, "http://REPLACE-ME.agents.svc.cluster.local:8080", lineHolding(t, backendText, "  url: ")},
		{binding, bindingObject.File, "spec.chat.channel", tryout.WarningPlaceholder, "REPLACE-ME", lineHolding(t, bindingText, "    channel: ")},
		{binding, bindingObject.File, "spec.chat.triggers[0].match", tryout.WarningCatchAll, "", lineHolding(t, bindingText, "- type: webhookEvent")},
	}
	if !slices.Equal(got, want) {
		t.Errorf("warnings at %+v;\nwant %+v", got, want)
	}
	if st.Blocked || len(st.Problems) != 0 || st.Counts.Problems != 0 || st.Counts.Warnings != 3 || st.Counts.Placeholders != 2 {
		t.Errorf("counts %+v, problems %+v; want no problem and 3 warnings, 2 of them placeholders", st.Counts, st.Problems)
	}
	for _, o := range st.Objects {
		want := map[string]int{backend.ID: 1, binding: 2}[o.ID]
		placeholders := map[string]int{backend.ID: 1, binding: 1}[o.ID]
		if o.Warnings != want || o.Placeholders != placeholders || o.Problems != 0 || o.State != ObjectOK {
			t.Errorf("%s: %d warnings, %d of them placeholders, %d problems, state %s; want %d warnings, %d placeholders, none and %s",
				o.ID, o.Warnings, o.Placeholders, o.Problems, o.State, want, placeholders, ObjectOK)
		}
	}
	for _, e := range st.Open.Events {
		if e.Ran && !slices.Equal(e.Report.Warnings, st.Open.Events[0].Report.Warnings) {
			t.Errorf("%s: its report's warnings differ from the others'", e.Name)
		}
	}
}

// A set with no warning has [] and counts none; a set that does not load has none either, since only a set that loads is read for
// them, and its problems say why.
func TestNoWarnings(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	st := stateOf(t, newSession(t, files), githubBindingID, "")
	if st.Warnings == nil || len(st.Warnings) != 0 || st.Counts.Warnings != 0 || st.Counts.Placeholders != 0 {
		t.Errorf("warnings %#v, counts %+v; want [] and none", st.Warnings, st.Counts)
	}
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "agentbackend.yaml" })
	files[i].Data = []byte(replace(t, files, "agentbackend.yaml", "url: http://", "url: http://REPLACE-ME."))
	if st := stateOf(t, newSession(t, files), githubBindingID, ""); len(st.Warnings) != 1 || st.Counts.Warnings != 1 || st.Counts.Placeholders != 1 {
		t.Errorf("warnings %+v; want the placeholder of the backend's url", st.Warnings)
	}
	files[i].Data = []byte(replace(t, files, "agentbackend.yaml", "spec:", "spec: ["))
	st = stateOf(t, newSession(t, files), githubBindingID, "")
	if !st.Blocked || st.Warnings == nil || len(st.Warnings) != 0 || st.Counts.Warnings != 0 || st.Counts.Placeholders != 0 {
		t.Errorf("blocked %v, warnings %#v, counts %+v; want a blocked set with []", st.Blocked, st.Warnings, st.Counts)
	}
}

// A recipe's placeholders are each value that holds REPLACE: custom-bot-trigger's agent url, its channel and the CI bot's ID are
// three warnings, every one a placeholder with the value that holds it, while its Binding loads with no problem.
func TestARecipesPlaceholdersAreCounted(t *testing.T) {
	s := newSession(t, nil)
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "custom-bot-trigger"}); err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, s, "", "")
	var at []string
	for _, w := range st.Warnings {
		if w.Reason != tryout.WarningPlaceholder {
			t.Errorf("warning %+v: want a placeholder", w)
		}
		at = append(at, w.File+" "+w.Path+" = "+w.Value)
	}
	want := []string{"agentbackend.yaml spec.url = http://REPLACE-ME.agents.svc.cluster.local:8080",
		"binding.yaml spec.chat.channel = CREPLACECI", "binding.yaml spec.chat.triggers[0].from.id = B0REPLACEME"}
	if !slices.Equal(at, want) {
		t.Errorf("warnings at %q; want %q", at, want)
	}
	if st.Blocked || st.Counts.Problems != 0 || st.Counts.Warnings != 3 || st.Counts.Placeholders != 3 {
		t.Errorf("blocked %v, counts %+v; want no problem and 3 warnings, all placeholders", st.Blocked, st.Counts)
	}
}
