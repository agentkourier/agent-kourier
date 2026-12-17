package authoring

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// recipeFile is one file of a recipe, as the binary carries it.
type recipeFile struct {
	name string // "<recipe>/<file>"
	data []byte
}

// everyRecipeFile returns every file of every recipe, read through recipes.All.
func everyRecipeFile(t *testing.T) []recipeFile {
	t.Helper()
	out := allRecipeFiles()
	if len(out) < 30 {
		t.Fatalf("only %d recipe files", len(out))
	}
	return out
}

// allRecipeFiles returns every file of every recipe.
func allRecipeFiles() []recipeFile {
	var out []recipeFile
	for _, r := range recipes.All() {
		for _, f := range r.Files {
			out = append(out, recipeFile{r.Name + "/" + f.Name, f.Data})
		}
	}
	return out
}

// variants returns text as it is, with every line ending "\r\n", and with no line break at its end.
func variants(text []byte) map[string][]byte {
	return map[string][]byte{
		"lf":    text,
		"crlf":  bytes.ReplaceAll(text, []byte("\n"), []byte("\r\n")),
		"noeol": bytes.TrimRight(text, "\n"),
	}
}

// node is a node of a document's tree with its path.
type node struct {
	path string
	n    *yaml.Node
	key  *yaml.Node // its key, when it is a mapping's value
}

// nodes parses each document of text with yaml/v3, as an oracle apart from Apply, and returns each node with its path, root
// first, in the order of the text, by the document's number.
func nodes(t *testing.T, text []byte) map[int][]node {
	t.Helper()
	out := map[int][]node{}
	for _, d := range config.Documents(text) {
		ns, err := docNodes(d.Data)
		if err != nil {
			t.Fatalf("document %d: %v", d.N, err)
		}
		out[d.N] = ns
	}
	return out
}

// docNodes parses one document with yaml/v3 and returns each of its nodes with its path, root first, in the order of the text.
func docNodes(data []byte) ([]node, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if len(root.Content) == 0 {
		return nil, errors.New("an empty document")
	}
	var out []node
	var walk func(n, key *yaml.Node, path string)
	walk = func(n, key *yaml.Node, path string) {
		out = append(out, node{path, n, key})
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				p := n.Content[i].Value
				if path != "" {
					p = path + "." + p
				}
				walk(n.Content[i+1], n.Content[i], p)
			}
		case yaml.SequenceNode:
			for i, item := range n.Content {
				walk(item, nil, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}
	walk(root.Content[0], nil, "")
	return out, nil
}

// loaderValues returns the loader's value of each document of text, by its number: YAML read as the loader reads it.
func loaderValues(t *testing.T, text []byte) map[int]any {
	t.Helper()
	out := map[int]any{}
	for _, d := range config.Documents(text) {
		j, err := sigsyaml.YAMLToJSONStrict(d.Data)
		if err != nil {
			t.Fatalf("document %d: %v", d.N, err)
		}
		dec := json.NewDecoder(bytes.NewReader(j))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		out[d.N] = v
	}
	return out
}

// oracle returns v, the loader's value of a document, with e made to it: the test's own reading of what each operation
// means, apart from Apply's.
func oracle(t *testing.T, v any, e Edit) any {
	t.Helper()
	var parts []any // string keys and int indexes
	for _, p := range strings.Split(e.Path, ".") {
		if p == "" {
			continue
		}
		key, rest, _ := strings.Cut(p, "[")
		if key != "" {
			parts = append(parts, key)
		}
		for rest != "" {
			n, after, _ := strings.Cut(rest, "]")
			i, err := strconv.Atoi(n)
			if err != nil {
				t.Fatalf("path %q", e.Path)
			}
			parts = append(parts, i)
			rest = strings.TrimPrefix(after, "[")
		}
	}
	var set func(v any, parts []any, fn func(any) any) any
	set = func(v any, parts []any, fn func(any) any) any {
		if len(parts) == 0 {
			return fn(v)
		}
		switch p := parts[0].(type) {
		case string:
			m := v.(map[string]any)
			m[p] = set(m[p], parts[1:], fn)
			return m
		default:
			s := v.([]any)
			s[p.(int)] = set(s[p.(int)], parts[1:], fn)
			return s
		}
	}
	switch e.Op {
	case SetScalar:
		return set(v, parts, func(any) any { return oracleJSON(e.Value) })
	case AddEntry:
		return set(v, parts, func(m any) any { m.(map[string]any)[e.Key] = oracleJSON(e.Value); return m })
	case AppendItem:
		return set(v, parts, func(s any) any { return append(s.([]any), oracleJSON(e.Value)) })
	case RenameEntry, RemoveEntry:
		last := parts[len(parts)-1].(string)
		return set(v, parts[:len(parts)-1], func(m any) any {
			mm := m.(map[string]any)
			value := mm[last]
			delete(mm, last)
			if e.Op == RenameEntry {
				mm[e.Key] = value
			}
			return mm
		})
	case RemoveItem:
		last := parts[len(parts)-1].(int)
		return set(v, parts[:len(parts)-1], func(s any) any { return append(s.([]any)[:last:last], s.([]any)[last+1:]...) })
	case MoveItem:
		last, to := parts[len(parts)-1].(int), oracleIndex(t, e.Value)
		return set(v, parts[:len(parts)-1], func(s any) any {
			items := slices.Clone(s.([]any))
			moved := items[last]
			items = slices.Insert(slices.Delete(items, last, last+1), to, moved)
			return items
		})
	}
	t.Fatalf("op %v", e.Op)
	return nil
}

// oracleIndex returns the Value of a MoveItem as the index it names.
func oracleIndex(t *testing.T, v any) int {
	t.Helper()
	switch v := v.(type) {
	case int:
		return v
	case int64:
		return int(v)
	}
	t.Fatalf("not an index: %#v", v)
	return 0
}

// oracleJSON returns a Value of an Edit as the loader's JSON decodes it.
func oracleJSON(v any) any {
	switch v := v.(type) {
	case Quoted:
		return string(v)
	case int:
		return json.Number(strconv.Itoa(v))
	case int64:
		return json.Number(strconv.FormatInt(v, 10))
	case Map:
		m := map[string]any{}
		for _, p := range v {
			m[p.Key] = oracleJSON(p.Value)
		}
		return m
	case []any:
		s := []any{}
		for _, item := range v {
			s = append(s, oracleJSON(item))
		}
		return s
	}
	return v
}

// assertOracle requires out, the result of e on old, to be read by the loader as old's documents with e made to its own,
// and every other document as it was.
func assertOracle(t *testing.T, old, out []byte, e Edit) {
	t.Helper()
	before, after := loaderValues(t, old), loaderValues(t, out)
	if len(before) != len(after) {
		t.Fatalf("%v %q: %d documents, then %d", e.Op, e.Path, len(before), len(after))
	}
	for n, v := range before {
		if n == e.Document {
			v = oracle(t, v, e)
		}
		if !reflect.DeepEqual(v, after[n]) {
			t.Errorf("%v %q %q %#v: document %d is\n%v\nwant\n%v\ntext:\n%s", e.Op, e.Path, e.Key, e.Value, n, after[n], v, out)
		}
	}
}

// kept reports that out keeps every byte of old before from and from to on: the prefix and the suffix the two have in
// common, each as long as it goes, cover all of old outside from..to.
func kept(old, out []byte, from, to int) bool {
	p := 0
	for p < len(old) && p < len(out) && old[p] == out[p] {
		p++
	}
	s := 0
	for s < len(old) && s < len(out) && old[len(old)-1-s] == out[len(out)-1-s] {
		s++
	}
	return p >= from && s >= len(old)-to
}

// changedLines returns the lines of old, from 1, that out does not keep, as first and last; last is first-1 when out only
// inserts lines, after line first-1.
func changedLines(old, out []byte) (first, last int) {
	a, b := strings.SplitAfter(string(old), "\n"), strings.SplitAfter(string(out), "\n")
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	return p + 1, len(a) - s
}

// tokenBytes returns where the scalar n of the document that starts on line first of text is written, by the test's own
// scan for the simple scalars the recipes hold: a plain one is its value, a quoted one runs to its closing quote on its line,
// and a block one to the line break of its last line with text indented past keyIndent, that break included.
func tokenBytes(t *testing.T, text []byte, first int, n *yaml.Node, keyIndent int) (from, to int) {
	t.Helper()
	lines := strings.SplitAfter(string(text), "\n")
	off := 0
	for _, l := range lines[:first-1+n.Line-1] {
		off += len(l)
	}
	line := strings.TrimRight(lines[first-1+n.Line-1], "\r\n")
	col := len(string([]rune(line)[:n.Column-1]))
	from = off + col
	switch {
	case n.Style&yaml.SingleQuotedStyle != 0:
		end := col + 1
		for ; end < len(line); end++ {
			if line[end] == '\'' {
				if end+1 < len(line) && line[end+1] == '\'' {
					end++
					continue
				}
				break
			}
		}
		return from, off + end + 1
	case n.Style&yaml.DoubleQuotedStyle != 0:
		end := col + 1
		for ; end < len(line) && line[end] != '"'; end++ {
			if line[end] == '\\' {
				end++
			}
		}
		return from, off + end + 1
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		to = off + len(lines[first-1+n.Line-1])
		at := to
		for _, l := range lines[first-1+n.Line:] {
			body := strings.TrimRight(l, "\r\n")
			if strings.TrimSpace(body) != "" {
				if len(body)-len(strings.TrimLeft(body, " ")) <= keyIndent {
					break
				}
				to = at + len(l)
			}
			at += len(l)
		}
		return from, to
	}
	return from, from + len(n.Value)
}

// other returns a value different from v, of v's kind, to set a scalar to.
func other(v any) any {
	switch v := v.(type) {
	case json.Number:
		n, _ := strconv.ParseInt(string(v), 10, 64)
		return n + 1
	case bool:
		return !v
	case string:
		if strings.HasSuffix(v, "\n") {
			return v + "and one line more\n"
		}
		return v + "x"
	}
	return "x"
}

// same returns v, a loader's value, as an Edit's scalar Value.
func same(t *testing.T, v any) any {
	t.Helper()
	switch v := v.(type) {
	case json.Number:
		n, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	case bool, string:
		return v
	}
	t.Fatalf("not a scalar: %#v", v)
	return nil
}

// TestSetEveryRecipeScalar is the floor for setting a scalar: for every scalar of every recipe file, with LF and CRLF line
// endings and with no line break at the end, setting it to its own value leaves the file byte for byte, and setting it to a
// new value changes only that token's bytes, and keeps every line ending.
func TestSetEveryRecipeScalar(t *testing.T) {
	for _, f := range everyRecipeFile(t) {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			setEveryScalar(t, f)
		})
	}
}

