package v1alpha1

import (
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Digests of obviously fake tokens, for the tests only.
const (
	digestA = "sha256:de7b3ff4fe2c0d2f03e9077723f14a24911c1e6a4a849da8c49ac54699ab8d25"
	digestB = "sha256:1f890ac296a3cd5942a236fe5ed5beeb76bdd7861661a01f6d37f57c702973b3"
	digestC = "sha256:b521a26b073d788ee231b7425913c3a540d94c8f71642b923fe98e40d82c7f19"
	digestD = "sha256:fc7d9958b91d05932ab9543a564ddf83209fe79f020816a04d75b5f2031623f1"
	digestE = "sha256:3984d616795bb2b164931c8bc4d34cd0c674068651a21fd73d4b933d528404df"
)

// valid returns an agent that Validate accepts, with every optional field set.
func valid() *ClaudeManagedAgent {
	return &ClaudeManagedAgent{
		TypeMeta:   metav1.TypeMeta{APIVersion: APIVersion, Kind: Kind},
		ObjectMeta: metav1.ObjectMeta{Name: "pr-reviewer", Namespace: "team-a"},
		Spec: ClaudeManagedAgentSpec{
			AgentID:            "agent_011CZkYpogX7uDKUyvBTophP",
			EnvironmentID:      "env_011CZkZ9X2dpNyB7HsEFoRfW",
			VaultIDs:           []string{"vlt_011CZkZDLs7fYzm1hXNPeRjv"},
			CallerTokenDigests: []string{digestA},
		},
	}
}

// vaults returns n distinct vault IDs.
func vaults(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("vlt_%d", i)
	}
	return out
}

// validateCase is a change to valid() and the paths of the problems Validate reports of the result, in order; none for
// a valid agent.
type validateCase struct {
	name   string
	mutate func(*ClaudeManagedAgent)
	want   []string
}

// validateCases are TestValidate's table, which TestAPIServerAgreesWithValidate also sends to a real API server.
var validateCases = []validateCase{
	{"valid", func(*ClaudeManagedAgent) {}, nil},
	{"no vaults", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = nil }, nil},
	{"16 vaults", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = vaults(maxVaultIDs) }, nil},
	{"4 digests", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA, digestB, digestC, digestD} }, nil},
	{"IDs at the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID = "agent_" + strings.Repeat("a", MaxIDLength-len("agent_"))
		a.Spec.EnvironmentID = "env_" + strings.Repeat("a", MaxIDLength-len("env_"))
		a.Spec.VaultIDs = []string{"vlt_" + strings.Repeat("a", MaxIDLength-len("vlt_"))}
	}, nil},
	{"short IDs, as the SDK's fixtures write them", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID, a.Spec.EnvironmentID, a.Spec.VaultIDs = "agent_1", "env_1", []string{"vlt_1"}
	}, nil},

	{"agentId missing", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "" }, []string{"spec.agentId"}},
	{"agentId with another kind's prefix", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "env_011CZkZ9X2dpNyB7HsEFoRfW" }, []string{"spec.agentId"}},
	{"agentId with only its prefix", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "agent_" }, []string{"spec.agentId"}},
	{"agentId with a dash", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "agent_01-2" }, []string{"spec.agentId"}},
	{"agentId with a trailing newline", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "agent_012\n" }, []string{"spec.agentId"}},
	{"agentId past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID = "agent_" + strings.Repeat("a", MaxIDLength-len("agent_")+1)
	}, []string{"spec.agentId"}},
	{"environmentId missing", func(a *ClaudeManagedAgent) { a.Spec.EnvironmentID = "" }, []string{"spec.environmentId"}},
	{"environmentId ill-shaped", func(a *ClaudeManagedAgent) { a.Spec.EnvironmentID = "environment_1" }, []string{"spec.environmentId"}},
	{"environmentId past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID = "env_" + strings.Repeat("a", MaxIDLength-len("env_")+1)
	}, []string{"spec.environmentId"}},

	{"17 vaults", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = vaults(maxVaultIDs + 1) }, []string{"spec.vaultIds"}},
	{"17 bad vaults are one problem", func(a *ClaudeManagedAgent) {
		a.Spec.VaultIDs = make([]string, maxVaultIDs+1)
	}, []string{"spec.vaultIds"}},
	{"a vault with another kind's prefix", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = []string{"vlt_1", "agent_1"} }, []string{"spec.vaultIds[1]"}},
	{"an empty vault", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = []string{""} }, []string{"spec.vaultIds[0]"}},
	{"a vault past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.VaultIDs = []string{"vlt_" + strings.Repeat("a", MaxIDLength-len("vlt_")+1)}
	}, []string{"spec.vaultIds[0]"}},
	{"a repeated vault", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = []string{"vlt_1", "vlt_2", "vlt_1"} }, []string{"spec.vaultIds[2]"}},

	{"no digests", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = nil }, []string{"spec.callerTokenDigests"}},
	{"an empty digest list", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{} }, []string{"spec.callerTokenDigests"}},
	{"5 digests", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{digestA, digestB, digestC, digestD, digestE}
	}, []string{"spec.callerTokenDigests"}},
	{"a digest in upper case", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{"sha256:" + strings.ToUpper(strings.TrimPrefix(digestA, "sha256:"))}
	}, []string{"spec.callerTokenDigests[0]"}},
	{"a digest one digit short", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA[:len(digestA)-1]} }, []string{"spec.callerTokenDigests[0]"}},
	{"a digest one digit long", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA + "0"} }, []string{"spec.callerTokenDigests[0]"}},
	{"a digest without its algorithm", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{strings.TrimPrefix(digestA, "sha256:")}
	}, []string{"spec.callerTokenDigests[0]"}},
	{"a digest of another algorithm", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{"sha512:" + strings.TrimPrefix(digestA, "sha256:")}
	}, []string{"spec.callerTokenDigests[0]"}},
	{"a token where its digest goes", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{"test-token-team-a"} }, []string{"spec.callerTokenDigests[0]"}},
	{"a repeated digest", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA, digestB, digestA} }, []string{"spec.callerTokenDigests[2]"}},

	{"no name", func(a *ClaudeManagedAgent) { a.Name = "" }, []string{"metadata.name"}},
	{"a name that is not a DNS subdomain", func(a *ClaudeManagedAgent) { a.Name = "PR_Reviewer" }, []string{"metadata.name"}},
	{"no namespace", func(a *ClaudeManagedAgent) { a.Namespace = "" }, []string{"metadata.namespace"}},
	{"a namespace that is not a DNS label", func(a *ClaudeManagedAgent) { a.Namespace = "team.a" }, []string{"metadata.namespace"}},

	{"every problem at once", func(a *ClaudeManagedAgent) {
		a.Spec = ClaudeManagedAgentSpec{VaultIDs: []string{"x", "x"}}
	}, []string{"spec.agentId", "spec.environmentId", "spec.vaultIds[0]", "spec.vaultIds[1]", "spec.callerTokenDigests"}},
}

