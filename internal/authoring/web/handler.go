// Package web serves the local authoring page of agent-kourier ui: the page's files, embedded, and the page's API over an
// authoring.Session, behind the guards that keep both to the page the command opened (guard.go). It holds no logic about Bindings:
// every answer is the session's, written as JSON.
//
// The API is private to the page in the same binary, and has no version:
//
//	GET  /api/state?open=<object>&event=<name>   the session's State
//	POST /api/change {revision, open, event, change}   the State after the change; 409 with the current State for an old revision
//	POST /api/event  {kind, body, headers}   the person's own event, for the run: {"name": "own"}
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	kjson "sigs.k8s.io/json"

	"github.com/agentkourier/agent-kourier/internal/authoring"
)

// Session is what the handler needs of an *authoring.Session.
type Session interface {
	Apply(ctx context.Context, revision int64, c authoring.Change) (int64, error)
	SetEvent(e authoring.Event) error
	State(ctx context.Context, open, event string) (*authoring.State, error)
}

// Options are what the handler is told of the server it runs in.
type Options struct {
	// Port is the port of 127.0.0.1 the server listens on: a request's Host must name it.
	Port int
	// Token is the run's token (NewToken), which each request to the API must carry in TokenHeader.
	Token string
	// Log is where a check that fails for a reason of its own is reported; nil reports nowhere.
	Log *slog.Logger
}

// Handler is the page's server: its files at "/", and its API under "/api/".
type Handler struct {
	session Session
	guard   guard
	assets  map[string]asset
	log     *slog.Logger
}

// New returns the handler of session. A port or token that New cannot guard with is an error, as is a file of the page it cannot serve.
func New(session Session, o Options) (*Handler, error) {
	g, err := newGuard(o.Port, o.Token)
	if err != nil {
		return nil, err
	}
	assets, err := loadAssets(assetFiles)
	if err != nil {
		return nil, err
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Handler{session: session, guard: g, assets: assets, log: log}, nil
}

// ServeHTTP serves r after the guards, in this order: the headers of every response are set; a Host that is not the server's own is
// refused with 403, and so is an Origin that is not the page's own; then, under "/api/", a request without the token is refused with
// 403, a path that is no call with 404, a method the call does not take with 405, and a body that is not JSON with 415 or is past
// MaxRequestBytes with 413. Elsewhere a file of the page is served to GET and HEAD.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	switch {
	case !h.guard.host(r.Host), !h.guard.origin(r.Header.Values("Origin"), r.Host):
		refuse(w, http.StatusForbidden, textForbidden)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		h.api(w, r)
	default:
		h.asset(w, r)
	}
}

// asset serves the file of the page at r's path.
func (h *Handler) asset(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assets[r.URL.Path]
	switch {
	case !ok:
		refuse(w, http.StatusNotFound, textNotFound)
		return
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		w.Header().Set("Allow", "GET, HEAD")
		refuse(w, http.StatusMethodNotAllowed, textMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", a.contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(a.data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(a.data)
	}
}

// route is a call of the API: the one method it takes, and what serves it.
type route struct {
	method string
	serve  func(*Handler, http.ResponseWriter, *http.Request)
}

// routeOf returns the call of the API at path.
func routeOf(path string) (route, bool) {
	switch path {
	case "/api/state":
		return route{http.MethodGet, (*Handler).state}, true
	case "/api/change":
		return route{http.MethodPost, (*Handler).change}, true
	case "/api/event":
		return route{http.MethodPost, (*Handler).event}, true
	}
	return route{}, false
}

// api serves a call of the page's API, after its guards.
func (h *Handler) api(w http.ResponseWriter, r *http.Request) {
	if !h.guard.tokenOK(r) {
		refuse(w, http.StatusForbidden, textForbidden)
		return
	}
	rt, ok := routeOf(r.URL.Path)
	switch {
	case !ok:
		refuse(w, http.StatusNotFound, textNotFound)
		return
	case r.Method != rt.method:
		w.Header().Set("Allow", rt.method)
		refuse(w, http.StatusMethodNotAllowed, textMethodNotAllowed)
		return
	}
	if rt.method == http.MethodPost {
		ct := r.Header.Values("Content-Type")
		switch {
		case len(ct) != 1 || !isJSON(ct[0]):
			refuse(w, http.StatusUnsupportedMediaType, textNotJSON)
			return
		case r.ContentLength > MaxRequestBytes:
			refuse(w, http.StatusRequestEntityTooLarge, textTooLarge)
			return
		case r.URL.RawQuery != "":
			refuse(w, http.StatusBadRequest, textBadRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBytes)
	}
	rt.serve(h, w, r)
}

// decode reads r's body, a JSON object, into v strictly: field names as v's tags write them, no field v does not have and none twice,
// and nothing after the object. It writes the refusal and returns false when the body is not that: 413 past MaxRequestBytes, else
// 400, with a fixed text that names nothing of the body.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	data, err := io.ReadAll(r.Body)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		refuse(w, http.StatusRequestEntityTooLarge, textTooLarge)
		return false
	case err != nil:
		refuse(w, http.StatusBadRequest, textBadRequest)
		return false
	}
	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		refuse(w, http.StatusBadRequest, textBadRequest)
		return false
	}
	if strict, err := kjson.UnmarshalStrict(data, v); err != nil || len(strict) > 0 {
		refuse(w, http.StatusBadRequest, textBadRequest)
		return false
	}
	return true
}

