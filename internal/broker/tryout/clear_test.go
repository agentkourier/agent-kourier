package tryout

import (
	"context"
	"fmt"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/secret"
)

// valueReader is an identity.SecretReader of values by the Secret's name.
type valueReader map[string]string

// Value implements identity.SecretReader.
func (r valueReader) Value(_ context.Context, _, name, _ string) (secret.Value, error) {
	return secret.New(r[name]), nil
}

// clear replaces each value read once, in one pass, the longest first: a short value does not rewrite the mark a longer one left, nor
// the mark of its own, and a value read twice is kept once.
func TestClearReplacesEachValueOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values []string
		in     string
		want   string
	}{
		{"a one-byte value", []string{"e"}, "review agent here", "r[redacted]vi[redacted]w ag[redacted]nt h[redacted]r[redacted]"},
		{"a value that starts another", []string{"abc", "abcdef"}, "name abcdef and abc", "name [redacted] and [redacted]"},
		{"a value inside another", []string{"abc", "xxabcyy"}, "xxabcyy abc", "[redacted] [redacted]"},
		{"a value read twice", []string{"abc", "abc"}, "abc", "[redacted]"},
		{"a value of the mark's own letters", []string{"d", "redacted"}, "redacted d", "[redacted] [redacted]"},
		{"a value as Go quotes it", []string{`a"b\c`}, `malformed HTTP response "a\"b\\c"`, `malformed HTTP response "[redacted]"`},
		{"a value split by a character that is deleted", []string{"abcdef"}, "abc\u200bdef", "[redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secrets := valueReader{}
			r := &readSecrets{SecretReader: secrets}
			for i, v := range tc.values {
				secrets[fmt.Sprintf("s%d", i)] = v
				if _, err := r.Value(t.Context(), "ns", fmt.Sprintf("s%d", i), "token"); err != nil {
					t.Fatal(err)
				}
			}
			if got := r.clear(tc.in); got != tc.want {
				t.Errorf("clear(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}
