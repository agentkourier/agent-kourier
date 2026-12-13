package authoring

import (
	"context"
	"fmt"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/config"
)

// Objects lists each recipe's three objects, one for each file, with the identity the loader reads and the file's lines.
func TestObjectsOfEveryRecipe(t *testing.T) {
	byRecipe := map[string][]config.File{}
	for name, data := range recipeFiles(t) {
		recipe := path.Base(path.Dir(path.Dir(name)))
		byRecipe[recipe] = append(byRecipe[recipe], config.File{Name: path.Base(name), Data: data})
	}
	for recipe, files := range byRecipe {
		t.Run(recipe, func(t *testing.T) {
			set, err := config.LoadFiles(context.Background(), files)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]bool{}
			for _, b := range set.AgentBackends {
				want["AgentBackend/"+b.Namespace+"/"+b.Name] = true
			}
			for _, c := range set.ChatConnections {
				want["ChatConnection/"+c.Namespace+"/"+c.Name] = true
			}
			for _, b := range set.Bindings {
				want["Binding/"+b.Namespace+"/"+b.Name] = true
			}
			objects := Objects(files)
			if len(objects) != len(files) {
				t.Fatalf("%d objects for %d files: %+v", len(objects), len(files), objects)
			}
			for i, o := range objects {
				f := files[i]
				lines := strings.Count(string(f.Data), "\n")
				wantObject := Object{
					ID: o.Kind + "/" + o.Namespace + "/" + o.Name, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name,
					File: f.Name, Document: 1, Line: 1, EndLine: lines,
				}
				if o != wantObject {
					t.Errorf("object %+v, want %+v", o, wantObject)
				}
				if !want[o.ID] {
					t.Errorf("object %s is not one the loader read (%v)", o.ID, want)
				}
				delete(want, o.ID)
			}
			if len(want) > 0 {
				t.Errorf("objects the loader read and Objects did not list: %v", want)
			}
		})
	}
}

// A file of three documents, one blank and one broken, gives its objects the numbers and lines that LoadFiles names in its
// problems.
func TestObjectsNumberAsLoadFilesReports(t *testing.T) {
	const (
		// A backend with no url: the loader names it by number and identity.
		backend = "apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: a, namespace: ns}\nspec: {dialect: a2a}\n"
		blank   = "# nothing but a comment\n\n"
		broken  = "kind: Binding\nmetadata: {name: b\n"
	)
	backendAt := func(n, line int) Object {
		return Object{ID: "AgentBackend/ns/a", Kind: "AgentBackend", Namespace: "ns", Name: "a", File: "f.yaml", Document: n, Line: line, EndLine: line + 3}
	}
	for _, tc := range []struct {
		name     string
		text     string
		want     []Object
		problems []string // the start of each of LoadFiles' problems, one for each object
	}{
		{
			name:     "object, blank, broken",
			text:     backend + "---\n" + blank + "---\n" + broken,
			want:     []Object{backendAt(1, 1), {ID: "Binding//", Kind: "Binding", File: "f.yaml", Document: 2, Line: 9, EndLine: 10}},
			problems: []string{"f.yaml#1 AgentBackend ns/a: ", "f.yaml#2: document starting at line 9: "},
		},
		{
			name:     "blank, broken, object",
			text:     "---\n" + blank + "---\n" + broken + "---\n" + backend,
			want:     []Object{{ID: "Binding//", Kind: "Binding", File: "f.yaml", Document: 1, Line: 5, EndLine: 6}, backendAt(2, 8)},
			problems: []string{"f.yaml#1: document starting at line 5: ", "f.yaml#2 AgentBackend ns/a: "},
		},
		{
			name:     "object, blank, a separator the reader refuses",
			text:     backend + "---\n" + blank + "---\nkind: Binding\n--- foo\n" + backend,
			want:     []Object{backendAt(1, 1), {ID: "//", File: "f.yaml", Document: 2, Line: 9, EndLine: 9}},
			problems: []string{"f.yaml#1 AgentBackend ns/a: ", "f.yaml#2: document starting at line 9: invalid Yaml document separator"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := []config.File{{Name: "f.yaml", Data: []byte(tc.text)}}
			got := Objects(files)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Objects\n%+v\nwant\n%+v", got, tc.want)
			}
			_, err := config.LoadFiles(context.Background(), files)
			problems := strings.Split(fmt.Sprint(err), "\n")
			if len(problems) != len(tc.problems) {
				t.Fatalf("%d problems, want %d:\n%v", len(problems), len(tc.problems), err)
			}
			for i, want := range tc.problems {
				if !strings.HasPrefix(problems[i], want) {
					t.Errorf("problem %d is %q, want it to start %q", i, problems[i], want)
				}
			}
		})
	}
}

