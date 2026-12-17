package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/agentkourier/agent-kourier/internal/bindingcheck"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// tryUsage is what `agent-kourier try --help` prints.
const tryUsage = `usage: agent-kourier try --config <dir> [--binding <namespace/name>] <input> [options]
       agent-kourier try --config <dir> --examples [--json]
       agent-kourier try --samples [--json]
       agent-kourier try --print-sample <name>

Runs one input through a Binding of a config on this machine, with the code the broker runs, and prints what would
happen: whether the connection takes it, which trigger matches it (or, when it is unmatched or excluded, where each turned
it away), the fields and the thread, and the exact first turn. It reads files only: it verifies no signature, posts
nothing, and sends no request unless --agent is given.

The input, exactly one of (- as the file reads standard input):
  --input <file>        a message case (YAML): one bot's message, and optionally its binding and expect
  --body <file>         a body as the platform sends it: a webhook event's JSON, or one Slack message as
                        conversations.history returns it
  --sample <name>       a built-in sample

Options:
  --config <dir>        the resource files, loaded as the broker loads them (default: $AGENTKOURIER_CONFIG_DIR)
  --binding <ns/name>   the Binding to try (default: the input's own, else the config's only Binding)
  --header 'Name: value'
                        a header of a webhook --body; give it again for each header. Authorization,
                        Proxy-Authorization and Cookie are refused
  --expect <outcome>[:<trigger>]
                        the outcome the input should get: matched (a turn would start), closed (a trigger takes the
                        message and its closeWhen holds), refused (a trigger takes the input and its first turn is
                        refused), unmatched, excluded, other_bot, ignored, self, unmapped, malformed or
                        other_channel, and for matched, closed and refused the trigger's index
  --workspace-url <url> the Slack workspace, https://<name>.slack.com, from which a message's .Link is made
  --json                print one JSON report (schema try/v1) instead of text
  --agent               also fetch the Binding's agent card with the Binding's own credentials
  --secrets <dir>       with --agent: the Secrets the Binding reads, as <dir>/<namespace>/<name>/<key>, each a file that
                        gives the group and others no permission (chmod 600)
  --agent-url <url>     with --agent: a loopback URL in place of the AgentBackend's, for kubectl port-forward

  --samples             list the built-in samples (as a JSON array with --json)
  --print-sample <name> write a built-in sample to standard output: a message case, or a webhook body, whose
                        run-it-with line goes to standard error
  --examples            run every kept example event of the set, in <dir>/examples, against its own Binding and
                        print one line for each: held, missed and how, or not run and why (with --json, one report,
                        schema try-examples/v1). It goes with no other option but --config and --json

Exit codes. With an expect (the input's own or --expect): 0 it held, and the agent check, if asked, is OK; 5 it did
not hold; 6 it held and the agent check is not OK. Every built-in sample has one. With no expect: 0 a turn would
start, and the agent check, if asked, is OK; 5 no turn would start; 6 a turn would start and the agent check is not
OK. Either way: 2 a wrong command line, config, input or secrets file; 4 anything else. With --json a problem is a
JSON report on standard output, except an error in a flag or argument before --json, which is text on standard error.
With --examples: 0 every kept event held, or the set loads and keeps none; 5 one did not hold; 2 the set or its kept
events do not read or load, or one cannot be run on the set.
`

// The exit codes of try that main's do not have: a run that did not come to what it should (its expect did not hold or, with no expect,
// no turn would start), and one whose agent check is not OK.
const (
	exitNoTurn   = 5
	exitAgentBad = 6
)

// tryOptions are the options of `agent-kourier try`.
type tryOptions struct {
	configDir, binding                      string
	input, body, sample                     string
	headers                                 headerFlags
	expect, workspaceURL, secrets, agentURL string
	printSample                             string
	agent, listSamples, examples, json      bool
	set                                     map[string]bool // the flags the command line gives
}

// headerFlags collects the --header flags as given. Set never fails, so that the flag package never quotes a value, which may be
// a credential; the values are checked after the parse.
type headerFlags []string

func (h *headerFlags) String() string     { return "" }
func (h *headerFlags) Set(v string) error { *h = append(*h, v); return nil }

