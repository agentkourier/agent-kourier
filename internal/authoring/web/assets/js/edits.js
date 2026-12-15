// The text typed in the YAML view that the server does not have yet, kept for each file, so that moving to another file before an
// answer comes loses nothing: each file's text waits until it is sent, one file a request, the file typed in first going first.
// Text the server did not take (refused, too large, or no answer) is held: it stays in the view, and the server's text does not
// replace it, until the person types in that file again, which sends it anew.
//
// A text area ends every line with a line feed. A file whose every line the server's text ends with CRLF is sent back with CRLF; a
// file with mixed line endings is sent with LF throughout from its first edit in the view.

// lf is text with each CRLF or lone CR made a line feed, as a text area makes it.
export function lf(text) {
  return text.replace(/\r\n?/g, '\n');
}

// allCRLF says whether text has lines and ends every one of them with CRLF.
export function allCRLF(text) {
  let lines = 0;
  for (let at = text.indexOf('\n'); at >= 0; at = text.indexOf('\n', at + 1)) {
    if (at === 0 || text[at - 1] !== '\r') {
      return false;
    }
    lines++;
  }
  return lines > 0;
}

// create makes an empty store of typed text.
export function create() {
  const pending = new Map(); // file -> text typed and not sent, in the order the files were first typed in
  const held = new Map(); // file -> text the server did not take
  const crlf = new Map(); // file -> whether the server's text ends every line with CRLF
  return {
    // server notes the text the server has for file.
    server(file, text) {
      crlf.set(file, allCRLF(text));
    },
    // typed notes text, typed in file. A file already waiting keeps its place.
    typed(file, text) {
      held.delete(file);
      pending.set(file, text);
    },
    // waiting says whether any file's text is not sent.
    waiting() {
      return pending.size > 0;
    },
    // take is the text to send next and forgets it: {file, text (as typed), wire (as sent)}; null when none waits.
    take() {
      const first = pending.entries().next();
      if (first.done) {
        return null;
      }
      const [file, text] = first.value;
      pending.delete(file);
      return { file, text, wire: crlf.get(file) ? text.replace(/\n/g, '\r\n') : text };
    },
    // hold keeps text, sent for file and not taken by the server, unless the person has typed in file since.
    hold(file, text) {
      if (!pending.has(file)) {
        held.set(file, text);
      }
    },
    // holding says whether any file's text was not taken by the server and is held.
    holding() {
      return held.size > 0;
    },
    // heldFiles are the files whose text is held, in the order the server did not take them.
    heldFiles() {
      return [...held.keys()];
    },
    // files are the files whose typed text waits or is held.
    files() {
      return [...new Set([...pending.keys(), ...held.keys()])];
    },
    // local is the text the view shows for file in place of the server's: typed and not sent, or held; null when there is none.
    local(file) {
      if (pending.has(file)) {
        return pending.get(file);
      }
      return held.has(file) ? held.get(file) : null;
    },
    // forget drops every typed text: the server's text is shown for each file.
    forget() {
      pending.clear();
      held.clear();
    },
  };
}
