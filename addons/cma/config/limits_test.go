package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	limitsdoc.Count(t, "cma.allowlist-models", maxAllowlistModels)
	limitsdoc.Count(t, "cma.allowlist-model-id-length", v1alpha1.MaxModelIDLength)
	limitsdoc.Count(t, "cma.allowlist-mcp-hosts", maxAllowlistMCPHosts)
	limitsdoc.Count(t, "cma.allowlist-host-length", maxHostLength)
	limitsdoc.Count(t, "cma.allowlist-environment-refs", maxAllowlistEnvironmentRefs)
	limitsdoc.Count(t, "cma.allowlist-resource-name-length", v1alpha1.MaxObjectNameLength)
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

// idList is a schema for a list of IDs: its fewest and most items, whether each is unique, and each item's shape and most
// characters.
type idList struct {
	MinItems    *int `json:"minItems"`
	MaxItems    *int `json:"maxItems"`
	UniqueItems bool `json:"uniqueItems"`
	Items       struct {
		Pattern   string `json:"pattern"`
		MaxLength *int   `json:"maxLength"`
	} `json:"items"`
}

// definitionsSchema is the schema of an allowlist entry's agentDefinitions, and of its agentReferences.
type definitionsSchema struct {
	Type                 string            `json:"type"`
	AdditionalProperties json.RawMessage   `json:"additionalProperties"`
	Required             []string          `json:"required"`
	Properties           map[string]idList `json:"properties"`
}

