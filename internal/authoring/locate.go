package authoring

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/agentkourier/agent-kourier/internal/config"
)

// Object is one document of a config file, with the identity read from its YAML.
type Object struct {
	// ID is "<Kind>/<Namespace>/<Name>". It is not unique on its own: two documents can name one object, and a document
	// whose identity cannot be read has the ID "//". File and Document are.
	ID string `json:"id"`
	// Kind, Namespace and Name are the document's kind, metadata.namespace and metadata.name, each when the YAML holds it as
	// a string, else "".
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// File is the name of the file the document is in.
	File string `json:"file"`
	// Document is the document's number in the file, as config.Documents numbers it and the loader names it.
	Document int `json:"document"`
	// Line and EndLine are the file's lines the document starts and ends on, from 1. A document the loader's reader
	// refused (a bad separator) ends on the line it starts on.
	Line    int `json:"line"`
	EndLine int `json:"endLine"`
}

// Objects returns one Object for each document of each of files, in the order of files and then of the documents. A
// document that does not parse is still listed, with its place and the identity read from its lines before the line the
// parser names, when they parse.
func Objects(files []config.File) []Object {
	var out []Object
	for _, f := range files {
		for _, d := range parseFile(f.Data) {
			out = append(out, d.object(f.Name))
		}
	}
	return out
}

// object is the Object of the document d of the file name, as parseFile gives it.
func (d parsedDocument) object(name string) Object {
	o := Object{File: name, Document: d.N, Line: d.Line, EndLine: d.Line + max(bytes.Count(d.Data, []byte("\n")), 1) - 1}
	if root := d.readable; root != nil {
		meta := value(root, "metadata")
		o.Kind, o.Namespace, o.Name = text(root, "kind"), text(meta, "namespace"), text(meta, "name")
	}
	o.ID = o.Kind + "/" + o.Namespace + "/" + o.Name
	return o
}

// Locate returns the line of text, a config file, from 1, that holds path in its document number document (numbered as
// config.Documents numbers them). path is written as validation problems write it: "spec.chat.triggers[1].match.action",
// "spec.webhook.fields[2].from[0]". The line is the one that holds the path's last key or item, in block or flow style; an
// alias is followed to what it names. When the text does not have the path's last parts (a required field left out), it is
// the line of the deepest part it has; an empty path, or one whose first part the text does not have, gives the
// document's first line.
//
// A document that does not parse gives, whatever the path, the line the parser names, kept within the document, else the
// document's first line. The parser names the line of the problem or, for some problems, the line before it. A document
// that repeats a key in a mapping does not parse either, since the loader refuses it: it gives the line the loader names,
// the line the repeated key's value starts on. A document the file does not have gives line 1.
func Locate(text []byte, document int, path string) int {
	for _, d := range config.Documents(text) {
		if d.N == document {
			return parseDocument(d).line(path)
		}
	}
	return 1
}

// parsedDocument is one document of a config file with its node tree, parsed once, so that the lines of many paths and
// problems can be read from one parse. The document is parsed alone, from the text config.Documents gives it, so the
// parser's lines count from its first line and Line makes them the file's. Parsing the whole file as one stream would
// give the file's lines, but the documents would then be split and numbered by the YAML library, not as the loader splits
// and numbers them ("--- foo" starts a document for the library, and the loader's reader refuses it).
type parsedDocument struct {
	config.Document
	// root is the document's root node, nil when the reader refused the document (Err) or it does not parse.
	root *yaml.Node
	// problem is where a document that does not parse goes wrong.
	problem problemAt
	// readable is what can be read of the document (readablePart), set by parseFile.
	readable *yaml.Node
}

// parseFile splits text, a config file, into its documents as config.Documents does, and parses each, with what can be read of
// one that does not parse.
func parseFile(text []byte) []parsedDocument {
	docs := config.Documents(text)
	out := make([]parsedDocument, len(docs))
	for i, d := range docs {
		out[i] = parseDocument(d)
		out[i].readable = out[i].readablePart()
	}
	return out
}

