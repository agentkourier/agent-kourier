package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path"
	"strconv"
	"syscall"

	"github.com/agentkourier/agent-kourier/internal/authoring"
	"github.com/agentkourier/agent-kourier/internal/authoring/web"
	"github.com/agentkourier/agent-kourier/internal/broker"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/telemetry"
)

// uiUsage is what `agent-kourier ui --help` prints.
const uiUsage = `usage: agent-kourier ui [--config <dir>] [--port <n>] [--no-open] [--secrets <dir> [--agent-url <url>]]

Experimental. Serves a page on this computer for writing the Bindings, AgentBackends and ChatConnections of one
directory, and checks them with the code agent-kourier try runs. It listens on 127.0.0.1 only, prints the page's
address, which holds a token new on every run, and opens it in the default browser. It serves until it is stopped
(Ctrl-C). It reads no cluster and no chat platform.

Options:
  --config <dir>        the resource files, read as try reads them (default: $AGENTKOURIER_CONFIG_DIR, else kourier in
                        the working directory). A directory that does not exist, or holds no such file, is an empty set
  --port <n>            the port on 127.0.0.1 (default 0: any free port)
  --no-open             print the address and open no browser
  --secrets <dir>       the Secrets the page's agent check reads, as <dir>/<namespace>/<name>/<key>, each a file that gives
                        the group and others no permission (chmod 600), as for try --secrets
  --agent-url <url>     with --secrets: the loopback URL (127.0.0.1, ::1 or localhost) of the agent, for kubectl
                        port-forward. The page's agent check needs both, and calls this URL only, never an AgentBackend's
                        own; an agent at another address is checked with try --agent

Exit codes: 0 after Ctrl-C, SIGTERM or SIGHUP; 2 a wrong command line, or a directory that cannot be read or is past the
bounds of try; 4 the port cannot be listened on, or anything else.
`

// uiOptions are the options of `agent-kourier ui`.
type uiOptions struct {
	configDir         string
	port              int
	noOpen            bool
	secrets, agentURL string
}

// opener opens path, a file of the page's address, in the person's browser. It returns once the opener has started, with an error
// when it could not start, and a channel that gives the opener's own error, nil for none, when it ends; the command does not wait for
// it. The command's is systemOpener; a test gives its own, so that no test starts a browser.
type opener func(ctx context.Context, path string) (exited <-chan error, err error)

// parseUI reads the command line of `agent-kourier ui`. It returns flag.ErrHelp for --help, and otherwise an error that says what is
// wrong with the command line, with anything shaped like a token taken out of it, as try does.
func parseUI(args []string, getenv func(string) string) (uiOptions, error) {
	var o uiOptions
	fs := flag.NewFlagSet("agent-kourier ui", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the caller reports the error, and the usage is its own text
	fs.Usage = func() {}
	fs.StringVar(&o.configDir, "config", cmp.Or(getenv("AGENTKOURIER_CONFIG_DIR"), "kourier"), "")
	fs.IntVar(&o.port, "port", 0, "")
	fs.BoolVar(&o.noOpen, "no-open", false, "")
	fs.StringVar(&o.secrets, "secrets", "", "")
	fs.StringVar(&o.agentURL, "agent-url", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, err
		}
		return o, errors.New(tokenShape.ReplaceAllString(err.Error(), "[redacted]"))
	}
	switch {
	case fs.NArg() > 0:
		return o, errors.New("unexpected argument at position 1; the command takes options only")
	case o.configDir == "":
		// An empty value is most often a shell variable that is not set: read as a directory that does not exist, it would start an
		// empty set to be written to a directory the person never named.
		return o, errors.New("--config is empty; give the directory of the config files")
	case o.port < 0 || o.port > 65535:
		return o, errors.New("--port must be from 0 to 65535")
	case o.agentURL != "" && o.secrets == "":
		return o, errors.New("--agent-url goes only with --secrets")
	}
	if o.agentURL != "" {
		// The engine's own rule, as try holds --agent-url to it: the page's text never chooses where credentials go.
		if msg := tryout.LoopbackProblem(o.agentURL); msg != "" {
			return o, errors.New(tokenShape.ReplaceAllString("--agent-url "+shownURL(o.agentURL)+": "+msg, "[redacted]"))
		}
	}
	if o.secrets != "" {
		if fi, err := os.Stat(o.secrets); err != nil || !fi.IsDir() {
			return o, errors.New("--secrets: " + secretsShown + " is not a directory")
		}
	}
	return o, nil
}

