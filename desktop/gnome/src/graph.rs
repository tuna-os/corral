//! A graph of the last two minutes, as in Resources.

use crate::state::{Corral, HISTORY};
use adw::prelude::*;
use adw::{Container, Raw};
use rune::{El, col, el, row, text};

const HEIGHT: f32 = 90.0;

/// `values` over time, the newest at the right. Without `top` the largest one
/// fills the height.
pub fn graph(title: &str, now: String, values: Vec<f64>, top: Option<f64>, cx: &ViewCx) -> Container<Corral> {
    let s = &cx.style;
    let most = values.iter().copied().fold(0.0, f64::max);
    let top = top.unwrap_or(0.0).max(most).max(f64::MIN_POSITIVE);
    let empty = HISTORY.saturating_sub(values.len());
    let bars = values.iter().skip(values.len().saturating_sub(HISTORY)).map(|v| {
        let height = (v / top) as f32 * (HEIGHT - 2.0);
        // The line on top stays when there is nothing, so that zero is not a gap.
        let line = el().w_full().h(2.0).fill(s.accent);
        col()
            .grow(1.0)
            .h_full()
            .child(el().grow(1.0))
            .child(line)
            .child(el().w_full().h(height).fill(s.accent_bg.alpha(0.25)))
    });
    let gap = el().grow(empty as f32);
    let plot: El = row()
        .w_full()
        .h(HEIGHT)
        .clip_rounded(8.0)
        .fill(s.tint(0.04))
        .role("img")
        .label(format!("{title} in the last two minutes, now {now}"))
        .child(gap)
        .children(bars);
    let head = row()
        .w_full()
        .justify_between()
        .child(text(title.to_string()).font(s.heading()).color(s.fg))
        .child(text(now).font(s.numeric()).color(s.dimmed()));
    vbox(10.0)
        .margin(14.0, 12.0)
        .card()
        .child(Raw(head))
        .child(Raw(plot))
}
