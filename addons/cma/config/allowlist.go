package config

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
)

// The allowlist's limits. A file past one is refused: at start the adapter does not start, and on a reload it keeps the
// last good allowlist.
const (
	// maxAllowlistNamespaces is the most namespaces the allowlist may name: as many as CMA_MAX_AGENTS may be set to, so
	// that the allowlist never bounds the agents served more tightly than that setting can.
	maxAllowlistNamespaces = 500
	// maxAllowlistIDs is the most IDs of one kind (agent, environment or vault) that one namespace may name.
	maxAllowlistIDs = 64
	// maxAllowlistBytes is the largest allowlist file read, 1 MiB, which is also the most a ConfigMap may hold
	// (Kubernetes's documentation).
	maxAllowlistBytes = 1 << 20
	// maxAllowlistModels is the most model IDs one namespace's agentDefinitions, or its agentReferences, may name; each must
	// name at least one.
	maxAllowlistModels = 64
	// maxAllowlistMCPHosts is the most MCP server hosts one namespace's agentDefinitions, or its agentReferences, may name.
	maxAllowlistMCPHosts = 64
	// maxHostLength is the most characters of a DNS name (RFC 1035), and so of an MCP server host.
	maxHostLength = 253
	// maxAllowlistEnvironmentRefs is the most Environments that one namespace's environmentRefs may name, each in another
	// namespace.
	maxAllowlistEnvironmentRefs = 64
)

// hostPattern is the shape of an MCP server host: a lower-case DNS name, labels of 1 to 63 letters, digits and '-' that
// start and end with a letter or digit, joined by dots. It has no scheme, port, path, trailing dot or wildcard.
const hostPattern = `^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`

// AllowlistReloadInterval is how often Watch re-reads the allowlist file, as the kit re-reads the token file.
const AllowlistReloadInterval = 5 * time.Second

// The keys of a namespace's entry in the allowlist file, of its agentDefinitions and agentReferences, and of an entry of its
// environmentRefs.
const (
	agentIDsKey           = "agentIds"
	environmentIDsKey     = "environmentIds"
	vaultIDsKey           = "vaultIds"
	agentDefinitionsKey   = "agentDefinitions"
	agentReferencesKey    = "agentReferences"
	environmentRefsKey    = "environmentRefs"
	ownEnvironmentRefsKey = "ownEnvironmentRefs"
	modelsKey             = "models"
	mcpServerHostsKey     = "mcpServerHosts"
	refNamespaceKey       = "namespace"
	refNameKey            = "name"
)

// entryKeys are the keys a namespace's entry may have.
var entryKeys = []string{agentIDsKey, environmentIDsKey, vaultIDsKey, agentDefinitionsKey, agentReferencesKey, environmentRefsKey,
	ownEnvironmentRefsKey}

// entryKeysText names entryKeys in a refusal.
const entryKeysText = "agentIds, environmentIds, vaultIds, agentDefinitions, agentReferences, environmentRefs and ownEnvironmentRefs"

// listShape is what one list of a namespace's entry may hold: how many entries, and what each must be. Each entry has
// the shape and the most characters that a ClaudeManagedAgent's field of that kind may have (package v1alpha1; for a
// host, a DNS name), so that the allowlist cannot name what no ClaudeManagedAgent may, which would load and then allow
// nothing.
type listShape struct {
	most      int    // entries
	noun      string // what the entries are, in the plural, in a refusal: "names <n> <noun>"
	pattern   *regexp.Regexp
	maxLength int
	what      string // an entry's kind and shape, in a refusal: "is not <what>"
}

// idShapes are the shapes of the lists of IDs under each key.
var idShapes = map[string]listShape{
	agentIDsKey: {maxAllowlistIDs, "IDs", regexp.MustCompile(v1alpha1.AgentIDPattern), v1alpha1.MaxIDLength,
		"an agent ID: agent_ and then letters and digits"},
	environmentIDsKey: {maxAllowlistIDs, "IDs", regexp.MustCompile(v1alpha1.EnvironmentIDPattern), v1alpha1.MaxIDLength,
		"an environment ID: env_ and then letters and digits"},
	vaultIDsKey: {maxAllowlistIDs, "IDs", vaultIDPattern, v1alpha1.MaxIDLength,
		"a vault ID: vlt_ and then letters and digits"},
}

