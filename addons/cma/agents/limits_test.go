package agents

import (
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/limitsdoc"
)

// TestLimitsPage holds the limits of the ClaudeManagedAgents' serving to docs/reference/limits.md: the probe's timeout
// at start, the takeover's wait for the first read, the retry of an agent not yet served, and the status writer's gap,
// timeout, back-off cap and message length, and the agent definitions' resync, sweep gap, write back-off and its cap,
// and each workspace call's timeout.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Duration(t, "cma.probe-timeout", probeTimeout)
	limitsdoc.Duration(t, "cma.sync-wait", DefaultSyncWait)
	limitsdoc.Duration(t, "cma.retry", retryInterval)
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
}
