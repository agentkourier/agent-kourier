package broker

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strings"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/outbox"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/render/live"
	"github.com/agentkourier/agent-kourier/internal/session"
	"github.com/agentkourier/agent-kourier/internal/store"
)

// reportTextMax is the most of a turn's final text, in UTF-16 units, that its report shows: a longer text is cut at its last line that
// fits, and marked (chat.CutAtLine).
const reportTextMax = 3000

// reportQueue is what the turn reports need of the outbox: *outbox.Outbox. Enqueue is a local write; the outbox's own loop posts the row.
type reportQueue interface {
	Enqueue(ctx context.Context, p outbox.Post) (string, error)
}

// turnReporterConfig configures a turnReporter. Queue and Snapshot are required.
type turnReporterConfig struct {
	// Queue is the outbox itself, not the quiet outbox of the interactions: the report goes to a Slack connection, whatever the
	// platform of the Binding's own connection, which for a Binding with a report has no replies.
	Queue reportQueue
	// Snapshot is the config served now (config.Reloader.Current): the report of a turn goes where its Binding's report says when the
	// turn ends.
	Snapshot func() *config.Snapshot
	Logger   *slog.Logger // slog.Default() if nil
}

// turnReporter posts the ending of each turn of a Binding with a report (spec.chat.report) at the top level of the report's channel, through
// the outbox and the app of the report's connection: one message for each turn, named after the turn, so that a report asked for again (a
// restart that ends the turn again) is the same row and one post, and one that the outbox holds survives a restart and a change of leader.
// The message is the Binding, the thread and the outcome in a header, then the agent's final text, cut at a line past reportTextMax, and,
// for a turn that ended with no text or did not complete, the sentence that its thread is told of how it ended. The text is the agent's
// and goes in a Body, which the Slack adapter escapes: no mention, broadcast or link in it is one.
type turnReporter struct {
	cfg turnReporterConfig
}

// newTurnReporter returns a turnReporter over cfg.
func newTurnReporter(cfg turnReporterConfig) (*turnReporter, error) {
	if cfg.Queue == nil || cfg.Snapshot == nil {
		return nil, errors.New("broker: a Queue and a Snapshot are required to report the endings of turns")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &turnReporter{cfg: cfg}, nil
}

// Report queues the report of the turn r, if its Binding has a report in the config served now: session.Config.OnTurnReport. A turn of a
// Binding with none, or that the config no longer has, or whose report's channel a Binding of another namespace holds, is not reported,
// and not later either, unless the turn is tried again (its ending could not be recorded) and ends once the channel is free. A report
// that cannot be queued is logged at WARN, with the Binding and the turn and nothing the agent said, and is not tried again; the turn is
// not affected.
func (p *turnReporter) Report(ctx context.Context, r session.TurnReport) {
	snap := p.cfg.Snapshot()
	if snap == nil {
		return
	}
	ns, name, ok := strings.Cut(r.Binding, "/")
	if !ok {
		return
	}
	rb, ok := snap.Binding(ns, name)
	if !ok || rb.Report == nil || rb.Binding.Spec.Chat.Report == nil {
		return
	}
	post := outbox.Post{
		Source: "turn-report/" + r.TurnID, Role: store.OutboxNotice,
		Connection: v1alpha1.NamespacedName(rb.Report.Namespace, rb.Report.Name), Channel: rb.Binding.Spec.Chat.Report.Channel,
		Out: chat.Say(reportMessage(r)),
	}
	if _, err := p.cfg.Queue.Enqueue(ctx, post); err != nil {
		p.cfg.Logger.WarnContext(ctx, "turn report: the report of a turn's ending could not be queued, and is not posted", "binding", r.Binding, "turn", r.TurnID, "err", err)
	}
}

// reportMessage is the report of the turn r: a header that names the Binding, the thread and the outcome, which is the fallback too;
// the agent's final text, as a renderer shows it (render.Body) and cut at a line past reportTextMax; and the sentence of the notice of
// how the turn ended, with its detail (live.NoticeText, render.Notice), when it said no text or did not complete. The Binding, the thread
// and the outcome are literal text; the final text is the agent's markdown.
func reportMessage(r session.TurnReport) chat.Message {
	header := r.Binding + " · " + r.Key.Thread + " · " + string(r.Outcome)
	msg := chat.Message{Fallback: header, Parts: []chat.Part{chat.Header{Text: header}}}
	text := chat.CutAtLine(render.Body(r.Text, math.MaxInt), reportTextMax)
	if text != "" {
		msg.Parts = append(msg.Parts, chat.Body{Markdown: text})
	}
	if fixed, ok := live.NoticeText(r.NoticeKind); ok && (text == "" || r.Outcome != session.TurnCompleted) {
		msg.Parts = append(msg.Parts, chat.Note{Text: render.Notice(fixed, r.NoticeDetail).Fallback})
	}
	return msg
}
