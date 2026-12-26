//go:build liveprobe

package live_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/chat/chattest"
	"github.com/agentkourier/agent-kourier/internal/chat/slack"
	"github.com/agentkourier/agent-kourier/internal/outbox"
	"github.com/agentkourier/agent-kourier/internal/render/live"
	"github.com/agentkourier/agent-kourier/internal/secret"
	"github.com/agentkourier/agent-kourier/internal/store"
	"github.com/agentkourier/agent-kourier/internal/store/sqlite/sqlitetest"
	"github.com/agentkourier/agent-kourier/test/fakeslack"

	slackgo "github.com/slack-go/slack"
)

// probeSlack is the Slack that the full-stream probe talks to, and where in it.
type probeSlack struct {
	api, bot           string // the Web API's base URL, with its trailing slash, and the bot token, which nothing prints
	channel, recipient string
}

// call makes one Web API call and decodes its answer. The error is Slack's code and holds no token.
func (s probeSlack) call(ctx context.Context, method string, form url.Values, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api+method, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+s.bot)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: no answer", method)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var head struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return fmt.Errorf("%s: HTTP %d, not JSON", method, resp.StatusCode)
	}
	if !head.OK {
		return fmt.Errorf("%s: %s", method, head.Error)
	}
	return json.Unmarshal(raw, into)
}

// answers records the method and the outcome of each streaming, posting and updating call, and no content.
type answers struct {
	mu  sync.Mutex
	got []string
}

func (a *answers) RoundTrip(r *http.Request) (*http.Response, error) {
	var form url.Values
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		form, _ = url.ParseQuery(string(raw))
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if !strings.HasPrefix(method, "chat.") {
		return resp, err
	}
	outcome := "no answer"
	if err == nil {
		raw, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		var head struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &head)
		if outcome = head.Error; head.OK {
			outcome = "ok"
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, fmt.Sprintf("%s(content=%d blocks=%d)=%s", method, len(form.Get("chunks"))+len(form.Get("markdown_text")), len(form.Get("blocks")), outcome))
	return resp, err
}

func (a *answers) all() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.got)
}

func probeCode(err error) string {
	var resp slackgo.SlackErrorResponse
	if errors.As(err, &resp) {
		return resp.Err
	}
	return "unknown"
}

// fill adds to the stream ts, by add, until Slack refuses the smallest of sizes, and returns how many units went in and the code of
// the last refusal, or "" if limit calls were all taken. It waits out a rate limit.
func fill(ctx context.Context, t *testing.T, sizes []int, limit int, add func(n, size int) error) (int, string) {
	t.Helper()
	total, code := 0, ""
	for n, i := 0, 0; n < limit && i < len(sizes); n++ {
		err := add(n, sizes[i])
		var limited *slackgo.RateLimitedError
		switch {
		case err == nil:
			total += sizes[i]
		case errors.As(err, &limited):
			select {
			case <-time.After(max(limited.RetryAfter, time.Second)):
			case <-ctx.Done():
				t.Fatal("out of time in a rate limit")
			}
		default:
			if code = probeCode(err); code != "msg_too_long" {
				t.Fatalf("filling the stream: %s; want msg_too_long", code)
			}
			i++
		}
	}
	if code == "" {
		t.Logf("Slack took all %d calls (%d units) and refused none", limit, total)
	}
	return total, code
}