// setEveryScalar is TestSetEveryRecipeScalar for one file.
func setEveryScalar(t *testing.T, f recipeFile) {
	for variant, text := range variants(f.data) {
		docs := config.Documents(text)
		values := loaderValues(t, text)
		for n, ns := range nodes(t, text) {
			for _, nd := range ns {
				if nd.n.Kind != yaml.ScalarNode {
					continue
				}
				name := fmt.Sprintf("%s (%s) #%d %s", f.name, variant, n, nd.path)
				old := valueOf(values[n], nd.path)
				out, err := Edit{Op: SetScalar, Document: n, Path: nd.path, Value: same(t, old)}.Apply(text)
				if err != nil || !bytes.Equal(out, text) {
					t.Errorf("%s: set to itself: %v, text changed: %v", name, err, !bytes.Equal(out, text))
				}
				e := Edit{Op: SetScalar, Document: n, Path: nd.path, Value: other(old)}
				out, err = e.Apply(text)
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				assertOracle(t, text, out, e)
				keyIndent := 0
				if nd.key != nil {
					keyIndent = nd.key.Column - 1
				}
				from, to := tokenBytes(t, text, docs[n-1].Line, nd.n, keyIndent)
				if !kept(text, out, from, to) {
					t.Errorf("%s: a byte outside the token %d..%d %q changed:\n%s", name, from, to, text[from:to], out)
				}
				assertLineEndings(t, name, text, out)
			}
		}
	}
}

// valueOf returns the value at path in v, a loader's value, by the oracle's reading of a path.
func valueOf(v any, path string) any {
	for _, p := range strings.Split(path, ".") {
		key, rest, _ := strings.Cut(p, "[")
		if key != "" {
			v = v.(map[string]any)[key]
		}
		for rest != "" {
			n, after, _ := strings.Cut(rest, "]")
			i, _ := strconv.Atoi(n)
			v = v.([]any)[i]
			rest = strings.TrimPrefix(after, "[")
		}
	}
	return v
}

// assertLineEndings requires out to keep text's line endings: CRLF on every line when every line of text ends so, no carriage
// return when text has none, and no line break at the end when text has none.
func assertLineEndings(t *testing.T, name string, text, out []byte) {
	t.Helper()
	if lf := bytes.Count(text, []byte("\n")); lf > 0 && lf == bytes.Count(text, []byte("\r\n")) && bytes.Count(out, []byte("\n")) != bytes.Count(out, []byte("\r\n")) {
		t.Errorf("%s: a line ending is not CRLF:\n%q", name, out)
	}
	if !bytes.Contains(text, []byte("\r")) && bytes.Contains(out, []byte("\r")) {
		t.Errorf("%s: a carriage return the text did not have:\n%q", name, out)
	}
	if !bytes.HasSuffix(text, []byte("\n")) && bytes.HasSuffix(out, []byte("\n")) {
		t.Errorf("%s: a line break at the end that the text did not have", name)
	}
}

// comments returns every comment of text, as yaml/v3 reads them off each document's nodes, trimmed and sorted: the test's own
// reading, which tells a # in a block scalar or a quoted scalar from a comment.
func comments(t *testing.T, text []byte) []string {
	t.Helper()
	var out []string
	for _, d := range config.Documents(text) {
		c, err := docComments(d.Data)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, c...)
	}
	slices.Sort(out)
	return out
}

// docComments returns every comment line of one document, as comments reads them, sorted.
func docComments(data []byte) ([]string, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	var out []string
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		for _, c := range []string{n.HeadComment, n.LineComment, n.FootComment} {
			for _, l := range strings.Split(c, "\n") {
				if l = strings.TrimSpace(l); l != "" {
					out = append(out, l)
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&root)
	slices.Sort(out)
	return out, nil
}

// rules returns the path and node of each match and exclude mapping of each trigger of each Binding of text, by document.
func rules(t *testing.T, text []byte) map[int][]node {
	t.Helper()
	out := map[int][]node{}
	for n, ns := range nodes(t, text) {
		if ns[0].n.Kind != yaml.MappingNode || value(ns[0].n, "kind") == nil || value(ns[0].n, "kind").Value != "Binding" {
			continue
		}
		for _, nd := range ns {
			if strings.HasPrefix(nd.path, "spec.chat.triggers[") && (strings.HasSuffix(nd.path, "].match") || strings.HasSuffix(nd.path, "].exclude")) {
				out[n] = append(out[n], nd)
			}
		}
	}
	return out
}

// TestEditEveryRecipeRule is the floor for a trigger's rules: for every match and exclude of every recipe Binding, block or
// flow, add an entry, rename each and remove each. Every comment of the file is still there, and the lines that change are
// only the entry's: for a block mapping, the one line added after the last entry, the key's line renamed, or the entry's
// lines removed; for a flow mapping, its one line.
func TestEditEveryRecipeRule(t *testing.T) {
	seen := map[string]int{}
	for _, f := range everyRecipeFile(t) {
		for variant, text := range variants(f.data) {
			before := comments(t, text)
			for n, rs := range rules(t, text) {
				for _, r := range rs {
					flow := r.n.Style&yaml.FlowStyle != 0
					seen[fmt.Sprint(flow)]++
					mapStart, mapEnd := r.n.Line, r.n.Content[len(r.n.Content)-1].Line
					first := config.Documents(text)[n-1].Line - 1
					edits := []Edit{{Op: AddEntry, Document: n, Path: r.path, Key: "newRule", Value: Quoted("^new$")}}
					for i := 0; i < len(r.n.Content); i += 2 {
						p := r.path + "." + r.n.Content[i].Value
						edits = append(edits, Edit{Op: RenameEntry, Document: n, Path: p, Key: r.n.Content[i].Value + "Renamed"},
							Edit{Op: RemoveEntry, Document: n, Path: p})
					}
					for _, e := range edits {
						name := fmt.Sprintf("%s (%s) #%d %v %s", f.name, variant, n, e.Op, e.Path)
						out, err := e.Apply(text)
						if err != nil {
							t.Errorf("%s: %v", name, err)
							continue
						}
						assertOracle(t, text, out, e)
						assertLineEndings(t, name, text, out)
						if after := comments(t, out); !slices.Equal(before, after) {
							t.Errorf("%s: comments\n%q\nthen\n%q", name, before, after)
						}
						from, to := changedLines(text, out)
						switch {
						case flow:
							if from != first+mapStart || to != from {
								t.Errorf("%s: lines %d..%d changed, want only %d", name, from, to, first+mapStart)
							}
						case e.Op == AddEntry:
							added := strings.Count(string(out), "\n") - strings.Count(string(text), "\n")
							if to != from-1 || added != 1 || from != first+mapEnd+1 {
								t.Errorf("%s: lines %d..%d changed and %d added, want one added after line %d", name, from, to, added, first+mapEnd)
							}
						case e.Op == RenameEntry:
							if key := keyNode(r.n, e.Path); from != first+key.Line || to != from {
								t.Errorf("%s: lines %d..%d changed, want only %d", name, from, to, first+key.Line)
							}
						default:
							// The rules are one line each. The last one's removal writes {} after the mapping's key.
							want := first + keyNode(r.n, e.Path).Line
							if len(r.n.Content) == 2 {
								if from != want-1 || to != want || !strings.Contains(lineOf(out, from), ": {}") {
									t.Errorf("%s: lines %d..%d changed, want the key's line and the entry's, %d..%d, and {}:\n%s", name, from, to, want-1, want, out)
								}
							} else if from != want || to != want {
								t.Errorf("%s: lines %d..%d changed, want only the entry's line %d", name, from, to, want)
							}
						}
					}
				}
			}
		}
	}
	if seen["true"] == 0 || seen["false"] == 0 {
		t.Errorf("rules seen, by flow style: %v", seen)
	}
}

// keyNode returns the key of the mapping m that the last part of path names.
func keyNode(m *yaml.Node, path string) *yaml.Node {
	key := path[strings.LastIndex(path, ".")+1:]
	for i := 0; i < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i]
		}
	}
	return nil
}

