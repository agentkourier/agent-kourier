// Package recipes_test checks the recipes under examples/recipes: each recipe's kourier/ directory
// must load with the broker's own loader, its Bindings must resolve to the AgentBackend and
// ChatConnection that sit beside them, and the built-in samples of agent-kourier try that name the
// recipe must get the verdict each expects.
package recipes_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// recipesDir is the directory the recipes live in, relative to this package.
const recipesDir = "../../examples/recipes"

// TestRecipes checks every recipe under examples/recipes, each with the built-in samples that name it. With none yet it
// passes and says so, so a green run is not mistaken for coverage.
func TestRecipes(t *testing.T) {
	recipes, err := recipeDirs(recipesDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(recipes) == 0 {
		t.Logf("no recipes found under %s: nothing to check", recipesDir)
		return
	}
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	byRecipe, err := samplesByRecipe(all, recipes)
	if err != nil {
		t.Error(err)
	}
	t.Logf("checking %d recipes under %s", len(recipes), recipesDir)
	for _, dir := range recipes {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			ran, err := checkRecipe(t.Context(), dir, byRecipe[filepath.Base(dir)], t.Logf)
			if err != nil {
				t.Error(err)
			}
			// A recipe that starts only from mentions has no botMessage or webhookEvent trigger to test, and so
			// neither trigger evals nor a sample: that is logged, not failed.
			if !ran && err == nil {
				t.Logf("%s has no %s and no sample: its triggers are not evaluated", filepath.Base(dir), triggersFile)
			}
		})
	}
}

