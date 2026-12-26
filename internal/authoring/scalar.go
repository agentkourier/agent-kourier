package authoring

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
	sigsyaml "sigs.k8s.io/yaml"
)

// Quoted is a string that an Edit writes quoted whatever it holds, as a regular expression or a template is written: in single
// quotes, or as a block scalar when it has a line break. A plain string is written plain when the loader reads it back as
// the same string and the token it replaces, or its last sibling, is plain.
type Quoted string

// Map is a mapping for the Value of an Edit, written in its order. Its keys are strings, each once.
type Map []Pair

// Pair is one entry of a Map.
type Pair struct {
	Key   string
	Value any
}

// style is how a scalar is written: the style of the token a new value replaces, or of its last sibling, which a new string
// keeps when it can.
type style int

const (
	styleNone   style = iota // nothing to follow
	stylePlain               // plain, or a number or boolean
	styleSingle              // 'single-quoted'
	styleDouble              // "double-quoted"
	styleBlock               // a literal or folded block scalar
)

// styleOf returns the style of the scalar n, or styleNone when n is not a scalar.
func styleOf(n *yaml.Node) style {
	if n == nil || n.Kind != yaml.ScalarNode {
		return styleNone
	}
	switch {
	case n.Style&yaml.SingleQuotedStyle != 0:
		return styleSingle
	case n.Style&yaml.DoubleQuotedStyle != 0:
		return styleDouble
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return styleBlock
	}
	return stylePlain
}

// writing is where a new value is written: in a flow collection or in block style, at which indentation a block scalar's
// content and a new collection's entries go, and the style a new string follows.
type writing struct {
	flow   bool
	indent int
	follow style
}

// scalarText returns v, a scalar Value of an Edit, as it is written: the token that goes where the value starts and, for a
// block scalar, the lines of its content, each with its indentation and no line ending.
//
// A string the loader would read as anything but that string (a number, a boolean such as yes or on, a null, a timestamp) is
// written quoted. A string is checked by text: it must be UTF-8 and hold no character that YAML cannot carry unescaped, so no
// control character but the tab and the line break, and none of U+2028, U+2029 and U+FEFF; else it is refused with
// ErrBadEdit. An empty string is written as two single quotes. A string with a line break is a block scalar (| or |-) in
// block style when its lines allow one; else, and always in a flow collection, it is double-quoted with \n and \t escapes.
func (w writing) scalarText(v any) (string, []string, error) {
	switch v := v.(type) {
	case bool:
		return strconv.FormatBool(v), nil, nil
	case int:
		return strconv.Itoa(v), nil, nil
	case int64:
		return strconv.FormatInt(v, 10), nil, nil
	case string:
		return w.stringText(v, false)
	case Quoted:
		return w.stringText(string(v), true)
	case nil:
		return "", nil, fmt.Errorf("%w: a null value is not written", ErrBadEdit)
	}
	return "", nil, fmt.Errorf("%w: a value of type %T is not written", ErrBadEdit, v)
}

// stringText is scalarText for the string s, which is written quoted when quoted is set.
func (w writing) stringText(s string, quoted bool) (string, []string, error) {
	if err := checkText(s); err != nil {
		return "", nil, err
	}
	if strings.Contains(s, "\n") {
		if !w.flow {
			if header, lines, ok := blockText(s, w.indent); ok {
				return header, lines, nil
			}
		}
		return doubleQuoted(s), nil, nil
	}
	switch {
	case w.follow == styleDouble:
		return doubleQuoted(s), nil, nil
	case !quoted && (w.follow == styleNone || w.follow == stylePlain) && plainOK(s, false):
		return s, nil, nil
	}
	return singleQuoted(s), nil, nil
}

// keyText returns key as it is written as a mapping's key: plain when the loader reads it back as key and the key it follows
// (the one it renames, or the last of its mapping) is plain, else quoted as that key is, else single-quoted. A key with a line
// break is refused with ErrBadEdit.
func keyText(key string, follow style) (string, error) {
	if err := checkText(key); err != nil {
		return "", err
	}
	if strings.Contains(key, "\n") {
		return "", fmt.Errorf("%w: a key with a line break is not written", ErrBadEdit)
	}
	switch {
	case follow == styleDouble:
		return doubleQuoted(key), nil
	case follow != styleSingle && plainOK(key, true):
		return key, nil
	}
	return singleQuoted(key), nil
}

