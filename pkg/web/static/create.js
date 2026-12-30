// Create VM and Create CT dialogs, the OS wizard and the build-log viewer.

import { api, sendJSON } from './api.js';
import { refresh } from './refresh.js';
import { icon } from './icons.js';
import { state } from './state.js';
import { confirmAction } from './ui/ask.js';
import { $, esc, toast } from './ui/dom.js';
import { setOptions } from './ui/select.js';

// ── Create dialog ─────────────────────────────────────────────────

// openCreateDialog opens the Create VM dialog. With `catalogImage` or
// `pvcSource` it opens the full form with that source chosen, which is what a
// context menu's "Create VM from …" asks for. Both lists load asynchronously,
// so the choice is applied when its options arrive, not before; setting it
// earlier matched no option and the dialog showed the first one instead.
// Disks in two namespaces can share a name, so a disk comes with its own.
// Resolves once the requested list has loaded.
export function openCreateDialog({ catalogImage = '', pvcSource = '', pvcNamespace = '' } = {}) {
  const catalogLoaded = loadCatalog(catalogImage);
  const srcType = document.querySelector('[name=sourceType]');
  if (srcType) srcType.value = pvcSource ? 'pvc' : 'catalog';
  const nsInput = document.querySelector('#create-form [name=namespace]');
  if (nsInput && !nsInput.value) nsInput.value = state.caps.defaultNamespace || '';
  const pvcLoaded = updateSourceFields(pvcSource, pvcNamespace);
  wizardReset();
  if (catalogImage || pvcSource) {
    $('#wizard-simple').hidden = true;
    $('#create-form').hidden = false;
  }
  $('#create-dialog').showModal();
  return pvcSource ? pvcLoaded : catalogLoaded;
}

$('#btn-create').onclick = () => { openCreateDialog(); };
$('#btn-cancel').onclick = () => $('#create-dialog').close();

// ── Create CT dialog (#50) — a separate button + form, not a toggle on the
// VM dialog, per PVE's own two-button Create VM / Create CT pattern. ──────

$('#btn-create-ct').onclick = () => $('#ct-create-dialog').showModal();
$('#ct-btn-cancel').onclick = () => $('#ct-create-dialog').close();

$('#ct-create-form').onsubmit = async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const body = {
    name: f.get('name'),
    image: f.get('image'),
    namespace: f.get('namespace') || '',
    storageClass: f.get('storageClass') || '',
    cpu: parseInt(f.get('cpu'), 10) || 1,
    mem: f.get('mem') || '512Mi',
    disk: f.get('disk') || '5Gi',
    privileged: !!f.get('privileged'),
  };
  try {
    await sendJSON('/api/cts', body);
    $('#ct-create-dialog').close();
    e.target.reset();
    toast(`Container ${body.name} created`);
    refresh(true);
  } catch (err) {
    toast(`Create failed: ${err.message}`);
  }
};

// ── Simple wizard: OS cards → name + size → create ────────────────

// Memory and disk are in GiB. sizeUnit says how the target spells that.
const WIZ_SIZES = {
  s: { cpu: 1, mem: 2, disk: 15 },
  m: { cpu: 2, mem: 4, disk: 20 },
  l: { cpu: 4, mem: 8, disk: 40 },
};

// KubeVirt takes Kubernetes quantities; libvirt, among others, refuses Gi.
const sizeUnit = () => (selectedCreateBackend() === 'kubevirt' ? 'Gi' : 'G');

// showSizeDefaults spells the default sizes for the selected target. Setting
// defaultValue leaves alone a field the user has typed in.
function showSizeDefaults() {
  const unit = sizeUnit();
  document.querySelector('#create-form [name=mem]').defaultValue = `4${unit}`;
  document.querySelector('#create-form [name=disk]').defaultValue = `20${unit}`;
  $('#wiz-sizes').querySelectorAll('.wiz-size').forEach((card) => {
    const { cpu, mem, disk } = WIZ_SIZES[card.dataset.size];
    card.querySelector('span').textContent = `${cpu} vCPU · ${mem}${unit} · ${disk}${unit} disk`;
  });
}
let wizImages = [];   // catalog entries + bootc entries (kind: 'bootc')
let wizSelected = null;
let wizFilter = 'all';
let wizSearch = '';
// '' for any desktop, NO_DESKTOP, or a desktop's name. Only the bootc catalog
// says which desktop an image has, so any other choice shows only that catalog.
let wizDesktop = '';
const NO_DESKTOP = '-';

