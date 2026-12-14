package config

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Documents splits a file as Load does: the documents that are not blank, numbered from 1, each with the line it
// starts on, and a separator the reader refuses as the last Document, with Err set and no Data.
func TestDocuments(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want []Document
	}{
		{"empty", "", nil},
		{"only comments", "# a\n\n# b\n", nil},
		{"one document", "a: 1\nb: 2\n", []Document{{N: 1, Line: 1, Data: []byte("a: 1\nb: 2\n")}}},
		{"no newline at the end", "a: 1", []Document{{N: 1, Line: 1, Data: []byte("a: 1\n")}}},
		{"a leading separator is kept", "---\na: 1\n", []Document{{N: 1, Line: 1, Data: []byte("---\na: 1\n")}}},
		{
			"blank documents are skipped and not counted",
			"# head\n---\na: 1\n---\n---\n# only a comment\n---\nb: 2\nc: 3\n---\nd: 4\n",
			[]Document{
				{N: 1, Line: 3, Data: []byte("a: 1\n")},
				{N: 2, Line: 8, Data: []byte("b: 2\nc: 3\n")},
				{N: 3, Line: 11, Data: []byte("d: 4\n")},
			},
		},
		{"line ends of CRLF", "a: 1\r\n---\r\nb: 2\r\n", []Document{{N: 1, Line: 1, Data: []byte("a: 1\n")}, {N: 2, Line: 3, Data: []byte("b: 2\n")}}},
		{
			"a refused separator ends the file at the document it is in",
			"a: 1\n---\n# blank\n---\nb: 2\n--- foo\nc: 3\n",
			[]Document{
				{N: 1, Line: 1, Data: []byte("a: 1\n")},
				{N: 2, Line: 5, Err: errors.New("invalid Yaml document separator: foo")},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Documents([]byte(tc.data))
			if len(got) != len(tc.want) {
				t.Fatalf("got %d documents %+v, want %d", len(got), got, len(tc.want))
			}
			for i := range got {
				g, w := got[i], tc.want[i]
				if g.N != w.N || g.Line != w.Line || string(g.Data) != string(w.Data) || fmt.Sprint(g.Err) != fmt.Sprint(w.Err) {
					t.Errorf("document %d: got {N:%d Line:%d Data:%q Err:%v}, want {N:%d Line:%d Data:%q Err:%v}",
						i, g.N, g.Line, g.Data, g.Err, w.N, w.Line, w.Data, w.Err)
				}
				if g.Err != nil && g.Data != nil {
					t.Errorf("document %d has Err and Data %q", i, g.Data)
				}
			}
		})
	}
}

// The loader names each document by the number and line Documents gives it: every problem LoadFiles reports for a file
// is at one of its Documents, and a document that does not decode is named with the line Documents says it starts on.
func TestDocumentsNumberAsLoadReports(t *testing.T) {
	data := "# head\n---\n" + backendDoc + "---\n# only a comment\n---\nmetadata: { name: x\n---\n" +
		strings.Replace(bindingDoc, ", channel: C0123456789", "", 1) + "---\nc: 1\n--- foo\n"
	_, err := LoadFiles(context.Background(), []File{{Name: "f.yaml", Data: []byte(data)}})
	if err == nil {
		t.Fatal("LoadFiles accepted a file with problems")
	}
	docs := Documents([]byte(data))
	var at []string
	for _, d := range docs {
		at = append(at, fmt.Sprintf("f.yaml#%d", d.N))
	}
	var got []string
	for _, line := range strings.Split(err.Error(), "\n") {
		got = append(got, strings.SplitN(strings.SplitN(line, ":", 2)[0], " ", 2)[0])
	}
	// The backend decodes; the broken document, the Binding with no channel and the refused separator are problems.
	if want := at[1:]; !reflect.DeepEqual(got, want) {
		t.Fatalf("problems at %q, want %q (documents %+v)\n%v", got, want, docs, err)
	}
	for _, d := range docs[1:] {
		if d.Err == nil && !strings.HasPrefix(string(d.Data), "metadata: { name: x") {
			continue
		}
		if want := fmt.Sprintf("f.yaml#%d: document starting at line %d: ", d.N, d.Line); !strings.Contains(err.Error(), want) {
			t.Errorf("no problem starts %q:\n%v", want, err)
		}
	}
}