// TestCheckRecipe runs the checker on fixtures: one recipe it must accept, and recipes it must refuse,
// each with a message that names the file at fault.
func TestCheckRecipe(t *testing.T) {
	tests := []struct {
		name string
		want []string // substrings the error must contain; none means the recipe must pass
	}{
		{name: "valid"},
		{name: "bad-field", want: []string{"kourier/binding.yaml#1 Binding recipe/helper", "spec.chat.chanel: unknown field"}},
		{name: "unresolved-backend", want: []string{"kourier/binding.yaml", "Binding recipe/helper", "spec.agent.backendRef", "AgentBackend recipe/agnts not found"}},
		{name: "unresolved-connection", want: []string{"kourier/binding.yaml", "Binding recipe/helper", "spec.chat.connectionRef", "ChatConnection recipe/slak not found"}},
		{name: "wrong-apiversion", want: []string{"kourier/agent.yaml#1 Agent recipe/helper", `apiVersion "kagent.dev/v1alpha2" is not supported`}},
		{name: "no-binding", want: []string{"kourier", "no Binding"}},
		{name: "no-kourier-dir", want: []string{"no-kourier-dir", "kourier directory"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := checkRecipe(t.Context(), filepath.Join("testdata", tt.name), nil, t.Logf)
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("checkRecipe: %v; want it to pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkRecipe passed; want an error containing %q", tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(filepath.ToSlash(err.Error()), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// TestCheckRecipeNamesEachObjectsOwnFile pins that a reference problem names the file and document of its own
// object: a file of several documents, and a Binding of the same name in another namespace in another file,
// each with a broken reference of its own.
func TestCheckRecipeNamesEachObjectsOwnFile(t *testing.T) {
	_, err := checkRecipe(t.Context(), filepath.Join("testdata", "two-files"), nil, t.Logf)
	if err == nil {
		t.Fatal("checkRecipe passed; want the two broken Bindings reported")
	}
	var seen int
	for _, line := range strings.Split(filepath.ToSlash(err.Error()), "\n") {
		var file, other string
		switch {
		case strings.Contains(line, "Binding recipe/helper:"):
			file, other = "kourier/bindings.yaml#2 Binding recipe/helper", "other.yaml"
		case strings.Contains(line, "Binding other/helper:"):
			file, other = "kourier/other.yaml#1 Binding other/helper", "bindings.yaml"
		default:
			t.Errorf("unexpected line %q", line)
			continue
		}
		seen++
		if !strings.Contains(line, file) || strings.Contains(line, other) {
			t.Errorf("line %q should name %s and not %s", line, file, other)
		}
	}
	if seen != 3 { // recipe/helper's backend, other/helper's backend and connection
		t.Errorf("%d problems reported, want 3:\n%v", seen, err)
	}
	if strings.Contains(err.Error(), "Binding recipe/first") {
		t.Errorf("the valid Binding is reported: %v", err)
	}
}

// TestCheckRecipeReportsAStatFailureAsIs requires a directory that cannot be examined to be reported with its
// own error, not as a missing kourier directory.
func TestCheckRecipeReportsAStatFailureAsIs(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := checkRecipe(t.Context(), notADir, nil, t.Logf) // notADir/kourier fails with ENOTDIR
	if err == nil || strings.Contains(err.Error(), "needs a kourier directory") {
		t.Errorf("checkRecipe = %v, want the stat error", err)
	}
}

// TestUnderDir requires a problem to get a path only if Load started it with a file of the directory.
func TestUnderDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "binding.yaml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	problems := errors.Join(
		errors.New("binding.yaml#2 Binding a/b: spec.chat.channel: required"),
		errors.New("binding.yaml: read: file too large"),
		errors.New("read config directory: permission denied"),
		fmt.Errorf("load config: %w", context.Canceled),
		errors.New("other.yaml#1 Binding a/c: not a file of the directory"),
	)
	want := []string{
		filepath.Join(dir, "binding.yaml") + "#2 Binding a/b: spec.chat.channel: required",
		filepath.Join(dir, "binding.yaml") + ": read: file too large",
		dir + ": read config directory: permission denied",
		dir + ": load config: context canceled",
		dir + ": other.yaml#1 Binding a/c: not a file of the directory",
	}
	got := underDir(dir, problems)
	if !errors.Is(got, context.Canceled) {
		t.Errorf("underDir loses the wrapped error: %v", got)
	}
	if lines := strings.Split(got.Error(), "\n"); !slices.Equal(lines, want) {
		t.Errorf("underDir =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if single := underDir(dir, errors.New("read config directory: x")); single.Error() != dir+": read config directory: x" {
		t.Errorf("underDir of a single problem = %q", single)
	}
}

// TestCheckRecipeReportsAKourierProblemOnce requires a kourier/ that does not load to be reported once, in
// the file that has it, with the evals not run and no problem blamed on the evals file.
func TestCheckRecipeReportsAKourierProblemOnce(t *testing.T) {
	ran, err := checkRecipe(t.Context(), filepath.Join("testdata", "evals-bad-kourier"), nil, t.Logf)
	if err == nil {
		t.Fatal("checkRecipe passed; want the kourier problem")
	}
	msg := filepath.ToSlash(err.Error())
	if ran {
		t.Error("the evals ran over a kourier directory that did not load")
	}
	if n := strings.Count(msg, "spec.chat.chanel: unknown field"); n != 1 {
		t.Errorf("the kourier problem is reported %d times, want once:\n%s", n, msg)
	}
	for _, want := range []string{"evals-bad-kourier/kourier/binding.yaml#1 Binding recipe/alerts", "trigger evals not run"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "triggers.yaml") {
		t.Errorf("a problem is blamed on the evals file:\n%s", msg)
	}
}

// TestRecipeDirs pins which entries of the recipes directory count as recipes.
func TestRecipeDirs(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"b-recipe", "a-recipe", ".hidden"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("index\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := recipeDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "a-recipe"), filepath.Join(root, "b-recipe")}
	if !slices.Equal(got, want) {
		t.Errorf("recipeDirs = %v, want %v", got, want)
	}
	if _, err := recipeDirs(filepath.Join(root, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("recipeDirs of a missing directory = %v, want one wrapping fs.ErrNotExist", err)
	}
}

// recipeDirs returns the recipe directories directly inside root, sorted: every directory whose name
// does not start with a dot. Files such as the index README are not recipes.
func recipeDirs(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read recipes directory: %w", err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	return dirs, nil
}

// checkRecipe checks the recipe at dir, loading its kourier/ directory once. The directory must load with
// config.Load and hold at least one Binding; its trigger evals, if it has any, must pass over the Bindings
// loaded; samples, the inputs that name the recipe, must each get the verdict it expects, and every botMessage and
// webhookEvent trigger must be expected by one of them (checkSamples, which says through logf which Bindings it
// exempts); and the Bindings must resolve with config.Resolve, the broker's own reference check. Every problem is
// reported, joined, and each names the file or the sample it comes from. When kourier/ does not load, its problems are
// reported alone, once, and neither the evals nor the samples are run. ran says the evals or a sample were run.
func checkRecipe(ctx context.Context, dir string, samples []tryout.Input, logf func(format string, args ...any)) (ran bool, err error) {
	kourier := filepath.Join(dir, "kourier")
	set, err := loadKourier(ctx, dir)
	if err != nil {
		if _, statErr := os.Stat(filepath.Join(dir, triggersFile)); statErr == nil {
			err = errors.Join(err, fmt.Errorf("%s: trigger evals not run: the kourier directory did not load", dir))
		}
		if len(samples) > 0 {
			err = errors.Join(err, fmt.Errorf("%s: samples not run: the kourier directory did not load", dir))
		}
		return false, err
	}
	// The evals and the samples only read set, and run first because Resolve takes ownership of it. Load does not
	// accept a Secret, so a recipe cannot ship one: the operator creates them, and the resolver reports each
	// as present, which leaves Resolve only the references between the recipe's own objects to find. Resolve
	// starts each problem with the file and document Load read the object from, as Load does.
	evalRan, evalErr := checkTriggerEvals(dir, set)
	sampleRan, sampleErr := checkSamples(ctx, dir, set, samples, logf)
	var resolveErr error
	if _, err := config.Resolve(ctx, set, config.PresentSecrets(set)); err != nil {
		resolveErr = underDir(kourier, err)
	}
	return evalRan || sampleRan, errors.Join(resolveErr, evalErr, sampleErr)
}

// loadKourier loads the kourier/ directory of the recipe at dir with config.Load and requires a Binding in it.
func loadKourier(ctx context.Context, dir string) (*config.Set, error) {
	kourier := filepath.Join(dir, "kourier")
	info, err := os.Stat(kourier)
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("check recipe %s: %w", dir, err)
	case err != nil || !info.IsDir():
		return nil, fmt.Errorf("%s: a recipe needs a kourier directory holding its Agent Kourier resources", dir)
	}
	set, err := config.Load(ctx, kourier)
	if err != nil {
		return nil, underDir(kourier, err)
	}
	if len(set.Bindings) == 0 {
		return nil, fmt.Errorf("%s: no Binding found; a recipe ships at least one", kourier)
	}
	return set, nil
}

// underDir reports each problem of err, which config.Load or config.Resolve returned for the directory dir. Both start a
// problem with the file it is about ("<file>#<n> ..." or "<file>: ..."): those get the directory put before the
// file name, so the path printed is one a reader can open. Any other problem, such as a directory that cannot
// be read or a cancelled context, is not about a file and gets only "<dir>: ", not an invented path.
func underDir(dir string, err error) error {
	var names []string
	if entries, readErr := os.ReadDir(dir); readErr == nil {
		for _, e := range entries {
			names = append(names, e.Name())
		}
	}
	return mapEach(err, func(e error) error {
		for _, n := range names {
			if strings.HasPrefix(e.Error(), n+"#") || strings.HasPrefix(e.Error(), n+":") {
				return fmt.Errorf("%s%c%w", dir, filepath.Separator, e)
			}
		}
		return fmt.Errorf("%s: %w", dir, e)
	})
}

// mapEach applies f to each problem of err, or to err itself when it is not a join, and joins the results.
func mapEach(err error, f func(error) error) error {
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		return f(err)
	}
	var out []error
	for _, e := range joined.Unwrap() {
		out = append(out, f(e))
	}
	return errors.Join(out...)
}
