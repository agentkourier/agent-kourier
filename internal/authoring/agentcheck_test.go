package authoring

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
	"github.com/agentkourier/agent-kourier/internal/redact"
	"github.com/agentkourier/agent-kourier/internal/secret"
	"github.com/agentkourier/agent-kourier/test/stubagent"
)

// fakeAgentToken is the value of the test's token Secret: a fake, unsigned JWT with an email claim, the shape the stub agent takes as
// a person's. It is built, not written out, so that no literal beside the word token reads as a key.
var fakeAgentToken = "none." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"page-check@example.test"}`)) + "."

// The webhook-github recipe's Binding, its AgentBackend's "namespace/name", and the file of its token Secret.
const (
	githubBackend   = "acme-webhooks/github-agent"
	githubTokenFile = "acme-webhooks/github-review-agent-bearer/token"
)

// TestAgentCheckLimitsPage holds docs/reference/limits.md to the bound on agent checks at once.
func TestAgentCheckLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "uiAgentChecks", MaxAgentChecks)
	limitsdoc.Bytes(t, "uiAgentText", AgentTextWidth)
	limitsdoc.Bytes(t, "uiAgentCause", AgentCauseWidth)
}

// mapSecrets is a SecretReader of values by "namespace/name/key". A missing one is config.ErrSecretNotFound, as the mounted reader says.
type mapSecrets map[string]string

// Value implements identity.SecretReader.
func (m mapSecrets) Value(_ context.Context, namespace, name, key string) (secret.Value, error) {
	v, ok := m[namespace+"/"+name+"/"+key]
	if !ok {
		return secret.Value{}, fmt.Errorf("secret %s/%s: %w", namespace, name, config.ErrSecretNotFound)
	}
	return secret.New(v), nil
}

// noSecrets is a reader that holds no Secret.
type noSecrets struct{}

// Value implements identity.SecretReader.
func (noSecrets) Value(_ context.Context, namespace, name, _ string) (secret.Value, error) {
	return secret.Value{}, fmt.Errorf("secret %s/%s: %w", namespace, name, config.ErrSecretNotFound)
}

// recorder is a listener on 127.0.0.1 that accepts connections and counts them, and answers nothing: an address the check must
// never call.
type recorder struct {
	net.Listener
	accepted atomic.Int32
}

// newRecorder starts a recorder, closed when the test ends.
func newRecorder(t *testing.T) *recorder {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &recorder{Listener: l}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			r.accepted.Add(1)
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	return r
}

// githubFiles are the webhook-github recipe's files with the AgentBackend's URL set to backendURL.
func githubFiles(t *testing.T, backendURL string) []config.File {
	t.Helper()
	files := recipeFiles(t, "webhook-github")
	out := make([]config.File, len(files))
	copy(out, files)
	for i, f := range out {
		if f.Name == "agentbackend.yaml" {
			out[i] = config.File{Name: f.Name, Data: []byte(replace(t, files, f.Name, "http://github-review-agent.github-agent.svc.cluster.local:8080", backendURL))}
		}
	}
	return out
}

// checkingSession is a session over files that offers the agent check, calling agentURL and reading secrets.
func checkingSession(t *testing.T, files []config.File, agentURL string, secrets mapSecrets) *Session {
	t.Helper()
	s, err := New(files, Options{Agent: &AgentOptions{URL: agentURL, Secrets: secrets}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// noTokenIn fails the test when what, an answer or an error, holds the fake token.
func noTokenIn(t *testing.T, what string, v any) {
	t.Helper()
	text := fmt.Sprint(v)
	if b, err := json.Marshal(v); err == nil {
		text += string(b)
	}
	if strings.Contains(text, fakeAgentToken) {
		t.Errorf("%s holds the Secret's value: %s", what, text)
	}
}

// The agent's options are refused at New unless they have a reader and a loopback URL: a session never calls another host.
func TestNewRefusesAgentOptionsItCannotCheckWith(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    AgentOptions
	}{
		{"no reader", AgentOptions{URL: "http://127.0.0.1:8080"}},
		{"another host", AgentOptions{URL: "https://agent.example.com", Secrets: noSecrets{}}},
		{"credentials", AgentOptions{URL: "http://user:pass@127.0.0.1:8080", Secrets: noSecrets{}}},
		{"a query", AgentOptions{URL: "http://127.0.0.1:8080/?a=b", Secrets: noSecrets{}}},
		{"a fragment", AgentOptions{URL: "http://127.0.0.1:8080/#a", Secrets: noSecrets{}}},
		{"another scheme", AgentOptions{URL: "ftp://127.0.0.1", Secrets: noSecrets{}}},
		{"no URL", AgentOptions{Secrets: noSecrets{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(nil, Options{Agent: &tc.o}); err == nil {
				t.Error("New took them")
			}
		})
	}
}

// The Binding of a check is the first that uses the backend, by name and then by namespace; none is not ok.
func TestChooseBinding(t *testing.T) {
	in := &tryout.Inspection{Bindings: []tryout.BindingInfo{
		{Name: "a/zeta", Backend: "a/agent"},
		{Name: "z/alpha", Backend: "a/agent"},
		{Name: "b/alpha", Backend: "a/agent"},
		{Name: "a/aardvark", Backend: "a/other"},
	}}
	if b, ok := chooseBinding(in, "a/agent"); !ok || b.Name != "b/alpha" {
		t.Errorf("chooseBinding = %+v, %v; want b/alpha", b, ok)
	}
	if b, ok := chooseBinding(in, "a/none"); ok {
		t.Errorf("chooseBinding of a backend no Binding uses = %+v", b)
	}

	// A Binding the broker rejects is passed over for the first, by name, that it takes; when it rejects them all, the first by name.
	rejected := []tryout.Problem{{Message: "rejected"}}
	in.Bindings[2].Rejections = rejected // b/alpha
	if b, ok := chooseBinding(in, "a/agent"); !ok || b.Name != "z/alpha" {
		t.Errorf("chooseBinding with b/alpha rejected = %+v, %v; want z/alpha", b, ok)
	}
	in.Bindings[0].Rejections, in.Bindings[1].Rejections = rejected, rejected
	if b, ok := chooseBinding(in, "a/agent"); !ok || b.Name != "b/alpha" {
		t.Errorf("chooseBinding with all rejected = %+v, %v; want b/alpha", b, ok)
	}
}

// The State of an open AgentBackend says what its check would do: the --agent-url it calls, never the backend's own URL, the Binding
// whose credentials it sends, and the files of the Secrets it reads. It says nothing when the check is not offered or the set does not
// load, and names no Binding when none uses the backend.
func TestStateNamesTheAgentPlan(t *testing.T) {
	const agentURL = "http://127.0.0.1:9/agent"
	open := "AgentBackend/" + githubBackend
	s := checkingSession(t, recipeFiles(t, "webhook-github"), agentURL, mapSecrets{})
	want := &AgentPlan{URL: agentURL, Binding: "acme-webhooks/github-reviews", SecretFiles: []string{githubTokenFile}}
	if st := stateOf(t, s, open, ""); !st.AgentCheck || !reflect.DeepEqual(st.Open.Agent, want) {
		t.Errorf("agentCheck %v, plan %+v; want %+v", st.AgentCheck, st.Open.Agent, want)
	}
	if st := stateOf(t, s, "Binding/acme-webhooks/github-reviews", ""); st.Open.Agent != nil {
		t.Errorf("a Binding open has the plan %+v", st.Open.Agent)
	}
	if st := stateOf(t, newSession(t, recipeFiles(t, "webhook-github")), open, ""); st.AgentCheck || st.Open.Agent != nil {
		t.Errorf("not offered: agentCheck %v, plan %+v", st.AgentCheck, st.Open.Agent)
	}

	unused := recipeFiles(t, "webhook-github")
	unused = withText(unused, "binding.yaml", replace(t, unused, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: elsewhere}"))
	s = checkingSession(t, unused, agentURL, mapSecrets{})
	if st := stateOf(t, s, open, ""); st.Open.Agent == nil || st.Open.Agent.Binding != "" || len(st.Open.Agent.SecretFiles) != 0 {
		t.Errorf("a backend no Binding uses: plan %+v", st.Open.Agent)
	}

	broken := withText(recipeFiles(t, "webhook-github"), "binding.yaml", "kind: [\n")
	s = checkingSession(t, broken, agentURL, mapSecrets{})
	if st := stateOf(t, s, open, ""); !st.Blocked || st.Open.Agent != nil {
		t.Errorf("a set that does not load: blocked %v, plan %+v", st.Blocked, st.Open.Agent)
	}
}

// fileText is the text of the file name of files.
func fileText(t *testing.T, files []config.File, name string) string {
	t.Helper()
	for _, f := range files {
		if f.Name == name {
			return string(f.Data)
		}
	}
	t.Fatalf("no file %s", name)
	return ""
}

// withText is files with the file name given text.
func withText(files []config.File, name, text string) []config.File {
	out := make([]config.File, len(files))
	copy(out, files)
	for i := range out {
		if out[i].Name == name {
			out[i] = config.File{Name: name, Data: []byte(text)}
		}
	}
	return out
}

// The check fetches the card from the --agent-url, an agent of the stub, with the Binding's token, and never from the URL the
// AgentBackend names, here an address that records every connection made to it. It answers the engine's report, which names the
// token's file and not its value.
func TestCheckAgentCallsTheAgentURLOnly(t *testing.T) {
	stub := stubagent.New(stubagent.WithRequiredAuth()) // a request without the Binding's token is refused
	t.Cleanup(stub.Close)
	stub.Agent("acme-webhooks", "github-agent")
	backend := newRecorder(t)
	files := githubFiles(t, "http://"+backend.Addr().String())
	s := checkingSession(t, files, stub.AgentURL("acme-webhooks", "github-agent"), mapSecrets{githubTokenFile: fakeAgentToken})
	got, err := s.CheckAgent(t.Context(), githubBackend)
	if err != nil {
		t.Fatal(err)
	}
	r := got.Report
	if got.Binding != "acme-webhooks/github-reviews" || r.Reason != "OK" || r.Card == nil || r.URL != stub.AgentURL("acme-webhooks", "github-agent") ||
		!r.URLReplaced || r.TokenFile == nil || *r.TokenFile != githubTokenFile {
		t.Errorf("CheckAgent = %+v, report %+v", got, r)
	}
	if n := backend.accepted.Load(); n != 0 {
		t.Errorf("the AgentBackend's own URL got %d connections", n)
	}
	noTokenIn(t, "the answer", got)
}

// agentServer answers each card request with answer, and counts them.
type agentServer struct {
	*httptest.Server
	requests atomic.Int32
}

func newAgentServer(t *testing.T, answer http.HandlerFunc) *agentServer {
	t.Helper()
	a := &agentServer{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.requests.Add(1)
		answer(w, r)
	}))
	t.Cleanup(a.Close)
	return a
}

// A check that fails says so in the engine's words, and passes on nothing of what the agent sent: not a body that quotes the token,
// not a header, not where a redirect pointed.
func TestCheckAgentFailuresLeakNothing(t *testing.T) {
	echo := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Echo", r.Header.Get("Authorization"))
			http.Error(w, "you sent "+r.Header.Get("Authorization"), status)
		}
	}
	for _, tc := range []struct {
		name   string
		answer http.HandlerFunc
		reason string
	}{
		{"credentials rejected", echo(http.StatusUnauthorized), "CredentialsRejected"},
		{"forbidden", echo(http.StatusForbidden), "AgentForbidden"},
		{"a server error", echo(http.StatusInternalServerError), "BackendError"},
		{"a redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:9/?t="+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), http.StatusFound)
		}, "UnexpectedStatus"},
		{"a card that is not one", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("<html>" + r.Header.Get("Authorization")))
		}, "InvalidAgentCard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := newAgentServer(t, tc.answer)
			s := checkingSession(t, recipeFiles(t, "webhook-github"), agent.URL, mapSecrets{githubTokenFile: fakeAgentToken})
			got, err := s.CheckAgent(t.Context(), githubBackend)
			if err != nil {
				t.Fatal(err)
			}
			if got.Report.Reason != tc.reason || got.Report.Card != nil || agent.requests.Load() == 0 {
				t.Errorf("CheckAgent = %+v; want %s", got.Report, tc.reason)
			}
			noTokenIn(t, "the answer", got)
		})
	}
}

// What the check is refused for says why, wraps ErrRefused, and sends nothing: a backend no Binding uses, a set that does not load,
// and a Secret's file the reader refuses. A session with no agent options offers no check.
func TestCheckAgentRefusals(t *testing.T) {
	agent := newAgentServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	files := recipeFiles(t, "webhook-github")
	unused := withText(files, "binding.yaml", replace(t, files, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: elsewhere}"))
	broken := withText(files, "binding.yaml", "kind: [\n")
	for _, tc := range []struct {
		name    string
		files   []config.File
		secrets mapSecrets
		backend string
		want    string
	}{
		{"no Binding uses the backend", unused, mapSecrets{}, githubBackend, "no Binding uses this backend"},
		{"no such backend", files, mapSecrets{}, "acme-webhooks/nothing", "no Binding uses this backend"},
		{"the set does not load", broken, mapSecrets{}, githubBackend, "the files do not load"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := checkingSession(t, tc.files, agent.URL, tc.secrets)
			got, err := s.CheckAgent(t.Context(), tc.backend)
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), tc.want) || got != nil {
				t.Errorf("CheckAgent = %+v, %v; want ErrRefused saying %q", got, err, tc.want)
			}
		})
	}
	t.Run("a secret file the reader refuses", func(t *testing.T) {
		s, err := New(files, Options{Agent: &AgentOptions{URL: agent.URL, Secrets: refusingSecrets{}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.CheckAgent(t.Context(), githubBackend)
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "<secrets>/"+githubTokenFile+" has mode 0644") {
			t.Errorf("CheckAgent = %v; want the reader's refusal", err)
		}
	})
	if n := agent.requests.Load(); n != 0 {
		t.Errorf("the agent got %d requests", n)
	}
	if _, err := newSession(t, files).CheckAgent(t.Context(), githubBackend); !errors.Is(err, ErrNoAgentCheck) {
		t.Errorf("CheckAgent of a session with no agent options = %v; want ErrNoAgentCheck", err)
	}
}

// refusingSecrets is a reader that refuses every file, as the command's reader refuses one that others may read.
type refusingSecrets struct{}

// Value implements identity.SecretReader.
func (refusingSecrets) Value(_ context.Context, namespace, name, key string) (secret.Value, error) {
	return secret.Value{}, fmt.Errorf("secret file <secrets>/%s/%s/%s has mode 0644: %w", namespace, name, key, tryout.ErrSecretFile)
}

// arrive waits until the agent says on arrived that a request came, and fails the test if the check's result comes first: a check that
// ended without asking the agent would otherwise leave the test waiting for ever.
func arrive[R any](t *testing.T, arrived <-chan struct{}, result <-chan R) {
	t.Helper()
	select {
	case <-arrived:
	case r := <-result:
		t.Fatalf("the check ended before the agent was asked: %+v", r)
	}
}

// holdingAgent is an agent that holds each card request until the request ends, and says on arrived when one arrives.
func holdingAgent(t *testing.T) (*agentServer, <-chan struct{}) {
	t.Helper()
	arrived := make(chan struct{}, 16)
	a := newAgentServer(t, func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	})
	return a, arrived
}

// One check runs at a time for a backend: a second is ErrAgentCheckRunning at once, while one of another backend runs beside it.
// Cancelling a check's context ends it, and frees its backend for the next.
func TestCheckAgentOneAtATimeForABackend(t *testing.T) {
	agent, arrived := holdingAgent(t)
	files := recipeFiles(t, "webhook-github")
	second := strings.NewReplacer("name: github-reviews", "name: second-reviews", "channel: acme/widgets", "channel: acme/gadgets",
		"backendRef: {name: github-agent}", "backendRef: {name: second-agent}").Replace(fileText(t, files, "binding.yaml"))
	secondBackend := strings.Replace(fileText(t, files, "agentbackend.yaml"), "name: github-agent", "name: second-agent", 1)
	files = append(append([]config.File{}, files...), config.File{Name: "second-binding.yaml", Data: []byte(second)},
		config.File{Name: "second-backend.yaml", Data: []byte(secondBackend)})
	s := checkingSession(t, files, agent.URL, mapSecrets{githubTokenFile: fakeAgentToken})
	if st := stateOf(t, s, "AgentBackend/acme-webhooks/second-agent", ""); st.Blocked || st.Open.Agent.Binding != "acme-webhooks/second-reviews" {
		t.Fatalf("the second backend: blocked %v, problems %+v, plan %+v", st.Blocked, st.Problems, st.Open.Agent)
	}

	type result struct {
		check *AgentCheck
		err   error
	}
	run := func(ctx context.Context, backend string) <-chan result {
		out := make(chan result, 1)
		go func() {
			c, err := s.CheckAgent(ctx, backend)
			out <- result{c, err}
		}()
		return out
	}
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	first := run(firstCtx, githubBackend)
	arrive(t, arrived, first)

	if _, err := s.CheckAgent(t.Context(), githubBackend); !errors.Is(err, ErrAgentCheckRunning) {
		t.Errorf("a second check of the backend = %v; want ErrAgentCheckRunning", err)
	}
	otherCtx, cancelOther := context.WithCancel(t.Context())
	defer cancelOther()
	other := run(otherCtx, "acme-webhooks/second-agent")
	arrive(t, arrived, other) // the other backend's check runs beside the first

	cancelFirst()
	if r := <-first; r.check != nil || !errors.Is(r.err, context.Canceled) {
		t.Errorf("the cancelled check = %+v, %v; want its context's error", r.check, r.err)
	}
	cancelOther()
	<-other
	// The backend is free again: the next check runs, and is answered.
	ctx, cancel := context.WithCancel(t.Context())
	next := run(ctx, githubBackend)
	arrive(t, arrived, next)
	cancel()
	if r := <-next; errors.Is(r.err, ErrAgentCheckRunning) {
		t.Errorf("the check after a cancelled one = %v", r.err)
	}
}

// At most MaxAgentChecks run at once: one more is ErrTooManyAgentChecks until one ends.
func TestAgentChecksAtOnce(t *testing.T) {
	s := checkingSession(t, nil, "http://127.0.0.1:9", mapSecrets{})
	var releases []func()
	for i := range MaxAgentChecks {
		release, err := s.claimAgentCheck(fmt.Sprintf("ns/backend-%d", i))
		if err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
		releases = append(releases, release)
	}
	if _, err := s.claimAgentCheck("ns/one-more"); !errors.Is(err, ErrTooManyAgentChecks) {
		t.Errorf("a check past the bound = %v; want ErrTooManyAgentChecks", err)
	}
	releases[0]()
	release, err := s.claimAgentCheck("ns/one-more")
	if err != nil {
		t.Errorf("a check once one has ended = %v", err)
	} else {
		release()
	}
	for _, r := range releases[1:] {
		r()
	}
}

// cardAgent is an agent that answers every request with an agent card that the check takes: one that streams and lists a JSON-RPC
// interface. set changes the card, with the request it answers, before it is sent.
func cardAgent(t *testing.T, set func(card *a2a.AgentCard, r *http.Request)) *agentServer {
	t.Helper()
	return newAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		card := a2a.AgentCard{Name: "review-agent", Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: true},
			SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface("http://card.invalid/", a2a.TransportProtocolJSONRPC)}}
		set(&card, r)
		_ = json.NewEncoder(w).Encode(card)
	})
}

// What the agent chose to say reaches the answer cleared of the values the check read, and redacted as free text: an agent that puts
// the credentials it was sent in its card, with or without their scheme, in its name, its version, its description, its endpoint or a
// protocol version that the cause of the failure quotes, gets none of them back to the page, whatever their shape. A long name is cut
// at AgentTextWidth and marked.
func TestCheckAgentShapesWhatTheAgentSays(t *testing.T) {
	hexToken := strings.Repeat("0123456789abcdef", 4) // the shape of the recipe's own token (openssl rand -hex 32)
	bearer := func(r *http.Request) string { return r.Header.Get("Authorization") }
	bare := func(r *http.Request) string { return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") }
	for _, tc := range []struct {
		name  string
		token string
		set   func(card *a2a.AgentCard, r *http.Request)
	}{
		{"the header in the name", fakeAgentToken, func(c *a2a.AgentCard, r *http.Request) { c.Name = bearer(r) }},
		{"the bare token in the name", hexToken, func(c *a2a.AgentCard, r *http.Request) { c.Name = "agent " + bare(r) }},
		{"a JWT in the name", fakeAgentToken, func(c *a2a.AgentCard, r *http.Request) { c.Name = bare(r) }},
		{"the token in the version and description", hexToken, func(c *a2a.AgentCard, r *http.Request) {
			c.Version, c.Description = bare(r), bare(r)
		}},
		{"the token in the endpoint", hexToken, func(c *a2a.AgentCard, r *http.Request) {
			c.SupportedInterfaces[0] = a2a.NewAgentInterface("http://card.invalid/"+bare(r), a2a.TransportProtocolJSONRPC)
		}},
		{"the header in a protocol version nothing speaks", hexToken, func(c *a2a.AgentCard, r *http.Request) {
			c.SupportedInterfaces[0].ProtocolVersion = a2a.ProtocolVersion(bearer(r)) // the cause quotes it
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := cardAgent(t, tc.set)
			s := checkingSession(t, recipeFiles(t, "webhook-github"), agent.URL, mapSecrets{githubTokenFile: tc.token})
			got, err := s.CheckAgent(t.Context(), githubBackend)
			if err != nil {
				t.Fatal(err)
			}
			text := asJSON(t, got)
			if strings.Contains(text, tc.token) || agent.requests.Load() == 0 {
				t.Errorf("the answer holds the token, or the agent was not asked: %s", text)
			}
		})
	}

	t.Run("a long cause", func(t *testing.T) {
		agent := cardAgent(t, func(c *a2a.AgentCard, _ *http.Request) {
			c.SupportedInterfaces[0].ProtocolVersion = a2a.ProtocolVersion(strings.Repeat("version ", AgentCauseWidth))
		})
		s := checkingSession(t, recipeFiles(t, "webhook-github"), agent.URL, mapSecrets{githubTokenFile: fakeAgentToken})
		got, err := s.CheckAgent(t.Context(), githubBackend)
		if err != nil {
			t.Fatal(err)
		}
		if c := got.Report.Cause; len(c) > AgentCauseWidth+len(redact.Truncated) || !strings.HasSuffix(c, redact.Truncated) {
			t.Errorf("a cause of %d bytes: %q; want it cut at %d bytes and marked", len(c), c, AgentCauseWidth)
		}
	})

	// A name is cut at AgentTextWidth and back to its last white space, so that a secret that straddles the cut goes whole; one with no
	// white space before the cut leaves only the mark.
	for _, tc := range []struct{ name, want string }{
		{strings.Repeat("review agent ", 20), strings.TrimSpace(strings.Repeat("review agent ", 6)) + redact.Truncated},
		{strings.Repeat("n", 4*AgentTextWidth), redact.Truncated},
		{strings.Repeat("n", AgentTextWidth), strings.Repeat("n", AgentTextWidth)},
	} {
		t.Run(fmt.Sprintf("a name of %d bytes", len(tc.name)), func(t *testing.T) {
			agent := cardAgent(t, func(c *a2a.AgentCard, _ *http.Request) { c.Name = tc.name })
			s := checkingSession(t, recipeFiles(t, "webhook-github"), agent.URL, mapSecrets{githubTokenFile: fakeAgentToken})
			got, err := s.CheckAgent(t.Context(), githubBackend)
			if err != nil {
				t.Fatal(err)
			}
			if got.Report.Card == nil || got.Report.Card.Name != tc.want {
				t.Errorf("the card %+v; want the name %q", got.Report.Card, tc.want)
			}
		})
	}
}

// The answer names the revision of the set it checked: the set as it was when the check began.
func TestCheckAgentAnswersItsRevision(t *testing.T) {
	agent := cardAgent(t, func(*a2a.AgentCard, *http.Request) {})
	s := checkingSession(t, recipeFiles(t, "webhook-github"), agent.URL, mapSecrets{githubTokenFile: fakeAgentToken})
	if _, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: "chatconnection.yaml",
		Text: fileText(t, recipeFiles(t, "webhook-github"), "chatconnection.yaml") + "# changed\n"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.CheckAgent(t.Context(), githubBackend)
	if err != nil || got.Revision != 2 || got.Report.Reason != "OK" {
		t.Errorf("CheckAgent = %+v, %v; want revision 2 and OK", got, err)
	}

	// A change applied while a check starts: the answer's revision is that of the files it checked, whichever came first. The Binding is
	// renamed, so the answer says which files the check read; the race detector sees a revision read without the session's lock.
	files := recipeFiles(t, "webhook-github")
	renamed := replace(t, files, "binding.yaml", "name: github-reviews,", "name: renamed-reviews,")
	applied := make(chan error, 1)
	go func() {
		_, err := s.Apply(t.Context(), 2, Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: renamed}})
		applied <- err
	}()
	got, err = s.CheckAgent(t.Context(), githubBackend)
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{2: "acme-webhooks/github-reviews", 3: "acme-webhooks/renamed-reviews"}
	if err != nil || want[got.Revision] != got.Binding {
		t.Errorf("CheckAgent = %+v, %v; want revision 2 with github-reviews or 3 with renamed-reviews", got, err)
	}
}

// A backend that is not "namespace/name" is refused before it takes a place among the checks at once, and asks nothing of the set.
func TestCheckAgentRefusesABackendThatIsNoName(t *testing.T) {
	s := checkingSession(t, recipeFiles(t, "webhook-github"), "http://127.0.0.1:9", mapSecrets{})
	for i := range MaxAgentChecks {
		release, err := s.claimAgentCheck(fmt.Sprintf("ns/backend-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	for _, backend := range []string{"", "acme-webhooks", "/github-agent", "acme-webhooks/", "a/b/c", "acme-webhooks/github agent"} {
		if _, err := s.CheckAgent(t.Context(), backend); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "namespace/name") {
			t.Errorf("CheckAgent(%q) = %v; want ErrRefused before the bound on checks at once", backend, err)
		}
	}
}

// closedURL is a loopback URL where nothing listens: a connection to it is refused.
func closedURL(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := "http://" + l.Addr().String()
	_ = l.Close()
	return u
}

// clear replaces each value read once, in one pass, the longest first: a short value does not rewrite the mark a longer one left, nor
// the mark of its own, and a value read twice is kept once.
func TestClearReplacesEachValueOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values []string
		in     string
		want   string
	}{
		{"a one-byte value", []string{"e"}, "review agent here", "r[redacted]vi[redacted]w ag[redacted]nt h[redacted]r[redacted]"},
		{"a value that starts another", []string{"abc", "abcdef"}, "name abcdef and abc", "name [redacted] and [redacted]"},
		{"a value inside another", []string{"abc", "xxabcyy"}, "xxabcyy abc", "[redacted] [redacted]"},
		{"a value read twice", []string{"abc", "abc"}, "abc", "[redacted]"},
		{"a value of the mark's own letters", []string{"d", "redacted"}, "redacted d", "[redacted] [redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secrets := mapSecrets{}
			r := &readSecrets{SecretReader: secrets}
			for i, v := range tc.values {
				secrets[fmt.Sprintf("ns/s%d/token", i)] = v
				if _, err := r.Value(t.Context(), "ns", fmt.Sprintf("s%d", i), "token"); err != nil {
					t.Fatal(err)
				}
			}
			if got := r.clear(tc.in); got != tc.want {
				t.Errorf("clear(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// A value split by a character that normalizing deletes, such as a zero-width space, is cleared once the name is normalized, and is not
// shown joined.
func TestCheckAgentClearsANameNormalized(t *testing.T) {
	const value = "probe-value-41"
	agent := cardAgent(t, func(c *a2a.AgentCard, _ *http.Request) { c.Name = "agent " + value[:5] + "\u200b" + value[5:] })
	s := checkingSession(t, recipeFiles(t, "webhook-github"), agent.URL, mapSecrets{githubTokenFile: value})
	got, err := s.CheckAgent(t.Context(), githubBackend)
	if err != nil {
		t.Fatal(err)
	}
	if got.Report.Card == nil || got.Report.Card.Name != "agent [redacted]" {
		t.Errorf("the card %+v; want the name \"agent [redacted]\"", got.Report.Card)
	}
}

// The answer never tells whether a string the set chose equals a value the check read from a Secret: a Binding, or the Secret behind a
// header, named after the token's value is answered as one named anything else of the same length, but for the name itself. The page
// writes the set, and the Secrets are not the page's to learn, a guess at a time.
func TestCheckAgentIsNoOracleForASecret(t *testing.T) {
	const value, other = "probe-value-41", "other-value-41" // a fake token that is also a name Kubernetes takes
	notACard := newAgentServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) })
	closed := closedURL(t)
	for _, tc := range []struct {
		name     string
		agentURL string
		files    func(t *testing.T, guess string) []config.File
	}{
		{"a Binding named after it, at a closed port", closed, bindingNamed},
		{"a Binding named after it, with an answer that is no card", notACard.URL, bindingNamed},
		{"a header's Secret named after it", closed, func(t *testing.T, guess string) []config.File {
			files := recipeFiles(t, "webhook-github")
			return withText(files, "agentbackend.yaml", fileText(t, files, "agentbackend.yaml")+
				"  headers:\n  - name: X-Probe\n    valueSecretRef: {name: "+guess+"}\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := func(guess string) string {
				s := checkingSession(t, tc.files(t, guess), tc.agentURL, mapSecrets{githubTokenFile: value})
				got, err := s.CheckAgent(t.Context(), githubBackend)
				return strings.ReplaceAll(fmt.Sprint(err)+asJSON(t, got), guess, "<guess>")
			}
			if hit, miss := answer(value), answer(other); hit != miss {
				t.Errorf("the answer for a name that is the token's value differs from one for another name:\n%s\n%s", hit, miss)
			}
		})
	}
}

// bindingNamed is the webhook-github recipe with its Binding named name.
func bindingNamed(t *testing.T, name string) []config.File {
	t.Helper()
	files := recipeFiles(t, "webhook-github")
	return withText(files, "binding.yaml", replace(t, files, "binding.yaml", "name: github-reviews,", "name: "+name+","))
}

// An AgentBackend added on the page has no Binding: its plan names none, and its check is refused for that, until a Binding added on
// it makes the plan name that Binding.
func TestAgentPlanOfAnAddedBackend(t *testing.T) {
	const added = "AgentBackend/acme-webhooks/second-agent"
	s := checkingSession(t, recipeFiles(t, "webhook-github"), "http://127.0.0.1:9", mapSecrets{})
	rev, err := s.Apply(t.Context(), 1, Change{Add: &Add{Kind: kindAgentBackend, Variant: "a2a", Name: "second-agent", Namespace: "acme-webhooks"}})
	if err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, added, ""); st.Open == nil || st.Open.Agent == nil || st.Open.Agent.Binding != "" || len(st.Open.Agent.SecretFiles) != 0 {
		t.Fatalf("the added backend's plan: %+v", st.Open)
	}
	if _, err := s.CheckAgent(t.Context(), "acme-webhooks/second-agent"); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "no Binding uses this backend") {
		t.Errorf("the check of the added backend = %v; want ErrRefused, no Binding uses it", err)
	}

	if _, err := s.Apply(t.Context(), rev, Change{Add: &Add{Kind: kindBinding, Variant: "a2a", Name: "second-reviews", Connection: githubConnection, Backend: added}}); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, added, ""); st.Open == nil || st.Open.Agent == nil || st.Open.Agent.Binding != "acme-webhooks/second-reviews" {
		t.Errorf("the plan once a Binding is added on the backend: %+v", st.Open.Agent)
	}
}
