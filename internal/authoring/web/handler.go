// Package web serves the local authoring page of agent-kourier ui: the page's files, embedded, and the page's API over an
// authoring.Session, behind the guards that keep both to the page the command opened (guard.go). It holds no logic about Bindings:
// every answer is the session's, written as JSON.
//
// The API is private to the page in the same binary, and has no version:
//
//	GET  /api/state?open=<object>&event=<name>   the session's State
//	POST /api/change {revision, open, event, change}   the State after the change; 409 with the current State for an old revision,
//	                 or with {revision, start, superseded: true} when its check was replaced
//	                 change is {replaceFile: {name, text}}, {useRecipe: name}, {emptySet: true}, {add: {...}},
//	                 {edit: {object, op, path, key, value, quoted}}, {keep: {object, description}}, {unkeep: {name}} or
//	                 {rekeep: {name}}
//	POST /api/event  {kind, body, headers}   the person's own event, for the run: {"name": "own"}
//	POST /api/agent-check {backend}   the agent check of an AgentBackend: {revision, binding, report}; only when the session offers it
//	POST /api/save/preview {revision}   what a save would write:
//	                 {directory, files: [{name, new, removed, conflict, diff, more, tooLarge, oldLines, newLines}], warnings}
//	POST /api/save   {revision}   {written: [names]}, those written or removed; 412 with {conflicts: [{name, reason}]} when files
//	                 changed on disk
//
// A preview or a save of an old revision is answered 409 with the current State, as a change is, and one the session refuses 422
// with its reason. A 409 whose check a newer one replaced, another tab's for one, carries in place of the State only where the set is,
// {revision, start, superseded: true}: nothing was applied, and the page asks for a State. Any other request whose check was replaced
// is answered 204 with no content: a check it asked for, or a change that was applied. A save that found files changed on disk since
// they were read is answered 412 Precondition Failed: the request's condition, the directory as the session read it, does not hold. It is not 409, which carries a State for the page to draw, nor 200,
// which the page takes for a save that was done; the page tells a conflict, a refusal and a failure (500) apart by the status alone.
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
	"unicode/utf16"
	"unicode/utf8"

	kjson "sigs.k8s.io/json"

	"github.com/agentkourier/agent-kourier/internal/authoring"
)

// Session is what the handler needs of an *authoring.Session.
type Session interface {
	Apply(ctx context.Context, revision int64, c authoring.Change) (int64, error)
	Current() (revision, start int64)
	SetEvent(e authoring.Event) error
	State(ctx context.Context, open, event string) (*authoring.State, error)
	AgentCheckOffered() bool
	CheckAgent(ctx context.Context, backend string) (*authoring.AgentCheck, error)
	Preview(ctx context.Context, revision int64) (*authoring.Preview, error)
	Save(ctx context.Context, revision int64) ([]string, error)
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
	// agentCheck says the session offers the agent check: without it, its call is no call.
	agentCheck bool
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
	h := &Handler{session: session, guard: g, assets: assets, log: log}
	h.agentCheck = session.AgentCheckOffered()
	return h, nil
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
	case agentCheckPath:
		return route{http.MethodPost, (*Handler).checkAgent}, true
	case "/api/save/preview":
		return route{http.MethodPost, (*Handler).preview}, true
	case "/api/save":
		return route{http.MethodPost, (*Handler).save}, true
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
	case ok && r.URL.Path == agentCheckPath && !h.agentCheck:
		refuse(w, http.StatusNotFound, textNotFound) // a path that is no call: the session does not offer the check
		return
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
	Revision int64      `json:"revision"`
	Open     string     `json:"open"`
	Event    string     `json:"event"`
	Change   changeBody `json:"change"`
}

// changeBody is the change of a changeRequest: one of the session's changes as JSON writes them, or an edit, an editRequest as JSON,
// which the handler turns into the session's (editOf).
type changeBody struct {
	authoring.Change
	Edit json.RawMessage `json:"edit,omitempty"`
}

