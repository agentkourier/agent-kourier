package tryout_test

import (
	"bufio"
	"context"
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
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// fakeToken is the test's bearer token: a fake constant.
const fakeToken = "test-token-not-a-secret"

// The Binding of the webhook-github recipe, and the file of its token as the secrets reader is asked for it.
const (
	githubBinding = "acme-webhooks/github-reviews"
	githubToken   = "acme-webhooks/github-review-agent-bearer/token"
)

// secrets is a SecretReader of values by "namespace/name/key", which counts its reads. A missing one is config.ErrSecretNotFound,
// as the mounted reader says; one in refused is the reader's ErrSecretFile.
type secrets struct {
	values  map[string]string
	refused map[string]bool
	reads   atomic.Int32
}

// Value implements identity.SecretReader.
func (s *secrets) Value(_ context.Context, namespace, name, key string) (secret.Value, error) {
	s.reads.Add(1)
	file := namespace + "/" + name + "/" + key
	if s.refused[file] {
		return secret.Value{}, fmt.Errorf("secret file <secrets>/%s has mode 0644: %w", file, tryout.ErrSecretFile)
	}
	v, ok := s.values[file]
	if !ok {
		return secret.Value{}, fmt.Errorf("secret %s/%s: %w", namespace, name, config.ErrSecretNotFound)
	}
	return secret.New(v), nil
}

// agentServer is an A2A agent that serves its card to a request that carries the token, and counts the requests.
type agentServer struct {
	*httptest.Server
	requests atomic.Int32
	auth     atomic.Value // the last Authorization header
	header   atomic.Value // the last X-Team header
}

// newAgent serves the card of an agent, streaming or not, to a request with fakeToken, or none when token is empty.
func newAgent(t *testing.T, streaming bool, token string) *agentServer {
	t.Helper()
	a := &agentServer{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.requests.Add(1)
		a.auth.Store(r.Header.Get("Authorization"))
		a.header.Store(r.Header.Get("X-Team"))
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/.well-known/agent-card.json" {
			http.NotFound(w, r)
			return
		}
		card := a2a.AgentCard{Name: "github-review-agent", Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: streaming},
			SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface("http://card.invalid/", a2a.TransportProtocolJSONRPC)}}
		_ = json.NewEncoder(w).Encode(card)
	}))
	t.Cleanup(a.Close)
	return a
}

// withFile is files with the file called name replaced by data.
func withFile(files []config.File, name, data string) []config.File {
	out := make([]config.File, 0, len(files))
	for _, f := range files {
		if f.Name != name {
			out = append(out, f)
		}
	}
	return append(out, config.File{Name: name, Data: []byte(data)})
}

// edit is files with old replaced by repl in the file called name, which must hold it.
func edit(t *testing.T, files []config.File, name, old, repl string) []config.File {
	t.Helper()
	for _, f := range files {
		if f.Name == name {
			if !strings.Contains(string(f.Data), old) {
				t.Fatalf("%s does not hold %q", name, old)
			}
			return withFile(files, name, strings.Replace(string(f.Data), old, repl, 1))
		}
	}
	t.Fatalf("no file %s", name)
	return nil
}

// CheckAgent fetches the card with the Binding's own token from the URL that replaces the AgentBackend's, and reports the broker's
// reason and message, the card's name and the endpoint the dialect connected to.
func TestCheckAgentFetchesTheCardWithTheBindingsToken(t *testing.T) {
	agent := newAgent(t, true, fakeToken)
	s := &secrets{values: map[string]string{githubToken: fakeToken}}
	got, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: configFiles(t, githubRecipe), Binding: githubBinding, Secrets: s, AgentURL: agent.URL})
	if err != nil {
		t.Fatal(err)
	}
	file := githubToken
	want := &tryout.AgentReport{Checked: true, URL: agent.URL, URLReplaced: true, BackendURL: "http://github-review-agent.github-agent.svc.cluster.local:8080",
		TokenFile: &file, Reason: "OK", Message: got.Message, Card: &tryout.CardReport{Name: "github-review-agent", URL: agent.URL}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CheckAgent = %+v (card %+v);\nwant %+v (card %+v)", got, got.Card, want, want.Card)
	}
	if a := agent.auth.Load(); a != "Bearer "+fakeToken {
		t.Errorf("the agent got Authorization %q, want the Binding's token", a)
	}
}

