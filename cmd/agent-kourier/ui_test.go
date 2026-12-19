package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/internal/authoring"
	"github.com/agentkourier/agent-kourier/internal/authoring/web"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/test/stubagent"
)

// startLine is the line the command prints at start, the only one that holds the token.
var startLine = regexp.MustCompile(`^agent-kourier ui \(experimental\): http://127\.0\.0\.1:([0-9]+)/#t=([0-9a-f]{64})\n$`)

// The recipe the command's tests serve, and its Binding.
const (
	uiRecipeDir     = "../../examples/recipes/webhook-github/kourier"
	uiGitHubBinding = "Binding/acme-webhooks/github-reviews"
)

// syncBuffer is a buffer that the command and the test may use at once.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeOpener is an opener that opens no browser: it records each path it is given, with the file's content and mode as they were
// when it was called, and answers err. When it starts, its exit is what the test sends on exited, which none does unless it says so:
// an opener that never ends.
type fakeOpener struct {
	mu     sync.Mutex
	err    error
	exited chan error
	paths  []string
	data   []string
	modes  []os.FileMode
}

func (f *fakeOpener) open(_ context.Context, path string) (<-chan error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, path)
	data, _ := os.ReadFile(path)
	f.data = append(f.data, string(data))
	if fi, err := os.Stat(path); err == nil {
		f.modes = append(f.modes, fi.Mode().Perm())
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.exited == nil {
		f.exited = make(chan error)
	}
	return f.exited, nil
}

// called waits until the command has called the opener, which it does after its start line, and returns the path it gave.
func (f *fakeOpener) called(t *testing.T) string {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		paths := f.paths
		f.mu.Unlock()
		if len(paths) > 0 {
			return paths[0]
		}
	}
	t.Fatal("the command did not call the opener")
	return ""
}

// redirectDir points the temporary directory, where the command writes the opener's file, at a directory of the test's own, and fails
// the test if anything is left in it when the test ends. Called before startUI, its check runs after the command has stopped.
func redirectDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Cleanup(func() {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("the temporary directory holds %v (%v) after the command stopped", entries, err)
		}
	})
	return dir
}

// uiRun is a run of the command that a test started.
type uiRun struct {
	stdout, stderr *syncBuffer
	port           int
	token          string
	stop           context.CancelFunc
	code           chan int
}

// startUI runs serveUI with o and open until the test stops it, and waits for its start line.
func startUI(t *testing.T, o uiOptions, open opener) *uiRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &uiRun{stdout: &syncBuffer{}, stderr: &syncBuffer{}, stop: cancel, code: make(chan int, 1)}
	go func() { r.code <- serveUI(ctx, o, r.stdout, r.stderr, open) }()
	t.Cleanup(func() { r.end(t) })
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case code := <-r.code:
			r.code <- code
			t.Fatalf("the command exited %d before it served: %s", code, r.stderr.String())
		default:
		}
		if m := startLine.FindStringSubmatch(r.stdout.String()); m != nil {
			r.port, _ = strconv.Atoi(m[1])
			r.token = m[2]
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no start line: stdout %q, stderr %q", r.stdout.String(), r.stderr.String())
	return nil
}

// end stops the run and returns its exit code.
func (r *uiRun) end(t *testing.T) int {
	t.Helper()
	r.stop()
	select {
	case code := <-r.code:
		r.code <- code
		return code
	case <-time.After(20 * time.Second):
		t.Fatal("the command did not stop")
		return -1
	}
}

// get asks the run's server for path with token (none when empty) and Host host (the address's own when empty).
func (r *uiRun) get(t *testing.T, path, token, host string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(r.port)+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set(web.TokenHeader, token)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}

