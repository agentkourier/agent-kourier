package live_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/chat/slack"
	"github.com/agentkourier/agent-kourier/internal/outbox"
	"github.com/agentkourier/agent-kourier/internal/render/live"
	"github.com/agentkourier/agent-kourier/internal/secret"
	"github.com/agentkourier/agent-kourier/internal/store"
	"github.com/agentkourier/agent-kourier/internal/testutil"
	"github.com/agentkourier/agent-kourier/test/fakeslack"

	slackgo "github.com/slack-go/slack"
)

var errTooLong = slackgo.SlackErrorResponse{Err: "msg_too_long"}

// fullSlack is the way to a Slack whose streaming messages hold all they can. It sits under the adapter, so it sees what the adapter
// sends, the text it had held back included.
type fullSlack struct {
	next http.RoundTripper
	// full refuses, with code, a call that adds content to a stream: text, a card or blocks. A stop that adds none is let through.
	full atomic.Bool
	code string
	// footer refuses blocks alone; stops refuses every stop; starts refuses every start.
	footer, stops, starts atomic.Bool
	refused               atomic.Int32 // the calls that carried content, and the starts, that were refused
	lose                  atomic.Int32 // how many stops are applied and their answer lost
}

func (f *fullSlack) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, err
	}
	stop := r.URL.Path == "/chat.stopStream"
	text, blocks := form.Get("chunks") != "" || form.Get("markdown_text") != "", form.Get("blocks") != ""
	switch {
	case f.starts.Load() && r.URL.Path == "/chat.startStream":
		f.refused.Add(1)
		return refusal(r, f.code), nil
	case !stop && r.URL.Path != "/chat.appendStream":
	case f.full.Load() && (text || blocks), f.footer.Load() && blocks:
		f.refused.Add(1)
		return refusal(r, f.code), nil
	case stop && f.stops.Load():
		return refusal(r, f.code), nil
	case stop && f.lose.Add(-1) >= 0:
		resp, err := f.next.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		_ = resp.Body.Close()
		return nil, errors.New("connection reset")
	}
	return f.next.RoundTrip(r)
}

