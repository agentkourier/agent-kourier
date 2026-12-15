package authoring

import (
	"testing"

	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// TestLimitsPage holds docs/reference/limits.md to the pause before a check and the bound on an added object's file name.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Duration(t, "uiPause", CheckPause)
	limitsdoc.Count(t, "uiFileName", MaxFileNameBytes)
}

// Every State carries the pause before a check, for the page to wait as long as the code says.
func TestStateCarriesThePause(t *testing.T) {
	for _, files := range [][]config.File{nil, recipeFiles(t, "webhook-github")} {
		if st := stateOf(t, newSession(t, files), "", ""); st.PauseMS != CheckPause.Milliseconds() || st.PauseMS == 0 {
			t.Errorf("pauseMs = %d, want %d", st.PauseMS, CheckPause.Milliseconds())
		}
	}
}
