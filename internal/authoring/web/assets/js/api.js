// The page's one way to its server. The token is read once, at start, from the address's fragment, where the command put it, else
// from the tab's storage, where a reload finds it; it is then held here alone. The fragment is taken out of the address bar and the
// history entry first, always, whatever storage allows.
//
// Requests go one at a time, and the next is built only when it is sent (build), so that it carries the revision of the set the
// last answer gave. ask() says the page wants a fresh answer: when one is in flight, the request after it is the newest wanted, and
// the answer in flight is dropped (not drawn), but for the revision it carries. The server answers a check that a newer one replaced,
// another tab's for one, with 204, which has nothing to draw: a change it carried was applied. When the page wants nothing newer, it
// asks again after a pause (recheck), so that a tab whose check another tab's replaced is drawn all the same. A change, a preview or a
// save of an old revision is answered 409 whether its check was replaced or not: nothing was applied.

// The pauses before a check is asked again after a 204: the first is the pause before a check (State.pauseMs), and each 204 in a row
// doubles it, up to recheckMaxMs, so that two tabs whose checks take longer than the pause do not replace each other's for ever. The
// first State starts them again.
const recheckFirstMs = 300;
const recheckMaxMs = 5000;

const tokenKey = 'agent-kourier-ui-token';
const tokenHeader = 'X-Kourier-Token';

let token = null;
let handlers = null;
let inFlight = false;
let wanted = false;
let recheckMs = 0; // the last pause before a check asked again, 0 since the last State
let recheck = 0; // the timer of that check: set only while no request is wanted or on its way

// readToken takes the token from the address or the tab's storage. It returns false when there is none.
export function readToken() {
  const hash = window.location.hash;
  if (hash !== '') {
    window.history.replaceState(null, '', window.location.pathname + window.location.search);
  }
  if (hash.startsWith('#t=')) {
    const given = hash.slice(3);
    if (/^[0-9a-f]{64}$/.test(given)) {
      token = given;
      try {
        window.sessionStorage.setItem(tokenKey, given);
      } catch (e) {
        // storage is blocked: the token lasts for this page load
      }
      return true;
    }
  }
  try {
    const kept = window.sessionStorage.getItem(tokenKey);
    if (kept !== null && /^[0-9a-f]{64}$/.test(kept)) {
      token = kept;
    }
  } catch (e) {
    // storage is blocked: there is no token kept from before
  }
  return token !== null;
}

// connect gives the page's handlers:
//   build()              the request to send now: {kind: 'state' | 'event' | 'preview' | 'save', method, path, body}, and whatever
//                        else the page keeps on it to know the request again when it fails
//   revision(n)          the revision an answer carries, drawn or not
//   state(st, req)       a State to draw (200), the answer to req; dropped when a fresher answer is wanted, except an add's (req.add)
//   passed(st, req)      a State (200), the answer to req, dropped since a newer answer is wanted: the page may draw from it what does
//                        not move the view, such as whether the set is saved, until the newer answer is drawn
//   conflict(st, req)    a State after req, a change, a preview or a save, was made against an old revision (409): never dropped, req
//                        was not applied
//   stale(at, req)       as conflict, when a newer check replaced the one that would have given the State: at is where the set is,
//                        {revision, start}, and no State; req was not applied
//   superseded(req)      a newer check replaced the check of req, a check or a change (204): a change was applied, at a revision not
//                        given
//   previewed(p, req)    the server's preview of a save (200)
//   saved(written)       the names of the files a save wrote (200)
//   saveConflicts(list)  the files that changed on disk, so the save wrote nothing (412)
//   refused(text, req, about)  the server's reason for refusing req, a change, an event, a preview or a save (422), and about:
//                        {input, reason}, for an add the input the reason is about and for a refused edit its reason code
//                        (notLocal, badEdit), each '' for none
//   eventTaken(name)     the name of the person's own event, once the server holds it
//   failed(text, req, status)   req failed: not answered (status 0), or answered with an error; text says which, with the server's
//                        own words
export function connect(h) {
  handlers = h;
}

// ask says the page wants a fresh answer: now, or after the request in flight.
export function ask() {
  wanted = true;
  if (!inFlight) {
    void send();
  }
}

async function send() {
  window.clearTimeout(recheck);
  wanted = false;
  inFlight = true;
  try {
    const req = handlers.build();
    await exchange(req);
  } finally {
    inFlight = false;
  }
  if (wanted) {
    void send();
  }
}

