package authoring

import (
	"errors"
	"strings"
	"testing"
)

// needQuoting are strings a plain scalar cannot carry as they are, or that the loader would read as another value: quotes, a
// comment's #, a mapping's ": ", YAML's indicators at the start, line breaks, spaces at either end, YAML 1.1's booleans, nulls
// and numbers as the loader reads them, and a merge key.
var needQuoting = []string{
	"it's", `say "hi"`, `back\slash`, "a # b", "#start", "key: value", "trailing:", "*star", "&amp", "!bang", "%pct", "@at",
	"`tick", "- dash", "-", "? q", "?", "{brace", "}", "[bracket", "]", ",", "a, b", "|", ">", "' '", " leading", "trailing ",
	"\ttab", "in\ttab", "", " ", "yes", "Yes", "no", "NO", "on", "Off", "y", "n", "true", "False", "~", "null", "Null", "1", "-1",
	"0x1A", "0o7", "08", "1_000", "1e3", ".5", ".inf", "-.Inf", ".NaN", "1:20", "2001-12-14", "2001-12-14 21:59:43", "<<", "=",
	"a\nb", "a\nb\n", "a\n\nb\n", "\nleading break", "two breaks\n\n", "  indented\nline", "line\n  indented\n", "line \nspace\n",
	"only\n \nspaces", "é and ü", "中文", "tab\tinside\nlines\n", "...", "---", "--- x", "...x",
}

// TestValuesThatNeedQuotingComeBackEqual sets, adds and appends each of needQuoting, as a string and as a Quoted, in block
// and flow style next to plain, single-quoted and double-quoted siblings, and renames a key to each that has no line break.
// The loader must read back exactly the string: Apply's own proof would refuse anything else, so every edit must succeed.
func TestValuesThatNeedQuotingComeBackEqual(t *testing.T) {
	const doc = "plain: abc\nsingle: 'abc'\ndouble: \"abc\"\nblock: |\n  abc\nflow: {a: abc, b: 'abc'}\nseq:\n  - abc\nflowSeq: [abc, 'abc']\n"
	sets := []string{"plain", "single", "double", "block", "flow.a", "flow.b", "seq[0]", "flowSeq[0]", "flowSeq[1]"}
	for _, s := range needQuoting {
		for _, v := range []any{s, Quoted(s)} {
			var edits []Edit
			for _, p := range sets {
				edits = append(edits, Edit{Op: SetScalar, Document: 1, Path: p, Value: v})
			}
			edits = append(edits,
				Edit{Op: AddEntry, Document: 1, Path: "", Key: "added", Value: v},
				Edit{Op: AddEntry, Document: 1, Path: "flow", Key: "added", Value: v},
				Edit{Op: AppendItem, Document: 1, Path: "seq", Value: v},
				Edit{Op: AppendItem, Document: 1, Path: "flowSeq", Value: v},
				Edit{Op: AddEntry, Document: 1, Path: "", Key: "nested", Value: Map{{"k", v}, {"l", []any{v}}}},
				Edit{Op: AddEntry, Document: 1, Path: "flow", Key: "nested", Value: Map{{"k", v}, {"l", []any{v}}}},
			)
			if !strings.Contains(s, "\n") {
				edits = append(edits,
					Edit{Op: RenameEntry, Document: 1, Path: "plain", Key: s},
					Edit{Op: RenameEntry, Document: 1, Path: "flow.a", Key: s},
					Edit{Op: AddEntry, Document: 1, Path: "", Key: s, Value: "v"},
				)
			}
			for _, e := range edits {
				out, err := e.Apply([]byte(doc))
				if err != nil {
					t.Errorf("%T %q: %v", v, s, err)
					continue
				}
				assertOracle(t, []byte(doc), out, e)
			}
		}
	}
}

// TestNewStringsFollowTheirSiblings pins how a new string is written beside each kind of sibling.
func TestNewStringsFollowTheirSiblings(t *testing.T) {
	const doc = "plain: abc\nsingle: 'abc'\ndouble: \"abc\"\nblock: |\n  abc\nnothing:\n"
	cases := []struct {
		path string
		v    any
		want string // the line the value is set on, after the edit
	}{
		{"plain", "xyz", "plain: xyz"},
		{"plain", Quoted("xyz"), "plain: 'xyz'"},
		{"plain", "x y", "plain: 'x y'"},
		{"plain", "yes", "plain: 'yes'"},
		{"plain", "it's", "plain: 'it''s'"},
		{"plain", 7, "plain: 7"},
		{"plain", int64(-7), "plain: -7"},
		{"plain", false, "plain: false"},
		{"single", "xyz", "single: 'xyz'"},
		{"double", "xyz", `double: "xyz"`},
		{"double", `a"b\c`, `double: "a\"b\\c"`},
		{"block", "xyz", "block: 'xyz'"},
		{"block", "x\ny\n", "block: |"},
		{"nothing", "xyz", "nothing: xyz"},
		{"nothing", Quoted("xyz"), "nothing: 'xyz'"},
	}
	for _, c := range cases {
		out, err := Edit{Op: SetScalar, Document: 1, Path: c.path, Value: c.v}.Apply([]byte(doc))
		if err != nil {
			t.Errorf("%s = %#v: %v", c.path, c.v, err)
			continue
		}
		if !strings.Contains("\n"+string(out), "\n"+c.want+"\n") {
			t.Errorf("%s = %#v: no line %q in\n%s", c.path, c.v, c.want, out)
		}
	}
}

