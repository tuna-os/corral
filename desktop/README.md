# Corral desktop client (experimental)

A desktop client for Corral, drawn on the GPU with
[Rune](https://github.com/anomalyco/rune). It uses the HTTP API of
`corral web` ([docs/api.md](../docs/api.md)) and needs nothing else on the
server.

**It is an experiment.** Rune has no release yet and its API changes, so this
client is not part of a Corral release and has no support. The plan for
desktop clients is in [#884](https://github.com/tuna-os/corral/issues/884).

## What it does

- Guests: overview, lists with filter and multiple selection, details, usage
  charts, hardware, options, snapshots and the definition.
- Actions: create, start, stop, restart, pause, clone, move, tag and delete.
  Each one that stops or removes something asks first.
- Consoles: the graphical display (VNC), the terminal, full screen, and all
  running displays on one page.
- Server: nodes, storage and images, pools, doctor, extensions, desktop pools
  and tasks.
- `Ctrl`+`K` opens a palette with every page, guest and action.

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

## Keys in a console

| Keys | Action |
|------|--------|
| Left `Ctrl`+left `Alt`, alone | Give the keyboard back to the client |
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

CI does not build this folder. It would download and compile a second
toolchain for an experiment. Run the commands above before you push.

| File | Contents |
|------|----------|
| `state.rs` | What the client knows, and every action. It runs on the UI thread. |
| `api.rs`, `wire.rs` | HTTP requests and WebSockets. They run on other threads. |
| `vnc.rs`, `term.rs` | Decoders for the display and the terminal |
| `input.rs`, `keys.rs` | What each key becomes, and who gets it |
| `form.rs`, `create.rs` | Dialogs and their fields |
| `ui/` | The pages |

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
- RDP is not built in. The client has no web version.
- A display with a VNC password does not open.
- Paste as text assumes that the guest has a US keyboard layout.
- There is no trackpad mode for touch, and no on-screen key bar.
