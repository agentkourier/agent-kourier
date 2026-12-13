package v1alpha1

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// A FieldError reads as "path: message", whatever either holds.
func TestFieldErrorText(t *testing.T) {
	for _, tc := range []struct {
		err  FieldError
		want string
	}{
		{FieldError{Path: "spec.chat.channel", Message: "required"}, "spec.chat.channel: required"},
		{FieldError{Path: "spec.chat.triggers[0].match.text", Message: "invalid regular expression: `a: (`"},
			"spec.chat.triggers[0].match.text: invalid regular expression: `a: (`"},
		{FieldError{Path: "spec.chat.triggers[0].match.a: b", Message: "invalid"}, "spec.chat.triggers[0].match.a: b: invalid"},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("%#v.Error() = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// fieldErrors is each problem of err, an errors.Join result, as the *FieldError it must be: one whose text is all of the problem's.
func fieldErrors(t *testing.T, err error) []FieldError {
	t.Helper()
	var j interface{ Unwrap() []error }
	if !errors.As(err, &j) {
		t.Fatalf("got %v, want joined problems", err)
	}
	var out []FieldError
	for _, e := range j.Unwrap() {
		var fe *FieldError
		if !errors.As(e, &fe) || fe.Error() != e.Error() {
			t.Fatalf("problem %q is a %T, want a *FieldError", e, e)
		}
		out = append(out, *fe)
	}
	return out
}

// Every problem that Validate reports is a *FieldError: its path is a value, and the text is the one it always was. A message that
// holds ": " keeps all of it, and so does a path that holds one.
func TestValidateProblemsAreFieldErrors(t *testing.T) {
	backend := load[AgentBackend](t, "agentbackend.yaml")
	backend.Spec.Dialect = "grpc"
	connection := load[ChatConnection](t, "chatconnection.yaml")
	connection.Spec.CredentialsSecretRef.Name = ""
	binding := load[Binding](t, "binding.yaml")
	binding.Spec.Chat.Channel = ""
	binding.Spec.Chat.Triggers[1].Match[FieldText] = "a: ("
	webhook := load[Binding](t, "binding.yaml")
	webhook.Spec.Chat.Triggers = []Trigger{{Type: TriggerWebhookEvent, Match: map[MessageField]string{"a: b": "x"}}}
	for _, tc := range []struct {
		name string
		err  error
		want []FieldError
	}{
		{"an AgentBackend", backend.Validate(), []FieldError{
			{"spec.dialect", `unsupported value "grpc", must be one of a2a, kagent-v1`},
		}},
		{"a ChatConnection", connection.Validate(), []FieldError{
			{"spec.credentialsSecretRef.name", "required"},
		}},
		{"a Binding", binding.Validate(), []FieldError{
			{"spec.chat.channel", "required"},
			{"spec.chat.triggers[1].match.text", "invalid regular expression: error parsing regexp: missing closing ): `a: (`"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fieldErrors(t, tc.err); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("problems = %+v;\nwant %+v", got, tc.want)
			}
		})
	}
	t.Run("a field name that holds a colon", func(t *testing.T) {
		const path = "spec.chat.triggers[0].match.a: b"
		var found bool
		for _, fe := range fieldErrors(t, webhook.Validate()) {
			if fe.Path == path {
				found = true
				if want := `invalid field name "a: b": a lower-case letter, then letters and digits`; fe.Message != want {
					t.Errorf("message = %q, want %q", fe.Message, want)
				}
			}
		}
		if !found {
			t.Errorf("no problem at %q", path)
		}
	})
}

// A duration's text past its cap is a *FieldError at the duration's path.
func TestDurationTextProblemsAreFieldErrors(t *testing.T) {
	got := DurationTextProblems(durationDoc(t, "spec.session.threadTTL", strings.Repeat("0h", maxDurationTextLen)))
	if len(got) != 1 {
		t.Fatalf("DurationTextProblems = %v, want one problem", got)
	}
	var fe *FieldError
	if !errors.As(got[0], &fe) || fe.Path != "spec.session.threadTTL" || fe.Error() != got[0].Error() {
		t.Errorf("problem = %#v, want a *FieldError at spec.session.threadTTL", got[0])
	}
}
