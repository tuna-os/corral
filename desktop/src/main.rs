//! An experimental desktop client for Corral, drawn with Rune.

#![forbid(unsafe_code)]
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod api;
mod boards;
mod config;
mod console;
mod create;
mod form;
mod guests;
mod idle;
mod input;
mod keys;
mod layouts;
mod model;
mod moved;
mod rdp;
#[cfg(debug_assertions)]
mod scenes;
mod state;
mod term;
#[cfg(test)]
mod tests;
mod touch;
mod ui;
mod vnc;
mod widgets;
mod wire;

use rune::{App, AppSpec};
use state::State;
use std::time::Duration;

fn app() -> App<State> {
    let app = App::new(AppSpec {
        min_size: Some((720.0, 480.0)),
        on_key: Some(keys::shortcut),
        #[cfg(debug_assertions)]
        scenes: scenes::ALL,
        ..AppSpec::new(
            "Corral",
            (1280.0, 800.0),
            || State::new(None, config::Config::default()),
            ui::view,
        )
    });
    app.on_key_capture(keys::capture)
        .on_key_up_capture(keys::capture_up)
        .modifier_keys()
}

fn main() {
    let app = app();
    // A picture has no event loop, so its requests run at once. See `State::job`.
    let picture = std::env::args().any(|a| a.starts_with("--"));
    if picture {
        return app.run();
    }
    let handle = app.handle();
    let clock = handle.clone();
    std::thread::spawn(move || {
        loop {
            std::thread::sleep(Duration::from_secs(5));
            clock.update(|s, _| s.tick());
        }
    });
    // The settings say whether to connect at once. The window is there by then.
    let first = handle.clone();
    app.init(move || {
        first.update(|s, _| s.start());
        State::new(Some(handle), config::load())
    })
    .run();
}
