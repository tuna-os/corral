// A person's desktops as cards, for /desk. content/desktops.js loads them and
// binds the buttons, which carry the same data attributes as its tables.
// Unit tests: pkg/web/jstest/desk.test.mjs.

import { icon } from '../icons.js';
import { esc } from '../ui/dom.js';
import { canClaim, desktopState, mayRelease, noAccess, oldRules, poolGives, poolRules, updateDue, updateLimit, updateState, visitText } from '../vdi.js';

const line = (text) => (text ? `<p class="muted">${esc(text)}</p>` : '');

function stateOf(d, opening) {
  if (updateState(d) === 'running') return 'Updating. This takes some minutes.';
  if (updateState(d) === 'accepted') return 'Updating. It restarts by itself.';
  if (d.waiting) return `${desktopState(d)[0].toUpperCase()}${desktopState(d).slice(1)}`;
  if (d.running) return 'On';
  return opening ? 'Starting. It opens here by itself.' : 'Off';
}

function desktopCard(d, opening) {
  const problem = noAccess(d) || (opening ? '' : d.startError);
  const canOpen = !noAccess(d) && updateState(d) !== 'running';
  return `<section class="desk-card" aria-label="${esc(d.member)}">
    <h2>${icon('desktop')} ${esc(d.member)}</h2>
    <p class="desk-state">${esc(stateOf(d, opening))}</p>
    ${line(d.waitReason)}${line(updateLimit(d))}${line(oldRules(d))}${line(visitText(d))}
    ${problem ? `<p class="doc-broken">${esc(problem)}</p>` : ''}
    ${canOpen ? `<button class="btn primary desk-open" data-vdi-open="${esc(d.id)}" ${opening || d.waiting ? 'disabled' : ''}>Open</button>` : ''}
    <div class="desk-more">
      ${updateState(d) === 'ready' && !noAccess(d) ? `<button class="btn" data-vdi-update="${esc(d.id)}">${icon('restart')} Restart and update</button>` : ''}
      ${mayRelease(d) ? `<button class="btn ghost" data-vdi-release="${esc(d.id)}">Give it back</button>` : ''}
    </div>
  </section>`;
}

function poolCard(p, wait) {
  return `<section class="desk-card" aria-label="${esc(p.name)}">
    <h2>${icon('plus')} ${esc(p.name)}</h2>
    ${line(p.mode === 'ephemeral' ? 'A fresh desktop each time. Files on it are gone afterwards.' : 'A desktop that stays yours.')}
    ${line(poolGives(p))}${line(poolRules(p))}
    ${wait
    ? `<p class="desk-state" title="${esc(wait)}">Your desktop is being made…</p><button class="btn" data-vdi-wait-stop="${esc(p.id)}">Stop waiting</button>`
    : `<button class="btn primary desk-open" data-vdi-claim="${esc(p.id)}" ${canClaim(p) ? '' : 'disabled'}>${canClaim(p) ? 'Get a desktop' : 'None is free now'}</button>`}
  </section>`;
}

/** The pools where this person has no desktop yet. */
export function otherPools(pools, mine) {
  const has = new Set(mine.map((d) => `${d.kind}/${d.namespace}/${d.pool}`));
  return pools.filter((p) => !has.has(`${p.kind}/${p.namespace}/${p.name}`));
}

/** Which desktop opens by itself. The answer to the first call after the page
 * loads is the only desktop of the person, if they may open it; every later one
 * is null. hash is the address at load: the page writes one as soon as it draws,
 * so a load with one is a return, and nothing opens. */
export function autoOpener(hash) {
  let done = !!hash;
  return (mine) => {
    if (done) return null;
    done = true;
    const [d] = mine;
    const may = mine.length === 1 && !noAccess(d) && !['running', 'accepted'].includes(updateState(d)) && !updateDue(d);
    return may ? d : null;
  };
}

/** The page. opening is the ID of the desktop that opens when it runs. */
export function deskMarkup({ mine, pools, opening = '', waitFor = () => '' }) {
  const others = otherPools(pools, mine);
  if (!mine.length && !others.length) {
    return '<div class="desk-none"><h1>There is no desktop for you yet</h1><p class="muted">Ask the people who look after the desktops here to let you in.</p></div>';
  }
  return `${mine.length ? `<h1>Your desktops</h1><div class="desk-cards">${mine.map((d) => desktopCard(d, d.id === opening)).join('')}</div>` : ''}
    ${others.length ? `<h1>Get a desktop</h1><div class="desk-cards">${others.map((p) => poolCard(p, waitFor(p.id))).join('')}</div>` : ''}`;
}