// TestTriggersAndExtracts appends a trigger to every recipe Binding and removes each of its triggers, and adds an extract
// entry to every trigger that has extract entries and removes each. The recipe still loads after each append and add.
func TestTriggersAndExtracts(t *testing.T) {
	for _, r := range recipes.All() {
		for fi, f := range r.Files {
			for n, ns := range nodes(t, f.Data) {
				root := ns[0].n
				if value(root, "kind") == nil || value(root, "kind").Value != "Binding" {
					continue
				}
				var edits []Edit
				limits := Map{{"rateLimit", Map{{"maxRuns", 1}, {"per", "1h"}, {"maxConcurrent", 1}}}, {"maxRunsPerDay", 2}}
				trigger := Map{
					{"type", "botMessage"},
					{"from", Map{{"id", "B0NEWBOT"}}},
					{"match", Map{{"title", Quoted("^Deploy (?:FAILED|PASSED)")}}},
					{"limits", limits},
					{"promptTemplate", Quoted("A deploy failed in {{ .Channel }}.\n")},
				}
				if strings.HasPrefix(r.Name, "webhook-") {
					trigger = Map{
						{"type", "webhookEvent"},
						{"match", Map{{"event", Quoted("^ping$")}}},
						{"promptTemplate", Quoted("A ping on {{ .Channel }}.\nSay hello.\n")},
						{"limits", limits},
					}
				}
				edits = append(edits, Edit{Op: AppendItem, Document: n, Path: "spec.chat.triggers", Value: trigger})
				for _, nd := range ns {
					if strings.HasPrefix(nd.path, "spec.chat.triggers[") && strings.Count(nd.path, "[") == 1 && strings.HasSuffix(nd.path, "]") {
						edits = append(edits, Edit{Op: RemoveItem, Document: n, Path: nd.path})
					}
					if strings.HasSuffix(nd.path, "].extract") {
						edits = append(edits, Edit{Op: AddEntry, Document: n, Path: nd.path, Key: "severity", Value: Map{{"field", "title"}, {"regex", Quoted(`(?P<severity>critical|warning)`)}}})
						for i := 0; i < len(nd.n.Content); i += 2 {
							edits = append(edits, Edit{Op: RemoveEntry, Document: n, Path: nd.path + "." + nd.n.Content[i].Value})
						}
					}
				}
				before := comments(t, f.Data)
				for _, e := range edits {
					name := fmt.Sprintf("%s/%s #%d %v %s", r.Name, f.Name, n, e.Op, e.Path)
					out, err := e.Apply(f.Data)
					if err != nil {
						t.Errorf("%s: %v", name, err)
						continue
					}
					assertOracle(t, f.Data, out, e)
					if e.Op == AppendItem || e.Op == AddEntry {
						if after := comments(t, out); !slices.Equal(before, after) {
							t.Errorf("%s: comments\n%q\nthen\n%q", name, before, after)
						}
						files := slices.Clone(r.Files)
						files[fi] = config.File{Name: f.Name, Data: out}
						if _, err := config.LoadFiles(t.Context(), files); err != nil {
							t.Errorf("%s: the recipe does not load:\n%v\n%s", name, err, out)
						}
					}
				}
			}
		}
	}
}

// TestMoveEveryRecipeTrigger is the floor for moving a trigger: in every recipe Binding, with each line ending, each trigger moves down
// past the next one. The loader reads the two swapped and nothing else changed, every comment is still there, the lines that change are
// the two triggers' alone, and the recipe still loads. Moving it back up gives the file back byte for byte.
func TestMoveEveryRecipeTrigger(t *testing.T) {
	moved := 0
	for _, r := range recipes.All() {
		for fi, f := range r.Files {
			for variant, text := range variants(f.Data) {
				before := comments(t, text)
				for n, ns := range nodes(t, text) {
					if value(ns[0].n, "kind") == nil || value(ns[0].n, "kind").Value != "Binding" {
						continue
					}
					items := ns[slices.IndexFunc(ns, func(nd node) bool { return nd.path == "spec.chat.triggers" })].n.Content
					first := config.Documents(text)[n-1].Line - 1
					for i := 0; i+1 < len(items); i++ {
						e := Edit{Op: MoveItem, Document: n, Path: fmt.Sprintf("spec.chat.triggers[%d]", i), Value: i + 1}
						name := fmt.Sprintf("%s/%s (%s) #%d %s", r.Name, f.Name, variant, n, e.Path)
						out, err := e.Apply(text)
						if err != nil {
							t.Errorf("%s: %v", name, err)
							continue
						}
						moved++
						assertOracle(t, text, out, e)
						assertLineEndings(t, name, text, out)
						if after := comments(t, out); !slices.Equal(before, after) {
							t.Errorf("%s: comments\n%q\nthen\n%q", name, before, after)
						}
						// From the earlier trigger's dash to the later one's last line, which is the next node's line less one, or the
						// document's last line.
						from, to := changedLines(append(slices.Clip(text), '\n'), append(slices.Clip(out), '\n'))
						_, end := unitLines(ns, ns[slices.IndexFunc(ns, func(nd node) bool { return nd.path == fmt.Sprintf("spec.chat.triggers[%d]", i+1) })], node{})
						if from < first+items[i].Line || to > first+end {
							t.Errorf("%s: lines %d..%d changed, the triggers' are %d..%d", name, from, to, first+items[i].Line, first+end)
						}
						if variant == "lf" {
							files := slices.Clone(r.Files)
							files[fi] = config.File{Name: f.Name, Data: out}
							if _, err := config.LoadFiles(t.Context(), files); err != nil {
								t.Errorf("%s: the recipe does not load:\n%v\n%s", name, err, out)
							}
						}
						back, err := Edit{Op: MoveItem, Document: n, Path: fmt.Sprintf("spec.chat.triggers[%d]", i+1), Value: int64(i)}.Apply(out)
						if err != nil || !bytes.Equal(back, text) {
							t.Errorf("%s: moved back, %v, the file is not as it was:\n%s", name, err, back)
						}
					}
				}
			}
		}
	}
	if moved < 9 { // 18 when this was written: six Bindings of two or more triggers, three line endings each
		t.Errorf("only %d triggers moved", moved)
	}
}

// A move in a flow list is refused with words that say how to make it.
func TestMoveInAFlowListSaysHow(t *testing.T) {
	text := []byte("triggers: [{type: mention}, {type: botMessage}]\n")
	_, err := Edit{Op: MoveItem, Document: 1, Path: "triggers[0]", Value: 1}.Apply(text)
	if !errors.Is(err, ErrNotLocal) || !strings.HasSuffix(err.Error(), ": "+FlowMove) {
		t.Errorf("the error %v; want ErrNotLocal ending %q", err, FlowMove)
	}
}

