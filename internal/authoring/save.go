package authoring

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// MaxDiffLines is the most lines of one file's diff that a preview shows. The lines past it are counted (FileDiff.More), not shown,
// and the save still writes the whole file.
const MaxDiffLines = 2000

// MaxDiffWork bounds the work of one file's diff: the lines of the file on disk and of the set's text that differ, from the first
// line that differs to the last, multiplied. The diff's matcher is worse than quadratic on many repeated lines, so past this the
// preview gives no line diff for the file (FileDiff.TooLarge), only its line counts; the save still writes the whole file. At this
// bound the slowest pair measured (about 100 short distinct lines repeated in other orders, in shapes from 1000 by 1000 lines to 50 by
// 20000) took 50 ms on one machine, where pairs of the same kind at four times the bound took up to 0.3 s, and on another 0.8 s; a
// file with no repeated lines diffs at this bound in a few milliseconds.
const MaxDiffWork = 1_000_000

// The ends of the names of the files a save writes beside the files it replaces: the new text, and a copy of the old one, kept
// until every file is replaced. Their names start with a dot, so the loader never reads one, and hold the start of the name of the
// file they are for (namePrefix), so a person who finds one after the command died in the middle of a save knows what it is.
const (
	tempSuffix   = ".agent-kourier-new"
	backupSuffix = ".agent-kourier-old"
)

// namePrefix is how much of a file's name, in bytes, the names of the files written beside it hold: with the dots, the random part
// and the suffix, such a name is at most 246 bytes, within the 255 a file system takes, whatever the file's own name.
const namePrefix = 200

// newFileMode is the mode of a file a save makes, less the umask. A file that exists keeps its own permission bits.
const newFileMode fs.FileMode = 0o644

// noNewline is the line a diff adds after a last line that ends with no line feed, as diff and git write it.
const noNewline = `\ No newline at end of file`

// The reasons of a conflict, Conflict.Reason.
const (
	// ConflictChanged is a file whose bytes on disk are not those the session read, or last saved; or that is no longer a regular
	// file.
	ConflictChanged = "changed"
	// ConflictRemoved is a file the session read, or last saved, that the directory no longer has.
	ConflictRemoved = "removed"
	// ConflictAppeared is a file the session did not read, a new file of the set, that the directory now has.
	ConflictAppeared = "appeared"
)

// Preview is what a save of the set would write: each file of the set that differs from the directory as it is now, with its diff,
// each file of its kept example events that it would write or remove likewise, and what the person should know before saving. It is offered whatever its warnings say: a set with problems, or with example events
// that miss their expectation, can be saved.
type Preview struct {
	// Directory is the directory a save writes to, the session's Options.Dir, from the root: a relative one is joined to the
	// command's working directory.
	Directory string `json:"directory"`
	// Files are the files that differ from the directory: the set's by name, then those of its kept example events (ExamplesDir) by
	// name.
	Files []FileDiff `json:"files"`
	// Warnings say, one sentence each: which files changed on disk since they were read, which the save would refuse, the set's
	// problems, and each example event that does not come to what its Binding expects.
	Warnings []string `json:"warnings"`
}

// FileDiff is one file of a Preview.
type FileDiff struct {
	Name string `json:"name"`
	// New says the directory has no file of the name: the diff adds the whole file.
	New bool `json:"new"`
	// Removed says the save removes the file: the file of a kept example event that was removed (Unkeep). The diff removes the whole
	// file.
	Removed bool `json:"removed"`
	// Conflict is the reason the file is in conflict (ConflictChanged, ConflictRemoved, ConflictAppeared): the directory's copy is not
	// the one the session read, and the diff shows what the directory has that the set does not. Empty when it is not.
	Conflict string `json:"conflict"`
	// Diff is the unified diff of the file on disk and the set's, with up to three lines of context and no file header: at most
	// MaxDiffLines lines of it. Empty when TooLarge.
	Diff string `json:"diff"`
	// More is how many lines of the diff are past MaxDiffLines, and not in Diff.
	More int `json:"more"`
	// TooLarge says the lines that differ are past MaxDiffWork: the file is not compared line by line, and Diff is empty.
	TooLarge bool `json:"tooLarge"`
	// OldLines and NewLines are the lines of the file on disk (0 when there is none) and of the set's.
	OldLines int `json:"oldLines"`
	NewLines int `json:"newLines"`
}

// Conflict is a file of the set that changed on disk since the session read it, or last saved it.
type Conflict struct {
	Name string `json:"name"`
	// Reason is ConflictChanged, ConflictRemoved or ConflictAppeared.
	Reason string `json:"reason"`
}

// ConflictError is the error of a save that found files of the set changed on disk: it replaced no file.
type ConflictError struct {
	// Conflicts are the files, in the order of the set.
	Conflicts []Conflict
}

// Error names each file and how it changed.
func (e *ConflictError) Error() string {
	parts := make([]string, 0, len(e.Conflicts))
	for _, c := range e.Conflicts {
		parts = append(parts, c.Name+" ("+c.Reason+")")
	}
	return "the directory changed since the files were read, and no file was replaced: " + strings.Join(parts, ", ")
}

