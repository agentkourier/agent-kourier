package trigger_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/trigger"
)

// sameVerdict says whether got is want: the outcome, the trigger, the fields, every miss in order, and Why.
func sameVerdict(got, want trigger.ReplayVerdict) bool {
	return got.Outcome == want.Outcome && got.Trigger == want.Trigger && maps.Equal(got.Fields, want.Fields) &&
		slices.Equal(got.Misses, want.Misses) && got.Why == want.Why
}

// An event of a webhook connection is classified by the intake's own matcher, so the verdict agrees with what the intake does
// with the same event: matched where it starts a turn, from the same trigger with the same fields (none: a webhookEvent trigger
// extracts nothing), and unmatched or excluded where it counts the event as agentkourier_trigger_unmatched_total. Each
// webhookEvent trigger's miss is listed at the first entry that turned the event away, and an Invalid field that a trigger names
// misses, in match and in exclude alike.
func TestClassifyEventAgreesWithTheIntake(t *testing.T) {
	opened := webhookTrigger(func(t *v1alpha1.Trigger) { t.Match["action"] = `^(opened|reopened)$` })
	closed := webhookTrigger(func(t *v1alpha1.Trigger) { t.Match["action"] = `^closed$` })
	noToken := webhookTrigger(func(t *v1alpha1.Trigger) {
		t.Exclude = map[v1alpha1.MessageField]string{"title": `(?i)token`}
	})
	anySHA := webhookTrigger(func(t *v1alpha1.Trigger) { t.Match["sha"] = `.*` })
	notDeadbeef := webhookTrigger(func(t *v1alpha1.Trigger) {
		t.Exclude = map[v1alpha1.MessageField]string{"sha": `^deadbeef`}
	})
	miss := func(i int, step, detail string) trigger.ReplayMiss {
		return trigger.ReplayMiss{Trigger: i, Step: step, Detail: detail}
	}
	tests := []struct {
		name     string
		triggers []v1alpha1.Trigger
		ev       chat.Inbound
		want     trigger.ReplayVerdict
	}{
		{"every match entry matches", []v1alpha1.Trigger{opened}, prEvent("e1", "d1"),
			trigger.ReplayVerdict{Outcome: trigger.ReplayMatched, Trigger: 0, Fields: map[string]string{}}},
		{"the first trigger that matches takes it", []v1alpha1.Trigger{closed, opened}, prEvent("e1", "d1"),
			trigger.ReplayVerdict{Outcome: trigger.ReplayMatched, Trigger: 1, Fields: map[string]string{}}},
		{"a match entry does not", []v1alpha1.Trigger{opened}, prEvent("e1", "d1", idField("action", "closed")),
			trigger.ReplayVerdict{Outcome: trigger.ReplayUnmatched, Misses: []trigger.ReplayMiss{miss(0, "match", "action")}, Why: "trigger 0: match action"}},
		{"a field the event lacks, a header that was absent", []v1alpha1.Trigger{webhookTrigger(nil)}, prEvent("e1", "d1", chat.WebhookField{Name: "event", ID: true}),
			trigger.ReplayVerdict{Outcome: trigger.ReplayUnmatched, Misses: []trigger.ReplayMiss{miss(0, "match", "event")}, Why: "trigger 0: match event"}},
		{"an exclude entry matches", []v1alpha1.Trigger{noToken}, prEvent("e1", "d1"),
			trigger.ReplayVerdict{Outcome: trigger.ReplayExcluded, Misses: []trigger.ReplayMiss{miss(0, "exclude", "title")}, Why: "trigger 0: exclude title"}},
		{"an Invalid field named in match", []v1alpha1.Trigger{anySHA}, prEvent("e1", "d1", invalidField("sha")),
			trigger.ReplayVerdict{Outcome: trigger.ReplayUnmatched, Misses: []trigger.ReplayMiss{miss(0, "match", "sha")}, Why: "trigger 0: match sha"}},
		{"an Invalid field named in exclude", []v1alpha1.Trigger{notDeadbeef}, prEvent("e1", "d1", invalidField("sha")),
			trigger.ReplayVerdict{Outcome: trigger.ReplayExcluded, Misses: []trigger.ReplayMiss{miss(0, "exclude", "sha")}, Why: "trigger 0: exclude sha"}},
		{"an Invalid field no trigger names", []v1alpha1.Trigger{opened}, prEvent("e1", "d1", invalidField("sha")),
			trigger.ReplayVerdict{Outcome: trigger.ReplayMatched, Trigger: 0, Fields: map[string]string{}}},
		{"each trigger's miss, in order", []v1alpha1.Trigger{closed, noToken}, prEvent("e1", "d1"),
			trigger.ReplayVerdict{Outcome: trigger.ReplayExcluded, Misses: []trigger.ReplayMiss{miss(0, "match", "action"), miss(1, "exclude", "title")},
				Why: "trigger 0: match action; trigger 1: exclude title"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newWebhook(t, tt.triggers...)
			got := replayOf(t, h).ClassifyEvent(tt.ev)
			if !sameVerdict(got, tt.want) {
				t.Errorf("ClassifyEvent = %+v; want %+v", got, tt.want)
			}

			if err := h.in.Message(h.ctx, tt.ev); err != nil {
				t.Fatalf("Message = %v", err)
			}
			started := h.got()
			intakeUnmatched := h.counter(t, "agentkourier_trigger_unmatched_total", bindingName) == 1
			replayUnmatched := got.Outcome == trigger.ReplayUnmatched || got.Outcome == trigger.ReplayExcluded
			if (got.Outcome == trigger.ReplayMatched) != (len(started) == 1) || replayUnmatched != intakeUnmatched {
				t.Fatalf("replay says %q; the intake started %d and counted it unmatched %t", got.Outcome, len(started), intakeUnmatched)
			}
			if len(started) == 1 && (started[0].Index != got.Trigger || !maps.Equal(started[0].Fields, got.Fields)) {
				t.Errorf("replay says trigger %d with %v; the intake started %d with %v", got.Trigger, got.Fields, started[0].Index, started[0].Fields)
			}
		})
	}
}

