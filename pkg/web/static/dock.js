// Bottom dock: the task panel and the cluster events panel (an Alpine.js
// island, see ADR-0004).

import { api, ctKey, findVM, vmKey, vmURL } from './api.js';
import { select } from './router.js';
import { emit, on, state } from './state.js';
import { onPageVisible, pageHidden } from './ui/visibility.js';

// Whether the dock is open, how tall it is, and which panel is showing are all
// operator preferences, like the sidebar width. Without this the dock shuts on
// every reload and the height someone chose is invisible until they open it
// again.
const DOCK_OPEN_KEY = 'corral.dockOpen';
const DOCK_PANEL_KEY = 'corral.dockPanel';

// The panels the dock offers. A list rather than hand-written blocks of markup:
// the tab strip and its keyboard navigation are generated from it, so another
// panel is a line here plus its tabpanel, not a rewrite of the head.
//
// #350 asks for Tasks / Cluster log / Events. corral's task log *is* its
// cluster log — one ring buffer of every server-side action across all nodes —
// so listing it twice under two names would be two tabs showing one thing.
const PANELS = [
  { id: 'tasks', title: 'Tasks' },
  { id: 'events', title: 'Events' },
];

const storedCollapsed = () => {
  try { return localStorage.getItem(DOCK_OPEN_KEY) !== '1'; } catch { return true; }
};
const rememberOpen = (open) => {
  try { localStorage.setItem(DOCK_OPEN_KEY, open ? '1' : '0'); } catch { /* private mode */ }
};
const storedPanel = () => {
  try {
    const v = localStorage.getItem(DOCK_PANEL_KEY);
    return PANELS.some((p) => p.id === v) ? v : 'tasks';
  } catch { return 'tasks'; }
};
const rememberPanel = (id) => {
  try { localStorage.setItem(DOCK_PANEL_KEY, id); } catch { /* private mode */ }
};

// What a task's target names, as a selection the page can open. Targets are
// written by the server as "namespace/name", and a clone or a move joins two
// with an arrow; the first side that is still in the fleet wins. Null when
// nothing matches, for example a deleted guest, a plugin or a doctor check.
function targetSelection(target) {
  for (const part of String(target || '').split(' → ')) {
    const ref = part.trim();
    const vm = state.vms.find((v) => `${v.namespace}/${v.name}` === ref);
    if (vm) return { type: 'vm', key: vmKey(vm) };
    const ct = state.cts.find((c) => `${c.namespace}/${c.name}` === ref);
    if (ct) return { type: 'ct', key: ctKey(ct) };
  }
  return null;
}