// The shapes of the two lists of agentDefinitions, and of agentReferences.
var (
	modelsShape = listShape{maxAllowlistModels, "model IDs", regexp.MustCompile(v1alpha1.ModelIDPattern), v1alpha1.MaxModelIDLength,
		"a model ID: lower-case letters, digits, '.' and '-', starting with a letter or digit"}
	mcpHostsShape = listShape{maxAllowlistMCPHosts, "hosts", regexp.MustCompile(hostPattern), maxHostLength,
		"a host name: a lower-case DNS name, with no scheme, port, path or wildcard"}
)

// objectNameRE is the shape of the name of an environmentRefs entry, the one that a ClaudeManagedAgent's environmentRef may
// have: a Kubernetes object's name, of at most v1alpha1.MaxObjectNameLength characters.
var objectNameRE = regexp.MustCompile(v1alpha1.ObjectNamePattern)

// objectRef names a Kubernetes object by its namespace and name.
type objectRef struct{ namespace, name string }

// compareRefs orders references by namespace and then name.
func compareRefs(a, b objectRef) int {
	return cmp.Or(strings.Compare(a.namespace, b.namespace), strings.Compare(a.name, b.name))
}

// Namespace is what the ClaudeManagedAgents of one namespace may name: the CMA agents, environments and vaults the
// operator allows it; whether they may define an agent, and whether they may reference one, each with which models and
// which MCP server hosts; the Environments, each in another namespace, that environmentRefs names; and whether they may
// reference those of their own. Each list is sorted, since its order in the file means nothing.
type Namespace struct {
	agents, environments, vaults []string
	// models and mcpHosts are the lists of the entry's agentDefinitions, both empty without it; with it, models never is.
	models, mcpHosts []string
	// refModels and refMCPHosts are the lists of the entry's agentReferences, both empty without it; with it, refModels
	// never is.
	refModels, refMCPHosts []string
	// envRefs are the entry's environmentRefs, sorted by compareRefs.
	envRefs []objectRef
	// ownEnvRefs is the entry's ownEnvironmentRefs, false without it.
	ownEnvRefs bool
}

// equal reports whether n and o allow the same IDs, the same definitions and the same references.
func (n Namespace) equal(o Namespace) bool {
	return slices.Equal(n.agents, o.agents) && slices.Equal(n.environments, o.environments) && slices.Equal(n.vaults, o.vaults) &&
		slices.Equal(n.models, o.models) && slices.Equal(n.mcpHosts, o.mcpHosts) &&
		slices.Equal(n.refModels, o.refModels) && slices.Equal(n.refMCPHosts, o.refMCPHosts) && slices.Equal(n.envRefs, o.envRefs) &&
		n.ownEnvRefs == o.ownEnvRefs
}

// AllowsAgent reports whether the namespace may name the CMA agent id.
func (n Namespace) AllowsAgent(id string) bool { return slices.Contains(n.agents, id) }

// AllowsEnvironment reports whether the namespace may name the environment id.
func (n Namespace) AllowsEnvironment(id string) bool { return slices.Contains(n.environments, id) }

// AllowsVault reports whether the namespace may name the vault id.
func (n Namespace) AllowsVault(id string) bool { return slices.Contains(n.vaults, id) }

// AllowsDefinition reports whether the namespace may define its agents (the entry has agentDefinitions), with a model
// that AllowsModel allows and MCP servers whose hosts AllowsMCPHost allows.
func (n Namespace) AllowsDefinition() bool { return len(n.models) > 0 }

