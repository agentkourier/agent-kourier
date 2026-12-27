package authoring

import (
	"strconv"
	"strings"

	"github.com/agentkourier/agent-kourier/internal/redact"
)

// MaxQuoted is the most bytes of a value that a refusal repeats: a name, a kind, a path or a key that the request sent, or that the set
// holds, is cut there, so that a refusal's length does not grow with what was sent.
const MaxQuoted = 128

// quoted is s as a refusal repeats it: its first MaxQuoted bytes, cut at a character and with "…" after the closing quote when it is
// longer, in double quotes with every character that does not print escaped (strconv.Quote).
func quoted(s string) string {
	if len(s) <= MaxQuoted {
		return strconv.Quote(s)
	}
	return strconv.Quote(s[:redact.RuneBoundary(s, MaxQuoted)]) + "…"
}

// headerList is names, which the engine took as header names and so hold nothing to escape, as a refusal lists them: each cut at
// MaxQuoted bytes, "…" after it when it is longer.
func headerList(names []string) string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if len(n) > MaxQuoted {
			n = n[:MaxQuoted] + "…"
		}
		out = append(out, n)
	}
	return strings.Join(out, ", ")
}