// A distro logo from simple-icons, falling back to a letter badge.
// (The badge swap is wired up post-render — see wizBindLogoFallbacks.)
function wizLogo(entry) {
  const letter = esc((entry.name || '?')[0].toUpperCase());
  if (!entry.logo) return `<span class="wiz-badge">${letter}</span>`;
  return `<img class="wiz-logo" data-letter="${letter}" loading="lazy" src="https://cdn.simpleicons.org/${esc(entry.logo)}" alt="">`;
}

function wizBindLogoFallbacks(root) {
  root.querySelectorAll('img.wiz-logo').forEach((img) => {
    img.onerror = () => {
      const span = document.createElement('span');
      span.className = 'wiz-badge';
      span.textContent = img.dataset.letter || '?';
      img.replaceWith(span);
    };
  });
}

async function wizardLoad() {
  let imgs = [];
  try { imgs = await api('/api/images'); } catch { /* cards stay empty */ }
  wizImages = imgs.map((i) => ({ ...i, kind: i.url ? 'import' : i.iso ? 'iso' : 'server' }));
  if (state.caps.bootc) {
    $('#wiz-filters [data-filter="bootc"]').hidden = false;
    let bimgs = [];
    try { bimgs = await api('/api/images?type=bootc'); } catch { /* none */ }
    wizImages = wizImages.concat(bimgs.map((b) => ({ ...b, variant: 'bootc', kind: 'bootc' })));
  }
  wizardFillDesktops();
  wizardRenderCards();
}

function wizardFillDesktops() {
  const bootc = wizImages.filter((i) => i.kind === 'bootc');
  const names = [...new Set(bootc.map((i) => i.desktop).filter(Boolean))]
    .sort((a, b) => a.localeCompare(b));
  const option = (value, label) => `<option value="${esc(value)}"${value === wizDesktop ? ' selected' : ''}>${esc(label)}</option>`;
  if (wizDesktop && wizDesktop !== NO_DESKTOP && !names.includes(wizDesktop)) wizDesktop = '';
  $('#wiz-desktop').innerHTML = option('', 'Any desktop') + names.map((n) => option(n, n)).join('')
    + option(NO_DESKTOP, 'No desktop');
}

// wizardMatches says whether the wizard shows an entry: its kind, every word
// of the search in the text of its card, and its desktop.
function wizardMatches(i) {
  if (wizFilter !== 'all' && i.variant !== wizFilter) return false;
  if (wizDesktop && wizardDesktopShown() && (i.kind !== 'bootc' || (i.desktop || NO_DESKTOP) !== wizDesktop)) return false;
  const text = [i.name, i.description, i.source, i.publisher, i.desktop, i.base, ...wizNotes(i)].join(' ').toLowerCase();
  return wizSearch.toLowerCase().split(/\s+/).every((word) => text.includes(word));
}

// The desktop choice says nothing about servers, appliances or ISOs.
function wizardDesktopShown() {
  return wizImages.some((i) => i.kind === 'bootc') && (wizFilter === 'all' || wizFilter === 'bootc');
}

// What to know before picking a bootc image.
function wizNotes(i) {
  const arches = i.architectures || [];
  return [
    i.experimental && 'experimental',
    i.madeFor && `for ${i.madeFor}`,
    arches.length === 1 && arches[0] !== 'amd64' && `${arches[0]} only`,
    i.stale && 'no recent build',
  ].filter(Boolean);
}

function wizPills(i) {
  if (i.custom) return '<span class="pill">custom</span>';
  if (i.kind !== 'bootc') return i.iso ? '<span class="pill">installer</span>' : '';
  return `<span class="wiz-pills"><span class="pill mid">bootc</span>${
    [i.desktop, i.base].filter(Boolean).map((t) => `<span class="pill">${esc(t)}</span>`).join('')}${
    wizNotes(i).map((t) => `<span class="pill bad">${esc(t)}</span>`).join('')}</span>`;
}

