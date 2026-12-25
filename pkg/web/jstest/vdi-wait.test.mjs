// Unit tests for a desktop that waits for a node (#956).

import assert from 'node:assert/strict';
import { describe, test } from 'node:test';

import { desktopState } from '../static/vdi.js';

describe('desktopState', () => {
  test('says in plain words that a desktop waits for a machine', () => {
    assert.equal(desktopState({ phase: 'ErrorUnschedulable', waiting: true }), 'waiting for a machine');
  });

  test('shows the state as before without a reason to wait', () => {
    assert.equal(desktopState({ phase: 'ErrorUnschedulable' }), 'ErrorUnschedulable');
    assert.equal(desktopState({ phase: 'Running', running: true }), 'Running');
  });
});
