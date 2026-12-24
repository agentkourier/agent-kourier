package tryout

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// The reasons of a warning, Problem.Reason: what kind of unfinished thing it is, so that a reader of the report can tell them apart
// without reading the message.
const (
	// WarningPlaceholder is a string that holds a placeholder.
	WarningPlaceholder = "placeholder"
	// WarningCatchAll is a webhookEvent trigger with no match, which matches every event on its Binding's channel.
	WarningCatchAll = "catchAll"
)

// placeholders are what the starters of agent-kourier ui and the recipes write, in upper case, in each value of the person's own: a
// channel CREPLACEME or 19:REPLACE-ME@thread.tacv2, a bot B0REPLACEME, an agent's url at REPLACE-ME. A string that holds one is a
// warning: Agent Kourier takes it as written. An example value that holds none, as acme/widgets, is not one.
var placeholders = []string{"REPLACE"}

// warnings are what a config that loads holds and the broker accepts, but that is not finished: each string of an object that holds
// a placeholder, and each webhookEvent trigger with no match, which matches every event on its Binding's channel. Each is a Problem of
// PartConfig, with the file and document of its object, the field's path and its reason (WarningPlaceholder, WarningCatchAll), in the order of the files (by name, as the loader reads
// them), of their documents, and of each object's fields. set is what config.LoadFiles made of files, and is not changed. None is
// [], never nil.
func warnings(set *config.Set, files []config.File) ([]Problem, error) {
	out := []Problem{}
	names := make([]string, 0, len(files))
	data := map[string][]byte{}
	for _, f := range files {
		if loaded(f.Name) {
			names, data[f.Name] = append(names, f.Name), f.Data
		}
	}
	slices.Sort(names)
	for _, name := range names {
		for _, d := range config.Documents(data[name]) {
			obj, err := objectOf(set, d)
			if err != nil {
				return nil, fmt.Errorf("find the object of %s#%d: %w", name, d.N, err)
			}
			if obj == nil {
				continue
			}
			found, err := warningsOf(obj)
			if err != nil {
				return nil, fmt.Errorf("read %s#%d: %w", name, d.N, err)
			}
			for _, w := range found {
				w.Part, w.File, w.Document = PartConfig, name, d.N
				out = append(out, w)
			}
		}
	}
	return out, nil
}

// loaded says whether the loader reads a file of this name: *.yaml and *.yml, not starting with a dot (config.LoadFiles).
func loaded(name string) bool {
	ext := filepath.Ext(name)
	return !strings.HasPrefix(name, ".") && (ext == ".yaml" || ext == ".yml")
}

// objectOf is the object of set that the document d holds, by its kind, namespace and name, which are unique in a set that loads; nil
// for a document that names none of set's objects.
func objectOf(set *config.Set, d config.Document) (any, error) {
	var head struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
	}
	if err := yaml.Unmarshal(d.Data, &head); err != nil {
		return nil, fmt.Errorf("read its kind and name: %w", err)
	}
	ns, name := head.Metadata.Namespace, head.Metadata.Name
	switch head.Kind {
	case "Binding":
		if i := slices.IndexFunc(set.Bindings, func(b v1alpha1.Binding) bool { return b.Namespace == ns && b.Name == name }); i >= 0 {
			return &set.Bindings[i], nil
		}
	case "ChatConnection":
		if i := slices.IndexFunc(set.ChatConnections, func(c v1alpha1.ChatConnection) bool { return c.Namespace == ns && c.Name == name }); i >= 0 {
			return &set.ChatConnections[i], nil
		}
	case "AgentBackend":
		if i := slices.IndexFunc(set.AgentBackends, func(a v1alpha1.AgentBackend) bool { return a.Namespace == ns && a.Name == name }); i >= 0 {
			return &set.AgentBackends[i], nil
		}
	}
	return nil, nil
}

// warningsOf are the warnings of one loaded object, with their paths, messages and reasons: the placeholders in its strings, in the order of
// its fields as it is written out (a mapping's keys sorted), then, for a Binding, its webhookEvent triggers with no match.
func warningsOf(obj any) ([]Problem, error) {
	j, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("write the object out: %w", err)
	}
	var out []Problem
	dec := json.NewDecoder(strings.NewReader(string(j)))
	if err := walk(dec, "", func(path, s string) {
		for _, ph := range placeholders {
			if strings.Contains(s, ph) {
				out = append(out, Problem{Path: path, Reason: WarningPlaceholder,
					Message: "holds the placeholder " + ph + "; Agent Kourier takes it as written, so put your own value in its place"})
				return
			}
		}
	}); err != nil {
		return nil, err
	}
	if b, ok := obj.(*v1alpha1.Binding); ok {
		for i, tr := range b.Spec.Chat.Triggers {
			if tr.Type != v1alpha1.TriggerWebhookEvent || len(tr.Match) > 0 {
				continue
			}
			msg := "has no rule, so this webhookEvent trigger matches every event on the Binding's channel"
			if len(tr.Exclude) > 0 {
				msg += " but those an exclude rule turns away"
			}
			out = append(out, Problem{Path: fmt.Sprintf("spec.chat.triggers[%d].match", i), Message: msg, Reason: WarningCatchAll})
		}
	}
	return out, nil
}

// walk reads one JSON value from dec and calls str with the path and text of each string in it, in order: a key of a mapping adds
// ".<key>" to the path, as the loader's paths name fields, and an item of a list "[<index>]".
func walk(dec *json.Decoder, path string, str func(path, s string)) error {
	tok, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("read the object: %w", io.ErrUnexpectedEOF)
		}
		return fmt.Errorf("read the object: %w", err)
	}
	switch t := tok.(type) {
	case string:
		str(path, t)
	case json.Delim:
		for i := 0; dec.More(); i++ {
			at := path + "[" + strconv.Itoa(i) + "]"
			if t == '{' {
				key, err := dec.Token()
				if err != nil {
					return fmt.Errorf("read the object: %w", err)
				}
				name, _ := key.(string) // a key of a JSON object is a string
				at = strings.TrimPrefix(path+"."+name, ".")
			}
			if err := walk(dec, at, str); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil { // the closing delimiter
			return fmt.Errorf("read the object: %w", err)
		}
	}
	return nil
}
