package authoring

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// keptName is the name the webhook-github recipe's Binding gives an event kept as "mine", and keptCaseFile its file.
const (
	keptName     = "github-reviews/mine"
	keptCaseFile = "examples/cases/" + keptName + ".json"
)

// tree returns every entry under dir by its path from dir, as entries does for dir alone: a file's bytes, a link's target after
// "-> ", a directory as "/". Nothing past a link is read.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			out[rel] = "-> " + target
			return err
		case d.IsDir():
			out[rel] = "/"
			return nil
		}
		data, err := os.ReadFile(path)
		out[rel] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// sameTree fails the test unless dir holds exactly want, as tree gives it.
func sameTree(t *testing.T, what, dir string, want map[string]string) {
	t.Helper()
	if got := tree(t, dir); !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the directory holds %q, want %q", what, slices.Sorted(mapKeysOf(got)), slices.Sorted(mapKeysOf(want)))
	}
}

// readKeptDir reads the set of dir and its kept example events, as the command reads them, and returns a session over them that saves
// into dir.
func readKeptDir(t *testing.T, dir string) *Session {
	t.Helper()
	plain := readSet(t, dir)
	var files []config.File
	for name, data := range tree(t, filepath.Join(dir, ExamplesDir)) {
		if data != "/" {
			files = append(files, config.File{Name: ExamplesDir + "/" + name, Data: []byte(data)})
		}
	}
	s, err := New(plain.files, Options{Dir: dir, Examples: Examples{Files: files}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// keptDir is a directory of the webhook-github recipe with one event kept as "mine" and saved, and a session over it.
func keptDir(t *testing.T) (string, *Session) {
	t.Helper()
	dir, s := githubDir(t)
	keep(t, s, openedEvent(t), githubBindingID, "mine")
	if _, err := s.Save(t.Context(), revisionOf(t, s)); err != nil {
		t.Fatal(err)
	}
	return dir, readKeptDir(t, dir)
}

// A save writes a kept event's files under examples/, making the directories they need with the mode of the set's directory, and
// try --examples reads them back as kept; a removal removes the event's file and rewrites the index, and nothing else.
func TestSaveKeptEvents(t *testing.T) {
	dir, s := githubDir(t)
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	keep(t, s, openedEvent(t), githubBindingID, "mine")
	p, err := s.Preview(t.Context(), revisionOf(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if got := previewNames(p); !slices.Equal(got, []string{keptCaseFile, ExamplesIndex}) || !p.Files[0].New || !p.Files[1].New ||
		len(p.Warnings) != 0 {
		t.Fatalf("the preview of a keep: %q, warnings %q", got, p.Warnings)
	}
	written, err := s.Save(t.Context(), revisionOf(t, s))
	if err != nil || !slices.Equal(written, []string{keptCaseFile, ExamplesIndex}) {
		t.Fatalf("Save = %q, %v", written, err)
	}
	for _, d := range []string{"examples", "examples/cases", "examples/cases/github-reviews"} {
		fi, err := os.Lstat(filepath.Join(dir, d))
		if err != nil || !fi.IsDir() || fi.Mode().Perm()&^0o750 != 0 {
			t.Errorf("%s: %v, %v; want a directory no wider than the set's", d, fi, err)
		}
	}
	if st := stateOf(t, s, "", ""); st.Dirty {
		t.Error("after a save the set is dirty")
	}
	kept, err := tryout.Kept(os.DirFS(filepath.Join(dir, ExamplesDir)))
	if err != nil || len(kept) != 1 || kept[0].Name != keptName {
		t.Fatalf("try --examples reads %+v, %v", kept, err)
	}
	if written, err := s.Save(t.Context(), revisionOf(t, s)); err != nil || len(written) != 0 {
		t.Errorf("a second save: %q, %v; want nothing written", written, err)
	}

	s = readKeptDir(t, dir)
	before := tree(t, dir)
	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: keptName}}); err != nil {
		t.Fatal(err)
	}
	p, err = s.Preview(t.Context(), revisionOf(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if got := previewNames(p); !slices.Equal(got, []string{keptCaseFile, ExamplesIndex}) || !p.Files[0].Removed || p.Files[1].Removed ||
		!strings.HasPrefix(p.Files[0].Diff, "@@ -1 +0,0 @@") {
		t.Fatalf("the preview of a removal: %+v", p.Files)
	}
	written, err = s.Save(t.Context(), revisionOf(t, s))
	if err != nil || !slices.Equal(written, []string{keptCaseFile, ExamplesIndex}) {
		t.Fatalf("Save of a removal = %q, %v", written, err)
	}
	after := tree(t, dir)
	delete(before, keptCaseFile)
	before[ExamplesIndex] = after[ExamplesIndex]
	if !reflect.DeepEqual(after, before) {
		t.Errorf("after the removal the directory holds %q; want %q", slices.Sorted(mapKeysOf(after)), slices.Sorted(mapKeysOf(before)))
	}
}

// A link, or a file where a directory should be, anywhere on the path of a kept event's file is refused by the save, which writes
// nothing, in the directory or out of it, and the preview says why.
func TestSaveRefusesALinkUnderExamples(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saved bool // the event was kept and saved first; it is then removed, so that the save removes its file
		make  func(t *testing.T, dir, outside string)
		want  string
	}{
		{"examples is a link", false, func(t *testing.T, dir, outside string) {
			symlink(t, outside, filepath.Join(dir, "examples"))
		}, "examples is a symbolic link, or not a directory"},
		{"cases is a link", false, func(t *testing.T, dir, outside string) {
			mkdir(t, filepath.Join(dir, "examples"))
			symlink(t, outside, filepath.Join(dir, "examples", "cases"))
		}, "examples/cases is a symbolic link, or not a directory"},
		{"a Binding's directory is a file", false, func(t *testing.T, dir, _ string) {
			mkdir(t, filepath.Join(dir, "examples", "cases"))
			if err := os.WriteFile(filepath.Join(dir, "examples", "cases", "github-reviews"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "examples/cases/github-reviews is a symbolic link, or not a directory"},
		{"the index is a link", false, func(t *testing.T, dir, outside string) {
			mkdir(t, filepath.Join(dir, "examples"))
			symlink(t, filepath.Join(outside, "index.yaml"), filepath.Join(dir, "examples", "index.yaml"))
		}, "examples/index.yaml is a symbolic link"},
		{"a removed event's file became a link", true, func(t *testing.T, dir, outside string) {
			path := filepath.Join(dir, filepath.FromSlash(keptCaseFile))
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			symlink(t, filepath.Join(outside, "index.yaml"), path)
		}, keptCaseFile + " is a symbolic link"},
		{"a saved directory became a link", true, func(t *testing.T, dir, outside string) {
			path := filepath.Join(dir, "examples", "cases")
			if err := os.Rename(path, filepath.Join(t.TempDir(), "moved")); err != nil {
				t.Fatal(err)
			}
			symlink(t, outside, path)
		}, "examples/cases is a symbolic link, or not a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dir string
			var s *Session
			if tc.saved {
				dir, s = keptDir(t)
				if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: keptName}}); err != nil {
					t.Fatal(err)
				}
			} else {
				dir, s = githubDir(t)
				keep(t, s, openedEvent(t), githubBindingID, "mine")
			}
			outside := t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "index.yaml"), []byte("samples: []\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			tc.make(t, dir, outside)
			before, beforeOutside := tree(t, dir), tree(t, outside)
			p, err := s.Preview(t.Context(), revisionOf(t, s))
			if err != nil || !slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.Contains(w, tc.want) }) {
				t.Errorf("Preview = %q, %v; want a warning that says %q", p.Warnings, err, tc.want)
			}
			written, err := s.Save(t.Context(), revisionOf(t, s))
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), tc.want) || written != nil {
				t.Errorf("Save = %q, %v; want a refusal that says %q", written, err, tc.want)
			}
			sameTree(t, "after a refused save", dir, before)
			sameTree(t, "out of the directory after a refused save", outside, beforeOutside)
		})
	}
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, name string) {
	t.Helper()
	if err := os.MkdirAll(name, 0o755); err != nil {
		t.Fatal(err)
	}
}