// TestEditExact pins the text of edits on shapes the recipes do not have: line endings, documents, non-ASCII text, quoted
// keys, each scalar style, block scalars with their indicators, empty values, the last entry or item removed, comments on
// removal, indentless and compact sequences, flow collections.
func TestEditExact(t *testing.T) {
	set := func(doc int, path string, v any) Edit {
		return Edit{Op: SetScalar, Document: doc, Path: path, Value: v}
	}
	add := func(doc int, path, key string, v any) Edit {
		return Edit{Op: AddEntry, Document: doc, Path: path, Key: key, Value: v}
	}
	rename := func(path, key string) Edit { return Edit{Op: RenameEntry, Document: 1, Path: path, Key: key} }
	remove := func(path string) Edit { return Edit{Op: RemoveEntry, Document: 1, Path: path} }
	appendItem := func(path string, v any) Edit { return Edit{Op: AppendItem, Document: 1, Path: path, Value: v} }
	removeItem := func(path string) Edit { return Edit{Op: RemoveItem, Document: 1, Path: path} }
	move := func(doc int, path string, to int) Edit {
		return Edit{Op: MoveItem, Document: doc, Path: path, Value: to}
	}
	cases := []struct {
		name, text string
		e          Edit
		want       string
	}{
		// Line endings.
		{"crlf set", "a: 1\r\nb: x\r\n", set(1, "b", "z"), "a: 1\r\nb: z\r\n"},
		{"YAML 1.1 boolean quoted", "a: 1\r\nb: x\r\n", set(1, "b", "y"), "a: 1\r\nb: 'y'\r\n"},
		{"crlf add", "a: 1\r\nb: x\r\n", add(1, "", "c", "z"), "a: 1\r\nb: x\r\nc: z\r\n"},
		{"crlf remove", "a: 1\r\nb: x\r\n", remove("a"), "b: x\r\n"},
		{"crlf block", "a: 1\r\nb: x\r\n", set(1, "b", "l1\nl2\n"), "a: 1\r\nb: |\r\n  l1\r\n  l2\r\n"},
		{"block header after the colon of a value below its key", "a:\n  x\nb: 1\n", set(1, "a", "z\nw\n"), "a: |\n  z\n  w\nb: 1\n"},
		{"block header after the colon, crlf", "a:\r\n  'x'\r\nb: 1\r\n", set(1, "a", "z\nw"), "a: |-\r\n  z\r\n  w\r\nb: 1\r\n"},
		{"block header below a key with a comment", "a: # c\n  x\nb: 1\n", set(1, "a", "z\nw\n"), "a: # c\n  |\n  z\n  w\nb: 1\n"},
		{"block header for a block below its key", "a:\n  |\n  x\nb: 1\n", set(1, "a", "z\nw\n"), "a: |\n  z\n  w\nb: 1\n"},
		{"one-line string below its key stays there", "a:\n  x\nb: 1\n", set(1, "a", "z"), "a:\n  z\nb: 1\n"},
		{"crlf append", "s:\r\n  - a\r\n", appendItem("s", Map{{"k", "v"}, {"l", "w"}}), "s:\r\n  - a\r\n  - k: v\r\n    l: w\r\n"},
		{"mixed endings take the line's", "a: 1\r\nb: 2\n", add(1, "", "c", 3), "a: 1\r\nb: 2\nc: 3\n"},
		{"no final newline add", "a: 1\nb: x", add(1, "", "c", "z"), "a: 1\nb: x\nc: z"},
		{"no final newline remove", "a: 1\nb: x", remove("b"), "a: 1"},
		{"no final newline remove keeps comment", "a: 1\nb: x # c", remove("b"), "a: 1\n# c"},
		{"no final newline block", "a: 1\nb: x", set(1, "b", "l1\nl2\n"), "a: 1\nb: |\n  l1\n  l2"},
		{"no final newline crlf add", "a: 1\r\nb: x", add(1, "", "c", "z"), "a: 1\r\nb: x\r\nc: z"},
		{"no final newline last item", "s:\n  - a\n  - b", removeItem("s[1]"), "s:\n  - a"},

		// Documents.
		{"leading separator", "---\na: 1\n", set(1, "a", 2), "---\na: 2\n"},
		{"second document", "a: 1\n---\nb: 2\n---\nc: 3\n", add(2, "", "d", 4), "a: 1\n---\nb: 2\nd: 4\n---\nc: 3\n"},
		{"after a comment-only document", "# only a comment\n---\na: 1\n", set(1, "a", 2), "# only a comment\n---\na: 2\n"},
		{"before a document end", "a: 1\n...\n", add(1, "", "b", 2), "a: 1\nb: 2\n...\n"},
		{"key that looks like a separator", "a: 1\n", add(1, "", "---", 2), "a: 1\n'---': 2\n"},
		{"value with a separator line", "a: 1\n", set(1, "a", "x\n---\ny\n"), "a: |\n  x\n  ---\n  y\n"},

		// Text before the token, and quoting of keys.
		{"non-ascii before token", "k: {é: 1, b: 2}\n", set(1, "k.b", 3), "k: {é: 1, b: 3}\n"},
		{"non-ascii key", "é: {x: 'ü', w: é}\nq: ü\n", set(1, "é.w", "z"), "é: {x: 'ü', w: z}\nq: ü\n"},
		{"non-ascii value quoted", "q: ü\n", set(1, "q", "ä"), "q: 'ä'\n"},
		{"tab after colon", "a:\tx\n", set(1, "a", "z"), "a:\tz\n"},
		{"single-quoted key", "'a b': 1\n", rename("a b", "d e"), "'d e': 1\n"},
		{"double-quoted key", "\"c\": 2\n", rename("c", "d"), "\"d\": 2\n"},
		{"key that needs quoting", "a: 1\n", add(1, "", "b: c", "v"), "a: 1\n'b: c': v\n"},
		{"key yes", "a: 1\n", add(1, "", "yes", "v"), "a: 1\n'yes': v\n"},
		{"rename keeps comment", "a: 1  # c\n", rename("a", "b"), "b: 1  # c\n"},

		// Scalar styles.
		{"single quote escape", "a: 'it''s'  # c\n", set(1, "a", "its"), "a: 'its'  # c\n"},
		{"double over two lines", "a: \"foo\n  bar\"\nb: 1\n", set(1, "a", "x"), "a: \"x\"\nb: 1\n"},
		{"double escapes", "a: \"x\"\n", set(1, "a", "say \"hi\"\tthere\\"), "a: \"say \\\"hi\\\"\\tthere\\\\\"\n"},
		{"multi-line no block can hold", "a: x\n", set(1, "a", " lead\nx"), "a: \" lead\\nx\"\n"},
		{"multi-line, a later line with a tab", "a: x\n", set(1, "a", "x\n\ty\n"), "a: |\n  x\n  \ty\n"},
		{"strip block to one line", "a: |-\n  x\n  y\nb: 1\n", set(1, "a", "z"), "a: 'z'\nb: 1\n"},
		{"folded to literal", "a: >\n  folded\n  text\n\nb: 1\n", set(1, "a", "new\nlines\n"), "a: |\n  new\n  lines\n\nb: 1\n"},
		{"keep chomping to clip", "a: |+\n  x\n\nb: 1\n", set(1, "a", "y\n"), "a: |\n  y\n\nb: 1\n"},
		{"block keeps its indentation", "a: |\n    deep\nb: 1\n", set(1, "a", "x\ny"), "a: |-\n    x\n    y\nb: 1\n"},
		{"block header comment stays", "a: |  # c\n  x\nb: 1\n", set(1, "a", "y\n"), "a: |  # c\n  y\nb: 1\n"},
		{"plain to block after comment", "a: x  # c\nb: 1\n", set(1, "a", "y\nz\n"), "a: |  # c\n  y\n  z\nb: 1\n"},
		{"block in a sequence", "s:\n  - x\n", set(1, "s[0]", "y\nz\n"), "s:\n  - |\n    y\n    z\n"},
		{"multi-line in flow", "m: {a: x}\n", set(1, "m.a", "y\nz\n"), "m: {a: \"y\\nz\\n\"}\n"},
		{"block with a blank line inside", "a: |\n  x\n\n  y\nb: 1\n", set(1, "a", "z"), "a: 'z'\nb: 1\n"},
		{"block body comment-like line is content", "a: |\n  x\n  # not a comment\nb: 1\n", remove("a"), "b: 1\n"},

		// Empty values.
		{"set a key with no value", "a:\nb: 1\n", set(1, "a", "x"), "a: x\nb: 1\n"},
		{"set a key with no value and a comment", "a: # c\n", set(1, "a", "x"), "a: x # c\n"},
		{"set a key with no value to a block", "a:\nb: 1\n", set(1, "a", "x\ny\n"), "a: |\n  x\n  y\nb: 1\n"},
		{"remove a key with no value", "a: 1\nb:\n", remove("b"), "a: 1\n"},
		{"empty string", "a: x\n", set(1, "a", ""), "a: ''\n"},
		{"spaces kept", "a: x\n", set(1, "a", " x "), "a: ' x '\n"},

		// The last entry or item.
		{"last entry", "m:\n  a: 1\nn: 2\n", remove("m.a"), "m: {}\nn: 2\n"},
		{"last entry keeps comments", "m:   # c\n  a: 1  # d\n", remove("m.a"), "m: {}   # c\n  # d\n"},
		{"last item", "s:\n  - a\nt: 1\n", removeItem("s[0]"), "s: []\nt: 1\n"},
		{"last item indentless", "s:\n- a\nt: 1\n", removeItem("s[0]"), "s: []\nt: 1\n"},
		{"last flow entry", "m: {a: 1}\n", remove("m.a"), "m: {}\n"},
		{"last flow entry with spaces", "m: { a: 1 }\n", remove("m.a"), "m: {}\n"},
		{"add to empty flow", "m: {}\n", add(1, "m", "a", 1), "m: {a: 1}\n"},
		{"append to empty flow", "s: []\n", appendItem("s", "a"), "s: [a]\n"},
		{"add an empty map", "m: {}\n", add(1, "", "o", Map{}), "m: {}\no: {}\n"},
		{"key n is a YAML 1.1 boolean", "m: {}\n", add(1, "", "n", Map{}), "m: {}\n'n': {}\n"},
		{"append an empty list", "s:\n  - a\n", appendItem("s", []any{}), "s:\n  - a\n  - []\n"},

		// Comments on removal.
		{"inner comment lines stay", "s:\n  - a: 1\n    # inner\n    b: 2  # trailing\n  - c: 3\n", removeItem("s[0]"), "s:\n    # inner\n    # trailing\n  - c: 3\n"},
		{"comment above stays", "m:\n  # about a\n  a: 1\n  b: 2\n", remove("m.a"), "m:\n  # about a\n  b: 2\n"},
		{"nested comment stays", "m:\n  a:\n    # note\n    x: 1\n  b: 2\n", remove("m.a"), "m:\n    # note\n  b: 2\n"},
		{"hash in a quoted value is not a comment", "a: 'x # y'\nb: 1\n", remove("a"), "b: 1\n"},
		{"add before a trailing comment line", "m:\n  a: 1\n  # end\nn: 2\n", add(1, "m", "b", 2), "m:\n  a: 1\n  b: 2\n  # end\nn: 2\n"},

		// Sequences.
		{"indentless append", "s:\n- a\n- b\nt: 1\n", appendItem("s", "c"), "s:\n- a\n- b\n- c\nt: 1\n"},
		{"indentless remove", "s:\n- a\n- b\nt: 1\n", removeItem("s[0]"), "s:\n- b\nt: 1\n"},
		{"compact remove second key", "s:\n  - a: 1\n    b: 2\n", remove("s[0].b"), "s:\n  - a: 1\n"},
		{"compact add", "s:\n  - a: 1\n    b: 2\n", add(1, "s[0]", "c", 3), "s:\n  - a: 1\n    b: 2\n    c: 3\n"},
		{"item offset copied", "s:\n  -   a: 1\n", appendItem("s", Map{{"a", 2}, {"b", 3}}), "s:\n  -   a: 1\n  -   a: 2\n      b: 3\n"},
		{"nested new values", "s:\n  - a\n", appendItem("s", Map{{"m", Map{{"k", "v"}}}, {"l", []any{"x", Map{{"z", 1}}}}, {"t", Quoted("a\nb\n")}}),
			"s:\n  - a\n  - m:\n      k: v\n    l:\n      - x\n      - z: 1\n    t: |\n      a\n      b\n"},
		{"seq of seqs", "s:\n  - [a]\n", appendItem("s", []any{"b", []any{"c"}}), "s:\n  - [a]\n  - [b, [c]]\n"},
		{"flow mapping after flow mappings", "s:\n  - {a: 1}\n", appendItem("s", Map{{"b", "x y"}, {"c", []any{1}}}), "s:\n  - {a: 1}\n  - {b: 'x y', c: [1]}\n"},
		{"block mapping after a flow sequence", "s:\n  - [a]\n", appendItem("s", Map{{"b", 1}}), "s:\n  - [a]\n  - {b: 1}\n"},
		{"block mapping after block mappings", "s:\n  - a: 1\n", appendItem("s", Map{{"b", 1}}), "s:\n  - a: 1\n  - b: 1\n"},
		{"scalar after flow mappings", "s:\n  - {a: 1}\n", appendItem("s", "x"), "s:\n  - {a: 1}\n  - x\n"},
		{"empty item", "s:\n  -\n  - b\n", removeItem("s[0]"), "s:\n  - b\n"},

		// Flow collections on one line.
		{"flow remove middle", "s: [a, b, c]\n", removeItem("s[1]"), "s: [a, c]\n"},
		{"flow remove last", "s: [a, b, c]\n", removeItem("s[2]"), "s: [a, b]\n"},
		{"flow remove first", "s: [a, b, c]\n", removeItem("s[0]"), "s: [b, c]\n"},
		{"flow append", "s: [a, b]  # c\n", appendItem("s", "d"), "s: [a, b, d]  # c\n"},
		{"flow trailing comma", "s: [a, b, ]\n", appendItem("s", "c"), "s: [a, b, c, ]\n"},
		{"flow add with spaces", "m: { a: 1 }\n", add(1, "m", "b", 2), "m: { a: 1, b: 2 }\n"},
		{"flow add nested", "m: {a: 1}\n", add(1, "m", "b", Map{{"c", []any{"d", Quoted("e")}}}), "m: {a: 1, b: {c: [d, 'e']}}\n"},
		{"flow sequence of triggers", "triggers: [{type: mention}]\n", appendItem("triggers", Map{{"type", "botMessage"}}), "triggers: [{type: mention}, {type: botMessage}]\n"},
		{"flow rename", "m: {a: 1, b: 2}\n", rename("m.b", "c"), "m: {a: 1, c: 2}\n"},
		{"set in a flow over lines", "m: {a: 1,\n  b: 2}\n", set(1, "m.b", 3), "m: {a: 1,\n  b: 3}\n"},

		// A webhook connection's fields: flow mappings, one a line, each an item of a block sequence, holding a flow sequence.
		{"field pointer set", "f:\n  - {n: a, p: [/x, /y], k: id}\n", set(1, "f[0].p[1]", "/z"), "f:\n  - {n: a, p: [/x, /z], k: id}\n"},
		{"field pointer appended", "f:\n  - {n: a, p: [/x]}\n", appendItem("f[0].p", "/y"), "f:\n  - {n: a, p: [/x, /y]}\n"},
		{"field pointer removed", "f:\n  - {n: a, p: [/x, /y], k: id}\n", removeItem("f[0].p[0]"), "f:\n  - {n: a, p: [/y], k: id}\n"},
		{"field entry added", "f:\n  - {n: a, h: X}\n", add(1, "f[0]", "p", []any{Quoted("")}), "f:\n  - {n: a, h: X, p: ['']}\n"},
		{"field entry removed", "f:\n  - {n: a, h: X, k: id}\n", remove("f[0].h"), "f:\n  - {n: a, k: id}\n"},
		{"field removed", "f:\n  - {n: a}\n  - {n: b}\n  - {n: c}\n", removeItem("f[1]"), "f:\n  - {n: a}\n  - {n: c}\n"},
		{"explicit key's value", "? a\n: 1\n", set(1, "a", 2), "? a\n: 2\n"},

		// Moves: two items change places, each with its lines; the lines between them stay.
		{"move the first down", "s:\n  - a\n  - b\n  - c\n", move(1, "s[0]", 1), "s:\n  - b\n  - a\n  - c\n"},
		{"move the last up", "s:\n  - a\n  - b\n  - c\n", move(1, "s[2]", 1), "s:\n  - a\n  - c\n  - b\n"},
		{"move the middle up", "s:\n  - a\n  - b\n  - c\n", move(1, "s[1]", 0), "s:\n  - b\n  - a\n  - c\n"},
		{"move the middle down", "s:\n  - a\n  - b\n  - c\n", move(1, "s[1]", 2), "s:\n  - a\n  - c\n  - b\n"},
		{"move an int64 index", "s:\n  - a\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s[1]", Value: int64(0)}, "s:\n  - b\n  - a\n"},
		{"move triggers, comments inside each go with it and those between stay",
			"triggers:\n  # the first\n  - type: mention  # on the dash line\n    # inside\n    match: {text: x}\n  # between\n\n" +
				"  - type: botMessage\n    promptTemplate: |\n      a # not a comment\n      b\n  # after\nt: 1\n",
			move(1, "triggers[1]", 0),
			"triggers:\n  # the first\n  - type: botMessage\n    promptTemplate: |\n      a # not a comment\n      b\n  # between\n\n" +
				"  - type: mention  # on the dash line\n    # inside\n    match: {text: x}\n  # after\nt: 1\n"},
		{"move items of different lengths and offsets", "s:\n  -   a: 1\n      b: 2\n  - c\n", move(1, "s[0]", 1), "s:\n  - c\n  -   a: 1\n      b: 2\n"},
		{"move indentless items", "s:\n- a\n- b\nt: 1\n", move(1, "s[1]", 0), "s:\n- b\n- a\nt: 1\n"},
		{"move with crlf", "s:\r\n  - a\r\n  - b\r\n", move(1, "s[1]", 0), "s:\r\n  - b\r\n  - a\r\n"},
		{"move keeps each line ending in its place", "s:\n  - a\r\n  - b\n", move(1, "s[1]", 0), "s:\n  - b\r\n  - a\n"},
		{"move to the end of a file with no final newline", "s:\n  - a\n  - b", move(1, "s[0]", 1), "s:\n  - b\n  - a"},
		{"move in a second document", "a: 1\n---\ns:\n  - x\n  - y\n---\nc: 3\n", move(2, "s[0]", 1), "a: 1\n---\ns:\n  - y\n  - x\n---\nc: 3\n"},
		{"move flow items of a block list", "f:\n  - {n: a}\n  - {n: b}\n  - {n: c}\n", move(1, "f[2]", 1), "f:\n  - {n: a}\n  - {n: c}\n  - {n: b}\n"},
		{"move an empty item", "s:\n  -\n  - b\n", move(1, "s[0]", 1), "s:\n  - b\n  -\n"},
		{"move two equal items changes nothing", "s:\n  - a\n  - a  # c\n", move(1, "s[0]", 1), "s:\n  - a\n  - a  # c\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text := []byte(c.text)
			out, err := c.e.Apply(text)
			if err != nil {
				t.Fatalf("%v", err)
			}
			if string(out) != c.want {
				t.Errorf("got\n%q\nwant\n%q", out, c.want)
			}
			if string(text) != c.text {
				t.Error("Apply changed the text it was given")
			}
			assertOracle(t, text, out, c.e)
		})
	}
}