// Where to read more about a bootc image. The dashboard links there and loads
// nothing from it.
function wizMore(i) {
  if (!i.page?.startsWith('https://bootables.org/')) return '';
  return `<a href="${esc(i.page)}" target="_blank" rel="noopener noreferrer">More on bootables.org</a>`;
}

function wizardRenderCards() {
  const grid = $('#wiz-cards');
  const shown = wizImages.filter(wizardMatches);
  $('#wiz-desktop').hidden = !wizardDesktopShown();
  $('#wiz-count').textContent = shown.length === wizImages.length ? `${shown.length} images` : `${shown.length} of ${wizImages.length} images`;
  const cards = shown.map((i, n) => `
    <div class="wiz-card" data-wiz="${n}">
      ${i.custom ? `<button class="chip-x wiz-rmsrc" data-rmsrc="${esc(i.name)}" title="Remove custom source">×</button>` : ''}
      ${wizLogo(i)}
      <strong>${esc(i.name)}</strong>
      <span class="muted">${esc(i.description || '')}</span>
      ${wizPills(i)}
    </div>`).join('');
  // Windows 11 / Server action card (switches to the Windows create form).
  // Windows creation is KubeVirt-only, so the card is for KubeVirt targets.
  const winCard = selectedCreateBackend() !== 'kubevirt' ? '' : `<div class="wiz-card" id="wiz-windows">
      <span class="wiz-badge">W</span>
      <strong>Windows 11 / Server</strong>
      <span class="muted">UEFI + TPM + VirtIO + autounattend</span>
      <span class="pill">installer</span>
    </div>`;
  // An always-present "add your own" card.
  const addCard = `<div class="wiz-card wiz-add" id="wiz-add-src">
      <span class="wiz-add-plus">${icon('plus')}</span>
      <strong>Add source</strong>
      <span class="muted">your own image or ISO URL</span>
    </div>`;
  grid.innerHTML = cards + winCard + addCard;
  wizBindLogoFallbacks(grid);
  grid.querySelectorAll('[data-wiz]').forEach((card) => {
    card.onclick = (e) => {
      if (e.target.closest('.wiz-rmsrc')) return; // handled below
      wizSelected = shown[parseInt(card.dataset.wiz, 10)];
      $('#wiz-selected').innerHTML = `${wizLogo(wizSelected)} <strong>${esc(wizSelected.name)}</strong>
        <span class="muted">${esc(wizSelected.description || '')}</span>
        ${wizSelected.kind === 'bootc' ? `${wizPills(wizSelected)} <code>${esc(wizSelected.image)}</code> ${wizMore(wizSelected)}` : ''}`;
      wizBindLogoFallbacks($('#wiz-selected'));
      $('#wiz-step-1').hidden = true;
      $('#wiz-step-2').hidden = false;
      $('#wiz-back').hidden = false;
      $('#wiz-create').hidden = false;
      $('#wiz-name').focus();
    };
  });
  grid.querySelectorAll('[data-rmsrc]').forEach((b) => {
    b.onclick = async (e) => {
      e.stopPropagation();
      if (!await confirmAction({ title: `Remove the source "${b.dataset.rmsrc}"?`, note: 'Guests made from it are not touched.', action: 'Remove', danger: true })) return;
      try { await api(`/api/sources/${encodeURIComponent(b.dataset.rmsrc)}`, { method: 'DELETE' }); }
      catch (err) { toast(err.message); return; }
      wizardLoad();
    };
  });
  const winBtn = $('#wiz-windows');
  if (winBtn) {
    winBtn.onclick = () => {
      $('#wizard-simple').hidden = true;
      $('#create-form').hidden = false;
      const srcType = document.querySelector('#create-form [name=sourceType]');
      if (srcType) srcType.value = 'windows';
      updateSourceFields();
    };
  }
  $('#wiz-add-src').onclick = addCustomSource;
}

// addCustomSource prompts for a name/kind/URI, persists it (ConfigMap), and
// reloads the wizard so the new card appears alongside the catalog.
async function addCustomSource() {
  const src = await sourceDialog();
  if (!src) return;
  try {
    await sendJSON('/api/sources', src);
  } catch (e) { toast(e.message); return; }
  toast(`Added source "${src.name}"`);
  wizardLoad();
}

