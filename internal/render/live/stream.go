package live

import (
	"context"
	"errors"
	"strings"

	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/outbox"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/store"
)

// writeStream takes the next step of a stream, and records how far it got, so a failed step is
// retried from where it stopped, never repeated (an appended text is not appended again, a begun step
// is not begun again, a stopped stream is not stopped again).
//
// Order matters. The outbox row is made first, with no payload, which marks it a stream that Run
// never delivers. Stream creates the message, which metadata cannot yet find (spec 8.6 step
// 6), so its ts is recorded before anything else is sent: a crash in that window leaves one
// orphan stream and a row with no ts, and the recovered turn posts the whole text as a new message
// (R16, accepted). Appends carry only the new suffix: a TextEvent replaces an artifact's text, so
// what is new is what follows the text already sent.
//
// A tool call is a step, shown where in the text it was made: the text that came before it is sent first, then the
// step, begun, and finished by its result. A step already finished by the time it is first sent is begun in its
// outcome, in one call. A step is moved forward and never back, so no step is taken back. Every step is a call to the
// platform, and a platform's rate limit is a few a minute, so a window finishes the steps that have an outcome to show,
// and begins no more than maxBegins new ones, which the next window goes on with (the text waits for them: it is never
// sent ahead of a step that came before it). The final has no such limit, since it is the last window there is.
//
// A step that stands for time is a step like these. A Working… card is begun when the delay passes (steps.go, openIdle), and
// the call that claims it moves it on under the call's title, with the call's detail. Every chunk of a step carries its
// detail, as chat.Step says; a platform that shows only the first non-empty one (Slack appends a card's detail) is the
// adapter's to handle, so the card has the detail once.
//
// A platform that refuses the stream for good, as it would a start it can never take, does not cost the reply: the
// turn goes to the post path through the outbox, under a row of its own, as a recovered turn that finds a row with no
// ts does. So does a turn whose stream the platform refuses to add to for good later on (leaveStream).
//
// The stop sends no blocks, for a platform shows them under the text that was streamed, and the stream already is the
// reply: its text goes out once. A step still under way at the stop has no outcome to show, and it is ended before the
// stop is sent, with the steps, so that the stop is the one call that carries the last of the text and nothing else. If the
// text is no longer a prefix of the state, nothing can be appended: the stream is stopped with no suffix, and an
// Update then replaces the message with the final one, never while the stream runs. Slack drops a stream's cards from a
// message it updates (probed 2026-10-21), so that update carries the steps, ended as the stop ends them.
func (u *Run) writeStream(ctx context.Context, ref *chat.Ref, v view) error {
	id := outbox.ID(u.turn.Source, store.OutboxReply)
	if !u.rowMade {
		created, err := u.cfg.Store.CreateOutbox(ctx, store.OutboxEntry{ID: id, EventID: u.turn.Source, Role: store.OutboxReply, Connection: u.turn.Connection, Channel: u.turn.Channel, Thread: u.turn.Thread, CreatedAt: u.cfg.Now()})
		if err != nil {
			return err
		}
		if !created { // an earlier attempt at this turn started a stream, or tried to
			return u.takeOver(ctx, ref, id)
		}
		u.rowMade = true
	}
	if u.stream == nil {
		first := v.body
		if len(v.steps) > 0 { // the text before the first step: the step comes where its call was made
			first = v.body[:v.pos[0]]
		}
		s, err := u.platform.Stream(ctx, chat.Target{Conn: u.turn.Connection, Channel: u.turn.Channel, Thread: u.turn.Thread}, u.turn.Recipient, first)
		if err != nil {
			if u.platform.Classify(chat.OpPost, err).Class == chat.Permanent {
				u.cfg.Logger.WarnContext(ctx, "live: the platform refused the stream for good; the reply is posted instead", "channel", u.turn.Channel, "err", err)
				return u.postInstead(ctx, ref)
			}
			return err
		}
		u.stream, u.streamed = s, first
	}
	if !u.recorded {
		if err := u.cfg.Store.RecordMessageRef(ctx, id, u.stream.Ref().ID); err != nil {
			return err
		}
		u.recorded = true
	}
	err := u.feedStream(ctx, id, v)
	if v.final && !u.stopped && errors.Is(err, chat.ErrNotStreaming) {
		// The stream ended already: the platform may end one left idle, and an earlier try of the stop may have been applied and its
		// answer lost. The message may lack the last of the text, so the update writes all of it. A turn cut short has no final
		// text to replace it with.
		u.stopped, u.diverged = true, !u.cutShort
		err = u.feedStream(ctx, id, v)
	}
	if err != nil && u.platform.Classify(chat.OpPost, err).Class == chat.Permanent {
		return u.leaveStream(ctx, ref, id, v, err)
	}
	return err
}

