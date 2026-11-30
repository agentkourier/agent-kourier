package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// DigestPrefix starts every digest ParseDigest reads: the algorithm, SHA-256.
const DigestPrefix = "sha256:"

// errDigestShape is ParseDigest's refusal. It names the shape, never the value.
var errDigestShape = errors.New("a token digest is sha256: followed by 64 lower-case hexadecimal digits")

// Digest is the SHA-256 of a token.
type Digest [sha256.Size]byte

// ParseDigest reads a token's digest written as "sha256:" and 64 lower-case hexadecimal digits, with nothing around it.
// Its error never holds the value.
func ParseDigest(s string) (Digest, error) {
	var d Digest
	hexPart, ok := strings.CutPrefix(s, DigestPrefix)
	if !ok || len(hexPart) != hex.EncodedLen(sha256.Size) || strings.ToLower(hexPart) != hexPart {
		return d, errDigestShape
	}
	if _, err := hex.Decode(d[:], []byte(hexPart)); err != nil {
		return d, errDigestShape
	}
	return d, nil
}

// Digests is a set of token digests that a request's token is compared with. It does not change once made: a caller
// that needs another set makes one.
type Digests struct {
	digests []Digest
}

// NewDigests is the set of ds, which it copies.
func NewDigests(ds ...Digest) Digests {
	return Digests{digests: slices.Clone(ds)}
}

// Len is how many digests the set holds.
func (d Digests) Len() int { return len(d.digests) }

// Accepts reports whether token's digest is one of the set. It compares in constant time, as Tokens.Accepts does.
func (d Digests) Accepts(token string) bool {
	return matches(d.digests, sha256.Sum256([]byte(token)))
}

// DigestVerifier accepts a request that carries, in Header, a token whose digest is one of Set, as Caller.
type DigestVerifier struct {
	// Header carries the token, in canonical form, as for TokenVerifier.
	Header string
	// Set are the accepted tokens' digests. An empty set accepts nothing.
	Set Digests
	// Caller is the user name an accepted request runs as, which the store records as the owner of its tasks. Empty,
	// every request is refused.
	Caller string
}

// Verify implements Verifier.
func (v DigestVerifier) Verify(r *http.Request) (string, error) {
	token, err := credential(r, v.Header)
	if err != nil {
		return "", err
	}
	if !v.Set.Accepts(token) || v.Caller == "" {
		return "", ErrInvalid
	}
	return v.Caller, nil
}
