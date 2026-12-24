package redact

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The windows a path is timed at. The large one is the widest the entries are called with in production: an alert field is read up
// to 12000 bytes, a thread reply up to 4000 (docs/reference/stored-data.md). A path is timed on as many bytes at each: twelve runs at
// the small window against one at the large. A linear path takes as long at both, and a quadratic one twelve times as long at the large.
const (
	smallWindow = 1000
	largeWindow = 12000
)

// A run is quadratic if it takes more than quadraticRatio times as long at the large window as at the small one, on as many bytes,
// unless it took under quadraticFloor, and no run may take over slowLimit. The ratio leaves room on both sides: a linear path's 1 can
// be read two and a half times too high, and a quadratic one's 12 almost five times too low. A loaded machine reads them off, because
// CPU time is not a count of work: a thread that shares its core with a busy one, or runs on a slower or a lower-clocked core, uses
// more CPU time for the same instructions, and the least of several runs at one window need not have had the speed of the least at the
// other. One run at 4000 bytes against one at 12000, where a linear path takes 3 times as long and a quadratic one 9, passed a quadratic
// loop in CI: its small runs took 1.8 times as long a step as its fastest large one, so it was read at 5.0, against a ratio of 6.
//
// As many bytes at each window also means about as long a time, for a linear path, and as much garbage: a short run can fall whole
// into a moment when the machine is fast, or between two garbage collections (whose CPU time is the process's), and a long one seldom can.
//
// The ratio sees what 6 between 4000 and 12000 saw: a path that is part linear and part quadratic went over that when the quadratic
// part was the larger at 4000 bytes, and goes over this when it is about two thirds of the linear one there.
//
// A pair over suspectRatio is measured again, extraRuns more times, and the least of each counts.
const (
	quadraticRatio = 2.5
	suspectRatio   = 1.5
	quadraticFloor = 20 * time.Millisecond
	slowLimit      = 10 * time.Second
	extraRuns      = 5
)

// perfEntry is the call that a timing makes: the cut entry, the cut entry for text shown on one line (which reads the text twice,
// with its lines and joined) or the identifier entry.
type perfEntry struct {
	name string
	run  func(s string, window int)
}

var (
	perfCut      = perfEntry{"FreeTextCut", func(s string, n int) { FreeTextCut(s, n) }}
	perfCutLine  = perfEntry{"FreeTextCutLine", func(s string, n int) { FreeTextCutLine(s, n) }}
	perfIdentity = perfEntry{"IdentifierText", func(s string, _ int) { IdentifierText(s) }}
)

// perfShapes are texts of one unit repeated, which is how an agent or an alert makes a rule do the most work: a pair, a tag, a
// header, a table cell, a flag, a block header, a name that is a value. prefix comes once, before the first unit. via says which
// entries are timed on it (all of them, the cost under the race detector being what it is, would take minutes): the cut entry
// on all, and the others where their own work is the shape's.
var perfShapes = []struct {
	name, prefix, unit string
	via                []perfEntry
}{
	{"pairs", "", "password=x ", []perfEntry{perfCut, perfCutLine}},
	{"glued names in a cell", "| token | ", "pwd=", []perfEntry{perfCut, perfCutLine}}, // 3.4 s at 12000 in the round-3 audit of RF-1
	{"cells of pairs", "| token |", " pwd=x |", []perfEntry{perfCut, perfCutLine}},
	{"tags", "password: ", "!x ", []perfEntry{perfCut}},
	{"OAuth pairs", "", "access_token=x ", []perfEntry{perfCut, perfIdentity}},
	{"OAuth tags", "", "id_token: !x ", []perfEntry{perfCut, perfIdentity}},
	{"headers", "", "Authorization: Bearer ", []perfEntry{perfCut, perfIdentity}},
	{"cookies", "Cookie: ", "a=b; ", []perfEntry{perfCut}},
	{"user flags", "", "-u a:b ", []perfEntry{perfCut}},
	{"block headers", "", "password: | ", []perfEntry{perfCut}},
	{"block scalars", "", "password: |\n  x\n", []perfEntry{perfCut, perfCutLine}},
	{"nested names", "", "secret:\n  secret:\n", []perfEntry{perfCut}},
	{"continued flags", "", "--password \\\n  ", []perfEntry{perfCut, perfCutLine}},
	{"env entries", "", "- name: DB_PASSWORD\n", []perfEntry{perfCut}},
	{"open quotes", "", `password="`, []perfEntry{perfCut}},
	{"keys of keys", "", "password: token: ", []perfEntry{perfCut}},
}

