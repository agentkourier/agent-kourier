package recipes_test

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// onDisk reads the recipes from this directory, as a person sees them: every directory with a kourier directory in it,
// and the files of that kourier directory, by name. Anything in a kourier directory that is not a regular file is an
// error, since the recipes in the binary hold files only.
func onDisk(t *testing.T) map[string][]config.File {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]config.File{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(e.Name(), "kourier")
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := []config.File{}
		for _, f := range files {
			if !f.Type().IsRegular() {
				t.Errorf("%s/%s is not a regular file", dir, f.Name())
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, f.Name()))
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, config.File{Name: f.Name(), Data: data})
		}
		out[e.Name()] = got
	}
	return out
}

// The recipes in the binary are the files under examples/recipes: every directory with a kourier directory is a recipe,
// every recipe is such a directory, and each recipe's files are that directory's, name for name and byte for byte.
func TestAllIsTheRecipesOnDisk(t *testing.T) {
	disk := onDisk(t)
	if len(disk) == 0 {
		t.Fatal("no directory here has a kourier directory")
	}
	all := recipes.All()
	if !slices.IsSortedFunc(all, func(a, b recipes.Recipe) int { return strings.Compare(a.Name, b.Name) }) {
		t.Errorf("All is not sorted by name: %v", names(all))
	}
	seen := map[string]bool{}
	for _, r := range all {
		if seen[r.Name] {
			t.Errorf("All has %s twice", r.Name)
		}
		seen[r.Name] = true
		want, ok := disk[r.Name]
		if !ok {
			t.Errorf("All has %s, which is no directory here with a kourier directory", r.Name)
			continue
		}
		if got, wantNames := fileNames(r.Files), fileNames(want); !slices.Equal(got, wantNames) {
			t.Errorf("%s: files %v, want %v (the files of %s/kourier)", r.Name, got, wantNames, r.Name)
			continue
		}
		for i, f := range r.Files {
			if !bytes.Equal(f.Data, want[i].Data) {
				t.Errorf("%s/%s differs from %s/kourier/%s", r.Name, f.Name, r.Name, f.Name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(disk)) {
		if !seen[name] {
			t.Errorf("%s has a kourier directory, but All has no recipe %s", name, name)
		}
	}
}

// Each recipe is a set the broker serves as it is: it loads, and every Binding in it resolves.
func TestEachRecipeLoadsAndResolves(t *testing.T) {
	for _, r := range recipes.All() {
		t.Run(r.Name, func(t *testing.T) {
			set, err := config.LoadFiles(t.Context(), r.Files)
			if err != nil {
				t.Fatalf("LoadFiles: %v", err)
			}
			bindings := len(set.Bindings)
			snap, rejections := config.ResolvePartial(set)
			for _, rej := range rejections {
				t.Errorf("Binding %s/%s rejected (%s): %s", rej.Namespace, rej.Name, rej.Reason, rej.Message)
			}
			if bindings == 0 {
				t.Error("the recipe has no Binding")
			}
			if got := len(snap.Bindings()); got != bindings {
				t.Errorf("the snapshot serves %d Bindings, want the recipe's %d", got, bindings)
			}
		})
	}
}

// Every built-in sample of agent-kourier try is for a recipe in the binary, and that recipe holds the sample's Binding.
func TestEverySampleNamesARecipe(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatal("tryout.Samples returned none")
	}
	for _, s := range all {
		r, ok := recipes.Lookup(s.Recipe)
		if !ok {
			t.Errorf("sample %s names recipe %q, which Lookup does not find", s.Name, s.Recipe)
			continue
		}
		set, err := config.LoadFiles(t.Context(), r.Files)
		if err != nil {
			t.Fatalf("recipe %s: LoadFiles: %v", r.Name, err)
		}
		snap, _ := config.ResolvePartial(set)
		namespace, name, _ := strings.Cut(s.Binding, "/")
		if _, ok := snap.Binding(namespace, name); !ok {
			t.Errorf("sample %s is for Binding %s, which recipe %s does not serve", s.Name, s.Binding, r.Name)
		}
	}
}

func TestLookup(t *testing.T) {
	all := recipes.All()
	for _, want := range all {
		got, ok := recipes.Lookup(want.Name)
		if !ok {
			t.Errorf("Lookup(%q) found nothing", want.Name)
			continue
		}
		if got.Name != want.Name || !slices.EqualFunc(got.Files, want.Files, sameFile) {
			t.Errorf("Lookup(%q) differs from All's recipe of that name", want.Name)
		}
	}
	for _, name := range []string{"", "no-such-recipe", ".", "webhook-github/kourier", "webhook-github/kourier/binding.yaml",
		"../recipes/webhook-github", "docs-agent/agent", "Webhook-GitHub"} {
		if r, ok := recipes.Lookup(name); ok {
			t.Errorf("Lookup(%q) found %s, want nothing", name, r.Name)
		}
	}
}

// A caller may change what it is given: a later call returns the files as they were built in.
func TestCallsShareNoBytes(t *testing.T) {
	first := recipes.All()
	if len(first) == 0 || len(first[0].Files) == 0 || len(first[0].Files[0].Data) == 0 {
		t.Fatal("All returned no file to change")
	}
	name := first[0].Name
	want := bytes.Clone(first[0].Files[0].Data)
	first[0].Files[0].Data[0] ^= 0xff
	first[0].Files[0].Name = "changed.yaml"
	if got := recipes.All()[0].Files[0]; got.Name == "changed.yaml" || !bytes.Equal(got.Data, want) {
		t.Error("a change to All's result reached a later call of All")
	}
	if got := lookup(t, name).Files[0]; got.Name == "changed.yaml" || !bytes.Equal(got.Data, want) {
		t.Error("a change to All's result reached a later call of Lookup")
	}

	found := lookup(t, name)
	found.Files[0].Data[0] ^= 0xff
	if !bytes.Equal(lookup(t, name).Files[0].Data, want) {
		t.Error("a change to Lookup's result reached a later call of Lookup")
	}
}

// The package goes into the binary: it imports the standard library and internal/config alone, and nothing it is built
// from is testing.
func TestImportsTheStandardLibraryAndConfigAlone(t *testing.T) {
	const self = "github.com/agentkourier/agent-kourier/"
	imports := goList(t, "-f", "{{range .Imports}}{{.}}\n{{end}}", ".")
	for _, imp := range imports {
		first, _, _ := strings.Cut(imp, "/")
		if strings.Contains(first, ".") && imp != self+"internal/config" {
			t.Errorf("the package imports %s", imp)
		}
	}
	for _, dep := range goList(t, "-deps", ".") {
		if dep == "testing" || strings.HasSuffix(dep, "/internal/chat/slack") || strings.HasPrefix(dep, "github.com/slack-go/") {
			t.Errorf("the package is built from %s", dep)
		}
	}
}

// goList runs go list with args in this directory and returns the lines it prints.
func goList(t *testing.T, args ...string) []string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "go", append([]string{"list"}, args...)...).Output()
	if err != nil {
		t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
	}
	return strings.Fields(string(out))
}

func names(rs []recipes.Recipe) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out
}

func fileNames(fs []config.File) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.Name)
	}
	return out
}

func sameFile(a, b config.File) bool { return a.Name == b.Name && bytes.Equal(a.Data, b.Data) }

// lookup is the recipe called name, which the test needs to exist.
func lookup(t *testing.T, name string) recipes.Recipe {
	t.Helper()
	r, ok := recipes.Lookup(name)
	if !ok {
		t.Fatalf("Lookup(%q) found nothing", name)
	}
	return r
}
