package authoring

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/agentkourier/agent-kourier/internal/config"
)

// The errors of an Edit. Either way the text is returned as it was given.
var (
	// ErrNotLocal is wrapped by the error of an edit that cannot be made in the text by changing only what it names: the place
	// cannot be found with certainty (an anchor, an alias, a tag or a merge key on the way, a flow collection over several
	// lines, a document that does not parse), or the text that the splice gives does not read, to the loader, as the old
	// document with only that change, or loses or changes a comment. The change can still be made by hand, in the YAML
	// itself.
	ErrNotLocal = errors.New("the edit cannot be made in place")
	// ErrBadEdit is wrapped by the error of an edit that does not fit the document: the path is not in it, a key it would add
	// or rename to is there already (as the loader reads keys: "true" is there beside "yes"), a value is not one an Edit
	// writes.
	ErrBadEdit = errors.New("the edit does not fit the document")
)

// Op is what an Edit does.
type Op int

// The operations of an Edit.
const (
	// SetScalar sets the scalar at Path to Value, a scalar.
	SetScalar Op = iota + 1
	// AddEntry adds Key with Value to the mapping at Path, after its last entry.
	AddEntry
	// RenameEntry gives the entry at Path, a path that ends in a key, the key Key, keeping its value and its place.
	RenameEntry
	// RemoveEntry removes the entry at Path, a path that ends in a key.
	RemoveEntry
	// AppendItem appends Value to the sequence at Path.
	AppendItem
	// RemoveItem removes the item at Path, a path that ends in an index.
	RemoveItem
	// MoveItem moves the item at Path, a path that ends in an index, to Value, the index just before or just after its own: the two
	// items change places.
	MoveItem
)

// FlowMove is why an item of a flow sequence ([a, b]) is not moved (MoveItem), in the words of the error that refuses it: a flow
// sequence's items share its lines, which a move does not cut.
const FlowMove = "write the list one item per line to move its items"

// String returns the operation's name.
func (o Op) String() string {
	switch o {
	case SetScalar:
		return "set"
	case AddEntry:
		return "add entry"
	case RenameEntry:
		return "rename entry"
	case RemoveEntry:
		return "remove entry"
	case AppendItem:
		return "append item"
	case RemoveItem:
		return "remove item"
	case MoveItem:
		return "move item"
	}
	return "op " + strconv.Itoa(int(o))
}

// Edit is one change to one document of a config file, made in the file's text so that every byte it does not change stays
// as it was: comments, quoting, indentation, line endings and the other documents.
//
// Value is a string, a Quoted, a bool, an int or an int64, or, for AddEntry and AppendItem, also a Map or a []any of these.
// How a new value is written:
//   - A string follows the token it replaces, or its last sibling: plain when that one is plain and the loader reads the
//     string back unchanged, double-quoted when that one is, else single-quoted (two single quotes for an empty string).
//     A Quoted is never plain. A string with a line break is a literal block scalar (| or |-) in block style when its
//     lines allow one, else double-quoted on one line; the block's header goes after its key's colon when the old value
//     was alone on the line below the key. A string that is not UTF-8, or holds a control character other than the tab
//     and the line feed, is refused with ErrBadEdit.
//   - A key with no value ("channel:") can be set: the value is written after its colon.
//   - A new entry or item takes its siblings' indentation, and a new item their offset after the dash; in a flow collection
//     on one line it is written in flow style after the last one, as ", key: value". A new Map or sequence in block style is
//     written in block style, two more spaces in, and in flow style inside a flow collection or as an item after an item in
//     flow style; an empty one as {} or [].
//
// A move swaps the lines of the two items, each from its dash's line to the line its value ends on, what is on those lines included;
// the lines between the two (blank, or comments) stay where they are, and so does each line ending, by its place in the file.
//
// What is kept: a comment on the line of a scalar that is set or of a key that is renamed stays. A removal deletes none of
// the file's comments: a comment line inside what is removed stays where it is, and a comment that ended a removed line stays
// as a line of its own, at that line's indentation. Removing the last entry of a block mapping, or the last item of a block
// sequence, writes {} or [] after its key, which keeps the value an empty mapping or sequence. Lines that are written take the
// line ending of the line they follow (else the file's first, else "\n"), and a file with no line break at its end keeps
// none.
//
// What is refused with ErrNotLocal: a path through an alias, or a node with an anchor or a tag; a document with a merge key
// (<<), a tagged key or a complex key, or with two keys of a mapping that the loader reads
// as one JSON key (1 and '1'); a flow collection over several lines; a plain scalar over several lines; a
// block scalar with an indentation indicator; moving an item of a flow sequence (FlowMove); adding to, or appending to, a key with no
// value; removing the first entry of a
// mapping that starts on its item's dash line ("- type: ..."); emptying a collection that is not a key's value; an item of a
// block sequence that does not start on its dash's line; a key not at the start of its line; a document the reader refuses or
// that does not parse, with a carriage return that does not end a line, a byte order mark, or a YAML line break other than
// "\n"; and any splice whose result the loader does not read as the old document with the change made, or that would change
// how the file splits into documents.
type Edit struct {
	// Op is what the edit does.
	Op Op
	// Document is the document's number in the file, as config.Documents numbers it.
	Document int
	// Path is written as validation problems write it: "spec.chat.triggers[0].match.action". It names the scalar for
	// SetScalar, the mapping for AddEntry, the entry for RenameEntry and RemoveEntry, the sequence for AppendItem and the item
	// for RemoveItem and MoveItem. The empty path is the document's root.
	Path string
	// Key is the new entry's key for AddEntry and the new key for RenameEntry.
	Key string
	// Value is the new value for SetScalar, AddEntry and AppendItem, and for MoveItem the index the item moves to, an int or an
	// int64.
	Value any
}

// Apply returns text, a config file, with the edit made. Before it returns, it proves the result: the loader reads the
// edited document as the old one with the edit applied to its value, the edited document has the same comments, every byte
// of the file outside the edited document is as it was, and the file splits into the same documents. An edit that leaves
// the loader's value as it was (a scalar set to its own value, a key renamed to itself) returns text unchanged.
//
// On an error, wrapping ErrNotLocal or ErrBadEdit, and on an edit that changes nothing, it returns text itself, the same
// slice. Otherwise it returns a new slice. It never changes text's bytes.
func (e Edit) Apply(text []byte) ([]byte, error) {
	out, err := e.apply(text)
	if err != nil {
		return text, fmt.Errorf("%s at %s in document %d: %w", e.Op, quoted(e.Path), e.Document, err)
	}
	return out, nil
}

// apply is Apply, with an error that does not name the edit.
func (e Edit) apply(text []byte) ([]byte, error) {
	if err := e.check(); err != nil {
		return nil, err
	}
	path := steps(e.Path)
	if formatPath(path) != e.Path {
		return nil, fmt.Errorf("%w: %s is not a path", ErrBadEdit, quoted(e.Path))
	}
	d, err := openDocument(text, e.Document)
	if err != nil {
		return nil, err
	}
	chain, err := walk(d.root, path)
	if err != nil {
		return nil, err
	}
	if err := e.fits(chain); err != nil {
		return nil, err
	}
	old, err := decodeJSON(d.json)
	if err != nil {
		return nil, err
	}
	want, err := decodeJSON(d.json)
	if err != nil {
		return nil, err
	}
	if want, err = e.onValue(want, path); err != nil {
		return nil, err
	}
	if reflect.DeepEqual(old, want) {
		return text, nil
	}
	splices, err := d.plan(e, chain)
	if err != nil {
		return nil, err
	}
	out, err := apply(text, splices)
	if err != nil {
		return nil, err
	}
	if err := d.prove(out, want); err != nil {
		return nil, err
	}
	return out, nil
}

