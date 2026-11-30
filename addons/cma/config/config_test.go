package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/addons/kit/settings"
)

// parse reads the settings as the adapter's command does (runtime.Parse of adapter.Addon, which this package cannot
// import): the adapter's own and the shared ones, with the token check alone.
func parse(getenv func(string) string) (Config, error) {
	shared, own, err := settings.Parse(getenv, spec())
	if err != nil {
		return Config{}, err
	}
	return From(shared, own), nil
}

// spec is the settings.Spec that the kit's runtime makes of adapter.Addon.
func spec() settings.Spec { return settings.Spec{Name: "cma", Noun: "adapter", Vars: Vars()} }

// env is a fake environment: the minimal valid one plus the overrides. An override of "" unsets the variable.
func env(overrides map[string]string) func(string) string {
	base := map[string]string{
		"CMA_AGENT_ID":       "agent_test",
		"CMA_ENVIRONMENT_ID": "env_test",
		"AUTH_TOKEN_FILE":    "/run/secrets/tokens",
	}
	for k, v := range overrides {
		base[k] = v
	}
	return func(key string) string { return base[key] }
}

func TestDefaults(t *testing.T) {
	c, err := parse(env(nil))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := Config{
		Config: settings.Config{
			ListenAddr: "127.0.0.1:8090", PublicURL: "http://127.0.0.1:8090/a2a",
			SessionIdleTTL: 2160 * time.Hour,
			AuthTokenFile:  "/run/secrets/tokens", AuthHeader: "Authorization",
			Store: settings.StoreSQLite, SQLitePath: "cma-addon.db", TaskRetention: 720 * time.Hour,
			Lease:    settings.Lease{Duration: 15 * time.Second, RenewDeadline: 10 * time.Second, RetryPeriod: 2 * time.Second},
			PodName:  c.PodName,
			LogLevel: slog.LevelInfo,
		},
		AgentID: "agent_test", EnvironmentID: "env_test", ToolResultTimeout: 10 * time.Minute,
		MaxAgents: 100, MaxRunningTurnsPerAgent: 8,
	}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("Parse =\n%+v\nwant\n%+v", c, want)
	}
}

func TestEverySetting(t *testing.T) {
	allowlist := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_011a"]}}`)
	c, err := parse(env(map[string]string{
		"CMA_ALLOWLIST_FILE": allowlist, "CMA_MAX_AGENTS": "500", "CMA_MAX_RUNNING_TURNS_PER_AGENT": "1",
		"LISTEN_ADDR": ":9000", "PUBLIC_URL": "http://cma.agents.svc:9000/a2a",
		"SESSION_IDLE_TTL": "0", "TOOL_RESULT_TIMEOUT": "90s", "CMA_VAULT_IDS": "vlt_011CZkZDLs7fYzm1hXNPeRjv,vlt_02b",
		"AUTH_HEADER": "x-kourier-token",
		"STORE":       "postgres", "POSTGRES_DSN": "postgres://u:fake-password@db/cma", "TASK_RETENTION": "0",
		"LEASE_DURATION": "30s", "LEASE_RENEW_DEADLINE": "20s", "LEASE_RETRY_PERIOD": "4s",
		"ADVERTISE_URL": "http://10.0.0.7:9000", "POD_NAME": "cma-0", "LOG_LEVEL": "DEBUG",
	}))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := Config{
		Config: settings.Config{
			ListenAddr: ":9000", PublicURL: "http://cma.agents.svc:9000/a2a",
			AuthTokenFile: "/run/secrets/tokens", AuthHeader: "X-Kourier-Token",
			Store: settings.StorePostgres, SQLitePath: "cma-addon.db", PostgresDSN: "postgres://u:fake-password@db/cma",
			Lease:        settings.Lease{Duration: 30 * time.Second, RenewDeadline: 20 * time.Second, RetryPeriod: 4 * time.Second},
			AdvertiseURL: "http://10.0.0.7:9000", PodName: "cma-0", LogLevel: slog.LevelDebug,
		},
		AgentID: "agent_test", EnvironmentID: "env_test", ToolResultTimeout: 90 * time.Second,
		VaultIDs:  []string{"vlt_011CZkZDLs7fYzm1hXNPeRjv", "vlt_02b"},
		MaxAgents: 500, MaxRunningTurnsPerAgent: 1,
	}
	if c.Allowlist == nil {
		t.Fatal("Allowlist = nil, want the file's")
	}
	if teamA, ok := c.Allowlist.Current().Namespace("team-a"); !ok || !teamA.AllowsAgent("agent_011a") {
		t.Fatalf("Allowlist team-a = %+v, %v; want agent_011a", teamA, ok)
	}
	want.Allowlist = c.Allowlist
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("Parse =\n%+v\nwant\n%+v", c, want)
	}
}

