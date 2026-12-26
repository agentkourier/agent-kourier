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
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/authoring"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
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
	// preview, written and saveErr are the answers of Preview and Save; saveErr is the error of both.
	preview *authoring.Preview
	written []string
	saveErr error
	calls   int
	// agentCheck says the session offers the agent check, which answers check or checkErr, and records the backend asked for.
	agentCheck bool
	check      *authoring.AgentCheck
	checkErr   error
	backend    string
}

func (f *fakeSession) AgentCheckOffered() bool {
	return f.agentCheck
}

func (f *fakeSession) CheckAgent(_ context.Context, backend string) (*authoring.AgentCheck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.backend = backend
	return f.check, f.checkErr
}

func (f *fakeSession) Apply(_ context.Context, _ int64, _ authoring.Change) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return 2, f.applyErr
}

func (f *fakeSession) Current() (revision, start int64) {
	return 2, 0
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

func (f *fakeSession) Preview(_ context.Context, _ int64) (*authoring.Preview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	if f.preview == nil {
		return &authoring.Preview{Files: []authoring.FileDiff{}, Warnings: []string{}}, nil
	}
	return f.preview, nil
}

func (f *fakeSession) Save(_ context.Context, _ int64) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	return append([]string{}, f.written...), nil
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
		{"a preview", &fakeSession{}, func() *http.Request {
			return request(http.MethodPost, "/api/save/preview", strings.NewReader(`{"revision": 1}`))
		}, http.StatusOK},
		{"a save", &fakeSession{}, func() *http.Request {
			return request(http.MethodPost, "/api/save", strings.NewReader(`{"revision": 1}`))
		}, http.StatusOK},
		{"a save in conflict", &fakeSession{saveErr: &authoring.ConflictError{}}, func() *http.Request {
			return request(http.MethodPost, "/api/save", strings.NewReader(`{"revision": 1}`))
		}, http.StatusPreconditionFailed},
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
		{`{"revision": 1, "open": "", "event": "", "change": {"emptySet": true}}`, true},
		{`{"revision": 1, "change": {"emptySet": "yes"}}`, false},
		{`{"revision": 1, "change": {"replaceFile": {"name": "a.yaml", "text": "", "mode": 1}}}`, false},
		{`{"revision": 1, "change": {"add": {"kind": "AgentBackend", "variant": "a2a", "name": "x", "namespace": "y"}}}`, true},
		{`{"revision": 1, "change": {"add": {"kind": "AgentBackend", "file": "x.yaml"}}}`, false},
		{`{"revision": 1, "change": {"add": {"Kind": "AgentBackend"}}}`, false},
		{`{"revision": 1, "change": {"add": {"kind": 1}}}`, false},
		{`{"revision": 1, "change": {"add": {"kind": "AgentBackend", "kind": "Binding"}}}`, false},
		{`{"revision": 1, "change": {"add": "AgentBackend"}}`, false},
		{`{"revision": 1, "change": {"keep": {"object": "Binding/a/b", "description": "x"}}}`, true},
		{`{"revision": 1, "change": {"keep": {"object": "Binding/a/b", "description": "x", "expect": {}}}}`, false},
		{`{"revision": 1, "change": {"keep": {"object": "Binding/a/b", "Description": "x"}}}`, false},
		{`{"revision": 1, "change": {"unkeep": {"name": "b/x"}}}`, true},
		{`{"revision": 1, "change": {"unkeep": "b/x"}}`, false},
		{`{"revision": 1, "change": {"rekeep": {"name": "b/x"}}}`, true},
		{`{"revision": 1, "change": {"rekeep": {"name": "b/x", "outcome": "matched"}}}`, false},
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

// The body of a preview and of a save is the revision alone.
func TestStrictSaveJSON(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"revision": 3}`, true},
		{`{}`, true},
		{`{"revision": 3, "open": ""}`, false},
		{`{"revision": "3"}`, false},
		{`{"revision": 3, "files": ["a.yaml"]}`, false},
		{`[]`, false},
	} {
		for _, path := range []string{"/api/save/preview", "/api/save"} {
			s := &fakeSession{}
			w := serve(newHandler(t, s), request(http.MethodPost, path, strings.NewReader(tc.body)))
			if got := w.Code == http.StatusOK; got != tc.ok || !tc.ok && s.calls != 0 {
				t.Errorf("%s %q: %d %q, %d calls; want served %v", path, tc.body, w.Code, w.Body.String(), s.calls, tc.ok)
			}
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
		{http.MethodPost, "/api/save/preview?revision=1", http.StatusBadRequest},
		{http.MethodPost, "/api/save?x", http.StatusBadRequest},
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
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &ref) != nil || !strings.Contains(ref.Error, `the set has no file "none.yaml"`) {
		t.Errorf("a refused change: %d %q, want 422 and the reason", w.Code, w.Body.String())
	}

	after := stateOf(t, serve(h, request(http.MethodPost, "/api/change", body(before.Revision, replace))), http.StatusOK)
	if after.Revision != before.Revision+1 || after.Files[0].Text != text || !after.Files[0].Changed || !after.Dirty {
		t.Errorf("a change: revision %d, file changed %v, dirty %v; want revision %d with the new text", after.Revision,
			after.Files[0].Changed, after.Dirty, before.Revision+1)
	}
}

// An add is answered with the State after it, which opens the added object; a refused add is answered 422 with the session's reason,
// and changes nothing.
func TestAddChange(t *testing.T) {
	h := newHandler(t, githubSession(t))
	before := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK)
	body := func(add string) io.Reader {
		return strings.NewReader(fmt.Sprintf(`{"revision": %d, "open": %q, "event": "", "change": {"add": %s}}`, before.Revision, githubBindingID, add))
	}

	w := serve(h, request(http.MethodPost, "/api/change", body(`{"kind": "ChatConnection", "variant": "webhook-github", "name": "github", "namespace": "acme-webhooks"}`)))
	var ref refusal
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &ref) != nil ||
		!strings.Contains(ref.Error, "the set has a ChatConnection acme-webhooks/github already") || ref.Input != "name" || ref.Reason != "" {
		t.Errorf("a refused add: %d %q, want 422, the reason and the input it is about", w.Code, w.Body.String())
	}
	// An add beside an edit is not one change: refused as any change is, about no input.
	w = serve(h, request(http.MethodPost, "/api/change", strings.NewReader(fmt.Sprintf(`{"revision": %d, "open": "", "event": "", "change": {
		"add": {"kind": "AgentBackend", "variant": "a2a", "name": "x", "namespace": "y"},
		"edit": {"object": %q, "op": "set", "path": "spec.chat.channel", "value": "x"}}}`, before.Revision, githubBindingID))))
	ref = refusal{}
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &ref) != nil ||
		!strings.Contains(ref.Error, "exactly one change") || ref.Input != "" || ref.Reason != "" {
		t.Errorf("an add and an edit: %d %q, want 422 and one change", w.Code, w.Body.String())
	}
	// An add against an old revision is answered 409 with the State of the object that was open: nothing was added.
	old := strings.NewReader(fmt.Sprintf(`{"revision": %d, "open": %q, "event": "", "change": {"add":
		{"kind": "AgentBackend", "variant": "a2a", "name": "x", "namespace": "y"}}}`, before.Revision-1, githubBindingID))
	if st := stateOf(t, serve(h, request(http.MethodPost, "/api/change", old)), http.StatusConflict); st.Open == nil || st.Open.Object != githubBindingID {
		t.Errorf("a stale add opens %+v, want %s", st.Open, githubBindingID)
	}
	if st := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK); st.Revision != before.Revision || len(st.Files) != 3 {
		t.Errorf("a refused add changed the set: revision %d, %d files", st.Revision, len(st.Files))
	}

	add := `{"kind": "Binding", "variant": "a2a", "name": "more", "connection": "ChatConnection/acme-webhooks/github",
		"backend": "AgentBackend/acme-webhooks/github-agent", "channel": "acme/gadgets"}`
	st := stateOf(t, serve(h, request(http.MethodPost, "/api/change", body(add))), http.StatusOK)
	if st.Revision != before.Revision+1 || st.Open == nil || st.Open.Object != "Binding/acme-webhooks/more" || len(st.Files) != 4 || len(st.Problems) != 0 {
		t.Errorf("an add: revision %d, open %+v, %d files, problems %+v; want the new Binding open", st.Revision, st.Open, len(st.Files), st.Problems)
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

// supersededSession is a session whose every check a newer one replaces, as another tab's check does: State answers ErrSuperseded.
// Its changes, previews and saves are the session's own.
type supersededSession struct {
	*authoring.Session
}

func (supersededSession) State(context.Context, string, string) (*authoring.State, error) {
	return nil, fmt.Errorf("check the set: %w", authoring.ErrSuperseded)
}

// A change, a preview or a save of an old revision whose check a newer one replaced is still answered 409, with where the set is in
// place of the State: its revision and start, and nothing a check gives. A change applied whose check was replaced is answered 204.
func TestAStaleRequestWhoseCheckIsReplaced(t *testing.T) {
	_, s := githubDirSession(t)
	h := newHandler(t, supersededSession{s})
	applied := `{"revision": 1, "open": "", "event": "", "change": {"replaceFile": {"name": "binding.yaml", "text": "# one\n"}}}`
	if w := post(h, "/api/change", applied); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("a change applied whose check was replaced: %d %q; want 204 and nothing", w.Code, w.Body.String())
	}
	if rev, _ := s.Current(); rev != 2 {
		t.Fatalf("after the change answered 204: revision %d; want 2, the change applied", rev)
	}
	for _, c := range []struct{ path, body string }{
		{"/api/change", `{"revision": 1, "open": "", "event": "", "change": {"replaceFile": {"name": "binding.yaml", "text": "# two\n"}}}`},
		{"/api/save/preview", `{"revision": 1}`},
		{"/api/save", `{"revision": 1}`},
	} {
		w := post(h, c.path, c.body)
		if w.Code != http.StatusConflict || w.Body.String() != `{"revision":2,"start":0,"superseded":true}`+"\n" ||
			w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Errorf("%s of an old revision whose check was replaced: %d %s %q; want 409 and where the set is", c.path, w.Code,
				w.Header().Get("Content-Type"), w.Body.String())
		}
	}
	st, err := s.State(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	text := ""
	for _, f := range st.Files {
		if f.Name == "binding.yaml" {
			text = f.Text
		}
	}
	if st.Revision != 2 || text != "# one\n" {
		t.Errorf("after the stale requests: revision %d, binding.yaml %q; want the first change only", st.Revision, text)
	}

	// The start of a set that another took the place of, as the page needs it to know the set it drew is gone.
	e, err := authoring.New(nil, authoring.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h = newHandler(t, supersededSession{e})
	recipe := `{"revision": 1, "open": "", "event": "", "change": {"useRecipe": "webhook-github"}}`
	if w := post(h, "/api/change", recipe); w.Code != http.StatusNoContent {
		t.Fatalf("a recipe whose check was replaced: %d; want 204", w.Code)
	}
	if w := post(h, "/api/change", `{"revision": 1, "open": "", "event": "", "change": {"emptySet": true}}`); w.Code != http.StatusConflict ||
		w.Body.String() != `{"revision":2,"start":1,"superseded":true}`+"\n" {
		t.Errorf("an empty start of an old revision whose check was replaced: %d %q; want 409 at revision 2, start 1", w.Code, w.Body.String())
	}

	// No State has the field that marks the answer, so that the page never takes one for the other.
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields["superseded"] != nil || fields["files"] == nil {
		t.Errorf("a State as JSON has the field superseded, or no files (%v): %s", err, data)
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

// editBody is the body of a change that is the edit, against revision, with the webhook-github Binding open and its opened sample
// chosen.
func editBody(revision int64, edit string) io.Reader {
	return strings.NewReader(fmt.Sprintf(`{"revision": %d, "open": %q, "event": "github/pull_request.opened", "change": {"edit": %s}}`,
		revision, githubBindingID, edit))
}

// An edit is made through the session and answered with the State after it, whose form marks the rule the chosen sample now misses.
// One the session refuses is answered 422 with its reason and one of two fixed words that tell the refusals apart, and changes
// nothing; one against an old revision is answered 409 with the current State.
func TestEditChange(t *testing.T) {
	s := githubSession(t)
	h := newHandler(t, s)
	const action = "spec.chat.triggers[0].match.action"

	for _, tc := range []struct {
		edit, reason string
	}{
		{`{"object": "` + githubBindingID + `", "op": "removeEntry", "path": "spec.chat.triggers[0].type"}`, "notLocal"},
		{`{"object": "` + githubBindingID + `", "op": "set", "path": "spec.chat.nope", "value": "x"}`, "badEdit"},
		{`{"object": "Binding/acme-webhooks/nope", "op": "set", "path": "spec.chat.channel", "value": "x"}`, "badEdit"},
		{`{"object": "` + githubBindingID + `", "op": "addEntry", "path": "", "key": "k", "value": "x"}`, "badEdit"},
		{`{"object": "ChatConnection/acme-webhooks/github", "op": "set", "path": "spec.webhook.identity", "value": "x"}`, "badEdit"},
		{`{"object": "` + githubBindingID + `", "op": "moveItem", "path": "spec.chat.triggers[1]", "value": "0"}`, "badEdit"},
		{`{"object": "` + githubBindingID + `", "op": "moveItem", "path": "spec.chat.triggers[1]", "value": 2}`, "badEdit"},
		{`{"object": "ChatConnection/acme-webhooks/github", "op": "moveItem", "path": "spec.webhook.fields[0]", "value": 1}`, "badEdit"},
	} {
		w := serve(h, request(http.MethodPost, "/api/change", editBody(1, tc.edit)))
		var body map[string]string
		if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body) != 2 ||
			body["reason"] != tc.reason || body["error"] == "" {
			t.Errorf("%s: %d %q; want 422 with an error and the reason %s", tc.edit, w.Code, w.Body.String(), tc.reason)
		}
	}
	w := serve(h, request(http.MethodPost, "/api/change", strings.NewReader(`{"revision": 1, "change": {"replaceFile": {"name": "none.yaml", "text": ""}}}`)))
	var body map[string]string
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body) != 1 || body["error"] == "" {
		t.Errorf("a refusal that is not an edit's: %d %q; want 422 with an error and no reason", w.Code, w.Body.String())
	}
	if st := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK); st.Revision != 1 || st.Dirty {
		t.Fatalf("refused edits changed the set: revision %d, dirty %v", st.Revision, st.Dirty)
	}

	set := `{"object": "` + githubBindingID + `", "op": "set", "path": "` + action + `", "value": "^closed$", "quoted": true}`
	st := stateOf(t, serve(h, request(http.MethodPost, "/api/change", editBody(1, set))), http.StatusOK)
	if st.Revision != 2 || !strings.Contains(st.Files[1].Text, "action: '^closed$'") {
		t.Errorf("an edit: revision %d, binding.yaml\n%s", st.Revision, st.Files[1].Text)
	}
	if rule := st.Open.Form.Triggers.Items[0].Match.Rules[1]; rule.Path != action || !rule.Missed || *rule.Value != "opened" {
		t.Errorf("the edited rule %+v; want it marked missed, with the sample's value", rule)
	}
	stale := stateOf(t, serve(h, request(http.MethodPost, "/api/change", editBody(1, set))), http.StatusConflict)
	if stale.Revision != 2 {
		t.Errorf("an edit against an old revision: revision %d; want the current State", stale.Revision)
	}

	// A trigger moved up is answered with the form after the move: the trigger that was second is first.
	move := `{"object": "` + githubBindingID + `", "op": "moveItem", "path": "spec.chat.triggers[1]", "value": 0}`
	st = stateOf(t, serve(h, request(http.MethodPost, "/api/change", editBody(2, move))), http.StatusOK)
	if items := st.Open.Form.Triggers.Items; st.Revision != 3 || len(items) != 2 || items[0].Match.Rules[0].Pattern != "^(issue_comment|pull_request_review_comment)$" {
		t.Errorf("a trigger moved up: revision %d, triggers %+v", st.Revision, items)
	}
	back := `{"object": "` + githubBindingID + `", "op": "moveItem", "path": "spec.chat.triggers[0]", "value": 1}`
	stateOf(t, serve(h, request(http.MethodPost, "/api/change", editBody(3, back))), http.StatusOK)

	// An edit of a webhook connection's fields, with the connection open, is answered with its form after the edit.
	const conn = "ChatConnection/acme-webhooks/github"
	rename := `{"revision": 4, "open": "` + conn + `", "event": "", "change": {"edit": {"object": "` + conn +
		`", "op": "set", "path": "spec.webhook.fields[12].name", "value": "note"}}}`
	st = stateOf(t, serve(h, request(http.MethodPost, "/api/change", strings.NewReader(rename))), http.StatusOK)
	if f := st.Open.ConnectionForm; st.Revision != 5 || f == nil || f.Items[12].Name.Text != "note" {
		t.Errorf("an edit of the connection's fields: revision %d, form %+v", st.Revision, f)
	}
}

// An edit's operation is one of seven names, and its value is a string, an integer, a boolean, an array or an object, each written as
// Edit takes it. Anything else is refused with 400 and reaches nothing.
func TestEditRequests(t *testing.T) {
	for _, tc := range []struct {
		edit string
		want *authoring.EditChange
	}{
		{`{"object": "o", "op": "set", "path": "p", "value": "a\r\nb"}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.SetScalar, Path: "p", Value: "a\nb"}}},
		{`{"object": "o", "op": "set", "path": "p", "value": "^x$", "quoted": true}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.SetScalar, Path: "p", Value: authoring.Quoted("^x$")}}},
		{`{"object": "o", "op": "set", "path": "p", "value": -40}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.SetScalar, Path: "p", Value: int64(-40)}}},
		{`{"object": "o", "op": "set", "path": "p", "value": false}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.SetScalar, Path: "p", Value: false}}},
		{`{"object": "o", "op": "addEntry", "path": "p", "key": "k", "value": {"z": "1", "a": {"regex": "r"}, "m": [1, true]}, "quoted": true}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.AddEntry, Path: "p", Key: "k", Value: authoring.Map{
				{Key: "z", Value: authoring.Quoted("1")},
				{Key: "a", Value: authoring.Map{{Key: "regex", Value: authoring.Quoted("r")}}},
				{Key: "m", Value: []any{int64(1), true}},
			}}}},
		{`{"object": "o", "op": "appendItem", "path": "p", "value": []}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.AppendItem, Path: "p", Value: []any{}}}},
		{`{"object": "o", "op": "appendItem", "path": "p", "value": {}}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.AppendItem, Path: "p", Value: authoring.Map{}}}},
		{`{"object": "o", "op": "renameEntry", "path": "p", "key": "k"}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.RenameEntry, Path: "p", Key: "k"}}},
		{`{"object": "o", "op": "removeEntry", "path": "p"}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.RemoveEntry, Path: "p"}}},
		{`{"object": "o", "op": "removeItem", "path": "p[0]"}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.RemoveItem, Path: "p[0]"}}},
		{`{"object": "o", "op": "moveItem", "path": "p[1]", "value": 0}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.MoveItem, Path: "p[1]", Value: int64(0)}}},
		{`{"object": "o", "op": "moveItem", "path": "p[1]", "value": 0.5}`, nil},
		{`{"object": "o", "op": "move", "path": "p[1]", "value": 0}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": null}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": 1.5}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": 1e3}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": 9223372036854775808}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": [null]}`, nil},
		{`{"object": "o", "op": "addEntry", "path": "p", "key": "k", "value": {"a": "1", "a": "2"}}`, nil},
		{"{\"object\": \"o\", \"op\": \"set\", \"path\": \"p\", \"value\": \"\xff\"}", nil},
		{`{"object": "o", "op": "set", "path": "p", "value": "x", "document": 1}`, nil},
		{`{"object": "o", "op": "Set", "path": "p", "value": "x"}`, nil},
		{`{"object": "o", "op": "set entry", "path": "p", "value": "x"}`, nil},
		{`{"object": "o", "path": "p", "value": "x"}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": "x", "quoted": "yes"}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": "\ud83d\ude00"}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.SetScalar, Path: "p", Value: "\U0001F600"}}},
		{`{"object": "o", "op": "set", "path": "p", "value": "\\ud800"}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.SetScalar, Path: "p", Value: `\ud800`}}},
		{`{"object": "o", "op": "set", "path": "p", "value": "\ufffd"}`,
			&authoring.EditChange{Object: "o", Edit: authoring.Edit{Op: authoring.SetScalar, Path: "p", Value: "\ufffd"}}},
		{`{"object": "o", "op": "set", "path": "p", "value": "\ud800"}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": "\udc00"}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": "\ud800x"}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": "\ud800\u0041"}`, nil},
		{`{"object": "o", "op": "set", "path": "p", "value": "\udc00\ud800"}`, nil},
		{`{"object": "o", "op": "addEntry", "path": "p", "key": "k", "value": {"\ud800": "1"}}`, nil},
		{`{"object": "o", "op": "addEntry", "path": "p", "key": "\ud800", "value": "1"}`, nil},
		{`{"object": "o", "op": "set", "path": "p\udc00", "value": "1"}`, nil},
		{`{"object": "\ud800", "op": "set", "path": "p", "value": "1"}`, nil},
		{`{}`, nil},
	} {
		s := &recordingSession{fakeSession: fakeSession{state: &authoring.State{}}}
		w := serve(newHandler(t, s), request(http.MethodPost, "/api/change", editBody(1, tc.edit)))
		switch {
		case tc.want == nil && (w.Code != http.StatusBadRequest || w.Body.String() != textBadRequest || s.calls != 0):
			t.Errorf("%s: %d %q, %d calls; want 400 and no call", tc.edit, w.Code, w.Body.String(), s.calls)
		case tc.want != nil && (w.Code != http.StatusOK || !reflect.DeepEqual(s.change.Edit, tc.want)):
			t.Errorf("%s: %d, the session got %#v; want %#v", tc.edit, w.Code, s.change.Edit, tc.want)
		}
	}
}

