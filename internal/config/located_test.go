package config

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
)

// place is what a problem of a load says of where it is and what it is, read from its values.
type place struct {
	File                  string
	Document, Line        int
	Kind, Namespace, Name string
	Path, Message         string // Path is empty for a problem that names no field, and Message is then the whole problem
}

// placesOf reads each problem of err, a load's, as a *Located that holds a *v1alpha1.FieldError when it names a field. Each must
// still wrap ErrInvalid, and its text must be the Located's.
func placesOf(t *testing.T, err error) []place {
	t.Helper()
	var out []place
	for _, e := range flatten(err) {
		var loc *Located
		if !errors.As(e, &loc) {
			t.Fatalf("problem %q is not a *Located", e)
		}
		if !errors.Is(e, ErrInvalid) || loc.Error() != e.Error() || !errors.Is(loc, loc.Err) {
			t.Errorf("problem %q: ErrInvalid %t, Located's text %q, unwraps to its problem %t", e, errors.Is(e, ErrInvalid), loc.Error(),
				errors.Is(loc, loc.Err))
		}
		p := place{File: loc.File, Document: loc.Document, Line: loc.Line, Kind: loc.Kind, Namespace: loc.Namespace, Name: loc.Name,
			Message: loc.Err.Error()}
		if fe := (*v1alpha1.FieldError)(nil); errors.As(loc.Err, &fe) && fe.Error() == loc.Err.Error() {
			p.Path, p.Message = fe.Path, fe.Message
		}
		out = append(out, p)
	}
	return out
}

// Every problem of a load is a *Located with its file and document, and every one that names a field holds a *v1alpha1.FieldError
// with that field's path. The text of each is the one that TestLoadRejects holds.
func TestLoadProblemsAreLocated(t *testing.T) {
	binding := func(doc, line int, path, message string) place {
		return place{"b.yaml", doc, line, "Binding", "sre", "sre-alerts", path, message}
	}
	noChannel := strings.Replace(bindingDoc, ", channel: C0123456789", "", 1)
	tests := []struct {
		name  string
		files map[string]string
		want  []place
	}{
		{"a misspelt field", map[string]string{"b.yaml": strings.Replace(bindingDoc, "channel:", "chanel:", 1)}, []place{
			binding(1, 1, "spec.chat.chanel", "unknown field"),
			binding(1, 1, "spec.chat.channel", "required"),
		}},
		{"a YAML syntax error", map[string]string{"b.yaml": "kind: [Binding\n"}, []place{
			{File: "b.yaml", Document: 1, Line: 1,
				Message: "document starting at line 1: yaml: line 1: did not find expected ',' or ']'"},
		}},
		{"a YAML syntax error in the second document", map[string]string{"b.yaml": bindingDoc + "---\nmetadata: { name: x\n"}, []place{
			{File: "b.yaml", Document: 2, Line: 9, Message: "document starting at line 9: yaml: line 1: did not find expected ',' or '}'"},
		}},
		{"not a mapping", map[string]string{"b.yaml": "- a\n- b\n"}, []place{
			{File: "b.yaml", Document: 1, Line: 1, Message: "document must be a mapping"},
		}},
		{"wrong apiVersion", map[string]string{"b.yaml": strings.Replace(bindingDoc, "agentkourier.dev/v1alpha1", "agentkourier.dev/v1", 1)}, []place{
			binding(1, 1, "", `apiVersion "agentkourier.dev/v1" is not supported, must be agentkourier.dev/v1alpha1`),
		}},
		{"a type error", map[string]string{"b.yaml": bindingDoc + "  interactions: { askUser: x }\n"}, []place{
			binding(1, 1, "", "json: cannot unmarshal string into Go struct field Interactions.spec.interactions.askUser of type bool"),
		}},
		{"status in a Binding file", map[string]string{"b.yaml": bindingDoc + statusDoc}, []place{
			binding(1, 1, "status", "a file may not set it, remove it"),
		}},
		{"a duplicate", map[string]string{"b.yaml": bindingDoc + "---\n" + bindingDoc}, []place{
			binding(2, 9, "", "duplicate of b.yaml#1"),
		}},
		{"documents numbered past blank ones", map[string]string{"b.yaml": "---\n" + backendDoc + "---\n# only a comment\n---\n" + noChannel}, []place{
			binding(2, 9, "spec.chat.channel", "required"),
		}},
		{"a document with no name", map[string]string{"b.yaml": strings.Replace(bindingDoc, "name: sre-alerts, ", "", 1)}, []place{
			{"b.yaml", 1, 1, "Binding", "sre", "", "metadata.name", "required"},
		}},
		{"a file past the size limit", map[string]string{"big.yaml": "# " + strings.Repeat("x", maxFileSize) + "\n"}, []place{
			{File: "big.yaml", Message: "file is larger than 1048576 bytes"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(context.Background(), write(t, tc.files))
			if err == nil {
				t.Fatal("Load succeeded, want problems")
			}
			if got := placesOf(t, err); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("problems:\n%+v\nwant:\n%+v", got, tc.want)
			}
		})
	}
}