// check refuses, with ErrBadEdit, an edit whose operation is unknown or whose value or key that operation cannot take.
func (e Edit) check() error {
	switch e.Op {
	case SetScalar:
		switch e.Value.(type) {
		case string, Quoted, bool, int, int64:
			return nil
		}
		return fmt.Errorf("%w: a scalar is set to a string, a bool or an integer, not %T", ErrBadEdit, e.Value)
	case AddEntry, AppendItem:
		return checkValue(e.Value)
	case RenameEntry, RemoveEntry, RemoveItem:
		return nil
	case MoveItem:
		if _, ok := itemIndex(e.Value); !ok {
			return fmt.Errorf("%w: an item is moved to an index, a whole number from 0, not %T %v", ErrBadEdit, e.Value, e.Value)
		}
		return nil
	}
	return fmt.Errorf("%w: unknown operation %d", ErrBadEdit, int(e.Op))
}

// itemIndex returns v, the Value of a MoveItem, as an index, and whether it is one: an int or an int64 from 0 to math.MaxInt32, past
// which no list has an item. It returns 0 and false for any other value.
func itemIndex(v any) (int, bool) {
	switch v := v.(type) {
	case int:
		if v < 0 || v > math.MaxInt32 {
			return 0, false
		}
		return v, true
	case int64:
		if v < 0 || v > math.MaxInt32 {
			return 0, false
		}
		return int(v), true
	}
	return 0, false
}

