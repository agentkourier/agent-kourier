package web

import (
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/authoring"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// TestLimitsPage holds docs/reference/limits.md to the bounds of the guards.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Bytes(t, "uiRequest", MaxRequestBytes)
	limitsdoc.Count(t, "uiToken", TokenBytes)
}

// A token is TokenBytes of randomness in hexadecimal, and each is new.
func TestNewToken(t *testing.T) {
	seen := map[string]bool{}
	for range 64 {
		tok, err := NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if b, err := hex.DecodeString(tok); err != nil || len(b) != TokenBytes || tok != strings.ToLower(tok) {
			t.Fatalf("token %q is not %d bytes in lowercase hexadecimal", tok, TokenBytes)
		}
		if seen[tok] {
			t.Fatal("a token came twice")
		}
		seen[tok] = true
	}
}

// New refuses a port or a token it cannot guard with.
func TestNewRefusesWhatItCannotGuardWith(t *testing.T) {
	for _, o := range []Options{
		{Port: 0, Token: testToken},
		{Port: 65536, Token: testToken},
		{Port: testPort, Token: ""},
		{Port: testPort, Token: testToken[:62]},
		{Port: testPort, Token: testToken + "00"},
		{Port: testPort, Token: strings.Repeat("g", 64)},
	} {
		if _, err := New(&fakeSession{}, o); err == nil {
			t.Errorf("New with port %d and a token of %d characters: no error", o.Port, len(o.Token))
		} else if o.Token != "" && strings.Contains(err.Error(), o.Token) {
			t.Errorf("New's error holds the token: %v", err)
		}
	}
}

// Only a Host of the server's own is served, for a file of the page and for the API alike: it is what stops a name that was pointed
// at 127.0.0.1 (DNS rebinding).
func TestHostGuard(t *testing.T) {
	p := strconv.Itoa(testPort)
	for _, tc := range []struct {
		host string
		ok   bool
	}{
		{"127.0.0.1:" + p, true},
		{"localhost:" + p, true},
		{"attacker.example:" + p, false},
		{"attacker.example", false},
		{"127.0.0.1:" + strconv.Itoa(testPort+1), false},
		{"localhost:" + strconv.Itoa(testPort+1), false},
		{"127.0.0.1", false},
		{"localhost", false},
		{"", false},
		{"LOCALHOST:" + p, false},
		{"LocalHost:" + p, false},
		{"localhost.:" + p, false},
		{"127.0.0.1.:" + p, false},
		{"[::1]:" + p, false},
		{"[::ffff:127.0.0.1]:" + p, false},
		{"0.0.0.0:" + p, false},
		{"127.1:" + p, false},
		{"2130706433:" + p, false},
		{"127.0.0.1:" + p + " ", false},
		{"127.0.0.1:0" + p, false},
	} {
		h := newHandler(t, &fakeSession{state: &authoring.State{}})
		for _, path := range []string{"/", "/api/state"} {
			r := request(http.MethodGet, path, nil)
			r.Host = tc.host
			w := serve(h, r)
			if got := w.Code == http.StatusOK; got != tc.ok {
				t.Errorf("Host %q, %s: %d, want served %v", tc.host, path, w.Code, tc.ok)
			}
			if !tc.ok && (w.Code != http.StatusForbidden || w.Body.String() != textForbidden) {
				t.Errorf("Host %q, %s: %d %q, want 403 %q", tc.host, path, w.Code, w.Body.String(), textForbidden)
			}
		}
	}
}

