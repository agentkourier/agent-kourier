package web

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// embedded returns each file of the page by its path under assets.
func embedded(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := fs.WalkDir(assetFiles, "assets", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(assetFiles, name)
		out[strings.TrimPrefix(name, "assets/")] = data
		return err
	})
	if err != nil || len(out) == 0 {
		t.Fatalf("the page's files: %v", err)
	}
	return out
}

// Every file of the page is served at its path, whole, with its type; "/" is index.html.
func TestEveryAssetIsServed(t *testing.T) {
	h := newHandler(t, &fakeSession{})
	files := embedded(t)
	files[""] = files["index.html"]
	for name, data := range files {
		w := serve(h, request(http.MethodGet, "/"+name, nil))
		want, ok := assetType(name)
		if name == "" {
			want, ok = assetType("index.html")
		}
		if !ok || w.Code != http.StatusOK || w.Body.String() != string(data) || w.Header().Get("Content-Type") != want {
			t.Errorf("/%s: %d %s, want 200 %s and the file", name, w.Code, w.Header().Get("Content-Type"), want)
		}
	}
	for name, want := range map[string]string{"/": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8"} {
		if got := serve(h, request(http.MethodGet, name, nil)).Header().Get("Content-Type"); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

// Only the files of the page are served: no directory is listed, no path leads out of them, and nothing is found by another spelling.
func TestNothingElseIsServed(t *testing.T) {
	h := newHandler(t, &fakeSession{})
	for _, path := range []string{
		"/assets/index.html", "/assets/", "/assets", "/index.html/", "/app.js/", "//app.js", "/./app.js", "/../app.js",
		"/../handler.go", "/../../../go.mod", "/..%2fhandler.go", "/%2e%2e/handler.go", "/APP.JS", "/app.js%00", "/handler.go",
		"/assets.go", "/.", "/..", "/api", "/API/state", "/app.js?x=1#y",
	} {
		r := request(http.MethodGet, "/", nil)
		r.URL.Path, r.URL.RawPath = path, ""
		if w := serve(h, r); w.Code != http.StatusNotFound || w.Body.String() != textNotFound {
			t.Errorf("%s: %d %q, want 404", path, w.Code, w.Body.String())
		}
	}
}

// The page's files hold no inline script or style, which the content policy would block, set no markup from a string, and load
// nothing from another host.
func TestAssetsAreSafe(t *testing.T) {
	inlineScript := regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>\s*[^<\s]`)
	scriptTag := regexp.MustCompile(`(?i)<script\b[^>]*>`)
	handlerAttr := regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	urlAttr := regexp.MustCompile(`(?i)\s(?:src|href|action|srcset|poster|data)\s*=\s*["']?([^"'\s>]*)`)
	unsafeJS := regexp.MustCompile(`\.innerHTML\b|\.outerHTML\b|insertAdjacentHTML|document\.write|\beval\s*\(|new\s+Function\b|setTimeout\s*\(\s*['"]|setInterval\s*\(\s*['"]|\.srcdoc\b|createContextualFragment`)
	for name, data := range embedded(t) {
		text := string(data)
		if strings.Contains(text, "://") {
			t.Errorf("%s names another host (://)", name)
		}
		switch {
		case strings.HasSuffix(name, ".html"):
			if inlineScript.MatchString(text) {
				t.Errorf("%s has an inline script", name)
			}
			for _, tag := range scriptTag.FindAllString(text, -1) {
				if !strings.Contains(tag, " src=") {
					t.Errorf("%s: %s has no src", name, tag)
				}
			}
			if strings.Contains(strings.ToLower(text), "<style") || regexp.MustCompile(`(?i)\sstyle\s*=`).MatchString(text) {
				t.Errorf("%s has an inline style", name)
			}
			if handlerAttr.MatchString(text) {
				t.Errorf("%s has an inline event handler", name)
			}
			for _, m := range urlAttr.FindAllStringSubmatch(text, -1) {
				if u := m[1]; !strings.HasPrefix(u, "/") || strings.HasPrefix(u, "//") {
					t.Errorf("%s refers to %q, which is not a path of its own server", name, u)
				}
			}
		case strings.HasSuffix(name, ".js"):
			if unsafeJS.MatchString(text) {
				t.Errorf("%s sets markup from a string, or runs a string as code: %q", name, unsafeJS.FindString(text))
			}
		}
	}
}

// loadAssets refuses a file it has no type for, and a page with no index.html.
func TestLoadAssetsRefuses(t *testing.T) {
	for name, files := range map[string]fstest.MapFS{
		"a file of no type": {"assets/index.html": {Data: []byte("x")}, "assets/notes.txt": {Data: []byte("x")}},
		"no index.html":     {"assets/app.js": {Data: []byte("x")}},
	} {
		if _, err := loadAssets(files); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
