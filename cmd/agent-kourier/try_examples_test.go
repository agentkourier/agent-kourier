package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
)

// keptSet copies the set of testdata/try/inputs/kept, its kept example events among it, into a new directory and returns it.
func keptSet(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kept")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(tryGoldens, "inputs", "kept"))); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A set with no examples/ directory, or one whose index lists no event, has none to check: try says so and exits 0.
func TestTryExamplesWithNoKeptEvent(t *testing.T) {
	empty := keptSet(t)
	if err := os.WriteFile(filepath.Join(empty, "examples", "index.yaml"), []byte("samples: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	none := keptSet(t)
	if err := os.RemoveAll(filepath.Join(none, "examples")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{empty, none} {
		got := tryRun(t, "--config", dir, "--examples")
		if want := "No kept example events in " + filepath.Join(dir, "examples") + ".\n"; got.code != exitOK || got.stdout != want || got.stderr != "" {
			t.Errorf("try --examples of %s = %+v; want %q and exit 0", dir, got, want)
		}
		got = tryRun(t, "--config", dir, "--examples", "--json")
		var r tryout.ExamplesReport
		if err := json.Unmarshal([]byte(got.stdout), &r); err != nil || got.code != exitOK || r.Schema != tryout.ExamplesSchema ||
			r.Problems == nil || len(r.Problems) != 0 || r.Examples == nil || len(r.Examples) != 0 {
			t.Errorf("try --examples --json of %s = %+v (%v); want an empty try-examples/v1 report and exit 0", dir, got, err)
		}
	}
}

// --examples goes with --config and --json alone.
func TestTryExamplesTakesNoOtherOption(t *testing.T) {
	dir := keptSet(t)
	for _, extra := range [][]string{{"--sample", "github/pull_request.opened"}, {"--binding", "acme-webhooks/jira-triage"}, {"--expect", "matched"}, {"--agent"}} {
		got := tryRun(t, append([]string{"--config", dir, "--examples"}, extra...)...)
		if got.code != exitUsage || !strings.Contains(got.stderr, "--examples goes with no other option but --config and --json") || got.stdout != "" {
			t.Errorf("try --examples %s = %+v; want it refused, exit 2", strings.Join(extra, " "), got)
		}
	}
}

// The examples directory is read with the dry run's file rules: no symbolic link anywhere under it, regular files only, each within
// its bound. Each refusal exits 2 and says where.
func TestTryExamplesReadsTheDirectoryWithTheFileRules(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, examples string)
		want  string
	}{
		{"examples/ is a link", func(t *testing.T, examples string) {
			moved := filepath.Join(t.TempDir(), "elsewhere")
			mustDo(t, os.Rename(examples, moved))
			mustDo(t, os.Symlink(moved, examples))
		}, "it is a symbolic link, which is not followed"},
		{"examples/ is a file", func(t *testing.T, examples string) {
			mustDo(t, os.RemoveAll(examples))
			mustDo(t, os.WriteFile(examples, nil, 0o600))
		}, "it is not a directory"},
		{"index.yaml is a link", func(t *testing.T, examples string) {
			index := filepath.Join(examples, "index.yaml")
			moved := filepath.Join(examples, "other.yaml")
			mustDo(t, os.Rename(index, moved))
			mustDo(t, os.Symlink("other.yaml", index))
		}, "index.yaml: it is a symbolic link, which is not followed"},
		{"a directory under cases/ is a link", func(t *testing.T, examples string) {
			dir := filepath.Join(examples, "cases", "jira-triage")
			mustDo(t, os.Rename(dir, dir+".real"))
			mustDo(t, os.Symlink("jira-triage.real", dir))
		}, "cases/jira-triage: it is a symbolic link, which is not followed"},
		{"a body is a link", func(t *testing.T, examples string) {
			body := filepath.Join(examples, "cases", "jira-triage", "an-issue-created.json")
			mustDo(t, os.Rename(body, body+".real"))
			mustDo(t, os.Symlink("an-issue-created.json.real", body))
		}, "cases/jira-triage/an-issue-created.json: it is a symbolic link, which is not followed"},
		{"a body is a directory", func(t *testing.T, examples string) {
			body := filepath.Join(examples, "cases", "jira-triage", "an-issue-created.json")
			mustDo(t, os.Remove(body))
			mustDo(t, os.Mkdir(body, 0o700))
		}, "cases/jira-triage/an-issue-created.json: it is not a regular file"},
		{"a body past 1 MiB", func(t *testing.T, examples string) {
			body := filepath.Join(examples, "cases", "jira-triage", "an-issue-created.json")
			mustDo(t, os.WriteFile(body, bytes.Repeat([]byte(" "), tryout.MaxBody+1), 0o600))
		}, "cases/jira-triage/an-issue-created.json: it is larger than 1 MiB, the most a kept webhook body may be"},
		{"a case past 2 MiB", func(t *testing.T, examples string) {
			c := filepath.Join(examples, "cases", "ci-failures", "a-failed-pipeline.yaml")
			mustDo(t, os.WriteFile(c, bytes.Repeat([]byte(" "), tryout.MaxCaseBytes+1), 0o600))
		}, "cases/ci-failures/a-failed-pipeline.yaml: it is larger than 2 MiB, the most a kept message case may be"},
		{"an index past 1 MiB", func(t *testing.T, examples string) {
			mustDo(t, os.WriteFile(filepath.Join(examples, "index.yaml"), bytes.Repeat([]byte(" "), tryout.MaxKeptIndex+1), 0o600))
		}, "index.yaml: it is larger than 1 MiB, the most the index of kept example events may be"},
		{"no index", func(t *testing.T, examples string) {
			mustDo(t, os.Remove(filepath.Join(examples, "index.yaml")))
		}, "index.yaml: no such file or directory"},
		{"an index that does not read", func(t *testing.T, examples string) {
			index := filepath.Join(examples, "index.yaml")
			data, err := os.ReadFile(index)
			mustDo(t, err)
			mustDo(t, os.WriteFile(index, []byte(strings.Replace(string(data), "    event: an issue created\n", "    event: an issue created\n    summary: an issue created\n", 1)), 0o600))
		}, "index.yaml: samples[0]: summary: a kept example event's summary is made from its event and expect; remove it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := keptSet(t)
			examples := filepath.Join(dir, "examples")
			tt.setup(t, examples)
			got := tryRun(t, "--config", dir, "--examples")
			where := "agent-kourier try: examples " + examples + ": "
			if got.code != exitUsage || !strings.HasPrefix(got.stderr, where) || !strings.Contains(got.stderr, tt.want) || got.stdout != "" {
				t.Errorf("try --examples = %+v; want exit 2 and %q after %q", got, tt.want, where)
			}
			got = tryRun(t, "--config", dir, "--examples", "--json")
			var r tryout.ExamplesReport
			if err := json.Unmarshal([]byte(got.stdout), &r); err != nil || got.code != exitUsage || r.Schema != tryout.ExamplesSchema ||
				len(r.Problems) == 0 || r.Problems[0].Part != tryout.PartExamples || !strings.Contains(r.Problems[0].Message, tt.want) ||
				r.Examples == nil || len(r.Examples) != 0 {
				t.Errorf("try --examples --json = %+v (%v); want exit 2 and a problem of the examples", got, err)
			}
		})
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A set that does not load stops the run as it stops try: its problems, exit 2. So it does when it keeps no event, or has no examples
// directory: the set is checked all the same.
func TestTryExamplesOfASetThatDoesNotLoad(t *testing.T) {
	kept := keptSet(t)
	empty := keptSet(t)
	mustDo(t, os.WriteFile(filepath.Join(empty, "examples", "index.yaml"), []byte("samples: []\n"), 0o600))
	none := keptSet(t)
	mustDo(t, os.RemoveAll(filepath.Join(none, "examples")))
	for _, dir := range []string{kept, empty, none} {
		mustDo(t, os.WriteFile(filepath.Join(dir, "jira.yaml"), []byte("kind: Nope\n"), 0o600))
		got := tryRun(t, "--config", dir, "--examples")
		if got.code != exitUsage || !strings.Contains(got.stderr, "agent-kourier try: config "+dir+": jira.yaml") || got.stdout != "" {
			t.Errorf("try --examples of the broken set %s = %+v; want its problems and exit 2", dir, got)
		}
		got = tryRun(t, "--config", dir, "--examples", "--json")
		var r tryout.ExamplesReport
		if err := json.Unmarshal([]byte(got.stdout), &r); err != nil || got.code != exitUsage || len(r.Problems) == 0 || r.Problems[0].Part != tryout.PartConfig {
			t.Errorf("try --examples --json of the broken set %s = %+v (%v)", dir, got, err)
		}
	}
}

// An event that cannot run on the set, here of a Binding the set does not hold, is listed as not run with why, the others still run, and
// the command exits 2.
func TestTryExamplesOfAnEventThatCannotRun(t *testing.T) {
	dir := keptSet(t)
	index := filepath.Join(dir, "examples", "index.yaml")
	data, err := os.ReadFile(index)
	mustDo(t, err)
	mustDo(t, os.WriteFile(index, []byte(strings.Replace(string(data), "binding: acme-webhooks/jira-triage", "binding: acme-webhooks/gone", 1)), 0o600))
	got := tryRun(t, "--config", dir, "--examples")
	lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
	if got.code != exitUsage || len(lines) != 5 || !strings.HasPrefix(lines[0], "not run  jira-triage/an-issue-created  ") ||
		!strings.Contains(lines[0], "acme-webhooks/gone") || !strings.HasPrefix(lines[1], "held     jira-triage/a-summary-change") ||
		lines[4] != "4 kept example events: 3 held, 1 not run" {
		t.Errorf("try --examples = %+v; want the event not run, the others held, exit 2", got)
	}
}
