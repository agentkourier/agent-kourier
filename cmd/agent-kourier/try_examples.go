package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
)

// examplesDirName is the directory of a set's kept example events, inside the set's own. The broker's load reads only the files
// directly inside the set's directory, so it never reads this one.
const examplesDirName = "examples"

// errLink is the error of a symbolic link under the examples directory, which is never followed.
var errLink = errors.New("it is a symbolic link, which is not followed")

// examplesDir is the examples directory of a set, as an fs.FS that opens only regular files reached through no symbolic link, each
// within the bound of what it is: the index, a webhook body (.json) or a message case. Its errors name the file as "<name>: <why>",
// with the name relative to the directory.
type examplesDir struct {
	root *os.Root
}

// openExamples opens the examples directory of the set in dir. found is false, with no error, when there is none. A directory that
// is a symbolic link, or that is not a directory, is an error. The caller closes the directory it returns.
func openExamples(dir string) (d *examplesDir, found bool, err error) {
	path := filepath.Join(dir, examplesDirName)
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, pathless(err)
	case fi.Mode()&fs.ModeSymlink != 0:
		return nil, false, errLink
	case !fi.IsDir():
		return nil, false, errors.New("it is not a directory")
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, false, pathless(err)
	}
	return &examplesDir{root: root}, true, nil
}

// Close closes the directory.
func (d *examplesDir) Close() error { return d.root.Close() }

// Open opens the regular file name, which no symbolic link may lead to, and holds it to its bound (examplesBound): a file larger
// than that is an error, and so is one that grows past it while it is read.
func (d *examplesDir) Open(name string) (fs.File, error) {
	fail := func(at string, err error) (fs.File, error) { return nil, fmt.Errorf("%s: %w", cleanText(at), err) }
	if !fs.ValidPath(name) || name == "." {
		return fail(name, fs.ErrInvalid)
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		at := strings.Join(parts[:i+1], "/")
		fi, err := d.root.Lstat(at)
		switch {
		case err != nil:
			return fail(at, pathless(err))
		case fi.Mode()&fs.ModeSymlink != 0:
			return fail(at, errLink)
		case i == len(parts)-1 && !fi.Mode().IsRegular(): // before the open: a FIFO with no writer would block it for ever
			return fail(at, errNotRegular)
		}
	}
	// O_NONBLOCK, as readBounded opens a config file: a FIFO put in its place after the Lstat must not block the open either. The
	// root keeps a link put on the path after the Lstat from leading out of the directory.
	f, err := d.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fail(name, pathless(err))
	}
	bound, what := examplesBound(name)
	fi, err := f.Stat()
	switch {
	case err != nil:
		err = pathless(err)
	case !fi.Mode().IsRegular():
		err = errNotRegular
	case fi.Size() > int64(bound):
		err = tooLarge(bound, what)
	}
	if err != nil {
		_ = f.Close()
		return fail(name, err)
	}
	return &boundedFile{f: f, r: io.LimitReader(f, int64(bound)+1), info: fi, name: name, bound: bound, what: what}, nil
}

// errNotRegular is the error of an entry under the examples directory that is not a regular file where one is read.
var errNotRegular = errors.New("it is not a regular file")

// examplesBound is the most bytes the file name of the examples directory may hold, and what the file is, as an error says it.
func examplesBound(name string) (int, string) {
	switch {
	case name == "index.yaml":
		return tryout.MaxKeptIndex, "the index of kept example events"
	case strings.HasSuffix(name, ".json"):
		return tryout.MaxBody, "a kept webhook body"
	}
	return tryout.MaxCaseBytes, "a kept message case"
}

// tooLarge is the error of a file of the examples directory past its bound, a whole number of MiB.
func tooLarge(bound int, what string) error {
	return fmt.Errorf("it is larger than %d MiB, the most %s may be", bound>>20, what)
}

// boundedFile is a file of the examples directory that reads to one byte past its bound, which is an error. Its Stat is the one
// taken when it was opened, within the bound, so that a reader sizes its buffer by that.
type boundedFile struct {
	f     *os.File
	r     io.Reader
	info  fs.FileInfo
	name  string
	read  int64
	bound int
	what  string
}

// Stat returns the file's information as it was when it was opened.
func (b *boundedFile) Stat() (fs.FileInfo, error) { return b.info, nil }

// Close closes the file.
func (b *boundedFile) Close() error { return b.f.Close() }

