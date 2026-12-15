package fakecma_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// seen is what a stream delivered: each event's type, and the text of each agent.message.
type seen struct{ types, said []string }

// events reads stream on a goroutine of its own until the test ends, so that a test can wait for an event with a
// timeout, or check that none comes.
func events(t *testing.T, stream adapter.EventStream) <-chan adapter.Event {
	t.Helper()
	ch := make(chan adapter.Event, 64)
	go func() {
		defer close(ch)
		for stream.Next() {
			ch <- stream.Current()
		}
	}()
	t.Cleanup(func() { _ = stream.Close() })
	return ch
}

// until reads ch until an event of type want, and returns what it read, that event included.
func until(t *testing.T, ch <-chan adapter.Event, want string, reason ...string) seen {
	t.Helper()
	var s seen
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("the stream ended after %q, before a %s", s.types, want)
			}
			s.types = append(s.types, ev.Type)
			if ev.Type == fakecma.TypeAgentMessage && len(ev.Content) == 1 {
				s.said = append(s.said, ev.Content[0].Text)
			}
			if ev.Type == want && (len(reason) == 0 || ev.StopReason != nil && ev.StopReason.Type == reason[0]) {
				return s
			}
		case <-timeout:
			t.Fatalf("no %s %v after %q", want, reason, s.types)
		}
	}
}

// quiet checks that ch delivers nothing for a while.
func quiet(t *testing.T, ch <-chan adapter.Event, what string) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("%s: the stream delivered %+v, want nothing", what, ev)
	case <-time.After(100 * time.Millisecond):
	}
}

// budgetStops is a fake whose agent stops a message's turn at the budget, as stop says, and answers any later message
// as Echo does, and the SDK of it, with a session whose budget is 100 cents, all consumed, and its stream.
func budgetStops(t *testing.T, stop []fakecma.Event) (*fakecma.Server, *adapter.SDK, string, <-chan adapter.Event) {
	t.Helper()
	fake := fakecma.New()
	first := true
	fake.SetScript(func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
		if in.Type == fakecma.TypeUserMessage && first {
			first = false
			return append([]fakecma.Event{fakecma.Running(), fakecma.Say("part one")}, stop...)
		}
		return fakecma.Echo(ctx, s, in)
	})
	sdk := serve(t, fake)
	id, err := sdk.CreateSession(t.Context(), "t", nil, cents(100))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := sdk.Stream(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	ch := events(t, stream)
	if err := sdk.Send(t.Context(), id, adapter.UserMessage("work")); err != nil {
		t.Fatal(err)
	}
	got := until(t, ch, fakecma.TypeStatusIdle)
	fake.SetListCost(id, 100)
	if want := []string{fakecma.TypeStatusRunning, fakecma.TypeUserMessage, fakecma.TypeAgentMessage, fakecma.TypeThreadIdle,
		fakecma.TypeStatusIdle}; !slices.Equal(got.types, want) {
		t.Fatalf("the stopped turn delivered %q, want %q", got.types, want)
	}
	return fake, sdk, id, ch
}