// probeFullStream runs one turn of the production renderer against s, in a thread of its own. Once the turn's stream is open, the
// probe fills it, with text or with cards alone, until Slack refuses more. The turn then ends with an answer. The answer must be in
// the thread once, and the stream must have ended. It says whether the answer was posted beside the stream.
func probeFullStream(t *testing.T, s probeSlack, with string) (posted bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	seen := &answers{}
	client := slack.New(slack.Config{BotToken: secret.New(s.bot), AppToken: secret.New("xapp-unused"), APIURL: s.api, HTTPClient: &http.Client{Transport: seen}})
	platform := slack.NewPlatform(client, "probe/slack")
	st := sqlitetest.Open(t)
	logs := slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn}))
	ob := newOutbox(t, outbox.Config{Store: st, Platforms: chattest.Same[outbox.Platform](platform), Logger: logs})
	renderer := newRenderer(t, live.Config{Sender: ob, Platforms: chattest.Same[chat.Platform](platform), Store: st, Logger: logs})

	source := fmt.Sprintf("probe-full-stream-%s-%d", with, time.Now().UnixNano())
	root, err := platform.Post(ctx, chat.Target{Channel: s.channel}, chat.Say(chat.Message{Fallback: "Agent Kourier test: a reply whose stream is filled with " + with + " until Slack refuses more. The full answer should appear once in this thread."}), source+"/root")
	if err != nil {
		t.Fatalf("root message: %v", err)
	}
	run := renderer.Start(ctx, live.Turn{Source: source, Channel: s.channel, Thread: root.ID, Mode: v1alpha1.OutputLive, Recipient: s.recipient, Footer: []chat.Part{chat.Context{Text: "probe footer"}}})
	run.Handle(call("c1", "probe_search", map[string]any{"query": "example"}))
	run.Handle(result("c1", map[string]any{"output": "x"}))
	var ts string
	for ts == "" {
		if row, err := st.GetOutbox(ctx, outbox.ID(source, store.OutboxReply)); err == nil {
			ts = row.MessageRef
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the stream did not start: %v", seen.all())
		case <-time.After(200 * time.Millisecond):
		}
	}
	time.Sleep(3 * time.Second) // past the renderer's own window, so that its card is up before the stream is full

	line := strings.Repeat("filler ", 1000)
	var units int
	var code string
	if with == "text" {
		units, code = fill(ctx, t, []int{3000, 500}, 40, func(_, size int) error {
			return client.AppendStream(ctx, s.channel, ts, line[:size], slack.ChunksMode)
		})
	} else {
		units, code = fill(ctx, t, []int{3000, 500}, 45, func(n, size int) error { // a card for each call: Slack adds the details of one ID together
			return client.AppendStep(ctx, s.channel, ts, slack.TaskUpdate{ID: fmt.Sprintf("probe-%d", n), Title: fmt.Sprintf("probe card %d", n), Status: "complete", Details: line[:size]})
		})
	}
	t.Logf("filled with %s: %d units taken, then %q", with, units, code)

	marker := fmt.Sprintf("PROBEANSWER%d", time.Now().UnixNano())
	before := len(seen.all())
	run.Handle(text("a", marker+" "+strings.Repeat("The whole answer. ", 150)+"END"+marker))
	run.Handle(agent.FinalEvent{})
	select {
	case <-run.Done():
	case <-ctx.Done():
		t.Fatalf("the turn did not end: %v", seen.all()[before:])
	}
	t.Logf("calls from the answer on: %v", seen.all()[before:])

	// A stream that has ended says so to an append, whatever it holds.
	ended := probeCode(client.AppendStream(ctx, s.channel, ts, ".", slack.ChunksMode))
	t.Logf("an append to the old message after the turn: %q", ended)
	if ended != "message_not_in_streaming_state" {
		t.Errorf("the old message answers %q to an append; want message_not_in_streaming_state, which says that it no longer streams", ended)
	}

	var thread struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	if err := s.call(ctx, "conversations.replies", url.Values{"channel": {s.channel}, "ts": {root.ID}, "limit": {"50"}}, &thread); err != nil {
		t.Fatal(err)
	}
	holding := 0
	for _, m := range thread.Messages {
		body := string(m["text"])
		if blocks := string(m["blocks"]); strings.Contains(blocks, marker) || body == "" {
			body = blocks
		}
		whole := strings.Contains(body, `END`+marker)
		if strings.Contains(string(m["blocks"])+string(m["text"]), marker) {
			holding++
			if !whole {
				t.Error("a message holds the start of the answer and not its end")
			}
			posted = string(m["ts"]) != `"`+ts+`"`
		}
		var streaming []string
		for k, v := range m {
			if strings.Contains(k, "stream") {
				streaming = append(streaming, k+"="+string(v))
			}
		}
		t.Logf("message ts=%s stream=%v text_bytes=%d block_bytes=%d in_progress_cards=%d answer=%v stream_fields=%v", m["ts"], string(m["ts"]) == `"`+ts+`"`, len(m["text"]), len(m["blocks"]), strings.Count(string(m["blocks"]), `"in_progress"`), whole, streaming)
	}
	if holding != 1 {
		t.Errorf("%d messages hold the answer; want 1", holding)
	}
	if code == "msg_too_long" && !posted {
		t.Logf("Slack refused more %s and still took the answer in the stream", with)
	}
	return posted
}

