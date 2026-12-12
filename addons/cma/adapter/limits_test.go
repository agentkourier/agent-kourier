package adapter

import (
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/limitsdoc"
)

// TestLimitsPage holds the adapter's limits to docs/reference/limits.md: the cut of a tool result, and the keepalive
// that an executor with no Keepalive set (as Addon builds it) sends after, and the turns of one agent it runs at once
// when MaxRunningTurns is not set, which is CMA_MAX_RUNNING_TURNS_PER_AGENT's default too, and the wait for a session
// to stop the work it left at its budget, which no setting changes.
// The limits every add-on shares are the kit's, which its tests hold.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "cma.tool-result-runes", maxToolResultLength)
	limitsdoc.Duration(t, "cma.keepalive", (&Executor{}).keepalive())
	limitsdoc.Count(t, "cma.max-running-turns-per-agent", (&Executor{}).maxRunningTurns())
	limitsdoc.Duration(t, "cma.abandon-wait", (&Executor{}).abandonTimeout())
}