// parseTry reads the command line of `agent-kourier try`. It returns flag.ErrHelp for --help, and otherwise an error that says
// what is wrong with the flags, with anything shaped like a token taken out of it, as the dry run does. On an error, the options
// hold the flags read before it: o.json says whether --json came first.
func parseTry(args []string, getenv func(string) string) (tryOptions, error) {
	var o tryOptions
	fs := flag.NewFlagSet("agent-kourier try", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the caller reports the error, and the usage is its own text
	fs.Usage = func() {}
	fs.StringVar(&o.configDir, "config", getenv("AGENTKOURIER_CONFIG_DIR"), "")
	fs.StringVar(&o.binding, "binding", "", "")
	fs.StringVar(&o.input, "input", "", "")
	fs.StringVar(&o.body, "body", "", "")
	fs.StringVar(&o.sample, "sample", "", "")
	fs.Var(&o.headers, "header", "")
	fs.StringVar(&o.expect, "expect", "", "")
	fs.StringVar(&o.workspaceURL, "workspace-url", "", "")
	fs.StringVar(&o.secrets, "secrets", "", "")
	fs.StringVar(&o.agentURL, "agent-url", "", "")
	fs.StringVar(&o.printSample, "print-sample", "", "")
	fs.BoolVar(&o.agent, "agent", false, "")
	fs.BoolVar(&o.listSamples, "samples", false, "")
	fs.BoolVar(&o.examples, "examples", false, "")
	fs.BoolVar(&o.json, "json", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, err
		}
		return o, errors.New(tokenShape.ReplaceAllString(err.Error(), "[redacted]"))
	}
	if fs.NArg() > 0 {
		return o, errors.New("unexpected argument at position 1; the command takes options only")
	}
	o.set = map[string]bool{}
	fs.Visit(func(f *flag.Flag) { o.set[f.Name] = true })
	return o, nil
}

// tryCommand is `agent-kourier try`. It returns the exit code: that of the report (tryExitCode), exitUsage for a wrong command line,
// config, input or secrets file, and exitFailure for anything else.
func tryCommand(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	o, err := parseTry(args, getenv)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stderr, tryUsage)
		return exitOK
	}
	if err != nil && o.json {
		f := &tryFailure{}
		f.add(tryout.PartInput, err.Error())
		return o.fail(f, stdout, stderr)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: %v\nrun agent-kourier try --help for the usage\n", err)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return execTry(ctx, o, stdin, stdout, stderr)
}

// tryFailure is a run that cannot be made as the command line asks: the problems of its config, input or flags, and each as the
// text says it. binding is the Binding the broker would refuse, and hint what to do of that, when the problems are its refusal.
type tryFailure struct {
	binding  string
	problems []tryout.Problem
	lines    []string
	hint     string
}

// add records a problem the command found itself, with text as its message and its line.
func (f *tryFailure) add(part, text string) {
	f.problems = append(f.problems, tryout.Problem{Part: part, Message: text})
	f.lines = append(f.lines, text)
}

// execTry runs the command of o and writes its result. It returns the exit code of tryCommand.
func execTry(ctx context.Context, o tryOptions, stdin io.Reader, stdout, stderr io.Writer) int {
	switch {
	case o.listSamples:
		if f := o.only("samples", "json"); f != nil {
			return o.fail(f, stdout, stderr)
		}
		return writeOrFail(stderr, func() error { return listSamples(stdout, o.json) })
	case o.printSample != "":
		if f := o.only("print-sample"); f != nil {
			return o.fail(f, stdout, stderr)
		}
		return o.printSampleTo(stdout, stderr)
	case o.examples:
		return o.runExamples(ctx, stdout, stderr)
	}
	run, f := o.request(ctx, stdin)
	if f != nil {
		return o.fail(f, stdout, stderr)
	}
	report, err := tryout.Run(ctx, run)
	if err != nil {
		return o.engineFail(err, stdout, stderr)
	}
	if o.agent {
		agentReq := tryout.AgentRequest{Config: run.Config, Binding: report.Binding, AgentURL: o.agentURL}
		if o.secrets != "" {
			agentReq.Secrets = secretsDir{dir: o.secrets}
		}
		if report.Agent, err = tryout.CheckAgent(ctx, agentReq); err != nil {
			return o.engineFail(err, stdout, stderr)
		}
	}
	write := writeTryText
	if o.json {
		write = func(w io.Writer, r *tryout.Report) error { return writeTryJSON(w, r) }
	}
	if err := write(stdout, report); err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: write the report: %v\n", err)
		return exitFailure
	}
	return tryExitCode(report)
}

// tryExitCode is the exit code of a report. The expect, when there is one, decides whether the input came to what it should: the run is
// then a check, and an input that is expected to start no turn passes it. With none, an input that starts no turn exits exitNoTurn. Either
// wins over an agent check that is not OK, which exits exitAgentBad.
func tryExitCode(r *tryout.Report) int {
	ok := r.TurnStarts()
	if r.Expect != nil {
		ok = r.Expect.Held
	}
	switch {
	case !ok:
		return exitNoTurn
	case r.Agent != nil && r.Agent.Reason != string(bindingcheck.ReasonOK):
		return exitAgentBad
	}
	return exitOK
}