// ── Task panel (Proxmox-style activity log) ────────────────────────
// First Alpine.js island — see docs/adr/0004-web-ui-alpinejs-no-build.md.
// The poll loop stays a plain setInterval (Alpine is for render, not
// fetching); only the DOM sync (row templating, collapse toggle) moved to
// x-data/x-for/x-show, replacing the old innerHTML-string templating.
//
// Registered via Alpine.data() inside an alpine:init listener, not a bare
// `window.taskPanel = ...` assignment — Alpine (a deferred classic script)
// can start scanning the DOM before this module script finishes running,
// so a plain global isn't reliably defined in time. alpine:init only fires
// when Alpine.start() actually runs (after all deferred/module scripts have
// executed), so listening for it is timing-safe regardless of script order.
document.addEventListener('alpine:init', () => {
  Alpine.data('taskPanel', () => ({
    collapsed: storedCollapsed(),
    panels: PANELS,
    panel: storedPanel(),
    tasks: [],
    summary: '',
    running: 0,
    failed: 0,
    // Task id → the selection its target opens. Recomputed when the tasks or
    // the fleet change, so a guest that appears later becomes a link.
    links: {},
    detail: null,
    events: [],
    eventsFor: '',
    eventsError: '',
    _eventsKey: '',
    _lastFp: '',

    start() {
      // Alpine has no hook for "a property changed" without a watcher, and the
      // header click is the only thing that flips it, so persist from there.
      this.$watch('collapsed', (v) => rememberOpen(!v));
      this.$watch('panel', (v) => rememberPanel(v));
      // "Reset layout" puts the workspace back to how it ships, and the dock
      // ships closed on Tasks. The watchers above persist both.
      document.addEventListener('corral:reset-layout', () => {
        this.collapsed = true;
        this.panel = 'tasks';
      });
      // A single key opens a panel. The key handler cannot call into an Alpine
      // island, so it asks through the same bus that Reset layout uses.
      document.addEventListener('corral:open-dock-panel', (e) => {
        const id = e.detail;
        if (!PANELS.some((x) => x.id === id)) return;
        // The same key again shuts the dock, so one key both opens and
        // dismisses the panel rather than only ever opening it.
        if (!this.collapsed && this.panel === id) { this.collapsed = true; return; }
        this.pick(id);
      });
      // Events are per-VM, so a new selection means a different list. Listening
      // on the shared bus rather than polling the selection keeps this to one
      // fetch per actual change.
      on('select', () => { if (this.panel === 'events') this.loadEvents(); });
      on('inventory', () => this.relink());
      this.refresh();
      // The dock lives as long as the page, so a plain listener is right here.
      // ui/visibility.js has the reasons for both rules.
      setInterval(() => { if (!pageHidden()) this.refresh(); }, 5000);
      onPageVisible(() => this.refresh());
    },

    /** Switch panels, opening the dock if it was shut. */
    pick(id) {
      this.panel = id;
      this.collapsed = false;
      if (id === 'events') this.loadEvents();
      // Focus follows selection, which is what makes the arrow keys feel like
      // tabs rather than like moving a cursor past them.
      this.$nextTick(() => document.getElementById(`dock-tab-${id}`)?.focus());
    },

    /** Arrow-key movement along the tab strip, wrapping at both ends. */
    move(delta) {
      const at = this.panels.findIndex((p) => p.id === this.panel);
      const next = this.panels[(at + delta + this.panels.length) % this.panels.length];
      if (next) this.pick(next.id);
    },

    async refresh() {
      if (this.panel === 'events') this.loadEvents();
      let log;
      try { log = await api('/api/tasklog'); } catch { return; }
      const fp = JSON.stringify(log);
      if (fp === this._lastFp) return; // unchanged — don't reset panel scroll
      this._lastFp = fp;
      this.tasks = log;
      emit('tasks', log);
      this.running = log.filter((t) => t.status === 'running').length;
      this.failed = log.filter((t) => t.status === 'error').length;
      this.summary = log.length ? `${log.length} total` : '';
      this.relink();
    },

    relink() {
      const links = {};
      for (const t of this.tasks) {
        const sel = targetSelection(t.target);
        if (sel) links[t.id] = sel;
      }
      // The fleet poll runs every few seconds; only a real change re-renders.
      if (JSON.stringify(links) !== JSON.stringify(this.links)) this.links = links;
    },

    /** Open the guest a task acted on. */
    goTo(t) {
      const sel = this.links[t.id];
      if (sel) select(sel);
    },

    /** A failed task's full record: the pill only has room for "error". */
    showTask(t) {
      this.detail = t;
      this.$nextTick(() => this.$refs.taskDetail.showModal());
    },

    async loadEvents() {
      const vm = state.selected.type === 'vm' ? findVM(state.selected.key) : null;
      if (!vm) {
        this.events = [];
        this.eventsFor = '';
        this.eventsError = '';
        return;
      }
      this.eventsFor = vm.name;
      // The operator may select something else while this loads.
      const { key } = state.selected;
      const stale = () => state.selected.key !== key;
      if (this._eventsKey !== key) this.events = []; // another VM's
      this._eventsKey = key;
      try {
        const events = await api(vmURL(vm, '/events'));
        if (stale()) return;
        this.events = events;
        this.eventsError = '';
      } catch (e) {
        if (stale()) return;
        // A backend with no Kubernetes behind it has no events to give, which
        // is not a failure worth a toast: the panel says so and the rest of the
        // dock carries on.
        this.events = [];
        this.eventsError = e.message;
      }
    },
  }));
});
