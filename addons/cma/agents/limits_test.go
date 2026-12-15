package agents

import (
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/limitsdoc"
)

// TestLimitsPage holds the limits of the ClaudeManagedAgents' serving to docs/reference/limits.md: the probe's timeout
// at start, the takeover's wait for the first read, the retry of an agent not yet served, the probe of the provider's
// kinds, the lapse, touch, refresh and timeout of the claims, the status writer's gap, timeout, back-off cap and message
// length, the agent definitions' resync, sweep gap, write back-off and its cap, each workspace call's timeout, and how
// many referenced agents are read at one time.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Duration(t, "cma.probe-timeout", probeTimeout)
	limitsdoc.Duration(t, "cma.sync-wait", DefaultSyncWait)
	limitsdoc.Duration(t, "cma.retry", retryInterval)
	limitsdoc.Duration(t, "cma.provider-probe", DefaultProbeInterval)
	limitsdoc.Duration(t, "cma.claim-lapse", claimLapse)
	limitsdoc.Duration(t, "cma.claim-touch", claimTouch)
	limitsdoc.Duration(t, "cma.claims-refresh", claimsRefresh)
	limitsdoc.Duration(t, "cma.claims-timeout", claimsTimeout)
	limitsdoc.Duration(t, "cma.status-gap", statusGap)
	limitsdoc.Duration(t, "cma.status-timeout", statusTimeout)
	limitsdoc.Duration(t, "cma.status-backoff-cap", statusBackoffCap)
	limitsdoc.Count(t, "cma.status-message-bytes", maxMessage)
	limitsdoc.Duration(t, "cma.agent-resync", DefaultResync)
	limitsdoc.Duration(t, "cma.agent-sweep-gap", DefaultSweepGap)
	limitsdoc.Duration(t, "cma.agent-write-backoff", writeBackoff)
	limitsdoc.Duration(t, "cma.agent-write-backoff-cap", writeBackoffCap)
	limitsdoc.Duration(t, "cma.workspace-timeout", workspaceTimeout)
	limitsdoc.Count(t, "cma.agent-name", maxAgentName)
	limitsdoc.Count(t, "cma.reference-reads", checksAtOnce)
}
