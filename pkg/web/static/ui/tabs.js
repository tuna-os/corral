// A strip of tabs that the keyboard can reach: Tab enters the strip, and the
// arrow keys, Home and End move between the tabs in it.

import { esc } from './dom.js';

/** Markup for tabs [[id, label], …]. `attr` is the data attribute with the id. */
export function tabStrip(tabs, active, attr, label) {
  return `<div class="tabs" role="tablist" aria-label="${esc(label)}">
    ${tabs.map(([id, text]) => `<button type="button" role="tab" class="tab${id === active ? ' active' : ''}"
      data-${attr}="${esc(id)}" aria-selected="${id === active}" tabindex="${id === active ? 0 : -1}">${esc(text)}</button>`).join('')}
  </div>`;
}

/** The tab a key leads to from position `at` of `count`, or -1. */
export function tabForKey(key, at, count) {
  switch (key) {
    case 'ArrowRight': return (at + 1) % count;
    case 'ArrowLeft': return (at - 1 + count) % count;
    case 'Home': return 0;
    case 'End': return count - 1;
    default: return -1;
  }
}

/** Call onPick(id) for a click or a key. onPick may rebuild the whole strip. */
export function bindTabs(root, attr, onPick) {
  const sel = `[data-${attr}]`;
  const tabs = [...root.querySelectorAll(sel)];
  const idOf = (el) => el.getAttribute(`data-${attr}`);
  tabs.forEach((tab, at) => {
    tab.onclick = () => onPick(idOf(tab));
    tab.onkeydown = (e) => {
      const to = tabForKey(e.key, at, tabs.length);
      if (to < 0) return;
      e.preventDefault();
      const id = idOf(tabs[to]);
      onPick(id);
      [...root.querySelectorAll(sel)].find((el) => idOf(el) === id)?.focus();
    };
  });
}
