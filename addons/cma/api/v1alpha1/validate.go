package v1alpha1

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// The caps of a spec. Each is also a maxItems or maxLength marker on the field it bounds, which TestSchemaCopiesTheGoRules
// holds to these, and a row of docs/reference/limits.md, which TestLimitsPage holds to them.
//
//   - maxDigests 4: a token's rotation holds two digests for a while, the old one and the new one.
//   - maxVaultIDs 16: the cap that CMA_VAULT_IDS has for the add-on's legacy single agent (addons/cma/config). The
//     Managed Agents API documents no limit of its own.
//   - MaxIDLength, below.
//
// The caps of spec.agent:
//
//   - The Agents API's own, as the Anthropic Go SDK (v2.15.0) states them in its doc comments: maxMCPServers 20, with
//     unique names; maxMCPServerName 255 characters; maxToolName 128 characters, an MCP tool's name; maxDomains 64, the
//     domains of a web tool.
//   - The Agents API's own, as the Managed Agents API reference states them (the SDK states none): maxName 256,
//     maxDescription 2048 and maxSystem 100000 characters.
//   - The add-on's, each sized so that one object stays far below what an apiserver stores: MaxModelIDLength, below;
//     maxURL 2048 characters; maxMCPToolConfigs 64 for one mcp_toolset (the API's own cap is 256 tools across every
//     toolset).
//   - Those that the other rules make: maxTools 21, one agent_toolset_20260401 and one mcp_toolset for each of
//     maxMCPServers servers; maxAgentToolConfigs 8, one for each of agentToolNames, which the schema holds by naming
//     them and keeping the configs' names unique; maxDomainLength 253, the most a DNS name has.
const (
	maxDigests  = 4
	maxVaultIDs = 16

	maxName             = 256
	maxDescription      = 2048
	maxSystem           = 100000
	maxMCPServers       = 20
	maxMCPServerName    = 255
	maxURL              = 2048
	maxTools            = 21
	maxAgentToolConfigs = 8
	maxMCPToolConfigs   = 64
	maxToolName         = 128
	maxDomains          = 64
	maxDomainLength     = 253
)

// The types of an entry of spec.agent.tools: the Agents API's built-in toolset, and the tools of one MCP server.
const (
	AgentToolsetType = "agent_toolset_20260401"
	MCPToolsetType   = "mcp_toolset"
)

// agentToolNames are the tools of AgentToolsetType, which its configs may name; webToolNames are those of them that
// take allowedDomains or blockedDomains.
var (
	agentToolNames = []string{"bash", "edit", "read", "write", "glob", "grep", "web_fetch", "web_search"}
	webToolNames   = []string{"web_fetch", "web_search"}
)

// MaxIDLength is the most bytes of an agent, environment or vault ID, 128: the IDs in the Anthropic Go SDK's tests are
// 30 bytes or fewer, and the SDK states no length. The cap keeps one team's object from holding megabytes that every
// replica keeps in memory. The IDs are ASCII, so the schema's count of characters is the same number. It is exported
// for the operator's allowlist (package config), which holds its IDs to the same cap so that it cannot name an ID no
// ClaudeManagedAgent may carry.
const MaxIDLength = 128

// AgentIDPattern, EnvironmentIDPattern and VaultIDPattern are the literals of agentIDPattern, environmentIDPattern and
// vaultIDPattern below, exported for the operator's allowlist (package config), which holds its IDs to the same shapes.
// The chart's values schema copies them for the allowlist, and package config's tests hold the copies equal.
const (
	AgentIDPattern       = `^agent_[A-Za-z0-9]+$`
	EnvironmentIDPattern = `^env_[A-Za-z0-9]+$`
	VaultIDPattern       = `^vlt_[A-Za-z0-9]+$`
)

// MaxObjectNameLength and ObjectNamePattern are the cap and shape of the name of the object that spec.agentRef or
// spec.environmentRef names, and MaxNamespaceLength and NamespacePattern those of spec.environmentRef.namespace: a
// Kubernetes object's name, a DNS subdomain, and a namespace's, a DNS label, as k8s.io/apimachinery's
// IsDNS1123Subdomain and IsDNS1123Label check them. They are exported so that the operator's allowlist (package config)
// can hold any object it names to the same shapes, and name none that no reference may carry.
const (
	MaxObjectNameLength = 253
	ObjectNamePattern   = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	MaxNamespaceLength  = 63
	NamespacePattern    = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
)