// state asks the run's server for the State with the query q.
func (r *uiRun) state(t *testing.T, q string) *authoring.State {
	t.Helper()
	code, body := r.get(t, "/api/state"+q, r.token, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/state%s: %d %s", q, code, body)
	}
	var st authoring.State
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

// The command line, parsed as try's is: an error names no value that looks like a token.
func TestParseUI(t *testing.T) {
	secrets := t.TempDir()
	notDir := filepath.Join(secrets, "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		args    []string
		env     env
		want    uiOptions
		wantErr string
	}{
		{"defaults", nil, env{}, uiOptions{configDir: "kourier"}, ""},
		{"the directory from the environment", nil, env{"AGENTKOURIER_CONFIG_DIR": "/etc/k"}, uiOptions{configDir: "/etc/k"}, ""},
		{"an empty variable falls back", nil, env{"AGENTKOURIER_CONFIG_DIR": ""}, uiOptions{configDir: "kourier"}, ""},
		{"an empty directory", []string{"--config", ""}, env{}, uiOptions{}, "--config is empty; give the directory of the config files"},
		{"an empty directory over the variable", []string{"--config="}, env{"AGENTKOURIER_CONFIG_DIR": "/etc/k"}, uiOptions{},
			"--config is empty; give the directory of the config files"},
		{"every flag", []string{"--config", "c", "--port", "8123", "--no-open", "--secrets", secrets, "--agent-url", "http://127.0.0.1:8083"}, env{},
			uiOptions{configDir: "c", port: 8123, noOpen: true, secrets: secrets, agentURL: "http://127.0.0.1:8083"}, ""},
		{"the highest port", []string{"--port", "65535"}, env{}, uiOptions{configDir: "kourier", port: 65535}, ""},
		{"an argument", []string{"--no-open", "kourier"}, env{}, uiOptions{}, "unexpected argument at position 1"},
		{"a port below 0", []string{"--port", "-1"}, env{}, uiOptions{}, "--port must be from 0 to 65535"},
		{"a port past 65535", []string{"--port", "65536"}, env{}, uiOptions{}, "--port must be from 0 to 65535"},
		{"a port that is no number", []string{"--port", "8o8o"}, env{}, uiOptions{}, "invalid value"},
		{"an address for a port", []string{"--port", "0.0.0.0:80"}, env{}, uiOptions{}, "invalid value"},
		{"a token for a port", []string{"--port", "xoxb-CANARY-1"}, env{}, uiOptions{}, "[redacted]"},
		{"a token for a flag", []string{"--xoxp-CANARY-2"}, env{}, uiOptions{}, "[redacted]"},
		{"an address with no secrets", []string{"--agent-url", "http://127.0.0.1:8083"}, env{}, uiOptions{}, "--agent-url goes only with --secrets"},
		{"secrets that are no directory", []string{"--secrets", notDir}, env{}, uiOptions{}, "--secrets: <secrets> is not a directory"},
		{"secrets that are not there", []string{"--secrets", filepath.Join(secrets, "none")}, env{}, uiOptions{}, "--secrets: <secrets> is not a directory"},
		{"a flag of try", []string{"--sample", "x"}, env{}, uiOptions{}, "flag provided but not defined"},
		{"an address of another host", []string{"--secrets", secrets, "--agent-url", "https://agent.example.com"}, env{}, uiOptions{},
			"--agent-url https://agent.example.com: it must name a loopback host (127.0.0.1, ::1 or localhost), not agent.example.com"},
		{"an address with credentials", []string{"--secrets", secrets, "--agent-url", "http://me:CANARY-5@127.0.0.1:8083"}, env{}, uiOptions{},
			"--agent-url http://[redacted]@127.0.0.1:8083: it must have no credentials, query or fragment"},
		{"an address with a query", []string{"--secrets", secrets, "--agent-url", "http://127.0.0.1:8083/?t=CANARY-6"}, env{}, uiOptions{},
			"--agent-url http://127.0.0.1:8083/?[redacted]: it must have no credentials, query or fragment"},
		{"an address with a fragment", []string{"--secrets", secrets, "--agent-url", "http://localhost:8083/#CANARY-7"}, env{}, uiOptions{},
			"it must have no credentials, query or fragment"},
		{"an address of another scheme", []string{"--secrets", secrets, "--agent-url", "ftp://127.0.0.1"}, env{}, uiOptions{},
			"--agent-url ftp://127.0.0.1: it must be an http or https URL with a host"},
		{"an address with no scheme", []string{"--secrets", secrets, "--agent-url", "127.0.0.1:8083"}, env{}, uiOptions{},
			"it must be an http or https URL with a host"},
		{"an IPv6 loopback address", []string{"--secrets", secrets, "--agent-url", "http://[::1]:8083/a2a"}, env{},
			uiOptions{configDir: "kourier", secrets: secrets, agentURL: "http://[::1]:8083/a2a"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseUI(tc.args, tc.env.get)
			if tc.wantErr == "" {
				if err != nil || got != tc.want {
					t.Errorf("parseUI(%q) = %+v, %v; want %+v", tc.args, got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("parseUI(%q) error %v, want one that says %q", tc.args, err, tc.wantErr)
			}
			for _, leak := range []string{"CANARY", secrets} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("the error holds %q: %v", leak, err)
				}
			}
		})
	}
	if _, err := parseUI([]string{"--help"}, env{}.get); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("--help: %v, want flag.ErrHelp", err)
	}
}

// The command through run: its help, which says it is experimental, and a wrong command line, which is exit 2 and echoes nothing.
func TestUICommandLine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"ui", "--help"}, "dev", &stdout, &stderr, env{}.get); code != exitOK || stderr.String() != uiUsage || stdout.Len() != 0 {
		t.Errorf("ui --help: %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(uiUsage, "Experimental.") {
		t.Error("the help does not say the command is experimental")
	}
	for _, args := range [][]string{{"ui", "xoxb-CANARY-3"}, {"ui", "--port", "xoxb-CANARY-4"}, {"ui", "--no-open", "--agent-url", "http://x"}} {
		stdout.Reset()
		stderr.Reset()
		code := run(args, "dev", &stdout, &stderr, env{}.get)
		if code != exitUsage || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "agent-kourier ui: ") ||
			!strings.HasSuffix(stderr.String(), "\nrun agent-kourier ui --help for the usage\n") || strings.Contains(stderr.String(), "CANARY") {
			t.Errorf("%q: %d, stdout %q, stderr %q; want %d and the error, redacted", args, code, stdout.String(), stderr.String(), exitUsage)
		}
	}
}