// leaveStream goes on with a turn whose stream the platform refuses for good to add to, as Slack refuses a message that holds all
// it can (msg_too_long): the same call would be refused each time, and the text not yet shown would never be. The stream is
// stopped with nothing added, which keeps its text and its cards (one still under way in the state it has: sendStep), and the whole
// reply is posted as a message of its own, so what the stream showed of the text is there twice.
//
// A final with a footer may have been refused for the footer alone, so the stop is tried once more without it, with the text the
// refused one carried (what was not streamed before it: no step that was not begun is waited for). It is the stream's
// own stop that is tried, for an adapter may hold back text it was given (Slack's does, from a backtick to the end of its line),
// which that stop sends: only if it is taken does the message hold the whole reply, and nothing is posted.
//
// A turn that was cut short has no answer to post: its stream is stopped, and stands.
func (u *Run) leaveStream(ctx context.Context, ref *chat.Ref, id string, v view, cause error) error {
	rest, prefix := strings.CutPrefix(v.body, u.streamed)
	if v.final && !u.stopped && prefix && len(u.stopFooter(v).Parts) > 0 {
		err := u.stream.Stop(ctx, rest, chat.Message{}, id)
		if err == nil {
			u.cfg.Logger.WarnContext(ctx, "live: the platform refused the end of the stream for good; the reply stands without its footer", "channel", u.turn.Channel, "err", cause)
			u.stopped, u.sent = true, u.want(v)
			return nil
		}
		if !errors.Is(err, chat.ErrNotStreaming) && u.platform.Classify(chat.OpPost, err).Class != chat.Permanent {
			return err
		}
	}
	if !u.stopped {
		if err := u.endStream(ctx, u.stream.Ref(), id); err != nil {
			return err
		}
		u.stopped = true
	}
	if u.cutShort {
		u.sent = u.want(v)
		return nil
	}
	u.cfg.Logger.WarnContext(ctx, "live: the platform refused more of the stream for good; the whole reply is posted instead", "channel", u.turn.Channel, "err", cause)
	return u.postInstead(ctx, ref)
}

// endStream stops the stream that is the message at ref, adding nothing: StreamAt holds back no text, which the stream this run
// started may, and would send with its stop. A stream that has ended is no error, nor is a stop refused for good, which leaves the
// stream to the platform. Any other error may pass on another try.
func (u *Run) endStream(ctx context.Context, ref chat.Ref, id string) error {
	err := u.platform.StreamAt(ref).Stop(ctx, "", chat.Message{}, id)
	switch {
	case err == nil, errors.Is(err, chat.ErrNotStreaming):
		return nil
	case u.platform.Classify(chat.OpPost, err).Class == chat.Permanent:
		u.cfg.Logger.WarnContext(ctx, "live: the stream could not be stopped; it is left to the platform", "channel", u.turn.Channel, "err", err)
		return nil
	}
	return err
}