// writeOrFail runs write, and reports its error on stderr as a failure.
func writeOrFail(stderr io.Writer, write func() error) int {
	if err := write(); err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: %v\n", err)
		return exitFailure
	}
	return exitOK
}

// only is a failure when the command line gives a flag other than flag and with, which are all that flag goes with.
func (o tryOptions) only(flag string, with ...string) *tryFailure {
	for name := range o.set {
		if name == flag || slices.Contains(with, name) {
			continue
		}
		msg := "--" + flag + " goes with no other option"
		if len(with) > 0 {
			msg += " but --" + strings.Join(with, " and --")
		}
		f := &tryFailure{}
		f.add(tryout.PartInput, msg)
		return f
	}
	return nil
}

// request reads the config and the input that o names into a request of the engine, or says what is wrong with the command line.
func (o tryOptions) request(ctx context.Context, stdin io.Reader) (tryout.RunRequest, *tryFailure) {
	f := &tryFailure{}
	given := 0
	for _, v := range []string{o.input, o.body, o.sample} {
		if v != "" {
			given++
		}
	}
	switch {
	case given != 1:
		f.add(tryout.PartInput, "give one input: --input, --body or --sample")
	case len(o.headers) > 0 && o.body == "":
		f.add(tryout.PartInput, "--header goes only with --body")
	}
	if !o.agent && (o.secrets != "" || o.agentURL != "") {
		f.add(tryout.PartSecrets, "--secrets and --agent-url go only with --agent")
	}
	if o.secrets != "" {
		if fi, err := os.Stat(o.secrets); err != nil || !fi.IsDir() {
			f.add(tryout.PartSecrets, "--secrets: "+secretsShown+" is not a directory")
		}
	}
	req := tryout.RunRequest{Binding: o.binding, WorkspaceURL: o.workspaceURL}
	if o.expect != "" {
		e, err := samples.ParseExpect(o.expect)
		if err != nil {
			f.add(tryout.PartInput, fmt.Sprintf("--expect %s: %v", o.expect, err))
		}
		req.Expect = &e
	}
	if o.configDir == "" {
		f.add(tryout.PartConfig, "--config is required (or AGENTKOURIER_CONFIG_DIR)")
	} else if files, err := readConfigDir(ctx, o.configDir, "try"); err != nil {
		f.add(tryout.PartConfig, fmt.Sprintf("config %s: %v", o.configDir, err))
	} else {
		req.Config = files
	}
	if given == 1 {
		in, msg := o.readInput(stdin)
		if msg != "" {
			f.add(tryout.PartInput, o.inputFlag()+": "+msg)
		}
		req.Input = in
	}
	if len(f.problems) > 0 {
		return tryout.RunRequest{}, f
	}
	return req, nil
}

// inputFlag names the input on the command line: "--body pr.json".
func (o tryOptions) inputFlag() string {
	switch {
	case o.input != "":
		return "--input " + o.input
	case o.body != "":
		return "--body " + o.body
	case o.sample != "":
		return "--sample " + o.sample
	}
	return ""
}

// readInput reads the input that o names, or says what is wrong with it. A file is read to one byte past the engine's bound, so that
// the engine reports one that is too large.
func (o tryOptions) readInput(stdin io.Reader) (tryout.Input, string) {
	if o.sample != "" {
		s, err := tryout.Sample(o.sample)
		if errors.Is(err, samples.ErrNotFound) {
			return tryout.Input{}, "there is no such sample; try --samples lists them"
		} else if err != nil {
			return tryout.Input{}, err.Error()
		}
		return s.Input(), ""
	}
	name, limit := o.body, tryout.MaxBody
	if o.input != "" {
		name, limit = o.input, tryout.MaxCaseBytes
	}
	data, source, err := readInputFile(name, stdin, limit)
	if err != nil {
		return tryout.Input{}, err.Error()
	}
	in := tryout.Input{Source: source}
	if o.input != "" {
		if _, err := samples.ParseCase(data); err != nil && json.Valid(data) {
			return tryout.Input{}, "it is JSON, and --input takes a message case (YAML); give a JSON body with --body, and a webhook's headers with --header"
		}
		in.Case = data
		return in, ""
	}
	in.Body = data
	for _, h := range o.headers {
		name, value, ok := strings.Cut(h, ":")
		if !ok {
			return tryout.Input{}, "a --header has no colon: give it as 'Name: value'"
		}
		in.Headers = append(in.Headers, samples.Header{Name: strings.TrimSpace(name), Value: strings.TrimSpace(value)})
	}
	return in, ""
}

