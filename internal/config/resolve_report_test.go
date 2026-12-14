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

// heldSet is reportSet with a Binding of payments, payments/runs, on channel C0RUNS of slack-main, which sre/pr-review reports to, and with
// the Bindings that more adds.
func heldSet(t *testing.T, more ...v1alpha1.Binding) *Set {
	t.Helper()
	set := reportSet(t, reportTo("agent-kourier-system", "slack-main"))
	set.Bindings = append(set.Bindings, bindingLike(set, "payments", "runs", "C0RUNS", func(b *v1alpha1.Binding) {
		b.Spec.Identity = v1alpha1.Identity{UserID: "runs"} // the one it is a copy of reads a token from a Secret of sre
	}))
	set.Bindings = append(set.Bindings, more...)
	return set
}

// onWebhook is a copy of sre/pr-review of heldSet, named name, on channel of the webhook connection, made at minute, whose report is report.
func onWebhook(t *testing.T, name, channel string, minute int, report *v1alpha1.ChatReport) v1alpha1.Binding {
	t.Helper()
	set := reportSet(t, report)
	b := set.Bindings[len(set.Bindings)-1]
	b.Name, b.Spec.Chat.Channel, b.CreationTimestamp = name, channel, at(minute)
	return b
}

// heldByAnother is what sre/pr-review is told when its report's channel is payments/runs' channel, and withheldText what is added for a
// Binding of a source that fails one object at a time.
const (
	heldByAnother = "spec.chat.report.channel: C0RUNS on ChatConnection agent-kourier-system/slack-main is already bound by Binding payments/runs"
	withheldText  = " (this Binding is served, and its reports are not posted)"
)

// A report may not go to a channel that a Binding of another namespace holds on the report's connection, whichever of the two is the
// older and whichever comes first in the Set: the one that holds the channel keeps it, and the Binding that reports is served without its
// report, on the webhook channel that it holds itself. Another namespace can so stop the reports, and never the deliveries.
func TestAReportIntoAChannelOfAnotherNamespaceIsWithheld(t *testing.T) {
	for _, tc := range []struct {
		name             string
		reporter, holder int // minutes after the base instant
		first            string
	}{
		{"the holder is older", 2, 1, "pr-review"},
		{"the holder is made after the Binding that reports", 1, 2, "pr-review"},
		{"the holder is made after it and comes first in the Set", 1, 2, "runs"},
		{"both are of one age", 1, 1, "runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := func() *Set {
				set := heldSet(t)
				for i := range set.Bindings {
					switch set.Bindings[i].Name {
					case "pr-review":
						set.Bindings[i].CreationTimestamp = at(tc.reporter)
					case "runs":
						set.Bindings[i].CreationTimestamp = at(tc.holder)
					}
				}
				slices.SortStableFunc(set.Bindings, func(a, _ v1alpha1.Binding) int {
					if a.Name == tc.first {
						return -1
					}
					return 0
				})
				return set
			}
			snap, got := ResolvePartial(build())
			if want := []Rejection{rejected("pr-review", ReasonChannelConflict, heldByAnother)}; !slices.Equal(got, want) {
				t.Errorf("rejections = %+v; want %+v", got, want)
			}
			if rb, ok := snap.Binding("sre", "pr-review"); !ok || rb.Report != nil {
				t.Errorf("sre/pr-review = %+v, %v; want it served with no report", rb, ok)
			}
			if rb, ok := snap.BindingForChannel("agent-kourier-system", "github", "acme/widgets"); !ok || rb.Binding.Name != "pr-review" || rb.Report != nil {
				t.Errorf("acme/widgets is held by %+v, %v; want sre/pr-review, with no report", rb, ok)
			}
			if rb, ok := snap.BindingForChannel("agent-kourier-system", "slack-main", "C0RUNS"); !ok || rb.Binding.Name != "runs" {
				t.Errorf("C0RUNS is held by %+v, %v; want payments/runs", rb.Binding, ok)
			}
			wantProblems(t, build(), reportSecrets(), "Binding sre/pr-review: "+heldByAnother)
		})
	}
}