// parseDocument parses the document d.
func parseDocument(d config.Document) parsedDocument {
	p := parsedDocument{Document: d}
	if d.Err == nil {
		p.root, p.problem = parse(d.Data)
	}
	return p
}

// line is Locate in the document d: the line of the file that holds path, by Locate's rules.
func (d parsedDocument) line(path string) int {
	if d.Err != nil {
		return d.Line
	}
	if d.root == nil {
		return d.at(d.problem.line)
	}
	root, line := d.root, d.Line
	for _, s := range steps(path) {
		next, at := child(root, s)
		if next == nil {
			break
		}
		root, line = next, d.Line-1+at
	}
	return line
}

// scalar is the text of the scalar at path in the document d, or "" when path names no scalar of it.
func (d parsedDocument) scalar(path string) string {
	if d.root == nil || path == "" {
		return ""
	}
	n := d.root
	for _, s := range steps(path) {
		if n, _ = child(n, s); n == nil {
			return ""
		}
	}
	if n = deref(n); n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// at returns the file's line of line n of the document, from 1, kept within the document: a parser can name the line past
// a document's last. It is the document's first line when n is not a line (0).
func (d parsedDocument) at(n int) int {
	if n < 1 {
		return d.Line
	}
	return d.Line - 1 + min(n, max(bytes.Count(d.Data, []byte("\n")), 1))
}

// problemLine returns the line of the file that a problem of the loader with the document marks: the line of path when
// the problem has one; else the line that message, the loader's text of the problem, names as a YAML parser's, which the
// loader counts from the document's first line ("document starting at line 6: yaml: line 4: ..."), so that the mark and the
// text agree; else, as for an empty path, the line Locate gives: a repeated key's, or the document's first line.
func (d parsedDocument) problemLine(path, message string) int {
	if path == "" && d.Err == nil {
		if n := parserLine(message); n > 0 {
			return d.at(n)
		}
	}
	return d.line(path)
}

// step is one part of a path: a mapping's key, or a sequence's index when key is "".
type step struct {
	key   string
	index int
}

// steps splits path into its parts: keys joined by ".", each followed by any number of "[<index>]". It stops at the first
// part it cannot read, returning the parts before it.
func steps(path string) []step {
	var out []step
	for path != "" {
		if path[0] == '[' {
			end := strings.IndexByte(path, ']')
			if end < 0 {
				return out
			}
			i, err := strconv.Atoi(path[1:end])
			if err != nil || i < 0 {
				return out
			}
			out = append(out, step{index: i})
			path = path[end+1:]
			continue
		}
		if len(out) > 0 {
			if path[0] != '.' {
				return out
			}
			path = path[1:]
		}
		end := strings.IndexAny(path, ".[")
		if end < 0 {
			end = len(path)
		}
		if end == 0 {
			return out
		}
		out = append(out, step{key: path[:end]})
		path = path[end:]
	}
	return out
}

// child returns the node that s names under n, and the line, in n's document, of the key or item that holds it; nil when n
// has no such node.
func child(n *yaml.Node, s step) (*yaml.Node, int) {
	n = deref(n)
	switch {
	case n.Kind == yaml.MappingNode && s.key != "":
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.Value == s.key {
				return n.Content[i+1], k.Line
			}
		}
	case n.Kind == yaml.SequenceNode && s.key == "" && s.index < len(n.Content):
		item := n.Content[s.index]
		return item, item.Line
	}
	return nil, 0
}

