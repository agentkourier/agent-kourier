package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/limitsdoc"
)

// TestLimitsPage holds the default of the adapter's own setting, TOOL_RESULT_TIMEOUT, and the most vaults
// CMA_VAULT_IDS may name, to docs/reference/limits.md and the add-on's reference page. The defaults of the shared
// settings are the kit's, which its tests hold.
func TestLimitsPage(t *testing.T) {
	c, err := parse(env(nil))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	limitsdoc.Duration(t, "cma.tool-result-timeout", c.ToolResultTimeout)
	limitsdoc.Count(t, "cma.vault-ids", maxVaultIDs)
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
