package config

import (
	"context"
	"slices"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
)

// reportSet is spec 7's examples and the webhook fixture (the connection agent-kourier-system/github and its Binding sre/pr-review),
// whose Binding reports to the connection and channel that report names.
func reportSet(t *testing.T, report *v1alpha1.ChatReport) *Set {
	t.Helper()
	set := specSet(t)
	hook, err := Load(context.Background(), "../../api/v1alpha1/testdata/webhook")
	if err != nil {
		t.Fatal(err)
	}
	set.ChatConnections = append(set.ChatConnections, hook.ChatConnections...)
	set.Bindings = append(set.Bindings, hook.Bindings...)
	set.Bindings[len(set.Bindings)-1].Spec.Chat.Report = report
	return set
}

// reportTo is a report to channel C0RUNS on the connection ns/name.
func reportTo(ns, name string) *v1alpha1.ChatReport {
	return &v1alpha1.ChatReport{ConnectionRef: v1alpha1.ObjectRef{Namespace: ns, Name: name}, Channel: "C0RUNS"}
}

// reportSecrets are spec 7's Secrets and the webhook connection's, and the key a test that turns slack-main into a Microsoft Teams
// connection needs.
func reportSecrets() fakeSecrets {
	s := specSecrets()
	s["agent-kourier-system/github-webhook"] = []string{"webhookSecret"}
	s["agent-kourier-system/slack-main"] = append(s["agent-kourier-system/slack-main"], "clientSecret")
	return s
}

// A webhook Binding's report names a Slack connection of the config, which the resolved Binding carries; the Binding is served on
// its own connection as before. A Binding without a report carries none.
func TestResolveCarriesTheReportConnection(t *testing.T) {
	snap, err := Resolve(context.Background(), reportSet(t, reportTo("agent-kourier-system", "slack-main")), reportSecrets())
	if err != nil {
		t.Fatal(err)
	}
	rb, ok := snap.Binding("sre", "pr-review")
	if !ok {
		t.Fatal("sre/pr-review is not served")
	}
	if rb.Connection.Name != "github" || rb.Report == nil || rb.Report.Namespace != "agent-kourier-system" || rb.Report.Name != "slack-main" {
		t.Errorf("resolved = connection %s, report %+v; want the Binding on github, reporting through agent-kourier-system/slack-main", rb.Connection.Name, rb.Report)
	}
	if other, _ := snap.Binding("sre", "sre-alerts"); other.Report != nil {
		t.Errorf("sre/sre-alerts reports through %+v; it names no report", other.Report)
	}
}

// A report that cannot be followed, or that names a connection that is not a Slack one, rejects the Binding, strictly and object by
// object, for the reason of a connectionRef that fails in the same way: the closed set of reasons gains none.
func TestResolveRejectsABadReport(t *testing.T) {
	const at = "spec.chat.report.connectionRef: "
	for _, tc := range []struct {
		name   string
		report *v1alpha1.ChatReport
		mutate func(*Set)
		reason RejectionReason
		msg    string
	}{
		{"a connection that is not there", reportTo("agent-kourier-system", "nope"), nil, ReasonConnectionNotFound,
			at + "ChatConnection agent-kourier-system/nope not found"},
		{"a connection in the Binding's own namespace that is not there", reportTo("", "slack-main"), nil, ReasonConnectionNotFound,
			at + "ChatConnection sre/slack-main not found"},
		{"a connection that does not allow the Binding's namespace", reportTo("agent-kourier-system", "slack-main"), func(s *Set) {
			s.ChatConnections[0].Spec.AllowedNamespaces = []string{"payments"}
			s.Bindings = slices.DeleteFunc(s.Bindings, func(b v1alpha1.Binding) bool { return b.Name != "pr-review" }) // the Slack Bindings would be rejected too
		}, ReasonNamespaceNotAllowed, at + "ChatConnection agent-kourier-system/slack-main does not allow namespace sre"},
		{"the webhook connection", reportTo("agent-kourier-system", "github"), nil, ReasonUnsupportedOnPlatform,
			at + `ChatConnection agent-kourier-system/github is on the "webhook" platform: a report is posted by a Slack connection (see ` + PlatformsPage + ")"},
		{"a Microsoft Teams connection", reportTo("agent-kourier-system", "slack-main"), func(s *Set) {
			s.ChatConnections[0].Spec.Platform, s.ChatConnections[0].Spec.Teams = v1alpha1.PlatformTeams, &v1alpha1.TeamsConnectionSpec{}
			s.Bindings = slices.DeleteFunc(s.Bindings, func(b v1alpha1.Binding) bool { return b.Name != "pr-review" })
		}, ReasonUnsupportedOnPlatform,
			at + `ChatConnection agent-kourier-system/slack-main is on the "teams" platform: a report is posted by a Slack connection (see ` + PlatformsPage + ")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := func() *Set {
				s := reportSet(t, tc.report)
				if tc.mutate != nil {
					tc.mutate(s)
				}
				return s
			}
			snap, rejections := ResolvePartial(build())
			if _, ok := snap.Binding("sre", "pr-review"); ok {
				t.Error("sre/pr-review is served; want it rejected")
			}
			want := []Rejection{rejected("pr-review", tc.reason, tc.msg)}
			if got := slices.DeleteFunc(rejections, func(r Rejection) bool { return r.Name != "pr-review" }); !slices.Equal(got, want) {
				t.Errorf("rejections of sre/pr-review = %+v; want %+v", got, want)
			}
			wantProblems(t, build(), reportSecrets(), "Binding sre/pr-review: "+tc.msg)
		})
	}
}
