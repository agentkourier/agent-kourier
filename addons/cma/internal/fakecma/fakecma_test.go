package fakecma_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// serve runs fake behind an HTTP server until the test ends, and returns the adapter's SDK client of it, for agent
// agent_one in env_one with one vault.
func serve(t *testing.T, fake *fakecma.Server) *adapter.SDK {
	t.Helper()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	t.Cleanup(fake.Close) // before the server's Close, which waits for the open streams
	client := anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("fake-api-key-for-tests"), option.WithMaxRetries(0))
	return &adapter.SDK{Client: client, AgentID: "agent_one", EnvironmentID: "env_one", VaultIDs: []string{"vlt_one"}}
}

// A session the SDK creates is kept with what it named, is listed with its context and owner until it is archived,
// and an archive of a session the fake does not hold counts as done, as the SDK reads a 404.
func TestCreateListArchive(t *testing.T) {
	fake := fakecma.New()
	sdk := serve(t, fake)
	ctx := t.Context()
	id, err := sdk.CreateSession(ctx, "a title", map[string]string{"a2a_context_id": "c1", "a2a_owner": "claudemanagedagent:team-a/one"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	got, ok := fake.Session(id)
	if !ok || got.AgentID != "agent_one" || got.EnvironmentID != "env_one" || !slices.Equal(got.VaultIDs, []string{"vlt_one"}) ||
		got.Title != "a title" || got.Metadata["a2a_context_id"] != "c1" {
		t.Fatalf("the fake keeps %+v, %v", got, ok)
	}
	listed, err := sdk.AllSessions(ctx)
	if err != nil {
		t.Fatalf("AllSessions: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != id || listed[0].ContextID != "c1" || listed[0].Owner != "claudemanagedagent:team-a/one" ||
		listed[0].AgentID != "agent_one" || listed[0].EnvironmentID != "env_one" {
		t.Fatalf("listed %+v", listed)
	}
	if err := sdk.Archive(ctx, id); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if listed, err := sdk.AllSessions(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("after the archive the listing is %+v, %v; want none", listed, err)
	}
	if got, _ := fake.Session(id); !got.Archived {
		t.Fatal("the session is not archived")
	}
	if err := sdk.Archive(ctx, "sesn_unknown"); err != nil {
		t.Fatalf("Archive of an unknown session: %v, want nil", err)
	}
}

// The listing pages through every session, as the SDK's auto-pager reads it.
func TestListingPages(t *testing.T) {
	fake := fakecma.New()
	fake.SetPageSize(3)
	sdk := serve(t, fake)
	for i := range 8 {
		fake.Seed(fakecma.Session{AgentID: "agent_one", EnvironmentID: "env_one", Metadata: map[string]string{"a2a_context_id": fmt.Sprint("c", i)}})
	}
	fake.Seed(fakecma.Session{AgentID: "agent_one", EnvironmentID: "env_one"}) // no context: not the adapter's
	listed, err := sdk.AllSessions(t.Context())
	if err != nil {
		t.Fatalf("AllSessions: %v", err)
	}
	if len(listed) != 8 {
		t.Fatalf("listed %d sessions, want 8", len(listed))
	}
}

// A stream delivers what is published after it opens: the echo agent's answer to a message, in order. The fake
// records what was sent, and an interrupt is answered with an idle.
func TestStreamAndSend(t *testing.T) {
	fake := fakecma.New()
	sdk := serve(t, fake)
	ctx := t.Context()
	id, err := sdk.CreateSession(ctx, "t", map[string]string{"a2a_context_id": "c1"})
	if err != nil {
		t.Fatal(err)
	}
	fake.Publish(id, fakecma.Say("before the stream opened"))
	stream, err := sdk.Stream(ctx, id)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer func() { _ = stream.Close() }()
	if err := sdk.Send(ctx, id, adapter.UserMessage("hello")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	var types []string
	for len(types) < 3 && stream.Next() {
		ev := stream.Current()
		types = append(types, ev.Type)
		if ev.Type == fakecma.TypeAgentMessage && (len(ev.Content) != 1 || ev.Content[0].Text != "echo: hello") {
			t.Errorf("agent.message %+v", ev)
		}
		if ev.ID == "" {
			t.Errorf("event %s has no ID", ev.Type)
		}
	}
	if want := []string{fakecma.TypeStatusRunning, fakecma.TypeAgentMessage, fakecma.TypeStatusIdle}; !slices.Equal(types, want) {
		t.Fatalf("stream delivered %q, want %q", types, want)
	}
	if err := sdk.Send(ctx, id, adapter.Outbound{Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	if !stream.Next() || stream.Current().Type != fakecma.TypeStatusIdle {
		t.Fatalf("after an interrupt the stream has %+v, want an idle", stream.Current())
	}
	got := fake.Received(id)
	if len(got) != 2 || got[0].Type != fakecma.TypeUserMessage || got[0].Text != "hello" || got[1].Type != fakecma.TypeUserInterrupt {
		t.Fatalf("received %+v", got)
	}
}

// A script answers in its own time: a turn waits on it, and an archive ends the session's open streams.
func TestScriptAndArchiveEndTheStream(t *testing.T) {
	fake := fakecma.New()
	release := make(chan struct{})
	fake.SetScript(func(ctx context.Context, _ fakecma.Session, _ fakecma.Received) []fakecma.Event {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return []fakecma.Event{fakecma.Say("late")}
	})
	sdk := serve(t, fake)
	ctx := t.Context()
	id, err := sdk.CreateSession(ctx, "t", map[string]string{"a2a_context_id": "c1"})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := sdk.Stream(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	if err := sdk.Send(ctx, id, adapter.UserMessage("hi")); err != nil {
		t.Fatal(err)
	}
	close(release)
	if !stream.Next() || stream.Current().Type != fakecma.TypeAgentMessage {
		t.Fatalf("the script's answer did not arrive: %+v, %v", stream.Current(), stream.Err())
	}
	if err := sdk.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() { done <- stream.Next() }()
	select {
	case more := <-done:
		if more {
			t.Fatalf("the stream went on after the archive: %+v", stream.Current())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end after the archive")
	}
	if err := sdk.Send(ctx, id, adapter.UserMessage("again")); err == nil {
		t.Fatal("a send to an archived session was taken")
	}
}