// Examples 12 and 13 are Run's report with the agent check's beside it.
func TestCheckAgentGoldens(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"12-agent-ok", fakeToken},
		{"13-agent-401", "another-test-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := newAgent(t, true, tc.token)
			files := configFiles(t, githubRecipe)
			r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Binding: githubBinding, Input: body(t, "pr.json", eventHeader...)})
			if err != nil {
				t.Fatal(err)
			}
			r.Agent, err = tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, Binding: githubBinding,
				Secrets: &secrets{values: map[string]string{githubToken: fakeToken}}, AgentURL: agent.URL})
			if err != nil {
				t.Fatal(err)
			}
			// The port of the test's agent changes from run to run; the example's is 8080.
			r.Agent.URL = strings.Replace(r.Agent.URL, agent.URL, "http://127.0.0.1:8080", 1)
			if r.Agent.Card != nil {
				r.Agent.Card.URL = strings.Replace(r.Agent.Card.URL, agent.URL, "http://127.0.0.1:8080", 1)
			}
			golden(t, tc.name, r)
		})
	}
}

// Each failure of the check is the broker's reason and message, less the pointer to the operator's log, and a request that failed
// carries its cause, which is what that log has.
func TestCheckAgentFailures(t *testing.T) {
	t.Parallel()
	files := configFiles(t, githubRecipe)
	check := func(t *testing.T, url string, s *secrets) *tryout.AgentReport {
		t.Helper()
		got, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, Binding: githubBinding, Secrets: s, AgentURL: url})
		if err != nil {
			t.Fatal(err)
		}
		if got.Card != nil {
			t.Errorf("card = %+v on a failed check", got.Card)
		}
		return got
	}
	good := func() *secrets { return &secrets{values: map[string]string{githubToken: fakeToken}} }

	t.Run("a token the agent rejects", func(t *testing.T) {
		t.Parallel()
		got := check(t, newAgent(t, true, "another-test-token").URL, good())
		if got.Reason != "CredentialsRejected" || got.Message != "the backend answered 401" {
			t.Errorf("got %s: %s", got.Reason, got.Message)
		}
	})
	t.Run("no token file", func(t *testing.T) {
		t.Parallel()
		agent := newAgent(t, true, fakeToken)
		got := check(t, agent.URL, &secrets{})
		if got.Reason != "CredentialsUnreadable" || got.Message != `the token Secret "github-review-agent-bearer" does not exist in namespace acme-webhooks` ||
			got.UnreadableFile == nil || *got.UnreadableFile != githubToken {
			t.Errorf("got %s: %s, unreadable %v; want the token file %s", got.Reason, got.Message, got.UnreadableFile, githubToken)
		}
		if n := agent.requests.Load(); n != 0 {
			t.Errorf("the agent got %d requests with no token to send", n)
		}
	})
	t.Run("an agent that hangs", func(t *testing.T) {
		t.Parallel()
		hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		t.Cleanup(hang.Close)
		got := check(t, hang.URL, good())
		if got.Reason != "Unreachable" || got.Message != "the backend did not answer in time" {
			t.Errorf("got %s: %s", got.Reason, got.Message)
		}
	})
	t.Run("no agent listening", func(t *testing.T) {
		t.Parallel()
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		_ = l.Close()
		got := check(t, "http://"+addr, good())
		if got.Reason != "Unreachable" || got.Message != "the request for the agent card failed" ||
			!strings.Contains(got.Cause, "dial tcp "+addr+": connect: connection refused") {
			t.Errorf("got %s: %s (cause %q)", got.Reason, got.Message, got.Cause)
		}
	})
	t.Run("an agent that does not stream", func(t *testing.T) {
		t.Parallel()
		got := check(t, newAgent(t, false, fakeToken).URL, good())
		if got.Reason != "StreamingUnsupported" || got.Message != "the agent card does not advertise streaming" {
			t.Errorf("got %s: %s", got.Reason, got.Message)
		}
	})
	t.Run("a redirect to another host sends it nothing", func(t *testing.T) {
		t.Parallel()
		other := newAgent(t, true, "")
		redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
		}))
		t.Cleanup(redirect.Close)
		got := check(t, redirect.URL, good())
		if got.Reason == "OK" || got.Message != "the backend answered 302" {
			t.Errorf("got %s: %s", got.Reason, got.Message)
		}
		if n := other.requests.Load(); n != 0 {
			t.Errorf("the host redirected to got %d requests", n)
		}
	})
}

