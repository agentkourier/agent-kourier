// Package config holds the adapter's own settings, which the kit's runtime reads from the environment with the ones
// every add-on shares (package settings) and checks, so that a setting the adapter cannot use stops it at start with an
// error that names the variable. An error never shows the value of a variable that may hold a secret (POSTGRES_DSN,
// AUTH_HEADER), nor what the allowlist file holds (Allowlist).
//
// The adapter serves the single agent that CMA_AGENT_ID and CMA_ENVIRONMENT_ID name, which is deprecated, and the
// ClaudeManagedAgent resources that the allowlist in CMA_ALLOWLIST_FILE allows. Until the adapter serves those, the
// single agent is required, and the allowlist is read and checked but not used.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/agentkourier/agent-kourier/addons/kit/settings"
)

// The adapter's own variables. Each reads the ones before it (settings.Func), so the order matters: CMA_VAULT_IDS and
// CMA_ALLOWLIST_FILE read the single agent's two.
var (
	agentID           = settings.Func("CMA_AGENT_ID", "", optional)
	environmentID     = settings.Func("CMA_ENVIRONMENT_ID", "", optional)
	toolResultTimeout = settings.Duration("TOOL_RESULT_TIMEOUT", "10m")
	vaultIDs          = settings.Func("CMA_VAULT_IDS", "", parseVaultIDs)
	allowlistFile     = settings.Func("CMA_ALLOWLIST_FILE", "", parseAllowlistFile)
	maxAgents         = settings.Func("CMA_MAX_AGENTS", "100", wholeNumber("CMA_MAX_AGENTS", maxAgentsCeiling))
	maxRunningTurns   = settings.Func("CMA_MAX_RUNNING_TURNS_PER_AGENT", "8",
		wholeNumber("CMA_MAX_RUNNING_TURNS_PER_AGENT", maxRunningTurnsCeiling))
)

// The most CMA_MAX_AGENTS and CMA_MAX_RUNNING_TURNS_PER_AGENT may be set to. Each is at least 1.
const (
	maxAgentsCeiling       = 500
	maxRunningTurnsCeiling = 100
)

// maxVaultIDs is the most vaults CMA_VAULT_IDS may name. The Managed Agents API documents no limit of its own; its
// documentation says a session matches an MCP server's credential in the first vault that has one (not tested here),
// so a long list is a mistake more often than a need. values.schema.json's maxItems for addons.cma.vaultIds is the same
// number (test/chart holds it).
const maxVaultIDs = 16

// Vars are the adapter's own variables, in the order they are read (runtime.Addon.Settings).
func Vars() []settings.Var {
	return []settings.Var{agentID, environmentID, toolResultTimeout, vaultIDs, allowlistFile, maxAgents, maxRunningTurns}
}

// Config is the adapter's settings.
type Config struct {
	settings.Config
	// AgentID and EnvironmentID name the single agent, deprecated: the CMA agent the adapter serves at /a2a, and the
	// environment its sessions run in. Both are set, or neither is (Legacy).
	AgentID, EnvironmentID string
	// ToolResultTimeout is how long a turn waits, with no session event, for a sandbox tool's result, or for the session
	// to resume after a requires_action idle that came straight after it; zero waits for ever.
	ToolResultTimeout time.Duration
	// VaultIDs are the vaults each new session of the single agent is created with, in order; none when nil. A session
	// keeps the vaults it was created with: the API takes them at create only.
	VaultIDs []string
	// Allowlist is the operator's allowlist of the CMA IDs each namespace's ClaudeManagedAgents may name, as read at
	// start; nil when CMA_ALLOWLIST_FILE is unset. Its Watch re-reads it.
	Allowlist *Allowlist
	// MaxAgents is the most agents the adapter serves, the single agent included.
	MaxAgents int
	// MaxRunningTurnsPerAgent is the most turns each agent runs at once.
	MaxRunningTurnsPerAgent int
}

// From is the adapter's settings: shared, the ones every add-on has, and its own, as the kit's runtime read them (Vars).
func From(shared settings.Config, own settings.Values) Config {
	return Config{Config: shared, AgentID: agentID.From(own), EnvironmentID: environmentID.From(own),
		ToolResultTimeout: toolResultTimeout.From(own), VaultIDs: vaultIDs.From(own), Allowlist: allowlistFile.From(own),
		MaxAgents: maxAgents.From(own), MaxRunningTurnsPerAgent: maxRunningTurns.From(own)}
}

// Legacy reports whether the adapter serves the single agent of CMA_AGENT_ID and CMA_ENVIRONMENT_ID.
func (c Config) Legacy() bool { return c.AgentID != "" }

