package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
)

// writeAllowlist writes content to a file of its own and returns its path.
func writeAllowlist(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "allowlist.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// rewrite replaces the file at path with content, as a test's edit of a mounted ConfigMap.
func rewrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ids is a JSON list of n distinct IDs, each prefix and its number.
func ids(prefix string, n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%q", fmt.Sprintf("%s%d", prefix, i))
	}
	return "[" + strings.Join(out, ",") + "]"
}

// long is an ID of n bytes: prefix and then letters.
func long(prefix string, n int) string { return prefix + strings.Repeat("a", n-len(prefix)) }

// namespaces is an allowlist of n namespaces, each with an empty entry.
func namespaces(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`"team-%d":{}`, i)
	}
	return "{" + strings.Join(out, ",") + "}"
}

func TestAllowlistParses(t *testing.T) {
	a, err := LoadAllowlist(writeAllowlist(t, `{
		"team-a": {"agentIds": ["agent_011a", "agent_011b"], "environmentIds": ["env_011a"], "vaultIds": ["vlt_011a"]},
		"team-b": {"agentIds": ["agent_011c"]},
		"team-c": {}
	}`))
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	cur := a.Current()
	if cur.Len() != 3 {
		t.Fatalf("Len = %d, want 3", cur.Len())
	}
	teamA, ok := cur.Namespace("team-a")
	if !ok {
		t.Fatal("team-a is not in the allowlist")
	}
	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"team-a agent_011a", teamA.AllowsAgent("agent_011a"), true},
		{"team-a agent_011b", teamA.AllowsAgent("agent_011b"), true},
		{"team-a agent_011c, team-b's", teamA.AllowsAgent("agent_011c"), false},
		{"team-a env_011a", teamA.AllowsEnvironment("env_011a"), true},
		{"team-a env_011b", teamA.AllowsEnvironment("env_011b"), false},
		{"team-a vlt_011a", teamA.AllowsVault("vlt_011a"), true},
		{"team-a vlt_011b", teamA.AllowsVault("vlt_011b"), false},
		{"team-a an agent ID as a vault", teamA.AllowsVault("agent_011a"), false},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: allowed %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	teamB, _ := cur.Namespace("team-b")
	if !teamB.AllowsAgent("agent_011c") || teamB.AllowsEnvironment("env_011a") || teamB.AllowsVault("vlt_011a") {
		t.Errorf("team-b = %+v, want agent_011c alone", teamB)
	}
	if teamC, ok := cur.Namespace("team-c"); !ok || teamC.AllowsAgent("") {
		t.Errorf("team-c = %+v, %v: want an entry that allows nothing", teamC, ok)
	}
	if _, ok := cur.Namespace("team-d"); ok {
		t.Error("team-d, which the file does not name, is in the allowlist")
	}
}

// An empty allowlist is a valid one: it allows no namespace, and an operator may empty the file of a running add-on.
func TestEmptyAllowlist(t *testing.T) {
	for _, content := range []string{"{}", " {}\n"} {
		a, err := LoadAllowlist(writeAllowlist(t, content))
		if err != nil {
			t.Fatalf("%q: %v", content, err)
		}
		if a.Current().Len() != 0 {
			t.Errorf("%q: Len = %d, want 0", content, a.Current().Len())
		}
	}
}