// A kept event's file that changed, appeared or went since it was read is a conflict of the save, which names it and writes nothing.
func TestSaveKeptConflicts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		file   string
		reason string
		make   func(t *testing.T, dir string)
	}{
		{"the index changed", ExamplesIndex, ConflictChanged, func(t *testing.T, dir string) {
			appendTo(t, filepath.Join(dir, ExamplesDir, "index.yaml"), "# mine\n")
		}},
		{"the event's file went", keptCaseFile, ConflictRemoved, func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(keptCaseFile))); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, s := keptDir(t)
			if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: keptName}}); err != nil {
				t.Fatal(err)
			}
			tc.make(t, dir)
			before := tree(t, dir)
			_, err := s.Save(t.Context(), revisionOf(t, s))
			var ce *ConflictError
			if !errors.As(err, &ce) || !slices.Contains(ce.Conflicts, Conflict{Name: tc.file, Reason: tc.reason}) {
				t.Errorf("Save = %v; want a conflict of %s, %s", err, tc.file, tc.reason)
			}
			sameTree(t, "after a conflict", dir, before)
		})
	}

	dir, s := githubDir(t)
	keep(t, s, openedEvent(t), githubBindingID, "mine")
	mkdir(t, filepath.Join(dir, "examples"))
	if err := os.WriteFile(filepath.Join(dir, ExamplesIndex), []byte("samples: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var ce *ConflictError
	if _, err := s.Save(t.Context(), revisionOf(t, s)); !errors.As(err, &ce) ||
		!slices.Contains(ce.Conflicts, Conflict{Name: ExamplesIndex, Reason: ConflictAppeared}) {
		t.Errorf("Save over an index that appeared: %v", err)
	}
}

func appendTo(t *testing.T, name, text string) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, append(data, text...), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A save of kept events that fails at any step leaves the directory as it was, the directories it made and the file it removed
// included, and none of its own files behind.
func TestSaveKeptFailsHalfWay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saved bool // a second event is kept beside one saved, and the saved one removed
		fail  func(op, from, to string) bool
	}{
		{"making a directory", false, func(op, from, _ string) bool { return op == "mkdir" && filepath.Base(from) == "github-reviews" }},
		{"writing the event's file", false, func(op, from, _ string) bool { return op == "create" && isTemp(from, "mine.json") }},
		{"placing the event's file", false, func(op, from, _ string) bool { return op == "rename" && isTemp(from, "mine.json") }},
		{"placing the index", false, func(op, from, _ string) bool { return op == "rename" && isTemp(from, "index.yaml") }},
		{"removing the removed event's file", true, func(op, from, _ string) bool {
			return op == "rename" && filepath.Base(from) == "mine.json"
		}},
		{"placing the new event's file after the removal", true, func(op, from, _ string) bool {
			return op == "rename" && isTemp(from, "yours.json")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dir string
			var s *Session
			if tc.saved {
				dir, s = keptDir(t)
				keep(t, s, openedEvent(t), githubBindingID, "yours")
				if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: keptName}}); err != nil {
					t.Fatal(err)
				}
			} else {
				dir, s = githubDir(t)
				keep(t, s, openedEvent(t), githubBindingID, "mine")
			}
			before := tree(t, dir)
			s.fs = &testFS{fail: tc.fail}
			written, err := s.Save(t.Context(), revisionOf(t, s))
			if !errors.Is(err, errInjected) || written != nil {
				t.Fatalf("Save = %q, %v; want the injected failure", written, err)
			}
			sameTree(t, "after a failed save", dir, before)
			if !stateOf(t, s, "", "").Dirty {
				t.Error("after a failed save the set is not dirty")
			}
			s.fs = osFS{}
			if _, err := s.Save(t.Context(), revisionOf(t, s)); err != nil {
				t.Fatalf("a save after a failed one: %v", err)
			}
			want := []string{"github-reviews/mine"}
			if tc.saved {
				want = []string{"github-reviews/yours"}
			}
			kept, err := tryout.Kept(os.DirFS(filepath.Join(dir, ExamplesDir)))
			if err != nil || len(kept) != 1 || kept[0].Name != want[0] {
				t.Errorf("after the save try --examples reads %+v, %v; want %q", kept, err, want)
			}
		})
	}
}

