//! Decides how each change of the screen goes to the viewer.
//!
//! Text and windows go exactly. A part that scrolled is a copy of what the
//! viewer has. Only the parts that keep moving go as video, and they are sent
//! again exactly when they stop. docs/rfc/0005 has the measurements.

use std::collections::HashMap;
use std::time::{Duration, Instant};

/// The screen is compared in squares of this many pixels.
const CELL: usize = 64;
/// A cell moves when it changed this many times, each time soon after the last.
const MOVES: u8 = 6;
const SOON: Duration = Duration::from_millis(120);
/// On a slow way the next change can take longer, but not longer than this.
const LATE: Duration = Duration::from_millis(500);
/// Fewer moving cells than this are cheaper to send exactly: a cursor, a
/// spinner, a small icon.
const VIDEO_CELLS: usize = 12;
/// How long a part rests before it is sent exactly.
const REST: Duration = Duration::from_millis(250);
/// How many rows must match to say where a part went. Less than a cell.
const RUN: usize = 16;
/// An odd number with bits everywhere, for hashes.
const MIX: u64 = 0x517c_c1b7_2722_0a95;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Area {
    pub x: usize,
    pub y: usize,
    pub w: usize,
    pub h: usize,
}

#[derive(Debug, Default, PartialEq, Eq)]
pub struct Plan {
    /// Copy this part of the viewer's screen to this height first.
    pub copy: Option<(Area, usize)>,
    pub exact: Vec<Area>,
    pub video: Vec<Area>,
}

#[derive(Clone, Copy, Default)]
struct Cell {
    /// It may differ from what the viewer has.
    dirty: bool,
    /// The viewer has nothing here yet.
    unseen: bool,
    /// The viewer has a video picture of it.
    lossy: bool,
    moves: u8,
    changed: Option<Instant>,
}

/// The screen of the VM and the viewer's copy of it, as BGRX.
pub struct Screen {
    pub width: usize,
    pub height: usize,
    /// Pixels in a row. Video needs multiples of 16.
    pub stride: usize,
    #[cfg_attr(not(feature = "h264"), allow(dead_code))]
    pub lines: usize,
    now: Vec<u8>,
    shown: Vec<u8>,
    cols: usize,
    cells: Vec<Cell>,
    /// How long the last pictures took to the viewer. A film that a slow way
    /// shows three times a second is still a film, and needs video most.
    pub busy: Duration,
}

impl Screen {
    pub fn new(width: usize, height: usize) -> Self {
        let (stride, lines) = (width.next_multiple_of(16), height.next_multiple_of(16));
        let cols = width.div_ceil(CELL);
        let mut s = Self {
            width,
            height,
            stride,
            lines,
            now: vec![0; stride * lines * 4],
            shown: vec![0; stride * lines * 4],
            cols,
            cells: vec![Cell::default(); cols * height.div_ceil(CELL)],
            busy: Duration::ZERO,
        };
        s.forget();
        s
    }

    /// The viewer has nothing. Everything goes again.
    pub fn forget(&mut self) {
        self.cells.fill(Cell {
            dirty: true,
            unseen: true,
            ..Cell::default()
        });
    }

    #[cfg(any(test, feature = "h264"))]
    pub fn pixels(&self) -> &[u8] {
        &self.now
    }

    /// The pixels of one row of an area.
    pub fn row(&self, area: Area, y: usize) -> &[u8] {
        &self.now[self.span(area, area.y + y)]
    }

    fn span(&self, area: Area, y: usize) -> std::ops::Range<usize> {
        let from = (y * self.stride + area.x) * 4;
        from..from + area.w * 4
    }

    /// Takes a change from QEMU. What lies outside the screen is left out: a
    /// change can be older than the size.
    pub fn apply(&mut self, at: Area, data: &[u8], stride: usize) {
        if at.x >= self.width || at.y >= self.height {
            return;
        }
        let area = Area {
            w: at.w.min(self.width - at.x),
            h: at.h.min(self.height - at.y),
            ..at
        };
        for y in 0..area.h {
            let Some(from) = data.get(y * stride..y * stride + area.w * 4) else {
                break;
            };
            let to = self.span(area, area.y + y);
            self.now[to].copy_from_slice(from);
        }
        self.touch(area);
    }

    fn touch(&mut self, area: Area) {
        for i in self.cells_in(area) {
            self.cells[i].dirty = true;
        }
    }

    fn cells_in(&self, a: Area) -> Vec<usize> {
        if a.w == 0 || a.h == 0 {
            return Vec::new();
        }
        let cols = self.cols;
        (a.y / CELL..(a.y + a.h).div_ceil(CELL))
            .flat_map(|r| (a.x / CELL..(a.x + a.w).div_ceil(CELL)).map(move |c| r * cols + c))
            .collect()
    }