// postFinal makes the next write of the run a post of the whole reply, for a final that could not be written to the message of a
// stream, this run's or one it took over, or whose stream never started, and says whether it did. The outbox has the reply from then on, and goes on trying after
// this run. The stream is stopped first, tried once, whether or not there is something to post: a turn with no text and one that was
// cut short have nothing, nor has a turn on the update path from its start. It happens once in a run, for what it posts is no stream's message.
func (u *Run) postFinal(ctx context.Context, ref *chat.Ref, v view, cause error) bool {
	own := u.streaming && u.stream != nil
	unstarted := u.streaming && u.stream == nil && u.rowMade // this run made the stream's row, and every start failed
	if !own && !unstarted && !u.adopted {
		return false
	}
	at := *ref
	if own {
		at = u.stream.Ref()
	}
	if (own && !u.stopped) || u.adoptStop {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), u.cfg.WriteTimeout)
		defer cancel()
		if err := u.endStream(stopCtx, at, outbox.ID(u.source, store.OutboxReply)); err != nil {
			u.cfg.Logger.WarnContext(ctx, "live: the stream could not be stopped; it is left to the platform", "channel", u.turn.Channel, "err", err)
		}
	}
	if v.body == "" || u.cutShort {
		return false
	}
	u.cfg.Logger.WarnContext(ctx, "live: the final could not be written to the turn's message; the whole reply is posted instead", "channel", u.turn.Channel, "err", cause)
	*ref, u.adopted, u.adoptStop, u.holdsText = chat.Ref{}, false, false, false
	u.giveUpStream()
	return true
}

// feedStream sends the stream what v has and it does not show yet, and stops it at the final. id is the stream's outbox row.
func (u *Run) feedStream(ctx context.Context, id string, v view) error {
	for _, st := range v.steps { // the steps with an outcome or a title to show, which ask nothing of the text
		if sent, begun := u.sentOf(st.ID); begun && (sent.Title != st.Title || (sent.State != st.State && st.State != chat.StepRunning)) {
			if ok, err := u.sendStep(ctx, st, v.final); err != nil {
				return err
			} else if !ok {
				break
			}
		}
	}
	limit, begins := len(v.body), 0 // the text is sent as far as the steps that are begun allow
	for i, st := range v.steps {
		if _, begun := u.sentOf(st.ID); begun {
			continue
		}
		if !v.final && begins == maxBegins {
			limit, u.more = min(limit, v.pos[i]), true
			break
		}
		if err := u.appendText(ctx, v.body, v.pos[i]); err != nil { // what was written before the call
			return err
		}
		ok, err := u.sendStep(ctx, st, v.final)
		if err != nil {
			return err
		}
		if !ok {
			break // the steps after it wait their turn, and the text goes on
		}
		begins++
	}
	if !v.final {
		if err := u.appendText(ctx, v.body, limit); err != nil {
			return err
		}
		u.sent = u.want(u.shown(v))
		return nil
	}
	if !u.stopped {
		suffix, prefix := strings.CutPrefix(v.body, u.streamed)
		if !prefix {
			u.diverged, suffix = true, ""
		}
		if err := u.stream.Stop(ctx, suffix, u.stopFooter(v), id); err != nil {
			return err
		}
		u.stopped = true
	}
	if u.diverged { // the update replaces the stream's cards as well as its text, so it carries the steps (message)
		if err := u.update(ctx, u.stream.Ref(), v); err != nil {
			return err
		}
		u.diverged = false
	}
	u.sent = u.want(v)
	return nil
}

// stopFooter is the message a stream is stopped with: the turn's footer, if the stream holds the text it rates. Slack shows the
// stop's blocks under the streamed text. A stream that diverged is stopped bare, as it always was, and the update that replaces
// the message carries the footer (the final view's own message): sent in both, it would be there twice.
func (u *Run) stopFooter(v view) chat.Message {
	if u.diverged || !v.rated || v.body == "" || len(u.turn.Footer) == 0 {
		return chat.Message{}
	}
	return chat.Message{Parts: u.turn.Footer}
}