// AllowsModel reports whether an agent the namespace defines may use the model id, exactly as the allowlist names it.
func (n Namespace) AllowsModel(id string) bool { return slices.Contains(n.models, id) }

// AllowsMCPHost reports whether an agent the namespace defines may name an MCP server at host: a host name, as
// url.URL.Hostname returns it, with no port. A DNS name's ASCII letters have no case, so host's are compared in lower
// case; no other character is folded, so that a Unicode look-alike (U+0130 for 'i', U+212A for 'k') never matches.
// Otherwise the match is exact, and a subdomain of a listed host is not allowed.
func (n Namespace) AllowsMCPHost(host string) bool {
	return slices.Contains(n.mcpHosts, asciiLower(host))
}

// AllowsReferences reports whether the namespace may reference its agents (the entry has agentReferences): name, in
// spec.agentRef, an agent that a managed resource holds, whose model AllowsReferenceModel allows and whose MCP servers'
// hosts AllowsReferenceMCPHost allows. Its bounds are apart from agentDefinitions': a namespace may have either, or both.
func (n Namespace) AllowsReferences() bool { return len(n.refModels) > 0 }

// AllowsReferenceModel reports whether an agent the namespace references may use the model id, exactly as the allowlist
// names it.
func (n Namespace) AllowsReferenceModel(id string) bool { return slices.Contains(n.refModels, id) }

// AllowsReferenceMCPHost reports whether an agent the namespace references may name an MCP server at host, matched as
// AllowsMCPHost matches one.
func (n Namespace) AllowsReferenceMCPHost(host string) bool {
	return slices.Contains(n.refMCPHosts, asciiLower(host))
}

// AllowsEnvironmentRef reports whether the entry's environmentRefs lists the Environment name in namespace, exactly: a
// Kubernetes name has no case to fold. It never lists one in the entry's own namespace, which the parser refuses: the
// namespace writes its own Environments' external names, so a grant by name would let it pick the ID.
func (n Namespace) AllowsEnvironmentRef(namespace, name string) bool {
	return slices.Contains(n.envRefs, objectRef{namespace: namespace, name: name})
}

// AllowsOwnEnvironmentRefs reports whether the namespace may reference the Environments of its own namespace (the entry's
// ownEnvironmentRefs is true). It says nothing of which IDs they may carry: the namespace writes their external names, so
// each ID must be one it holds besides.
func (n Namespace) AllowsOwnEnvironmentRefs() bool { return n.ownEnvRefs }

// asciiLower is s with 'A' to 'Z' mapped to 'a' to 'z', and every other character, Unicode letters included, kept.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// Entries is one reading of the allowlist file: the namespaces it names, each with its entry. It does not change; a
// reload makes a new one.
type Entries struct {
	namespaces map[string]Namespace
}

// Namespace returns the entry of the namespace name, and whether the allowlist names it.
func (e Entries) Namespace(name string) (Namespace, bool) {
	n, ok := e.namespaces[name]
	return n, ok
}

// ListsAgent reports whether any namespace's entry lists the CMA agent id: those that do hold it, by the operator's grant.
func (e Entries) ListsAgent(id string) bool {
	return e.any(func(n Namespace) bool { return n.AllowsAgent(id) })
}

// ListsEnvironment reports whether any namespace's entry lists the environment id, as ListsAgent does an agent's.
func (e Entries) ListsEnvironment(id string) bool {
	return e.any(func(n Namespace) bool { return n.AllowsEnvironment(id) })
}

// any reports whether f holds for any namespace's entry.
func (e Entries) any(f func(Namespace) bool) bool {
	for _, n := range e.namespaces {
		if f(n) {
			return true
		}
	}
	return false
}

// Len is how many namespaces the allowlist names.
func (e Entries) Len() int { return len(e.namespaces) }

// equal reports whether e and o allow the same namespaces the same IDs and definitions.
func (e Entries) equal(o Entries) bool {
	return maps.EqualFunc(e.namespaces, o.namespaces, Namespace.equal)
}

