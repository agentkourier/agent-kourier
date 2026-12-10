package v1alpha1

import (
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/limitsdoc"
)

// TestLimitsPage holds the caps of a ClaudeManagedAgent's spec, spec.agent's and the references' included, to
// docs/reference/limits.md. The vaults' cap is the one CMA_VAULT_IDS has (the config package holds that one to the same
// row), so an agent declared by a resource and one set by the legacy settings may name as many.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "cma.caller-digests", maxDigests)
	limitsdoc.Count(t, "cma.vault-ids", maxVaultIDs)
	limitsdoc.Count(t, "cma.id-length", MaxIDLength)
	limitsdoc.Count(t, "cma.ref-name", MaxObjectNameLength)
	limitsdoc.Count(t, "cma.ref-namespace", MaxNamespaceLength)

	limitsdoc.Count(t, "cma.agent-name", maxName)
	limitsdoc.Count(t, "cma.agent-description", maxDescription)
	limitsdoc.Count(t, "cma.agent-system", maxSystem)
	limitsdoc.Count(t, "cma.agent-model-id", MaxModelIDLength)
	limitsdoc.Count(t, "cma.agent-mcp-servers", maxMCPServers)
	limitsdoc.Count(t, "cma.agent-mcp-server-name", maxMCPServerName)
	limitsdoc.Count(t, "cma.agent-mcp-server-url", maxURL)
	limitsdoc.Count(t, "cma.agent-tools", maxTools)
	limitsdoc.Count(t, "cma.agent-toolset-configs", maxAgentToolConfigs)
	limitsdoc.Count(t, "cma.agent-mcp-toolset-configs", maxMCPToolConfigs)
	limitsdoc.Count(t, "cma.agent-tool-name", maxToolName)
	limitsdoc.Count(t, "cma.agent-domains", maxDomains)
	limitsdoc.Count(t, "cma.agent-domain-length", maxDomainLength)

	limitsdoc.Text(t, "cma.turn-list-cost-min", dollars(minListCostCents))
	limitsdoc.Count(t, "cma.turn-list-cost-max", maxListCostCents/100)
	limitsdoc.Duration(t, "cma.turn-timeout-min", minTurnTimeout)
	limitsdoc.Duration(t, "cma.turn-timeout-max", maxTurnTimeout)
}
