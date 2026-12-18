package v1alpha1

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

// hookConn is a row of the enum table: the broker's answer for the webhook connection fixture, changed by f.
func hookConn(f func(*WebhookSpec)) func(*testing.T) error {
	return func(t *testing.T) error {
		o := load[ChatConnection](t, "webhook/connection.yaml")
		f(o.Spec.Webhook)
		o.Default()
		return o.Validate()
	}
}

// A schema marker is a fast-fail copy of a rule Validate enforces, so the generated schema must never refuse an object
// Validate accepts. These tests read the committed CRDs (which TestCommittedCRDsMatchGeneration holds equal to the
// markers) and pin each copy to the Go rule it copies: a regex literal that must equal the Go one, a cap that must equal
// its constant, or, where the two are written differently, the same answer on every string of a small alphabet. The
// objects themselves are checked against an apiserver by `make crd-corpus` (test/crdcorpus).

// committedCRDs is where `make crds` writes the generated CRDs, relative to this package.
const committedCRDs = "../../charts/agent-kourier/files/crds"

// schema is one node of a CRD's OpenAPI schema, as decoded from the committed YAML.
type schema map[string]any

// crdSchema reads the v1alpha1 schema of the CRD committed for file (such as "bindings").
func crdSchema(t *testing.T, plural string) schema {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(committedCRDs, "agentkourier.dev_"+plural+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd struct {
		Spec struct {
			Versions []struct {
				Name   string
				Schema struct {
					OpenAPIV3Schema schema `json:"openAPIV3Schema"`
				}
			}
		}
	}
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatalf("%s: %v", plural, err)
	}
	if len(crd.Spec.Versions) != 1 || crd.Spec.Versions[0].Name != "v1alpha1" {
		t.Fatalf("%s: want exactly the version v1alpha1, got %+v", plural, crd.Spec.Versions)
	}
	return crd.Spec.Versions[0].Schema.OpenAPIV3Schema
}

// at follows a path of property names from s. A "[]" after a name goes into the array's items, and the segment "{}"
// into the values of a map.
func (s schema) at(t *testing.T, path string) schema {
	t.Helper()
	node := s
	for seg := range strings.SplitSeq(path, ".") {
		if seg == "{}" {
			node = node.child(t, path, "additionalProperties")
			continue
		}
		name, items := strings.CutSuffix(seg, "[]")
		node = node.child(t, path, "properties").child(t, path, name)
		if items {
			node = node.child(t, path, "items")
		}
	}
	return node
}

func (s schema) child(t *testing.T, path, key string) schema {
	t.Helper()
	c, ok := s[key].(map[string]any)
	if !ok {
		t.Fatalf("schema path %s: no %q (have %v)", path, key, slices.Sorted(mapKeys(s)))
	}
	return c
}

func mapKeys(m map[string]any) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// str returns the string keyword, or "" when the schema has none.
func (s schema) str(key string) string { v, _ := s[key].(string); return v }

// num returns an integer keyword, or -1 when the schema has none.
func (s schema) num(key string) int {
	switch v := s[key].(type) {
	case float64:
		return int(v)
	case int64:
		return int(v)
	}
	return -1
}

// accepts reports whether the schema's string keywords accept v, as an apiserver applies them: lengths count
// characters, and the pattern is not anchored unless it says so.
func (s schema) accepts(t *testing.T, v string) bool {
	t.Helper()
	return s.matcher(t)(v)
}

// matcher is accepts with the pattern compiled once.
func (s schema) matcher(t *testing.T) func(string) bool {
	t.Helper()
	minLen, maxLen := s.num("minLength"), s.num("maxLength")
	var re *regexp.Regexp
	if p := s.str("pattern"); p != "" {
		var err error
		if re, err = regexp.Compile(p); err != nil {
			t.Fatalf("pattern %q: %v", p, err)
		}
	}
	return func(v string) bool {
		n := utf8.RuneCountInString(v)
		return (minLen < 0 || n >= minLen) && (maxLen < 0 || n <= maxLen) && (re == nil || re.MatchString(v))
	}
}

// every is the strings of a small alphabet up to length n, the empty one included.
func every(alphabet []string, n int) []string {
	all := []string{""}
	for frontier := []string{""}; n > 0; n-- {
		var next []string
		for _, prefix := range frontier {
			for _, c := range alphabet {
				next = append(next, prefix+c)
			}
		}
		all = append(all, next...)
		frontier = next
	}
	return all
}