// Preview returns what a save of the set at revision would write (Preview), reading the directory as it is now. A revision that is
// not the current one is ErrStale. A file name a save would refuse, and a file of the directory that cannot be read, are errors that
// wrap ErrRefused. It writes nothing, and it stops between files when ctx is done.
func (s *Session) Preview(ctx context.Context, revision int64) (*Preview, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("preview the save: %w", err)
	}
	s.mu.Lock()
	files, current, disk := s.files, s.revision, s.disk
	examples, saved, kept, problems := s.examples, s.examplesSaved, s.kept, s.examplesProblems
	s.mu.Unlock()
	switch {
	case revision != current:
		return nil, fmt.Errorf("preview the save of revision %d, the set is at %d: %w", revision, current, ErrStale)
	case s.opts.Dir == "":
		return nil, errors.New("preview the save: the session has no directory")
	}
	if err := plainNames(files); err != nil {
		return nil, fmt.Errorf("preview the save: %w", err)
	}
	if err := examplesNames(examples); err != nil {
		return nil, fmt.Errorf("preview the save: %w", err)
	}
	dir, err := filepath.Abs(s.opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("preview the save: name the directory: %w", err)
	}
	p := &Preview{Directory: dir, Files: []FileDiff{}, Warnings: []string{}}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("preview the save: %w", err)
		}
		d, err := s.read(f.Name)
		if err != nil {
			return nil, fmt.Errorf("preview the save: %w", err)
		}
		hash, read := disk[f.Name]
		reason := conflictOf(hash, read, d)
		if reason != "" {
			p.Warnings = append(p.Warnings, conflictWarning(f.Name, reason))
		}
		if d.regular && bytes.Equal(d.data, f.Data) {
			continue
		}
		if d.link {
			p.Warnings = append(p.Warnings, linkWarning(f.Name))
		}
		p.Files = append(p.Files, fileDiff(f.Name, d, reason, f.Data))
	}
	if len(problems) == 0 {
		if err := s.previewExamples(ctx, p, examples, saved); err != nil {
			return nil, fmt.Errorf("preview the save: %w", err)
		}
	}
	warnings, err := s.checkWarnings(ctx, files, kept, problems)
	if err != nil {
		return nil, fmt.Errorf("preview the save: %w", err)
	}
	p.Warnings = append(p.Warnings, warnings...)
	return p, nil
}

// previewExamples adds to p the files of the kept example events, examples, that differ from the directory, and those of saved, the
// files as the directory had them when they were read or last saved, that the set no longer has, which a save removes; and the
// warnings of each, as Preview does for the set's files.
func (s *Session) previewExamples(ctx context.Context, p *Preview, examples, saved []keptFile) error {
	hashes := keptHashes(saved)
	for _, name := range keptNames(examples, saved) {
		if err := ctx.Err(); err != nil {
			return err
		}
		d, err := s.readUnder(name)
		if err != nil {
			return err
		}
		hash, read := hashes[name]
		reason := conflictOf(hash, read, d)
		i := slices.IndexFunc(examples, func(f keptFile) bool { return f.Name == name })
		switch {
		case i >= 0 && d.regular && bytes.Equal(d.data, examples[i].Data):
			continue // as the set has it, whatever the session read
		case d.through != "":
			if !slices.Contains(p.Warnings, throughWarning(d.through)) {
				p.Warnings = append(p.Warnings, throughWarning(d.through))
			}
		case d.link:
			p.Warnings = append(p.Warnings, linkWarning(name))
		case reason != "":
			p.Warnings = append(p.Warnings, conflictWarning(name, reason))
		}
		var data []byte
		if i >= 0 {
			data = examples[i].Data
		}
		fd := fileDiff(name, d, reason, data)
		fd.Removed = i < 0
		p.Files = append(p.Files, fd)
	}
	return nil
}

// fileDiff is the FileDiff of the file name, which is d on disk and data in the set.
func fileDiff(name string, d onDisk, conflict string, data []byte) FileDiff {
	old, saved := diffLines(d.data), diffLines(data)
	fd := FileDiff{Name: name, New: !d.exists, Conflict: conflict, OldLines: len(old), NewLines: len(saved)}
	var ok bool
	fd.Diff, fd.More, ok = unifiedDiff(old, saved)
	fd.TooLarge = !ok
	return fd
}

// linkWarning is the warning of a preview about the file name, a symbolic link that differs: a save refuses it, and writes nothing.
func linkWarning(name string) string {
	return name + " is a symbolic link: a save does not replace one, and writes nothing while it differs."
}

// throughWarning is the warning of a preview about at, a part of the path of a kept example event's file that is a symbolic link or
// not a directory: a save refuses it, and writes nothing.
func throughWarning(at string) string {
	return at + " is a symbolic link, or not a directory: a save does not write through one, and writes nothing while it is there."
}

// conflictWarning is the warning of a preview about the file name, in conflict for reason. Each says that a save writes nothing, as
// the page says over the warnings: they do not stop the save, except one about a file changed on disk or a symbolic link.
func conflictWarning(name, reason string) string {
	switch reason {
	case ConflictRemoved:
		return name + " was removed from the directory since it was read: a save writes nothing while it is gone."
	case ConflictAppeared:
		return name + " appeared in the directory since the files were read: a save writes nothing while it is there."
	}
	return name + " changed on disk since it was read: a save writes nothing while it differs."
}

// checkWarnings are the warnings of a preview about the set files: each problem the engine finds, each built-in sample for a Binding
// of the set that does not come to what the Binding expects, as State counts a miss, and each kept example event, kept, that does
// not come to what it was kept with, or whose Binding is not in the set; or, when the kept example events did not read, problems,
// that they did not. While the set does not load, no event runs, and the first warning says so.
func (s *Session) checkWarnings(ctx context.Context, files []config.File, kept []tryout.BuiltinSample, problems []tryout.Problem) ([]string, error) {
	var out []string
	if len(problems) > 0 {
		out = append(out, "The kept example events in "+ExamplesDir+"/ do not read, so none of them runs and a save writes nothing there: "+
			problemsText(problems)+".")
	}
	more, err := s.setWarnings(ctx, files, kept)
	if err != nil {
		return nil, err
	}
	return append(out, more...), nil
}

