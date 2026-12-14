package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/authoring"
)

var update = flag.Bool("update", false, "rewrite the golden states under testdata")

// The port and the token the tests' handlers are made with. The token is a fake: no run has it. It is built, not written out, so
// that no 64-character literal beside the word token reads as a leaked key to a secret scanner. Nothing assigns it.
const testPort = 4242

var testToken = strings.Repeat("0123456789abcdef", 4)

// The Binding of the webhook-github recipe and its ID.
const (
	githubBinding   = "acme-webhooks/github-reviews"
	githubBindingID = "Binding/" + githubBinding
)

// fakeSession is a Session that answers what it is given, and counts its calls.
type fakeSession struct {
	mu       sync.Mutex
	state    *authoring.State
	stateErr error
	applyErr error
	eventErr error
	event    authoring.Event
	calls    int
}

func (f *fakeSession) Apply(_ context.Context, _ int64, _ authoring.Change) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return 2, f.applyErr
}

func (f *fakeSession) SetEvent(e authoring.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.event = e
	return f.eventErr
}

func (f *fakeSession) State(_ context.Context, _, _ string) (*authoring.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.stateErr != nil {
		return nil, f.stateErr
	}
	return f.state, nil
}

// newHandler returns the handler of s on testPort with testToken.
func newHandler(t *testing.T, s Session) *Handler {
	t.Helper()
	h, err := New(s, Options{Port: testPort, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// request returns a request as the page sends it: to 127.0.0.1 on testPort, with the token, and a JSON body when it has one.
func request(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequestWithContext(context.Background(), method, "http://127.0.0.1:"+strconv.Itoa(testPort)+path, body)
	r.Header.Set(TokenHeader, testToken)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

// serve serves r with h.
func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// checkSecurityHeaders fails the test unless h holds each header of every response, once, with its value byte for byte.
func checkSecurityHeaders(t *testing.T, what string, h http.Header) {
	t.Helper()
	for name, want := range map[string]string{
		"Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "no-store",
	} {
		if got := h.Values(name); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %s is %q, want %q", what, name, got, want)
		}
	}
}

// githubSession returns a session over the files of the webhook-github recipe, as read from a directory.
func githubSession(t *testing.T) *authoring.Session {
	t.Helper()
	r, ok := recipes.Lookup("webhook-github")
	if !ok {
		t.Fatal("no recipe webhook-github")
	}
	s, err := authoring.New(r.Files, authoring.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// stateOf decodes the State of an answer, and fails the test when w is not one with status.
func stateOf(t *testing.T, w *httptest.ResponseRecorder, status int) *authoring.State {
	t.Helper()
	if w.Code != status || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%d %s %q, want %d and a State", w.Code, w.Header().Get("Content-Type"), w.Body.String(), status)
	}
	var st authoring.State
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

// Every response carries the headers: a file of the page, an answer of the API, and each refusal.
func TestHeadersOnEveryResponse(t *testing.T) {
	for _, tc := range []struct {
		name  string
		s     *fakeSession
		setup func() *http.Request
		want  int
	}{
		{"the page", &fakeSession{}, func() *http.Request { return request(http.MethodGet, "/", nil) }, http.StatusOK},
		{"its script", &fakeSession{}, func() *http.Request { return request(http.MethodGet, "/js/main.js", nil) }, http.StatusOK},
		{"a state", &fakeSession{state: &authoring.State{}}, func() *http.Request { return request(http.MethodGet, "/api/state", nil) }, http.StatusOK},
		{"a stale change", &fakeSession{state: &authoring.State{}, applyErr: authoring.ErrStale}, func() *http.Request {
			return request(http.MethodPost, "/api/change", strings.NewReader(`{"revision": 1}`))
		}, http.StatusConflict},
		{"a refused change", &fakeSession{applyErr: fmt.Errorf("%w: no", authoring.ErrRefused)}, func() *http.Request {
			return request(http.MethodPost, "/api/change", strings.NewReader(`{"revision": 1}`))
		}, http.StatusUnprocessableEntity},
		{"a superseded check", &fakeSession{stateErr: authoring.ErrSuperseded}, func() *http.Request { return request(http.MethodGet, "/api/state", nil) }, http.StatusNoContent},
		{"a failed check", &fakeSession{stateErr: errors.New("boom")}, func() *http.Request { return request(http.MethodGet, "/api/state", nil) }, http.StatusInternalServerError},
		{"an event", &fakeSession{}, func() *http.Request {
			return request(http.MethodPost, "/api/event", strings.NewReader(`{"kind": "webhook"}`))
		}, http.StatusOK},
		{"a foreign Host", &fakeSession{}, func() *http.Request {
			r := request(http.MethodGet, "/", nil)
			r.Host = "attacker.example"
			return r
		}, http.StatusForbidden},
		{"no token", &fakeSession{}, func() *http.Request {
			r := request(http.MethodGet, "/api/state", nil)
			r.Header.Del(TokenHeader)
			return r
		}, http.StatusForbidden},
		{"no such file", &fakeSession{}, func() *http.Request { return request(http.MethodGet, "/nothing.js", nil) }, http.StatusNotFound},
		{"no such call", &fakeSession{}, func() *http.Request { return request(http.MethodGet, "/api/nothing", nil) }, http.StatusNotFound},
		{"a method", &fakeSession{}, func() *http.Request { return request(http.MethodGet, "/api/change", nil) }, http.StatusMethodNotAllowed},
		{"a body's type", &fakeSession{}, func() *http.Request {
			r := request(http.MethodPost, "/api/change", strings.NewReader(`{}`))
			r.Header.Set("Content-Type", "text/plain")
			return r
		}, http.StatusUnsupportedMediaType},
		{"a body's size", &fakeSession{}, func() *http.Request {
			r := request(http.MethodPost, "/api/change", strings.NewReader(`{}`))
			r.ContentLength = MaxRequestBytes + 1
			return r
		}, http.StatusRequestEntityTooLarge},
		{"a body", &fakeSession{}, func() *http.Request { return request(http.MethodPost, "/api/change", strings.NewReader(`[]`)) }, http.StatusBadRequest},
	} {
		w := serve(newHandler(t, tc.s), tc.setup())
		if w.Code != tc.want {
			t.Errorf("%s: %d %q, want %d", tc.name, w.Code, w.Body.String(), tc.want)
		}
		// The headers as they were written, not the recorder's live map, which holds what is set after the write too.
		checkSecurityHeaders(t, tc.name, w.Result().Header)
	}
}

// A refusal is a fixed text: nothing of the request, wherever it was, is written back, nor anything of a failure.
func TestRefusalsEchoNothing(t *testing.T) {
	const canary = "CANARY<script>"
	fixed := map[string]bool{textForbidden: true, textNotFound: true, textMethodNotAllowed: true, textTooLarge: true, textNotJSON: true,
		textBadRequest: true, textFailed: true}
	for _, tc := range []struct {
		name  string
		s     *fakeSession
		setup func() *http.Request
	}{
		{"Host", &fakeSession{}, func() *http.Request {
			r := request(http.MethodGet, "/", nil)
			r.Host = canary
			return r
		}},
		{"Origin", &fakeSession{}, func() *http.Request {
			r := request(http.MethodGet, "/", nil)
			r.Header.Set("Origin", "http://"+canary)
			return r
		}},
		{"token", &fakeSession{}, func() *http.Request {
			r := request(http.MethodGet, "/api/state", nil)
			r.Header.Set(TokenHeader, canary)
			return r
		}},
		{"file", &fakeSession{}, func() *http.Request { return request(http.MethodGet, "/"+canary, nil) }},
		{"call", &fakeSession{}, func() *http.Request { return request(http.MethodGet, "/api/"+canary, nil) }},
		{"query", &fakeSession{state: &authoring.State{}}, func() *http.Request {
			return request(http.MethodGet, "/api/state?"+canary+"=1", nil)
		}},
		{"method", &fakeSession{}, func() *http.Request { return request(canary[:6], "/api/state", nil) }},
		{"type", &fakeSession{}, func() *http.Request {
			r := request(http.MethodPost, "/api/change", strings.NewReader(`{}`))
			r.Header.Set("Content-Type", canary)
			return r
		}},
		{"unknown field", &fakeSession{}, func() *http.Request {
			return request(http.MethodPost, "/api/change", strings.NewReader(`{"`+canary+`": 1}`))
		}},
		{"a value of the wrong type", &fakeSession{}, func() *http.Request {
			return request(http.MethodPost, "/api/change", strings.NewReader(`{"revision": "`+canary+`"}`))
		}},
		{"after the object", &fakeSession{}, func() *http.Request {
			return request(http.MethodPost, "/api/change", strings.NewReader(`{"revision": 1} `+canary))
		}},
		{"a failure", &fakeSession{stateErr: errors.New(canary)}, func() *http.Request { return request(http.MethodGet, "/api/state", nil) }},
	} {
		w := serve(newHandler(t, tc.s), tc.setup())
		if !fixed[w.Body.String()] || strings.Contains(w.Body.String(), "CANARY") || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s: %d %s %q, want a fixed text", tc.name, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
	}
}

// A body is decoded strictly: one JSON object with the fields of the call, written as the call writes them, each once, and nothing
// after it. Anything else is refused with 400 and reaches nothing.
func TestStrictJSON(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"revision": 1, "open": "", "event": "", "change": {"useRecipe": "webhook-github"}}`, true},
		{` {"revision": 1} `, true},
		{`{"revision": 1, "extra": true}`, false},
		{`{"Revision": 1}`, false},
		{`{"revision": 1, "revision": 2}`, false},
		{`{"revision": 1, "change": {"useRecipe": "x", "edit": {}}}`, false},
		{`{"revision": 1, "change": {"replaceFile": {"name": "a.yaml", "text": "", "mode": 1}}}`, false},
		{`{"revision": 1} {"revision": 2}`, false},
		{`{"revision": 1}x`, false},
		{`{"revision": 1}]`, false},
		{`{"revision": "1"}`, false},
		{`{"revision": 1.5}`, false},
		{`{"revision": 1`, false},
		{`null`, false},
		{`[]`, false},
		{`"x"`, false},
		{``, false},
		{"\uFEFF{\"revision\": 1}", false},
	} {
		s := &fakeSession{state: &authoring.State{}}
		w := serve(newHandler(t, s), request(http.MethodPost, "/api/change", strings.NewReader(tc.body)))
		if got := w.Code == http.StatusOK; got != tc.ok {
			t.Errorf("%q: %d %q, want served %v", tc.body, w.Code, w.Body.String(), tc.ok)
		}
		if !tc.ok && (w.Code != http.StatusBadRequest || s.calls != 0) {
			t.Errorf("%q: %d, %d calls of the session; want 400 and none", tc.body, w.Code, s.calls)
		}
	}
	// An event's fields are the session's Event's.
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"kind": "webhook", "body": "{}", "headers": [{"name": "X-GitHub-Event", "value": "pull_request"}]}`, true},
		{`{"kind": "webhook", "body": "{}", "headers": [{"name": "a", "value": "b", "secret": "c"}]}`, false},
		{`{"kind": "webhook", "body": {}}`, false},
		{`{"kind": "webhook", "Body": "{}"}`, false},
	} {
		s := &fakeSession{}
		w := serve(newHandler(t, s), request(http.MethodPost, "/api/event", strings.NewReader(tc.body)))
		if got := w.Code == http.StatusOK; got != tc.ok {
			t.Errorf("event %q: %d %q, want served %v", tc.body, w.Code, w.Body.String(), tc.ok)
		}
	}
}

// The query of a state names the object open and the event chosen, each at most once, and nothing else; a change and an event take none.
func TestQueries(t *testing.T) {
	for _, tc := range []struct {
		method, target string
		want           int
	}{
		{http.MethodGet, "/api/state", http.StatusOK},
		{http.MethodGet, "/api/state?open=" + githubBindingID + "&event=own", http.StatusOK},
		{http.MethodGet, "/api/state?open=a&open=b", http.StatusBadRequest},
		{http.MethodGet, "/api/state?event=a&event=b", http.StatusBadRequest},
		{http.MethodGet, "/api/state?other=1", http.StatusBadRequest},
		{http.MethodGet, "/api/state?t=" + testToken, http.StatusBadRequest},
		{http.MethodPost, "/api/change?open=a", http.StatusBadRequest},
		{http.MethodPost, "/api/event?x", http.StatusBadRequest},
	} {
		var body io.Reader
		if tc.method == http.MethodPost {
			body = strings.NewReader(`{"revision": 1}`)
		}
		s := &fakeSession{state: &authoring.State{}}
		w := serve(newHandler(t, s), request(tc.method, tc.target, body))
		if w.Code != tc.want {
			t.Errorf("%s %s: %d %q, want %d", tc.method, tc.target, w.Code, w.Body.String(), tc.want)
		}
	}
}

// A change against an old revision is answered 409 with the current State, and changes nothing; a change the session does not take is
// answered 422 with its reason; any other is answered with the State after it.
func TestChange(t *testing.T) {
	s := githubSession(t)
	h := newHandler(t, s)
	before := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK)

	body := func(revision int64, change string) io.Reader {
		return strings.NewReader(fmt.Sprintf(`{"revision": %d, "open": %q, "event": "", "change": %s}`, revision, githubBindingID, change))
	}
	text := strings.Replace(before.Files[0].Text, "\n", "\n# a comment\n", 1)
	replace := fmt.Sprintf(`{"replaceFile": {"name": %q, "text": %q}}`, before.Files[0].Name, text)

	stale := stateOf(t, serve(h, request(http.MethodPost, "/api/change", body(before.Revision-1, replace))), http.StatusConflict)
	if stale.Revision != before.Revision || stale.Files[0].Text != before.Files[0].Text || stale.Open == nil || stale.Open.Object != githubBindingID {
		t.Errorf("a stale change: revision %d, the file changed %v, open %+v; want the current State, unchanged, with the object open",
			stale.Revision, stale.Files[0].Text != before.Files[0].Text, stale.Open)
	}

	w := serve(h, request(http.MethodPost, "/api/change", body(before.Revision, `{"replaceFile": {"name": "none.yaml", "text": ""}}`)))
	var ref refusal
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &ref) != nil || !strings.Contains(ref.Error, "the set has no file none.yaml") {
		t.Errorf("a refused change: %d %q, want 422 and the reason", w.Code, w.Body.String())
	}

	after := stateOf(t, serve(h, request(http.MethodPost, "/api/change", body(before.Revision, replace))), http.StatusOK)
	if after.Revision != before.Revision+1 || after.Files[0].Text != text || !after.Files[0].Changed || !after.Dirty {
		t.Errorf("a change: revision %d, file changed %v, dirty %v; want revision %d with the new text", after.Revision,
			after.Files[0].Changed, after.Dirty, before.Revision+1)
	}
}