// nameProbes are strings that sit on the edges of the DNS-1123 and Secret key grammars: the ends and middles of
// names, dots, dashes, underscores, capitals, a non-ASCII letter, and the lengths 63, 64, 253 and 254.
func nameProbes() []string {
	probes := every([]string{"a", "0", "-", ".", "_", "A", "é", "/"}, 4)
	for _, n := range []int{62, 63, 64, 252, 253, 254, 255, 600} {
		probes = append(probes, strings.Repeat("a", n), strings.Repeat("a.", n/2)+"a", "a"+strings.Repeat("-", n-2)+"a", "é"+strings.Repeat("a", n-1))
	}
	return slices.Compact(slices.Sorted(slices.Values(probes)))
}

// sameAnswer fails for every probe on which the schema is stricter than the broker, which is what breaks the invariant.
// With exact set, it fails for every probe on which the schema is looser too: a marker that copies a rule whole must
// not drift into a weaker one, which only fails to fast-fail and which nothing else would notice. A pattern that is
// meant to be a superset, as the duration's is, does not set it.
func sameAnswer(t *testing.T, what string, s schema, brokerAccepts func(string) bool, probes []string, exact bool) {
	t.Helper()
	var stricter, looser int
	accepts := s.matcher(t)
	for _, p := range probes {
		got, want := accepts(p), brokerAccepts(p)
		switch {
		case !got && want:
			stricter++
			if stricter <= 5 {
				t.Errorf("%s: the schema refuses %q, which the broker accepts", what, p)
			}
		case got && !want:
			looser++
			if exact && looser <= 5 {
				t.Errorf("%s: the schema accepts %q, which the broker refuses; the marker is meant to copy the rule whole", what, p)
			}
		}
	}
	t.Logf("%s: %d probes, schema looser than the broker on %d", what, len(probes), looser)
}

func isDNSSubdomain(v string) bool { return len(validation.IsDNS1123Subdomain(v)) == 0 }
func isDNSLabel(v string) bool     { return len(validation.IsDNS1123Label(v)) == 0 }

// TestSchemaNamesMatchTheBrokersRules covers the Secret, backend, connection and namespace names and keys, whose broker
// rules call the apimachinery validators. The marker is the validator's regex and length, written out. An optional field
// the broker accepts when empty accepts the empty string in the schema too, since a stored object can say `namespace: ""`.
func TestSchemaNamesMatchTheBrokersRules(t *testing.T) {
	probes := nameProbes()
	for _, tc := range []struct {
		plural, path string
		brokerOK     func(string) bool
	}{
		// Required names: the broker refuses "".
		{"agentbackends", "spec.headers[].valueSecretRef.name", isDNSSubdomain},
		{"bindings", "spec.identity.tokenSecretRef.name", isDNSSubdomain},
		{"chatconnections", "spec.credentialsSecretRef.name", isDNSSubdomain},
		{"bindings", "spec.agent.backendRef.name", isDNSSubdomain},
		{"bindings", "spec.chat.connectionRef.name", isDNSSubdomain},
		{"bindings", "spec.agent.namespace", isDNSLabel},
		{"agentbackends", "spec.allowedNamespaces[]", isDNSLabel},
		{"agentbackends", "spec.agents.namespaces[]", isDNSLabel},
		{"chatconnections", "spec.allowedNamespaces[]", isDNSLabel},
		// Optional values the broker accepts when they are empty.
		{"bindings", "spec.agent.backendRef.namespace", func(v string) bool { return v == "" || isDNSLabel(v) }},
		{"bindings", "spec.chat.connectionRef.namespace", func(v string) bool { return v == "" || isDNSLabel(v) }},
		{"agentbackends", "spec.headers[].valueSecretRef.key", func(v string) bool { return v == "" || len(validation.IsConfigMapKey(v)) == 0 }},
		{"bindings", "spec.identity.tokenSecretRef.key", func(v string) bool { return v == "" || len(validation.IsConfigMapKey(v)) == 0 }},
	} {
		t.Run(tc.plural+"/"+tc.path, func(t *testing.T) {
			sameAnswer(t, tc.path, crdSchema(t, tc.plural).at(t, tc.path), tc.brokerOK, probes, true)
		})
	}
}

