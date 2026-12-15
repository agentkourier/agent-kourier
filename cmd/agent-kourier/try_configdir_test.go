package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// unsafeName is a config file's name that holds an escape sequence, a right-to-left override and a bell, and unsafeNameShown is the
// name as a problem shows it.
const (
	unsafeName      = "a\x1b[2J\u202eb\x07.yaml"
	unsafeNameShown = "a [2J b .yaml"
)

// configDirFIFO makes a FIFO at path, and skips the test where the file system makes none. A reader that the code under test left
// blocked in its open is let go when the test ends, so that a regression fails the test and leaves nothing behind.
func configDirFIFO(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	t.Cleanup(func() {
		// Opening the other end succeeds only while a reader is blocked on this one; closing it gives that reader its end of file.
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
	})
}

// within gives do its result, or fails the test when do is still running after a time no read of a small directory takes.
func within[T any](t *testing.T, what string, do func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- do() }()
	select {
	case v := <-done:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("%s hangs", what)
		var zero T
		return zero
	}
}

// A config directory is read as the broker's load reads it: a link to a regular file is followed, and an entry named as a config
// file that is anything else once its links are followed is refused by its name. A FIFO is refused without being opened: opening
// one for reading with no writer blocks until there is one, and nothing watches a context there.
func TestReadConfigDirReadsRegularFilesAlone(t *testing.T) {
	const doc = "# nothing\n"
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "target"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	configDirFIFO(t, filepath.Join(outside, "fifo"))
	for _, tc := range []struct {
		name string
		make func(t *testing.T, path string) error
		want string // the error; the file is read when empty
	}{
		{"a regular file", func(_ *testing.T, path string) error { return os.WriteFile(path, []byte(doc), 0o600) }, ""},
		{"a link to a regular file", func(_ *testing.T, path string) error { return os.Symlink(filepath.Join(outside, "target"), path) }, ""},
		{"a FIFO", func(t *testing.T, path string) error { configDirFIFO(t, path); return nil }, "x.yaml: not a regular file"},
		{"a link to a FIFO", func(_ *testing.T, path string) error { return os.Symlink(filepath.Join(outside, "fifo"), path) }, "x.yaml: not a regular file"},
		{"a directory", func(_ *testing.T, path string) error { return os.Mkdir(path, 0o700) }, "x.yaml: not a regular file"},
		{"a link to a directory", func(_ *testing.T, path string) error { return os.Symlink(outside, path) }, "x.yaml: not a regular file"},
		{"a link to nothing", func(_ *testing.T, path string) error { return os.Symlink(filepath.Join(outside, "gone"), path) }, "x.yaml: no such file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := tc.make(t, filepath.Join(dir, "x.yaml")); err != nil {
				t.Fatal(err)
			}
			type result struct {
				names []string
				data  string
				err   error
			}
			got := within(t, "readConfigDir", func() result {
				files, err := readConfigDir(t.Context(), dir, "try")
				var r result
				for _, f := range files {
					r.names, r.data = append(r.names, f.Name), r.data+string(f.Data)
				}
				r.err = err
				return r
			})
			if tc.want != "" {
				if got.err == nil || got.err.Error() != tc.want {
					t.Errorf("readConfigDir = %v, %v; want the error %q", got.names, got.err, tc.want)
				}
				return
			}
			if got.err != nil || len(got.names) != 1 || got.names[0] != "x.yaml" || got.data != doc {
				t.Errorf("readConfigDir = %v holding %q, %v; want x.yaml holding %q", got.names, got.data, got.err, doc)
			}
		})
	}
}