// An Origin, when a request has one, must be the page's own: the origin of the Host the request names.
func TestOriginGuard(t *testing.T) {
	p := strconv.Itoa(testPort)
	for _, tc := range []struct {
		host    string
		origins []string
		ok      bool
	}{
		{"127.0.0.1:" + p, nil, true},
		{"127.0.0.1:" + p, []string{"http://127.0.0.1:" + p}, true},
		{"localhost:" + p, []string{"http://localhost:" + p}, true},
		{"127.0.0.1:" + p, []string{"http://localhost:" + p}, false},
		{"localhost:" + p, []string{"http://127.0.0.1:" + p}, false},
		{"127.0.0.1:" + p, []string{"null"}, false},
		{"127.0.0.1:" + p, []string{""}, false},
		{"127.0.0.1:" + p, []string{"https://127.0.0.1:" + p}, false},
		{"127.0.0.1:" + p, []string{"http://127.0.0.1:" + p + "/"}, false},
		{"127.0.0.1:" + p, []string{"http://127.0.0.1:" + strconv.Itoa(testPort+1)}, false},
		{"127.0.0.1:" + p, []string{"http://attacker.example"}, false},
		{"127.0.0.1:" + p, []string{"http://127.0.0.1:" + p, "http://127.0.0.1:" + p}, false},
		{"127.0.0.1:" + p, []string{"HTTP://127.0.0.1:" + p}, false},
	} {
		h := newHandler(t, &fakeSession{state: &authoring.State{}})
		for _, path := range []string{"/", "/api/state"} {
			r := request(http.MethodGet, path, nil)
			r.Host = tc.host
			for _, o := range tc.origins {
				r.Header.Add("Origin", o)
			}
			w := serve(h, r)
			if got := w.Code == http.StatusOK; got != tc.ok {
				t.Errorf("Host %q, Origin %q, %s: %d, want served %v", tc.host, tc.origins, path, w.Code, tc.ok)
			}
			if !tc.ok && w.Code != http.StatusForbidden {
				t.Errorf("Host %q, Origin %q, %s: %d, want 403", tc.host, tc.origins, path, w.Code)
			}
		}
	}
}

// The API takes the token from its header alone, once, as it is: a request without it, with another value, or with it anywhere else
// is refused. The files of the page need none.
func TestTokenGuard(t *testing.T) {
	other := strings.Repeat("0", 64)
	for _, tc := range []struct {
		name  string
		setup func(r *http.Request)
		ok    bool
	}{
		{"right", func(*http.Request) {}, true},
		{"missing", func(r *http.Request) { r.Header.Del(TokenHeader) }, false},
		{"empty", func(r *http.Request) { r.Header.Set(TokenHeader, "") }, false},
		{"wrong", func(r *http.Request) { r.Header.Set(TokenHeader, other) }, false},
		{"a prefix", func(r *http.Request) { r.Header.Set(TokenHeader, testToken[:32]) }, false},
		{"longer", func(r *http.Request) { r.Header.Set(TokenHeader, testToken+"0") }, false},
		{"in capitals", func(r *http.Request) { r.Header.Set(TokenHeader, strings.ToUpper(testToken)) }, false},
		{"with a space", func(r *http.Request) { r.Header.Set(TokenHeader, testToken+" ") }, false},
		{"twice", func(r *http.Request) { r.Header.Add(TokenHeader, testToken) }, false},
		{"right and wrong", func(r *http.Request) { r.Header.Add(TokenHeader, other) }, false},
		{"in the query", func(r *http.Request) {
			r.Header.Del(TokenHeader)
			r.URL.RawQuery = "t=" + testToken
		}, false},
		{"in the query as the header's name", func(r *http.Request) {
			r.Header.Del(TokenHeader)
			r.URL.RawQuery = TokenHeader + "=" + testToken
		}, false},
		{"in a cookie", func(r *http.Request) {
			r.Header.Del(TokenHeader)
			r.AddCookie(&http.Cookie{Name: "t", Value: testToken})
			r.AddCookie(&http.Cookie{Name: TokenHeader, Value: testToken})
		}, false},
		{"as a bearer", func(r *http.Request) {
			r.Header.Del(TokenHeader)
			r.Header.Set("Authorization", "Bearer "+testToken)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{state: &authoring.State{}}
			r := request(http.MethodGet, "/api/state", nil)
			tc.setup(r)
			w := serve(newHandler(t, s), r)
			if got := w.Code == http.StatusOK; got != tc.ok {
				t.Errorf("%d %q, want served %v", w.Code, w.Body.String(), tc.ok)
			}
			if !tc.ok && (w.Code != http.StatusForbidden || w.Body.String() != textForbidden || s.calls != 0) {
				t.Errorf("%d %q, %d calls of the session; want 403 %q and none", w.Code, w.Body.String(), s.calls, textForbidden)
			}
			// The save calls are guarded alike.
			for _, path := range savePaths {
				s := &fakeSession{state: &authoring.State{}}
				r := request(http.MethodPost, path, strings.NewReader(`{"revision": 1}`))
				tc.setup(r)
				w := serve(newHandler(t, s), r)
				if got := w.Code == http.StatusOK; got != tc.ok {
					t.Errorf("%s: %d %q, want served %v", path, w.Code, w.Body.String(), tc.ok)
				}
				if !tc.ok && (w.Code != http.StatusForbidden || s.calls != 0) {
					t.Errorf("%s: %d, %d calls of the session; want 403 and none", path, w.Code, s.calls)
				}
			}
			// A file of the page is served with no token, and with any.
			r = request(http.MethodGet, "/", nil)
			tc.setup(r)
			if w := serve(newHandler(t, s), r); w.Code != http.StatusOK {
				t.Errorf("the page: %d", w.Code)
			}
		})
	}
}

