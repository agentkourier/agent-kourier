package hostbinaries

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// repoRoot is the repository, from this package.
var repoRoot = filepath.Join("..", "..", "..")

// The tag the tests run release.yml for, the repository and the token its steps are given.
const (
	releaseTag = "v9.9.9"
	repository = "agentkourier/agent-kourier"
	fakeToken  = "fake-token-not-a-secret"
)

// The issuer and identity a release's signatures carry: GitHub's OIDC tokens, of release.yml at the tag.
const (
	issuer   = "https://token.actions.githubusercontent.com"
	identity = "https://github.com/agentkourier/agent-kourier/.github/workflows/release.yml@refs/tags/" + releaseTag
)

// runners is the runner each host platform's binary is checked on, by the label GitHub documents for a public
// repository's standard hosted runners: an Intel Mac, an Apple silicon Mac, and Linux on x64 and on arm64.
var runners = map[string]string{
	"darwin_amd64": "macos-26-intel",
	"darwin_arm64": "macos-26",
	"linux_amd64":  "ubuntu-26.04",
	"linux_arm64":  "ubuntu-26.04-arm",
}

// archive is the name of the archive of a host platform's binary for releaseTag.
func archive(platform string) string {
	return "agent-kourier_" + releaseTag + "_" + platform + ".tar.gz"
}

// The files a release attaches: the four archives, their checksums and the checksums' signature.
const (
	checksums = "checksums.txt"
	bundle    = "checksums.txt.sigstore.json"
)

// assets returns the names of the files a release attaches.
func assets() []string {
	out := []string{checksums, bundle}
	for _, p := range slices.Sorted(maps.Keys(runners)) {
		out = append(out, archive(p))
	}
	return out
}

type step struct {
	Name  string         `json:"name"`
	Uses  string         `json:"uses"`
	With  map[string]any `json:"with"`
	Env   map[string]any `json:"env"`
	Run   string         `json:"run"`
	Shell string         `json:"shell"`
	If    string         `json:"if"`
}

// needs is a job's needs, which a workflow writes as one job's ID or as a list of them.
type needs []string

// UnmarshalJSON reads a job's ID or a list of them.
func (n *needs) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*n = needs{one}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("needs: %w", err)
	}
	*n = list
	return nil
}

type job struct {
	Needs       needs             `json:"needs"`
	RunsOn      string            `json:"runs-on"`
	Permissions map[string]string `json:"permissions"`
	Env         map[string]any    `json:"env"`
	Strategy    struct {
		FailFast *bool `json:"fail-fast"`
		Matrix   struct {
			Include []map[string]string `json:"include"`
		} `json:"matrix"`
	} `json:"strategy"`
	Steps []step `json:"steps"`
}

type workflow struct {
	Permissions map[string]string `json:"permissions"`
	Env         map[string]any    `json:"env"`
	Jobs        map[string]job    `json:"jobs"`
}

// The workflows these tests read: the release, and the one that tries the host binaries before a tag.
const (
	releaseFile = "release.yml"
	tryFile     = "host-binaries.yml"
)

// readWorkflow returns the workflow file of .github/workflows.
func readWorkflow(t *testing.T, file string) workflow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", file))
	if err != nil {
		t.Fatal(err)
	}
	var wf workflow
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return wf
}

// readRelease returns release.yml.
func readRelease(t *testing.T) workflow { t.Helper(); return readWorkflow(t, releaseFile) }

// closure returns the jobs that the job id needs, directly or through another job.
func closure(wf workflow, id string) []string {
	var out []string
	var walk func(string)
	walk = func(id string) {
		for _, n := range wf.Jobs[id].Needs {
			if !slices.Contains(out, n) {
				out = append(out, n)
				walk(n)
			}
		}
	}
	walk(id)
	return out
}

// TestPermissions: the workflow grants nothing by default and each job states its own. sign alone may trade an OIDC
// token for a signing certificate, and publish and assets alone may write to the repository's Releases.
func TestPermissions(t *testing.T) {
	wf := readRelease(t)
	if wf.Permissions == nil || len(wf.Permissions) != 0 {
		t.Errorf("release.yml's permissions are %v, want {}", wf.Permissions)
	}
	for _, id := range slices.Sorted(maps.Keys(wf.Jobs)) {
		p := wf.Jobs[id].Permissions
		if p == nil {
			t.Errorf("job %s states no permissions", id)
		}
		if got, want := p["id-token"] == "write", id == "sign"; got != want {
			t.Errorf("job %s: id-token: write is %v, want %v: only sign may get a signing certificate", id, got, want)
		}
		if got, want := p["contents"] == "write", id == "publish" || id == "assets"; got != want {
			t.Errorf("job %s: contents: write is %v, want %v: only publish and assets may write the Release", id, got, want)
		}
	}
}