// Read reads the file, and fails once it has read more than its bound.
func (b *boundedFile) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if b.read += int64(n); b.read > int64(b.bound) {
		return n, fmt.Errorf("%s: %w", cleanText(b.name), tooLarge(b.bound, b.what))
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("%s: %w", cleanText(b.name), pathless(err))
	}
	return n, err
}

// runExamples is try --examples: it reads the set of o.configDir and its kept example events, runs each against its Binding, and writes
// one line for each, or with --json the try-examples/v1 report. It returns the exit code: exitUsage when the set or its events do not
// read or load, or an event cannot be run on the set; else exitNoTurn when an event's expect does not hold; else exitOK, which a set
// that loads and keeps no event gets too.
func (o tryOptions) runExamples(ctx context.Context, stdout, stderr io.Writer) int {
	if f := o.only("examples", "config", "json"); f != nil {
		return o.examplesFail(f, stdout, stderr)
	}
	f := &tryFailure{}
	if o.configDir == "" {
		f.add(tryout.PartConfig, "--config is required (or AGENTKOURIER_CONFIG_DIR)")
		return o.examplesFail(f, stdout, stderr)
	}
	files, err := readConfigDir(ctx, o.configDir, "try")
	if err != nil {
		f.add(tryout.PartConfig, fmt.Sprintf("config %s: %v", o.configDir, err))
		return o.examplesFail(f, stdout, stderr)
	}
	kept, err := readKept(o.configDir)
	if err != nil {
		return o.examplesFail(o.problemsFailure(err), stdout, stderr)
	}
	// The set is loaded even when it keeps no event, so that one that does not load is never reported as checked.
	report, err := tryout.RunExamples(ctx, files, kept)
	var ie *tryout.InputError
	switch {
	case errors.As(err, &ie):
		return o.examplesFail(o.problemsFailure(ie), stdout, stderr)
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: %v\n", err)
		return exitFailure
	}
	write := func(w io.Writer) error {
		return writeExamplesText(w, report, filepath.Join(o.configDir, examplesDirName))
	}
	if o.json {
		write = func(w io.Writer) error { return writeTryJSON(w, report) }
	}
	if err := write(stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: write the report: %v\n", err)
		return exitFailure
	}
	return examplesExitCode(report)
}

// readKept reads the kept example events of the set in dir: none when it has no examples directory. A directory that cannot be read,
// or whose events do not read, is an *InputError of tryout.PartExamples problems.
func readKept(dir string) ([]tryout.BuiltinSample, error) {
	d, found, err := openExamples(dir)
	if err != nil {
		return nil, &tryout.InputError{Problems: []tryout.Problem{{Part: tryout.PartExamples, Message: err.Error()}}}
	}
	if !found {
		return nil, nil
	}
	defer func() { _ = d.Close() }()
	kept, err := tryout.Kept(d)
	if err != nil {
		return nil, fmt.Errorf("read the kept example events: %w", err)
	}
	return kept, nil
}

// problemsFailure is the failure of err, an *tryout.InputError, with each problem as the text says it.
func (o tryOptions) problemsFailure(err error) *tryFailure {
	f := &tryFailure{}
	var ie *tryout.InputError
	if !errors.As(err, &ie) {
		f.add(tryout.PartExamples, err.Error())
		return f
	}
	for _, p := range ie.Problems {
		f.problems = append(f.problems, p)
		f.lines = append(f.lines, o.problemText(p, ""))
	}
	return f
}

// examplesExitCode is the exit code of a run of kept example events: exitUsage when one could not be run on the set, else exitNoTurn
// when one did not come to what it should, else exitOK.
func examplesExitCode(r *tryout.ExamplesReport) int {
	code := exitOK
	for _, e := range r.Examples {
		switch {
		case len(e.Report.Problems) > 0:
			return exitUsage
		case !e.Held:
			code = exitNoTurn
		}
	}
	return code
}

// examplesFail writes f, the failure that stopped a run of kept example events: with --json, a try-examples/v1 report of its problems on
// stdout; else its lines on stderr. Either way anything shaped like a token is taken out of each message. It returns exitUsage.
func (o tryOptions) examplesFail(f *tryFailure, stdout, stderr io.Writer) int {
	if !o.json {
		return o.fail(f, stdout, stderr)
	}
	problems := make([]tryout.Problem, len(f.problems))
	for i, p := range f.problems {
		problems[i] = p
		problems[i].Message = tokenShape.ReplaceAllString(p.Message, "[redacted]")
	}
	if err := writeTryJSON(stdout, tryout.ExamplesProblemReport(&tryout.InputError{Problems: problems})); err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-kourier try: write the report: %v\n", err)
		return exitFailure
	}
	return exitUsage
}