// checkText refuses, with ErrBadEdit, a string that is not UTF-8 or holds a character YAML would have to escape or would
// read as a line break: a control character other than the tab and the line feed (the carriage return included, so a text
// with "\r\n" is refused: the caller gives line breaks as "\n"), U+2028, U+2029, or U+FEFF, a byte order mark.
func checkText(s string) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: the text is not UTF-8", ErrBadEdit)
	}
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n':
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			return fmt.Errorf("%w: the text holds the control character %U", ErrBadEdit, r)
		case r == '\u2028' || r == '\u2029' || r == '\ufeff' || r == '\ufffe' || r == '\uffff':
			return fmt.Errorf("%w: the text holds %U", ErrBadEdit, r)
		}
	}
	return nil
}

// plainOK says the string s can be written plain, as a value or, when key is set, as a mapping's key: it holds only letters,
// digits and "._/-", and the loader reads it back as the string s. The loader's own parser decides, not a copy of its rules,
// because YAML 1.1 as the loader reads it takes more for a number, a boolean or a null than a list would hold: 08, 0o7 and
// 1__ are numbers to it, and y, on and Null are a boolean and a null.
func plainOK(s string, key bool) bool {
	if s == "" || (key && (strings.HasPrefix(s, "---") || strings.HasPrefix(s, "..."))) {
		return false // a key at the start of a line would be a separator or a document's end to the reader
	}
	for i := range len(s) {
		if c := s[i]; strings.IndexByte(plainBytes, c) < 0 && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	doc, want := "k: "+s+"\n", map[string]any{"k": s}
	if key {
		doc, want = s+": v\n", map[string]any{s: "v"}
	}
	j, err := sigsyaml.YAMLToJSONStrict([]byte(doc))
	if err != nil {
		return false
	}
	var got map[string]any
	if json.Unmarshal(j, &got) != nil || len(got) != 1 {
		return false
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			return false
		}
	}
	return true
}

// plainBytes are the bytes, beside letters and digits, that a plain scalar an Edit writes may hold.
const plainBytes = "._/-"

