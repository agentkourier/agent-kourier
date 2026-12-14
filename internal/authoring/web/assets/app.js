// The shell of the page: it takes the token from the address, keeps it for the tab, asks the server for the state of the set and
// shows its counts. Every value is set as text.
'use strict';

(function () {
  const key = 'agent-kourier-ui-token';
  const status = document.getElementById('status');

  // The tab's storage, where the token is kept so that a reload keeps it. A browser may block storage, and then each call throws:
  // the token lives in this page load alone.
  function stored() {
    try {
      return window.sessionStorage.getItem(key);
    } catch (e) {
      return null;
    }
  }
  function store(value) {
    try {
      window.sessionStorage.setItem(key, value);
    } catch (e) {
      // storage is blocked: the token is kept in this page load alone
    }
  }

  // The token arrives once, in the fragment, which the browser never sends. It is taken out of the address bar and the history entry
  // first, whatever happens to storage.
  let token = null;
  if (location.hash.startsWith('#t=')) {
    const given = location.hash.slice(3);
    history.replaceState(null, '', location.pathname + location.search);
    if (/^[0-9a-f]{64}$/.test(given)) {
      token = given;
      store(given);
    }
  }
  if (token === null) {
    token = stored();
  }
  if (!token) {
    status.textContent = 'No token: open the address that agent-kourier ui printed.';
    return;
  }

  function show(id, value) {
    document.getElementById(id).textContent = String(value);
  }

  fetch('/api/state', { headers: { 'X-Kourier-Token': token }, cache: 'no-store', credentials: 'omit' })
    .then(function (response) {
      if (response.status === 204) {
        return null; // a newer check replaced this one, and its answer has no body
      }
      if (response.status === 403) {
        throw new Error('the server refused the token: open the address that agent-kourier ui printed');
      }
      if (!response.ok) {
        throw new Error('the server answered ' + response.status);
      }
      return response.json();
    })
    .then(function (state) {
      if (state === null) {
        status.textContent = 'A newer check replaced this one: reload the page to see the state.';
        return;
      }
      show('files', state.files.length);
      show('objects', state.objects.length);
      show('problems', state.counts.problems);
      show('eventsExpected', state.counts.eventsExpected);
      show('eventsMissed', state.counts.eventsMissed);
      status.textContent = state.empty ? 'The set is empty.' : 'Revision ' + state.revision + '.';
    })
    .catch(function (err) {
      status.textContent = 'No state: ' + err.message + '.';
    });
})();
