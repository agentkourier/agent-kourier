package config

import (
	"bytes"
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
)

// AllowlistReloadInterval is how often Watch re-reads the allowlist file, as the kit re-reads the token file.
const AllowlistReloadInterval = 5 * time.Second

// The keys of a namespace's entry in the allowlist file.
const (
	agentIDsKey       = "agentIds"
	environmentIDsKey = "environmentIds"
	vaultIDsKey       = "vaultIds"
)

// idShape is the shape of the IDs under one key of a namespace's entry: those a ClaudeManagedAgent may carry in the
// field of that kind (package v1alpha1), so that the allowlist cannot name an ID that no ClaudeManagedAgent may, which
// would load and then allow nothing.
type idShape struct {
	pattern *regexp.Regexp
	what    string // the kind with its article, in a refusal: "is not <what>"
	prefix  string
}

// idShapes are the shapes of the IDs under each key.
var idShapes = map[string]idShape{
	agentIDsKey:       {regexp.MustCompile(v1alpha1.AgentIDPattern), "an agent ID", "agent_"},
	environmentIDsKey: {regexp.MustCompile(v1alpha1.EnvironmentIDPattern), "an environment ID", "env_"},
	vaultIDsKey:       {regexp.MustCompile(v1alpha1.VaultIDPattern), "a vault ID", "vlt_"},
}

// Namespace is what the ClaudeManagedAgents of one namespace may name: the CMA agents, environments and vaults the
// operator allows it. Each list is sorted, since its order in the file means nothing.
type Namespace struct {
	agents, environments, vaults []string
}

// equal reports whether n and o allow the same IDs.
func (n Namespace) equal(o Namespace) bool {
	return slices.Equal(n.agents, o.agents) && slices.Equal(n.environments, o.environments) && slices.Equal(n.vaults, o.vaults)
}

// AllowsAgent reports whether the namespace may name the CMA agent id.
func (n Namespace) AllowsAgent(id string) bool { return slices.Contains(n.agents, id) }

// AllowsEnvironment reports whether the namespace may name the environment id.
func (n Namespace) AllowsEnvironment(id string) bool { return slices.Contains(n.environments, id) }

// AllowsVault reports whether the namespace may name the vault id.
func (n Namespace) AllowsVault(id string) bool { return slices.Contains(n.vaults, id) }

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

// Len is how many namespaces the allowlist names.
func (e Entries) Len() int { return len(e.namespaces) }

// equal reports whether e and o allow the same namespaces the same IDs.
func (e Entries) equal(o Entries) bool {
	return maps.EqualFunc(e.namespaces, o.namespaces, Namespace.equal)
}

// Allowlist is the operator's allowlist, read from the file CMA_ALLOWLIST_FILE names: a JSON object whose keys are
// namespaces and whose values are objects with any of the keys agentIds, environmentIds and vaultIds, each a list of
// IDs, as in {"team-a": {"agentIds": ["agent_…"], "environmentIds": ["env_…"], "vaultIds": ["vlt_…"]}}. Any other key is
// refused, as are a namespace or an ID named twice. Watch re-reads it.
//
// An error about the file never shows what it holds: a namespace, a key or an ID is named by its position in the file,
// counting from 1, and a syntax error by its byte offset, so that a credential pasted into the file stays out of the log.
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
				"at most 63, starting and ending with a letter or digit", i)
		case dup:
			return Entries{}, fmt.Errorf("the allowlist's namespace %d repeats namespace %d", i, first)
		}
		ns, err := parseNamespace(i, raw)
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

// parseNamespace parses the entry, raw, of the allowlist's namespace at position i. The decoder has checked that raw is
// valid JSON.
func parseNamespace(i int, raw json.RawMessage) (Namespace, error) {
	errNotObject := fmt.Errorf("the allowlist's namespace %d is not an object of agentIds, environmentIds and vaultIds", i)
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return Namespace{}, errNotObject
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Namespace{}, errNotObject
	}
	// encoding/json matches a struct's keys in any case, so the keys are checked here, exactly.
	for key := range fields {
		if key != agentIDsKey && key != environmentIDsKey && key != vaultIDsKey {
			return Namespace{}, fmt.Errorf("the allowlist's namespace %d has a key other than agentIds, environmentIds and vaultIds", i)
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
		ids, err := parseIDs(f.key, raw)
		if err != nil {
			return Namespace{}, fmt.Errorf("the allowlist's namespace %d: %w", i, err)
		}
		*f.into = ids
	}
	return ns, nil
}

// parseIDs parses the list of IDs under key: at most maxAllowlistIDs, none empty or named twice, and each of the shape
// and the length (at most v1alpha1.MaxIDLength) that a ClaudeManagedAgent's ID of that kind must have: agent_, env_ or
// vlt_ and then letters and digits. A refusal names an entry by its position and never shows it. The list it returns is
// sorted, once a refusal has named its entries by their positions in the file.
func parseIDs(key string, raw json.RawMessage) ([]string, error) {
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, fmt.Errorf("%s is not a list of strings", key)
	}
	if len(ids) > maxAllowlistIDs {
		return nil, fmt.Errorf("%s names %d IDs, and a namespace may name at most %d", key, len(ids), maxAllowlistIDs)
	}
	shape := idShapes[key]
	seen := make(map[string]int, len(ids))
	for i, id := range ids {
		switch {
		case id == "":
			return nil, fmt.Errorf("%s entry %d is empty", key, i+1)
		case len(id) > v1alpha1.MaxIDLength:
			return nil, fmt.Errorf("%s entry %d is longer than %d characters", key, i+1, v1alpha1.MaxIDLength)
		case !shape.pattern.MatchString(id):
			return nil, fmt.Errorf("%s entry %d is not %s: %s and then letters and digits", key, i+1, shape.what, shape.prefix)
		}
		if first, ok := seen[id]; ok {
			return nil, fmt.Errorf("%s entry %d repeats entry %d", key, i+1, first)
		}
		seen[id] = i + 1
	}
	slices.Sort(ids)
	return ids, nil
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
	if name == "" || len(name) > 63 || name[0] == '-' || name[len(name)-1] == '-' {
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
