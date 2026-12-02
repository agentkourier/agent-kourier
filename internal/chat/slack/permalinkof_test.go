package slack_test

import (
	"testing"

	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/chat/slack"
)

// PermalinkOf is the permalink of a message from a workspace address given by the caller, with no client: the address is
// held to what auth.test's answer is held to (an https URL with a host and no credentials, whose path is dropped), and the Ref
// to a Slack channel and ts. A reply's link names its thread.
func TestPermalinkOf(t *testing.T) {
	const (
		base = "https://example.slack.com"
		ts   = "1759560000.123456"
		bare = base + "/archives/C0123456789/p1759560000123456"
	)
	reply := ref("C0123456789", ts)
	reply.Thread = "1759550000.000100"
	root := ref("C0123456789", ts)
	root.Thread = ts
	for _, tc := range []struct {
		name, base string
		r          chat.Ref
		want       string
	}{
		{"outside any thread", base, ref("C0123456789", ts), bare},
		{"a reply", base, reply, bare + "?thread_ts=1759550000.000100&cid=C0123456789"},
		{"the thread's root", base, root, bare},
		{"a trailing slash", base + "/", ref("C0123456789", ts), bare},
		{"a path, which is dropped", base + "/client/T1", ref("C0123456789", ts), bare},
		{"a ts that is not one", base, ref("C0123456789", "1759560000"), ""},
		{"a channel that is not one", base, ref("c0123456789", ts), ""},
		{"http", "http://example.slack.com", ref("C0123456789", ts), ""},
		{"credentials", "https://user:pw@example.slack.com", ref("C0123456789", ts), ""},
		{"no address", "", ref("C0123456789", ts), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := slack.PermalinkOf(tc.base, tc.r)
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("PermalinkOf(%q, %+v) = %q, %v; want %q", tc.base, tc.r, got, ok, tc.want)
			}
		})
	}
}
