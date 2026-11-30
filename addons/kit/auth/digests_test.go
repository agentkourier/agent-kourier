package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// digestOf is token's digest as a resource lists it.
func digestOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return DigestPrefix + hex.EncodeToString(sum[:])
}

func mustDigests(t *testing.T, tokens ...string) Digests {
	t.Helper()
	var ds []Digest
	for _, token := range tokens {
		d, err := ParseDigest(digestOf(token))
		if err != nil {
			t.Fatal(err)
		}
		ds = append(ds, d)
	}
	return NewDigests(ds...)
}

func TestParseDigest(t *testing.T) {
	good := digestOf(tokenA)
	hexPart := strings.TrimPrefix(good, DigestPrefix)
	d, err := ParseDigest(good)
	if err != nil {
		t.Fatalf("ParseDigest(%q) = %v", good, err)
	}
	if want := sha256.Sum256([]byte(tokenA)); d != Digest(want) {
		t.Fatalf("ParseDigest = %x, want %x", d, want)
	}
	for name, value := range map[string]string{
		"empty":                 "",
		"no prefix":             hexPart,
		"another algorithm":     "sha512:" + hexPart,
		"the prefix in capital": "SHA256:" + hexPart,
		"no separator":          "sha256" + hexPart,
		"upper-case hex":        DigestPrefix + strings.ToUpper(hexPart),
		"one digit short":       good[:len(good)-1],
		"one digit long":        good + "0",
		"not hex":               DigestPrefix + strings.Repeat("g", 2*sha256.Size),
		"spaces around":         " " + good + " ",
		"a trailing newline":    good + "\n",
		"the prefix alone":      DigestPrefix,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseDigest(value)
			if err == nil {
				t.Fatalf("ParseDigest(%q) accepted it", value)
			}
			if hexPart != "" && strings.Contains(err.Error(), hexPart[:16]) {
				t.Fatalf("the refusal %q echoes the value", err)
			}
		})
	}
}

func TestDigestsAccepts(t *testing.T) {
	set := mustDigests(t, tokenA, tokenB)
	for token, want := range map[string]bool{tokenA: true, tokenB: true, "fake-token": false, "": false, tokenA + " ": false} {
		if got := set.Accepts(token); got != want {
			t.Errorf("Accepts(%q) = %v, want %v", token, got, want)
		}
	}
	if (Digests{}).Accepts(tokenA) || NewDigests().Accepts("") {
		t.Fatal("an empty set accepted a token")
	}
}

// NewDigests copies what it is given: changing the caller's slice later changes no set.
func TestDigestsAreImmutable(t *testing.T) {
	d, err := ParseDigest(digestOf(tokenA))
	if err != nil {
		t.Fatal(err)
	}
	given := []Digest{d}
	set := NewDigests(given...)
	given[0] = Digest{}
	if !set.Accepts(tokenA) {
		t.Fatal("the set changed with the slice it was made from")
	}
}

func TestDigestCheck(t *testing.T) {
	const caller = "claudemanagedagent:team-a/triage"
	for _, tc := range []struct {
		name      string
		header    string
		set       map[string]string
		status    int
		challenge string
		reason    Reason
	}{
		{"bearer", "Authorization", map[string]string{"Authorization": "Bearer " + tokenA}, http.StatusOK, "", ""},
		{"second digest", "Authorization", map[string]string{"Authorization": "Bearer " + tokenB}, http.StatusOK, "", ""},
		{"scheme in any case", "Authorization", map[string]string{"Authorization": "bearer " + tokenA}, http.StatusOK, "", ""},
		{"missing", "Authorization", nil, http.StatusUnauthorized, "Bearer", "missing"},
		{"wrong token", "Authorization", map[string]string{"Authorization": "Bearer fake-token-wrong"}, http.StatusUnauthorized, "Bearer", "invalid"},
		{"no scheme", "Authorization", map[string]string{"Authorization": tokenA}, http.StatusUnauthorized, "Bearer", "invalid"},
		{"basic", "Authorization", map[string]string{"Authorization": "Basic " + tokenA}, http.StatusUnauthorized, "Bearer", "invalid"},
		{"the digest itself", "Authorization", map[string]string{"Authorization": "Bearer " + digestOf(tokenA)}, http.StatusUnauthorized, "Bearer", "invalid"},
		{"named header", "X-Kourier-Token", map[string]string{"X-Kourier-Token": tokenA}, http.StatusOK, "", ""},
		{"named header carries the whole value", "X-Kourier-Token", map[string]string{"X-Kourier-Token": "Bearer " + tokenA}, http.StatusUnauthorized, "", "invalid"},
		{"named header ignores Authorization", "X-Kourier-Token", map[string]string{"Authorization": "Bearer " + tokenA}, http.StatusUnauthorized, "", "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := &Check{Verifier: DigestVerifier{Header: tc.header, Set: mustDigests(t, tokenA, tokenB), Caller: caller},
				Bearer: tc.header == "Authorization"}
			status, challenge, user, reason := serve(t, check, tc.set)
			if status != tc.status {
				t.Fatalf("status = %d, want %d", status, tc.status)
			}
			if reason != tc.reason {
				t.Errorf("Refused was told %q, want %q", reason, tc.reason)
			}
			if challenge != tc.challenge {
				t.Errorf("WWW-Authenticate = %q, want %q", challenge, tc.challenge)
			}
			if status == http.StatusOK && (user == nil || !user.Authenticated || user.Name != caller) {
				t.Errorf("call context user = %+v, want the authenticated %s", user, caller)
			}
		})
	}
}

// A DigestVerifier with no caller, or no digests, accepts nothing: there would be no owner, or no credential to match.
func TestDigestVerifierFailsClosed(t *testing.T) {
	set := map[string]string{"Authorization": "Bearer " + tokenA}
	for name, v := range map[string]DigestVerifier{
		"no caller":  {Header: "Authorization", Set: mustDigests(t, tokenA)},
		"no digests": {Header: "Authorization", Caller: "claudemanagedagent:team-a/triage"},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/a2a", nil)
			req.Header.Set("Authorization", "Bearer "+tokenA)
			if caller, err := v.Verify(req); caller != "" || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Verify = %q, %v; want no caller and ErrInvalid", caller, err)
			}
			if status, _, _, reason := serve(t, &Check{Verifier: v, Bearer: true}, set); status != http.StatusUnauthorized || reason != ReasonInvalid {
				t.Fatalf("status %d reason %q, want 401 invalid", status, reason)
			}
		})
	}
}