// Allowlist is the operator's allowlist, read from the file CMA_ALLOWLIST_FILE names: a JSON object whose keys are
// namespaces and whose values are objects with any of the keys agentIds, environmentIds and vaultIds, each a list of
// IDs, as in {"team-a": {"agentIds": ["agent_…"], "environmentIds": ["env_…"], "vaultIds": ["vlt_…"]}};
// agentDefinitions and agentReferences, each an object of models, a list of model IDs, and mcpServerHosts, a list of host
// names, as in {"agentDefinitions": {"models": ["claude-…"], "mcpServerHosts": ["mcp.example.com"]}}; environmentRefs, a
// list of objects of namespace and name, as in {"environmentRefs": [{"namespace": "platform", "name": "shared"}]}, none in
// the entry's own namespace; and ownEnvironmentRefs, true or false, for the Environments of the entry's own namespace. Any
// other key is refused, as are a namespace or a list's entry named twice. Watch re-reads it.
//
// An error about the file never shows what it holds: a namespace, a key or a list's entry is named by its position in the
// file, counting from 1, and a syntax error by its byte offset, so that a credential pasted into the file stays out of the log.
type Allowlist struct {
	path string

	mu      sync.RWMutex
	entries Entries
	content []byte        // the file as last read, to tell a change from a re-read
	failing string        // the reload error last logged, so a failure is logged once until it changes
	changed chan struct{} // closed, and replaced, when a reload changes what entries allow
}

// LoadAllowlist reads the allowlist in path. It fails when the file cannot be read or is not a valid allowlist.
func LoadAllowlist(path string) (*Allowlist, error) {
	content, entries, err := readAllowlist(path)
	if err != nil {
		return nil, err
	}
	return &Allowlist{path: path, entries: entries, content: content, changed: make(chan struct{})}, nil
}

// Current is the allowlist as last read. To act on each change, call Changed before Current, so that a change between
// the two calls closes the channel already taken rather than going unseen.
func (a *Allowlist) Current() Entries {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.entries
}

// Changed returns a channel that is closed when a reload next changes what the allowlist allows: an edit of spaces, or
// of the order of namespaces or IDs, is no change. Call it before Current, and again, before Current, once it closes.
func (a *Allowlist) Changed() <-chan struct{} {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.changed
}

// Watch re-reads the file every interval until ctx ends. A mounted ConfigMap changes by swapping a symlink, so the file
// is read again rather than watched for events. A read that fails or finds an allowlist that is not valid keeps the last
// good one, and is logged to log once until the failure changes.
func (a *Allowlist) Watch(ctx context.Context, interval time.Duration, log *slog.Logger) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			a.reload(log)
		}
	}
}

func (a *Allowlist) reload(log *slog.Logger) {
	content, entries, err := readAllowlist(a.path)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		if err.Error() != a.failing {
			a.failing = err.Error()
			log.Warn("reload the allowlist; keeping the last good allowlist", "file", a.path, "error", err)
		}
		return
	}
	if a.failing != "" {
		a.failing = ""
		log.Info("the allowlist file is readable again", "file", a.path)
	}
	if bytes.Equal(content, a.content) {
		return
	}
	same := entries.equal(a.entries)
	a.content, a.entries = content, entries
	if same {
		return
	}
	close(a.changed)
	a.changed = make(chan struct{})
	log.Info("reloaded the allowlist", "file", a.path, "namespaces", entries.Len())
}

// readAllowlist reads the file at path, at most maxAllowlistBytes of it, and parses it.
func readAllowlist(path string) ([]byte, Entries, error) {
	f, err := os.Open(path) //nolint:gosec // the path is the operator's CMA_ALLOWLIST_FILE
	if err != nil {
		return nil, Entries{}, fmt.Errorf("read the allowlist: %w", err)
	}
	defer func() { _ = f.Close() }()
	content, err := io.ReadAll(io.LimitReader(f, maxAllowlistBytes+1))
	if err != nil {
		return nil, Entries{}, fmt.Errorf("read the allowlist: %w", err)
	}
	if len(content) > maxAllowlistBytes {
		return nil, Entries{}, errors.New("the allowlist is larger than 1 MiB")
	}
	entries, err := parseAllowlist(content)
	if err != nil {
		return nil, Entries{}, err
	}
	return content, entries, nil
}

