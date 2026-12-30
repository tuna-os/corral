// A small DOM that holds the real dashboard page, for tests of whole screens.
//
// dom-stub.mjs hands back the elements a test registers. The faults these
// tests look for are about which element a screen finds after a wait, so here
// innerHTML is parsed and queries walk the tree. It knows only what the
// screens under test need: tags, attributes, text, and selectors made of a
// tag, #id, .class and [attr=value] with the descendant combinator.
//
// Import this module before the module under test.

import { readFileSync } from 'node:fs';
import './storage-stub.mjs';

const VOID = new Set(['input', 'br', 'hr', 'img', 'link', 'meta', 'source']);
const unescape = (s) => s.replace(/&(amp|lt|gt|quot|#39);/g,
  (_, e) => ({ amp: '&', lt: '<', gt: '>', quot: '"', '#39': "'" }[e]));

function matches(el, simple) {
  const parts = simple.match(/^[\w-]+|#[\w-]+|\.[\w-]+|\[[^\]]+\]/g) || [];
  if (parts.join('') !== simple) return false; // a selector this stub does not know
  return parts.every((p) => {
    if (p[0] === '#') return el.id === p.slice(1);
    if (p[0] === '.') return el.classList.contains(p.slice(1));
    if (p[0] === '[') {
      const [, name, value] = p.match(/^\[([\w-]+)(?:=["']?([^"'\]]*)["']?)?\]$/) || [];
      return name in el.attrs && (value === undefined || el.attrs[name] === value);
    }
    return el.tag === p;
  });
}
function hits(el, selector) {
  return selector.split(',').some((one) => {
    const chain = one.trim().split(/\s+/);
    if (!matches(el, chain.pop())) return false;
    for (let up = el.parentNode; up && chain.length; up = up.parentNode) {
      if (matches(up, chain.at(-1))) chain.pop();
    }
    return !chain.length;
  });
}

class Element extends EventTarget {
  constructor(tag) {
    super();
    Object.assign(this, {
      tag, attrs: {}, children: [], parentNode: null, text: '', disabled: false, scrollTop: 0, scrollHeight: 0,
    });
    this.style = { setProperty() {}, removeProperty() {} };
    this.dataset = new Proxy({}, {
      get: (_, k) => this.attrs[`data-${String(k).replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`)}`],
      set: (_, k, v) => { this.attrs[`data-${k.replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`)}`] = String(v); return true; },
    });
    const names = () => (this.attrs.class || '').split(/\s+/).filter(Boolean);
    this.classList = {
      contains: (c) => names().includes(c),
      add: (c) => { this.attrs.class = [...new Set([...names(), c])].join(' '); },
      remove: (c) => { this.attrs.class = names().filter((n) => n !== c).join(' '); },
      toggle: (c, on = !names().includes(c)) => { this.classList[on ? 'add' : 'remove'](c); },
    };
  }
  get id() { return this.attrs.id || ''; }
  set id(v) { this.attrs.id = v; }
  get className() { return this.attrs.class || ''; }
  set className(v) { this.attrs.class = v; }
  get hidden() { return 'hidden' in this.attrs; }
  set hidden(on) { if (on) this.attrs.hidden = ''; else delete this.attrs.hidden; }
  get open() { return 'open' in this.attrs; }
  showModal() {
    if (this.open) throw new Error('InvalidStateError: the dialog is already open');
    this.attrs.open = '';
  }
  close() { delete this.attrs.open; }
  getAttribute(k) { return this.attrs[k] ?? null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  hasAttribute(k) { return k in this.attrs; }
  removeAttribute(k) { delete this.attrs[k]; }
  get options() { return this.querySelectorAll('option'); }
  // A select shows the chosen option, or its first one.
  get selectedOptions() {
    const all = this.options;
    const at = all.find((o) => o.value === this.typed) || all.find((o) => 'selected' in o.attrs) || all[0];
    return at ? [at] : [];
  }
  get value() {
    if (this.tag === 'option') return this.attrs.value ?? this.textContent;
    if (this.tag === 'select') return this.selectedOptions[0]?.value ?? '';
    return this.typed ?? this.attrs.value ?? '';
  }
  set value(v) { this.typed = String(v); }
  // What an input shows until something is typed or set in it.
  get defaultValue() { return this.attrs.value ?? ''; }
  set defaultValue(v) { this.attrs.value = String(v); }
  get isConnected() { return this === body || !!this.parentNode?.isConnected; }
  contains(el) { return !!el && (el === this || this.contains(el.parentNode)); }
  closest(sel) { return hits(this, sel) ? this : this.parentNode?.closest(sel) ?? null; }
  append(...els) { for (const el of els) { el.remove(); el.parentNode = this; this.children.push(el); } }
  appendChild(el) { this.append(el); return el; }
  prepend(el) { this.insertBefore(el, this.firstChild); }
  get firstChild() { return this.children[0] ?? null; }
  get nextSibling() { const all = this.parentNode?.children ?? []; return all[all.indexOf(this) + 1] ?? null; }
  insertBefore(el, next) {
    this.append(el);
    if (next && next !== el) { this.children.pop(); this.children.splice(this.children.indexOf(next), 0, el); }
    return el;
  }
  replaceChildren(...els) { for (const c of [...this.children]) c.remove(); this.text = ''; this.append(...els); }
  remove() {
    if (this.parentNode) this.parentNode.children = this.parentNode.children.filter((c) => c !== this);
    this.parentNode = null;
  }
  querySelectorAll(sel) {
    return this.children.flatMap((c) => [...(hits(c, sel) ? [c] : []), ...c.querySelectorAll(sel)]);
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] ?? null; }
  get textContent() { return this.text + this.children.map((c) => c.textContent).join(''); }
  set textContent(v) { this.replaceChildren(); this.text = String(v); }
  focus() {}
  scrollIntoView() {}
  getBoundingClientRect() { return { top: 0 }; } // nothing has a place here
  get innerHTML() { return this.html ?? ''; }
  set innerHTML(html) {
    this.html = html;
    if (this.tag === 'select') this.typed = undefined;
    this.replaceChildren();
    let at = this;
    for (const [, close, tag, attrs, text] of html.replace(/<!--[\s\S]*?-->/g, '')
      .matchAll(/<(\/?)([a-zA-Z][\w-]*)((?:"[^"]*"|'[^']*'|[^>"'])*)>|([^<]+)/g)) {
      if (text !== undefined) { at.text += unescape(text); continue; }
      if (close) {
        let up = at;
        while (up !== this && up.tag !== tag) up = up.parentNode;
        if (up !== this) at = up.parentNode;
        continue;
      }
      const el = new Element(tag);
      for (const [, name, a, b] of attrs.matchAll(/([^\s=/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'))?/g)) el.attrs[name] = unescape(a ?? b ?? '');
      el.disabled = 'disabled' in el.attrs;
      at.append(el);
      if (!VOID.has(tag) && !attrs.endsWith('/')) at = el;
    }
  }
}

const body = new Element('body');
const page = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
body.innerHTML = page.slice(page.indexOf('<body'), page.indexOf('</body>')).replace(/<body[^>]*>/, '');

globalThis.document = Object.assign(new EventTarget(), {
  body,
  head: new Element('head'),
  documentElement: new Element('html'),
  activeElement: null,
  fullscreenElement: null,
  visibilityState: 'visible',
  createElement: (tag) => new Element(tag),
  createElementNS: (_, tag) => new Element(tag),
  querySelector: (sel) => body.querySelector(sel),
  querySelectorAll: (sel) => body.querySelectorAll(sel),
  getElementById: (id) => body.querySelector(`#${id}`),
});
const events = new EventTarget();
Object.assign(globalThis, {
  window: globalThis,
  addEventListener: events.addEventListener.bind(events),
  removeEventListener: events.removeEventListener.bind(events),
  location: { protocol: 'http:', host: 'localhost', pathname: '/', search: '', hash: '' },
  history: { pushState() {}, replaceState() {} },
  screen: { width: 1280, height: 800 },
  getComputedStyle: () => ({}),
  matchMedia: () => Object.assign(new EventTarget(), { matches: false }),
  sessionStorage: globalThis.localStorage,
  ResizeObserver: class { observe() {} disconnect() {} },
  IntersectionObserver: class { observe() {} disconnect() {} },
});

/** Lets everything that is ready to run finish. */
export const settle = () => new Promise((r) => { setImmediate(() => setImmediate(r)); });

// The server. A request waits until the test answers it, so that a test can
// choose the order in which the replies arrive.
export const requests = [];
globalThis.fetch = (path, opts = {}) => new Promise((resolve, reject) => {
  requests.push({
    path,
    method: opts.method || 'GET',
    body: typeof opts.body === 'string' ? JSON.parse(opts.body) : undefined,
    answer(value, status = 200) {
      resolve(new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } }));
      return settle();
    },
    fail() { reject(new TypeError('Failed to fetch')); return settle(); },
  });
});
/** Takes the oldest open request for `path` off the list. */
export function request(path, method = 'GET') {
  const at = requests.findIndex((r) => r.path === path && r.method === method);
  if (at < 0) throw new Error(`no ${method} ${path} among: ${requests.map((r) => `${r.method} ${r.path}`).join(', ') || 'none'}`);
  return requests.splice(at, 1)[0];
}
