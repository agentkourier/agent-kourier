package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/chat/slack"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/outbox"
	"github.com/agentkourier/agent-kourier/internal/session"
	"github.com/agentkourier/agent-kourier/internal/store"
)

const (
	reportConn    = "team-a/slack"
	reportChannel = "C0RUNS"
	reportTurn    = "webhook:sre/github:delivery-1"
)

// reportSet is a config of two Bindings on the webhook connection sre/github: sre/pr-review, which reports to reportChannel on the
// Slack connection team-a/slack, and sre/quiet, which reports nowhere; and of the Bindings that more adds.
func reportSet(more ...v1alpha1.Binding) *config.Set {
	set := &config.Set{
		AgentBackends: []v1alpha1.AgentBackend{{ObjectMeta: metav1.ObjectMeta{Namespace: "sre", Name: "agent"},
			Spec: v1alpha1.AgentBackendSpec{Dialect: v1alpha1.DialectA2A, AllowedNamespaces: []string{"team-b"}}}},
		ChatConnections: []v1alpha1.ChatConnection{
			{ObjectMeta: metav1.ObjectMeta{Namespace: "sre", Name: "github"}},
			{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "slack"}, Spec: v1alpha1.ChatConnectionSpec{Platform: v1alpha1.PlatformSlack, AllowedNamespaces: []string{"sre", "team-b"}}},
		},
	}
	for _, name := range []string{"pr-review", "quiet"} {
		b := v1alpha1.Binding{ObjectMeta: metav1.ObjectMeta{Namespace: "sre", Name: name, Generation: 1}}
		b.Spec.Agent.BackendRef = v1alpha1.ObjectRef{Name: "agent"}
		b.Spec.Chat.ConnectionRef, b.Spec.Chat.Channel = v1alpha1.ObjectRef{Name: "github"}, "acme/"+name
		if name == "pr-review" {
			b.Spec.Chat.Report = &v1alpha1.ChatReport{ConnectionRef: v1alpha1.ObjectRef{Namespace: "team-a", Name: "slack"}, Channel: reportChannel}
		}
		set.Bindings = append(set.Bindings, b)
	}
	set.Bindings = append(set.Bindings, more...)
	return set
}

// reportHolder is a Binding ns/name that holds reportChannel on team-a/slack.
func reportHolder(ns, name string) v1alpha1.Binding {
	b := v1alpha1.Binding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	b.Spec.Agent.BackendRef = v1alpha1.ObjectRef{Namespace: "sre", Name: "agent"}
	b.Spec.Chat.ConnectionRef, b.Spec.Chat.Channel = v1alpha1.ObjectRef{Namespace: "team-a", Name: "slack"}, reportChannel
	return b
}

// reportSnapshot is reportSet, resolved.
func reportSnapshot(t *testing.T) *config.Snapshot {
	t.Helper()
	snap, rejected := config.ResolvePartial(reportSet())
	if len(rejected) != 0 {
		t.Fatalf("the fixture's Bindings were rejected: %+v", rejected)
	}
	return snap
}

// reportRig is a turnReporter over reportSnapshot, whose queue records the posts as the outbox would.
type reportRig struct {
	q    *recordingQueue
	logs *logBuffer
	r    *turnReporter
}

