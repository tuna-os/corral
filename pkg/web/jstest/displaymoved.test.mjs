// Unit tests for reconnecting the integrated display after a live migration
// (pkg/web/static/console/moved.js).

import assert from 'node:assert/strict';
import { describe, test } from 'node:test';

import { displayMoved } from '../static/console/moved.js';

// Each answer is one reply of GET …/rdp, or an error that it throws.
const check = (...answers) => {
  const waits = [];
  return {
    waits,
    ask: async () => {
      const a = answers.length > 1 ? answers.shift() : answers[0];
      if (a instanceof Error) throw a;
      return a;
    },
    wait: async (ms) => { waits.push(ms); },
  };
};

describe('displayMoved', () => {
  test('is true once the display is in another pod', async () => {
    const c = check(new Error('busy'), { open: false }, { open: true, pod: 'old' }, { open: true, pod: 'new' });
    assert.equal(await displayMoved('old', c), true);
    assert.deepEqual(c.waits, [1000, 2000, 4000, 5000]);
  });

  // Another viewer took the console: connecting again would take it back, and
  // the two would do that forever.
  test('is false while the pod stays, and gives up', async () => {
    const c = check({ open: true, pod: 'old' });
    assert.equal(await displayMoved('old', c), false);
    assert.equal(c.waits.length, 8);
  });

  test('is false when the pod of the session is unknown', async () => {
    const c = check({ open: true, pod: 'new' });
    assert.equal(await displayMoved('', c), false);
    assert.deepEqual(c.waits, []);
  });
});
