// Widgets that the operator sets up: a guest, a list, a chart of one node, a
// note. Any of them can be on a dashboard several times, each with its own
// settings, and on any dashboard. The ones that belong to one screen are in
// that screen's module.
//
// The settings come from the browser's storage or from an imported file, so
// every value is text until it is looked up, and is escaped when it is drawn.

import { api, findVM, vmKey, vmURL } from '../api.js';
import { timeChart } from '../dashboard.js';
import { bestConsole } from '../gestures.js';
import { select } from '../router.js';
import { state } from '../state.js';
import { esc } from '../ui/dom.js';
import { pollWhileVisible } from '../ui/visibility.js';

const FAILED = /error|fail|crash|unschedulable/i;
const starting = (v) => /starting|creating/i.test(v.status || '');
const dot = (v) => (v.ready ? 'on' : v.running || starting(v) ? 'mid' : 'off');

/** The groups of the "Guests by state" widget, each guest in exactly one. */
export function stateOf(vm) {
  if (FAILED.test(vm.status || '')) return 'failed';
  if (/paused/i.test(vm.status || '')) return 'paused';
  if (vm.ready) return 'running';
  return vm.running || starting(vm) ? 'starting' : 'stopped';
}
const STATES = [
  ['running', 'Running', 'on'], ['starting', 'Starting', 'mid'], ['paused', 'Paused', 'mid'],
  ['stopped', 'Stopped', 'off'], ['failed', 'Failed', 'bad'],
];

const uniq = (list) => [...new Set(list.filter(Boolean))].sort();
const any = (label) => ({ value: '', label });
const vmOptions = () => state.vms.map((v) => ({ value: vmKey(v), label: `${v.name} (${v.namespace || v.backend})` }))
  .sort((a, b) => a.label.localeCompare(b.label));
const nameOf = (key) => findVM(key)?.name || key?.split('/').pop() || 'Guest';

function guestLinks(body) {
  body.querySelectorAll('[data-guest-open]').forEach((a) => {
    a.onclick = (e) => { e.preventDefault(); select({ type: 'vm', key: a.dataset.guestOpen }, a.dataset.tab || 'summary'); };
  });
}
const link = (vm) => `<a href="#" data-guest-open="${esc(vmKey(vm))}">${esc(vm.name)}</a>`;
const gone = (key) => `<p class="muted">${esc(nameOf(key))} is not in the fleet now.</p>`;

const chart = (body, url, metric, label) => timeChart(body, {
  load: () => api(url), metric, label,
  empty: 'No samples yet. Usage comes from <strong>metrics-server</strong>, sampled every 15 seconds.',
});
const METRIC = { name: 'metric', label: 'Show', type: 'select', options: [{ value: 'cpu', label: 'CPU' }, { value: 'mem', label: 'Memory' }] };
const metricName = (o) => (o.metric === 'mem' ? 'memory' : 'CPU');

