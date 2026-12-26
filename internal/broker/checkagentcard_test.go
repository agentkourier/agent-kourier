package broker

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/bindingcheck"
	"github.com/agentkourier/agent-kourier/internal/dialect"
	"github.com/agentkourier/agent-kourier/internal/identity"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// CheckAgentCard is the BackendReachable check of a running broker, the same fetch and the same classification, on Bindings of its
// own, which also hands back the card it fetched when the check is OK, and no card otherwise.
func TestCheckAgentCardIsTheProbesCheckWithTheCard(t *testing.T) {
	f := newFixture(t)
	out, card, err := CheckAgentCard(t.Context(), f.snaps, f.reader, "sre/oncall", asIs)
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
	out, card, err = CheckAgentCard(t.Context(), f.snaps, f.reader, "sre/oncall", asIs)
	want, _ := classifyAgent(&dialect.HTTPStatusError{Code: http.StatusUnauthorized})
	if err != nil || card != nil || out.Reason != bindingcheck.ReasonCredentialsRejected || out.Message != want.Message {
		t.Errorf("CheckAgentCard on a 401 = %+v, %+v, %v; want %+v and no card", out, card, err, want)
	}
}

// The bound of CheckAgentCard is the probe's own bound on the agent check, which the limits page states for agent-kourier try.
func TestLimitsPageAgentCardCheck(t *testing.T) {
	limitsdoc.Duration(t, "tryAgentCheck", innerBound(bindingProbeTimeout))
}

// agentMessagesWithAPointer is each message of BackendReachable that points at the operator's log, byte for byte as a Binding's status
// has it, with an error that gives it.
func agentMessagesWithAPointer() map[string]error {
	nobodyPlaced := errors.New("an error nobody placed")
	return map[string]error{
		"the request for the agent card failed; the operator's log has the cause": &url.Error{Op: "Get", URL: "http://agent/", Err: nobodyPlaced},
		"the agent card is larger than 1 MiB, which Agent Kourier does not read; the operator's log has the cause": fmt.Errorf("%w: more than %d bytes",
			dialect.ErrResponseTooLarge, dialect.MaxCardBytes),
		"a Secret behind a header of the AgentBackend cannot be read; the operator's log has the cause": fmt.Errorf("%w: %w", agent.ErrHeaderUnreadable, nobodyPlaced),
		"the Binding's token cannot be read; the operator's log has the cause":                          fmt.Errorf("%w: %w", agent.ErrTokenUnreadable, nobodyPlaced),
		`the token Secret "creds" cannot be read now; the operator's log has the cause`: fmt.Errorf("%w: %w", agent.ErrTokenUnreadable,
			&identity.SecretError{Namespace: "sre", Name: "creds", Key: "token", BindingNamespace: "sre", Err: nobodyPlaced}),
		`the Secret "gw" behind header "X-Api-Key" of the AgentBackend cannot be read now; the operator's log has the cause`: fmt.Errorf("%w: %w",
			agent.ErrHeaderUnreadable, &identity.SecretError{Namespace: "sre", Name: "gw", Key: "api", Header: "X-Api-Key", BindingNamespace: "sre", Err: nobodyPlaced}),
	}
}

// The status of a Binding points at the operator's log, word for word as it always has, and each message that does has its cause in the
// Outcome. What CheckAgentCard makes of one leaves out that clause and nothing else.
func TestOnlyCheckAgentCardLeavesOutTheOperatorsLog(t *testing.T) {
	const clause = "; the operator's log has the cause"
	for status, err := range agentMessagesWithAPointer() {
		out, ok := classifyAgent(err)
		if !ok || out.Message != status || out.Cause == "" {
			t.Errorf("classifyAgent(%v) = %+v, %t; want the message %q, and a cause", err, out, ok, status)
		}
		got := withoutOperatorLog(out)
		out.Message = strings.TrimSuffix(status, clause)
		if got != out {
			t.Errorf("withoutOperatorLog = %+v; want %+v", got, out)
		}
	}
	other, _ := classifyAgent(&dialect.HTTPStatusError{Code: http.StatusForbidden})
	if got := withoutOperatorLog(other); got != other {
		t.Errorf("withoutOperatorLog = %+v; want %+v, which points at no log, as it is", got, other)
	}
}

// The same failure, asked of the running broker's checker and of CheckAgentCard: the first is what the status says, and the second is the
// same Outcome without the pointer to the operator's log. The failures are a request that fails, a card past the bound and a token that
// cannot be read.
func TestCheckAgentCardAndTheStatusDifferOnlyInThePointer(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"name":"%s"}`, strings.Repeat("a", dialect.MaxCardBytes))
	}))
	t.Cleanup(large.Close)
	for _, tc := range []struct {
		name, url string
		readErr   error
		status    string
	}{
		{"a request that fails", closed.URL, nil, "the request for the agent card failed; the operator's log has the cause"},
		{"a card past the bound", large.URL, nil, "the agent card is larger than 1 MiB, which Agent Kourier does not read; the operator's log has the cause"},
		{"a token that cannot be read", closed.URL, errors.New("the cache is not there"), `the token Secret "creds" cannot be read now; the operator's log has the cause`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := &snaps{}
			held.p.Store(snapshot(t, tc.url, v1alpha1.DialectKagentV1, time.Hour))
			secrets := failingReader{value: jwt("a@example.test"), err: tc.readErr}
			b, err := NewBindings(held, secrets, discardAudit{}, Options{OnRejected: func(string) {}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(b.Close)
			status, err := agentChecker{bindings: b, timeout: innerBound(bindingProbeTimeout)}.CheckAgent(t.Context(), "sre/oncall")
			if err != nil || status.Message != tc.status {
				t.Fatalf("the status says %+v, %v; want %q", status, err, tc.status)
			}
			got, _, err := CheckAgentCard(t.Context(), held, secrets, "sre/oncall", asIs)
			want := withoutOperatorLog(status)
			if err != nil || got != want || strings.Contains(got.Message, "log") || got.Cause == "" {
				t.Errorf("CheckAgentCard = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

// asIs is a scrub of CheckAgentCard that leaves a text as it is.
func asIs(s string) string { return s }
