package authoring

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"

	"github.com/agentkourier/agent-kourier/internal/config"
)

// recipeFiles returns every recipe file, examples/recipes/*/kourier/*.yaml, by its path from the repository's root.
func recipeFiles(t *testing.T) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "examples", "recipes", "*", "kourier", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no recipe file found under examples/recipes")
	}
	files := map[string][]byte{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.ToSlash(strings.TrimPrefix(p, filepath.Join("..", "..")+string(filepath.Separator)))] = data
	}
	return files
}

// place is a path in a document as validation problems write it, and the line of the file that holds its key or item.
type place struct {
	path string
	line int
	key  string // the last key of the path, "" for an item
}

// places walks the node tree of each document of text and returns every path in it with the line that holds the path's
// last key or item, in the whole text. It parses each document alone, as Locate does not have to: the oracle is the
// tree's own lines, offset by the line Documents gives the document.
func places(t *testing.T, text []byte) map[int][]place {
	t.Helper()
	out := map[int][]place{}
	for _, d := range config.Documents(text) {
		var root yaml.Node
		if err := yaml.Unmarshal(d.Data, &root); err != nil {
			t.Fatalf("document %d: %v", d.N, err)
		}
		var walk func(n *yaml.Node, path string)
		walk = func(n *yaml.Node, path string) {
			switch n.Kind {
			case yaml.MappingNode:
				for i := 0; i+1 < len(n.Content); i += 2 {
					k := n.Content[i]
					p := k.Value
					if path != "" {
						p = path + "." + k.Value
					}
					out[d.N] = append(out[d.N], place{p, d.Line - 1 + k.Line, k.Value})
					walk(n.Content[i+1], p)
				}
			case yaml.SequenceNode:
				for i, item := range n.Content {
					p := fmt.Sprintf("%s[%d]", path, i)
					out[d.N] = append(out[d.N], place{p, d.Line - 1 + item.Line, ""})
					walk(item, p)
				}
			}
		}
		walk(root.Content[0], "")
	}
	return out
}

// lineOf returns line n of text, from 1.
func lineOf(text []byte, n int) string {
	lines := strings.Split(string(text), "\n")
	if n < 1 || n > len(lines) {
		return ""
	}
	return lines[n-1]
}

// checkEveryPath locates every path of every document of text and requires the line that holds its key or item, a line
// that has the key's text on it, or a "-" or "[" before the item.
func checkEveryPath(t *testing.T, name string, text []byte) int {
	t.Helper()
	count := 0
	for n, ps := range places(t, text) {
		for _, p := range ps {
			count++
			got := Locate(text, n, p.path)
			if got != p.line {
				t.Errorf("%s#%d %s: line %d (%q), want %d (%q)", name, n, p.path, got, lineOf(text, got), p.line, lineOf(text, p.line))
				continue
			}
			l := lineOf(text, got)
			if p.key != "" && !strings.Contains(l, p.key) {
				t.Errorf("%s#%d %s: line %d is %q, which does not hold the key %q", name, n, p.path, got, l, p.key)
			}
			if p.key == "" && !strings.ContainsAny(l, "-[") {
				t.Errorf("%s#%d %s: line %d is %q, which holds no item", name, n, p.path, got, l)
			}
		}
	}
	return count
}

// Every path of every recipe file locates to the line that holds its key or item, in block style and in flow style (the
// recipes write metadata and a trigger's match on one line).
func TestLocateEveryPathOfEveryRecipe(t *testing.T) {
	files := recipeFiles(t)
	total := 0
	for _, name := range slices.Sorted(maps.Keys(files)) {
		total += checkEveryPath(t, name, files[name])
	}
	if total < 500 {
		t.Errorf("only %d paths were located: the walk missed the recipes", total)
	}
}

// The same paths locate to their lines when a recipe's three files are one file of several documents: the lines are the
// whole file's, not the document's, after a leading separator, a document that is only a comment and an empty one.
func TestLocateEveryPathInAFileOfSeveralDocuments(t *testing.T) {
	files := recipeFiles(t)
	for _, recipe := range []string{"webhook-github", "prompt-agent-teams", "sre-triage"} {
		var b bytes.Buffer
		b.WriteString("---\n# the whole recipe in one file\n---\n")
		for _, f := range []string{"agentbackend.yaml", "chatconnection.yaml", "binding.yaml"} {
			data := files["examples/recipes/"+recipe+"/kourier/"+f]
			if data == nil {
				t.Fatalf("no %s in recipe %s", f, recipe)
			}
			b.Write(data)
			b.WriteString("---\n---\n")
		}
		if n := len(config.Documents(b.Bytes())); n != 3 {
			t.Fatalf("%s: %d documents, want 3", recipe, n)
		}
		checkEveryPath(t, recipe, b.Bytes())
	}
}