    fn area(&self, cell: usize) -> Area {
        let (x, y) = (cell % self.cols * CELL, cell / self.cols * CELL);
        Area {
            x,
            y,
            w: CELL.min(self.width - x),
            h: CELL.min(self.height - y),
        }
    }

    fn differs(&self, cell: usize) -> bool {
        let a = self.area(cell);
        self.cells[cell].unseen
            || (a.y..a.y + a.h).any(|y| {
                let r = self.span(a, y);
                self.now[r.clone()] != self.shown[r]
            })
    }

    /// When a part that rests must go again, if there is one.
    pub fn next_refresh(&self) -> Option<Instant> {
        self.cells
            .iter()
            .filter(|c| c.lossy)
            .filter_map(|c| c.changed)
            .min()
            .map(|t| t + REST)
    }

    /// What to send now. The caller must send it, or call `forget`.
    pub fn plan(&mut self, time: Instant, video: bool) -> Plan {
        let mut plan = Plan::default();
        let mut changed: Vec<usize> = (0..self.cells.len())
            .filter(|&i| std::mem::take(&mut self.cells[i].dirty) && self.differs(i))
            .collect();
        if changed.len() >= 8
            && let Some((from, y)) = self.scrolled(&changed)
        {
            self.copy(from, y);
            plan.copy = Some((from, y));
            changed.extend(self.cells_in(Area { y, ..from }));
            changed.sort_unstable();
            changed.dedup();
            changed.retain(|&i| self.differs(i));
        }
        for &i in &changed {
            let c = &mut self.cells[i];
            let soon = c
                .changed
                .is_some_and(|t| time.duration_since(t) <= (SOON + self.busy * 2).min(LATE));
            c.moves = match (soon, plan.copy) {
                (false, _) => 1,
                // Scrolling uncovers the same cells each time. That is no film.
                (true, Some(_)) => c.moves,
                (true, None) => c.moves.saturating_add(1),
            };
            c.changed = Some(time);
        }
        let moving = |c: &Cell| {
            c.moves >= MOVES && c.changed.is_some_and(|t| time.duration_since(t) <= SOON)
        };
        let video = video && self.cells.iter().filter(|c| moving(c)).count() >= VIDEO_CELLS;
        let (as_video, mut exact): (Vec<_>, Vec<_>) = changed
            .into_iter()
            .partition(|&i| video && !self.cells[i].unseen && moving(&self.cells[i]));
        exact.extend((0..self.cells.len()).filter(|&i| {
            let c = &self.cells[i];
            c.lossy && c.changed.is_none_or(|t| time.duration_since(t) >= REST)
        }));
        exact.sort_unstable();
        exact.dedup();
        for (list, lossy) in [(&as_video, true), (&exact, false)] {
            for &i in list {
                let a = self.area(i);
                for y in a.y..a.y + a.h {
                    let r = self.span(a, y);
                    self.shown[r.clone()].copy_from_slice(&self.now[r]);
                }
                (self.cells[i].lossy, self.cells[i].unseen) = (lossy, false);
            }
        }
        plan.video = self.join(&as_video);
        plan.exact = self.join(&exact);
        plan
    }

    /// Joins cells to larger areas: along a row first, then rows that match.
    fn join(&self, cells: &[usize]) -> Vec<Area> {
        let mut out: Vec<Area> = Vec::new();
        for &i in cells {
            let a = self.area(i);
            match out.last_mut() {
                Some(l) if l.y == a.y && l.x + l.w == a.x => l.w += a.w,
                _ => out.push(a),
            }
        }
        let mut joined: Vec<Area> = Vec::new();
        for a in out {
            let above = joined
                .iter_mut()
                .find(|j| j.x == a.x && j.w == a.w && j.y + j.h == a.y);
            match above {
                Some(j) => j.h += a.h,
                None => joined.push(a),
            }
        }
        joined
    }

