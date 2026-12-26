package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
)

// productionAPI is the API main runs the adapter over.
func productionAPI() adapter.API {
	return adapter.API{NewBackend: newBackend, Kubernetes: inCluster, NewWorkspace: newWorkspace}
}

// run is the command as main runs it, with args, the environment getenv reads, and the two outputs.
func run(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return runtime.Command(addon(getenv, productionAPI()), args, stdout, stderr, getenv)
}

func TestVersionFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--version"}, &out, &errOut, func(string) string { return "" }); code != runtime.ExitOK {
		t.Fatalf("exit %d, stderr %s", code, errOut.String())
	}
	if got := strings.TrimSpace(out.String()); got != version || got != "dev" {
		t.Fatalf("--version printed %q, want the version set at build time (dev in a test)", got)
	}
}

func TestUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"an argument":      {"fake-token-typed-by-mistake"},
		"an unknown flag":  {"--nope"},
		"no configuration": nil,
	} {
		t.Run(name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := run(args, &out, &errOut, func(string) string { return "" }); code != runtime.ExitUsage {
				t.Fatalf("exit %d, want %d", code, runtime.ExitUsage)
			}
			if strings.Contains(errOut.String(), "fake-token") {
				t.Fatal("the argument was echoed")
			}
		})
	}
}