// TestChartManagedAgentsLimits holds the chart's schema for addons.cma.managedAgents to the add-on's limits, so that a render refuses
// what the add-on would refuse at start: maxAgents and maxRunningTurnsPerAgent from 1 to their ceilings, and the allowlist's most
// namespaces, IDs of a kind per namespace, and each ID's shape and length, those of a ClaudeManagedAgent's IDs (package v1alpha1),
// an entry's agentDefinitions and agentReferences: no key but models, required with 1 to maxAllowlistModels model IDs, and
// mcpServerHosts, with at most maxAllowlistMCPHosts hosts, each list unique and each entry of the parser's shape and length; and its
// environmentRefs: at most maxAllowlistEnvironmentRefs, unique, each of a namespace and a name, both required, of the parser's
// shapes and lengths; and its ownEnvironmentRefs: a boolean. The allowlist file's
// size, 1 MiB, is not a rule the schema can state; the chart's values comment says it. It also holds the defaults that
// values.yaml writes for the two integer settings to the add-on's.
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
										MaxProperties *int `json:"maxProperties"`
										PropertyNames struct {
											Pattern string `json:"pattern"`
										} `json:"propertyNames"`
										AdditionalProperties struct {
											Properties map[string]json.RawMessage `json:"properties"`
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
	entry := m.Allowlist.AdditionalProperties.Properties
	for key, pattern := range map[string]string{
		agentIDsKey:       v1alpha1.AgentIDPattern,
		environmentIDsKey: v1alpha1.EnvironmentIDPattern,
		vaultIDsKey:       v1alpha1.VaultIDPattern,
	} {
		var list idList
		if err := json.Unmarshal(entry[key], &list); err != nil {
			t.Errorf("values.schema.json addons.cma.managedAgents.allowlist.*.%s: %v", key, err)
		}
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
	if len(entry) != len(entryKeys) {
		t.Errorf("values.schema.json addons.cma.managedAgents.allowlist entries have %d keys, want the %d the add-on reads", len(entry), len(entryKeys))
	}
	chartDefinitionsLimits(t, agentDefinitionsKey, entry[agentDefinitionsKey])
	chartDefinitionsLimits(t, agentReferencesKey, entry[agentReferencesKey])
	chartEnvironmentRefsLimits(t, entry[environmentRefsKey], m.Allowlist.PropertyNames.Pattern)
	var own struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(entry[ownEnvironmentRefsKey], &own); err != nil || own.Type != "boolean" {
		t.Errorf("values.schema.json addons.cma.managedAgents.allowlist.*.%s is type %q (%v), want a boolean", ownEnvironmentRefsKey, own.Type, err)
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

// chartDefinitionsLimits holds raw, the schema of an allowlist entry's key, agentDefinitions or agentReferences, to the parser's
// rules.
func chartDefinitionsLimits(t *testing.T, key string, raw json.RawMessage) {
	t.Helper()
	at := "values.schema.json addons.cma.managedAgents.allowlist.*." + key
	var d definitionsSchema
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("%s: %v, want a schema", at, err)
	}
	if d.Type != "object" || string(d.AdditionalProperties) != "false" {
		t.Errorf("%s is type %q with additionalProperties %s, want an object with no other key", at, d.Type, d.AdditionalProperties)
	}
	if len(d.Required) != 1 || d.Required[0] != modelsKey {
		t.Errorf("%s.required = %v, want [%s]", at, d.Required, modelsKey)
	}
	if len(d.Properties) != 2 {
		t.Errorf("%s has %d keys, want models and mcpServerHosts", at, len(d.Properties))
	}
	for _, tc := range []struct {
		key                  string
		fewest, most         int
		mostName, lengthName string // the constants most and length are
		pattern              string
		length               int
	}{
		{modelsKey, 1, maxAllowlistModels, "maxAllowlistModels", "v1alpha1.MaxModelIDLength", v1alpha1.ModelIDPattern, v1alpha1.MaxModelIDLength},
		{mcpServerHostsKey, 0, maxAllowlistMCPHosts, "maxAllowlistMCPHosts", "maxHostLength", hostPattern, maxHostLength},
	} {
		list, ok := d.Properties[tc.key]
		if !ok {
			t.Errorf("%s has no %s", at, tc.key)
			continue
		}
		if got := deref(list.MinItems); got != tc.fewest && (tc.fewest != 0 || got != "unset") {
			t.Errorf("%s.%s.minItems = %v, want %d", at, tc.key, got, tc.fewest)
		}
		if got := list.MaxItems; deref(got) != tc.most {
			t.Errorf("%s.%s.maxItems = %v, want %d (%s)", at, tc.key, deref(got), tc.most, tc.mostName)
		}
		if !list.UniqueItems {
			t.Errorf("%s.%s.uniqueItems is not true: the add-on refuses an entry named twice", at, tc.key)
		}
		if got := list.Items.Pattern; got != tc.pattern {
			t.Errorf("%s.%s.items.pattern = %q, want %q", at, tc.key, got, tc.pattern)
		}
		if got := list.Items.MaxLength; deref(got) != tc.length {
			t.Errorf("%s.%s.items.maxLength = %v, want %d (%s)", at, tc.key, deref(got), tc.length, tc.lengthName)
		}
	}
}

// chartEnvironmentRefsLimits holds raw, the schema of an allowlist entry's environmentRefs, to the parser's rules: at most
// maxAllowlistEnvironmentRefs entries, none twice, each an object of a namespace, of the shape of the allowlist's namespace
// names (namespacePattern, the schema's propertyNames for them) and at most 63 characters, and a name of
// v1alpha1.ObjectNamePattern and at most v1alpha1.MaxObjectNameLength characters, both required and no other key.
func chartEnvironmentRefsLimits(t *testing.T, raw json.RawMessage, namespacePattern string) {
	t.Helper()
	const at = "values.schema.json addons.cma.managedAgents.allowlist.*." + environmentRefsKey
	type field struct {
		Type      string `json:"type"`
		Pattern   string `json:"pattern"`
		MaxLength *int   `json:"maxLength"`
	}
	var s struct {
		Type        string `json:"type"`
		MaxItems    *int   `json:"maxItems"`
		UniqueItems bool   `json:"uniqueItems"`
		Items       struct {
			Type                 string           `json:"type"`
			AdditionalProperties json.RawMessage  `json:"additionalProperties"`
			Required             []string         `json:"required"`
			Properties           map[string]field `json:"properties"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s: %v, want a schema", at, err)
	}
	if s.Type != "array" || !s.UniqueItems || deref(s.MaxItems) != maxAllowlistEnvironmentRefs {
		t.Errorf("%s is type %q, uniqueItems %v, maxItems %v; want a unique array of at most %d (maxAllowlistEnvironmentRefs)",
			at, s.Type, s.UniqueItems, deref(s.MaxItems), maxAllowlistEnvironmentRefs)
	}
	if s.Items.Type != "object" || string(s.Items.AdditionalProperties) != "false" {
		t.Errorf("%s.items is type %q with additionalProperties %s, want an object with no other key", at, s.Items.Type, s.Items.AdditionalProperties)
	}
	if !slices.Equal(slices.Sorted(slices.Values(s.Items.Required)), []string{refNameKey, refNamespaceKey}) {
		t.Errorf("%s.items.required = %v, want [%s %s]", at, s.Items.Required, refNamespaceKey, refNameKey)
	}
	if len(s.Items.Properties) != 2 {
		t.Errorf("%s.items has %d keys, want namespace and name", at, len(s.Items.Properties))
	}
	for _, tc := range []struct {
		key, pattern, patternName string
		length                    int
		lengthName                string
	}{
		{refNamespaceKey, namespacePattern, "the allowlist's propertyNames", 63, "a namespace name's"},
		{refNameKey, v1alpha1.ObjectNamePattern, "v1alpha1.ObjectNamePattern", v1alpha1.MaxObjectNameLength, "v1alpha1.MaxObjectNameLength"},
	} {
		f, ok := s.Items.Properties[tc.key]
		switch {
		case !ok:
			t.Errorf("%s.items has no %s", at, tc.key)
		case f.Type != "string" || f.Pattern != tc.pattern || deref(f.MaxLength) != tc.length:
			t.Errorf("%s.items.%s is type %q, pattern %q, maxLength %v; want a string of %q (%s), at most %d (%s)",
				at, tc.key, f.Type, f.Pattern, deref(f.MaxLength), tc.pattern, tc.patternName, tc.length, tc.lengthName)
		}
	}
	if namespacePattern == "" {
		t.Errorf("values.schema.json addons.cma.managedAgents.allowlist has no propertyNames pattern")
	}
	// The namespace pattern is the parser's rule for a namespace name.
	re := regexp.MustCompile(namespacePattern)
	for _, name := range []string{"platform", "a", "team-1", "Platform", "-a", "a-", "a.b", "a_b", ""} {
		if got, want := re.MatchString(name), namespaceName(name); got != want {
			t.Errorf("the schema's namespace pattern matches %q: %v, and the parser's namespaceName: %v", name, got, want)
		}
	}
}

func deref(p *int) any {
	if p == nil {
		return "unset"
	}
	return *p
}
