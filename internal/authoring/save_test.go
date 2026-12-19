package authoring

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// TestDiffLimitOnThePage holds docs/reference/limits.md to the lines of a diff shown for one file, and to the work of one.
func TestDiffLimitOnThePage(t *testing.T) {
	limitsdoc.Count(t, "uiDiffLines", MaxDiffLines)
	limitsdoc.Count(t, "uiDiffWork", MaxDiffWork)
}

// writeFiles writes files into dir, which it makes, as a person's directory holds them.
func writeFiles(t *testing.T, dir string, files []config.File) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f.Name), f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// entries returns every entry of dir by name, hidden ones too: a file's bytes, a link's target after "-> ", a directory as "/". A
// test compares two of them to say that nothing in the directory changed, and that no file was left behind.
func entries(t *testing.T, dir string) map[string]string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range list {
		p := filepath.Join(dir, e.Name())
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				t.Fatal(err)
			}
			out[e.Name()] = "-> " + target
		case e.IsDir():
			out[e.Name()] = "/"
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			out[e.Name()] = string(data)
		}
	}
	return out
}

// sameEntries fails the test unless dir holds exactly want.
func sameEntries(t *testing.T, what, dir string, want map[string]string) {
	t.Helper()
	if got := entries(t, dir); !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the directory holds %q, want %q", what, slices.Sorted(mapKeysOf(got)), slices.Sorted(mapKeysOf(want)))
		for name, w := range want {
			if got[name] != w {
				t.Errorf("%s: %s differs from what it was", what, name)
			}
		}
	}
}

// mapKeysOf returns the keys of m.
func mapKeysOf(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// readSet reads the config files of dir as the command reads them, and returns a session over them that saves into dir.
func readSet(t *testing.T, dir string) *Session {
	t.Helper()
	var files []config.File
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if strings.HasPrefix(e.Name(), ".") || filepath.Ext(e.Name()) != ".yaml" && filepath.Ext(e.Name()) != ".yml" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, config.File{Name: e.Name(), Data: data})
	}
	s, err := New(files, Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// githubDir writes the webhook-github recipe into a directory of its own, and returns it with a session over it.
func githubDir(t *testing.T) (string, *Session) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kourier")
	writeFiles(t, dir, recipeFiles(t, "webhook-github"))
	return dir, readSet(t, dir)
}

// change replaces the text of the file name of s, and fails the test on an error. It returns the new revision.
func change(t *testing.T, s *Session, name, text string) int64 {
	t.Helper()
	st := stateOf(t, s, "", "")
	rev, err := s.Apply(t.Context(), st.Revision, Change{ReplaceFile: &ReplaceFile{Name: name, Text: text}})
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

// revisionOf is the current revision of s.
func revisionOf(t *testing.T, s *Session) int64 {
	t.Helper()
	return stateOf(t, s, "", "").Revision
}

// A diff is unified, with three lines of context, and no file header: the page names the file. A new file is all added lines. A last
// line with no line feed is marked, so that a change of the line feed alone is seen.
func TestDiff(t *testing.T) {
	for _, tc := range []struct {
		name       string
		old, saved string
		want       string
	}{
		{"a line changed", "a\nb\nc\n", "a\nB\nc\n", "@@ -1,3 +1,3 @@\n a\n-b\n+B\n c\n"},
		{"a new file", "", "a\nb\n", "@@ -0,0 +1,2 @@\n+a\n+b\n"},
		{"a file emptied", "a\n", "", "@@ -1 +0,0 @@\n-a\n"},
		{"the last line feed taken away", "a\nb\n", "a\nb", "@@ -1,2 +1,2 @@\n a\n-b\n+b\n\\ No newline at end of file\n"},
		{"the last line feed added", "a", "a\n", "@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+a\n"},
		{"a line ending changed", "a\r\nb\r\n", "a\nb\r\n", "@@ -1,2 +1,2 @@\n-a\r\n+a\n b\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, more, ok := unifiedDiff(diffLines([]byte(tc.old)), diffLines([]byte(tc.saved)))
			if got != tc.want || more != 0 || !ok {
				t.Errorf("diff = %q, %d more; want %q", got, more, tc.want)
			}
		})
	}
}

// A diff shows MaxDiffLines lines of one file at most, and counts the rest.
func TestDiffCap(t *testing.T) {
	lines := func(n int, prefix string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "%s%d\n", prefix, i)
		}
		return b.String()
	}
	for _, tc := range []struct {
		name  string
		added int // lines of a new file: its diff is one header and as many lines
		more  int
	}{
		{"one line under the cap", MaxDiffLines - 1, 0},
		{"at the cap", MaxDiffLines, 1},
		{"far past it", 3 * MaxDiffLines, 2*MaxDiffLines + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, more, _ := unifiedDiff(nil, diffLines([]byte(lines(tc.added, "line "))))
			shown := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
			if more != tc.more || len(shown) != min(tc.added+1, MaxDiffLines) || !strings.HasSuffix(got, "\n") {
				t.Errorf("%d lines shown, %d more; want %d shown and %d more", len(shown), more, min(tc.added+1, MaxDiffLines), tc.more)
			}
			if shown[0] != fmt.Sprintf("@@ -0,0 +1,%d @@", tc.added) || shown[1] != "+line 0" {
				t.Errorf("the diff starts %q", shown[:2])
			}
		})
	}
}