// appendText sends the text of body up to n, if what was streamed is a prefix of it: a text that is not cannot be
// appended, and waits for the final text. A stream that is stopped takes none.
func (u *Run) appendText(ctx context.Context, body string, n int) error {
	n = min(n, len(body))
	if u.stopped || !strings.HasPrefix(body, u.streamed) || n <= len(u.streamed) {
		return nil
	}
	if err := u.stream.Append(ctx, body[len(u.streamed):n]); err != nil {
		return err
	}
	u.streamed = body[:n]
	return nil
}

// sentOf is the step id as it was last sent, and whether it was sent at all.
func (u *Run) sentOf(id string) (chat.Step, bool) {
	for _, s := range u.stepsSent {
		if s.ID == id {
			return s, true
		}
	}
	return chat.Step{}, false
}

// sentStep records that st was sent.
func (u *Run) sentStep(st chat.Step) {
	for i := range u.stepsSent {
		if u.stepsSent[i].ID == st.ID {
			u.stepsSent[i] = st
			return
		}
	}
	u.stepsSent = append(u.stepsSent, st)
}

// shown is v as the stream shows it now: the text and the steps that have been sent, each as it was sent.
func (u *Run) shown(v view) view {
	out := view{body: u.streamed}
	for _, st := range v.steps {
		if sent, begun := u.sentOf(st.ID); begun {
			out.steps = append(out.steps, sent)
		}
	}
	return out
}

// sendStep sends one step, and says whether the ones after it may be sent. A step is decoration and never costs the
// reply its text, so a step that fails is not an error of the write: the text goes on, and the step is tried again with
// the next change. A platform that refuses one for good, or says it shows none, or fails Attempts in a row, ends the
// steps of the turn. At the final the stop must not wait on a step, so one that fails then is let go, and the steps
// after it are still sent. Before the final a rate limit is none of these: it is an error of the write, which the run
// waits out as the platform asked, and it is no strike against the steps, since the text would be limited as well. At
// the final it is a failure like any other and the step is let go: with many steps left, at the few calls a minute a
// platform allows, the waits would outlast the FinalDeadline and cost the stop, and the last of the text it carries.
// A stream that has ended says so to the text that follows, which is where it is dealt with.
//
// When the steps of a turn are ended, the cards already shown stay in the state they were last sent in, a running one
// among them. Slack shows every card that is not complete as an error once the stream stops (probed on 2026-10-21, not
// in its documentation).
func (u *Run) sendStep(ctx context.Context, st chat.Step, final bool) (bool, error) {
	err := u.stream.Step(ctx, st)
	if err == nil {
		u.sentStep(st)
		u.carry(false, st)
		u.stepFails = 0
		return true, nil
	}
	verdict := u.platform.Classify(chat.OpPost, err)
	switch {
	case errors.Is(err, chat.ErrNotStreaming):
		return false, nil
	case errors.Is(err, chat.ErrNoSteps): // the platform has no steps for this stream, which is no failure
		u.cfg.Logger.InfoContext(ctx, "live: the stream shows no steps; the turn goes on without them", "channel", u.turn.Channel)
		u.stepsSent = nil
		u.stepsGone()
		return false, nil
	case verdict.RetryAfter > 0 && !final:
		return false, err
	case verdict.Class != chat.Transient:
		u.cfg.Logger.WarnContext(ctx, "live: the platform refused a step; the turn goes on without steps", "channel", u.turn.Channel, "err", err)
		u.stepsSent = nil
		u.stepsGone()
		return false, nil
	}
	u.stepFails++
	u.cfg.Logger.WarnContext(ctx, "live: a step could not be shown", "channel", u.turn.Channel, "err", err, "failures", u.stepFails)
	switch {
	case final: // the stop does not wait for it
		u.sentStep(st)
		return true, nil
	case u.stepFails >= u.cfg.Attempts:
		u.cfg.Logger.WarnContext(ctx, "live: giving up on steps; the turn goes on without them", "channel", u.turn.Channel)
		u.stepsSent = nil
		u.stepsGone()
	}
	return false, nil
}