// TestSchemaEmojiMatchesTheBrokersRule: the broker tests a reaction name only when it is not empty (`Emoji != "" && !match`),
// so the schema's pattern accepts "" besides what reactionName does, and is not equal to its literal.
func TestSchemaEmojiMatchesTheBrokersRule(t *testing.T) {
	probes := every([]string{"a", "0", "+", "-", "_", ":", "A", "é"}, 4)
	sameAnswer(t, "acknowledgment.emoji", crdSchema(t, "bindings").at(t, "spec.chat.acknowledgment.emoji"),
		func(v string) bool { return v == "" || reactionName.MatchString(v) }, probes, true)
}

// TestSchemaEnumsListTheEmptyValueExactlyWhereTheBrokerAcceptsIt holds the enums to the invariant for a field written as
// "": where the broker accepts it, the schema must too, and where it refuses it, the enum must not list it, or a
// fast-fail is lost. The broker is asked: each row sets the field to "" in a valid object and runs Default and
// Validate, so the answer is the code's and not a column kept by hand. Default fills five of these from "" (output,
// progress, threadReplies, botMentions, from.kind); Validate reads an empty thread.by as unset. Every enum of the spec has a
// row, so a new one must be put in the table.
func TestSchemaEnumsListTheEmptyValueExactlyWhereTheBrokerAcceptsIt(t *testing.T) {
	bindings, backends, conns := crdSchema(t, "bindings"), crdSchema(t, "agentbackends"), crdSchema(t, "chatconnections")
	trigger := "spec.chat.triggers[]"
	binding := func(set func(*Binding)) func(*testing.T) error {
		return func(t *testing.T) error {
			o := load[Binding](t, "binding.yaml")
			set(o)
			o.Default()
			return o.Validate()
		}
	}
	rows := []struct {
		node   schema
		name   string
		broker func(*testing.T) error // the broker's answer for the field written as ""
	}{
		{bindings.at(t, "spec.chat.output"), "output", binding(func(o *Binding) { o.Spec.Chat.Output = "" })},
		{bindings.at(t, "spec.chat.progress"), "progress", binding(func(o *Binding) { o.Spec.Chat.Progress = "" })},
		{bindings.at(t, "spec.chat.threadReplies"), "threadReplies", binding(func(o *Binding) { o.Spec.Chat.ThreadReplies = "" })},
		{bindings.at(t, "spec.chat.botMentions"), "botMentions", binding(func(o *Binding) { o.Spec.Chat.BotMentions = "" })},
		{bindings.at(t, trigger+".from.kind"), "from.kind", binding(func(o *Binding) { bot(o).From.Kind = "" })},
		// An empty by with a cooldown or closeWhen is refused for them, so the rest of the thread is cleared: the field alone is the question.
		{bindings.at(t, trigger+".thread.by"), "thread.by", binding(func(o *Binding) { bot(o).Thread = TriggerThread{By: ""} })},
		{backends.at(t, "spec.dialect"), "dialect", func(t *testing.T) error {
			o := load[AgentBackend](t, "agentbackend.yaml")
			o.Spec.Dialect = ""
			o.Default()
			return o.Validate()
		}},
		{conns.at(t, "spec.platform"), "platform", func(t *testing.T) error {
			o := load[ChatConnection](t, "chatconnection.yaml")
			o.Spec.Platform = ""
			o.Default()
			return o.Validate()
		}},
		{conns.at(t, "spec.slack.mode"), "slack mode", func(t *testing.T) error {
			o := load[ChatConnection](t, "chatconnection.yaml")
			o.Spec.Slack = &SlackConnectionSpec{Mode: ""}
			o.Default()
			return o.Validate()
		}},
		{conns.at(t, "spec.teams.mode"), "teams mode", func(t *testing.T) error {
			o := load[ChatConnection](t, "chatconnection.yaml")
			teamsConn(o, "")
			o.Spec.Teams.Mode = ""
			o.Default()
			return o.Validate()
		}},
		{bindings.at(t, trigger+".type"), "trigger type", binding(func(o *Binding) { bot(o).Type = "" })},
		{conns.at(t, "spec.webhook.verify.scheme"), "webhook scheme", hookConn(func(w *WebhookSpec) { w.Verify.Scheme = "" })},
		{conns.at(t, "spec.webhook.verify.timestamp.unit"), "webhook timestamp unit", hookConn(func(w *WebhookSpec) {
			w.Verify.Timestamp = &WebhookTimestamp{From: "/t", Window: metav1.Duration{Duration: time.Minute}}
		})},
		{conns.at(t, "spec.webhook.actor.whenMissing"), "webhook actor whenMissing", hookConn(func(w *WebhookSpec) { w.Actor.WhenMissing = "" })},
		{conns.at(t, "spec.webhook.thread.whenMissing"), "webhook thread whenMissing", hookConn(func(w *WebhookSpec) { w.Thread.WhenMissing = "" })},
		{conns.at(t, "spec.webhook.fields[].kind"), "webhook field kind", hookConn(func(w *WebhookSpec) { w.Fields[3].Kind = "" })},
		{bindings.at(t, trigger+".extract.{}.field"), "extract field", binding(func(o *Binding) {
			e := bot(o).Extract["state"]
			e.Field = ""
			bot(o).Extract["state"] = e
		})},
	}
	for _, tc := range rows {
		// The fixtures are valid, so the problem a refusal reports is the one the "" made.
		accepts := tc.broker(t) == nil
		enum, _ := tc.node["enum"].([]any)
		if len(enum) == 0 {
			t.Errorf("%s has no enum", tc.name)
		}
		if got := slices.Contains(enum, any("")); got != accepts {
			t.Errorf("%s: the enum lists \"\" = %t, but the broker accepts \"\" = %t", tc.name, got, accepts)
		}
	}
	// The spec only: D50's invariant is about what a file can say, and a file may not set a Binding's status, whose
	// condition has an enum of its own (True, False, Unknown) that Validate never sees.
	var n int
	for _, sc := range []schema{bindings, backends, conns} {
		n += countEnums(sc.at(t, "spec"))
	}
	if n != len(rows) {
		t.Errorf("the specs have %d enums and the table %d rows: put the new one in it", n, len(rows))
	}
}

