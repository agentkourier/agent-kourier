// Package config holds the adapter's own settings, which the kit's runtime reads from the environment with the ones
// every add-on shares (package settings) and checks, so that a setting the adapter cannot use stops it at start with an
// error that names the variable. An error never shows the value of a variable that may hold a secret (POSTGRES_DSN,
// AUTH_HEADER).
package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/agentkourier/agent-kourier/addons/kit/settings"
)

// The adapter's own variables.
var (
	agentID           = settings.Required("CMA_AGENT_ID")
	environmentID     = settings.Required("CMA_ENVIRONMENT_ID")
	toolResultTimeout = settings.Duration("TOOL_RESULT_TIMEOUT", "10m")
	vaultIDs          = settings.Func("CMA_VAULT_IDS", "", parseVaultIDs)
)

// maxVaultIDs is the most vaults CMA_VAULT_IDS may name. The Managed Agents API documents no limit of its own; its
// documentation says a session matches an MCP server's credential in the first vault that has one (not tested here),
// so a long list is a mistake more often than a need. values.schema.json's maxItems for addons.cma.vaultIds is the same
// number (test/chart holds it).
const maxVaultIDs = 16

// Vars are the adapter's own variables, in the order they are read (runtime.Addon.Settings).
func Vars() []settings.Var {
	return []settings.Var{agentID, environmentID, toolResultTimeout, vaultIDs}
}

// Config is the adapter's settings.
type Config struct {
	settings.Config
	// AgentID and EnvironmentID name the CMA agent the adapter runs and the environment its sessions run in.
	AgentID, EnvironmentID string
	// ToolResultTimeout is how long a turn waits, with no session event, for a sandbox tool's result, or for the session
	// to resume after a requires_action idle that came straight after it; zero waits for ever.
	ToolResultTimeout time.Duration
	// VaultIDs are the vaults each new session is created with, in order; none when nil. A session keeps the vaults it
	// was created with: the API takes them at create only.
	VaultIDs []string
}

// From is the adapter's settings: shared, the ones every add-on has, and its own, as the kit's runtime read them (Vars).
func From(shared settings.Config, own settings.Values) Config {
	return Config{Config: shared, AgentID: agentID.From(own), EnvironmentID: environmentID.From(own),
		ToolResultTimeout: toolResultTimeout.From(own), VaultIDs: vaultIDs.From(own)}
}

// parseVaultIDs reads CMA_VAULT_IDS: vault IDs separated by commas, each vlt_ and then letters and digits, with no
// repeat, at most maxVaultIDs of them. Space around an ID is dropped. A refusal names an entry by its position and
// never shows it, in case a credential was pasted in by mistake.
func parseVaultIDs(v string, _ settings.Values) ([]string, error) {
	if v == "" {
		return nil, nil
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