// The preview lists each file that differs from the directory as it is now, with its diff, and warns of the set's problems and of the
// example events that miss their expectation: it is offered all the same.
func TestPreview(t *testing.T) {
	dir, s := githubDir(t)
	p, err := s.Preview(t.Context(), revisionOf(t, s))
	if err != nil || len(p.Files) != 0 || len(p.Warnings) != 0 {
		t.Fatalf("the preview of a set as read: %+v, %v; want no file and no warning", p, err)
	}

	files := recipeFiles(t, "webhook-github")
	change(t, s, "binding.yaml", replace(t, files, "binding.yaml", "'^created$'", "'^deleted$'"))
	p, err = s.Preview(t.Context(), revisionOf(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Name != "binding.yaml" || p.Files[0].New || p.Files[0].More != 0 ||
		!strings.Contains(p.Files[0].Diff, "-          action: '^created$'\n+          action: '^deleted$'\n") {
		t.Errorf("the preview of a changed pattern: %+v", p.Files)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "github/issue_comment.mention") || !strings.Contains(p.Warnings[0], githubBinding) {
		t.Errorf("the warnings of a missed expectation: %q", p.Warnings)
	}

	// A file changed on disk since it was read is named: the save will refuse it. Its diff is against the directory as it is now.
	if err := os.WriteFile(filepath.Join(dir, "agentbackend.yaml"), []byte("# by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	change(t, s, "binding.yaml", "kind: [\n")
	p, err = s.Preview(t.Context(), revisionOf(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if names := previewNames(p); !slices.Equal(names, []string{"agentbackend.yaml", "binding.yaml"}) {
		t.Errorf("the files of the preview: %q", names)
	}
	joined := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"agentbackend.yaml changed on disk", "binding.yaml", "do not load"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the warnings %q do not say %q", p.Warnings, want)
		}
	}

	if _, err := s.Preview(t.Context(), revisionOf(t, s)-1); !errors.Is(err, ErrStale) {
		t.Errorf("a preview of an old revision: %v; want ErrStale", err)
	}
}

// The preview names the directory a save writes to, whole, so that the person knows where the files go: a directory given relative to
// the command's working directory is named from the root.
func TestPreviewNamesTheDirectory(t *testing.T) {
	dir, s := githubDir(t)
	p, err := s.Preview(t.Context(), revisionOf(t, s))
	if err != nil || p.Directory != dir {
		t.Errorf("the directory of the preview: %q, %v; want %q", p.Directory, err, dir)
	}

	parent := filepath.Dir(dir)
	t.Chdir(parent)
	rel, err := New(nil, Options{Dir: "kourier"})
	if err != nil {
		t.Fatal(err)
	}
	p, err = rel.Preview(t.Context(), revisionOf(t, rel))
	// The temporary directory may sit under a link (/var on macOS): the working directory is named as the system gives it.
	wd, wdErr := os.Getwd()
	if err != nil || wdErr != nil || p.Directory != filepath.Join(wd, "kourier") {
		t.Errorf("the directory of a preview of --config kourier: %q, %v, %v; want %q", p.Directory, err, wdErr, filepath.Join(wd, "kourier"))
	}
}

// A warning of the preview says that a save writes nothing exactly when it stops the save: a file in conflict, for each reason, and a
// link to replace do; an example event that misses, and a set that does not load, with its problems, do not, and say nothing of it.
// The page tells the person so: only a warning about a file changed on disk or a symbolic link stops the save, and then it writes
// nothing.
func TestOnlyAWarningThatStopsTheSaveSaysItWritesNothing(t *testing.T) {
	const stops = "writes nothing"
	for _, reason := range []string{ConflictChanged, ConflictRemoved, ConflictAppeared} {
		if w := conflictWarning("binding.yaml", reason); !strings.Contains(w, stops) {
			t.Errorf("the warning of a conflict %s: %q; want it to say a save %s", reason, w, stops)
		}
	}
	if w := linkWarning("binding.yaml"); !strings.Contains(w, stops) {
		t.Errorf("the warning of a link: %q; want it to say a save %s", w, stops)
	}

	_, s := githubDir(t)
	files := recipeFiles(t, "webhook-github")
	for _, tc := range []struct{ name, text string }{
		{"examples that miss", replace(t, files, "binding.yaml", "'^created$'", "'^deleted$'")},
		{"files that do not load", "kind: [\n"},
	} {
		change(t, s, "binding.yaml", tc.text)
		s.mu.Lock()
		set := s.files
		s.mu.Unlock()
		warnings, err := s.checkWarnings(t.Context(), set, nil, nil)
		if err != nil || len(warnings) == 0 {
			t.Fatalf("%s: the warnings %q, %v; want some", tc.name, warnings, err)
		}
		for _, w := range warnings {
			if strings.Contains(w, stops) {
				t.Errorf("%s: the warning %q says a save %s, which it does not stop", tc.name, w, stops)
			}
		}
	}
}

// previewNames are the names of the files of p.
func previewNames(p *Preview) []string {
	var out []string
	for _, f := range p.Files {
		out = append(out, f.Name)
	}
	return out
}

// The preview of a recipe started in a directory that does not exist yet shows each file new, and whole: the recipe's, and those of
// its kept copies of its samples.
func TestPreviewOfNewFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not", "yet")
	s, err := New(nil, Options{Dir: dir, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
		t.Fatal(err)
	}
	p, err := s.Preview(t.Context(), 2)
	if err != nil {
		t.Fatal(err)
	}
	files := recipeFiles(t, "webhook-github")
	if len(p.Files) != len(files)+4 { // the index and the three samples' bodies
		t.Fatalf("%d files in the preview, want %d", len(p.Files), len(files)+4)
	}
	for _, f := range p.Files[len(files):] {
		if !strings.HasPrefix(f.Name, ExamplesDir+"/") || !f.New {
			t.Errorf("%s: new %v; want a new file under %s/", f.Name, f.New, ExamplesDir)
		}
	}
	for i, f := range p.Files[:len(files)] {
		lines := strings.Count(string(files[i].Data), "\n")
		if f.Name != files[i].Name || !f.New || strings.Count(f.Diff, "\n+") != lines {
			t.Errorf("%s: new %v, %d lines added; want new, and its %d lines", f.Name, f.New, strings.Count(f.Diff, "\n+"), lines)
		}
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the preview made the directory: %v", err)
	}
}

// A save writes the files that differ, and nothing else, and after it the set is the directory's: no file is changed, and a second save
// after the first sees no conflict.
func TestSaveTwice(t *testing.T) {
	dir, s := githubDir(t)
	files := recipeFiles(t, "webhook-github")
	first := replace(t, files, "binding.yaml", "'^created$'", "'^deleted$'")
	rev := change(t, s, "binding.yaml", first)
	written, err := s.Save(t.Context(), rev)
	if err != nil || !slices.Equal(written, []string{"binding.yaml"}) {
		t.Fatalf("the first save: %q, %v", written, err)
	}
	want := entries(t, dir)
	if want["binding.yaml"] != first || len(want) != len(files) {
		t.Errorf("after the first save the directory holds %q", slices.Sorted(mapKeysOf(want)))
	}
	if st := stateOf(t, s, "", ""); st.Dirty || slices.ContainsFunc(st.Files, func(f FileState) bool { return f.Changed }) {
		t.Errorf("after a save the set is dirty: %+v", st.Files)
	}
	fi, err := os.Stat(filepath.Join(dir, "binding.yaml"))
	if err != nil || fi.Mode().Perm()&^0o644 != 0 || fi.Mode().Perm()&0o600 != 0o600 {
		t.Errorf("the saved file's mode: %v, %v; want 0644 less the umask", fi.Mode(), err)
	}

	second := strings.Replace(first, "'^deleted$'", "'^edited$'", 1)
	rev = change(t, s, "binding.yaml", second)
	if written, err := s.Save(t.Context(), rev); err != nil || !slices.Equal(written, []string{"binding.yaml"}) {
		t.Fatalf("the second save: %q, %v", written, err)
	}
	if got := entries(t, dir)["binding.yaml"]; got != second {
		t.Errorf("after the second save binding.yaml holds %q", got)
	}
	if written, err := s.Save(t.Context(), rev); err != nil || len(written) != 0 {
		t.Errorf("a save with nothing changed: %q, %v; want nothing written", written, err)
	}
	if _, err := s.Save(t.Context(), rev-1); !errors.Is(err, ErrStale) {
		t.Errorf("a save of an old revision: %v; want ErrStale", err)
	}
}

// A file of the set whose bytes on disk are not those read at start (or at the last save) is a conflict: changed, removed, or there
// when the set did not read it. Nothing is written, the set stays changed, and the conflicts name every such file, the files the set
// did not change among them: the set was checked against the bytes it read.
func TestSaveConflicts(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	for _, tc := range []struct {
		name  string
		start []config.File // the directory at start; nil for none, and the recipe is used
		disk  func(t *testing.T, dir string)
		want  []Conflict
	}{
		{"changed", files, func(t *testing.T, dir string) {
			writeFiles(t, dir, []config.File{{Name: "agentbackend.yaml", Data: []byte("# by hand\n")}})
		}, []Conflict{{Name: "agentbackend.yaml", Reason: ConflictChanged}}},
		{"changed, the file the set changed too", files, func(t *testing.T, dir string) {
			writeFiles(t, dir, []config.File{{Name: "binding.yaml", Data: []byte("# by hand\n")}})
		}, []Conflict{{Name: "binding.yaml", Reason: ConflictChanged}}},
		{"removed", files, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "chatconnection.yaml")); err != nil {
				t.Fatal(err)
			}
		}, []Conflict{{Name: "chatconnection.yaml", Reason: ConflictRemoved}}},
		{"replaced by a directory", files, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "chatconnection.yaml")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "chatconnection.yaml"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, []Conflict{{Name: "chatconnection.yaml", Reason: ConflictChanged}}},
		{"appeared", nil, func(t *testing.T, dir string) {
			writeFiles(t, dir, []config.File{{Name: "binding.yaml", Data: files[1].Data}})
		}, []Conflict{{Name: "binding.yaml", Reason: ConflictAppeared}}},
		{"several", files, func(t *testing.T, dir string) {
			writeFiles(t, dir, []config.File{{Name: "agentbackend.yaml", Data: nil}})
			if err := os.Remove(filepath.Join(dir, "chatconnection.yaml")); err != nil {
				t.Fatal(err)
			}
		}, []Conflict{{Name: "agentbackend.yaml", Reason: ConflictChanged}, {Name: "chatconnection.yaml", Reason: ConflictRemoved}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "kourier")
			var s *Session
			if tc.start == nil {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				s = readSet(t, dir)
				if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
					t.Fatal(err)
				}
			} else {
				writeFiles(t, dir, tc.start)
				s = readSet(t, dir)
				change(t, s, "binding.yaml", replace(t, files, "binding.yaml", "'^created$'", "'^deleted$'"))
			}
			tc.disk(t, dir)
			before := entries(t, dir)
			written, err := s.Save(t.Context(), revisionOf(t, s))
			var ce *ConflictError
			if !errors.As(err, &ce) || !reflect.DeepEqual(ce.Conflicts, tc.want) || written != nil {
				t.Fatalf("Save = %q, %v; want the conflicts %+v", written, err, tc.want)
			}
			sameEntries(t, "after a conflict", dir, before)
			if st := stateOf(t, s, "", ""); !st.Dirty {
				t.Error("after a conflict the set is not dirty")
			}
		})
	}
}

