package authoring

import (
	"slices"

	sigsyaml "sigs.k8s.io/yaml"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
)

// Choices are what the form of a Binding offers to choose from. Each comes from the broker's own lists, never a copy of them: the
// trigger types from the connection's platform (v1alpha1.ChatPlatformOf), the names a rule and a template may read from the API's
// lists (v1alpha1.MessageFields, v1alpha1.PromptViewNames) and the connection's spec.webhook.fields, and the backends and connections
// from the set.
type Choices struct {
	// Backends are the AgentBackends of the set, and Connections its ChatConnections, in the set's order, each once.
	Backends    []Choice `json:"backends"`
	Connections []Choice `json:"connections"`
	// Types are the trigger types that the platform of the Binding's connection takes, in the order a refusal lists them, each with
	// what a new trigger of the type may read. Empty when the set has no ChatConnection that the Binding names, or its platform is not
	// one, as its document writes it: the connection is read from its YAML and not validated, so that the form does not wait for a
	// problem elsewhere in the set.
	Types []TypeOffers `json:"types"`
}

// Choice is an object of the set that a Binding can name.
type Choice struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// TypeOffers is a trigger type and what a trigger of the type may read.
type TypeOffers struct {
	Type string `json:"type"`
	Offers
	// NewTrigger is the trigger of the type that the form's "Add a trigger" appends to the Binding's triggers, whole (newTriggerOf).
	NewTrigger NewTrigger `json:"newTrigger"`
	// NewTriggerDuplicates is the path of the first of the Binding's triggers that the API would refuse NewTrigger, appended, as a
	// duplicate of (v1alpha1.SameTrigger): one of the type with no sender and no rule, as NewTrigger has none, or the Binding's mention
	// trigger. The form does not offer to add it then. Empty when it would be no duplicate.
	NewTriggerDuplicates string `json:"newTriggerDuplicates"`
}

// Offers are the names a trigger may read. The broker takes each of them, and refuses each name that is not here: Validate, or the
// check of the Binding against its connection's platform (v1alpha1.BindingSpec.PlatformMismatches).
type Offers struct {
	// RuleFields are the names a match or exclude entry may have: the message fields for botMessage, text for personMessage, which is
	// a person's message's only field, and the connection's fields for webhookEvent. Empty for mention, which takes no rule.
	RuleFields []string `json:"ruleFields"`
	// ExtractFields are the fields an extract entry may read: the message fields for botMessage, the only type that takes extract.
	ExtractFields []string `json:"extractFields"`
	// TemplateNames are what the trigger's promptTemplate may read, as a template writes them: ".Channel", ".Fields.number". They are
	// the PromptView fields the type may read, then, for webhookEvent, the entries of .Fields that are the connection's id fields. A
	// botMessage trigger may read the .Fields entries of its own extract names too, which are the trigger's (Trigger.TemplateNames).
	// Empty for mention, which takes no template.
	TemplateNames []string `json:"templateNames"`
}

// choices returns the Choices of a Binding of the set whose connection's platform is platform, when known.
func (c *check) choices(platform v1alpha1.ChatPlatform, known bool) Choices {
	out := Choices{Backends: c.choicesOf(kindAgentBackend), Connections: c.choicesOf(kindChatConnection), Types: []TypeOffers{}}
	if !known {
		return out
	}
	for _, t := range platform.Triggers {
		out.Types = append(out.Types, TypeOffers{Type: string(t), Offers: offersOf(platform, t)})
	}
	return out
}

// choicesOf returns the objects of the set of kind whose namespace and name its YAML gives, in the set's order, each once.
func (c *check) choicesOf(kind string) []Choice {
	out := []Choice{}
	for _, o := range c.objects {
		ch := Choice{Namespace: o.Namespace, Name: o.Name}
		if o.Kind == kind && o.Namespace != "" && o.Name != "" && !slices.Contains(out, ch) {
			out = append(out, ch)
		}
	}
	return out
}

// offersOf returns what a trigger of type t, which platform takes, may read, other than its own extract names (templateNamesOf).
func offersOf(platform v1alpha1.ChatPlatform, t v1alpha1.TriggerType) Offers {
	out := Offers{RuleFields: []string{}, ExtractFields: []string{}, TemplateNames: []string{}}
	for _, n := range v1alpha1.PromptViewNames(t) {
		out.TemplateNames = append(out.TemplateNames, "."+n)
	}
	switch t {
	case v1alpha1.TriggerBotMessage:
		for _, f := range v1alpha1.MessageFields() {
			out.RuleFields = append(out.RuleFields, string(f))
			out.ExtractFields = append(out.ExtractFields, string(f))
		}
	case v1alpha1.TriggerPersonMessage:
		out.RuleFields = append(out.RuleFields, string(v1alpha1.FieldText))
	case v1alpha1.TriggerWebhookEvent:
		for _, f := range platform.WebhookFields {
			out.RuleFields = append(out.RuleFields, f.Name)
			if f.IsID() {
				out.TemplateNames = append(out.TemplateNames, ".Fields."+f.Name)
			}
		}
	}
	return out
}

// templateNamesOf returns what the template of a trigger of type t on platform may read beyond what its type's offers hold: the
// .Fields entries of extract, its extract names, for a botMessage trigger that platform takes; none for another.
func templateNamesOf(platform v1alpha1.ChatPlatform, t v1alpha1.TriggerType, extract []string) []string {
	out := []string{}
	if t != v1alpha1.TriggerBotMessage || !slices.Contains(platform.Triggers, t) {
		return out
	}
	for _, n := range extract {
		out = append(out, ".Fields."+n)
	}
	return out
}

// connectionObject returns the ChatConnection that the Binding o, whose document is d, names: nil when the set does not have it.
func (c *check) connectionObject(o *ObjectState, d parsedDocument) *ObjectState {
	ref := value(value(value(d.root, "spec"), "chat"), "connectionRef")
	name := v1alpha1.ObjectRef{Namespace: text(ref, "namespace"), Name: text(ref, "name")}
	ns := name.NamespaceOr(o.Namespace)
	if ns == "" || name.Name == "" {
		return nil
	}
	return c.object(kindChatConnection + "/" + ns + "/" + name.Name)
}

// specOf returns the spec of the ChatConnection conn, decoded as the loader's parser reads it, and not defaulted or validated: nil
// when conn is nil, or its document does not parse or decode.
func (c *check) specOf(conn *ObjectState) *v1alpha1.ChatConnectionSpec {
	if conn == nil {
		return nil
	}
	cd := c.document(conn)
	var cc v1alpha1.ChatConnection
	if cd.root == nil || sigsyaml.Unmarshal(cd.Data, &cc) != nil {
		return nil
	}
	return &cc.Spec
}

// platformOf returns the platform of the ChatConnection whose spec is spec, and whether it is known: spec is not nil, and names a
// platform (v1alpha1.ChatPlatformOf).
func platformOf(spec *v1alpha1.ChatConnectionSpec) (v1alpha1.ChatPlatform, bool) {
	if spec == nil {
		return v1alpha1.ChatPlatform{}, false
	}
	return v1alpha1.ChatPlatformOf(*spec)
}
