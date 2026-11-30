package runtime

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// optionalCheck is testAddon with CallerCheckOptional.
func optionalCheck(st *fakeStore, b Backend) Addon[*fakeStore] {
	a := testAddon(st, b)
	a.CallerCheckOptional = true
	return a
}

// startServing runs a as startListening does, and returns once /readyz answers 200: the leader serves. It needs no
// endpoint at A2APath, as startRun does.
func startServing[S Store](t *testing.T, a Addon[S], env map[string]string, opts Options) *running {
	t.Helper()
	r := startListening(t, a, env, opts)
	waitUntil(t, "the leader to serve", func() bool { return status(r.base+"/readyz") == http.StatusOK })
	return r
}

// An add-on with CallerCheckOptional that starts with no caller check serves no endpoint at A2APath, nor its card, to
// any token, AUTH_DISABLED or not; its agents' endpoints refuse a missing or unlisted token, and serve a listed one.
func TestWithNoCallerCheckTheA2AEndpointIsNotServed(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no check":      {"AUTH_TOKEN_FILE": ""},
		"auth disabled": {"AUTH_TOKEN_FILE": "", "AUTH_DISABLED": "true"},
	} {
		t.Run(name, func(t *testing.T) {
			var logs syncBuffer
			b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
			r := startServing(t, optionalCheck(newFakeStore(), b), env, Options{Log: slog.New(slog.NewJSONHandler(&logs, nil))})
			for _, path := range []string{A2APath, A2APath + CardPath, A2APath + "/"} {
				for _, token := range []string{"", fakeToken, agentTokenA} {
					for _, method := range []string{http.MethodGet, http.MethodPost} {
						if got, _ := call(t, method, r.base+path, token); got != http.StatusNotFound {
							t.Errorf("%s %s with %q = %d, want 404", method, path, token, got)
						}
					}
				}
			}
			for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
				if got := status(r.base + path); got != http.StatusOK {
					t.Errorf("%s = %d, want 200", path, got)
				}
			}
			for _, token := range []string{"", agentTokenA, fakeToken} {
				for _, path := range []string{agentA.Path, agentA.Path + CardPath} {
					if got, _ := call(t, http.MethodPost, r.base+path, token); got != http.StatusUnauthorized {
						t.Errorf("%s with %q and no digests = %d, want 401", path, token, got)
					}
				}
			}
			b.endpoint(agentA.Path).SetDigests(digestsOf(t, agentTokenA))
			for token, want := range map[string]int{"": http.StatusUnauthorized, agentTokenB: http.StatusUnauthorized,
				fakeToken: http.StatusUnauthorized, agentTokenA: http.StatusOK} {
				if got, _ := call(t, http.MethodPost, r.base+agentA.Path, token); got != want {
					t.Errorf("A with %q = %d, want %d", token, got, want)
				}
				if got, _ := call(t, http.MethodGet, r.base+agentA.Path+CardPath, token); got != want {
					t.Errorf("A's card with %q = %d, want %d", token, got, want)
				}
			}
			line := logs.String()
			if !strings.Contains(line, `"auth":"none"`) || strings.Contains(line, `"card":`) {
				t.Errorf("the listening line names a card, or a caller check other than none: %s", line)
			}
			if disabled := strings.Contains(line, "AUTH_DISABLED=true opens nothing"); disabled != (env["AUTH_DISABLED"] == "true") {
				t.Errorf("the log warns of AUTH_DISABLED = %v, want %v: %s", disabled, env["AUTH_DISABLED"] == "true", line)
			}
		})
	}
}

// With no caller check, the check of the endpoint at A2APath, which the leader's own handler still holds, refuses every
// request, whatever it carries, and keeps no token file to watch.
func TestWithNoCallerCheckTheInternalCheckRefusesEveryRequest(t *testing.T) {
	a := optionalCheck(newFakeStore(), &scripted{})
	for name, env := range map[string]map[string]string{
		"authorization": {},
		"auth disabled": {"AUTH_DISABLED": "true"},
		"own header":    {"AUTH_HEADER": "X-Kourier-Token"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _, err := Parse(a, func(k string) string { return env[k] })
			if err != nil || !cfg.NoCallerCheck {
				t.Fatalf("Parse = NoCallerCheck %v, %v; want no caller check", cfg.NoCallerCheck, err)
			}
			check, watch, err := callerCheck(a, cfg, slog.New(slog.DiscardHandler), newTel(t))
			if err != nil || watch != nil {
				t.Fatalf("callerCheck = watch %v, %v; want no watch", watch != nil, err)
			}
			reached := false
			h := check.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
			for _, token := range []string{"", fakeToken, agentTokenA} {
				for header, value := range map[string]string{"Authorization": "Bearer " + token, "X-Kourier-Token": token} {
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, A2APath, nil)
					if token != "" {
						req.Header.Set(header, value)
					}
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Code != http.StatusUnauthorized || reached {
						t.Fatalf("%s %q = %d (reached %v), want 401", header, token, rec.Code, reached)
					}
				}
			}
		})
	}
}