// checkValue refuses, with ErrBadEdit, a value that holds a type an Edit does not write, or a Map with a key twice.
func checkValue(v any) error {
	switch v := v.(type) {
	case string, Quoted, bool, int, int64:
		return nil
	case Map:
		if err := checkKeys(v); err != nil {
			return err
		}
		for _, p := range v {
			if err := checkValue(p.Value); err != nil {
				return err
			}
		}
		return nil
	case []any:
		for _, item := range v {
			if err := checkValue(item); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("%w: a value of type %T is not written", ErrBadEdit, v)
}

// fits refuses, with ErrBadEdit, an edit whose path names a node the operation does not take: SetScalar takes a scalar that
// is not the root, AddEntry a mapping, AppendItem a sequence, RenameEntry and RemoveEntry a mapping's value, RemoveItem a
// sequence's item, and MoveItem a sequence's item and the index of the item just before or just after it. A key with no value, for AddEntry and AppendItem, is refused with ErrNotLocal: it has no place to add to.
func (e Edit) fits(chain []reached) error {
	r := chain[len(chain)-1]
	var ok bool
	switch e.Op {
	case SetScalar:
		ok = r.parent != nil && r.node.Kind == yaml.ScalarNode
	case AddEntry, AppendItem:
		if implicitNull(r.node) {
			return fmt.Errorf("%w: a key with no value", ErrNotLocal)
		}
		ok = (e.Op == AddEntry && r.node.Kind == yaml.MappingNode) || (e.Op == AppendItem && r.node.Kind == yaml.SequenceNode)
		if ok && e.Op == AddEntry && hasKey(r.node, e.Key, nil) {
			return fmt.Errorf("%w: the key %s is there", ErrBadEdit, quoted(e.Key))
		}
	case RenameEntry, RemoveEntry:
		ok = r.key != nil
		if ok && e.Op == RenameEntry && hasKey(r.parent, e.Key, r.key) {
			return fmt.Errorf("%w: the key %s is there", ErrBadEdit, quoted(e.Key))
		}
	case RemoveItem:
		ok = r.parent != nil && r.parent.Kind == yaml.SequenceNode
	case MoveItem:
		ok = r.parent != nil && r.parent.Kind == yaml.SequenceNode
		if to, _ := itemIndex(e.Value); ok && ((to != r.index-1 && to != r.index+1) || to >= len(r.parent.Content)) {
			return fmt.Errorf("%w: an item moves to the place just before or just after its own, in its list, not to %d", ErrBadEdit, to)
		}
	}
	if !ok {
		return fmt.Errorf("%w: the path does not name what the operation takes", ErrBadEdit)
	}
	return nil
}

// hasKey says the mapping m has a key whose text is key, other than but.
func hasKey(m *yaml.Node, key string, but *yaml.Node) bool {
	for i := 0; i < len(m.Content); i += 2 {
		if m.Content[i] != but && m.Content[i].Value == key {
			return true
		}
	}
	return false
}

// formatPath writes path as steps reads it, so that a path steps does not read to its end can be told.
func formatPath(path []step) string {
	var b strings.Builder
	for i, s := range path {
		switch {
		case s.key == "":
			b.WriteString("[" + strconv.Itoa(s.index) + "]")
		case i > 0:
			b.WriteString("." + s.key)
		default:
			b.WriteString(s.key)
		}
	}
	return b.String()
}

// pos is a place in the file: a line from 1 and a byte offset in it from 0.
type pos struct {
	line, col int
}

// fileLines is a file's text cut into lines. A line's content leaves out its line ending, "\n" or "\r\n".
type fileLines struct {
	src    []byte
	starts []int
}

// newFileLines cuts src into lines. Text after the last "\n" is a line; a file that ends in "\n" has no empty line after it.
func newFileLines(src []byte) fileLines {
	starts := []int{0}
	for i, b := range src {
		if b == '\n' && i+1 < len(src) {
			starts = append(starts, i+1)
		}
	}
	return fileLines{src: src, starts: starts}
}

// count returns the number of lines.
func (f fileLines) count() int { return len(f.starts) }

// start returns the offset of line l's first byte.
func (f fileLines) start(l int) int { return f.starts[l-1] }

// next returns the offset of the byte after line l and its line ending.
func (f fileLines) next(l int) int {
	if l < len(f.starts) {
		return f.starts[l]
	}
	return len(f.src)
}

// content returns line l without its line ending.
func (f fileLines) content(l int) []byte {
	line := f.src[f.start(l):f.next(l)]
	if trimmed, ok := bytes.CutSuffix(line, []byte("\n")); ok {
		line, _ = bytes.CutSuffix(trimmed, []byte("\r"))
	}
	return line
}

// eol returns line l's line ending: "\n", "\r\n", or "" for a last line with none.
func (f fileLines) eol(l int) string {
	return string(f.src[f.start(l)+len(f.content(l)) : f.next(l)])
}

// editDoc is the document an Edit changes, with the file it is in.
type editDoc struct {
	f fileLines
	// first and last are the file's lines the document takes.
	first, last int
	// n is the document's number.
	n int
	// doc is the parsed document, which holds comments the root may not, and root its content.
	doc, root *yaml.Node
	// json is the loader's value of the document, as JSON.
	json []byte
	// cursors holds, by line of the file, the last column that at found on it, so that finding the columns of a long line
	// one after another reads it once.
	cursors map[int]lineCursor
}

// lineCursor is a column of a line and the offset of its first byte in the line. On a line of ASCII alone a column's offset is
// the column less one, with no reading.
type lineCursor struct {
	ascii       bool
	column, off int
}

// openDocument returns the document number n of text, parsed, refusing one whose places in the text cannot be trusted.
func openDocument(text []byte, n int) (*editDoc, error) {
	var doc *config.Document
	docs := config.Documents(text)
	for i := range docs {
		if docs[i].N == n {
			doc = &docs[i]
		}
	}
	switch {
	case doc == nil:
		return nil, fmt.Errorf("%w: the file has no document %d", ErrBadEdit, n)
	case doc.Err != nil:
		return nil, fmt.Errorf("%w: the reader refuses the document: %w", ErrNotLocal, doc.Err)
	case bytes.Contains(doc.Data, []byte("\r")):
		return nil, fmt.Errorf("%w: a carriage return that does not end a line", ErrNotLocal)
	case bytes.Contains(doc.Data, []byte("\ufeff")):
		return nil, fmt.Errorf("%w: a byte order mark", ErrNotLocal)
	case bytes.Contains(doc.Data, []byte("\u0085")) || bytes.Contains(doc.Data, []byte("\u2028")) || bytes.Contains(doc.Data, []byte("\u2029")):
		return nil, fmt.Errorf("%w: a line break other than a line feed", ErrNotLocal)
	}
	d := &editDoc{f: newFileLines(text), first: doc.Line, last: doc.Line + bytes.Count(doc.Data, []byte("\n")) - 1, n: n, cursors: map[int]lineCursor{}}
	// Every place below is found in the file's lines from the parser's places in Data, so the two must hold the same lines.
	// The reader changes only CRLF to LF, which content leaves out too, so no input fails this today: it guards against a
	// reader that changed more, which would put every splice on the wrong bytes.
	if d.last > d.f.count() {
		return nil, fmt.Errorf("%w: the document's lines are not the file's", ErrNotLocal)
	}
	for i, line := range bytes.SplitAfter(doc.Data, []byte("\n")) {
		if len(line) > 0 && (d.first+i > d.last || !bytes.Equal(bytes.TrimSuffix(line, []byte("\n")), d.f.content(d.first+i))) {
			return nil, fmt.Errorf("%w: the document's lines are not the file's", ErrNotLocal)
		}
	}
	if d.doc, d.root = parseEditable(doc.Data); d.root == nil {
		return nil, fmt.Errorf("%w: the document does not parse", ErrNotLocal)
	}
	if err := distinctKeys(d.root); err != nil {
		return nil, err
	}
	j, err := sigsyaml.YAMLToJSONStrict(doc.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: the loader does not read the document: %w", ErrNotLocal, err)
	}
	d.json = j
	return d, nil
}

// parseEditable parses data, a document, as parse does, and returns the document node too, which holds the comments before
// and after the root that the root does not.
func parseEditable(data []byte) (doc, root *yaml.Node) {
	var d yaml.Node
	if yaml.Unmarshal(data, &d) != nil {
		return nil, nil
	}
	if key, _ := repeatedKey(&d); key > 0 {
		return nil, nil
	}
	if len(d.Content) == 0 {
		return &d, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
	}
	return &d, d.Content[0]
}

// at returns the place in the file of line and column, from 1, as the parser counts them in the document: lines from the
// document's first, columns in characters. A line is read on from the last column found on it when column is not before
// that one, so finding the columns of a line in order reads it once; a line of ASCII alone is not read at all.
func (d *editDoc) at(line, column int) (pos, error) {
	l := d.first - 1 + line
	if line < 1 || l > d.last || column < 1 {
		return pos{}, fmt.Errorf("%w: a place outside the document", ErrNotLocal)
	}
	c := d.f.content(l)
	cur, ok := d.cursors[l]
	if !ok {
		cur = lineCursor{ascii: isASCII(c), column: 1}
		d.cursors[l] = cur
	}
	if cur.ascii {
		if column-1 > len(c) {
			return pos{}, fmt.Errorf("%w: a place outside its line", ErrNotLocal)
		}
		return pos{l, column - 1}, nil
	}
	if column < cur.column {
		cur = lineCursor{column: 1}
	}
	off := cur.off
	for range column - cur.column {
		if off >= len(c) {
			return pos{}, fmt.Errorf("%w: a place outside its line", ErrNotLocal)
		}
		_, size := utf8.DecodeRune(c[off:])
		off += size
	}
	d.cursors[l] = lineCursor{column: column, off: off}
	return pos{l, off}, nil
}

// isASCII says b holds no byte past 0x7f.
func isASCII(b []byte) bool {
	for _, c := range b {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// atNode returns the place of n.
func (d *editDoc) atNode(n *yaml.Node) (pos, error) { return d.at(n.Line, n.Column) }

// offset returns p as an offset in the file.
func (d *editDoc) offset(p pos) int { return d.f.start(p.line) + p.col }

// reached is a node that a path reaches, with what holds it.
type reached struct {
	node *yaml.Node
	// parent is the mapping or sequence that holds node, nil for the document's root.
	parent *yaml.Node
	// key is node's key when parent is a mapping.
	key *yaml.Node
	// index is node's index in parent.Content.
	index int
}

// walk returns the nodes path reaches from root, root first. It refuses, with ErrNotLocal, an alias, an anchor or a tag on
// any of them or their keys; and, with ErrBadEdit, a part of
// the path the document does not have.
func walk(root *yaml.Node, path []step) ([]reached, error) {
	chain := []reached{{node: root}}
	if err := plainNode(root); err != nil {
		return nil, err
	}
	for _, s := range path {
		cur, next := chain[len(chain)-1].node, reached{index: -1}
		switch {
		case cur.Kind == yaml.MappingNode && s.key != "":
			for i := 0; i+1 < len(cur.Content); i += 2 {
				if cur.Content[i].Value == s.key {
					next = reached{node: cur.Content[i+1], parent: cur, key: cur.Content[i], index: i + 1}
					break
				}
			}
			if next.node == nil {
				return nil, fmt.Errorf("%w: no key %s", ErrBadEdit, quoted(s.key))
			}
			if err := plainNode(next.key); err != nil {
				return nil, err
			}
		case cur.Kind == yaml.SequenceNode && s.key == "":
			if s.index >= len(cur.Content) {
				return nil, fmt.Errorf("%w: no item %d", ErrBadEdit, s.index)
			}
			next = reached{node: cur.Content[s.index], parent: cur, index: s.index}
		default:
			return nil, fmt.Errorf("%w: the path goes on past a value that does not hold it", ErrBadEdit)
		}
		if err := plainNode(next.node); err != nil {
			return nil, err
		}
		chain = append(chain, next)
	}
	return chain, nil
}

// plainNode refuses, with ErrNotLocal, an alias and a node with an anchor or a tag.
func plainNode(n *yaml.Node) error {
	switch {
	case n.Kind == yaml.AliasNode:
		return fmt.Errorf("%w: an alias", ErrNotLocal)
	case n.Anchor != "":
		return fmt.Errorf("%w: an anchor", ErrNotLocal)
	case n.Style&yaml.TaggedStyle != 0:
		return fmt.Errorf("%w: a tag", ErrNotLocal)
	}
	return nil
}

// distinctKeys refuses, with ErrNotLocal, a document the loader's value of which is not certain: one where a mapping has two
// keys that are different YAML values but the same JSON key, such as 1 and '1', or 0 and .0. The loader turns each key into a
// string, and which of the two values it keeps then depends on the order of a Go map, so neither the old value nor the edited
// one could be held to the other. A merge key, a tagged key or a complex key anywhere in the document is refused too: the keys
// a merge brings and a tag's value are not read here, and the loader reads no complex key.
func distinctKeys(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind == yaml.ScalarNode && k.ShortTag() == "!!merge" {
				return fmt.Errorf("%w: a merge key", ErrNotLocal)
			}
			s, ok := loaderKey(k)
			if !ok {
				return fmt.Errorf("%w: a key the loader's string of which is not read here", ErrNotLocal)
			}
			if seen[s] {
				return fmt.Errorf("%w: two keys the loader reads as %s", ErrNotLocal, quoted(s))
			}
			seen[s] = true
		}
	}
	for _, c := range n.Content {
		if err := distinctKeys(c); err != nil {
			return err
		}
	}
	return nil
}

// yaml11Nulls are the plain scalars YAML 1.1 reads as a null, from resolveMapList in go.yaml.in/yaml/v2's resolve.go (v2.4.4).
var yaml11Nulls = map[string]bool{"": true, "~": true, "null": true, "Null": true, "NULL": true}

// loaderKey returns the JSON key the loader makes of the mapping key k (sigs.k8s.io/yaml turns a string, number or boolean
// key into a string), and false for a key it does not read as one here: not a scalar, tagged, or a null. A quoted key is its
// text. A plain key is its text unless YAML 1.1 reads it as another value, which go.yaml.in/yaml/v2's resolver (resolve.go,
// v2.4.4) does only for a scalar that starts with one of "+-.0123456789yYnNtTfFoO~": of those starting with a letter or ~,
// only the booleans of yaml11Bools and the nulls of yaml11Nulls; a key that starts with a sign, a dot or a digit is read by
// the loader itself.
func loaderKey(k *yaml.Node) (string, bool) {
	switch {
	case k.Kind != yaml.ScalarNode || k.Style&yaml.TaggedStyle != 0:
		return "", false
	case k.Style != 0:
		return k.Value, true
	case yaml11Nulls[k.Value]:
		return "", false
	}
	if b, ok := yaml11Bools[k.Value]; ok {
		return strconv.FormatBool(b), true
	}
	if strings.IndexByte("+-.0123456789", k.Value[0]) < 0 {
		return k.Value, true
	}
	j, err := sigsyaml.YAMLToJSONStrict([]byte(k.Value + ": 0\n"))
	var m map[string]any
	if err != nil || json.Unmarshal(j, &m) != nil || len(m) != 1 {
		return "", false
	}
	for s := range m {
		return s, true
	}
	return "", false
}

// onValue returns doc, the loader's value of the document, with the edit made to it at path: what the edited text must read
// as. A key to add or rename to that the loader's mapping has is ErrBadEdit. Any other failure means the loader's value and
// the node tree disagree on the path (a key YAML 1.1 reads as a boolean, say), and is refused with ErrNotLocal.
func (e Edit) onValue(doc any, path []step) (any, error) {
	var fn func(any) (any, error)
	at := path
	switch e.Op {
	case SetScalar:
		fn = func(old any) (any, error) {
			switch old.(type) {
			case map[string]any, []any:
				return nil, errors.New("not a scalar")
			}
			return jsonValue(e.Value), nil
		}
	case AddEntry:
		fn = func(v any) (any, error) {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, errors.New("not a mapping")
			}
			if _, ok := m[e.Key]; ok {
				return nil, fmt.Errorf("%w: %s", errKeyThere, quoted(e.Key))
			}
			m[e.Key] = jsonValue(e.Value)
			return m, nil
		}
	case AppendItem:
		fn = func(v any) (any, error) {
			s, ok := v.([]any)
			if !ok {
				return nil, errors.New("not a sequence")
			}
			return append(s, jsonValue(e.Value)), nil
		}
	default:
		if len(path) == 0 {
			return nil, fmt.Errorf("%w: the path names no entry or item", ErrBadEdit)
		}
		last := path[len(path)-1]
		at = path[:len(path)-1]
		fn = func(v any) (any, error) { return e.onParent(v, last) }
	}
	out, err := update(doc, at, fn)
	switch {
	case errors.Is(err, errKeyThere):
		return nil, fmt.Errorf("%w: %w", ErrBadEdit, err)
	case err != nil:
		return nil, fmt.Errorf("%w: the loader's value: %w", ErrNotLocal, err)
	}
	return out, nil
}

// errKeyThere is the error of an AddEntry or a RenameEntry to a key the mapping has as the loader reads it, though it is
// written otherwise ("true" beside "yes", "1" beside "0x1"): the key is there, as when it is written the same.
var errKeyThere = errors.New("the mapping has the key, as the loader reads it")

// onParent makes a rename, a removal or a move to v, the mapping or sequence that holds the entry or item last names.
func (e Edit) onParent(v any, last step) (any, error) {
	switch e.Op {
	case RenameEntry, RemoveEntry:
		m, ok := v.(map[string]any)
		if !ok || last.key == "" {
			return nil, errors.New("not an entry")
		}
		value, ok := m[last.key]
		if !ok {
			return nil, fmt.Errorf("no key %s", quoted(last.key))
		}
		delete(m, last.key)
		if e.Op == RenameEntry {
			if _, ok := m[e.Key]; ok {
				return nil, fmt.Errorf("%w: %s", errKeyThere, quoted(e.Key))
			}
			m[e.Key] = value
		}
		return m, nil
	case RemoveItem:
		s, ok := v.([]any)
		if !ok || last.key != "" || last.index >= len(s) {
			return nil, errors.New("not an item")
		}
		return slices.Delete(s, last.index, last.index+1), nil
	case MoveItem:
		s, ok := v.([]any)
		to, _ := itemIndex(e.Value)
		if !ok || last.key != "" || last.index >= len(s) || to >= len(s) {
			return nil, errors.New("not an item")
		}
		s[last.index], s[to] = s[to], s[last.index]
		return s, nil
	}
	return nil, fmt.Errorf("unknown operation %d", int(e.Op))
}

// update returns v with fn applied to the value path names in it.
func update(v any, path []step, fn func(any) (any, error)) (any, error) {
	if len(path) == 0 {
		return fn(v)
	}
	s := path[0]
	switch c := v.(type) {
	case map[string]any:
		child, ok := c[s.key]
		if !ok || s.key == "" {
			return nil, fmt.Errorf("no key %s", quoted(s.key))
		}
		out, err := update(child, path[1:], fn)
		if err != nil {
			return nil, err
		}
		c[s.key] = out
		return c, nil
	case []any:
		if s.key != "" || s.index >= len(c) {
			return nil, fmt.Errorf("no item %d", s.index)
		}
		out, err := update(c[s.index], path[1:], fn)
		if err != nil {
			return nil, err
		}
		c[s.index] = out
		return c, nil
	}
	return nil, errors.New("the path goes on past a scalar")
}

// jsonValue returns v, a Value of an Edit that check has taken, as decodeJSON gives it.
func jsonValue(v any) any {
	switch v := v.(type) {
	case Quoted:
		return string(v)
	case int:
		return json.Number(strconv.Itoa(v))
	case int64:
		return json.Number(strconv.FormatInt(v, 10))
	case Map:
		m := make(map[string]any, len(v))
		for _, p := range v {
			m[p.Key] = jsonValue(p.Value)
		}
		return m
	case []any:
		s := make([]any, len(v))
		for i, item := range v {
			s[i] = jsonValue(item)
		}
		return s
	}
	return v
}

// decodeJSON decodes j, keeping numbers as their text.
func decodeJSON(j []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(j))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%w: the loader's value: %w", ErrNotLocal, err)
	}
	return v, nil
}

