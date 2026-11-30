package v1alpha1

import (
	"errors"
	"fmt"
	"regexp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// The caps of a spec. Each is also a maxItems or maxLength marker on the field it bounds, which TestSchemaCopiesTheGoRules
// holds to these, and a row of docs/reference/limits.md, which TestLimitsPage holds to them.
//
//   - maxDigests 4: a token's rotation holds two digests for a while, the old one and the new one.
//   - maxVaultIDs 16: the cap that CMA_VAULT_IDS has for the add-on's legacy single agent (addons/cma/config). The
//     Managed Agents API documents no limit of its own.
//   - maxIDLen 128 bytes, for an agent, environment or vault ID: the IDs in the Anthropic Go SDK's tests are 30 bytes
//     or fewer, and the SDK states no length. The cap keeps one team's object from holding megabytes that every replica
//     keeps in memory. The IDs are ASCII, so the schema's count of characters is the same number.
const (
	maxDigests  = 4
	maxVaultIDs = 16
	maxIDLen    = MaxIDLength
)

// MaxIDLength is maxIDLen, exported for the operator's allowlist (package config), which holds its IDs to the same cap
// so that it cannot name an ID no ClaudeManagedAgent may carry.
const MaxIDLength = 128

// AgentIDPattern, EnvironmentIDPattern and VaultIDPattern are the literals of agentIDPattern, environmentIDPattern and
// vaultIDPattern below, exported for the operator's allowlist (package config), which holds its IDs to the same shapes.
// The chart's values schema copies them for the allowlist, and package config's tests hold the copies equal.
const (
	AgentIDPattern       = `^agent_[A-Za-z0-9]+$`
	EnvironmentIDPattern = `^env_[A-Za-z0-9]+$`
	VaultIDPattern       = `^vlt_[A-Za-z0-9]+$`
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

// id checks a required ID: prefix and then letters and digits, at most maxIDLen bytes.
func (p *problems) id(path, v string, shape *regexp.Regexp, prefix string) {
	switch {
	case v == "":
		p.add(path, "required")
	case len(v) > maxIDLen:
		p.add(path, "is longer than %d characters", maxIDLen)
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

// Validate reports every rule of a single object that the agent breaks, joined, each naming the field path and never
// a value. Call Default first. It does not read the allowlist or other objects.
func (a *ClaudeManagedAgent) Validate() error {
	var p problems
	p.meta(a.ObjectMeta)
	s := &a.Spec
	p.id("spec.agentId", s.AgentID, agentIDPattern, "agent_")
	p.id("spec.environmentId", s.EnvironmentID, environmentIDPattern, "env_")
	p.list("spec.vaultIds", s.VaultIDs, 0, maxVaultIDs, maxIDLen, vaultIDPattern, "vlt_ and then letters and digits")
	p.list("spec.callerTokenDigests", s.CallerTokenDigests, 1, maxDigests, 0, digestPattern, "sha256: and then 64 lower-case hex digits")
	return errors.Join(p...)
}