// deref follows n to the node it names when it is an alias.
func deref(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// value returns the value of key in the mapping n, or nil.
func value(n *yaml.Node, key string) *yaml.Node {
	if n == nil {
		return nil
	}
	v, _ := child(n, step{key: key})
	return v
}

// text returns the value of key in the mapping n when the loader reads it as a string, else "". A valid timestamp is one: the
// loader reads "2001-12-14", plain or tagged !!timestamp, as its text. A scalar tagged !!timestamp that is not a valid
// timestamp ("!!timestamp foo") is not: the loader refuses the whole document, and the decode below refuses it too.
func text(n *yaml.Node, key string) string {
	v := value(n, key)
	if v == nil {
		return ""
	}
	if v = deref(v); v.Kind != yaml.ScalarNode {
		return ""
	}
	switch v.ShortTag() {
	case "!!timestamp":
		if v.Decode(new(time.Time)) == nil {
			return v.Value
		}
	case "!!str":
		if _, isBool := yaml11Bool(v); !isBool {
			return v.Value
		}
	}
	return ""
}

// yaml11Bools are the plain scalars that YAML 1.1 reads as booleans, with their values. The loader reads YAML 1.1 (through
// sigs.k8s.io/yaml, which uses go.yaml.in/yaml/v2), and this parser reads most of them as strings. The list is the booleans
// of resolveMapList in go.yaml.in/yaml/v2's resolve.go (v2.4.4): only these case forms, so "yES" is a string to both.
var yaml11Bools = map[string]bool{
	"y": true, "Y": true, "yes": true, "Yes": true, "YES": true,
	"true": true, "True": true, "TRUE": true,
	"on": true, "On": true, "ON": true,
	"n": false, "N": false, "no": false, "No": false, "NO": false,
	"false": false, "False": false, "FALSE": false,
	"off": false, "Off": false, "OFF": false,
}

// yaml11Bool returns the boolean that the loader reads n as, and whether it reads it as one: n is a plain scalar, with no
// quotes and no tag, that yaml11Bools holds. The non-specific tag "!" cannot be told from a plain scalar on the node (this
// parser drops it), so "! y" is read as the boolean, where the loader reads the string "y".
func yaml11Bool(n *yaml.Node) (value, ok bool) {
	if n.Kind != yaml.ScalarNode || n.Style != 0 {
		return false, false
	}
	value, ok = yaml11Bools[n.Value]
	return value, ok
}

// problemAt is where a document that does not parse goes wrong, as lines of the document from 1, each 0 when not known.
type problemAt struct {
	// line is the line the loader names: the line the parser names, or the line a repeated key's value starts on.
	line int
	// start is the line the problem starts on: the line the parser names, or the repeated key's own line. The lines before
	// it are what can be read of the document.
	start int
}

// parse returns the root node of the one document in doc; the node of an empty document is a null scalar. When doc does not
// parse, or a mapping in it repeats a key, which the loader refuses, it returns nil and where the problem is.
func parse(doc []byte) (*yaml.Node, problemAt) {
	var d yaml.Node
	if err := yaml.Unmarshal(doc, &d); err != nil {
		line := parserLine(err.Error())
		return nil, problemAt{line: line, start: line}
	}
	if key, value := repeatedKey(&d); key > 0 {
		return nil, problemAt{line: value, start: key}
	}
	if len(d.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, problemAt{}
	}
	return d.Content[0], problemAt{}
}

// repeatedKey returns the lines of the first key, in the order of the text, that repeats a key before it in its mapping, and
// of its value, or 0 and 0 when no key does. The loader names the value's line: it reports the repeat as it sets the value
// (go.yaml.in/yaml/v2, decode.go). A value starts on its key's line when it is written there, or is empty; else on the
// line it starts on below the key.
//
// Two keys are the same when the loader reads them as the same value, here by their tag and text, with a YAML 1.1 boolean
// read as its value ("y" and "true" are one key). Keys that are one value to the loader but differ in text, such as 1 and
// 0x1, or ~ and null, are not caught, and the loader's problem with them takes the document's first line. An alias is not
// followed, so each node is visited once, and a merge key ("<<") is not compared: the loader merges each in turn.
func repeatedKey(n *yaml.Node) (key, value int) {
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			if key, value := repeatedKey(c); key > 0 {
				return key, value
			}
		}
	case yaml.MappingNode:
		seen := map[[2]string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.ShortTag() != "!!merge" {
				id := [2]string{k.ShortTag(), k.Value}
				if b, isBool := yaml11Bool(k); isBool {
					id = [2]string{"!!bool", strconv.FormatBool(b)}
				}
				if seen[id] {
					return k.Line, n.Content[i+1].Line
				}
				seen[id] = true
			}
			if key, value := repeatedKey(n.Content[i+1]); key > 0 {
				return key, value
			}
		}
	}
	return 0, 0
}