// LoadFiles places a name given twice at that file, with no document.
func TestLoadFilesPlacesARepeatedName(t *testing.T) {
	_, err := LoadFiles(context.Background(), []File{{Name: "b.yaml", Data: []byte(bindingDoc)}, {Name: "b.yaml", Data: []byte(bindingDoc)}})
	want := []place{{File: "b.yaml", Message: "the name is given more than once"}}
	if got := placesOf(t, err); !reflect.DeepEqual(got, want) {
		t.Errorf("problems = %+v, want %+v", got, want)
	}
}

// A Located reads as the loader's problems always have: what is not known of the place is left out.
func TestLocatedText(t *testing.T) {
	problem := errors.New("it is wrong")
	for _, tc := range []struct {
		loc  Located
		want string
	}{
		{Located{File: "a.yaml", Err: problem}, "a.yaml: it is wrong"},
		{Located{File: "a.yaml", Document: 2, Line: 7, Err: problem}, "a.yaml#2: it is wrong"},
		{Located{File: "a.yaml", Document: 2, Kind: "Binding", Err: problem}, "a.yaml#2 Binding: it is wrong"},
		{Located{File: "a.yaml", Document: 2, Kind: "Binding", Name: "x", Err: problem}, "a.yaml#2 Binding x: it is wrong"},
		{Located{File: "a.yaml", Document: 2, Kind: "Binding", Namespace: "sre", Name: "x", Err: problem}, "a.yaml#2 Binding sre/x: it is wrong"},
		{Located{File: "a.yaml", Document: 1, Kind: "Binding", Namespace: "sre", Name: "x",
			Err: &v1alpha1.FieldError{Path: "spec.chat.triggers[0].match.text", Message: "invalid regular expression: `a: (`"}},
			"a.yaml#1 Binding sre/x: spec.chat.triggers[0].match.text: invalid regular expression: `a: (`"},
	} {
		if got := tc.loc.Error(); got != tc.want {
			t.Errorf("%+v.Error() = %q, want %q", tc.loc, got, tc.want)
		}
	}
}

// The text of a problem is the loader's of old, byte for byte, even for a file whose name starts with white space: the location of
// a problem found after the document's header is read is trimmed, and that of a file or of a document that does not parse is not.
func TestLoadProblemsKeepTheirTextForAFileNamedWithASpace(t *testing.T) {
	_, err := LoadFiles(context.Background(), []File{
		{Name: " a.yaml", Data: []byte(strings.Replace(bindingDoc, "agentkourier.dev/v1alpha1", "v1", 1))},
		{Name: " b.yaml", Data: []byte("kind: [Binding\n")},
		{Name: " c.yaml", Data: []byte("apiVersion: v1\n")},
		{Name: " d.yaml", Data: []byte("- a\n")},
	})
	want := []string{
		`a.yaml#1 Binding sre/sre-alerts: apiVersion "v1" is not supported, must be agentkourier.dev/v1alpha1`,
		" b.yaml#1: document starting at line 1: yaml: line 1: did not find expected ',' or ']'",
		`c.yaml#1: apiVersion "v1" is not supported, must be agentkourier.dev/v1alpha1`,
		" d.yaml#1: document must be a mapping",
	}
	placesOf(t, err) // each is a *Located whose text is the problem's
	var got []string
	for _, e := range flatten(err) {
		got = append(got, e.Error())
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("problems:\n%q\nwant:\n%q", got, want)
	}
}

// DecodeStrict reports each unknown field as a *v1alpha1.FieldError.
func TestDecodeStrictUnknownFieldIsAFieldError(t *testing.T) {
	var obj struct {
		A string `json:"a"`
	}
	err := DecodeStrict([]byte("a: x\nb: y\n"), &obj)
	var fe *v1alpha1.FieldError
	if !errors.As(err, &fe) || fe.Path != "b" || fe.Message != "unknown field" || err.Error() != "b: unknown field" {
		t.Errorf("DecodeStrict = %v, want one *FieldError at b", err)
	}
}

// leadingPath is a field path at the start of a problem's text, followed by ": ", as every problem with one field reads.
var leadingPath = regexp.MustCompile(`^([A-Za-z0-9_.\[\]]+): `)

// Every problem of every config that TestLoadRejects refuses is a *Located, and every one whose text after the location starts with a
// field path is a whole *v1alpha1.FieldError with exactly that path: a check that formats its own "path: message" in place of a
// FieldError fails here. The one exception is the decoder's type error, which starts with "json: ", the name of its package and
// not a field.
func TestLoadRejectsPlacesEveryProblem(t *testing.T) {
	for _, tc := range loadRejects {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(context.Background(), write(t, tc.files))
			if err == nil {
				t.Fatal("Load succeeded, want problems")
			}
			for _, e := range flatten(err) {
				var loc *Located
				if !errors.As(e, &loc) || loc.Error() != e.Error() {
					t.Errorf("problem %q is not a *Located", e)
					continue
				}
				m := leadingPath.FindStringSubmatch(loc.Err.Error())
				if m == nil || m[1] == "json" {
					continue
				}
				var fe *v1alpha1.FieldError
				if !errors.As(loc.Err, &fe) || fe.Error() != loc.Err.Error() || fe.Path != m[1] {
					t.Errorf("problem %q names the field %s and is not a *v1alpha1.FieldError with that path", e, m[1])
				}
			}
		})
	}
}