// setWarnings are checkWarnings' warnings of the set and its events.
func (s *Session) setWarnings(ctx context.Context, files []config.File, kept []tryout.BuiltinSample) ([]string, error) {
	inspection, err := tryout.Inspect(ctx, files)
	var ie *tryout.InputError
	switch {
	case errors.As(err, &ie):
		out := []string{"The files do not load, so no example event ran."}
		for _, p := range ie.Problems {
			out = append(out, "A problem: "+problemText(p)+".")
		}
		return out, nil
	case err != nil:
		return nil, fmt.Errorf("inspect the set: %w", err)
	}
	var out []string
	bindings := map[string]bool{}
	for _, b := range inspection.Bindings {
		bindings[b.Name] = true
		for _, p := range b.Rejections {
			out = append(out, "A problem of the Binding "+b.Name+": "+problemText(p)+".")
		}
	}
	for _, k := range kept {
		if !bindings[k.Binding] {
			out = append(out, "The kept example event "+k.Name+" is of the Binding "+k.Binding+", which the set does not have.")
			continue
		}
		r, err := tryout.Run(ctx, tryout.RunRequest{Config: files, Binding: k.Binding, Input: k.Input()})
		switch {
		case errors.As(err, &ie):
			out = append(out, "The kept example event "+k.Name+" did not run on the Binding "+k.Binding+": the engine refused the request.")
		case err != nil:
			return nil, fmt.Errorf("try %s: %w", k.Name, err)
		case !r.Expect.Held:
			out = append(out, "The kept example event "+k.Name+" does not come to what it was kept with ("+strings.Join(r.Expect.Mismatches, "; ")+").")
		}
	}
	for _, sample := range s.samples {
		if !bindings[sample.Binding] {
			continue
		}
		r, err := tryout.Run(ctx, tryout.RunRequest{Config: files, Binding: sample.Binding, Input: sample.Input()})
		switch {
		case errors.As(err, &ie):
			out = append(out, "The example event "+sample.Name+" did not run on the Binding "+sample.Binding+": the engine refused the request.")
		case err != nil:
			return nil, fmt.Errorf("try %s: %w", sample.Name, err)
		case r.Expect == nil:
			out = append(out, "The example event "+sample.Name+" ran on the Binding "+sample.Binding+" with no expectation compared.")
		case !r.Expect.Held:
			out = append(out, "The example event "+sample.Name+" does not come to what the Binding "+sample.Binding+" expects ("+
				strings.Join(r.Expect.Mismatches, "; ")+").")
		}
	}
	return out, nil
}

// problemText is a problem of the engine in one line: where it is, its path, its message, and the broker's reason when there is one.
func problemText(p tryout.Problem) string {
	var parts []string
	switch {
	case p.File != "" && p.Document > 0:
		parts = append(parts, fmt.Sprintf("%s, document %d", p.File, p.Document))
	case p.File != "":
		parts = append(parts, p.File)
	}
	if p.Path != "" {
		parts = append(parts, p.Path)
	}
	text := strings.Join(append(parts, p.Message), ": ")
	if p.Reason != "" {
		text += " (" + p.Reason + ")"
	}
	return text
}

// unifiedDiff is the unified diff of old, the lines of the file on disk, and saved, the set's (diffLines), with up to three lines of
// context and no file header, cut to MaxDiffLines lines, and the number of its lines past them. The lines the two share at their
// start and their end are left out of the comparison, all but three lines of context around it. A change the matcher puts among
// lines the two share (an added line like the one before it) can then have fewer than three lines of context before or after it,
// never wrong ones; ok is false, and the diff empty, when what is left is past MaxDiffWork.
func unifiedDiff(old, saved []string) (diff string, more int, ok bool) {
	head := 0
	for head < len(old) && head < len(saved) && old[head] == saved[head] {
		head++
	}
	tail := 0
	for tail < len(old)-head && tail < len(saved)-head && old[len(old)-1-tail] == saved[len(saved)-1-tail] {
		tail++
	}
	if (len(old)-head-tail)*(len(saved)-head-tail) > MaxDiffWork {
		return "", 0, false
	}
	from := max(head-3, 0)
	a, b := old[from:min(len(old), len(old)-tail+3)], saved[from:min(len(saved), len(saved)-tail+3)]
	var out strings.Builder
	// A strings.Builder takes every write, so the diff cannot fail.
	_ = difflib.WriteUnifiedDiff(&out, difflib.UnifiedDiff{A: a, B: b, Context: 3})
	lines := strings.SplitAfter(out.String(), "\n")
	lines = lines[:len(lines)-1] // the diff ends with a line feed, which leaves an empty last part
	for i, line := range lines {
		if strings.HasPrefix(line, "@@") { // every other line of the diff starts with " ", "-", "+" or "\"
			lines[i] = shiftHunk(line, from)
		}
	}
	if len(lines) > MaxDiffLines {
		lines, more = lines[:MaxDiffLines], len(lines)-MaxDiffLines
	}
	return strings.Join(lines, ""), more, true
}

// shiftHunk is the header of a hunk, "@@ -a,b +c,d @@", with its line numbers moved on by from, the lines left out before the part
// compared. The first number of a range is its first line, or the line before it when the range is empty, and moves alike.
func shiftHunk(line string, from int) string {
	f := strings.Fields(line)
	if len(f) != 4 || from == 0 {
		return line
	}
	return "@@ " + shiftRange(f[1], from) + " " + shiftRange(f[2], from) + " @@\n"
}