// A report may go to a channel that no Binding holds, or that one of the Binding's own namespace holds, and any number of Bindings may
// report to one channel: a report holds nothing. A Binding that is itself refused holds no channel, so it keeps no report out of it.
func TestAReportIntoAChannelThatNoOtherNamespaceHoldsIsServed(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Set)
		want []Rejection
	}{
		{"nobody holds it", func(s *Set) { s.Bindings = drop(s.Bindings, func(b v1alpha1.Binding) bool { return b.Name != "runs" }) }, nil},
		{"a Binding of the same namespace holds it", func(s *Set) { s.Bindings[3].Namespace = "sre" }, nil},
		{"another namespace holds the channel of that ID on another connection", func(s *Set) {
			other := s.ChatConnections[0]
			other.Name = "slack-two"
			s.ChatConnections = append(s.ChatConnections, other)
			s.Bindings[3].Spec.Chat.ConnectionRef.Name = "slack-two"
		}, nil},
		{"two Bindings of two namespaces report to it", func(s *Set) {
			s.ChatConnections[1].Spec.AllowedNamespaces = []string{"sre", "payments"}
			second := s.Bindings[2]
			second.Namespace, second.Spec.Chat.Channel = "payments", "acme/gadgets"
			s.Bindings[3] = second
		}, nil},
		{"the Binding that names it is itself refused", func(s *Set) { s.Bindings[3].Spec.Agent.BackendRef.Name = "nope" },
			[]Rejection{{Namespace: "payments", Name: "runs", Reason: ReasonBackendNotFound,
				Path: "spec.agent.backendRef", Message: "spec.agent.backendRef: AgentBackend agent-kourier-system/nope not found"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := heldSet(t)
			tc.edit(set)
			snap, got := ResolvePartial(set)
			if !slices.Equal(got, tc.want) {
				t.Errorf("rejections = %+v; want %+v", got, tc.want)
			}
			if rb, ok := snap.Binding("sre", "pr-review"); !ok || rb.Report == nil {
				t.Errorf("sre/pr-review = %+v, %v; want it served, with its report", rb, ok)
			}
		})
	}
}

// A Binding whose report is withheld keeps its own channel against a younger one, as any Binding that resolves does. One that lost its
// own channel is told so and nothing of its report, since it is not served.
func TestABindingWhoseReportIsWithheldKeepsItsOwnChannel(t *testing.T) {
	const lost = "spec.chat.channel: acme/widgets on ChatConnection agent-kourier-system/github is already bound by Binding sre/pr-review"
	set := heldSet(t, onWebhook(t, "younger", "acme/widgets", 5, reportTo("agent-kourier-system", "slack-main")))
	snap, got := ResolvePartial(set)
	if want := []Rejection{rejected("pr-review", ReasonChannelConflict, heldByAnother), rejected("younger", ReasonChannelConflict, lost)}; !slices.Equal(got, want) {
		t.Errorf("rejections = %+v; want %+v", got, want)
	}
	if rb, ok := snap.BindingForChannel("agent-kourier-system", "github", "acme/widgets"); !ok || rb.Binding.Name != "pr-review" {
		t.Errorf("acme/widgets is held by %+v, %v; want sre/pr-review", rb.Binding, ok)
	}
}

