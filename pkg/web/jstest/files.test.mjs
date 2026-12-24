// Unit tests for files on their way into a guest (pkg/web/static/console/files.js).

import assert from 'node:assert/strict';
import { describe, test } from 'node:test';

import './dom-stub.mjs';
import { droppedFiles, sendFiles, takesFiles } from '../static/console/files.js';

const vm = { namespace: 'ns', name: 'desk', context: 'c 1', displayFiles: true };

test('only a VM that allows files takes them, and not one of a peer', () => {
  assert.equal(takesFiles(vm), true);
  assert.equal(takesFiles({ ...vm, displayFiles: false }), false);
  assert.equal(takesFiles({ ...vm, peer: 'other' }), false);
  assert.equal(takesFiles(undefined), false);
});

describe('sendFiles', () => {
  const run = async (files, send) => {
    const said = [];
    const sent = await sendFiles(vm, files, (m) => said.push(m), send);
    return { said, sent };
  };

  test('sends each file whole, one after the other', async () => {
    const calls = [];
    const files = [{ name: 'a&b.txt', size: 1 }, { name: 'c.txt', size: 2 }];
    const { said, sent } = await run(files, async (url, opts) => calls.push([url, opts.method, opts.body]));
    assert.equal(sent, 2);
    assert.deepEqual(calls, [
      ['/api/files/ns/desk?name=a%26b.txt&context=c%201', 'POST', files[0]],
      ['/api/files/ns/desk?name=c.txt&context=c%201', 'POST', files[1]],
    ]);
    assert.match(said.at(-1), /desk has the 2 files/);
  });

  test('stops at the first that fails, and says why', async () => {
    const { said, sent } = await run([{ name: 'a', size: 1 }, { name: 'b', size: 1 }], async () => { throw new Error('nobody is signed in'); });
    assert.equal(sent, 0);
    assert.equal(said.at(-1), 'a did not arrive: nobody is signed in');
  });

  test('does not start with a file that is too large', async () => {
    const { said, sent } = await run([{ name: 'a', size: 5 * 1024 ** 3 }], async () => assert.fail('sent'));
    assert.equal(sent, 0);
    assert.match(said[0], /larger than 4 GB/);
  });
});

test('a folder is not a file', () => {
  const file = { name: 'a' };
  const item = (isDirectory) => ({ kind: 'file', webkitGetAsEntry: () => ({ isDirectory }), getAsFile: () => file });
  assert.deepEqual(droppedFiles({ items: [item(false), item(true), { kind: 'string' }] }), { files: [file], folder: true });
  assert.deepEqual(droppedFiles({ files: [file] }), { files: [file], folder: false });
});
