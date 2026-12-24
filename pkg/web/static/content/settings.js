// Settings screen: how Corral looks and behaves in this browser, and the
// branding that the server gives everyone.
//
// Everything above "Server branding" is this browser's own and takes effect at
// once. The branding is a form with a Save button, because it changes the page
// for everybody.

import { registerScreen } from '../ui/screens.js';
import { api, sendJSON } from '../api.js';
import { icon } from '../icons.js';
import { state } from '../state.js';
import { RELEASE } from '../console/chords.js';
import { touchMode } from '../console/keybar.js';
import { setSingleKeys, openShortcuts, singleKeys } from '../palette.js';
import { confirmAction } from '../ui/ask.js';
import { resetDialogSizes } from '../ui/dialogs.js';
import { download, exportSettings, forgetSettings, importSettings, motionOK, parseSettings, pref, setPref } from '../ui/prefs.js';
import {
  customAccent,
  DENSITIES,
  densityMode,
  MODES,
  setCustomAccent,
  setDensityMode,
  setThemeMode,
  themeMode,
} from '../ui/theme.js';
import { resetWorkspaceLayout } from '../ui/workspace.js';
import { $, esc, toast } from '../ui/dom.js';

// Changes to the branding show on the page at once; Save persists them to
// config.yaml via PUT /api/theme.

let themePreview = null; // <style> element for live preview
let watch = null; // which section is in view, for the page on screen now

const mac = /mac/i.test(navigator.platform);
const cap = (s) => s.charAt(0).toUpperCase() + s.slice(1);

// One row: what it is, the control, and a line on what it does.
const row = (name, control, note = '') => `<div class="set-row">
  <div class="set-what"><span class="set-name">${name}</span>${note ? `<span class="muted">${note}</span>` : ''}</div>
  <div class="set-control">${control}</div></div>`;

// A choice of a few, as one control. `attr` is the data attribute of a button.
const choice = (label, attr, options, current) => `<div class="seg" role="radiogroup" aria-label="${label}">
  ${options.map(([value, text]) => `<button type="button" class="btn sm seg-btn" role="radio" data-${attr}="${value}"
    aria-checked="${value === current}" tabindex="${value === current ? 0 : -1}">${text}</button>`).join('')}</div>`;
const prefChoice = (name, label, options, current = pref(name)) => choice(label, `pref-${name.toLowerCase()}`, options, current);

const PREF_ROWS = ['motion', 'textSize', 'scale', 'touchMode', 'keyBar'];

