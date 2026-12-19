package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/agentkourier/agent-kourier/internal/authoring"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	chatwebhook "github.com/agentkourier/agent-kourier/internal/chat/webhook"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
	"github.com/agentkourier/agent-kourier/internal/samples"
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

// The ways a file of the page refers to another.
var (
	// htmlRef is an attribute of HTML that loads or links to a URL.
	htmlRef = regexp.MustCompile(`(?i)\s(?:src|href|action|srcset|poster|data|formaction|background)\s*=\s*["']?([^"'\s>]*)`)
	// cssRef is a url() or an @import of CSS.
	cssRef = regexp.MustCompile(`(?i)url\(\s*["']?([^"')\s]*)["']?\s*\)|@import\s+["']([^"']*)["']`)
	// jsImport is a module's static import or export ... from, by the module specifier it names.
	jsImport = regexp.MustCompile(`(?m)^\s*(?:import|export)\s+(?:[\w*{}\s,$]+\s+from\s+)?["']([^"']*)["']`)
)

// references returns what the file name of the page, holding data, refers to: each as it is written and as the path under assets it
// names, which is "" when it names none (another host, a bare module name, a query or a fragment). A link to a fragment of the page
// itself ("#content") is no reference to a file and is left out.
func references(name string, data []byte) [][2]string {
	var refs []string
	switch path.Ext(name) {
	case ".html":
		for _, m := range htmlRef.FindAllStringSubmatch(string(data), -1) {
			if !strings.HasPrefix(m[1], "#") {
				refs = append(refs, m[1])
			}
		}
	case ".css":
		for _, m := range cssRef.FindAllStringSubmatch(string(data), -1) {
			refs = append(refs, m[1]+m[2])
		}
	case ".js":
		for _, m := range jsImport.FindAllStringSubmatch(string(data), -1) {
			refs = append(refs, m[1])
		}
	}
	out := make([][2]string, 0, len(refs))
	for _, ref := range refs {
		target := ""
		switch {
		case strings.ContainsAny(ref, "?#\\") || strings.Contains(ref, "//") || ref == "":
		case strings.HasPrefix(ref, "/"):
			target = path.Clean(ref)[1:]
		case strings.HasPrefix(ref, "./"), strings.HasPrefix(ref, "../"):
			target = path.Join(path.Dir(name), ref)
		}
		if strings.HasPrefix(target, "../") {
			target = ""
		}
		out = append(out, [2]string{ref, target})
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
	for name, want := range map[string]string{
		"/": "text/html; charset=utf-8", "/js/main.js": "text/javascript; charset=utf-8", "/app.css": "text/css; charset=utf-8",
		"/agent-kourier-mark.svg": "image/svg+xml", "/fonts/inter-latin-400-normal.woff2": "font/woff2",
		"/fonts/OFL.txt": "text/plain; charset=utf-8",
	} {
		if got := serve(h, request(http.MethodGet, name, nil)).Header().Get("Content-Type"); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

// Every file a file of the page refers to (a src or href of index.html, a url() of the style sheet, an import of a module) is a file
// of the page's own server, embedded and served with its type; and every file of the page is reached from index.html that way, so
// that none lies in the binary unused.
func TestEveryReferenceIsAFileOfThePage(t *testing.T) {
	h := newHandler(t, &fakeSession{})
	files := embedded(t)
	reached := map[string]bool{"index.html": true}
	queue := []string{"index.html"}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		for _, ref := range references(name, files[name]) {
			target := ref[1]
			if _, ok := files[target]; !ok {
				t.Errorf("%s refers to %q, which is not a file of the page", name, ref[0])
				continue
			}
			want, _ := assetType(target)
			if w := serve(h, request(http.MethodGet, "/"+target, nil)); w.Code != http.StatusOK || w.Header().Get("Content-Type") != want {
				t.Errorf("%s refers to %q: served %d %s, want 200 %s", name, ref[0], w.Code, w.Header().Get("Content-Type"), want)
			}
			if !reached[target] {
				reached[target] = true
				queue = append(queue, target)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !reached[name] {
			t.Errorf("%s is a file of the page that nothing refers to", name)
		}
	}
}

// The references are read as the browser reads them: a path of the page's own server, or nothing.
func TestReferences(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       [][2]string
	}{
		{"index.html", `<link href="/app.css"><script type="module" src="/js/main.js"></script><a href="#content">`,
			[][2]string{{"/app.css", "app.css"}, {"/js/main.js", "js/main.js"}}},
		{"index.html", `<img src="https://example.com/x.svg"><img src=//example.com/x.svg><a href="/a?b">`,
			[][2]string{{"https://example.com/x.svg", ""}, {"//example.com/x.svg", ""}, {"/a?b", ""}}},
		{"app.css", `a{background:url("/fonts/a.woff2")} b{background:url(data:image/png;base64,AA)} @import "x.css";`,
			[][2]string{{"/fonts/a.woff2", "fonts/a.woff2"}, {"data:image/png;base64,AA", ""}, {"x.css", ""}}},
		{"js/main.js", "import * as api from './api.js';\nimport { el } from \"../dom.js\";\nexport { x } from 'lib';\nimport './side.js';",
			[][2]string{{"./api.js", "js/api.js"}, {"../dom.js", "dom.js"}, {"lib", ""}, {"./side.js", "js/side.js"}}},
		{"js/main.js", "import x from '../../outside.js';", [][2]string{{"../../outside.js", ""}}},
	} {
		if got := references(tc.name, []byte(tc.data)); !slices.Equal(got, tc.want) {
			t.Errorf("references(%s, %q) = %q, want %q", tc.name, tc.data, got, tc.want)
		}
	}
}

// Only the files of the page are served: no directory is listed, no path leads out of them, and nothing is found by another spelling.
func TestNothingElseIsServed(t *testing.T) {
	h := newHandler(t, &fakeSession{})
	for _, path := range []string{
		"/assets/index.html", "/assets/", "/assets", "/index.html/", "/js/main.js/", "//js/main.js", "/./js/main.js",
		"/js/../js/main.js", "/../js/main.js", "/../handler.go", "/../../../go.mod", "/..%2fhandler.go", "/%2e%2e/handler.go",
		"/JS/MAIN.JS", "/js/main.js%00", "/handler.go", "/assets.go", "/.", "/..", "/api", "/API/state", "/js/main.js?x=1#y",
		"/js", "/js/", "/fonts", "/fonts/", "/app.js",
	} {
		r := request(http.MethodGet, "/", nil)
		r.URL.Path, r.URL.RawPath = path, ""
		if w := serve(h, r); w.Code != http.StatusNotFound || w.Body.String() != textNotFound {
			t.Errorf("%s: %d %q, want 404", path, w.Code, w.Body.String())
		}
	}
}

// The licence texts of the page's third-party files, which name their authors' sites: the only files of the page that may name
// another host.
var licenceTexts = []string{"fonts/OFL.txt"}

// svgNamespace is the namespace of SVG, which an SVG file and a script that draws SVG name: a name, never fetched.
const svgNamespace = "http://www.w3.org/2000/svg"

// The page's files load nothing from another host, and hold no data: or blob: URL; only the licence texts name another host.
func TestAssetsNameNoOtherHost(t *testing.T) {
	dataURL := regexp.MustCompile(`(?i)(?:url\(\s*["']?|["'\x60])(?:data|blob|javascript|filesystem):`)
	for name, data := range embedded(t) {
		text := strings.ReplaceAll(string(data), svgNamespace, "")
		if slices.Contains(licenceTexts, name) {
			continue
		}
		if strings.Contains(text, "://") {
			t.Errorf("%s names another host (://)", name)
		}
		if dataURL.MatchString(text) {
			t.Errorf("%s holds a URL of no host: %q", name, dataURL.FindString(text))
		}
	}
}

// unsafeScript is what no script of the page holds: markup or style set from a string, a string run as code, a module loaded by a
// computed name, a URL made for local data.
var unsafeScript = regexp.MustCompile(`\binnerHTML\b|\bouterHTML\b|insertAdjacentHTML|document\.write|\beval\s*\(|new\s+Function\b|` +
	`\bFunction\s*\(|setTimeout\s*\(\s*['"\x60]|setInterval\s*\(\s*['"\x60]|\.srcdoc\b|createContextualFragment|DOMParser|` +
	`\.cssText\b|\.style\s*=[^=]|setAttribute(?:NS)?\s*\([^)]*['"]style['"]|\bimport\s*\(|document\.domain|createObjectURL|` +
	`importScripts|\.setHTML\b|parseHTMLUnsafe|setHTMLUnsafe`)

// otherChannel is a way to talk to a server, which only the api module takes, and only fetch.
var otherChannel = regexp.MustCompile(`\bfetch\s*\(|XMLHttpRequest|WebSocket|EventSource|sendBeacon|\.submit\s*\(\s*\)|window\.open\s*\(`)

// The page's files hold no inline script or style, which the content policy would block, set no markup from a string, run no string
// as code, and talk to the server through the api module alone.
func TestAssetsAreSafe(t *testing.T) {
	inlineScript := regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>\s*[^<\s]`)
	inlineStyle := regexp.MustCompile(`(?i)<style\b|\sstyle\s*=`)
	handlerAttr := regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	for name, data := range embedded(t) {
		text := string(data)
		switch path.Ext(name) {
		case ".html":
			if inlineScript.MatchString(text) {
				t.Errorf("%s has an inline script", name)
			}
			if inlineStyle.MatchString(text) {
				t.Errorf("%s has an inline style", name)
			}
			if handlerAttr.MatchString(text) {
				t.Errorf("%s has an inline event handler", name)
			}
			if m := unsafeScript.FindString(text); m != "" {
				t.Errorf("%s holds %q", name, m)
			}
		case ".js":
			if m := unsafeScript.FindString(text); m != "" {
				t.Errorf("%s sets markup or style from a string, or runs a string as code: %q", name, m)
			}
			if m := otherChannel.FindString(text); m != "" && (name != "js/api.js" || !strings.HasPrefix(m, "fetch")) {
				t.Errorf("%s talks to a server other than through js/api.js with fetch: %q", name, m)
			}
		}
	}
}

// The patterns of TestAssetsAreSafe catch what they are for, and leave alone what the page does.
func TestUnsafeScriptPatterns(t *testing.T) {
	for _, s := range []string{
		"node.innerHTML = x", "n.outerHTML=x", "el('div', { innerHTML: x })", "n.insertAdjacentHTML('beforeend', x)", "document.write(x)", "eval(x)",
		"new Function('x')", "setTimeout('x()', 1)", "new DOMParser()", "n.style.cssText = x", "n.style = x",
		"n.setAttribute('style', x)", `n.setAttribute("style", x)`, "import('./x.js')", "URL.createObjectURL(b)", "n.setHTML(x)",
	} {
		if !unsafeScript.MatchString(s) {
			t.Errorf("unsafeScript does not catch %s", s)
		}
	}
	for _, s := range []string{
		"n.style.transform = x", "n.textContent = x", "n.setAttribute('aria-label', x)", "a === b", "import * as api from './api.js';",
	} {
		if unsafeScript.MatchString(s) {
			t.Errorf("unsafeScript catches %s, which is safe", s)
		}
	}
	for _, s := range []string{"window.fetch(p)", "new XMLHttpRequest()", "new WebSocket(u)", "navigator.sendBeacon(u)", "form.submit()"} {
		if !otherChannel.MatchString(s) {
			t.Errorf("otherChannel does not catch %s", s)
		}
	}
}

// index.html loads one script, the entry module, from the page's own server, and its style sheet the same way.
func TestIndexLoadsItsModule(t *testing.T) {
	html := string(embedded(t)["index.html"])
	scripts := regexp.MustCompile(`(?i)<script\b[^>]*>`).FindAllString(html, -1)
	if len(scripts) != 1 || scripts[0] != `<script type="module" src="/js/main.js">` {
		t.Errorf("index.html's scripts are %q, want the one module /js/main.js", scripts)
	}
	if !strings.Contains(html, `<link rel="stylesheet" href="/app.css">`) {
		t.Error("index.html does not load /app.css")
	}
}

// repoFile reads a file of the repository by its path from the root.
func repoFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The marks of the page are copies of the site's (an embed cannot reach docs/), and equal them byte for byte.
func TestMarksAreTheSites(t *testing.T) {
	files := embedded(t)
	for _, name := range []string{"agent-kourier-mark.svg", "agent-kourier-mark-dark.svg"} {
		if !bytes.Equal(files[name], repoFile(t, "docs/assets/brand/"+name)) {
			t.Errorf("assets/%s differs from docs/assets/brand/%s: copy it again", name, name)
		}
	}
}

// The page's third-party files are those THIRD_PARTY_NOTICES.md lists: each font file with its size and SHA-256, which a swapped file
// fails, the fonts' licence text, and each icon the icons module draws.
func TestThirdPartyNotices(t *testing.T) {
	notices := string(repoFile(t, "THIRD_PARTY_NOTICES.md"))
	const dir = "internal/authoring/web/assets/"
	files := embedded(t)

	row := regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(dir) + "(fonts/[^`]+\\.woff2)` \\|.*\\| ([0-9]+) \\| `([0-9a-f]{64})` \\|$")
	listed := map[string]bool{}
	for _, m := range row.FindAllStringSubmatch(notices, -1) {
		name := m[1]
		listed[name] = true
		data, ok := files[name]
		if !ok {
			t.Errorf("THIRD_PARTY_NOTICES.md lists %s, which the page does not have", name)
			continue
		}
		sum := sha256.Sum256(data)
		if size, _ := strconv.Atoi(m[2]); size != len(data) || m[3] != hex.EncodeToString(sum[:]) {
			t.Errorf("%s is %d bytes, SHA-256 %x; THIRD_PARTY_NOTICES.md says %s bytes, %s", name, len(data), sum, m[2], m[3])
		}
	}
	for name := range files {
		switch {
		case strings.HasSuffix(name, ".woff2") && !listed[name]:
			t.Errorf("%s is not in the table of THIRD_PARTY_NOTICES.md", name)
		case strings.HasPrefix(name, "fonts/") && !strings.Contains(notices, "`"+dir+name+"`"):
			t.Errorf("THIRD_PARTY_NOTICES.md does not name %s", dir+name)
		}
	}

	const iconLicence = "Pictogrammers Free License"
	if !strings.Contains(notices, iconLicence) || !strings.Contains(string(files["index.html"]), iconLicence) {
		t.Errorf("THIRD_PARTY_NOTICES.md and the page's footer do not both name the icons' licence, the %s", iconLicence)
	}
	icons := regexp.MustCompile(`(?m)^  '([a-z0-9-]+)': '`).FindAllStringSubmatch(string(files["js/icons.js"]), -1)
	section := regexp.MustCompile("(?s)Icons in `" + regexp.QuoteMeta(dir) + "js/icons.js`[^\n]*\n(.*?)(?:\n\n|\n*\\z)").FindStringSubmatch(notices)
	if len(icons) == 0 || section == nil {
		t.Fatalf("no icons in js/icons.js (%d), or no list of them in THIRD_PARTY_NOTICES.md", len(icons))
	}
	var drawn []string
	for _, m := range icons {
		drawn = append(drawn, m[1])
		if !strings.Contains(string(files["js/icons.js"]), "// "+m[1]+"\n  '"+m[1]+"'") {
			t.Errorf("js/icons.js: the icon %s has no comment that names it", m[1])
		}
	}
	names := strings.Fields(strings.NewReplacer("`", " ", ",", " ", ".", " ").Replace(section[1]))
	if !slices.Equal(slices.Sorted(slices.Values(drawn)), slices.Sorted(slices.Values(names))) {
		t.Errorf("js/icons.js draws %q; THIRD_PARTY_NOTICES.md lists %q", drawn, names)
	}
}

// loadAssets refuses a file it has no type for, and a page with no index.html.
func TestLoadAssetsRefuses(t *testing.T) {
	for name, files := range map[string]fstest.MapFS{
		"a file of no type": {"assets/index.html": {Data: []byte("x")}, "assets/notes.md": {Data: []byte("x")}},
		"no index.html":     {"assets/js/main.js": {Data: []byte("x")}},
	} {
		if _, err := loadAssets(files); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// A name, a path or a value on the page breaks inside a word only where the style sheet says a long one may: overflow-wrap anywhere
// shrinks the width a column or a flex item gives its text, and so breaks short names, which break-word does not.
func TestStyleBreaksNoNameInsideAWord(t *testing.T) {
	allowed := map[string]bool{".block": true, ".fields .field-value, .fields .field-value code": true}
	rule := regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)
	found := 0
	for _, m := range rule.FindAllStringSubmatch(string(embedded(t)["app.css"]), -1) {
		if !strings.Contains(m[2], "overflow-wrap: anywhere") {
			continue
		}
		found++
		selector := strings.Join(strings.Fields(regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(m[1], "")), " ")
		if !allowed[selector] {
			t.Errorf("app.css: %q breaks its text anywhere; give it break-word, and wbr where it may wrap", selector)
		}
	}
	if found == 0 {
		t.Error("app.css: found no rule with overflow-wrap: anywhere; the test reads the sheet wrongly")
	}
}

// goFiles parses the Go files of names, paths from the repository's root: a directory stands for its .go files that are not tests.
func goFiles(t *testing.T, names ...string) []*ast.File {
	t.Helper()
	var out []*ast.File
	for _, name := range names {
		paths := []string{name}
		if !strings.HasSuffix(name, ".go") {
			entries, err := os.ReadDir(filepath.Join("..", "..", "..", filepath.FromSlash(name)))
			if err != nil {
				t.Fatal(err)
			}
			paths = nil
			for _, e := range entries {
				if n := e.Name(); strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
					paths = append(paths, name+"/"+n)
				}
			}
		}
		for _, p := range paths {
			file, err := parser.ParseFile(token.NewFileSet(), p, repoFile(t, p), parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, file)
		}
	}
	return out
}

// stringConsts are the string constants of files whose names start with prefix, by name: read from the source, since the webhook
// platform's reasons and try's character sets are not exported.
func stringConsts(t *testing.T, files []*ast.File, prefix string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				v := spec.(*ast.ValueSpec)
				for i, n := range v.Names {
					if i >= len(v.Values) || !strings.HasPrefix(n.Name, prefix) {
						continue
					}
					if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						text, err := strconv.Unquote(lit.Value)
						if err != nil {
							t.Fatal(err)
						}
						out[n.Name] = text
					}
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("no string constant %s* in the files", prefix)
	}
	return out
}

