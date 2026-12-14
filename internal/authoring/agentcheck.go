package authoring

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/identity"
	"github.com/agentkourier/agent-kourier/internal/redact"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// MaxAgentChecks is how many agent checks run at once, each of another AgentBackend: a check asked for past it is
// ErrTooManyAgentChecks. Each is bounded by the engine's own bound on a card fetch.
const MaxAgentChecks = 4

// AgentTextWidth is the most bytes of the name on the agent's card that the answer of an agent check carries: the name is redacted,
// put on one line and cut there, back to its last white space before the cut, and the cut marked with redact.Truncated. It is the
// width try gives a value.
const AgentTextWidth = 80

// AgentCauseWidth is the most bytes of the cause of a failed agent check that its answer carries: the cause is redacted, put on one
// line and cut there, as AgentTextWidth's name is. It is the width the log gives an error's text, where the engine cut the cause first.
const AgentCauseWidth = 300

// The errors of an agent check (Session.CheckAgent) that are no refusal of the request: the check is not run, and the one that runs
// goes on.
var (
	// ErrNoAgentCheck is the error of an agent check of a session that does not offer it: it was given no Options.Agent.
	ErrNoAgentCheck = errors.New("the agent check is not offered: start the command with --secrets and --agent-url")
	// ErrAgentCheckRunning is the error of an agent check of an AgentBackend whose agent is being checked already: its answer comes
	// to the request that asked for it.
	ErrAgentCheckRunning = errors.New("a check of this backend's agent is running: its answer comes when it ends")
	// ErrTooManyAgentChecks is the error of an agent check asked for while MaxAgentChecks run.
	ErrTooManyAgentChecks = fmt.Errorf("%d agent checks are running, the most that run at once: ask again when one ends", MaxAgentChecks)
)

// AgentOptions are what the agent check reads and calls.
type AgentOptions struct {
	// URL is the address every check calls, in place of the AgentBackend's own (tryout.AgentRequest.AgentURL): a loopback URL, as
	// tryout.LoopbackProblem says. The backend's own URL is never called, whatever the set says: the set is text the page sent.
	URL string
	// Secrets reads the Secrets that a Binding's identity names (tryout.AgentRequest.Secrets).
	Secrets identity.SecretReader
}

// valid is an error when o, given, cannot be checked with: it has no reader, or its URL is not a loopback URL.
func (o *AgentOptions) valid() error {
	switch {
	case o == nil:
		return nil
	case o.Secrets == nil:
		return errors.New("the agent check has no reader of Secrets")
	}
	if msg := tryout.LoopbackProblem(o.URL); msg != "" {
		return fmt.Errorf("the agent check's URL: %s", msg)
	}
	return nil
}

// AgentPlan is what the agent check of an AgentBackend would do with the set as it is: the address it calls, the Binding whose
// credentials it sends, and the files of the Secrets it reads for them. The page shows it before the check runs.
type AgentPlan struct {
	// URL is the address the check calls: AgentOptions.URL, never the AgentBackend's own.
	URL string `json:"url"`
	// Binding is the Binding, "namespace/name", whose identity the check sends (chooseBinding): empty when no Binding uses the backend,
	// and the check is refused.
	Binding string `json:"binding"`
	// SecretFiles are the files under the command's Secrets directory, "<namespace>/<name>/<key>", that the check reads for the
	// Binding's credentials (tryout.BindingInfo.SecretFiles): empty when it reads none.
	SecretFiles []string `json:"secretFiles"`
}

// AgentCheck is the answer of an agent check: the revision of the set it checked, the Binding whose credentials were sent, and the
// engine's report, which names the files of the Secrets it read and never what they hold.
//
// The card's name is the agent's own text, and an agent that was sent a token can put it there in any shape: the name is cleared of
// every value the check read (readSecrets.clear), redacted as free text, put on one line and cut at AgentTextWidth. Nothing else is
// cleared of those values, because the rest holds text the set chose, and the page writes the set: the cause of a failure names the
// Binding, a Secret or a header, and clearing it would tell the page whether a name it chose is a Secret's value, a guess at a time.
// The cause is redacted by the shape of a credential, as the log has it, put on one line and cut at AgentCauseWidth. The Binding, the
// URLs, the files and the message are the engine's words and the set's names, and are shown as they are.
type AgentCheck struct {
	Revision int64               `json:"revision"`
	Binding  string              `json:"binding"`
	Report   *tryout.AgentReport `json:"report"`
}

// chooseBinding returns the Binding of inspection that the agent check of the AgentBackend whose "namespace/name" is backend uses, and
// whose plan the page shows: the first, by name and then by namespace, of those whose backend it is and that the broker takes (no
// Rejections), or the first of them all when it takes none, so that the check says why. ok is false when no Binding uses the backend.
func chooseBinding(inspection *tryout.Inspection, backend string) (b tryout.BindingInfo, ok bool) {
	var users []tryout.BindingInfo
	for _, info := range inspection.Bindings {
		if info.Backend == backend {
			users = append(users, info)
		}
	}
	if len(users) == 0 {
		return tryout.BindingInfo{}, false
	}
	rejected := func(b tryout.BindingInfo) int { return min(len(b.Rejections), 1) }
	return slices.MinFunc(users, func(a, b tryout.BindingInfo) int {
		aNS, aName, _ := strings.Cut(a.Name, "/")
		bNS, bName, _ := strings.Cut(b.Name, "/")
		return cmp.Or(cmp.Compare(rejected(a), rejected(b)), cmp.Compare(aName, bName), cmp.Compare(aNS, bNS))
	}), true
}