// Each guard refuses on its own, and the first that a request fails is the one that answers: Host, Origin, token, the call, its method,
// the body's type, the body's size, the body.
func TestGuardOrder(t *testing.T) {
	big := strings.NewReader(strings.Repeat(" ", MaxRequestBytes+1))
	for _, tc := range []struct {
		name  string
		setup func(r *http.Request)
		want  int
	}{
		{"a foreign Host first", func(r *http.Request) {
			r.Host = "attacker.example"
			r.Header.Set("Origin", "http://attacker.example")
			r.Header.Del(TokenHeader)
			r.URL.Path = "/api/nothing"
		}, http.StatusForbidden},
		{"a foreign Origin before the token", func(r *http.Request) {
			r.Header.Set("Origin", "http://attacker.example")
			r.URL.Path = "/api/nothing"
		}, http.StatusForbidden},
		{"the token before the call", func(r *http.Request) {
			r.Header.Del(TokenHeader)
			r.URL.Path = "/api/nothing"
		}, http.StatusForbidden},
		{"the call before the method", func(r *http.Request) {
			r.URL.Path = "/api/nothing"
			r.Method = http.MethodDelete
		}, http.StatusNotFound},
		{"the method before the body's type", func(r *http.Request) {
			r.Method = http.MethodPut
			r.Header.Set("Content-Type", "text/plain")
		}, http.StatusMethodNotAllowed},
		{"the body's type before its size", func(r *http.Request) {
			r.Header.Set("Content-Type", "text/plain")
			r.ContentLength = MaxRequestBytes + 1
		}, http.StatusUnsupportedMediaType},
		{"the size given before the body", func(r *http.Request) {
			r.ContentLength = MaxRequestBytes + 1
		}, http.StatusRequestEntityTooLarge},
		{"the size read before the body", func(r *http.Request) {
			r.ContentLength = -1
			r.Body = noCloser{big}
		}, http.StatusRequestEntityTooLarge},
		{"the body", func(*http.Request) {}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{state: &authoring.State{}}
			r := request(http.MethodPost, "/api/change", strings.NewReader("not JSON"))
			tc.setup(r)
			w := serve(newHandler(t, s), r)
			if w.Code != tc.want {
				t.Errorf("%d %q, want %d", w.Code, w.Body.String(), tc.want)
			}
			if s.calls != 0 {
				t.Errorf("the session was called %d times", s.calls)
			}
		})
	}
}

// noCloser is a body of unknown length.
type noCloser struct{ *strings.Reader }

func (noCloser) Close() error { return nil }