func refusal(r *http.Request, code string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"ok":false,"error":"` + code + `"}`)), Request: r}
}

// fills puts a fullSlack, which refuses with code, under the platform of the Renderer.
func (e *env) fills(t *testing.T, code string) *fullSlack {
	t.Helper()
	f := &fullSlack{next: e.rec, code: code}
	c := slack.New(slack.Config{BotToken: secret.New("xoxb-fake"), AppToken: secret.New("xapp-fake"), APIURL: e.fake.URL() + "/", HTTPClient: &http.Client{Transport: f}})
	e.use(slack.NewPlatform(c, "ns/conn"))
	e.live = newRenderer(t, e.cfg)
	return f
}

// bot is the messages of the thread under its root.
func (e *env) bot() []fakeslack.Message { return e.fake.Thread("C1", e.root)[1:] }

// rated is a turn that streams and ends with a footer.
var rated = live.Turn{Mode: v1alpha1.OutputLive, Recipient: "U1", Footer: []chat.Part{chat.Context{Text: "rate it"}}}

// A turn that fanned out fills its message with cards before the answer comes, and Slack refuses the answer. The stream is
// stopped with the cards it shows, and the answer is a message of its own, sent at once.
func TestAnAnswerThatAFullStreamRefusesIsPosted(t *testing.T) {
	for name, stops := range map[string]bool{"stopped": false, "the stop refused too": true} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			f := e.fills(t, "msg_too_long")
			run, _, outcome := e.observed(t, rated)
			release := e.hold() // both events come before the first write: a result after it would wait for a window that the clock never opens
			t.Cleanup(release)
			run.Handle(call("c1", "search", nil))
			run.Handle(result("c1", map[string]any{"output": "x"}))
			release()
			testutil.Eventually(t, "the card", func() bool {
				got := e.bot()
				return len(got) == 1 && len(got[0].Tasks()) == 1 && got[0].Tasks()[0].Status == "complete"
			})
			f.full.Store(true)
			f.stops.Store(stops)
			run.Handle(text("a", "the whole answer"))
			run.Handle(agent.FinalEvent{})
			e.finish(t, run)
			got := e.bot()
			if len(got) != 2 {
				t.Fatalf("%d messages %+v; want the stream and the answer", len(got), got)
			}
			if got[0].Streaming != stops || len(got[0].Tasks()) != 1 || got[0].Text != "" {
				t.Errorf("the stream %+v; want it stopped, unless Slack refuses that, with its card", got[0])
			}
			if got[1].Text != "the whole answer" || strings.Count(string(got[1].Blocks), "rate it") != 1 {
				t.Errorf("the post %+v; want the whole answer, with the footer", got[1])
			}
			if n := f.refused.Load(); n != 2 {
				t.Errorf("%d refusals; want two: the stop, and the stop without its footer", n)
			}
			if o := outcome(); o != "delivered" {
				t.Errorf("outcome %q; want delivered", o)
			}
		})
	}
}

// The adapter holds back text it was given until its line is decided, so the renderer has handed over all of a reply that Slack
// does not show yet. A refusal at the final must not take that for a reply that is shown.
func TestTextTheAdapterHeldBackIsNotTakenForShown(t *testing.T) {
	for name, reply := range map[string]string{
		"a backtick": "Cause:\nrestart `payments` and scale to 3",
		"a table":    "Pods:\n\n| pod | state |\n|---|---|\n| a | down |",
	} {
		for footer, turn := range map[string]live.Turn{"a footer": rated, "no footer": {Mode: v1alpha1.OutputLive, Recipient: "U1"}} {
			t.Run(name+", "+footer, func(t *testing.T) {
				e := setup(t)
				f := e.fills(t, "msg_too_long")
				run, _, outcome := e.observed(t, turn)
				run.Handle(text("a", reply))
				testutil.Eventually(t, "the stream to start", func() bool { return len(e.bot()) == 1 })
				if strings.Contains(e.bot()[0].Text, "payments") || strings.Contains(e.bot()[0].Text, "down") {
					t.Fatalf("the stream shows %q: the adapter held nothing back, and the test proves nothing", e.bot()[0].Text)
				}
				f.full.Store(true)
				run.Handle(agent.FinalEvent{})
				e.finish(t, run)
				got := e.bot()
				if len(got) != 2 || got[0].Streaming || !strings.Contains(got[1].Text, reply[len(reply)-6:]) {
					t.Fatalf("messages %+v; want the stream stopped, and the whole reply posted", got)
				}
				if o := outcome(); o != "delivered" {
					t.Errorf("outcome %q; want delivered", o)
				}
			})
		}
	}
}

// A text refused while the turn runs moves the turn to a message that is updated, and the stream is not left open.
func TestATurnWhoseStreamFillsGoesOnInAPost(t *testing.T) {
	e := setup(t)
	f := e.fills(t, "msg_too_long")
	run := e.stream(t)
	run.Handle(text("a", "Run `x"))
	testutil.Eventually(t, "the stream to start", func() bool { return len(e.bot()) == 1 })
	f.full.Store(true)
	run.Handle(text("a", "Run `x`\nnow"))
	e.window(t)
	testutil.Eventually(t, "the post", func() bool {
		got := e.bot()
		return len(got) == 2 && !got[0].Streaming && strings.HasSuffix(got[1].Text, "now")
	})
	run.Handle(text("a", "Run `x`\nnow, please"))
	run.Handle(agent.FinalEvent{})
	e.finish(t, run)
	if got := e.bot(); len(got) != 2 || !strings.HasSuffix(got[1].Text, "now, please") {
		t.Fatalf("messages %+v; want the stream as it was, and the whole answer", got)
	}
}

// A stop that is refused for its footer alone is made again without it, and the reply is not posted a second time.
func TestAStreamRefusedForItsFooterAloneIsNotPostedAgain(t *testing.T) {
	e := setup(t)
	f := e.fills(t, "invalid_blocks")
	f.footer.Store(true)
	run, _, outcome := e.observed(t, rated)
	run.Handle(text("a", "Run `x`"))
	testutil.Eventually(t, "the stream to start", func() bool { return len(e.bot()) == 1 })
	run.Handle(agent.FinalEvent{})
	e.finish(t, run)
	if got := e.bot(); len(got) != 1 || got[0].Streaming || !strings.Contains(got[0].Text, "x") {
		t.Fatalf("messages %+v; want the one stream, stopped, with the whole reply", got)
	}
	if o := outcome(); o != "delivered" || !strings.Contains(e.logs.String(), "without its footer") {
		t.Errorf("outcome %q, logs:\n%s\nwant delivered, and a warning that the footer was left off", o, e.logs)
	}
}

