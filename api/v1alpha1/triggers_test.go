package v1alpha1

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// message is a chat message as the triggers see it: the neutral fields by name.
type message map[MessageField]string

// passesFilters reports whether m clears a defaulted trigger's match and exclude entries the way
// the intake will (CT-2): every match regex matches and no exclude regex does.
func passesFilters(tr Trigger, m message) bool {
	for f, expr := range tr.Match {
		if !regexp.MustCompile(expr).MatchString(m[f]) {
			return false
		}
	}
	for f, expr := range tr.Exclude {
		if regexp.MustCompile(expr).MatchString(m[f]) {
			return false
		}
	}
	return true
}

// evaluate applies a defaulted botMessage trigger to m: it must clear the filters and every
// extract regex must match; it returns the extracted values. It lives here, not in the
// package, because matching is runtime behaviour.
func evaluate(tr Trigger, m message) (map[string]string, bool) {
	if !passesFilters(tr, m) {
		return nil, false
	}
	got := map[string]string{}
	for name, e := range tr.Extract {
		re := regexp.MustCompile(e.Regex)
		sub := re.FindStringSubmatch(m[e.Field])
		if sub == nil {
			return nil, false
		}
		got[name] = sub[re.SubexpIndex(name)]
	}
	return got, true
}

// alertmanagerTrigger returns a botMessage trigger for Alertmanager's Slack receiver, written in full: the one
// the Alertmanager how-to documents. It is built fresh on each call, so a test may change its maps.
func alertmanagerTrigger() Trigger {
	const (
		tag   = `(?:\[[^\]]{1,32}\] )?` // an optional title prefix, at most 32 bytes
		alert = `(?:FIRING \(\d+\)|RESOLVED)`
	)
	return Trigger{
		Type: TriggerBotMessage,
		From: &BotSource{ID: "B0123456789", Kind: SenderKindBot},
		Match: map[MessageField]string{
			FieldTitle:    `^` + tag + alert + ` - `,
			FieldFallback: `^\[(?:FIRING(?::\d+)?|RESOLVED)\] `,
		},
		Extract: map[string]Extract{
			"state":     {Field: FieldTitle, Regex: `^` + tag + `(?P<state>FIRING|RESOLVED)`},
			"key":       {Field: FieldFallback, Regex: `^\[[A-Z]+(?::\d+)?\] (?P<key>[^(|]*[^(|\s])`},
			"alertname": {Field: FieldTitle, Regex: `^` + tag + alert + ` - (?P<alertname>.+)$`},
		},
		Thread: TriggerThread{
			By:        ThreadByKey,
			Cooldown:  metav1.Duration{Duration: 4 * time.Hour},
			CloseWhen: map[string]string{"state": "RESOLVED"},
		},
		Limits: TriggerLimits{
			RateLimit:     &RateLimit{MaxRuns: 5, Per: metav1.Duration{Duration: 10 * time.Minute}, MaxConcurrent: 2},
			MaxRunsPerDay: i32(40),
		},
		PromptTemplate: "An alert is {{ .State }} in channel {{ .Channel }}: {{ .Fields.alertname }}.\nInvestigate it.\n",
	}
}

const slackCriticalLink = "https://alertmanager.example.com/#/alerts?receiver=slack-critical"