// mapKeys are the string keys of the map literals in the function fn of files.
func mapKeys(t *testing.T, files []*ast.File, fn string) []string {
	t.Helper()
	var out []string
	for _, file := range files {
		for _, decl := range file.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if !ok || f.Name.Name != fn {
				continue
			}
			ast.Inspect(f.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if _, isMap := lit.Type.(*ast.MapType); !isMap {
					return true
				}
				for _, e := range lit.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.BasicLit); ok && key.Kind == token.STRING {
							text, err := strconv.Unquote(key.Value)
							if err != nil {
								t.Fatal(err)
							}
							out = append(out, text)
						}
					}
				}
				return true
			})
		}
	}
	if len(out) == 0 {
		t.Fatalf("no map literal with string keys in %s", fn)
	}
	return out
}

// The report module words every code of a try/v1 report that try's text report words: the reasons of an ignored message, where an
// expect came from, the decode reasons of the webhook platform and the problems of an id value; and it names the characters try
// names. A new code in Go fails this test until the page words it, or until rawCodes says why it is shown as it is.
func TestReportWordsEveryCode(t *testing.T) {
	report := string(embedded(t)["js/report.js"])
	// rawCodes are the decode reasons the page shows as the code, as try does ("malformed (schema)"), or never sees: try's decode
	// checks no signature and reads its body from a file.
	rawCodes := map[string]string{
		"none":          "the reason of an outcome that has no other; a decode report leaves its reason empty",
		"unsigned":      "a signature reason: try checks no signature",
		"bad_signature": "a signature reason: try checks no signature",
		"stale":         "a signature reason: try checks no signature",
		"unreadable":    "a body that could not be read: try reads a file",
		"schema":        "shown as the code after the outcome, as try shows it",
		"depth":         "shown as the code after the outcome, as try shows it",
		"duplicate_key": "shown as the code after the outcome, as try shows it",
	}
	codes := map[string]string{
		"tryout.ReasonThreadReply":     tryout.ReasonThreadReply,
		"tryout.ReasonDropped":         tryout.ReasonDropped,
		"tryout.ExpectFromSample":      tryout.ExpectFromSample,
		"tryout.ExpectFromCase":        tryout.ExpectFromCase,
		"tryout.ExpectFromFlag":        tryout.ExpectFromFlag,
		"chatwebhook.ProblemTooLong":   chatwebhook.ProblemTooLong,
		"chatwebhook.ProblemCharacter": chatwebhook.ProblemCharacter,
	}
	for name, v := range stringConsts(t, goFiles(t, "internal/chat/webhook"), "reason") {
		codes["webhook."+name] = v
	}
	try := goFiles(t, "cmd/agent-kourier/try_report.go")
	for _, reason := range mapKeys(t, try, "refusedText") {
		codes["the refusal reason "+reason] = reason
	}
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(codes)) {
		v := codes[name]
		seen[v] = true
		if _, ok := rawCodes[v]; ok {
			continue
		}
		if !strings.Contains(report, "'"+v+"'") && !regexp.MustCompile(`(?m)^\s*`+regexp.QuoteMeta(v)+`: `).MatchString(report) {
			t.Errorf("js/report.js does not word %s (%q)", name, v)
		}
	}
	for code := range rawCodes {
		if !seen[code] {
			t.Errorf("rawCodes names %q, which is no code of the report any more", code)
		}
	}
	var extras []string
	for name, v := range stringConsts(t, try, "") {
		if !strings.HasSuffix(name, "Extra") {
			continue
		}
		extras = append(extras, name)
		if !strings.Contains(report, "const "+name+" = '"+v+"';") {
			t.Errorf("js/report.js does not name try's %s, %q", name, v)
		}
	}
	if want := []string{"idExtra", "linkExtra", "nameExtra"}; !slices.Equal(slices.Sorted(slices.Values(extras)), want) {
		t.Errorf("try's character sets are %q, and js/report.js names %q", slices.Sorted(slices.Values(extras)), want)
	}
}

