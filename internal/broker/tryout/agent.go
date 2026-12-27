package tryout

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/audit"
	"github.com/agentkourier/agent-kourier/internal/bindingcheck"
	"github.com/agentkourier/agent-kourier/internal/broker"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/identity"
	"github.com/agentkourier/agent-kourier/internal/redact"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// AgentRequest is a check of a Binding's agent: the card fetch that its BackendReachable condition makes, from where the caller runs.
type AgentRequest struct {
	// Config and Binding are as in RunRequest.
	Config  []config.File
	Binding string
	// Secrets reads the Secrets the Binding's identity names: its token and the AgentBackend's header Secrets. Nil is no Secret at
	// all, which only a Binding that reads none can be checked with. An error of it that wraps ErrSecretFile is a problem of the
	// request, not of the Secret.
	Secrets identity.SecretReader
	// AgentURL, when set, replaces the AgentBackend's URL, for an agent reached through a port-forward. It must be an http or https URL
	// whose host is a loopback host (127.0.0.1, ::1 or localhost), with no credentials, query or fragment: the Binding's credentials
	// go to it, so they go nowhere but this machine or the URL the config names.
	AgentURL string
}

// ErrSecretFile is wrapped by an error of AgentRequest.Secrets for a Secret that it refuses to read for how it is kept, such as a file
// that is a link, that others can read, or that is too large. CheckAgent reports it as a problem of the request, with the error's
// text, which must name where the Secret was looked for and never its value.
var ErrSecretFile = errors.New("the secret's file breaks the rules a file of a secret is held to")

// loopbackHosts are the hosts AgentURL may name.
var loopbackHosts = []string{"127.0.0.1", "::1", "localhost"}

// CheckAgent fetches the agent card of the Binding's agent with the Binding's own identity, as the broker's BackendReachable check
// does (broker.CheckAgentCard): the same request, the same bound, the same reasons and, but for a pointer to the operator's log, the same
// messages. It sends the agent no message and runs no turn. It reads each Secret the identity names before the check, so that a file the
// reader refuses (ErrSecretFile) is an *InputError and nothing is sent; a Secret that is missing is the check's to report, as
// CredentialsUnreadable. A request it cannot run (the config, the Binding, an AgentURL that is not a loopback URL, a Secret that is
// needed with no reader) is an *InputError. Any other error is a cancellation, or a failure the check cannot place. It is safe to call
// from several goroutines at once.
//
// An agent can put a credential it was sent in what it answers, in any shape. So the agent's own words, the card's name and the part of a
// Cause that can quote its answer, are cleared of every value the check read (readSecrets.clear), and then redacted by shape. The
// rest of the report is not cleared of those values, because it holds names the config chose: a caller that shows the report to whoever
// wrote the config, as the authoring page does, would tell them whether a name they chose is a Secret's value, a guess at a time. The
// text of an error the check cannot place is cleared whole, so it is for the person who runs the command, not for the page.
func CheckAgent(ctx context.Context, req AgentRequest) (*AgentReport, error) {
	var problems []Problem
	if req.AgentURL != "" {
		if msg := LoopbackProblem(req.AgentURL); msg != "" {
			problems = append(problems, Problem{Part: PartAgentURL, Message: msg})
		}
	}
	set, loadProblems, err := loadConfig(ctx, req.Config)
	if err != nil {
		return nil, err
	}
	if err := inputError(append(problems, loadProblems...)); err != nil {
		return nil, err
	}
	// The URL is replaced in the set, before the resolution, so that the Bindings check reads the replaced one.
	backendURL, err := replaceURL(set, req.Binding, req.AgentURL)
	if err != nil {
		return nil, err
	}
	rb, snap, _, err := resolveBinding(set, req.Binding)
	if err != nil {
		return nil, err
	}
	out := &AgentReport{Checked: true, URL: rb.Backend.Spec.URL, URLReplaced: req.AgentURL != "", BackendURL: backendURL}
	if ref := rb.Binding.Spec.Identity.TokenSecretRef; ref != nil {
		out.TokenFile = new(secretRef{rb.Binding.Namespace, ref.Name, cmp.Or(ref.Key, v1alpha1.DefaultSecretKey)}.file())
	}
	reader, err := precheckSecrets(ctx, rb, req.Secrets)
	if err != nil {
		return nil, err
	}
	read := &readSecrets{SecretReader: reader}
	reader = read
	name := nameOf(rb.Binding.Namespace, rb.Binding.Name)
	outcome, card, err := broker.CheckAgentCard(ctx, staticSnapshot{snap}, reader, name, read.clear)
	if err != nil {
		return nil, fmt.Errorf("check the agent of Binding %s: %w", name, clearedError{text: redact.FreeTextLine(read.clear(err.Error())), err: err})
	}
	out.Reason, out.Message, out.Cause = string(outcome.Reason), outcome.Message, outcome.Cause
	if outcome.Reason == bindingcheck.ReasonCredentialsUnreadable {
		out.UnreadableFile = unreadableFile(ctx, rb, reader)
	}
	if card != nil {
		out.Card = &CardReport{Name: redact.FreeTextLine(read.clear(card.Name))}
		if len(card.SupportedInterfaces) > 0 && card.SupportedInterfaces[0] != nil {
			out.Card.URL = card.SupportedInterfaces[0].URL // the dialect points it at the endpoint it connected to
		}
	}
	return out, nil
}