// perfInput returns the shape's text, cut to n bytes.
func perfInput(i, n int) string {
	sh := perfShapes[i]
	return (sh.prefix + strings.Repeat(sh.unit, n/len(sh.unit)+1))[:n]
}

// slowOrQuadratic says why the times at the small and the large window are not a linear path's, or returns "": the large is over
// slowLimit, or over ratio times the small (and over quadraticFloor).
func slowOrQuadratic(small, large time.Duration, ratio float64) string {
	switch {
	case large > slowLimit:
		return "over " + slowLimit.String()
	case float64(large) > ratio*float64(small) && large > quadraticFloor:
		return fmt.Sprintf("more than %g times as long as at the small window, on as many bytes, so a quadratic path", ratio)
	}
	return ""
}

// cpuTimeOf returns a measure for timeWindows: the CPU time the process uses (see cpuTime) while run works on largeWindow bytes, a
// window at a time.
func cpuTimeOf(run func(window int)) func(window int) time.Duration {
	return func(window int) time.Duration {
		start := cpuTime()
		for range largeWindow / window {
			run(window)
		}
		return cpuTime() - start
	}
}

// timeWindows measures the small and the large window, and says whether the pair is a linear path's. A pair over suspectRatio is
// measured again, extraRuns more times, the two windows in turn, and the least of each counts: a loaded machine can slow a run, and
// seldom the least of several.
func timeWindows(measure func(window int) time.Duration) (small, large time.Duration, verdict string) {
	small, large = measure(smallWindow), measure(largeWindow)
	if slowOrQuadratic(small, large, suspectRatio) != "" {
		for range extraRuns {
			small = min(small, measure(smallWindow))
			large = min(large, measure(largeWindow))
		}
	}
	return small, large, slowOrQuadratic(small, large, quadraticRatio)
}

// TestEntriesAreLinearInTheirWindow holds the entries to their work on repeated units at the widest production window: the time at 12000
// bytes is at most quadraticRatio times the time of as many bytes at 1000, and no run takes ten seconds. A quadratic path fails it:
// RF-1's table cell of pairs took 0.3 s at 4000 and 3.4 s at 12000 where main takes 2 ms and 6 ms. Under -race it takes a few seconds
// (the entries are about 20 times slower there), and it is skipped under -short.
func TestEntriesAreLinearInTheirWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("timing, several seconds under the race detector")
	}
	for i, sh := range perfShapes {
		for _, e := range sh.via {
			small, large, verdict := timeWindows(cpuTimeOf(func(n int) { e.run(perfInput(i, n), n) }))
			t.Logf("%-24s %-16s %10v at %d, %10v at %d, %.1f times", sh.name, e.name, small.Round(time.Microsecond), smallWindow, large.Round(time.Microsecond), largeWindow, float64(large)/float64(small))
			if verdict != "" {
				t.Errorf("%s through %s: %v at %d bytes and %v at %d: %s", sh.name, e.name, small, smallWindow, large, largeWindow, verdict)
			}
		}
	}
}

// TestBlockScalarEndIsLinear times the search for a block scalar's end by itself, once for each header of a text of them. Through the
// entries it takes a few milliseconds, which quadraticFloor passes whatever the ratio, and under the race detector the rest of the
// entry's work hides it in the ratio, so a search that reads to the end of the text for each header fails here and not there.
func TestBlockScalarEndIsLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	const (
		unit    = "password: |\n  日本語日本語\n" // not ASCII: its characters cost more to count
		header  = len("password: ")         // where a unit's "|" is
		repeats = 50                        // takes a quadratic search well over quadraticFloor
	)
	small, large, verdict := timeWindows(cpuTimeOf(func(n int) {
		s := strings.Repeat(unit, n/len(unit))
		for range repeats {
			for at := header; at < len(s); at += len(unit) {
				if got, want := blockScalarEnd(s, at, at+1), at-header+len(unit)-1; got != want {
					t.Fatalf("the scalar whose header is at %d ends at %d, want %d", at, got, want)
				}
			}
		}
	}))
	t.Logf("%v at %d, %v at %d, %.1f times", small, smallWindow, large, largeWindow, float64(large)/float64(small))
	if verdict != "" {
		t.Errorf("%v at %d bytes and %v at %d: %s", small, smallWindow, large, largeWindow, verdict)
	}
}