// TestEditRefused pins the shapes an edit refuses with ErrNotLocal, and the edits that do not fit with ErrBadEdit: each
// returns the text as it was.
func TestEditRefused(t *testing.T) {
	set := func(path string, v any) Edit { return Edit{Op: SetScalar, Document: 1, Path: path, Value: v} }
	add := func(path, key string) Edit { return Edit{Op: AddEntry, Document: 1, Path: path, Key: key, Value: "v"} }
	cases := []struct {
		name, text string
		e          Edit
		want       error
	}{
		{"anchor", "a: &x 1\nb: 2\n", set("a", 2), ErrNotLocal},
		{"alias", "a: &x 1\nb: *x\n", set("b", 2), ErrNotLocal},
		{"path through an alias", "a: &x {c: 1}\nb: *x\n", set("b.c", 2), ErrNotLocal},
		{"anchored mapping", "a: &x\n  c: 1\n", add("a", "d"), ErrNotLocal},
		{"tag", "a: !!str 1\n", set("a", "2"), ErrNotLocal},
		{"tagged key", "!!str a: 1\n", set("a", 2), ErrNotLocal},
		{"merge key on the path", "base: &b {x: 1}\nc:\n  <<: *b\n  y: 2\n", set("c.y", 3), ErrNotLocal},
		{"merge key, add", "base: &b {x: 1}\nc:\n  <<: *b\n  y: 2\n", add("c", "z"), ErrNotLocal},
		{"complex key", "? [a, b]\n: 1\nc: 2\n", set("c", 3), ErrNotLocal},
		{"explicit key renamed", "? a\n: 1\n", Edit{Op: RenameEntry, Document: 1, Path: "a", Key: "b"}, ErrNotLocal},
		{"flow over lines, add", "m: {a: 1,\n  b: 2}\n", add("m", "c"), ErrNotLocal},
		{"flow over lines, remove", "m: {a: 1,\n  b: 2}\n", Edit{Op: RemoveEntry, Document: 1, Path: "m.a"}, ErrNotLocal},
		{"flow over lines, rename", "m: {a: 1,\n  b: 2}\n", Edit{Op: RenameEntry, Document: 1, Path: "m.a", Key: "c"}, ErrNotLocal},
		{"flow sequence of triggers over lines", "triggers: [\n  {type: mention}]\n", Edit{Op: AppendItem, Document: 1, Path: "triggers", Value: Map{{"type", "x"}}}, ErrNotLocal},
		{"explicit key in flow", "m: {? a: 1, b: 2}\n", Edit{Op: RemoveEntry, Document: 1, Path: "m.b"}, ErrNotLocal},
		{"key with no value in flow", "m: {a, b: 2}\n", set("m.a", 1), ErrNotLocal},
		{"plain over two lines", "a: foo\n  bar\n", set("a", "x"), ErrNotLocal},
		{"indentation indicator", "a: |2\n   x\n", set("a", "y"), ErrNotLocal},
		{"tab-indented block", "a:\n\tb: 1\n", set("a.b", 2), ErrNotLocal},
		{"tab before a key", "s:\n  -\ta: 1\n    b: 2\n", add("s[0]", "c"), ErrNotLocal},
		{"repeated key", "a: 1\na: 2\n", set("a", 3), ErrNotLocal},
		{"does not parse", "a: [1\n", set("a", 3), ErrNotLocal},
		{"reader refuses", "a: 1\n--- b\n", set("a", 3), ErrNotLocal},
		{"lone carriage return", "a: 1\rb: 2\n", set("a", 3), ErrNotLocal},
		{"byte order mark", "\xef\xbb\xbfa: 1\n", set("a", 3), ErrNotLocal},
		{"line separator", "a: 'x" + string(rune(0x2028)) + "y'\nb: 1\n", set("b", 3), ErrNotLocal},
		{"YAML 1.1 boolean key", "on: 1\n", set("on", 2), ErrNotLocal},
		{"add to a key with no value", "m:\nn: 1\n", add("m", "a"), ErrNotLocal},
		{"append to a key with no value", "s:\nn: 1\n", Edit{Op: AppendItem, Document: 1, Path: "s", Value: "a"}, ErrNotLocal},
		{"first entry on the dash line", "s:\n  - a: 1\n    b: 2\n", Edit{Op: RemoveEntry, Document: 1, Path: "s[0].a"}, ErrNotLocal},
		{"emptying an item", "s:\n  - a: 1\n", Edit{Op: RemoveEntry, Document: 1, Path: "s[0].a"}, ErrNotLocal},
		{"emptying the root", "a: 1\n", Edit{Op: RemoveEntry, Document: 1, Path: "a"}, ErrNotLocal},
		{"item below its dash", "s:\n  -\n    a: 1\n", Edit{Op: AppendItem, Document: 1, Path: "s", Value: "b"}, ErrNotLocal},
		{"kept comment would join a block scalar", "a: |\n  x\nb:\n      # deep\n  c: 1\n", Edit{Op: RemoveEntry, Document: 1, Path: "b"}, ErrNotLocal},
		{"keep chomping swallows the new line", "m:\n  a: |+\n    x\n\nn: 1\n", add("m", "b"), ErrNotLocal},
		{"infinity", "a: .inf\nb: 1\n", set("b", 2), ErrNotLocal},
		{"anchor removed", "a: &x 1\nb: 2\n", Edit{Op: RemoveEntry, Document: 1, Path: "a"}, ErrNotLocal},
		{"anchor inside a removed entry", "a:\n  c: &x\n    d: 1\nb: 2\n", Edit{Op: RemoveEntry, Document: 1, Path: "a"}, ErrNotLocal},
		{"alias inside a removed item", "x: &x 1\ns:\n  - {c: *x}\n  - d\n", Edit{Op: RemoveItem, Document: 1, Path: "s[0]"}, ErrNotLocal},
		{"keys one to the loader: 1 and '1'", "1: a\n'1': b\nc: 1\n", set("c", 2), ErrNotLocal},
		{"keys one to the loader: 0 and .0", "m:\n  0: a\n  .0: b\nc: 1\n", set("c", 2), ErrNotLocal},
		{"keys one to the loader: yes and true", "yes: a\n'true': b\nc: 1\n", set("c", 2), ErrNotLocal},
		{"a tagged mapping", "m: !!map\n  a: 1\n", add("m", "b"), ErrNotLocal},
		{"a merge key elsewhere", "base: &b {x: 1}\nc: {<<: *b}\nd: 1\n", set("d", 2), ErrNotLocal},
		{"a tagged key elsewhere", "!!str 1: a\nd: 1\n", set("d", 2), ErrNotLocal},

		{"no such key", "a: 1\n", set("b", 2), ErrBadEdit},
		{"no such item", "s: [a]\n", set("s[1]", 2), ErrBadEdit},
		{"path past a scalar", "a: 1\n", set("a.b", 2), ErrBadEdit},
		{"not a path", "a: 1\n", set("a..b", 2), ErrBadEdit},
		{"not an index", "s: [a]\n", set("s[x]", 2), ErrBadEdit},
		{"no such document", "a: 1\n", Edit{Op: SetScalar, Document: 2, Path: "a", Value: 2}, ErrBadEdit},
		{"unknown operation", "a: 1\n", Edit{Op: 99, Document: 1, Path: "a"}, ErrBadEdit},
		{"set a mapping", "m: {a: 1}\n", set("m", 2), ErrBadEdit},
		{"set the root", "a: 1\n", set("", 2), ErrBadEdit},
		{"add to a sequence", "s: [a]\n", add("s", "k"), ErrBadEdit},
		{"add a key that is there", "m: {a: 1}\n", add("m", "a"), ErrBadEdit},
		{"add a key the loader reads as one there: 1 beside 1.0", "1.0: a\nc: 1\n", add("", "1"), ErrBadEdit},
		{"add a key the loader reads as one there: true beside yes", "yes: a\nc: 1\n", add("", "true"), ErrBadEdit},
		{"add a key the loader reads as one there: 1 beside 0x1", "0x1: a\nc: 1\n", add("", "1"), ErrBadEdit},
		{"rename to a key the loader reads as one there: true beside on", "on: a\nc: 1\n", Edit{Op: RenameEntry, Document: 1, Path: "c", Key: "true"}, ErrBadEdit},
		{"rename to a key that is there", "m: {a: 1, b: 2}\n", Edit{Op: RenameEntry, Document: 1, Path: "m.a", Key: "b"}, ErrBadEdit},
		{"remove an item by key", "m: {a: 1}\n", Edit{Op: RemoveItem, Document: 1, Path: "m.a"}, ErrBadEdit},
		{"remove an entry by index", "s: [a]\n", Edit{Op: RemoveEntry, Document: 1, Path: "s[0]"}, ErrBadEdit},
		{"append to a mapping", "m: {a: 1}\n", Edit{Op: AppendItem, Document: 1, Path: "m", Value: 1}, ErrBadEdit},

		{"move in a flow list", "s: [a, b]\n", Edit{Op: MoveItem, Document: 1, Path: "s[0]", Value: 1}, ErrNotLocal},
		{"move in a flow list of triggers", "triggers: [{type: mention}, {type: botMessage}]\n", Edit{Op: MoveItem, Document: 1, Path: "triggers[1]", Value: 0}, ErrNotLocal},
		{"move an alias before its anchor", "s:\n  - a: &x 1\n  - b: *x\n", Edit{Op: MoveItem, Document: 1, Path: "s[1]", Value: 0}, ErrNotLocal},
		{"move an item below its dash", "s:\n  -\n    a: 1\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s[1]", Value: 0}, ErrNotLocal},
		{"move two places", "s:\n  - a\n  - b\n  - c\n", Edit{Op: MoveItem, Document: 1, Path: "s[0]", Value: 2}, ErrBadEdit},
		{"move past the end", "s:\n  - a\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s[1]", Value: 2}, ErrBadEdit},
		{"move to its own place", "s:\n  - a\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s[1]", Value: 1}, ErrBadEdit},
		{"move before the first", "s:\n  - a\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s[0]", Value: -1}, ErrBadEdit},
		{"move to a string", "s:\n  - a\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s[0]", Value: "1"}, ErrBadEdit},
		{"move to nothing", "s:\n  - a\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s[0]"}, ErrBadEdit},
		{"move an entry", "m:\n  a: 1\n  b: 2\n", Edit{Op: MoveItem, Document: 1, Path: "m.a", Value: 1}, ErrBadEdit},
		{"move a list", "s:\n  - a\n  - b\n", Edit{Op: MoveItem, Document: 1, Path: "s", Value: 1}, ErrBadEdit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assertRefused(t, []byte(c.text), c.e, c.want)
		})
	}
}

