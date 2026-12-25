// Entry point of the standalone console page (/console/{ns}/{name}). The
// logic and its automation contract live in console/page.js.

import { api } from './api.js';
import { idleURL, watchIdle } from './console/idle.js';
import { runConsolePage } from './console/page.js';
import { openVNC } from './console/vnc.js';

runConsolePage({
  body: document.body,
  screen: document.getElementById('vnc-screen'),
  status: document.getElementById('console-status'),
  open: openVNC,
  watch: (vm) => watchIdle({ stage: document.body, ask: (method) => api(idleURL('vm', vm), { method }) }),
  input: (fn) => {
    const once = new AbortController();
    const options = { capture: true, signal: once.signal };
    ['keydown', 'pointerdown'].forEach((name) => window.addEventListener(name, () => { once.abort(); fn(); }, options));
  },
});