// Each refusal is the whole error, so that none of them grows a copy of the file's contents.
func TestAllowlistRefused(t *testing.T) {
	const objectOf = "is not an object of agentIds, environmentIds and vaultIds"
	for _, tc := range []struct {
		name, content, want string
	}{
		{"empty file", "", "the allowlist is empty: write a JSON object of namespaces"},
		{"blank file", " \n", "the allowlist is empty: write a JSON object of namespaces"},
		{"not JSON", `{"team-a": {"agentIds": [agent_x]}}`, "the allowlist is not valid JSON (at byte 26)"},
		{"cut short", `{"team-a": {"agentIds": ["agent_x"]`, "the allowlist is not valid JSON: it ends early"},
		{"a list", `[{"team-a": {}}]`, "the allowlist is not a JSON object of namespaces"},
		{"null", `null`, "the allowlist is not a JSON object of namespaces"},
		{"a string", `"team-a"`, "the allowlist is not a JSON object of namespaces"},
		{"more after the object", `{} {}`, "the allowlist has more after its object"},
		{"more text after the object", `{} x`, "the allowlist is not valid JSON (at byte 4)"},
		{"namespace in capitals", `{"team-a": {}, "Team-B": {}}`,
			"the allowlist's namespace 2 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace with a dot", `{"team.a": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace ending with a dash", `{"team-": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"empty namespace", `{"": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace of 64", `{"` + strings.Repeat("a", 64) + `": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace named twice", `{"team-a": {}, "team-b": {}, "team-a": {}}`, "the allowlist's namespace 3 repeats namespace 1"},
		{"entry a list", `{"team-a": []}`, "the allowlist's namespace 1 " + objectOf},
		{"entry null", `{"team-a": null}`, "the allowlist's namespace 1 " + objectOf},
		{"entry a string", `{"team-a": "agent_x"}`, "the allowlist's namespace 1 " + objectOf},
		{"unknown key", `{"team-a": {"agentIds": [], "modelIds": []}}`,
			"the allowlist's namespace 1 has a key other than agentIds, environmentIds and vaultIds"},
		{"key in other case", `{"team-a": {"AgentIds": []}}`,
			"the allowlist's namespace 1 has a key other than agentIds, environmentIds and vaultIds"},
		{"IDs not a list", `{"team-a": {"agentIds": "agent_x"}}`, "the allowlist's namespace 1: agentIds is not a list of strings"},
		{"IDs not strings", `{"team-a": {"environmentIds": [7]}}`, "the allowlist's namespace 1: environmentIds is not a list of strings"},
		{"empty ID", `{"team-a": {"agentIds": ["agent_x", ""]}}`, "the allowlist's namespace 1: agentIds entry 2 is empty"},
		{"null ID", `{"team-a": {"environmentIds": [null]}}`, "the allowlist's namespace 1: environmentIds entry 1 is empty"},
		{"ID repeated", `{"team-a": {"agentIds": ["agent_x", "agent_y", "agent_x"]}}`,
			"the allowlist's namespace 1: agentIds entry 3 repeats entry 1"},
		{"vault ID without the prefix", `{"team-a": {"vaultIds": ["vlt_a", "ghp_fake"]}}`,
			"the allowlist's namespace 1: vaultIds entry 2 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID that is only the prefix", `{"team-a": {"vaultIds": ["vlt_"]}}`,
			"the allowlist's namespace 1: vaultIds entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID with a dash", `{"team-a": {"vaultIds": ["vlt_a-b"]}}`,
			"the allowlist's namespace 1: vaultIds entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID with a trailing newline", `{"team-a": {"vaultIds": ["vlt_a\n"]}}`,
			"the allowlist's namespace 1: vaultIds entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"agent ID without the prefix", `{"team-a": {"agentIds": ["agent_x", "env_x"]}}`,
			"the allowlist's namespace 1: agentIds entry 2 is not an agent ID: agent_ and then letters and digits"},
		{"agent ID that is only the prefix", `{"team-a": {"agentIds": ["agent_"]}}`,
			"the allowlist's namespace 1: agentIds entry 1 is not an agent ID: agent_ and then letters and digits"},
		{"agent ID with a space", `{"team-a": {"agentIds": ["agent_a b"]}}`,
			"the allowlist's namespace 1: agentIds entry 1 is not an agent ID: agent_ and then letters and digits"},
		{"environment ID without the prefix", `{"team-a": {"environmentIds": ["agent_x"]}}`,
			"the allowlist's namespace 1: environmentIds entry 1 is not an environment ID: env_ and then letters and digits"},
		{"environment ID with an underscore", `{"team-a": {"environmentIds": ["env_a_b"]}}`,
			"the allowlist's namespace 1: environmentIds entry 1 is not an environment ID: env_ and then letters and digits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadAllowlist(writeAllowlist(t, tc.content))
			if err == nil {
				t.Fatal("LoadAllowlist accepted it")
			}
			if err.Error() != tc.want {
				t.Errorf("error =\n%s\nwant\n%s", err, tc.want)
			}
		})
	}
}

// Each limit: a file at it is accepted, and one past it refused.
func TestAllowlistLimits(t *testing.T) {
	// padded is content followed by spaces up to n bytes, which JSON allows after the object.
	padded := func(content string, n int) string { return content + strings.Repeat(" ", n-len(content)) }
	small := `{"team-a": {"agentIds": ["agent_x"]}}`
	for _, tc := range []struct {
		name, content, want string // want "" accepts it
	}{
		{"namespaces at the cap", namespaces(maxAllowlistNamespaces), ""},
		{"namespaces past the cap", namespaces(maxAllowlistNamespaces + 1),
			fmt.Sprintf("the allowlist names more than %d namespaces", maxAllowlistNamespaces)},
		{"agent IDs at the cap", `{"team-a": {"agentIds": ` + ids("agent_", maxAllowlistIDs) + `}}`, ""},
		{"agent IDs past the cap", `{"team-a": {"agentIds": ` + ids("agent_", maxAllowlistIDs+1) + `}}`,
			fmt.Sprintf("the allowlist's namespace 1: agentIds names %d IDs, and a namespace may name at most %d", maxAllowlistIDs+1, maxAllowlistIDs)},
		{"environment IDs at the cap", `{"team-a": {"environmentIds": ` + ids("env_", maxAllowlistIDs) + `}}`, ""},
		{"environment IDs past the cap", `{"team-a": {"environmentIds": ` + ids("env_", maxAllowlistIDs+1) + `}}`,
			fmt.Sprintf("the allowlist's namespace 1: environmentIds names %d IDs, and a namespace may name at most %d", maxAllowlistIDs+1, maxAllowlistIDs)},
		{"vault IDs at the cap", `{"team-a": {"vaultIds": ` + ids("vlt_", maxAllowlistIDs) + `}}`, ""},
		{"vault IDs past the cap", `{"team-a": {"vaultIds": ` + ids("vlt_", maxAllowlistIDs+1) + `}}`,
			fmt.Sprintf("the allowlist's namespace 1: vaultIds names %d IDs, and a namespace may name at most %d", maxAllowlistIDs+1, maxAllowlistIDs)},
		{"agent ID at the length cap", `{"team-a": {"agentIds": ["` + long("agent_", v1alpha1.MaxIDLength) + `"]}}`, ""},
		{"agent ID past the length cap", `{"team-a": {"agentIds": ["` + long("agent_", v1alpha1.MaxIDLength+1) + `"]}}`,
			fmt.Sprintf("the allowlist's namespace 1: agentIds entry 1 is longer than %d characters", v1alpha1.MaxIDLength)},
		{"environment ID at the length cap", `{"team-a": {"environmentIds": ["` + long("env_", v1alpha1.MaxIDLength) + `"]}}`, ""},
		{"environment ID past the length cap", `{"team-a": {"environmentIds": ["` + long("env_", v1alpha1.MaxIDLength+1) + `"]}}`,
			fmt.Sprintf("the allowlist's namespace 1: environmentIds entry 1 is longer than %d characters", v1alpha1.MaxIDLength)},
		{"vault ID at the length cap", `{"team-a": {"vaultIds": ["` + long("vlt_", v1alpha1.MaxIDLength) + `"]}}`, ""},
		{"vault ID past the length cap", `{"team-a": {"vaultIds": ["` + long("vlt_", v1alpha1.MaxIDLength+1) + `"]}}`,
			fmt.Sprintf("the allowlist's namespace 1: vaultIds entry 1 is longer than %d characters", v1alpha1.MaxIDLength)},
		{"file at the cap", padded(small, maxAllowlistBytes), ""},
		{"file past the cap", padded(small, maxAllowlistBytes+1), "the allowlist is larger than 1 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadAllowlist(writeAllowlist(t, tc.content))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("LoadAllowlist: %v", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("error %v, want %s", err, tc.want)
			}
		})
	}
}

