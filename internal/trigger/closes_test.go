package trigger_test

import (
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/trigger"
)

// Match.Closes is the rule the Intake decides a close by: every entry of closeWhen equals, whatever the trigger threads by and whether
// or not the match has a key. A rule with no entries closes nothing.
func TestMatchCloses(t *testing.T) {
	resolved := map[string]string{"state": "RESOLVED"}
	for _, tc := range []struct {
		name   string
		thread v1alpha1.TriggerThread
		fields map[string]string
		want   bool
	}{
		{"a close of a key", v1alpha1.TriggerThread{By: v1alpha1.ThreadByKey, CloseWhen: resolved}, map[string]string{"state": "RESOLVED", "key": "a"}, true},
		{"a close with an empty key", v1alpha1.TriggerThread{By: v1alpha1.ThreadByKey, CloseWhen: resolved}, map[string]string{"state": "RESOLVED", "key": ""}, true},
		{"a close of a trigger that threads by nothing", v1alpha1.TriggerThread{CloseWhen: resolved}, resolved, true},
		{"a fire", v1alpha1.TriggerThread{By: v1alpha1.ThreadByKey, CloseWhen: resolved}, map[string]string{"state": "FIRING", "key": "a"}, false},
		{"one entry of two", v1alpha1.TriggerThread{By: v1alpha1.ThreadByKey, CloseWhen: map[string]string{"state": "RESOLVED", "env": "prod"}},
			map[string]string{"state": "RESOLVED", "env": "dev"}, false},
		{"a field the match does not have", v1alpha1.TriggerThread{By: v1alpha1.ThreadByKey, CloseWhen: resolved}, map[string]string{"key": "a"}, false},
		{"no rule", v1alpha1.TriggerThread{By: v1alpha1.ThreadByKey}, resolved, false},
		{"no thread rules", v1alpha1.TriggerThread{}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (trigger.Match{Thread: tc.thread, Fields: tc.fields}).Closes(); got != tc.want {
				t.Errorf("Closes = %t; want %t", got, tc.want)
			}
		})
	}
}