// splice replaces the file's bytes from from to to with text.
type splice struct {
	from, to int
	text     string
}

// apply returns text with splices made. Two splices that overlap are refused.
func apply(text []byte, splices []splice) ([]byte, error) {
	slices.SortStableFunc(splices, func(a, b splice) int {
		if a.from != b.from {
			return a.from - b.from
		}
		return a.to - b.to
	})
	var out bytes.Buffer
	at := 0
	for _, s := range splices {
		if s.from < at || s.to < s.from || s.to > len(text) {
			return nil, fmt.Errorf("%w: the edit's changes overlap", ErrNotLocal)
		}
		out.Write(text[at:s.from])
		out.WriteString(s.text)
		at = s.to
	}
	out.Write(text[at:])
	return out.Bytes(), nil
}

// prove refuses, with ErrNotLocal, out, the file with the edit made to d, unless every byte of the file outside d's lines is
// as it was, the file still splits into the same documents, every other one with the same text, d has the same comments, and
// the loader reads d in out as want. The node tree must read it too, so that the next edit and Locate can.
func (d *editDoc) prove(out []byte, want any) error {
	if err := d.keepsOutside(out); err != nil {
		return err
	}
	before, after := config.Documents(d.f.src), config.Documents(out)
	if len(before) != len(after) {
		return fmt.Errorf("%w: the edit changes how the file splits into documents", ErrNotLocal)
	}
	for i := range before {
		b, a := before[i], after[i]
		// The splices are made inside d's lines and keepsOutside holds the bytes around them, so no input fails this
		// today: it guards against a splice that moves a document's start or changes another document's text.
		if b.N != a.N || (b.Err == nil) != (a.Err == nil) || (b.N != d.n && !bytes.Equal(b.Data, a.Data)) || (b.N < d.n && b.Line != a.Line) {
			return fmt.Errorf("%w: the edit changes another document", ErrNotLocal)
		}
		if b.N != d.n {
			continue
		}
		if a.Err != nil {
			return fmt.Errorf("%w: the reader refuses the edited document", ErrNotLocal)
		}
		doc, root := parseEditable(a.Data)
		if root == nil {
			return fmt.Errorf("%w: the edited document does not parse", ErrNotLocal)
		}
		if err := distinctKeys(root); err != nil {
			return err
		}
		if err := sameComments(d.doc, doc); err != nil {
			return err
		}
		j, err := sigsyaml.YAMLToJSONStrict(a.Data)
		if err != nil {
			return fmt.Errorf("%w: the loader does not read the edited document: %w", ErrNotLocal, err)
		}
		got, err := decodeJSON(j)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("%w: the loader reads the edited document as more than the change", ErrNotLocal)
		}
	}
	return nil
}

