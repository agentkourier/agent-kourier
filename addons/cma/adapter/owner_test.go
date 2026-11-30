package adapter

import (
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/kit/auth"
)

// A ClaudeManagedAgent's owner names its namespace, name and uid, so that an object made again under its name is
// another owner; its metrics label names the namespace and name alone.
func TestAManagedOwnerNamesTheObjectsUID(t *testing.T) {
	owner := ManagedOwner("team-a", "one", "0f8fad5b-d9cb-469f-a165-70867728950e")
	if want := "claudemanagedagent:team-a/one/0f8fad5b-d9cb-469f-a165-70867728950e"; owner != want {
		t.Fatalf("ManagedOwner = %q, want %q", owner, want)
	}
	if other := ManagedOwner("team-a", "one", "another-uid"); other == owner {
		t.Fatal("two uids under one name are one owner")
	}
	for _, tc := range []struct{ owner, label string }{
		{owner, "team-a/one"},
		{auth.Caller, "legacy"},
		{"claudemanagedagent:team-a/one", "team-a/one"}, // no uid: as written before the uid was in the owner
		{"someone-else", "someone-else"},
	} {
		if got := agentLabel(tc.owner); got != tc.label {
			t.Errorf("agentLabel(%q) = %q, want %q", tc.owner, got, tc.label)
		}
	}
}

// maxMetadataValue is the most characters of a session's metadata value, as the Managed Agents API documents it (the
// SDK's BetaSessionNewParams.Metadata: "values up to 512 chars").
const maxMetadataValue = 512

// The longest owner Kubernetes allows (a namespace of 63 characters, a name of 253 and a uid of 36) fits a session's
// metadata value, which the Managed Agents API bounds.
func TestTheLongestOwnerFitsASessionsMetadata(t *testing.T) {
	owner := ManagedOwner(strings.Repeat("n", 63), strings.Repeat("a", 253), strings.Repeat("u", 36))
	if len(owner) > maxMetadataValue {
		t.Fatalf("the longest owner has %d characters, past the %d of a metadata value", len(owner), maxMetadataValue)
	}
}