// TestSignRunsNoRepositoryCode: the job that holds id-token: write checks nothing out, uses only the actions that
// install cosign and pass artifacts, and runs nothing from the repository.
func TestSignRunsNoRepositoryCode(t *testing.T) {
	sign := readRelease(t).Jobs["sign"]
	allowed := []string{"sigstore/cosign-installer@", "actions/download-artifact@", "actions/upload-artifact@"}
	for i, s := range sign.Steps {
		if s.Uses != "" && !slices.ContainsFunc(allowed, func(a string) bool { return strings.HasPrefix(s.Uses, a) }) {
			t.Errorf("sign: step %d uses %s, want only %q", i, s.Uses, allowed)
		}
		if strings.Contains(s.Run, "hack/") || strings.Contains(s.Run, "./") {
			t.Errorf("sign: step %d runs a file of the repository:\n%s", i, s.Run)
		}
	}
	if !slices.Contains(sign.Needs, "binaries") {
		t.Errorf("sign needs %q, want binaries among them: it signs their checksums", sign.Needs)
	}
}

// TestJobOrder: no Release is published until the checksums' signature verifies and every binary printed the tag, the
// files are attached only after it is, and the documentation site is rebuilt only once they are.
func TestJobOrder(t *testing.T) {
	wf := readRelease(t)
	for _, tt := range []struct {
		job  string
		want []string
	}{
		{"publish", []string{"verify", "binary-versions"}},
		{"assets", []string{"publish", "verify", "binary-versions"}},
		{"docs", []string{"assets"}},
		{"verify", []string{"sign", "binaries"}},
	} {
		got := closure(wf, tt.job)
		for _, w := range tt.want {
			if !slices.Contains(got, w) {
				t.Errorf("job %s does not wait for %s (it waits for %q)", tt.job, w, got)
			}
		}
	}
}

// TestBinaryVersionsRunOnEachPlatform: in the release and in the workflow that tries it before a tag, each host binary
// is run on a runner of its own platform, by the same labels, and a failing one does not cancel the others' results.
func TestBinaryVersionsRunOnEachPlatform(t *testing.T) {
	for _, file := range []string{releaseFile, tryFile} {
		j := readWorkflow(t, file).Jobs["binary-versions"]
		got := map[string]string{}
		for _, row := range j.Strategy.Matrix.Include {
			if len(row) != 2 {
				t.Errorf("%s: binary-versions: the row %v has keys besides platform and runner", file, row)
			}
			got[row["platform"]] = row["runner"]
		}
		if !maps.Equal(got, runners) {
			t.Errorf("%s: binary-versions runs the platforms on %v, want %v", file, got, runners)
		}
		if j.RunsOn != "${{ matrix.runner }}" {
			t.Errorf("%s: binary-versions runs on %q, want ${{ matrix.runner }}", file, j.RunsOn)
		}
		if j.Strategy.FailFast == nil || *j.Strategy.FailFast {
			t.Errorf("%s: binary-versions: strategy.fail-fast is not false: one failing platform would hide the others' results", file)
		}
	}
}

// TestTryWorkflowCannotRelease: the workflow that tries the host binaries grants nothing by default, and no job of it
// can sign or write to the repository.
func TestTryWorkflowCannotRelease(t *testing.T) {
	wf := readWorkflow(t, tryFile)
	if wf.Permissions == nil || len(wf.Permissions) != 0 {
		t.Errorf("%s's permissions are %v, want {}", tryFile, wf.Permissions)
	}
	if len(wf.Jobs) == 0 {
		t.Fatalf("%s has no jobs", tryFile)
	}
	for _, id := range slices.Sorted(maps.Keys(wf.Jobs)) {
		if p := wf.Jobs[id].Permissions; !maps.Equal(p, map[string]string{"contents": "read"}) {
			t.Errorf("%s: job %s's permissions are %v, want contents: read alone", tryFile, id, p)
		}
	}
}

