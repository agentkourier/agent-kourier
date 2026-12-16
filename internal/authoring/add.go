package authoring

import (
	"bytes"
	"cmp"
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// starters are the starting texts of the objects that no recipe has: an empty webhook ChatConnection, an AgentBackend of each
// dialect, and a Binding for each platform. Each is the smallest object of its kind that validates, with the comments that say what
// to replace, and holds no Secret value.
//
//go:embed starters/*.yaml
var starters embed.FS

// The variants of an added ChatConnection that are not a recipe's name: Slack and Microsoft Teams, which start from the connection of
// recipeSlack and recipeTeams, and an empty webhook connection. A recipe whose name starts with webhookRecipes is a variant of its own:
// its connection. An AgentBackend's variants are its dialects, and so are a Binding's: its backend's.
const (
	variantSlack   = "slack"
	variantTeams   = "teams"
	variantWebhook = "webhook"
	recipeSlack    = "prompt-agent"
	recipeTeams    = "prompt-agent-teams"
	webhookRecipes = "webhook-"
)

// dialects are the dialects of an added AgentBackend, and of the backend of an added Binding, in the order they are offered.
var dialects = []v1alpha1.Dialect{v1alpha1.DialectA2A, v1alpha1.DialectKagentV1}

// bindingPlatforms are the platforms of the connections a Binding can be added on: each has a starter, binding-<platform>.yaml.
var bindingPlatforms = []string{v1alpha1.PlatformSlack, v1alpha1.PlatformTeams, v1alpha1.PlatformWebhook}

// The inputs of an add, AddInput.Name: each is the JSON name of the field of Add that it fills.
const (
	inputName           = "name"
	inputNamespace      = "namespace"
	inputConnection     = "connection"
	inputBackend        = "backend"
	inputChannel        = "channel"
	inputAgentName      = "agentName"
	inputAgentNamespace = "agentNamespace"
)

// defaultNamespace is the namespace offered to an added ChatConnection or AgentBackend when no object of the set has one.
const defaultNamespace = "default"

// MaxFileNameBytes is the longest name, in bytes, of the file an added object is written to: the longest file name that most file
// systems take. A name the API takes can be longer than this leaves room for (it takes up to 253 bytes), and its add is refused.
const MaxFileNameBytes = 255

// placeholders are the channel an added Binding is given when the add names none, by its connection's platform: a value of the
// platform's shape, which the starter's comments say to replace. A second Binding on the connection is given the next one free
// (freeChannel), since the broker binds a channel of a connection to one Binding.
var placeholders = map[string]struct{ prefix, suffix, sep string }{
	v1alpha1.PlatformSlack:   {prefix: "CREPLACEME"},
	v1alpha1.PlatformTeams:   {prefix: "19:REPLACE-ME", suffix: "@thread.tacv2", sep: "-"},
	v1alpha1.PlatformWebhook: {prefix: "REPLACE-ME", sep: "-"},
}

// Add is the change that adds one object to the set, as a file of its own, named "<kind>-<name>.yaml" in lower case. Its text is the
// starting text of its variant (AddOffer.Variant) with its values set in it by Edit, so that every comment of that text stays: for a
// ChatConnection of Slack or Microsoft Teams, or from a webhook recipe, the recipe's own file; for the others, a starter that the
// binary carries.
//
// The add is refused, with an error that wraps ErrRefused and names the input it is about (RefusedInput), when: the kind or the variant
// is not one State.Add offers; the name or the namespace fails the API's own check of them (Validate's); the name of the file the
// object would be written to is longer than MaxFileNameBytes; the set has that file, in any case, or an object of the kind with the
// namespace and the name; a Binding names a ChatConnection or an AgentBackend that the set does not have, a connection on
// a platform no Binding is added on, a backend of another dialect than its variant, or, on a kagent-v1 backend, no agent; an input the
// variant does not take is set; a value cannot be written in the text (Edit refuses it); or the set would be past the engine's bounds
// (tryout.MaxConfigFiles, tryout.MaxConfigBytes); or the change makes another change too. A refusal echoes no value given for the
// kind, the variant, the connection or the backend, so that its length is the server's.
type Add struct {
	// Kind is ChatConnection, AgentBackend or Binding.
	Kind string `json:"kind"`
	// Variant is the AddOffer's.
	Variant string `json:"variant"`
	// Name is the object's metadata.name.
	Name string `json:"name"`
	// Namespace is a ChatConnection's or an AgentBackend's metadata.namespace. A Binding takes its connection's, and leaves it empty.
	Namespace string `json:"namespace"`
	// Connection and Backend are the IDs (Object.ID) of a Binding's ChatConnection and AgentBackend, objects of the set. A backend in
	// another namespace than the connection's is named with its namespace, and the broker's check says whether it allows the Binding.
	Connection string `json:"connection"`
	Backend    string `json:"backend"`
	// Channel is a Binding's spec.chat.channel. Empty writes a placeholder of the connection's platform that no Binding on the
	// connection holds yet (freeChannel), which the person replaces.
	Channel string `json:"channel"`
	// AgentName and AgentNamespace are the agent of a Binding on a kagent-v1 backend, which both are required for. A Binding on an a2a
	// backend leaves them empty: its spec.agent is the backend's name and namespace, labels that the dialect does not send.
	AgentName      string `json:"agentName"`
	AgentNamespace string `json:"agentNamespace"`
}

// inputError is a refused add's error that names the input (AddInput.Name) it is about.
type inputError struct {
	input string
	err   error
}

func (e *inputError) Error() string { return e.err.Error() }
func (e *inputError) Unwrap() error { return e.err }

// refusef returns an error that wraps ErrRefused, saying format with args after it, about the input called input ("" for none).
func refusef(input, format string, args ...any) error {
	err := fmt.Errorf("%w: "+format, append([]any{ErrRefused}, args...)...)
	if input == "" {
		return err
	}
	return &inputError{input: input, err: err}
}

// RefusedInput returns the input (AddInput.Name) that the refused add of err is about, for the page to give it the focus: "" when
// err is no add's refusal, or the refusal is about no one input (the kind, the variant, the engine's bounds).
func RefusedInput(err error) string {
	var ie *inputError
	if errors.As(err, &ie) {
		return ie.input
	}
	return ""
}

// Opens returns the ID (Object.ID) of the object that the State after c is to open: the added object's for an add, and open for any
// other change. It is for a change that was applied; an added Binding's namespace is its connection's, which the add found in the set.
func (c Change) Opens(open string) string {
	if c.Add == nil {
		return open
	}
	ns := c.Add.Namespace
	if c.Add.Kind == kindBinding {
		if parts := strings.SplitN(c.Add.Connection, "/", 3); len(parts) == 3 {
			ns = parts[1]
		}
	}
	return c.Add.Kind + "/" + ns + "/" + c.Add.Name
}

// AddOffer is an object that can be added to the set now, in one variant, with the inputs its add takes: State.Add lists them, so
// that the page offers what the server would take and decides nothing.
type AddOffer struct {
	// Kind is ChatConnection, AgentBackend or Binding.
	Kind string `json:"kind"`
	// Variant is what the object starts from. For a ChatConnection: slack, teams, webhook (an empty webhook connection), or the name
	// of a recipe whose webhook connection it is, such as webhook-github. For an AgentBackend, its dialect; for a Binding, its
	// backend's dialect.
	Variant string `json:"variant"`
	// Label says in a few words what is added, after its kind: "Slack", "dialect a2a".
	Label string `json:"label"`
	// Inputs are the values of the add, in the order the page asks for them.
	Inputs []AddInput `json:"inputs"`
}

// AddInput is one value of an add.
type AddInput struct {
	// Name is the field of Add that the value fills, as its JSON names it: name, namespace, connection, backend, channel, agentName
	// or agentNamespace.
	Name  string `json:"name"`
	Label string `json:"label"`
	// Value is the value the input starts with: a name that is free for the kind, the namespace the set already uses (else default),
	// the first choice, or empty.
	Value string `json:"value"`
	// Hint says what the value is, or what an empty one does.
	Hint string `json:"hint"`
	// Choices are the values the input takes, for a Binding's connection and backend: the objects of the set it can name. Null for
	// an input of free text.
	Choices []AddChoice `json:"choices"`
}

// AddChoice is one value an input takes.
type AddChoice struct {
	// Value is the object's ID (Object.ID).
	Value string `json:"value"`
	// Label is how the page names it.
	Label string `json:"label"`
	// Name is, on a Binding's connection, the name the Binding is offered with this connection chosen (bindingName); the name input
	// starts with the first choice's. Empty on any other choice.
	Name string `json:"name"`
}

// start is an object that can be added in one variant: its kind, its text before it is named, and the name and namespace that text
// has; for a text from a recipe, the recipe's name.
type start struct {
	kind, variant, label string
	text                 []byte
	name, namespace      string
	recipe               string
}

// starts returns the ChatConnection and AgentBackend starts, in the order they are offered: Slack and Microsoft Teams, the webhook
// connection of each webhook recipe, an empty webhook connection, and a backend of each dialect. They are built once, from the
// recipes and starters the binary carries, and the same value is returned to every caller, which only reads it.
var starts = sync.OnceValues(buildStarts)

// buildStarts builds the starts that starts returns.
func buildStarts() ([]start, error) {
	all := recipes.All()
	var out []start
	for _, s := range []struct{ variant, recipe, label string }{
		{variantSlack, recipeSlack, "Slack"},
		{variantTeams, recipeTeams, "Microsoft Teams"},
	} {
		i := slices.IndexFunc(all, func(r recipes.Recipe) bool { return r.Name == s.recipe })
		if i < 0 {
			return nil, fmt.Errorf("the starting text of %s: there is no recipe %s", s.variant, s.recipe)
		}
		st, err := recipeStart(s.variant, all[i], s.label)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	for _, r := range all {
		if !strings.HasPrefix(r.Name, webhookRecipes) {
			continue
		}
		st, err := recipeStart(r.Name, r, "webhook, as in the recipe "+r.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	st, err := starterStart(kindChatConnection, variantWebhook, "webhook, empty", "chatconnection-webhook.yaml")
	if err != nil {
		return nil, err
	}
	out = append(out, st)
	for _, d := range dialects {
		st, err := starterStart(kindAgentBackend, string(d), "dialect "+string(d), "agentbackend-"+string(d)+".yaml")
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// recipeStart is the start of a ChatConnection from the recipe r: its file of one ChatConnection. Only a file that names the kind is
// parsed.
func recipeStart(variant string, r recipes.Recipe, label string) (start, error) {
	for _, f := range r.Files {
		if !bytes.Contains(f.Data, []byte(kindChatConnection)) {
			continue
		}
		if o := Objects([]config.File{f}); len(o) == 1 && o[0].Kind == kindChatConnection {
			return start{kind: kindChatConnection, variant: variant, label: label, text: f.Data, name: o[0].Name, namespace: o[0].Namespace,
				recipe: r.Name}, nil
		}
	}
	return start{}, fmt.Errorf("the starting text of %s: the recipe %s has no file of one ChatConnection", variant, r.Name)
}

// starterStart is the start of kind in variant from the starter file.
func starterStart(kind, variant, label, file string) (start, error) {
	text, err := starters.ReadFile("starters/" + file)
	if err != nil {
		return start{}, fmt.Errorf("the starting text of %s %s: %w", kind, variant, err)
	}
	o := Objects([]config.File{{Name: file, Data: text}})
	if len(o) != 1 || o[0].Kind != kind {
		return start{}, fmt.Errorf("the starting text of %s %s is not one %s", kind, variant, kind)
	}
	return start{kind: kind, variant: variant, label: label, text: text, name: o[0].Name, namespace: o[0].Namespace}, nil
}

// bindingStart is the start of a Binding on a connection of platform.
func bindingStart(platform string) (start, error) {
	return starterStart(kindBinding, platform, "Binding", "binding-"+platform+".yaml")
}

// target is an object of the set, as an add reads it: its identity and place, and a ChatConnection's platform, an AgentBackend's
// dialect, or a Binding's connection (its ID) and channel, as its file writes them.
type target struct {
	Object
	platform, dialect   string
	connection, channel string
}

// targets returns the objects of files, in the set's order. docs gives the parsed documents of a file.
func targets(files []config.File, docs func(config.File) []parsedDocument) []target {
	var out []target
	for _, f := range files {
		for _, d := range docs(f) {
			t := target{Object: d.object(f.Name)}
			spec := value(d.readable, "spec")
			switch t.Kind {
			case kindChatConnection:
				t.platform = text(spec, "platform")
			case kindAgentBackend:
				t.dialect = text(spec, "dialect")
			case kindBinding:
				chat := value(spec, "chat")
				ref := value(chat, "connectionRef")
				ns := cmp.Or(text(ref, "namespace"), t.Namespace)
				t.connection, t.channel = kindChatConnection+"/"+ns+"/"+text(ref, "name"), text(chat, "channel")
			}
			out = append(out, t)
		}
	}
	return out
}

// parsed is the parsed documents of f, read now.
func parsed(f config.File) []parsedDocument { return parseFile(f.Data) }

// fileName is the name of the file an added object of kind called name is written to.
func fileName(kind, name string) string {
	return strings.ToLower(kind) + "-" + name + ".yaml"
}

// sameFile returns the file of files whose name is name, in any case, which a disk that ignores case holds as one file; or nil.
func sameFile(files []config.File, name string) *config.File {
	i := slices.IndexFunc(files, func(f config.File) bool { return strings.EqualFold(f.Name, name) })
	if i < 0 {
		return nil
	}
	return &files[i]
}

// taken says whether the set has the file an object of kind called name would be written to (in any case), or an object of kind with
// namespace and name; with any namespace when namespace is empty.
func taken(files []config.File, ts []target, kind, namespace, name string) bool {
	return sameFile(files, fileName(kind, name)) != nil ||
		slices.ContainsFunc(ts, func(t target) bool {
			return t.Kind == kind && t.Name == name && (namespace == "" || t.Namespace == namespace)
		})
}

// freeName is base, or base followed by "-2", "-3" and on, the first that is not taken for kind in namespace. The set is finite, so
// one is free.
func freeName(files []config.File, ts []target, kind, namespace, base string) string {
	name := base
	for i := 2; taken(files, ts, kind, namespace, name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// bindingName is the name a Binding on the connection conn is offered: the connection's name, made free by freeName, so that its file
// is binding-<connection>.yaml. When that name is not one the add takes (the API's check of it, or a file name past MaxFileNameBytes),
// it is starter, the starter's name, made free the same way.
func bindingName(files []config.File, ts []target, conn *target, starter string) string {
	if conn != nil {
		name := freeName(files, ts, kindBinding, "", conn.Name)
		if len(fileName(kindBinding, name)) <= MaxFileNameBytes && checkIdentity(kindBinding, name, conn.Namespace) == nil {
			return name
		}
	}
	return freeName(files, ts, kindBinding, "", starter)
}

// freeChannel is the placeholder channel of platform that no Binding of ts on the connection of ID conn holds: the first, else the
// first followed by 2, 3 and on (with the platform's separator), in the platform's shape.
func freeChannel(ts []target, platform, conn string) string {
	p := placeholders[platform]
	channel := p.prefix + p.suffix
	for i := 2; slices.ContainsFunc(ts, func(t target) bool {
		return t.Kind == kindBinding && t.connection == conn && t.channel == channel
	}); i++ {
		channel = fmt.Sprintf("%s%s%d%s", p.prefix, p.sep, i, p.suffix)
	}
	return channel
}

// setNamespace is the namespace the set already uses, offered to an added ChatConnection or AgentBackend: its first object's that
// has one, else defaultNamespace.
func setNamespace(ts []target) string {
	for _, t := range ts {
		if t.Namespace != "" {
			return t.Namespace
		}
	}
	return defaultNamespace
}

// addOffers returns what can be added to the set of c, as State.Add lists it.
func (c *check) addOffers() ([]AddOffer, error) {
	ts := targets(c.files, func(f config.File) []parsedDocument { return c.docs[f.Name] })
	all, err := starts()
	if err != nil {
		return nil, err
	}
	ns := setNamespace(ts)
	out := make([]AddOffer, 0, len(all)+len(dialects))
	for _, s := range all {
		out = append(out, AddOffer{Kind: s.kind, Variant: s.variant, Label: s.label, Inputs: []AddInput{
			{Name: inputName, Label: "Name", Value: freeName(c.files, ts, s.kind, ns, s.name), Hint: nameHint},
			{Name: inputNamespace, Label: "Namespace", Value: ns, Hint: "The namespace the set already uses, else default."},
		}})
	}
	conns := choices(ts, kindChatConnection, func(t target) bool { return slices.Contains(bindingPlatforms, t.platform) })
	base, err := bindingStart(v1alpha1.PlatformSlack)
	if err != nil {
		return nil, err
	}
	for i := range conns {
		conns[i].Name = bindingName(c.files, ts, find(ts, kindChatConnection, conns[i].Value), base.name)
	}
	for _, d := range dialects {
		backends := choices(ts, kindAgentBackend, func(t target) bool { return t.dialect == string(d) })
		if len(conns) == 0 || len(backends) == 0 {
			continue
		}
		o := AddOffer{Kind: kindBinding, Variant: string(d), Label: "on an agent backend of dialect " + string(d), Inputs: []AddInput{
			{Name: inputName, Label: "Name", Value: conns[0].Name, Hint: nameHint},
			{Name: inputConnection, Label: "Chat connection", Value: conns[0].Value, Hint: "The Binding takes its namespace.", Choices: conns},
			{Name: inputBackend, Label: "Agent backend", Value: backends[0].Value, Choices: backends},
			{Name: inputChannel, Label: "Channel", Hint: "On Slack and Microsoft Teams the channel's ID, not its name; on a webhook " +
				"connection the channel as the connection reads it from an event. Empty writes a placeholder to replace, one that no " +
				"Binding on the connection holds yet."},
		}}
		if d == v1alpha1.DialectKagentV1 {
			o.Inputs = append(o.Inputs,
				AddInput{Name: inputAgentName, Label: "Agent's name", Hint: "The kagent agent the Binding runs."},
				AddInput{Name: inputAgentNamespace, Label: "Agent's namespace", Hint: "The namespace of the kagent agent."})
		}
		out = append(out, o)
	}
	return out, nil
}

// nameHint is the hint of an added object's name.
const nameHint = "Lower-case letters, digits, '-' and '.'. The new file is named after the kind and the name."

// choices are the objects of ts of kind that keep holds for, each ID once, in the set's order.
func choices(ts []target, kind string, keep func(target) bool) []AddChoice {
	out := []AddChoice{}
	for _, t := range ts {
		if t.Kind != kind || t.Namespace == "" || t.Name == "" || !keep(t) ||
			slices.ContainsFunc(out, func(c AddChoice) bool { return c.Value == t.ID }) {
			continue
		}
		label := t.Namespace + "/" + t.Name
		if t.platform != "" {
			label += " (" + t.platform + ")"
		}
		out = append(out, AddChoice{Value: t.ID, Label: label})
	}
	return out
}

// added returns the files that the add a makes of files: a new slice, sorted by name, with the new file.
func added(files []config.File, a Add) ([]config.File, error) {
	f, err := a.file(files)
	if err != nil {
		return nil, err
	}
	out := append(slices.Clone(files), f)
	slices.SortFunc(out, func(a, b config.File) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// recipe is the recipe whose ChatConnection a adds, for a ChatConnection added from one: "" for any other add, and for a variant
// that is none.
func (a Add) recipe() string {
	if a.Kind != kindChatConnection {
		return ""
	}
	all, err := starts()
	if err != nil {
		return ""
	}
	if i := slices.IndexFunc(all, func(s start) bool { return s.kind == a.Kind && s.variant == a.Variant }); i >= 0 {
		return all[i].recipe
	}
	return ""
}

// file returns the file of the object that a adds to files, or an error that wraps ErrRefused.
func (a Add) file(files []config.File) (config.File, error) {
	ts := targets(files, parsed)
	var s start
	var edits []Edit
	ns := a.Namespace
	switch a.Kind {
	case kindChatConnection, kindAgentBackend:
		all, err := starts()
		if err != nil {
			return config.File{}, err
		}
		i := slices.IndexFunc(all, func(s start) bool { return s.kind == a.Kind && s.variant == a.Variant })
		switch {
		case i < 0:
			return config.File{}, refusef("", "there is no %s of that variant to add", a.Kind)
		case a.Connection != "" || a.Backend != "" || a.Channel != "" || a.AgentName != "" || a.AgentNamespace != "":
			return config.File{}, refusef("", "an added %s takes a name and a namespace alone", a.Kind)
		}
		s = all[i]
	case kindBinding:
		var err error
		if s, ns, edits, err = a.binding(ts); err != nil {
			return config.File{}, err
		}
	default:
		return config.File{}, refusef("", "there is no such kind to add: ChatConnection, AgentBackend and Binding are")
	}
	// A name or a namespace past the API's own bounds (Validate's, a DNS-1123 subdomain and label) is refused without its value, which
	// the API's message quotes: so that a refusal's length does not grow with what was sent. These are no new bounds.
	switch {
	case len(a.Name) > validation.DNS1123SubdomainMaxLength:
		return config.File{}, refusef(inputName, "metadata.name: a name has at most %d bytes", validation.DNS1123SubdomainMaxLength)
	case len(ns) > validation.DNS1123LabelMaxLength:
		return config.File{}, refusef(inputNamespace, "metadata.namespace: a namespace has at most %d bytes", validation.DNS1123LabelMaxLength)
	}
	if err := checkIdentity(a.Kind, a.Name, ns); err != nil {
		input := inputName
		var fe *v1alpha1.FieldError
		if errors.As(err, &fe) && fe.Path == "metadata.namespace" {
			input = inputNamespace
		}
		return config.File{}, refusef(input, "%s", err.Error())
	}
	name := fileName(a.Kind, a.Name)
	if len(name) > MaxFileNameBytes {
		return config.File{}, refusef(inputName, "the file of the new object would have a name of %d bytes, and a file name has at most %d",
			len(name), MaxFileNameBytes)
	}
	if f := sameFile(files, name); f != nil {
		return config.File{}, refusef(inputName, "the set has a file %s already", f.Name)
	}
	if slices.ContainsFunc(ts, func(t target) bool { return t.Kind == a.Kind && t.Namespace == ns && t.Name == a.Name }) {
		return config.File{}, refusef(inputName, "the set has a %s %s already", a.Kind, v1alpha1.NamespacedName(ns, a.Name))
	}
	edits = append([]Edit{
		{Op: SetScalar, Path: "metadata.name", Value: a.Name},
		{Op: SetScalar, Path: "metadata.namespace", Value: ns},
	}, edits...)
	text := s.text
	for _, e := range edits {
		e.Document = 1
		out, err := e.Apply(text)
		if err != nil {
			return config.File{}, refusef(inputOfPath[e.Path], "%s cannot be written in the %s: %s", e.Path, a.Kind, err.Error())
		}
		text = out
	}
	if s.recipe != "" && (s.name != a.Name || s.namespace != ns) {
		// The recipe's comments name its own namespace and name (its webhook's URL, its Secret's namespace): say so, and change none.
		text = append([]byte(fmt.Sprintf("# This file is the ChatConnection of the recipe %s: its comments are written for its name and "+
			"namespace there, %s/%s.\n", s.recipe, s.namespace, s.name)), text...)
	}
	return config.File{Name: name, Data: text}, nil
}

// inputOfPath is the input whose value an add's edit of the path writes, for the edits of a value the person types.
var inputOfPath = map[string]string{
	"metadata.name":        inputName,
	"metadata.namespace":   inputNamespace,
	"spec.chat.channel":    inputChannel,
	"spec.agent.name":      inputAgentName,
	"spec.agent.namespace": inputAgentNamespace,
}

// binding returns the start of the Binding that a adds, on its connection's platform, with its namespace, the connection's, and the
// edits that name its connection, its backend, its agent and its channel. ts are the objects of the set.
func (a Add) binding(ts []target) (start, string, []Edit, error) {
	conn := find(ts, kindChatConnection, a.Connection)
	backend := find(ts, kindAgentBackend, a.Backend)
	kagent := a.Variant == string(v1alpha1.DialectKagentV1)
	switch {
	case !slices.Contains(dialects, v1alpha1.Dialect(a.Variant)):
		return start{}, "", nil, refusef("", "there is no Binding of that variant to add: its variant is its backend's dialect")
	case a.Namespace != "":
		return start{}, "", nil, refusef("", "an added Binding takes its ChatConnection's namespace, and is given none")
	case conn == nil:
		return start{}, "", nil, refusef(inputConnection, "the set has no ChatConnection of the ID given")
	case backend == nil:
		return start{}, "", nil, refusef(inputBackend, "the set has no AgentBackend of the ID given")
	case !slices.Contains(bindingPlatforms, conn.platform):
		return start{}, "", nil, refusef(inputConnection, "a Binding is added on a ChatConnection of the platform %s, and %s is on %q",
			strings.Join(bindingPlatforms, ", "), conn.ID, conn.platform)
	case backend.dialect != a.Variant:
		return start{}, "", nil, refusef(inputBackend, "the AgentBackend %s has the dialect %q, not %s", backend.ID, backend.dialect, a.Variant)
	case kagent && (a.AgentName == "" || a.AgentNamespace == ""):
		input := inputAgentName
		if a.AgentName != "" {
			input = inputAgentNamespace
		}
		return start{}, "", nil, refusef(input, "a Binding on a kagent-v1 backend names its agent: its name and its namespace are required")
	case !kagent && (a.AgentName != "" || a.AgentNamespace != ""):
		return start{}, "", nil, refusef("", "a Binding on an a2a backend is given no agent: the backend's url selects it")
	}
	s, err := bindingStart(conn.platform)
	if err != nil {
		return start{}, "", nil, err
	}
	agentName, agentNamespace := backend.Name, backend.Namespace
	if kagent {
		agentName, agentNamespace = a.AgentName, a.AgentNamespace
	}
	edits := []Edit{{Op: SetScalar, Path: "spec.agent.backendRef.name", Value: backend.Name}}
	if backend.Namespace != conn.Namespace {
		edits = append(edits, Edit{Op: AddEntry, Path: "spec.agent.backendRef", Key: "namespace", Value: backend.Namespace})
	}
	edits = append(edits,
		Edit{Op: SetScalar, Path: "spec.agent.name", Value: agentName},
		Edit{Op: SetScalar, Path: "spec.agent.namespace", Value: agentNamespace},
		Edit{Op: SetScalar, Path: "spec.chat.connectionRef.name", Value: conn.Name})
	edits = append(edits, Edit{Op: SetScalar, Path: "spec.chat.channel", Value: cmp.Or(a.Channel, freeChannel(ts, conn.platform, conn.ID))})
	return s, conn.Namespace, edits, nil
}

// find returns the first object of ts of kind whose ID is id, or nil.
func find(ts []target, kind, id string) *target {
	i := slices.IndexFunc(ts, func(t target) bool { return t.Kind == kind && t.ID == id })
	if i < 0 {
		return nil
	}
	return &ts[i]
}

// checkIdentity is the API's own check of an object's name and namespace: the problems of metadata.name and metadata.namespace that
// the Validate of an object of kind gives one with them, joined; nil when there is none.
func checkIdentity(kind, name, namespace string) error {
	meta := metav1.ObjectMeta{Name: name, Namespace: namespace}
	var err error
	switch kind {
	case kindChatConnection:
		err = (&v1alpha1.ChatConnection{ObjectMeta: meta}).Validate()
	case kindAgentBackend:
		err = (&v1alpha1.AgentBackend{ObjectMeta: meta}).Validate()
	default:
		err = (&v1alpha1.Binding{ObjectMeta: meta}).Validate()
	}
	var all interface{ Unwrap() []error }
	if !errors.As(err, &all) {
		return nil
	}
	var out []error
	for _, e := range all.Unwrap() {
		var fe *v1alpha1.FieldError
		if errors.As(e, &fe) && (fe.Path == "metadata.name" || fe.Path == "metadata.namespace") {
			out = append(out, e)
		}
	}
	return errors.Join(out...)
}
