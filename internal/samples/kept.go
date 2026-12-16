package samples

import (
	"slices"
	"strconv"
	"strings"
)

// Summary says in one line what an event comes to on its Binding, as a kept example event's summary: event, then what e expects of
// it, in the words of the built-in samples ("a draft pull request, which an exclude rule turns away").
func Summary(event string, e Expect) string {
	trigger := "a trigger"
	if e.Trigger != nil {
		trigger = "trigger " + strconv.Itoa(*e.Trigger)
	}
	rest := map[Outcome]string{
		OutcomeMatched:      "which " + trigger + " matches",
		OutcomeClosed:       "which " + trigger + " matches and which closes its thread",
		OutcomeRefused:      "which " + trigger + " matches and whose first turn is refused",
		OutcomeUnmatched:    "which no trigger matches",
		OutcomeExcluded:     "which an exclude rule turns away",
		OutcomeOtherBot:     "which is from a bot that no trigger names",
		OutcomeIgnored:      "which is ignored",
		OutcomeSelf:         "which is the agent's own",
		OutcomeUnmapped:     "which has no channel or thread the connection can use",
		OutcomeMalformed:    "which is not one JSON object the connection takes",
		OutcomeOtherChannel: "which is of a channel other than the Binding's",
	}[e.Outcome]
	if rest == "" {
		rest = "which comes to " + string(e.Outcome)
	}
	return event + ", " + rest
}

// KeptName is the name of a kept example event of the Binding binding ("namespace/name") that event describes: "<binding>/<event>",
// of the shape of a sample's name. Each part is in lower case, with each run of characters a name may not hold, and each '.' of the
// Binding's name, made one '-', and with the '-' and '.' at its ends cut off; an event left with nothing is "event". When the name is
// one of taken, in any case (two names that differ only in case would share one file on a file system that ignores case), the first
// of "-2", "-3", and so on that is not is added.
func KeptName(binding, event string, taken []string) string {
	_, name, found := strings.Cut(binding, "/")
	if !found {
		name = binding
	}
	base := slug(name, "abcdefghijklmnopqrstuvwxyz0123456789-", "binding") + "/" + slug(event, "abcdefghijklmnopqrstuvwxyz0123456789-_.", "event")
	inUse := func(name string) bool {
		return slices.ContainsFunc(taken, func(t string) bool { return strings.EqualFold(t, name) })
	}
	out := base
	for n := 2; inUse(out); n++ {
		out = base + "-" + strconv.Itoa(n)
	}
	return out
}

// slug is s in lower case, each run of characters not in allowed made one '-', with no two '-' in a row and no '-' or '.' at
// either end; or empty when that leaves nothing.
func slug(s, allowed, empty string) string {
	var b strings.Builder
	last := rune(0)
	for _, r := range strings.ToLower(s) {
		if !strings.ContainsRune(allowed, r) {
			r = '-'
		}
		if r == '-' && last == '-' {
			continue
		}
		b.WriteRune(r)
		last = r
	}
	if out := strings.Trim(b.String(), "-."); out != "" {
		return out
	}
	return empty
}