// readInputFile reads name, or stdin when it is "-", to at most limit+1 bytes, and returns it with its name in the report. An error
// names no path but name.
func readInputFile(name string, stdin io.Reader, limit int) ([]byte, string, error) {
	r, source := stdin, "stdin"
	if name != "-" {
		f, err := os.Open(name) //nolint:gosec // the person running the command names the input
		if err != nil {
			return nil, "", pathless(err)
		}
		defer func() { _ = f.Close() }()
		if fi, err := f.Stat(); err != nil {
			return nil, "", pathless(err)
		} else if !fi.Mode().IsRegular() {
			return nil, "", errors.New("it is not a regular file")
		}
		r, source = f, name
	}
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, "", pathless(err)
	}
	return data, source, nil
}

// readConfigDir reads the config files of dir, the files the broker's load reads (*.yaml and *.yml whose names do not start with a
// dot), into files for the engine, following links as the load does. It reads no more than the engine takes: past
// tryout.MaxConfigFiles files, or tryout.MaxConfigBytes in all, it stops and says so, naming command, the subcommand that reads.
// An error that names a file names it as cleanText gives it, since the name is whatever the directory holds and the error goes
// to a terminal.
func readConfigDir(ctx context.Context, dir, command string) ([]config.File, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, pathless(err)
	}
	var files []config.File
	total := 0
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if strings.HasPrefix(e.Name(), ".") || ext != ".yaml" && ext != ".yml" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("read: %w", err)
		}
		if len(files) == tryout.MaxConfigFiles {
			return nil, fmt.Errorf("it holds more than %d config files, the most %s reads", tryout.MaxConfigFiles, command)
		}
		data, err := readBounded(filepath.Join(dir, e.Name()), tryout.MaxConfigBytes-total)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", cleanText(e.Name()), err)
		}
		if total += len(data); total > tryout.MaxConfigBytes {
			return nil, fmt.Errorf("its config files hold more than %d MiB, the most %s reads", tryout.MaxConfigBytes>>20, command)
		}
		files = append(files, config.File{Name: e.Name(), Data: data})
	}
	return files, nil
}

// readBounded reads the regular file at path, following a link, to at most limit+1 bytes. Anything else (a directory, a FIFO, a
// socket, a device) is an error, as it is to the broker's load, and is not read.
func readBounded(path string, limit int) ([]byte, error) {
	if fi, err := os.Stat(path); err != nil {
		return nil, pathless(err)
	} else if !fi.Mode().IsRegular() { // before the open: a FIFO with no writer would block it for ever
		return nil, errors.New("not a regular file")
	}
	// O_NONBLOCK: a FIFO put in its place after the Stat must not block the open either; the check of the open file below then
	// refuses it. It has no effect on reading a regular file.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // an entry of the config directory the person running the command names
	if err != nil {
		return nil, pathless(err)
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil {
		return nil, pathless(err)
	} else if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, pathless(err)
	}
	return data, nil
}

// engineFail reports an error of the engine: an *InputError is a failure of the command line, config or input, and anything else
// a failure of the run.
func (o tryOptions) engineFail(err error, stdout, stderr io.Writer) int {
	var ie *tryout.InputError
	if !errors.As(err, &ie) {
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: %v\n", err)
		return exitFailure
	}
	f := &tryFailure{binding: ie.Binding, problems: slices.Clone(ie.Problems)}
	refused := false
	for i, p := range f.problems {
		if p.Part == tryout.PartSecrets && o.secrets == "" {
			// The engine's only Secrets problem when it was given no reader: it says so, and the command names the remedy, with the
			// permissions that readSecretFile takes.
			f.problems[i].Message += "; give --secrets <dir>, with the value in <dir>/" + p.SecretFile +
				", a regular file that gives the group and others no permission (chmod 600)"
		}
		f.lines = append(f.lines, o.problemText(f.problems[i], ie.Binding))
		refused = refused || p.Reason != ""
	}
	if refused {
		f.hint = "the broker refuses this Binding too; fix it and run try again"
	}
	return o.fail(f, stdout, stderr)
}