// With CallerCheckOptional and a caller check configured, the endpoint at A2APath and its card are served as without
// it.
func TestWithTheOptInAndATokenFileTheA2AEndpointIsServed(t *testing.T) {
	r := startRun(t, optionalCheck(newFakeStore(), &scripted{}), nil, Options{})
	for token, want := range map[string]int{"": http.StatusUnauthorized, agentTokenA: http.StatusUnauthorized, fakeToken: http.StatusOK} {
		for path, method := range map[string]string{A2APath: http.MethodPost, A2APath + CardPath: http.MethodGet} {
			if got, _ := call(t, method, r.base+path, token); got != want {
				t.Errorf("%s %s with %q = %d, want %d", method, path, token, got, want)
			}
		}
	}
}

// Without CallerCheckOptional an add-on with no caller check is refused at start, word for word as before the opt-in.
func TestWithoutTheOptInNoCallerCheckIsRefused(t *testing.T) {
	const want = "AUTH_TOKEN_FILE is required (or AUTH_DISABLED=true on a loopback LISTEN_ADDR)"
	a := testAddon(newFakeStore(), &scripted{})
	if _, _, err := Parse(a, func(string) string { return "" }); err == nil || err.Error() != want {
		t.Fatalf("Parse = %v, want %s", err, want)
	}
	var stdout, stderr bytes.Buffer
	if code := Command(a, nil, &stdout, &stderr, func(string) string { return "" }); code != ExitUsage ||
		!strings.Contains(stderr.String(), `"msg":"configuration","error":"`+want+`"`) {
		t.Fatalf("Command = %d, stderr %s; want %d and the refusal", code, stderr.String(), ExitUsage)
	}
	cfg, _, err := Parse(a, func(k string) string { return map[string]string{"AUTH_DISABLED": "true"}[k] })
	if err != nil || cfg.NoCallerCheck || !cfg.AuthDisabled {
		t.Fatalf("Parse with AUTH_DISABLED = NoCallerCheck %v AuthDisabled %v, %v; want the check off as before", cfg.NoCallerCheck, cfg.AuthDisabled, err)
	}
}

// a2aRoute is scripted with a route of its own at path, which the kit keeps for the endpoint at A2APath.
type a2aRoute struct {
	*scripted
	path string
}

func (b a2aRoute) Routes(mux *http.ServeMux) {
	mux.HandleFunc(b.path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
}

// A backend's route at A2APath or its card's stops Run with the mux's panic on a duplicate pattern, with no caller
// check as with one: the kit holds both paths, and with no caller check answers 404 there itself.
func TestABackendRouteAtTheA2APathPanicsWithOrWithoutACallerCheck(t *testing.T) {
	for _, path := range []string{A2APath, A2APath + CardPath} {
		for name, env := range map[string]map[string]string{
			"no check":      {"AUTH_TOKEN_FILE": ""},
			"auth disabled": {"AUTH_TOKEN_FILE": "", "AUTH_DISABLED": "true"},
			"token file":    {"AUTH_TOKEN_FILE": tokenFile(t)},
		} {
			t.Run(name+" "+path, func(t *testing.T) {
				a := optionalCheck(newFakeStore(), a2aRoute{&scripted{}, path})
				all := map[string]string{"LISTEN_ADDR": "127.0.0.1:0", "PUBLIC_URL": "http://kit.test/a2a", "SQLITE_PATH": "/unused/by/the/fake.db"}
				for k, v := range env {
					all[k] = v
				}
				cfg, own, err := Parse(a, func(k string) string { return all[k] })
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				// A Run that does not panic stops once it listens, and the test fails rather than hangs.
				opts := Options{Log: slog.New(slog.DiscardHandler), Telemetry: newTel(t), Listening: func(net.Addr) { cancel() }}
				got := func() (recovered any) {
					defer func() { recovered = recover() }()
					_ = Run(ctx, a, cfg, own, opts)
					return nil
				}()
				if got == nil || !strings.Contains(fmt.Sprint(got), path) {
					t.Fatalf("Run with a backend route at %s: recovered %v, want the duplicate pattern's panic", path, got)
				}
			})
		}
	}
}