func TestAlertmanagerTrigger(t *testing.T) {
	tests := []struct {
		name  string
		msg   message
		match bool
		want  map[string]string // state, key, alertname when it matches
	}{
		{
			name: "firing, one alert, from the owner's channel",
			msg: message{
				FieldTitle:    "FIRING (1) - KubeAPIErrorBudgetBurn",
				FieldLink:     slackCriticalLink,
				FieldFallback: "[FIRING:1] KubeAPIErrorBudgetBurn kube-system (long 1h critical apiserver) | " + slackCriticalLink,
				FieldText:     "*KubeAPIErrorBudgetBurn* - critical\nThe API server is burning too much error budget.\n",
			},
			match: true,
			want:  map[string]string{"state": "FIRING", "key": "KubeAPIErrorBudgetBurn kube-system", "alertname": "KubeAPIErrorBudgetBurn"},
		},
		{
			name: "firing, several alerts share the group, so the key has no count",
			msg: message{
				FieldTitle:    "FIRING (3) - KubePodCrashLooping",
				FieldFallback: "[FIRING:3] KubePodCrashLooping payments (critical kube-state-metrics) | " + slackCriticalLink,
			},
			match: true,
			want:  map[string]string{"state": "FIRING", "key": "KubePodCrashLooping payments", "alertname": "KubePodCrashLooping"},
		},
		{
			name: "resolved",
			msg: message{
				FieldTitle:    "RESOLVED - KubeAPIErrorBudgetBurn",
				FieldFallback: "[RESOLVED] KubeAPIErrorBudgetBurn kube-system (long 1h critical apiserver) | " + slackCriticalLink,
			},
			match: true,
			want:  map[string]string{"state": "RESOLVED", "key": "KubeAPIErrorBudgetBurn kube-system", "alertname": "KubeAPIErrorBudgetBurn"},
		},
		{
			name: "the trial's kind Alertmanager prefixes the title with [kind], firing",
			msg: message{
				FieldTitle:    "[kind] FIRING (1) - KubePodCrashLooping",
				FieldLink:     slackCriticalLink + "-kind",
				FieldFallback: "[FIRING:1] KubePodCrashLooping default (critical kube-state-metrics) | " + slackCriticalLink + "-kind",
			},
			match: true,
			want:  map[string]string{"state": "FIRING", "key": "KubePodCrashLooping default", "alertname": "KubePodCrashLooping"},
		},
		{
			name: "the trial's kind Alertmanager prefixes the title with [kind], resolved",
			msg: message{
				FieldTitle:    "[kind] RESOLVED - KubePodCrashLooping",
				FieldLink:     slackCriticalLink + "-kind",
				FieldFallback: "[RESOLVED] KubePodCrashLooping default (critical kube-state-metrics) | " + slackCriticalLink + "-kind",
			},
			match: true,
			want:  map[string]string{"state": "RESOLVED", "key": "KubePodCrashLooping default", "alertname": "KubePodCrashLooping"},
		},
		{
			name: "a bracketed tag on a Grafana title is still not an Alertmanager title",
			msg: message{
				FieldTitle:    "[kind] FIRING: HighRequestLatency (payments)",
				FieldFallback: "[FIRING:1] HighRequestLatency (payments) | https://grafana.example.com/alerting/list",
			},
		},
		{
			name: "a title tag over 32 bytes is not a tag",
			msg: message{
				FieldTitle:    "[" + strings.Repeat("k", 33) + "] FIRING (1) - KubePodCrashLooping",
				FieldFallback: "[FIRING:1] KubePodCrashLooping default (critical) | " + slackCriticalLink,
			},
		},
		{
			name: "no namespace group label leaves a double space that the key drops",
			msg: message{
				FieldTitle:    "FIRING (1) - NodeFilesystemSpaceFillingUp",
				FieldFallback: "[FIRING:1] NodeFilesystemSpaceFillingUp  (critical node-exporter) | " + slackCriticalLink,
			},
			match: true,
			want:  map[string]string{"state": "FIRING", "key": "NodeFilesystemSpaceFillingUp", "alertname": "NodeFilesystemSpaceFillingUp"},
		},
		{
			name: "all labels are group labels, so there is no parenthesis",
			msg: message{
				FieldTitle:    "FIRING (1) - TargetDown",
				FieldFallback: "[FIRING:1] TargetDown monitoring  | " + slackCriticalLink,
			},
			match: true,
			want:  map[string]string{"state": "FIRING", "key": "TargetDown monitoring", "alertname": "TargetDown"},
		},
		{
			name: "the Watchdog heartbeat, whose fallback is Alertmanager's default",
			msg: message{
				FieldTitle:    "Prometheus heartbeat",
				FieldLink:     "https://alertmanager.example.com/#/alerts?receiver=slack-heartbeat",
				FieldFallback: "[FIRING:1] Watchdog  (none prometheus) | https://alertmanager.example.com/#/alerts?receiver=slack-heartbeat",
				FieldText:     "Watchdog firing — Prometheus + Alertmanager are alive.",
			},
		},
		{
			name: "Grafana alerting, title and fallback",
			msg: message{
				FieldTitle:    "FIRING: HighRequestLatency (payments)",
				FieldFallback: "FIRING: HighRequestLatency (payments)",
				FieldText:     "**Firing**\n\nValue: A=0.92\nLabels:\n - alertname = HighRequestLatency\n",
			},
		},
		{
			name: "Grafana alerting resolved",
			msg: message{
				FieldTitle:    "RESOLVED: HighRequestLatency (payments)",
				FieldFallback: "RESOLVED: HighRequestLatency (payments)",
			},
		},
		{
			name: "Grafana whose fallback looks like Alertmanager's, the title still rules it out",
			msg: message{
				FieldTitle:    "FIRING: HighRequestLatency (payments)",
				FieldFallback: "[FIRING:1] HighRequestLatency (payments) | https://grafana.example.com/alerting/list",
			},
		},
		{
			name: "a title without its fallback has no key",
			msg:  message{FieldTitle: "FIRING (1) - KubeAPIErrorBudgetBurn"},
		},
		{name: "an empty message", msg: message{}},
		{name: "text only", msg: message{FieldText: "FIRING (1) - KubeAPIErrorBudgetBurn"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := alertmanagerTrigger()
			// The match entries alone must already turn away what is not an alert, so the
			// extracts are a second layer, not the only one.
			if !tc.match && passesFilters(tr, tc.msg) {
				t.Error("the trigger's match and exclude entries accept this message")
			}
			got, ok := evaluate(tr, tc.msg)
			if ok != tc.match {
				t.Fatalf("matches = %v, want %v (extracted %v)", ok, tc.match, got)
			}
			if tc.match && !maps.Equal(got, tc.want) {
				t.Errorf("extracted %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAnchoredReceiverSeparatesKindFromProduction shows why the docs anchor the receiver: the
// production regex must not take the kind receiver's alerts, nor the reverse.
func TestAnchoredReceiverSeparatesKindFromProduction(t *testing.T) {
	alert := func(link string) message {
		return message{
			FieldTitle:    "FIRING (1) - KubePodCrashLooping",
			FieldLink:     link,
			FieldFallback: "[FIRING:1] KubePodCrashLooping default (critical) | " + link,
		}
	}
	prod, kind := alertmanagerTrigger(), alertmanagerTrigger()
	prod.Match[FieldLink] = `receiver=slack-critical$`
	kind.Match[FieldLink] = `receiver=slack-critical-kind$`
	for _, tc := range []struct {
		name    string
		tr      Trigger
		link    string
		matches bool
	}{
		{"production trigger, production alert", prod, slackCriticalLink, true},
		{"production trigger, kind alert", prod, slackCriticalLink + "-kind", false},
		{"kind trigger, kind alert", kind, slackCriticalLink + "-kind", true},
		{"kind trigger, production alert", kind, slackCriticalLink, false},
	} {
		if _, ok := evaluate(tc.tr, alert(tc.link)); ok != tc.matches {
			t.Errorf("%s: matches = %v, want %v", tc.name, ok, tc.matches)
		}
	}
}

func TestAlertmanagerTriggerIsValid(t *testing.T) {
	b := load[Binding](t, "binding-minimal.yaml")
	b.Spec.Chat.Triggers = []Trigger{alertmanagerTrigger()}
	b.Default()
	if err := b.Validate(); err != nil {
		t.Fatalf("the alertmanager trigger is invalid: %v", err)
	}
}

func TestDefaultTriggers(t *testing.T) {
	// Existing Bindings load unchanged: the mention trigger is the default.
	b := load[Binding](t, "binding-minimal.yaml")
	if want := []Trigger{{Type: TriggerMention}}; !reflect.DeepEqual(b.Spec.Chat.Triggers, want) {
		t.Errorf("triggers of a Binding without any = %+v, want %+v", b.Spec.Chat.Triggers, want)
	}

	// Explicit triggers are kept as the Binding wrote them, in order.
	b = load[Binding](t, "binding.yaml")
	ts := b.Spec.Chat.Triggers
	if len(ts) != 2 || ts[0].Type != TriggerMention || ts[1].Type != TriggerBotMessage ||
		ts[1].From.ID != "B0123456789" || ts[1].Thread.Cooldown.Duration != 2*time.Hour ||
		ts[1].Exclude[FieldTitle] != "^Prometheus heartbeat$" {
		t.Errorf("triggers of binding.yaml = %+v", ts)
	}
}

// TestTriggerKeyIsType pins why the discriminator is not called "on": the YAML decoder reads
// a bare on as true, so the key would never arrive.
func TestTriggerKeyIsType(t *testing.T) {
	var ts []Trigger
	if err := yaml.UnmarshalStrict([]byte("- type: mention"), &ts); err != nil || len(ts) != 1 || ts[0].Type != TriggerMention {
		t.Fatalf("decoding type: mention = %+v, %v", ts, err)
	}
	if err := yaml.UnmarshalStrict([]byte("- on: mention"), &ts); err == nil {
		t.Fatal("decoding on: mention succeeded; the field name was chosen because it cannot")
	}
}

func TestParsePromptTemplate(t *testing.T) {
	if _, err := ParsePromptTemplate("t", "{{ .Fields.alertname }} in {{ .Channel }}"); err != nil {
		t.Errorf("a well-formed template: %v", err)
	}
	for _, text := range []string{"{{ .Fields.alertname ", "{{ nosuchfunc . }}", "{{ if }}"} {
		if _, err := ParsePromptTemplate("t", text); err == nil {
			t.Errorf("ParsePromptTemplate(%q) succeeded, want a parse error", text)
		}
	}
}

// bot returns the botMessage trigger of binding.yaml, after defaulting, which is [1].
func bot(o *Binding) *Trigger { return &o.Spec.Chat.Triggers[1] }

// manyTriggers returns n valid triggers, the mention trigger and n-1 botMessage triggers of distinct senders. Their regexes
// are small: the fixture's trigger is about 370 instructions, so fifty of them are about 18500, over the budget of a Binding.
func manyTriggers(o *Binding, n int) []Trigger {
	ts := []Trigger{o.Spec.Chat.Triggers[0]}
	for i := 1; i < n; i++ {
		tr := *bot(o)
		tr.From = &BotSource{ID: fmt.Sprintf("B%010d", i), Kind: SenderKindBot}
		tr.Match, tr.Exclude = map[MessageField]string{FieldTitle: "^FIRING"}, nil
		tr.Extract = map[string]Extract{}
		for _, name := range []string{"state", "key", "alertname"} {
			tr.Extract[name] = Extract{Field: FieldTitle, Regex: "(?P<" + name + ">x)"}
		}
		ts = append(ts, tr)
	}
	return ts
}

// moreExtracts makes tr's extract hold n entries, the first of which are the fixture's three.
func moreExtracts(tr *Trigger, n int) {
	tr.Extract = maps.Clone(tr.Extract)
	for i := len(tr.Extract); i < n; i++ {
		name := fmt.Sprintf("e%d", i)
		tr.Extract[name] = Extract{Field: FieldText, Regex: fmt.Sprintf("(?P<%s>x)", name)}
	}
}

func TestTriggersValidate(t *testing.T) {
	const at = "spec.chat.triggers[1]"
	fieldsList := "text, title, link, fallback, footer, body"
	hr := func(h time.Duration) metav1.Duration { return metav1.Duration{Duration: h} }
	runMutations[Binding](t, "binding.yaml", []mutation[Binding]{
		{"the fixture is valid", func(*Binding) {}, ""},
		{"no triggers at all", func(o *Binding) { o.Spec.Chat.Triggers = nil }, ""},
		{"unknown kind", func(o *Binding) { bot(o).Type = "message" },
			at + `.type: unsupported value "message", must be one of mention, botMessage, personMessage, webhookEvent`},
		{"mention with a source", func(o *Binding) { o.Spec.Chat.Triggers[0].From = &BotSource{ID: "B0123456789"} },
			"spec.chat.triggers[0].from: not allowed with type: mention"},
		{"mention with a prompt", func(o *Binding) { o.Spec.Chat.Triggers[0].PromptTemplate = "x" },
			"spec.chat.triggers[0].promptTemplate: not allowed with type: mention"},
		{"mention with a thread rule", func(o *Binding) { o.Spec.Chat.Triggers[0].Thread.By = ThreadByKey },
			"spec.chat.triggers[0].thread: not allowed with type: mention"},
		{"mention with a maxIdle", func(o *Binding) { o.Spec.Chat.Triggers[0].Thread.MaxIdle = hr(48 * time.Hour) },
			"spec.chat.triggers[0].thread: not allowed with type: mention"},
		{"no source", func(o *Binding) { bot(o).From = nil }, at + ".from.id: required"},
		{"empty bot ID", func(o *Binding) { bot(o).From.ID = "" }, at + ".from.id: required"},
		{"bot name instead of ID", func(o *Binding) { bot(o).From.ID = "alertmanager" },
			at + `.from.id: invalid sender ID "alertmanager": must be the sender's ID (Slack: a bot ID such as B0123456789; Microsoft Teams: the Microsoft Entra application ID of the app that posts, a GUID in lowercase hex), not a name`},
		{"an app's login instead of ID", func(o *Binding) { bot(o).From.ID = "dependabot[bot]" },
			at + `.from.id: invalid sender ID "dependabot[bot]": must be the sender's ID (Slack: a bot ID such as B0123456789; Microsoft Teams: the Microsoft Entra application ID of the app that posts, a GUID in lowercase hex), not a name`},
		{"a bot ID at the length cap ok: Slack's own cap is the broker's", func(o *Binding) { bot(o).From.ID = "B" + strings.Repeat("0", maxSenderIDLen-1) }, ""},
		{"a bot ID over the length cap", func(o *Binding) { bot(o).From.ID = "B" + strings.Repeat("0", maxSenderIDLen) },
			at + fmt.Sprintf(".from.id: is %d bytes, longer than the %d byte limit", maxSenderIDLen+1, maxSenderIDLen)},
		{"an Entra application ID ok", func(o *Binding) { bot(o).From.ID = testApp }, ""},
		{"an Entra application ID in capitals", func(o *Binding) { bot(o).From.ID = strings.ToUpper(testApp) },
			at + `.from.id: invalid sender ID "66666666-7777-4888-9999-AAAAAAAAAAAA": must be the sender's ID (Slack: a bot ID such as B0123456789; Microsoft Teams: the Microsoft Entra application ID of the app that posts, a GUID in lowercase hex), not a name`},
		{"a Teams bot's 28: ID", func(o *Binding) { bot(o).From.ID = "28:" + testApp[:8] },
			at + `.from.id: invalid sender ID "28:` + testApp[:8] + `": must be the sender's ID (Slack: a bot ID such as B0123456789; Microsoft Teams: the Microsoft Entra application ID of the app that posts, a GUID in lowercase hex), not a name`},
		{"user ID instead of bot ID", func(o *Binding) { bot(o).From.ID = "U0123456789" },
			at + `.from.id: invalid sender ID "U0123456789": must be the sender's ID (Slack: a bot ID such as B0123456789; Microsoft Teams: the Microsoft Entra application ID of the app that posts, a GUID in lowercase hex), not a name`},
		{"kind other than bot", func(o *Binding) { bot(o).From.Kind = "webhook" },
			at + `.from.kind: unsupported value "webhook", must be one of bot`},
		{"kind unset on a Binding that was not defaulted", func(o *Binding) { bot(o).From.Kind = "" },
			at + ".from.kind: required after defaulting"},
		{"kind bot written out", func(o *Binding) { bot(o).From.Kind = SenderKindBot }, ""},
		{"the same ID is the same sender", func(o *Binding) {
			dup := *bot(o)
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, dup)
		}, "spec.chat.triggers[2]: duplicate of spec.chat.triggers[1]"},

		// Regexes: they compile, within the cap, on known fields.
		{"match regex that does not compile", func(o *Binding) { bot(o).Match[FieldTitle] = "(" },
			at + ".match.title: invalid regular expression: error parsing regexp: missing closing ): `(`"},
		{"match regex with a lookahead, which RE2 lacks", func(o *Binding) { bot(o).Match[FieldTitle] = "^(?!x)" },
			at + ".match.title: invalid regular expression: error parsing regexp: invalid or unsupported Perl syntax: `(?!`"},
		{"exclude regex that does not compile", func(o *Binding) { bot(o).Exclude[FieldTitle] = "[" },
			at + ".exclude.title: invalid regular expression: error parsing regexp: missing closing ]: `[`"},
		{"empty match regex", func(o *Binding) { bot(o).Match[FieldTitle] = "" }, at + ".match.title: required"},
		{"match regex over the length cap", func(o *Binding) { bot(o).Match[FieldTitle] = strings.Repeat("a", 513) },
			at + ".match.title: regular expression is 513 bytes, longer than the 512 byte limit"},
		{"match regex at the length cap", func(o *Binding) { bot(o).Match[FieldTitle] = strings.Repeat("a", 512) }, ""},
		{"match on an unknown field", func(o *Binding) { bot(o).Match["subject"] = "x" },
			at + `.match.subject: unsupported message field "subject", must be one of ` + fieldsList},
		// The names before the rename are unknown fields; the error lists the names that replace them.
		{"match on the removed name attachmentText", func(o *Binding) { bot(o).Match["attachmentText"] = "x" },
			at + `.match.attachmentText: unsupported message field "attachmentText", must be one of ` + fieldsList},
		{"exclude on the removed name titleLink", func(o *Binding) { bot(o).Exclude["titleLink"] = "x" },
			at + `.exclude.titleLink: unsupported message field "titleLink", must be one of ` + fieldsList},
		{"match on body and link", func(o *Binding) { bot(o).Match[FieldBody] = "x"; bot(o).Match[FieldLink] = "x" }, ""},
		{"exclude on an unknown field", func(o *Binding) { bot(o).Exclude["subject"] = "x" },
			at + `.exclude.subject: unsupported message field "subject", must be one of ` + fieldsList},

		// Extracts: a known field, and a regex with the named group.
		{"extract regex that does not compile", func(o *Binding) {
			bot(o).Extract["alertname"] = Extract{Field: FieldTitle, Regex: "(?P<alertname>"}
		}, at + ".extract.alertname.regex: invalid regular expression: error parsing regexp: missing closing ): `(?P<alertname>`"},
		{"extract regex without its named group", func(o *Binding) {
			bot(o).Extract["key"] = Extract{Field: FieldFallback, Regex: `^\[[A-Z]+(?::\d+)?\] (?P<alert>[^(|]+)`}
		}, at + ".extract.key.regex: must have a named group (?P<key>...) that supplies the value"},
		{"extract regex with only an unnamed group", func(o *Binding) {
			bot(o).Extract["state"] = Extract{Field: FieldTitle, Regex: `^(FIRING|RESOLVED)`}
		}, at + ".extract.state.regex: must have a named group (?P<state>...) that supplies the value"},
		{"extract regex over the length cap", func(o *Binding) {
			bot(o).Extract["state"] = Extract{Field: FieldTitle, Regex: "(?P<state>a)" + strings.Repeat("a", 512)}
		}, at + ".extract.state.regex: regular expression is 524 bytes, longer than the 512 byte limit"},
		{"extract from an unknown field", func(o *Binding) {
			bot(o).Extract["state"] = Extract{Field: "subject", Regex: `(?P<state>x)`}
		}, at + `.extract.state.field: unsupported message field "subject", must be one of ` + fieldsList},
		{"extract from the removed name attachmentText", func(o *Binding) {
			bot(o).Extract["state"] = Extract{Field: "attachmentText", Regex: `(?P<state>x)`}
		}, at + `.extract.state.field: unsupported message field "attachmentText", must be one of ` + fieldsList},
		{"extract from the removed name titleLink", func(o *Binding) {
			bot(o).Extract["state"] = Extract{Field: "titleLink", Regex: `(?P<state>x)`}
		}, at + `.extract.state.field: unsupported message field "titleLink", must be one of ` + fieldsList},
		{"extract from body", func(o *Binding) {
			bot(o).Extract["state"] = Extract{Field: FieldBody, Regex: `(?P<state>x)`}
		}, ""},
		{"extract with no field", func(o *Binding) {
			bot(o).Extract["state"] = Extract{Regex: `(?P<state>x)`}
		}, at + `.extract.state.field: unsupported message field "", must be one of ` + fieldsList},
		{"extract with no regex", func(o *Binding) { bot(o).Extract["state"] = Extract{Field: FieldTitle} },
			at + ".extract.state.regex: required"},
		{"extract name a template cannot read", func(o *Binding) {
			bot(o).Extract["Alert-Name"] = Extract{Field: FieldTitle, Regex: `(?P<Alert_Name>x)`}
		}, at + `.extract.Alert-Name: invalid extract name "Alert-Name": must start with a lower-case letter and use only letters, digits and '_', so a template can read .Fields.Alert-Name`},
		{"an extract name at the length cap ok", func(o *Binding) {
			name := strings.Repeat("e", maxExtractNameLen)
			bot(o).Extract[name] = Extract{Field: FieldText, Regex: "(?P<" + name + ">x)"}
		}, ""},
		{"an extract name over the length cap", func(o *Binding) {
			name := strings.Repeat("e", maxExtractNameLen+1)
			bot(o).Extract[name] = Extract{Field: FieldText, Regex: "(?P<" + name + ">x)"}
		}, at + fmt.Sprintf(".extract: entry 1, in name order, is named with %d bytes, longer than the %d byte limit", maxExtractNameLen+1, maxExtractNameLen)},
		{"an extra extract is fine", func(o *Binding) {
			bot(o).Extract["env"] = Extract{Field: FieldText, Regex: `env=(?P<env>\w+)`}
		}, ""},

		// Thread rules.
		{"unknown thread.by", func(o *Binding) { bot(o).Thread.By = "message" },
			at + `.thread.by: unsupported value "message", must be one of key`},
		{"thread.by key without a key extract", func(o *Binding) {
			delete(bot(o).Extract, "key")
		}, at + `.thread.by: key requires an extract named "key"`},
		{"cooldown missing", func(o *Binding) { bot(o).Thread.Cooldown = metav1.Duration{} },
			at + ".thread.cooldown: required with thread.by"},
		{"cooldown negative", func(o *Binding) { bot(o).Thread.Cooldown = hr(-time.Hour) },
			at + ".thread.cooldown: -1h0m0s is out of range, must be between 1m0s and 168h0m0s"},
		{"cooldown under the floor", func(o *Binding) { bot(o).Thread.Cooldown = hr(59 * time.Second) },
			at + ".thread.cooldown: 59s is out of range, must be between 1m0s and 168h0m0s"},
		{"cooldown at the floor", func(o *Binding) { bot(o).Thread.Cooldown = hr(time.Minute) }, ""},
		{"cooldown at the ceiling", func(o *Binding) { bot(o).Thread.Cooldown = hr(168 * time.Hour) }, ""},
		{"cooldown over the ceiling", func(o *Binding) { bot(o).Thread.Cooldown = hr(169 * time.Hour) },
			at + ".thread.cooldown: 169h0m0s is out of range, must be between 1m0s and 168h0m0s"},
		{"closeWhen names a field that is not extracted", func(o *Binding) {
			bot(o).Thread.CloseWhen = map[string]string{"status": "RESOLVED"}
		}, at + ".thread.closeWhen.status: not an extracted field"},
		{"closeWhen with an empty value", func(o *Binding) { bot(o).Thread.CloseWhen["state"] = "" },
			at + ".thread.closeWhen.state: required"},
		{"a closeWhen value at the length cap ok", func(o *Binding) { bot(o).Thread.CloseWhen["state"] = strings.Repeat("v", maxCloseWhenValueLen) }, ""},
		{"a closeWhen value over the length cap", func(o *Binding) { bot(o).Thread.CloseWhen["state"] = strings.Repeat("v", maxCloseWhenValueLen+1) },
			at + fmt.Sprintf(".thread.closeWhen.state: is %d bytes, longer than the %d byte limit", maxCloseWhenValueLen+1, maxCloseWhenValueLen)},
		{"a closeWhen key over the length cap", func(o *Binding) {
			bot(o).Thread.CloseWhen[strings.Repeat("e", maxExtractNameLen+1)] = "x"
		}, at + fmt.Sprintf(".thread.closeWhen: entry 0, in name order, is named with %d bytes, longer than the %d byte limit", maxExtractNameLen+1, maxExtractNameLen)},
		{"closeWhen on an extra extracted field", func(o *Binding) {
			bot(o).Extract["env"] = Extract{Field: FieldText, Regex: `env=(?P<env>\w+)`}
			bot(o).Thread.CloseWhen = map[string]string{"env": "dev"}
		}, ""},
		{"no thread at all", func(o *Binding) { bot(o).Thread = TriggerThread{} }, ""},
		{"cooldown without thread.by", func(o *Binding) {
			bot(o).Thread = TriggerThread{Cooldown: hr(time.Hour)}
		}, at + ".thread.cooldown: requires thread.by"},
		{"closeWhen without thread.by", func(o *Binding) {
			bot(o).Thread = TriggerThread{CloseWhen: map[string]string{"state": "RESOLVED"}}
		}, at + ".thread.closeWhen: requires thread.by"},
		{"maxIdle without thread.by", func(o *Binding) {
			bot(o).Thread = TriggerThread{MaxIdle: hr(48 * time.Hour)}
		}, at + ".thread.maxIdle: requires thread.by"},
		{"maxIdle at twice the cooldown", func(o *Binding) { bot(o).Thread.MaxIdle = hr(4 * time.Hour) }, ""}, // the test Binding's cooldown is 2h
		{"maxIdle under twice the cooldown", func(o *Binding) { bot(o).Thread.MaxIdle = hr(4*time.Hour - time.Second) },
			at + ".thread.maxIdle: 3h59m59s is out of range, must be between twice the cooldown (4h0m0s) and 720h0m0s"},
		{"maxIdle at the ceiling", func(o *Binding) { bot(o).Thread.MaxIdle = hr(720 * time.Hour) }, ""},
		{"maxIdle over the ceiling", func(o *Binding) { bot(o).Thread.MaxIdle = hr(721 * time.Hour) },
			at + ".thread.maxIdle: 721h0m0s is out of range, must be between twice the cooldown (4h0m0s) and 720h0m0s"},
		{"maxIdle negative", func(o *Binding) { bot(o).Thread.MaxIdle = hr(-time.Hour) },
			at + ".thread.maxIdle: -1h0m0s is out of range, must be between twice the cooldown (4h0m0s) and 720h0m0s"},
		{"the default maxIdle with the longest cooldown", func(o *Binding) { bot(o).Thread.Cooldown = hr(168 * time.Hour) }, ""},

		// Prompt template.
		{"no prompt template", func(o *Binding) { bot(o).PromptTemplate = "" }, at + ".promptTemplate: required"},
		{"template that does not parse", func(o *Binding) { bot(o).PromptTemplate = "{{ .Fields.alertname " },
			at + `.promptTemplate: invalid template: template: promptTemplate:1: unclosed action`},
		{"template calling an unknown function", func(o *Binding) { bot(o).PromptTemplate = "{{ shout .State }}" },
			at + `.promptTemplate: invalid template: template: promptTemplate:1: function "shout" not defined`},

		// A walk of the parse tree checks every reference, in branches the load-time run does not
		// take, and then the template runs once against a view with a value for each extract.
		{"typo in a field name", func(o *Binding) { bot(o).PromptTemplate = "Alert {{ .Fields.alertnme }}" },
			at + `.promptTemplate: invalid template: promptTemplate:1:16: .Fields.alertnme is not an extract of this trigger (extract has alertname, key, state)`},
		{"typo in a top-level field", func(o *Binding) { bot(o).PromptTemplate = "State {{ .Stat }}" },
			at + `.promptTemplate: invalid template: promptTemplate:1:9: no field .Stat in the prompt view (it has .Channel, .State, .Key, .Link, .Source and .Fields)`},
		{"field of an extract this trigger lacks", func(o *Binding) {
			bot(o).PromptTemplate = "Env {{ .Fields.env }}"
		}, at + `.promptTemplate: invalid template: promptTemplate:1:14: .Fields.env is not an extract of this trigger (extract has alertname, key, state)`},
		{"typo in a field name in a branch the placeholder view does not take", func(o *Binding) {
			bot(o).PromptTemplate = `{{ if eq .State "FIRING" }}{{ .Fields.alertnme }}{{ end }}`
		}, at + `.promptTemplate: invalid template: promptTemplate:1:37: .Fields.alertnme is not an extract of this trigger (extract has alertname, key, state)`},
		{"typo in an index with a constant name, in a branch", func(o *Binding) {
			bot(o).PromptTemplate = `{{ if eq .State "FIRING" }}{{ index .Fields "alertnme" }}{{ else }}x{{ end }}`
		}, at + `.promptTemplate: invalid template: promptTemplate:1:30: .Fields.alertnme is not an extract of this trigger (extract has alertname, key, state)`},
		{"typo in a top-level field in the else branch", func(o *Binding) {
			bot(o).PromptTemplate = `{{ if eq .State "FIRING" }}x{{ else }}{{ .Stat }}{{ end }}`
		}, at + `.promptTemplate: invalid template: promptTemplate:1:41: no field .Stat in the prompt view (it has .Channel, .State, .Key, .Link, .Source and .Fields)`},
		{"the whole of .Fields", func(o *Binding) { bot(o).PromptTemplate = `{{ len .Fields }}` },
			at + `.promptTemplate: invalid template: promptTemplate:1:7: .Fields as a whole cannot be read: name an entry, such as .Fields.alertname`},
		{"a range", func(o *Binding) { bot(o).PromptTemplate = `{{ range 3 }}x{{ end }}` },
			at + `.promptTemplate: invalid template: promptTemplate:1:9: range is not allowed: a prompt template has no loops`},
		{"a variable", func(o *Binding) { bot(o).PromptTemplate = `{{ $k := .State }}{{ $k }}` },
			at + `.promptTemplate: invalid template: promptTemplate:1:3: a variable is not allowed: read the value where you use it`},
		{"printf", func(o *Binding) { bot(o).PromptTemplate = `{{ printf "%s" .State }}` },
			at + `.promptTemplate: invalid template: promptTemplate:1:3: function printf is not allowed: use only and, eq, ge, gt, index, le, len, lt, ne, not, or and slice`},
		{"a slice of the key that a long key fits", func(o *Binding) {
			bot(o).PromptTemplate = `{{ slice .Key 0 10 }} {{ slice .Fields.alertname 0 10 }}`
		}, ""},
		{"a template function used wrongly still fails the run", func(o *Binding) {
			bot(o).PromptTemplate = `{{ slice .Key 0 100 }}`
		}, at + `.promptTemplate: invalid template: template: promptTemplate:1:3: executing "promptTemplate" at <slice .Key 0 100>: error calling slice: index out of range: 100`},
		{"template reading every view field and every extract", func(o *Binding) {
			bot(o).PromptTemplate = "{{ .Channel }} {{ .State }} {{ .Key }} {{ .Link }} {{ .Source }} {{ .Fields.state }} {{ .Fields.key }} {{ .Fields.alertname }}"
		}, ""},

		// Caps, which the CRD schema carries too.
		{"a template at the length cap ok", func(o *Binding) { bot(o).PromptTemplate = strings.Repeat("x", maxPromptTemplateLen) }, ""},
		{"a template over the length cap", func(o *Binding) { bot(o).PromptTemplate = strings.Repeat("x", maxPromptTemplateLen+1) },
			fmt.Sprintf("%s.promptTemplate: is %d bytes, longer than the %d byte limit", at, maxPromptTemplateLen+1, maxPromptTemplateLen)},
		{"a template over the length cap is not parsed", func(o *Binding) { bot(o).PromptTemplate = strings.Repeat("{{", maxPromptTemplateLen) },
			fmt.Sprintf("%s.promptTemplate: is %d bytes, longer than the %d byte limit", at, 2*maxPromptTemplateLen, maxPromptTemplateLen)},
		{"the most triggers ok", func(o *Binding) { o.Spec.Chat.Triggers = manyTriggers(o, maxTriggers) }, ""},
		{"too many triggers", func(o *Binding) { o.Spec.Chat.Triggers = manyTriggers(o, maxTriggers+1) },
			fmt.Sprintf("spec.chat.triggers: has %d items, maximum is %d", maxTriggers+1, maxTriggers)},
		{"the most extracts ok", func(o *Binding) { moreExtracts(bot(o), maxExtract) }, ""},
		{"too many extracts", func(o *Binding) { moreExtracts(bot(o), maxExtract+1) },
			fmt.Sprintf("%s.extract: has %d entries, maximum is %d", at, maxExtract+1, maxExtract)},

		// Duplicates.
		{"the same bot, match and exclude but a different extract is not a duplicate", func(o *Binding) {
			other := *bot(o)
			other.Extract = maps.Clone(other.Extract)
			other.Extract["alertname"] = Extract{Field: FieldTitle, Regex: `^FIRING \(\d+\) - (?P<alertname>.+)$`}
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, other)
		}, ""},
		{"two mention triggers", func(o *Binding) {
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, Trigger{Type: TriggerMention})
		}, "spec.chat.triggers[2]: duplicate of spec.chat.triggers[0]"},
		{"the same bot, match and exclude twice", func(o *Binding) {
			dup := *bot(o)
			dup.PromptTemplate = "another prompt"
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, dup)
		}, "spec.chat.triggers[2]: duplicate of spec.chat.triggers[1]"},
		{"the same bot with a different match is not a duplicate", func(o *Binding) {
			other := *bot(o)
			other.Match = maps.Clone(other.Match)
			other.Match[FieldLink] = "receiver=slack-warning"
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, other)
		}, ""},
		{"another bot with the same match is not a duplicate", func(o *Binding) {
			other := *bot(o)
			other.From = &BotSource{ID: "B0000000001", Kind: SenderKindBot}
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, other)
		}, ""},
	})
}