// The adapter's own variables. The shared ones are the kit's, and tested there.
func TestRefused(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overrides map[string]string
		want      string // the whole error
	}{
		{"agent without environment", map[string]string{"CMA_ENVIRONMENT_ID": ""},
			"CMA_ENVIRONMENT_ID is required with CMA_AGENT_ID: the single agent needs both"},
		{"environment without agent", map[string]string{"CMA_AGENT_ID": ""},
			"CMA_AGENT_ID is required with CMA_ENVIRONMENT_ID: the single agent needs both"},
		{"neither agent nor allowlist", map[string]string{"CMA_AGENT_ID": "", "CMA_ENVIRONMENT_ID": ""}, neither},
		{"allowlist with half an agent", map[string]string{"CMA_ENVIRONMENT_ID": "", "CMA_ALLOWLIST_FILE": "/run/allowlist.json"},
			"CMA_ENVIRONMENT_ID is required with CMA_AGENT_ID: the single agent needs both"},
		{"allowlist file missing", map[string]string{"CMA_ALLOWLIST_FILE": "/nonexistent/allowlist.json"},
			"CMA_ALLOWLIST_FILE: read the allowlist: open /nonexistent/allowlist.json: no such file or directory"},
		{"vaults without agent", map[string]string{"CMA_AGENT_ID": "", "CMA_ENVIRONMENT_ID": "", "CMA_VAULT_IDS": "vlt_a"},
			"CMA_VAULT_IDS is set without CMA_AGENT_ID and CMA_ENVIRONMENT_ID: it names the single agent's vaults\n" + neither},
		{"max agents zero", map[string]string{"CMA_MAX_AGENTS": "0"}, `CMA_MAX_AGENTS "0" is not a whole number from 1 to 500`},
		{"max agents past the ceiling", map[string]string{"CMA_MAX_AGENTS": "501"}, `CMA_MAX_AGENTS "501" is not a whole number from 1 to 500`},
		{"max agents negative", map[string]string{"CMA_MAX_AGENTS": "-1"}, `CMA_MAX_AGENTS "-1" is not a whole number from 1 to 500`},
		{"max agents not a number", map[string]string{"CMA_MAX_AGENTS": "many"}, `CMA_MAX_AGENTS "many" is not a whole number from 1 to 500`},
		{"max agents a fraction", map[string]string{"CMA_MAX_AGENTS": "1.5"}, `CMA_MAX_AGENTS "1.5" is not a whole number from 1 to 500`},
		{"max turns zero", map[string]string{"CMA_MAX_RUNNING_TURNS_PER_AGENT": "0"},
			`CMA_MAX_RUNNING_TURNS_PER_AGENT "0" is not a whole number from 1 to 100`},
		{"max turns past the ceiling", map[string]string{"CMA_MAX_RUNNING_TURNS_PER_AGENT": "101"},
			`CMA_MAX_RUNNING_TURNS_PER_AGENT "101" is not a whole number from 1 to 100`},
		{"max turns not a number", map[string]string{"CMA_MAX_RUNNING_TURNS_PER_AGENT": "8x"},
			`CMA_MAX_RUNNING_TURNS_PER_AGENT "8x" is not a whole number from 1 to 100`},
		{"tool timeout negative", map[string]string{"TOOL_RESULT_TIMEOUT": "-5s"}, `TOOL_RESULT_TIMEOUT "-5s" is not a duration of zero or more`},
		{"tool timeout not a duration", map[string]string{"TOOL_RESULT_TIMEOUT": "10"}, `TOOL_RESULT_TIMEOUT "10" is not a Go duration such as 90s or 720h`},
		{"vault ID without the prefix", map[string]string{"CMA_VAULT_IDS": "vlt_a,ghp_fake"},
			"CMA_VAULT_IDS entry 2 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID that is the prefix alone", map[string]string{"CMA_VAULT_IDS": "vlt_"},
			"CMA_VAULT_IDS entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID with another character", map[string]string{"CMA_VAULT_IDS": "vlt_a-b"},
			"CMA_VAULT_IDS entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"empty vault entry", map[string]string{"CMA_VAULT_IDS": "vlt_a,,vlt_b"},
			"CMA_VAULT_IDS entry 2 is empty: separate the vault IDs with single commas"},
		{"trailing comma", map[string]string{"CMA_VAULT_IDS": "vlt_a,"},
			"CMA_VAULT_IDS entry 2 is empty: separate the vault IDs with single commas"},
		{"vault named twice", map[string]string{"CMA_VAULT_IDS": "vlt_a,vlt_b,vlt_a"},
			"CMA_VAULT_IDS entry 3 repeats entry 1"},
		{"over the cap", map[string]string{"CMA_VAULT_IDS": vaults(maxVaultIDs + 1)},
			fmt.Sprintf("CMA_VAULT_IDS names %d vaults, and a session may carry at most %d", maxVaultIDs+1, maxVaultIDs)},
		{"at the cap with a trailing comma", map[string]string{"CMA_VAULT_IDS": vaults(maxVaultIDs) + ","},
			fmt.Sprintf("CMA_VAULT_IDS entry %d is empty: separate the vault IDs with single commas", maxVaultIDs+1)},
		{"over the cap with a bad entry", map[string]string{"CMA_VAULT_IDS": vaults(maxVaultIDs) + ",ghp_fake"},
			fmt.Sprintf("CMA_VAULT_IDS entry %d is not a vault ID: vlt_ and then letters and digits", maxVaultIDs+1)},
		{"own before shared", map[string]string{"CMA_AGENT_ID": "", "CMA_ENVIRONMENT_ID": "", "LOG_LEVEL": "chatty"},
			neither + "\n" + `LOG_LEVEL "chatty" is not debug, info, warn or error`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parse(env(tc.overrides))
			if err == nil {
				t.Fatal("Parse accepted it")
			}
			if err.Error() != tc.want {
				t.Errorf("error =\n%s\nwant\n%s", err, tc.want)
			}
		})
	}
}