export const commonWidgets = () => ({
  states: {
    title: 'Guests by state', about: 'How many guests run, are stopped or have failed.', w: 4, h: 3, many: true,
    fields: () => [{ name: 'namespace', label: 'Namespace', type: 'select', optional: true, options: [any('All namespaces'), ...uniq(state.vms.map((v) => v.namespace))] }],
    name: (o) => (o.namespace ? `Guests in ${o.namespace}` : 'Guests by state'),
    render(body, o) {
      const vms = state.vms.filter((v) => !v.isTemplate && (!o.namespace || v.namespace === o.namespace));
      body.innerHTML = `<table class="state-table"><tbody>${STATES.map(([id, label, cls]) => {
        const n = vms.filter((v) => stateOf(v) === id).length;
        return `<tr><td><span class="dot ${cls}"></span> ${label}</td><td><strong>${n}</strong></td>
          <td style="width:50%"><div class="meter"><span class="${cls}" style="width:${vms.length ? (n / vms.length) * 100 : 0}%"></span></div></td></tr>`;
      }).join('')}</tbody></table>`;
    },
  },
  guests: {
    title: 'Guest list', about: 'The guests that match a state, a namespace, a node or a tag.', w: 4, h: 4, many: true,
    fields: () => [
      { name: 'state', label: 'State', type: 'select', optional: true, options: [any('Any state'), ...STATES.map(([value, label]) => ({ value, label }))] },
      { name: 'namespace', label: 'Namespace', type: 'select', optional: true, options: [any('All namespaces'), ...uniq(state.vms.map((v) => v.namespace))] },
      { name: 'node', label: 'Node', type: 'select', optional: true, options: [any('All nodes'), ...uniq(state.nodes.map((n) => n.name))] },
      { name: 'tag', label: 'Tag', type: 'select', optional: true, options: [any('Any tag'), ...uniq(state.vms.flatMap((v) => v.tags || []))] },
    ],
    name: (o) => [STATES.find(([id]) => id === o.state)?.[1], 'guests', o.tag && `tagged ${o.tag}`, o.namespace && `in ${o.namespace}`, o.node && `on ${o.node}`]
      .filter(Boolean).join(' ').replace(/^guests$/, 'Guests').replace(/^guests /, 'Guests '),
    render(body, o) {
      const vms = state.vms.filter((v) => !v.isTemplate
        && (!o.state || stateOf(v) === o.state) && (!o.namespace || v.namespace === o.namespace)
        && (!o.node || v.node === o.node) && (!o.tag || (v.tags || []).includes(o.tag)));
      body.innerHTML = vms.length
        ? `<table><tbody>${vms.slice(0, 100).map((v) => `<tr><td><span class="dot ${dot(v)}"></span> ${link(v)}</td>
            <td class="muted">${esc(v.status || '')}</td><td class="muted">${esc(v.node || '')}</td></tr>`).join('')}</tbody></table>`
        : '<p class="muted">No guest matches.</p>';
      guestLinks(body);
    },
  },
  guest: {
    title: 'One guest', about: 'The state, address and console of a guest that you watch.', w: 4, h: 2, many: true,
    fields: () => [{ name: 'vm', label: 'Guest', type: 'select', options: vmOptions() }],
    name: (o) => nameOf(o.vm),
    render(body, o) {
      const vm = findVM(o.vm);
      if (!vm) { body.innerHTML = gone(o.vm); return; }
      const tab = bestConsole(vm);
      body.innerHTML = `<dl class="kv">
        <dt>State</dt><dd><span class="dot ${dot(vm)}"></span> ${esc(vm.status || '—')}</dd>
        <dt>Address</dt><dd>${esc(vm.ip || '—')}</dd>
        <dt>Size</dt><dd>${esc(vm.cpu || '—')} vCPU · ${esc(vm.mem || '—')}</dd>
        <dt>Open</dt><dd><a href="#" data-guest-open="${esc(o.vm)}">Details</a>${tab ? ` · <a href="#" data-guest-open="${esc(o.vm)}" data-tab="${tab}">Console</a>` : ''}</dd>
      </dl>`;
      guestLinks(body);
    },
  },
  'guest-chart': {
    title: 'Usage of a guest', about: 'A live chart of the CPU or memory that one guest uses.', w: 4, h: 3, live: true, many: true,
    fields: () => [{ name: 'vm', label: 'Guest', type: 'select', options: vmOptions() }, METRIC],
    name: (o) => `${nameOf(o.vm)}: ${metricName(o)}`,
    render(body, o) {
      const vm = findVM(o.vm);
      if (!vm) { body.innerHTML = gone(o.vm); return; }
      chart(body, vmURL(vm, '/metrics/history'), o.metric, `${vm.name} ${metricName(o)} usage`);
    },
  },
  nodes: {
    title: 'Nodes', about: 'Every node, whether it is ready, and how many guests are on it.', w: 4, h: 3,
    render(body) {
      body.innerHTML = state.nodes.length ? `<table><tbody>${state.nodes.map((n) => `<tr>
        <td><span class="dot ${n.ready ? 'on' : 'off'}"></span> <a href="#" data-node-open="${esc(n.name)}">${esc(n.name)}</a></td>
        <td class="muted">${n.ready ? 'ready' : 'not ready'}</td>
        <td class="muted">${state.vms.filter((v) => v.node === n.name).length} guests</td></tr>`).join('')}</tbody></table>`
        : '<p class="muted">No nodes. Guests run on this machine.</p>';
      body.querySelectorAll('[data-node-open]').forEach((a) => {
        a.onclick = (e) => { e.preventDefault(); select({ type: 'node', name: a.dataset.nodeOpen }); };
      });
    },
  },
  'node-chart': {
    title: 'Usage of a node', about: 'A live chart of the CPU or memory in use by the guests on one node.', w: 4, h: 3, live: true, many: true,
    fields: () => [{ name: 'node', label: 'Node', type: 'select', options: uniq(state.nodes.map((n) => n.name)) }, METRIC],
    name: (o) => `${o.node}: ${metricName(o)}`,
    render: (body, o) => chart(body, `/api/nodes/${encodeURIComponent(o.node)}/metrics/history`, o.metric, `${o.node} ${metricName(o)} usage`),
  },
  images: {
    title: 'Disk images', about: 'The image library, and how far each import has come.', w: 4, h: 3, live: true,
    render: (body) => pollWhileVisible(() => {
      api('/api/datavolumes').then((list) => {
        if (!body.isConnected) return;
        body.innerHTML = list.length ? `<table><tbody>${list.map((d) => `<tr><td>${esc(d.name)}</td><td class="muted">${esc(d.size || '')}</td>
          <td>${esc(d.phase || '—')}${d.progress && d.phase !== 'Succeeded' ? ` ${esc(d.progress)}` : ''}</td></tr>`).join('')}</tbody></table>`
          : '<p class="muted">No imported images.</p>';
      }).catch((e) => { if (body.isConnected) body.innerHTML = `<p class="muted">${esc(e.message)}</p>`; });
    }, 15000, () => body.isConnected),
  },
  note: {
    title: 'Note', about: 'Text of your own: who is on call, what to check first.', w: 4, h: 2, many: true,
    fields: () => [{ name: 'text', label: 'Text', type: 'textarea' }],
    name: () => 'Note',
    render(body, o) {
      const p = document.createElement('div');
      p.className = 'note-text';
      // Web addresses become links. Everything else is text, as typed.
      for (const part of String(o.text || '').split(/(https?:\/\/[^\s<>"]+)/)) {
        if (/^https?:\/\//.test(part)) {
          const a = document.createElement('a');
          a.href = part; a.textContent = part; a.target = '_blank'; a.rel = 'noopener noreferrer';
          p.append(a);
        } else p.append(part);
      }
      body.replaceChildren(p);
    },
  },
});

/** Places a new dashboard can start from, besides empty and a copy. */
export const dcTemplates = [
  {
    id: 'capacity', label: 'Capacity: what is in use, and by whom',
    layout: [
      { id: 'capacity', x: 0, y: 0, w: 4, h: 2 }, { id: 'nodes', x: 4, y: 0, w: 4, h: 2 }, { id: 'states', x: 8, y: 0, w: 4, h: 3 },
      { id: 'cpu', x: 0, y: 2, w: 4, h: 4 }, { id: 'mem', x: 4, y: 2, w: 4, h: 4 },
      { id: 'top-cpu', x: 0, y: 6, w: 6, h: 3 }, { id: 'top-mem', x: 6, y: 6, w: 6, h: 3 }, { id: 'images', x: 8, y: 3, w: 4, h: 3 },
    ],
  },
  {
    id: 'trouble', label: 'Trouble: what failed, and what is down',
    layout: [
      { id: 'alerts', x: 0, y: 0, w: 6, h: 3 }, { id: 'tasks', x: 6, y: 0, w: 6, h: 3 },
      { id: 'failed', type: 'guests', opts: { state: 'failed' }, x: 0, y: 3, w: 4, h: 3 },
      { id: 'stopped', type: 'guests', opts: { state: 'stopped' }, x: 4, y: 3, w: 4, h: 3 },
      { id: 'nodes', x: 8, y: 3, w: 4, h: 3 },
    ],
  },
];