// Each call takes its one method, and a file of the page GET and HEAD. An OPTIONS request, a browser's preflight, is refused, so a
// script of another origin is never let through.
func TestMethods(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         int
		allow        string
	}{
		{http.MethodGet, "/api/state", http.StatusOK, ""},
		{http.MethodPost, "/api/state", http.StatusMethodNotAllowed, "GET"},
		{http.MethodHead, "/api/state", http.StatusMethodNotAllowed, "GET"},
		{http.MethodOptions, "/api/state", http.StatusMethodNotAllowed, "GET"},
		{http.MethodGet, "/api/change", http.StatusMethodNotAllowed, "POST"},
		{http.MethodPut, "/api/change", http.StatusMethodNotAllowed, "POST"},
		{http.MethodOptions, "/api/change", http.StatusMethodNotAllowed, "POST"},
		{http.MethodGet, "/api/event", http.StatusMethodNotAllowed, "POST"},
		{http.MethodDelete, "/api/event", http.StatusMethodNotAllowed, "POST"},
		{http.MethodGet, "/api/save/preview", http.StatusMethodNotAllowed, "POST"},
		{http.MethodPut, "/api/save/preview", http.StatusMethodNotAllowed, "POST"},
		{http.MethodOptions, "/api/save/preview", http.StatusMethodNotAllowed, "POST"},
		{http.MethodGet, "/api/save", http.StatusMethodNotAllowed, "POST"},
		{http.MethodDelete, "/api/save", http.StatusMethodNotAllowed, "POST"},
		{http.MethodOptions, "/api/save", http.StatusMethodNotAllowed, "POST"},
		{http.MethodGet, "/api/save/", http.StatusNotFound, ""},
		{http.MethodGet, "/", http.StatusOK, ""},
		{http.MethodHead, "/", http.StatusOK, ""},
		{http.MethodPost, "/", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodOptions, "/js/main.js", http.StatusMethodNotAllowed, "GET, HEAD"},
	} {
		r := request(tc.method, tc.path, nil)
		w := serve(newHandler(t, &fakeSession{state: &authoring.State{}}), r)
		if w.Code != tc.want || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: %d, Allow %q; want %d, Allow %q", tc.method, tc.path, w.Code, w.Header().Get("Allow"), tc.want, tc.allow)
		}
		if tc.want == http.StatusMethodNotAllowed && w.Body.String() != textMethodNotAllowed {
			t.Errorf("%s %s: %q", tc.method, tc.path, w.Body.String())
		}
		if tc.method == http.MethodHead && tc.want == http.StatusOK && w.Body.Len() != 0 {
			t.Errorf("HEAD %s has a body", tc.path)
		}
	}
}

// A body of the API is JSON by its Content-Type, given once.
func TestContentTypeGuard(t *testing.T) {
	for _, tc := range []struct {
		types []string
		ok    bool
	}{
		{[]string{"application/json"}, true},
		{[]string{"application/json; charset=utf-8"}, true},
		{[]string{"Application/JSON"}, true},
		{nil, false},
		{[]string{""}, false},
		{[]string{"text/plain"}, false},
		{[]string{"text/plain; charset=utf-8"}, false},
		{[]string{"application/x-www-form-urlencoded"}, false},
		{[]string{"multipart/form-data; boundary=x"}, false},
		{[]string{"application/jsonx"}, false},
		{[]string{"application/json-patch+json"}, false},
		{[]string{"application/json;"}, true},
		{[]string{"application/json", "application/json"}, false},
	} {
		for path, body := range map[string]string{
			"/api/event":        `{"kind": "webhook", "body": "{}"}`,
			"/api/save/preview": `{"revision": 1}`,
			"/api/save":         `{"revision": 1}`,
		} {
			s := &fakeSession{state: &authoring.State{}}
			r := request(http.MethodPost, path, strings.NewReader(body))
			r.Header.Del("Content-Type")
			for _, ct := range tc.types {
				r.Header.Add("Content-Type", ct)
			}
			w := serve(newHandler(t, s), r)
			if got := w.Code == http.StatusOK; got != tc.ok {
				t.Errorf("%s, Content-Type %q: %d %q, want served %v", path, tc.types, w.Code, w.Body.String(), tc.ok)
			}
			if !tc.ok && (w.Code != http.StatusUnsupportedMediaType || w.Body.String() != textNotJSON || s.calls != 0) {
				t.Errorf("%s, Content-Type %q: %d %q, %d calls; want 415 and none", path, tc.types, w.Code, w.Body.String(), s.calls)
			}
		}
	}
}

