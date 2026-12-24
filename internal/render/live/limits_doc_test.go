package live

import (
	"testing"

	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// TestLimitsPage holds the page docs/reference/limits.md to how many steps a live reply shows, and how often a failed write is tried.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "steps", maxSteps)
	limitsdoc.Count(t, "stepsListed", maxListed)
	limitsdoc.Count(t, "renderAttempts", defaultAttempts)
}

// TestLimitsPageHoldsTheWaitForADownConnection holds the page to how often a write is tried again and how long the final text is
// waited for while its connection is down.
func TestLimitsPageHoldsTheWaitForADownConnection(t *testing.T) {
	limitsdoc.Duration(t, "renderRetry", defaultThrottle)
	limitsdoc.Duration(t, "renderFinal", defaultFinalDeadline)
}

// TestLimitsPageHoldsTheWaitForTheCards holds the page to how long the prompt of an approval waits for the reply's last write.
func TestLimitsPageHoldsTheWaitForTheCards(t *testing.T) {
	limitsdoc.Duration(t, "cardsWait", cardsWait)
}