// shiftRange is a range of a hunk's header, "-a,b" or "+c", with its first number moved on by from.
func shiftRange(r string, from int) string {
	start, length, hasLength := strings.Cut(r[1:], ",")
	n, err := strconv.Atoi(start)
	if err != nil {
		return r
	}
	out := r[:1] + strconv.Itoa(n+from)
	if hasLength {
		out += "," + length
	}
	return out
}

// diffLines are the lines of data, each with its line feed, for the diff. A last line with none is followed by the line noNewline,
// in the same element, so that it differs from the same line with one, and the diff shows why.
func diffLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	last := len(lines) - 1
	if lines[last] == "" {
		return lines[:last]
	}
	lines[last] += "\n" + noNewline + "\n"
	return lines
}

// Save writes each file of the set at revision that differs from what the session read, or last saved, into the directory, and
// the files of its kept example events likewise under ExamplesDir, where it also removes the file of each kept example event removed
// since (Unkeep): the only file a save removes. It returns the names of the files it wrote or removed, the set's by name and then the
// kept example events' by name (none when no file differs). After it, the set is the directory's: no file is changed. A save that
// fails puts back what it replaced or removed, as below, and only the process dying, or the computer stopping, in the middle of one
// leaves some files written.
//
// It refuses, and replaces nothing: a revision that is not the current one (ErrStale); a file name that is not plain (a .yaml or
// .yml name with no separator and no leading dot) or, under ExamplesDir, not a kept example event's (examplesName), a file to replace
// that is a symbolic link, a file of the kept example events with a symbolic link, or something that is not a directory, on its path
// from ExamplesDir down (no link there is followed), and a file of the directory that cannot be read, with an error that wraps
// ErrRefused; and a file of the set, or of its kept example events, whose bytes on disk are not those the session read, or last
// saved, with a *ConflictError that names each. A directory that a file of the kept example events needs and that is not there is
// made, with the permission bits of the set's directory less the umask; a failed save removes the directories it made.
//
// First, beside each file it replaces, it writes the new text, and for a file that exists a copy of its old text, each under a name
// of its own that starts with a dot (O_CREATE, O_EXCL and O_NOFOLLOW), with the permission bits and group of the file it replaces
// (newFileMode for a new file; osFS.create says how), and synced. If any of those writes fails, it replaces nothing and removes
// them. Then it reads the directory again and refuses, as before, a file that changed meanwhile. Then it moves each new text onto
// its file's name in turn: a rename, so that the name holds the old file or the new one at every moment, and never none; a file it
// removes is renamed beside itself in turn. If a move fails, it puts back the files already replaced or removed from their copies,
// removes a new file it had placed, and its error says which, if any, could not be: those hold the new text, or are gone. Last it
// removes the copies. Every write, rename and removal is made in the directory, which no link on a name leads out of.
//
// A file changed on disk after the second read, and before the move onto its name, is replaced without a word: the save cannot see
// it. Only the process dying, or the computer stopping, in the middle can leave some files with the new text and the others with the
// old, and the files written beside them (".<name>.<random>.agent-kourier-new" and ".agent-kourier-old"), which the loader does not
// read, and which can be deleted. When the session was told the directory did not exist (Options.Create) and it still does not, the
// save makes it, mode 0755 less the umask, with any parent it lacks; a failed save removes the directory it made, but not the
// parents.
//
// The save holds the session for its length: no change is applied, and no check begins, until it is done.
func (s *Session) Save(ctx context.Context, revision int64) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("save: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case revision != s.revision:
		return nil, fmt.Errorf("save revision %d, the set is at %d: %w", revision, s.revision, ErrStale)
	case s.opts.Dir == "":
		return nil, errors.New("save: the session has no directory")
	}
	if err := plainNames(s.files); err != nil {
		return nil, fmt.Errorf("save: %w", err)
	}
	if err := examplesNames(s.examples); err != nil {
		return nil, fmt.Errorf("save: %w", err)
	}
	writes, err := s.plan()
	if err != nil {
		return nil, fmt.Errorf("save: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("save: %w", err)
	}
	if err := s.write(writes); err != nil {
		return nil, fmt.Errorf("save: %w", err)
	}
	disk := make(map[string][sha256.Size]byte, len(s.files))
	for _, f := range s.files {
		disk[f.Name] = sha256.Sum256(f.Data)
	}
	s.disk = disk
	if len(s.examplesProblems) == 0 {
		s.examplesSaved = s.examples
	}
	written := make([]string, 0, len(writes))
	for _, w := range writes {
		written = append(written, w.name)
	}
	return written, nil
}