// A refusal never shows the file's contents, IDs included: a namespace, a key or an ID is named by its position, and a
// syntax error by its offset. A credential pasted into the file by mistake stays out of the log.
func TestAllowlistRefusalHidesTheContents(t *testing.T) {
	const canary = "ghp_fakeCanaryPastedByMistake"
	for _, content := range []string{
		`{"team-a": {"agentIds": [` + canary + `]}}`,
		`{"team-a": {"agentIds": ["` + canary + `", "` + canary + `"]}}`,
		`{"team-a": {"vaultIds": ["` + canary + `"]}}`,
		`{"team-a": {"` + canary + `": []}}`,
		`{"` + canary + `": {}}`,
		`{"team-a": "` + canary + `"}`,
		`{"team-a": {"agentIds": "` + canary + `"}}`,
		`{"team-a": {}} "` + canary + `"`,
		`{"team-a": {}} ` + canary,
		`"` + canary + `"`,
	} {
		_, err := LoadAllowlist(writeAllowlist(t, content))
		if err == nil || strings.Contains(err.Error(), canary) || strings.Contains(strings.ToLower(err.Error()), strings.ToLower(canary)) {
			t.Errorf("%s: error %v, want a refusal that does not show the contents", content, err)
		}
	}
}

func TestAllowlistFileMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.json")
	_, err := LoadAllowlist(path)
	if err == nil || !strings.HasPrefix(err.Error(), "read the allowlist: ") || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error %v, want a read error that wraps the file's absence", err)
	}
}