// neither is the refusal of a start that serves no agent.
const neither = "set CMA_AGENT_ID and CMA_ENVIRONMENT_ID to serve the single agent (deprecated), " +
	"or CMA_ALLOWLIST_FILE to serve ClaudeManagedAgent resources"

// The allowlist alone serves the ClaudeManagedAgents and no single agent.
func TestAllowlistAlone(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_a1"]}}`)
	c, err := parse(env(map[string]string{"CMA_AGENT_ID": "", "CMA_ENVIRONMENT_ID": "", "CMA_ALLOWLIST_FILE": path}))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.Legacy() || c.Allowlist == nil {
		t.Fatalf("Legacy %v, allowlist %v; want the allowlist alone", c.Legacy(), c.Allowlist != nil)
	}
	if ns, ok := c.Allowlist.Current().Namespace("team-a"); !ok || !ns.AllowsAgent("agent_a1") {
		t.Fatal("the allowlist does not hold the file's namespace")
	}
}

// The integer settings at their bounds.
func TestMaxSettingsBounds(t *testing.T) {
	for _, tc := range []struct {
		key, v                string
		agents, turnsPerAgent int
	}{
		{"CMA_MAX_AGENTS", "1", 1, 8},
		{"CMA_MAX_AGENTS", "500", 500, 8},
		{"CMA_MAX_AGENTS", " 42 ", 42, 8},
		{"CMA_MAX_RUNNING_TURNS_PER_AGENT", "1", 100, 1},
		{"CMA_MAX_RUNNING_TURNS_PER_AGENT", "100", 100, 100},
	} {
		c, err := parse(env(map[string]string{tc.key: tc.v}))
		if err != nil {
			t.Fatalf("%s=%q: %v", tc.key, tc.v, err)
		}
		if c.MaxAgents != tc.agents || c.MaxRunningTurnsPerAgent != tc.turnsPerAgent {
			t.Errorf("%s=%q: MaxAgents %d, MaxRunningTurnsPerAgent %d; want %d and %d",
				tc.key, tc.v, c.MaxAgents, c.MaxRunningTurnsPerAgent, tc.agents, tc.turnsPerAgent)
		}
	}
}

