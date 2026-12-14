// The page's one way to its server. The token is read once, at start, from the address's fragment, where the command put it, else
// from the tab's storage, where a reload finds it; it is then held here alone. The fragment is taken out of the address bar and the
// history entry first, always, whatever storage allows.
//
// Requests go one at a time, and the next is built only when it is sent (build), so that it carries the revision of the set the
// last answer gave. ask() says the page wants a fresh answer: when one is in flight, the request after it is the newest wanted, and
// the answer in flight is dropped (not drawn), but for the revision it carries. The server answers a check that a newer one replaced,
// another tab's for one, with 204: that answer is dropped too, never read and never asked again, since checks run one at a time
// across tabs and two tabs that asked again would replace each other for ever.

const tokenKey = 'agent-kourier-ui-token';
const tokenHeader = 'X-Kourier-Token';

let token = null;
let handlers = null;
let inFlight = false;
let wanted = false;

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
//   build()              the request to send now: {kind: 'state' | 'event', method, path, body}, and whatever else the page
//                        keeps on it to know the request again when it fails
//   revision(n)          the revision an answer carries, drawn or not
//   state(st)            a State to draw (200); dropped when a fresher answer is wanted, except an add's (req.add)
//   conflict(st)         a State after a change made against an old revision (409): never dropped, the change was not applied
//   refused(text, req, input)  the server's reason for refusing req, a change or an event (422), and for an add the input the
//                        reason is about ('' for none)
//   eventTaken(name)     the name of the person's own event, once the server holds it
//   failed(text, req)    req failed: not answered, or answered with an error; text says which, with the server's own words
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
    handlers.failed('The server does not answer. Is agent-kourier ui still running? Start it again and open the address it prints.', req);
    return;
  }
  const status = response.status;
  if (status === 204) {
    return; // a newer check replaced this one: its answer has no body, and the newer one's is drawn
  }
  if (status === 403) {
    handlers.failed('The server refused this page. Open the address that agent-kourier ui printed when it started.', req);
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
  if (body === null || typeof body !== 'object' || ![200, 409, 422].includes(status)) {
    handlers.failed(failure(status, body !== null && typeof body === 'object' && typeof body.error === 'string' ? body.error : raw), req);
    return;
  }
  switch (true) {
    case status === 200 && req.kind === 'event':
      handlers.eventTaken(String(body.name));
      return;
    case status === 200:
      handlers.revision(body.revision);
      if (!wanted || req.add) {
        handlers.state(body); // an add's State is drawn even when another answer is wanted: it alone opens the added object
      }
      return;
    case status === 409:
      handlers.revision(body.revision);
      handlers.conflict(body);
      return;
    case status === 422:
      handlers.refused(refusal(String(body.error)), req, typeof body.input === 'string' ? body.input : '');
      return;
  }
  handlers.failed(failure(status, raw), req);
}

// refusal is the reason in the server's error for a refused change, event or agent check: the error wraps the session's word "refused",
// and what follows its first "refused: " is the reason ("apply a change: refused: the set has no file x.yaml" is "the set has no file
// x.yaml"), which may itself hold the word.
export function refusal(error) {
  const at = error.indexOf('refused: ');
  return at < 0 ? error : error.slice(at + 'refused: '.length);
}

// failure says what an answer that is no State means, with the server's own words when it gave any: a bound the request passed is
// the server's to state, and the page does not restate it.
function failure(status, said) {
  const words = String(said).trim();
  const server = words === '' ? '' : ' The server said: ' + words + '.';
  switch (status) {
    case 400:
    case 415:
      return 'The server did not take the request (' + status + ').' + server + ' Reload the page.';
    case 413:
      return 'The request is larger than the server takes (413).' + server;
    case 500:
      return 'The check failed on the server (500). The command\'s log says why.';
  }
  return 'The server answered with status ' + status + '.' + server;
}

// post sends body to path, a call whose answer is not a State (the agent check), on its own, beside the requests that go one at a time:
// it waits for none of them, and they wait for it. It returns the answer's status, 0 when the server did not answer, and its body as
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