// problemText is a problem of the engine as the text says it: where it is, in the words of the command line, and what is wrong.
// The file, path and message are printed as cleanText gives them: a message can quote a file name (the loader's "duplicate of
// <file>#<n>") and a path can quote a key, both whatever the directory holds.
func (o tryOptions) problemText(p tryout.Problem, binding string) string {
	p.Message = cleanText(p.Message)
	var where string
	if p.File != "" {
		where = cleanText(p.File)
		if p.Document > 0 {
			where += fmt.Sprintf("#%d", p.Document)
		}
		where += ": "
	}
	if p.Path != "" {
		where += cleanText(p.Path) + ": "
	}
	switch p.Part {
	case tryout.PartConfig:
		return "config " + o.configDir + ": " + where + p.Message
	case tryout.PartBinding:
		if p.Reason != "" {
			return "config " + o.configDir + ": Binding " + binding + ": " + p.Reason + ":\n  " + where + p.Message
		}
		return "--binding: " + where + p.Message
	case tryout.PartInput:
		return o.inputFlag() + ": " + where + p.Message
	case tryout.PartWorkspaceURL:
		return "--workspace-url " + shownURL(o.workspaceURL) + ": " + where + p.Message
	case tryout.PartAgentURL:
		return "--agent-url " + shownURL(o.agentURL) + ": " + where + p.Message
	case tryout.PartSecrets:
		return "--secrets: " + where + p.Message
	case tryout.PartExamples:
		return "examples " + filepath.Join(o.configDir, examplesDirName) + ": " + where + p.Message
	}
	return where + p.Message
}

// shownURL is raw as the output may show it: a URL with its credentials, query and fragment each redacted, as any of them may hold a
// secret. A value that does not read as a URL with a host is shown only when it has none of the characters those start with.
func shownURL(raw string) string {
	const redacted = "[redacted]"
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if strings.ContainsAny(raw, "@?#") {
			return redacted
		}
		return raw
	}
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme + ":")
	}
	b.WriteString("//")
	if u.User != nil {
		b.WriteString(redacted + "@")
	}
	b.WriteString(u.Host + u.EscapedPath())
	if u.RawQuery != "" {
		b.WriteString("?" + redacted)
	}
	if u.Fragment != "" {
		b.WriteString("#" + redacted)
	}
	return b.String()
}

// fail writes f: with --json, a report of its problems on stdout; else its lines on stderr. Either way anything shaped like a token
// is taken out of each message. It returns exitUsage.
func (o tryOptions) fail(f *tryFailure, stdout, stderr io.Writer) int {
	if o.json {
		problems := slices.Clone(f.problems)
		for i := range problems {
			problems[i].Message = tokenShape.ReplaceAllString(problems[i].Message, "[redacted]")
		}
		if err := writeTryJSON(stdout, tryout.ProblemReport(&tryout.InputError{Binding: f.binding, Problems: problems})); err != nil {
			_, _ = fmt.Fprintf(stderr, "agent-kourier try: write the report: %v\n", err)
			return exitFailure
		}
		return exitUsage
	}
	var b bytes.Buffer
	for _, line := range f.lines {
		b.WriteString("agent-kourier try: " + tokenShape.ReplaceAllString(line, "[redacted]") + "\n")
	}
	if f.hint != "" {
		b.WriteString(f.hint + "\n")
	}
	_, _ = stderr.Write(b.Bytes())
	return exitUsage
}

// printSampleTo writes the built-in sample o names: a message sample's case to stdout, or a webhook sample's body to stdout and the
// command that runs it to stderr.
func (o tryOptions) printSampleTo(stdout, stderr io.Writer) int {
	s, err := tryout.Sample(o.printSample)
	if errors.Is(err, samples.ErrNotFound) {
		f := &tryFailure{}
		f.add(tryout.PartInput, "--print-sample "+o.printSample+": there is no such sample; try --samples lists them")
		return o.fail(f, stdout, stderr)
	} else if err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: %v\n", err)
		return exitFailure
	}
	in := s.Input()
	if in.Case != nil {
		return writeOrFail(stderr, func() error { _, err := stdout.Write(in.Case); return err })
	}
	return writeOrFail(stderr, func() error {
		if _, err := stdout.Write(append(in.Body, '\n')); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stderr, runItWith(s))
		return err
	})
}

// runItWith is the command line that runs a webhook sample's body from a file: a placeholder for the config's directory and one for the
// file, its Binding, and each of its headers that a field of its connection reads. Any other header, the delivery header among them,
// changes nothing try reports, so it is left out.
func runItWith(s tryout.BuiltinSample) string {
	parts := []string{"run it with: agent-kourier try --config <dir> --binding", s.Binding, "--body <file>"}
	for _, h := range s.Headers {
		if h.Read {
			parts = append(parts, "--header", shellQuote(h.Name+": "+h.Value))
		}
	}
	return strings.Join(parts, " ")
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