    /// Finds a part that moved up or down: where it was, and its new height.
    fn scrolled(&self, changed: &[usize]) -> Option<(Area, usize)> {
        let (mut left, mut right, mut top, mut bottom) = (usize::MAX, 0, usize::MAX, 0);
        for &i in changed {
            // A copy of a video picture would stay blurred.
            if self.cells[i].unseen || self.cells[i].lossy {
                return None;
            }
            let a = self.area(i);
            for y in a.y..a.y + a.h {
                let r = self.span(a, y);
                let (new, old) = (&self.now[r.clone()], &self.shown[r]);
                let Some(first) = new.iter().zip(old).position(|(a, b)| a != b) else {
                    continue;
                };
                let last = new.iter().zip(old).rposition(|(a, b)| a != b)?;
                (left, right) = (left.min(a.x + first / 4), right.max(a.x + last / 4 + 1));
                (top, bottom) = (top.min(y), bottom.max(y + 1));
            }
        }
        if right <= left || bottom - top < CELL {
            return None;
        }
        let area = Area {
            x: left,
            y: top,
            w: right - left,
            h: bottom - top,
        };
        if self.cells_in(area).iter().any(|&i| self.cells[i].lossy) {
            return None;
        }
        let hashes = |of: &[u8]| -> Vec<u64> {
            (top..bottom)
                .map(|y| hash(&of[self.span(area, y)]))
                .collect()
        };
        let (old, new) = (hashes(&self.shown), hashes(&self.now));
        // Runs of rows that exist once say how far it moved. One row alone
        // often looks like another: in a table, in a box, in large letters.
        let run = |of: &[u64], y: usize| {
            of[y..y + RUN]
                .iter()
                .fold(0u64, |h, r| (h.rotate_left(5) ^ r).wrapping_mul(MIX))
        };
        let last = area.h - RUN;
        let mut runs: HashMap<u64, Option<usize>> = HashMap::new();
        for y in 0..=last {
            runs.entry(run(&old, y))
                .and_modify(|r| *r = None)
                .or_insert(Some(y));
        }
        let mut votes: HashMap<isize, usize> = HashMap::new();
        for y in 0..=last {
            if let Some(Some(was)) = runs.get(&run(&new, y))
                && *was != y
            {
                *votes.entry(y as isize - *was as isize).or_default() += 1;
            }
        }
        let (by, count) = votes.into_iter().max_by_key(|v| v.1)?;
        let dist = by.unsigned_abs();
        let left_over = area.h - dist;
        let (from, to) = if by < 0 { (dist, 0) } else { (0, dist) };
        let same = (0..left_over)
            .filter(|&y| old[from + y] == new[to + y])
            .count();
        if count < 4 || left_over < CELL / 2 || same * 10 < left_over * 6 {
            return None;
        }
        Some((
            Area {
                y: top + from,
                h: left_over,
                ..area
            },
            top + to,
        ))
    }

    fn copy(&mut self, from: Area, to: usize) {
        let mut step = |i: usize| {
            let r = self.span(from, from.y + i);
            let at = self.span(from, to + i).start;
            self.shown.copy_within(r, at);
        };
        // The two can overlap.
        if to < from.y {
            (0..from.h).for_each(&mut step);
        } else {
            (0..from.h).rev().for_each(&mut step);
        }
    }
}

/// A fast hash. A collision only makes a copy that the comparison corrects.
fn hash(row: &[u8]) -> u64 {
    row.as_chunks::<8>()
        .0
        .iter()
        .fold(row.len() as u64, |h, c| {
            (h.rotate_left(5) ^ u64::from_le_bytes(*c)).wrapping_mul(MIX)
        })
        ^ row
            .as_chunks::<8>()
            .1
            .iter()
            .fold(0, |h, b| h << 8 | u64::from(*b))
}

#[cfg(test)]
mod tests {
    use super::*;

    const ALL: Area = Area {
        x: 0,
        y: 0,
        w: 1000,
        h: 700,
    };

    /// Rows that all differ, moved up by `by`.
    fn text(by: usize) -> Vec<u8> {
        let mut v = Vec::with_capacity(ALL.w * ALL.h * 4);
        for y in 0..ALL.h {
            for x in 0..ALL.w {
                let on = ((y + by) * 7919 + 1) * (x / 3 + 5) % 1009 < 400;
                v.extend([if on { 20 } else { 235 }; 4]);
            }
        }
        v
    }

    struct Test {
        screen: Screen,
        viewer: Vec<u8>,
        time: Instant,
    }

    impl Test {
        fn new() -> Self {
            let screen = Screen::new(ALL.w, ALL.h);
            let viewer = vec![7; screen.pixels().len()];
            Self {
                screen,
                viewer,
                time: Instant::now(),
            }
        }

        /// Sends a change, and does what a viewer does. Video gives other
        /// colours than the screen has.
        fn send(&mut self, change: Option<(Area, &[u8])>, after: u64) -> Plan {
            self.time += Duration::from_millis(after);
            if let Some((a, data)) = change {
                self.screen.apply(a, data, a.w * 4);
            }
            let plan = self.screen.plan(self.time, true);
            let s = &self.screen;
            if let Some((from, to)) = plan.copy {
                let before = self.viewer.clone();
                for y in 0..from.h {
                    let r = s.span(from, to + y);
                    self.viewer[r].copy_from_slice(&before[s.span(from, from.y + y)]);
                }
            }
            for (list, lossy) in [(&plan.exact, 0), (&plan.video, 1)] {
                for &a in list {
                    for y in 0..a.h {
                        let r = s.span(a, a.y + y);
                        for (v, p) in self.viewer[r].iter_mut().zip(s.row(a, y)) {
                            *v = p.wrapping_add(lossy);
                        }
                    }
                }
            }
            plan
        }

