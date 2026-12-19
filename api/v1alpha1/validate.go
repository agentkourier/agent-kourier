package v1alpha1

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// reactionName matches Slack's bare reaction names. The platform adds and removes
// the surrounding colons; accepting only names keeps configuration out of the
// platform adapter and prevents an invalid outbox row.
var reactionName = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9+_-]*|[+-][a-z0-9][a-z0-9+_-]*)$`)

// extractName is what a template can reach as .Fields.<name>: a Go identifier that starts
// with a lower-case letter. It is also the name of the regex group that supplies the value.
var extractName = regexp.MustCompile(`^[a-z][A-Za-z0-9_]*$`)

// Limits on a trigger. A regex is capped because it is operator text compiled at load; the
// cooldown is bounded so a typo (4 for 4h, 400h for 4h) cannot silence a key for weeks or
// restart a turn on every message.
const (
	maxTriggerRegexLen = 512
	// maxRegexInstructions and maxBindingRegexInstructions bound what the regexes of a trigger cost: the instructions of
	// the program each compiles to (regexp/syntax, after Simplify, the fail and match instructions included), and the
	// sum over all the regexes of a Binding. The byte cap does not bound that cost: a regex of 504 bytes of
	// .{0,1000} repeats compiles to 112002 instructions, and the time to try a regex grows with its program and the text.
	// The schema cannot count instructions, so these are refused by the broker only. The regexes of this repository's
	// example Bindings are 10 to 98 instructions, and the largest Binding's total is 375.
	maxRegexInstructions        = 2000
	maxBindingRegexInstructions = 5000
	minThreadCooldown           = time.Minute
	maxThreadCooldown           = 7 * 24 * time.Hour
	// maxApproverGroups keeps each approval press within a bounded number of uncached group lookups.
	maxApproverGroups = 10
	// maxMentions bounds the names a Binding declares, each of which the agent is told of in its first prompt.
	maxMentions = 50
	// maxTriggers, maxExtract, maxHeaders and maxHeaderNameLen bound what the CRD schema's validation rules walk: the
	// apiserver prices a rule by the largest list, map or string it can meet, and refuses a schema whose rules cost
	// too much, so each of these is also a maxItems, maxProperties or maxLength in the schema. They are set far above
	// any real use, which today is two triggers, three extracts, one header and a header name of 16 characters. A config
	// over one is refused when it loads, on the file route too. maxExtract also bounds thread.closeWhen: a closeWhen
	// key must be an extract's, so that bound refuses nothing the extract cap does not.
	maxTriggers      = 50
	maxExtract       = 32
	maxHeaders       = 32
	maxHeaderNameLen = 256
)

// maxPromptTemplateLen, maxAgentNameLen and maxUserIDLen cap the free text of a Binding that nothing else bounds:
// without a cap the apiserver stores a Binding of megabytes, and every broker keeps each one in memory, parses its
// template and runs it. Each is also a maxLength in the schema, so the apiserver refuses a longer one and so does
// a file loaded by the broker. They count bytes, as Validate does, and the schema counts characters, so the schema
// is never the stricter of the two. A template of 8192 bytes is twice what the prompt keeps of its output
// (MaxInstructionUnits in internal/render), a real agent name is a DNS name (253) and a real user ID is a login or
// an e-mail address.
const (
	maxPromptTemplateLen = 8192
	maxAgentNameLen      = 253
	maxUserIDLen         = 256
)

// The caps below bound the strings and the list that nothing else bounded, so that one namespace writer cannot make an
// object as large as the apiserver allows, which every broker would then keep in memory. Each is also a maxItems,
// maxLength or rule in the schema, so the apiserver refuses a longer one and so does a file loaded by the broker. They
// count bytes, as Validate does, and the schema counts characters, so the schema is never the stricter of the two. Each is
// set far above any real use, which today is:
//
//   - maxAllowedNamespaces 256: one namespace in every example (a namespace is at most 63 characters, so the list is at most 16 KiB).
//   - The chat IDs are capped by the union of the platforms' shapes (platforms.go): each cap is the largest of its platforms'
//     caps, and the broker holds an ID to its own platform's cap when it reads the Binding with its connection (a Slack channel,
//     sender and user group to maxSlackIDLen, 32; a Slack user to maxSlackUserIDLen, 21). maxChannelIDLen 140 is Microsoft
//     Teams' channel cap: a channel ID of the test tenant is 60 bytes, and the cap leaves room for a longer one. maxSenderIDLen
//     and maxMentionUserLen 36 are a Microsoft Entra ID's length, entraIDLen, longer than any Slack bot or user ID; a Slack user
//     ID is 21 at most, by its pattern. maxApproverGroupIDLen 32 is Slack's, the only platform with approver groups. A channel,
//     a sender and a user group are 11 characters in every example, and Slack's IDs are 9 to 11 (unverified: not readable in
//     this repository). A mention's name is already bounded by its pattern, to 63: maxMentionNameLen says so as a cap, so that
//     the schema has a maxLength for it and a value over one is refused without being shown.
//   - maxEmojiLen 100: the default reaction, hourglass_flowing_sand, is 21. Slack's own limit on a custom emoji name is
//     100 characters (unverified: not readable in this repository).
//   - maxURLLen 2048, for an AgentBackend's url and a teams connection's notificationURL: the longest URL in an example or a test fixture is under 100 characters.
//   - maxHeaderValueLen 4096: a static header value in an example is under 50 bytes, and a secret goes in valueSecretRef.
//   - maxExtractNameLen 63, as a mention name: the longest extract name in an example is 9 characters. A closeWhen key
//     must be an extract name, so it is bounded too.
//   - maxCloseWhenValueLen 256: the value in an example is RESOLVED.
const (
	maxAllowedNamespaces  = 256
	maxChannelIDLen       = 140
	maxSenderIDLen        = entraIDLen
	maxApproverGroupIDLen = maxSlackIDLen
	maxMentionNameLen     = 63
	maxMentionUserLen     = entraIDLen
	maxEmojiLen           = 100
	maxURLLen             = 2048
	maxHeaderValueLen     = 4096
	maxExtractNameLen     = 63
	maxCloseWhenValueLen  = 256
)

// mentionName is what an agent writes after an "@"; its literal must equal ChatMention.Name's Pattern marker. (The shape of the
// user it names, mentionUser, is in platforms.go with the other chat IDs.)
var mentionName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// broadcastNames are the words a platform reads as a mention of everyone. None may be declared, so that no reply that names
// one can ever look as if a broadcast were allowed.
var broadcastNames = map[string]bool{"here": true, "channel": true, "everyone": true}

// IsReservedHeader reports whether name carries or could forge the Binding identity (D14),
// so an AgentBackend must not set it. Dialects refuse it too. The kagent alpha5 headers
// are reserved per D32 (WP-03, WP-20c review): X-Agent-Name selects the acting user via
// X-User-Id or ?user_id=; X-Share-Token grants the session owner's sessions on Agent Kourier's
// route; X-Kagent-Insecure-Runtime-Identity is an unsigned actor identity kagent forwards
// as auth metadata.
func IsReservedHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Authorization", "Proxy-Authorization", "Cookie", "X-User-Id",
		"X-Agent-Name", "X-Share-Token", "X-Kagent-Insecure-Runtime-Identity":
		return true
	}
	return false
}

// problems collects validation failures, each a *FieldError, so that its text is prefixed with the path of the field.
type problems []error

func (p *problems) add(path, format string, args ...any) {
	*p = append(*p, &FieldError{Path: path, Message: fmt.Sprintf(format, args...)})
}

func (p *problems) required(path, v string) {
	if v == "" {
		p.add(path, "required")
	}
}

// maxBytes reports v if it is longer than limit bytes.
func (p *problems) maxBytes(path, v string, limit int) {
	if len(v) > limit {
		p.add(path, "is %d bytes, longer than the %d byte limit", len(v), limit)
	}
}

func (p *problems) oneOf(path, v string, allowed ...string) {
	if !slices.Contains(allowed, v) {
		p.add(path, "unsupported value %q, must be one of %s", v, strings.Join(allowed, ", "))
	}
}

func (p *problems) positive(path string, n int64) {
	if n <= 0 {
		p.add(path, "must be positive")
	}
}

// cappedDuration checks a duration that must be positive and at most limit.
func (p *problems) cappedDuration(path string, d metav1.Duration, limit time.Duration) {
	if d.Duration > limit {
		p.add(path, "%s is out of range, must be at most %s", d.Duration, limit)
		return
	}
	p.positive(path, int64(d.Duration))
}

// name checks a required DNS-1123 subdomain, the form the API server enforces on names.
func (p *problems) name(path, v string) {
	if v == "" {
		p.add(path, "required")
	} else if len(validation.IsDNS1123Subdomain(v)) > 0 {
		p.add(path, "invalid name %q: must be at most 253 lowercase letters, digits, '-' or '.', starting and ending with a letter or digit", v)
	}
}

// namespace checks a required DNS-1123 label.
func (p *problems) namespace(path, v string) {
	if v == "" {
		p.add(path, "required")
	} else if len(validation.IsDNS1123Label(v)) > 0 {
		p.add(path, "invalid namespace %q: must be at most 63 lowercase letters, digits or '-', starting and ending with a letter or digit", v)
	}
}

// namespaces checks the namespaces of an allowedNamespaces list. A list over the cap is reported once and its entries not
// checked, so that a list of a million bad entries is one problem and not a million.
func (p *problems) namespaces(path string, ns []string) {
	if len(ns) > maxAllowedNamespaces {
		p.add(path, "has %d items, maximum is %d", len(ns), maxAllowedNamespaces)
		return
	}
	for i, n := range ns {
		p.namespace(fmt.Sprintf("%s[%d]", path, i), n)
	}
}

// agentNamespaces checks the agents of an AgentBackend of the given dialect. Only kagent-v1 sends agent.namespace, in the request
// path: on any other dialect a limit on the namespace would promise a control that the dialect does not give, so the field is
// refused there. A value that allows nothing is refused on every dialect, and the entries of namespaces are checked either way,
// so the problems are those of the CRD's two rules, one on the spec and one on the field.
func (p *problems) agentNamespaces(d Dialect, a *AgentNamespaces) {
	if d != DialectKagentV1 {
		p.add("spec.agents", "is supported only on the kagent-v1 dialect, the only one that sends agent.namespace")
	}
	if !a.SameNamespace && len(a.Namespaces) == 0 {
		p.add("spec.agents", "allows no agent namespace: set sameNamespace to true or list at least one namespace in namespaces")
	}
	p.namespaces("spec.agents.namespaces", a.Namespaces)
}

func (p *problems) meta(m metav1.ObjectMeta) {
	p.name("metadata.name", m.Name)
	p.namespace("metadata.namespace", m.Namespace)
}

func (p *problems) secretRef(path string, r *SecretKeyRef) {
	if r == nil {
		return
	}
	p.name(path+".name", r.Name)
	if r.Key != "" && len(validation.IsConfigMapKey(r.Key)) > 0 {
		p.add(path+".key", "invalid key %q: must consist of alphanumeric characters, '-', '_' or '.'", r.Key)
	}
}

func (p *problems) objectRef(path string, r *ObjectRef) {
	p.name(path+".name", r.Name)
	if r.Namespace != "" {
		p.namespace(path+".namespace", r.Namespace)
	}
}

// backendURL checks the url of an AgentBackend.
func (p *problems) backendURL(raw string) {
	if raw == "" {
		p.add("spec.url", "required")
		return
	}
	if len(raw) > maxURLLen {
		// Not parsed, and no verdict below is given: each shows the host, which is as long as the URL may be.
		p.maxBytes("spec.url", raw, maxURLLen)
		return
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		p.add("spec.url", "must be an http or https URL with a host")
	case u.User != nil:
		// net/http would turn userinfo into Basic auth, bypassing the Binding identity.
		p.add("spec.url", "must not contain credentials; identity comes from the Binding (D14)")
	case (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		// The message may reach a log or a status that more people read than the object, so it shows what is needed to fix
		// the verdict, the scheme and the host, and no more: not a password, a query or a fragment, which a token rides in,
		// and not a path or an opaque part, which may hold one too. The verdict does not depend on what is left out.
		shown := (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
		p.add("spec.url", "invalid URL %q: must be an http or https URL with a host", shown)
	case strings.ContainsAny(raw, "?#"):
		// Both dialects refuse a query or fragment when they build the endpoint, and the generic one would send a card request
		// to a URL that the query breaks. Any "?" or "#" counts, empty or not, so the rule has a twin in the schema that
		// needs no parse. The message shows neither: a token rides there.
		p.add("spec.url", "must not have a query or fragment")
	}
}

// Validate reports every per-object rule the object breaks, joined, each naming the field
// path. Call Default first; Validate treats unset defaulted fields as invalid. It does not
// resolve references or check other objects (see WP-21).
func (a *AgentBackend) Validate() error {
	var p problems
	p.meta(a.ObjectMeta)
	s := &a.Spec
	p.oneOf("spec.dialect", string(s.Dialect), string(DialectA2A), string(DialectKagentV1))
	p.backendURL(s.URL)
	if len(s.Headers) > maxHeaders {
		p.add("spec.headers", "has %d items, maximum is %d", len(s.Headers), maxHeaders)
	}
	for i, h := range s.Headers {
		path := fmt.Sprintf("spec.headers[%d]", i)
		p.required(path+".name", h.Name)
		p.maxBytes(path+".name", h.Name, maxHeaderNameLen)
		p.maxBytes(path+".value", h.Value, maxHeaderValueLen)
		if IsReservedHeader(h.Name) {
			p.add(path+".name", "header %q is reserved for the Binding identity (D14)", h.Name)
		}
		if (h.Value == "") == (h.ValueSecretRef == nil) {
			p.add(path, "set exactly one of value and valueSecretRef")
		}
		p.secretRef(path+".valueSecretRef", h.ValueSecretRef)
	}
	p.namespaces("spec.allowedNamespaces", s.AllowedNamespaces)
	if s.Agents != nil {
		p.agentNamespaces(s.Dialect, s.Agents)
	}
	return errors.Join(p...)
}

// Validate reports every per-object rule the object breaks, joined, each naming the field
// path. Call Default first; Validate treats unset defaulted fields as invalid. It does not
// resolve references or check other objects (see WP-21).
func (c *ChatConnection) Validate() error {
	var p problems
	p.meta(c.ObjectMeta)
	s := &c.Spec
	p.oneOf("spec.platform", s.Platform, platforms()...)
	p.name("spec.credentialsSecretRef.name", s.CredentialsSecretRef.Name)
	p.namespaces("spec.allowedNamespaces", s.AllowedNamespaces)
	if s.Slack != nil {
		if s.Platform != PlatformSlack {
			p.add("spec.slack", "is set, but only a slack connection has one")
		}
		if s.Slack.Mode != "" { // unset is Socket Mode (SlackMode)
			p.oneOf("spec.slack.mode", string(s.Slack.Mode), string(SlackModeSocket), string(SlackModeHTTP))
		}
	}
	switch {
	case s.Teams != nil:
		if s.Platform != PlatformTeams {
			p.add("spec.teams", "is set, but only a teams connection has one")
		}
		p.teams(s.Teams, c.Namespace, c.Name)
	case s.Platform == PlatformTeams:
		p.add("spec.teams", "is required on a teams connection: it names the tenant and the app")
	}
	// A webhook block on another platform is checked too, as the slack block is, and as the schema's rules on it run whatever the
	// platform.
	switch {
	case s.Webhook != nil:
		if s.Platform != PlatformWebhook {
			p.add("spec.webhook", "is set, but only a webhook connection has one")
		}
		p.webhook(s.Webhook)
	case s.Platform == PlatformWebhook:
		p.add("spec.webhook", "is required on a webhook connection")
	}
	return errors.Join(p...)
}

// teams checks the settings of a teams connection named namespace/name: the tenant and the app, each a Microsoft Entra ID, the mode,
// and the notification URL, if they are set.
func (p *problems) teams(t *TeamsConnectionSpec, namespace, name string) {
	p.entraGUID("spec.teams.tenantID", "tenant ID", t.TenantID)
	p.entraGUID("spec.teams.appID", "application ID", t.AppID)
	if t.Mode != "" { // unset is http (TeamsMode)
		p.oneOf("spec.teams.mode", string(t.Mode), string(TeamsModeHTTP), string(TeamsModeSocket))
	}
	if t.NotificationURL != "" {
		p.notificationURL(t.NotificationURL, namespace, name)
	}
}

// entraGUID checks a Microsoft Entra ID of a teams connection: a GUID in lowercase hex (entraIDPattern, which the schema copies). It
// is not a secret, so a message shows it, unless it is longer than any GUID.
func (p *problems) entraGUID(path, what, v string) {
	const fix = "must be a GUID in lowercase hex, such as 11111111-2222-3333-4444-555555555555"
	switch {
	case v == "":
		p.add(path, "required")
	case len(v) > entraIDLen:
		p.add(path, "invalid %s: %s", what, fix)
	case !entraIDPattern.MatchString(v):
		p.add(path, "invalid %s %q: %s", what, v, fix)
	}
}

// teamsRoute is the path of a teams connection's route on the broker's chat listener, /chat/teams/<namespace>/<name>: the path that
// spec.teams.notificationURL must have.
func teamsRoute(namespace, name string) string {
	return "/chat/" + PlatformTeams + "/" + namespace + "/" + name
}

// notificationURL checks the notification URL of a teams connection named namespace/name: an https URL with a host, no credentials,
// query or fragment, at most maxURLLen bytes, whose path is the connection's own route (teamsRoute). The path is checked when the
// object has a namespace and a name, which meta requires: without them it has no route, and meta says so. https is the only scheme
// that Microsoft Graph's documentation of a subscription's notificationUrl allows.
func (p *problems) notificationURL(raw, namespace, name string) {
	const path = "spec.teams.notificationURL"
	if len(raw) > maxURLLen {
		p.maxBytes(path, raw, maxURLLen)
		return
	}
	u, err := url.Parse(raw)
	// A message shows the scheme and the host at most: not a path or a query, where a token may ride.
	switch {
	case err != nil:
		p.add(path, "must be an https URL with a host")
	case u.User != nil:
		p.add(path, "must not contain credentials")
	case u.Scheme != "https" || u.Host == "":
		p.add(path, "invalid URL %q: must be an https URL with a host", (&url.URL{Scheme: u.Scheme, Host: u.Host}).String())
	case strings.ContainsAny(raw, "?#"):
		p.add(path, "must not have a query or fragment")
	case namespace != "" && name != "" && u.EscapedPath() != teamsRoute(namespace, name):
		p.add(path, "must have the path %s, the connection's route on the chat listener", teamsRoute(namespace, name))
	}
}

// Validate reports every per-object rule the object breaks, joined, each naming the field
// path. Call Default first; Validate treats unset defaulted fields as invalid. It does not
// resolve references or enforce one Binding per channel (see WP-21).
func (b *Binding) Validate() error {
	var p problems
	p.meta(b.ObjectMeta)
	s := &b.Spec
	p.objectRef("spec.agent.backendRef", &s.Agent.BackendRef)
	p.required("spec.agent.name", s.Agent.Name)
	p.maxBytes("spec.agent.name", s.Agent.Name, maxAgentNameLen)
	p.namespace("spec.agent.namespace", s.Agent.Namespace)
	if s.Identity.UserID == "" && s.Identity.TokenSecretRef == nil {
		p.add("spec.identity", "set userId, tokenSecretRef, or both")
	}
	p.maxBytes("spec.identity.userId", s.Identity.UserID, maxUserIDLen)
	p.secretRef("spec.identity.tokenSecretRef", s.Identity.TokenSecretRef)
	p.objectRef("spec.chat.connectionRef", &s.Chat.ConnectionRef)
	// A Binding whose triggers are all webhookEvent takes a webhook channel and output none, which its connection's platform holds it
	// to when the broker reads the two together (PlatformMismatches); any other takes a chat platform's (Slack's or Microsoft Teams'),
	// and live or final.
	webhook := s.Chat.webhookEventsOnly()
	switch c := s.Chat.Channel; {
	case c == "":
		p.add("spec.chat.channel", "required")
	case webhook:
		p.webhookChannel("spec.chat.channel", c)
	case len(c) > maxChannelIDLen:
		p.maxBytes("spec.chat.channel", c, maxChannelIDLen) // not shown: the channel is in the messages that name a conflict
	case !channelID.MatchString(c):
		p.add("spec.chat.channel", "invalid channel %q: must be a channel ID such as C0123456789 (Slack) or 19:…@thread.tacv2 (Microsoft Teams), not a name", c)
	}
	outputs := []string{string(OutputLive), string(OutputFinal)}
	if webhook {
		outputs = append(outputs, string(OutputNone))
	}
	p.oneOf("spec.chat.output", string(s.Chat.Output), outputs...)
	p.report("spec.chat.report", s.Chat.Report, s.Chat.Output)
	p.oneOf("spec.chat.progress", string(s.Chat.Progress), string(ProgressSteps), string(ProgressStepsAndActivity), string(ProgressActivity))
	p.oneOf("spec.chat.threadReplies", string(s.Chat.ThreadReplies), string(ThreadRepliesAll), string(ThreadRepliesMention))
	p.oneOf("spec.chat.botMentions", string(s.Chat.BotMentions), string(BotMentionsAny), string(BotMentionsNone))
	if a := s.Chat.Acknowledgment; a == nil {
		p.add("spec.chat.acknowledgment", "required after defaulting")
	} else {
		if a.Enabled == nil {
			p.add("spec.chat.acknowledgment.enabled", "required after defaulting")
		}
		if len(a.Emoji) > maxEmojiLen {
			p.maxBytes("spec.chat.acknowledgment.emoji", a.Emoji, maxEmojiLen)
		} else if a.Emoji != "" && !reactionName.MatchString(a.Emoji) {
			p.add("spec.chat.acknowledgment.emoji", "invalid reaction name %q: use lowercase letters, digits, '-', '_' or '+', with '+1' and '-1' allowed", a.Emoji)
		}
	}
	p.triggers("spec.chat.triggers", s.Chat.Triggers)
	p.mentions("spec.chat.mentions", s.Chat.Mentions)
	if n := s.Chat.MentionCap(); n < 1 || n > 10 {
		p.add("spec.chat.maxMentionsPerTurn", "%d is out of range, must be from 1 to 10", n)
	}
	p.interactions("spec.interactions", s.Interactions)
	p.cappedDuration("spec.interactions.timeout", s.Interactions.Timeout, MaxInteractionTimeout)
	p.cappedDuration("spec.session.threadTTL", s.Session.ThreadTTL, MaxThreadTTL)
	return errors.Join(p...)
}

// report checks a Binding's report, if it has one: it is taken only with output none, its connection is a reference, and its channel is a
// Slack channel's ID. Whether the connection is there and is a Slack one is resolution's to say.
func (p *problems) report(path string, r *ChatReport, output OutputMode) {
	if r == nil {
		return
	}
	if output != OutputNone {
		p.add(path, "is taken only with output none, by a Binding whose triggers are all webhookEvent")
	}
	p.objectRef(path+".connectionRef", &r.ConnectionRef)
	switch c := r.Channel; {
	case c == "":
		p.add(path+".channel", "required")
	case len(c) > maxSlackIDLen:
		p.maxBytes(path+".channel", c, maxSlackIDLen)
	case !slackChannelID.MatchString(c):
		p.add(path+".channel", "invalid channel %q: must be a Slack channel ID such as C0123456789, not a name", c)
	}
}

func (p *problems) mentions(path string, mentions []ChatMention) {
	if len(mentions) > maxMentions {
		p.add(path, "has %d items, maximum is %d", len(mentions), maxMentions)
	}
	seen := make(map[string]int, len(mentions))
	for idx, m := range mentions {
		at := fmt.Sprintf("%s[%d]", path, idx)
		switch {
		case m.Name == "":
			p.add(at+".name", "required")
		case broadcastNames[m.Name]:
			p.add(at+".name", "%q is reserved: a broadcast cannot be declared", m.Name)
		case len(m.Name) > maxMentionNameLen:
			p.maxBytes(at+".name", m.Name, maxMentionNameLen)
		case !mentionName.MatchString(m.Name):
			p.add(at+".name", "invalid name %q: use lowercase letters, digits and '-', starting with a letter, at most 63 characters", m.Name)
		}
		if previous, ok := seen[m.Name]; ok && m.Name != "" {
			p.add(at+".name", "duplicate of index %d", previous)
		} else {
			seen[m.Name] = idx
		}
		switch {
		case m.User == "":
			p.add(at+".user", "required")
		case len(m.User) > maxMentionUserLen:
			p.maxBytes(at+".user", m.User, maxMentionUserLen)
		case !mentionUser.MatchString(m.User):
			p.add(at+".user", "invalid user ID %q: must be a user ID such as U0123456789 (Slack) or a Microsoft Entra object ID, a GUID in lowercase hex (Microsoft Teams)", m.User)
		}
	}
}

func (p *problems) interactions(path string, in Interactions) {
	if len(in.ApproverGroups) > 0 && !in.ToolApprovals {
		p.add(path+".approverGroups", "requires spec.interactions.toolApprovals: true")
	}
	if len(in.ApproverGroups) > maxApproverGroups {
		p.add(path+".approverGroups", "has %d items, maximum is %d", len(in.ApproverGroups), maxApproverGroups)
	}
	seen := make(map[string]int, len(in.ApproverGroups))
	for idx, group := range in.ApproverGroups {
		at := fmt.Sprintf("%s.approverGroups[%d]", path, idx)
		switch {
		case group == "":
			p.add(at, "must not be empty")
		case len(group) > maxApproverGroupIDLen:
			p.maxBytes(at, group, maxApproverGroupIDLen)
		case !slackGroupID.MatchString(group):
			p.add(at, "invalid group ID %q: must be a Slack user group ID such as S0123456789", group)
		}
		if previous, ok := seen[group]; ok {
			p.add(at, "duplicate of index %d", previous)
		} else {
			seen[group] = idx
		}
	}
}

// regexBudget is what the regexes of one Binding have used of maxBindingRegexInstructions. A regex that is refused for its
// cost ends the check of the regexes after it: each costs compile time, and a Binding can hold 2156 of them.
type regexBudget struct {
	used    int
	refused bool
}

// regex checks that expr is a non-empty RE2 expression within the length cap and the instruction limits, and returns the
// names of its groups (regexp.Regexp.SubexpNames), or nil if it is not. It is regexp.Compile in its parts, so that the
// program is counted before anything is built from it: a regex over maxRegexInstructions, or one that takes the Binding past
// maxBindingRegexInstructions, is refused and ends the check of the regexes after it (b.refused), which return nil unchecked.
func (p *problems) regex(path, expr string, b *regexBudget) []string {
	if expr == "" {
		p.add(path, "required")
		return nil
	}
	if len(expr) > maxTriggerRegexLen {
		p.add(path, "regular expression is %d bytes, longer than the %d byte limit", len(expr), maxTriggerRegexLen)
		return nil
	}
	if b.refused {
		return nil
	}
	re, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		p.add(path, "invalid regular expression: %v", err)
		return nil
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil {
		p.add(path, "invalid regular expression: %v", err)
		return nil
	}
	n := len(prog.Inst)
	switch {
	case n > maxRegexInstructions:
		b.refused = true
		p.add(path, "regular expression compiles to %d instructions, more than the %d instruction limit; the regular expressions after it are not checked", n, maxRegexInstructions)
		return nil
	case b.used+n > maxBindingRegexInstructions:
		b.refused = true
		p.add(path, "the regular expressions of the Binding compile to %d instructions with this one, more than the %d instruction limit for a Binding; the regular expressions after it are not checked", b.used+n, maxBindingRegexInstructions)
		return nil
	}
	b.used += n
	return re.CapNames()
}

// messageField checks that f names a field of a chat message.
func (p *problems) messageField(path string, f MessageField) {
	if !slices.Contains(MessageFields(), f) {
		names := make([]string, 0, len(MessageFields()))
		for _, n := range MessageFields() {
			names = append(names, string(n))
		}
		p.add(path, "unsupported message field %q, must be one of %s", f, strings.Join(names, ", "))
	}
}

// fieldRegexes checks a match or exclude map: known fields, each with a valid regex.
func (p *problems) fieldRegexes(path string, m map[MessageField]string, b *regexBudget) {
	for _, f := range slices.Sorted(maps.Keys(m)) {
		at := path + "." + string(f)
		p.messageField(at, f)
		p.regex(at, m[f], b)
	}
}

// triggers validates the trigger list: each trigger on its own, then the list for triggers
// that could never be reached.
func (p *problems) triggers(path string, ts []Trigger) {
	if len(ts) > maxTriggers {
		p.add(path, "has %d items, maximum is %d", len(ts), maxTriggers)
	}
	seen := map[string]int{}
	var budget regexBudget
	for i := range ts {
		at := fmt.Sprintf("%s[%d]", path, i)
		t := &ts[i]
		p.trigger(at, t, &budget)
		id := triggerIdentity(t)
		if first, dup := seen[id]; dup {
			p.add(at, "duplicate of %s[%d]", path, first)
		} else {
			seen[id] = i
		}
	}
}

// triggerIdentity is what makes two triggers of a list the same: a trigger with the same type, bot, match, exclude and extract as
// an earlier one matches the same messages, so the later one would never run. Extract counts because an extract that does not
// match means the trigger does not match. The prompt and the limits do not count.
func triggerIdentity(t *Trigger) string {
	var bot string
	if t.From != nil {
		bot = t.From.ID + "/" + string(t.From.Kind)
	}
	return fmt.Sprintf("%q %q %q %q %q", t.Type, bot, t.Match, t.Exclude, t.Extract)
}

// SameTrigger says whether a Binding's triggers refuse b after a as a duplicate of a: the two have the same type, sender, match,
// exclude and extract, so b would never run.
func SameTrigger(a, b *Trigger) bool {
	return triggerIdentity(a) == triggerIdentity(b)
}

func (p *problems) trigger(path string, t *Trigger, b *regexBudget) {
	p.oneOf(path+".type", string(t.Type), string(TriggerMention), string(TriggerBotMessage), string(TriggerPersonMessage), string(TriggerWebhookEvent))
	switch t.Type {
	case TriggerWebhookEvent:
		p.webhookEventTrigger(path, t, b)
	case TriggerMention:
		p.mentionTrigger(path, t)
	case TriggerBotMessage:
		p.botMessageTrigger(path, t, b)
	case TriggerPersonMessage:
		p.personMessageTrigger(path, t, b)
	}
}

// mentionTrigger rejects every field a mention trigger has no use for, so a field set by
// mistake does not silently do nothing.
func (p *problems) mentionTrigger(path string, t *Trigger) {
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"from", t.From != nil}, {"match", len(t.Match) > 0},
		{"exclude", len(t.Exclude) > 0}, {"extract", len(t.Extract) > 0},
		{"thread", t.Thread.isSet()},
		{"promptTemplate", t.PromptTemplate != ""},
		{"limits", !t.Limits.IsZero()},
	} {
		if f.set {
			p.add(path+"."+f.name, "not allowed with type: mention")
		}
	}
}

// personMessageTrigger checks a trigger on a person's top-level message. A person's message has no sender to name, no
// structured part to read a field from and no key to thread by, so the sender, extract and thread fields are refused, and match
// and exclude read only text. It is bounded like a botMessage trigger: limits and a prompt template are required.
func (p *problems) personMessageTrigger(path string, t *Trigger, b *regexBudget) {
	for _, f := range []struct {
		name string
		set  bool
	}{{"from", t.From != nil}, {"extract", len(t.Extract) > 0}, {"thread", t.Thread.isSet()}} {
		if f.set {
			p.add(path+"."+f.name, "not allowed with type: personMessage")
		}
	}
	for _, m := range []struct {
		name    string
		entries map[MessageField]string
	}{{"match", t.Match}, {"exclude", t.Exclude}} {
		p.fieldRegexes(path+"."+m.name, m.entries, b)
		for _, f := range slices.Sorted(maps.Keys(m.entries)) {
			if f != FieldText && slices.Contains(MessageFields(), f) {
				p.add(path+"."+m.name+"."+string(f), "a person's message has only the field %s", FieldText)
			}
		}
	}
	p.limits(path+".limits", t.Limits, personLimitsHint)
	p.promptTemplate(path+".promptTemplate", t.PromptTemplate, nil)
}

func (p *problems) botMessageTrigger(path string, t *Trigger, b *regexBudget) {
	switch {
	case t.From == nil || t.From.ID == "":
		p.add(path+".from.id", "required")
	case len(t.From.ID) > maxSenderIDLen:
		p.maxBytes(path+".from.id", t.From.ID, maxSenderIDLen)
	case !senderID.MatchString(t.From.ID):
		p.add(path+".from.id", "invalid sender ID %q: must be the sender's ID (Slack: a bot ID such as B0123456789; Microsoft Teams: "+
			"the Microsoft Entra application ID of the app that posts, a GUID in lowercase hex), not a name", t.From.ID)
	}
	if t.From != nil {
		if t.From.Kind == "" {
			p.add(path+".from.kind", "required after defaulting")
		} else {
			p.oneOf(path+".from.kind", string(t.From.Kind), string(SenderKindBot))
		}
	}
	p.fieldRegexes(path+".match", t.Match, b)
	p.fieldRegexes(path+".exclude", t.Exclude, b)
	if len(t.Extract) > maxExtract {
		p.add(path+".extract", "has %d entries, maximum is %d", len(t.Extract), maxExtract)
	}
	for i, name := range slices.Sorted(maps.Keys(t.Extract)) {
		if p.longName(path+".extract", i, name) {
			continue
		}
		p.extract(path+".extract."+name, name, t.Extract[name], b)
	}
	p.thread(path+".thread", &t.Thread, t.Extract)
	p.limits(path+".limits", t.Limits, limitsHint)
	p.promptTemplate(path+".promptTemplate", t.PromptTemplate, t.Extract)
}

// promptTemplate checks the required prompt template of a trigger against the values it extracts.
func (p *problems) promptTemplate(path, text string, extract map[string]Extract) {
	if text == "" {
		p.add(path, "required")
	} else if len(text) > maxPromptTemplateLen {
		p.maxBytes(path, text, maxPromptTemplateLen) // refused unparsed
	} else if err := checkPromptTemplate("promptTemplate", text, extract); err != nil {
		p.add(path, "invalid template: %v", err)
	}
}

// longName reports whether the name of an entry of a map is over the cap of an extract name, and if it is, adds a problem
// that does not show it: a path has the name in it, and so would every message below it. It says which entry by its place
// in the sorted names, counted from 0, which the caller passes.
func (p *problems) longName(path string, index int, name string) bool {
	if len(name) <= maxExtractNameLen {
		return false
	}
	p.add(path, "entry %d, in name order, is named with %d bytes, longer than the %d byte limit", index, len(name), maxExtractNameLen)
	return true
}

// extract checks one extract entry: a known field and a regex with a group named like the
// entry, which is where the value comes from.
func (p *problems) extract(path, name string, e Extract, b *regexBudget) {
	validName := extractName.MatchString(name)
	if !validName {
		p.add(path, "invalid extract name %q: must start with a lower-case letter and use only letters, digits and '_', so a template can read .Fields.%s", name, name)
	}
	p.messageField(path+".field", e.Field)
	groups := p.regex(path+".regex", e.Regex, b)
	if groups != nil && validName && !slices.Contains(groups, name) {
		p.add(path+".regex", "must have a named group (?P<%s>...) that supplies the value", name)
	}
}

// limitsHint points a botMessage trigger that lacks limits at the documented example, which sets both, and personLimitsHint a
// personMessage trigger at its own.
const (
	limitsHint       = "see the example in how-to/investigate-alertmanager-alerts (https://agentkourier.dev/how-to/investigate-alertmanager-alerts/)"
	personLimitsHint = "see the example in reference/chat-triggers (https://agentkourier.dev/reference/chat-triggers/#a-persons-message)"
)

// limits checks the limits of a botMessage or personMessage trigger: it must set a rate limit and a daily cap, and a rate limit
// set in part fails on each field it lacks. The window is bounded on both sides: see MinRateWindow and
// MaxLimitWindow. A cap of 0 means none, and it must be written: leaving the cap out is refused. hint says where an example
// that sets both is.
func (p *problems) limits(path string, l TriggerLimits, hint string) {
	if l.RateLimit == nil {
		p.add(path+".rateLimit", "required: set maxRuns, per and maxConcurrent; %s", hint)
	}
	if l.MaxRunsPerDay == nil {
		p.add(path+".maxRunsPerDay", "required: set the cap for a day, or 0 for no cap; %s", hint)
	}
	if r := l.RateLimit; r != nil {
		p.positive(path+".rateLimit.maxRuns", int64(r.MaxRuns))
		p.positive(path+".rateLimit.maxConcurrent", int64(r.MaxConcurrent))
		if d := r.Per.Duration; d < MinRateWindow || d > MaxLimitWindow {
			p.add(path+".rateLimit.per", "%s is out of range, must be between %s and %s", d, MinRateWindow, MaxLimitWindow)
		}
	}
	if n := l.MaxRunsPerDay; n != nil && *n < 0 {
		p.add(path+".maxRunsPerDay", "must not be negative; 0 means no cap")
	}
}

// thread checks the thread rules against the extracted fields they refer to.
func (p *problems) thread(path string, th *TriggerThread, extract map[string]Extract) {
	if th.By == "" {
		if th.Cooldown.Duration != 0 {
			p.add(path+".cooldown", "requires thread.by")
		}
		if th.MaxIdle.Duration != 0 {
			p.add(path+".maxIdle", "requires thread.by")
		}
		if len(th.CloseWhen) > 0 {
			p.add(path+".closeWhen", "requires thread.by")
		}
		return
	}
	p.oneOf(path+".by", string(th.By), string(ThreadByKey))
	if _, ok := extract[extractKey]; th.By == ThreadByKey && !ok {
		p.add(path+".by", "key requires an extract named %q", extractKey)
	}
	if d := th.Cooldown.Duration; d == 0 {
		p.add(path+".cooldown", "required with thread.by")
	} else if d < minThreadCooldown || d > maxThreadCooldown {
		p.add(path+".cooldown", "%s is out of range, must be between %s and %s", d, minThreadCooldown, maxThreadCooldown)
	}
	if d := th.MaxIdle.Duration; d != 0 {
		if floor := 2 * th.Cooldown.Duration; d < floor || d > MaxThreadMaxIdle {
			p.add(path+".maxIdle", "%s is out of range, must be between twice the cooldown (%s) and %s", d, floor, MaxThreadMaxIdle)
		}
	}
	for i, name := range slices.Sorted(maps.Keys(th.CloseWhen)) {
		if p.longName(path+".closeWhen", i, name) {
			continue
		}
		at := path + ".closeWhen." + name
		if _, ok := extract[name]; !ok {
			p.add(at, "not an extracted field")
		}
		p.required(at, th.CloseWhen[name])
		p.maxBytes(at, th.CloseWhen[name], maxCloseWhenValueLen)
	}
}