// A document that does not parse is listed with what can be read of it: its identity when the parser's line comes after
// it, else only its place.
func TestObjectsOfADocumentThatDoesNotParse(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want Object
	}{
		{
			name: "a problem after the identity",
			text: "apiVersion: agentkourier.dev/v1alpha1\nkind: Binding\nmetadata: {name: b, namespace: n}\nspec:\n  chat:\n    channel: x\n   other: [\n",
			want: Object{ID: "Binding/n/b", Kind: "Binding", Namespace: "n", Name: "b", File: "f.yaml", Document: 1, Line: 1, EndLine: 7},
		},
		{
			name: "a problem in metadata",
			text: "kind: Binding\nmetadata:\n  name: b\n   namespace: n\n",
			want: Object{ID: "Binding//b", Kind: "Binding", Name: "b", File: "f.yaml", Document: 1, Line: 1, EndLine: 4},
		},
		{
			name: "a problem on the first line",
			text: "\tkind: Binding\nmetadata: {name: b, namespace: n}\n",
			want: Object{ID: "//", File: "f.yaml", Document: 1, Line: 1, EndLine: 2},
		},
		{
			name: "no line named",
			text: "kind: Binding\nmetadata: {name: b, namespace: n}\nspec: *nowhere\n",
			want: Object{ID: "//", File: "f.yaml", Document: 1, Line: 1, EndLine: 3},
		},
		{
			name: "not a mapping",
			text: "- kind: Binding\n",
			want: Object{ID: "//", File: "f.yaml", Document: 1, Line: 1, EndLine: 1},
		},
		{
			// The loader reads no identity from these either: only a string is a kind, a name or a namespace.
			name: "values that are not strings",
			text: "kind: [Binding]\nmetadata: {name: {a: b}, namespace: 7}\n---\nkind: ~\nmetadata: {name: null, namespace: true}\n",
			want: Object{ID: "//", File: "f.yaml", Document: 1, Line: 1, EndLine: 2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Objects([]config.File{{Name: "f.yaml", Data: []byte(tc.text)}})
			if len(got) == 0 || got[0] != tc.want {
				t.Errorf("Objects = %+v, want %+v first", got, tc.want)
			}
			for _, o := range got[1:] {
				if o.ID != "//" {
					t.Errorf("Objects = %+v, want no identity after the first", got)
				}
			}
		})
	}
}

// Objects lists the files in the order given, each from document 1, and lists nothing for a file with no document.
func TestObjectsOfSeveralFiles(t *testing.T) {
	got := Objects([]config.File{
		{Name: "b.yaml", Data: []byte("kind: Binding\nmetadata: {name: x, namespace: n}\n---\nkind: Binding\nmetadata: {name: y, namespace: n}\n")},
		{Name: "empty.yaml", Data: []byte("# nothing\n")},
		{Name: "a.yaml", Data: []byte("kind: AgentBackend\nmetadata: {name: z, namespace: n}\n")},
	})
	var ids []string
	for _, o := range got {
		ids = append(ids, fmt.Sprintf("%s %s#%d %d-%d", o.ID, o.File, o.Document, o.Line, o.EndLine))
	}
	want := []string{"Binding/n/x b.yaml#1 1-2", "Binding/n/y b.yaml#2 4-5", "AgentBackend/n/z a.yaml#1 1-2"}
	if !reflect.DeepEqual(ids, want) {
		t.Errorf("Objects = %q, want %q", ids, want)
	}
}