func countEnums(v any) int {
	var n int
	switch t := v.(type) {
	case map[string]any:
		if _, ok := t["enum"]; ok {
			n++
		}
		for _, c := range t {
			n += countEnums(c)
		}
	case schema:
		return countEnums(map[string]any(t))
	case []any:
		for _, c := range t {
			n += countEnums(c)
		}
	}
	return n
}

// TestSchemaPatternsEqualTheGoLiterals holds each pattern marker to the regex literal of the rule it copies. The
// comments on those literals say they must be equal; this is what makes it so. An optional field that Validate reads as unset
// when it is empty has the literal wrapped as ^(…)?$, so that the schema takes "" too (D50: the schema refuses nothing the broker
// accepts). The channel of a Binding is a CEL rule's (TestCELLiteralsEqualTheBrokersConstants).
func TestSchemaPatternsEqualTheGoLiterals(t *testing.T) {
	optional := func(re *regexp.Regexp) string {
		s := re.String()
		return "^(" + strings.TrimSuffix(strings.TrimPrefix(s, "^"), "$") + ")?$"
	}
	for _, tc := range []struct {
		plural, path, want string
	}{
		{"bindings", "spec.chat.triggers[].from.id", senderID.String()},
		{"bindings", "spec.chat.mentions[].name", mentionName.String()},
		{"bindings", "spec.chat.mentions[].user", mentionUser.String()},
		{"bindings", "spec.interactions.approverGroups[]", slackGroupID.String()},
		{"bindings", "spec.chat.report.channel", slackChannelID.String()},
		{"chatconnections", "spec.teams.tenantID", entraIDPattern.String()},
		{"chatconnections", "spec.teams.appID", entraIDPattern.String()},
		{"chatconnections", "spec.webhook.identity", optional(webhookIdentity)},
		{"chatconnections", "spec.webhook.verify.header", httpHeaderName.String()},
		{"chatconnections", "spec.webhook.verify.prefix", webhookPrefix.String()},
		{"chatconnections", "spec.webhook.channel.value", optional(webhookChannel)},
		{"chatconnections", "spec.webhook.thread.prefix", webhookThreadPrefix.String()},
		{"chatconnections", "spec.webhook.fields[].name", webhookFieldName.String()},
		{"chatconnections", "spec.webhook.fields[].header", optional(httpHeaderName)},
		{"chatconnections", "spec.webhook.delivery.header", httpHeaderName.String()},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if got := crdSchema(t, tc.plural).at(t, tc.path).str("pattern"); got != tc.want {
				t.Errorf("schema pattern = %q, Go rule = %q", got, tc.want)
			}
		})
	}
}