// person appends a valid personMessage trigger to o's triggers, and returns it: [2].
func person(o *Binding) *Trigger {
	perDay := int32(50)
	o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, Trigger{
		Type:           TriggerPersonMessage,
		Exclude:        map[MessageField]string{FieldText: `^(?:thanks|ok)\b`},
		PromptTemplate: "A person reported something in {{ .Channel }}: {{ .Link }}.",
		Limits: TriggerLimits{
			RateLimit:     &RateLimit{MaxRuns: 6, Per: metav1.Duration{Duration: 30 * time.Minute}, MaxConcurrent: 2},
			MaxRunsPerDay: &perDay,
		},
	})
	return &o.Spec.Chat.Triggers[2]
}

// A personMessage trigger is bounded like a botMessage trigger: it needs limits and a prompt template. A person's message has
// no sender to name, no structured part to read and no key to thread by, so it takes no from, extract or thread, and match and
// exclude read only text. A trigger that lacks its limits is pointed at the personMessage example, not the Alertmanager one.
func TestPersonMessageTriggerValidate(t *testing.T) {
	const (
		at         = "spec.chat.triggers[2]"
		personHint = "see the example in reference/chat-triggers (https://agentkourier.dev/reference/chat-triggers/#a-persons-message)"
	)
	runMutations[Binding](t, "binding.yaml", []mutation[Binding]{
		{"a personMessage trigger ok", func(o *Binding) { person(o) }, ""},
		{"with a match on text ok", func(o *Binding) { person(o).Match = map[MessageField]string{FieldText: "(?i)down"} }, ""},
		{"beside a mention trigger and a botMessage trigger ok", func(o *Binding) { person(o) }, ""},
		{"without a mention trigger ok", func(o *Binding) { person(o); o.Spec.Chat.Triggers = o.Spec.Chat.Triggers[1:] }, ""},
		{"with a daily cap of 0 ok", func(o *Binding) { person(o).Limits.MaxRunsPerDay = new(int32(0)) }, ""},
		{"with a source", func(o *Binding) { person(o).From = &BotSource{ID: "B0123456789", Kind: SenderKindBot} },
			at + ".from: not allowed with type: personMessage"},
		{"with an extract", func(o *Binding) {
			person(o).Extract = map[string]Extract{"key": {Field: FieldText, Regex: "(?P<key>.+)"}}
		}, at + ".extract: not allowed with type: personMessage"},
		{"with a thread rule", func(o *Binding) { person(o).Thread.By = ThreadByKey },
			at + ".thread: not allowed with type: personMessage"},
		{"with a cooldown", func(o *Binding) { person(o).Thread.Cooldown = metav1.Duration{Duration: time.Hour} },
			at + ".thread: not allowed with type: personMessage"},
		{"with a match on a field a person's message lacks", func(o *Binding) { person(o).Match = map[MessageField]string{FieldTitle: "x"} },
			at + ".match.title: a person's message has only the field text"},
		{"with an exclude on a field a person's message lacks", func(o *Binding) { person(o).Exclude = map[MessageField]string{FieldBody: "x"} },
			at + ".exclude.body: a person's message has only the field text"},
		{"with a match on an unknown field", func(o *Binding) { person(o).Match = map[MessageField]string{"subject": "x"} },
			at + `.match.subject: unsupported message field "subject", must be one of text, title, link, fallback, footer, body`},
		{"with a match regex that does not compile", func(o *Binding) { person(o).Match = map[MessageField]string{FieldText: "("} },
			at + ".match.text: invalid regular expression: error parsing regexp: missing closing ): `(`"},
		{"with an exclude regex over the length cap", func(o *Binding) { person(o).Exclude = map[MessageField]string{FieldText: strings.Repeat("a", 513)} },
			at + ".exclude.text: regular expression is 513 bytes, longer than the 512 byte limit"},
		{"without a rate limit", func(o *Binding) { person(o).Limits.RateLimit = nil },
			at + ".limits.rateLimit: required: set maxRuns, per and maxConcurrent; " + personHint},
		{"without a daily cap", func(o *Binding) { person(o).Limits.MaxRunsPerDay = nil },
			at + ".limits.maxRunsPerDay: required: set the cap for a day, or 0 for no cap; " + personHint},
		{"with a rate window over a day", func(o *Binding) { person(o).Limits.RateLimit.Per = metav1.Duration{Duration: 25 * time.Hour} },
			at + ".limits.rateLimit.per: 25h0m0s is out of range, must be between 10s and 24h0m0s"},
		{"without a prompt template", func(o *Binding) { person(o).PromptTemplate = "" }, at + ".promptTemplate: required"},
		{"with a template that reads an extract it has not", func(o *Binding) { person(o).PromptTemplate = "{{ .Fields.alertname }}" },
			at + ".promptTemplate: invalid template: promptTemplate:1:10: .Fields.alertname is not an extract of this trigger (extract has none)"},
		{"with a template that loops", func(o *Binding) { person(o).PromptTemplate = `{{ range 3 }}x{{ end }}` },
			at + `.promptTemplate: invalid template: promptTemplate:1:9: range is not allowed: a prompt template has no loops`},
		{"with a template over the length cap", func(o *Binding) { person(o).PromptTemplate = strings.Repeat("x", maxPromptTemplateLen+1) },
			fmt.Sprintf("%s.promptTemplate: is %d bytes, longer than the %d byte limit", at, maxPromptTemplateLen+1, maxPromptTemplateLen)},
		{"twice with the same match and exclude", func(o *Binding) {
			dup := *person(o)
			dup.PromptTemplate = "another prompt"
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, dup)
		}, "spec.chat.triggers[3]: duplicate of spec.chat.triggers[2]"},
		{"twice with another match is not a duplicate", func(o *Binding) {
			other := *person(o)
			other.Match = map[MessageField]string{FieldText: "database"}
			o.Spec.Chat.Triggers = append(o.Spec.Chat.Triggers, other)
		}, ""},
	})
}