// The person's own event is kept by the session and named "own"; a kind the session does not take is answered 422.
func TestEvent(t *testing.T) {
	s := githubSession(t)
	h := newHandler(t, s)
	w := serve(h, request(http.MethodPost, "/api/event", strings.NewReader(`{"kind": "webhook", "body": "{}", "headers": [{"name": "X-GitHub-Event", "value": "ping"}]}`)))
	if w.Code != http.StatusOK || w.Body.String() != `{"name":"own"}`+"\n" {
		t.Errorf("an event: %d %q", w.Code, w.Body.String())
	}
	st := stateOf(t, serve(h, request(http.MethodGet, "/api/state?open="+githubBindingID+"&event=own", nil)), http.StatusOK)
	own := st.Open.Events[len(st.Open.Events)-1]
	if own.Name != authoring.OwnEvent || !own.Ran || own.Report == nil {
		t.Errorf("the own event: %+v, want it run", own)
	}
	w = serve(h, request(http.MethodPost, "/api/event", strings.NewReader(`{"kind": "fax"}`)))
	var ref refusal
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &ref) != nil || !strings.Contains(ref.Error, "refused") {
		t.Errorf("a refused event: %d %q", w.Code, w.Body.String())
	}
}

// A check that a newer one replaced is answered 204 with no content, which the page drops; one that fails otherwise is answered 500
// with a fixed text, and its error goes to the log.
func TestCheckAnswers(t *testing.T) {
	w := serve(newHandler(t, &fakeSession{stateErr: fmt.Errorf("check the set: %w", authoring.ErrSuperseded)}), request(http.MethodGet, "/api/state", nil))
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Errorf("a superseded check: %d %q, want 204 and nothing", w.Code, w.Body.String())
	}
	w = serve(newHandler(t, &fakeSession{applyErr: nil, stateErr: authoring.ErrSuperseded}), request(http.MethodPost, "/api/change", strings.NewReader(`{"revision": 1}`)))
	if w.Code != http.StatusNoContent {
		t.Errorf("a change whose check was superseded: %d, want 204", w.Code)
	}

	var log bytes.Buffer
	h, err := New(&fakeSession{stateErr: errors.New("the engine broke")}, Options{Port: testPort, Token: testToken, Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	w = serve(h, request(http.MethodGet, "/api/state", nil))
	if w.Code != http.StatusInternalServerError || w.Body.String() != textFailed || !strings.Contains(log.String(), "the engine broke") {
		t.Errorf("a failed check: %d %q, log %q", w.Code, w.Body.String(), log.String())
	}
	if strings.Contains(log.String(), testToken) {
		t.Error("the log holds the token")
	}
}

// The State of the webhook-github recipe with its Binding open, as the page receives it, is the golden one: the shape of what the page
// draws. go test -run TestStateGolden -update rewrites it.
func TestStateGolden(t *testing.T) {
	w := serve(newHandler(t, githubSession(t)), request(http.MethodGet, "/api/state?open="+githubBindingID, nil))
	stateOf(t, w, http.StatusOK)
	path := filepath.Join("testdata", "state-webhook-github.json")
	if *update {
		var out bytes.Buffer
		if err := json.Indent(&out, w.Body.Bytes(), "", "  "); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	var got, golden any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &golden); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, golden) {
		t.Errorf("the State differs from %s (run with -update to rewrite it, and read the diff):\n%s", path, w.Body.String())
	}
}