// The fakes of cosign and gh. Each logs its arguments to FAKE_LOG after its name. cosign writes a bundle where sign-blob
// is told to, and fails when its first argument is FAKE_COSIGN_FAIL. gh answers only the calls of the assets job: each
// asset of the Release, its name, a tab and its state (FAKE_ASSETS, one a line), the checksums.txt attached (FAKE_ATTACHED),
// and an upload of one file that exists, which it adds to FAKE_ASSETS as uploaded; an upload over an asset of the same
// name takes --clobber.
const (
	fakeCosign = `#!/bin/sh
[ "$1" = login ] && cat >/dev/null
printf 'cosign %s\n' "$*" >>"${FAKE_LOG}"
[ "$1" = "${FAKE_COSIGN_FAIL:-}" ] && exit 1
if [ "$1" = sign-blob ]; then
  while [ $# -gt 0 ]; do
    if [ "$1" = --bundle ]; then printf 'fake bundle\n' >"$2"; fi
    shift
  done
fi
exit 0
`
	fakeGH = `#!/bin/sh
printf 'gh %s\n' "$*" >>"${FAKE_LOG}"
case "$*" in
"release view ${WANT_TAG} --repo ${WANT_REPOSITORY} --json assets --jq .assets[] | [.name, .state] | @tsv")
  cat "${FAKE_ASSETS}" ;;
"release download ${WANT_TAG} --repo ${WANT_REPOSITORY} --pattern checksums.txt --output "*)
  for last; do :; done
  cp "${FAKE_ATTACHED}" "${last}" ;;
"release upload ${WANT_TAG} --repo ${WANT_REPOSITORY} "*)
  for last; do :; done
  [ $# -eq 6 ] || { [ $# -eq 7 ] && [ "$6" = --clobber ]; } || { echo "fake gh: upload one file at a time: $*" >&2; exit 1; }
  [ -f "${last}" ] || { echo "fake gh: no file ${last}" >&2; exit 1; }
  name=$(basename "${last}")
  tab=$(printf '\t')
  if grep -q "^${name}${tab}" "${FAKE_ASSETS}"; then
    [ "$6" = --clobber ] || { echo "fake gh: ${name} exists; it takes --clobber" >&2; exit 1; }
    grep -v "^${name}${tab}" "${FAKE_ASSETS}" >"${FAKE_ASSETS}.new" || true
    mv "${FAKE_ASSETS}.new" "${FAKE_ASSETS}"
  fi
  printf '%s\tuploaded\n' "${name}" >>"${FAKE_ASSETS}" ;;
*)
  echo "fake gh: unexpected arguments: $*" >&2
  exit 1 ;;
esac
`
)

// expression is a workflow expression, ${{ ... }}.
var expression = regexp.MustCompile(`\$\{\{\s*(.*?)\s*\}\}`)