// parseAllowlist parses an allowlist file's content. It reads the top object token by token, so that a namespace named
// twice is seen (a map would keep the last) and each namespace has a position to be named by.
func parseAllowlist(content []byte) (Entries, error) {
	if len(bytes.TrimSpace(content)) == 0 {
		return Entries{}, errors.New("the allowlist is empty: write a JSON object of namespaces")
	}
	dec := json.NewDecoder(bytes.NewReader(content))
	tok, err := dec.Token()
	if err != nil {
		return Entries{}, jsonError(err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return Entries{}, errors.New("the allowlist is not a JSON object of namespaces")
	}
	namespaces := map[string]Namespace{}
	position := map[string]int{}
	for i := 1; dec.More(); i++ {
		tok, err := dec.Token()
		if err != nil {
			return Entries{}, jsonError(err)
		}
		name, _ := tok.(string) // a key of an object is always a string
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return Entries{}, jsonError(err)
		}
		switch first, dup := position[name]; {
		case i > maxAllowlistNamespaces:
			return Entries{}, fmt.Errorf("the allowlist names more than %d namespaces", maxAllowlistNamespaces)
		case !namespaceName(name):
			return Entries{}, fmt.Errorf("the allowlist's namespace %d is not a namespace name: lowercase letters, digits and '-', "+
				"at most %d, starting and ending with a letter or digit", i, v1alpha1.MaxNamespaceLength)
		case dup:
			return Entries{}, fmt.Errorf("the allowlist's namespace %d repeats namespace %d", i, first)
		}
		ns, err := parseNamespace(i, name, raw)
		if err != nil {
			return Entries{}, err
		}
		position[name] = i
		namespaces[name] = ns
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return Entries{}, jsonError(err)
	}
	switch _, err := dec.Token(); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return Entries{}, jsonError(err)
	default:
		return Entries{}, errors.New("the allowlist has more after its object")
	}
	return Entries{namespaces: namespaces}, nil
}

// parseNamespace parses the entry, raw, of the allowlist's namespace name at position i. The decoder has checked that raw
// is valid JSON.
func parseNamespace(i int, name string, raw json.RawMessage) (Namespace, error) {
	fields, ok := object(raw)
	if !ok {
		return Namespace{}, fmt.Errorf("the allowlist's namespace %d is not an object of %s", i, entryKeysText)
	}
	// encoding/json matches a struct's keys in any case, so the keys are checked here, exactly.
	for key := range fields {
		if !slices.Contains(entryKeys, key) {
			return Namespace{}, fmt.Errorf("the allowlist's namespace %d has a key other than %s", i, entryKeysText)
		}
	}
	var ns Namespace
	for _, f := range []struct {
		key  string
		into *[]string
	}{
		{agentIDsKey, &ns.agents}, {environmentIDsKey, &ns.environments}, {vaultIDsKey, &ns.vaults},
	} {
		raw, ok := fields[f.key]
		if !ok {
			continue
		}
		ids, err := parseList(f.key, raw, idShapes[f.key])
		if err != nil {
			return Namespace{}, fmt.Errorf("the allowlist's namespace %d: %w", i, err)
		}
		*f.into = ids
	}
	for _, f := range []struct {
		key              string
		models, mcpHosts *[]string
	}{
		{agentDefinitionsKey, &ns.models, &ns.mcpHosts}, {agentReferencesKey, &ns.refModels, &ns.refMCPHosts},
	} {
		raw, ok := fields[f.key]
		if !ok {
			continue
		}
		var err error
		if *f.models, *f.mcpHosts, err = parseDefinitions(f.key, raw); err != nil {
			return Namespace{}, fmt.Errorf("the allowlist's namespace %d: %w", i, err)
		}
	}
	if raw, ok := fields[environmentRefsKey]; ok {
		var err error
		if ns.envRefs, err = parseEnvironmentRefs(name, raw); err != nil {
			return Namespace{}, fmt.Errorf("the allowlist's namespace %d: %w", i, err)
		}
	}
	if raw, ok := fields[ownEnvironmentRefsKey]; ok {
		var own *bool // nil after null, which Unmarshal would read into a bool as false
		if err := json.Unmarshal(raw, &own); err != nil || own == nil {
			return Namespace{}, fmt.Errorf("the allowlist's namespace %d: %s is not true or false", i, ownEnvironmentRefsKey)
		}
		ns.ownEnvRefs = *own
	}
	return ns, nil
}

