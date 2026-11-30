package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/limitsdoc"
)

// TestLimitsPage holds the defaults of the adapter's own settings (TOOL_RESULT_TIMEOUT, CMA_MAX_AGENTS and
// CMA_MAX_RUNNING_TURNS_PER_AGENT), the most the two integer settings may be set to, and the most vaults CMA_VAULT_IDS
// may name, to docs/reference/limits.md and the add-on's reference page. The defaults of the shared settings are the
// kit's, which its tests hold.
func TestLimitsPage(t *testing.T) {
	c, err := parse(env(nil))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	limitsdoc.Duration(t, "cma.tool-result-timeout", c.ToolResultTimeout)
	limitsdoc.Count(t, "cma.vault-ids", maxVaultIDs)
	limitsdoc.Count(t, "cma.max-agents", c.MaxAgents)
	limitsdoc.Count(t, "cma.max-agents-ceiling", maxAgentsCeiling)
	limitsdoc.Count(t, "cma.max-running-turns-per-agent", c.MaxRunningTurnsPerAgent)
	limitsdoc.Count(t, "cma.max-running-turns-per-agent-ceiling", maxRunningTurnsCeiling)
}

// TestAllowlistLimitsPage holds the allowlist's limits, and how often it is read again, to the pages.
func TestAllowlistLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "cma.allowlist-namespaces", maxAllowlistNamespaces)
	limitsdoc.Count(t, "cma.allowlist-ids", maxAllowlistIDs)
	limitsdoc.Bytes(t, "cma.allowlist-file-size", maxAllowlistBytes)
	limitsdoc.Duration(t, "cma.allowlist-reload", AllowlistReloadInterval)
}

// TestChartVaultLimit holds the chart's schema to the add-on's limit: addons.cma.vaultIds has maxItems maxVaultIDs, so
// that a render refuses a list the add-on would refuse at start, rather than the add-on's pod failing after an upgrade.
func TestChartVaultLimit(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "charts", "agent-kourier", "values.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties struct {
			Addons struct {
				Properties struct {
					CMA struct {
						Properties struct {
							VaultIDs struct {
								MaxItems *int `json:"maxItems"`
							} `json:"vaultIds"`
						} `json:"properties"`
					} `json:"cma"`
				} `json:"properties"`
			} `json:"addons"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	got := s.Properties.Addons.Properties.CMA.Properties.VaultIDs.MaxItems
	if got == nil || *got != maxVaultIDs {
		t.Errorf("values.schema.json addons.cma.vaultIds.maxItems = %v, want %d (maxVaultIDs)", deref(got), maxVaultIDs)
	}
}

func deref(p *int) any {
	if p == nil {
		return "unset"
	}
	return *p
}