// A bad allowlist file stops the start, and its refusal names the variable without the file's contents.
func TestBadAllowlistFileRefused(t *testing.T) {
	const canary = "agent_fakeCanaryOfAnotherTeam"
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["`+canary+`", "`+canary+`"]}}`)
	_, err := parse(env(map[string]string{"CMA_ALLOWLIST_FILE": path}))
	want := "CMA_ALLOWLIST_FILE: the allowlist's namespace 1: agentIds entry 2 repeats entry 1"
	if err == nil || err.Error() != want {
		t.Fatalf("error %v, want %s", err, want)
	}
}

// The single agent is the one CMA_AGENT_ID and CMA_ENVIRONMENT_ID name, which the adapter warns is deprecated.
func TestLegacyIsDeprecated(t *testing.T) {
	c, err := parse(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Legacy() {
		t.Fatal("Legacy = false with CMA_AGENT_ID and CMA_ENVIRONMENT_ID set")
	}
	var out bytes.Buffer
	c.WarnDeprecated(slog.New(slog.NewTextHandler(&out, nil)))
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=WARN") || !strings.Contains(got, "deprecated") {
		t.Fatalf("logged %q, want one WARN line that says deprecated", got)
	}

	out.Reset()
	managed := Config{MaxAgents: 100, MaxRunningTurnsPerAgent: 8}
	if managed.Legacy() {
		t.Fatal("Legacy = true with no agent")
	}
	managed.WarnDeprecated(slog.New(slog.NewTextHandler(&out, nil)))
	if out.Len() != 0 {
		t.Fatalf("logged %q with no single agent, want nothing", out.String())
	}
}

// vaults is a CMA_VAULT_IDS of n well-formed IDs.
func vaults(n int) string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("vlt_%d", i)
	}
	return strings.Join(ids, ",")
}

// CMA_VAULT_IDS: unset is no vaults, and the IDs keep their order, which is the order the API matches credentials in
// (its documentation says the first vault with a match wins). Space around an ID is dropped.
func TestVaultIDs(t *testing.T) {
	for _, tc := range []struct {
		name, v string
		want    []string
	}{
		{"unset", "", nil},
		{"one", "vlt_011CZkZDLs7fYzm1hXNPeRjv", []string{"vlt_011CZkZDLs7fYzm1hXNPeRjv"}},
		{"several, in order", "vlt_b,vlt_a,vlt_C9", []string{"vlt_b", "vlt_a", "vlt_C9"}},
		{"spaces around the IDs", " vlt_a , vlt_b ", []string{"vlt_a", "vlt_b"}},
		{"at the cap", vaults(maxVaultIDs), strings.Split(vaults(maxVaultIDs), ",")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := parse(env(map[string]string{"CMA_VAULT_IDS": tc.v}))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(c.VaultIDs, tc.want) {
				t.Errorf("VaultIDs = %q, want %q", c.VaultIDs, tc.want)
			}
		})
	}
}

// A malformed entry is named by its position, never shown: a token pasted into the variable by mistake stays out of
// the log.
func TestVaultIDsRefusalHidesTheValue(t *testing.T) {
	const pasted = "ghp_fakeTokenPastedByMistake"
	_, err := parse(env(map[string]string{"CMA_VAULT_IDS": pasted}))
	if err == nil || strings.Contains(err.Error(), pasted) {
		t.Fatalf("error %v: want a refusal that does not show the value", err)
	}
}

// How the adapter reads the shared variables: the token check alone (the OIDC_* variables are not read), and its own
// name for itself in the refusal of AUTH_DISABLED.
func TestSharedAsTheAdapterReadsThem(t *testing.T) {
	c, err := parse(env(map[string]string{"OIDC_ISSUER": "https://issuer.example.test", "OIDC_AUDIENCE": "a", "OIDC_SUBJECT": "s"}))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if c.OIDC() {
		t.Errorf("OIDC = true, want the OIDC_* variables unread")
	}
	for _, tc := range []struct {
		overrides map[string]string
		want      string
	}{
		{map[string]string{"AUTH_TOKEN_FILE": ""}, "AUTH_TOKEN_FILE is required (or AUTH_DISABLED=true on a loopback LISTEN_ADDR)"},
		{map[string]string{"AUTH_TOKEN_FILE": "", "AUTH_DISABLED": "true", "LISTEN_ADDR": ":8090", "PUBLIC_URL": "http://cma.agents.svc:8090/a2a"},
			`AUTH_DISABLED=true needs a loopback LISTEN_ADDR, and ":8090" is not one: anyone who reaches the adapter could run the agent`},
	} {
		if _, err := parse(env(tc.overrides)); err == nil || err.Error() != tc.want {
			t.Errorf("%v: error %v, want %s", tc.overrides, err, tc.want)
		}
	}
}

// A URL whose host is a port alone names no host a caller could reach: refused for PUBLIC_URL, set or made from
// LISTEN_ADDR, and for ADVERTISE_URL. The adapter accepted one before it read its settings through the kit.
func TestHostlessURLsRefused(t *testing.T) {
	for _, tc := range []struct {
		name      string
		overrides map[string]string
		want      string
	}{
		{"public url", map[string]string{"LISTEN_ADDR": ":8090", "PUBLIC_URL": "http://:8090"},
			`PUBLIC_URL "http://:8090" is not an http or https URL with a host`},
		{"public url made from LISTEN_ADDR", map[string]string{"LISTEN_ADDR": ":8090"},
			`PUBLIC_URL is unset and the one made from LISTEN_ADDR, "http://:8090/a2a", is not an http or https URL with a host: ` +
				"set PUBLIC_URL to the URL callers reach the A2A endpoint at"},
		{"advertise url", map[string]string{"STORE": "postgres", "POSTGRES_DSN": "postgres://db/cma", "ADVERTISE_URL": "http://:8090"},
			`ADVERTISE_URL "http://:8090" is not an http or https URL with a host`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parse(env(tc.overrides)); err == nil || err.Error() != tc.want {
				t.Errorf("error %v, want %s", err, tc.want)
			}
		})
	}
}

// Each of the adapter's own variables is in Vars, so the runtime reads it: one left out would read as its zero value,
// and a TOOL_RESULT_TIMEOUT of 0 waits for ever.
func TestOwnVarsDeclared(t *testing.T) {
	_, own, err := settings.Parse(env(nil), spec())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for _, v := range []interface {
		Key() string
		Declared(settings.Values) bool
	}{agentID, environmentID, toolResultTimeout, vaultIDs, allowlistFile, maxAgents, maxRunningTurns} {
		if !v.Declared(own) {
			t.Errorf("%s is not declared", v.Key())
		}
	}
}