// A turn stopped at the budget in the middle of its work ends with a thread idle and a session idle, both
// budget_reached, and leaves the session at its budget with its work left: a message is refused (400), and an
// interrupt is taken and does nothing, not even an echo. A raise resumes the work by itself, with no event sent:
// status_running, then the work left as given.
func TestStopAtBudgetResumesOnARaise(t *testing.T) {
	fake, sdk, id, ch := budgetStops(t, fakecma.StopAtBudget(fakecma.Say("part two"), fakecma.Idle("end_turn")))
	fake.SetResumeDelay(10 * time.Millisecond)
	if s, _ := fake.Session(id); !s.AtBudget || len(s.Left) != 2 {
		t.Fatalf("the session is at its budget: %v, with %d events left; want true and 2", s.AtBudget, len(s.Left))
	}
	var apiErr *anthropic.Error
	if err := sdk.Send(t.Context(), id, adapter.UserMessage("refused")); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("a message at the budget: %v, want a 400", err)
	}
	if err := sdk.Send(t.Context(), id, adapter.Outbound{Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	quiet(t, ch, "after an interrupt at the budget")
	if got := fake.Received(id); got[len(got)-1].Type != fakecma.TypeUserInterrupt {
		t.Fatalf("received %+v, want the interrupt taken", got)
	}
	if s, _ := fake.Session(id); !s.AtBudget {
		t.Fatal("an interrupt at the budget took the session off it")
	}

	if err := sdk.SetBudget(t.Context(), id, cents(200)); err != nil {
		t.Fatalf("a raise: %v", err)
	}
	got := until(t, ch, fakecma.TypeStatusIdle)
	if want := []string{fakecma.TypeStatusRunning, fakecma.TypeAgentMessage, fakecma.TypeStatusIdle}; !slices.Equal(got.types, want) ||
		!slices.Equal(got.said, []string{"part two"}) {
		t.Fatalf("after the raise the stream delivered %q saying %q, want %q saying the work left", got.types, got.said, want)
	}
	if s, _ := fake.Session(id); s.AtBudget || s.Left != nil {
		t.Fatalf("after the raise the session is at its budget: %v, with %d events left; want neither", s.AtBudget, len(s.Left))
	}
}

// A removal of the budget resumes the work left as a raise does.
func TestStopAtBudgetResumesOnARemoval(t *testing.T) {
	fake, sdk, id, ch := budgetStops(t, fakecma.StopAtBudget(fakecma.Say("part two"), fakecma.Idle("end_turn")))
	fake.SetResumeDelay(10 * time.Millisecond)
	if err := sdk.SetBudget(t.Context(), id, nil); err != nil {
		t.Fatalf("a removal: %v", err)
	}
	if got := until(t, ch, fakecma.TypeStatusIdle); !slices.Equal(got.said, []string{"part two"}) {
		t.Fatalf("after the removal the session said %q, want the work left", got.said)
	}
}

// A message sent after the raise, before the session resumes by itself, is taken once the session has published its
// work left: its echo, and its answer, come after the old work's output, in one running period, as the live API
// ordered them.
func TestAMessageAfterARaiseFollowsTheWorkLeft(t *testing.T) {
	fake, sdk, id, ch := budgetStops(t, fakecma.StopAtBudget(fakecma.Say("part two")))
	fake.SetResumeDelay(time.Hour)
	if err := sdk.SetBudget(t.Context(), id, cents(200)); err != nil {
		t.Fatal(err)
	}
	quiet(t, ch, "after the raise, before the delay")
	if err := sdk.Send(t.Context(), id, adapter.UserMessage("next")); err != nil {
		t.Fatal(err)
	}
	got := until(t, ch, fakecma.TypeStatusIdle)
	if want := []string{fakecma.TypeStatusRunning, fakecma.TypeAgentMessage, fakecma.TypeStatusRunning, fakecma.TypeUserMessage,
		fakecma.TypeAgentMessage, fakecma.TypeStatusIdle}; !slices.Equal(got.types, want) ||
		!slices.Equal(got.said, []string{"part two", "echo: next"}) {
		t.Fatalf("the stream delivered %q saying %q, want %q saying the work left first", got.types, got.said, want)
	}
}

// An interrupt sent after the raise, before the work the session resumes has published its status_running, is taken
// and dropped: no echo, and the work runs to its end.
func TestAnInterruptBeforeTheResumedRunningIsDropped(t *testing.T) {
	fake, sdk, id, ch := budgetStops(t, fakecma.StopAtBudget(fakecma.Say("part two"), fakecma.Idle("end_turn")))
	fake.SetResumeDelay(200 * time.Millisecond)
	if err := sdk.SetBudget(t.Context(), id, cents(200)); err != nil {
		t.Fatal(err)
	}
	if err := sdk.Send(t.Context(), id, adapter.Outbound{Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	got := until(t, ch, fakecma.TypeStatusIdle)
	if want := []string{fakecma.TypeStatusRunning, fakecma.TypeAgentMessage, fakecma.TypeStatusIdle}; !slices.Equal(got.types, want) ||
		!slices.Equal(got.said, []string{"part two"}) {
		t.Fatalf("the stream delivered %q saying %q, want %q saying the work left, and no echo", got.types, got.said, want)
	}
	quiet(t, ch, "after the resumed work")
}

// An interrupt sent once the resumed work has published its status_running drops what it has not yet published: the
// session echoes it, and the primary thread and the session idle with end_turn. Here the session waits at a Hold,
// running, when the interrupt comes.
func TestAnInterruptStopsResumedWork(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	fake, sdk, id, ch := budgetStops(t, fakecma.StopAtBudget(fakecma.Say("part two"), fakecma.Hold(release),
		fakecma.Say("part three"), fakecma.Idle("end_turn")))
	fake.SetResumeDelay(10 * time.Millisecond)
	if err := sdk.SetBudget(t.Context(), id, cents(200)); err != nil {
		t.Fatal(err)
	}
	if got := until(t, ch, fakecma.TypeAgentMessage); !slices.Equal(got.types, []string{fakecma.TypeStatusRunning, fakecma.TypeAgentMessage}) {
		t.Fatalf("the session resumed with %q, want status_running and the work left", got.types)
	}
	if err := sdk.Send(t.Context(), id, adapter.Outbound{Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	got := until(t, ch, fakecma.TypeStatusIdle, "end_turn")
	if want := []string{fakecma.TypeUserInterrupt, fakecma.TypeThreadIdle, fakecma.TypeStatusIdle}; !slices.Equal(got.types, want) {
		t.Fatalf("the interrupt delivered %q, want %q, and none of the work", got.types, want)
	}
	quiet(t, ch, "after the interrupt")
}

// A turn stopped at the budget as it ended leaves nothing: a raise publishes a stray status_idle with end_turn by
// itself, and nothing else. An interrupt to the idle session is echoed, and nothing follows it. The next message is
// answered as usual.
func TestEndAtBudgetLeavesAStrayIdle(t *testing.T) {
	fake, sdk, id, ch := budgetStops(t, fakecma.EndAtBudget())
	fake.SetResumeDelay(10 * time.Millisecond)
	if s, _ := fake.Session(id); !s.AtBudget || s.Left != nil {
		t.Fatalf("the session is at its budget: %v, with %d events left; want true and none", s.AtBudget, len(s.Left))
	}
	if err := sdk.SetBudget(t.Context(), id, cents(200)); err != nil {
		t.Fatal(err)
	}
	if got := until(t, ch, fakecma.TypeStatusIdle, "end_turn"); !slices.Equal(got.types, []string{fakecma.TypeStatusIdle}) {
		t.Fatalf("the raise delivered %q, want a stray idle alone", got.types)
	}
	quiet(t, ch, "after the stray idle")
	if err := sdk.Send(t.Context(), id, adapter.Outbound{Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	if got := until(t, ch, fakecma.TypeUserInterrupt); len(got.types) != 1 {
		t.Fatalf("an interrupt to the idle session delivered %q, want its echo alone", got.types)
	}
	quiet(t, ch, "after an interrupt to the idle session")
	if err := sdk.Send(t.Context(), id, adapter.UserMessage("next")); err != nil {
		t.Fatal(err)
	}
	if got := until(t, ch, fakecma.TypeStatusIdle); !slices.Equal(got.said, []string{"echo: next"}) {
		t.Fatalf("the next turn said %q, want its answer", got.said)
	}
}
