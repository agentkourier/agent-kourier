package broker

import (
	"net/http"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/bindingcheck"
	"github.com/agentkourier/agent-kourier/internal/dialect"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// CheckAgentCard is the BackendReachable check of a running broker, the same fetch and the same classification, on Bindings of its
// own, which also hands back the card it fetched when the check is OK, and no card otherwise.
func TestCheckAgentCardIsTheProbesCheckWithTheCard(t *testing.T) {
	f := newFixture(t)
	out, card, err := CheckAgentCard(t.Context(), f.snaps, f.reader, "sre/oncall")
	if err != nil || out.Status != bindingcheck.True || out.Reason != bindingcheck.ReasonOK {
		t.Fatalf("CheckAgentCard = %+v, %v; want True/OK", out, err)
	}
	if card == nil || card.Name == "" {
		t.Fatalf("card = %+v; want the agent's card, with its name", card)
	}
	if got, want := f.lastAuth(), "Bearer "+jwt("a@example.test"); got != want {
		t.Errorf("Authorization = %q, want the Binding's token", got)
	}

	url, _ := refusingBackend(t, http.StatusUnauthorized)
	f.snaps.p.Store(snapshot(t, url, v1alpha1.DialectKagentV1, time.Hour))
	out, card, err = CheckAgentCard(t.Context(), f.snaps, f.reader, "sre/oncall")
	want, _ := classifyAgent(&dialect.HTTPStatusError{Code: http.StatusUnauthorized})
	if err != nil || card != nil || out.Reason != bindingcheck.ReasonCredentialsRejected || out.Message != want.Message {
		t.Errorf("CheckAgentCard on a 401 = %+v, %+v, %v; want %+v and no card", out, card, err, want)
	}
}

// The bound of CheckAgentCard is the probe's own bound on the agent check, which the limits page states for agent-kourier try.
func TestLimitsPageAgentCardCheck(t *testing.T) {
	limitsdoc.Duration(t, "tryAgentCheck", innerBound(bindingProbeTimeout))
}
