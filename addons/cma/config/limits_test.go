package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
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

// TestAllowlistLimitsPage holds the allowlist's limits to the pages.
func TestAllowlistLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "cma.allowlist-namespaces", maxAllowlistNamespaces)
	limitsdoc.Count(t, "cma.allowlist-ids", maxAllowlistIDs)
	limitsdoc.Bytes(t, "cma.allowlist-file-size", maxAllowlistBytes)
	limitsdoc.Duration(t, "cma.allowlist-reload", AllowlistReloadInterval)
}

// TestChartVaultLimit holds the chart's schema to the add-on's limit: addons.cma.vaultIds has maxItems maxVaultIDs, so
// that a render refuses a list the add-on would refuse at start, rather than the add-on's pod failing after an upgrade.
func TestChartVaultLimit(t *testing.T) {
	raw := chartFile(t, "values.schema.json")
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

// chartFile is a file of the chart, charts/agent-kourier, from this package's directory.
func chartFile(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "charts", "agent-kourier", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// bounds is a schema's minimum and maximum, unset when nil.
type bounds struct {
	Minimum *int `json:"minimum"`
	Maximum *int `json:"maximum"`
}

// idList is a schema for a list of IDs: its most items, and each item's shape and most characters.
type idList struct {
	MaxItems *int `json:"maxItems"`
	Items    struct {
		Pattern   string `json:"pattern"`
		MaxLength *int   `json:"maxLength"`
	} `json:"items"`
}

// TestChartManagedAgentsLimits holds the chart's schema for addons.cma.managedAgents to the add-on's limits, so that a render refuses
// what the add-on would refuse at start: maxAgents and maxRunningTurnsPerAgent from 1 to their ceilings, and the allowlist's most
// namespaces, IDs of a kind per namespace, and each ID's shape and length, those of a ClaudeManagedAgent's IDs (package v1alpha1). The allowlist file's size, 1 MiB, is not a rule the schema can state; the chart's
// values comment says it. It also holds the defaults that values.yaml writes for the two integer settings to the add-on's.
func TestChartManagedAgentsLimits(t *testing.T) {
	var s struct {
		Properties struct {
			Addons struct {
				Properties struct {
					CMA struct {
						Properties struct {
							ManagedAgents struct {
								Properties struct {
									MaxAgents       bounds `json:"maxAgents"`
									MaxRunningTurns bounds `json:"maxRunningTurnsPerAgent"`
									Allowlist       struct {
										MaxProperties        *int `json:"maxProperties"`
										AdditionalProperties struct {
											Properties map[string]idList `json:"properties"`
										} `json:"additionalProperties"`
									} `json:"allowlist"`
								} `json:"properties"`
							} `json:"managedAgents"`
						} `json:"properties"`
					} `json:"cma"`
				} `json:"properties"`
			} `json:"addons"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(chartFile(t, "values.schema.json"), &s); err != nil {
		t.Fatal(err)
	}
	m := s.Properties.Addons.Properties.CMA.Properties.ManagedAgents.Properties
	for _, tc := range []struct {
		name     string
		got      bounds
		ceiling  int
		constant string
	}{
		{"maxAgents", m.MaxAgents, maxAgentsCeiling, "maxAgentsCeiling"},
		{"maxRunningTurnsPerAgent", m.MaxRunningTurns, maxRunningTurnsCeiling, "maxRunningTurnsCeiling"},
	} {
		if deref(tc.got.Minimum) != 1 || deref(tc.got.Maximum) != tc.ceiling {
			t.Errorf("values.schema.json addons.cma.managedAgents.%s from %v to %v, want 1 to %d (%s)", tc.name, deref(tc.got.Minimum), deref(tc.got.Maximum), tc.ceiling, tc.constant)
		}
	}
	if got := m.Allowlist.MaxProperties; deref(got) != maxAllowlistNamespaces {
		t.Errorf("values.schema.json addons.cma.managedAgents.allowlist.maxProperties = %v, want %d (maxAllowlistNamespaces)", deref(got), maxAllowlistNamespaces)
	}
	ids := m.Allowlist.AdditionalProperties.Properties
	for key, pattern := range map[string]string{
		agentIDsKey:       v1alpha1.AgentIDPattern,
		environmentIDsKey: v1alpha1.EnvironmentIDPattern,
		vaultIDsKey:       v1alpha1.VaultIDPattern,
	} {
		list := ids[key]
		if got := list.MaxItems; deref(got) != maxAllowlistIDs {
			t.Errorf("values.schema.json addons.cma.managedAgents.allowlist.*.%s.maxItems = %v, want %d (maxAllowlistIDs)", key, deref(got), maxAllowlistIDs)
		}
		if got := list.Items.Pattern; got != pattern {
			t.Errorf("values.schema.json addons.cma.managedAgents.allowlist.*.%s.items.pattern = %q, want %q (package v1alpha1)", key, got, pattern)
		}
		if got := list.Items.MaxLength; deref(got) != v1alpha1.MaxIDLength {
			t.Errorf("values.schema.json addons.cma.managedAgents.allowlist.*.%s.items.maxLength = %v, want %d (v1alpha1.MaxIDLength)", key, deref(got), v1alpha1.MaxIDLength)
		}
	}
	if len(ids) != 3 {
		t.Errorf("values.schema.json addons.cma.managedAgents.allowlist entries have the keys %v, want the three the add-on reads", ids)
	}

	c, err := parse(env(nil))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	values := chartFile(t, "values.yaml")
	for key, want := range map[string]int{"maxAgents": c.MaxAgents, "maxRunningTurnsPerAgent": c.MaxRunningTurnsPerAgent} {
		found := regexp.MustCompile(`(?m)^\s+`+key+`:\s*([0-9]+)\s*$`).FindAllSubmatch(values, -1)
		if len(found) != 1 {
			t.Errorf("values.yaml has %d lines %s: <number>, and this test reads exactly one", len(found), key)
			continue
		}
		if got, _ := strconv.Atoi(string(found[0][1])); got != want {
			t.Errorf("values.yaml addons.cma.managedAgents.%s: %d, want the add-on's default %d", key, got, want)
		}
	}
}

func deref(p *int) any {
	if p == nil {
		return "unset"
	}
	return *p
}