// plan reads the directory for each file of the set and of its kept example events, and returns the files to write: those that differ
// from what the session read, or last saved; and the files of kept example events to remove. A file in conflict is a *ConflictError
// that names every one, a file to replace that is a symbolic link an error that wraps ErrRefused, as are a file of the kept example
// events with a link, or something not a directory, on its path (readUnder) and a file that cannot be read.
func (s *Session) plan() ([]write, error) {
	var conflicts []Conflict
	var links, through []string
	var writes []write
	for _, f := range s.files {
		d, err := s.read(f.Name)
		if err != nil {
			return nil, err
		}
		hash, read := s.disk[f.Name]
		switch reason := conflictOf(hash, read, d); {
		case reason != "":
			conflicts = append(conflicts, Conflict{Name: f.Name, Reason: reason})
		case read && hash == sha256.Sum256(f.Data):
		case d.link:
			links = append(links, f.Name)
		default:
			writes = append(writes, write{name: f.Name, data: f.Data, existed: d.exists, old: d.data, owner: d.owner})
		}
	}
	if len(s.examplesProblems) == 0 {
		hashes := keptHashes(s.examplesSaved)
		for _, name := range keptNames(s.examples, s.examplesSaved) {
			d, err := s.readUnder(name)
			if err != nil {
				return nil, err
			}
			hash, read := hashes[name]
			i := slices.IndexFunc(s.examples, func(f keptFile) bool { return f.Name == name })
			switch reason := conflictOf(hash, read, d); {
			case d.through != "":
				if !slices.Contains(through, d.through) {
					through = append(through, d.through)
				}
			case d.link:
				links = append(links, name)
			case reason != "":
				conflicts = append(conflicts, Conflict{Name: name, Reason: reason})
			case i < 0: // read or saved, and no longer in the set: a removed event's file, there as the session had it
				writes = append(writes, write{name: name, existed: true, old: d.data, remove: true})
			case read && hash == s.examples[i].hash:
			default:
				writes = append(writes, write{name: name, data: s.examples[i].Data, existed: d.exists, old: d.data, owner: d.owner})
			}
		}
	}
	switch {
	case len(conflicts) > 0:
		return nil, &ConflictError{Conflicts: conflicts}
	case len(links) > 0:
		return nil, fmt.Errorf("%w: %s is a symbolic link, which a save does not replace: change the file it points to outside the page",
			ErrRefused, strings.Join(links, ", "))
	case len(through) > 0:
		return nil, fmt.Errorf("%w: %s is a symbolic link, or not a directory, which a save does not write through: make it a directory "+
			"outside the page", ErrRefused, strings.Join(through, ", "))
	}
	return writes, nil
}

// plainNames is an error that wraps ErrRefused when a file of files has a name that is not plain (plainName).
func plainNames(files []config.File) error {
	for _, f := range files {
		if err := plainName(f.Name); err != nil {
			return fmt.Errorf("%w: %w", ErrRefused, err)
		}
	}
	return nil
}

// plainName is an error when name is not a name a save writes: a name the loader reads (ending in .yaml or .yml, and not starting with
// a dot) with no path separator in it, so that the file is in the directory itself.
func plainName(name string) error {
	ext := filepath.Ext(name)
	if strings.ContainsAny(name, "/\\\x00") || strings.HasPrefix(name, ".") || ext != ".yaml" && ext != ".yml" {
		return fmt.Errorf("the file name %q is not a plain .yaml or .yml name in the directory", name)
	}
	return nil
}

// examplesNames is an error that wraps ErrRefused when a file of files, the kept example events' files, has a name that is not one
// (examplesName).
func examplesNames(files []keptFile) error {
	for _, f := range files {
		if err := examplesName(f.Name); err != nil {
			return fmt.Errorf("%w: %w", ErrRefused, err)
		}
	}
	return nil
}

// examplesName is an error when name is not the name of a file of the kept example events that a save writes: ExamplesIndex, or
// ExamplesDir/cases/ and then one or more parts, separated by '/', each of letters, digits, '_', '.' and '-' that does not start with
// a dot, the last ending in .json or .yaml. No part is then "." or "..", and the file is under ExamplesDir.
func examplesName(name string) error {
	if name == ExamplesIndex {
		return nil
	}
	rest, under := strings.CutPrefix(name, ExamplesDir+"/cases/")
	ext := filepath.Ext(name)
	ok := under && (ext == ".json" || ext == ".yaml")
	for _, part := range strings.Split(rest, "/") {
		ok = ok && part != "" && !strings.HasPrefix(part, ".") && !strings.ContainsFunc(part, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("_.-", r)
		})
	}
	if !ok {
		return fmt.Errorf("the file name %q is not the name of a kept example event's file under %s/", name, ExamplesDir)
	}
	return nil
}

// onDisk is a file of the directory as a preview or a save finds it.
type onDisk struct {
	// exists says the directory has an entry of the name, and link that it is a symbolic link.
	exists, link bool
	// through is, for a file of the kept example events, the first directory on its path from ExamplesDir down that is a symbolic link
	// or not a directory: then nothing past it is read, and exists is false. Empty when there is none.
	through string
	// regular says it is a regular file, or a link to one, whose bytes are data. owner is the entry's permission bits and group, when
	// it is a regular file and not a link.
	regular bool
	data    []byte
	owner   owner
}

// owner is what a file a save writes keeps of the file it replaces: its permission bits, and its group (-1 when the system does not
// say).
type owner struct {
	perm fs.FileMode
	gid  int
}

// conflictOf is the reason a file is in conflict, or "" when it is not: hash is the hash of the file as the session read it, or last
// saved it, when read is true, and d is the file on disk now.
func conflictOf(hash [sha256.Size]byte, read bool, d onDisk) string {
	switch {
	case !read && d.exists:
		return ConflictAppeared
	case !read:
		return ""
	case !d.exists:
		return ConflictRemoved
	case !d.regular || sha256.Sum256(d.data) != hash:
		return ConflictChanged
	}
	return ""
}

// read reads the file name of the directory as it is now. A link is followed, as the command follows one when it reads the files. A
// file that cannot be read is an error that wraps ErrRefused, which names the file and the kind of failure, and nothing of the
// system's error, which holds the path.
func (s *Session) read(name string) (onDisk, error) {
	path := filepath.Join(s.opts.Dir, name)
	fi, err := s.fs.lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return onDisk{}, nil
	case err != nil:
		return onDisk{}, unreadable(name, err)
	}
	d := onDisk{exists: true, link: fi.Mode()&fs.ModeSymlink != 0}
	data, err := s.fs.readFile(path)
	switch {
	case errors.Is(err, errNotRegular), d.link && errors.Is(err, fs.ErrNotExist): // a directory, a device, or a link to nothing
		return d, nil
	case err != nil:
		return onDisk{}, unreadable(name, err)
	}
	d.regular, d.data = true, data
	if !d.link {
		d.owner = owner{perm: fi.Mode().Perm(), gid: -1}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			d.owner.gid = int(st.Gid)
		}
	}
	return d, nil
}