// agentPlan is the AgentPlan of the AgentBackend whose ID is id, or nil when the check is not offered or the set does not load.
func (c *check) agentPlan(id string) *AgentPlan {
	if c.opts.Agent == nil || c.inspection == nil {
		return nil
	}
	plan := &AgentPlan{URL: c.opts.Agent.URL, SecretFiles: []string{}}
	if b, ok := chooseBinding(c.inspection, strings.TrimPrefix(id, kindAgentBackend+"/")); ok {
		plan.Binding, plan.SecretFiles = b.Name, b.SecretFiles
	}
	return plan
}

// AgentCheckOffered says whether the session offers the agent check: it was given Options.Agent.
func (s *Session) AgentCheckOffered() bool {
	return s.opts.Agent != nil
}

// CheckAgent checks the agent of the AgentBackend whose "namespace/name" is backend, with the set as it is now: it fetches the agent's
// card through tryout.CheckAgent with the credentials of the Binding chooseBinding gives, read through AgentOptions.Secrets, from
// AgentOptions.URL. It sends the agent no turn. The engine bounds the check; ctx ending ends it.
//
// It is ErrNoAgentCheck when the session does not offer the check, ErrAgentCheckRunning while a check of the same backend runs, and
// ErrTooManyAgentChecks while MaxAgentChecks run. A backend that is not "namespace/name", a set that does not load, a backend no Binding
// uses, and a request the engine does not run (a Secret's file it refuses, a Binding the broker refuses) are errors that wrap ErrRefused
// and say why, with no Secret's value. Any other error is a cancellation, or a failure of the check.
func (s *Session) CheckAgent(ctx context.Context, backend string) (*AgentCheck, error) {
	agent := s.opts.Agent
	if agent == nil {
		return nil, ErrNoAgentCheck
	}
	if !objectName(backend) {
		return nil, fmt.Errorf("check the agent: %w: the backend must be an AgentBackend's \"namespace/name\"", ErrRefused)
	}
	release, err := s.claimAgentCheck(backend)
	if err != nil {
		return nil, err
	}
	defer release()
	s.mu.Lock()
	files, revision := s.files, s.revision
	s.mu.Unlock()

	inspection, err := tryout.Inspect(ctx, files)
	var ie *tryout.InputError
	switch {
	case errors.As(err, &ie):
		return nil, fmt.Errorf("check the agent: %w: the files do not load; fix their problems first", ErrRefused)
	case err != nil:
		return nil, fmt.Errorf("check the agent: %w", err)
	}
	b, ok := chooseBinding(inspection, backend)
	if !ok {
		return nil, fmt.Errorf("check the agent: %w: no Binding uses this backend, and the check sends the credentials of one that does", ErrRefused)
	}
	secrets := &readSecrets{SecretReader: agent.Secrets}
	report, err := tryout.CheckAgent(ctx, tryout.AgentRequest{Config: files, Binding: b.Name, Secrets: secrets, AgentURL: agent.URL})
	switch {
	case errors.As(err, &ie):
		return nil, fmt.Errorf("check the agent of Binding %s: %w: %s", b.Name, ErrRefused, ie.Error())
	case err != nil:
		return nil, fmt.Errorf("check the agent: %w", err)
	}
	report.Cause = redact.FreeTextCutLine(report.Cause, AgentCauseWidth)
	if report.Card != nil {
		// Cleared again once normalized: normalizing deletes characters, such as a zero-width space, that can split a value.
		report.Card.Name = redact.FreeTextCutLine(secrets.clear(redact.Normalize(secrets.clear(report.Card.Name))), AgentTextWidth)
	}
	return &AgentCheck{Revision: revision, Binding: b.Name, Report: report}, nil
}

// objectName reports whether s is "namespace/name" with a namespace and a name Kubernetes takes.
func objectName(s string) bool {
	ns, name, ok := strings.Cut(s, "/")
	return ok && len(validation.IsDNS1123Label(ns)) == 0 && len(validation.IsDNS1123Subdomain(name)) == 0
}

// readSecrets is a SecretReader that keeps the distinct values it read, so that a text the agent chose can be cleared of them, whatever
// their shape: an agent that was sent a token can put it, bare, in its card.
type readSecrets struct {
	identity.SecretReader
	mu   sync.Mutex
	read []secret.Value
}

// Value implements identity.SecretReader.
func (r *readSecrets) Value(ctx context.Context, namespace, name, key string) (secret.Value, error) {
	v, err := r.SecretReader.Value(ctx, namespace, name, key)
	if err == nil && !v.IsEmpty() {
		r.mu.Lock()
		if !slices.ContainsFunc(r.read, func(w secret.Value) bool { return w.Reveal() == v.Reveal() }) {
			r.read = append(r.read, v)
		}
		r.mu.Unlock()
	}
	return v, err
}

// clear is s with every value r read replaced with "[redacted]", in one pass that tries the longest value first, so that a value inside
// another is not left beside the other's mark and no mark is rewritten. It is only for text the agent chose: run over text the set chose,
// it would tell whether that text is a Secret's value (AgentCheck).
func (r *readSecrets) clear(s string) string {
	r.mu.Lock()
	values := make([]string, 0, len(r.read))
	for _, v := range r.read {
		values = append(values, v.Reveal())
	}
	r.mu.Unlock()
	slices.SortStableFunc(values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(values))
	for _, v := range values {
		pairs = append(pairs, v, "[redacted]")
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// claimAgentCheck makes backend's agent one being checked, and returns the function that ends that. A backend being checked already is
// ErrAgentCheckRunning, and MaxAgentChecks being checked ErrTooManyAgentChecks.
func (s *Session) claimAgentCheck(backend string) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.agentChecks[backend]:
		return nil, ErrAgentCheckRunning
	case len(s.agentChecks) >= MaxAgentChecks:
		return nil, ErrTooManyAgentChecks
	}
	s.agentChecks[backend] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.agentChecks, backend)
	}, nil
}
