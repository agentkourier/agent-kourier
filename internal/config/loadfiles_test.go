package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// LoadFiles loads the files it is given as Load loads a directory of the same files: the same Set, and the same problems in
// the same order, so that a caller with no directory (agent-kourier try) reads a config as the broker does.
func TestLoadFilesAgreesWithLoad(t *testing.T) {
	const backend = "apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: kagent, namespace: sre}\nspec: {url: \"http://kagent.example:8083\"}\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"a good config", map[string]string{"a.yaml": backend, "b.yml": strings.Replace(backend, "name: kagent", "name: other", 1)}},
		{"problems in two files", map[string]string{"a.yaml": "kind: Nope\n", "b.yaml": "apiVersion: v1\n"}},
		{"a duplicate across files", map[string]string{"a.yaml": backend, "b.yaml": backend}},
		{"files Load does not read", map[string]string{"a.yaml": backend, "notes.txt": "not yaml", ".hidden.yaml": "kind: Nope\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, tc.files)
			wantSet, wantErr := Load(context.Background(), dir)
			var files []File
			for name, data := range tc.files {
				files = append(files, File{Name: name, Data: []byte(data)})
			}
			gotSet, gotErr := LoadFiles(context.Background(), files)
			if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
				t.Fatalf("LoadFiles error\n%v\nLoad error\n%v", gotErr, wantErr)
			}
			if errors.Is(gotErr, ErrInvalid) != errors.Is(wantErr, ErrInvalid) {
				t.Errorf("LoadFiles error wraps ErrInvalid: %v; Load's: %v", errors.Is(gotErr, ErrInvalid), errors.Is(wantErr, ErrInvalid))
			}
			if fmt.Sprintf("%+v", gotSet) != fmt.Sprintf("%+v", wantSet) {
				t.Errorf("LoadFiles Set\n%+v\nLoad Set\n%+v", gotSet, wantSet)
			}
		})
	}
}

// A file past the cap of one config file is a problem with the config, and so is a name given twice; the other files are
// still read, and every problem is reported.
func TestLoadFilesRefusesALargeFileAndARepeatedName(t *testing.T) {
	big := File{Name: "big.yaml", Data: make([]byte, maxFileSize+1)}
	atCap := File{Name: "cap.yaml", Data: []byte(strings.Repeat("#", maxFileSize))}
	_, err := LoadFiles(context.Background(), []File{big, atCap, {Name: "a.yaml", Data: []byte("kind: Nope\n")}, {Name: "a.yaml", Data: []byte("# again\n")}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("LoadFiles = %v; want an error wrapping ErrInvalid", err)
	}
	// One problem for each error of the join, as Load joins its own: the load's in the order of the names, then the repeated name.
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		t.Fatalf("LoadFiles = %v; want the problems joined", err)
	}
	var got []string
	for _, e := range joined.Unwrap() {
		got = append(got, e.Error())
	}
	want := []string{
		`a.yaml#1 Nope: apiVersion "" is not supported, must be agentkourier.dev/v1alpha1`,
		fmt.Sprintf("big.yaml: file is larger than %d bytes", maxFileSize),
		"a.yaml: the name is given more than once",
	}
	if !slices.Equal(got, want) {
		t.Errorf("LoadFiles problems = %q;\nwant %q", got, want)
	}
	if strings.Contains(err.Error(), "cap.yaml") {
		t.Errorf("a file at the cap was refused: %v", err)
	}
}

// LoadFiles reads the files in the order of their names, whatever order they are given in, as Load reads a directory.
func TestLoadFilesReadsInNameOrder(t *testing.T) {
	_, err := LoadFiles(context.Background(), []File{{Name: "b.yaml", Data: []byte("kind: Nope\n")}, {Name: "a.yaml", Data: []byte("kind: Nope\n")}})
	if err == nil || strings.Index(err.Error(), "a.yaml") > strings.Index(err.Error(), "b.yaml") {
		t.Errorf("LoadFiles error = %v; want a.yaml's problem first", err)
	}
}

// An empty list is an empty config, as an empty directory is; a cancelled context stops the load.
func TestLoadFilesEmptyAndCancelled(t *testing.T) {
	set, err := LoadFiles(context.Background(), nil)
	if err != nil || set == nil || len(set.Bindings)+len(set.ChatConnections)+len(set.AgentBackends) != 0 {
		t.Errorf("LoadFiles(nil) = %+v, %v; want an empty Set", set, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := LoadFiles(ctx, []File{{Name: "a.yaml", Data: []byte("# nothing\n")}}); !errors.Is(err, context.Canceled) || errors.Is(err, ErrInvalid) {
		t.Errorf("LoadFiles on a cancelled context = %v; want context.Canceled, not ErrInvalid", err)
	}
}

// Load still names an entry it cannot read as a file, now that it shares its loop with LoadFiles.
func TestLoadStillNamesAnEntryItCannotRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Load(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "sub.yaml: not a regular file") {
		t.Fatalf("Load = %v; want the directory named", err)
	}
}