// TestSchemaCapsEqualTheBrokersCaps pins every bound in the schema to the constant Validate enforces, so that neither
// can move alone.
func TestSchemaCapsEqualTheBrokersCaps(t *testing.T) {
	bindings, backends, connections := crdSchema(t, "bindings"), crdSchema(t, "agentbackends"), crdSchema(t, "chatconnections")
	trigger := "spec.chat.triggers[]"
	for _, tc := range []struct {
		name string
		node schema
		key  string
		want int
	}{
		{"backend allowedNamespaces", backends.at(t, "spec.allowedNamespaces"), "maxItems", maxAllowedNamespaces},
		{"backend agent namespaces", backends.at(t, "spec.agents.namespaces"), "maxItems", maxAllowedNamespaces},
		{"connection allowedNamespaces", connections.at(t, "spec.allowedNamespaces"), "maxItems", maxAllowedNamespaces},
		// The broker counts bytes and the schema characters, so the schema is never the stricter of the two.
		{"backend url", backends.at(t, "spec.url"), "maxLength", maxURLLen},
		{"header value", backends.at(t, "spec.headers[].value"), "maxLength", maxHeaderValueLen},
		// The field's cap is both a chat platform's channel's (maxChannelIDLen, Microsoft Teams') and a webhook channel's.
		{"channel", bindings.at(t, "spec.chat.channel"), "maxLength", maxChannelIDLen},
		{"webhook channel", bindings.at(t, "spec.chat.channel"), "maxLength", MaxWebhookChannelLen},
		{"sender ID", bindings.at(t, trigger+".from.id"), "maxLength", maxSenderIDLen},
		{"approver group", bindings.at(t, "spec.interactions.approverGroups[]"), "maxLength", maxApproverGroupIDLen},
		{"report channel", bindings.at(t, "spec.chat.report.channel"), "maxLength", maxSlackIDLen},
		{"teams notification url", connections.at(t, "spec.teams.notificationURL"), "maxLength", maxURLLen},
		{"teams tenant", connections.at(t, "spec.teams.tenantID"), "maxLength", entraIDLen},
		{"teams app", connections.at(t, "spec.teams.appID"), "maxLength", entraIDLen},
		{"emoji", bindings.at(t, "spec.chat.acknowledgment.emoji"), "maxLength", maxEmojiLen},
		{"mention name", bindings.at(t, "spec.chat.mentions[].name"), "maxLength", maxMentionNameLen},
		{"mention user", bindings.at(t, "spec.chat.mentions[].user"), "maxLength", maxMentionUserLen},
		{"mentions", bindings.at(t, "spec.chat.mentions"), "maxItems", maxMentions},
		{"approverGroups", bindings.at(t, "spec.interactions.approverGroups"), "maxItems", maxApproverGroups},
		{"triggers", bindings.at(t, "spec.chat.triggers"), "maxItems", maxTriggers},
		{"extract entries", bindings.at(t, trigger+".extract"), "maxProperties", maxExtract},
		// A closeWhen key must be an extract's, so this bound refuses nothing that the extract cap does not.
		{"closeWhen entries", bindings.at(t, trigger+".thread.closeWhen"), "maxProperties", maxExtract},
		// Only six message fields exist, and the broker refuses any other key.
		{"match entries", bindings.at(t, trigger+".match"), "maxProperties", len(MessageFields())},
		{"exclude entries", bindings.at(t, trigger+".exclude"), "maxProperties", len(MessageFields())},
		{"headers", backends.at(t, "spec.headers"), "maxItems", maxHeaders},
		{"header name", backends.at(t, "spec.headers[].name"), "maxLength", maxHeaderNameLen},
		// The broker counts bytes and the schema characters, so the schema is never the stricter of the two.
		{"prompt template", bindings.at(t, trigger+".promptTemplate"), "maxLength", maxPromptTemplateLen},
		{"agent name", bindings.at(t, "spec.agent.name"), "maxLength", maxAgentNameLen},
		{"user ID", bindings.at(t, "spec.identity.userId"), "maxLength", maxUserIDLen},
		// The broker counts bytes and the schema characters, so the schema is never the stricter of the two.
		{"extract regex", bindings.at(t, trigger+".extract.{}.regex"), "maxLength", maxTriggerRegexLen},
		{"extract regex minimum", bindings.at(t, trigger+".extract.{}.regex"), "minLength", 1},
		{"webhook identity", connections.at(t, "spec.webhook.identity"), "maxLength", MaxWebhookIdentityLen},
		{"webhook verify header", connections.at(t, "spec.webhook.verify.header"), "maxLength", maxWebhookHeaderNameLen},
		{"webhook verify prefix", connections.at(t, "spec.webhook.verify.prefix"), "maxLength", MaxWebhookPrefixLen},
		{"webhook timestamp pointer", connections.at(t, "spec.webhook.verify.timestamp.from"), "maxLength", MaxWebhookPointerLen},
		{"webhook channel pointers", connections.at(t, "spec.webhook.channel.from"), "maxItems", MaxWebhookFrom},
		{"webhook channel pointer", connections.at(t, "spec.webhook.channel.from[]"), "maxLength", MaxWebhookPointerLen},
		{"webhook channel value", connections.at(t, "spec.webhook.channel.value"), "maxLength", MaxWebhookChannelLen},
		{"webhook actor pointers", connections.at(t, "spec.webhook.actor.from"), "maxItems", MaxWebhookFrom},
		{"webhook actor pointer", connections.at(t, "spec.webhook.actor.from[]"), "maxLength", MaxWebhookPointerLen},
		{"webhook thread field", connections.at(t, "spec.webhook.thread.field"), "maxLength", maxWebhookFieldNameLen},
		{"webhook thread prefix", connections.at(t, "spec.webhook.thread.prefix"), "maxLength", MaxWebhookPrefixLen},
		{"webhook fields", connections.at(t, "spec.webhook.fields"), "maxItems", MaxWebhookFields},
		{"webhook field name", connections.at(t, "spec.webhook.fields[].name"), "maxLength", maxWebhookFieldNameLen},
		{"webhook field pointers", connections.at(t, "spec.webhook.fields[].from"), "maxItems", MaxWebhookFrom},
		{"webhook field pointer", connections.at(t, "spec.webhook.fields[].from[]"), "maxLength", MaxWebhookPointerLen},
		{"webhook field header", connections.at(t, "spec.webhook.fields[].header"), "maxLength", maxWebhookHeaderNameLen},
		{"webhook delivery header", connections.at(t, "spec.webhook.delivery.header"), "maxLength", maxWebhookHeaderNameLen},
	} {
		if got := tc.node.num(tc.key); got != tc.want {
			t.Errorf("%s: schema %s = %d, Go rule = %d", tc.name, tc.key, got, tc.want)
		}
	}
	// The text of a duration is capped by the decoder (DurationTextProblems), which sees it before it is a Duration.
	for _, f := range durationFields {
		if got := crdSchema(t, f.plural).at(t, f.path).num("maxLength"); got != maxDurationTextLen {
			t.Errorf("%s: schema maxLength = %d, maxDurationTextLen = %d", f.path, got, maxDurationTextLen)
		}
	}
}