func TestValidate(t *testing.T) {
	for _, tc := range validateCases {
		t.Run(tc.name, func(t *testing.T) {
			a := valid()
			tc.mutate(a)
			a.Default()
			got := problemPaths(a.Validate())
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Errorf("Validate problems at %q, want %q\nerror: %v", got, tc.want, a.Validate())
			}
		})
	}
}

// problemPaths returns the field path of each problem in err, in order.
func problemPaths(err error) []string {
	if err == nil {
		return nil
	}
	var paths []string
	for line := range strings.SplitSeq(err.Error(), "\n") {
		path, _, _ := strings.Cut(line, ": ")
		paths = append(paths, path)
	}
	return paths
}

// TestValidateNeverQuotesAValue holds the problems to fixed text: the add-on writes them to the status, which more
// people read than the object's writers, and a value there could be another team's ID or a token pasted by mistake.
func TestValidateNeverQuotesAValue(t *testing.T) {
	const marker = "Zq7Xv"
	a := valid()
	a.Name, a.Namespace = "bad_"+marker, "bad_"+marker
	a.Spec = ClaudeManagedAgentSpec{
		AgentID:            "agent-" + marker,
		EnvironmentID:      "env-" + marker,
		VaultIDs:           []string{"vlt-" + marker, "vlt-" + marker},
		CallerTokenDigests: []string{"test-token-" + marker, "test-token-" + marker},
	}
	a.Default()
	err := a.Validate()
	if err == nil {
		t.Fatal("Validate accepted an agent with every field bad")
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("a problem quotes a value of the object:\n%v", err)
	}
}

func TestDefaultChangesNothing(t *testing.T) {
	a, b := valid(), valid()
	b.Spec.VaultIDs, b.Spec.CallerTokenDigests = nil, nil
	a.Default()
	if fmt.Sprint(a) != fmt.Sprint(valid()) {
		t.Errorf("Default changed a full agent: %+v", a)
	}
	b.Default()
	if b.Spec.VaultIDs != nil || b.Spec.CallerTokenDigests != nil {
		t.Errorf("Default filled lists left empty: %+v", b.Spec)
	}
}