// A Binding with no tokenSecretRef is checked with no secrets at all, and sends no token.
func TestCheckAgentWithNoToken(t *testing.T) {
	agent := newAgent(t, true, "")
	files := edit(t, configFiles(t, githubRecipe), "binding.yaml", "    tokenSecretRef: {name: github-review-agent-bearer}\n", "")
	got, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, AgentURL: agent.URL})
	if err != nil {
		t.Fatal(err)
	}
	if got.Reason != "OK" || got.TokenFile != nil || got.Card == nil {
		t.Errorf("CheckAgent = %+v", got)
	}
	if a := agent.auth.Load(); a != "" {
		t.Errorf("the agent got Authorization %q; want none", a)
	}
}

// A header Secret of the AgentBackend is read from the backend's namespace, the Binding's or another, and sent.
func TestCheckAgentReadsHeaderSecretsInTheBackendsNamespace(t *testing.T) {
	header := "  headers:\n    - {name: X-Team, valueSecretRef: {name: team-header}}\n"
	for _, tc := range []struct {
		name, namespace string
		files           func(t *testing.T, files []config.File) []config.File
	}{
		{"the Binding's namespace", "acme-webhooks", func(t *testing.T, files []config.File) []config.File {
			return edit(t, files, "agentbackend.yaml", "  dialect: a2a\n", "  dialect: a2a\n"+header)
		}},
		{"another namespace", "agents", func(t *testing.T, files []config.File) []config.File {
			files = edit(t, files, "agentbackend.yaml", "namespace: acme-webhooks}", "namespace: agents}")
			files = edit(t, files, "agentbackend.yaml", "  dialect: a2a\n", "  dialect: a2a\n  allowedNamespaces: [acme-webhooks]\n"+header)
			return edit(t, files, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: github-agent, namespace: agents}")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := newAgent(t, true, fakeToken)
			files := tc.files(t, configFiles(t, githubRecipe))
			file := tc.namespace + "/team-header/token"
			s := &secrets{values: map[string]string{githubToken: fakeToken, file: "team-a"}}
			got, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, Binding: githubBinding, Secrets: s, AgentURL: agent.URL})
			if err != nil {
				t.Fatal(err)
			}
			if got.Reason != "OK" || agent.header.Load() != "team-a" || got.UnreadableFile != nil {
				t.Errorf("CheckAgent = %s: %s; the agent got X-Team %q", got.Reason, got.Message, agent.header.Load())
			}

			// Without it the check is the broker's: it names a Secret of the Binding's own namespace, and nothing of another's.
			delete(s.values, file)
			got, err = tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, Binding: githubBinding, Secrets: s, AgentURL: agent.URL})
			if err != nil {
				t.Fatal(err)
			}
			want := `the Secret "team-header" behind header "X-Team" of the AgentBackend does not exist in namespace acme-webhooks`
			if tc.namespace != "acme-webhooks" {
				want = "a Secret behind a header of the AgentBackend cannot be read"
			}
			// try names the file it looked for, in any namespace: the files are the caller's own.
			if got.Reason != "CredentialsUnreadable" || got.Message != want || got.UnreadableFile == nil || *got.UnreadableFile != file {
				t.Errorf("without the header Secret: %s: %s, unreadable %v; want %s and %s", got.Reason, got.Message, got.UnreadableFile, want, file)
			}
		})
	}
}