// randomSeed is the seed of TestRandomEdits. A failure names it with the step, so the run can be replayed.
const randomSeed = 20261214

// TestRandomEdits applies random edits of every operation, with values from needQuoting and nested ones, to random places of
// random recipe files, with each of their line endings. Each edit either is refused, with the text as it was, or gives a text
// the loader reads as the old document with the edit made to it, with the same line endings, and with no line changed outside
// the edited node's (from its first line to the line of the node after it; for a move, from the first line of the earlier item to
// the line of the node after the later one). The recipes hold two refused shapes alone: the first entry of a mapping that starts
// on its item's dash line ("- type: ..."), which cannot be removed; and an item of a flow list, which cannot be moved.
func TestRandomEdits(t *testing.T) {
	t.Logf("seed %d", randomSeed)
	rng := rand.New(rand.NewPCG(randomSeed, randomSeed))
	files := everyRecipeFile(t)
	// What each step reads of a file and line ending, made once.
	type prepared struct {
		text     []byte
		all      map[int][]node
		lines    map[int]int // each document's first line
		comments []string
	}
	cache := map[string]prepared{}
	prepare := func(f recipeFile, variant string) prepared {
		if p, ok := cache[f.name+" "+variant]; ok {
			return p
		}
		p := prepared{text: variants(f.data)[variant], lines: map[int]int{}}
		p.all, p.comments = nodes(t, p.text), comments(t, p.text)
		for _, d := range config.Documents(p.text) {
			p.lines[d.N] = d.Line
		}
		cache[f.name+" "+variant] = p
		return p
	}
	// The edits are drawn in order from the seed, then checked in parallel: a run is the same edits whatever the schedule.
	type randomStep struct {
		name           string
		p              prepared
		n              int
		e              Edit
		target, holder node
	}
	var edits []randomStep
	for step := range 3000 {
		f := files[rng.IntN(len(files))]
		variant := []string{"lf", "crlf", "noeol"}[rng.IntN(3)]
		p := prepare(f, variant)
		n := 1 + rng.IntN(len(p.all))
		e, target, holder := randomEdit(rng, n, p.all[n])
		name := fmt.Sprintf("seed %d step %d: %s (%s) %v %q %q %#v", randomSeed, step, f.name, variant, e.Op, e.Path, e.Key, e.Value)
		edits = append(edits, randomStep{name, p, n, e, target, holder})
	}
	check := func(t *testing.T, s randomStep, counts map[string]int) {
		t.Helper()
		text, e, name := s.p.text, s.e, s.name
		out, err := e.Apply(text)
		if err != nil {
			counts["refused "+e.Op.String()]++
			switch {
			case !bytes.Equal(out, text):
				t.Errorf("%s: the text changed on a refusal", name)
			case errors.Is(err, ErrBadEdit) && (e.Op == AddEntry || e.Op == RenameEntry) && hasKey(keyHolder(e, s.target, s.holder), e.Key, s.target.key):
			case errors.Is(err, ErrNotLocal) && e.Op == RemoveEntry && firstOnDashLine(text, s.target, s.holder, s.p.lines[s.n]):
			case errors.Is(err, ErrNotLocal) && e.Op == MoveItem && s.holder.n.Style&yaml.FlowStyle != 0 && strings.HasSuffix(err.Error(), FlowMove):
			default:
				t.Errorf("%s: %v", name, err)
			}
			return
		}
		counts[e.Op.String()]++
		assertOracle(t, text, out, e)
		assertLineEndings(t, name, text, out)
		if got := comments(t, out); !slices.Equal(got, s.p.comments) {
			t.Errorf("%s: comments %q, were %q", name, got, s.p.comments)
		}
		first, last := editLines(s.p.all[s.n], e, s.target, s.holder)
		off := s.p.lines[s.n] - 1
		// A file with no line break at its end keeps none: a removal that reaches its end also takes the line break before,
		// which a line break added to both sides leaves out of the comparison.
		from, to := changedLines(append(slices.Clip(text), '\n'), append(slices.Clip(out), '\n'))
		if from < off+first || to > off+last || from-1 > off+last {
			t.Errorf("%s: lines %d..%d changed, the edited node's are %d..%d:\n%s", name, from, to, off+first, off+last, out)
		}
	}
	const shares = 8
	byShare := make([]map[string]int, shares)
	t.Run("edits", func(t *testing.T) {
		for c := range shares {
			byShare[c] = map[string]int{}
			t.Run(strconv.Itoa(c), func(t *testing.T) {
				t.Parallel()
				for i := c; i < len(edits); i += shares {
					check(t, edits[i], byShare[c])
				}
			})
		}
	})
	counts := map[string]int{}
	for _, m := range byShare {
		for k, v := range m {
			counts[k] += v
		}
	}
	t.Logf("edits made and refused: %v", counts)
	for _, op := range []Op{SetScalar, AddEntry, RenameEntry, RemoveEntry, AppendItem, RemoveItem, MoveItem} {
		if counts[op.String()] < 100 {
			t.Errorf("only %d edits made of %v", counts[op.String()], op)
		}
	}
}