// MaxModelIDLength is the most characters of spec.agent.model.id, 128, as an ID: the Anthropic Go SDK states no cap.
// ModelIDPattern is the literal of modelIDPattern below, the shape of the Agents API's model IDs, such as
// claude-opus-5-5. Both are exported for the operator's allowlist (package config), which holds the models it lets a
// namespace use to the same cap and shape, so that it cannot name a model no ClaudeManagedAgent may carry.
const (
	MaxModelIDLength = 128
	ModelIDPattern   = `^[a-z0-9][a-z0-9.-]*$`
)

// The shapes of the IDs and digests; each literal equals the Pattern marker of its field. The ID prefixes are those of
// the Managed Agents API, as the Anthropic Go SDK (github.com/anthropics/anthropic-sdk-go/v2 v2.15.0) shows them: its
// test of session creation names the agent agent_011CZkYpogX7uDKUyvBTophP and the environment
// env_011CZkZ9X2dpNyB7HsEFoRfW (betasession_test.go), betaenvironment.go documents an environment identifier as env_...,
// and its vault tests name vlt_011CZkZDLs7fYzm1hXNPeRjv (betavaultcredential_test.go), the shape the add-on's
// CMA_VAULT_IDS check already reads. Whether the agent, environment or vault exists is the API's to say when a session
// is created. A digest is sha256: and the hex SHA-256 of a caller's token.
var (
	agentIDPattern       = regexp.MustCompile(AgentIDPattern)
	environmentIDPattern = regexp.MustCompile(EnvironmentIDPattern)
	vaultIDPattern       = regexp.MustCompile(VaultIDPattern)
	digestPattern        = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// The shapes of a reference's fields; each literal equals the Pattern marker of its field. spec.environmentRef.namespace
// may be left out, so its field's pattern also takes the empty string, which reads as left out, as the patterns of
// spec.agent's fields below do.
var (
	objectNamePattern        = regexp.MustCompile(ObjectNamePattern)
	namespacePattern         = regexp.MustCompile(NamespacePattern)
	optionalNamespacePattern = regexp.MustCompile(`^(` + strings.TrimSuffix(strings.TrimPrefix(NamespacePattern, "^"), "$") + `)?$`)
)

// What a reference's name and namespace must be, in a problem.
const (
	objectNameShape = "lower-case letters, digits, '-' or '.', starting and ending with a letter or digit"
	namespaceShape  = "lower-case letters, digits or '-', starting and ending with a letter or digit"
)

// The shapes of spec.agent's fields; each literal equals the Pattern marker of its field. Where a field has a few
// values, the pattern lists them, and one that may be left out also takes the empty string, which reads as left out. A
// name is one or more characters on one line. A model ID is ModelIDPattern. An MCP server's URL is https:// and then a
// host, which may carry a port, with no user information, which would be a credential in the resource, and no white
// space. A domain is a lower-case DNS name, the shape that k8s.io/apimachinery's IsDNS1123Subdomain checks.
var (
	namePattern       = regexp.MustCompile(`^.+$`)
	modelIDPattern    = regexp.MustCompile(ModelIDPattern)
	effortPattern     = regexp.MustCompile(`^(low|medium|high|xhigh|max)?$`)
	speedPattern      = regexp.MustCompile(`^(standard|fast)?$`)
	serverTypePattern = regexp.MustCompile(`^(url)?$`)
	urlPattern        = regexp.MustCompile(`^https://[^\s/?#@]+([/?#]\S*)?$`)
	toolTypePattern   = regexp.MustCompile(`^(agent_toolset_20260401|mcp_toolset)$`)
	policyPattern     = regexp.MustCompile(`^(always_allow|always_ask|auto)$`)
	domainPattern     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)
)

// The bounds of spec.turnLimits, the add-on's own: the Anthropic Go SDK (v2.16.0) states no bound on a session's budget.
// minListCostCents and maxListCostCents are 0.01 and 1000 US dollars in cents, the unit of a Managed Agents budget (the
// SDK's BetaMonetaryAmount); maxListCostCents keeps one mistyped value from reaching far past what a turn costs. A
// timeout of a minute or more leaves room for a model's silence between events; a day is the most a turn may run.
const (
	minListCostCents = 1
	maxListCostCents = 100000
	minTurnTimeout   = time.Minute
	maxTurnTimeout   = 24 * time.Hour
)

