//! Virtual machines on this computer and on Corral servers, for GNOME.
//!
//! The connection to a server, the pictures and the keys come from the other
//! desktop client in `../src`. Its files are part of this program too.

// One function takes over the files of a GPU buffer, and is allowed to.
#![deny(unsafe_code)]

macro_rules! shared {
    ($($name:ident $file:literal),*) => {
        $(#[path = $file] #[allow(dead_code)] mod $name;)*
    };
}

shared!(
    api "../../src/api.rs",
    console "../../src/console.rs",
    idle "../../src/idle.rs",
    input "../../src/input.rs",
    layouts "../../src/layouts.rs",
    model "../../src/model.rs",
    moved "../../src/moved.rs",
    rdp "../../src/rdp.rs",
    term "../../src/term.rs",
    touch "../../src/touch.rs",
    vnc "../../src/vnc.rs",
    wire "../../src/wire.rs"
);

mod asks;
mod config;
mod direct;
mod display;
mod engine;
mod graph;
mod hardware;
// Not in a session yet: that needs the card service of this computer.
#[allow(dead_code)]
mod scard;
#[cfg(target_os = "linux")]
#[allow(dead_code)]
mod scard_pcsc;
#[cfg(debug_assertions)]
mod scenes;
mod state;
#[cfg(test)]
mod tests;
mod ui;
mod vdi;

use adw::{App as _, Shell, style::HEADER_HEIGHT};
use rune::{App, AppSpec, CloseResponse, Titlebar};
use state::Corral;

pub const ID: &str = "io.github.tuna_os.Corral";

fn main() {
    // A picture for the documentation has no event loop, so nothing connects.
    let picture = std::env::args().any(|a| a.starts_with("--"));
    let spec = AppSpec::<Shell<Corral>> {
        min_size: Some((360.0, 294.0)),
        #[cfg(debug_assertions)]
        scenes: scenes::ALL,
        families: ("Adwaita Sans, Inter", "Adwaita Mono, ui-monospace"),
        poll: Some(|s, _, tx| {
            s.app.poll_pointer(tx);
            false
        }),
        on_key: Some(|s, key, tx| {
            // Rune gives a modifier pressed on its own to this handler, and not to the other.
            if matches!(key.key, rune::Key::Modifier { .. }) {
                return display::capture(s, key, tx);
            }
            let mut used = false;
            s.act(tx, |app, ev| used = app.key(key, ev));
            used
        }),
        ..AppSpec::without_init("Corral", (1100.0, 720.0), |s: &Shell<Corral>, cx| s.view(cx))
    };
    // `adw::Application` has no way to see each key first, which a console needs.
    rune::set_app_id(ID);
    let app = App::new(spec)
        .app_id(ID)
        .titlebar(Titlebar::new(HEADER_HEIGHT).controls(false).own_frame(true))
        .on_key_capture(display::capture)
        .on_key_up_capture(display::capture_up)
        .modifier_keys()
        .on_close_request(|s, _| {
            if s.app.leaving && s.app.running_here().is_empty() || s.app.may_close() {
                CloseResponse::Close
            } else {
                CloseResponse::Defer
            }
        })
        // This ends the engine too.
        .on_close(|s, _| {
            // Its window must not stay behind.
            s.app.close_second_monitor();
            s.app = Corral::new(None, config::Config::default());
        });
    if picture {
        return app
            .init(|| Shell::new(Corral::new(None, config::Config::default())))
            .run();
    }
    let handle = app.handle();
    app.init(move || {
        let mut app = Corral::new(Some(handle), config::load());
        app.start();
        Shell::new(app)
    })
    .run();
}