// LoopbackProblem says what is wrong with raw as an AgentRequest.AgentURL, or "" when it is an http or https URL of a loopback host
// (127.0.0.1, ::1 or localhost) with no credentials, query or fragment. It is the one rule for an address that a Binding's credentials
// may be sent to in place of the AgentBackend's: CheckAgent holds AgentURL to it, and a command that takes such an address checks it
// with this at its start. The text names the host of a URL that is not loopback, and nothing else of raw.
func LoopbackProblem(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return "it must be an http or https URL with a host"
	case !slices.Contains(loopbackHosts, u.Hostname()):
		return fmt.Sprintf("it must name a loopback host (127.0.0.1, ::1 or localhost), not %s", u.Hostname())
	case u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return "it must have no credentials, query or fragment"
	}
	return ""
}

// replaceURL sets the URL of the AgentBackend that the Binding named (or the set's only Binding) refers to, when agentURL is set, and
// returns the URL the AgentBackend names. A Binding or backend that cannot be found is left to the resolution to report.
func replaceURL(set *config.Set, named, agentURL string) (string, error) {
	if named == "" && len(set.Bindings) == 1 {
		named = nameOf(set.Bindings[0].Namespace, set.Bindings[0].Name)
	}
	i := slices.IndexFunc(set.Bindings, func(b v1alpha1.Binding) bool { return nameOf(b.Namespace, b.Name) == named })
	if i < 0 {
		return "", nil
	}
	b := set.Bindings[i]
	ref := b.Spec.Agent.BackendRef
	j := slices.IndexFunc(set.AgentBackends, func(be v1alpha1.AgentBackend) bool {
		return be.Namespace == cmp.Or(ref.Namespace, b.Namespace) && be.Name == ref.Name
	})
	if j < 0 {
		return "", nil
	}
	backendURL := set.AgentBackends[j].Spec.URL
	if agentURL != "" {
		set.AgentBackends[j].Spec.URL = agentURL
	}
	return backendURL, nil
}

// secretRef is one Secret the identity of a Binding reads.
type secretRef struct{ namespace, name, key string }

// file is where the Secret's key lies under a secrets directory, as AgentReport.TokenFile names it.
func (s secretRef) file() string { return path.Join(s.namespace, s.name, s.key) }