function sourceDialog() {
  return new Promise((resolve) => {
    const dlg = document.createElement('dialog');
    dlg.className = 'pick-dialog';
    dlg.innerHTML = `
      <h3>Add a custom source</h3>
      <label>Name <input id="src-name" placeholder="my-image" autofocus></label>
      <label>Kind
        <select id="src-kind">
          <option value="containerDisk">Container image (boots directly)</option>
          <option value="url">Disk image URL (qcow2/raw, imported)</option>
          <option value="iso">Installer ISO URL</option>
        </select>
      </label>
      <label id="src-uri-l">URI <input id="src-uri" placeholder="ghcr.io/me/image:tag"></label>
      <label>Description <input id="src-desc" placeholder="optional"></label>
      <div class="pick-actions">
        <button class="btn" value="cancel">Cancel</button>
        <button class="btn primary" id="src-go">${icon('plus')} Add</button>
      </div>`;
    document.body.appendChild(dlg);
    const finish = (val) => { dlg.close(); dlg.remove(); resolve(val); };
    const ph = { containerDisk: 'ghcr.io/me/image:tag', url: 'https://…/disk.qcow2', iso: 'https://…/installer.iso' };
    dlg.querySelector('#src-kind').onchange = (e) => { dlg.querySelector('#src-uri').placeholder = ph[e.target.value]; };
    dlg.querySelector('[value="cancel"]').onclick = () => finish(null);
    dlg.querySelector('#src-go').onclick = () => {
      const name = dlg.querySelector('#src-name').value.trim();
      const uri = dlg.querySelector('#src-uri').value.trim();
      if (!name || !uri) { toast('Name and URI are required'); return; }
      finish({
        name, uri,
        kind: dlg.querySelector('#src-kind').value,
        description: dlg.querySelector('#src-desc').value.trim(),
      });
    };
    dlg.addEventListener('cancel', () => finish(null));
    dlg.showModal();
  });
}

function wizardReset() {
  wizSelected = null;
  $('#wizard-simple').hidden = false;
  $('#create-form').hidden = true;
  $('#wiz-step-1').hidden = false;
  $('#wiz-step-2').hidden = true;
  $('#wiz-back').hidden = true;
  $('#wiz-create').hidden = true;
  wizardLoad();
}

$('#wiz-filters').querySelectorAll('.wiz-chip').forEach((chip) => {
  chip.onclick = () => {
    wizFilter = chip.dataset.filter;
    $('#wiz-filters').querySelectorAll('.wiz-chip').forEach((c) => c.classList.toggle('active', c === chip));
    wizardRenderCards();
  };
});
$('#wiz-search').oninput = (e) => { wizSearch = e.target.value.trim(); wizardRenderCards(); };
$('#wiz-desktop').onchange = (e) => { wizDesktop = e.target.value; wizardRenderCards(); };
$('#wiz-sizes').querySelectorAll('.wiz-size').forEach((sz) => {
  sz.onclick = () => $('#wiz-sizes').querySelectorAll('.wiz-size')
    .forEach((c) => c.classList.toggle('selected', c === sz));
});
$('#wiz-back').onclick = () => {
  $('#wiz-step-1').hidden = false;
  $('#wiz-step-2').hidden = true;
  $('#wiz-back').hidden = true;
  $('#wiz-create').hidden = true;
};
$('#wiz-cancel').onclick = () => $('#create-dialog').close();
$('#wiz-advanced').onclick = () => {
  $('#wizard-simple').hidden = true;
  $('#create-form').hidden = false;
};
$('#btn-simple').onclick = () => {
  $('#create-form').hidden = true;
  $('#wizard-simple').hidden = false;
};

$('#wiz-create').onclick = async () => {
  const name = $('#wiz-name').value.trim();
  if (!name || !wizSelected) { toast('Pick a name'); return; }
  const size = WIZ_SIZES[$('#wiz-sizes .selected')?.dataset.size || 'm'];
  const body = {
    name,
    namespace: state.caps.defaultNamespace || '',
    cpu: size.cpu, mem: `${size.mem}${sizeUnit()}`, disk: `${size.disk}${sizeUnit()}`,
    sshKey: $('#wiz-sshkey').value.trim(),
  };
  if (wizSelected.kind === 'bootc') body.bootc = wizSelected.image;
  else body.image = wizSelected.name;
  $('#wiz-create').disabled = true;
  try {
    const res = await sendJSON('/api/vms', body);
    $('#create-dialog').close();
    $('#wiz-name').value = '';
    if (res.task) watchBuild(res.task, name);
    refresh();
  } catch (err) {
    toast(`Create failed: ${err.message}`);
  }
  $('#wiz-create').disabled = false;
};
$('#btn-build-close').onclick = () => $('#build-dialog').close();