// uiCommand is `agent-kourier ui`. It returns the exit code: exitOK after a signal, also when requests still in flight had to be cut,
// exitUsage for a wrong command line or directory, and exitFailure when the port cannot be listened on or the server fails.
func uiCommand(args []string, stdout, stderr io.Writer, getenv func(string) string, open opener) int {
	o, err := parseUI(args, getenv)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stderr, uiUsage)
		return exitOK
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier ui: %v\nrun agent-kourier ui --help for the usage\n", err)
		return exitUsage
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 1)
	// SIGHUP too: a terminal that is closed sends it, and it is a stop like the others, which removes the opener's file.
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
		case <-ctx.Done():
		}
		// The first signal stops the command. A second one, while the requests in flight drain, ends the process the default way:
		// the signals are let go before the context is done, so before the drain begins.
		signal.Stop(signals)
		cancel()
	}()
	return serveUI(ctx, o, stdout, stderr, open)
}

// uiSet is the set of files the command starts with: those of its directory, and its kept example events. create says the directory
// does not exist, so that a save makes it (authoring.Options.Create).
type uiSet struct {
	files    []config.File
	examples authoring.Examples
	create   bool
}

// readUISet reads the directory of the set, as try reads its config: a directory that does not exist is an empty set, to be created;
// one that cannot be read, or is past the engine's bounds, is an error. Its kept example events are read as try --examples reads
// them (readUIExamples).
func readUISet(ctx context.Context, dir string) (uiSet, error) {
	var set uiSet
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		set.create = true
		return set, nil
	}
	files, err := readConfigDir(ctx, dir, "ui")
	if err != nil {
		return set, err
	}
	set.files = files
	set.examples = readUIExamples(dir)
	return set, nil
}

// readUIExamples reads the kept example events of the set in dir with try --examples' reader and its file rules, and returns the
// files it read, by their names in dir ("examples/index.yaml"), for the page to keep and save; none when there is no examples
// directory. Events that do not read are no error: they are the problems of the Examples, which the page shows, and the page then
// keeps no event and saves nothing under examples/ until it is started again.
func readUIExamples(dir string) authoring.Examples {
	problems := func(err error) authoring.Examples {
		var ie *tryout.InputError
		if errors.As(err, &ie) {
			return authoring.Examples{Problems: ie.Problems}
		}
		return authoring.Examples{Problems: []tryout.Problem{{Part: tryout.PartExamples, Message: err.Error()}}}
	}
	d, found, err := openExamples(dir)
	switch {
	case err != nil:
		return problems(err)
	case !found:
		return authoring.Examples{}
	}
	defer func() { _ = d.Close() }()
	read := &readFiles{fsys: d}
	if _, err := tryout.Kept(read); err != nil {
		return problems(err)
	}
	return authoring.Examples{Files: read.files}
}

// readFiles is an fs.FS that reads the files of fsys whole, and keeps each as a config.File named under the examples directory.
type readFiles struct {
	fsys  fs.FS
	files []config.File
}

// Open is not offered: every read goes through ReadFile, which keeps what it reads.
func (r *readFiles) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: errors.ErrUnsupported}
}

// ReadFile reads the file name of fsys, and keeps it.
func (r *readFiles) ReadFile(name string) ([]byte, error) {
	data, err := fs.ReadFile(r.fsys, name)
	if err != nil {
		return nil, err
	}
	r.files = append(r.files, config.File{Name: path.Join(examplesDirName, name), Data: data})
	return data, nil
}

// listenUI listens on port of 127.0.0.1, over IPv4 only, whatever the port: no flag changes the address.
func listenUI(ctx context.Context, port int) (net.Listener, error) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", addr, err)
	}
	return ln, nil
}