// A message that is no event of a webhook connection reaches no webhookEvent trigger: ClassifyEvent leaves it alone, and
// Classify is what classifies a message.
func TestClassifyEventIgnoresAMessageThatIsNoEvent(t *testing.T) {
	r := replayOf(t, newWebhook(t, webhookTrigger(nil)))
	if got := r.ClassifyEvent(botInbound(repo, "1.1", kindFiring)); !sameVerdict(got, trigger.ReplayVerdict{Outcome: trigger.ReplayIgnored}) {
		t.Errorf("ClassifyEvent = %+v; want ignored", got)
	}
}

// Classify lists each miss as a ReplayMiss too, and Why is those misses written out, so the dry run's line and a caller that
// reads the misses cannot disagree. A bot of the trigger's ID and another kind misses at its sender, on the kind.
func TestReplayVerdictMissesAreWhatWhySays(t *testing.T) {
	first := botTrigger(webhookBot, func(tr *v1alpha1.Trigger) {
		tr.Match = map[v1alpha1.MessageField]string{v1alpha1.FieldTitle: `^nothing`}
	})
	second := botTrigger("B0OTHERBOT1", nil)
	third := botTrigger(webhookBot, func(tr *v1alpha1.Trigger) {
		tr.Match = map[v1alpha1.MessageField]string{v1alpha1.FieldTitle: `FIRING`}
		tr.Exclude = map[v1alpha1.MessageField]string{v1alpha1.FieldTitle: `heartbeat`}
	})
	r := replayOf(t, newTriggered(t, first, second, third))
	otherKind := kindFiring
	otherKind.Kind = "webhook"
	for _, tc := range []struct {
		name string
		msg  chat.BotMessage
		want trigger.ReplayVerdict
	}{
		{"two misses", heartbeat, trigger.ReplayVerdict{Outcome: trigger.ReplayUnmatched,
			Misses: []trigger.ReplayMiss{{Trigger: 0, Step: "match", Detail: "title"}, {Trigger: 2, Step: "match", Detail: "title"}},
			Why:    "trigger 0: match title; trigger 2: match title"}},
		{"the trigger's ID with another kind", otherKind, trigger.ReplayVerdict{Outcome: trigger.ReplayUnmatched,
			Misses: []trigger.ReplayMiss{{Trigger: 0, Step: "sender", Detail: "kind"}, {Trigger: 2, Step: "sender", Detail: "kind"}},
			Why:    "trigger 0: sender kind; trigger 2: sender kind"}},
		{"a match has none", kindFiring, trigger.ReplayVerdict{Outcome: trigger.ReplayMatched, Trigger: 2, Fields: map[string]string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := r.Classify(history("1.1", &tc.msg)); !sameVerdict(got, tc.want) {
				t.Errorf("Classify = %+v; want %+v", got, tc.want)
			}
		})
	}
}
