package tryout_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
)

// tryJSONPage is the reference page of the try/v1 report, from this package's directory.
var tryJSONPage = filepath.Join("..", "..", "..", "docs", "reference", "try-json.md")

// The reference page names every JSON field of the report, nested ones included, each in its own section: a top-level field in
// "Top level", and a field under one, at any depth, in the section whose heading names that top-level field ("## `decode`"). The
// list of --samples --json is checked the same way, in its own section. A field added to the report without a line on the page
// fails here. No field of the report is omitempty: the page promises that a section is null, never left out.
func TestTryJSONPageNamesEveryField(t *testing.T) {
	data, err := os.ReadFile(tryJSONPage)
	if err != nil {
		t.Fatal(err)
	}
	sections := pageSections(string(data))
	section := func(heading string) string {
		t.Helper()
		for h, body := range sections {
			if strings.Contains(h, heading) {
				return body
			}
		}
		t.Errorf("%s has no section whose heading holds %s", tryJSONPage, heading)
		return ""
	}
	top := section("Top level")
	report := reflect.TypeFor[tryout.Report]()
	for i := range report.NumField() {
		f := report.Field(i)
		name, omitempty := jsonName(f)
		if omitempty {
			t.Errorf("Report.%s is omitempty: the page says a section is never left out", f.Name)
		}
		if !names(top, name) {
			t.Errorf("Top level does not name `%s`", name)
		}
		if nested := structOf(f.Type); nested != nil {
			body := section("`" + name + "`")
			for _, path := range fieldPaths(nested, name) {
				if path.omitempty {
					t.Errorf("%s is omitempty: the page says a section is never left out", path.path)
				}
				if !names(body, path.name) {
					t.Errorf("the section of `%s` does not name `%s` (%s)", name, path.name, path.path)
				}
			}
		}
	}
	list := section("--samples --json")
	for _, path := range fieldPaths(reflect.TypeFor[tryout.BuiltinSample](), "samples[]") {
		if !names(list, path.name) {
			t.Errorf("the section of --samples --json does not name `%s` (%s)", path.name, path.path)
		}
	}
}

// pageSections splits a Markdown page at its level-2 headings: each heading's line, without the "## ", to the text under it.
func pageSections(page string) map[string]string {
	out := map[string]string{}
	heading := ""
	var body strings.Builder
	for line := range strings.Lines(page) {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			out[heading] = body.String()
			heading = strings.TrimSpace(h)
			body.Reset()
			continue
		}
		body.WriteString(line)
	}
	out[heading] = body.String()
	return out
}

// names says whether text names the field name as code, `name`.
func names(text, name string) bool { return strings.Contains(text, "`"+name+"`") }

// jsonName is the name f has in JSON, and whether it is omitempty; "" for a field JSON leaves out.
func jsonName(f reflect.StructField) (string, bool) {
	tag := f.Tag.Get("json")
	name, opts, _ := strings.Cut(tag, ",")
	if name == "-" {
		return "", false
	}
	if name == "" {
		name = f.Name
	}
	return name, strings.Contains(","+opts+",", ",omitempty,")
}

// structOf is the struct t holds, through pointers, slices and maps, or nil when it holds none.
func structOf(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

// fieldPath is one JSON field under a struct, at any depth: its name, its path from the top ("decode.fields.tried"), and
// whether it is omitempty.
type fieldPath struct {
	name, path string
	omitempty  bool
}

// fieldPaths lists every JSON field of t and of the structs it holds, depth first, each with its path under prefix.
func fieldPaths(t reflect.Type, prefix string) []fieldPath {
	var out []fieldPath
	for i := range t.NumField() {
		f := t.Field(i)
		name, omitempty := jsonName(f)
		if name == "" || !f.IsExported() {
			continue
		}
		path := prefix + "." + name
		out = append(out, fieldPath{name: name, path: path, omitempty: omitempty})
		if nested := structOf(f.Type); nested != nil {
			out = append(out, fieldPaths(nested, path)...)
		}
	}
	return out
}