// A save writes no file of the kept events while they did not read at start, and no name of theirs that is not one of a kept event's.
func TestSaveKeptNames(t *testing.T) {
	for _, name := range []string{ExamplesIndex, "examples/cases/a.yaml", "examples/cases/a/b-c_d.e.json"} {
		if err := examplesName(name); err != nil {
			t.Errorf("examplesName(%q) = %v", name, err)
		}
	}
	for _, name := range []string{"examples/other.yaml", "examples/cases/../x.json", "examples/cases/.x.json", "examples/cases/a//b.json",
		"examples/cases/a.yml", "examples/cases/a b.json", "examples/cases/", "index.yaml", "examples/cases/a/./b.json", "examples\\cases\\a.json"} {
		if err := examplesName(name); err == nil {
			t.Errorf("examplesName(%q) is not an error", name)
		}
	}
}

// A kept event's file that appeared on disk since the start, with the very bytes the page would write, is a conflict of the preview as
// of the save, which refuses it, as for a file of the set.
func TestPreviewAndSaveAgreeOnAFileThatAppeared(t *testing.T) {
	dir, s := githubDir(t)
	keep(t, s, openedEvent(t), githubBindingID, "mine")
	mkdir(t, filepath.Join(dir, "examples"))
	index := examplesOf(s)[ExamplesIndex]
	if err := os.WriteFile(filepath.Join(dir, ExamplesIndex), []byte(index), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := s.Preview(t.Context(), revisionOf(t, s))
	if err != nil || !slices.Contains(p.Warnings, conflictWarning(ExamplesIndex, ConflictAppeared)) {
		t.Errorf("Preview = %q, %v; want the index's conflict", p.Warnings, err)
	}
	var ce *ConflictError
	if _, err := s.Save(t.Context(), revisionOf(t, s)); !errors.As(err, &ce) {
		t.Errorf("Save = %v; want a conflict", err)
	}
}

// nonDot is tree(dir) less the files whose name starts with a dot: the new texts and copies a save writes beside its files.
func nonDot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := tree(t, dir)
	maps.DeleteFunc(out, func(name, _ string) bool { return strings.HasPrefix(path.Base(name), ".") })
	return out
}