// A name that is not a plain .yaml or .yml name is refused, and nothing is written or read: a separator, a leading dot, another
// extension, and the extension in capitals, which the loader does not read.
func TestSaveRefusesANameThatIsNotPlain(t *testing.T) {
	for _, name := range []string{"sub/binding.yaml", "../binding.yaml", `sub\binding.yaml`, ".binding.yaml", ".yaml", "binding.json",
		"binding", "binding.YAML", "binding.yaml.bak", "", "nul\x00.yaml"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "kourier")
			writeFiles(t, dir, []config.File{{Name: "a.yaml", Data: []byte("# a\n")}})
			s, err := New([]config.File{{Name: "a.yaml", Data: []byte("# a\n")}, {Name: name, Data: []byte("# x\n")}}, Options{Dir: dir})
			if err != nil {
				t.Fatal(err)
			}
			rev := change(t, s, "a.yaml", "# A\n")
			before := entries(t, dir)
			if _, err := s.Save(t.Context(), rev); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
				t.Errorf("Save with a file %q: %v; want ErrRefused naming it", name, err)
			}
			if _, err := s.Preview(t.Context(), rev); !errors.Is(err, ErrRefused) {
				t.Errorf("Preview with a file %q: %v; want ErrRefused", name, err)
			}
			sameEntries(t, "after a refused name", dir, before)
		})
	}
	for _, name := range []string{"binding.yaml", "b.yml", "a-b_c.d.yaml", "x y.yaml"} {
		if err := plainName(name); err != nil {
			t.Errorf("plainName(%q) = %v; want it taken", name, err)
		}
	}
}

// A file the save would replace that is a symbolic link is refused: the save does not write through it, nor replace it. The link and
// the file it points to are as they were.
func TestSaveRefusesALink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "kourier")
	files := recipeFiles(t, "webhook-github")
	writeFiles(t, dir, files)
	elsewhere := filepath.Join(root, "elsewhere.yaml")
	if err := os.Rename(filepath.Join(dir, "binding.yaml"), elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "binding.yaml")); err != nil {
		t.Fatal(err)
	}
	s := readSet(t, dir) // the command reads through a link, as the loader does
	rev := change(t, s, "binding.yaml", replace(t, files, "binding.yaml", "'^created$'", "'^deleted$'"))
	p, err := s.Preview(t.Context(), rev)
	if err != nil || len(p.Files) != 1 || !strings.Contains(strings.Join(p.Warnings, "\n"), "binding.yaml is a symbolic link") {
		t.Errorf("the preview of a change to a link: %+v, %v; want its diff and a warning", p, err)
	}
	before := entries(t, dir)
	if _, err := s.Save(t.Context(), rev); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "binding.yaml") {
		t.Errorf("Save over a link: %v; want ErrRefused naming it", err)
	}
	sameEntries(t, "after a refused link", dir, before)
	if data, err := os.ReadFile(elsewhere); err != nil || string(data) != string(files[1].Data) {
		t.Errorf("the file the link points to: %v", err)
	}

	// A link the set does not change is left alone, and the others are saved.
	change(t, s, "binding.yaml", string(files[1].Data))
	rev = change(t, s, "agentbackend.yaml", string(files[0].Data)+"# saved\n")
	if written, err := s.Save(t.Context(), rev); err != nil || !slices.Equal(written, []string{"agentbackend.yaml"}) {
		t.Errorf("a save beside an unchanged link: %q, %v", written, err)
	}
}

// errInjected is the failure a test's file system gives.
var errInjected = errors.New("injected failure")

