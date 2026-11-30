package v1alpha1

import (
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/limitsdoc"
)

// TestLimitsPage holds the caps of a ClaudeManagedAgent's spec to docs/reference/limits.md. The vaults' cap is the
// one CMA_VAULT_IDS has (the config package holds that one to the same row), so an agent declared by a resource and
// one set by the legacy settings may name as many.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "cma.caller-digests", maxDigests)
	limitsdoc.Count(t, "cma.vault-ids", maxVaultIDs)
	limitsdoc.Count(t, "cma.id-length", MaxIDLength)
}