// The scripts show and hide parts of the page with the hidden attribute (the own-event form, its error and headers, the alert), and
// an author rule that gives a class a display beats the browser's own rule for hidden: the style sheet keeps hidden parts hidden.
func TestStyleKeepsHiddenHidden(t *testing.T) {
	rule := regexp.MustCompile(`(?m)^\[hidden\]\s*\{\s*display:\s*none\s*!important;\s*\}`)
	if !rule.Match(embedded(t)["app.css"]) {
		t.Error("app.css has no rule [hidden] { display: none !important; }: a part the scripts hide would show")
	}
}

// jsonNames are the JSON names of the fields of a struct of type t, as its tags give them.
func jsonNames(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}

// The form sends edits the handler takes: every operation it names is one of the handler's ops, the edit it builds has only the
// fields of an editRequest, the page sends it as the change's edit, and the reasons it tells a refusal by are the handler's.
func TestFormSendsEditsTheHandlerTakes(t *testing.T) {
	files := embedded(t)
	form := string(files["js/form.js"])

	// Every op the form, and the form of a connection's fields, writes or compares is a string literal, in either quote, except
	// editBody's copy of the edit's own op.
	for _, name := range []string{"js/form.js", "js/connform.js"} {
		named := 0
		for _, m := range regexp.MustCompile(`\bop\s*(?::|===|!==|==|!=)\s*([^\s,;)}]+)`).FindAllStringSubmatch(string(files[name]), -1) {
			lit := regexp.MustCompile(`^(['"])([A-Za-z]+)(['"])$`).FindStringSubmatch(m[1])
			switch {
			case lit != nil && lit[1] == lit[3]:
				named++
				if _, ok := ops[lit[2]]; !ok {
					t.Errorf("%s sends the operation %q, which the handler does not take (ops)", name, lit[2])
				}
			case m[1] != "e.op":
				t.Errorf("%s names an operation the test cannot read: %q", name, m[0])
			}
		}
		if named == 0 {
			t.Fatalf("%s names no operation: the test reads it wrongly", name)
		}
	}

	body := regexp.MustCompile(`(?s)\nfunction editBody\([^)]*\) \{\n(.*?)\n\}\n`).FindStringSubmatch(form)
	if body == nil {
		t.Fatal("js/form.js has no function editBody")
	}
	sent := map[string]bool{}
	if lit := regexp.MustCompile(`const body = \{ ([^}]*) \};`).FindStringSubmatch(body[1]); lit != nil {
		for _, field := range strings.Split(lit[1], ",") {
			name, _, _ := strings.Cut(field, ":")
			sent[strings.TrimSpace(name)] = true
		}
	}
	for _, m := range regexp.MustCompile(`\bbody\.(\w+) =`).FindAllStringSubmatch(body[1], -1) {
		sent[m[1]] = true
	}
	want := jsonNames(reflect.TypeFor[editRequest]())
	if got := slices.Sorted(maps.Keys(sent)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("js/form.js editBody sends the fields %q; an editRequest has %q", got, want)
	}

	edit, ok := reflect.TypeFor[changeBody]().FieldByName("Edit")
	if name, _, _ := strings.Cut(edit.Tag.Get("json"), ","); !ok || !strings.Contains(string(files["js/main.js"]), "change: { "+name+": ") {
		t.Errorf("js/main.js does not send the form's edit as the change's %q", name)
	}

	for _, reason := range []string{reasonNotLocal, reasonBadEdit} {
		if !regexp.MustCompile(`(?m)^const reason\w+ = '` + regexp.QuoteMeta(reason) + `';$`).MatchString(form) {
			t.Errorf("js/form.js does not tell the refusal reason %q", reason)
		}
	}
}

