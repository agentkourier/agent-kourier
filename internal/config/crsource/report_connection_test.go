package crsource_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/config/crsource"
	"github.com/agentkourier/agent-kourier/internal/config/sourcetest"
)

// A report's connection that exists and that this broker does not read (its namespace is not admitted, or the limit on connections
// left it out) is one that is not there, as a connectionRef's is: the Binding is refused with ConnectionNotFound and is not served, so
// its deliveries stop. Once the broker serves the connection, the Binding is served with its report.
func TestABindingWhoseReportConnectionIsNotReadIsRefused(t *testing.T) {
	webhook := v1alpha1.ObjectRef{Namespace: sourcetest.ConnectionNamespace, Name: sourcetest.WebhookConnectionName}
	for _, tc := range []struct {
		name     string
		others   int // the older ChatConnections of the namespace teams
		admitted []string
		served   bool
	}{
		{"its namespace is not admitted", 0, nil, false},
		{"the limit on connections leaves it out", crsource.MaxServedConnections - 1, []string{"teams"}, false},
		{"it is served", crsource.MaxServedConnections - 2, []string{"teams"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leakCheck(t)
			objs := corpusObjects(t, append(sourcetest.Valid(t), sourcetest.Webhook(t)...))
			reporter := find(objs, "pr-review")
			if err := unstructured.SetNestedMap(reporter.Object, map[string]any{
				"connectionRef": map[string]any{"namespace": "teams", "name": "slack"}, "channel": "C0RUNS",
			}, "spec", "chat", "report"); err != nil {
				t.Fatal(err)
			}
			slack := teamConnection(objs, "teams", "slack", created, "sre")
			all := append(slices.DeleteFunc(slices.Clone(objs), func(u *unstructured.Unstructured) bool { return u.GetName() == "pr-review" }), reporter, slack)
			for i := range tc.others {
				all = append(all, teamConnection(objs, "teams", fmt.Sprintf("c%02d", i), created.Add(-time.Hour)))
			}
			rep := report(t, newCluster(t, all...).startAs(t, webhook, tc.admitted...))

			_, served := rep.Snapshot.Binding("sre", "pr-review")
			if served != tc.served {
				t.Errorf("sre/pr-review served = %v; want %v", served, tc.served)
			}
			i := slices.IndexFunc(rep.Rejections, func(r config.Rejection) bool { return r.Name == "pr-review" })
			switch {
			case tc.served && i >= 0:
				t.Errorf("rejection = %+v; want none", rep.Rejections[i])
			case !tc.served && i < 0:
				t.Errorf("rejections = %+v; want one of sre/pr-review", rep.Rejections)
			case !tc.served:
				const want = "spec.chat.report.connectionRef: ChatConnection teams/slack not found"
				if r := rep.Rejections[i]; r.Reason != config.ReasonConnectionNotFound || !strings.Contains(r.Message, want) || r.Served != 0 {
					t.Errorf("rejection = %+v; want %s, not served, with %q", r, config.ReasonConnectionNotFound, want)
				}
			}
		})
	}
}