// parseDefinitions parses a namespace's agentDefinitions or agentReferences, raw, under key: an object of models, 1 to
// maxAllowlistModels model IDs, and mcpServerHosts, at most maxAllowlistMCPHosts host names, which may be absent.
func parseDefinitions(key string, raw json.RawMessage) (models, mcpHosts []string, err error) {
	fields, ok := object(raw)
	if !ok {
		return nil, nil, fmt.Errorf("%s is not an object of models and mcpServerHosts", key)
	}
	for k := range fields {
		if k != modelsKey && k != mcpServerHostsKey {
			return nil, nil, fmt.Errorf("%s has a key other than models and mcpServerHosts", key)
		}
	}
	modelsAt, hostsAt := key+"."+modelsKey, key+"."+mcpServerHostsKey
	if raw, ok := fields[modelsKey]; ok {
		if models, err = parseList(modelsAt, raw, modelsShape); err != nil {
			return nil, nil, err
		}
	}
	if len(models) == 0 {
		return nil, nil, fmt.Errorf("%s is empty: name at least one model ID", modelsAt)
	}
	if raw, ok := fields[mcpServerHostsKey]; ok {
		if mcpHosts, err = parseList(hostsAt, raw, mcpHostsShape); err != nil {
			return nil, nil, err
		}
	}
	return models, mcpHosts, nil
}

// parseEnvironmentRefs parses the environmentRefs, raw, of the allowlist's namespace own: a list of at most
// maxAllowlistEnvironmentRefs objects, each of a namespace, a namespace name other than own, and a name, a Kubernetes
// object's name, and none named twice. A refusal names an entry by its position and never shows it. The list it returns
// is sorted by compareRefs.
func parseEnvironmentRefs(own string, raw json.RawMessage) ([]objectRef, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s is not a list of objects of namespace and name", environmentRefsKey)
	}
	if len(list) > maxAllowlistEnvironmentRefs {
		return nil, fmt.Errorf("%s names %d environments, and a namespace may name at most %d", environmentRefsKey, len(list), maxAllowlistEnvironmentRefs)
	}
	refs := make([]objectRef, 0, len(list))
	seen := make(map[objectRef]int, len(list))
	for i, raw := range list {
		at := fmt.Sprintf("%s entry %d", environmentRefsKey, i+1)
		ref, err := parseEnvironmentRef(at, raw)
		if err != nil {
			return nil, err
		}
		if ref.namespace == own {
			return nil, fmt.Errorf("%s names the namespace's own namespace: set %s to true to let it reference its own Environments", at, ownEnvironmentRefsKey)
		}
		if first, ok := seen[ref]; ok {
			return nil, fmt.Errorf("%s repeats entry %d", at, first)
		}
		seen[ref] = i + 1
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, compareRefs)
	return refs, nil
}