// secretsOf lists the Secrets the identity of a Binding reads: its token, in the Binding's namespace, and each header Secret of its
// AgentBackend, in the backend's. backend is nil when the config does not hold the Binding's backend.
func secretsOf(binding *v1alpha1.Binding, backend *v1alpha1.AgentBackend) []secretRef {
	var out []secretRef
	if ref := binding.Spec.Identity.TokenSecretRef; ref != nil {
		out = append(out, secretRef{binding.Namespace, ref.Name, cmp.Or(ref.Key, v1alpha1.DefaultSecretKey)})
	}
	if backend == nil {
		return out
	}
	for _, h := range backend.Spec.Headers {
		if ref := h.ValueSecretRef; ref != nil {
			out = append(out, secretRef{backend.Namespace, ref.Name, cmp.Or(ref.Key, v1alpha1.DefaultSecretKey)})
		}
	}
	return out
}

// secretFiles are the files of secretsOf(binding, backend), as AgentReport.TokenFile names one: [] for none.
func secretFiles(binding *v1alpha1.Binding, backend *v1alpha1.AgentBackend) []string {
	out := []string{}
	for _, s := range secretsOf(binding, backend) {
		out = append(out, s.file())
	}
	return out
}

// precheckSecrets reads each Secret the identity of rb reads, so that a file the reader refuses is a problem of the request before
// anything is sent, and returns the reader the check reads through: r, or for a Binding that reads no Secret and was given none, one
// that holds none. A Binding that reads a Secret and was given no reader is a problem that names the Secrets.
func precheckSecrets(ctx context.Context, rb config.ResolvedBinding, r identity.SecretReader) (identity.SecretReader, error) {
	refs := secretsOf(rb.Binding, rb.Backend)
	if r == nil {
		if len(refs) == 0 {
			return noSecrets{}, nil
		}
		problems := make([]Problem, 0, len(refs))
		for _, s := range refs {
			problems = append(problems, Problem{Part: PartSecrets, Message: fmt.Sprintf("the Binding reads Secret %s, and no secrets were given", nameOf(s.namespace, s.name)), SecretFile: s.file()})
		}
		return nil, &InputError{Problems: problems}
	}
	var problems []Problem
	for _, s := range refs {
		_, err := r.Value(ctx, s.namespace, s.name, s.key)
		switch {
		case errors.Is(err, ErrSecretFile):
			problems = append(problems, Problem{Part: PartSecrets, Message: err.Error(), SecretFile: s.file()})
		case ctx.Err() != nil:
			return nil, fmt.Errorf("read the Binding's Secrets: %w", ctx.Err())
		}
	}
	return r, inputError(problems)
}

// unreadableFile is the file, "<namespace>/<name>/<key>", of the Secret the Binding's credentials could not be read from, or nil when
// what failed is no Secret. It reads the credentials as the check did, through identity.Source, which stops at the first Secret it
// cannot use (the token, then each header's in order), and takes that Secret from the identity.SecretError it returns.
func unreadableFile(ctx context.Context, rb config.ResolvedBinding, r identity.SecretReader) *string {
	src, err := identity.New(rb.Binding, rb.Backend, r, discardAudit{}, identity.Options{})
	if err != nil {
		return nil
	}
	var se *identity.SecretError
	if _, err := src.Credentials(ctx); !errors.As(err, &se) {
		return nil
	}
	return new(secretRef{se.Namespace, se.Name, se.Key}.file())
}

// discardAudit is the identity.Auditor of unreadableFile, which sends nothing and so has nothing to record.
type discardAudit struct{}

// AgentCall implements identity.Auditor.
func (discardAudit) AgentCall(context.Context, audit.Actor, audit.Call) error { return nil }

// staticSnapshot is a broker.Snapshots that serves one Snapshot.
type staticSnapshot struct{ snap *config.Snapshot }

// Current implements broker.Snapshots.
func (s staticSnapshot) Current() *config.Snapshot { return s.snap }

// noSecrets is a reader that holds no Secret, for a Binding that reads none.
type noSecrets struct{}

// Value implements identity.SecretReader.
func (noSecrets) Value(_ context.Context, namespace, name, _ string) (secret.Value, error) {
	return secret.Value{}, fmt.Errorf("secret %s: %w", nameOf(namespace, name), config.ErrSecretNotFound)
}