// Lines read by hand from a file of two documents, in block and flow style.
const twoDocuments = `# a comment before the first document
apiVersion: agentkourier.dev/v1alpha1
kind: ChatConnection
metadata: {name: github, namespace: acme}
spec:
  platform: webhook
  webhook:
    fields:
      - {name: event, header: X-GitHub-Event, kind: id}
      - name: action
        from: [/action,
          /other/action]
---
apiVersion: agentkourier.dev/v1alpha1
kind: Binding
metadata:
  name: reviews
  namespace: acme
spec:
  chat:
    triggers:
      - type: webhookEvent
        match: {event: '^pull_request$',
          action: '^opened$'}
      - type: webhookEvent
        match:
          event: '^issue_comment$'
          action: '^created$'
        promptTemplate: |
          A comment.
    base: &base {name: x}
    copy: *base
`

func TestLocate(t *testing.T) {
	text := []byte(twoDocuments)
	for _, tc := range []struct {
		doc  int
		path string
		want int
	}{
		{1, "", 1},
		{1, "kind", 3},
		{1, "metadata", 4},
		{1, "metadata.name", 4},
		{1, "metadata.namespace", 4},
		{1, "spec.webhook.fields", 8},
		{1, "spec.webhook.fields[0]", 9},
		{1, "spec.webhook.fields[0].kind", 9},
		{1, "spec.webhook.fields[1]", 10},
		{1, "spec.webhook.fields[1].from", 11},
		{1, "spec.webhook.fields[1].from[0]", 11},
		{1, "spec.webhook.fields[1].from[1]", 12},
		{2, "", 14},
		{2, "metadata.name", 17},
		{2, "spec.chat.triggers[0]", 22},
		{2, "spec.chat.triggers[0].match.event", 23},
		{2, "spec.chat.triggers[0].match.action", 24},
		{2, "spec.chat.triggers[1].match", 26},
		{2, "spec.chat.triggers[1].match.action", 28},
		{2, "spec.chat.triggers[1].promptTemplate", 29},
		// An alias is followed to what it names.
		{2, "spec.chat.copy", 32},
		{2, "spec.chat.copy.name", 31},
		// A path whose last parts the text does not have: the deepest part it has.
		{2, "spec.chat.triggers[0].match.number", 23},
		{2, "spec.chat.triggers[1].exclude.draft", 25},
		{2, "spec.chat.triggers[7].type", 21},
		{2, "spec.chat.connectionRef.name", 20},
		{2, "spec.agent", 19},
		{2, "spec.chat.nope.triggers", 20},
		{2, "status", 14},
		{1, "spec.webhook.fields[1].from[2]", 11},
		// A part below a scalar, and parts that are not a key or an index of what they are under.
		{2, "spec.chat.triggers[0].type.name", 22},
		{2, "spec.chat.triggers.type", 21},
		{2, "spec.chat[0]", 20},
		{2, "spec.chat.triggers[x].type", 21},
		{2, "spec.chat.triggers[-1].type", 21},
		{2, "spec.chat.triggers[1", 21},
		// A document the file does not have: the first line.
		{3, "metadata.name", 1},
		{0, "", 1},
	} {
		if got := Locate(text, tc.doc, tc.path); got != tc.want {
			t.Errorf("Locate(#%d, %q) = %d (%q), want %d (%q)", tc.doc, tc.path, got, lineOf(text, got), tc.want, lineOf(text, tc.want))
		}
	}
}