// evaluate replaces each expression in value with its value in ctx, and fails on one that ctx lacks.
func evaluate(value any, ctx map[string]string) (string, error) {
	var missing []string
	out := expression.ReplaceAllStringFunc(fmt.Sprint(value), func(e string) string {
		name := expression.FindStringSubmatch(e)[1]
		v, ok := ctx[name]
		if !ok {
			missing = append(missing, name)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("%q: no value for %q", value, missing)
	}
	return out, nil
}

// artifact is the files an artifact holds, by name, and the job that uploaded it.
type artifact struct {
	job   string
	files map[string][]byte
}

// releaseRun runs jobs of release.yml as a runner would, with bash: the steps that run a script, and the artifact
// actions, which it emulates. Other actions (checkout, setup-go, the cosign installer) are skipped: a job that checks
// out runs in the repository, any other in an empty directory, and PATH starts with the fakes.
type releaseRun struct {
	t         *testing.T
	wf        workflow
	fakes     string
	artifacts map[string]artifact
	// extra is added to the environment of every step: standIn, unless a case changes it.
	extra []string
	// guard runs the step named guardStep, which refuses the variables of standIn and is skipped otherwise.
	guard bool
}

// guardStep is the name of the step of a binaries job that refuses the test-only variables of the binaries scripts.
const guardStep = "Refuse the test-only variables of the binaries scripts"

// standIn is the environment that has binaries.sh build the stand-in for the broker's binary, and check-binaries.sh
// expect its package.
var standIn = []string{
	"BINARIES_TEST_PACKAGE=./hack/release/testdata/hostbin",
	"BINARIES_TEST_WANT_PATH=github.com/agentkourier/agent-kourier/hack/release/testdata/hostbin",
}

// newReleaseRun returns a releaseRun of release.yml.
func newReleaseRun(t *testing.T) *releaseRun { t.Helper(); return newRun(t, releaseFile) }

// newRun returns a releaseRun of a workflow file, which builds the stand-in.
func newRun(t *testing.T, file string) *releaseRun {
	t.Helper()
	r := &releaseRun{t: t, wf: readWorkflow(t, file), fakes: t.TempDir(), artifacts: map[string]artifact{},
		extra: standIn}
	for name, content := range map[string]string{"cosign": fakeCosign, "gh": fakeGH} {
		if err := os.WriteFile(filepath.Join(r.fakes, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// clone returns a releaseRun with a copy of r's artifacts, for a case that changes them.
func (r *releaseRun) clone() *releaseRun {
	c := *r
	c.artifacts = map[string]artifact{}
	for name, a := range r.artifacts {
		c.artifacts[name] = artifact{job: a.job, files: maps.Clone(a.files)}
	}
	return &c
}

// jobResult is what a job did: its steps' output, the fakes' log and its error.
type jobResult struct {
	out, log string
	err      error
}

// run runs the job id with the matrix row (nil for a job without one) and the extra environment env (FAKE_* for the
// fakes), and keeps the artifacts it uploads.
func (r *releaseRun) run(id string, row map[string]string, env ...string) jobResult {
	t := r.t
	t.Helper()
	j, ok := r.wf.Jobs[id]
	if !ok {
		return jobResult{err: fmt.Errorf("release.yml has no job %s", id)}
	}
	tmp := t.TempDir()
	runnerTemp := filepath.Join(tmp, "runner")
	workspace := filepath.Join(tmp, "workspace")
	for _, d := range []string{runnerTemp, workspace} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if slices.ContainsFunc(j.Steps, func(s step) bool { return strings.HasPrefix(s.Uses, "actions/checkout@") }) {
		abs, err := filepath.Abs(repoRoot)
		if err != nil {
			t.Fatal(err)
		}
		workspace = abs
	}
	ctx := map[string]string{
		"github.ref_name": releaseTag, "github.repository": repository, "github.sha": strings.Repeat("a", 40),
		"github.actor": "release-bot", "github.token": fakeToken, "secrets.GITHUB_TOKEN": fakeToken,
		"runner.temp": runnerTemp,
	}
	for k, v := range r.wf.Env {
		ctx["env."+k] = fmt.Sprint(v)
	}
	for k, v := range row {
		ctx["matrix."+k] = v
	}
	for k, v := range buildOutputs() {
		ctx["needs.build.outputs."+k] = v
	}
	logFile := filepath.Join(tmp, "fake.log")
	var res jobResult
	for i, s := range j.Steps {
		if s.Name == guardStep && !r.guard {
			continue
		}
		if s.If != "" {
			res.err = fmt.Errorf("%s: step %d has an if, which the test does not evaluate", id, i)
			return res
		}
		var err error
		switch {
		case strings.HasPrefix(s.Uses, "actions/upload-artifact@"):
			err = r.upload(id, s, ctx)
		case strings.HasPrefix(s.Uses, "actions/download-artifact@"):
			err = r.download(id, s, ctx)
		case s.Uses != "":
		default:
			var out string
			out, err = r.script(j, s, ctx, workspace, tmp, runnerTemp, logFile, env)
			res.out += out
		}
		if err != nil {
			res.err = fmt.Errorf("%s: step %d: %w", id, i, err)
			break
		}
	}
	b, _ := os.ReadFile(logFile)
	res.log = string(b)
	return res
}

// script runs a step's script as a runner does, with bash, in workspace. The environment is the workflow's, the job's
// and the step's, their expressions evaluated against ctx, and env.
func (r *releaseRun) script(j job, s step, ctx map[string]string, workspace, tmp, runnerTemp, logFile string, env []string) (string, error) {
	var vars []string
	for _, m := range []map[string]any{r.wf.Env, j.Env, s.Env} {
		for k, v := range m {
			value, err := evaluate(v, ctx)
			if err != nil {
				return "", fmt.Errorf("env %s: %w", k, err)
			}
			vars = append(vars, k+"="+value)
		}
	}
	script := filepath.Join(tmp, "step.sh")
	if err := os.WriteFile(script, []byte(s.Run), 0o644); err != nil {
		return "", err
	}
	// A step without a shell runs as bash -e {0}; one with shell: bash as bash --noprofile --norc -eo pipefail {0}.
	args := []string{"-e", script}
	switch s.Shell {
	case "":
	case "bash":
		args = []string{"--noprofile", "--norc", "-eo", "pipefail", script}
	default:
		return "", fmt.Errorf("shell %q, which the test does not run", s.Shell)
	}
	cmd := exec.CommandContext(r.t.Context(), "bash", args...)
	cmd.Dir = workspace
	cmd.Env = slices.Concat(os.Environ(), vars, r.extra, env, []string{
		"PATH=" + r.fakes + string(os.PathListSeparator) + os.Getenv("PATH"), "RUNNER_TEMP=" + runnerTemp,
		"GITHUB_OUTPUT=" + filepath.Join(tmp, "output"), "GITHUB_STEP_SUMMARY=" + filepath.Join(tmp, "summary"),
		"FAKE_LOG=" + logFile, "WANT_TAG=" + releaseTag, "WANT_REPOSITORY=" + repository,
	})
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%w\n%s", err, out)
	}
	return string(out), nil
}

// upload keeps the files at the step's path as the artifact it names: a directory's files, or one file.
func (r *releaseRun) upload(id string, s step, ctx map[string]string) error {
	name, err := evaluate(s.With["name"], ctx)
	if err != nil {
		return err
	}
	path, err := evaluate(s.With["path"], ctx)
	if err != nil {
		return err
	}
	if fmt.Sprint(s.With["if-no-files-found"]) != "error" {
		return fmt.Errorf("upload of %s: if-no-files-found is %v, want error", name, s.With["if-no-files-found"])
	}
	if _, ok := r.artifacts[name]; ok {
		return fmt.Errorf("the artifact %s is uploaded twice", name)
	}
	files := map[string][]byte{}
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("upload of %s: %w", name, err)
	}
	paths := []string{path}
	if fi.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		paths = nil
		for _, e := range entries {
			if e.IsDir() {
				return fmt.Errorf("upload of %s: %s holds a directory, %s", name, path, e.Name())
			}
			paths = append(paths, filepath.Join(path, e.Name()))
		}
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.Base(p)] = b
	}
	if len(files) == 0 {
		return fmt.Errorf("upload of %s: no files at %s", name, path)
	}
	r.artifacts[name] = artifact{job: id, files: files}
	return nil
}

// download writes the files of the artifact the step names to its path, as an artifact that a job it needs uploaded.
func (r *releaseRun) download(id string, s step, ctx map[string]string) error {
	name, err := evaluate(s.With["name"], ctx)
	if err != nil {
		return err
	}
	path, err := evaluate(s.With["path"], ctx)
	if err != nil {
		return err
	}
	a, ok := r.artifacts[name]
	if !ok {
		return fmt.Errorf("no artifact %s was uploaded", name)
	}
	if !slices.Contains(closure(r.wf, id), a.job) {
		return fmt.Errorf("the artifact %s is %s's, which %s does not wait for", name, a.job, id)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	for f, b := range a.files {
		if err := os.WriteFile(filepath.Join(path, f), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// buildOutputs are outputs of the build job, of the shape it reports, for the steps of sign and verify that sign and
// verify the images.
func buildOutputs() map[string]string {
	digest := func(i int) string { return fmt.Sprintf("@sha256:%064x", i) }
	return map[string]string{
		"image":        "ghcr.io/agentkourier/agent-kourier" + digest(1),
		"prompt-agent": "ghcr.io/agentkourier/agent-kourier-prompt-agent" + digest(2),
		"echo-agent":   "ghcr.io/agentkourier/agent-kourier-echo-agent" + digest(3),
		"addons":       `{"cma":"ghcr.io/agentkourier/agent-kourier-cma` + digest(4) + `"}`,
		"chart":        "ghcr.io/agentkourier/charts/agent-kourier" + digest(5),
	}
}

// logged returns the lines of a fake's log that start with prefix, each split into its arguments.
func logged(log, prefix string) [][]string {
	var out [][]string
	for line := range strings.Lines(log) {
		if strings.HasPrefix(line, prefix) {
			out = append(out, strings.Fields(line))
		}
	}
	return out
}

// flag returns the value after the flag name in args, or "".
func flag(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// tarGz returns a gzipped tar of one file, agent-kourier, executable, holding content.
func tarGz(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "agent-kourier", Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// mustRun runs a job and fails the test if it fails.
func (r *releaseRun) mustRun(id string, row map[string]string, env ...string) jobResult {
	r.t.Helper()
	res := r.run(id, row, env...)
	if res.err != nil {
		r.t.Fatalf("%v", res.err)
	}
	return res
}

// TestReleaseCarriesHostBinaries runs the jobs of the host binaries in order: binaries builds the archives and their
// checksums (with the stand-in for the broker's binary), sign signs the checksums, verify checks the signature and the
// archives, binary-versions runs the host's binary, and assets attaches the files to the Release. Each case after the
// first changes one thing and must stop the job it reaches.
func TestReleaseCarriesHostBinaries(t *testing.T) {
	r := newReleaseRun(t)
	r.mustRun("binaries", nil)
	built := r.artifacts["binaries"]
	var want []string
	for _, p := range slices.Sorted(maps.Keys(runners)) {
		want = append(want, archive(p))
	}
	if got := slices.Sorted(maps.Keys(built.files)); !slices.Equal(got, append(slices.Clone(want), checksums)) {
		t.Fatalf("binaries uploads %q, want the four archives and %s", got, checksums)
	}

	res := r.mustRun("sign", nil)
	blobs := logged(res.log, "cosign sign-blob ")
	if len(blobs) != 1 || flag(blobs[0], "--bundle") != bundle || blobs[0][len(blobs[0])-1] != checksums ||
		!slices.Contains(blobs[0], "--yes") {
		t.Errorf("sign signs %q, want one cosign sign-blob --yes --bundle %s %s", blobs, bundle, checksums)
	}

	res = r.mustRun("verify", nil)
	blobs = logged(res.log, "cosign verify-blob ")
	if len(blobs) != 1 || flag(blobs[0], "--bundle") != bundle || !slices.Contains(blobs[0], checksums) ||
		flag(blobs[0], "--certificate-oidc-issuer") != issuer || flag(blobs[0], "--certificate-identity") != identity {
		t.Errorf("verify runs %q, want one cosign verify-blob of %s with --bundle %s, the issuer %s and the identity %s",
			blobs, checksums, bundle, issuer, identity)
	}
	for _, image := range logged(res.log, "cosign verify ") {
		if flag(image, "--certificate-identity") != identity || flag(image, "--certificate-oidc-issuer") != issuer {
			t.Errorf("verify checks an image with %q, not the identity and issuer of the checksums", image)
		}
	}

	host := runtime.GOOS + "_" + runtime.GOARCH
	row := map[string]string{"platform": host, "runner": runners[host]}
	if _, ok := runners[host]; ok {
		r.mustRun("binary-versions", row)
	}

	attached := filepath.Join(t.TempDir(), "assets")
	if err := os.WriteFile(attached, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.mustRun("assets", nil, "FAKE_ASSETS="+attached)
	var got []string
	for line := range strings.Lines(readFile(t, attached)) {
		got = append(got, strings.TrimSuffix(line, "\tuploaded\n"))
	}
	if !slices.Equal(got, assets()) {
		t.Errorf("assets attaches %q, want %q, the checksums first", got, assets())
	}

	t.Run("binaries refuses a binary of another package than the broker's command", func(t *testing.T) {
		c := r.clone()
		c.extra = standIn[:1]
		delete(c.artifacts, "binaries")
		if res := c.run("binaries", nil); res.err == nil || !strings.Contains(res.err.Error(), "are not the ones to ship") {
			t.Errorf("binaries passes the stand-in, or fails for another reason: %v", res.err)
		}
	})
	t.Run("verify refuses a checksum line that is not a SHA-256", func(t *testing.T) {
		c := r.clone()
		var lines []string
		for line := range strings.Lines(string(c.artifacts["binaries"].files[checksums])) {
			if name, ok := strings.CutPrefix(line[64:], "  "); ok && name == archive("linux_amd64")+"\n" {
				line = strings.Repeat("z", 64) + "  " + name
			}
			lines = append(lines, line)
		}
		c.artifacts["binaries"].files[checksums] = []byte(strings.Join(lines, ""))
		if !strings.Contains(string(c.artifacts["binaries"].files[checksums]), strings.Repeat("z", 64)) {
			t.Fatal("the case changed no line")
		}
		if res := c.run("verify", nil); res.err == nil {
			t.Error("verify passes")
		}
	})

	t.Run("verify refuses an archive the checksums do not match", func(t *testing.T) {
		c := r.clone()
		c.artifacts["binaries"].files[archive("linux_arm64")] = []byte("not the archive")
		if res := c.run("verify", nil); res.err == nil {
			t.Error("verify passes")
		}
	})
	t.Run("verify refuses checksums that leave an archive out", func(t *testing.T) {
		c := r.clone()
		sums := string(c.artifacts["binaries"].files[checksums])
		var kept []string
		for line := range strings.Lines(sums) {
			if !strings.Contains(line, archive("darwin_amd64")) {
				kept = append(kept, line)
			}
		}
		c.artifacts["binaries"].files[checksums] = []byte(strings.Join(kept, ""))
		if res := c.run("verify", nil); res.err == nil {
			t.Error("verify passes")
		}
	})
	t.Run("verify refuses a signature cosign does not verify", func(t *testing.T) {
		if res := r.clone().run("verify", nil, "FAKE_COSIGN_FAIL=verify-blob"); res.err == nil {
			t.Error("verify passes")
		}
	})
	t.Run("sign stops when cosign cannot sign the checksums", func(t *testing.T) {
		c := r.clone()
		delete(c.artifacts, "binaries-signature")
		if res := c.run("sign", nil, "FAKE_COSIGN_FAIL=sign-blob"); res.err == nil {
			t.Error("sign passes")
		}
	})
	for _, tt := range []struct{ name, binary string }{
		{"a binary that prints another version", "#!/bin/sh\necho dev\n"},
		{"a binary that prints more than the tag", "#!/bin/sh\necho '" + releaseTag + " (dev)'\n"},
		{"a binary that fails", "#!/bin/sh\necho " + releaseTag + "\nexit 1\n"},
	} {
		t.Run("binary-versions refuses "+tt.name, func(t *testing.T) {
			c := r.clone()
			for p := range runners {
				c.artifacts["binaries"].files[archive(p)] = tarGz(t, tt.binary)
			}
			if res := c.run("binary-versions", map[string]string{"platform": "linux_amd64", "runner": runners["linux_amd64"]}); res.err == nil {
				t.Error("binary-versions passes")
			}
		})
	}
	t.Run("binary-versions passes a binary that prints the tag", func(t *testing.T) {
		c := r.clone()
		for p := range runners {
			c.artifacts["binaries"].files[archive(p)] = tarGz(t, "#!/bin/sh\n[ \"$1\" = --version ] && echo "+releaseTag+"\n")
		}
		if res := c.run("binary-versions", map[string]string{"platform": "linux_amd64", "runner": runners["linux_amd64"]}); res.err != nil {
			t.Error(res.err)
		}
	})

	sums := string(built.files[checksums])
	for _, tt := range []struct {
		name, assets, checksums string
		ok                      bool
		uploads                 []string
	}{
		{"a run again after some files were attached", uploaded(checksums, archive("darwin_amd64"), "notes.txt"), sums, true,
			slices.DeleteFunc(assets(), func(a string) bool { return a == checksums || a == archive("darwin_amd64") })},
		{"a run again after every file was attached", uploaded(assets()...), sums, true, nil},
		{"a run again after an upload broke off", uploaded(checksums) + archive("darwin_amd64") + "\tstarter\n", sums, true,
			slices.DeleteFunc(assets(), func(a string) bool { return a == checksums })},
		{"a run again after the checksums' upload broke off", checksums + "\topen\n", sums, true, assets()},
		{"a Release with the checksums of other binaries", uploaded(checksums), "0000  other.tar.gz\n", false, nil},
		{"a Release with an archive but no checksums", uploaded(archive("linux_amd64")), "", false, nil},
		{"a Release with an archive uploaded and the checksums not", checksums + "\topen\n" + uploaded(archive("linux_amd64")), sums, false, nil},
		{"a Release with an asset in a state the job does not know", uploaded(checksums) + archive("darwin_arm64") + "\tdeleted\n", sums, false, nil},
		{"a Release with an asset with no state", archive("darwin_arm64") + "\t\n", sums, false, nil},
	} {
		t.Run("assets: "+tt.name, func(t *testing.T) {
			dir := t.TempDir()
			state, attachedSums := filepath.Join(dir, "assets"), filepath.Join(dir, "checksums.txt")
			for f, content := range map[string]string{state: tt.assets, attachedSums: tt.checksums} {
				if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			res := r.clone().run("assets", nil, "FAKE_ASSETS="+state, "FAKE_ATTACHED="+attachedSums)
			if (res.err == nil) != tt.ok {
				t.Fatalf("assets: error %v, want ok %v\n%s", res.err, tt.ok, res.out)
			}
			var uploads []string
			for _, u := range logged(res.log, "gh release upload ") {
				uploads = append(uploads, filepath.Base(u[len(u)-1]))
			}
			if !slices.Equal(uploads, tt.uploads) {
				t.Errorf("assets uploads %q, want %q", uploads, tt.uploads)
			}
		})
	}
}

// uploaded returns the fake gh's lines of assets of the names, each uploaded.
func uploaded(names ...string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString(n + "\tuploaded\n")
	}
	return b.String()
}

// TestTryWorkflowBuildsAndRuns runs the workflow that tries the host binaries: its build of the four archives (with the
// stand-in for the broker's binary) and its check, then the host's leg of binary-versions; and it refuses the
// stand-in when told to expect the broker's command, as a release run does.
func TestTryWorkflowBuildsAndRuns(t *testing.T) {
	r := newRun(t, tryFile)
	r.mustRun("binaries", nil)
	version := fmt.Sprint(r.wf.Env["VERSION"])
	var want []string
	for _, p := range slices.Sorted(maps.Keys(runners)) {
		want = append(want, "agent-kourier_"+version+"_"+p+".tar.gz")
	}
	if got := slices.Sorted(maps.Keys(r.artifacts["binaries"].files)); !slices.Equal(got, append(want, checksums)) {
		t.Errorf("binaries uploads %q, want the four archives of %s and %s", got, version, checksums)
	}
	host := runtime.GOOS + "_" + runtime.GOARCH
	if _, ok := runners[host]; ok {
		r.mustRun("binary-versions", map[string]string{"platform": host, "runner": runners[host]})
	}
	c := r.clone()
	c.extra = standIn[:1]
	delete(c.artifacts, "binaries")
	if res := c.run("binaries", nil); res.err == nil {
		t.Error("binaries passes the stand-in where it expects the broker's command")
	}
}

// TestBinariesRefuseTestVariables: the binaries job of each workflow stops, before it builds anything, when a variable
// that has the scripts build or accept the stand-in is set, and its guard passes when none is.
func TestBinariesRefuseTestVariables(t *testing.T) {
	for _, file := range []string{releaseFile, tryFile} {
		t.Run(file, func(t *testing.T) {
			r := newRun(t, file)
			j := r.wf.Jobs["binaries"]
			i := slices.IndexFunc(j.Steps, func(s step) bool { return s.Name == guardStep })
			if i < 0 {
				t.Fatalf("job binaries has no step %q", guardStep)
			}
			if k := slices.IndexFunc(j.Steps, func(s step) bool { return strings.Contains(s.Run, "binaries.sh") }); k < i {
				t.Errorf("job binaries runs binaries.sh (step %d) before the guard (step %d)", k, i)
			}
			for _, v := range standIn {
				c := r.clone()
				c.guard = true
				c.extra = []string{v}
				res := c.run("binaries", nil)
				if res.err == nil || !strings.Contains(res.err.Error(), "only for the tests of hack/release") {
					t.Errorf("with %s set, binaries does not stop at the guard: %v", v, res.err)
				}
				if strings.Contains(res.out, "==> ") || len(c.artifacts) != 0 {
					t.Errorf("with %s set, binaries built or uploaded something:\n%s", v, res.out)
				}
			}
			c := r.clone()
			c.extra = nil
			c.wf.Jobs = map[string]job{"guard": {Steps: []step{j.Steps[i]}}}
			c.guard = true
			if res := c.run("guard", nil); res.err != nil {
				t.Errorf("the guard fails with no test variable set: %v", res.err)
			}
		})
	}
}

// readFile returns a file's content, or fails the test.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
