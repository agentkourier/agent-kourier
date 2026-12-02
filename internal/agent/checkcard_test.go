package agent

import (
	"errors"
	"strings"
	"testing"
)

// CheckCard is Check that also hands back the card it fetched: the agent's name, and its JSON-RPC interface pointed at the
// endpoint the dialect connected to. Its client is destroyed as Check's is, and a failure is Check's error with no card.
func TestCheckCardReturnsTheFetchedCard(t *testing.T) {
	fa := newFakeAgent(t, liveStream(t))
	p, d := newCountingPool(t, quick)
	card, err := p.CheckCard(t.Context(), targetFor(fa, "team/sre", token("t")))
	if err != nil {
		t.Fatal(err)
	}
	if card == nil || card.Name != "ask" {
		t.Fatalf("card = %+v, want the fake agent's, named ask", card)
	}
	if len(card.SupportedInterfaces) != 1 || !strings.HasPrefix(card.SupportedInterfaces[0].URL, fa.URL) {
		t.Errorf("interfaces = %+v, want one at the front door %s", card.SupportedInterfaces, fa.URL)
	}
	if d.created.Load() != 1 || d.destroyed.Load() != 1 {
		t.Errorf("%d clients created and %d destroyed, want the probe's one destroyed", d.created.Load(), d.destroyed.Load())
	}

	fa.noStreaming = true
	card, err = p.CheckCard(t.Context(), targetFor(fa, "team/sre", token("t")))
	if !errors.Is(err, ErrStreamingUnsupported) || card != nil {
		t.Errorf("CheckCard = %+v, %v; want no card and ErrStreamingUnsupported", card, err)
	}
}