// singleQuoted returns s, which has no line break, single-quoted: each ' doubled.
func singleQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// doubleQuoted returns s double-quoted on one line, with \\, \", \n and \t escaped. checkText has refused every other
// character that would need an escape.
func doubleQuoted(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// blockText returns s, which has a line break, as a literal block scalar whose content is indented by indent: its header (|
// when s ends in one line break, |- when it ends in none) and its lines. It reports false when a literal block scalar with
// no indentation indicator cannot hold s: s ends in more than one line break, its first line with text starts with a space
// or a tab, or a line holds only spaces and tabs.
func blockText(s string, indent int) (string, []string, bool) {
	header, body := "|-", s
	if strings.HasSuffix(s, "\n") {
		header, body = "|", strings.TrimSuffix(s, "\n")
	}
	if strings.HasSuffix(body, "\n") {
		return "", nil, false
	}
	lines := strings.Split(body, "\n")
	seenText := false
	for i, l := range lines {
		if l == "" {
			continue
		}
		if strings.TrimLeft(l, " \t") == "" {
			return "", nil, false
		}
		if !seenText && (l[0] == ' ' || l[0] == '\t') {
			return "", nil, false
		}
		seenText = true
		lines[i] = strings.Repeat(" ", indent) + l
	}
	if !seenText {
		return "", nil, false
	}
	return header, lines, true
}

// flowText returns v, a Value of an Edit, written in flow style on one line: a Map as {k: v, ...}, a sequence as [a, ...],
// a scalar as scalarText writes it in a flow collection.
func (w writing) flowText(v any) (string, error) {
	w.flow = true
	inner := writing{flow: true}
	switch v := v.(type) {
	case Map:
		if err := checkKeys(v); err != nil {
			return "", err
		}
		parts := make([]string, len(v))
		for i, p := range v {
			k, err := keyText(p.Key, styleNone)
			if err != nil {
				return "", err
			}
			val, err := inner.flowText(p.Value)
			if err != nil {
				return "", err
			}
			parts[i] = k + ": " + val
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			val, err := inner.flowText(item)
			if err != nil {
				return "", err
			}
			parts[i] = val
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	}
	token, _, err := w.scalarText(v)
	return token, err
}

// entryLines returns the entry key: v of a block mapping whose keys are indented by indent, as lines with no line ending: a
// scalar on the key's line (a block scalar's content below it, indented two more), a Map's entries and a sequence's items
// on the lines below, indented two more; an empty Map or sequence as {} or [].
func (w writing) entryLines(key string, follow style, v any, indent int) ([]string, error) {
	k, err := keyText(key, follow)
	if err != nil {
		return nil, err
	}
	head := strings.Repeat(" ", indent) + k + ":"
	inner := writing{}
	switch v := v.(type) {
	case Map:
		if err := checkKeys(v); err != nil {
			return nil, err
		}
		if len(v) == 0 {
			return []string{head + " {}"}, nil
		}
		lines := []string{head}
		for _, p := range v {
			more, err := inner.entryLines(p.Key, styleNone, p.Value, indent+2)
			if err != nil {
				return nil, err
			}
			lines = append(lines, more...)
		}
		return lines, nil
	case []any:
		if len(v) == 0 {
			return []string{head + " []"}, nil
		}
		lines := []string{head}
		for _, item := range v {
			more, err := inner.itemLines(item, indent+2, 2)
			if err != nil {
				return nil, err
			}
			lines = append(lines, more...)
		}
		return lines, nil
	}
	w.indent = indent + 2
	token, body, err := w.scalarText(v)
	if err != nil {
		return nil, err
	}
	return append([]string{head + " " + token}, body...), nil
}

// itemLines returns v as an item of a block sequence whose dashes are indented by dash, with its content offset columns
// after the dash: a scalar after the dash, a Map's first entry after the dash and the rest below it, a sequence's first item
// likewise; an empty Map or sequence as {} or [].
func (w writing) itemLines(v any, dash, offset int) ([]string, error) {
	lead := strings.Repeat(" ", dash) + "-" + strings.Repeat(" ", offset-1)
	inner := writing{}
	var lines []string
	switch v := v.(type) {
	case Map:
		if err := checkKeys(v); err != nil {
			return nil, err
		}
		if len(v) == 0 {
			return []string{lead + "{}"}, nil
		}
		for _, p := range v {
			more, err := inner.entryLines(p.Key, styleNone, p.Value, dash+offset)
			if err != nil {
				return nil, err
			}
			lines = append(lines, more...)
		}
	case []any:
		if len(v) == 0 {
			return []string{lead + "[]"}, nil
		}
		for _, item := range v {
			more, err := inner.itemLines(item, dash+offset, 2)
			if err != nil {
				return nil, err
			}
			lines = append(lines, more...)
		}
	default:
		w.indent = dash + offset
		token, body, err := w.scalarText(v)
		if err != nil {
			return nil, err
		}
		return append([]string{lead + token}, body...), nil
	}
	lines[0] = lead + lines[0][dash+offset:]
	return lines, nil
}

// checkKeys refuses, with ErrBadEdit, a Map that holds a key twice.
func checkKeys(m Map) error {
	seen := make(map[string]bool, len(m))
	for _, p := range m {
		if seen[p.Key] {
			return fmt.Errorf("%w: the key %s is given twice", ErrBadEdit, quoted(p.Key))
		}
		seen[p.Key] = true
	}
	return nil
}

// span is where a scalar is written in the file. For a plain or quoted scalar, from and to are its first byte and the byte
// after its last, and body is 0. For a block scalar, from and to are its header (| or > and its indicators), and body is the
// last line of its content, or 0 when it has none.
type span struct {
	from, to pos
	body     int
	// indent is the indentation of a block scalar's content, when it has some.
	indent int
}

// scalarSpan returns where the scalar n is written. Its end is found by scanning its own style: a plain scalar is its value
// on one line, a quoted one runs to its closing quote (over lines too), and a block scalar's content runs while its lines
// are blank or indented as much as its first line with text. It refuses, with ErrNotLocal, a scalar with an anchor or a
// tag, a plain scalar over several lines, a block scalar with an indentation indicator, a null with no text, and a scalar
// the text does not show where the parser places it.
func (d *editDoc) scalarSpan(n *yaml.Node) (span, error) {
	switch {
	case n.Kind != yaml.ScalarNode:
		return span{}, fmt.Errorf("%w: not a scalar", ErrNotLocal)
	case n.Anchor != "" || n.Style&yaml.TaggedStyle != 0:
		return span{}, fmt.Errorf("%w: a scalar with an anchor or a tag", ErrNotLocal)
	case implicitNull(n):
		return span{}, fmt.Errorf("%w: a null with no text", ErrNotLocal)
	}
	p, err := d.at(n.Line, n.Column)
	if err != nil {
		return span{}, err
	}
	line := d.f.content(p.line)
	switch styleOf(n) {
	case stylePlain:
		if strings.Contains(n.Value, "\n") || !bytes.HasPrefix(line[p.col:], []byte(n.Value)) {
			return span{}, fmt.Errorf("%w: a plain scalar the text does not hold on one line", ErrNotLocal)
		}
		return span{from: p, to: pos{p.line, p.col + len(n.Value)}}, nil
	case styleSingle, styleDouble:
		return d.quotedSpan(p, styleOf(n) == styleDouble)
	}
	return d.blockSpan(p, n.Value)
}

// quotedSpan returns the span of the quoted scalar that starts at p, double-quoted when double is set: it ends after the
// first quote that no escape takes (two single quotes in single quotes, \" in double quotes), on its line or a later one of
// the document.
func (d *editDoc) quotedSpan(p pos, double bool) (span, error) {
	q := byte('\'')
	if double {
		q = '"'
	}
	if c := d.f.content(p.line); p.col >= len(c) || c[p.col] != q {
		return span{}, fmt.Errorf("%w: a quoted scalar the text does not start where the parser places it", ErrNotLocal)
	}
	col := p.col + 1
	for l := p.line; l <= d.last; l, col = l+1, 0 {
		c := d.f.content(l)
		for i := col; i < len(c); i++ {
			switch {
			case double && c[i] == '\\':
				i++
			case c[i] == q && !double && i+1 < len(c) && c[i+1] == q:
				i++
			case c[i] == q:
				return span{from: p, to: pos{l, i + 1}}, nil
			}
		}
	}
	return span{}, fmt.Errorf("%w: a quoted scalar with no end in its document", ErrNotLocal)
}

// blockSpan returns the span of the block scalar whose header starts at p and whose value is value. Its content is the lines
// after the header up to the last one with text that is indented at least as much as the first one with text; blank lines
// after it are not part of the span. A value with no text but line breaks has no content line.
func (d *editDoc) blockSpan(p pos, value string) (span, error) {
	c := d.f.content(p.line)
	if p.col >= len(c) || (c[p.col] != '|' && c[p.col] != '>') {
		return span{}, fmt.Errorf("%w: a block scalar the text does not start where the parser places it", ErrNotLocal)
	}
	end := p.col + 1
	for ; end < len(c) && end <= p.col+2 && strings.IndexByte("+-123456789", c[end]) >= 0; end++ {
		if c[end] >= '1' && c[end] <= '9' {
			return span{}, fmt.Errorf("%w: a block scalar with an indentation indicator", ErrNotLocal)
		}
	}
	s := span{from: p, to: pos{p.line, end}}
	if strings.Trim(value, "\n") == "" {
		return s, nil
	}
	indent := -1
	for l := p.line + 1; l <= d.last; l++ {
		line := d.f.content(l)
		n := leadingSpaces(line)
		if len(bytes.TrimLeft(line, " \t")) == 0 {
			continue // blank: part of the scalar if a line with text follows
		}
		if indent < 0 {
			indent = n
		}
		if n < indent {
			break
		}
		s.body = l
	}
	if s.body == 0 {
		return span{}, fmt.Errorf("%w: a block scalar with no content the text shows", ErrNotLocal)
	}
	s.indent = indent
	return s, nil
}

// leadingSpaces returns the number of spaces line starts with.
func leadingSpaces(line []byte) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

// implicitNull says n is a null written as nothing: a key or a dash with no value after it.
func implicitNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Value == "" && n.Style == 0 && n.Tag == "!!null"
}
