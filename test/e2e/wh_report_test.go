//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/test/fakeslack"
	"github.com/agentkourier/agent-kourier/test/fakevendors"
)

// TestWH_ATurnsEndingIsReportedInSlack: a webhook Binding with spec.chat.report (hack/kind/fast/webhook/report.yaml) posts nothing where its
// event came from, and posts the ending of each turn in its Slack channel, once: a completed turn's report holds the agent's final text, and a
// failed turn's holds Agent Kourier's sentence of the failure and none of the task's status message, which carries a masked key. Each report
// is a top-level message whose text, the header, names the Binding, the pull request's thread and the outcome.
func TestWH_ATurnsEndingIsReportedInSlack(t *testing.T) {
	w := newWebhookScenario(t)
	for _, tc := range []struct {
		name, binding, repo, outcome, want string
	}{
		{"a completed turn", ReportBinding, ReportRepo, "completed", "Investigating: Pull request #%d of " + ReportRepo + " was opened."},
		{"a failed turn", ReportFailsBinding, ReportFailsRepo, "failed", "The agent's task failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := whNumber()
			want := tc.want
			if strings.Contains(want, "%d") {
				want = fmt.Sprintf(want, n)
			}
			header := tc.binding + " · pr-" + strconv.Itoa(n) + " · " + tc.outcome
			d := fakevendors.GitHubPR{Action: "opened", Repo: tc.repo, Number: n, Title: "Bound the retry", Body: "It retried forever.",
				HeadSHA: whHeadSHA, BaseSHA: whBaseSHA, HeadRef: "fix/retry", Sender: "octocat"}.Delivery()
			w.sendStatus(d, http.StatusOK, tc.name)

			reports := func(ctx context.Context) ([]fakeslack.MessageView, error) {
				all, err := w.slack.Messages(ctx, ReportChannel)
				var out []fakeslack.MessageView
				for _, m := range all {
					if m.Text == header {
						out = append(out, m)
					}
				}
				return out, err
			}
			var got []fakeslack.MessageView
			err := Wait(w.ctx, 2*time.Minute, "the report "+header, func(ctx context.Context) (bool, error) {
				var err error
				got, err = reports(ctx)
				return len(got) > 0, err
			})
			if err != nil {
				t.Fatal(err)
			}
			m := got[0]
			if m.ThreadTS != "" && m.ThreadTS != m.TS {
				t.Errorf("the report is a reply in the thread %s; want a top-level message", m.ThreadTS)
			}
			body := reportText(t, m)
			if !strings.Contains(body, want) {
				t.Errorf("the report says %q; want it to hold %q", body, want)
			}
			// The failed task's status message is "Incorrect API key provided: sk-proj-...wxyz. HTTP 401" (scenario-fails): the report shows no
			// part of it. A bare "401" is not looked for: the pull request's number and the prompt's block marker are random, and can hold it.
			for _, part := range []string{"Incorrect API key", "sk-proj", "wxyz", "HTTP 401"} {
				if strings.Contains(body, part) {
					t.Errorf("the report says %q: the agent's status message reached it (%q)", body, part)
				}
			}
			err = Consistently(w.ctx, whQuiet, "one report of the turn", func(ctx context.Context) (bool, error) {
				got, err := reports(ctx)
				return len(got) == 1, err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}

// reportText is the text of a report as Slack shows it: its header and the text of each of its blocks, with the JSON escapes decoded.
func reportText(t *testing.T, m fakeslack.MessageView) string {
	t.Helper()
	var blocks any
	if len(m.Blocks) > 0 {
		if err := json.Unmarshal(m.Blocks, &blocks); err != nil {
			t.Fatalf("the report's blocks %s: %v", m.Blocks, err)
		}
	}
	return m.Text + "\n" + fmt.Sprint(blocks)
}