// WarnDeprecated logs to log, at WARN, that the single agent is deprecated, if the adapter serves it.
func (c Config) WarnDeprecated(log *slog.Logger) {
	if c.Legacy() {
		log.Warn("the single agent of CMA_AGENT_ID and CMA_ENVIRONMENT_ID is deprecated")
	}
}

// optional reads a variable that may be unset, as it is.
func optional(v string, _ settings.Values) (string, error) { return v, nil }

// parseAllowlistFile checks which agents the settings serve, then reads the allowlist file v names, if any. The single
// agent needs CMA_AGENT_ID and CMA_ENVIRONMENT_ID both, and one of it and the allowlist is required. The adapter does
// not serve ClaudeManagedAgents yet, so the allowlist alone is refused.
func parseAllowlistFile(v string, earlier settings.Values) (*Allowlist, error) {
	agent, environment := agentID.From(earlier), environmentID.From(earlier)
	switch {
	case agent != "" && environment == "":
		return nil, errors.New("CMA_ENVIRONMENT_ID is required with CMA_AGENT_ID: the single agent needs both")
	case agent == "" && environment != "":
		return nil, errors.New("CMA_AGENT_ID is required with CMA_ENVIRONMENT_ID: the single agent needs both")
	case agent == "" && v == "":
		return nil, errors.New("set CMA_AGENT_ID and CMA_ENVIRONMENT_ID to serve the single agent (deprecated), " +
			"or CMA_ALLOWLIST_FILE to serve ClaudeManagedAgent resources")
	case agent == "":
		return nil, errors.New("CMA_ALLOWLIST_FILE is set without CMA_AGENT_ID and CMA_ENVIRONMENT_ID: " +
			"managed agents are not served yet, so the single agent is still required")
	case v == "":
		return nil, nil
	}
	a, err := LoadAllowlist(v)
	if err != nil {
		return nil, fmt.Errorf("CMA_ALLOWLIST_FILE: %w", err)
	}
	return a, nil
}

// wholeNumber reads the variable key as a whole number from 1 to ceiling. Space around it is dropped.
func wholeNumber(key string, ceiling int) func(v string, _ settings.Values) (int, error) {
	return func(v string, _ settings.Values) (int, error) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 1 || n > ceiling {
			return 0, fmt.Errorf("%s %q is not a whole number from 1 to %d", key, v, ceiling)
		}
		return n, nil
	}
}

// parseVaultIDs reads CMA_VAULT_IDS, the single agent's vaults: vault IDs separated by commas, each vlt_ and then
// letters and digits, with no repeat, at most maxVaultIDs of them. Space around an ID is dropped. A refusal names an
// entry by its position and never shows it, in case a credential was pasted in by mistake.
func parseVaultIDs(v string, earlier settings.Values) ([]string, error) {
	if v == "" {
		return nil, nil
	}
	if agentID.From(earlier) == "" && environmentID.From(earlier) == "" {
		return nil, errors.New("CMA_VAULT_IDS is set without CMA_AGENT_ID and CMA_ENVIRONMENT_ID: it names the single agent's vaults")
	}
	entries := strings.Split(v, ",")
	ids := make([]string, 0, len(entries))
	seen := make(map[string]int, len(entries))
	for i, e := range entries {
		id := strings.TrimSpace(e)
		switch {
		case id == "":
			return nil, fmt.Errorf("CMA_VAULT_IDS entry %d is empty: separate the vault IDs with single commas", i+1)
		case !vaultID(id):
			return nil, fmt.Errorf("CMA_VAULT_IDS entry %d is not a vault ID: vlt_ and then letters and digits", i+1)
		}
		if first, ok := seen[id]; ok {
			return nil, fmt.Errorf("CMA_VAULT_IDS entry %d repeats entry %d", i+1, first)
		}
		seen[id] = i + 1
		ids = append(ids, id)
	}
	// After the loop, so that a trailing comma or a bad entry is named as such, not counted as one vault too many.
	if len(ids) > maxVaultIDs {
		return nil, fmt.Errorf("CMA_VAULT_IDS names %d vaults, and a session may carry at most %d", len(ids), maxVaultIDs)
	}
	return ids, nil
}

// vaultID reports whether id has the shape of a vault ID: vlt_ and then one or more ASCII letters and digits. The
// API's examples have that shape (vlt_011CZkZDLs7fYzm1hXNPeRjv); whether the vault exists is the API's to say when a
// session is created.
func vaultID(id string) bool {
	rest, ok := strings.CutPrefix(id, "vlt_")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if !alphanumeric(r) {
			return false
		}
	}
	return true
}

// alphanumeric reports whether r is an ASCII letter or digit.
func alphanumeric(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
}
