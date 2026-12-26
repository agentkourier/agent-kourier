package tryout

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/agentkourier/agent-kourier/internal/identity"
	"github.com/agentkourier/agent-kourier/internal/redact"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// readSecrets is a SecretReader that keeps the distinct values it read, so that a text the agent chose can be cleared of them, whatever
// their shape: an agent that was sent a token can put it, bare, in its card.
type readSecrets struct {
	identity.SecretReader
	mu   sync.Mutex
	read []secret.Value
}

// Value implements identity.SecretReader.
func (r *readSecrets) Value(ctx context.Context, namespace, name, key string) (secret.Value, error) {
	v, err := r.SecretReader.Value(ctx, namespace, name, key)
	if err == nil && !v.IsEmpty() {
		r.mu.Lock()
		if !slices.ContainsFunc(r.read, func(w secret.Value) bool { return w.Reveal() == v.Reveal() }) {
			r.read = append(r.read, v)
		}
		r.mu.Unlock()
	}
	return v, err
}

// clear is s, normalized (redact.Normalize), with every value r read replaced with redact.Redacted, as it is and as Go quotes it, which
// is how an error quotes an answer. It clears s before it normalizes it and again after: normalizing deletes characters, such as a
// zero-width space, that a value can hold or that can split one. Each pass tries the longest value first, so that a value inside another
// is not left beside the other's mark. It is only for text the agent chose: run over text the config chose, it would tell whether that
// text is a Secret's value (CheckAgent).
func (r *readSecrets) clear(s string) string {
	r.mu.Lock()
	var values []string
	for _, v := range r.read {
		quoted := strconv.Quote(v.Reveal())
		values = append(values, v.Reveal(), quoted[1:len(quoted)-1])
	}
	r.mu.Unlock()
	slices.SortStableFunc(values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(values))
	for _, v := range values {
		pairs = append(pairs, v, redact.Redacted)
	}
	replacer := strings.NewReplacer(pairs...)
	first := replacer.Replace(s)
	if normalized := redact.Normalize(first); normalized != first {
		return replacer.Replace(normalized)
	}
	return first
}

// clearedError is err with text in place of its own: err's, cleared of the values the check read.
type clearedError struct {
	text string
	err  error
}

// Error implements error.
func (e clearedError) Error() string { return e.text }

// Unwrap returns the error that text stands for, so that a cancellation is found.
func (e clearedError) Unwrap() error { return e.err }
