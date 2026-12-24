package tryout_test

import (
	"cmp"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
)

// tryJSONPage is the reference page of the try/v1 report, from this package's directory.
var tryJSONPage = filepath.Join("..", "..", "..", "docs", "reference", "try-json.md")

// The reference page has a row for every JSON field of the report, nested ones included, in the table of the struct that holds
// it: a row whose first cell is the field's name alone, `name`. The report's own table is the first of "Top level"; a top-level
// field's struct has the first table of the section whose heading names it ("## `decode`"); and a struct nested under that has the
// table that follows a line of the same section naming the field that holds it and ending in a colon ("Each entry of `why`:").
// The list of --samples --json and the report of --examples --json are checked the same way, from the first table of their sections. A field added to the report without
// its row fails here, and so does a row that only prose or another struct's table names. No field of the report is omitempty: the
// page promises that a section is null, never left out.
func TestTryJSONPageNamesEveryField(t *testing.T) {
	data, err := os.ReadFile(tryJSONPage)
	if err != nil {
		t.Fatal(err)
	}
	sections := pageSections(string(data))
	tablesOf := func(heading string) []pageTable {
		t.Helper()
		for _, s := range sections {
			if strings.Contains(s.heading, heading) {
				if len(s.tables) == 0 {
					t.Errorf("the section %q has no table", s.heading)
				}
				return s.tables
			}
		}
		t.Errorf("%s has no section whose heading holds %s", tryJSONPage, heading)
		return nil
	}
	report := reflect.TypeFor[tryout.Report]()
	checkStruct(t, report, "", tablesOf("Top level"), false)
	for i := range report.NumField() {
		name, _ := jsonName(report.Field(i))
		if nested := structOf(report.Field(i).Type); nested != nil {
			checkStruct(t, nested, name, tablesOf("`"+name+"`"), true)
		}
	}
	checkStruct(t, reflect.TypeFor[tryout.BuiltinSample](), "samples[]", tablesOf("--samples --json"), true)
	// The report of --examples --json: its own fields in the section's first table, and each entry of examples in the table that a line
	// naming `examples` introduces. Its problems are the report's, and each entry's report is a try/v1 report, checked above.
	examples := tablesOf("--examples --json")
	checkStruct(t, reflect.TypeFor[tryout.ExamplesReport](), "", examples, false)
	if entry := introduced(examples, "examples"); entry == nil {
		t.Error("no table of the --examples --json section follows a line that names `examples` and ends in a colon")
	} else {
		checkTable(t, reflect.TypeFor[tryout.ExampleResult](), "examples[]", *entry, examples, false)
	}
}

// The reference page's row of a problem's `reason`, in the section of problems and warnings, names each reason a warning has, so that
// a reader of warnings knows every value to expect.
func TestTryJSONPageNamesEveryWarningReason(t *testing.T) {
	data, err := os.ReadFile(tryJSONPage)
	if err != nil {
		t.Fatal(err)
	}
	section, row := false, ""
	for line := range strings.Lines(string(data)) {
		switch {
		case strings.HasPrefix(line, "## "):
			section = strings.Contains(line, "`problems` and `warnings`")
		case section && strings.HasPrefix(line, "| `reason` |"):
			row = line
		}
	}
	if row == "" {
		t.Fatalf("%s has no row `reason` in the section of problems and warnings", tryJSONPage)
	}
	for _, reason := range []string{tryout.WarningPlaceholder, tryout.WarningCatchAll} {
		if !strings.Contains(row, "`"+reason+"`") {
			t.Errorf("the row of `reason` does not name the warning's reason `%s`: %s", reason, row)
		}
	}
}

// checkStruct requires the first of tables to have a row for each JSON field of typ, whose path is path, and, when nest is set,
// each struct typ holds to have its own table among tables, introduced by a line that names the field holding it. A field of the
// report (not of the samples list) may not be omitempty.
func checkStruct(t *testing.T, typ reflect.Type, path string, tables []pageTable, nest bool) {
	t.Helper()
	if len(tables) == 0 {
		return
	}
	checkTable(t, typ, path, tables[0], tables, nest)
}

func checkTable(t *testing.T, typ reflect.Type, path string, table pageTable, tables []pageTable, nest bool) {
	t.Helper()
	report := !strings.HasPrefix(path, "samples[]")
	for i := range typ.NumField() {
		f := typ.Field(i)
		name, omitempty := jsonName(f)
		if name == "" || !f.IsExported() {
			continue
		}
		at := strings.TrimPrefix(path+"."+name, ".")
		if omitempty && report {
			t.Errorf("%s is omitempty: the page says a section is never left out", at)
		}
		if !table.has(name) {
			t.Errorf("the table of %s has no row `%s` (%s)", cmp.Or(path, "the report"), name, at)
		}
		nested := structOf(f.Type)
		if nested == nil || !nest {
			continue
		}
		sub := introduced(tables, name)
		if sub == nil {
			t.Errorf("no table follows a line that names `%s` and ends in a colon (%s)", name, at)
			continue
		}
		checkTable(t, nested, at, *sub, tables, nest)
	}
}

// pageSection is a level-2 section of the page: its heading, without the "## ", and its tables.
type pageSection struct {
	heading string
	tables  []pageTable
}

// pageTable is a Markdown table: the last line of text before it, and the first cell of each of its rows.
type pageTable struct {
	intro string
	cells []string
}

// has says whether one of the table's rows has a first cell of name alone, as code.
func (tb pageTable) has(name string) bool {
	for _, c := range tb.cells {
		if c == "`"+name+"`" {
			return true
		}
	}
	return false
}

// introduced is the table whose introducing line names name as code and ends in a colon, or nil.
func introduced(tables []pageTable, name string) *pageTable {
	for i, tb := range tables {
		if strings.Contains(tb.intro, "`"+name+"`") && strings.HasSuffix(tb.intro, ":") {
			return &tables[i]
		}
	}
	return nil
}

// pageSections splits a Markdown page at its level-2 headings, and reads the tables of each.
func pageSections(page string) []pageSection {
	var out []pageSection
	cur := pageSection{}
	lastText, inTable := "", false
	for line := range strings.Lines(page) {
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "## "):
			out = append(out, cur)
			cur = pageSection{heading: strings.TrimSpace(strings.TrimPrefix(line, "## "))}
			lastText, inTable = "", false
		case strings.HasPrefix(line, "|"):
			if !inTable {
				cur.tables = append(cur.tables, pageTable{intro: lastText})
				inTable = true
			}
			cell, _, _ := strings.Cut(strings.TrimPrefix(line, "|"), "|")
			tb := &cur.tables[len(cur.tables)-1]
			tb.cells = append(tb.cells, strings.TrimSpace(cell))
		case strings.TrimSpace(line) == "":
			inTable = false
		default:
			lastText, inTable = strings.TrimSpace(line), false
		}
	}
	return append(out, cur)
}

// jsonName is the name f has in JSON, and whether it is omitempty; "" for a field JSON leaves out.
func jsonName(f reflect.StructField) (string, bool) {
	name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "-" {
		return "", false
	}
	return cmp.Or(name, f.Name), strings.Contains(","+opts+",", ",omitempty,")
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