// takeOver carries on a turn whose stream row exists already. With the ts recorded, the stream of
// the earlier attempt is the message: it is stopped, if it still runs, and updated to the whole
// text. A step is begun only on the stream this run started, so none is added to the earlier attempt's stream. Its
// updates carry the run's steps instead (carries), the earlier attempt's calls among them, since the agent reports
// them again: Slack drops a stream's cards from a message it updates, and shows the task_card blocks of the update
// (probed 2026-10-21 in a sandbox workspace, by chat.update read back through conversations.replies and seen in the
// web client). An update with no text cannot replace a message that holds only text, which the run finds out from the
// platform (update). With no ts, the earlier attempt may have started a stream that cannot be found (R16): the whole text is
// posted as a new message, under a row of its own, through the outbox, which stores no steps. The same goes for a stream that the
// earlier attempt gave up for such a post.
func (u *Run) takeOver(ctx context.Context, ref *chat.Ref, id string) error {
	row, err := u.cfg.Store.GetOutbox(ctx, id)
	if err != nil {
		return err
	}
	_, reposted, err := u.repostedRow(ctx)
	if err != nil {
		return err
	}
	if row.MessageRef != "" && !reposted {
		u.streaming, u.adopted = false, true
		*ref, u.adoptStop = u.platform.RefAt(u.turn.Channel, u.turn.Thread, row.MessageRef), true
		return u.writeMoved(ctx, ref)
	}
	return u.postInstead(ctx, ref)
}

// repostedRow is the outbox row of the reply that an earlier attempt at the turn posted in place of its stream (postInstead), and
// whether there is one. That post is then the turn's message, and the stream is not.
func (u *Run) repostedRow(ctx context.Context) (store.OutboxEntry, bool, error) {
	row, err := u.cfg.Store.GetOutbox(ctx, outbox.ID(outbox.RepostedSource(u.turn.Source), store.OutboxReply))
	if errors.Is(err, store.ErrNotFound) {
		return store.OutboxEntry{}, false, nil
	}
	return row, err == nil, err
}

// postInstead gives up the stream and posts the reply through the outbox, under a row of its own: the row of the
// stream has no payload, and is not one that Run ever delivers.
func (u *Run) postInstead(ctx context.Context, ref *chat.Ref) error {
	u.giveUpStream()
	return u.writeMoved(ctx, ref)
}

// giveUpStream makes the turn's next write a post of the whole reply (postInstead).
func (u *Run) giveUpStream() {
	u.streaming = false
	u.carry(true) // a post carries no steps, and the stream that showed them is given up
	u.source = outbox.RepostedSource(u.turn.Source)
}

// writeMoved writes a turn that has just moved from the stream to the update path. The view it was given was the stream's,
// which shows a tool call as a step and a wait as a card, and so may have no message at all; the update path's own view
// shows them as status lines, or, for a turn that took over a stream, as the steps its updates carry, and is the one to
// write. A state with nothing to show yet writes nothing. A turn that ended
// with nothing, no text and no step, follows the rule of the run loop: where a message stands (the one an earlier run left,
// which this turn took over) it is updated to "(no output)", so that no status line is left up; where there is none, nothing
// is posted, and the turn ends as errNothingToShow. A stream that was refused showed nothing, so nothing is lost by it.
func (u *Run) writeMoved(ctx context.Context, ref *chat.Ref) error {
	v := u.snapshot()
	if !v.ok {
		switch {
		case !v.final:
			return nil
		case ref.ID == "":
			return errNothingToShow
		}
		v.m, v.ok = render.Nothing(), true
	}
	return u.write(ctx, ref, v)
}

// errNothingToShow is what a write says when the turn ended with nothing to show and there is no message to leave.
var errNothingToShow = errors.New("live: the turn ended with nothing to show")

// errMessageStands is what a write says when the platform refused to put content with no text in the place of what the message
// holds (update). It is no failed write: the run does not try it again.
var errMessageStands = errors.New("live: the message stands until the turn has text")
