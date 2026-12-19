// Motion that follows a change, and only a change. Every check draws the page's parts anew, so a style sheet's animation would play at
// each check and at each pause in typing. Instead a part that may move says what it shows: data-motion names its motion, data-motion-key
// the part and data-motion-value what it says now. After a draw, play compares each such part with what it said at the draw before and
// moves only one that says something else: a part seen for the first time, or one that says the same, does not move. A part drawn again
// while its motion runs goes on from where it was. Nothing loops, and nothing runs when the person asked for less motion.
//
// The motions:
//   way     the route's ol: the legs the event went along draw one after the other, 140ms each, and the words of the stop where it
//           ended come as soon as the last leg is drawn.
//   arrive  a pill or a mark (the header's state and the mark of the last save, an event's state): it comes in, 180ms.
//   holds   a part that holds a pill only at times (a trigger's head, which holds one when the event shown was turned away there): its
//           value says which pill it holds, and the pill comes in as arrive's does when it comes or changes.
//   unfold  a part behind a disclosure: its body comes down and its arrow turns, 160ms, when it opens.

import { setAttr } from './dom.js';

const leg = 140;
const words = 120;
const arrive = 180;
const unfold = 160;

// longest is how long, in ms, a motion of each kind runs at most: the way's, with three legs and the words after them.
const longest = { way: 3 * leg + words, arrive, holds: arrive, unfold };

const ease = 'cubic-bezier(0.3, 0, 0.2, 1)';

// marked is node, marked as a part that moves by kind when value is not what the part called key said at the draw before.
export function marked(node, kind, key, value) {
  setAttr(node, 'data-motion', kind);
  setAttr(node, 'data-motion-key', key);
  setAttr(node, 'data-motion-value', value);
  return node;
}

// create makes the page's memory of what each part said at the last draw. play(root) moves the parts of root that changed.
export function create() {
  const seen = new Map(); // by the part's key: {value, at}, what it says and when it began to
  const still = window.matchMedia('(prefers-reduced-motion: reduce)');
  return {
    play(root) {
      const now = performance.now();
      for (const node of root.querySelectorAll('[data-motion]')) {
        const kind = node.dataset.motion;
        const key = kind + ':' + node.dataset.motionKey;
        const value = node.dataset.motionValue;
        const was = seen.get(key);
        if (was === undefined || was.value !== value) {
          seen.set(key, { value, at: was === undefined ? -Infinity : now });
        }
        const age = now - seen.get(key).at;
        if (still.matches || !(age < longest[kind])) {
          continue;
        }
        switch (kind) {
          case 'way':
            drawWay(node, age);
            break;
          case 'arrive':
            run(node, 'arrive', [{ opacity: 0, transform: 'translateY(4px)' }, { opacity: 1, transform: 'none' }], arrive, 0, age);
            break;
          case 'holds':
            for (const pill of node.querySelectorAll(':scope > .trigger-marks > .pill')) {
              run(pill, 'arrive', [{ opacity: 0, transform: 'translateY(4px)' }, { opacity: 1, transform: 'none' }], arrive, 0, age);
            }
            break;
          case 'unfold':
            if (value === 'open') {
              for (const body of node.querySelectorAll(':scope > .fold-body')) {
                run(body, 'unfold', [{ opacity: 0, transform: 'translateY(-6px)' }, { opacity: 1, transform: 'none' }], unfold, 0, age);
              }
              for (const arrow of node.querySelectorAll(':scope > .fold-h > .fold')) {
                run(arrow, 'turn', [{ transform: 'rotate(-45deg)' }, { transform: 'rotate(45deg)' }], unfold, 0, age, '::before');
              }
            }
            break;
        }
      }
    },
  };
}

// drawWay draws the legs of the route's list that the event went along, the first at once and each after the one before it, and then
// brings in the words of the stop where it ended. A leg goes across, or down where the route goes down the page.
function drawWay(list, age) {
  const legs = [...list.querySelectorAll('.leg.went')];
  legs.forEach((n, i) => {
    const from = n.offsetHeight > n.offsetWidth ? 'scaleY(0)' : 'scaleX(0)';
    run(n, 'leg', [{ transform: from }, { transform: 'none' }], leg, i * leg, age);
  });
  for (const n of list.querySelectorAll('.stop-says.end')) {
    run(n, 'words', [{ opacity: 0 }, { opacity: 1 }], words, legs.length * leg, age);
  }
}

// run plays keyframes on node for duration ms, delay ms after the change, which was age ms ago: a part drawn anew mid-way starts where
// the one before it was, and a part the page keeps across draws (the mark of the last save) has its motion of id started once. Until it
// starts, the part shows its first frame. pseudoElement names a part the style sheet draws (the arrow of a fold), else undefined.
function run(node, id, keyframes, duration, delay, age, pseudoElement) {
  for (const a of node.getAnimations({ subtree: pseudoElement !== undefined })) {
    if (a.id === id) {
      a.cancel();
    }
  }
  node.animate(keyframes, { id, duration, delay: delay - age, easing: ease, fill: 'backwards', pseudoElement });
}