// state serves GET /api/state: the State of the session with the object open and the event chosen that the query names, each at most
// once and nothing else.
func (h *Handler) state(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k, v := range q {
		if k != "open" && k != "event" || len(v) != 1 {
			refuse(w, http.StatusBadRequest, textBadRequest)
			return
		}
	}
	st, err := h.session.State(r.Context(), q.Get("open"), q.Get("event"))
	h.writeState(w, r, http.StatusOK, st, err)
}

// changeRequest is the body of POST /api/change: the change, the revision of the set it was made against, and the object open and
// the event chosen for the State that answers it.
type changeRequest struct {
	Revision int64            `json:"revision"`
	Open     string           `json:"open"`
	Event    string           `json:"event"`
	Change   authoring.Change `json:"change"`
}

// change serves POST /api/change. An old revision is answered 409 with the current State, which the page draws in place of its own,
// and a change the session does not take 422 with its reason (refusal). Otherwise the answer is the State after the change.
func (h *Handler) change(w http.ResponseWriter, r *http.Request) {
	var req changeRequest
	if !decode(w, r, &req) {
		return
	}
	status := http.StatusOK
	_, err := h.session.Apply(r.Context(), req.Revision, req.Change)
	switch {
	case errors.Is(err, authoring.ErrStale):
		status = http.StatusConflict
	case errors.Is(err, authoring.ErrRefused):
		writeJSON(w, http.StatusUnprocessableEntity, refusal{Error: err.Error()})
		return
	case err != nil:
		h.fail(w, r, err)
		return
	}
	st, err := h.session.State(r.Context(), req.Open, req.Event)
	h.writeState(w, r, status, st, err)
}

// refusal is the body of a 422: why the session did not take a change or an event. The session's reason is its own text, safe to show.
type refusal struct {
	Error string `json:"error"`
}

// eventAnswer is the body of the answer to POST /api/event: the name of the event among the events of a State.
type eventAnswer struct {
	Name string `json:"name"`
}

// event serves POST /api/event: the body is the person's own event, which the session keeps for the run. An event the session does
// not take is answered 422 with its reason.
func (h *Handler) event(w http.ResponseWriter, r *http.Request) {
	var e authoring.Event
	if !decode(w, r, &e) {
		return
	}
	if err := h.session.SetEvent(e); errors.Is(err, authoring.ErrRefused) {
		writeJSON(w, http.StatusUnprocessableEntity, refusal{Error: err.Error()})
		return
	} else if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, eventAnswer{Name: authoring.OwnEvent})
}

// writeState writes the answer of a check that gave st or err, with status when it gave st. A check that a newer one replaced
// (authoring.ErrSuperseded) is answered 204, with no content: the page drops it, since the newer check's answer is the one to draw.
// A request the page gave up is answered nothing.
func (h *Handler) writeState(w http.ResponseWriter, r *http.Request, status int, st *authoring.State, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, st)
	case errors.Is(err, authoring.ErrSuperseded):
		w.WriteHeader(http.StatusNoContent)
	default:
		h.fail(w, r, err)
	}
}

// fail answers a call that failed for a reason that is not the request's: 500 with a fixed text, and the error to the log, unless
// the page gave the request up, which is answered nothing.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	h.log.Error("agent-kourier ui: a call of the page failed", "path", r.URL.Path, "error", err.Error())
	refuse(w, http.StatusInternalServerError, textFailed)
}

// writeJSON writes v as JSON with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		refuse(w, http.StatusInternalServerError, textFailed)
		return
	}
	data = append(data, '\n')
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
