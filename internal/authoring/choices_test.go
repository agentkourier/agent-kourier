package authoring

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
)

// knownTriggerTypes are the trigger types of the API's enumeration. The test reads, besides, every type a platform takes, and fails
// on one that is not here, so that a type the API adds is tried on every platform.
var knownTriggerTypes = []v1alpha1.TriggerType{
	v1alpha1.TriggerMention, v1alpha1.TriggerBotMessage, v1alpha1.TriggerPersonMessage, v1alpha1.TriggerWebhookEvent,
}

// recipeObject decodes the document of kind in the files of the recipe called name into v, as the loader's parser reads it.
func recipeObject(t *testing.T, name, kind string, v any) {
	t.Helper()
	for _, f := range recipeFiles(t, name) {
		for _, d := range parseFile(f.Data) {
			if text(d.readable, "kind") == kind {
				if err := sigsyaml.Unmarshal(d.Data, v); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
	}
	t.Fatalf("recipe %s has no %s", name, kind)
}

// platformCase is a platform as a recipe's connection gives it, with the recipe's Binding to build triggers on.
type platformCase struct {
	recipe   string
	platform v1alpha1.ChatPlatform
	// sender is the from.id of the recipe's first botMessage trigger: an ID of the platform's shape.
	sender string
}

// platformCases are the platforms of the recipes: Slack, Microsoft Teams, and each webhook integration's connection.
func platformCases(t *testing.T) []platformCase {
	t.Helper()
	var out []platformCase
	seen := map[string]bool{}
	for _, r := range []string{"custom-bot-trigger", "prompt-agent-teams", "webhook-bitbucket", "webhook-github", "webhook-jira", "webhook-linear"} {
		var c v1alpha1.ChatConnection
		recipeObject(t, r, kindChatConnection, &c)
		p, ok := v1alpha1.ChatPlatformOf(c.Spec)
		if !ok {
			t.Fatalf("%s: no platform", r)
		}
		var b v1alpha1.Binding
		recipeObject(t, r, kindBinding, &b)
		pc := platformCase{recipe: r, platform: p}
		for _, tr := range b.Spec.Chat.Triggers {
			if tr.Type == v1alpha1.TriggerBotMessage && pc.sender == "" {
				pc.sender = tr.From.ID
			}
		}
		seen[c.Spec.Platform] = true
		out = append(out, pc)
	}
	for _, p := range []string{v1alpha1.PlatformSlack, v1alpha1.PlatformTeams, v1alpha1.PlatformWebhook} {
		if !seen[p] {
			t.Errorf("no recipe covers the platform %s", p)
		}
	}
	return out
}

// newTrigger returns a trigger of type typ with what Validate requires of the type and nothing else: from with sender for
// botMessage, and a template and limits for the types that need them.
func newTrigger(typ v1alpha1.TriggerType, sender string) v1alpha1.Trigger {
	tr := v1alpha1.Trigger{Type: typ}
	if typ == v1alpha1.TriggerMention {
		return tr
	}
	if typ == v1alpha1.TriggerBotMessage {
		tr.From = &v1alpha1.BotSource{ID: sender}
	}
	day := int32(0)
	tr.PromptTemplate = "a turn\n"
	tr.Limits = v1alpha1.TriggerLimits{
		RateLimit:     &v1alpha1.RateLimit{MaxRuns: 1, Per: metav1.Duration{Duration: time.Hour}, MaxConcurrent: 1},
		MaxRunsPerDay: &day,
	}
	return tr
}

// refusals returns what the broker refuses of the recipe's Binding with tr as its only trigger, on platform: Validate's problems,
// after Default, as the loader runs them, and the platform's mismatches, as the reference check reads the Binding with its
// connection. Empty when it takes the Binding.
func refusals(t *testing.T, pc platformCase, tr v1alpha1.Trigger) string {
	t.Helper()
	var b v1alpha1.Binding
	recipeObject(t, pc.recipe, kindBinding, &b)
	b.Spec.Chat.Triggers = []v1alpha1.Trigger{tr}
	b.Default()
	var out []string
	if err := b.Validate(); err != nil {
		out = append(out, err.Error())
	}
	for _, m := range b.Spec.PlatformMismatches(pc.platform) {
		out = append(out, m.Path+": "+m.Problem)
	}
	return strings.Join(out, "; ")
}

// promptViewFields are the names of the fields of v1alpha1.PromptView, other than Fields, read from the type: what a template could
// name, whether or not a list offers it.
func promptViewFields() []string {
	var out []string
	for f := range reflect.TypeFor[v1alpha1.PromptView]().Fields() {
		if f.Name != "Fields" {
			out = append(out, f.Name)
		}
	}
	return out
}

// For each platform, a trigger built from each type the form offers, with each name it offers, passes Validate and the platform's
// check; and each type and name it does not offer, of all the API has (every trigger type, every message field, every field of the
// prompt view, every field of every webhook connection, and a name no list has), is refused by them. The lists are the production
// ones, so a name the API comes to take fails this test until the form offers it.
func TestEveryOfferPassesValidateAndNothingElseDoes(t *testing.T) {
	cases := platformCases(t)
	typeUniverse := slices.Clone(knownTriggerTypes)
	for _, pc := range cases {
		for _, typ := range pc.platform.Triggers {
			if !slices.Contains(knownTriggerTypes, typ) {
				t.Errorf("%s takes the trigger type %s, which this test does not know: add it to knownTriggerTypes", pc.recipe, typ)
				typeUniverse = append(typeUniverse, typ)
			}
		}
	}
	ruleUniverse := []string{"nope"}
	for _, f := range v1alpha1.MessageFields() {
		ruleUniverse = append(ruleUniverse, string(f))
	}
	templateUniverse := []string{".Nope", ".Fields.nope"}
	for _, n := range promptViewFields() {
		templateUniverse = append(templateUniverse, "."+n)
	}
	for _, pc := range cases {
		for _, f := range pc.platform.WebhookFields {
			ruleUniverse = append(ruleUniverse, f.Name)
			templateUniverse = append(templateUniverse, ".Fields."+f.Name)
		}
	}
	slices.Sort(ruleUniverse)
	slices.Sort(templateUniverse)
	ruleUniverse, templateUniverse = slices.Compact(ruleUniverse), slices.Compact(templateUniverse)

	for _, pc := range cases {
		types := typeOffers(t, pc.platform)
		for _, typ := range typeUniverse {
			offers, offered := types[string(typ)]
			base := newTrigger(typ, pc.sender)
			if !offered {
				if refusals(t, pc, base) == "" {
					t.Errorf("%s: type %s is not offered, and the broker takes it", pc.recipe, typ)
				}
				continue
			}
			if p := refusals(t, pc, base); p != "" {
				t.Errorf("%s: an offered %s trigger is refused: %s", pc.recipe, typ, p)
			}
			for _, f := range ruleUniverse {
				for _, kind := range []string{"match", "exclude"} {
					tr := newTrigger(typ, pc.sender)
					if kind == "match" {
						tr.Match = map[v1alpha1.MessageField]string{v1alpha1.MessageField(f): "."}
					} else {
						tr.Exclude = map[v1alpha1.MessageField]string{v1alpha1.MessageField(f): "."}
					}
					checkOffer(t, pc, tr, slices.Contains(offers.RuleFields, f), "%s rule on %s", kind, f)
				}
			}
			for _, f := range ruleUniverse {
				tr := newTrigger(typ, pc.sender)
				tr.Extract = map[string]v1alpha1.Extract{"x": {Field: v1alpha1.MessageField(f), Regex: "(?P<x>.)"}}
				checkOffer(t, pc, tr, slices.Contains(offers.ExtractFields, f), "extract of %s", f)
			}
			for _, n := range templateUniverse {
				tr := newTrigger(typ, pc.sender)
				tr.PromptTemplate = "{{ " + n + " }}"
				checkOffer(t, pc, tr, slices.Contains(offers.TemplateNames, n), "template reading %s", n)
			}
			if len(offers.ExtractFields) > 0 { // a template reads the trigger's own extract names
				extract := map[string]v1alpha1.Extract{"x": {Field: v1alpha1.MessageField(offers.ExtractFields[0]), Regex: "(?P<x>.)"}}
				// what the page offers: the type's names and the trigger's own
				withExtract := slices.Concat(offers.TemplateNames, templateNamesOf(pc.platform, typ, []string{"x"}))
				for _, n := range append(templateUniverse, ".Fields.x") {
					tr := newTrigger(typ, pc.sender)
					tr.Extract, tr.PromptTemplate = extract, "{{ "+n+" }}"
					checkOffer(t, pc, tr, slices.Contains(withExtract, n), "template reading %s beside extract x", n)
				}
			} else if names := templateNamesOf(pc.platform, typ, []string{"x"}); len(names) > 0 {
				t.Errorf("%s: a %s trigger, which takes no extract, is offered %q of extract names", pc.recipe, typ, names)
			}
		}
	}
}

// checkOffer fails the test when the broker refuses tr and the form offers it, or takes it and the form does not.
func checkOffer(t *testing.T, pc platformCase, tr v1alpha1.Trigger, offered bool, format string, args ...any) {
	t.Helper()
	what := pc.recipe + ": " + string(tr.Type) + " trigger with a " + fmt.Sprintf(format, args...)
	switch p := refusals(t, pc, tr); {
	case offered && p != "":
		t.Errorf("%s is offered and refused: %s", what, p)
	case !offered && p == "":
		t.Errorf("%s is not offered and the broker takes it", what)
	}
}

// typeOffers returns the offers of each type the form offers on platform, by type, as Choices gives them.
func typeOffers(t *testing.T, platform v1alpha1.ChatPlatform) map[string]Offers {
	t.Helper()
	c := &check{}
	out := map[string]Offers{}
	ch := c.choices(platform, true)
	for _, to := range ch.Types {
		out[to.Type] = to.Offers
	}
	if len(out) != len(platform.Triggers) {
		t.Errorf("types offered %v; want the platform's %v", ch.Types, platform.Triggers)
	}
	return out
}