const SOURCE_HINTS = {
  containerDisk: 'quay.io/containerdisks/fedora:42',
  import: 'https://cloud-images.example/jammy.qcow2',
  iso: 'https://example.com/installer.iso',
  bootc: 'quay.io/centos-bootc/centos-bootc:stream9',
  windows: 'https://example.com/Win11_x64.iso (or pick a preset ↓)',
  pvc: 'existing-pvc-name',
};

async function loadCatalog(want = '') {
  let imgs;
  try { imgs = await api('/api/images'); } catch { imgs = []; }
  const sel = document.querySelector('[name=catalogImage]');
  // Catalog entries boot three ways; flag the slower ones so there are no surprises.
  const kindTag = (i) => (i.url ? ' [imports via CDI]' : i.iso ? ' [installer ISO]' : '');
  if (sel) setOptions(sel, imgs.map((i) => `<option value="${esc(i.name)}">${esc(i.name)} — ${esc(i.description)}${kindTag(i)}</option>`).join(''), want);

  // Bootc image suggestions (datalist on the source field) when the plugin is on.
  if (state.caps.bootc) {
    let bimgs;
    try { bimgs = await api('/api/images?type=bootc'); } catch { bimgs = []; }
    const dl = $('#bootc-catalog');
    if (dl) dl.innerHTML = bimgs.map((b) => `<option value="${esc(b.image)}">${esc([b.name, b.description, ...wizNotes(b)].join(' — '))}</option>`).join('');
  }
}

const CREATE_HINTS = {
  iso: 'The installer ISO boots with a blank disk — finish the install in the Console tab.',
  bootc: 'The SSH key is baked into the built disk. Bootc builds take a few minutes — a live build log opens after submit.',
  windows: 'UEFI + TPM + Hyper-V tuned, with the virtio-win driver CD-ROM attached. After boot, in Setup click “Load driver” → the virtio CD-ROM. Provide a Windows installer ISO URL, or pick an ISO that is already in the cluster.',
  pvc: 'Boots an existing disk as-is; cloud-init does not run again. The VM goes in the namespace of the disk.',
  template: 'Clones an existing golden image template into a new VM in the template’s namespace.',
};
const DEFAULT_HINT = 'Cloud-init VMs get your SSH key and Tailscale auth key (if configured) automatically.';

// isLocalTarget: the create form is aimed at this host's QEMU, not the
// cluster (#91 Phase 3). Local supports installer ISO / qcow2 sources only
// (no cloud-init, no cluster fields).
function selectedCreateBackend() {
  const select = document.querySelector('#create-form [name=target]');
  return select?.selectedOptions[0]?.dataset.backend || (select?.value === 'local' ? 'qemu' : 'kubevirt');
}

function isLocalTarget() {
  return selectedCreateBackend() === 'qemu';
}