export async function renderSettings(main) {
  // The pane is shared, so a reply draws only if this page is still open.
  const open = () => state.selected.type === 'settings';
  let theme;
  try { theme = await api('/api/theme'); }
  catch (e) { if (open()) main.innerHTML = `<p class="console-msg">${esc(e.message)}</p>`; return; }
  if (!open()) return;

  const presets = [
    ['#f0883e', 'Orange'],
    ['#3b82f6', 'Blue'],
    ['#22c55e', 'Green'],
    ['#a855f7', 'Purple'],
    ['#ef4444', 'Red'],
    ['#f59e0b', 'Amber'],
  ];

  const currentAccent = customAccent() || theme.accent;
  const isCustomAccent = !!customAccent();

  const sections = [
    ['look', 'Appearance', `
      ${row('Colour scheme', choice('Colour scheme', 'theme-mode', MODES.map((m) => [m, cap(m)]), themeMode()), 'System follows this device.')}
      ${row('Accent colour', `<input type="color" id="set-accent" value="${esc(currentAccent)}" aria-label="Accent colour">
        <span class="swatches">${presets.map(([hex, label]) =>
          `<button type="button" class="preset" data-hex="${esc(hex)}" aria-pressed="${hex === currentAccent}" aria-label="${esc(label)}" title="${esc(label)}" style="background:${esc(hex)}"></button>`).join('')}</span>
        <button class="btn sm" id="set-reset-accent" ${isCustomAccent ? '' : 'disabled'}>Reset to server default</button>`,
        `<span id="accent-note">${isCustomAccent ? 'Custom accent saved in this browser.' : 'Using server default accent.'}</span>`)}
      ${row('Text size', prefChoice('textSize', 'Text size', [['90', 'Small'], ['100', 'Normal'], ['115', 'Large'], ['130', 'Larger']]))}
      ${row('Table density', choice('Table density', 'density-mode', DENSITIES.map((d) => [d, cap(d)]), densityMode()), 'The height of rows in tables and lists.')}
      ${row('Animations', prefChoice('motion', 'Animations', [['system', 'System'], ['full', 'On'], ['reduced', 'Off']]), 'System follows the reduced motion setting of this device.')}`],
    ['console', 'Consoles', `
      ${row('Let go of the keyboard', `<select id="set-release" aria-label="Keys that let go of the keyboard">${Object.entries(RELEASE).map(([id, r]) =>
        `<option value="${id}"${id === pref('release') ? ' selected' : ''}>${esc(cap(r[mac ? 'mac' : 'label']))}</option>`).join('')}</select>`,
        'Press and release these to move the keys from the guest back to this page. Consoles that are open now keep the old keys.')}
      ${row('Screen size', prefChoice('scale', 'Screen size', [['fit', 'Fit'], ['one', '1:1'], ['remote', 'Resize the guest']]), 'How a console opens. The bar above a console changes it for that one.')}
      ${row('Touch', prefChoice('touchMode', 'Touch', [['', 'Automatic'], ['direct', 'Direct'], ['trackpad', 'Trackpad']]),
        `Direct: a finger clicks where it lands. Trackpad: a finger moves the cursor, and a tap clicks. Automatic is ${touchMode() === 'trackpad' && !pref('touchMode') ? 'Trackpad' : 'by size: Trackpad on a phone, Direct on a tablet'}.`)}
      ${row('Key bar', prefChoice('keyBar', 'Key bar', [['auto', 'On touch screens'], ['always', 'Always'], ['never', 'Never']]), 'Esc, Ctrl, Alt, arrows and function keys, below a console.')}`],
    ['keys', 'Keyboard', `
      ${row('Single-key shortcuts', `<label class="switch"><input type="checkbox" role="switch" id="set-single-keys" aria-label="Single-key shortcuts" ${singleKeys() ? 'checked' : ''}><span></span></label>`,
        'Such as <kbd>c</kbd> for the console and <kbd>/</kbd> for the filter. <kbd>Ctrl+K</kbd> always works.')}
      ${row('All shortcuts', '<button class="btn sm" id="set-shortcuts">Show the list</button>', 'Or press <kbd>?</kbd> anywhere.')}
      ${row('Menus', '', 'Right-click, long-press, or press <kbd>Shift+F10</kbd> on any guest, node, pool or image for what can be done with it.')}`],
    ['space', 'Workspace', `
      ${row('Layout', `<button class="btn sm" id="set-reset-workspace">${icon('restart')} Reset workspace layout</button>`, 'The usual sidebar width and dock height, with every panel visible.')}
      ${row('Dialogs', '<button class="btn sm" id="set-reset-dialogs">Reset dialog sizes</button>', 'Drag a dialog by its title to move it, or by its corner to resize it.')}
      ${row('Settings file', `<button class="btn sm" id="set-export">${icon('download')} Export</button>
        <button class="btn sm" id="set-import">Import…</button><input type="file" id="set-import-file" accept=".json,application/json" hidden>`,
        'Dashboards, columns, saved views and everything above, to take to another browser. It holds no passwords.')}
      ${row('Start again', '<button class="btn sm danger" id="set-forget">Forget everything…</button>', 'Puts this browser back to how Corral ships.')}`],
    ['server', 'Server branding', `
      <p class="muted set-lede">For everyone who uses this server. Nothing changes for them until you save.</p>
      ${row('Title', `<input id="set-brand-title" aria-label="Title" value="${esc(theme.brand_title)}" placeholder="Corral">`, 'Leave empty for the usual title.')}
      ${row('Emoji', `<input id="set-brand-emoji" aria-label="Emoji" value="${esc(theme.brand_emoji)}" placeholder="🤠" maxlength="4" style="width:80px">`, 'Leave empty for the usual emoji.')}
      ${row('Subtitle', `<input id="set-brand-subtitle" aria-label="Subtitle" value="${esc(theme.brand_subtitle)}" placeholder="Virtual Environment">`, 'Leave empty for the usual subtitle.')}
      <div class="set-row set-tall"><div class="set-what"><span class="set-name">Custom CSS</span><span class="muted">Added to every page. The accent colour above is saved with it.</span></div>
        <textarea id="set-css" rows="8" aria-label="Custom CSS" spellcheck="false" placeholder="/* Custom CSS injected into every page */">${esc(theme.custom_css)}</textarea></div>
      <div class="dialog-actions set-actions">
        <span class="muted" id="set-status" role="status"></span>
        <button class="btn" id="set-reset-css" ${theme.custom_css ? '' : 'disabled'}>Clear the CSS</button>
        <button class="btn primary" id="set-save">${icon('download')} Save server branding</button>
      </div>`],
  ];

  main.innerHTML = `
    <div class="page-head"><h1>${icon('cog')} Settings</h1></div>
    <div class="settings">
      <nav class="set-nav" aria-label="Settings sections">${sections.map(([id, title]) => `<a href="#set-${id}" data-set-go="${id}">${title}</a>`).join('')}</nav>
      <div class="set-body">${sections.map(([id, title, html]) =>
        `<section class="set-card" id="set-${id}" aria-labelledby="set-${id}-title"><h2 id="set-${id}-title" tabindex="-1">${title}</h2>${html}</section>`).join('')}</div>
    </div>`;

  // The address is a route here, so the links scroll instead of changing it.
  const navTo = (id) => main.querySelectorAll('[data-set-go]').forEach((a) => {
    if (a.dataset.setGo === id) a.setAttribute('aria-current', 'true'); else a.removeAttribute('aria-current');
  });
  main.querySelectorAll('[data-set-go]').forEach((a) => {
    a.onclick = (e) => {
      e.preventDefault();
      const id = a.dataset.setGo;
      $(`#set-${id}`).scrollIntoView({ block: 'start', behavior: motionOK() ? 'smooth' : 'auto' });
      $(`#set-${id}-title`).focus({ preventScroll: true });
      navTo(id);
    };
  });
  navTo('look');
  const seen = new Map();
  watch?.disconnect();
  watch = new IntersectionObserver((entries) => {
    for (const e of entries) seen.set(e.target.id.slice(4), e.isIntersecting);
    const first = sections.find(([id]) => seen.get(id));
    if (first) navTo(first[0]);
  }, { root: main, rootMargin: '0px 0px -60% 0px' });
  main.querySelectorAll('.set-card').forEach((s) => watch.observe(s));

  // A group of radio buttons is one stop for Tab, and the arrows choose in it.
  main.querySelectorAll('.seg').forEach((seg) => {
    const buttons = [...seg.querySelectorAll('.seg-btn')];
    seg.addEventListener('click', (e) => {
      const b = e.target.closest('.seg-btn');
      if (b) buttons.forEach((o) => { o.setAttribute('aria-checked', String(o === b)); o.tabIndex = o === b ? 0 : -1; });
    });
    seg.addEventListener('keydown', (e) => {
      const by = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[e.key];
      if (!by) return;
      e.preventDefault();
      const next = buttons[(buttons.indexOf(document.activeElement) + by + buttons.length) % buttons.length];
      next.focus();
      next.click();
    });
  });
  for (const name of PREF_ROWS) {
    const attr = `data-pref-${name.toLowerCase()}`;
    main.querySelectorAll(`[${attr}]`).forEach((b) => { b.onclick = () => setPref(name, b.getAttribute(attr)); });
  }
  $('#set-release').onchange = (e) => setPref('release', e.target.value);
  $('#set-shortcuts').onclick = openShortcuts;
  $('#set-reset-dialogs').onclick = resetDialogSizes;

  $('#set-export').onclick = () => download('corral-settings.json', exportSettings());
  $('#set-import').onclick = () => $('#set-import-file').click();
  $('#set-import-file').onchange = async (e) => {
    const file = e.target.files[0];
    e.target.value = '';
    if (!file) return;
    try { parseSettings(await file.text()); } catch (err) { toast(err.message); return; }
    if (!await confirmAction({
      title: `Use the settings in ${file.name}?`,
      note: 'They replace the settings of the same name in this browser. The page then loads again.',
      action: 'Import',
    })) return;
    importSettings(await file.text());
    location.reload();
  };
  $('#set-forget').onclick = async () => {
    if (!await confirmAction({
      title: 'Forget everything Corral remembers in this browser?',
      note: 'Your dashboards, columns, saved views, shortcuts and colours go. No guest is touched, and the server keeps its branding. Export them first if you may want them back.',
      action: 'Forget',
      danger: true,
    })) return;
    forgetSettings();
    location.reload();
  };

  // Live preview: update CSS custom properties and branding on every change.
  const accent = $('#set-accent');
  const title = $('#set-brand-title');
  const emoji = $('#set-brand-emoji');
  const subtitle = $('#set-brand-subtitle');
  const css = $('#set-css');

  const updatePreview = () => {
    document.documentElement.style.setProperty('--accent', accent.value);
    // Accent-2: slightly darkened variant for hover states.
    const hex = accent.value.replace('#', '');
    if (hex.length === 6) {
      const dim = (c) => {
        let v = parseInt(c, 16);
        v = Math.round(v * 0.875);
        return v.toString(16).padStart(2, '0');
      };
      document.documentElement.style.setProperty('--accent-2', '#' + dim(hex.slice(0, 2)) + dim(hex.slice(2, 4)) + dim(hex.slice(4, 6)));
    }
    // Branding.
    const brand = document.querySelector('.brand');
    if (brand) {
      brand.innerHTML = `${emoji.value ? esc(emoji.value) + ' ' : ''}<strong>${esc(title.value || 'Corral')}</strong> <span>${esc(subtitle.value || '')}</span>`;
    }
    // Custom CSS preview.
    if (!themePreview) {
      themePreview = document.createElement('style');
      themePreview.id = 'corral-theme-preview';
      document.head.appendChild(themePreview);
    }
    themePreview.textContent = css.value;
  };

  // Density mode selector.
  main.querySelectorAll('[data-density-mode]').forEach((b) => {
    b.onclick = () => setDensityMode(b.dataset.densityMode);
  });

  // Preset swatches.
  main.querySelectorAll('[data-theme-mode]').forEach((b) => {
    b.onclick = () => setThemeMode(b.dataset.themeMode);
  });

  const onAccentChanged = (val) => {
    setCustomAccent(val);
    updatePreview();
    const isCustom = !!customAccent();
    $('#set-reset-accent').disabled = !isCustom;
    $('#accent-note').textContent = isCustom ? 'Custom accent saved in this browser.' : 'Using server default accent.';
    main.querySelectorAll('.preset').forEach((p) => p.setAttribute('aria-pressed', String(p.dataset.hex === accent.value)));
  };

  main.querySelectorAll('.preset').forEach((b) => {
    b.onclick = () => {
      accent.value = b.dataset.hex;
      onAccentChanged(b.dataset.hex);
    };
  });

  $('#set-reset-accent').onclick = () => {
    accent.value = theme.accent;
    onAccentChanged('');
    toast('Accent reset to server default');
  };

  $('#set-single-keys').onchange = (e) => setSingleKeys(e.target.checked);

  $('#set-reset-workspace').onclick = () => {
    resetWorkspaceLayout();
  };

  accent.oninput = () => onAccentChanged(accent.value);
  title.oninput = updatePreview;
  emoji.oninput = updatePreview;
  subtitle.oninput = updatePreview;

  // Save.
  $('#set-save').onclick = async () => {
    const btn = $('#set-save');
    const st = $('#set-status');
    btn.disabled = true;
    st.textContent = 'Saving…';
    try {
      await sendJSON('/api/theme', {
        accent: accent.value,
        brand_title: title.value,
        brand_emoji: emoji.value,
        brand_subtitle: subtitle.value,
        custom_css: css.value,
      }, 'PUT');
      st.textContent = '✓ Saved';
      st.style.color = 'var(--green)';
      // Remove the preview style — the server will inject the real one on reload.
      if (themePreview) { themePreview.remove(); themePreview = null; }
    } catch (e) {
      st.textContent = `✗ ${e.message}`;
      st.style.color = 'var(--red)';
    }
    btn.disabled = false;
    setTimeout(() => { st.textContent = ''; st.style.color = ''; }, 4000);
  };

  // Reset custom CSS.
  $('#set-reset-css').onclick = () => {
    css.value = '';
    updatePreview();
  };
  css.oninput = () => {
    updatePreview();
    $('#set-reset-css').disabled = !css.value.trim();
  };

  // Apply the current theme's custom CSS as live preview too.
  updatePreview();
}
registerScreen('settings', renderSettings);
