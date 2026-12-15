package kindmanifests_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// renovateImageManager is one of renovate.json's regex managers that look images up in the docker datasource: the files it
// reads and the patterns it extracts a pin with.
type renovateImageManager struct {
	files   []*regexp.Regexp
	matches []*regexp.Regexp
}

// renovateImageManagers reads renovate.json's regex managers for images. Renovate writes its patterns as JavaScript regular
// expressions between slashes; the ones there need nothing Go's regexp lacks, and one that does fails the test.
func renovateImageManagers(t *testing.T) []renovateImageManager {
	t.Helper()
	raw, err := os.ReadFile("../../renovate.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		EnabledManagers []string `json:"enabledManagers"`
		CustomManagers  []struct {
			CustomType          string   `json:"customType"`
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
			DatasourceTemplate  string   `json:"datasourceTemplate"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("renovate.json: %v", err)
	}
	if !slices.Contains(cfg.EnabledManagers, "custom.regex") {
		t.Fatalf("renovate.json's enabledManagers %v leave out custom.regex", cfg.EnabledManagers)
	}
	var out []renovateImageManager
	for _, m := range cfg.CustomManagers {
		if m.CustomType != "regex" || m.DatasourceTemplate != "docker" {
			continue
		}
		var rm renovateImageManager
		for _, p := range m.ManagerFilePatterns {
			if len(p) < 2 || !strings.HasPrefix(p, "/") || !strings.HasSuffix(p, "/") {
				t.Fatalf("renovate.json: file pattern %q is not a /regex/ without flags", p)
			}
			rm.files = append(rm.files, regexp.MustCompile(p[1:len(p)-1]))
		}
		for _, s := range m.MatchStrings {
			rm.matches = append(rm.matches, regexp.MustCompile(s))
		}
		out = append(out, rm)
	}
	if len(out) == 0 {
		t.Fatal("renovate.json has no regex manager for the docker datasource")
	}
	return out
}

// extracts reports the image references the managers that read the file at path (relative to the repository root) extract
// from body, each as name[:tag]@digest.
func extracts(managers []renovateImageManager, path, body string) map[string]bool {
	got := map[string]bool{}
	for _, m := range managers {
		if !slices.ContainsFunc(m.files, func(re *regexp.Regexp) bool { return re.MatchString(path) }) {
			continue
		}
		for _, re := range m.matches {
			name, tag, digest := re.SubexpIndex("depName"), re.SubexpIndex("currentValue"), re.SubexpIndex("currentDigest")
			for _, sm := range re.FindAllStringSubmatch(body, -1) {
				ref := sm[name]
				if tag >= 0 && sm[tag] != "" {
					ref += ":" + sm[tag]
				}
				got[ref+"@"+sm[digest]] = true
			}
		}
	}
	return got
}

// TestRenovateTracksEveryKindImagePin: every image hack/kind pins by digest, in a script or in a manifest, is one Renovate
// extracts, so a bump reaches every copy of a pin and not only those in the files it happens to read (ax/probe.yaml's curl
// pin was once left behind that way).
func TestRenovateTracksEveryKindImagePin(t *testing.T) {
	managers := renovateImageManagers(t)
	pin := regexp.MustCompile(`[a-z0-9][a-z0-9./_-]*(?::[A-Za-z0-9][A-Za-z0-9._-]*)?@sha256:[0-9a-f]{64}`)
	pinned := 0
	err := filepath.WalkDir("../../hack/kind", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		body := string(raw)
		refs := pin.FindAllString(body, -1)
		if len(refs) == 0 {
			return nil
		}
		rel := strings.TrimPrefix(filepath.ToSlash(path), "../../")
		got := extracts(managers, rel, body)
		for _, ref := range refs {
			pinned++
			if !got[ref] {
				t.Errorf("%s pins %s, which no regex manager in renovate.json extracts", rel, ref)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pinned == 0 {
		t.Fatal("found no image pinned by digest under hack/kind")
	}
}

// ignoredByRenovate reports whether one of ignorePaths leaves the file at path out, for the two forms renovate.json
// writes: a part of the path, and that part between **/ and /**. A glob of any other form fails the test.
func ignoredByRenovate(t *testing.T, ignorePaths []string, path string) bool {
	t.Helper()
	return slices.ContainsFunc(ignorePaths, func(p string) bool {
		dir, isDir := strings.CutSuffix(strings.TrimPrefix(p, "**/"), "/**")
		if !isDir {
			dir = p
		}
		if strings.ContainsAny(dir, "*?[{!") {
			t.Fatalf("renovate.json: this test cannot read the ignorePaths glob %q", p)
		}
		return strings.Contains(path, p) || isDir && strings.Contains("/"+path, "/"+dir+"/")
	})
}

// TestRenovateReadsEveryPythonLockFile: every requirements*.txt under hack/ and examples/ is one Renovate updates. It
// takes the files that pip-compile's patterns name and ignorePaths leaves in, and reads the uv command in each one's
// header. It skips a file whose command has an option it does not know, or an option's value without an equals sign
// (its lib/modules/manager/pip-compile/common.ts), with no more than a warning on its dashboard.
func TestRenovateReadsEveryPythonLockFile(t *testing.T) {
	raw, err := os.ReadFile("../../renovate.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		IgnorePaths []string `json:"ignorePaths"`
		PipCompile  struct {
			ManagerFilePatterns []string `json:"managerFilePatterns"`
		} `json:"pip-compile"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("renovate.json: %v", err)
	}
	if len(cfg.IgnorePaths) == 0 {
		t.Error("renovate.json sets no ignorePaths, so config:recommended's apply, which leave out examples/")
	}
	header := regexp.MustCompile(`(?m)^# {4}uv pip compile (.*)$`)
	found := 0
	for _, dir := range []string{"hack", "examples"} {
		err := filepath.WalkDir(filepath.Join("../..", dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") { // a virtualenv, or a tool's cache
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasPrefix(d.Name(), "requirements") || filepath.Ext(path) != ".txt" {
				return nil
			}
			found++
			name := strings.TrimPrefix(filepath.ToSlash(path), "../../")
			if ignoredByRenovate(t, cfg.IgnorePaths, name) {
				t.Errorf("%s: renovate.json's ignorePaths %q leave it out", name, cfg.IgnorePaths)
			}
			if !slices.ContainsFunc(cfg.PipCompile.ManagerFilePatterns, func(p string) bool {
				return regexp.MustCompile(strings.Trim(p, "/")).MatchString(name)
			}) {
				t.Errorf("%s: no pattern of renovate.json's pip-compile names it", name)
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			command := header.FindSubmatch(body)
			if command == nil {
				t.Errorf("%s has no uv pip compile command in its header", name)
				return nil
			}
			args := strings.Fields(string(command[1]))
			// Renovate finds the directory to run the command in from the output file's path.
			if !slices.Contains(args, "--output-file="+name) {
				t.Errorf("%s: its header's command has no --output-file=%s", name, name)
			}
			for _, arg := range args {
				option, _, hasValue := strings.Cut(arg, "=")
				switch option { // those of Renovate's options that these files use
				case "--generate-hashes", "--universal":
				case "--python-version", "--output-file":
					if !hasValue {
						t.Errorf("%s: its header's command gives %s no value after an equals sign", name, option)
					}
				default:
					if filepath.Ext(arg) != ".in" {
						t.Errorf("%s: Renovate may not read %q in its header's command; add an option here once common.ts allows it", name, arg)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found == 0 {
		t.Fatal("found no requirements*.txt under hack/ or examples/")
	}
}