// The last of the text comes with the stop when it and the final arrive together. A stop refused for its footer alone is made again
// with that text and no footer, so the end of the answer is neither lost nor posted beside the stream.
func TestTheLastTextIsKeptWhenItsStopIsRefusedForTheFooter(t *testing.T) {
	for _, code := range []string{"invalid_blocks", "msg_too_long"} {
		t.Run(code, func(t *testing.T) {
			e := setup(t)
			e.fills(t, code).footer.Store(true)
			run, _, outcome := e.observed(t, rated)
			run.Handle(text("a", "Hel"))
			testutil.Eventually(t, "the stream to start", func() bool { return len(e.bot()) == 1 })
			release := e.hold()
			t.Cleanup(release)
			run.Handle(text("a", "Hello, `x`"))
			run.Handle(agent.FinalEvent{})
			release()
			e.finish(t, run)
			if got := e.bot(); len(got) != 1 || got[0].Streaming || !strings.HasPrefix(got[0].Text, "Hello") || !strings.Contains(got[0].Text, "x") {
				t.Fatalf("messages %+v; want the one stream, stopped, with the whole reply", got)
			}
			if o := outcome(); o != "delivered" || !strings.Contains(e.logs.String(), "without its footer") {
				t.Errorf("outcome %q, logs:\n%s\nwant delivered, and a warning that the footer was left off", o, e.logs)
			}
		})
	}
}

// A reply that moved off its stream is still the turn's: the people it names are recorded under the turn, so that a question of the
// same turn does not notify them again, and counts them towards the cap.
func TestAReplyThatLeftItsStreamNotifiesAPersonOnce(t *testing.T) {
	e := setup(t)
	f := e.fills(t, "msg_too_long")
	run, _, outcome := e.observed(t, mentionTurn(v1alpha1.OutputLive, "U1"))
	run.Handle(text("a", "ask "))
	testutil.Eventually(t, "the stream to start", func() bool { return len(e.bot()) == 1 })
	f.full.Store(true)
	run.Handle(text("a", "ask @sam"))
	run.Handle(agent.FinalEvent{})
	e.finish(t, run)
	if o := outcome(); o != "delivered" || len(e.bot()) < 2 {
		t.Fatalf("outcome %q, messages %+v; want the reply posted", o, e.bot())
	}
	e.live.NotifyQuestionMentions(t.Context(), live.MentionTarget{Source: "turn-1", Binding: "ns/b", Channel: "C1", Thread: e.root, Mentions: declaredPeople, MaxMentions: 2}, []string{"@sam ok?"})
	for source, want := range map[string]bool{"turn-1": true, outbox.RepostedSource("turn-1"): false} {
		_, err := e.store.GetOutbox(t.Context(), outbox.ID(outbox.MentionSource(source, "U0SAM"), store.OutboxNotice))
		if got := err == nil; got != want {
			t.Errorf("a mention under %s: %v (%v); want %v", source, got, err, want)
		}
	}
}

// After a restart, a turn that ends with nothing of its own cannot know what the post in place of its stream says, so it leaves the
// post, with its text, and says so in the log.
func TestAPostLeftByAnEarlierProcessIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		earlier func(e *env, t *testing.T)
		n       int
	}{
		"a stream given up": {func(e *env, t *testing.T) { e.leftOpen(t, "Hel") }, 2},
		"a stream never started": {func(e *env, t *testing.T) {
			if _, err := e.store.CreateOutbox(t.Context(), store.OutboxEntry{ID: outbox.ID("turn-1", "reply"), EventID: "turn-1", Role: "reply", Channel: "C1", Thread: e.root, CreatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			tc.earlier(e, t)
			post := chat.Message{Fallback: "Hello", Parts: []chat.Part{chat.Body{Markdown: "Hello"}, chat.Context{Text: "Calling search"}}}
			if _, err := e.cfg.Sender.Send(t.Context(), outbox.Post{Source: outbox.RepostedSource("turn-1"), Role: "reply", Channel: "C1", Thread: e.root, Out: chat.Say(post)}); err != nil {
				t.Fatal(err)
			}
			again, cancel := e.startFor(t, live.Turn{Mode: v1alpha1.OutputLive, Recipient: "U1", Recovered: true})
			cancel()
			e.finish(t, again)
			got := e.bot()
			if len(got) != tc.n || got[0].Streaming || got[len(got)-1].Text != "Hello" {
				t.Fatalf("messages %+v; want no open stream, and the post with its text", got)
			}
			if !strings.Contains(e.logs.String(), "may still show the agent as working") {
				t.Errorf("logs:\n%s\nwant a warning about the post", e.logs)
			}
		})
	}
}

// A final that keeps failing on the stream, in a way that may pass, is handed to the outbox once the attempts are used up, and the
// stream is stopped.
func TestAFinalThatKeepsFailingOnTheStreamIsPosted(t *testing.T) {
	e := setup(t)
	f := e.fills(t, "internal_error")
	run, _, outcome := e.observed(t, live.Turn{Mode: v1alpha1.OutputLive, Recipient: "U1"})
	run.Handle(text("a", "Hel"))
	testutil.Eventually(t, "the stream to start", func() bool { return len(e.bot()) == 1 })
	f.full.Store(true)
	run.Handle(text("a", "Hello"))
	run.Handle(agent.FinalEvent{})
	e.finish(t, run)
	if got := e.bot(); len(got) != 2 || got[0].Streaming || got[1].Text != "Hello" {
		t.Fatalf("messages %+v; want the stream stopped and the answer posted", got)
	}
	if n, o := f.refused.Load(), outcome(); n < 5 || o != "delivered" {
		t.Errorf("%d tries, outcome %q; want the 5 attempts, then delivered", n, o)
	}
}

// A stream that never starts, refused each time in a way that may pass, costs the turn no answer either: once the attempts are used
// up, the reply is handed to the outbox. A turn that was cut short has none to post.
func TestAFinalWhoseStreamNeverStartsIsPosted(t *testing.T) {
	for name, cut := range map[string]bool{"an answer": false, "cut short": true} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			f := e.fills(t, "internal_error")
			f.starts.Store(true)
			run, cancel, outcome := e.observed(t, rated)
			run.Handle(text("a", "the whole answer"))
			if cut {
				testutil.Eventually(t, "a refused start", func() bool { return f.refused.Load() > 0 })
				cancel()
			} else {
				run.Handle(agent.FinalEvent{})
			}
			e.finish(t, run)
			got := e.bot()
			if cut {
				if len(got) != 0 {
					t.Fatalf("messages %+v; want none for a turn with no answer", got)
				}
				return
			}
			if len(got) != 1 || got[0].Text != "the whole answer" || strings.Count(string(got[0].Blocks), "rate it") != 1 {
				t.Fatalf("messages %+v; want the whole answer posted once, with its footer", got)
			}
			if n, o := f.refused.Load(), outcome(); n != 5 || o != "delivered" {
				t.Errorf("%d starts, outcome %q; want the 5 attempts, then delivered", n, o)
			}
		})
	}
}