// readablePart returns the document's root node or, when it does not parse, the root of the most of it that does from the
// lines up to where its problem starts: its first n lines, or its first n-1, since the parser names the line of the problem
// or the line before it. For a repeated key, the first n lines end in the key, which repeats again, and the first n-1 are
// read. It returns nil when the reader refused the document, or when neither parses.
func (d parsedDocument) readablePart() *yaml.Node {
	if d.root != nil || d.Err != nil {
		return d.root
	}
	n := d.problem.start
	for _, lines := range []int{n, n - 1} {
		if lines < 1 {
			break
		}
		if root, _ := parse(firstLines(d.Data, lines)); root != nil {
			return root
		}
	}
	return nil
}

// firstLines returns the first n lines of doc.
func firstLines(doc []byte, n int) []byte {
	end := 0
	for range n {
		i := bytes.IndexByte(doc[end:], '\n')
		if i < 0 {
			return doc
		}
		end += i + 1
	}
	return doc[:end]
}

// loaderStartRE finds the start the loader gives the text of a document that does not parse: "document starting at line 6: ".
// It gives it to such a problem only.
var loaderStartRE = regexp.MustCompile(`^document starting at line \d+: `)

// parserAtRE finds the line the YAML parser names at the start of its text, "yaml: line 4: ", and unmarshalRE each line of the
// parser's "yaml: unmarshal errors:", as a repeated key gives it ("\n  line 4: "). Those lines count from the document's first
// line.
var (
	parserAtRE  = regexp.MustCompile(`^yaml: line \d+: `)
	unmarshalRE = regexp.MustCompile(`\n {2}line (\d+): `)
)

// parseMessage is what the page says of a problem of the loader, message, with no path, in the document d, which it marks at the
// file's line mark, and the line to mark: when the document does not parse, "The YAML does not parse near line <mark>: <the
// parser's reason>" when the loader's text names a line, and "The YAML does not parse: <reason>" when it names none, as for a
// control character or a separator the reader refuses, which is marked at the document's first line, whatever line this
// package's parser names. The reason is the parser's words without the lines the
// loader and the parser count from the document's start, which would name other lines than the mark; a further reason of
// "yaml: unmarshal errors:" keeps its own line, as the file counts it. many says the file has more than one document, which the
// message then names. The line is near the mistake, not its own: the parser names the mistake's line or the one before it. Any
// other message is returned as it is, with mark. agent-kourier try prints the loader's text.
func (d parsedDocument) parseMessage(message string, mark int, many bool) (string, int) {
	start := loaderStartRE.FindString(message)
	if start == "" {
		return message, mark
	}
	rest, near := strings.TrimPrefix(message, start), false
	switch {
	case parserAtRE.MatchString(rest):
		rest, near = rest[len(parserAtRE.FindString(rest)):], true
	case strings.HasPrefix(rest, "yaml: unmarshal errors:") && unmarshalRE.MatchString(rest):
		reasons := unmarshalRE.Split(rest, -1)[1:]
		lines := unmarshalRE.FindAllStringSubmatch(rest, -1)
		for i := 1; i < len(reasons); i++ {
			n, _ := strconv.Atoi(lines[i][1]) // the pattern's digits are a number
			reasons[i] = "line " + strconv.Itoa(d.at(n)) + ": " + reasons[i]
		}
		rest, near = strings.Join(reasons, "; "), true
	default:
		rest = strings.TrimPrefix(rest, "yaml: ")
	}
	head := "The YAML"
	if many {
		head += " of document " + strconv.Itoa(d.N)
	}
	if near {
		return head + " does not parse near line " + strconv.Itoa(mark) + ": " + rest, mark
	}
	return head + " does not parse: " + rest, d.Line
}

// parserLineRE finds the line the YAML parser names in its message, as in "yaml: line 4: did not find expected key".
var parserLineRE = regexp.MustCompile(`yaml: line (\d+):`)

// parserLine returns the line, from 1, that the YAML parser names in msg, the text of its error, or 0 when it names
// none. The parser gives the line only in its message, so this is the one place that reads it.
func parserLine(msg string) int {
	m := parserLineRE.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}
