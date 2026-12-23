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

// A strip that is too narrow for its tabs scrolls. A render makes a new one, so
// the tab that is open is brought back into view, and the edges say where more
// tabs are.
function keepInView(strip) {
  const at = strip.querySelector('[aria-selected="true"]');
  if (at) strip.scrollLeft = at.offsetLeft - strip.offsetLeft - (strip.clientWidth - at.offsetWidth) / 2;
  const edges = () => {
    strip.classList.toggle('more-left', strip.scrollLeft > 4);
    strip.classList.toggle('more-right', strip.scrollLeft + strip.clientWidth < strip.scrollWidth - 4);
  };
  strip.onscroll = edges;
  edges();
}

/** Call onPick(id) for a click or a key. onPick may rebuild the whole strip. */
export function bindTabs(root, attr, onPick) {
  const sel = `[data-${attr}]`;
  const tabs = [...root.querySelectorAll(sel)];
  const idOf = (el) => el.getAttribute(`data-${attr}`);
  const strip = tabs[0]?.closest('.tabs');
  if (strip) keepInView(strip);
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
