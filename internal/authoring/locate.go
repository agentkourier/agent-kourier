package authoring

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/agentkourier/agent-kourier/internal/config"
)

// Object is one document of a config file, with the identity read from its YAML.
type Object struct {
	// ID is "<Kind>/<Namespace>/<Name>". It is not unique on its own: two documents can name one object, and a document
	// whose identity cannot be read has the ID "//". File and Document are.
	ID string
	// Kind, Namespace and Name are the document's kind, metadata.namespace and metadata.name, each when the YAML holds it as
	// a string, else "".
	Kind, Namespace, Name string
	// File is the name of the file the document is in.
	File string
	// Document is the document's number in the file, as config.Documents numbers it and the loader names it.
	Document int
	// Line and EndLine are the file's lines the document starts and ends on, from 1. A document the loader's reader
	// refused (a bad separator) ends on the line it starts on.
	Line, EndLine int
}

// Objects returns one Object for each document of each of files, in the order of files and then of the documents. A
// document that does not parse is still listed, with its place and the identity read from its lines before the line the
// parser names, when they parse.
func Objects(files []config.File) []Object {
	var out []Object
	for _, f := range files {
		for _, d := range config.Documents(f.Data) {
			o := Object{File: f.Name, Document: d.N, Line: d.Line, EndLine: d.Line + max(bytes.Count(d.Data, []byte("\n")), 1) - 1}
			if d.Err == nil {
				if root := readable(d.Data); root != nil {
					meta := value(root, "metadata")
					o.Kind, o.Namespace, o.Name = text(root, "kind"), text(meta, "namespace"), text(meta, "name")
				}
			}
			o.ID = o.Kind + "/" + o.Namespace + "/" + o.Name
			out = append(out, o)
		}
	}
	return out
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
// the file does not have gives line 1.
func Locate(text []byte, document int, path string) int {
	for _, d := range config.Documents(text) {
		if d.N == document {
			return locate(d, path)
		}
	}
	return 1
}

// locate is Locate in the document d. The document is parsed alone, from the text config.Documents gives it, so the
// parser's lines count from its first line and d.Line makes them the file's. Parsing the whole file as one stream would
// give the file's lines, but the documents would then be split and numbered by the YAML library, not as the loader splits
// and numbers them ("--- foo" starts a document for the library, and the loader's reader refuses it).
func locate(d config.Document, path string) int {
	if d.Err != nil {
		return d.Line
	}
	root, err := parse(d.Data)
	if err != nil {
		if n := parserLine(err.Error()); n > 0 {
			return d.Line - 1 + min(n, bytes.Count(d.Data, []byte("\n")))
		}
		return d.Line
	}
	line := d.Line
	for _, s := range steps(path) {
		next, at := child(root, s)
		if next == nil {
			break
		}
		root, line = next, d.Line-1+at
	}
	return line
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

// text returns the value of key in the mapping n when it is a string, else "".
func text(n *yaml.Node, key string) string {
	if v := value(n, key); v != nil {
		if v = deref(v); v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" {
			return v.Value
		}
	}
	return ""
}

// parse returns the root node of the one document in doc; the node of an empty document is a null scalar.
func parse(doc []byte) (*yaml.Node, error) {
	var d yaml.Node
	if err := yaml.Unmarshal(doc, &d); err != nil {
		return nil, err
	}
	if len(d.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, nil
	}
	return d.Content[0], nil
}

// readable returns the root node of doc or, when doc does not parse, of the most of it that does from the lines before the
// line the parser names: its first n lines, or its first n-1, since the parser names the line of the problem or the line
// before it. It returns nil when neither parses.
func readable(doc []byte) *yaml.Node {
	root, err := parse(doc)
	if err == nil {
		return root
	}
	n := parserLine(err.Error())
	for _, lines := range []int{n, n - 1} {
		if lines < 1 {
			break
		}
		if root, err := parse(firstLines(doc, lines)); err == nil {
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