func TestTriggersValidateReportsEveryProblem(t *testing.T) {
	b := load[Binding](t, "binding.yaml")
	bot(b).From.ID = "nope"
	bot(b).Match[FieldTitle] = "("
	bot(b).Thread.Cooldown = metav1.Duration{}
	want := []string{
		`spec.chat.triggers[1].from.id: invalid sender ID "nope": must be the sender's ID (Slack: a bot ID such as B0123456789; Microsoft Teams: the Microsoft Entra application ID of the app that posts, a GUID in lowercase hex), not a name`,
		"spec.chat.triggers[1].match.title: invalid regular expression: error parsing regexp: missing closing ): `(`",
		"spec.chat.triggers[1].thread.cooldown: required with thread.by",
	}
	if got := problemsOf(b.Validate()); !reflect.DeepEqual(got, want) {
		t.Fatalf("Validate() problems = %q, want %q", got, want)
	}
}

// The sweep that deletes the rows of idle threads cuts off at MaxThreadMaxIdle, so it must be the most idle time any
// trigger can mean: the ceiling validation holds a set maxIdle to, and above the default of the longest cooldown. A
// shorter cutoff would delete a thread that a trigger with a long maxIdle still counts as live.
func TestMaxThreadMaxIdleIsTheMostAnyTriggerMeans(t *testing.T) {
	if MaxThreadMaxIdle != 720*time.Hour {
		t.Errorf("MaxThreadMaxIdle = %v; want 720h", MaxThreadMaxIdle)
	}
	for _, cooldown := range []time.Duration{minThreadCooldown, time.Hour, 4 * time.Hour, 12 * time.Hour, 13 * time.Hour, maxThreadCooldown} {
		if got := (TriggerThread{Cooldown: metav1.Duration{Duration: cooldown}}).EffectiveMaxIdle(); got > MaxThreadMaxIdle {
			t.Errorf("the default maxIdle of cooldown %v is %v, over MaxThreadMaxIdle %v", cooldown, got, MaxThreadMaxIdle)
		}
	}
}