// A directory under examples/ that is moved while a save runs, and a symbolic link put in its place, is not written through: not when
// the link leads out of the set's directory, nor when it leads to another directory of the set. The save fails, puts back what it
// replaced, and writes nothing under the link's target. The new text it wrote beside the file before the move, which starts with a
// dot, moved with the directory, and stays where it went.
func TestSaveFollowsNoLinkPutInDuringIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		where func(dir, outside string) (moveTo, link string)
	}{
		{"out of the set's directory", func(_, outside string) (string, string) {
			to := filepath.Join(outside, "github-reviews")
			return to, to
		}},
		{"to a directory of the set", func(dir, _ string) (string, string) {
			return filepath.Join(dir, "examples", "cases", "elsewhere"), "elsewhere"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, s := keptDir(t)
			outside := t.TempDir()
			before := tree(t, dir)
			change(t, s, "binding.yaml", strings.Replace(before["binding.yaml"], "# A pull", "# a pull", 1))
			keep(t, s, openedEvent(t), githubBindingID, "second")
			reviews := filepath.Join(dir, "examples", "cases", "github-reviews")
			moveTo, link := tc.where(dir, outside)
			moved := false
			s.fs = &testFS{after: func(op, from, to string) {
				if op == "rename" && isTemp(from, "binding.yaml") && to == filepath.Join(dir, "binding.yaml") && !moved {
					moved = true
					if err := os.Rename(reviews, moveTo); err != nil {
						t.Error(err)
					}
					symlink(t, link, reviews)
				}
			}}
			_, err := s.Save(t.Context(), revisionOf(t, s))
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("Save = %v; want it refused", err)
			}
			if got := nonDot(t, moveTo); !reflect.DeepEqual(got, map[string]string{"mine.json": before[keptCaseFile]}) {
				t.Errorf("the directory moved holds %q; want mine.json alone, as it was", slices.Sorted(mapKeysOf(got)))
			}
			// Put back as it was, the set is as it was before the save, but for what the save wrote beside its files.
			if err := os.Remove(reviews); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(moveTo, reviews); err != nil {
				t.Fatal(err)
			}
			if got := nonDot(t, dir); !reflect.DeepEqual(got, before) {
				t.Errorf("the set holds %q; want %q", slices.Sorted(mapKeysOf(got)), slices.Sorted(mapKeysOf(before)))
			}
		})
	}
}

// A file of the kept example events that a save makes has the permission bits of the index of the kept events, when there is one, or
// else those of the set's directory, less any execute bit: none is easier to read than the files beside it.
func TestSaveKeptNewFileMode(t *testing.T) {
	dir, s := githubDir(t)
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	keep(t, s, openedEvent(t), githubBindingID, "mine")
	if _, err := s.Save(t.Context(), revisionOf(t, s)); err != nil {
		t.Fatal(err)
	}
	mode := func(name string) fs.FileMode {
		t.Helper()
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	for _, name := range []string{keptCaseFile, ExamplesIndex} {
		if got := mode(name); got != 0o640 {
			t.Errorf("%s: mode %o; want 0640, the set directory's less execute", name, got)
		}
	}
	if err := os.Chmod(filepath.Join(dir, ExamplesIndex), 0o600); err != nil {
		t.Fatal(err)
	}
	keep(t, s, openedEvent(t), githubBindingID, "second")
	if _, err := s.Save(t.Context(), revisionOf(t, s)); err != nil {
		t.Fatal(err)
	}
	if got := mode("examples/cases/github-reviews/second.json"); got != 0o600 {
		t.Errorf("a new case beside an index of mode 0600: mode %o; want 0600", got)
	}
	if got := mode(ExamplesIndex); got != 0o600 {
		t.Errorf("the index: mode %o; want 0600, its own", got)
	}
}