// keepsOutside refuses, with ErrNotLocal, out unless it starts with the file's bytes before d's first line and ends with its
// bytes after d's last line, line endings included.
func (d *editDoc) keepsOutside(out []byte) error {
	text := d.f.src
	head, tail := text[:d.f.start(d.first)], text[d.f.next(d.last):]
	if len(out) < len(head)+len(tail) || !bytes.HasPrefix(out, head) || !bytes.HasSuffix(out, tail) {
		return fmt.Errorf("%w: the edit changes the file outside its document", ErrNotLocal)
	}
	return nil
}

// sameComments refuses, with ErrNotLocal, after, an edited document, unless its comments are old's: every line of every
// comment yaml/v3 reads off the nodes, trimmed, as often as it comes. Where a comment hangs may change (a removal keeps a
// comment that ended a removed line as a line of its own); what it says may not.
func sameComments(old, after *yaml.Node) error {
	if !slices.Equal(commentLines(old), commentLines(after)) {
		return fmt.Errorf("%w: the edit changes the document's comments", ErrNotLocal)
	}
	return nil
}

// commentLines returns the lines of the comments of n and every node under it, trimmed, with no empty one, sorted.
func commentLines(n *yaml.Node) []string {
	var out []string
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		for _, c := range []string{n.HeadComment, n.LineComment, n.FootComment} {
			for l := range strings.SplitSeq(c, "\n") {
				if l = strings.TrimSpace(l); l != "" {
					out = append(out, l)
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	slices.Sort(out)
	return out
}

// plan returns the splices that make the edit to the document, at the nodes chain that walk gave for its path.
func (d *editDoc) plan(e Edit, chain []reached) ([]splice, error) {
	switch e.Op {
	case SetScalar:
		return d.setScalar(e, chain)
	case AddEntry:
		return d.addEntry(e, chain)
	case RenameEntry:
		return d.renameEntry(e, chain)
	case RemoveEntry:
		return d.removeEntry(chain)
	case AppendItem:
		return d.appendItem(e, chain)
	case RemoveItem:
		return d.removeItem(chain)
	case MoveItem:
		return d.moveItem(e, chain)
	}
	return nil, fmt.Errorf("%w: unknown operation %d", ErrBadEdit, int(e.Op))
}

// setScalar writes the new value over the scalar's token. A block scalar's content lines are replaced too, and a new one's
// are written below the line that holds its header, after any comment there.
func (d *editDoc) setScalar(e Edit, chain []reached) ([]splice, error) {
	r := chain[len(chain)-1]
	n := r.node
	w := writing{flow: isFlow(r.parent), follow: styleOf(n)}
	var s span
	lead := ""
	if implicitNull(n) {
		if w.flow || r.key == nil {
			return nil, fmt.Errorf("%w: a null with no text in a flow collection or a sequence", ErrNotLocal)
		}
		colon, err := d.colonAfter(r.key)
		if err != nil {
			return nil, err
		}
		after := pos{colon.line, colon.col + 1}
		if !d.restIsComment(after) {
			return nil, fmt.Errorf("%w: text after a key with no value", ErrNotLocal)
		}
		s, lead, w.follow = span{from: after, to: after}, " ", styleNone
	} else {
		var err error
		if s, err = d.scalarSpan(n); err != nil {
			return nil, err
		}
	}
	switch {
	case s.indent > 0:
		w.indent = s.indent
	case r.key != nil:
		k, err := d.atNode(r.key)
		if err != nil {
			return nil, err
		}
		w.indent = k.col + 2
	default:
		dash, err := d.atNode(r.parent)
		if err != nil {
			return nil, err
		}
		w.indent = dash.col + 2
	}
	token, body, err := w.scalarText(e.Value)
	if err != nil {
		return nil, err
	}
	from := d.offset(s.from)
	if len(body) > 0 && r.key != nil && lead == "" {
		// A block scalar's header goes after its key's colon when the old value starts alone on the line below the key.
		if after, ok := d.belowKey(r.key, s.from); ok {
			from, lead = d.offset(after), " "
		}
	}
	out := []splice{{from, d.offset(s.to), lead + token}}
	switch {
	case s.body > 0:
		out = append(out, d.replaceLines(s.to.line+1, s.body, body))
	case len(body) > 0:
		out = append(out, d.insertAfter(s.to.line, body))
	}
	return out, nil
}

// belowKey returns the place after key's colon when only spaces follow the colon on its line and the value at p starts the
// line below, after spaces alone.
func (d *editDoc) belowKey(key *yaml.Node, p pos) (pos, bool) {
	colon, err := d.colonAfter(key)
	if err != nil || p.line != colon.line+1 || !blank(d.f.content(p.line)[:p.col]) {
		return pos{}, false
	}
	after := pos{colon.line, colon.col + 1}
	return after, blank(d.f.content(after.line)[after.col:])
}

// addEntry writes the new entry after the mapping's last.
func (d *editDoc) addEntry(e Edit, chain []reached) ([]splice, error) {
	m := chain[len(chain)-1].node
	followKey, followValue := styleNone, styleNone
	if len(m.Content) > 0 {
		followKey, followValue = styleOf(m.Content[len(m.Content)-2]), styleOf(m.Content[len(m.Content)-1])
	}
	if isFlow(m) {
		open, end, err := d.flowLine(m)
		if err != nil {
			return nil, err
		}
		k, err := keyText(e.Key, followKey)
		if err != nil {
			return nil, err
		}
		v, err := writing{follow: followValue}.flowText(e.Value)
		if err != nil {
			return nil, err
		}
		if len(m.Content) == 0 {
			return []splice{{d.offset(open), d.offset(end), "{" + k + ": " + v + "}"}}, nil
		}
		last, err := d.entryEnd(m, len(m.Content)-2)
		if err != nil {
			return nil, err
		}
		return []splice{{d.offset(last), d.offset(last), ", " + k + ": " + v}}, nil
	}
	indent, err := d.blockIndent(m)
	if err != nil {
		return nil, err
	}
	last, err := d.entryEnd(m, len(m.Content)-2)
	if err != nil {
		return nil, err
	}
	if !d.restIsComment(last) {
		return nil, fmt.Errorf("%w: text after the mapping's last value", ErrNotLocal)
	}
	lines, err := writing{follow: followValue}.entryLines(e.Key, followKey, e.Value, indent)
	if err != nil {
		return nil, err
	}
	return []splice{d.insertAfter(last.line, lines)}, nil
}

// renameEntry writes the new key over the key's token.
func (d *editDoc) renameEntry(e Edit, chain []reached) ([]splice, error) {
	r := chain[len(chain)-1]
	m := r.parent
	if isFlow(m) {
		if _, _, err := d.flowEntries(m); err != nil {
			return nil, err
		}
	} else if _, err := d.blockIndent(m); err != nil {
		return nil, err
	}
	s, err := d.scalarSpan(r.key)
	if err != nil {
		return nil, err
	}
	if s.from.line != s.to.line {
		return nil, fmt.Errorf("%w: a key over several lines", ErrNotLocal)
	}
	k, err := keyText(e.Key, styleOf(r.key))
	if err != nil {
		return nil, err
	}
	return []splice{{d.offset(s.from), d.offset(s.to), k}}, nil
}

// removeEntry removes the entry's lines, keeping its comments, or, in a flow mapping, the entry and one comma.
func (d *editDoc) removeEntry(chain []reached) ([]splice, error) {
	r := chain[len(chain)-1]
	m := r.parent
	var spans []span
	if err := d.subtreeSpans(r.key, &spans); err != nil {
		return nil, err
	}
	if err := d.subtreeSpans(r.node, &spans); err != nil {
		return nil, err
	}
	if isFlow(m) {
		s, err := d.removeFlow(m, (r.index-1)/2)
		return []splice{s}, err
	}
	if _, err := d.blockIndent(m); err != nil {
		return nil, err
	}
	k, err := d.atNode(r.key)
	if err != nil {
		return nil, err
	}
	if !blank(d.f.content(k.line)[:k.col]) {
		return nil, fmt.Errorf("%w: the first entry of a mapping that starts on its item's dash line", ErrNotLocal)
	}
	end, err := d.entryEnd(m, r.index-1)
	if err != nil {
		return nil, err
	}
	return d.removeLines(chain, k.line, end, spans, len(m.Content) == 2, "{}")
}

// appendItem writes the new item after the sequence's last.
func (d *editDoc) appendItem(e Edit, chain []reached) ([]splice, error) {
	s := chain[len(chain)-1].node
	follow := styleNone
	if len(s.Content) > 0 {
		follow = styleOf(s.Content[len(s.Content)-1])
	}
	if isFlow(s) {
		open, end, err := d.flowLine(s)
		if err != nil {
			return nil, err
		}
		v, err := writing{follow: follow}.flowText(e.Value)
		if err != nil {
			return nil, err
		}
		if len(s.Content) == 0 {
			return []splice{{d.offset(open), d.offset(end), "[" + v + "]"}}, nil
		}
		last, err := d.itemEnd(s, len(s.Content)-1)
		if err != nil {
			return nil, err
		}
		return []splice{{d.offset(last), d.offset(last), ", " + v}}, nil
	}
	dash, offset, err := d.blockItems(s)
	if err != nil {
		return nil, err
	}
	last, err := d.itemEnd(s, len(s.Content)-1)
	if err != nil {
		return nil, err
	}
	if !d.restIsComment(last) {
		return nil, fmt.Errorf("%w: text after the sequence's last item", ErrNotLocal)
	}
	var lines []string
	switch e.Value.(type) {
	case Map, []any:
		if isFlow(s.Content[len(s.Content)-1]) {
			// A mapping or a sequence after an item in flow style is written in flow style too.
			v, err := writing{}.flowText(e.Value)
			if err != nil {
				return nil, err
			}
			lines = []string{strings.Repeat(" ", dash) + "-" + strings.Repeat(" ", offset-1) + v}
		}
	}
	if lines == nil {
		if lines, err = (writing{follow: follow}).itemLines(e.Value, dash, offset); err != nil {
			return nil, err
		}
	}
	return []splice{d.insertAfter(last.line, lines)}, nil
}

// removeItem removes the item's lines, keeping its comments, or, in a flow sequence, the item and one comma.
func (d *editDoc) removeItem(chain []reached) ([]splice, error) {
	r := chain[len(chain)-1]
	s := r.parent
	var spans []span
	if err := d.subtreeSpans(r.node, &spans); err != nil {
		return nil, err
	}
	if isFlow(s) {
		sp, err := d.removeFlow(s, r.index)
		return []splice{sp}, err
	}
	dash, _, err := d.blockItems(s)
	if err != nil {
		return nil, err
	}
	line, err := d.dashLine(s, r.index, dash)
	if err != nil {
		return nil, err
	}
	end, err := d.itemEnd(s, r.index)
	if err != nil {
		return nil, err
	}
	return d.removeLines(chain, line, end, spans, len(s.Content) == 1, "[]")
}

// moveItem swaps the lines of the item and those of the item it moves to the place of, each from its dash's line to the line its
// value ends on; the lines between the two stay. Each line ending stays where it was, so that a last line with none keeps none. An
// item of a flow sequence is refused (FlowMove).
func (d *editDoc) moveItem(e Edit, chain []reached) ([]splice, error) {
	r := chain[len(chain)-1]
	s := r.parent
	if isFlow(s) {
		return nil, fmt.Errorf("%w: %s", ErrNotLocal, FlowMove)
	}
	dash, _, err := d.blockItems(s)
	if err != nil {
		return nil, err
	}
	to, _ := itemIndex(e.Value)
	var first, last [2]int // the lines of the earlier item, then of the later one
	for k, i := range []int{min(r.index, to), max(r.index, to)} {
		if first[k], err = d.dashLine(s, i, dash); err != nil {
			return nil, err
		}
		end, err := d.itemEnd(s, i)
		if err != nil {
			return nil, err
		}
		last[k] = end.line
	}
	var order []int // the lines in their new order
	for _, span := range [][2]int{{first[1], last[1]}, {last[0] + 1, first[1] - 1}, {first[0], last[0]}} {
		for l := span[0]; l <= span[1]; l++ {
			order = append(order, l)
		}
	}
	var b strings.Builder
	for k, l := range order {
		b.Write(d.f.content(l))
		b.WriteString(d.f.eol(first[0] + k))
	}
	return []splice{{d.f.start(first[0]), d.f.next(last[1]), b.String()}}, nil
}

// removeLines removes the lines from first to end's, what a block entry or item takes, keeping their comments. When last is
// set the entry or item is the collection's last, and empty, {} or [], is written after the key that holds the collection.
func (d *editDoc) removeLines(chain []reached, first int, end pos, spans []span, last bool, empty string) ([]splice, error) {
	if !d.restIsComment(end) {
		return nil, fmt.Errorf("%w: text after the removed value", ErrNotLocal)
	}
	out := []splice{d.replaceLines(first, end.line, d.keptComments(first, end.line, spans))}
	if !last {
		return out, nil
	}
	holder := chain[len(chain)-2]
	if holder.key == nil {
		return nil, fmt.Errorf("%w: a collection left empty that is not a key's value", ErrNotLocal)
	}
	colon, err := d.colonAfter(holder.key)
	if err != nil {
		return nil, err
	}
	after := pos{colon.line, colon.col + 1}
	if !d.restIsComment(after) {
		return nil, fmt.Errorf("%w: text after the key of a collection left empty", ErrNotLocal)
	}
	return append(out, splice{d.offset(after), d.offset(after), " " + empty}), nil
}

// keptComments returns the comments on the lines from first to last that a removal of those lines keeps: a comment line as it
// is, and a comment after other text as a line of its own at that line's indentation. A # is a comment's when it starts its
// line or follows a space or a tab, and is in none of spans, the scalars on the lines.
func (d *editDoc) keptComments(first, last int, spans []span) []string {
	covered := coveredByLine(spans)
	var kept []string
	for l := first; l <= last; l++ {
		c, in := d.f.content(l), covered[l]
		at := -1
		for i := 0; i < len(c) && at < 0; i++ {
			for len(in) > 0 && in[0][1] <= i {
				in = in[1:]
			}
			if c[i] == '#' && (i == 0 || c[i-1] == ' ' || c[i-1] == '\t') && (len(in) == 0 || i < in[0][0]) {
				at = i
			}
		}
		switch {
		case at < 0:
		case blank(c[:at]):
			kept = append(kept, string(c))
		default:
			kept = append(kept, string(c[:leadingSpaces(c)])+string(c[at:]))
		}
	}
	return kept
}

// coveredByLine returns, by line, the bytes of the line that spans cover, as ranges [from, to) in the order of the line: the
// first and last lines of a span from and to its ends, the lines between and a block scalar's content lines whole.
func coveredByLine(spans []span) map[int][][2]int {
	out := map[int][][2]int{}
	for _, s := range spans {
		for l := s.from.line; l <= max(s.to.line, s.body); l++ {
			from, to := 0, math.MaxInt
			if l == s.from.line {
				from = s.from.col
			}
			if l == s.to.line {
				to = s.to.col
			}
			out[l] = append(out[l], [2]int{from, to})
		}
	}
	for _, r := range out {
		slices.SortFunc(r, func(a, b [2]int) int { return a[0] - b[0] })
	}
	return out
}

// subtreeSpans appends to spans where each scalar under n, n included, is written, keys too. It refuses, with ErrNotLocal, an
// alias, an anchor or a tag under n: what is removed must be read with certainty.
func (d *editDoc) subtreeSpans(n *yaml.Node, spans *[]span) error {
	if err := plainNode(n); err != nil {
		return err
	}
	if n.Kind == yaml.ScalarNode && !implicitNull(n) {
		s, err := d.scalarSpan(n)
		if err != nil {
			return err
		}
		*spans = append(*spans, s)
	}
	for _, c := range n.Content {
		if err := d.subtreeSpans(c, spans); err != nil {
			return err
		}
	}
	return nil
}

// removeFlow returns the splice that removes entry or item i of the flow collection c, on one line: with the comma after it,
// or, for the last, the comma before it. The only one leaves {} or [].
func (d *editDoc) removeFlow(c *yaml.Node, i int) (splice, error) {
	starts, ends, err := d.flowEntries(c)
	if err != nil {
		return splice{}, err
	}
	switch {
	case len(starts) == 1:
		open, end, err := d.flowLine(c)
		if err != nil {
			return splice{}, err
		}
		empty := "{}"
		if c.Kind == yaml.SequenceNode {
			empty = "[]"
		}
		return splice{d.offset(open), d.offset(end), empty}, nil
	case i < len(starts)-1:
		return splice{d.offset(starts[i]), d.offset(starts[i+1]), ""}, nil
	}
	return splice{d.offset(ends[i-1]), d.offset(ends[i]), ""}, nil
}

// flowEntries returns where each entry or item of the flow collection c, on one line, starts and ends, refusing a collection
// over several lines and one whose entries are not parted by a comma and spaces alone, or whose first does not follow the
// bracket after spaces alone (a ? before a key, say).
func (d *editDoc) flowEntries(c *yaml.Node) (starts, ends []pos, err error) {
	open, _, err := d.flowLine(c)
	if err != nil {
		return nil, nil, err
	}
	for i, n := range c.Content {
		var start, end pos
		var err error
		switch {
		case c.Kind == yaml.SequenceNode:
			if start, err = d.atNode(n); err == nil {
				end, err = d.itemEnd(c, i)
			}
		case i%2 == 0:
			if start, err = d.atNode(n); err == nil {
				end, err = d.entryEnd(c, i)
			}
		default:
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if start.line != open.line || end.line != open.line {
			return nil, nil, fmt.Errorf("%w: a flow collection over several lines", ErrNotLocal)
		}
		starts, ends = append(starts, start), append(ends, end)
	}
	line := d.f.content(open.line)
	for i := range starts {
		from, want := open.col+1, ""
		if i > 0 {
			from, want = ends[i-1].col, ","
		}
		if from > starts[i].col || starts[i].col > ends[i].col || string(bytes.TrimSpace(line[from:starts[i].col])) != want {
			return nil, nil, fmt.Errorf("%w: a flow collection with more than commas between its entries", ErrNotLocal)
		}
	}
	return starts, ends, nil
}

// flowLine returns where the flow collection c opens and the place after it closes, refusing one over several lines.
func (d *editDoc) flowLine(c *yaml.Node) (open, end pos, err error) {
	if open, err = d.atNode(c); err != nil {
		return pos{}, pos{}, err
	}
	if end, err = d.flowEnd(c); err != nil {
		return pos{}, pos{}, err
	}
	if end.line != open.line {
		return pos{}, pos{}, fmt.Errorf("%w: a flow collection over several lines", ErrNotLocal)
	}
	return open, end, nil
}

// nodeEnd returns the place after the last byte of n's text.
func (d *editDoc) nodeEnd(n *yaml.Node) (pos, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		s, err := d.scalarSpan(n)
		if err != nil {
			return pos{}, err
		}
		if s.body > 0 {
			return pos{s.body, len(d.f.content(s.body))}, nil
		}
		return s.to, nil
	case yaml.AliasNode:
		p, err := d.atNode(n)
		if err != nil {
			return pos{}, err
		}
		c := d.f.content(p.line)
		if !bytes.HasPrefix(c[p.col:], []byte("*"+n.Value)) {
			return pos{}, fmt.Errorf("%w: an alias the text does not hold where the parser places it", ErrNotLocal)
		}
		return pos{p.line, p.col + 1 + len(n.Value)}, nil
	case yaml.MappingNode, yaml.SequenceNode:
		switch {
		case isFlow(n):
			return d.flowEnd(n)
		case len(n.Content) == 0:
		case n.Kind == yaml.MappingNode:
			return d.entryEnd(n, len(n.Content)-2)
		default:
			return d.itemEnd(n, len(n.Content)-1)
		}
	}
	return pos{}, fmt.Errorf("%w: a node whose end the text does not show", ErrNotLocal)
}

// flowEnd returns the place after the bracket that closes the flow collection c: after its last entry or item and any
// spaces and comma, on that one's line.
func (d *editDoc) flowEnd(c *yaml.Node) (pos, error) {
	open, err := d.atNode(c)
	if err != nil {
		return pos{}, err
	}
	opening, closing := byte('{'), byte('}')
	if c.Kind == yaml.SequenceNode {
		opening, closing = '[', ']'
	}
	if line := d.f.content(open.line); open.col >= len(line) || line[open.col] != opening {
		return pos{}, fmt.Errorf("%w: a flow collection the text does not open where the parser places it", ErrNotLocal)
	}
	last := pos{open.line, open.col + 1}
	switch {
	case len(c.Content) == 0:
	case c.Kind == yaml.MappingNode:
		last, err = d.entryEnd(c, len(c.Content)-2)
	default:
		last, err = d.itemEnd(c, len(c.Content)-1)
	}
	if err != nil {
		return pos{}, err
	}
	line, i := d.f.content(last.line), skipSpace(d.f.content(last.line), last.col)
	if len(c.Content) > 0 && i < len(line) && line[i] == ',' {
		i = skipSpace(line, i+1)
	}
	if i >= len(line) || line[i] != closing {
		return pos{}, fmt.Errorf("%w: a flow collection over several lines", ErrNotLocal)
	}
	return pos{last.line, i + 1}, nil
}

// entryEnd returns the place after the value of the entry whose key is m.Content[i]: after its colon when it has no value.
func (d *editDoc) entryEnd(m *yaml.Node, i int) (pos, error) {
	if v := m.Content[i+1]; !implicitNull(v) {
		return d.nodeEnd(v)
	}
	if isFlow(m) {
		return pos{}, fmt.Errorf("%w: a key with no value in a flow mapping", ErrNotLocal)
	}
	colon, err := d.colonAfter(m.Content[i])
	if err != nil {
		return pos{}, err
	}
	return pos{colon.line, colon.col + 1}, nil
}

// itemEnd returns the place after item i of the sequence s: after its dash when it is empty.
func (d *editDoc) itemEnd(s *yaml.Node, i int) (pos, error) {
	item := s.Content[i]
	if !implicitNull(item) {
		return d.nodeEnd(item)
	}
	p, err := d.atNode(item)
	if err != nil {
		return pos{}, err
	}
	if isFlow(s) || p.col < 1 || d.f.content(p.line)[p.col-1] != '-' {
		return pos{}, fmt.Errorf("%w: an empty item the text does not show", ErrNotLocal)
	}
	return p, nil
}

// colonAfter returns the place of the colon after the key k, on k's line.
func (d *editDoc) colonAfter(k *yaml.Node) (pos, error) {
	s, err := d.scalarSpan(k)
	if err != nil {
		return pos{}, err
	}
	line := d.f.content(s.to.line)
	i := skipSpace(line, s.to.col)
	if s.from.line != s.to.line || i >= len(line) || line[i] != ':' {
		return pos{}, fmt.Errorf("%w: a key whose colon the text does not show after it", ErrNotLocal)
	}
	return pos{s.to.line, i}, nil
}

// blockIndent returns the indentation of the block mapping m's keys, refusing a mapping whose keys do not each start a line
// at that indentation (the first may follow its item's dash), as a key after ? or a tab does not.
func (d *editDoc) blockIndent(m *yaml.Node) (int, error) {
	indent := -1
	for i := 0; i < len(m.Content); i += 2 {
		p, err := d.atNode(m.Content[i])
		if err != nil {
			return 0, err
		}
		before := d.f.content(p.line)[:p.col]
		ok := blank(before)
		if i == 0 && !ok {
			ok = len(bytes.Trim(before, " -")) == 0 && bytes.HasSuffix(before, []byte(" ")) && !bytes.Contains(before, []byte("--"))
		}
		if !ok || !onlySpaces(before) || (indent >= 0 && p.col != indent) {
			return 0, fmt.Errorf("%w: a mapping whose keys do not start their lines at one indentation", ErrNotLocal)
		}
		indent = p.col
	}
	return indent, nil
}

// blockItems returns the indentation of the dashes of the block sequence s and the offset of its last item's text after its
// dash (2 when the item is empty), refusing a sequence whose items do not each start on their dash's line.
func (d *editDoc) blockItems(s *yaml.Node) (dash, offset int, err error) {
	start, err := d.atNode(s)
	if err != nil {
		return 0, 0, err
	}
	dash, offset = start.col, 2
	for i := range s.Content {
		if _, err := d.dashLine(s, i, dash); err != nil {
			return 0, 0, err
		}
	}
	if last := s.Content[len(s.Content)-1]; !implicitNull(last) {
		p, err := d.atNode(last)
		if err != nil {
			return 0, 0, err
		}
		offset = p.col - dash
	}
	return dash, offset, nil
}

// dashLine returns the line of the dash of item i of the block sequence s, whose dashes are indented by dash: the item's own
// line, which must hold nothing before the dash but spaces, and nothing but spaces between the dash and the item.
func (d *editDoc) dashLine(s *yaml.Node, i, dash int) (int, error) {
	item := s.Content[i]
	p, err := d.atNode(item)
	if err != nil {
		return 0, err
	}
	line := d.f.content(p.line)
	ok := dash < p.col && dash < len(line) && line[dash] == '-' && blank(line[:dash]) && onlySpaces(line[:dash])
	if implicitNull(item) {
		ok = ok && p.col == dash+1
	} else {
		ok = ok && p.col > dash+1 && blank(line[dash+1:p.col]) && onlySpaces(line[dash+1:p.col])
	}
	if !ok {
		return 0, fmt.Errorf("%w: an item that does not start on its dash's line", ErrNotLocal)
	}
	return p.line, nil
}

// restIsComment says that line p.line holds nothing after p but spaces and a comment.
func (d *editDoc) restIsComment(p pos) bool {
	line := d.f.content(p.line)
	i := skipSpace(line, p.col)
	return i == len(line) || (line[i] == '#' && i > p.col)
}

// eolNear returns the line ending to write after line l: l's own, else the file's first, else "\n".
func (d *editDoc) eolNear(l int) string {
	if eol := d.f.eol(l); eol != "" {
		return eol
	}
	if i := bytes.IndexByte(d.f.src, '\n'); i > 0 && d.f.src[i-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

// insertAfter returns the splice that writes lines after line l. After a last line with no line ending, the lines are
// written after one, and the last of them has none.
func (d *editDoc) insertAfter(l int, lines []string) splice {
	eol := d.eolNear(l)
	if d.f.eol(l) == "" {
		return splice{len(d.f.src), len(d.f.src), eol + strings.Join(lines, eol)}
	}
	at := d.f.next(l)
	return splice{at, at, strings.Join(lines, eol) + eol}
}

// replaceLines returns the splice that replaces the lines from first to last with lines. When last is the file's last line
// and has no line ending, the result has none either.
func (d *editDoc) replaceLines(first, last int, lines []string) splice {
	eol := d.eolNear(last)
	switch {
	case d.f.eol(last) != "" && len(lines) > 0:
		return splice{d.f.start(first), d.f.next(last), strings.Join(lines, eol) + eol}
	case d.f.eol(last) != "":
		return splice{d.f.start(first), d.f.next(last), ""}
	case len(lines) > 0:
		return splice{d.f.start(first), len(d.f.src), strings.Join(lines, eol)}
	case first > 1:
		return splice{d.f.start(first-1) + len(d.f.content(first-1)), len(d.f.src), ""}
	}
	return splice{0, len(d.f.src), ""}
}

// isFlow says the collection n is written in flow style.
func isFlow(n *yaml.Node) bool { return n.Style&yaml.FlowStyle != 0 }

// blank says b holds only spaces and tabs.
func blank(b []byte) bool { return len(bytes.Trim(b, " \t")) == 0 }

// onlySpaces says b holds no tab.
func onlySpaces(b []byte) bool { return !bytes.Contains(b, []byte("\t")) }

// skipSpace returns the first offset of line from i that is not a space or a tab.
func skipSpace(line []byte, i int) int {
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i
}