// A document that does not parse locates every path to the line the parser names, made absolute in the file, kept within the
// document; when the parser names none, to the document's first line. A document after it locates as usual.
func TestLocateInADocumentThatDoesNotParse(t *testing.T) {
	const good = "apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: a, namespace: ns}\nspec: {url: \"http://a.example\"}\n"
	for _, tc := range []struct {
		name   string
		text   string
		doc    int
		want   int
		next   int    // the line of metadata.name in the document after, 0 when there is none
		loader string // LoadFiles' problem for the document, when it names the same line
	}{
		{
			name:   "a key indented under a scalar",
			text:   good + "---\nkind: Binding\nmetadata:\n  name: b\n   namespace: ns\n---\n" + good,
			doc:    2,
			want:   9,
			next:   13,
			loader: "f.yaml#2: document starting at line 6: yaml: line 4: mapping values are not allowed in this context",
		},
		{
			name:   "a tab",
			text:   good + "---\n# the Binding\nkind: Binding\nspec:\n\tchat: {}\n",
			doc:    2,
			want:   9,
			loader: "f.yaml#2: document starting at line 6: yaml: line 4: found character that cannot start any token",
		},
		{
			// The parser names the line before the one with the problem here, and that is the line Locate gives.
			name: "a flow mapping left open",
			text: good + "---\nkind: Binding\nmetadata: {name: b\n",
			doc:  2,
			want: 6,
		},
		{
			name: "an unclosed quote",
			text: "kind: Binding\nspec:\n  a: \"x\n  b: 1\n---\n" + good,
			doc:  1,
			want: 3,
			next: 8,
		},
		{
			// The parser names line 3 of a document of two lines.
			name: "an unclosed quote on the first line names a line past the document",
			text: "a: \"x\nb: 1\n---\n" + good,
			doc:  1,
			want: 2,
			next: 6,
		},
		{
			name: "no line named",
			text: good + "---\n# the Binding\nkind: Binding\nspec: *nowhere\n",
			doc:  2,
			want: 6,
		},
		{
			name: "a separator the reader refuses",
			text: good + "---\n# the Binding\nkind: Binding\n--- foo\n" + good,
			doc:  2,
			want: 6,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := []byte(tc.text)
			for _, path := range []string{"", "kind", "metadata.name", "spec.chat.triggers[0].match.action"} {
				if got := Locate(text, tc.doc, path); got != tc.want {
					t.Errorf("Locate(#%d, %q) = %d (%q), want %d (%q)", tc.doc, path, got, lineOf(text, got), tc.want, lineOf(text, tc.want))
				}
			}
			if tc.next != 0 {
				if got := Locate(text, tc.doc+1, "metadata.name"); got != tc.next {
					t.Errorf("the document after: metadata.name at line %d (%q), want %d", got, lineOf(text, got), tc.next)
				}
			}
			if tc.loader != "" {
				_, err := config.LoadFiles(context.Background(), []config.File{{Name: "f.yaml", Data: text}})
				if !strings.Contains(fmt.Sprint(err), tc.loader) {
					t.Errorf("LoadFiles: %v\nwant the problem %q", err, tc.loader)
				}
			}
		})
	}
}

// repeatRE reads the line of the first repeated key from LoadFiles' problem, and startRE the line its document starts on.
var (
	repeatRE = regexp.MustCompile(`line (\d+): key .* already set in map`)
	startRE  = regexp.MustCompile(`document starting at line (\d+): `)
)