// keyHolder returns the mapping an AddEntry or a RenameEntry puts its key in.
func keyHolder(e Edit, target, holder node) *yaml.Node {
	if e.Op == AddEntry {
		return target.n
	}
	return holder.n
}

// firstOnDashLine says the entry target of the mapping holder is the mapping's first and starts on its item's dash line.
func firstOnDashLine(text []byte, target, holder node, first int) bool {
	if target.key == nil || holder.n.Style&yaml.FlowStyle != 0 || holder.n.Content[0] != target.key {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(lineOf(text, first-1+target.key.Line), " "), "- ")
}

// randomEdit returns a random edit of document n, whose nodes are ns, with the node it edits (the scalar, the mapping or
// sequence it adds to, the entry or item it renames or removes) and the node that holds that one.
func randomEdit(rng *rand.Rand, n int, ns []node) (Edit, node, node) {
	parentOf := func(i int) node { return parentOf(ns, i) }
	pick := func(ok func(node) bool) int {
		var at []int
		for i, nd := range ns {
			if ok(nd) {
				at = append(at, i)
			}
		}
		if len(at) == 0 {
			return -1
		}
		return at[rng.IntN(len(at))]
	}
	scalar := func() any {
		switch rng.IntN(5) {
		case 0:
			return rng.IntN(100)
		case 1:
			return rng.IntN(2) == 0
		case 2:
			return Quoted(needQuoting[rng.IntN(len(needQuoting))])
		}
		return needQuoting[rng.IntN(len(needQuoting))]
	}
	var value func(depth int) any
	value = func(depth int) any {
		switch r := rng.IntN(6); {
		case depth > 0 && r == 0:
			return Map{{"k" + strconv.Itoa(rng.IntN(9)), value(depth - 1)}, {"l", value(depth - 1)}}
		case depth > 0 && r == 1:
			return []any{value(depth - 1), value(depth - 1)}
		}
		return scalar()
	}
	key := func() string {
		if k := needQuoting[rng.IntN(len(needQuoting))]; rng.IntN(2) == 0 && !strings.Contains(k, "\n") {
			return k
		}
		return "key" + strconv.Itoa(rng.IntN(50))
	}
	for {
		switch op := Op(1 + rng.IntN(7)); op {
		case SetScalar:
			if i := pick(func(nd node) bool { return nd.n.Kind == yaml.ScalarNode }); i >= 0 {
				return Edit{Op: op, Document: n, Path: ns[i].path, Value: scalar()}, ns[i], parentOf(i)
			}
		case AddEntry, AppendItem:
			kind := yaml.MappingNode
			if op == AppendItem {
				kind = yaml.SequenceNode
			}
			if i := pick(func(nd node) bool { return nd.n.Kind == kind }); i >= 0 {
				e := Edit{Op: op, Document: n, Path: ns[i].path, Value: value(2)}
				if op == AddEntry {
					e.Key = key()
				}
				return e, ns[i], parentOf(i)
			}
		case RenameEntry, RemoveEntry:
			if i := pick(func(nd node) bool { return nd.key != nil }); i >= 0 {
				e := Edit{Op: op, Document: n, Path: ns[i].path}
				if op == RenameEntry {
					e.Key = key()
				}
				return e, ns[i], parentOf(i)
			}
		case RemoveItem:
			if i := pick(func(nd node) bool { return strings.HasSuffix(nd.path, "]") }); i >= 0 {
				return Edit{Op: op, Document: n, Path: ns[i].path}, ns[i], parentOf(i)
			}
		case MoveItem:
			// An item of a list of two or more, to the place before or after its own.
			var items []int
			for i, nd := range ns {
				if strings.HasSuffix(nd.path, "]") && len(parentOf(i).n.Content) > 1 {
					items = append(items, i)
				}
			}
			if len(items) > 0 {
				i := items[rng.IntN(len(items))]
				from, to := pathIndex(ns[i].path), 0
				switch {
				case from == 0:
					to = 1
				case from == len(parentOf(i).n.Content)-1:
					to = from - 1
				default:
					to = from - 1 + 2*rng.IntN(2)
				}
				return Edit{Op: op, Document: n, Path: ns[i].path, Value: to}, ns[i], parentOf(i)
			}
		}
	}
}

// pathIndex is the index a path that ends in one ends in, or -1.
func pathIndex(path string) int {
	at := strings.LastIndexByte(path, '[')
	if at < 0 || !strings.HasSuffix(path, "]") {
		return -1
	}
	i, err := strconv.Atoi(path[at+1 : len(path)-1])
	if err != nil {
		return -1
	}
	return i
}

// editLines returns the lines of the document, from 1, that e, an edit of target, which holder holds, may change: unitLines; and for
// a MoveItem, from the first line of the earlier of the two items to the line of the first node after the later one.
func editLines(ns []node, e Edit, target, holder node) (first, last int) {
	to, ok := itemIndex(e.Value)
	if e.Op != MoveItem || !ok || pathIndex(target.path) < 0 {
		return unitLines(ns, target, holder)
	}
	other := target.path[:strings.LastIndexByte(target.path, '[')] + "[" + strconv.Itoa(to) + "]"
	i := slices.IndexFunc(ns, func(nd node) bool { return nd.path == other })
	if i < 0 {
		return unitLines(ns, target, holder)
	}
	early, late := target, ns[i]
	if to < pathIndex(target.path) {
		early, late = late, early
	}
	first, _ = unitLines(ns, early, holder)
	_, last = unitLines(ns, late, holder)
	return first, last
}

// parentOf returns the node that holds ns[i], by their paths, or no node for the root.
func parentOf(ns []node, i int) node {
	for j := i - 1; j >= 0; j-- {
		if p := ns[j].path; strings.HasPrefix(ns[i].path, p) && p != ns[i].path && (p == "" || strings.HasPrefix(ns[i].path[len(p):], ".") || strings.HasPrefix(ns[i].path[len(p):], "[")) {
			return ns[j]
		}
	}
	return node{}
}

// unitLines returns the lines of the document, from 1, that an edit of target may change: from target's first line (its key's,
// for an entry) to the line of the first node after it and all it holds, or the document's last line. A removal that leaves
// holder empty may change the line of holder's key too.
func unitLines(ns []node, target, holder node) (first, last int) {
	line := func(nd node) int {
		if nd.key != nil {
			return nd.key.Line
		}
		return nd.n.Line
	}
	first, last = line(target), 1<<30
	if holder.n != nil && len(holder.n.Content) <= 2 {
		first = min(first, line(holder))
	}
	inside := false
	for _, nd := range ns {
		under := nd.path == target.path || (target.path == "" || strings.HasPrefix(nd.path, target.path+".") || strings.HasPrefix(nd.path, target.path+"["))
		if inside && !under {
			return first, line(nd)
		}
		inside = inside || nd.path == target.path
	}
	return first, last
}