// updateSourceFields shows the fields for the chosen source type. For an
// existing disk it also reloads the disk list, choosing `pvcWant` in namespace
// `pvcNamespace` if listed, and returns that load.
function updateSourceFields(pvcWant = '', pvcNamespace = '') {
  const backend = selectedCreateBackend();
  const local = backend === 'qemu';
  const fileBacked = backend === 'qemu' || backend === 'libvirt' || backend === 'talos';
  const kube = backend === 'kubevirt';
  showSizeDefaults();
  const srcSel = document.querySelector('[name=sourceType]');
  // File-backed hypervisors accept ISO/qcow2; Incus accepts image aliases;
  // the full source catalog is available only to KubeVirt.
  for (const opt of srcSel.options) {
    opt.hidden = fileBacked
      ? opt.value !== 'iso' && opt.value !== 'import'
      : backend === 'incus' && opt.value !== 'containerDisk' && opt.value !== 'import';
  }
  if (fileBacked && srcSel.value !== 'iso' && srcSel.value !== 'import') srcSel.value = 'iso';
  if (backend === 'incus' && srcSel.value !== 'containerDisk' && srcSel.value !== 'import') srcSel.value = 'containerDisk';
  // Cluster-only fields disappear for a local VM.
  for (const sel of ['#create-form [name=namespace]', '#create-form [name=node]',
    '#create-form [name=instancetype]', '#create-form [name=preference]',
    '#create-form [name=cloudInit]', '#sshkey-field input']) {
    const el = document.querySelector(sel);
    // Talos takes the guest seed too, but none of the cluster placement.
    const seed = backend === 'talos' && /cloudInit|sshkey/.test(sel);
    if (el) el.closest('label').hidden = !kube && !seed;
  }

  const type = srcSel.value;
  // A VM can only use a disk or template in its own namespace, so that decides.
  if (type === 'pvc' || type === 'template') document.querySelector('#create-form [name=namespace]').closest('label').hidden = true;
  $('#catalog-field').hidden = type !== 'catalog';
  $('#source-field').hidden = type === 'catalog' || type === 'pvc' || type === 'template';
  $('#pvc-source-field').hidden = type !== 'pvc';
  $('#template-source-field').hidden = type !== 'template';
  // A clone is the template as it stands: sizing, SSH key and the advanced
  // options do not apply, and the request does not carry them.
  $('#sizing-row').hidden = type === 'template';
  $('#advanced-fields').hidden = type === 'template';
  if (type === 'template') $('#sshkey-field').hidden = true;
  $('#windows-iso-pvc-field').hidden = type !== 'windows';
  $('#windows-virtio-field').hidden = type !== 'windows';
  $('#windows-unattended-field').hidden = type !== 'windows';
  $('#create-hint').textContent = backend === 'talos'
    ? 'Talos VM. Source can be a URL (downloaded once, then uploaded to the content library) or the name of a file already in the library. The VM is created stopped.'
    : fileBacked
    ? `${backend} VM. Source can be a path on the Corral web host or a URL (downloaded once, then cached). Cloud-init is not yet unified for this backend.`
    : backend === 'incus'
      ? 'Enter an Incus image alias such as images:ubuntu/24.04. Corral creates a virtual-machine instance on this remote.'
      : (CREATE_HINTS[type] || DEFAULT_HINT);
  if (fileBacked) {
    const srcInput = document.querySelector('[name=source]');
    if (srcInput) {
      const onHost = backend === 'talos' ? 'library-file' : '/path/on/this/host';
      srcInput.placeholder = type === 'iso'
        ? `${onHost}.iso or https://…/installer.iso`
        : `${onHost}.qcow2 or https://…/image.qcow2`;
      srcInput.removeAttribute('list');
    }
    return Promise.resolve();
  }
  const src = document.querySelector('[name=source]');
  if (src) {
    src.placeholder = SOURCE_HINTS[type] || '';
    // Bootc and Windows get catalog suggestions; other types are free-form.
    if (type === 'bootc') src.setAttribute('list', 'bootc-catalog');
    else if (type === 'windows') src.setAttribute('list', 'windows-iso-catalog');
    else src.removeAttribute('list');
  }
  if (type === 'pvc') return loadPVCSources(pvcWant, pvcNamespace);
  if (type === 'template') { loadTemplateSources(); return Promise.resolve(); }
  if (type === 'windows') return loadWindowsISOs();
  return Promise.resolve();
}

// The backends the form can create on, from /api/contexts, with the server's
// default selected. Called once at boot, after the capabilities are known.
export async function loadCreateTargets() {
  const select = document.querySelector('#create-form [name=target]');
  if (!select) return;
  try {
    const result = await api('/api/contexts');
    const targets = result.contexts || [];
    select.innerHTML = targets.map((c) => `<option value="${esc(c.name)}" data-backend="${esc(c.backend)}" data-context="${esc(c.context || '')}" ${c.name === result.default ? 'selected' : ''}>${esc(c.name)} · ${esc(c.backend)}${c.context ? ` · ${esc(c.context)}` : ''}</option>`).join('');
  } catch {
    select.innerHTML = '<option value="cluster" data-backend="kubevirt">cluster · kubevirt</option>';
  }
  updateSourceFields();
  wizardRenderCards(); // the Windows card depends on the default target
}

