package web

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// importsOf returns the imports of the Go files of dir that are not tests.
func importsOf(t *testing.T, dir string) map[string][]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files in %s: %v", dir, err)
	}
	out := map[string][]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			out[file] = append(out[file], path)
		}
	}
	return out
}

// The editing and checking hold no HTTP, and the server holds no logic about Bindings: of this module it reads the session alone.
// Neither links testing into the binary.
func TestImports(t *testing.T) {
	for file, imports := range importsOf(t, "..") {
		for _, imp := range imports {
			if imp == "net/http" || strings.HasPrefix(imp, "net/http/") || imp == "testing" {
				t.Errorf("%s imports %s", file, imp)
			}
		}
	}
	const module = "github.com/agentkourier/agent-kourier/"
	for file, imports := range importsOf(t, ".") {
		for _, imp := range imports {
			if strings.HasPrefix(imp, module) && imp != module+"internal/authoring" || imp == "testing" {
				t.Errorf("%s imports %s", file, imp)
			}
		}
	}
}