// The shapes of spec.turnLimits; each literal equals the Pattern marker of its field. A list cost is US dollars with at
// most two decimal places and no leading zero, so that it reads as an exact number of cents; at most 7 characters. A
// timeout is the shape the root module's durations take, which metav1.Duration writes.
var (
	listCostPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})(\.[0-9]{1,2})?$`)
	durationPattern = regexp.MustCompile(`^([-+]?0|[-+]?([0-9]*\.?[0-9]*(ns|us|µs|μs|ms|s|m|h))+)$`)
)

// maxListCostLength is the most characters of spec.turnLimits.maxListCost that listCostPattern takes: 9999.99.
const maxListCostLength = 7

// maxDurationLength is the most characters of spec.turnLimits.timeout, as the root module's durations have.
const maxDurationLength = 64

// MaxListCostCents is MaxListCost in US cents, and whether it is set and of the shape the spec takes. It does not check
// the bounds: Validate does.
func (l *TurnLimits) MaxListCostCents() (int64, bool) {
	if l == nil || !listCostPattern.MatchString(l.MaxListCost) {
		return 0, false
	}
	dollars, frac, _ := strings.Cut(l.MaxListCost, ".")
	whole, err := strconv.ParseInt(dollars, 10, 64)
	if err != nil {
		return 0, false
	}
	cents := whole * 100
	if frac != "" {
		n, err := strconv.ParseInt(frac, 10, 64)
		if err != nil {
			return 0, false
		}
		if len(frac) == 1 {
			n *= 10
		}
		cents += n
	}
	return cents, true
}

// TimeoutDuration is Timeout, or 0 when it is left out.
func (l *TurnLimits) TimeoutDuration() time.Duration {
	if l == nil || l.Timeout == nil {
		return 0
	}
	return l.Timeout.Duration
}

// problems collects validation failures, each prefixed with the path of the field. A problem is fixed text that
// names the field and what is wrong with it, and never quotes a value: a problem is meant for the object's status,
// which more people may read than wrote the object, and a value there could be a token pasted where its digest goes.
type problems []error

func (p *problems) add(path, format string, args ...any) {
	*p = append(*p, fmt.Errorf("%s: %s", path, fmt.Sprintf(format, args...)))
}

func (p *problems) meta(m metav1.ObjectMeta) {
	switch {
	case m.Name == "":
		p.add("metadata.name", "required")
	case len(validation.IsDNS1123Subdomain(m.Name)) > 0:
		p.add("metadata.name", "must be at most 253 lower-case letters, digits, '-' or '.', starting and ending with a letter or digit")
	}
	switch {
	case m.Namespace == "":
		p.add("metadata.namespace", "required")
	case len(validation.IsDNS1123Label(m.Namespace)) > 0:
		p.add("metadata.namespace", "must be at most 63 lower-case letters, digits or '-', starting and ending with a letter or digit")
	}
}

// id checks a required ID: prefix and then letters and digits, at most MaxIDLength bytes.
func (p *problems) id(path, v string, shape *regexp.Regexp, prefix string) {
	switch {
	case v == "":
		p.add(path, "required")
	case len(v) > MaxIDLength:
		p.add(path, "is longer than %d characters", MaxIDLength)
	case !shape.MatchString(v):
		p.add(path, "must be %s and then letters and digits", prefix)
	}
}

// list checks a list of at least minItems and at most maxItems entries, each at most maxLen bytes (0: no cap but the
// shape's) and of the shape described by what, with no repeat. A list over the cap is reported once and its entries
// not checked, so that a list of a million bad entries is one problem and not a million. A bad entry is not also
// reported as a repeat.
func (p *problems) list(path string, l []string, minItems, maxItems, maxLen int, shape *regexp.Regexp, what string) {
	switch {
	case len(l) < minItems:
		p.add(path, "required: %d to %d entries", minItems, maxItems)
		return
	case len(l) > maxItems:
		p.add(path, "lists more than %d", maxItems)
		return
	}
	seen := make(map[string]int, len(l))
	for i, v := range l {
		entry := fmt.Sprintf("%s[%d]", path, i)
		first, repeated := seen[v]
		switch {
		case maxLen > 0 && len(v) > maxLen:
			p.add(entry, "is longer than %d characters", maxLen)
		case !shape.MatchString(v):
			p.add(entry, "must be %s", what)
		case repeated:
			p.add(entry, "repeats %s[%d]", path, first)
		default:
			seen[v] = i
		}
	}
}

// text checks a string of at most maxLen characters (runes, as the schema counts them; 0: no cap but the shape's) and,
// when shape is not nil, of that shape, described by what. A required one must not be empty.
func (p *problems) text(path, v string, required bool, maxLen int, shape *regexp.Regexp, what string) {
	switch {
	case v == "" && required:
		p.add(path, "required")
	case maxLen > 0 && utf8.RuneCountInString(v) > maxLen:
		p.add(path, "is longer than %d characters", maxLen)
	case shape != nil && !shape.MatchString(v):
		p.add(path, "must be %s", what)
	}
}

// policy checks a permission policy, which may be left out.
func (p *problems) policy(path string, pp *PermissionPolicy) {
	if pp != nil {
		p.text(path+".type", pp.Type, true, 0, policyPattern, "always_allow, always_ask or auto")
	}
}

// agent checks spec.agent at path, as the CRD's schema and CEL rules do. A list over its cap is reported once and its
// entries not checked, and the rules across lists (the servers that the mcp_toolset tools name) are checked only when
// both lists are within their caps.
func (p *problems) agent(path string, d *AgentDefinition) {
	p.text(path+".name", d.Name, false, maxName, nil, "")
	p.text(path+".description", d.Description, false, maxDescription, nil, "")
	p.text(path+".system", d.System, false, maxSystem, nil, "")
	if d.Model == nil {
		p.add(path+".model", "required")
	} else {
		p.text(path+".model.id", d.Model.ID, true, MaxModelIDLength, modelIDPattern,
			"lower-case letters, digits, '.' or '-', starting with a letter or digit")
		p.text(path+".model.effort", d.Model.Effort, false, 0, effortPattern, "low, medium, high, xhigh or max")
		p.text(path+".model.speed", d.Model.Speed, false, 0, speedPattern, "standard or fast")
	}
	serversOK := p.servers(path+".mcpServers", d.MCPServers)
	toolsOK := p.tools(path+".tools", d.Tools)
	if !serversOK || !toolsOK {
		return
	}
	declared := make(map[string]bool, len(d.MCPServers))
	for _, s := range d.MCPServers {
		declared[s.Name] = true
	}
	named := map[string]int{}
	for i, t := range d.Tools {
		if t.Type != MCPToolsetType {
			continue
		}
		named[t.MCPServerName]++
		if !declared[t.MCPServerName] {
			p.add(path, "tools[%d] is an mcp_toolset tool that names no server of mcpServers", i)
		}
	}
	for i, s := range d.MCPServers {
		if named[s.Name] != 1 {
			p.add(path, "mcpServers[%d] is named by %d mcp_toolset tools, and must be by exactly one", i, named[s.Name])
		}
	}
}

// servers checks spec.agent.mcpServers, and reports whether it is within its cap.
func (p *problems) servers(path string, l []MCPServer) bool {
	if len(l) > maxMCPServers {
		p.add(path, "lists more than %d", maxMCPServers)
		return false
	}
	seen := make(map[string]int, len(l))
	for i, s := range l {
		entry := fmt.Sprintf("%s[%d]", path, i)
		p.text(entry+".type", s.Type, false, 0, serverTypePattern, "url")
		p.text(entry+".name", s.Name, true, maxMCPServerName, namePattern, "one or more characters on one line")
		p.text(entry+".url", s.URL, true, maxURL, urlPattern, "https:// and then a host, with no user information and no white space")
		if first, repeated := seen[s.Name]; repeated {
			p.add(entry, "repeats the name of %s[%d]", path, first)
		} else {
			seen[s.Name] = i
		}
	}
	return true
}

// tools checks spec.agent.tools, and reports whether it is within its cap.
func (p *problems) tools(path string, l []AgentTool) bool {
	if len(l) > maxTools {
		p.add(path, "lists more than %d", maxTools)
		return false
	}
	toolsets := 0
	for i, t := range l {
		entry := fmt.Sprintf("%s[%d]", path, i)
		p.text(entry+".type", t.Type, true, 0, toolTypePattern, AgentToolsetType+" or "+MCPToolsetType)
		p.text(entry+".mcpServerName", t.MCPServerName, false, maxMCPServerName, nil, "")
		if (t.Type == MCPToolsetType) != (t.MCPServerName != "") {
			p.add(entry, "mcpServerName is required with type mcp_toolset and not allowed with any other type")
		}
		if t.DefaultConfig != nil {
			p.policy(entry+".defaultConfig.permissionPolicy", t.DefaultConfig.PermissionPolicy)
		}
		p.configs(entry, t)
		if t.Type == AgentToolsetType {
			toolsets++
		}
	}
	if toolsets > 1 {
		p.add(path, "has %d tools of type agent_toolset_20260401, and may have at most one", toolsets)
	}
	return true
}

// configs checks the configs of the tool at path.
func (p *problems) configs(path string, t AgentTool) {
	list := path + ".configs"
	if len(t.Configs) > maxMCPToolConfigs {
		p.add(list, "lists more than %d", maxMCPToolConfigs)
		return
	}
	seen := make(map[string]int, len(t.Configs))
	for j, c := range t.Configs {
		entry := fmt.Sprintf("%s[%d]", list, j)
		p.text(entry+".name", c.Name, true, maxToolName, namePattern, "one or more characters on one line")
		if first, repeated := seen[c.Name]; repeated {
			p.add(entry, "repeats the name of %s[%d]", list, first)
		} else {
			seen[c.Name] = j
		}
		p.policy(entry+".permissionPolicy", c.PermissionPolicy)
		const domain = "a lower-case DNS name"
		if c.AllowedDomains != nil {
			p.list(entry+".allowedDomains", c.AllowedDomains, 1, maxDomains, maxDomainLength, domainPattern, domain)
		}
		if c.BlockedDomains != nil {
			p.list(entry+".blockedDomains", c.BlockedDomains, 1, maxDomains, maxDomainLength, domainPattern, domain)
		}
		if c.AllowedDomains != nil && c.BlockedDomains != nil {
			p.add(entry, "set at most one of allowedDomains and blockedDomains")
		}
		if t.Type == AgentToolsetType && !slices.Contains(agentToolNames, c.Name) {
			p.add(path, "configs[%d] must name bash, edit, read, write, glob, grep, web_fetch or web_search", j)
		}
		webTool := t.Type == AgentToolsetType && slices.Contains(webToolNames, c.Name)
		if (c.AllowedDomains != nil || c.BlockedDomains != nil) && !webTool {
			p.add(path, "configs[%d]: allowedDomains and blockedDomains are allowed only on the web_fetch and web_search configs of an agent_toolset_20260401 tool", j)
		}
	}
}

// turnLimits checks spec.turnLimits at path, as the CRD's schema and CEL rules do. An empty maxListCost is left out.
func (p *problems) turnLimits(path string, l *TurnLimits) {
	if l == nil {
		return
	}
	if l.MaxListCost != "" {
		cents, ok := l.MaxListCostCents()
		switch {
		case !ok:
			p.add(path+".maxListCost", "must be US dollars with at most two decimal places, such as 20 or 0.50")
		case cents < minListCostCents || cents > maxListCostCents:
			p.add(path+".maxListCost", "must be between 0.01 and 1000")
		}
	}
	if l.Timeout != nil && (l.Timeout.Duration < minTurnTimeout || l.Timeout.Duration > maxTurnTimeout) {
		p.add(path+".timeout", "must be between 1m and 24h")
	}
}

// Validate reports every rule of a single object that the agent breaks, joined, each naming the field path and never
// a value. Call Default first. It does not read the allowlist or other objects.
func (a *ClaudeManagedAgent) Validate() error {
	var p problems
	p.meta(a.ObjectMeta)
	s := &a.Spec
	agents := 0
	for _, set := range []bool{s.AgentID != "", s.Agent != nil, s.AgentRef != nil} {
		if set {
			agents++
		}
	}
	if agents != 1 {
		p.add("spec.agentId", "set exactly one of agentId, agent and agentRef")
	}
	if s.AgentID != "" {
		p.id("spec.agentId", s.AgentID, agentIDPattern, "agent_")
	}
	if s.Agent != nil {
		p.agent("spec.agent", s.Agent)
	}
	if r := s.AgentRef; r != nil {
		p.text("spec.agentRef.name", r.Name, true, MaxObjectNameLength, objectNamePattern, objectNameShape)
	}
	if (s.EnvironmentID != "") == (s.EnvironmentRef != nil) {
		p.add("spec.environmentId", "set exactly one of environmentId and environmentRef")
	}
	if s.EnvironmentID != "" {
		p.id("spec.environmentId", s.EnvironmentID, environmentIDPattern, "env_")
	}
	if r := s.EnvironmentRef; r != nil {
		p.text("spec.environmentRef.name", r.Name, true, MaxObjectNameLength, objectNamePattern, objectNameShape)
		p.text("spec.environmentRef.namespace", r.Namespace, false, MaxNamespaceLength, optionalNamespacePattern, namespaceShape)
	}
	p.list("spec.vaultIds", s.VaultIDs, 0, maxVaultIDs, MaxIDLength, vaultIDPattern, "vlt_ and then letters and digits")
	p.list("spec.callerTokenDigests", s.CallerTokenDigests, 1, maxDigests, 0, digestPattern, "sha256: and then 64 lower-case hex digits")
	p.turnLimits("spec.turnLimits", s.TurnLimits)
	return errors.Join(p...)
}
