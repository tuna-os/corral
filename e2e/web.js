// Shared by the suites that start their own `corral web`.
const { execFileSync, spawn } = require('child_process');
const fs = require('fs');
const path = require('path');

const CORRAL = path.resolve(process.env.CORRAL_BIN || path.join(__dirname, '..', 'corral'));

/** Runs kubectl. It throws when kubectl fails, with what kubectl said. */
const kubectl = (args, input) => execFileSync('kubectl', args, { encoding: 'utf8', timeout: 180_000, input, maxBuffer: 64 << 20 }).trim();

/** Starts `corral web` on a port, and waits until it answers. */
async function startWeb(port, env, log) {
  const out = fs.openSync(log, 'w');
  const web = spawn(CORRAL, ['web', '--addr', `127.0.0.1:${port}`], {
    env: { ...process.env, CORRAL_DEFAULT_BACKEND: 'kubevirt', ...env }, stdio: ['ignore', out, out],
  });
  const url = `http://127.0.0.1:${port}`;
  for (let i = 0; i < 60; i++) {
    if (web.exitCode !== null) break;
    try { if ((await fetch(`${url}/api/capabilities`)).status < 500) return { url, stop: () => web.kill() }; } catch { /* not yet */ }
    await new Promise((r) => setTimeout(r, 1000));
  }
  web.kill();
  throw new Error(`corral web did not start:\n${fs.readFileSync(log, 'utf8')}`);
}

module.exports = { CORRAL, kubectl, startWeb };