        fn exact(&self) -> bool {
            (0..ALL.h).all(|y| self.viewer[self.screen.span(ALL, y)] == *self.screen.row(ALL, y))
        }
    }

    #[test]
    fn a_new_viewer_gets_everything_once() {
        let mut t = Test::new();
        assert_eq!(t.send(None, 0).exact, [ALL]);
        assert!(t.exact());
        assert_eq!(t.send(None, 16), Plan::default());
    }

    #[test]
    fn only_the_cells_that_changed_go() {
        let mut t = Test::new();
        t.send(Some((ALL, &text(0))), 0);
        let mut screen = text(0);
        screen[(100 * ALL.w + 200) * 4] ^= 1;
        // QEMU can report the whole screen for one pixel.
        let plan = t.send(Some((ALL, &screen)), 16);
        let cell = Area {
            x: 192,
            y: 64,
            w: 64,
            h: 64,
        };
        assert_eq!((plan.exact, plan.copy), (vec![cell], None));
        assert!(t.exact());
    }

    #[test]
    fn scrolling_is_a_copy_in_both_directions() {
        let mut t = Test::new();
        t.send(Some((ALL, &text(300))), 0);
        for by in [340, 380, 420, 370, 320] {
            let plan = t.send(Some((ALL, &text(by))), 16);
            let sent: usize = plan.exact.iter().map(|a| a.h).max().unwrap();
            assert!(plan.copy.is_some() && sent <= 128, "{plan:?}");
            assert!(plan.video.is_empty() && t.exact());
        }
    }

    #[test]
    fn scrolling_for_long_never_becomes_video() {
        let mut t = Test::new();
        t.send(Some((ALL, &text(0))), 0);
        for i in 1..40 {
            let plan = t.send(Some((ALL, &text(i * 24))), 16);
            assert!(
                plan.copy.is_some() && plan.video.is_empty(),
                "{i}: {plan:?}"
            );
            assert!(t.exact());
        }
    }

    #[test]
    fn what_moves_is_video_and_becomes_exact_when_it_stops() {
        let mut t = Test::new();
        t.send(Some((ALL, &text(0))), 0);
        let film = Area {
            x: 128,
            y: 128,
            w: 448,
            h: 320,
        };
        let mut video = false;
        for i in 0..20u8 {
            let picture: Vec<u8> = (0..film.w * film.h * 4)
                .map(|p| {
                    ((p / 4 % film.w) as u8)
                        .wrapping_mul(i | 1)
                        .wrapping_add(i * 9)
                })
                .collect();
            let plan = t.send(Some((film, &picture)), 33);
            assert!(
                plan.video.iter().all(|a| a.x >= 128 && a.y >= 128),
                "{plan:?}"
            );
            video = !plan.video.is_empty();
        }
        assert!(video && !t.exact());
        assert_eq!(t.screen.next_refresh(), Some(t.time + REST));
        // One quiet moment is not the end.
        assert_eq!(t.send(None, 100), Plan::default());
        assert_eq!(t.send(None, 200).exact, [film]);
        assert!(t.exact() && t.screen.next_refresh().is_none());
    }

    #[test]
    fn a_film_is_video_also_when_each_picture_takes_long() {
        let film = Area {
            x: 128,
            y: 128,
            w: 448,
            h: 320,
        };
        // Five pictures a second: the way is slow, or the film is.
        for (busy, want) in [(150, true), (0, false)] {
            let mut t = Test::new();
            t.send(None, 0);
            t.screen.busy = Duration::from_millis(busy);
            let mut video = false;
            for i in 0..20u8 {
                let plan = t.send(Some((film, &vec![i; film.w * film.h * 4])), 200);
                video |= !plan.video.is_empty();
            }
            assert_eq!(video, want);
        }
    }

    #[test]
    fn a_cursor_that_blinks_is_never_video() {
        let mut t = Test::new();
        t.send(None, 0);
        let cursor = Area {
            x: 5,
            y: 5,
            w: 2,
            h: 16,
        };
        for i in 0..40u8 {
            let plan = t.send(Some((cursor, &[i; 2 * 16 * 4])), 16);
            assert!(plan.video.is_empty() && t.exact());
        }
    }

    #[test]
    fn a_change_outside_the_screen_is_harmless() {
        let mut t = Test::new();
        t.send(None, 0);
        let data = vec![9; 100 * 100 * 4];
        for (x, y) in [(950, 650), (2000, 0), (0, 2000)] {
            t.send(
                Some((
                    Area {
                        x,
                        y,
                        w: 100,
                        h: 100,
                    },
                    &data,
                )),
                16,
            );
            assert!(t.exact());
        }
        // Shorter than it says.
        t.send(Some((ALL, &data)), 16);
    }
}
