# Vendored browser libraries

Pinned copies so the consoles and the dashboard work offline / air-gapped
(same rationale as the vendored `../alpine.min.js` — see
docs/adr/0004-web-ui-alpinejs-no-build.md).

`MANIFEST.json` is the machine-readable record of the same set: package,
version, upstream URL, SHA-256 and byte count for every third-party browser
asset corral embeds, including `../alpine.min.js`. The table below is the
human-readable view of it; the two must not disagree.

| File | Source |
|---|---|
| `xterm.min.js`, `xterm.min.css` | `@xterm/xterm@5.5.0` |
| `addon-fit.min.js` | `@xterm/addon-fit@0.10.0` |
| `novnc-rfb.esm.js` | `@novnc/novnc@1.4.0` `core/rfb.js`, bundled to a single ES module via jsDelivr `/+esm` |
| `iron-remote-desktop.js` | `@devolutions/iron-remote-desktop@0.12.1` (MIT or Apache-2.0) |
| `iron-remote-desktop-rdp.js` | `@devolutions/iron-remote-desktop-rdp@0.9.0` (MIT or Apache-2.0) |
| `gridstack-all.js`, `gridstack.min.css` | `gridstack@14.0.0` (MIT) |
| `uPlot.iife.min.js`, `uPlot.min.css` | `uplot@1.6.32` (MIT) |
| `../alpine.min.js` | `alpinejs@3.15.12` (per ADR-0004) |

To update, re-download from jsdelivr with the new version pinned:

```sh
curl -fsSLo xterm.min.js      https://cdn.jsdelivr.net/npm/@xterm/xterm@<v>/lib/xterm.min.js
curl -fsSLo xterm.min.css     https://cdn.jsdelivr.net/npm/@xterm/xterm@<v>/css/xterm.min.css
curl -fsSLo addon-fit.min.js  https://cdn.jsdelivr.net/npm/@xterm/addon-fit@<v>/lib/addon-fit.min.js
curl -fsSLo novnc-rfb.esm.js "https://cdn.jsdelivr.net/npm/@novnc/novnc@<v>/core/rfb.js/+esm"
for p in iron-remote-desktop iron-remote-desktop-rdp; do # <v> is different for each
  curl -fsSL "https://registry.npmjs.org/@devolutions/$p/-/$p-<v>.tgz" | tar xzO "package/$p.js" > "$p.js"
done
curl -fsSLo gridstack-all.js  https://cdn.jsdelivr.net/npm/gridstack@<v>/dist/gridstack-all.js
curl -fsSLo gridstack.min.css https://cdn.jsdelivr.net/npm/gridstack@<v>/dist/gridstack.min.css
curl -fsSLo uPlot.iife.min.js https://cdn.jsdelivr.net/npm/uplot@<v>/dist/uPlot.iife.min.js
curl -fsSLo uPlot.min.css     https://cdn.jsdelivr.net/npm/uplot@<v>/dist/uPlot.min.css
```

Then update `MANIFEST.json` in the same commit — new `version`, `url`, `sha256`
(`sha256sum <file>`) and `bytes` (`wc -c <file>`).

The two package names from IronRDP are easy to confuse.
`@devolutions/iron-remote-desktop` is the web component: canvas, mouse, keyboard
and clipboard. `@devolutions/iron-remote-desktop-rdp` is the RDP client that
plugs into it, with IronRDP as WebAssembly inside. Update both together, to
releases of about the same date. The bundles carry no version string of their
own. After an update, open the RDP tab of a Windows guest and of an xrdp guest,
because the unit tests replace both modules with stand-ins.
`../console/rdp.js` loads them.
