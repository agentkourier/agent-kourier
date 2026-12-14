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
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	chatwebhook "github.com/agentkourier/agent-kourier/internal/chat/webhook"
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
		"no_thread":     "worded by the thread line that follows every drop of the thread's field, as try words it",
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
