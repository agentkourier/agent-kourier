package v1alpha1

import (
	"strings"
	"testing"
)

// A webhook Binding may report each turn's ending to a channel of a Slack connection (spec.chat.report). The report is taken only with
// output none, which only a Binding whose triggers are all webhookEvent takes, and its channel is a Slack channel's ID. Whether the
// connection is one this broker serves, and is a Slack one, is resolution's to say (internal/config).
func TestBindingReportValidate(t *testing.T) {
	report := func(f func(*ChatReport)) func(*Binding) {
		return func(o *Binding) {
			o.Spec.Chat.Report = &ChatReport{ConnectionRef: ObjectRef{Namespace: "agent-kourier-system", Name: "slack-main"}, Channel: "C0123456789"}
			if f != nil {
				f(o.Spec.Chat.Report)
			}
		}
	}
	onlyNone := "spec.chat.report: is taken only with output none, by a Binding whose triggers are all webhookEvent"
	runMutations[Binding](t, "webhook/binding.yaml", []mutation[Binding]{
		{"a report on a webhook Binding ok", report(nil), ""},
		{"a report in the Binding's own namespace ok", report(func(r *ChatReport) { r.ConnectionRef.Namespace = "" }), ""},
		{"a private channel's G ID ok", report(func(r *ChatReport) { r.Channel = "G0123456789" }), ""},
		{"a channel at the cap ok", report(func(r *ChatReport) { r.Channel = "C" + strings.Repeat("0", maxSlackIDLen-1) }), ""},
		{"a report with output live", func(o *Binding) { report(nil)(o); o.Spec.Chat.Output = OutputLive }, onlyNone},
		{"a report with output final", func(o *Binding) { report(nil)(o); o.Spec.Chat.Output = OutputFinal }, onlyNone},
		{"a report with no output, which defaults to live", func(o *Binding) { report(nil)(o); o.Spec.Chat.Output = ""; o.Default() }, onlyNone},
		{"a channel's name", report(func(r *ChatReport) { r.Channel = "run-endings" }),
			`spec.chat.report.channel: invalid channel "run-endings": must be a Slack channel ID such as C0123456789, not a name`},
		{"a Microsoft Teams channel", report(func(r *ChatReport) { r.Channel = "19:abc@thread.tacv2" }),
			`spec.chat.report.channel: invalid channel "19:abc@thread.tacv2": must be a Slack channel ID such as C0123456789, not a name`},
		{"a channel in lowercase", report(func(r *ChatReport) { r.Channel = "c0123456789" }),
			`spec.chat.report.channel: invalid channel "c0123456789": must be a Slack channel ID such as C0123456789, not a name`},
		{"a channel over the cap", report(func(r *ChatReport) { r.Channel = "C" + strings.Repeat("0", maxSlackIDLen) }),
			"spec.chat.report.channel: is 33 bytes, longer than the 32 byte limit"},
		{"no channel", report(func(r *ChatReport) { r.Channel = "" }), "spec.chat.report.channel: required"},
		{"no connection name", report(func(r *ChatReport) { r.ConnectionRef.Name = "" }), "spec.chat.report.connectionRef.name: required"},
		{"a bad connection namespace", report(func(r *ChatReport) { r.ConnectionRef.Namespace = "Agent" }),
			badNamespace("spec.chat.report.connectionRef.namespace", "Agent")},
	})
	// A Binding of chat triggers cannot set output none, so it cannot report at all.
	runMutations[Binding](t, "binding.yaml", []mutation[Binding]{
		{"a report on a Slack Binding", report(nil), onlyNone},
	})
}
