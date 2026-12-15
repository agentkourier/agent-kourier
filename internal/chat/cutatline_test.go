package chat_test

import (
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/chat"
)

// CutAtLine keeps a text that fits, and cuts one that does not at its last line break that leaves room for the mark, with "…" on a
// line of its own; a text with no such line break is cut at the limit and ends in "…". What it returns is never past the limit, in
// UTF-16 units, and never splits a rune.
func TestCutAtLine(t *testing.T) {
	emoji := "\U0001F600" // two UTF-16 units
	for _, tc := range []struct {
		name  string
		s     string
		limit int
		want  string
	}{
		{"a text that fits", "one\ntwo", 7, "one\ntwo"},
		{"an empty text", "", 5, ""},
		{"cut at the last line break that fits", "one\ntwo\nthree", 10, "one\ntwo\n…"},
		{"cut at the only line break", "one\ntwo three", 10, "one\n…"},
		{"a line break at the very start is no line to keep", "\nabcdefghij", 6, "\nabcd…"},
		{"no line break: cut at the limit", "abcdefghijkl", 6, "abcde…"},
		{"a blank line before the cut keeps the text above it", "para one\n\npara two is long", 14, "para one\n\n…"},
		{"a rune of two units is not split", "ab" + emoji + "cd", 4, "ab…"},
		{"units, not bytes: four two-unit runes fit in eight", strings.Repeat(emoji, 4), 8, strings.Repeat(emoji, 4)},
		{"an invalid byte counts as one unit", "ab\xffcdef", 4, "ab\xff…"},
		{"a limit with no room for the mark", "abcdef", 1, "…"},
		{"a limit of nothing", "abcdef", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := chat.CutAtLine(tc.s, tc.limit)
			if got != tc.want {
				t.Errorf("CutAtLine(%q, %d) = %q; want %q", tc.s, tc.limit, got, tc.want)
			}
			if chat.Units(got) > max(tc.limit, 0) {
				t.Errorf("CutAtLine(%q, %d) = %q, %d units; past the limit", tc.s, tc.limit, got, chat.Units(got))
			}
		})
	}
}
