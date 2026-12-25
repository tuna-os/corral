// After a live migration the integrated display is in another pod, and the
// console connects to it by itself. Unit tests:
// pkg/web/jstest/displaymoved.test.mjs.

import { retryDelay } from './page.js';

const TRIES = 8; // about half a minute, for the cluster to say where the VM is

const sleep = (ms) => new Promise((resolve) => { setTimeout(resolve, ms); });

/**
 * Whether the display left the pod `from` of a session that ended. `ask` gets
 * the VM's GET …/rdp. A session can also end because another viewer took the
 * console. The pod is the same then, and connecting again would take it back.
 */
export async function displayMoved(from, { ask, wait = sleep }) {
  if (!from) return false;
  for (let attempt = 0; attempt < TRIES; attempt++) {
    await wait(retryDelay(attempt));
    try {
      const { pod } = await ask();
      if (pod && pod !== from) return true;
    } catch { /* ask again */ }
  }
  return false;
}