// TestRefusedText refuses, with ErrBadEdit and the text as it was, a value or key that is not UTF-8 or holds a character YAML
// would have to escape, a key with a line break, a null, and a type an Edit does not write.
func TestRefusedText(t *testing.T) {
	const doc = "a: b\nm: {}\n"
	bad := []any{"\xff", "nul\x00", "bell\a", "cr\r", "crlf\r\n", "del\x7f", "c1\u0085", "ls" + string(rune(0x2028)), "ps" + string(rune(0x2029)), "bom" + string(rune(0xfeff)), string(rune(0xfffe)), nil, 1.5, uint(1), []string{"a"}, map[string]any{}, Map{{"k", 1}, {"k", 2}}}
	for _, v := range bad {
		edits := []Edit{
			{Op: AddEntry, Document: 1, Path: "m", Key: "k", Value: v},
			{Op: AppendItem, Document: 1, Path: "s", Value: []any{v}},
		}
		if _, isMap := v.(Map); !isMap {
			edits = append(edits, Edit{Op: SetScalar, Document: 1, Path: "a", Value: v})
		}
		if s, ok := v.(string); ok {
			edits = append(edits, Edit{Op: RenameEntry, Document: 1, Path: "a", Key: s}, Edit{Op: AddEntry, Document: 1, Path: "m", Key: s, Value: "v"})
		}
		for _, e := range edits {
			assertRefused(t, []byte(doc), e, ErrBadEdit)
		}
	}
	assertRefused(t, []byte(doc), Edit{Op: RenameEntry, Document: 1, Path: "a", Key: "two\nlines"}, ErrBadEdit)
}

// TestPlainOK pins which strings are written plain: only those the loader reads back as themselves.
func TestPlainOK(t *testing.T) {
	for s, want := range map[string]bool{
		"abc": true, "a-b_c.d/e": true, "/repository/full_name": true, "v1alpha1": true, "1h": true, "2001-12-14": true,
		".": true, "-x": true,
		"": false, "1": false, "08": false, "0o7": false, "1_000": false, "1e3": false, "y": false, "on": false, "Null": false,
		"~": false, "-": false, "a b": false, "a:b": false, "a#b": false, "é": false, ".inf": false, "---": true, "...": true,
	} {
		if got := plainOK(s, false); got != want {
			t.Errorf("plainOK(%q) = %v, want %v", s, got, want)
		}
	}
	if plainOK("on", true) || !plainOK("match", true) || plainOK("<<", true) || plainOK("---", true) || plainOK("...x", true) {
		t.Error("plainOK for keys")
	}
}

// TestBlockText pins when a string with a line break is a literal block scalar and how.
func TestBlockText(t *testing.T) {
	cases := []struct {
		s      string
		header string
		lines  []string
	}{
		{"a\nb\n", "|", []string{"  a", "  b"}},
		{"a\nb", "|-", []string{"  a", "  b"}},
		{"a\n\nb\n", "|", []string{"  a", "", "  b"}},
		{"\na\n", "|", []string{"", "  a"}},
		{"a\n  b\n", "|", []string{"  a", "    b"}},
		{"a\n\n", "", nil},
		{" a\nb", "", nil},
		{"\ta\nb", "", nil},
		{"a\n \nb", "", nil},
		{"\n", "", nil},
	}
	for _, c := range cases {
		header, lines, ok := blockText(c.s, 2)
		if ok != (c.header != "") || header != c.header || strings.Join(lines, "|") != strings.Join(c.lines, "|") {
			t.Errorf("blockText(%q) = %q %q %v, want %q %q", c.s, header, lines, ok, c.header, c.lines)
		}
	}
}

// assertRefused applies e to text and requires an error that wraps want, with text returned as it was and not changed.
func assertRefused(t *testing.T, text []byte, e Edit, want error) {
	t.Helper()
	before := string(text)
	out, err := e.Apply(text)
	switch {
	case !errors.Is(err, want):
		t.Errorf("%v %q %q %#v: error %v, want %v; got\n%s", e.Op, e.Path, e.Key, e.Value, err, want, out)
	case string(out) != before || string(text) != before:
		t.Errorf("%v %q: the text changed on a refusal", e.Op, e.Path)
	}
}