// The command prints its start line on stdout and nothing else, hands the opener a file that sends the browser on to the address, not
// the address, serves the page behind its guards, and on stopping exits 0 and removes the file. Nothing it prints but the start line
// holds the token.
func TestUIServes(t *testing.T) {
	redirectDir(t)
	open := &fakeOpener{}
	r := startUI(t, uiOptions{configDir: uiRecipeDir}, open.open)
	if !startLine.MatchString(r.stdout.String()) {
		t.Errorf("stdout %q is not the start line alone", r.stdout.String())
	}
	address := pageAddress(r.port, r.token)

	open.called(t)
	open.mu.Lock()
	paths, data, modes := open.paths, open.data, open.modes
	open.mu.Unlock()
	if len(paths) != 1 {
		t.Fatalf("the opener was called %d times, want once", len(paths))
	}
	if strings.Contains(paths[0], r.token) || !filepath.IsAbs(paths[0]) || filepath.Ext(paths[0]) != ".html" {
		t.Errorf("the opener was given %q; want the absolute path of an .html file, without the token", paths[0])
	}
	if want := fmt.Sprintf(redirectPage, address); data[0] != want {
		t.Errorf("the file holds\n%s\nwant\n%s", data[0], want)
	}
	if len(modes) != 1 || modes[0] != 0o600 {
		t.Errorf("the file's mode is %v, want 0600", modes)
	}

	if code, body := r.get(t, "/", "", ""); code != http.StatusOK || !bytes.Contains(body, []byte("<!DOCTYPE html>")) {
		t.Errorf("the page: %d", code)
	}
	if st := r.state(t, "?open="+uiGitHubBinding); st.Empty || st.Counts.EventsExpected != 3 || st.Counts.EventsMissed != 0 || st.AgentCheck {
		t.Errorf("the state: empty %v, counts %+v, agent check %v", st.Empty, st.Counts, st.AgentCheck)
	}
	if code, _ := r.get(t, "/api/state", "", ""); code != http.StatusForbidden {
		t.Errorf("no token: %d, want 403", code)
	}
	if code, _ := r.get(t, "/api/state?t="+r.token, "", ""); code != http.StatusForbidden {
		t.Errorf("the token in the query: %d, want 403", code)
	}
	if code, _ := r.get(t, "/api/state", r.token, "rebound.example:"+strconv.Itoa(r.port)); code != http.StatusForbidden {
		t.Errorf("a foreign Host: %d, want 403", code)
	}

	if code := r.end(t); code != exitOK {
		t.Errorf("exit code %d after a stop, want %d", code, exitOK)
	}
	if _, err := os.Lstat(paths[0]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file %s is still there after the command stopped: %v", paths[0], err)
	}
	if strings.Contains(r.stderr.String(), r.token) || strings.Count(r.stdout.String(), r.token) != 1 {
		t.Errorf("the token is printed beyond the start line: stdout %q, stderr %q", r.stdout.String(), r.stderr.String())
	}
}

// --no-open opens nothing and writes no file.
func TestUINoOpen(t *testing.T) {
	open := &fakeOpener{}
	redirectDir(t)
	r := startUI(t, uiOptions{configDir: uiRecipeDir, noOpen: true}, open.open)
	r.end(t)
	if len(open.paths) != 0 {
		t.Errorf("the opener was called with %q", open.paths)
	}
	if r.stderr.String() != "" {
		t.Errorf("stderr %q", r.stderr.String())
	}
}

// A browser that does not open is one line, without the token, and the page is still served: an opener that cannot start, and one
// that ends with an error while the page is served. One that ends well says nothing. The file of an opener that did not start is
// removed at once, since nothing reads it; that of one that started stays until the command stops, since a browser may still read it.
func TestUIOpenFails(t *testing.T) {
	const want = "agent-kourier ui: the browser did not open (xdg-open: exit status 3); open the address above\n"
	for _, tc := range []struct {
		name     string
		open     *fakeOpener
		exit     error
		want     string
		fileKept bool
	}{
		{"it does not start", &fakeOpener{err: errors.New("xdg-open: exit status 3")}, nil, want, false},
		{"it ends with an error", &fakeOpener{exited: make(chan error, 1)}, errors.New("xdg-open: exit status 3"), want, true},
		{"it ends well", &fakeOpener{exited: make(chan error, 1)}, nil, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redirectDir(t)
			r := startUI(t, uiOptions{configDir: uiRecipeDir}, tc.open.open)
			path := tc.open.called(t)
			if tc.open.exited != nil {
				tc.open.exited <- tc.exit
			}
			deadline := time.Now().Add(10 * time.Second)
			for r.stderr.String() != tc.want && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if st := r.state(t, ""); st.Empty {
				t.Error("the set is empty")
			}
			if _, err := os.Lstat(path); (err == nil) != tc.fileKept {
				t.Errorf("while the page is served, the file is there: %v (%v), want %v", err == nil, err, tc.fileKept)
			}
			if code := r.end(t); code != exitOK {
				t.Errorf("exit code %d", code)
			}
			if got := r.stderr.String(); got != tc.want {
				t.Errorf("stderr %q, want %q", got, tc.want)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the file is still there: %v", err)
			}
		})
	}
}

