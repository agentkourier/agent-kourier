package kindmanifests_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/test/e2e"
	"github.com/agentkourier/agent-kourier/test/fakevendors"
)

const (
	// webhookReportManifest holds the fast tier's reported webhook Bindings and their AgentBackends.
	webhookReportManifest = "../../hack/kind/fast/webhook/report.yaml"
	// tierSlackConnection is the fast tier's own Slack connection, which the reported Bindings post their reports through.
	tierSlackConnection = "../../hack/kind/fast/agent-kourier/config/chatconnection.yaml"
)

// TestTheReportedWebhookBindingsResolveWithTheTiersSlackConnection: report.yaml's two Bindings resolve (config.ResolvePartial, as the broker
// resolves what it serves) beside the GitHub recipe's connection and the tier's Slack connection, which admits their namespace; each is on the
// repository and the stub agent that test/e2e names, sends deploy_webhook's agent token, and reports in test/e2e's channel through the tier's
// Slack connection.
func TestTheReportedWebhookBindingsResolveWithTheTiersSlackConnection(t *testing.T) {
	var set config.Set
	for _, doc := range objects(t, tierSlackConnection) {
		set.ChatConnections = append(set.ChatConnections, *decodeAs[v1alpha1.ChatConnection](t, doc))
	}
	set.ChatConnections = append(set.ChatConnections, *decodeAs[v1alpha1.ChatConnection](t, recipeDoc(t, fakevendors.GitHub, "chatconnection.yaml")))
	for _, doc := range objects(t, webhookReportManifest) {
		switch doc["kind"] {
		case config.KindAgentBackend:
			set.AgentBackends = append(set.AgentBackends, *decodeAs[v1alpha1.AgentBackend](t, doc))
		case config.KindBinding:
			set.Bindings = append(set.Bindings, *decodeAs[v1alpha1.Binding](t, doc))
		default:
			t.Errorf("%s holds a %v; want only AgentBackends and Bindings", webhookReportManifest, doc["kind"])
		}
	}
	snap, rejected := config.ResolvePartial(&set)
	for _, r := range rejected {
		t.Errorf("the Binding %s/%s is not served: %s: %s", r.Namespace, r.Name, r.Reason, r.Message)
	}
	served := map[string]config.ResolvedBinding{}
	for _, rb := range snap.Bindings() {
		served[rb.Binding.Namespace+"/"+rb.Binding.Name] = rb
	}
	token := libVar(t, `printf %s "${WEBHOOK_AGENT_TOKEN}"`)
	for _, tc := range []struct{ binding, repo, agent string }{
		{e2e.ReportBinding, e2e.ReportRepo, "scenario-alert"},
		{e2e.ReportFailsBinding, e2e.ReportFailsRepo, "scenario-fails"},
	} {
		rb, ok := served[tc.binding]
		if !ok {
			t.Errorf("no Binding %s is served; served are %v", tc.binding, slices.Sorted(maps.Keys(served)))
			continue
		}
		chat := rb.Binding.Spec.Chat
		if c := rb.Connection; c.Namespace+"/"+c.Name != e2e.WebhookConnection(fakevendors.GitHub) || chat.Channel != tc.repo {
			t.Errorf("the Binding %s is on %s/%s, channel %s; want %s, channel %s", tc.binding, c.Namespace, c.Name, chat.Channel,
				e2e.WebhookConnection(fakevendors.GitHub), tc.repo)
		}
		if b := rb.Backend.Spec; b.Dialect != v1alpha1.DialectA2A || b.URL != stubAgentURL+"/agents/kagent/"+tc.agent {
			t.Errorf("the Binding %s reaches %s at %s; want the a2a dialect at the stub's kagent/%s", tc.binding, b.Dialect, b.URL, tc.agent)
		}
		if ref := rb.Binding.Spec.Identity.TokenSecretRef; ref == nil || ref.Name != token {
			t.Errorf("the Binding %s sends the token of %+v; want the Secret %s, which deploy_webhook makes", tc.binding, ref, token)
		}
		if r := rb.Report; r == nil || r.Namespace+"/"+r.Name != e2e.ReportConnection || r.Spec.Platform != v1alpha1.PlatformSlack {
			t.Errorf("the Binding %s reports through %+v; want the Slack connection %s", tc.binding, r, e2e.ReportConnection)
		}
		if chat.Report == nil || chat.Report.Channel != e2e.ReportChannel {
			t.Errorf("the Binding %s reports in %+v; want the channel %s", tc.binding, chat.Report, e2e.ReportChannel)
		}
	}
	if len(served) != 2 {
		t.Errorf("%s serves %v; want the two reported Bindings", webhookReportManifest, slices.Sorted(maps.Keys(served)))
	}
}