// The KubeVirt instance types and preferences the form offers.
export async function loadInstanceTypes() {
  let d;
  try { d = await api('/api/instancetypes'); } catch { return; }
  const fill = (sel, items, head) => {
    const el = document.querySelector(sel);
    if (!el) return;
    el.innerHTML = `<option value="">${head}</option>` +
      (items || []).map((n) => `<option value="${esc(n)}">${esc(n)}</option>`).join('');
  };
  fill('[name=instancetype]', d.instancetypes, '— manual CPU/mem —');
  fill('[name=preference]', d.preferences, '(none)');
}

// Populates the "Existing PVC" dropdown from the DataVolume/ISO library
// (#49) — includes uploaded ISOs and imported images, not just a free-text
// PVC name. Ready-only (Succeeded) entries, since anything still importing
// isn't bootable yet.
async function loadPVCSources(want = '', namespace = '') {
  const sel = document.querySelector('[name=pvcSource]');
  if (!sel) return;
  let dvs;
  try { dvs = await api('/api/datavolumes'); } catch { dvs = []; }
  const ready = dvs.filter((d) => d.phase === 'Succeeded');
  setOptions(sel, ready.length
    ? ready.map((d) => `<option value="${esc(d.name)}" data-namespace="${esc(d.namespace)}"${d.name === want && d.namespace === namespace ? ' selected' : ''}>${esc(d.name)} (${esc(d.size || '?')}, ${esc(d.namespace)})</option>`).join('')
    : `<option value="">— no ready images in the library, use Import/Upload first —</option>`);
}

// Populates the "Golden image template" dropdown from the template VMs of the
// selected target. state.vms spans every context and backend, and a clone is
// made in the target it is sent to, so another target's templates are left out.
function loadTemplateSources() {
  const sel = document.querySelector('[name=templateSource]');
  if (!sel) return;
  const target = document.querySelector('#create-form [name=target]')?.selectedOptions[0];
  const context = target?.dataset.context || '';
  const templates = (state.vms || []).filter((v) => v.isTemplate && v.backend === 'kubevirt'
    && (v.context || '') === context);
  setOptions(sel, templates.length
    ? templates.map((t) => `<option value="${esc(t.name)}" data-namespace="${esc(t.namespace || '')}">${esc(t.name)}${t.namespace ? ` (${esc(t.namespace)})` : ''}</option>`).join('')
    : `<option value="">— no golden image templates yet (mark a VM as template first) —</option>`);
}

// Populates the Windows installer dropdown with the ready volumes of the
// library (an uploaded or imported ISO). Its first option keeps the URL
// import, which the Source field then supplies.
async function loadWindowsISOs() {
  const sel = document.querySelector('[name=windowsIsoPvc]');
  if (!sel) return;
  let dvs;
  try { dvs = await api('/api/datavolumes'); } catch { dvs = []; }
  const ready = dvs.filter((d) => d.phase === 'Succeeded');
  setOptions(sel, '<option value="">— import from the URL above —</option>' +
    ready.map((d) => `<option value="${esc(d.name)}" data-namespace="${esc(d.namespace)}">${esc(d.name)} (${esc(d.size || '?')}, ${esc(d.namespace)})</option>`).join(''));
}

document.querySelector('[name=sourceType]').onchange = () => { updateSourceFields(); };
document.querySelector('#create-form [name=target]').onchange = () => { updateSourceFields(); wizardRenderCards(); };

