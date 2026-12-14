package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"mime"
	"net/http"
	"strconv"
)

// The bounds of the guards.
const (
	// MaxRequestBytes is the most a request body may hold: the 16 MiB of config files a set may hold (tryout.MaxConfigBytes), and
	// room for the JSON around them. A longer body is refused with 413.
	MaxRequestBytes = 17 << 20
	// TokenBytes is how many random bytes the token of a run has. It is written as twice as many hexadecimal digits.
	TokenBytes = 32
)

// TokenHeader is the header that carries the token on each request to the page's API. The token is taken from nowhere else: not
// from the query, and not from a cookie, which a browser would send on its own.
const TokenHeader = "X-Kourier-Token" //nolint:gosec // the header's name; the token is made per run (NewToken)

// The headers of every response, the assets', the API's and each refusal's. The policy lets the page load scripts, styles, fonts and
// images, and connect, to its own origin only, with no inline script or style, and lets no page frame it.
const (
	contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; " +
		"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	contentTypeOptions = "nosniff"
	referrerPolicy     = "no-referrer"
	cacheControl       = "no-store"
)

// setSecurityHeaders sets the headers of every response on h.
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", contentTypeOptions)
	h.Set("Referrer-Policy", referrerPolicy)
	h.Set("Cache-Control", cacheControl)
}

// NewToken returns the token of a run: TokenBytes from crypto/rand, in lowercase hexadecimal.
func NewToken() (string, error) {
	b := make([]byte, TokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("make the token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// The refusals of the guards and of the routes. Each is a status and a fixed text: nothing of the request is written back.
const (
	textForbidden        = "forbidden\n"
	textNotFound         = "not found\n"
	textMethodNotAllowed = "method not allowed\n"
	textTooLarge         = "the request body is too large\n"
	textNotJSON          = "the request body must be JSON, with Content-Type: application/json\n"
	textBadRequest       = "the request is not one this call takes\n"
	textFailed           = "the check failed\n"
)

// refuse writes a refusal: status and its fixed text.
func refuse(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
}

// guard holds what a request must carry to be served: a Host of the server's own, an Origin, when there is one, of the page's own, and,
// for the page's API, the token.
type guard struct {
	// hosts are the Host values of the server's own: 127.0.0.1 and localhost, with its port.
	hosts [2]string
	token []byte
}

// newGuard returns the guard of a server on port of 127.0.0.1 whose token is token.
func newGuard(port int, token string) (guard, error) {
	if port < 1 || port > 65535 {
		return guard{}, fmt.Errorf("the port %d is not one a server listens on", port)
	}
	if b, err := hex.DecodeString(token); err != nil || len(b) != TokenBytes {
		return guard{}, fmt.Errorf("the token is not %d bytes in hexadecimal", TokenBytes)
	}
	p := strconv.Itoa(port)
	return guard{hosts: [2]string{"127.0.0.1:" + p, "localhost:" + p}, token: []byte(token)}, nil
}

// host says whether host, a request's Host, is the server's own, exactly: a name that was pointed at 127.0.0.1 (DNS rebinding), another
// port, a name in capitals or with a trailing dot, and an IPv6 address are not.
func (g guard) host(host string) bool {
	return host == g.hosts[0] || host == g.hosts[1]
}

// origin says whether the Origin headers of a request whose Host is host are the page's own: none, or one that is the origin of host.
// A browser sends one on a request of a script, and on a form's, from another origin, and "null" from a file or a sandbox.
func (g guard) origin(origins []string, host string) bool {
	return len(origins) == 0 || len(origins) == 1 && origins[0] == "http://"+host
}

// tokenOK says whether the request carries the token in TokenHeader, once, compared in constant time.
func (g guard) tokenOK(r *http.Request) bool {
	got := r.Header.Values(TokenHeader)
	return len(got) == 1 && subtle.ConstantTimeCompare([]byte(got[0]), g.token) == 1
}

// isJSON says whether contentType, a request's Content-Type, is application/json, with or without parameters.
func isJSON(contentType string) bool {
	media, _, err := mime.ParseMediaType(contentType)
	return err == nil && media == "application/json"
}