// exchange sends req and hands its answer to the handlers. fetch keeps its default mode: with this page's Referrer-Policy:
// no-referrer, a POST in mode same-origin carries Origin: null, which the server refuses.
async function exchange(req) {
  const init = { method: req.method, headers: { [tokenHeader]: token }, cache: 'no-store', credentials: 'omit' };
  if (req.body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(req.body);
  }
  let response;
  try {
    response = await window.fetch(req.path, init);
  } catch (e) {
    handlers.failed('The server does not answer. Is agent-kourier ui still running? Start it again and open the address it prints.', req, 0);
    return;
  }
  const status = response.status;
  if (status === 204 && req.kind === 'state') {
    // A newer check replaced this one: its answer has no body. A change it carried was applied, at a revision the page has not learnt.
    // The newer check may be another tab's, whose answer this tab never has: unless a newer request of this tab's is wanted, the
    // check is asked again after a pause.
    handlers.superseded(req);
    if (!wanted) {
      recheckMs = recheckMs === 0 ? recheckFirstMs : Math.min(recheckMs * 2, recheckMaxMs);
      recheck = window.setTimeout(ask, recheckMs);
    }
    return;
  }
  if (status === 403) {
    handlers.failed('The server refused this page. Open the address that agent-kourier ui printed when it started.', req, status);
    return;
  }
  let raw = '';
  let body = null;
  try {
    raw = await response.text();
    body = JSON.parse(raw);
  } catch (e) {
    body = null;
  }
  if (body === null || typeof body !== 'object' || ![200, 409, 412, 422].includes(status)) {
    handlers.failed(failure(status, body !== null && typeof body === 'object' && typeof body.error === 'string' ? body.error : raw, req), req, status);
    return;
  }
  switch (true) {
    case status === 200 && req.kind === 'event':
      handlers.eventTaken(String(body.name));
      return;
    case status === 200 && req.kind === 'preview' && Array.isArray(body.files) && Array.isArray(body.warnings):
      handlers.previewed(body, req);
      return;
    case status === 200 && req.kind === 'save' && Array.isArray(body.written):
      handlers.saved(body.written.map(String));
      return;
    case status === 412 && req.kind === 'save' && Array.isArray(body.conflicts):
      handlers.saveConflicts(body.conflicts);
      return;
    case status === 200 && (req.kind === 'preview' || req.kind === 'save'):
    case status === 412:
      break; // not the answer the request takes: a failure, below
    case status === 200:
      recheckMs = 0;
      handlers.revision(body.revision);
      if (!wanted || req.add) {
        handlers.state(body, req); // an add's State is drawn even when another answer is wanted: it alone opens the added object
      } else {
        handlers.passed(body, req);
      }
      return;
    case status === 409 && body.superseded !== undefined:
      // Not a State, which never has the field: where the set is, since a newer check replaced the one of the 409.
      if (body.superseded !== true || !Number.isInteger(body.revision) || !Number.isInteger(body.start)) {
        break; // a failure, below
      }
      handlers.revision(body.revision);
      handlers.stale({ revision: body.revision, start: body.start }, req);
      return;
    case status === 409:
      recheckMs = 0;
      handlers.revision(body.revision);
      handlers.conflict(body, req);
      return;
    case status === 422:
      handlers.refused(refusal(String(body.error)), req, {
        input: typeof body.input === 'string' ? body.input : '',
        reason: typeof body.reason === 'string' ? body.reason : '',
      });
      return;
  }
  handlers.failed(failure(status, raw, req), req, status);
}

// refusal is the reason in the server's error for a refused change, event or agent check: the error wraps the session's word "refused",
// and what follows its first "refused: " is the reason ('apply a change: refused: the set has no file "x.yaml"' is 'the set has no
// file "x.yaml"'), which may itself hold the word.
export function refusal(error) {
  const at = error.indexOf('refused: ');
  return at < 0 ? error : error.slice(at + 'refused: '.length);
}

// failure says what an answer that is not the one req takes means, with the server's own words when it gave any: a bound the request
// passed is the server's to state, and the page does not restate it. A 500 is the server's own failure, which its log explains. For a
// change it may have come after the change was applied (the change is applied, then its check fails), so the page does not say that
// it was not.
function failure(status, said, req) {
  const words = String(said).trim();
  const server = words === '' ? '' : ' The server said: ' + words + '.';
  switch (status) {
    case 400:
    case 415:
      return 'The server did not take the request (' + status + ').' + server + ' Reload the page.';
    case 413:
      return 'The request is larger than the server takes (413).' + server;
    case 500:
      switch (req.kind) {
        case 'preview':
          return 'The preview failed on the server (500), and nothing was written. The command\'s log says why.';
        case 'save':
          return 'The save failed on the server (500). A save that fails puts back the files it had replaced; the command\'s log says why, and names any file it could not put back.';
        case 'event':
          return 'The server failed (500). The command\'s log says why.';
      }
      return req.method === 'POST'
        ? 'The server failed (500) after it took the change, or before: it may have been applied. The command\'s log says why.'
        : 'The check failed on the server (500). The command\'s log says why.';
  }
  return 'The server answered with status ' + status + '.' + server;
}

// post sends body to path, a call whose answer is not a State (the agent check), on its own, beside the requests that go one at a time:
// it waits for none of them, and none of them waits for it. It returns the answer's status, 0 when the server did not answer, and its body as
// JSON, or null when it is none.
export async function post(path, body) {
  const init = {
    method: 'POST', headers: { [tokenHeader]: token, 'Content-Type': 'application/json' }, cache: 'no-store', credentials: 'omit',
    body: JSON.stringify(body),
  };
  let response;
  try {
    response = await window.fetch(path, init);
  } catch (e) {
    return { status: 0, body: null };
  }
  let parsed = null;
  try {
    parsed = JSON.parse(await response.text());
  } catch (e) {
    parsed = null;
  }
  return { status: response.status, body: parsed !== null && typeof parsed === 'object' ? parsed : null };
}