// Watch re-reads the file, and a change that parses replaces the allowlist and closes the channel Changed returned.
func TestAllowlistWatchApplies(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_a"]}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := a.Changed()
	go a.Watch(t.Context(), 10*time.Millisecond, slog.New(slog.DiscardHandler))
	rewrite(t, path, `{"team-a": {"agentIds": ["agent_b"]}, "team-b": {}}`)
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("Changed did not close within 5s of the file's change")
	}
	cur := a.Current()
	teamA, _ := cur.Namespace("team-a")
	if cur.Len() != 2 || teamA.AllowsAgent("agent_a") || !teamA.AllowsAgent("agent_b") {
		t.Fatalf("after the change: %d namespaces, team-a %+v; want team-a with agent_b alone, and team-b", cur.Len(), teamA)
	}
	select {
	case <-a.Changed():
		t.Fatal("the channel for the next change is closed already")
	default:
	}
}

// A reload that fails keeps the last good allowlist and logs the failure once until it changes; a file that reads the
// same as the last good one changes nothing; a good file again is logged as readable.
func TestAllowlistReloadKeepsTheLastGood(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_a"]}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	changed := a.Changed()
	keeps := func(when string) {
		t.Helper()
		teamA, ok := a.Current().Namespace("team-a")
		if !ok || !teamA.AllowsAgent("agent_a") || a.Current().Len() != 1 {
			t.Fatalf("%s: the allowlist is not the last good one", when)
		}
		select {
		case <-changed:
			t.Fatalf("%s: Changed closed", when)
		default:
		}
	}

	rewrite(t, path, `{"team-a": {"agentIds": ["agent_b"]}, "team-a": {}}`)
	a.reload(log)
	a.reload(log)
	keeps("a file that repeats a namespace")
	rewrite(t, path, `{"team-a": {"agentIds": [}}`)
	a.reload(log)
	keeps("a file that is not JSON")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.reload(log)
	keeps("a file that is gone")
	if n := strings.Count(out.String(), "keeping the last good allowlist"); n != 3 {
		t.Errorf("logged %d failures, want 3 (one for each, the repeat not again):\n%s", n, out.String())
	}
	if n := strings.Count(out.String(), "level=WARN"); n != 3 {
		t.Errorf("logged %d warnings, want 3:\n%s", n, out.String())
	}

	rewrite(t, path, `{"team-a": {"agentIds": ["agent_a"]}}`)
	a.reload(log)
	keeps("the last good file again")
	if !strings.Contains(out.String(), "the allowlist file is readable again") {
		t.Errorf("the recovery was not logged:\n%s", out.String())
	}
	if strings.Contains(out.String(), "reloaded the allowlist") {
		t.Errorf("a file that reads as the last good one was logged as a change:\n%s", out.String())
	}
}

// An edit that leaves the allowlist as it was, such as one of spaces or of the order of namespaces and IDs, is not a
// change: Changed stays open and the allowlist is not logged as reloaded.
func TestAllowlistReloadIgnoresAnEditThatChangesNothing(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_a", "agent_b"], "vaultIds": ["vlt_a"]}, "team-b": {}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	changed := a.Changed()
	for _, content := range []string{
		"{\n  \"team-a\": {\"agentIds\": [\"agent_a\", \"agent_b\"], \"vaultIds\": [\"vlt_a\"]},\n  \"team-b\": {}\n}\n",
		`{"team-b": {}, "team-a": {"vaultIds": ["vlt_a"], "agentIds": ["agent_b", "agent_a"]}}`,
		`{"team-b": {"agentIds": []}, "team-a": {"vaultIds": ["vlt_a"], "agentIds": ["agent_b", "agent_a"], "environmentIds": null}}`,
	} {
		rewrite(t, path, content)
		a.reload(log)
		select {
		case <-changed:
			t.Fatalf("Changed closed after an edit that changes nothing: %s", content)
		default:
		}
	}
	if strings.Contains(out.String(), "reloaded the allowlist") {
		t.Fatalf("an edit that changes nothing was logged as a reload:\n%s", out.String())
	}

	rewrite(t, path, `{"team-a": {"agentIds": ["agent_a"], "vaultIds": ["vlt_a"]}, "team-b": {}}`)
	a.reload(log)
	select {
	case <-changed:
	default:
		t.Fatal("Changed did not close after an edit that drops an agent ID")
	}
}

// Watch returns when its context ends.
func TestAllowlistWatchStops(t *testing.T) {
	a, err := LoadAllowlist(writeAllowlist(t, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { a.Watch(ctx, time.Millisecond, slog.New(slog.DiscardHandler)); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch did not return within 5s of its context's end")
	}
}