// readUnder reads the file name of the kept example events ("examples/cases/<name>.json") as read does, but follows no symbolic link
// and reads nothing out of the directory: each directory on its path from ExamplesDir down is looked at first, and the first that is a
// link, or not a directory, is d.through, with nothing past it read; a file that is a link exists, and is not read.
func (s *Session) readUnder(name string) (onDisk, error) {
	parts := strings.Split(name, "/")
	for i := 1; i < len(parts); i++ {
		at := strings.Join(parts[:i], "/")
		fi, err := s.fs.lstat(filepath.Join(s.opts.Dir, filepath.FromSlash(at)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return onDisk{}, nil
		case err != nil:
			return onDisk{}, unreadable(at, err)
		case fi.Mode()&fs.ModeSymlink != 0, !fi.IsDir():
			return onDisk{through: at}, nil
		}
	}
	path := filepath.Join(s.opts.Dir, filepath.FromSlash(name))
	fi, err := s.fs.lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return onDisk{}, nil
	case err != nil:
		return onDisk{}, unreadable(name, err)
	case fi.Mode()&fs.ModeSymlink != 0:
		return onDisk{exists: true, link: true}, nil
	}
	d := onDisk{exists: true}
	data, err := s.fs.readUnder(s.opts.Dir, path)
	switch {
	case errors.Is(err, errNotRegular):
		return d, nil
	case err != nil:
		return onDisk{}, unreadable(name, err)
	}
	d.regular, d.data, d.owner = true, data, owner{perm: fi.Mode().Perm(), gid: -1}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		d.owner.gid = int(st.Gid)
	}
	return d, nil
}