// FuzzEdit applies an edit built from the fuzzer's input to its text, at the path of one of the nodes of one of its documents
// when that one parses, with a value of any kind an Edit takes. It must not panic, and either refuse, with the text as it was,
// or give a text whose edited document the loader reads as the old one with the edit made, with the same comments, the
// other documents as they were, the line endings kept, and no line changed outside the edited node's.
func FuzzEdit(f *testing.F) {
	for i, r := range allRecipeFiles() {
		f.Add(string(r.data), uint8(1+i%7), uint8(i), uint16(i*7), "k", "x", uint8(i))
	}
	for i, s := range []string{"a: 1\r\nb: [x, y]\n", "s:\n- a\n- b\n", "m: {a: 1,\n b: 2}\n", "a: |\n  x\nb: 'y'\n---\nc: 1", "a: &x 1\nb: *x\n", "m:\n  a: 1  # c\n", "a:\n  x # c\nb: [{c: 1}]\n"} {
		f.Add(s, uint8(1+i%7), uint8(i), uint16(i), "k", "z\nw", uint8(i))
	}
	f.Fuzz(func(t *testing.T, text string, op, doc uint8, which uint16, key, value string, kind uint8) {
		values := []any{value, Quoted(value), len(value)*7 - 20, len(value)%2 == 0, Map{{key, value}, {"n", len(key)}}, []any{value, Quoted(key), true}}
		e := Edit{Op: Op(op % 8), Document: 1, Key: key, Value: values[int(kind)%len(values)]}
		var ns []node
		target, holder := -1, node{}
		docs := config.Documents([]byte(text))
		if len(docs) > 0 {
			d := docs[int(doc)%len(docs)]
			e.Document = d.N
			if all, err := docNodes(d.Data); d.Err == nil && err == nil {
				ns, target = all, int(which)%len(all)
				e.Path, holder = ns[target].path, parentOf(ns, target)
			}
		}
		// A move takes the index before or after the item's own, mostly: else the value drawn above, which it refuses.
		if i := pathIndex(e.Path); e.Op == MoveItem && i >= 0 && kind%4 != 0 {
			e.Value = i + 1 - 2*int(kind%2)
		}
		in := []byte(text)
		out, err := e.Apply(in)
		if err != nil {
			if !bytes.Equal(out, []byte(text)) || string(in) != text || (!errors.Is(err, ErrNotLocal) && !errors.Is(err, ErrBadEdit)) {
				t.Fatalf("%v: the text changed, or the error wraps neither", err)
			}
			return
		}
		before, after := config.Documents(in), config.Documents(out)
		if len(before) != len(after) {
			t.Fatalf("%d documents, then %d", len(before), len(after))
		}
		for i := range before {
			if before[i].N != e.Document {
				if !bytes.Equal(before[i].Data, after[i].Data) {
					t.Fatalf("document %d changed", before[i].N)
				}
				continue
			}
			old, got := loaderValue(t, before[i].Data), loaderValue(t, after[i].Data)
			if want := oracle(t, old, e); !reflect.DeepEqual(want, got) {
				t.Fatalf("got %#v, want %#v:\n%q", got, want, out)
			}
			was, err := docComments(before[i].Data)
			if err != nil {
				t.Fatal(err)
			}
			now, err := docComments(after[i].Data)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(was, now) {
				t.Fatalf("comments %q, were %q:\n%q", now, was, out)
			}
			// A path that two nodes have names one of them only, so the lines are bounded for a path that one node has.
			if target >= 0 && len(slices.DeleteFunc(slices.Clone(ns), func(nd node) bool { return nd.path != e.Path })) == 1 {
				first, last := editLines(ns, e, ns[target], holder)
				off := before[i].Line - 1
				from, to := changedLines(append(slices.Clip(in), '\n'), append(slices.Clip(out), '\n'))
				if from < off+first || to > off+last || from-1 > off+last {
					t.Fatalf("lines %d..%d changed, the edited node's are %d..%d:\n%q\n%q", from, to, off+first, off+last, in, out)
				}
			}
		}
		assertLineEndings(t, "fuzz", in, out)
	})
}

// loaderValue returns the loader's value of one document.
func loaderValue(t *testing.T, data []byte) any {
	t.Helper()
	j, err := sigsyaml.YAMLToJSONStrict(data)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(j))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestLoaderKey holds the JSON key loaderKey reads off a mapping key to the one the loader makes, for plain keys of every first
// character YAML 1.1's resolver treats apart, each case form of its booleans and nulls, and quoted keys.
func TestLoaderKey(t *testing.T) {
	keys := []string{
		"foo", "_x", "/x", "~", "~foo", "null", "Null", "NULL", "nULL", "y", "Y", "yes", "Yes", "YES", "yES", "n", "N", "no", "No",
		"NO", "nO", "true", "True", "TRUE", "tRUE", "t", "false", "False", "f", "on", "On", "ON", "oN", "off", "Off", "OFF", "o",
		"O", "type", "triggers", "output", "fields", "name", "1", "+1", "-1", "-x", "0x1F", "08", "0o7", "1_0", "1e3", "1.0", ".5",
		".x", "2001-12-14", "1:20", "'1'", "\"yes\"", "'null'",
	}
	for _, k := range keys {
		var root yaml.Node
		if err := yaml.Unmarshal([]byte(k+": 0\n"), &root); err != nil {
			t.Fatal(err)
		}
		got, ok := loaderKey(root.Content[0].Content[0])
		j, err := sigsyaml.YAMLToJSONStrict([]byte(k + ": 0\n"))
		var m map[string]any
		if err != nil || json.Unmarshal(j, &m) != nil {
			if ok {
				t.Errorf("%s: loaderKey %q, the loader reads no key: %v", k, got, err)
			}
			continue
		}
		for want := range m {
			if !ok || got != want {
				t.Errorf("%s: loaderKey %q %v, the loader %q", k, got, ok, want)
			}
		}
	}
}

// longFlowSequence returns a document whose one key holds a flow sequence of n items on one line.
func longFlowSequence(n int) []byte {
	var b bytes.Buffer
	b.WriteString("s: [")
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "item%d", i)
	}
	b.WriteString("]\nt: 1\n")
	return b.Bytes()
}

// commentedSubtree returns a document whose key a holds a mapping of about size bytes, each entry with a comment after it.
func commentedSubtree(size int) []byte {
	var b bytes.Buffer
	b.WriteString("a:\n")
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "  key%06d: value%06d # note %06d\n", i, i, i)
	}
	b.WriteString("b: 1\n")
	return b.Bytes()
}

// BenchmarkRemoveFromLongFlowSequence removes the middle item of a one-line flow sequence of 10,000 and of 40,000 items:
// the time per item must not grow with the line's length.
func BenchmarkRemoveFromLongFlowSequence(b *testing.B) {
	for _, n := range []int{10000, 40000} {
		text := longFlowSequence(n)
		e := Edit{Op: RemoveItem, Document: 1, Path: fmt.Sprintf("s[%d]", n/2)}
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				if _, err := e.Apply(text); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkRemoveCommentedSubtree removes a 1 MiB mapping of about 23,000 entries, each with a comment the removal keeps.
func BenchmarkRemoveCommentedSubtree(b *testing.B) {
	text := commentedSubtree(1 << 20)
	e := Edit{Op: RemoveEntry, Document: 1, Path: "a"}
	for b.Loop() {
		if _, err := e.Apply(text); err != nil {
			b.Fatal(err)
		}
	}
}

// TestProveHoldsTheBytesAroundTheDocument holds the proof to the file's own bytes outside the edited document: the reader's
// text of a document has CRLF made LF, so a change of line endings in another document reads the same there.
func TestProveHoldsTheBytesAroundTheDocument(t *testing.T) {
	text := []byte("a: 1\r\n---\nb: 2\n---\nc: 3\r\n")
	d, err := openDocument(text, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"b": json.Number("4")}
	for _, c := range []struct {
		name, out string
		ok        bool
	}{
		{"the edit alone", "a: 1\r\n---\nb: 4\n---\nc: 3\r\n", true},
		{"a line ending before the document", "a: 1\n---\nb: 4\n---\nc: 3\r\n", false},
		{"a line ending after the document", "a: 1\r\n---\nb: 4\n---\nc: 3\n", false},
		{"a space after the document", "a: 1\r\n---\nb: 4\n---\nc: 3 \r\n", false},
	} {
		err := d.prove([]byte(c.out), want)
		if c.ok != (err == nil) || (err != nil && !errors.Is(err, ErrNotLocal)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestProveHoldsTheComments holds the proof to the edited document's comments: they may move, but not go or change.
func TestProveHoldsTheComments(t *testing.T) {
	text := []byte("# head\na: 1 # one\nb: 2\n# foot\n")
	d, err := openDocument(text, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": json.Number("1"), "b": json.Number("3")}
	for _, c := range []struct {
		name, out string
		ok        bool
	}{
		{"the edit alone", "# head\na: 1 # one\nb: 3\n# foot\n", true},
		{"a comment moved to a line of its own", "# head\n# one\na: 1\nb: 3\n# foot\n", true},
		{"a comment lost", "# head\na: 1\nb: 3\n# foot\n", false},
		{"a comment changed", "# head\na: 1 # two\nb: 3\n# foot\n", false},
		{"a comment made twice", "# head\na: 1 # one\nb: 3 # one\n# foot\n", false},
		{"the foot comment lost", "# head\na: 1 # one\nb: 3\n", false},
	} {
		err := d.prove([]byte(c.out), want)
		if c.ok != (err == nil) || (err != nil && !errors.Is(err, ErrNotLocal)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestAtFindsColumnsInAnyOrder holds at, which reads a line on from the last column it found there, to the byte offset of
// each column counted from the line's start, with columns asked for in random order, on ASCII lines and others.
func TestAtFindsColumnsInAnyOrder(t *testing.T) {
	text := []byte("k: [a, b]\r\né: {ü: 1, x: ñ}\nz: \"中文 x\"\n")
	d, err := openDocument(text, 1)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(randomSeed, 1))
	for range 500 {
		line := 1 + rng.IntN(3)
		content := []rune(string(d.f.content(line)))
		column := 1 + rng.IntN(len(content)+1)
		got, err := d.at(line, column)
		if want := len(string(content[:column-1])); err != nil || got != (pos{line, want}) {
			t.Fatalf("line %d column %d: %v %v, want offset %d", line, column, got, err, want)
		}
	}
	if _, err := d.at(2, len([]rune(string(d.f.content(2))))+2); !errors.Is(err, ErrNotLocal) {
		t.Errorf("a column past the line's end: %v", err)
	}
	if _, err := d.at(1, 11); !errors.Is(err, ErrNotLocal) {
		t.Errorf("a column past an ASCII line's end: %v", err)
	}
}

// The Value of a MoveItem is an index when it is an int or an int64 from 0 to math.MaxInt32, which no list reaches.
func TestItemIndex(t *testing.T) {
	for _, tc := range []struct {
		v    any
		want int
		ok   bool
	}{
		{0, 0, true},
		{3, 3, true},
		{int64(0), 0, true},
		{int64(7), 7, true},
		{int64(math.MaxInt32), math.MaxInt32, true},
		{-1, 0, false},
		{int64(-1), 0, false},
		{int64(math.MaxInt32) + 1, 0, false},
		{int64(math.MaxInt64), 0, false},
		{int64(math.MinInt64), 0, false},
		{1.0, 0, false},
		{"1", 0, false},
		{nil, 0, false},
	} {
		if got, ok := itemIndex(tc.v); got != tc.want || ok != tc.ok {
			t.Errorf("itemIndex(%#v) = %d, %v; want %d, %v", tc.v, got, ok, tc.want, tc.ok)
		}
	}
}