// testFS is the session's file system with a step made to fail, the step for which fail says so, and a hook that runs after each step
// that changes the directory and succeeds.
type testFS struct {
	osFS
	fail  func(op, from, to string) bool
	after func(op, from, to string)
	// created is told what each create is asked to keep of the file it is for.
	created func(name string, keep *owner)
	// looked, when set, runs around each lstat: before it with true, and after it with false.
	looked func(name string, before bool)
}

func (f *testFS) lstat(name string) (fs.FileInfo, error) {
	if f.looked != nil {
		f.looked(name, true)
		defer f.looked(name, false)
	}
	return f.osFS.lstat(name)
}

// step runs the step op, unless fail says it fails, and then the hook.
func (f *testFS) step(op, from, to string, do func() error) error {
	if f.fail != nil && f.fail(op, from, to) {
		return errInjected
	}
	if err := do(); err != nil {
		return err
	}
	if f.after != nil {
		f.after(op, from, to)
	}
	return nil
}

func (f *testFS) create(dir, name string, data []byte, keep *owner, pin pins) error {
	if f.created != nil {
		f.created(name, keep)
	}
	return f.step("create", name, "", func() error { return f.osFS.create(dir, name, data, keep, pin) })
}

func (f *testFS) rename(dir, from, to string, pin pins) error {
	return f.step("rename", from, to, func() error { return f.osFS.rename(dir, from, to, pin) })
}

func (f *testFS) remove(dir, name string, pin pins) error {
	return f.step("remove", name, "", func() error { return f.osFS.remove(dir, name, pin) })
}

func (f *testFS) mkdir(dir, name string, perm fs.FileMode, pin pins) error {
	return f.step("mkdir", name, "", func() error { return f.osFS.mkdir(dir, name, perm, pin) })
}

// isTemp says whether name is the new text written beside the file target, and isBackup whether it is where the old one is kept.
func isTemp(name, target string) bool {
	return strings.HasPrefix(filepath.Base(name), "."+target+".") && strings.HasSuffix(name, tempSuffix)
}

func isBackup(name, target string) bool {
	return strings.HasPrefix(filepath.Base(name), "."+target+".") && strings.HasSuffix(name, backupSuffix)
}

// A save that fails half way, at any step, leaves every file byte for byte as it was, and no file of its own behind: a write that
// fails replaces nothing, and a replacement that fails puts back the files already replaced, new files among them.
func TestSaveThatFailsHalfWay(t *testing.T) {
	files := recipeFiles(t, "webhook-github") // agentbackend.yaml, binding.yaml, chatconnection.yaml: saved in that order
	for _, tc := range []struct {
		name  string
		empty bool // the directory starts empty, and the recipe is used: every file is new
		fail  func(op, from, to string) bool
	}{
		{"the second write", false, func(op, from, _ string) bool { return op == "create" && isTemp(from, "binding.yaml") }},
		{"the last write", false, func(op, from, _ string) bool { return op == "create" && isBackup(from, "chatconnection.yaml") }},
		{"the first replacement", false, func(op, from, to string) bool {
			return op == "rename" && isTemp(from, "agentbackend.yaml") && filepath.Base(to) == "agentbackend.yaml"
		}},
		{"the second replacement", false, func(op, from, to string) bool {
			return op == "rename" && isTemp(from, "binding.yaml") && filepath.Base(to) == "binding.yaml"
		}},
		{"the last replacement", false, func(op, from, to string) bool {
			return op == "rename" && isTemp(from, "chatconnection.yaml") && filepath.Base(to) == "chatconnection.yaml"
		}},
		{"the last new file", true, func(op, from, to string) bool {
			return op == "rename" && isTemp(from, "chatconnection.yaml") && filepath.Base(to) == "chatconnection.yaml"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "kourier")
			var s *Session
			if tc.empty {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				s = readSet(t, dir)
				if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
					t.Fatal(err)
				}
			} else {
				writeFiles(t, dir, files)
				s = readSet(t, dir)
				for _, f := range files {
					change(t, s, f.Name, string(f.Data)+"# changed\n")
				}
			}
			s.fs = &testFS{fail: tc.fail}
			before := entries(t, dir)
			written, err := s.Save(t.Context(), revisionOf(t, s))
			if !errors.Is(err, errInjected) || written != nil {
				t.Fatalf("Save = %q, %v; want the injected failure", written, err)
			}
			sameEntries(t, "after a failed save", dir, before)
			if st := stateOf(t, s, "", ""); !st.Dirty {
				t.Error("after a failed save the set is not dirty")
			}

			s.fs = osFS{}
			if _, err := s.Save(t.Context(), revisionOf(t, s)); err != nil {
				t.Errorf("a save after a failed one: %v", err)
			}
		})
	}
}

// When a file cannot be put back after a failed replacement, the error says which, and where its old text is.
func TestSaveThatCannotPutAFileBack(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	dir := filepath.Join(t.TempDir(), "kourier")
	writeFiles(t, dir, files)
	s := readSet(t, dir)
	for _, f := range files {
		change(t, s, f.Name, string(f.Data)+"# changed\n")
	}
	s.fs = &testFS{fail: func(op, from, _ string) bool {
		return op == "rename" && (isTemp(from, "binding.yaml") || isBackup(from, "agentbackend.yaml"))
	}}
	_, err := s.Save(t.Context(), revisionOf(t, s))
	if !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "agentbackend.yaml could not be put back") ||
		!strings.Contains(err.Error(), ".agentbackend.yaml.") {
		t.Errorf("Save = %v; want it to name agentbackend.yaml and where its old text is", err)
	}
	got := entries(t, dir)
	if got["agentbackend.yaml"] != string(files[0].Data)+"# changed\n" || got["binding.yaml"] != string(files[1].Data) {
		t.Errorf("agentbackend.yaml holds the new text, binding.yaml the old: %q", slices.Sorted(mapKeysOf(got)))
	}
	// The copy of its old text that the error names is there, and is the only file the save left.
	var named string
	for name := range got {
		if isBackup(name, "agentbackend.yaml") && strings.Contains(err.Error(), name) {
			named = name
		}
	}
	if named == "" || got[named] != string(files[0].Data) || len(got) != len(files)+1 {
		t.Errorf("the copy of agentbackend.yaml's old text: %q in %q; want the one the error names, with the old text, and no other file",
			named, slices.Sorted(mapKeysOf(got)))
	}
}

// A directory the save cannot write in fails the save before anything is replaced, on the real file system.
func TestSaveIntoADirectoryItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes in a directory of mode 0555")
	}
	dir, s := githubDir(t)
	rev := change(t, s, "binding.yaml", "# changed\n")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	before := entries(t, dir)
	if _, err := s.Save(t.Context(), rev); err == nil || errors.Is(err, ErrRefused) {
		t.Errorf("Save into a read-only directory: %v; want a failure", err)
	}
	sameEntries(t, "after a save into a read-only directory", dir, before)
}