// Every icon a script draws by name is one the icons module has: icon() throws on any other, which would stop the page drawing.
func TestScriptsDrawOnlyIconsTheyHave(t *testing.T) {
	files := embedded(t)
	have := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  '([a-z0-9-]+)': '`).FindAllStringSubmatch(string(files["js/icons.js"]), -1) {
		have[m[1]] = true
	}
	// The first argument of each call, up to the comma or bracket that ends it, and every quoted name in it: a call may choose its
	// icon with a condition.
	call := regexp.MustCompile(`\bicon\(([^,()]*)`)
	quoted := regexp.MustCompile(`'([^']*)'|"([^"]*)"`)
	found := 0
	for name, data := range files {
		if path.Ext(name) != ".js" {
			continue
		}
		for _, c := range call.FindAllStringSubmatch(string(data), -1) {
			for _, m := range quoted.FindAllStringSubmatch(c[1], -1) {
				found++
				if icon := m[1] + m[2]; !have[icon] {
					t.Errorf("%s draws the icon %q, which js/icons.js does not have", name, icon)
				}
			}
		}
	}
	if found == 0 || len(have) == 0 {
		t.Fatalf("found %d icons drawn and %d in js/icons.js: the test reads the scripts wrongly", found, len(have))
	}
}

// The form cuts a server's sentence it shows at the bound the limits page states.
func TestFormSentenceCapIsOnTheLimitsPage(t *testing.T) {
	m := regexp.MustCompile(`(?m)^const sentenceCap = ([0-9]+);$`).FindStringSubmatch(string(embedded(t)["js/form.js"]))
	if m == nil {
		t.Fatal("js/form.js has no const sentenceCap")
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	limitsdoc.Count(t, "uiFormSentence", n)
}

// The list of values to fill cuts a value to the length the limits page states.
func TestFillValueCutIsOnTheLimitsPage(t *testing.T) {
	m := regexp.MustCompile(`(?m)^const shownValueLength = ([0-9]+);$`).FindStringSubmatch(string(embedded(t)["js/main.js"]))
	if m == nil {
		t.Fatal("js/main.js has no const shownValueLength")
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	limitsdoc.Count(t, "uiFillValue", n)
}

// After a 204 the page asks again from the pause before a check, which the limits page states, doubling up to the bound it states.
func TestRecheckPausesAreOnTheLimitsPage(t *testing.T) {
	api := string(embedded(t)["js/api.js"])
	ms := func(name string) time.Duration {
		m := regexp.MustCompile(`(?m)^const ` + name + ` = ([0-9]+);$`).FindStringSubmatch(api)
		if m == nil {
			t.Fatalf("js/api.js has no const %s", name)
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		return time.Duration(n) * time.Millisecond
	}
	if first := ms("recheckFirstMs"); first != authoring.CheckPause {
		t.Errorf("js/api.js asks again first after %s, the pause before a check is %s", first, authoring.CheckPause)
	}
	longest := ms("recheckMaxMs")
	limitsdoc.Duration(t, "uiRecheckMax", longest)
}

// What the server says of a form edit reaches the form: api.js reads a 422's reason, and main.js gives it to the form, so that a
// notLocal refusal is told as one. A 204 to any change is handed on, and the page learns the revision it made before the next change.
func TestFormHearsWhatTheServerSaidOfItsEdit(t *testing.T) {
	files := embedded(t)
	api, main, form := string(files["js/api.js"]), string(files["js/main.js"]), string(files["js/form.js"])

	if !regexp.MustCompile(`(?s)handlers\.refused\([^;]*\breason: typeof body\.reason === 'string' \? body\.reason : ''`).MatchString(api) {
		t.Error("js/api.js does not hand a 422's reason to handlers.refused")
	}
	if !regexp.MustCompile(`status === 204 && req\.kind === 'state'\) \{\n(?:\s*//[^\n]*\n)*\s*handlers\.superseded\(req\);`).MatchString(api) {
		t.Error("js/api.js does not hand every 204 to a check or a change to handlers.superseded")
	}

	m := regexp.MustCompile(`\n  refused\((\w+), (\w+), (\w+)\) \{\n    if \((\w+)\.form !== undefined\) \{\n      bindingForm\.refused\((\w+)\.form, (\w+), (\w+)\.reason\);`).FindStringSubmatch(main)
	if m == nil || m[1] != m[6] || m[2] != m[4] || m[2] != m[5] || m[3] != m[7] {
		t.Errorf("js/main.js refused does not give a form edit's refusal, with its reason, to bindingForm.refused first: %q", m)
	}
	if n := strings.Count(main, "\n  superseded("); n != 1 {
		t.Errorf("js/main.js has %d superseded handlers, want one", n)
	}
	sup := regexp.MustCompile(`(?s)\n  superseded\(req\) \{\n(.*?)\n  \},\n`).FindStringSubmatch(main)
	if sup == nil || !regexp.MustCompile(`(?s)req\.kind === 'state' && req\.method === 'POST'\) \{.*view\.revisionUnknown = true;\s*api\.ask\(\);`).MatchString(sup[1]) {
		t.Error("js/main.js superseded does not mark the revision unknown after a 204 to a change and ask again")
	}
	build := buildOf(t, main)
	recheck := strings.Index(build, "if (view.recheck !== null) {\n    return stateRequest();")
	if recheck < 0 || recheck > strings.Index(build, "if (view.revisionUnknown) {") {
		t.Error("js/main.js build sends something other than a check while a 409 that came with no State waits for one")
	}
	unknown := strings.Index(build, "if (view.revisionUnknown) {")
	if unknown < 0 || unknown > strings.Index(build, "typedText.take()") || unknown > strings.Index(build, "bindingForm.take(") ||
		unknown > strings.Index(build, "view.add.pending !== null) {") {
		t.Error("js/main.js build sends a change before a check while the revision is unknown")
	}
	if !strings.Contains(main, "    view.revision = n;\n    view.revisionUnknown = false;") {
		t.Error("js/main.js does not learn the revision from the next answer")
	}

	m = regexp.MustCompile(`(?s)\n    refused\(\w+, \w+, (\w+)\) \{\n(.*?)\n    \},\n`).FindStringSubmatch(form)
	if m == nil || !strings.Contains(m[2], m[1]+" === reasonNotLocal") || !strings.Contains(m[2], m[1]+" === reasonBadEdit") {
		t.Error("js/form.js refused does not tell a refusal by its reason")
	}
}

// The YAML view of a file takes no typing while a form edit of that file waits or is unanswered, however the view was reached:
// drawYAML, the one place that puts a file's text in the view, makes it read-only then.
func TestYAMLViewWaitsForTheFormsEdits(t *testing.T) {
	files := embedded(t)
	main := string(files["js/main.js"])
	fn := regexp.MustCompile(`(?s)\nfunction drawYAML\([^)]*\) \{\n(.*?)\n\}\n`).FindStringSubmatch(main)
	if fn == nil {
		t.Fatal("js/main.js has no function drawYAML")
	}
	if !strings.Contains(fn[1], "yaml.setReadOnly(bindingForm.busy(file.name)") {
		t.Error("js/main.js drawYAML does not make the YAML view read-only while the form's edits of its file are not answered")
	}
	if n := strings.Count(main, "yaml.setText("); n == 0 || n != strings.Count(fn[1], "yaml.setText(") {
		t.Errorf("js/main.js puts text in the YAML view %d times, outside drawYAML too", n)
	}
	if !regexp.MustCompile(`(?m)^    setReadOnly\(`).MatchString(string(files["js/yamlview.js"])) {
		t.Error("js/yamlview.js has no setReadOnly")
	}
}

// buildOf is the body of main.js's build, the page's one request builder.
func buildOf(t *testing.T, main string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)\nfunction build\(\) \{\n(.*?)\n\}\n`).FindStringSubmatch(main)
	if m == nil {
		t.Fatal("js/main.js has no function build")
	}
	return m[1]
}

// The page asks its questions in the page, as the one before a set is replaced: never with the browser's own dialogs, which block
// the page, cannot be styled and, for confirm, put the focus on the button that goes on.
func TestNoBrowserDialogs(t *testing.T) {
	call := regexp.MustCompile(`(^|[^\w.$])(window\.)?(confirm|alert|prompt)\(`)
	for name, body := range embedded(t) {
		if !strings.HasSuffix(name, ".js") {
			continue
		}
		for i, line := range strings.Split(string(body), "\n") {
			if code, _, _ := strings.Cut(line, "//"); call.MatchString(code) {
				t.Errorf("%s:%d calls a dialog of the browser: %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// A save is never previewed or written without a form edit the person made: build sends the form's edits after the text typed and
// before the save's step, which waits while the form holds an edit back. And the leave-the-page warning counts a form edit that is
// not sent or not answered.
func TestSaveWaitsForTheFormsEdits(t *testing.T) {
	files := embedded(t)
	main, form := string(files["js/main.js"]), string(files["js/form.js"])
	build := buildOf(t, main)
	typed, edit := strings.Index(build, "typedText.take()"), strings.Index(build, "bindingForm.take(view.revision)")
	step := strings.Index(build, "if (view.saveStep !== '' && !bindingForm.waiting()) {")
	if typed < 0 || edit < typed || step < edit {
		t.Errorf("js/main.js build does not send typed text, then the form's edits, then a save step that waits for them (at %d, %d, %d)", typed, edit, step)
	}
	if strings.Count(build, "const step = view.saveStep;") != 1 {
		t.Error("js/main.js build takes the save's step in more than one place")
	}
	leaving := regexp.MustCompile(`(?s)\nfunction guardLeaving\(\) \{\n(.*?)\n\}\n`).FindStringSubmatch(main)
	unsaved := regexp.MustCompile(`(?s)\nfunction unsaved\(st\) \{\n(.*?)\n\}\n`).FindStringSubmatch(main)
	if leaving == nil || !strings.Contains(leaving[1], "unsaved(view.st)") || unsaved == nil || !strings.Contains(unsaved[1], "bindingForm.unsent()") {
		t.Error("js/main.js guardLeaving does not count the form's edits not sent or not answered")
	}
	edited := regexp.MustCompile(`(?s)\n  edited\(\) \{\n(.*?)\n  \},\n`).FindStringSubmatch(main)
	if edited == nil || !strings.Contains(edited[1], "guardLeaving();") {
		t.Error("js/main.js does not check the leave-the-page warning when the form makes an edit")
	}
	enqueue := regexp.MustCompile(`(?s)\n  function enqueue\([^)]*\) \{\n(.*?)\n  \}\n`).FindStringSubmatch(form)
	if enqueue == nil || !strings.Contains(enqueue[1], "act.edited();") {
		t.Error("js/form.js enqueue does not tell the page an edit was made")
	}
}

// One place decides whether the YAML view shows: drawYAML, from whether there is a file and whether the form is shown in its place,
// which bindingForm.draw returns. A second writer of its hidden state would undo the first on every draw, whichever runs last.
func TestYAMLViewShowsByOneRule(t *testing.T) {
	files := embedded(t)
	writes := regexp.MustCompile(`\byaml(?:\.element)?\.hidden\s*=`)
	total := 0
	for name, data := range files {
		if path.Ext(name) == ".js" {
			total += len(writes.FindAllIndex(data, -1))
		}
	}
	main := string(files["js/main.js"])
	if total != 1 {
		t.Errorf("the scripts set whether the YAML view shows in %d places, want one", total)
	}
	fn := regexp.MustCompile(`(?s)\nfunction drawYAML\([^)]*\) \{\n(.*?)\n\}\n`).FindStringSubmatch(main)
	if fn == nil || !regexp.MustCompile(`yaml\.element\.hidden = file === undefined \|\| formShown;`).MatchString(fn[1]) {
		t.Error("js/main.js drawYAML does not hide the YAML view for no file and for a form shown in its place")
	}
	if !regexp.MustCompile(`formShown = bindingForm\.draw\(`).MatchString(main) {
		t.Error("js/main.js does not take from bindingForm.draw whether the form is shown")
	}
}

// colour is a colour of the style sheet: red, green and blue from 0 to 255, and its alpha from 0 to 1.
type colour struct{ r, g, b, a float64 }

// sheetColour is the pattern of a colour the style sheet's tokens are written in: #rrggbb, or rgba() with its alpha.
var sheetColour = regexp.MustCompile(`#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})\b|rgba\(\s*([0-9]+),\s*([0-9]+),\s*([0-9]+),\s*([0-9.]+)\s*\)`)

// colourTokens are the colour tokens of the style sheet's :root rule, by name without the leading "--": each a light-dark() pair, light
// first, or one colour, which is both.
func colourTokens(t *testing.T, css string) map[string][2]colour {
	t.Helper()
	root := regexp.MustCompile(`(?s)\n:root \{\n(.*?)\n\}`).FindStringSubmatch(css)
	if root == nil {
		t.Fatal("app.css has no :root rule")
	}
	num := func(s string, base int) float64 {
		n, err := strconv.ParseInt(s, base, 32)
		if err != nil {
			t.Fatal(err)
		}
		return float64(n)
	}
	out := map[string][2]colour{}
	for _, m := range regexp.MustCompile(`(?m)^\s*--([a-z-]+):\s*(light-dark\((.*)\)|#[0-9a-f]{6});$`).FindAllStringSubmatch(root[1], -1) {
		found := sheetColour.FindAllStringSubmatch(m[2], -1)
		if len(found) == 1 && m[3] == "" {
			found = append(found, found[0])
		}
		if len(found) != 2 {
			t.Fatalf("app.css: --%s is not a pair of colours the test reads: %q", m[1], m[2])
		}
		var pair [2]colour
		for i, c := range found {
			if c[1] != "" {
				pair[i] = colour{num(c[1], 16), num(c[2], 16), num(c[3], 16), 1}
				continue
			}
			a, err := strconv.ParseFloat(c[7], 64)
			if err != nil {
				t.Fatal(err)
			}
			pair[i] = colour{num(c[4], 10), num(c[5], 10), num(c[6], 10), a}
		}
		out[m[1]] = pair
	}
	return out
}

// over is fg drawn over the opaque colour bg.
func over(fg, bg colour) colour {
	mix := func(f, b float64) float64 { return f*fg.a + b*(1-fg.a) }
	return colour{mix(fg.r, bg.r), mix(fg.g, bg.g), mix(fg.b, bg.b), 1}
}

// contrast is the contrast ratio of two opaque colours, as WCAG 2 defines it.
func contrast(x, y colour) float64 {
	lum := func(c colour) float64 {
		lin := func(v float64) float64 {
			v /= 255
			if v <= 0.03928 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(c.r) + 0.7152*lin(c.g) + 0.0722*lin(c.b)
	}
	hi, lo := lum(x), lum(y)
	if lo > hi {
		hi, lo = lo, hi
	}
	return (hi + 0.05) / (lo + 0.05)
}

// Every pair of colours the page draws is checked in both themes, from the style sheet's tokens, so that a token changed later fails
// here and not only in a browser: text is 4.5:1 on each ground it is drawn on, and a control's border and an icon that says something
// 3:1 against the fill it is drawn over and the ground around it. The pairs are those a browser reads from the page in each of its
// states, in both themes, and those a hover draws. The work's ground is the tinted pane, and what a person works on is a white sheet on
// it: the primary is text on a sheet, on the ground or on the hover ground, never on the pane, which it is 4.25:1 on in the light
// theme.
//
// The header and the start screen's panel are navy in both themes, and draw the dark theme's tokens in both (color-scheme: dark on
// them): there the light theme is checked with the dark theme's colours, which the test reads only once it has found that the sheet
// sets them so.
func TestStyleContrast(t *testing.T) {
	css := string(embedded(t)["app.css"])
	tokens := colourTokens(t, css)
	navy := []string{".top", ".start-hero", ".objects-wrap"}
	for _, r := range cssRules(css) {
		if i := slices.Index(navy, r[0]); i >= 0 && strings.Contains(r[1], "color-scheme: dark;") && strings.Contains(r[1], "background: var(--stage);") {
			navy = slices.Delete(navy, i, i+1)
		}
	}
	if len(navy) > 0 {
		t.Fatalf("app.css: %q do not set color-scheme: dark and the background --stage, which this test takes them to draw", navy)
	}
	// A field's placeholder is drawn in --muted, as this test takes it, at full opacity: some browsers fade a placeholder by default.
	if !slices.ContainsFunc(cssRules(css), func(r [2]string) bool {
		return r[0] == ".form-input::placeholder" && strings.Contains(r[1], "color: var(--muted);") && strings.Contains(r[1], "opacity: 1;")
	}) {
		t.Error("app.css: .form-input::placeholder does not set color: var(--muted) and opacity: 1, which this test takes it to draw")
	}
	for i, theme := range []string{"light", "dark"} {
		pick := func(name string, scheme int) colour {
			pair, ok := tokens[name]
			if !ok {
				t.Fatalf("app.css has no colour token --%s", name)
			}
			return pair[scheme]
		}
		token := func(name string) colour { return pick(name, i) }
		onNavy := func(name string) colour { return pick(name, 1) }
		for _, p := range []struct {
			text    string
			grounds []string
			what    string
		}{
			// The save step and the notes are on the pane and the surface: its title, the files' names and the notes are text there,
			// a file's tag and its more lines muted, a file changed on disk bad, and its diff on the code ground. The first turn is a
			// bubble on the selected ground.
			// The question before a replacement is a sheet on the surface: its title and words are text there, Keep my files the
			// filled button, and the replace button's words and border bad, as on its hover.
			{"text", []string{"ground", "pane", "surface", "code", "hover", "dim-bg", "selected"}, "text"},
			{"muted", []string{"ground", "pane", "surface", "code", "hover", "dim-bg", "selected"}, "a label, a note, a fact of the header, a rule's Remove, the summary of the event shown, a field's placeholder, New rule"},
			// No link or outline button's words are on the pane: the save step's Cancel, on its bar on the pane, has a surface fill.
			{"primary", []string{"ground", "surface", "hover"}, "a link or an outline button, and one hovered"},
			{"on-primary", []string{"primary", "primary-hover"}, "the filled button, and it hovered"},
			{"ok", []string{"ok-bg", "surface"}, "a result as expected, and what took the event"},
			{"bad", []string{"bad-bg", "surface", "pane", "ground", "hover"}, "a result not as expected, a problem, no verdict and its button hovered, a file changed on disk, a turn-away not as expected"},
			{"warn", []string{"warn-bg", "surface", "pane", "ground", "hover"}, "a warning: in the list, in the gutter, under its field, and a trigger's pill"},
			{"neutral", []string{"neutral-bg"}, "a kept event that holds and starts no run: its pill and its expectation's box"},
			{"neutral", []string{"neutral-bg", "surface", "pane", "ground", "hover"}, "a value left to fill: in its list, its heading, under its field, a trigger's pill and its line's mark in the gutter"},
			{"text", []string{"neutral-bg"}, "the text of a line of the YAML view marked as a value to fill, on its band"},
		} {
			for _, g := range p.grounds {
				if c := contrast(token(p.text), token(g)); c < 4.5 {
					t.Errorf("%s: %s, --%s on --%s, is %.2f:1, want 4.5:1", theme, p.what, p.text, g, c)
				}
			}
		}
		for _, b := range []struct{ border, fill, around, what string }{
			{"rule-strong", "surface", "ground", "a field or an outline button on the ground"},
			{"rule-strong", "surface", "pane", "an outline button on the pane, as the save step's Cancel"},
			{"rule-strong", "surface", "surface", "a field on a sheet, in the Binding form, the add form or the form of an event of your own, and the dashed border of a new rule"},
			{"rule-strong", "code", "surface", "a rule's field, joined to its pattern, and a chip"},
			{"rule-strong", "dim-bg", "pane", "the view switch"},
			{"signal", "surface", "surface", "the pattern of a rule that turned away an event not as expected"},
			{"bad", "surface", "surface", "the question's button that replaces the files"},
			{"bad", "hover", "surface", "that button hovered"},
			{"signal", "code", "surface", "the field of that rule"},
			{"primary", "surface", "surface", "a field hovered or focused"},
			// An event's disc, and a recipe's: the icon of its platform, in the primary on the selected ground, or in the colour on the
			// primary for the event shown. An icon is held against its disc alone.
			{"primary", "selected", "selected", "the icon of an event's or a recipe's disc"},
			{"on-primary", "primary", "primary", "the icon of the shown event's disc"},
		} {
			border := over(token(b.border), token(b.fill))
			for _, next := range slices.Compact([]string{b.fill, b.around}) {
				if c := contrast(border, token(next)); c < 3 {
					t.Errorf("%s: %s, --%s over --%s, is %.2f:1 against --%s, want 3:1", theme, b.what, b.border, b.fill, c, next)
				}
			}
		}

		// The header: the title, the facts, the state's pill and its mark, Save and the names of the last save, and over a set the
		// title as a button, on the navy's panel colour when hovered, with its name underlined in the text's colour; the start
		// screen's panel: its headings and words, the picture's names, its buttons (Start empty, Start from a recipe), drawn in
		// outline on the navy and filled with the navy's panel colour when hovered, and over a set Back to your files, the filled
		// button, with what the files are in the panel's words. The route: each stop's name, kind and words on the navy, or on its
		// panel colour while the stop is open or hovered, the words of the stop where the event ended in the colour of its
		// outcome, and Add an object. Under 1100px a stop's words are in a box of their own, on the panel colour while it is open or
		// hovered, and its disc stays on the navy.
		for _, p := range []struct {
			text    string
			grounds []string
			what    string
		}{
			{"text", []string{"stage", "stage-panel", "surface"}, "the title, hovered or not, a heading of the panel, the picture's names, the names of the last save, and a stop's name"},
			{"muted", []string{"stage", "stage-panel", "dim-bg"}, "a standing fact, the state's mark, the panel's words, Save while its step is open, a stop's kind and the words of a stop the event did not reach"},
			{"primary", []string{"stage", "stage-panel"}, "a button of the panel, and it hovered, and Add an object"},
			{"ok", []string{"stage", "stage-panel"}, "the words of the stop where the event ended, as expected"},
			{"bad", []string{"stage", "stage-panel"}, "the words of the stop where the event ended, not as expected"},
			{"on-primary", []string{"primary", "primary-hover"}, "Save and Back to your files, and each hovered"},
			{"ok", []string{"ok-bg"}, "the state when the check found no problem"},
			{"bad", []string{"bad-bg"}, "the state when it found one"},
			{"warn", []string{"warn-bg"}, "the state when it found no problem and a warning, and a stop's mark of a warning"},
			{"neutral", []string{"neutral-bg"}, "the state when it found no problem and values left to fill, and a stop's mark of them"},
		} {
			for _, g := range p.grounds {
				if c := contrast(onNavy(p.text), onNavy(g)); c < 4.5 {
					t.Errorf("%s, on the navy: %s, --%s on --%s, is %.2f:1, want 4.5:1", theme, p.what, p.text, g, c)
				}
			}
		}
		for _, b := range []struct{ border, fill, around, what string }{
			{"rule-strong", "stage", "stage", "a button of the panel's border, and a leg of the route the event did not go"},
			{"rule-strong", "stage-panel", "stage", "a button of the panel's border, hovered"},
			{"primary", "stage", "stage", "a focus ring, the picture's wings and its way, and a leg of the route the event went, with its head"},
			{"primary", "stage-panel", "stage", "the ring of the open stop or object, or of the open stop's words under 1100px"},
			{"primary", "stage-panel", "stage-panel", "the wings of the Binding's stop, open or hovered"},
			{"text", "stage", "stage", "the theme switch's icon"},
			{"text", "stage-panel", "stage-panel", "the icon of a kind's disc in the picture, and of a stop's disc, open or not under 1100px"},
			{"text", "stage", "stage-panel", "the icon of the open stop's disc"},
			{"muted", "stage", "stage", "the icon of an object not on the route"},
			{"text", "mark-body", "mark-body", "the icon of the Binding's disc, which has the mark's wings"},
		} {
			border := over(onNavy(b.border), onNavy(b.fill))
			for _, next := range slices.Compact([]string{b.fill, b.around}) {
				if c := contrast(border, onNavy(next)); c < 3 {
					t.Errorf("%s, on the navy: %s, --%s over --%s, is %.2f:1 against --%s, want 3:1", theme, b.what, b.border, b.fill, c, next)
				}
			}
		}
	}
}

// routeCodes are the exported constants of internal/authoring/route.go, the codes the State gives, by name, read from the source with
// their values: a literal, or a constant of internal/samples or internal/broker/tryout, which the source names, as it is or as a
// string.
func routeCodes(t *testing.T) map[string]string {
	t.Helper()
	of := map[string]map[string]string{
		"samples": stringConsts(t, goFiles(t, "internal/samples"), "Outcome"),
		"tryout":  stringConsts(t, goFiles(t, "internal/broker/tryout"), "Reason"),
	}
	var value func(e ast.Expr) (string, bool)
	value = func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			text, err := strconv.Unquote(e.Value)
			return text, err == nil && e.Kind == token.STRING
		case *ast.CallExpr:
			if f, ok := e.Fun.(*ast.Ident); ok && f.Name == "string" && len(e.Args) == 1 {
				return value(e.Args[0])
			}
		case *ast.SelectorExpr:
			if pkg, ok := e.X.(*ast.Ident); ok {
				v, ok := of[pkg.Name][e.Sel.Name]
				return v, ok
			}
		}
		return "", false
	}
	out := map[string]string{}
	for _, decl := range goFiles(t, "internal/authoring/route.go")[0].Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			v := spec.(*ast.ValueSpec)
			for i, n := range v.Names {
				if !n.IsExported() {
					continue
				}
				if i >= len(v.Values) {
					t.Fatalf("route.go: the constant %s has no value of its own", n.Name)
				}
				text, ok := value(v.Values[i])
				if !ok {
					t.Fatalf("route.go: the value of the constant %s is not one this test reads", n.Name)
				}
				out[n.Name] = text
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("route.go has no constant")
	}
	return out
}

// TestRouteWordsEveryCode: every code the route can give has words of its own in js/route.js, in a switch (case 'code':) or a table
// (code: ...): each constant of route.go (a stop, what the connection and the Binding did), each outcome an expect may name that is
// not what a Binding did, which is a connection's drop, and each reason a webhook connection gives for one. A new code fails it.
func TestRouteWordsEveryCode(t *testing.T) {
	route := string(embedded(t)["js/route.js"])
	// neverGiven are the webhook reasons try never gives: it checks no signature and reads its body from a file, and a drop with
	// no reason of its own has none.
	neverGiven := map[string]string{
		"none":          "the reason of an outcome that has no other",
		"unsigned":      "a signature reason: try checks no signature",
		"bad_signature": "a signature reason: try checks no signature",
		"stale":         "a signature reason: try checks no signature",
		"unreadable":    "a body that could not be read: try reads a file",
	}
	codes, did := map[string]string{}, map[string]bool{}
	for name, v := range routeCodes(t) {
		codes["authoring."+name] = v
		if strings.HasPrefix(name, "Binding") {
			did[v] = true
		}
	}
	for _, o := range samples.Outcomes() {
		if !did[string(o)] {
			codes["the drop "+string(o)] = string(o)
		}
	}
	seen := map[string]bool{}
	for name, v := range stringConsts(t, goFiles(t, "internal/chat/webhook"), "reason") {
		seen[v] = true
		if _, ok := neverGiven[v]; !ok {
			codes["webhook."+name] = v
		}
	}
	for code := range neverGiven {
		if !seen[code] {
			t.Errorf("neverGiven names %q, which is no webhook reason any more", code)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(codes)) {
		v := codes[name]
		if !strings.Contains(route, "'"+v+"'") && !regexp.MustCompile(`[\s{]`+regexp.QuoteMeta(v)+`: `).MatchString(route) {
			t.Errorf("js/route.js does not word %s (%q)", name, v)
		}
	}
}

// The header stays in view on a wide, tall window, and its height, which changes with the window's width and the state's text, is
// measured, never assumed: main.js sets --header-height from the header's box as it changes, and the sheet takes from it the offset
// of the editor, its height and the page's scroll padding, which keeps a control the keyboard reaches out from under the header.
func TestHeaderHeightIsMeasured(t *testing.T) {
	files := embedded(t)
	main, css := string(files["js/main.js"]), string(files["app.css"])
	observer := regexp.MustCompile(`(?s)new ResizeObserver\((.*?)\)\.observe\(([^,)]*)`).FindStringSubmatch(main)
	if observer == nil || !strings.Contains(observer[1], "setProperty('--header-height', ") || !strings.Contains(observer[2], "'.top'") {
		t.Error("js/main.js has no ResizeObserver of the header (.top) that sets --header-height as it changes")
	}
	sticky := regexp.MustCompile(`(?s)\n@media \(min-width: 900px\) and \(min-height: [0-9]+px\) \{\n(.*?)\n\}\n`).FindStringSubmatch(css)
	if sticky == nil {
		t.Fatal("app.css has no block for a wide, tall window, where the header stays in view")
	}
	for _, want := range []string{"--top: var(--header-height, 0px);", "scroll-padding-top: calc(var(--top) + 8px);", "position: sticky;"} {
		if !strings.Contains(sticky[1], want) {
			t.Errorf("app.css: the block for a wide, tall window does not hold %q", want)
		}
	}
	editor := regexp.MustCompile(`(?s)\n  \.editor \{\n(.*?)\n  \}`).FindStringSubmatch(css)
	if editor == nil || !strings.Contains(editor[1], "top: var(--top);") || !strings.Contains(editor[1], "height: calc(100dvh - var(--top));") {
		t.Error("app.css: the editor side by side does not take its offset and its height from --top")
	}
	for _, m := range regexp.MustCompile(`--top:\s*([^;]*);`).FindAllStringSubmatch(css, -1) {
		if m[1] != "0px" && m[1] != "var(--header-height, 0px)" {
			t.Errorf("app.css sets --top to %s: the header's height is measured, never a number", m[1])
		}
	}
}

// colourClasses are the rules of the style sheet that only colour text, which a part of the page takes as a second class.
var colourClasses = []string{".muted", ".ok-text", ".bad-text", ".warn-text", ".fill-text"}

// The colour classes are the style sheet's last rules: a rule of one class that comes after them and sets a colour beats them, as
// .eyebrow and .tag did, and a heading or tag meant to be red is not.
func TestColourClassesComeLast(t *testing.T) {
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(embedded(t)["app.css"]), "")
	var selectors []string
	for _, m := range regexp.MustCompile(`([^{}]+)\{[^{}]*\}`).FindAllStringSubmatch(css, -1) {
		selectors = append(selectors, strings.Join(strings.Fields(m[1]), " "))
	}
	if len(selectors) < len(colourClasses) {
		t.Fatalf("app.css: found %d rules; the test reads the sheet wrongly", len(selectors))
	}
	if last := selectors[len(selectors)-len(colourClasses):]; !slices.Equal(last, colourClasses) {
		t.Errorf("app.css ends with the rules %q, want the colour classes %q", last, colourClasses)
	}
	for _, sel := range selectors[:len(selectors)-len(colourClasses)] {
		if slices.Contains(colourClasses, sel) {
			t.Errorf("app.css has a rule %s before the colour classes at its end", sel)
		}
	}
}

// cssRules are the rules of a style sheet, comments taken out, each as its selector (spaces folded) and its declarations; the rules
// inside an at-rule are read as rules of their own.
func cssRules(css string) [][2]string {
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	var out [][2]string
	for _, m := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		out = append(out, [2]string{strings.Join(strings.Fields(m[1]), " "), m[2]})
	}
	return out
}

// The status line says the result of every check to a screen reader, and only to one: the header says it to the eye. So it is
// visually hidden and never hidden: display none, visibility hidden or the hidden attribute would take it out of what is read, and
// end the announcement. The alert beside it is a part the scripts show and hide, and stays as it was.
func TestStatusLineIsHiddenOnlyFromTheEye(t *testing.T) {
	files := embedded(t)
	html, css, main := string(files["index.html"]), string(files["app.css"]), string(files["js/main.js"])
	if !strings.Contains(html, `<p id="status" class="status" role="status" aria-live="polite"></p>`) {
		t.Error(`index.html: the status line is not <p id="status" class="status" role="status" aria-live="polite"></p>`)
	}
	if !strings.Contains(html, `<p id="alert" class="alert" role="alert" hidden></p>`) {
		t.Error(`index.html: the alert is not <p id="alert" class="alert" role="alert" hidden></p>`)
	}
	found := false
	for _, r := range cssRules(css) {
		if !regexp.MustCompile(`(^|[\s,>+~])(\.status|#status)\b`).MatchString(r[0]) {
			continue
		}
		if regexp.MustCompile(`display:\s*none|visibility:\s*hidden|content-visibility:\s*hidden`).MatchString(r[1]) {
			t.Errorf("app.css: %s takes the status line out of what a screen reader reads: %q", r[0], strings.TrimSpace(r[1]))
		}
		if r[0] == ".status" {
			found = true
			for _, want := range []string{"position: absolute;", "width: 1px;", "height: 1px;", "overflow: hidden;", "clip-path: inset(50%);"} {
				if !strings.Contains(r[1], want) {
					t.Errorf("app.css: .status does not hold %q: the status line is not visually hidden", want)
				}
			}
		}
	}
	if !found {
		t.Error("app.css has no rule .status")
	}
	if m := regexp.MustCompile(`statusLine\.(hidden|style)\b|statusLine\.setAttribute\(`).FindString(main); m != "" {
		t.Errorf("js/main.js hides or styles the status line: %q", m)
	}
}

// The page reads in the order it is drawn: no rule of the style sheet reorders what the markup says, so that the keyboard and a
// screen reader meet the report's parts, and every other part, in the order the eye does.
func TestStyleReordersNothing(t *testing.T) {
	for _, r := range cssRules(string(embedded(t)["app.css"])) {
		if m := regexp.MustCompile(`(^|[\s;])order:|flex-direction:\s*(row|column)-reverse|flex-flow:[^;]*-reverse|grid-auto-flow:[^;]*dense`).FindString(r[1]); m != "" {
			t.Errorf("app.css: %s reorders what it holds (%q): change the order of the markup", r[0], strings.TrimSpace(m))
		}
	}
}

// A report of a Binding's event leads with its result and its cause, and folds what explains them: the problems with the input, the
// expectation (or the outcome, when no expectation says it), the triggers, the turn, the message or the decode, the event itself, and
// last what was not checked or evaluated. js/report.js render draws them in that order, as parts of one list.
func TestReportLeadsWithTheResult(t *testing.T) {
	report := string(embedded(t)["js/report.js"])
	fn := regexp.MustCompile(`(?s)\nexport function render\(r, opts\) \{\n(.*?)\n\}\n`).FindStringSubmatch(report)
	if fn == nil {
		t.Fatal("js/report.js has no function render(r, opts)")
	}
	order := []string{"problemsPart(r)", "result(r, opts)", "cause(r, opts)", "turn(r, opts)", "folded(r, opts)", "opts.event", "foot(r, opts)"}
	at := -1
	for _, part := range order {
		i := strings.Index(fn[1], part)
		if i < 0 {
			t.Errorf("js/report.js render does not draw %s", part)
			continue
		}
		if i < at {
			t.Errorf("js/report.js render draws %s before a part it comes after; want the order %q", part, order)
		}
		at = i
	}
}

// jsString is a string literal of a script of the page, in single quotes as the page writes every text it shows.
var jsString = regexp.MustCompile(`'(?:[^'\\\n]|\\.)*'`)

// The page says one thing in one word, and names no command in its explanations: none of its texts holds the words it no longer
// uses. A failed match rule "did not match", and only an exclude turned an event away, so the route, which words the triggers that
// missed together, says turned of none; the engine's result is a result, not a verdict; an example event is not a sample; a trigger
// matches an event, as try's text says, and takes or took it nowhere ("takes it as written", of a value, and a server that "took"
// a change are other senses). A text is a string
// literal with a space in it: a lone word, such as the source 'sample', is a code the page compares, not words it shows.
func TestPageSaysOneWordForEachThing(t *testing.T) {
	gone := []string{
		"agent-kourier try tries",
		"try --input takes",
		"No verdict",
		"this turned the event away",
		"trigger N takes it",
		"Start from this event",
	}
	sample := regexp.MustCompile(`\bsamples?\b`)
	for name, data := range embedded(t) {
		if path.Ext(name) != ".js" && path.Ext(name) != ".html" {
			continue
		}
		for _, lit := range jsString.FindAllString(string(data), -1) {
			text := lit[1 : len(lit)-1]
			if !strings.Contains(text, " ") {
				continue
			}
			for _, g := range gone {
				if strings.Contains(text, g) {
					t.Errorf("%s says %q, which holds %q", name, text, g)
				}
			}
			rest := strings.NewReplacer("takes it as written", "", "while it took it", "").Replace(text)
			if strings.Contains(rest, "takes it") || strings.Contains(rest, "took it") {
				t.Errorf("%s says %q: a trigger matches an event", name, text)
			}
			if sample.MatchString(text) {
				t.Errorf("%s says %q: the page says example event, not sample", name, text)
			}
			if name == "js/route.js" && strings.Contains(text, "turned") {
				t.Errorf("%s says %q: the route says which triggers did not match, or excluded the event", name, text)
			}
		}
	}
}

// The page's own lines in the list before a save, the text the server did not take (heldText) and a preview or a save of an old
// revision (staleSave), stop no save, so neither says that a save writes nothing: the list says that only a warning about a file
// changed on disk or a symbolic link stops it, and each of those says that a save writes nothing.
func TestPageWarningsBeforeASaveStopNothing(t *testing.T) {
	const saveRule = "These warnings do not stop the save, except one about a file changed on disk or a symbolic link: then a save writes nothing."
	files := embedded(t)
	for _, fn := range []struct{ file, name string }{{"js/save.js", "heldText"}, {"js/main.js", "staleSave"}} {
		body := regexp.MustCompile(`(?s)\n(?:export )?function ` + fn.name + `\([^)]*\) \{\n(.*?)\n\}\n`).FindStringSubmatch(string(files[fn.file]))
		if body == nil {
			t.Fatalf("%s has no function %s", fn.file, fn.name)
		}
		if strings.Contains(body[1], "writes nothing") {
			t.Errorf("%s %s says that a save writes nothing, which it does not stop", fn.file, fn.name)
		}
	}
	if !strings.Contains(string(files["js/save.js"]), "'"+saveRule+"'") {
		t.Error("js/save.js does not say which warning stops the save")
	}
}