// A body is read to MaxRequestBytes and no further: one of that size is taken, and a longer one refused with 413 whether its length is
// given or not.
func TestBodyCap(t *testing.T) {
	body := func(n int) string {
		const head, tail = `{"kind": "webhook", "body": "`, `"}`
		return head + strings.Repeat("a", n-len(head)-len(tail)) + tail
	}
	for _, tc := range []struct {
		name   string
		size   int
		length bool
		want   int
	}{
		{"at the cap, its length given", MaxRequestBytes, true, http.StatusOK},
		{"at the cap, its length not given", MaxRequestBytes, false, http.StatusOK},
		{"past the cap, its length given", MaxRequestBytes + 1, true, http.StatusRequestEntityTooLarge},
		{"past the cap, its length not given", MaxRequestBytes + 1, false, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeSession{state: &authoring.State{}}
			b := body(tc.size)
			r := request(http.MethodPost, "/api/event", nil)
			r.Body, r.ContentLength = noCloser{strings.NewReader(b)}, int64(len(b))
			r.Header.Set("Content-Type", "application/json")
			if !tc.length {
				r.ContentLength = -1
			}
			w := serve(newHandler(t, s), r)
			if w.Code != tc.want {
				t.Fatalf("%d %q, want %d", w.Code, w.Body.String(), tc.want)
			}
			if tc.want == http.StatusRequestEntityTooLarge && (w.Body.String() != textTooLarge || s.calls != 0) {
				t.Errorf("%q, %d calls of the session", w.Body.String(), s.calls)
			}
			if tc.want == http.StatusOK && len(s.event.Body) != tc.size-len(`{"kind": "webhook", "body": ""}`) {
				t.Errorf("the session took a body of %d bytes", len(s.event.Body))
			}
		})
	}
}

// savePaths are the calls of the save.
var savePaths = []string{"/api/save/preview", "/api/save"}

// The body of a save call is read to MaxRequestBytes and no further, as any call's.
func TestSaveBodyCap(t *testing.T) {
	body := func(n int) string {
		const object = `{"revision": 1}`
		return object + strings.Repeat(" ", n-len(object))
	}
	for _, path := range savePaths {
		for _, tc := range []struct {
			size   int
			length bool
			want   int
		}{
			{MaxRequestBytes, true, http.StatusOK},
			{MaxRequestBytes, false, http.StatusOK},
			{MaxRequestBytes + 1, true, http.StatusRequestEntityTooLarge},
			{MaxRequestBytes + 1, false, http.StatusRequestEntityTooLarge},
		} {
			s := &fakeSession{state: &authoring.State{}}
			b := body(tc.size)
			r := request(http.MethodPost, path, nil)
			r.Body, r.ContentLength = noCloser{strings.NewReader(b)}, int64(len(b))
			r.Header.Set("Content-Type", "application/json")
			if !tc.length {
				r.ContentLength = -1
			}
			w := serve(newHandler(t, s), r)
			if w.Code != tc.want {
				t.Errorf("%s, %d bytes, length given %v: %d %q, want %d", path, tc.size, tc.length, w.Code, w.Body.String(), tc.want)
			}
			if tc.want == http.StatusRequestEntityTooLarge && (w.Body.String() != textTooLarge || s.calls != 0) {
				t.Errorf("%s: %q, %d calls of the session", path, w.Body.String(), s.calls)
			}
		}
	}
}

// newHandlerFor returns a handler of a fake session on port.
func newHandlerFor(t *testing.T, port int) *Handler {
	t.Helper()
	h, err := New(&fakeSession{state: &authoring.State{}}, Options{Port: port, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Through a real server on 127.0.0.1, as a browser reaches it: the client's own Host is served, and another refused.
func TestGuardsOverTheNetwork(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	srv.Config.Handler = newHandlerFor(t, port)
	srv.Start()
	defer srv.Close()
	for _, tc := range []struct {
		host string
		want int
	}{
		{"", http.StatusOK},
		{"localhost:" + strconv.Itoa(port), http.StatusOK},
		{"rebound.example:" + strconv.Itoa(port), http.StatusForbidden},
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/state", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = tc.host
		r.Header.Set(TokenHeader, testToken)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("Host %q: %d, want %d", tc.host, resp.StatusCode, tc.want)
		}
		checkSecurityHeaders(t, "Host "+tc.host, resp.Header)
	}
}
