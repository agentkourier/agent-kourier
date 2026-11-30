package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// quiet is a logger that drops everything.
func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// serving runs serve on a loopback port until the returned stop is called, and returns the base URL and stop, which
// returns serve's result. The test fails if serve has not returned 5 seconds after stop.
func serving(t *testing.T) (base string, stop func() error) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, ln, quiet()) }()
	stopped := false
	stop = func() error {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			stopped = true
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("serve did not return within 5s of its context ending")
			return nil
		}
	}
	t.Cleanup(func() {
		if !stopped {
			_ = stop()
		}
	})
	return "http://" + ln.Addr().String(), stop
}

// do sends a request with body (none when empty) and returns the status and the body.
func do(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

func TestHealthz(t *testing.T) {
	base, _ := serving(t)
	if status, _ := do(t, http.MethodGet, base+"/healthz", ""); status != http.StatusOK {
		t.Errorf("GET /healthz = %d, want 200", status)
	}
}

// TestServesTheSessionsAPI: the binary answers the fake's session calls, as the add-on makes them through the SDK.
func TestServesTheSessionsAPI(t *testing.T) {
	base, stop := serving(t)
	status, body := do(t, http.MethodPost, base+"/v1/sessions", `{"agent":"agent_kind1","environment_id":"env_kind1","metadata":{"a2a_owner":"x"}}`)
	if status != http.StatusOK {
		t.Fatalf("create = %d %s, want 200", status, body)
	}
	var created struct{ ID string }
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.ID == "" {
		t.Fatalf("create answered %s, want a session with an id (%v)", body, err)
	}
	status, body = do(t, http.MethodGet, base+"/v1/sessions", "")
	if status != http.StatusOK || !strings.Contains(body, `"id":"`+created.ID+`"`) || !strings.Contains(body, `"agent_kind1"`) {
		t.Errorf("list = %d %s, want 200 with session %s", status, body, created.ID)
	}
	if status, _ := do(t, http.MethodGet, base+"/v1/nothing", ""); status != http.StatusNotFound {
		t.Errorf("GET /v1/nothing = %d, want 404", status)
	}
	if err := stop(); err != nil {
		t.Errorf("serve = %v after its context ended, want nil", err)
	}
}

// TestServesTheAgentsAPI: the binary answers the fake's agent calls, as the add-on makes them to define agents, and an
// archived agent takes no new session.
func TestServesTheAgentsAPI(t *testing.T) {
	base, _ := serving(t)
	status, body := do(t, http.MethodPost, base+"/v1/agents",
		`{"name":"one","model":{"id":"claude-sonnet-5-5"},"metadata":{"kourier_owner":"team-a/one/uid","kourier_install":"crd-uid"}}`)
	var created struct {
		ID      string
		Version int64
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &created) != nil || created.ID == "" || created.Version != 1 {
		t.Fatalf("create = %d %s, want 200 with an agent at version 1", status, body)
	}
	if status, body := do(t, http.MethodPost, base+"/v1/agents/"+created.ID, `{"system":"be brief"}`); status != http.StatusOK ||
		!strings.Contains(body, `"version":2`) {
		t.Fatalf("update = %d %s, want 200 at version 2", status, body)
	}
	if status, body := do(t, http.MethodGet, base+"/v1/agents", ""); status != http.StatusOK || !strings.Contains(body, `"kourier_install":"crd-uid"`) {
		t.Fatalf("list = %d %s, want 200 with the agent's tags", status, body)
	}
	if status, body := do(t, http.MethodPost, base+"/v1/agents/"+created.ID+"/archive", ""); status != http.StatusOK {
		t.Fatalf("archive = %d %s, want 200", status, body)
	}
	if status, body := do(t, http.MethodPost, base+"/v1/sessions", `{"agent":"`+created.ID+`","environment_id":"env_kind1"}`); status != http.StatusBadRequest {
		t.Fatalf("a session of the archived agent = %d %s, want 400", status, body)
	}
}

// TestStopEndsOpenStreams: an event stream the add-on holds open does not hold up the stop, and the stream answers the
// echo of a message before it.
func TestStopEndsOpenStreams(t *testing.T) {
	base, stop := serving(t)
	_, body := do(t, http.MethodPost, base+"/v1/sessions", `{"agent":"agent_kind1","environment_id":"env_kind1"}`)
	var created struct{ ID string }
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/v1/sessions/"+created.ID+"/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream = %d, want 200", resp.StatusCode)
	}
	if status, body := do(t, http.MethodPost, base+"/v1/sessions/"+created.ID+"/events",
		`{"events":[{"type":"user.message","content":[{"type":"text","text":"hi"}]}]}`); status != http.StatusOK {
		t.Fatalf("send = %d %s, want 200", status, body)
	}
	lines := bufio.NewScanner(resp.Body)
	echoed := false
	for !echoed && lines.Scan() {
		echoed = strings.Contains(lines.Text(), "echo: hi")
	}
	if !echoed {
		t.Fatalf("the stream ended without the echo (%v)", lines.Err())
	}
	if err := stop(); err != nil {
		t.Errorf("serve = %v after its context ended, want nil", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Errorf("the stream did not end cleanly on the stop: %v", err)
	}
}

func TestRunRefusesAnAddressItCannotListenOn(t *testing.T) {
	getenv := func(k string) string {
		if k == "LISTEN_ADDR" {
			return "127.0.0.1:not-a-port"
		}
		return ""
	}
	err := run(t.Context(), getenv, quiet())
	if err == nil || !strings.Contains(err.Error(), "LISTEN_ADDR") {
		t.Errorf("run = %v, want an error that names LISTEN_ADDR", err)
	}
}

func TestListenAddrDefault(t *testing.T) {
	if got := listenAddr(func(string) string { return "" }); got != ":8080" {
		t.Errorf("listenAddr with nothing set = %q, want :8080", got)
	}
	if got := listenAddr(func(string) string { return "127.0.0.1:9" }); got != "127.0.0.1:9" {
		t.Errorf("listenAddr = %q, want the variable's value", got)
	}
}