// The command says so and exits when its config directory holds a FIFO named as a config file: it does not wait for a writer.
func TestTryRefusesAFIFOInTheConfigDirWithoutHanging(t *testing.T) {
	dir := t.TempDir()
	configDirFIFO(t, filepath.Join(dir, "x.yaml"))
	got := within(t, "agent-kourier try", func() tryResult {
		return tryRun(t, "--config", dir, "--sample", "github/pull_request.opened")
	})
	if want := "agent-kourier try: config " + dir + ": x.yaml: not a regular file\n"; got.code != exitUsage || got.stderr != want || got.stdout != "" {
		t.Errorf("try = %d, stdout %q, stderr %q; want %d and %q", got.code, got.stdout, got.stderr, exitUsage, want)
	}
}

// A file's name reaches the terminal with its control and format characters replaced by spaces, so that a name cannot move the
// cursor, clear the screen or reorder the line: in the problem with a file that cannot be read, and in a problem with what a file
// holds. An ordinary name is printed as it is.
func TestTryPrintsAConfigFileNameWithoutItsControlCharacters(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(path string) error
		want string
	}{
		{"a name that cannot be read", func(path string) error { return os.Mkdir(path, 0o700) }, unsafeNameShown + ": not a regular file\n"},
		{"a file that is no config", func(path string) error { return os.WriteFile(path, []byte("kind: Nope\n"), 0o600) }, unsafeNameShown + "#1: "},
		{"a file another duplicates", func(path string) error {
			backend := []byte("apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: b, namespace: n}\nspec: {dialect: a2a, url: http://b.n.svc:8080}\n")
			if err := os.WriteFile(path, backend, 0o600); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(filepath.Dir(path), "b.yaml"), backend, 0o600)
		}, "b.yaml#1: duplicate of " + unsafeNameShown + "#1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := tc.make(filepath.Join(dir, unsafeName)); err != nil {
				t.Skipf("no such file name here: %v", err)
			}
			got := tryRun(t, "--config", dir, "--sample", "github/pull_request.opened")
			if got.code != exitUsage || !strings.Contains(got.stderr, "agent-kourier try: config "+dir+": "+tc.want) || got.stdout != "" {
				t.Errorf("try = %d, stdout %q, stderr %q; want %d and a problem that names the file %q", got.code, got.stdout, got.stderr, exitUsage, unsafeNameShown)
			}
			noControlCharacters(t, got.stderr)
		})
	}
}

// agent-kourier ui reads its directory through the same read and says the same of it: a FIFO named as a config file is refused
// without a wait for a writer, a name is printed without its control and format characters, and nothing is served or opened.
func TestUIReadsItsDirectoryAsTryDoes(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(t *testing.T, dir string) error
		want string
	}{
		{"a FIFO", func(t *testing.T, dir string) error { configDirFIFO(t, filepath.Join(dir, "x.yaml")); return nil }, "x.yaml: not a regular file\n"},
		{"a name that cannot be read", func(_ *testing.T, dir string) error { return os.Mkdir(filepath.Join(dir, unsafeName), 0o700) }, unsafeNameShown + ": not a regular file\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := tc.make(t, dir); err != nil {
				t.Skipf("no such file name here: %v", err)
			}
			var stdout, stderr bytes.Buffer
			open := &fakeOpener{}
			code := within(t, "agent-kourier ui", func() int {
				return serveUI(t.Context(), uiOptions{configDir: dir}, &stdout, &stderr, open.open)
			})
			if want := "agent-kourier ui: config " + dir + ": " + tc.want; code != exitUsage || stdout.Len() != 0 || stderr.String() != want || len(open.paths) != 0 {
				t.Errorf("ui = %d, stdout %q, stderr %q; want %d and %q", code, stdout.String(), stderr.String(), exitUsage, want)
			}
			noControlCharacters(t, stderr.String())
		})
	}
}

// noControlCharacters fails the test when output, which goes to a terminal, holds a control or format character other than the
// ends of its lines.
func noControlCharacters(t *testing.T, output string) {
	t.Helper()
	if i := strings.IndexFunc(output, func(r rune) bool { return r != '\n' && cleanText(string(r)) != string(r) }); i >= 0 {
		t.Errorf("the output %q holds a control or format character at byte %d", output, i)
	}
}