// TestWindowsVerdict holds the verdict to fixed times, so that no machine's speed has a part in it: which pairs are a linear path's and
// which a quadratic one's, with each window slowed as a loaded machine slows it, and which pairs are measured again.
func TestWindowsVerdict(t *testing.T) {
	const (
		ms   = time.Millisecond
		once = 1
		all  = 1 + extraRuns
	)
	// The times are the script's: the nth measure of a window returns its nth time, and the last one from there on.
	tests := []struct {
		name         string
		small, large []time.Duration
		quadratic    bool
		slow         bool
		measures     int
	}{
		{name: "linear", small: []time.Duration{120 * ms}, large: []time.Duration{120 * ms}, measures: once},
		{name: "linear, the large window at half the speed", small: []time.Duration{120 * ms}, large: []time.Duration{240 * ms}, measures: all},
		{name: "linear, one large run held up", small: []time.Duration{120 * ms}, large: []time.Duration{900 * ms, 130 * ms}, measures: all},
		{name: "linear, the small window at half the speed", small: []time.Duration{240 * ms}, large: []time.Duration{120 * ms}, measures: once},
		{name: "quadratic", small: []time.Duration{120 * ms}, large: []time.Duration{1440 * ms}, quadratic: true, measures: all},
		// The speeds of the loop that passed in CI: 0.58 ns a step in every small run, and 0.32 in the fastest large one.
		{name: "quadratic, the small window at half the speed", small: []time.Duration{220 * ms}, large: []time.Duration{2600 * ms, 1440 * ms}, quadratic: true, measures: all},
		{name: "quadratic, the small window at a quarter of the speed", small: []time.Duration{480 * ms}, large: []time.Duration{1440 * ms}, quadratic: true, measures: all},
		{name: "linear to 4000 bytes and quadratic above", small: []time.Duration{120 * ms}, large: []time.Duration{360 * ms}, quadratic: true, measures: all},
		{name: "at the ratio", small: []time.Duration{100 * ms}, large: []time.Duration{quadraticRatio * 100 * ms}, measures: all},
		{name: "over the ratio", small: []time.Duration{100 * ms}, large: []time.Duration{quadraticRatio*100*ms + 1}, quadratic: true, measures: all},
		{name: "quadratic, at the floor", small: []time.Duration{quadraticFloor / 12}, large: []time.Duration{quadraticFloor}, measures: once},
		{name: "quadratic, over the floor", small: []time.Duration{quadraticFloor / 12}, large: []time.Duration{quadraticFloor + 1}, quadratic: true, measures: all},
		{name: "linear, over the limit", small: []time.Duration{slowLimit}, large: []time.Duration{slowLimit + 1}, slow: true, measures: all},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := map[int]int{}
			_, _, verdict := timeWindows(func(window int) time.Duration {
				script := map[int][]time.Duration{smallWindow: tt.small, largeWindow: tt.large}[window]
				n := calls[window]
				calls[window]++
				return script[min(n, len(script)-1)]
			})
			if got := strings.Contains(verdict, "quadratic"); got != tt.quadratic {
				t.Errorf("quadratic = %v, want %v (verdict %q)", got, tt.quadratic, verdict)
			}
			if got := strings.HasPrefix(verdict, "over "); got != tt.slow {
				t.Errorf("over the limit = %v, want %v (verdict %q)", got, tt.slow, verdict)
			}
			if calls[smallWindow] != tt.measures || calls[largeWindow] != tt.measures {
				t.Errorf("measured the small window %d times and the large %d, want %d of each", calls[smallWindow], calls[largeWindow], tt.measures)
			}
		})
	}
}

// The check sees a quadratic path and passes a linear one in the times it really takes, with the work of a loop standing in for a
// rule: a linear loop and a quadratic one, timed as the entries are. Both take the same number of steps at the large window, enough
// to go well over quadraticFloor there, so that the linear one passes by its ratio.
func TestTimingSeesAQuadraticPath(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	var sink int
	loop := func(steps int) {
		sum := 0
		for i := range steps {
			sum += i ^ steps
		}
		sink += sum
	}
	for _, tt := range []struct {
		name      string
		run       func(n int)
		quadratic bool
	}{
		{"linear", func(n int) { loop(3 * largeWindow * n) }, false},
		{"quadratic", func(n int) { loop(3 * n * n) }, true},
	} {
		small, large, verdict := timeWindows(cpuTimeOf(tt.run))
		t.Logf("%s loop: %v at %d, %v at %d, %.1f times", tt.name, small, smallWindow, large, largeWindow, float64(large)/float64(small))
		if got := verdict != ""; got != tt.quadratic {
			t.Errorf("a %s loop: %v at %d, %v at %d: verdict %q", tt.name, small, smallWindow, large, largeWindow, verdict)
		}
	}
	_ = sink
}