// A run that started without its directory makes it at the first save, mode 0755, and the loader reads what was saved as the set.
func TestSaveIntoADirectoryThatDidNotExist(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not", "yet")
	s, err := New(nil, Options{Dir: dir, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
		t.Fatal(err)
	}
	written, err := s.Save(t.Context(), 2)
	if err != nil || !slices.Equal(written, []string{"agentbackend.yaml", "binding.yaml", "chatconnection.yaml",
		"examples/cases/github/issue_comment.mention.json", "examples/cases/github/pull_request.draft.json",
		"examples/cases/github/pull_request.opened.json", ExamplesIndex}) {
		t.Fatalf("Save = %q, %v", written, err)
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&^0o755 != 0 || fi.Mode().Perm()&0o700 != 0o700 {
		t.Errorf("the directory made: %v, %v; want 0755 less the umask", fi, err)
	}
	set, err := config.Load(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	want, err := config.LoadFiles(t.Context(), recipeFiles(t, "webhook-github"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(set, want) {
		t.Error("the directory saved does not load as the recipe does")
	}
}

// A save whose context is done writes nothing.
func TestSaveWithItsContextDone(t *testing.T) {
	dir, s := githubDir(t)
	rev := change(t, s, "binding.yaml", "# changed\n")
	before := entries(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Save(ctx, rev); !errors.Is(err, context.Canceled) {
		t.Errorf("Save with its context done: %v", err)
	}
	sameEntries(t, "after a cancelled save", dir, before)
}

// A session with no directory saves nowhere, and previews nothing.
func TestSaveWithNoDirectory(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	if _, err := s.Save(t.Context(), 1); err == nil {
		t.Error("Save with no directory: no error")
	}
	if _, err := s.Preview(t.Context(), 1); err == nil {
		t.Error("Preview with no directory: no error")
	}
}

// The lines the two texts share at their start and end are left out of the comparison but for three lines of context, and the
// hunks' line numbers are the file's.
func TestDiffOfALargeFileWithOneChange(t *testing.T) {
	var old, saved strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&old, "line %d\n", i)
		if i == 2500 {
			saved.WriteString("changed\n")
		} else {
			fmt.Fprintf(&saved, "line %d\n", i)
		}
	}
	got, more, ok := unifiedDiff(diffLines([]byte(old.String())), diffLines([]byte(saved.String())))
	want := "@@ -2497,7 +2497,7 @@\n line 2497\n line 2498\n line 2499\n-line 2500\n+changed\n line 2501\n line 2502\n line 2503\n"
	if got != want || more != 0 || !ok {
		t.Errorf("diff = %q, %d, %v; want %q", got, more, ok, want)
	}
	// Lines added at the end, and taken from the start.
	got, _, _ = unifiedDiff(diffLines([]byte("a\nb\nc\nd\ne\n")), diffLines([]byte("b\nc\nd\ne\nf\n")))
	if want := "@@ -1,5 +1,5 @@\n-a\n b\n c\n d\n e\n+f\n"; got != want {
		t.Errorf("diff = %q, want %q", got, want)
	}
}

// repeated is n lines made of 100 short distinct lines, in the order order gives the line at i: the shape on which the diff's matcher
// is worse than quadratic.
func repeated(n int, order func(i int) int) []byte {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "k%02d\n", order(i))
	}
	return []byte(b.String())
}

// Past MaxDiffWork a file is not compared line by line: the preview gives its line counts, at once, and the save still writes it. At
// it the diff is given.
func TestDiffPastItsWork(t *testing.T) {
	perm := func(i int) int { return (i*37 + 11) % 100 }
	cycle := func(i int) int { return i % 100 }
	n := int(math.Sqrt(MaxDiffWork)) // every line of the pairs below differs from the one beside it, the first and the last among them
	if n*n != MaxDiffWork {
		t.Fatalf("MaxDiffWork, %d, is not a square: the pairs below are not at it", MaxDiffWork)
	}
	if got, _, ok := unifiedDiff(diffLines(repeated(n, cycle)), diffLines(repeated(n, perm))); !ok || !strings.HasPrefix(got, fmt.Sprintf("@@ -1,%d +1,%d @@", n, n)) {
		t.Errorf("at the work: ok %v, diff starts %q", ok, got[:min(len(got), 40)])
	}
	if got, more, ok := unifiedDiff(diffLines(repeated(n, cycle)), diffLines(repeated(n+1, perm))); ok || got != "" || more != 0 {
		t.Errorf("one line past the work: %d bytes, %d more, ok %v; want no diff", len(got), more, ok)
	}
	// Eight times the lines on each side: 64 times the work, which the matcher takes seconds over.
	old, saved := repeated(8*n, cycle), repeated(8*n, perm)
	if got, more, ok := unifiedDiff(diffLines(old), diffLines(saved)); ok || got != "" || more != 0 {
		t.Errorf("past the work: %d bytes, %d more, ok %v; want no diff", len(got), more, ok)
	}

	// A file too large to compare in a preview, which the save writes; and, beside it, one that is compared.
	dir := filepath.Join(t.TempDir(), "kourier")
	writeFiles(t, dir, []config.File{{Name: "large.yaml", Data: old}, {Name: "small.yaml", Data: []byte("a: 1\n")}})
	s := readSet(t, dir)
	change(t, s, "large.yaml", string(saved))
	rev := change(t, s, "small.yaml", "a: 2\n")
	p, err := s.Preview(t.Context(), rev)
	if err != nil {
		t.Fatal(err)
	}
	want := []FileDiff{
		{Name: "large.yaml", TooLarge: true, OldLines: 8 * n, NewLines: 8 * n},
		{Name: "small.yaml", Diff: "@@ -1 +1 @@\n-a: 1\n+a: 2\n", OldLines: 1, NewLines: 1},
	}
	if !slices.Equal(p.Files, want) {
		t.Errorf("the preview's files: %+v; want %+v", p.Files, want)
	}
	if written, err := s.Save(t.Context(), rev); err != nil || !slices.Equal(written, []string{"large.yaml", "small.yaml"}) {
		t.Errorf("the save of a file too large to compare: %q, %v", written, err)
	}
	sameEntries(t, "after the save", dir, map[string]string{"large.yaml": string(saved), "small.yaml": "a: 2\n"})
}

// A preview whose context is done stops between files.
func TestPreviewWithItsContextDone(t *testing.T) {
	_, s := githubDir(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Preview(ctx, revisionOf(t, s)); !errors.Is(err, context.Canceled) {
		t.Errorf("Preview with its context done: %v", err)
	}
}

// describe says what dir holds of the files old and saved name: for each name, in order, "old", "new", or "missing"; then how many
// files the save wrote beside them. It fails the test on any other entry: one of a name, with other bytes, or a file beside that is
// not the save's.
func describe(t *testing.T, dir string, names []string, old, saved map[string]string) string {
	t.Helper()
	got := entries(t, dir)
	var parts []string
	for _, n := range names {
		text, there := got[n]
		switch {
		case !there:
			parts = append(parts, "missing")
		case text == old[n]:
			parts = append(parts, "old")
		case text == saved[n]:
			parts = append(parts, "new")
		default:
			t.Errorf("%s holds neither its old text nor its new one", n)
		}
		delete(got, n)
	}
	for n := range got {
		if !strings.HasPrefix(n, ".") || !strings.HasSuffix(n, tempSuffix) && !strings.HasSuffix(n, backupSuffix) {
			t.Errorf("the directory holds %s, which the save did not write", n)
		}
	}
	return strings.Join(parts, " ") + fmt.Sprintf(" +%d", len(got))
}

// A save never leaves a file's name empty: after each step that changes the directory, every file that existed is there, with its
// old text or its new one. A stop at any step (the process dying) leaves the files all old, or the first ones in the save's order new
// and the rest old, with the files written beside them; the steps are named here in order.
func TestSaveStepByStep(t *testing.T) {
	files := recipeFiles(t, "webhook-github") // agentbackend.yaml, binding.yaml, chatconnection.yaml: saved in that order
	names := []string{"agentbackend.yaml", "binding.yaml", "chatconnection.yaml"}
	for _, tc := range []struct {
		name string
		fail func(op, from, to string) bool
		want []string
	}{
		{"a save", nil, []string{
			"old old old +1", "old old old +2", // agentbackend.yaml: the new text, then the copy of the old one
			"old old old +3", "old old old +4",
			"old old old +5", "old old old +6",
			"new old old +5", "new new old +4", "new new new +3", // each new text moved onto its name
			"new new new +2", "new new new +1", "new new new +0", // the copies removed
		}},
		{"a save whose last replacement fails", func(op, from, _ string) bool {
			return op == "rename" && isTemp(from, "chatconnection.yaml")
		}, []string{
			"old old old +1", "old old old +2", "old old old +3", "old old old +4", "old old old +5", "old old old +6",
			"new old old +5", "new new old +4",
			"new old old +3", "old old old +2", // put back from the copies, the last first
			"old old old +1", "old old old +0", // the last file's new text and copy removed
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "kourier")
			writeFiles(t, dir, files)
			s := readSet(t, dir)
			old, saved := map[string]string{}, map[string]string{}
			for _, f := range files {
				old[f.Name], saved[f.Name] = string(f.Data), string(f.Data)+"# changed\n"
				change(t, s, f.Name, saved[f.Name])
			}
			var got []string
			s.fs = &testFS{fail: tc.fail, after: func(string, string, string) {
				got = append(got, describe(t, dir, names, old, saved))
			}}
			_, err := s.Save(t.Context(), revisionOf(t, s))
			if (err == nil) != (tc.fail == nil) {
				t.Errorf("Save: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the directory after each step:\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// A save keeps the permission bits of each file it replaces, in its new text and in the copy of its old one; a new file is 0644 less
// the umask.
func TestSaveKeepsAFilesMode(t *testing.T) {
	for _, mode := range []fs.FileMode{0o600, 0o640, 0o644, 0o664} {
		t.Run(mode.String(), func(t *testing.T) {
			dir, s := githubDir(t)
			path := filepath.Join(dir, "binding.yaml")
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			rev := change(t, s, "binding.yaml", "# changed\n")
			fi, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			want := owner{perm: mode, gid: int(fi.Sys().(*syscall.Stat_t).Gid)}
			var copies []fs.FileMode
			s.fs = &testFS{created: func(name string, keep *owner) {
				if keep == nil || *keep != want {
					t.Errorf("create %s is asked to keep %+v; want %+v", filepath.Base(name), keep, want)
				}
			}, after: func(op, from, _ string) {
				if op == "create" {
					fi, err := os.Lstat(from)
					if err != nil {
						t.Fatal(err)
					}
					copies = append(copies, fi.Mode().Perm())
				}
			}}
			if _, err := s.Save(t.Context(), rev); err != nil {
				t.Fatal(err)
			}
			if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
				t.Errorf("binding.yaml after the save: %v, %v; want %v", fi.Mode(), err, mode)
			}
			if !slices.Equal(copies, []fs.FileMode{mode, mode}) {
				t.Errorf("the files written beside it: %v; want %v twice", copies, mode)
			}
		})
	}
}

// A file that changes on disk while the save writes beside the files is seen by the second read: nothing is replaced, and the save's
// own files are removed.
func TestSaveSeesAChangeWhileItWrites(t *testing.T) {
	dir, s := githubDir(t)
	files := recipeFiles(t, "webhook-github")
	for _, f := range files {
		change(t, s, f.Name, string(f.Data)+"# changed\n")
	}
	creates := 0
	s.fs = &testFS{after: func(op, _, _ string) {
		if op == "create" {
			if creates++; creates == 6 { // the last file written beside
				writeFiles(t, dir, []config.File{{Name: "agentbackend.yaml", Data: []byte("# by hand\n")}})
			}
		}
	}}
	want := map[string]string{"agentbackend.yaml": "# by hand\n", "binding.yaml": string(files[1].Data), "chatconnection.yaml": string(files[2].Data)}
	_, err := s.Save(t.Context(), revisionOf(t, s))
	var ce *ConflictError
	if !errors.As(err, &ce) || len(ce.Conflicts) != 1 || ce.Conflicts[0] != (Conflict{Name: "agentbackend.yaml", Reason: ConflictChanged}) {
		t.Fatalf("Save = %v; want the conflict of agentbackend.yaml", err)
	}
	sameEntries(t, "after a change while the save wrote", dir, want)
}

// A run that started without its directory makes it, and a save that fails removes it; parents it made stay. A directory that appeared
// meanwhile is not the save's, and stays.
func TestSaveMakesItsDirectoryOnlyWhenItSaves(t *testing.T) {
	for _, tc := range []struct {
		name     string
		appeared bool // before the save, or (late) between its look and its mkdir
		late     bool
	}{{"made by the save", false, false}, {"there before the save", true, false}, {"made as the save made it", true, true}} {
		appeared := tc.appeared
		root := t.TempDir()
		dir := filepath.Join(root, "parent", "kourier")
		s, err := New(nil, Options{Dir: dir, Create: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
			t.Fatal(err)
		}
		if appeared && !tc.late {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		s.fs = &testFS{fail: func(op, from, _ string) bool {
			if op == "mkdir" && tc.late {
				if err := os.Mkdir(from, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			return op == "create"
		}}
		if _, err := s.Save(t.Context(), 2); !errors.Is(err, errInjected) {
			t.Fatalf("Save = %v", err)
		}
		_, err = os.Lstat(dir)
		if there := err == nil; there != appeared {
			t.Errorf("%s: after a failed save it is there %v", tc.name, there)
		}
		if _, err := os.Lstat(filepath.Dir(dir)); err != nil {
			t.Errorf("the parent made: %v", err)
		}
	}
}

// The system's create refuses a name that is there, a file or a link that points nowhere, and leaves it as it was.
func TestCreateRefusesWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	file, link := filepath.Join(dir, "there.yaml"), filepath.Join(dir, "link.yaml")
	if err := os.WriteFile(file, []byte("# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "nowhere"), link); err != nil {
		t.Fatal(err)
	}
	before := entries(t, dir)
	for _, name := range []string{file, link} {
		if err := (osFS{}).create(dir, name, []byte("# new\n"), nil, nil); !errors.Is(err, fs.ErrExist) {
			t.Errorf("create over %s: %v; want fs.ErrExist", filepath.Base(name), err)
		}
	}
	sameEntries(t, "after a refused create", dir, before)
	if _, err := os.Lstat(filepath.Join(dir, "nowhere")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("create followed the link")
	}
}

// A file made for one that exists is opened with no access for anyone but its owner, whatever the bits it is to keep; a new file with
// newFileMode.
func TestOpenMode(t *testing.T) {
	if got := openMode(nil); got != newFileMode {
		t.Errorf("openMode(nil) = %v", got)
	}
	for perm := fs.FileMode(0); perm <= 0o777; perm++ {
		if got := openMode(&owner{perm: perm, gid: -1}); got&^perm != 0 || got&0o077 != 0 {
			t.Fatalf("openMode(%v) = %v: wider than it, or open to others", perm, got)
		}
	}
}

// The system's create opens a file that keeps the bits of one that exists with no access for anyone but its owner: what it is when
// another user could first open it.
func TestCreateOpensNarrow(t *testing.T) {
	dir := t.TempDir()
	for _, perm := range []fs.FileMode{0o600, 0o640, 0o644, 0o664} {
		var opened fs.FileMode
		o := osFS{openFile: func(root *os.Root, name string, flag int, mode fs.FileMode) (*os.File, error) {
			f, err := root.OpenFile(name, flag, mode)
			if err == nil {
				fi, serr := f.Stat()
				if serr != nil {
					t.Fatal(serr)
				}
				opened = fi.Mode().Perm()
			}
			return f, err
		}}
		name := filepath.Join(dir, perm.String())
		if err := o.create(dir, name, []byte("# kept\n"), &owner{perm: perm, gid: -1}, nil); err != nil {
			t.Fatal(err)
		}
		if opened&^perm != 0 || opened&0o077 != 0 {
			t.Errorf("a file to keep %v was opened %v", perm, opened)
		}
	}
}

// The system's create keeps the permission bits and the group it is given; a group it cannot give (one the test's user is not in)
// leaves the file with no group access, and the others' bits as they were.
func TestCreateKeepsTheOwner(t *testing.T) {
	dir := t.TempDir()
	own, foreign := os.Getgid(), -1 // foreign is a group the test's user is not in; root is in every group
	if os.Geteuid() != 0 {
		groups, err := os.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		for g := 54321; foreign < 0; g++ {
			if g != own && !slices.Contains(groups, g) {
				foreign = g
			}
		}
	}
	for i, tc := range []struct {
		perm    fs.FileMode
		gid     int
		foreign bool
		want    fs.FileMode
	}{
		{0o640, own, false, 0o640},
		{0o600, own, false, 0o600},
		{0o664, -1, false, 0o664},
		{0o640, foreign, true, 0o600},
		{0o604, foreign, true, 0o604},
		{0o600, foreign, true, 0o600},
	} {
		if tc.foreign && foreign < 0 {
			continue
		}
		name := filepath.Join(dir, fmt.Sprintf("f%d", i))
		if err := (osFS{}).create(dir, name, []byte("# kept\n"), &owner{perm: tc.perm, gid: tc.gid}, nil); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		gid := int(fi.Sys().(*syscall.Stat_t).Gid)
		if fi.Mode().Perm() != tc.want || !tc.foreign && tc.gid >= 0 && gid != tc.gid || tc.foreign && gid == foreign {
			t.Errorf("create keeping %v and group %d: mode %v, group %d; want mode %v", tc.perm, tc.gid, fi.Mode().Perm(), gid, tc.want)
		}
	}
}

// A file of the directory that cannot be read is a refusal of the preview and the save that names it, and the kind of failure, and
// no path.
func TestAFileThatCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	dir, s := githubDir(t)
	rev := change(t, s, "binding.yaml", "# changed\n")
	path := filepath.Join(dir, "chatconnection.yaml")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	_, perr := s.Preview(t.Context(), rev)
	_, serr := s.Save(t.Context(), rev)
	for what, err := range map[string]error{"Preview": perr, "Save": serr} {
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "chatconnection.yaml in the directory cannot be read (permission denied)") ||
			strings.Contains(err.Error(), dir) {
			t.Errorf("%s = %v; want a refusal naming the file and no path", what, err)
		}
	}
}

// A name as long as a file system takes is saved: the files written beside it hold only its start.
func TestSaveALongName(t *testing.T) {
	name := strings.Repeat("é", 100) + strings.Repeat("a", 50) + ".yaml" // 255 bytes
	if len(name) != 255 {
		t.Fatalf("the name is %d bytes", len(name))
	}
	dir := filepath.Join(t.TempDir(), "kourier")
	writeFiles(t, dir, []config.File{{Name: name, Data: []byte("# a\n")}})
	s := readSet(t, dir)
	rev := change(t, s, name, "# b\n")
	var beside []string
	s.fs = &testFS{after: func(op, from, _ string) {
		if op == "create" {
			beside = append(beside, filepath.Base(from))
		}
	}}
	if _, err := s.Save(t.Context(), rev); err != nil {
		t.Fatal(err)
	}
	for _, b := range beside {
		if len(b) > 255 || !utf8.ValidString(b) {
			t.Errorf("a file written beside: %d bytes, valid UTF-8 %v", len(b), utf8.ValidString(b))
		}
	}
}

// An edit of a Binding's form is in the preview's diff, and the save writes the file as the edit left it.
func TestSaveAfterAFormEdit(t *testing.T) {
	const action = "spec.chat.triggers[0].match.action"
	dir, s := githubDir(t)
	rev, err := s.Apply(t.Context(), revisionOf(t, s), editOf(githubBindingID, Edit{Op: SetScalar, Path: action, Value: Quoted("^closed$")}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Preview(t.Context(), rev)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Name != "binding.yaml" || !strings.Contains(p.Files[0].Diff, "\n+") ||
		!strings.Contains(p.Files[0].Diff, "^closed$") {
		t.Fatalf("the preview after the edit: %+v", p.Files)
	}
	if written, err := s.Save(t.Context(), rev); err != nil || !slices.Equal(written, []string{"binding.yaml"}) {
		t.Fatalf("Save = %q, %v", written, err)
	}
	var edited string
	for _, f := range s.files {
		if f.Name == "binding.yaml" {
			edited = string(f.Data)
		}
	}
	if got := entries(t, dir)["binding.yaml"]; got != edited || !strings.Contains(got, "^closed$") {
		t.Errorf("binding.yaml on disk is not the edited text:\n%s", got)
	}
}

// An object added on the page is a file the directory lacks: the preview lists it as new, and the save writes it with the session's
// bytes, under the name the add gave it.
func TestSaveAfterAnAdd(t *testing.T) {
	dir, s := githubDir(t)
	add := Add{Kind: kindChatConnection, Variant: "webhook-github", Name: "other", Namespace: "acme-webhooks"}
	rev, err := s.Apply(t.Context(), revisionOf(t, s), Change{Add: &add})
	if err != nil {
		t.Fatal(err)
	}
	before := entries(t, dir)
	var name string
	var data []byte
	for _, f := range s.files {
		if _, there := before[f.Name]; !there {
			name, data = f.Name, f.Data
		}
	}
	if name != "chatconnection-other.yaml" {
		t.Fatalf("the added file is %q", name)
	}
	p, err := s.Preview(t.Context(), rev)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Name != name || !p.Files[0].New || p.Files[0].OldLines != 0 || p.Files[0].Conflict != "" {
		t.Fatalf("the preview after the add: %+v", p.Files)
	}
	if written, err := s.Save(t.Context(), rev); err != nil || !slices.Equal(written, []string{name}) {
		t.Fatalf("Save = %q, %v", written, err)
	}
	if got := entries(t, dir)[name]; got != string(data) {
		t.Errorf("%s on disk is not the session's text:\n%s", name, got)
	}
}

// Once the directory holds a file the session read or saved, no recipe and no empty start takes the set's place: each is refused with
// a reason that names the way to another set, the set and its revision are as they were, and the directory is byte for byte the same.
func TestReplacementRefusedOnceTheDirectoryHoldsTheSet(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setUp func(t *testing.T) (string, *Session)
	}{
		{"files read at start", githubDir},
		{"files saved", func(t *testing.T) (string, *Session) {
			dir := filepath.Join(t.TempDir(), "not", "yet")
			s, err := New(nil, Options{Dir: dir, Create: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Save(t.Context(), 2); err != nil {
				t.Fatal(err)
			}
			return dir, s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, s := tc.setUp(t)
			before, rev := entries(t, dir), revisionOf(t, s)
			if st := stateOf(t, s, "", ""); st.Replaceable || st.Recipes != nil || st.Recipe != "" {
				t.Errorf("replaceable %v, %d recipes, recipe %q; want false, none, none", st.Replaceable, len(st.Recipes), st.Recipe)
			}
			for _, c := range []Change{{UseRecipe: "sre-triage"}, {UseRecipe: "webhook-github"}, {EmptySet: true}} {
				_, err := s.Apply(t.Context(), rev, c)
				if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "--config") {
					t.Errorf("%+v = %v; want ErrRefused, naming --config", c, err)
				}
			}
			if got := revisionOf(t, s); got != rev {
				t.Errorf("revision %d after the refusals; want %d", got, rev)
			}
			if after := entries(t, dir); !maps.Equal(after, before) {
				t.Errorf("the directory changed: %q, then %q", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
			}
		})
	}
}

// A save and a recipe sent at once never both happen: the recipe looks at the files the session saved under the lock it changes the set
// under, so it sees a save that came first and is refused, or comes first and the save, of the revision before it, is stale.
func TestReplacementAndSaveExcludeEachOther(t *testing.T) {
	for i := range 20 {
		dir := filepath.Join(t.TempDir(), "kourier")
		s, err := New(nil, Options{Dir: dir, Create: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var saveErr, useErr error
		wg.Go(func() { _, saveErr = s.Save(t.Context(), 2) })
		wg.Go(func() { _, useErr = s.Apply(t.Context(), 2, Change{UseRecipe: "sre-triage"}) })
		wg.Wait()
		switch {
		case saveErr == nil && useErr == nil:
			t.Fatalf("run %d: the save and the recipe both happened", i)
		case saveErr == nil && !errors.Is(useErr, ErrRefused), useErr == nil && !errors.Is(saveErr, ErrStale):
			t.Fatalf("run %d: save %v, recipe %v; want one done and the other refused or stale", i, saveErr, useErr)
		}
	}
}

// OnDisk says whether any file of the set was read from the directory or saved to it, so that the page tells a set not saved yet
// from one changed since it was. A recipe or an empty start in a directory that does not exist yet is not on disk, and changed; a
// save puts it there, and an edit after it changes a set on disk. A set read from the directory is on disk from the start.
func TestOnDisk(t *testing.T) {
	type says struct{ onDisk, dirty bool }
	of := func(s *Session) says {
		st := stateOf(t, s, "", "")
		return says{st.OnDisk, st.Dirty}
	}
	t.Run("a recipe, then a save", func(t *testing.T) {
		s, err := New(nil, Options{Dir: filepath.Join(t.TempDir(), "kourier"), Create: true})
		if err != nil {
			t.Fatal(err)
		}
		if got := of(s); got != (says{false, false}) {
			t.Errorf("an empty set in no directory: %+v; want not on disk, not changed", got)
		}
		if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "custom-bot-trigger"}); err != nil {
			t.Fatal(err)
		}
		if got := of(s); got != (says{false, true}) {
			t.Errorf("a recipe just used: %+v; want not on disk, changed", got)
		}
		if _, err := s.Save(t.Context(), revisionOf(t, s)); err != nil {
			t.Fatal(err)
		}
		if got := of(s); got != (says{true, false}) {
			t.Errorf("after a save: %+v; want on disk, not changed", got)
		}
		text := textOf(t, stateOf(t, s, "", ""), "binding.yaml")
		change(t, s, "binding.yaml", strings.Replace(text, "CREPLACECI", "C0123ABCD", 1))
		if got := of(s); got != (says{true, true}) {
			t.Errorf("an edit after a save: %+v; want on disk, changed", got)
		}
	})
	t.Run("an empty start", func(t *testing.T) {
		s, err := New(nil, Options{Dir: filepath.Join(t.TempDir(), "kourier"), Create: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{EmptySet: true}); err != nil {
			t.Fatal(err)
		}
		mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), kindChatConnection, "webhook-github"), nil), "the connection")
		if got := of(s); got != (says{false, true}) {
			t.Errorf("an empty start with a connection added: %+v; want not on disk, changed", got)
		}
	})
	t.Run("a directory read", func(t *testing.T) {
		_, s := githubDir(t)
		if got := of(s); got != (says{true, false}) {
			t.Errorf("a set read from the directory: %+v; want on disk, not changed", got)
		}
		text := textOf(t, stateOf(t, s, "", ""), "binding.yaml")
		change(t, s, "binding.yaml", strings.Replace(text, "'^created$'", "'^deleted$'", 1))
		if got := of(s); got != (says{true, true}) {
			t.Errorf("a set read and edited: %+v; want on disk, changed", got)
		}
	})
}