// A key written twice in one mapping is a problem the loader names with the line its second value starts on, and Locate
// gives that line for any path in the document, as for a document that does not parse. Each line is the loader's own.
func TestLocateARepeatedKey(t *testing.T) {
	const (
		head = "apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: a, namespace: ns}\n"
		good = head + "spec: {url: \"http://a.example\"}\n"
	)
	for _, tc := range []struct {
		name string
		text string
		doc  int
		want int
	}{
		{"at the top", head + "spec: {url: \"http://a.example\"}\nspec: {url: \"http://b.example\"}\n", 1, 5},
		{"nested", head + "spec:\n  url: \"http://a.example\"\n  dialect: a2a\n  url: \"http://b.example\"\n", 1, 7},
		{"in a flow mapping", head + "spec: {url: \"http://a.example\", url: \"http://b.example\"}\n", 1, 4},
		{"quoted and plain", head + "spec:\n  url: \"http://a.example\"\n  \"url\": \"http://b.example\"\n", 1, 6},
		{"two booleans of YAML 1.1", head + "spec:\n  url: \"http://a.example\"\n  x: {y: a, true: b}\n", 1, 6},
		{"the first of two", head + "spec:\n  url: \"http://a.example\"\n  dialect: a\n  dialect: b\n  url: c\n", 1, 7},
		{"in a later document", good + "---\n# the second\n" + head + "spec: {url: \"http://a.example\"}\nspec: {url: x}\n", 2, 11},
		{"a block mapping below the key", head + "spec:\n  url: \"http://a.example\"\nspec:\n  url: x\n", 1, 7},
		{"a blank line and a comment before the value", head + "spec:\n  url: \"http://a.example\"\nspec:\n\n  # c\n  url: x\n", 1, 9},
		{"a block sequence below the key", head + "spec:\n  url: \"http://a.example\"\nspec:\n- a\n", 1, 7},
		{"a scalar below the key", head + "spec:\n  url: \"http://a.example\"\n  url:\n    \"http://b.example\"\n", 1, 7},
		{"an empty value", head + "spec:\n  url: \"http://a.example\"\n  url:\n", 1, 6},
		{"a literal block", head + "spec:\n  url: \"http://a.example\"\n  url: |\n    x\n", 1, 6},
		{"an anchored block", head + "spec:\n  url: \"http://a.example\"\n  url: &x\n    a: 1\n", 1, 6},
		{"an alias below the key", head + "spec:\n  url: &u \"http://a.example\"\n  url:\n    *u\n", 1, 7},
		{"a flow sequence below the key", head + "spec:\n  url: \"http://a.example\"\n  url:\n    [a]\n", 1, 7},
		{"the kind", head + "kind:\n  AgentBackend\nspec: {url: \"http://a.example\"}\n", 1, 5},
		{
			"in a sequence item",
			"apiVersion: agentkourier.dev/v1alpha1\nkind: Binding\nmetadata: {name: a, namespace: ns}\nspec:\n  chat:\n" +
				"    triggers:\n      - type: a\n        type: b\n",
			1, 8,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := []byte(tc.text)
			_, err := config.LoadFiles(context.Background(), []config.File{{Name: "f.yaml", Data: text}})
			repeat, start := repeatRE.FindStringSubmatch(fmt.Sprint(err)), startRE.FindStringSubmatch(fmt.Sprint(err))
			if repeat == nil || start == nil {
				t.Fatalf("LoadFiles names no repeated key: %v", err)
			}
			n, _ := strconv.Atoi(repeat[1])
			s, _ := strconv.Atoi(start[1])
			if s-1+n != tc.want {
				t.Fatalf("LoadFiles names line %d of the document starting at line %d, want line %d of the file", n, s, tc.want)
			}
			for _, path := range []string{"", "kind", "metadata.name", "spec.url"} {
				if got := Locate(text, tc.doc, path); got != tc.want {
					t.Errorf("Locate(#%d, %q) = %d (%q), want %d (%q)", tc.doc, path, got, lineOf(text, got), tc.want, lineOf(text, tc.want))
				}
			}
		})
	}
	// Keys the loader does not read as a repeat are not one: a number and a string, a case of "yes" that YAML 1.1 does not
	// read as a boolean, and two merges of different keys.
	for _, text := range []string{
		head + "spec:\n  url: \"http://a.example\"\n  x: {1: a, \"1\": b, yES: c, yes: d}\n",
		head + "b: &b {x: 1}\nc: &c {z: 2}\nspec:\n  url: \"http://a.example\"\n  <<: *b\n  <<: *c\n",
	} {
		_, err := config.LoadFiles(context.Background(), []config.File{{Name: "f.yaml", Data: []byte(text)}})
		if repeatRE.MatchString(fmt.Sprint(err)) {
			t.Errorf("LoadFiles names a repeated key: %v", err)
		}
		before, _, _ := strings.Cut(text, "  url:")
		want := strings.Count(before, "\n") + 1
		if got := Locate([]byte(text), 1, "spec.url"); got != want {
			t.Errorf("Locate(spec.url) = %d, want %d in\n%s", got, want, text)
		}
	}
}

func TestParserLine(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		want int
	}{
		{"yaml: line 4: did not find expected node content", 4},
		{"error converting YAML to JSON: yaml: line 12: mapping values are not allowed in this context", 12},
		{"yaml: unknown anchor 'nope' referenced", 0},
		{"yaml: line : nothing", 0},
		{"yaml: line 99999999999999999999: too far", 0},
		{"", 0},
	} {
		if got := parserLine(tc.msg); got != tc.want {
			t.Errorf("parserLine(%q) = %d, want %d", tc.msg, got, tc.want)
		}
	}
}