func newReportRig(t *testing.T) *reportRig {
	t.Helper()
	snap := reportSnapshot(t)
	rig := &reportRig{q: &recordingQueue{}, logs: &logBuffer{}}
	var err error
	rig.r, err = newTurnReporter(turnReporterConfig{Queue: rig.q, Snapshot: func() *config.Snapshot { return snap }, Logger: slog.New(slog.NewTextHandler(rig.logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return rig
}

// ended is the report of turn reportTurn of sre/pr-review in thread issue-12, which ended with outcome and said text in one artifact.
func ended(outcome session.TurnOutcome, text string) session.TurnReport {
	r := session.TurnReport{Binding: "sre/pr-review", Key: session.Key{Connection: "sre/github", Channel: "acme/pr-review", Thread: "issue-12"},
		TurnID: reportTurn, Outcome: outcome}
	if text != "" {
		r.Text = []agent.TextEvent{{ArtifactID: "a1", Text: text}}
	}
	return r
}

// onePost returns the one post the rig's queue was given.
func (rig *reportRig) onePost(t *testing.T) outbox.Post {
	t.Helper()
	posts := rig.q.got()
	if len(posts) != 1 {
		t.Fatalf("posts = %+v; want one", posts)
	}
	if err := posts[0].Out.Validate(); err != nil {
		t.Fatalf("the report is not a valid message: %v", err)
	}
	return posts[0]
}

// A turn of a Binding with a report is one post at the top level of the report's channel, through the report's connection's app: a
// header that names the Binding, the thread and the outcome, and the agent's final text. Its row is named after the turn, so a second
// report of the same turn, as a restart that ends it again makes, is the same row and one post.
func TestATurnReportIsOnePostInTheReportChannel(t *testing.T) {
	rig := newReportRig(t)
	tr := ended(session.TurnCompleted, "Opened a draft pull request: #42.\n\nLint and tests passed.")
	tr.Text = append(tr.Text, agent.TextEvent{ArtifactID: "a2", Text: "Reviews: no open findings."})
	rig.r.Report(t.Context(), tr)
	p := rig.onePost(t)
	if p.Source != "turn-report/"+reportTurn || p.Role != store.OutboxNotice || p.Connection != reportConn || p.Channel != reportChannel || p.Thread != "" {
		t.Errorf("post = source %q, role %q, connection %q, channel %q, thread %q; want turn-report/%s, a notice, at the top level of %s on %s",
			p.Source, p.Role, p.Connection, p.Channel, p.Thread, reportTurn, reportChannel, reportConn)
	}
	header := "sre/pr-review · issue-12 · completed"
	want := chat.Message{Fallback: header, Parts: []chat.Part{chat.Header{Text: header},
		chat.Body{Markdown: "Opened a draft pull request: #42.\n\nLint and tests passed.\n\nReviews: no open findings."}}}
	if got := *p.Out.Message; got.Fallback != want.Fallback || len(got.Parts) != 2 || got.Parts[0] != want.Parts[0] || got.Parts[1] != want.Parts[1] {
		t.Errorf("message = %+v; want %+v", got, want)
	}

	rig.r.Report(t.Context(), tr)
	if posts := rig.q.got(); len(posts) != 2 || len(rig.q.rows) != 1 {
		t.Errorf("a second report of the turn: %d asks, %d rows; want the same row asked for again", len(posts), len(rig.q.rows))
	}
}

// Nothing is posted for a turn of a Binding that names no report, or that the config no longer has, or before the config has loaded.
func TestNoReportForABindingWithout(t *testing.T) {
	rig := newReportRig(t)
	quiet := ended(session.TurnCompleted, "done")
	quiet.Binding = "sre/quiet"
	gone := ended(session.TurnBindingGone, "")
	gone.Binding = "sre/gone"
	for _, tr := range []session.TurnReport{quiet, gone, {Binding: "no-namespace", Outcome: session.TurnFailed}} {
		rig.r.Report(t.Context(), tr)
	}
	unloaded, err := newTurnReporter(turnReporterConfig{Queue: rig.q, Snapshot: func() *config.Snapshot { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	unloaded.Report(t.Context(), ended(session.TurnCompleted, "done"))
	if posts := rig.q.got(); len(posts) != 0 {
		t.Errorf("posts = %+v; want none", posts)
	}
}

// The turns that end while a Binding of another namespace holds the report's channel are not reported: nothing is queued for them, so
// nothing is posted when the holder goes. A turn that ends after it has gone is reported. The reporter looks the report up in the config
// served when the turn ends.
func TestNoTurnIsReportedWhileAnotherNamespaceHoldsTheChannel(t *testing.T) {
	rig := newReportRig(t)
	snap := reportSnapshot(t)
	r, err := newTurnReporter(turnReporterConfig{Queue: rig.q, Snapshot: func() *config.Snapshot { return snap }})
	if err != nil {
		t.Fatal(err)
	}
	end := func(turn string) {
		tr := ended(session.TurnCompleted, turn)
		tr.TurnID = turn
		r.Report(t.Context(), tr)
	}
	end("before")

	snap, _ = config.ResolvePartial(reportSet(reportHolder("team-b", "runs")))
	if rb, ok := snap.BindingForChannel("team-a", "slack", reportChannel); !ok || rb.Binding.Namespace != "team-b" {
		t.Fatalf("%s is held by %+v, %v; want team-b/runs", reportChannel, rb.Binding, ok)
	}
	end("during")

	snap = reportSnapshot(t)
	end("after")
	var sources []string
	for _, p := range rig.q.got() {
		sources = append(sources, p.Source)
	}
	if want := []string{"turn-report/before", "turn-report/after"}; !slices.Equal(sources, want) {
		t.Errorf("queued %v; want %v", sources, want)
	}
}

// A final text past reportTextMax is cut at its last line that fits, and ends in a line of its own that says it was cut.
func TestAReportsTextIsCutAtALine(t *testing.T) {
	rig := newReportRig(t)
	line := strings.Repeat("x", 99) + "\n" // 100 units
	rig.r.Report(t.Context(), ended(session.TurnCompleted, strings.Repeat(line, 40)))
	body := rig.onePost(t).Out.Message.Parts[1].(chat.Body).Markdown
	if want := strings.Repeat(line, 29) + chat.LineCut; body != want {
		t.Errorf("body = %d units ending %q; want the first 29 lines and the cut mark, %d units", chat.Units(body), body[max(len(body)-20, 0):], chat.Units(want))
	}
}

// A turn that ended with no text reports the sentence its thread would have been told, with its detail; a turn that failed after
// saying something reports both. A turn that ended with neither (a pause that ended unanswered) has its header alone.
func TestAReportSaysHowATurnWithNoTextEnded(t *testing.T) {
	for _, tc := range []struct {
		name         string
		outcome      session.TurnOutcome
		text         string
		kind         session.NoticeKind
		detail, note string
	}{
		{"a task that failed", session.TurnFailed, "", session.NoticeTaskFailed, "The model provider refused the credentials (ref abc).",
			"The agent's task failed. The model provider refused the credentials (ref abc)."},
		{"a task that failed after saying something", session.TurnFailed, "Half of an answer.", session.NoticeTaskFailed, "",
			"The agent's task failed."},
		{"an agent that could not be reached", session.TurnUnreachable, "", session.NoticeFailed, "the agent could not be reached",
			"This request failed, and I won't try it again. the agent could not be reached"},
		{"an agent that answered with an error", session.TurnAgentError, "", session.NoticeFailed, "the agent answered with an error",
			"This request failed, and I won't try it again. the agent answered with an error"},
		{"a task presumed wedged", session.TurnWedged, "", session.NoticeWedged, "", "The task ran for too long without progress, so I cancelled it."},
		{"a session the agent lost", session.TurnSessionGone, "", session.NoticeSessionGone, "",
			"The agent no longer has this conversation, so it has lost its memory of it. Your next message starts a fresh one."},
		{"a completed task with nothing to show", session.TurnCompleted, "", session.NoticeNoOutput, "", "The agent finished without any output."},
		{"a pause that ended unanswered", session.TurnPauseEnded, "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newReportRig(t)
			tr := ended(tc.outcome, tc.text)
			tr.NoticeKind, tr.NoticeDetail = tc.kind, tc.detail
			rig.r.Report(t.Context(), tr)
			parts := rig.onePost(t).Out.Message.Parts
			want := []chat.Part{chat.Header{Text: "sre/pr-review · issue-12 · " + string(tc.outcome)}}
			if tc.text != "" {
				want = append(want, chat.Body{Markdown: tc.text})
			}
			if tc.note != "" {
				want = append(want, chat.Note{Text: tc.note})
			}
			if len(parts) != len(want) {
				t.Fatalf("parts = %+v; want %+v", parts, want)
			}
			for i := range want {
				if parts[i] != want[i] {
					t.Errorf("part %d = %+v; want %+v", i, parts[i], want[i])
				}
			}
		})
	}
}

// The final text is the agent's, and the thread's name comes from an event: neither notifies anyone in Slack. A broadcast and a
// mention reach Slack as text (escaped in the blocks and the notification's text alike), and no request option parses them.
func TestAReportsMentionsAreInert(t *testing.T) {
	rig := newReportRig(t)
	tr := ended(session.TurnCompleted, "<!channel> look at this, <@U123>, and <!here|here>: <https://evil.example|a link>")
	tr.Key.Thread = "<!everyone>"
	rig.r.Report(t.Context(), tr)
	c, err := slack.Render(rig.onePost(t).Out)
	if err != nil {
		t.Fatal(err)
	}
	var blocks any // decoded, for the JSON escapes "&", "<" and ">" too
	if err := json.Unmarshal(c.Blocks, &blocks); err != nil {
		t.Fatal(err)
	}
	all := c.Text + "\n" + fmt.Sprint(blocks)
	for _, token := range []string{"<!channel>", "<@U123>", "<!here", "<!everyone>", "<https://"} {
		if strings.Contains(all, token) {
			t.Errorf("the rendered report holds the token %q:\ntext %s\nblocks %s", token, c.Text, c.Blocks)
		}
	}
	for _, shown := range []string{"&lt;!channel&gt;", "&lt;@U123&gt;", "&lt;!everyone&gt;"} {
		if !strings.Contains(all, shown) {
			t.Errorf("the rendered report does not show %q as text:\ntext %s\nblocks %s", shown, c.Text, c.Blocks)
		}
	}
}

// A report that cannot be queued is logged at WARN with the Binding and the turn, and nothing the agent said; the turn is not touched.
func TestAReportThatCannotBeQueuedIsLogged(t *testing.T) {
	rig := newReportRig(t)
	rig.q.fail = errors.New("database is locked")
	rig.r.Report(t.Context(), ended(session.TurnCompleted, "FAKE-AGENT-TEXT"))
	logs := rig.logs.String()
	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "binding=sre/pr-review") || !strings.Contains(logs, "turn="+reportTurn) {
		t.Errorf("log = %q; want a warning that names the Binding and the turn", logs)
	}
	if strings.Contains(logs, "FAKE-AGENT-TEXT") {
		t.Errorf("the log holds what the agent said: %q", logs)
	}
}

// The reporter needs a queue and a config to read.
func TestATurnReporterNeedsAQueueAndAConfig(t *testing.T) {
	for _, cfg := range []turnReporterConfig{{Snapshot: func() *config.Snapshot { return nil }}, {Queue: &recordingQueue{}}} {
		if _, err := newTurnReporter(cfg); err == nil {
			t.Errorf("newTurnReporter(%+v) = nil error; want one", cfg)
		}
	}
}