// keysByOtherRule lists the maps whose keys are bounded by a rule on another node, with the node and a piece of the rule, so that
// taking the rule out fails here too. A closeWhen key must be the name of an extract entry, which has a bound of its own.
var keysByOtherRule = map[string]struct{ node, rule string }{
	"bindings spec.chat.triggers[].thread.closeWhen": {"spec.chat.triggers[]", "closeWhen.all(k, has(self.extract) && k in self.extract)"},
}

// specBoundProblems walks the spec of the CRD whose whole schema is root and returns what it finds that the schema leaves
// unbounded, one line each, and the entries of keysByOtherRule that it used. A node of the spec has a type, which is how the walk
// knows what to ask of it: one with no type (an int-or-string, or a field that keeps unknown members) would pass every check
// below with no bound at all, so it is a problem, as is x-kubernetes-preserve-unknown-fields anywhere in the spec, which lets a
// writer add members that no bound sees. The spec has neither today, and so there is no allowance.
func specBoundProblems(t *testing.T, plural string, root schema) (problems []string, usedOtherRule map[string]bool) {
	t.Helper()
	usedOtherRule = map[string]bool{}
	var walk func(path string, n schema, parentRules []celRule, mapValue bool)
	walk = func(path string, n schema, parentRules []celRule, mapValue bool) {
		key := plural + " " + path
		problem := func(format string, args ...any) { problems = append(problems, key+": "+fmt.Sprintf(format, args...)) }
		if n.str("type") == "" {
			problem("a node with no type: the bounds below are asked of a type, so a node without one (an int-or-string, or a field that keeps unknown members) is bounded by none")
		}
		if n["x-kubernetes-preserve-unknown-fields"] == true {
			problem("x-kubernetes-preserve-unknown-fields: a writer can add members that no bound sees")
		}
		switch n.str("type") {
		case "string":
			switch {
			case n["enum"] != nil || n.num("maxLength") >= 0:
			case mapValue && slices.ContainsFunc(parentRules, func(r celRule) bool { return strings.Contains(r.Rule, "size(self[k]) <= ") }):
			default:
				problem("a string with no enum, no maxLength and no size rule")
			}
		case "array":
			if n.num("maxItems") < 0 {
				problem("a list with no maxItems")
			}
		case "object":
			if _, hasProps := n["properties"]; hasProps {
				break
			}
			if n.num("maxProperties") < 0 {
				problem("a map with no maxProperties")
			}
			if other, ok := keysByOtherRule[key]; ok {
				usedOtherRule[key] = true
				if !slices.ContainsFunc(root.at(t, other.node).rules(), func(r celRule) bool { return strings.Contains(r.Rule, other.rule) }) {
					problem("its keys are bounded by a rule of %s containing %q, which is gone", other.node, other.rule)
				}
			} else if !slices.ContainsFunc(n.rules(), func(r celRule) bool {
				return strings.Contains(r.Rule, "size(k)") || strings.Contains(r.Rule, "k in [")
			}) {
				problem("a map whose keys have no rule that bounds them (size(k), or k in [list])")
			}
		}
		if props, ok := n["properties"].(map[string]any); ok {
			for _, name := range slices.Sorted(mapKeys(props)) {
				walk(path+"."+name, schema(props[name].(map[string]any)), nil, false)
			}
		}
		if items, ok := n["items"].(map[string]any); ok {
			walk(path+"[]", schema(items), nil, false)
		}
		if values, ok := n["additionalProperties"].(map[string]any); ok {
			walk(path+".{}", schema(values), n.rules(), true)
		}
	}
	walk("spec", root.child(t, "", "properties").child(t, "", "spec"), nil, false)
	return problems, usedOtherRule
}

