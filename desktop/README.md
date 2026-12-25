# Corral desktop client (experimental)

A desktop client for Corral, drawn on the GPU with
[Rune](https://github.com/anomalyco/rune). It uses the HTTP API of
`corral web` ([docs/api.md](../docs/api.md)) and needs nothing else on the
server.

**It is an experiment.** Rune has no release yet and its API changes, so this
client is not part of a Corral release and has no support. The plan for
desktop clients is in [#884](https://github.com/tuna-os/corral/issues/884).

**On GNOME**, use the client in [`gnome/`](gnome/README.md). It has the same
base, looks like a GNOME app, and also runs machines on your own computer.

## What it does

- Dashboards: the overview and each node have widgets that you add, move and
  resize. Keep several dashboards, start from a template, or load one from a
  file.
- Guests: lists with a filter, tags, columns that you choose, saved views, CSV
  export and multiple selection. Each guest has details, usage charts,
  hardware, options, snapshots and the definition.
- The sidebar lists guests by node, namespace, pool or storage. The topology
  page shows which guest is on which machine.
- Actions: create, start, stop, restart, pause, clone, move, tag and delete.
  Each one that stops or removes something asks first.
- Consoles: the graphical display (VNC), the terminal, full screen, a window
  for each guest, and all running displays on one page. With *Resize the guest*
  in Settings, the guest's screen follows the window, if the guest can resize.
- A VDI desktop that nobody uses gives the
  [notice](../docs/vdi.md#idle-time) of the browser before its console closes. Any
  input there cancels it.
- Touch: a finger clicks where it is or moves a cursor, as on a trackpad. A
  bar has the keys that a tablet does not.
- Server: nodes, storage and images, pools, host power, doctor, extensions and
  their pages, desktop pools, tasks and events.
- Settings: colours, text size, row height, motion, the keys that release a
  console, and the server's name and colour. Save them to a file for another
  computer.
- `Ctrl`+`K` opens a palette with every page, guest and action. `node:`,
  `vm:` or `tag=prod` narrows it.

The client connects to the last server when it starts. Turn that off in
Settings, or choose Disconnect.

Clicks, keys and drags follow [client gestures](../docs/client-gestures.md).
That page lists where this client falls short.

## Run it

You need `rustup`. It installs the pinned toolchain by itself.

```sh
corral web --demo --addr 127.0.0.1:8006   # or a real server
cd desktop
cargo run --release
```

On Linux you also need a Vulkan driver and one X11 library. On Debian and
Ubuntu:

```sh
sudo apt install libxkbcommon-x11-0 mesa-vulkan-drivers
```

`mesa-vulkan-drivers` also has a driver that runs on the CPU, for a machine
without a GPU.

Settings are in `corral-desktop/config.json` in your configuration folder. The
token is not in that file. It goes to the credential store of the system, and
each server has its own.

## Keys

`?` shows all shortcuts. Settings turns off the ones that are a single letter.

### In a console

| Keys | Action |
|------|--------|
| Left `Ctrl`+left `Alt`, alone | Give the keyboard back to the client. Settings has other keys. |
| `Ctrl`+`Alt`+`Enter` (`Control`+`Command`+`F` on macOS) | Enter or leave full screen |
| `Ctrl`+`Alt`+`End` | Send `Ctrl`+`Alt`+`Del` |
| `Ctrl`+`Shift`+`C` and `V` (`Cmd` on macOS) | Copy and paste, in a terminal |

Every other key goes to the guest, `Esc` included.

## Work on it

```sh
cargo test
cargo clippy --all-targets
cargo fmt
```

The tests need no server and no GPU. They send clicks and keys through the
toolkit, as a person would.

A debug build can draw a page to a file. It reads from the server in
`CORRAL_SERVER`:

```sh
CORRAL_SERVER=http://127.0.0.1:8006 cargo run -- \
  --snap guests.png --scene guests --size 1280x800 --theme dark
```

`src/scenes.rs` has the names of the scenes. Look at a picture of each page
that you change.

CI runs the commands above when a file in this folder changes.

| File | Contents |
|------|----------|
| `state.rs` | What the client knows, and every action. It runs on the UI thread. |
| `api.rs`, `wire.rs` | HTTP requests and WebSockets. They run on other threads. |
| `vnc.rs`, `term.rs` | Decoders for the display and the terminal |
| `rdp.rs` | Remote Desktop: sign-in, certificate check, picture and input |
| `h264/` | Finds FFmpeg on this computer and decodes video with it. The only `unsafe` code of the apps. |
| `layouts.rs` | The keyboards that a Remote Desktop guest can have |
| `input.rs`, `keys.rs` | What each key becomes, and who gets it |
| `console.rs`, `touch.rs` | One open console, and what fingers on it mean |
| `idle.rs` | The notice before an unused VDI desktop loses its console |
| `boards.rs`, `widgets.rs` | The grid of a dashboard, and what its widgets show |
| `config.rs` | Settings, saved views and dashboards |
| `form.rs`, `create.rs` | Dialogs and their fields |
| `ui/` | The pages |

### Remote Desktop

A guest that offers it has an **RDP** page. The Corral server only passes the
bytes on (`GET /api/rdp/{ns}/{name}`). The encryption runs from this client to
the guest, so the server never sees the password.

- A guest signs its own certificate, so no authority can confirm it. The client
  shows its SHA-256 fingerprint the first time, and warns when it changes. It
  sends the password only after a person accepts the certificate.
- The settings file keeps the user name and the fingerprint. It never has the
  password, and an export has none of the three.
- **Clipboard**: text and pictures. What the guest copies waits here until a
  person chooses *Copy the guest's clipboard*. The guest gets this computer's
  clipboard only through *Send the clipboard*, once for each click. When there
  is text and a picture, the text goes. A very large picture of the guest (more
  than 64 MiB as a bitmap, about 16 megapixels, or 32 MiB as a PNG) does not
  arrive, and then there is nothing to copy. Unit tests cover pictures; nobody
  has tried them with a guest yet.
- **Shared folder**: off unless a person types a path at sign-in, and never
  remembered. The guest can read, change and delete everything in it. The client
  refuses `/`, the home folder and the folders above it. Links that lead out of
  the folder do not open.
- **Sound**: on unless a person turns it off for that guest.
- **Keyboard**: choose the one that the guest has. If it is not in the list,
  *send characters* works in most programs, but not in all.

For a VM with Corral's own display, the client also shows H.264 if this
computer has FFmpeg's libavcodec. It has no codec of its own. See
[H.264](../display/README.md#h264).

Sound needs the ALSA headers to build on Linux (`sudo apt install
libasound2-dev`). To build without it: `cargo build --no-default-features`.

To test against a guest, run a server that reaches it, and then:

```sh
RDP_URL=http://127.0.0.1:8006/api/rdp/NAMESPACE/NAME RDP_USER=… RDP_PASSWORD=… \
  cargo test real_guest -- --ignored --nocapture
```

The test types text into the guest, so use one that you can throw away.

### Move to a newer Rune

1. Change `rev` for `rune` **and** `rune-kit` in `Cargo.toml` to the same
   commit. With two different ones, Cargo builds two copies.
2. Copy the channel from Rune's `rust-toolchain.toml`.
3. Run the tests, and look at the pages again.

## Limits

- Linux with X11 is the only system where somebody has run it. It has a macOS
  and a Windows path in the code that nobody has tried.
- The tests by hand used a local QEMU server and demo data. Nobody has tried a
  KubeVirt or an Incus server.
- Remote Desktop: nobody has tried a Windows guest, only xrdp and FreeRDP on
  Linux. It signs in with NTLM or over plain TLS. `DOMAIN\user` is sent, but a
  domain that allows only Kerberos refuses it. The clipboard carries no
  files. A client on Windows cannot share a folder.
- The client has no web version.
- A display with a VNC password does not open.
- On the VNC console, Paste as text assumes that the guest has a US keyboard.
- Tests send touches through the toolkit. Nobody has used a real touch screen.
- The key bar has no button for the on-screen keyboard, because Rune has no
  call for it on a desktop. Open the system's own.
- A dashboard from the web dashboard and one from this client are stored
  apart. Use Export and Import to move one.