// An open thread is abandoned after maxIdle, which is 24h unless the trigger says, and never less than twice the
// cooldown, so that the default of a long cooldown is still one that validation accepts.
func TestEffectiveMaxIdle(t *testing.T) {
	hr := func(d time.Duration) metav1.Duration { return metav1.Duration{Duration: d} }
	for _, tt := range []struct {
		name string
		th   TriggerThread
		want time.Duration
	}{
		{"a cooldown of 4h", TriggerThread{Cooldown: hr(4 * time.Hour)}, 24 * time.Hour},
		{"a cooldown of exactly half the default", TriggerThread{Cooldown: hr(12 * time.Hour)}, 24 * time.Hour},
		{"a cooldown over half the default", TriggerThread{Cooldown: hr(168 * time.Hour)}, 336 * time.Hour},
		{"set", TriggerThread{Cooldown: hr(4 * time.Hour), MaxIdle: hr(10 * time.Hour)}, 10 * time.Hour},
	} {
		if got := tt.th.EffectiveMaxIdle(); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestSenderKindDefaultsToBot checks that a sender written without a kind is a bot after Default, and that Default
// leaves a kind that is written alone.
func TestSenderKindDefaultsToBot(t *testing.T) {
	b := load[Binding](t, "binding.yaml")
	if got := bot(b).From.Kind; got != SenderKindBot {
		t.Fatalf("kind of a sender written without one = %q, want %q", got, SenderKindBot)
	}
	b.Spec.Chat.Triggers[1].From.Kind = "webhook"
	b.Default()
	if got := bot(b).From.Kind; got != "webhook" {
		t.Errorf("Default changed a kind that was written: %q", got)
	}
}

// SameTrigger is the list's own duplicate rule: two triggers are the same when their type, sender, match, exclude and extract are,
// whatever their prompts and limits; a nil and an empty map are the same.
func TestSameTrigger(t *testing.T) {
	bot := Trigger{Type: TriggerBotMessage, From: &BotSource{ID: "B1", Kind: SenderKindBot}, Match: map[MessageField]string{FieldTitle: "x"}}
	for _, tc := range []struct {
		name string
		a, b Trigger
		want bool
	}{
		{"two mentions", Trigger{Type: TriggerMention}, Trigger{Type: TriggerMention}, true},
		{"a prompt and limits differ", Trigger{Type: TriggerWebhookEvent, PromptTemplate: "a"},
			Trigger{Type: TriggerWebhookEvent, PromptTemplate: "b", Limits: TriggerLimits{MaxRunsPerDay: new(int32)}}, true},
		{"an empty match and none", Trigger{Type: TriggerPersonMessage, Match: map[MessageField]string{}}, Trigger{Type: TriggerPersonMessage}, true},
		{"another type", Trigger{Type: TriggerPersonMessage}, Trigger{Type: TriggerWebhookEvent}, false},
		{"a rule", Trigger{Type: TriggerWebhookEvent, Match: map[MessageField]string{"event": "^push$"}}, Trigger{Type: TriggerWebhookEvent}, false},
		{"a sender and none", bot, Trigger{Type: TriggerBotMessage, Match: bot.Match}, false},
		{"the same sender and match", bot, Trigger{Type: TriggerBotMessage, From: &BotSource{ID: "B1", Kind: SenderKindBot}, Match: map[MessageField]string{FieldTitle: "x"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameTrigger(&tc.a, &tc.b); got != tc.want {
				t.Errorf("SameTrigger = %v, want %v", got, tc.want)
			}
		})
	}
}