// TestEverySpecStringListAndMapIsBounded fails for a string, list or map of a spec that has no bound in the schema: a field
// that nothing bounds lets one namespace writer make an object as large as the apiserver allows, and every broker keeps
// each object in memory. A string is bounded by an enum or a maxLength, or, for a value of a map, by a rule of the map that
// compares its size; a list by maxItems; a map by maxProperties, and its keys by a rule of the map that bounds them
// (their size, or a list they must be in), or by the one rule in keysByOtherRule that ties them to another map's keys. A node
// with no type, and x-kubernetes-preserve-unknown-fields, are failures too (see specBoundProblems).
func TestEverySpecStringListAndMapIsBounded(t *testing.T) {
	used := map[string]bool{}
	for _, plural := range []string{"agentbackends", "chatconnections", "bindings"} {
		problems, usedHere := specBoundProblems(t, plural, crdSchema(t, plural))
		for _, p := range problems {
			t.Error(p)
		}
		maps.Copy(used, usedHere)
	}
	for key := range keysByOtherRule {
		if !used[key] {
			t.Errorf("%s is listed as bounded by a rule elsewhere, and is not a map of the schema", key)
		}
	}
}

// clone returns a copy of s that can be changed without changing s.
func (s schema) clone(t *testing.T) schema {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var c schema
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestTheBoundWalkRefusesWhatHasNoTypeInTheSpec shows the walk of TestEverySpecStringListAndMapIsBounded on a CRD that was
// changed: a field of the spec with no type, an int-or-string, and a field that keeps unknown members each fail it, and a field
// that is bounded does not.
func TestTheBoundWalkRefusesWhatHasNoTypeInTheSpec(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field map[string]any
		want  string // a piece of the problem; "" means the walk finds none
	}{
		{"a bounded string", map[string]any{"type": "string", "maxLength": float64(10)}, ""},
		{"no type, members kept", map[string]any{"x-kubernetes-preserve-unknown-fields": true}, "a node with no type"},
		{"an int-or-string", map[string]any{"anyOf": []any{map[string]any{"type": "integer"}, map[string]any{"type": "string"}}, "x-kubernetes-int-or-string": true}, "a node with no type"},
		{"an object that keeps unknown members", map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true, "properties": map[string]any{"a": map[string]any{"type": "string", "maxLength": float64(3)}}}, "x-kubernetes-preserve-unknown-fields"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := crdSchema(t, "agentbackends").clone(t)
			root.child(t, "", "properties").child(t, "", "spec").child(t, "", "properties")["probe"] = tc.field
			problems, _ := specBoundProblems(t, "agentbackends", root)
			switch {
			case tc.want == "" && len(problems) != 0:
				t.Errorf("the walk found %q in a field that is bounded", problems)
			case tc.want != "" && !slices.ContainsFunc(problems, func(p string) bool {
				return strings.Contains(p, "agentbackends spec.probe: ") && strings.Contains(p, tc.want)
			}):
				t.Errorf("the walk found %q; want a problem at spec.probe with %q", problems, tc.want)
			}
		})
	}
}