// A stop that Slack applied and whose answer was lost finds the stream ended on the next try. The message is updated to the whole
// reply, and nothing is posted beside it.
func TestAStopWhoseAnswerWasLostLeavesTheReplyOnce(t *testing.T) {
	e := setup(t)
	f := e.fills(t, "msg_too_long")
	run, _, outcome := e.observed(t, rated)
	run.Handle(text("a", "Hel"))
	testutil.Eventually(t, "the stream to start", func() bool { return len(e.bot()) == 1 })
	f.lose.Store(1)
	run.Handle(text("a", "Hello"))
	run.Handle(agent.FinalEvent{})
	e.finish(t, run)
	got := e.bot()
	if len(got) != 1 || got[0].Text != "Hello" || strings.Count(string(got[0].Blocks), "rate it") != 1 {
		t.Fatalf("messages %+v; want one, with the reply and its footer once", got)
	}
	if o := outcome(); o != "delivered" {
		t.Errorf("outcome %q; want delivered", o)
	}
}

// A stream that ended before the final's text and a new step came is updated to the whole reply, and nothing is posted beside it.
func TestAStreamFoundEndedAtTheFinalIsUpdated(t *testing.T) {
	e := setup(t)
	run, _, outcome := e.observed(t, rated)
	run.Handle(text("a", "Hel"))
	testutil.Eventually(t, "the stream's ts", func() bool {
		row, err := e.store.GetOutbox(t.Context(), outbox.ID("turn-1", "reply"))
		return err == nil && row.MessageRef != ""
	})
	release := e.hold()
	t.Cleanup(release)
	got := e.bot()[0]
	if err := e.platform.StreamAt(e.platform.RefAt("C1", e.root, got.TS)).Stop(t.Context(), "", chat.Message{}, "x"); err != nil {
		t.Fatal(err)
	}
	run.Handle(text("a", "Hello"))
	run.Handle(call("c1", "search", nil))
	run.Handle(agent.FinalEvent{})
	release()
	e.finish(t, run)
	if got := e.bot(); len(got) != 1 || got[0].Text != "Hello" || strings.Contains(e.logs.String(), "tried again") {
		t.Fatalf("messages %+v, logs:\n%s\nwant the one message with the whole reply, at the first try", got, e.logs)
	}
	if o := outcome(); o != "delivered" {
		t.Errorf("outcome %q; want delivered", o)
	}
}