// githubDirSession writes the webhook-github recipe into a directory of its own, and returns it with a session that read it from there.
func githubDirSession(t *testing.T) (string, *authoring.Session) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kourier")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r, _ := recipes.Lookup("webhook-github")
	for _, f := range r.Files {
		if err := os.WriteFile(filepath.Join(dir, f.Name), f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := authoring.New(r.Files, authoring.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return dir, s
}

// post sends body to path of h as the page does, and returns the answer.
func post(h http.Handler, path, body string) *httptest.ResponseRecorder {
	return serve(h, request(http.MethodPost, path, strings.NewReader(body)))
}

// jsonOf decodes the JSON answer w into v, and fails the test unless it has status.
func jsonOf(t *testing.T, w *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if w.Code != status || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%d %s %q, want %d and JSON", w.Code, w.Header().Get("Content-Type"), w.Body.String(), status)
	}
	if err := kjsonStrict(w.Body.Bytes(), v); err != nil {
		t.Fatalf("%v: %s", err, w.Body.String())
	}
}

// kjsonStrict decodes data into v, refusing a field v does not have, so that a test sees the answer's whole shape.
func kjsonStrict(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// A preview answers the directory, the files that differ with their diffs and the warnings; a save answers the files written, 412
// with the files that changed on disk, 422 with the reason of a refusal, and either 409 with the current State for an old revision.
func TestSave(t *testing.T) {
	dir, s := githubDirSession(t)
	h := newHandler(t, s)
	before := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK)
	binding := before.Files[1]
	text := strings.Replace(binding.Text, "'^created$'", "'^deleted$'", 1)
	after := stateOf(t, post(h, "/api/change", fmt.Sprintf(`{"revision": %d, "open": "", "event": "", "change": {"replaceFile": {"name": %q, "text": %q}}}`,
		before.Revision, binding.Name, text)), http.StatusOK)
	revision := fmt.Sprintf(`{"revision": %d}`, after.Revision)

	var preview struct {
		Directory string           `json:"directory"`
		Files     []map[string]any `json:"files"`
		Warnings  []string         `json:"warnings"`
	}
	jsonOf(t, post(h, "/api/save/preview", revision), http.StatusOK, &preview)
	if preview.Directory != dir || len(preview.Files) != 1 || preview.Files[0]["name"] != "binding.yaml" || preview.Files[0]["new"] != false ||
		preview.Files[0]["more"] != float64(0) || !strings.Contains(preview.Files[0]["diff"].(string), "+          action: '^deleted$'") ||
		preview.Files[0]["conflict"] != "" || preview.Files[0]["tooLarge"] != false ||
		preview.Files[0]["oldLines"] != preview.Files[0]["newLines"] || len(preview.Warnings) != 1 {
		t.Errorf("the preview: %+v", preview)
	}

	stale := stateOf(t, post(h, "/api/save", fmt.Sprintf(`{"revision": %d}`, before.Revision)), http.StatusConflict)
	if stale.Revision != after.Revision || !stale.Dirty {
		t.Errorf("a save of an old revision: revision %d, dirty %v; want the current State", stale.Revision, stale.Dirty)
	}
	stateOf(t, post(h, "/api/save/preview", fmt.Sprintf(`{"revision": %d}`, before.Revision)), http.StatusConflict)

	if err := os.WriteFile(filepath.Join(dir, "chatconnection.yaml"), []byte("# by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonOf(t, post(h, "/api/save/preview", revision), http.StatusOK, &preview)
	if len(preview.Files) != 2 || preview.Files[1]["name"] != "chatconnection.yaml" || preview.Files[1]["conflict"] != authoring.ConflictChanged {
		t.Errorf("the preview of a file changed on disk: %+v", preview.Files)
	}
	var conflicts struct {
		Conflicts []authoring.Conflict `json:"conflicts"`
	}
	jsonOf(t, post(h, "/api/save", revision), http.StatusPreconditionFailed, &conflicts)
	if want := []authoring.Conflict{{Name: "chatconnection.yaml", Reason: authoring.ConflictChanged}}; !reflect.DeepEqual(conflicts.Conflicts, want) {
		t.Errorf("the conflicts: %+v, want %+v", conflicts.Conflicts, want)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "binding.yaml")); string(data) != binding.Text {
		t.Error("a save in conflict wrote binding.yaml")
	}
	if err := os.WriteFile(filepath.Join(dir, "chatconnection.yaml"), []byte(before.Files[2].Text), 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 { // root reads a file of mode 0
		if err := os.Chmod(filepath.Join(dir, "chatconnection.yaml"), 0); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/api/save/preview", "/api/save"} {
			var ref refusal
			jsonOf(t, post(h, path, revision), http.StatusUnprocessableEntity, &ref)
			if !strings.HasSuffix(ref.Error, ": chatconnection.yaml in the directory cannot be read (permission denied)") || strings.Contains(ref.Error, dir) {
				t.Errorf("%s of a file that cannot be read: %q", path, ref.Error)
			}
		}
		if err := os.Chmod(filepath.Join(dir, "chatconnection.yaml"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var written struct {
		Written []string `json:"written"`
	}
	jsonOf(t, post(h, "/api/save", revision), http.StatusOK, &written)
	if !reflect.DeepEqual(written.Written, []string{"binding.yaml"}) {
		t.Errorf("written: %q", written.Written)
	}
	if st := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK); st.Dirty || st.Revision != after.Revision {
		t.Errorf("after the save: dirty %v, revision %d", st.Dirty, st.Revision)
	}
	jsonOf(t, post(h, "/api/save", revision), http.StatusOK, &written)
	if written.Written == nil || len(written.Written) != 0 {
		t.Errorf("a second save with nothing changed: %q, want []", written.Written)
	}
}

// A refusal of a save is answered 422 with its reason, and a failure 500 with a fixed text and the error in the log.
func TestSaveRefusedAndFailed(t *testing.T) {
	w := post(newHandler(t, &fakeSession{saveErr: fmt.Errorf("save: %w: binding.yaml is a symbolic link", authoring.ErrRefused)}), "/api/save", `{"revision": 1}`)
	var ref refusal
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &ref) != nil || !strings.Contains(ref.Error, "symbolic link") {
		t.Errorf("a refused save: %d %q", w.Code, w.Body.String())
	}
	var log bytes.Buffer
	h, err := New(&fakeSession{saveErr: errors.New("the disk is full")}, Options{Port: testPort, Token: testToken, Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/save/preview", "/api/save"} {
		log.Reset()
		w := post(h, path, `{"revision": 1}`)
		if w.Code != http.StatusInternalServerError || w.Body.String() != textFailed || !strings.Contains(log.String(), "the disk is full") {
			t.Errorf("%s failed: %d %q, log %q", path, w.Code, w.Body.String(), log.String())
		}
	}
}

// recordingSession is a fakeSession that keeps the change it was given.
type recordingSession struct {
	fakeSession
	change authoring.Change
}

func (r *recordingSession) Apply(ctx context.Context, revision int64, c authoring.Change) (int64, error) {
	r.mu.Lock()
	r.change = c
	r.mu.Unlock()
	return r.fakeSession.Apply(ctx, revision, c)
}

// From the start screen to a saved directory, through the page's API: a recipe in a directory that does not exist yet, a pattern
// changed, the preview, the save. The directory then loads as the session's files do, byte for byte.
func TestSaveEndToEnd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kourier")
	s, err := authoring.New(nil, authoring.Options{Dir: dir, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(t, s)
	st := stateOf(t, post(h, "/api/change", `{"revision": 1, "open": "", "event": "", "change": {"useRecipe": "webhook-github"}}`), http.StatusOK)
	binding := st.Files[1]
	text := strings.Replace(binding.Text, "'^created$'", "'^(created|edited)$'", 1)
	if text == binding.Text {
		t.Fatal("the recipe's Binding has no '^created$'")
	}
	st = stateOf(t, post(h, "/api/change", fmt.Sprintf(`{"revision": %d, "open": %q, "event": "", "change": {"replaceFile": {"name": %q, "text": %q}}}`,
		st.Revision, githubBindingID, binding.Name, text)), http.StatusOK)
	if st.Counts.EventsMissed != 0 || st.Counts.Problems != 0 {
		t.Fatalf("the changed pattern: %+v", st.Counts)
	}
	revision := fmt.Sprintf(`{"revision": %d}`, st.Revision)
	var preview authoring.Preview
	jsonOf(t, post(h, "/api/save/preview", revision), http.StatusOK, &preview)
	if len(preview.Files) != 7 || !preview.Files[0].New || len(preview.Warnings) != 0 { // the recipe's three, and its kept copies' four
		t.Errorf("the preview of a new directory: %+v", preview)
	}
	var written struct {
		Written []string `json:"written"`
	}
	jsonOf(t, post(h, "/api/save", revision), http.StatusOK, &written)
	if len(written.Written) != 7 {
		t.Errorf("written: %q", written.Written)
	}

	saved := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files, inSession []config.File
	for _, e := range entries {
		if e.IsDir() { // examples/, the kept events, which the loader does not read
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, config.File{Name: e.Name(), Data: data})
	}
	for _, f := range saved.Files {
		inSession = append(inSession, config.File{Name: f.Name, Data: []byte(f.Text)})
	}
	if !reflect.DeepEqual(files, inSession) || saved.Dirty {
		t.Errorf("the directory holds %d files, the session %d, dirty %v: they differ", len(files), len(inSession), saved.Dirty)
	}
	fromDir, err := config.LoadFiles(t.Context(), files)
	if err != nil {
		t.Fatal(err)
	}
	fromSession, err := config.LoadFiles(t.Context(), inSession)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromDir, fromSession) {
		t.Error("the directory loads otherwise than the session's files")
	}
}

// Through the page's API, a recipe takes the place of another, and an empty start of a recipe, while the set is in no directory. Once a
// save has put it in one, each is refused with 422 and the session's reason, and the directory is byte for byte as the save left it.
func TestReplaceTheSet(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kourier")
	s, err := authoring.New(nil, authoring.Options{Dir: dir, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(t, s)
	st := stateOf(t, post(h, "/api/change", `{"revision": 1, "open": "", "event": "", "change": {"useRecipe": "webhook-github"}}`), http.StatusOK)
	if !st.Replaceable || st.Recipe != "webhook-github" || st.Start != 1 || len(st.Recipes) == 0 {
		t.Fatalf("after a recipe: replaceable %v, recipe %q, start %d, %d recipes", st.Replaceable, st.Recipe, st.Start, len(st.Recipes))
	}
	st = stateOf(t, post(h, "/api/change", `{"revision": 2, "open": "", "event": "", "change": {"emptySet": true}}`), http.StatusOK)
	if !st.Empty || st.Revision != 3 || st.Start != 2 {
		t.Fatalf("after an empty start: empty %v, revision %d, start %d", st.Empty, st.Revision, st.Start)
	}
	st = stateOf(t, post(h, "/api/change", `{"revision": 3, "open": "", "event": "", "change": {"useRecipe": "webhook-github"}}`), http.StatusOK)
	var written struct {
		Written []string `json:"written"`
	}
	jsonOf(t, post(h, "/api/save", fmt.Sprintf(`{"revision": %d}`, st.Revision)), http.StatusOK, &written)
	before, err := os.ReadDir(dir)
	if err != nil || len(before) != 4 { // the recipe's three files, and examples/, its kept copies
		t.Fatalf("the directory after the save: %d entries, %v", len(before), err)
	}
	texts := map[string][]byte{}
	for _, e := range before {
		if e.IsDir() {
			continue
		}
		if texts[e.Name()], err = os.ReadFile(filepath.Join(dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if st := stateOf(t, serve(h, request(http.MethodGet, "/api/state", nil)), http.StatusOK); st.Replaceable || st.Recipes != nil {
		t.Errorf("after the save: replaceable %v, %d recipes; want false, none", st.Replaceable, len(st.Recipes))
	}
	for _, change := range []string{`{"useRecipe": "sre-triage"}`, `{"emptySet": true}`} {
		var refused struct {
			Error string `json:"error"`
		}
		jsonOf(t, post(h, "/api/change", fmt.Sprintf(`{"revision": %d, "open": "", "event": "", "change": %s}`, st.Revision, change)),
			http.StatusUnprocessableEntity, &refused)
		if !strings.Contains(refused.Error, "refused: ") || !strings.Contains(refused.Error, "--config") {
			t.Errorf("%s after a save: %q; want the session's refusal, naming --config", change, refused.Error)
		}
	}
	after, err := os.ReadDir(dir)
	if err != nil || len(after) != len(before) {
		t.Fatalf("the directory after the refusals: %d entries, %v", len(after), err)
	}
	for _, e := range after {
		if e.IsDir() {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(dir, e.Name())); err != nil || !bytes.Equal(data, texts[e.Name()]) {
			t.Errorf("%s changed after the refusals (%v)", e.Name(), err)
		}
	}
}

// The new trigger the State offers for each type, sent back as the page sends it, the value of an appendItem to the Binding's
// triggers, is written so that the engine reads it: a mention, personMessage or webhookEvent trigger loads, and adds only the
// warnings of a trigger with no match (webhookEvent alone) and of its placeholder prompt (all but mention); a botMessage trigger is
// refused for its sender ID alone, which only the person can name.
func TestANewTriggerLoads(t *testing.T) {
	for _, tc := range []struct {
		recipe, binding, typ string
		warned               []string // the reasons of the warnings it adds, by the path under the new trigger
		problem              string   // the path under the new trigger of the one problem, for a trigger that does not load
	}{
		{"webhook-github", "Binding/acme-webhooks/github-reviews", "webhookEvent", []string{".promptTemplate " + tryout.WarningPlaceholder, ".match " + tryout.WarningCatchAll}, ""},
		{"custom-bot-trigger", "", "mention", nil, ""}, // a Binding takes one mention trigger: this one has none
		{"prompt-agent", "", "personMessage", []string{".promptTemplate " + tryout.WarningPlaceholder}, ""},
		{"prompt-agent", "", "botMessage", nil, ".from.id"},
	} {
		t.Run(tc.recipe+" "+tc.typ, func(t *testing.T) {
			r, ok := recipes.Lookup(tc.recipe)
			if !ok {
				t.Fatalf("no recipe %s", tc.recipe)
			}
			before, err := tryout.Inspect(t.Context(), r.Files)
			if err != nil {
				t.Fatal(err)
			}
			s, err := authoring.New(r.Files, authoring.Options{})
			if err != nil {
				t.Fatal(err)
			}
			binding := tc.binding
			if binding == "" {
				objects := authoring.Objects(r.Files)
				binding = objects[slices.IndexFunc(objects, func(o authoring.Object) bool { return o.Kind == "Binding" })].ID
			}
			h := newHandler(t, s)
			w := serve(h, request(http.MethodGet, "/api/state?open="+binding, nil))
			var raw struct {
				Open struct {
					Form struct {
						Triggers struct {
							Path  string            `json:"path"`
							Items []json.RawMessage `json:"items"`
						} `json:"triggers"`
						Choices struct {
							Types []struct {
								Type       string          `json:"type"`
								NewTrigger json.RawMessage `json:"newTrigger"`
							} `json:"types"`
						} `json:"choices"`
					} `json:"form"`
				} `json:"open"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			f := raw.Open.Form
			i := slices.IndexFunc(f.Choices.Types, func(x struct {
				Type       string          `json:"type"`
				NewTrigger json.RawMessage `json:"newTrigger"`
			}) bool {
				return x.Type == tc.typ
			})
			if i < 0 {
				t.Fatalf("no new trigger of type %s in %s", tc.typ, w.Body.String())
			}
			change := `{"revision": 1, "open": "` + binding + `", "event": "", "change": {"edit": {"object": "` + binding +
				`", "op": "appendItem", "path": "` + f.Triggers.Path + `", "value": ` + string(f.Choices.Types[i].NewTrigger) + `}}}`
			st := stateOf(t, serve(h, request(http.MethodPost, "/api/change", strings.NewReader(change))), http.StatusOK)
			files := make([]config.File, 0, len(st.Files))
			for _, file := range st.Files {
				files = append(files, config.File{Name: file.Name, Data: []byte(file.Text)})
			}
			added := fmt.Sprintf("%s[%d]", f.Triggers.Path, len(f.Triggers.Items))
			after, err := tryout.Inspect(t.Context(), files)
			if tc.problem != "" {
				var ie *tryout.InputError
				if !errors.As(err, &ie) || len(ie.Problems) != 1 || ie.Problems[0].Path != added+tc.problem {
					t.Fatalf("the engine finds %v; want one problem, at %s%s", err, added, tc.problem)
				}
				return
			}
			if err != nil {
				t.Fatalf("the files after the add do not load: %v", err)
			}
			for _, b := range after.Bindings {
				if len(b.Rejections) != 0 {
					t.Errorf("%s is refused: %+v", b.Name, b.Rejections)
				}
			}
			var warned []string
			for _, w := range after.Warnings {
				if !slices.ContainsFunc(before.Warnings, func(x tryout.Problem) bool { return x == w }) {
					rest, ok := strings.CutPrefix(w.Path, added)
					if !ok {
						t.Errorf("a new warning not of the new trigger: %+v", w)
					}
					warned = append(warned, rest+" "+w.Reason)
				}
			}
			if !slices.Equal(warned, tc.warned) {
				t.Errorf("the add warns of %q; want %q", warned, tc.warned)
			}
		})
	}
}