// TestLiveFullStream is a manual probe of Slack itself: what it answers to the stop of a stream that holds all it can. Run it only
// with the owner's authorization for the workspace and channel. LIVE_SLACK_ENV names the sandbox env file, and LIVE_SLACK_TEAM the
// workspace. The channel is the public one that LIVE_SLACK_CHANNEL_NAME names, or the env file's own SLACK_CHANNEL_ID if that is not
// set. The workspace, and that the bot is in the channel, are checked before anything is posted:
//
//	go test -tags liveprobe -count=1 -v -timeout 15m -run '^TestLiveFullStream$' ./internal/render/live/
func TestLiveFullStream(t *testing.T) {
	envFile, team, channel := os.Getenv("LIVE_SLACK_ENV"), os.Getenv("LIVE_SLACK_TEAM"), os.Getenv("LIVE_SLACK_CHANNEL_NAME")
	if envFile == "" || team == "" {
		t.Fatal("set LIVE_SLACK_ENV and LIVE_SLACK_TEAM")
	}
	// The parser never runs the file, and its output is read only here, in memory.
	raw, err := exec.CommandContext(t.Context(), "bash", "-c", `. "$1"; sandbox_env_load "$2"; printf '%s %s' "$SLACK_BOT_TOKEN" "$SLACK_CHANNEL_ID"`, "bash", filepath.Join("..", "..", "..", "hack", "kind", "sandbox", "env.sh"), envFile).Output()
	bot, ownChannel, ok := strings.Cut(string(raw), " ")
	if err != nil || !ok || bot == "" || ownChannel == "" {
		t.Fatal("the sandbox env file failed its checks: run hack/kind/sandbox/check-env.sh")
	}
	s := probeSlack{api: "https://slack.com/api/", bot: bot}
	var who struct {
		Team string `json:"team"`
		URL  string `json:"url"`
	}
	if err := s.call(t.Context(), "auth.test", nil, &who); err != nil {
		t.Fatal(err)
	}
	if host, _ := url.Parse(who.URL); !strings.EqualFold(who.Team, team) && (host == nil || host.Host != team+".slack.com") {
		t.Fatalf("the token is of workspace %q (%s), not %q: nothing was posted", who.Team, who.URL, team)
	}
	if channel == "" {
		var info struct {
			Channel struct {
				Name     string `json:"name"`
				IsMember bool   `json:"is_member"`
			} `json:"channel"`
		}
		if err := s.call(t.Context(), "conversations.info", url.Values{"channel": {ownChannel}}, &info); err != nil {
			t.Fatalf("the env file's channel: %v: nothing was posted", err)
		}
		if !info.Channel.IsMember {
			t.Fatalf("the bot is not in #%s: nothing was posted", info.Channel.Name)
		}
		t.Logf("posting in #%s", info.Channel.Name)
		s.channel = ownChannel
	}
	for cursor := ""; s.channel == ""; {
		var page struct {
			Channels []struct {
				ID, Name string
				IsMember bool `json:"is_member"`
			} `json:"channels"`
			Meta struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := s.call(t.Context(), "conversations.list", url.Values{"types": {"public_channel"}, "exclude_archived": {"true"}, "limit": {"200"}, "cursor": {cursor}}, &page); err != nil {
			t.Fatal(err)
		}
		for _, c := range page.Channels {
			if c.Name == channel {
				if !c.IsMember {
					t.Fatalf("the bot is not in #%s: nothing was posted", channel)
				}
				s.channel = c.ID
			}
		}
		if cursor = page.Meta.Next; cursor == "" && s.channel == "" {
			t.Fatalf("no public channel #%s: nothing was posted", channel)
		}
	}
	var members struct {
		Members []string `json:"members"`
	}
	if err := s.call(t.Context(), "conversations.members", url.Values{"channel": {s.channel}, "limit": {"100"}}, &members); err != nil {
		t.Fatal(err)
	}
	for _, id := range members.Members { // a stream in a channel is shown to a person, who is not notified
		var info struct {
			User struct {
				IsBot   bool `json:"is_bot"`
				Deleted bool `json:"deleted"`
			} `json:"user"`
		}
		if err := s.call(t.Context(), "users.info", url.Values{"user": {id}}, &info); err != nil {
			t.Fatal(err)
		}
		if !info.User.IsBot && !info.User.Deleted {
			s.recipient = id
			break
		}
	}
	if s.recipient == "" {
		t.Fatal("no person in the channel to show a stream to: nothing was posted")
	}
	for _, with := range []string{"text", "cards"} {
		t.Run(with, func(t *testing.T) { probeFullStream(t, s, with) })
	}
}

// TestFullStreamProbeOnTheFake runs the probe on the fake Slack, whose streams refuse text past a total of their own.
func TestFullStreamProbeOnTheFake(t *testing.T) {
	fake := fakeslack.New()
	t.Cleanup(fake.Close)
	s := probeSlack{api: fake.URL() + "/", bot: "xoxb-fake", channel: "C1", recipient: "U1"}
	if !probeFullStream(t, s, "text") {
		t.Error("the answer was not posted beside the full stream")
	}
}