$('#create-form').onsubmit = async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const body = {
    name: f.get('name'),
    target: f.get('target'),
    namespace: f.get('namespace'),
    node: f.get('node'),
    cpu: parseInt(f.get('cpu'), 10) || 2,
    mem: f.get('mem'),
    disk: f.get('disk'),
    cloudInit: f.get('cloudInit') || '',
    instancetype: f.get('instancetype') || '',
    preference: f.get('preference') || '',
  };
  const src = f.get('source');
  const type = f.get('sourceType');
  if (selectedCreateBackend() === 'qemu') {
    // Local QEMU VM (#91 Phase 3): lean payload, ISO or qcow2 only.
    const local = { name: body.name, target: body.target, cpu: body.cpu, mem: body.mem, disk: body.disk };
    if (type === 'import') local.import = src; else local.iso = src;
    try {
      const res = await sendJSON('/api/vms', local);
      $('#create-dialog').close();
      e.target.reset();
      if (res.status === 'downloading') toast(`Downloading image for ${local.name} — progress in the Tasks panel`);
      refresh();
    } catch (err) {
      toast(`Create failed: ${err.message}`);
    }
    return;
  }
  body.sshKey = f.get('sshKey') || ''; // key or GitHub username, any source type
  if (type === 'catalog') body.image = f.get('catalogImage');
  else if (type === 'containerDisk') body.containerDisk = src;
  else if (type === 'import') body.import = src;
  else if (type === 'iso') body.iso = src;
  else if (type === 'bootc') body.bootc = src;
  else if (type === 'windows') {
    body.windows = true;
    body.unattended = document.querySelector('#create-form [name=unattended]').checked;
    const virtioImage = (f.get('virtioImage') || '').trim();
    if (virtioImage) body.virtioImage = virtioImage;
    const isoPvc = document.querySelector('[name=windowsIsoPvc]');
    if (isoPvc?.value) {
      // An existing ISO is used where it is, so the VM goes in its namespace.
      body.isoPvc = isoPvc.value;
      const ns = isoPvc.selectedOptions[0]?.dataset.namespace;
      if (ns) body.namespace = ns;
    } else {
      body.iso = src;
    }
  } else if (type === 'template') {
    const tmplSel = document.querySelector('[name=templateSource]');
    const tmpl = f.get('templateSource') || '';
    if (!tmpl) { toast('Pick a golden image template first'); return; }
    body.template = tmpl;
    // Only the template, its namespace and the target go: a clone takes
    // nothing else, and the server refuses a request that says otherwise.
    for (const k of ['cpu', 'mem', 'disk', 'node', 'cloudInit', 'instancetype', 'preference', 'sshKey']) delete body[k];
    const ns = tmplSel?.selectedOptions[0]?.dataset.namespace;
    if (ns) body.namespace = ns; else delete body.namespace;
  } else {
    body.pvc = f.get('pvcSource') || src; // pvc: prefer the library dropdown, fall back to free text
    const disk = document.querySelector('[name=pvcSource]').selectedOptions[0];
    if (disk?.dataset.namespace) body.namespace = disk.dataset.namespace;
  }

  try {
    const res = await sendJSON('/api/vms', body);
    $('#create-dialog').close();
    e.target.reset();
    if (res.task) watchBuild(res.task, body.name);
    refresh();
  } catch (err) {
    toast(`Create failed: ${err.message}`);
  }
};

// Poll a bootc build task, streaming its log into the build dialog. There is
// one dialog, and the newest task has it. An older one reports with a toast.
let shownTask = null;
export function watchBuild(taskID, vmName, opts = {}) {
  const dlg = $('#build-dialog');
  const log = $('#build-log');
  const title = $('#build-title');
  const titleRun = opts.titleRun || `Building bootc disk for ${vmName}…`;
  const titleDone = opts.titleDone || `✅ ${vmName} ready`;
  const titleFail = opts.titleFail || `❌ Build failed`;
  title.textContent = titleRun;
  log.textContent = '';
  if (!dlg.open) dlg.showModal();
  shownTask = taskID;
  const show = (text, heading) => {
    if (shownTask !== taskID) { if (heading) toast(heading); return; }
    log.textContent = text;
    log.scrollTop = log.scrollHeight;
    if (heading) title.textContent = heading;
  };

  const timer = setInterval(async () => {
    let t;
    try { t = await api(`/api/tasks/${taskID}`); } catch (e) {
      if (e.status !== 404) return; // a short fault does not end the task
      clearInterval(timer);
      show(`${log.textContent}\nThe server no longer knows this task. It may have restarted.`, `⚠️ Lost track of ${vmName}`);
      refresh();
      return;
    }
    if (t.status === 'done') {
      clearInterval(timer);
      show(t.log, titleDone);
      refresh();
      if (opts.onDone) opts.onDone();
    } else if (t.status === 'error') {
      clearInterval(timer);
      show(`${t.log}\n${t.error}`, titleFail);
    } else show(t.log);
  }, 2000);
}