package authoring

import (
	"errors"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

// The limits page states the bound on a value that a refusal repeats.
func TestLimitsPageStatesTheBoundOnAQuotedValue(t *testing.T) {
	limitsdoc.Bytes(t, "uiQuoted", MaxQuoted)
}

func TestQuoted(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"a name", "none.yaml", `"none.yaml"`},
		{"at the bound", strings.Repeat("n", MaxQuoted), `"` + strings.Repeat("n", MaxQuoted) + `"`},
		{"past the bound", strings.Repeat("n", MaxQuoted+1), `"` + strings.Repeat("n", MaxQuoted) + `"…`},
		{"cut at a character", strings.Repeat("n", MaxQuoted-1) + "é", `"` + strings.Repeat("n", MaxQuoted-1) + `"…`},
		{"a line break, an escape and a bidirectional override", "a\nb\x1b[31m\u202e", `"a\nb\x1b[31m\u202e"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := quoted(tc.in); got != tc.want {
				t.Errorf("quoted = %s; want %s", got, tc.want)
			}
		})
	}
}

// A refusal of a change or an event repeats a value sent escaped, and no longer than its bound however long the value was.
func TestARefusalBoundsAndEscapesTheValueSent(t *testing.T) {
	long := "\x1b[31m\n" + strings.Repeat("v", 1<<20)
	own := func(t *testing.T, s *Session) {
		t.Helper()
		if err := s.SetEvent(Event{Kind: EventWebhook, Body: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(e Edit) Change { return Change{Edit: &EditChange{Object: githubBindingID, Edit: e}} }
	for _, tc := range []struct {
		name   string
		empty  bool
		change Change
	}{
		{"a file's name", false, Change{ReplaceFile: &ReplaceFile{Name: long}}},
		{"a recipe's name", true, Change{UseRecipe: long}},
		{"an edit's object", false, Change{Edit: &EditChange{Object: long, Edit: Edit{Path: "spec"}}}},
		{"an edit's path", false, edit(Edit{Op: SetScalar, Path: "spec." + long, Value: "x"})},
		{"an entry's key", false, edit(Edit{Op: RenameEntry, Path: "spec.chat." + long, Key: long})},
		{"a kept event's Binding", false, Change{Keep: &Keep{Object: long, Description: "x"}}},
		{"a kept event to remove", false, Change{Unkeep: &Unkeep{Name: long}}},
		{"a kept event to write anew", false, Change{Rekeep: &Rekeep{Name: long}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, nil)
			if !tc.empty {
				s = newSession(t, recipeFiles(t, "webhook-github"))
			}
			own(t, s)
			_, err := s.Apply(t.Context(), 1, tc.change)
			boundedRefusal(t, err)
		})
	}
	t.Run("an event's kind", func(t *testing.T) {
		boundedRefusal(t, newSession(t, nil).SetEvent(Event{Kind: long}))
	})
}

// boundedRefusal fails the test unless err is a refusal that repeats the start of a long value, on one line and bounded.
func boundedRefusal(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrRefused) && !errors.Is(err, ErrBadEdit) {
		t.Fatalf("%.300v; want a refusal", err)
	}
	if text := err.Error(); len(text) > 1000 || !strings.Contains(text, "vvv") || strings.ContainsAny(text, "\x1b\n") {
		t.Errorf("a refusal of %d bytes: %.300q; want the value's start, escaped and cut", len(text), text)
	}
}