// serveUI serves the page of o until ctx ends. It prints the page's address on stdout, the one line that holds the token, and opens it
// with open unless o.noOpen; an opener that cannot start, or that ends with an error while the page is served, is one line on stderr,
// and the page is still served. When ctx ends it removes the opener's file before the server stops taking connections, and it does
// not wait for the opener. It returns the exit code of uiCommand.
func serveUI(ctx context.Context, o uiOptions, stdout, stderr io.Writer, open opener) int {
	set, err := readUISet(ctx, o.configDir)
	var session *authoring.Session
	if err == nil {
		session, err = authoring.New(set.files, uiSessionOptions(o, set))
	}
	if err != nil {
		// As try says it: the directory as the command line gave it, with anything shaped like a token taken out.
		_, _ = fmt.Fprintln(stderr, tokenShape.ReplaceAllString(fmt.Sprintf("agent-kourier ui: config %s: %v", o.configDir, err), "[redacted]"))
		return exitUsage
	}
	token, err := web.NewToken()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier ui: %v\n", err)
		return exitFailure
	}
	ln, err := listenUI(ctx, o.port)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier ui: %v\n", pathless(err))
		return exitFailure
	}
	port := ln.Addr().(*net.TCPAddr).Port
	h, err := web.New(session, web.Options{Port: port, Token: token, Log: uiLogger(stderr)})
	if err != nil {
		_ = ln.Close()
		_, _ = fmt.Fprintf(stderr, "agent-kourier ui: %v\n", err)
		return exitFailure
	}
	address := pageAddress(port, token)
	if _, err := fmt.Fprintf(stdout, "agent-kourier ui (experimental): %s\n", address); err != nil {
		_ = ln.Close()
		_, _ = fmt.Fprintf(stderr, "agent-kourier ui: write the address: %v\n", err)
		return exitFailure
	}
	// The server stops on a context of its own, which ends after the opener's file is gone: once the listener is closed, the file is.
	serveCtx, stopServing := context.WithCancel(context.WithoutCancel(ctx))
	defer stopServing()
	served := make(chan error, 1)
	go func() { served <- broker.Serve(serveCtx, ln, h) }()
	notOpened := func(err error) {
		_, _ = fmt.Fprintf(stderr, "agent-kourier ui: the browser did not open (%v); open the address above\n", err)
	}
	remove, exited := func() {}, (<-chan error)(nil)
	if !o.noOpen {
		var err error
		remove, exited, err = openPage(ctx, address, open)
		defer remove()
		if err != nil {
			notOpened(err)
		}
	}
	// Every line is written here, by this goroutine, and none after the server has stopped: an opener that ends later is not waited for.
	done := ctx.Done()
	for {
		select {
		case err := <-exited:
			exited = nil
			if err != nil && ctx.Err() == nil {
				notOpened(err)
			}
		case <-done:
			done = nil
			remove()
			stopServing()
		case err := <-served:
			code, report := servedExit(ctx.Err() != nil, err)
			if report {
				_, _ = fmt.Fprintf(stderr, "agent-kourier ui: serve: %v\n", err)
			}
			return code
		}
	}
}

// uiSessionOptions are the options of the session of o and set: the directory it saves into, --config, which set says did not exist,
// with its kept example events; and the agent check, reading --secrets as try reads it and calling --agent-url, when both were given,
// and none otherwise.
func uiSessionOptions(o uiOptions, set uiSet) authoring.Options {
	opts := authoring.Options{Dir: o.configDir, Create: set.create, Examples: set.examples}
	if o.secrets != "" && o.agentURL != "" {
		opts.Agent = &authoring.AgentOptions{URL: o.agentURL, Secrets: secretsDir{dir: o.secrets}}
	}
	return opts
}

// uiLogger is the log of the page's server: a JSON line on w for each call that failed for a reason of its own. It is the broker's
// handler (telemetry.NewJSONHandler), so the error in a line is redacted and cut as the broker's are.
func uiLogger(w io.Writer) *slog.Logger {
	return slog.New(telemetry.NewJSONHandler(w, slog.LevelInfo))
}

// servedExit is the exit code of the command when the server has returned err, and whether err is reported, as one line on stderr.
// stopping says the command was stopping: a signal ended its context. A drain that ran out of time (broker.Serve waits for the requests
// in flight, then cuts them and returns context.DeadlineExceeded from the shutdown) is a stop, not a failure: the person asked the
// command to stop, and a request that was still running, such as a slow check, is what the cut is for. It exits 0 and says nothing.
// Any other error, and that one while the command was not stopping, is a failure of the server.
func servedExit(stopping bool, err error) (code int, report bool) {
	switch {
	case err == nil, stopping && errors.Is(err, context.DeadlineExceeded):
		return exitOK, false
	}
	return exitFailure, true
}

// pageAddress is the page's address: 127.0.0.1 on port, with the token in the fragment, which a browser never sends.
func pageAddress(port int, token string) string {
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/#t=" + token
}