// The system's opener is started, not waited for: it runs in a session of its own, away from the terminal's Ctrl-C, startOpener
// returns while it still runs, and its exit, with its error, comes on the channel once it ends. A helper script stands in for xdg-open.
func TestStartOpener(t *testing.T) {
	dir := t.TempDir()
	script, record := filepath.Join(dir, "opener"), filepath.Join(dir, "record")
	const body = "#!/bin/sh\n" +
		"echo \"$$ $(ps -o pgid= -p $$)\" > \"$1.tmp\" && mv \"$1.tmp\" \"$1\"\n" +
		"while [ ! -e \"$1.release\" ]; do sleep 0.05; done\n" +
		"exit 3\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	exited, err := startOpener(t.Context(), script, record)
	if err != nil {
		t.Fatal(err)
	}
	var fields []string
	for deadline := time.Now().Add(20 * time.Second); len(fields) != 2 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(record)
		fields = strings.Fields(string(data))
	}
	if len(fields) != 2 {
		t.Fatalf("the opener recorded %q", fields)
	}
	if pid, pgid := fields[0], fields[1]; pid != pgid || pgid == strconv.Itoa(syscall.Getpgrp()) {
		t.Errorf("the opener %s is in process group %s, the test's is %d; want a group, and a session, of its own", pid, pgid, syscall.Getpgrp())
	}
	select {
	case err := <-exited:
		t.Fatalf("the channel gave %v while the opener still runs", err)
	default:
	}
	if err := os.WriteFile(record+".release", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.HasPrefix(err.Error(), script+": ") {
			t.Errorf("the opener's exit: %v, want exit status 3, named", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no exit 20 seconds after the opener was let go")
	}
	if _, err := startOpener(t.Context(), filepath.Join(dir, "none")); err == nil {
		t.Error("an opener that is not there started")
	}
}

// The redirect holds the address as the command makes it, and nothing else: any other address is refused, so nothing can be written
// into the file as markup.
func TestWriteRedirect(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	token := strings.Repeat("ab", 32)
	for _, bad := range []string{
		"http://127.0.0.1:8080/#t=" + token + `"><script>alert(1)</script>`,
		"http://127.0.0.1:8080/#t=" + token + "&x=1",
		"http://attacker.example/#t=" + token,
		"javascript:alert(1)//http://127.0.0.1:8080/#t=" + token,
		"http://127.0.0.1:8080/#t=" + strings.ToUpper(token),
		"http://127.0.0.1:0/#t=" + token,
		"http://127.0.0.1:8080/x#t=" + token,
	} {
		if path, err := writeRedirect(bad); err == nil {
			t.Errorf("writeRedirect(%q) wrote %s", bad, path)
		}
	}
	if entries, _ := os.ReadDir(os.Getenv("TMPDIR")); len(entries) != 0 {
		t.Errorf("a refused address left %v", entries)
	}
	address := pageAddress(8080, token)
	path, err := writeRedirect(address)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'">
<meta name="referrer" content="no-referrer">
<meta http-equiv="refresh" content="0; url=http://127.0.0.1:8080/#t=` + token + `">
<title>agent-kourier ui</title>
</head>
<body><p><a href="http://127.0.0.1:8080/#t=` + token + `">Open agent-kourier ui</a></p></body>
</html>
`
	if string(data) != want {
		t.Errorf("the file holds\n%s\nwant\n%s", data, want)
	}
}

// failingSession is a session whose every check fails with err.
type failingSession struct{ err error }

func (f failingSession) Apply(context.Context, int64, authoring.Change) (int64, error) {
	return 0, f.err
}
func (f failingSession) Current() (revision, start int64) { return 1, 0 }
func (f failingSession) SetEvent(authoring.Event) error   { return f.err }
func (f failingSession) State(context.Context, string, string) (*authoring.State, error) {
	return nil, f.err
}
func (f failingSession) AgentCheckOffered() bool { return true }
func (f failingSession) CheckAgent(context.Context, string) (*authoring.AgentCheck, error) {
	return nil, f.err
}
func (f failingSession) Preview(context.Context, int64) (*authoring.Preview, error) {
	return nil, f.err
}
func (f failingSession) Save(context.Context, int64) ([]string, error) { return nil, f.err }

// A call that fails for a reason of its own is one JSON line on stderr, through the broker's handler: its error redacted, and the
// token in no part of it.
func TestUILogsAFailedCall(t *testing.T) {
	token, err := web.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	const port = 4242
	var stderr bytes.Buffer
	cause := errors.New("check the set: the engine broke on password=hunter2-FAKE")
	h, err := web.New(failingSession{err: cause}, web.Options{Port: port, Token: token, Log: uiLogger(&stderr)})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/api/state", nil)
	r.Header.Set(web.TokenHeader, token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("the failed call: %d, want 500", w.Code)
	}
	line := stderr.String()
	if strings.Count(line, "\n") != 1 {
		t.Fatalf("stderr %q; want one line", line)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("stderr %q is no JSON line: %v", line, err)
	}
	if got["level"] != "ERROR" || got["msg"] != "agent-kourier ui: a call of the page failed" || got["path"] != "/api/state" ||
		!strings.Contains(fmt.Sprint(got["error"]), "the engine broke") {
		t.Errorf("the line %q", line)
	}
	for _, leak := range []string{"hunter2", token} {
		if strings.Contains(line, leak) {
			t.Errorf("the line %q holds %q", line, leak)
		}
	}
}

// A stop whose drain ran out of time is a stop: exit 0, nothing said. Any other error of the server, or that one while the command was
// not stopping, is a failure, reported.
func TestServedExit(t *testing.T) {
	cut := fmt.Errorf("shut down: %w", context.DeadlineExceeded)
	for _, tc := range []struct {
		name     string
		stopping bool
		err      error
		code     int
		report   bool
	}{
		{"stopped", true, nil, exitOK, false},
		{"stopped, the drain ran out", true, context.DeadlineExceeded, exitOK, false},
		{"stopped, the drain ran out, wrapped", true, cut, exitOK, false},
		{"stopped, another error", true, errors.New("accept: too many open files"), exitFailure, true},
		{"stopped, cancelled", true, context.Canceled, exitFailure, true},
		{"not stopping, the listener failed", false, errors.New("accept: too many open files"), exitFailure, true},
		{"not stopping, a deadline", false, context.DeadlineExceeded, exitFailure, true},
		{"not stopping, no error", false, nil, exitOK, false},
	} {
		if code, report := servedExit(tc.stopping, tc.err); code != tc.code || report != tc.report {
			t.Errorf("%s: %d, report %v; want %d, %v", tc.name, code, report, tc.code, tc.report)
		}
	}
}

// The opener of each system the binaries are built for, and none for another.
func TestOpenerCommand(t *testing.T) {
	for goos, want := range map[string]string{"darwin": "open", "linux": "xdg-open", "windows": "", "freebsd": ""} {
		got, err := openerCommand(goos)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("%s: %q, %v; want %q", goos, got, err, want)
		}
	}
}

// The command listens on 127.0.0.1 over IPv4 and nowhere else, whatever the port, and a port it cannot listen on is exit 4.
func TestUIListensOnLoopbackOnly(t *testing.T) {
	redirectDir(t)
	free, err := listenUI(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()
	for _, p := range []int{0, port} {
		ln, err := listenUI(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().(*net.TCPAddr)
		if !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || addr.IP.To4() == nil || (p != 0 && addr.Port != p) {
			t.Errorf("--port %d: listening on %v", p, addr)
		}
		var d net.Dialer
		if c, err := d.DialContext(t.Context(), "tcp6", "[::1]:"+strconv.Itoa(addr.Port)); err == nil {
			_ = c.Close()
			t.Errorf("--port %d: reached on [::1]", p)
		}
		_ = ln.Close()
	}

	busy, err := listenUI(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	var stdout, stderr bytes.Buffer
	p := busy.Addr().(*net.TCPAddr).Port
	code := serveUI(t.Context(), uiOptions{configDir: uiRecipeDir, port: p, noOpen: true}, &stdout, &stderr, (&fakeOpener{}).open)
	if code != exitFailure || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "agent-kourier ui: listen on 127.0.0.1:"+strconv.Itoa(p)+": ") {
		t.Errorf("a port in use: %d, stdout %q, stderr %q; want %d", code, stdout.String(), stderr.String(), exitFailure)
	}
}

// A directory that does not exist is an empty set, to be created at save; one with no config file is an empty set; a file in its
// place, or a directory past a bound of try, is exit 2 and nothing is served.
func TestUIDirectory(t *testing.T) {
	redirectDir(t)
	missing := filepath.Join(t.TempDir(), "kourier")
	set, err := readUISet(t.Context(), missing)
	if err != nil || len(set.files) != 0 || !set.create {
		t.Errorf("a missing directory: %+v, %v; want an empty set to create", set, err)
	}
	empty := t.TempDir()
	set, err = readUISet(t.Context(), empty)
	if err != nil || len(set.files) != 0 || set.create {
		t.Errorf("an empty directory: %+v, %v; want an empty set that exists", set, err)
	}
	r := startUI(t, uiOptions{configDir: missing, noOpen: true}, (&fakeOpener{}).open)
	if st := r.state(t, ""); !st.Empty || len(st.Recipes) == 0 {
		t.Errorf("a missing directory: empty %v, %d recipes; want the start", st.Empty, len(st.Recipes))
	}
	r.end(t)
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the command made the directory: %v", err)
	}

	many := t.TempDir()
	for i := range 257 {
		if err := os.WriteFile(filepath.Join(many, fmt.Sprintf("f%03d.yaml", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(empty, "binding.yaml")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{
		many: "agent-kourier ui: config " + many + ": it holds more than 256 config files, the most ui reads\n",
		file: "agent-kourier ui: config " + file + ": not a directory\n",
	} {
		var stdout, stderr bytes.Buffer
		open := &fakeOpener{}
		code := serveUI(t.Context(), uiOptions{configDir: dir}, &stdout, &stderr, open.open)
		if code != exitUsage || stdout.Len() != 0 || stderr.String() != want || len(open.paths) != 0 {
			t.Errorf("%s: %d, stdout %q, stderr %q; want %d and %q", dir, code, stdout.String(), stderr.String(), exitUsage, want)
		}
	}
	// try says the same of the directory past its bound, in its own words, as before.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"try", "--config", many, "--sample", "github/pull_request.opened"}, "dev", &stdout, &stderr, env{}.get); code != exitUsage ||
		stderr.String() != "agent-kourier try: config "+many+": it holds more than 256 config files, the most try reads\n" {
		t.Errorf("try: %d %q", code, stderr.String())
	}
}

// The page saves into --config: a directory that did not exist is made at the first save, with the recipe's kept copies of its samples
// under examples/, and try then reads it as the page showed it: try --examples finds every copy holds.
func TestUISavesIntoItsDirectory(t *testing.T) {
	redirectDir(t)
	dir := filepath.Join(t.TempDir(), "not", "yet")
	r := startUI(t, uiOptions{configDir: dir, noOpen: true}, (&fakeOpener{}).open)
	if code, body := r.post(t, "/api/change", `{"revision": 1, "open": "", "event": "", "change": {"useRecipe": "webhook-github"}}`); code != http.StatusOK {
		t.Fatalf("use the recipe: %d %s", code, body)
	}
	const written = `{"written":["agentbackend.yaml","binding.yaml","chatconnection.yaml","examples/cases/github/issue_comment.mention.json",` +
		`"examples/cases/github/pull_request.draft.json","examples/cases/github/pull_request.opened.json","examples/index.yaml"]}` + "\n"
	if code, body := r.post(t, "/api/save", `{"revision": 2}`); code != http.StatusOK || string(body) != written {
		t.Fatalf("save: %d %s", code, body)
	}
	if st := r.state(t, ""); st.Dirty {
		t.Error("the set is dirty after the save")
	}
	r.end(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"try", "--config", dir, "--sample", "github/pull_request.opened"}, "dev", &stdout, &stderr, env{}.get); code != exitOK {
		t.Errorf("try on the saved directory: %d %s", code, stderr.String())
	}
	got := tryRun(t, "--config", dir, "--examples", "--json")
	var report tryout.ExamplesReport
	if err := json.Unmarshal([]byte(got.stdout), &report); err != nil || got.code != exitOK || len(report.Examples) != 3 {
		t.Fatalf("try --examples of the saved recipe: %+v (%v); want its three copies, exit 0", got, err)
	}
	for _, e := range report.Examples {
		if !e.Held {
			t.Errorf("try --examples: %s does not hold", e.Name)
		}
	}
}

// The agent check is offered when --secrets and --agent-url are both given, and only then: otherwise its call is no call, 404.
func TestUIAgentCheck(t *testing.T) {
	redirectDir(t)
	secrets := t.TempDir()
	for _, tc := range []struct {
		secrets, agentURL string
	}{
		{"", ""},
		{secrets, ""},
		{secrets, "http://127.0.0.1:9"},
	} {
		r := startUI(t, uiOptions{configDir: uiRecipeDir, noOpen: true, secrets: tc.secrets, agentURL: tc.agentURL}, (&fakeOpener{}).open)
		offered := tc.agentURL != ""
		if st := r.state(t, ""); st.AgentCheck != offered {
			t.Errorf("--secrets %q --agent-url %q: agentCheck %v", tc.secrets, tc.agentURL, st.AgentCheck)
		}
		if !offered {
			if code, body := r.post(t, "/api/agent-check", `{"backend": "acme-webhooks/github-agent"}`); code != http.StatusNotFound || body != "not found\n" {
				t.Errorf("--secrets %q: the check's call: %d %q; want 404", tc.secrets, code, body)
			}
		}
		r.end(t)
	}
}

// post sends body as JSON to path on the run's server, with its token, and returns the status and the body.
func (r *uiRun) post(t *testing.T, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(r.port)+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(web.TokenHeader, r.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// The page's agent check, through the command: it reads the token from --secrets as try does, fetches the card from the --agent-url,
// here a stub agent that refuses a request without a bearer token, and never from the URL the AgentBackend names, here a server that
// fails the test if it is called. No answer and no line the command writes holds the token.
func TestUIChecksTheAgentAtTheAgentURL(t *testing.T) {
	redirectDir(t)
	// The token is a fake, unsigned JWT with an email claim, the shape the stub takes. It is built, not written out.
	fakeToken := "none." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"ui-check@example.test"}`)) + "."
	secrets := t.TempDir()
	tokenDir := filepath.Join(secrets, "acme-webhooks", "github-review-agent-bearer")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokenDir, "token"), []byte(fakeToken), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := stubagent.New(stubagent.WithRequiredAuth())
	t.Cleanup(stub.Close)
	stub.Agent("acme-webhooks", "github-agent")
	agentURL := stub.AgentURL("acme-webhooks", "github-agent")
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the AgentBackend's own URL was called")
	}))
	t.Cleanup(elsewhere.Close)
	config := t.TempDir()
	for _, name := range []string{"agentbackend.yaml", "binding.yaml", "chatconnection.yaml"} {
		data, err := os.ReadFile(filepath.Join(uiRecipeDir, name))
		if err != nil {
			t.Fatal(err)
		}
		data = []byte(strings.Replace(string(data), "http://github-review-agent.github-agent.svc.cluster.local:8080", elsewhere.URL, 1))
		if err := os.WriteFile(filepath.Join(config, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	r := startUI(t, uiOptions{configDir: config, noOpen: true, secrets: secrets, agentURL: agentURL}, (&fakeOpener{}).open)
	st := r.state(t, "?open=AgentBackend/acme-webhooks/github-agent")
	if !st.AgentCheck || st.Open.Agent == nil || st.Open.Agent.URL != agentURL {
		t.Errorf("the State: agentCheck %v, plan %+v", st.AgentCheck, st.Open.Agent)
	}
	code, body := r.post(t, "/api/agent-check", `{"backend": "acme-webhooks/github-agent"}`)
	var got authoring.AgentCheck
	if err := json.Unmarshal([]byte(body), &got); err != nil || code != http.StatusOK {
		t.Fatalf("the check: %d %q (%v)", code, body, err)
	}
	if got.Report.Reason != "OK" || got.Report.URL != agentURL || got.Report.TokenFile == nil ||
		*got.Report.TokenFile != "acme-webhooks/github-review-agent-bearer/token" {
		t.Errorf("the report %+v", got.Report)
	}
	if r.end(t) != exitOK {
		t.Errorf("exit: %s", r.stderr.String())
	}
	for what, text := range map[string]string{"the answer": body, "stdout": r.stdout.String(), "stderr": r.stderr.String()} {
		if strings.Contains(text, fakeToken) {
			t.Errorf("%s holds the token: %s", what, text)
		}
	}
}

// An --agent-url that is not a loopback URL stops the start: exit 2, the URL shown with its credentials, query and fragment redacted,
// and nothing served.
func TestUIRefusesAnAgentURLThatIsNotLoopback(t *testing.T) {
	secrets := t.TempDir()
	for url, want := range map[string]string{
		"https://agent.example.com:8443":         "--agent-url https://agent.example.com:8443: it must name a loopback host (127.0.0.1, ::1 or localhost), not agent.example.com",
		"http://me:CANARY-8@127.0.0.1:8083":      "--agent-url http://[redacted]@127.0.0.1:8083: it must have no credentials, query or fragment",
		"http://127.0.0.1:8083/?t=CANARY-9":      "--agent-url http://127.0.0.1:8083/?[redacted]: it must have no credentials, query or fragment",
		"http://127.0.0.1:8083/#CANARY-10":       "--agent-url http://127.0.0.1:8083/#[redacted]: it must have no credentials, query or fragment",
		"ftp://localhost/agent":                  "--agent-url ftp://localhost/agent: it must be an http or https URL with a host",
		"http://127.0.0.1.nip.io/xoxb-CANARY-11": "--agent-url http://127.0.0.1.nip.io/[redacted] it must name a loopback host (127.0.0.1, ::1 or localhost), not 127.0.0.1.nip.io",
		"http://127.0.0.1.nip.io:8083":           "--agent-url http://127.0.0.1.nip.io:8083: it must name a loopback host (127.0.0.1, ::1 or localhost), not 127.0.0.1.nip.io",
	} {
		var stdout, stderr bytes.Buffer
		code := run([]string{"ui", "--no-open", "--config", uiRecipeDir, "--secrets", secrets, "--agent-url", url}, "dev", &stdout, &stderr, env{}.get)
		if code != exitUsage || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "agent-kourier ui: "+want) || strings.Contains(stderr.String(), "CANARY") {
			t.Errorf("--agent-url %s: %d, stdout %q, stderr %q; want %d and %q", url, code, stdout.String(), stderr.String(), exitUsage, want)
		}
	}
}

// The report the page receives for a built-in sample is the report agent-kourier try --json --sample gives for it, as JSON values.
func TestUIReportsAsTryDoes(t *testing.T) {
	redirectDir(t)
	const sample = "github/pull_request.opened"
	var stdout, stderr bytes.Buffer
	if code := run([]string{"try", "--config", uiRecipeDir, "--json", "--sample", sample}, "dev", &stdout, &stderr, env{}.get); code != exitOK {
		t.Fatalf("try: %d %s", code, stderr.String())
	}
	var want any
	if err := json.Unmarshal(stdout.Bytes(), &want); err != nil {
		t.Fatal(err)
	}

	r := startUI(t, uiOptions{configDir: uiRecipeDir, noOpen: true}, (&fakeOpener{}).open)
	code, body := r.get(t, "/api/state?open="+uiGitHubBinding+"&event="+sample, r.token, "")
	if code != http.StatusOK {
		t.Fatalf("state: %d %s", code, body)
	}
	var st struct {
		Open struct {
			Events []struct {
				Name   string          `json:"name"`
				Ran    bool            `json:"ran"`
				Report json.RawMessage `json:"report"`
			} `json:"events"`
		} `json:"open"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range st.Open.Events {
		if e.Name != sample {
			continue
		}
		found = true
		var got any
		if err := json.Unmarshal(e.Report, &got); err != nil {
			t.Fatal(err)
		}
		if !e.Ran || !jsonEqual(got, want) {
			t.Errorf("the page's report of %s differs from try's:\npage %s\ntry  %s", sample, e.Report, stdout.String())
		}
	}
	if !found {
		t.Fatalf("the state has no event %s", sample)
	}
}

// jsonEqual says whether two decoded JSON values are equal.
func jsonEqual(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// uiSignalHelper, set in the environment, makes the test binary run `agent-kourier ui` with an opener that records the file it is
// given in the file the variable names, and exit with its code: the process that TestUIStopsOnASignal signals.
const uiSignalHelper = "AGENTKOURIER_TEST_UI_SIGNAL_HELPER"

// uiHelper is a run of `agent-kourier ui` in a process of its own (uiSignalHelper): its port, the file it gave the opener, and its
// temporary directory.
type uiHelper struct {
	cmd   *exec.Cmd
	port  int
	token string
	path  string
	tmp   string
}

// startUIHelper starts the command in a process of its own, and waits for its start line and for the opener's file.
func startUIHelper(t *testing.T) *uiHelper {
	t.Helper()
	h := &uiHelper{tmp: t.TempDir()}
	record := filepath.Join(t.TempDir(), "path")
	h.cmd = exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUIStopsOnASignal$")
	h.cmd.Env = append(os.Environ(), uiSignalHelper+"="+record, "TMPDIR="+h.tmp)
	stdout, err := h.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.cmd.Process.Kill() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	m := startLine.FindStringSubmatch(line)
	if err != nil || m == nil {
		t.Fatalf("start line %q: %v", line, err)
	}
	h.port, _ = strconv.Atoi(m[1])
	h.token = m[2]
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(record); err == nil && len(data) > 0 {
			h.path = string(data)
			break
		}
	}
	if _, err := os.Lstat(h.path); err != nil {
		t.Fatalf("the opener's file %q: %v", h.path, err)
	}
	return h
}

// wait waits up to limit for the process to end, and returns its error.
func (h *uiHelper) wait(t *testing.T, limit time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- h.cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("still running %v later", limit)
		return nil
	}
}

// checkCleaned fails the test if the opener's file, or anything else, is left in the temporary directory.
func (h *uiHelper) checkCleaned(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(h.path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file %s is still there: %v", h.path, err)
	}
	if entries, _ := os.ReadDir(h.tmp); len(entries) != 0 {
		t.Errorf("the temporary directory holds %v", entries)
	}
}

// SIGINT, SIGTERM and SIGHUP (a closed terminal) stop the command: it exits 0 and removes the file it gave the opener. A second
// signal, while the requests in flight drain (up to 10 s), ends the process the default way, and the file is gone by then too.
func TestUIStopsOnASignal(t *testing.T) {
	if record := os.Getenv(uiSignalHelper); record != "" {
		open := func(_ context.Context, path string) (<-chan error, error) {
			return make(chan error), os.WriteFile(record, []byte(path), 0o600)
		}
		os.Exit(uiCommand([]string{"--config", filepath.Join(os.TempDir(), "none")}, os.Stdout, os.Stderr, func(string) string { return "" }, open))
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			h := startUIHelper(t)
			if err := h.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if err := h.wait(t, 20*time.Second); err != nil {
				t.Errorf("after %v: %v, want exit 0", sig, err)
			}
			h.checkCleaned(t)
		})
	}
	t.Run("a second signal", func(t *testing.T) {
		h := startUIHelper(t)
		// A request in flight keeps the drain waiting: a change whose body has not come. net/http writes 100 Continue when the handler
		// first reads the body (expectContinueReader), so reading that line proves the handler is running; it waits for the body until
		// the test closes the connection or the server's 10 s read bound passes.
		var d net.Dialer
		conn, err := d.DialContext(t.Context(), "tcp4", "127.0.0.1:"+strconv.Itoa(h.port))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		head := "POST /api/change HTTP/1.1\r\nHost: 127.0.0.1:" + strconv.Itoa(h.port) + "\r\n" + web.TokenHeader + ": " + h.token + "\r\n" +
			"Content-Type: application/json\r\nContent-Length: 100\r\nExpect: 100-continue\r\n\r\n"
		if _, err := conn.Write([]byte(head)); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || line != "HTTP/1.1 100 Continue\r\n" {
			t.Fatalf("the server answered %q (%v), want 100 Continue: no request is in flight", line, err)
		}
		if err := h.cmd.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		// The listener closes once the drain has begun, which is after the signals were let go and the file removed.
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			c, err := d.DialContext(t.Context(), "tcp4", "127.0.0.1:"+strconv.Itoa(h.port))
			if err != nil {
				break
			}
			_ = c.Close()
			if time.Now().After(deadline) {
				t.Fatal("the listener is still open 20 seconds after SIGINT")
			}
		}
		if err := h.cmd.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		err = h.wait(t, 20*time.Second)
		var exit *exec.ExitError
		var status syscall.WaitStatus
		ok := errors.As(err, &exit)
		if ok {
			status, ok = exit.Sys().(syscall.WaitStatus)
		}
		// A process that waited for the drain would exit 0 once the request ended; ended by SIGINT, it did not wait.
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
			t.Errorf("after a second SIGINT: %v, want the process ended by SIGINT", err)
		}
		h.checkCleaned(t)
	})
}