// keptNames are the names of the files of files and of saved, each once, sorted.
func keptNames(files, saved []keptFile) []string {
	var out []string
	for _, f := range slices.Concat(files, saved) {
		out = append(out, f.Name)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// keptHashes are the hashes of files, by name.
func keptHashes(files []keptFile) map[string][sha256.Size]byte {
	out := make(map[string][sha256.Size]byte, len(files))
	for _, f := range files {
		out[f.Name] = f.hash
	}
	return out
}

// unreadable is the refusal of a file of the directory, name, that could not be read with err.
func unreadable(name string, err error) error {
	kind := "a read error"
	if errors.Is(err, fs.ErrPermission) {
		kind = "permission denied"
	}
	return fmt.Errorf("%w: %s in the directory cannot be read (%s)", ErrRefused, name, kind)
}

// write is one file a save writes: its name and text, and whether the directory has it, with its old text, permission bits and group;
// or, when remove is set, a file of a kept example event that it removes, which existed.
type write struct {
	name    string
	data    []byte
	existed bool
	old     []byte
	owner   owner
	remove  bool
	// target is the file's path; temp is where its new text is written, beside it; backup is where a copy of its old text is
	// written, when it existed, or where a file removed is moved. placed says the new text has been moved onto target, or the file
	// removed moved to backup.
	target, temp, backup string
	placed               bool
}

// write writes ws into the directory, as Save says.
func (s *Session) write(ws []write) error {
	if len(ws) == 0 {
		return nil
	}
	made, err := s.makeDir()
	if err != nil {
		return err
	}
	var beside []string // every file the save wrote, or moved, beside the targets
	var dirs []string   // the directories under the set's that the save made, in the order it made them
	clean := func(keep map[string]bool) {
		for _, p := range beside {
			if !keep[p] {
				_ = s.fs.remove(s.opts.Dir, p) // one already moved onto its target is gone, and this does nothing
			}
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			_ = s.fs.remove(s.opts.Dir, dirs[i]) // only when it is empty
		}
		if made {
			_ = s.fs.remove(filepath.Dir(s.opts.Dir), s.opts.Dir) // only when it is empty
		}
	}
	for i := range ws {
		w := &ws[i]
		w.target = filepath.Join(s.opts.Dir, filepath.FromSlash(w.name))
		if w.remove {
			w.backup = besideName(w, backupSuffix) // the file is moved there, once every new text is written
			continue
		}
		err := s.makeParents(w.name, &dirs)
		if err == nil {
			w.temp, err = s.besideTarget(w, tempSuffix, w.data, &beside)
		}
		if err == nil && w.existed {
			w.backup, err = s.besideTarget(w, backupSuffix, w.old, &beside)
		}
		if err != nil {
			clean(nil)
			return fmt.Errorf("write %s beside its file, and replace no file: %w", w.name, err)
		}
	}
	// The second read: a file that changed while the new texts were written is refused now, as the first read refuses it.
	if _, err := s.plan(); err != nil {
		clean(nil)
		return err
	}
	for i := range ws {
		w := &ws[i]
		var err error
		if w.remove {
			if err = s.fs.rename(s.opts.Dir, w.target, w.backup); err == nil {
				beside = append(beside, w.backup)
			}
		} else {
			err = s.fs.rename(s.opts.Dir, w.temp, w.target)
		}
		if err != nil {
			kept := s.putBack(ws[:i])
			keep := map[string]bool{}
			for _, k := range kept {
				keep[k.backup] = true
			}
			clean(keep) // a directory the save made, and the set's directory when it made it, are removed only when they are empty
			return putBackError(fmt.Errorf("%s %s: %w", map[bool]string{false: "replace", true: "remove"}[w.remove], w.name, err), i, kept)
		}
		w.placed = true
	}
	for _, w := range ws {
		if w.existed {
			_ = s.fs.remove(s.opts.Dir, w.backup) // no longer needed; one left behind starts with a dot, and the loader skips it
		}
	}
	// The moves are done; a failure to make them durable on a crash of the system does not undo them.
	for _, d := range writtenDirs(s.opts.Dir, ws, dirs) {
		_ = s.fs.syncDir(d)
	}
	return nil
}

// writtenDirs are the directories whose entries a save of ws changed, each once, sorted: the set's directory dir, and the one of each
// file written or removed, and of each directory made under dir, made.
func writtenDirs(dir string, ws []write, made []string) []string {
	out := []string{dir}
	for _, w := range ws {
		out = append(out, filepath.Dir(w.target))
	}
	for _, d := range made {
		out = append(out, filepath.Dir(d))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// makeDir makes the directory when the session was told it did not exist (Options.Create) and it still does not: its parents, as
// needed, and then the directory itself, which it reports as made only when it made it. A directory that appeared meanwhile is not
// made by the save, and a failed save does not remove it.
func (s *Session) makeDir() (bool, error) {
	if !s.opts.Create {
		return false, nil
	}
	if _, err := s.fs.lstat(s.opts.Dir); !errors.Is(err, fs.ErrNotExist) {
		return false, nil // there, or not to be read: the writes beside the files say so
	}
	if err := s.fs.mkdirAll(filepath.Dir(s.opts.Dir)); err != nil {
		return false, fmt.Errorf("make the directory's parent: %w", err)
	}
	switch err := s.fs.mkdir(filepath.Dir(s.opts.Dir), s.opts.Dir, dirMode); {
	case errors.Is(err, fs.ErrExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("make the directory: %w", err)
	}
	return true, nil
}

// dirMode is the mode of the directory a save makes for the set, less the umask.
const dirMode fs.FileMode = 0o755

// makeParents makes each directory on the path of the file name, under the set's directory, that is not there, with the permission
// bits of the set's directory, and adds its path to made. A part of the path that is a symbolic link, or not a directory, is an
// error: the plan refuses one, and this one appeared since.
func (s *Session) makeParents(name string, made *[]string) error {
	parts := strings.Split(name, "/")
	if len(parts) == 1 {
		return nil
	}
	fi, err := s.fs.lstat(s.opts.Dir)
	if err != nil {
		return fmt.Errorf("read the directory's mode: %w", err)
	}
	perm := fi.Mode().Perm()
	for i := 1; i < len(parts); i++ {
		at := filepath.Join(s.opts.Dir, filepath.FromSlash(strings.Join(parts[:i], "/")))
		fi, err := s.fs.lstat(at)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := s.fs.mkdir(s.opts.Dir, at, perm); err != nil {
				return fmt.Errorf("make the directory %s: %w", strings.Join(parts[:i], "/"), err)
			}
			*made = append(*made, at)
		case err != nil:
			return err
		case fi.Mode()&fs.ModeSymlink != 0, !fi.IsDir():
			return fmt.Errorf("%w: %s is a symbolic link, or not a directory, which a save does not write through", ErrRefused,
				strings.Join(parts[:i], "/"))
		}
	}
	return nil
}

// besideTarget writes data to a new file beside the file of w, in its directory, with its permission bits and group when it exists,
// and adds its path to made.
func (s *Session) besideTarget(w *write, suffix string, data []byte, made *[]string) (string, error) {
	path := besideName(w, suffix)
	var keep *owner
	if w.existed {
		keep = &w.owner
	}
	if err := s.fs.create(s.opts.Dir, path, data, keep); err != nil {
		return "", err
	}
	*made = append(*made, path)
	return path, nil
}

// besideName is the path of a new file beside the file of w, in its directory, whose name ends with suffix. It starts with a dot,
// holds the start of the file's own name (namePrefix bytes at most, cut between characters), and a random part.
func besideName(w *write, suffix string) string {
	prefix := filepath.Base(w.target)
	for len(prefix) > namePrefix {
		_, size := utf8.DecodeLastRuneInString(prefix)
		prefix = prefix[:len(prefix)-size]
	}
	return filepath.Join(filepath.Dir(w.target), "."+prefix+"."+rand.Text()+suffix)
}

// putBack undoes done, the files a save has moved onto their names or removed, the last first: a file that existed is put back from
// the copy of its old text, or from where it was moved, and a new file is removed. It returns those it could not undo.
func (s *Session) putBack(done []write) []notBack {
	var out []notBack
	for i := len(done) - 1; i >= 0; i-- {
		w := done[i]
		var err error
		if w.existed {
			err = s.fs.rename(s.opts.Dir, w.backup, w.target)
		} else {
			err = s.fs.remove(s.opts.Dir, w.target)
		}
		if err != nil {
			out = append(out, notBack{write: w, err: err})
		}
	}
	return out
}

// notBack is a file a failed save could not put back, and why.
type notBack struct {
	write
	err error
}

// putBackError is err, the failure of a save at the file replaced after done others, with what is on disk after it.
func putBackError(err error, done int, kept []notBack) error {
	switch {
	case done == 0:
		return fmt.Errorf("%w; no file was replaced", err)
	case len(kept) == 0:
		return fmt.Errorf("%w; the files replaced before it were put back, and every file is as it was", err)
	}
	parts := make([]string, 0, len(kept))
	for _, k := range kept {
		switch {
		case k.remove:
			parts = append(parts, fmt.Sprintf("%s, which the save removed, could not be put back, and its text is in %s (%v)",
				k.name, filepath.Base(k.backup), k.err))
		case k.existed:
			parts = append(parts, fmt.Sprintf("%s could not be put back and holds the new text, and its old text is in %s (%v)",
				k.name, filepath.Base(k.backup), k.err))
		default:
			parts = append(parts, fmt.Sprintf("%s, which is new, could not be removed and holds the new text (%v)", k.name, k.err))
		}
	}
	return fmt.Errorf("%w; %s; every other file is as it was", err, strings.Join(parts, "; "))
}

// errNotRegular is the error of reading a file of the directory that is not a regular file.
var errNotRegular = errors.New("not a regular file")

// fileSystem is what a preview and a save do to the directory. The session's is osFS; a test gives one that fails a step, or records
// the directory after each. Each name is a path, and each call that changes the directory, or reads a file of the kept example events,
// is given the directory dir that name is in, or under: it does what it does in dir alone, and no link on name's path leads it out.
type fileSystem interface {
	lstat(name string) (fs.FileInfo, error)
	// readFile reads the file name, following a link, to one byte past tryout.MaxConfigBytes: errNotRegular when it is not a
	// regular file.
	readFile(name string) ([]byte, error)
	// readUnder reads the file name under dir as readFile does, but follows no link at name itself, and none out of dir.
	readUnder(dir, name string) ([]byte, error)
	// create makes the file name, which must not exist, not even as a link, with data, and syncs it. With keep, it has keep's
	// permission bits and group, as far as the system allows (osFS.create); with none, newFileMode less the umask. On an error it
	// leaves no file.
	create(dir, name string, data []byte, keep *owner) error
	rename(dir, from, to string) error
	remove(dir, name string) error
	// mkdirAll makes the directory name and its parents, mode 0755 less the umask; mkdir makes name alone, with perm less the umask,
	// and fails with fs.ErrExist when it is there.
	mkdirAll(name string) error
	mkdir(dir, name string, perm fs.FileMode) error
	syncDir(name string) error
}

// osFS is the system's file system. Its calls given a directory open it as an os.Root, and act on the name's path from there.
// openFile, when set, opens the files create makes in place of os.Root.OpenFile: a test's view of the mode a file is opened with,
// which nothing can see from outside before create changes it.
type osFS struct {
	openFile func(root *os.Root, name string, flag int, perm fs.FileMode) (*os.File, error)
}

// in opens dir as a root and returns it with name's path from it. The caller closes the root.
func in(dir, name string) (*os.Root, string, error) {
	rel, err := filepath.Rel(dir, name)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	return root, rel, nil
}

func (osFS) lstat(name string) (fs.FileInfo, error) { return os.Lstat(name) }

func (osFS) readFile(name string) ([]byte, error) {
	// O_NONBLOCK: a FIFO of the name opens at once, and is then found not to be a regular file.
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // a file of the directory the person named
	if err != nil {
		return nil, err
	}
	return readRegular(f)
}

func (osFS) readUnder(dir, name string) ([]byte, error) {
	root, rel, err := in(dir, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return readRegular(f)
}

// readRegular reads f, which it closes, to one byte past tryout.MaxConfigBytes: errNotRegular when it is not a regular file.
func readRegular(f *os.File) ([]byte, error) {
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	switch {
	case err != nil:
		return nil, err
	case !fi.Mode().IsRegular():
		return nil, errNotRegular
	}
	return io.ReadAll(io.LimitReader(f, tryout.MaxConfigBytes+1))
}

// create makes the file. With keep, the file is opened with the owner's bits of keep.perm alone, so that from its first moment no
// one but the owner can open it: a chmod after the fact is not enough, since a descriptor opened while the mode was wider keeps its
// access, and reads what is written next. It is then given keep's group, and then keep.perm exactly, before a byte is written. When
// the group cannot be kept (the person is not in it), the file keeps the group it was made with, and no group access: a save never
// widens who can read a file.
func (o osFS) create(dir, name string, data []byte, keep *owner) error {
	root, rel, err := in(dir, name)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	open := (*os.Root).OpenFile
	if o.openFile != nil {
		open = o.openFile
	}
	mode := openMode(keep)
	// O_EXCL refuses any entry of the name, a link that points nowhere among them; O_NOFOLLOW, which O_EXCL leaves nothing to do, says
	// the same should O_EXCL ever be taken away.
	f, err := open(root, rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	if keep != nil {
		err = settle(f, *keep)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(rel)
		return err
	}
	return nil
}

// openMode is the mode create opens a file with: newFileMode for a new file; for one that keeps keep, the owner's bits of keep.perm
// alone.
func openMode(keep *owner) fs.FileMode {
	if keep == nil {
		return newFileMode
	}
	return keep.perm & 0o700
}

// settle gives f, a file just made, keep's group and permission bits: the group first, since a change of group may clear bits that
// the chmod then sets. A group the system refuses (fs.ErrPermission) leaves the file with no group access.
func settle(f *os.File, keep owner) error {
	perm := keep.perm
	if keep.gid >= 0 {
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Gid) != keep.gid {
			switch err := f.Chown(-1, keep.gid); {
			case errors.Is(err, fs.ErrPermission):
				perm &^= 0o070
			case err != nil:
				return err
			}
		}
	}
	return f.Chmod(perm)
}

func (osFS) rename(dir, from, to string) error {
	root, relFrom, err := in(dir, from)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	relTo, err := filepath.Rel(dir, to)
	if err != nil {
		return err
	}
	return root.Rename(relFrom, relTo)
}

func (osFS) remove(dir, name string) error {
	root, rel, err := in(dir, name)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.Remove(rel)
}

func (osFS) mkdirAll(name string) error {
	return os.MkdirAll(name, 0o755) //nolint:gosec // the directory of config files, as a person makes one by hand
}

func (osFS) mkdir(dir, name string, perm fs.FileMode) error {
	root, rel, err := in(dir, name)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.Mkdir(rel, perm)
}

func (osFS) syncDir(name string) error {
	d, err := os.Open(name) //nolint:gosec // the directory the person named
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