// What a source that fails one object at a time says of a report: of the holder of its channel when that Binding is deleted and held,
// and of its connection when that is refused, which is never what is wrong with the Binding's own connection.
func TestResolvePerObjectSaysWhatIsWrongWithAReport(t *testing.T) {
	const (
		field = "spec.chat.report.connectionRef"
		path  = field + ": ChatConnection agent-kourier-system/"
	)
	prReview := func(r Rejection) bool { return r.Name != "pr-review" }
	bad := func(name string, served int64) Invalid {
		return Invalid{Kind: KindChatConnection, Namespace: "agent-kourier-system", Name: name, Generation: 7, Served: served,
			AllowedNamespaces: []string{"sre", "payments"}, Message: "spec.platform: required"}
	}
	without := func(s *Set, name string) {
		s.ChatConnections = drop(s.ChatConnections, func(c v1alpha1.ChatConnection) bool { return c.Name != name })
	}
	for _, tc := range []struct {
		name   string
		edit   func(*Set)
		want   []Rejection // of sre/pr-review
		served bool
	}{
		{"another namespace holds the report's channel", func(*Set) {}, []Rejection{{Reason: ReasonChannelConflict, Served: 3, Path: "spec.chat.report.channel", Message: heldByAnother + withheldText}}, true},
		{"the holder of the channel is deleted and held", func(s *Set) {
			s.Invalid = []Invalid{{Kind: KindBinding, Namespace: "payments", Name: "runs", Served: 2, Deleted: true}}
		}, []Rejection{{Reason: ReasonChannelConflict, Served: 3, Path: "spec.chat.report.channel", Message: heldByAnother + " (that Binding is deleted, and held until its connection is back)" + withheldText}}, true},
		{"the Binding itself is deleted and held", func(s *Set) {
			s.Invalid = []Invalid{{Kind: KindBinding, Namespace: "sre", Name: "pr-review", Served: 3, Deleted: true}}
		}, nil, true},
		{"the Binding is served from its last good generation", func(s *Set) {
			s.Invalid = []Invalid{{Kind: KindBinding, Namespace: "sre", Name: "pr-review", Generation: 4, Served: 3, Message: "spec.chat.channel: required"}}
		}, []Rejection{
			{Reason: ReasonChannelConflict, Served: 3, Path: "spec.chat.report.channel", Message: heldByAnother + withheldText},
			{Reason: ReasonInvalidSpec, Generation: 4, Served: 3, Path: "spec", Message: "spec: Binding sre/pr-review generation 4 is invalid, serving generation 3: spec.chat.channel: required"},
		}, true},
		{"the report's connection is refused and has no good generation", func(s *Set) {
			without(s, "slack-main")
			s.Invalid = []Invalid{bad("slack-main", 0)}
		}, []Rejection{{Reason: ReasonConnectionRejected, Path: field, Message: path + "slack-main generation 7 is invalid, with no earlier generation to serve"}}, false},
		{"the report's connection is not there and the Binding's own is refused", func(s *Set) {
			s.Bindings[2].Spec.Chat.Report = reportTo("agent-kourier-system", "nope")
			without(s, "github")
			s.Invalid = []Invalid{bad("github", 0)}
		}, []Rejection{
			{Reason: ReasonConnectionRejected, Path: "spec.chat.connectionRef", Message: "spec.chat.connectionRef: ChatConnection agent-kourier-system/github generation 7 is invalid, with no earlier generation to serve"},
			{Reason: ReasonConnectionNotFound, Path: field, Message: path + "nope not found"},
		}, false},
		{"the report's connection is served from its last good generation", func(s *Set) {
			s.Bindings = drop(s.Bindings, func(b v1alpha1.Binding) bool { return b.Name != "runs" })
			s.Invalid = []Invalid{bad("slack-main", 6)}
		}, []Rejection{{Reason: ReasonConnectionRejected, Served: 3, Path: field, Message: path + "slack-main generation 7 is invalid, serving generation 6"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := heldSet(t, onWebhook(t, "younger", "acme/widgets", 5, nil))
			for i := range set.Bindings {
				set.Bindings[i].Generation = 3
			}
			tc.edit(set)
			snap, all := resolvePerObject(set)
			for i := range tc.want {
				tc.want[i].Namespace, tc.want[i].Name, tc.want[i].Generation = "sre", "pr-review", max(3, tc.want[i].Generation)
			}
			if got := slices.DeleteFunc(all, prReview); !slices.Equal(got, tc.want) {
				t.Errorf("rejections of sre/pr-review:\n%+v\nwant:\n%+v", got, tc.want)
			}
			if _, ok := snap.Binding("sre", "pr-review"); ok != tc.served {
				t.Errorf("sre/pr-review served = %v; want %v", ok, tc.served)
			}
		})
	}
}
