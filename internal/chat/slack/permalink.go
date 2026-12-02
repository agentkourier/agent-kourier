package slack

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/agentkourier/agent-kourier/internal/chat"
)

// WorkspaceURL returns the workspace's address, such as "https://example.slack.com", which Run learned from auth.test when
// it connected and keeps, or "" before that, and when Slack's answer was no https address with a host and nothing
// more. It makes no call.
func (c *Client) WorkspaceURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.url
}

// workspaceOrigin returns the scheme and host of raw if it is an https URL with a host and no credentials, and "" if
// it is anything else. The path, query and fragment of auth.test's answer are dropped: a permalink adds its own.
func workspaceOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return "https://" + u.Host
}

var (
	channelID = regexp.MustCompile(`^[A-Z0-9]{1,32}$`)
	messageTS = regexp.MustCompile(`^[0-9]{1,16}\.[0-9]{1,16}$`)
)

// Permalink implements chat.Permalinker: PermalinkOf over the workspace address the client keeps (WorkspaceURL). It makes no
// call, so it can be used where a call cannot. It is false before Run has connected and for a Ref whose channel or ts is not the
// shape Slack's are.
func (p *Platform) Permalink(r chat.Ref) (string, bool) {
	return PermalinkOf(p.c.WorkspaceURL(), r)
}

// PermalinkOf returns the permalink of the message r in the workspace at base: "<workspace>/archives/<channel>/p<ts without
// its dot>", the form Slack's own permalinks of a message have, with "?thread_ts=<thread>&cid=<channel>" for a reply in a
// thread. base is held to what auth.test's answer is held to (workspaceOrigin): an https URL with a host and no credentials,
// whose path, query and fragment are dropped. It is false when base is not such a URL, and for a Ref whose channel or ts is not
// the shape Slack's are. It makes no call, so a caller with no client, such as one that works offline, builds the link the
// broker would.
func PermalinkOf(base string, r chat.Ref) (string, bool) {
	if !channelID.MatchString(r.Channel) || !messageTS.MatchString(r.ID) {
		return "", false
	}
	origin := workspaceOrigin(base)
	if origin == "" {
		return "", false
	}
	link := origin + "/archives/" + r.Channel + "/p" + strings.Replace(r.ID, ".", "", 1)
	if r.Thread != "" && r.Thread != r.ID && messageTS.MatchString(r.Thread) {
		link += "?thread_ts=" + r.Thread + "&cid=" + r.Channel
	}
	return link, true
}
