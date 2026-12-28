package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ax "github.com/google/ax/pkg/apis/v1alpha1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

type workspaceAX struct {
	ax.AXClient
}

func (workspaceAX) GetWorkspace(_ context.Context, req *ax.GetWorkspaceRequest, _ ...grpc.CallOption) (*ax.Workspace, error) {
	if req.Name == "missing" {
		return nil, status.Error(codes.NotFound, "fixture workspace absent")
	}
	return &ax.Workspace{Spec: &ax.WorkspaceSpec{Profile: &ax.Profile{
		Image: "registry.test/" + req.Name + "@sha256:" + strings.Repeat("a", 64),
	}}}, nil
}

func TestTaskTemplateValidatesTheRunnerAndResolvesProfiles(t *testing.T) {
	const template = `apiVersion: ax.io/v1alpha1
kind: Task
spec:
  gateway: {name: results}
  commands: [/usr/local/bin/agent-kourier-ax-result, --, agent-command]
  workspace: {name: test-workspace}
`
	for _, test := range []struct {
		name string
		body string
		want string
	}{
		{"workspace digest", template, ""},
		{"mutable tag", template + "  profile: {image: 'registry.test/agent:latest'}\n", "digest-pinned"},
		{"reserved environment", template + "  env: [{name: AGENT_KOURIER_AX_RESULT_ID, value: bogus}]\n", "reserved"},
		{"debug", template + "  debug: true\n", "debug disabled"},
		{"retry", template + "  retry: {}\n", "one AX v1alpha1 Task"},
		{"wrapper", strings.Replace(template, "agent-kourier-ax-result", "other", 1), "must begin"},
		{"relative wrapper", strings.Replace(template, "/usr/local/bin/", "", 1), "absolute path"},
		{"relative workspace path", strings.Replace(template, "name: test-workspace}", "name: test-workspace, path: relative}", 1), "invalid AX Workspace binding"},
		{"unresolved workspace", strings.Replace(template, "test-workspace", "missing", 1), "resolve AX Workspace profile"},
		{"wrong atespace", strings.Replace(template, "spec:", "metadata: {atespace: other}\nspec:", 1), "differs"},
		{"multiple documents", template + "---\n" + template, "one AX v1alpha1 Task"},
		{"oversized template", template + strings.Repeat(" ", 128<<10), "exceeds the size limit"},
		{"ate template", template + "  profile: {ateTemplate: {name: legacy}}\n", "digest-pinned"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := config{template: filepath.Join(t.TempDir(), "task.yaml"), atespace: "default",
				identity: "test", promptKey: "prompt", url: "https://callback.test/ax/results/v1"}
			if err := os.WriteFile(cfg.template, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			task, err := readTemplate(t.Context(), cfg, workspaceAX{})
			if test.want != "" {
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v, want %q", err, test.want)
				}
				return
			}
			if err != nil || !strings.HasPrefix(task.GetSpec().GetProfile().GetImage(), "registry.test/test-workspace@sha256:") {
				t.Fatalf("resolved profile = %v, error = %v", task.GetSpec().GetProfile(), err)
			}
		})
	}
}

// The stored hash is the fingerprint that the launcher built on AX v0.4.0-rc.2
// gives this spec, computed with that release's Go module.
func TestSameSpecKnowsTheFingerprintsOfAXReleaseCandidate2(t *testing.T) {
	const stored = "e99c545e5c634220ee6c95be55a9c5202227ca8109531254c74df7a7c3778630"
	config, err := structpb.NewStruct(map[string]any{"prompt": "hello", "model": "small"})
	if err != nil {
		t.Fatal(err)
	}
	spec := &ax.TaskSpec{
		Profile: &ax.Profile{Image: "registry.test/agent@sha256:abc", Resources: &ax.ResourcesSpec{
			Limits: &ax.ResourceList{Cpu: "1", Memory: "1Gi"}}},
		Commands: []string{"/wrapper", "--", "agent"}, Env: []*ax.EnvVar{{Name: "A", Value: "b"}},
		Workspace: &ax.WorkspaceRef{Name: "ws", Path: "/work"}, Config: config, Goal: &ax.Goal{Text: "hello"},
		Gateway: &ax.GatewayRef{Name: "results"}, SessionId: "session",
	}
	if fingerprint(spec) == stored {
		t.Fatal("AX encodes a Task spec as v0.4.0-rc.2 did: rc2Fingerprint is not needed")
	}
	if !sameSpec(spec, stored) || !sameSpec(spec, fingerprint(spec)) {
		t.Fatal("a stored fingerprint of this spec was not recognized")
	}
	spec.SessionId = "another"
	if sameSpec(spec, stored) {
		t.Fatal("a different spec was taken for the stored one")
	}
}
