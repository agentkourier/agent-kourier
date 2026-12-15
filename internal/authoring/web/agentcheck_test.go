package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/authoring"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/secret"
	"github.com/agentkourier/agent-kourier/internal/telemetry"
	"github.com/agentkourier/agent-kourier/test/stubagent"
)

// The webhook-github recipe's AgentBackend, and the body of a check of it.
const (
	githubBackend = "acme-webhooks/github-agent"
	checkBody     = `{"backend": "` + githubBackend + `"}`
)

// fakeAgentToken is the value of the test's token Secret: a fake, unsigned JWT with an email claim, the shape the stub agent takes. It
// is built, not written out, so that no literal beside the word token reads as a key.
var fakeAgentToken = "none." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"page-check@example.test"}`)) + "."

// tokenSecret reads the recipe's token Secret, whose value is fakeAgentToken, and no other.
type tokenSecret struct{}

// Value implements identity.SecretReader.
func (tokenSecret) Value(_ context.Context, namespace, name, key string) (secret.Value, error) {
	if namespace+"/"+name+"/"+key != "acme-webhooks/github-review-agent-bearer/token" {
		return secret.Value{}, fmt.Errorf("secret %s/%s: %w", namespace, name, config.ErrSecretNotFound)
	}
	return secret.New(fakeAgentToken), nil
}

// The call answers what the session's check gives: its AgentCheck, 409 for a backend whose check runs, 429 past the checks at once,
// 422 for a refusal, each of those three with {"error"}; 404 when the session offers no check, and 500 with the fixed text for any other
// error. The backend is the session's as the page named it.
func TestAgentCheckAnswers(t *testing.T) {
	report := &authoring.AgentCheck{Revision: 3, Binding: "acme-webhooks/github-reviews", Report: &tryout.AgentReport{Checked: true, Reason: "OK"}}
	for _, tc := range []struct {
		name   string
		check  *authoring.AgentCheck
		err    error
		status int
		body   string
	}{
		{"a report", report, nil, http.StatusOK, `{"revision":3,"binding":"acme-webhooks/github-reviews","report":{"checked":true,"turnSent":false,"url":"","urlReplaced":false,"backendURL":"","tokenFile":null,"unreadableFile":null,"reason":"OK","message":"","cause":"","card":null}}` + "\n"},
		{"a check of the backend running", nil, authoring.ErrAgentCheckRunning, http.StatusConflict, `{"error":"` + authoring.ErrAgentCheckRunning.Error() + `"}` + "\n"},
		{"too many checks", nil, authoring.ErrTooManyAgentChecks, http.StatusTooManyRequests, `{"error":"` + authoring.ErrTooManyAgentChecks.Error() + `"}` + "\n"},
		{"a refusal", nil, fmt.Errorf("check the agent: %w: no Binding uses this backend", authoring.ErrRefused), http.StatusUnprocessableEntity,
			`{"error":"check the agent: refused: no Binding uses this backend"}` + "\n"},
		{"no check offered", nil, authoring.ErrNoAgentCheck, http.StatusNotFound, textNotFound},
		{"a failure", nil, errors.New("boom"), http.StatusInternalServerError, textFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{agentCheck: true, check: tc.check, checkErr: tc.err}
			w := serve(newHandler(t, s), request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody)))
			if w.Code != tc.status || w.Body.String() != tc.body {
				t.Errorf("%d %q; want %d %q", w.Code, w.Body.String(), tc.status, tc.body)
			}
			if s.backend != githubBackend {
				t.Errorf("the session was asked for %q", s.backend)
			}
			checkSecurityHeaders(t, tc.name, w.Result().Header)
		})
	}
}

// Without the check offered, its call is no call: 404 with the fixed text, before its method and its body are looked at, and the
// session is not asked. The guards before the call still answer first.
func TestAgentCheckNotOffered(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r *http.Request)
		want  int
	}{
		{"a check", func(*http.Request) {}, http.StatusNotFound},
		{"another method", func(r *http.Request) { r.Method = http.MethodGet }, http.StatusNotFound},
		{"a body that is not JSON", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusNotFound},
		{"no token", func(r *http.Request) { r.Header.Del(TokenHeader) }, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{}
			r := request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody))
			tc.setup(r)
			w := serve(newHandler(t, s), r)
			want := textNotFound
			if tc.want == http.StatusForbidden {
				want = textForbidden
			}
			if w.Code != tc.want || w.Body.String() != want || s.calls != 0 {
				t.Errorf("%d %q, %d calls; want %d %q and none", w.Code, w.Body.String(), s.calls, tc.want, want)
			}
		})
	}
}

// The call is behind every guard of the API, and its body names a backend and nothing else: an address, a Secret, a namespace or a file
// in it is refused with 400, as is anything that is not one JSON object. The session is asked nothing.
func TestAgentCheckGuards(t *testing.T) {
	big := strings.NewReader(`{"backend": "` + strings.Repeat("a", MaxRequestBytes) + `"}`)
	for _, tc := range []struct {
		name  string
		setup func(r *http.Request)
		want  int
	}{
		{"a wrong token", func(r *http.Request) { r.Header.Set(TokenHeader, strings.Repeat("0", 64)) }, http.StatusForbidden},
		{"no token", func(r *http.Request) { r.Header.Del(TokenHeader) }, http.StatusForbidden},
		{"another Origin", func(r *http.Request) { r.Header.Set("Origin", "http://attacker.example") }, http.StatusForbidden},
		{"Origin null", func(r *http.Request) { r.Header.Set("Origin", "null") }, http.StatusForbidden},
		{"another Host", func(r *http.Request) { r.Host = "attacker.example:4242" }, http.StatusForbidden},
		{"GET", func(r *http.Request) { r.Method = http.MethodGet }, http.StatusMethodNotAllowed},
		{"OPTIONS", func(r *http.Request) { r.Method = http.MethodOptions }, http.StatusMethodNotAllowed},
		{"a form", func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, http.StatusUnsupportedMediaType},
		{"text", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusUnsupportedMediaType},
		{"a body past the cap", func(r *http.Request) { r.Body, r.ContentLength = noCloser{big}, -1 }, http.StatusRequestEntityTooLarge},
		{"a query", func(r *http.Request) { r.URL.RawQuery = "url=http://attacker.example" }, http.StatusBadRequest},
		{"not JSON", func(r *http.Request) { r.Body = noCloser{strings.NewReader("backend=" + githubBackend)} }, http.StatusBadRequest},
		{"an address", func(r *http.Request) {
			r.Body = noCloser{strings.NewReader(`{"backend": "` + githubBackend + `", "url": "http://attacker.example"}`)}
		}, http.StatusBadRequest},
		{"a Secret", func(r *http.Request) {
			r.Body = noCloser{strings.NewReader(`{"backend": "` + githubBackend + `", "secret": "kube-system/admin"}`)}
		}, http.StatusBadRequest},
		{"a namespace", func(r *http.Request) {
			r.Body = noCloser{strings.NewReader(`{"backend": "` + githubBackend + `", "namespace": "kube-system"}`)}
		}, http.StatusBadRequest},
		{"a file", func(r *http.Request) {
			r.Body = noCloser{strings.NewReader(`{"backend": "` + githubBackend + `", "file": "../../etc/passwd"}`)}
		}, http.StatusBadRequest},
		{"the backend twice", func(r *http.Request) {
			r.Body = noCloser{strings.NewReader(`{"backend": "a/b", "backend": "` + githubBackend + `"}`)}
		}, http.StatusBadRequest},
		{"a backend that is no string", func(r *http.Request) { r.Body = noCloser{strings.NewReader(`{"backend": {"url": "x"}}`)} }, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{agentCheck: true}
			r := request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody))
			tc.setup(r)
			w := serve(newHandler(t, s), r)
			if w.Code != tc.want || s.calls != 0 {
				t.Errorf("%d %q, %d calls of the session; want %d and none", w.Code, w.Body.String(), s.calls, tc.want)
			}
		})
	}
}

// agentSession is a session over the webhook-github recipe whose AgentBackend names backendURL, offering the check against agentURL
// with the recipe's token Secret.
func agentSession(t *testing.T, backendURL, agentURL string) *authoring.Session {
	t.Helper()
	r, ok := recipes.Lookup("webhook-github")
	if !ok {
		t.Fatal("no recipe webhook-github")
	}
	files := make([]config.File, len(r.Files))
	copy(files, r.Files)
	for i, f := range files {
		if f.Name == "agentbackend.yaml" {
			files[i].Data = []byte(strings.Replace(string(f.Data), "http://github-review-agent.github-agent.svc.cluster.local:8080", backendURL, 1))
		}
	}
	s, err := authoring.New(files, authoring.Options{Agent: &authoring.AgentOptions{URL: agentURL, Secrets: tokenSecret{}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// loggedHandler is the handler of s with its log on a buffer, through the broker's handler as the command's is.
func loggedHandler(t *testing.T, s Session) (*Handler, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	h, err := New(s, Options{Port: testPort, Token: testToken, Log: slog.New(telemetry.NewJSONHandler(&log, slog.LevelInfo))})
	if err != nil {
		t.Fatal(err)
	}
	return h, &log
}

// The check of a real session reaches the stub agent at the --agent-url with the Binding's token, which the stub requires, and never
// the URL the AgentBackend names; no answer and no line of the log holds the token's value. The State shows the address and the Secret
// before the check.
func TestAgentCheckAgainstTheStub(t *testing.T) {
	stub := stubagent.New(stubagent.WithRequiredAuth())
	t.Cleanup(stub.Close)
	stub.Agent("acme-webhooks", "github-agent")
	agentURL := stub.AgentURL("acme-webhooks", "github-agent")
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the AgentBackend's own URL was called")
	}))
	t.Cleanup(other.Close)
	h, log := loggedHandler(t, agentSession(t, other.URL, agentURL))

	w := serve(h, request(http.MethodGet, "/api/state?open=AgentBackend/"+githubBackend, nil))
	st := stateOf(t, w, http.StatusOK)
	if !st.AgentCheck || st.Open.Agent == nil || st.Open.Agent.URL != agentURL || st.Open.Agent.Binding != "acme-webhooks/github-reviews" ||
		len(st.Open.Agent.SecretFiles) != 1 || st.Open.Agent.SecretFiles[0] != "acme-webhooks/github-review-agent-bearer/token" {
		t.Errorf("the State's plan: agentCheck %v, %+v", st.AgentCheck, st.Open.Agent)
	}
	answers := []string{w.Body.String()}

	w = serve(h, request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody)))
	answers = append(answers, w.Body.String())
	var got authoring.AgentCheck
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %q: %v", w.Code, w.Body.String(), err)
	}
	if got.Revision != st.Revision || got.Report.Reason != "OK" || got.Report.Card == nil || got.Report.URL != agentURL ||
		got.Report.BackendURL != other.URL {
		t.Errorf("the answer of revision %d, the State's %d; the report %+v", got.Revision, st.Revision, got.Report)
	}
	for body, want := range map[string]string{
		`{"backend": "acme-webhooks/nothing"}`: "no Binding uses this backend",
		`{"backend": ""}`:                      "namespace/name",
	} {
		w = serve(h, request(http.MethodPost, agentCheckPath, strings.NewReader(body)))
		answers = append(answers, w.Body.String())
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %q; want 422 and %q", body, w.Code, w.Body.String(), want)
		}
	}
	for i, a := range append(answers, log.String()) {
		if strings.Contains(a, fakeAgentToken) {
			t.Errorf("answer or log %d holds the token: %s", i, a)
		}
	}
	if log.Len() != 0 {
		t.Errorf("the log: %s", log.String())
	}
}

// arrive waits until the agent says on arrived that a request came, and fails the test with the answer w if the request is served
// first: a check that ended without asking the agent would otherwise leave the test waiting for ever.
func arrive(t *testing.T, arrived, served <-chan struct{}, w *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case <-arrived:
	case <-served:
		t.Fatalf("the check was answered before the agent was asked: %d %q", w.Code, w.Body.String())
	}
}

// What the agent puts in its card reaches neither the answer nor the log as it was sent: an agent that names itself after the header
// it was sent, or puts that header in a protocol version nothing speaks, which the cause of the failure quotes, gets back
// "[redacted]".
func TestAgentCheckEchoesNoCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		card   func(token string) string
		reason string
	}{
		{"in the name", func(token string) string {
			return `{"name":"Bearer ` + token + `","version":"1","capabilities":{"streaming":true},` +
				`"supportedInterfaces":[{"url":"http://card.invalid/","protocolBinding":"JSONRPC","protocolVersion":"1.0"}]}`
		}, "OK"},
		{"in the cause", func(token string) string {
			return `{"name":"agent","version":"1","capabilities":{"streaming":true},` +
				`"supportedInterfaces":[{"url":"http://card.invalid/","protocolBinding":"JSONRPC","protocolVersion":"Bearer ` + token + `"}]}`
		}, "InvalidAgentCard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.card(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))))
			}))
			t.Cleanup(agent.Close)
			h, log := loggedHandler(t, agentSession(t, "http://127.0.0.1:9", agent.URL))
			w := serve(h, request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody)))
			var got authoring.AgentCheck
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Report.Reason != tc.reason {
				t.Fatalf("%d %q: %v; want %s", w.Code, w.Body.String(), err, tc.reason)
			}
			if text := w.Body.String() + log.String(); strings.Contains(text, fakeAgentToken) || !strings.Contains(text, "[redacted]") {
				t.Errorf("the answer and the log hold the token, or do not say it was redacted: %s", text)
			}
		})
	}
}

// A second check of a backend while one runs is answered 409 at once; a check whose request the page gives up is cancelled, answered
// nothing and logged nowhere, and frees its backend for the next.
func TestAgentCheckOneAtATimeAndCancelled(t *testing.T) {
	arrived := make(chan struct{}, 8)
	agent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(agent.Close)
	h, log := loggedHandler(t, agentSession(t, "http://127.0.0.1:9", agent.URL))

	ctx, cancel := context.WithCancel(t.Context())
	first := request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody)).WithContext(ctx)
	firstW := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(firstW, first)
		close(done)
	}()
	arrive(t, arrived, done, firstW)

	w := serve(h, request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody)))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "is running") {
		t.Errorf("a second check: %d %q; want 409", w.Code, w.Body.String())
	}
	cancel()
	<-done
	if firstW.Body.Len() != 0 || log.Len() != 0 {
		t.Errorf("the cancelled check was answered %q and logged %q", firstW.Body.String(), log.String())
	}

	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	next := request(http.MethodPost, agentCheckPath, strings.NewReader(checkBody)).WithContext(ctx)
	nextW := httptest.NewRecorder()
	done = make(chan struct{})
	go func() {
		h.ServeHTTP(nextW, next)
		close(done)
	}()
	arrive(t, arrived, done, nextW) // the backend is free: the next check reached the agent
	cancel()
	<-done
}