// parseEnvironmentRef parses raw, the environmentRefs entry that at names in a refusal.
func parseEnvironmentRef(at string, raw json.RawMessage) (objectRef, error) {
	fields, ok := object(raw)
	if !ok {
		return objectRef{}, fmt.Errorf("%s is not an object of namespace and name", at)
	}
	for key := range fields {
		if key != refNamespaceKey && key != refNameKey {
			return objectRef{}, fmt.Errorf("%s has a key other than namespace and name", at)
		}
	}
	namespace, err := refField(at, fields, refNamespaceKey)
	if err != nil {
		return objectRef{}, err
	}
	if !namespaceName(namespace) {
		return objectRef{}, fmt.Errorf("%s's namespace is not a namespace name: lowercase letters, digits and '-', at most %d, "+
			"starting and ending with a letter or digit", at, v1alpha1.MaxNamespaceLength)
	}
	name, err := refField(at, fields, refNameKey)
	if err != nil {
		return objectRef{}, err
	}
	switch {
	case len(name) > v1alpha1.MaxObjectNameLength:
		return objectRef{}, fmt.Errorf("%s's name is longer than %d characters", at, v1alpha1.MaxObjectNameLength)
	case !objectNameRE.MatchString(name):
		return objectRef{}, fmt.Errorf("%s's name is not a resource name: lower-case letters, digits, '-' and '.', "+
			"starting and ending with a letter or digit", at)
	}
	return objectRef{namespace: namespace, name: name}, nil
}

// refField is the string under key of fields, the environmentRefs entry that at names; it is refused when it is not a
// string, or is absent, null or empty.
func refField(at string, fields map[string]json.RawMessage, key string) (string, error) {
	var value string
	if raw, ok := fields[key]; ok {
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", fmt.Errorf("%s's %s is not a string", at, key)
		}
	}
	if value == "" {
		return "", fmt.Errorf("%s has no %s", at, key)
	}
	return value, nil
}

// object decodes raw, valid JSON, as an object, and reports whether it is one: null is not.
func object(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false
	}
	return fields, true
}

// parseList parses the list under key, of the given shape: at most shape.most entries, none empty or named twice, and
// each of at most shape.maxLength characters and matching shape.pattern. A refusal names an entry by its position and
// never shows it. The list it returns is sorted, once a refusal has named its entries by their positions in the file.
func parseList(key string, raw json.RawMessage, shape listShape) ([]string, error) {
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("%s is not a list of strings", key)
	}
	if len(list) > shape.most {
		return nil, fmt.Errorf("%s names %d %s, and a namespace may name at most %d", key, len(list), shape.noun, shape.most)
	}
	seen := make(map[string]int, len(list))
	for i, entry := range list {
		switch {
		case entry == "":
			return nil, fmt.Errorf("%s entry %d is empty", key, i+1)
		case len(entry) > shape.maxLength:
			return nil, fmt.Errorf("%s entry %d is longer than %d characters", key, i+1, shape.maxLength)
		case !shape.pattern.MatchString(entry):
			return nil, fmt.Errorf("%s entry %d is not %s", key, i+1, shape.what)
		}
		if first, ok := seen[entry]; ok {
			return nil, fmt.Errorf("%s entry %d repeats entry %d", key, i+1, first)
		}
		seen[entry] = i + 1
	}
	slices.Sort(list)
	return list, nil
}

// jsonError is err, an error of the JSON decoder, without its text, which may quote the file: a syntax error says where
// it is, by its byte offset.
func jsonError(err error) error {
	var syntax *json.SyntaxError
	switch {
	case errors.As(err, &syntax):
		return fmt.Errorf("the allowlist is not valid JSON (at byte %d)", syntax.Offset)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("the allowlist is not valid JSON: it ends early")
	}
	return errors.New("the allowlist is not valid JSON")
}

// namespaceName reports whether name is a Kubernetes namespace name, an RFC 1123 label: 1 to 63 lowercase ASCII letters,
// digits and '-', starting and ending with a letter or digit.
func namespaceName(name string) bool {
	if name == "" || len(name) > v1alpha1.MaxNamespaceLength || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	for _, r := range name {
		lower, digit := 'a' <= r && r <= 'z', '0' <= r && r <= '9'
		if !lower && !digit && r != '-' {
			return false
		}
	}
	return true
}