// A request the check cannot run is an InputError, and the agent gets nothing: an AgentURL that is not a loopback URL, a Binding
// that reads a Secret with no reader, and a Secret file the reader refuses.
func TestCheckAgentRefusesARequestItCannotRun(t *testing.T) {
	agent := newAgent(t, true, fakeToken)
	files := configFiles(t, githubRecipe)
	good := &secrets{values: map[string]string{githubToken: fakeToken}}
	for _, tc := range []struct {
		name string
		req  tryout.AgentRequest
		want []tryout.Problem
	}{
		{"a host that is not loopback", tryout.AgentRequest{Secrets: good, AgentURL: "https://agent.staging.example.com"},
			[]tryout.Problem{{Part: tryout.PartAgentURL, Message: "it must name a loopback host (127.0.0.1, ::1 or localhost), not agent.staging.example.com"}}},
		{"a name that only starts as loopback", tryout.AgentRequest{Secrets: good, AgentURL: "http://127.0.0.1.nip.io:8080"},
			[]tryout.Problem{{Part: tryout.PartAgentURL, Message: "it must name a loopback host (127.0.0.1, ::1 or localhost), not 127.0.0.1.nip.io"}}},
		{"credentials", tryout.AgentRequest{Secrets: good, AgentURL: "http://user:pass@127.0.0.1:8080"},
			[]tryout.Problem{{Part: tryout.PartAgentURL, Message: "it must have no credentials, query or fragment"}}},
		{"a query", tryout.AgentRequest{Secrets: good, AgentURL: "http://[::1]:8080/?a=b"},
			[]tryout.Problem{{Part: tryout.PartAgentURL, Message: "it must have no credentials, query or fragment"}}},
		{"another scheme", tryout.AgentRequest{Secrets: good, AgentURL: "ftp://localhost"},
			[]tryout.Problem{{Part: tryout.PartAgentURL, Message: "it must be an http or https URL with a host"}}},
		{"no secrets for a Binding that reads one", tryout.AgentRequest{AgentURL: agent.URL},
			[]tryout.Problem{{Part: tryout.PartSecrets, Message: "the Binding reads Secret acme-webhooks/github-review-agent-bearer, and no secrets were given", SecretFile: githubToken}}},
		{"a secret file the reader refuses", tryout.AgentRequest{Secrets: &secrets{refused: map[string]bool{githubToken: true}}, AgentURL: agent.URL},
			[]tryout.Problem{{Part: tryout.PartSecrets, Message: "secret file <secrets>/acme-webhooks/github-review-agent-bearer/token has mode 0644: " + tryout.ErrSecretFile.Error(), SecretFile: githubToken}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.Config, tc.req.Binding = files, githubBinding
			got, err := tryout.CheckAgent(t.Context(), tc.req)
			var ie *tryout.InputError
			if !errors.As(err, &ie) || !reflect.DeepEqual(ie.Problems, tc.want) {
				t.Errorf("CheckAgent = %+v, %v; want the problems %+v", got, err, tc.want)
			}
		})
	}
	if n := agent.requests.Load(); n != 0 {
		t.Errorf("the agent got %d requests", n)
	}
}

// With no reader, each Secret the Binding's identity reads is a problem of its own with the file it would be read from: the token's, in
// the Binding's namespace and under the default key, and a header's, in the AgentBackend's and under the key its reference names.
func TestCheckAgentNamesTheFileOfEachMissingSecret(t *testing.T) {
	files := edit(t, configFiles(t, githubRecipe), "agentbackend.yaml", "namespace: acme-webhooks}", "namespace: agents}")
	files = edit(t, files, "agentbackend.yaml", "  dialect: a2a\n",
		"  dialect: a2a\n  allowedNamespaces: [acme-webhooks]\n  headers:\n    - {name: X-Team, valueSecretRef: {name: team-header, key: value}}\n")
	files = edit(t, files, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: github-agent, namespace: agents}")
	_, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, Binding: githubBinding})
	var ie *tryout.InputError
	if !errors.As(err, &ie) {
		t.Fatalf("CheckAgent = %v; want an *InputError", err)
	}
	want := []tryout.Problem{
		{Part: tryout.PartSecrets, Message: "the Binding reads Secret acme-webhooks/github-review-agent-bearer, and no secrets were given", SecretFile: githubToken},
		{Part: tryout.PartSecrets, Message: "the Binding reads Secret agents/team-header, and no secrets were given", SecretFile: "agents/team-header/value"},
	}
	if !reflect.DeepEqual(ie.Problems, want) {
		t.Errorf("problems = %+v; want %+v", ie.Problems, want)
	}
}

// CheckAgent keeps no state: checks at once each get their own answer.
func TestCheckAgentConcurrently(t *testing.T) {
	ok, rejecting := newAgent(t, true, fakeToken), newAgent(t, true, "another-test-token")
	files := configFiles(t, githubRecipe)
	errs := make(chan error, 16)
	for i := range 16 {
		go func() {
			url, want := ok.URL, "OK"
			if i%2 == 1 {
				url, want = rejecting.URL, "CredentialsRejected"
			}
			got, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, Binding: githubBinding,
				Secrets: &secrets{values: map[string]string{githubToken: fakeToken}}, AgentURL: url})
			switch {
			case err != nil:
				errs <- err
			case got.Reason != want:
				errs <- fmt.Errorf("check %d: %s, want %s", i, got.Reason, want)
			default:
				errs <- nil
			}
		}()
	}
	for range 16 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// LoopbackProblem takes an http or https URL of a loopback host, with any port and path, and says what is wrong with anything else:
// the rule CheckAgent holds AgentURL to.
func TestLoopbackProblem(t *testing.T) {
	const (
		notURL   = "it must be an http or https URL with a host"
		noExtras = "it must have no credentials, query or fragment"
	)
	for _, tc := range []struct{ url, want string }{
		{"http://127.0.0.1:8080", ""},
		{"https://localhost", ""},
		{"http://[::1]:9000/api/a2a/agents/x", ""},
		{"https://agent.staging.example.com", "it must name a loopback host (127.0.0.1, ::1 or localhost), not agent.staging.example.com"},
		{"http://127.0.0.2:8080", "it must name a loopback host (127.0.0.1, ::1 or localhost), not 127.0.0.2"},
		{"http://localhost.example.com", "it must name a loopback host (127.0.0.1, ::1 or localhost), not localhost.example.com"},
		{"http://user:pass@127.0.0.1:8080", noExtras},
		{"http://user@localhost", noExtras},
		{"http://127.0.0.1:8080/?a=b", noExtras},
		{"http://127.0.0.1:8080/?", noExtras},
		{"http://127.0.0.1:8080/#here", noExtras},
		{"ftp://localhost", notURL},
		{"file:///etc/hosts", notURL},
		{"127.0.0.1:8080", notURL},
		{"", notURL},
		{"http://", notURL},
	} {
		if got := tryout.LoopbackProblem(tc.url); got != tc.want {
			t.Errorf("LoopbackProblem(%q) = %q; want %q", tc.url, got, tc.want)
		}
	}
}

// An agent that puts what it was sent in its answer gets none of it into the report, whatever its shape, and whatever part of the answer
// an error quotes: the card's name, a card nothing can use, an answer that is no HTTP, or a trailer. The names that the
// config chose stay in a cause, so that a report does not tell whether one of them is a Secret's value.
func TestCheckAgentClearsTheAgentsWords(t *testing.T) {
	const value = `probe"value-41` // a fake token with no shape the redaction knows, and a quote, which an error escapes
	card := func(name, version string) string {
		data, err := json.Marshal(a2a.AgentCard{Name: name, Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: true},
			SupportedInterfaces: []*a2a.AgentInterface{{URL: "http://card.invalid/", ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.ProtocolVersion(version)}}})
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(data), data)
	}
	files := configFiles(t, githubRecipe)
	for _, tc := range []struct {
		name   string
		answer string
		want   string // in the report's name or cause, or in the error of a failure the check cannot place
	}{
		{"the card's name", card("agent "+value, "1.0"), "agent [redacted]"},
		{"a protocol version nothing speaks", card("agent", value), "binding " + githubBinding + ": create agent client: agent card is invalid: "},
		{"a value the cut goes through", card("agent", strings.Repeat("9", 145)+value+strings.Repeat("9 ", 90)), "(truncated)"},
		{"an answer that is no HTTP", value + "\r\n\r\n", `malformed HTTP response "[redacted]"`},
		{"a trailer that is none", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n" + value + "\r\n\r\n", "[redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := rawAgent(t, tc.answer)
			got, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: files, Binding: githubBinding,
				Secrets: &secrets{values: map[string]string{githubToken: value}}, AgentURL: url})
			text := fmt.Sprint(err)
			if err == nil {
				text = got.Cause
				if got.Card != nil {
					text = got.Card.Name
				}
			}
			if !strings.Contains(text, tc.want) || strings.Contains(text, "probe") || strings.Contains(text, "value-41") {
				t.Errorf("the report says %q; want %q in it, and nothing of the token", text, tc.want)
			}
		})
	}
}

// rawAgent is the URL of a server that answers each connection with answer, byte for byte, and closes it.
func rawAgent(t *testing.T, answer string) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = http.ReadRequest(bufio.NewReader(c))
			_, _ = c.Write([]byte(answer))
			_ = c.Close()
		}
	}()
	return "http://" + l.Addr().String()
}