// A bad OTEL setting stops the adapter at start, like a bad setting of its own, and its value is not shown.
func TestBadTraceSettingIsAUsageError(t *testing.T) {
	env := map[string]string{"CMA_AGENT_ID": "agent_test", "CMA_ENVIRONMENT_ID": "env_test", "AUTH_DISABLED": "true",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://user:canary@collector"}
	var out, errOut bytes.Buffer
	if code := run(nil, &out, &errOut, func(k string) string { return env[k] }); code != runtime.ExitUsage {
		t.Fatalf("exit %d, want %d", code, runtime.ExitUsage)
	}
	if strings.Contains(errOut.String(), "canary") {
		t.Fatalf("stderr shows the value: %s", errOut.String())
	}
}

// The settings of the single agent and of the allowlist that stop the adapter at start: it exits with ExitUsage and one
// "configuration" line that says why, and never shows an ID from the allowlist file.
func TestStartRefusals(t *testing.T) {
	const canary = "agent_fakeCanaryOfAnotherTeam"
	dir := t.TempDir()
	badAllowlist := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badAllowlist, []byte(`{"team-a": {"agentIds": ["`+canary+`", "`+canary+`"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	goodAllowlist := filepath.Join(dir, "good.json")
	if err := os.WriteFile(goodAllowlist, []byte(`{"team-a": {"agentIds": ["agent_011a"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := filepath.Join(dir, "tokens")
	if err := os.WriteFile(tokens, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]string{"CMA_AGENT_ID": "agent_test", "CMA_ENVIRONMENT_ID": "env_test", "AUTH_TOKEN_FILE": tokens}
	for _, tc := range []struct {
		name  string
		unset []string
		set   map[string]string
		want  string
	}{
		{"single agent without an environment", []string{"CMA_ENVIRONMENT_ID"}, nil,
			"CMA_ENVIRONMENT_ID is required with CMA_AGENT_ID"},
		{"single agent without an agent", []string{"CMA_AGENT_ID"}, nil, "CMA_AGENT_ID is required with CMA_ENVIRONMENT_ID"},
		{"single agent without a token file", []string{"AUTH_TOKEN_FILE"}, nil, "AUTH_TOKEN_FILE is required"},
		{"neither the single agent nor the allowlist", []string{"CMA_AGENT_ID", "CMA_ENVIRONMENT_ID"}, nil,
			"set CMA_AGENT_ID and CMA_ENVIRONMENT_ID to serve the single agent (deprecated), or CMA_ALLOWLIST_FILE"},
		{"a bad allowlist file", nil, map[string]string{"CMA_ALLOWLIST_FILE": badAllowlist},
			"CMA_ALLOWLIST_FILE: the allowlist's namespace 1: agentIds entry 2 repeats entry 1"},
		{"too many agents", nil, map[string]string{"CMA_MAX_AGENTS": "501"}, `CMA_MAX_AGENTS \"501\" is not a whole number from 1 to 500`},
		{"too many turns per agent", nil, map[string]string{"CMA_MAX_RUNNING_TURNS_PER_AGENT": "0"},
			`CMA_MAX_RUNNING_TURNS_PER_AGENT \"0\" is not a whole number from 1 to 100`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := maps.Clone(legacy)
			for _, k := range tc.unset {
				delete(env, k)
			}
			maps.Copy(env, tc.set)
			var errOut bytes.Buffer
			if code := run(nil, io.Discard, &errOut, func(k string) string { return env[k] }); code != runtime.ExitUsage {
				t.Fatalf("exit %d, want %d; stderr %s", code, runtime.ExitUsage, errOut.String())
			}
			if !strings.Contains(errOut.String(), `"msg":"configuration"`) || !strings.Contains(errOut.String(), tc.want) {
				t.Fatalf("stderr does not say %q: %s", tc.want, errOut.String())
			}
			if strings.Contains(errOut.String(), canary) || strings.Contains(errOut.String(), testToken) {
				t.Fatalf("stderr shows an ID or a token: %s", errOut.String())
			}
		})
	}
}

// The settings the adapter refuses once its store is open, before it reads a ClaudeManagedAgent: it exits with
// ExitFailure and says why, and never shows a token.
func TestBuildRefusals(t *testing.T) {
	dir := t.TempDir()
	allowlist := filepath.Join(dir, "allowlist.json")
	if err := os.WriteFile(allowlist, []byte(`{"team-a": {"agentIds": ["agent_011a"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens := filepath.Join(dir, "tokens")
	if err := os.WriteFile(tokens, []byte(testToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"a token file without the single agent", map[string]string{"CMA_ALLOWLIST_FILE": allowlist, "AUTH_TOKEN_FILE": tokens},
			"AUTH_TOKEN_FILE is set without CMA_AGENT_ID and CMA_ENVIRONMENT_ID"},
		{"a public URL that does not end in /a2a", map[string]string{"CMA_ALLOWLIST_FILE": allowlist,
			"PUBLIC_URL": "https://cma.example.test/agents"}, `PUBLIC_URL \"https://cma.example.test/agents\" does not end in /a2a`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := maps.Clone(tc.env)
			env["SQLITE_PATH"] = filepath.Join(t.TempDir(), "cma.db")
			var errOut bytes.Buffer
			if code := run(nil, io.Discard, &errOut, func(k string) string { return env[k] }); code != runtime.ExitFailure {
				t.Fatalf("exit %d, want %d; stderr %s", code, runtime.ExitFailure, errOut.String())
			}
			if !strings.Contains(errOut.String(), `"msg":"adapter stopped"`) || !strings.Contains(errOut.String(), tc.want) {
				t.Fatalf("stderr does not say %q: %s", tc.want, errOut.String())
			}
			if strings.Contains(errOut.String(), testToken) {
				t.Fatalf("stderr shows a token: %s", errOut.String())
			}
		})
	}
}

// The single agent of CMA_AGENT_ID and CMA_ENVIRONMENT_ID is served, and the adapter warns once at start that it is
// deprecated.
func TestSingleAgentWarnsDeprecated(t *testing.T) {
	log := &logSink{}
	startServing(t, map[string]string{"AUTH_DISABLED": "true"}, log)
	var warnings int
	for line := range strings.Lines(log.String()) {
		var entry struct{ Level, Msg string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("a log line that is not JSON: %q", line)
		}
		if entry.Level == "WARN" && strings.Contains(entry.Msg, "deprecated") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("%d WARN lines say deprecated, want 1:\n%s", warnings, log.String())
	}
}

// A store an earlier build of the adapter wrote stops the adapter at start: it logs why and exits 1, and the store
// keeps the layout it had.
func TestAnEarlierStoreStopsTheStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cma.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.ExecContext(t.Context(), `CREATE TABLE context_sessions (context_id TEXT PRIMARY KEY, session_id TEXT NOT NULL, last_active INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")
	t.Setenv("ANTHROPIC_API_KEY", "fake-api-key-for-tests")
	env := map[string]string{"CMA_AGENT_ID": "agent_test", "CMA_ENVIRONMENT_ID": "env_test", "AUTH_DISABLED": "true",
		"LISTEN_ADDR": "127.0.0.1:0", "SQLITE_PATH": path}
	var errOut bytes.Buffer
	if code := run(nil, io.Discard, &errOut, func(k string) string { return env[k] }); code != runtime.ExitFailure {
		t.Fatalf("exit %d, want %d; stderr %s", code, runtime.ExitFailure, errOut.String())
	}
	// The log line cuts a long error (telemetry.MaxLogErrorBytes), and a test's directory is long: its reason leads.
	if reason, _, _ := strings.Cut(store.ErrEarlierLayout.Error(), ":"); !strings.Contains(errOut.String(), reason) {
		t.Fatalf("stderr does not say why: %s", errOut.String())
	}
	var tables int
	if err := raw.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'`).Scan(&tables); err != nil || tables != 1 {
		t.Fatalf("tables = %d, %v; want the earlier layout's one alone", tables, err)
	}
}