// editRequest is an edit of a Binding's form, or of a webhook connection's fields' form, as the page sends it: the object's ID, the operation (ops), the path, the key, and the
// value as JSON, whose strings are written quoted when Quoted is set (editValue). A moveItem's value is the index the item moves to, a
// JSON number.
type editRequest struct {
	Object string          `json:"object"`
	Op     string          `json:"op"`
	Path   string          `json:"path"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	Quoted bool            `json:"quoted"`
}

// ops are the operations of an edit, by the name the page gives them.
var ops = map[string]authoring.Op{
	"set":         authoring.SetScalar,
	"addEntry":    authoring.AddEntry,
	"renameEntry": authoring.RenameEntry,
	"removeEntry": authoring.RemoveEntry,
	"appendItem":  authoring.AppendItem,
	"removeItem":  authoring.RemoveItem,
	"moveItem":    authoring.MoveItem,
}

// editOf returns the session's change of raw, an editRequest as JSON that the request's decoder took, or false when raw is not one:
// JSON that is not wellFormed, a field the request does not have or has twice, an operation that is not one of ops, or a value that
// editValue does not take.
func editOf(raw json.RawMessage) (*authoring.EditChange, bool) {
	var e editRequest
	if !wellFormed(raw) {
		return nil, false
	}
	if strict, err := kjson.UnmarshalStrict(raw, &e); err != nil || len(strict) > 0 {
		return nil, false
	}
	op, ok := ops[e.Op]
	if !ok {
		return nil, false
	}
	v, ok := editValue(e.Value, e.Quoted)
	if !ok {
		return nil, false
	}
	return &authoring.EditChange{Object: e.Object, Edit: authoring.Edit{Op: op, Path: e.Path, Key: e.Key, Value: v}}, true
}

// wellFormed says raw, JSON that the decoder took, holds no text that the decoder would read as U+FFFD without a word: it is UTF-8,
// and escapes no lone surrogate (a \ud800 to \udfff that is not the first and then the second of a pair). U+FFFD written as such,
// or escaped as \ufffd, is well formed: a file may hold it.
func wellFormed(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	// A backslash is only ever inside a string, where the decoder took each escape; a \u is followed by four hex digits.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		r := escaped(raw[i+1 : i+5])
		i += 4
		switch {
		case utf16.IsSurrogate(r) && r >= 0xdc00: // a second half with no first
			return false
		case utf16.IsSurrogate(r):
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			if second := escaped(raw[i+3 : i+7]); !utf16.IsSurrogate(second) || second < 0xdc00 {
				return false
			}
			i += 6
		}
	}
	return true
}

// escaped returns the code unit that hex, the four hex digits of a \u escape, writes.
func escaped(hex []byte) rune {
	n, err := strconv.ParseUint(string(hex), 16, 16)
	if err != nil {
		return utf8.RuneError
	}
	return rune(n)
}

// editValue returns the value of an edit, raw, as authoring.Edit takes it: nil when it is left out; a string as a string, or as an
// authoring.Quoted when quoted is set, with each "\r\n" in it made "\n"; an integer as an int64; a boolean as itself; an array as
// an []any; and an object as an authoring.Map in its order. It returns false for anything else: a null, a number that is not an
// integer that an int64 holds, and an object with a key twice. quoted applies to every string of the value, at any depth, and to no
// key. raw has passed the JSON decoder, whose bound on nesting bounds the depth here, and wellFormed.
func editValue(raw json.RawMessage, quoted bool) (any, bool) {
	if raw == nil {
		return nil, true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, ok := jsonValue(dec, quoted)
	if _, err := dec.Token(); !ok || err != io.EOF {
		return nil, false
	}
	return v, true
}

// jsonValue reads the next value of dec, as editValue returns it.
func jsonValue(dec *json.Decoder, quoted bool) (any, bool) {
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	switch t := tok.(type) {
	case string:
		s := strings.ReplaceAll(t, "\r\n", "\n")
		if quoted {
			return authoring.Quoted(s), true
		}
		return s, true
	case json.Number:
		n, err := strconv.ParseInt(t.String(), 10, 64)
		return n, err == nil
	case bool:
		return t, true
	case json.Delim:
		switch t {
		case '[':
			items := []any{}
			for dec.More() {
				v, ok := jsonValue(dec, quoted)
				if !ok {
					return nil, false
				}
				items = append(items, v)
			}
			_, err := dec.Token() // ]
			return items, err == nil
		case '{':
			m, seen := authoring.Map{}, map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				key, isKey := k.(string)
				if err != nil || !isKey || seen[key] {
					return nil, false
				}
				seen[key] = true
				v, ok := jsonValue(dec, quoted)
				if !ok {
					return nil, false
				}
				m = append(m, authoring.Pair{Key: key, Value: v})
			}
			_, err := dec.Token() // }
			return m, err == nil
		}
	}
	return nil, false // null
}

// The reasons of a refused edit, refusal.Reason, by which the page tells them apart.
const (
	// reasonNotLocal is an edit that cannot be made in place (authoring.ErrNotLocal): the page says to make it in the YAML view.
	reasonNotLocal = "notLocal"
	// reasonBadEdit is an edit that does not fit the document (authoring.ErrBadEdit): the form is stale or the value is not valid.
	reasonBadEdit = "badEdit"
)

// change serves POST /api/change. An old revision is answered 409 with the current State, which the page draws in place of its own
// (or with where the set is, when a newer check replaced that one: writeState), and a change the session does not take 422 with its
// reason (refusal): an edit's with a reason of reasonNotLocal or reasonBadEdit. An edit whose operation or value the handler cannot
// give the session is answered 400. Otherwise the answer is the State after the change.
func (h *Handler) change(w http.ResponseWriter, r *http.Request) {
	var req changeRequest
	if !decode(w, r, &req) {
		return
	}
	c := req.Change.Change
	if req.Change.Edit != nil {
		var ok bool
		if c.Edit, ok = editOf(req.Change.Edit); !ok {
			refuse(w, http.StatusBadRequest, textBadRequest)
			return
		}
	}
	status := http.StatusOK
	_, err := h.session.Apply(r.Context(), req.Revision, c)
	switch {
	case errors.Is(err, authoring.ErrStale):
		status = http.StatusConflict
	case errors.Is(err, authoring.ErrNotLocal):
		writeJSON(w, http.StatusUnprocessableEntity, refusal{Error: err.Error(), Reason: reasonNotLocal})
		return
	case errors.Is(err, authoring.ErrBadEdit):
		writeJSON(w, http.StatusUnprocessableEntity, refusal{Error: err.Error(), Reason: reasonBadEdit})
		return
	case errors.Is(err, authoring.ErrRefused):
		writeJSON(w, http.StatusUnprocessableEntity, refusal{Error: err.Error(), Input: authoring.RefusedInput(err)})
		return
	case err != nil:
		h.fail(w, r, err)
		return
	}
	open := req.Open
	if status == http.StatusOK {
		open = c.Opens(open) // an added object is the one open after it
	}
	st, err := h.session.State(r.Context(), open, req.Event)
	h.writeState(w, r, status, st, err)
}

// refusal is the body of a 422: why the session did not take a change or an event. The session's reason is its own text, safe to show.
type refusal struct {
	Error string `json:"error"`
	// Reason is reasonNotLocal or reasonBadEdit for a refused edit, and left out for any other refusal.
	Reason string `json:"reason,omitempty"`
	// Input is the input of a refused add that the refusal is about (authoring.RefusedInput), and left out for any other.
	Input string `json:"input,omitempty"`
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

// agentCheckPath is the path of the agent check's call.
const agentCheckPath = "/api/agent-check"

// agentCheckRequest is the body of POST /api/agent-check: the AgentBackend whose agent is checked, "namespace/name". It names nothing
// else: the address called, the Binding and its Secrets are the session's to choose.
type agentCheckRequest struct {
	Backend string `json:"backend"`
}

// checkAgent serves POST /api/agent-check: the session's check of the backend's agent, answered with its AgentCheck. A check of a
// backend whose check runs already is answered 409 at once: it conflicts with the one in flight, whose answer is on its way to the
// request that asked for it, and asking again later would not change that. A check past the session's bound on checks at once is
// answered 429: the server is busy with others, and the same request will be taken once one ends. A check the session refuses is
// answered 422 with its reason. Each of the three carries {"error"}, and none of them runs a check.
func (h *Handler) checkAgent(w http.ResponseWriter, r *http.Request) {
	var req agentCheckRequest
	if !decode(w, r, &req) {
		return
	}
	answer, err := h.session.CheckAgent(r.Context(), req.Backend)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, answer)
	case errors.Is(err, authoring.ErrNoAgentCheck):
		refuse(w, http.StatusNotFound, textNotFound)
	case errors.Is(err, authoring.ErrAgentCheckRunning):
		writeJSON(w, http.StatusConflict, refusal{Error: err.Error()})
	case errors.Is(err, authoring.ErrTooManyAgentChecks):
		writeJSON(w, http.StatusTooManyRequests, refusal{Error: err.Error()})
	case errors.Is(err, authoring.ErrRefused):
		writeJSON(w, http.StatusUnprocessableEntity, refusal{Error: err.Error()})
	default:
		h.fail(w, r, err)
	}
}

// saveRequest is the body of POST /api/save/preview and POST /api/save: the revision of the set the person saw.
type saveRequest struct {
	Revision int64 `json:"revision"`
}

// saveAnswer is the body of the answer to a save that was done: the names of the files written, [] for none.
type saveAnswer struct {
	Written []string `json:"written"`
}

// conflictAnswer is the body of the answer to a save that found files changed on disk: it wrote nothing.
type conflictAnswer struct {
	Conflicts []authoring.Conflict `json:"conflicts"`
}

// preview serves POST /api/save/preview: what a save of the revision would write.
func (h *Handler) preview(w http.ResponseWriter, r *http.Request) {
	var req saveRequest
	if !decode(w, r, &req) {
		return
	}
	p, err := h.session.Preview(r.Context(), req.Revision)
	if err != nil {
		h.notSaved(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// save serves POST /api/save: the save of the revision.
func (h *Handler) save(w http.ResponseWriter, r *http.Request) {
	var req saveRequest
	if !decode(w, r, &req) {
		return
	}
	written, err := h.session.Save(r.Context(), req.Revision)
	if err != nil {
		h.notSaved(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, saveAnswer{Written: written})
}

// notSaved answers a preview or a save that the session did not make: 409 with the current State for an old revision (or with where
// the set is, when a newer check replaced that one: writeState), 412 with the conflicts, 422 with the reason of a refusal, else 500.
func (h *Handler) notSaved(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *authoring.ConflictError
	switch {
	case errors.Is(err, authoring.ErrStale):
		st, err := h.session.State(r.Context(), "", "")
		h.writeState(w, r, http.StatusConflict, st, err)
	case errors.As(err, &conflict):
		writeJSON(w, http.StatusPreconditionFailed, conflictAnswer{Conflicts: conflict.Conflicts})
	case errors.Is(err, authoring.ErrRefused):
		writeJSON(w, http.StatusUnprocessableEntity, refusal{Error: err.Error()})
	default:
		h.fail(w, r, err)
	}
}

// staleAnswer is the body of a 409 whose check a newer one replaced: in place of the State, where the set is (Session.Current).
// Superseded is always true, and no State has the field, so that the page never takes one for the other.
type staleAnswer struct {
	Revision   int64 `json:"revision"`
	Start      int64 `json:"start"`
	Superseded bool  `json:"superseded"`
}

// writeState writes the answer of a check that gave st or err, with status when it gave st. A check that a newer one replaced
// (authoring.ErrSuperseded) is answered 204, with no content, unless status is 409: the page drops a 204, since the newer check's
// answer is the one to draw, and takes it to say that a change it carried was applied. A 409 whose check was replaced is still a 409,
// with a staleAnswer, so that a change, a preview or a save that was not made is never taken for one that was. A request the page gave
// up is answered nothing.
func (h *Handler) writeState(w http.ResponseWriter, r *http.Request, status int, st *authoring.State, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, st)
	case errors.Is(err, authoring.ErrSuperseded) && status == http.StatusConflict:
		revision, start := h.session.Current()
		writeJSON(w, status, staleAnswer{Revision: revision, Start: start, Superseded: true})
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