// TestSchemaListSemantics holds the two lists whose duplicates the broker refuses to the list types that make the
// apiserver refuse them.
func TestSchemaListSemantics(t *testing.T) {
	bindings := crdSchema(t, "bindings")
	groups := bindings.at(t, "spec.interactions.approverGroups")
	if got := groups.str("x-kubernetes-list-type"); got != "set" {
		t.Errorf("approverGroups list type = %q, want set: a group named twice is refused", got)
	}
	mentions := bindings.at(t, "spec.chat.mentions")
	if got := mentions.str("x-kubernetes-list-type"); got != "map" {
		t.Errorf("mentions list type = %q, want map: a name declared twice is refused", got)
	}
	if got, _ := mentions["x-kubernetes-list-map-keys"].([]any); !slices.Equal(got, []any{"name"}) {
		t.Errorf("mentions list map keys = %v, want [name]", got)
	}
	// A key of a map list must be required or defaulted.
	if req, _ := bindings.at(t, "spec.chat.mentions[]")["required"].([]any); !slices.Contains(req, any("name")) {
		t.Errorf("mention name is not required (%v), so it cannot be a list map key", req)
	}
}

// durationFields are the fields of metav1.Duration type, which generate as plain strings.
var durationFields = []struct{ plural, path string }{
	{"bindings", "spec.interactions.timeout"},
	{"bindings", "spec.session.threadTTL"},
	{"bindings", "spec.chat.triggers[].limits.rateLimit.per"},
	{"bindings", "spec.chat.triggers[].thread.cooldown"},
	{"bindings", "spec.chat.triggers[].thread.maxIdle"},
}

// TestSchemaDurationPatternIsASupersetOfParseDuration holds the Duration pattern to its one requirement: it accepts every
// string time.ParseDuration accepts, which is what the broker's decoder calls. It does not have to refuse the rest (an
// overflow, "s", "."), and CEL or the broker does that.
func TestSchemaDurationPatternIsASupersetOfParseDuration(t *testing.T) {
	// "µ" is U+00B5 and "μ" U+03BC, the two spellings ParseDuration takes for microseconds.
	alphabet := []string{"0", "1", ".", "-", "+", "s", "m", "h", "n", "u", "µ", "μ"}
	probes := every(alphabet, 5)
	probes = append(probes, "1h30m", "1h30m15s", "+30m", "-30m", ".5h", "5.h", "1.5h", "100ms", "100µs", "100μs", "1ns", "0", "+0", "-0",
		"1h1h", "10000000000000000000s", "banana", "30", "1d", "1 h", "1H", "", "h", ".", ".s", "1.2.3s", "1e3s")
	nodes := make([]schema, 0, len(durationFields))
	for _, f := range durationFields {
		nodes = append(nodes, crdSchema(t, f.plural).at(t, f.path))
	}
	for i, f := range durationFields {
		if nodes[i].str("pattern") != nodes[0].str("pattern") {
			t.Errorf("%s has pattern %q, but %s has %q: one pattern for every duration", f.path, nodes[i].str("pattern"), durationFields[0].path, nodes[0].str("pattern"))
		}
	}
	sameAnswerAsParse := func(v string) bool { _, err := time.ParseDuration(v); return err == nil }
	var accepted int
	for _, p := range probes {
		if sameAnswerAsParse(p) {
			accepted++
		}
	}
	if accepted < 100 {
		t.Fatalf("only %d of the %d probes are durations; the alphabet no longer reaches the grammar", accepted, len(probes))
	}
	if nodes[0].str("pattern") == "" {
		t.Fatalf("%s has no pattern, so `banana` passes the schema", durationFields[0].path)
	}
	sameAnswer(t, "duration pattern", nodes[0], sameAnswerAsParse, probes, false)
	// And it must still refuse what is plainly not a duration, or it is no fast-fail at all.
	for _, v := range []string{"banana", "30", "1d", "1 h", ""} {
		if nodes[0].accepts(t, v) {
			t.Errorf("the duration pattern accepts %q", v)
		}
	}
}