// A turn that was cut short has no answer: whatever Slack refuses, its stream is stopped as it stands, and nothing is posted.
func TestACutTurnWhoseStreamIsFullIsStoppedAndNotPosted(t *testing.T) {
	for code, want := range map[string]string{"msg_too_long": "cancelled", "internal_error": "retry_exhausted"} {
		t.Run(code, func(t *testing.T) {
			e := setup(t)
			f := e.fills(t, code)
			run, cancel, outcome := e.observed(t, rated)
			run.Handle(text("a", "Hel"))
			testutil.Eventually(t, "the window", func() bool { return len(e.bot()) == 1 && e.clk.waiting() == 0 })
			release := e.hold()
			t.Cleanup(release)
			f.full.Store(true)
			run.Handle(text("a", "Hello"))
			cancel()
			release()
			e.finish(t, run)
			if got := e.bot(); len(got) != 1 || got[0].Streaming || got[0].Text != "Hel" {
				t.Fatalf("messages %+v; want the one stream, stopped as it stood", got)
			}
			if o := outcome(); o != want {
				t.Errorf("outcome %q; want %s", o, want)
			}
		})
	}
}

// A run that takes over a full stream whose stop Slack refuses cannot edit it either: the answer is posted.
func TestARecoveredTurnPostsWhatTheStreamItTookOverRefuses(t *testing.T) {
	e := setup(t)
	e.leftOpen(t, "Hel")
	e.fills(t, "msg_too_long").stops.Store(true)
	again, _, outcome := e.observed(t, live.Turn{Mode: v1alpha1.OutputLive, Recipient: "U1", Recovered: true})
	again.Handle(text("a", "Hello world"))
	again.Handle(agent.FinalEvent{})
	e.finish(t, again)
	if got, o := e.reply().Text, outcome(); got != "Hello world" || o != "delivered" {
		t.Fatalf("reply %q, outcome %q; want the whole answer, delivered", got, o)
	}
}

// A later run of a turn whose stream was given up goes on with the post, whether or not it has something to show, and leaves the
// stream's text and cards as they were.
func TestALaterRunGoesOnWithThePostOfAStreamGivenUp(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{"an answer": {"Hello world", "Hello world"}, "nothing": {"", "(no output)"}} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.leftOpen(t, "Hel", chat.Step{ID: "s1", Title: "search", State: chat.StepDone})
			post := chat.Message{Fallback: "Hello", Parts: []chat.Part{chat.Body{Markdown: "Hello"}, chat.Context{Text: "Calling search"}}}
			if _, err := e.cfg.Sender.Send(t.Context(), outbox.Post{Source: outbox.RepostedSource("turn-1"), Role: "reply", Channel: "C1", Thread: e.root, Out: chat.Say(post)}); err != nil {
				t.Fatal(err)
			}
			again, _ := e.startFor(t, live.Turn{Mode: v1alpha1.OutputLive, Recipient: "U1", Recovered: true})
			if tc.text != "" {
				again.Handle(text("a", tc.text))
			}
			again.Handle(agent.FinalEvent{})
			e.finish(t, again)
			got := e.bot()
			if len(got) != 2 || got[0].Text != "Hel" || len(got[0].Tasks()) != 1 {
				t.Fatalf("messages %+v; want the stream as it was, and the post", got)
			}
			if got[1].Text != tc.want || strings.Contains(string(got[1].Blocks), "Calling") {
				t.Errorf("the post %+v; want %q, and no line that a tool is called", got[1], tc.want)
			}
		})
	}
}

// longWithSteps refuses an update that carries steps as too long.
type longWithSteps struct{ chat.Platform }

func (p longWithSteps) Update(ctx context.Context, r chat.Ref, o chat.Outgoing) error {
	for _, part := range o.Message.Parts {
		if _, ok := part.(chat.Steps); ok {
			return errTooLong
		}
	}
	return p.Platform.Update(ctx, r, o)
}

// The steps never cost an updated message its text either: one that is too long with them is sent again without them.
func TestAnUpdateTooLongWithItsStepsIsSentAgainWithout(t *testing.T) {
	e := setup(t)
	e.streamedThenLost(t)
	e.use(longWithSteps{e.platform})
	e.live = newRenderer(t, e.cfg)
	again, _, outcome := e.observed(t, live.Turn{Mode: v1alpha1.OutputLive, Recipient: "U1", Recovered: true})
	again.Handle(call("c1", "search", nil))
	again.Handle(text("a", "the whole answer"))
	again.Handle(agent.FinalEvent{})
	e.finish(t, again)
	if m, o := e.reply(), outcome(); len(e.bot()) != 1 || m.Text != "the whole answer" || len(m.Tasks()) != 0 || o != "delivered" {
		t.Fatalf("message %+v, outcome %q; want the whole answer in the one message, delivered, with no card", m, o)
	}
}
