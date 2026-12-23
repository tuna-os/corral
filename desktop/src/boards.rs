//! Dashboards that a person arranges: which there are, where each widget sits,
//! and the file that carries one to another computer.
//!
//! The file is the one that the web dashboard writes, so a dashboard moves
//! between the two (pkg/web/static/ui/boards.js).

use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use std::collections::BTreeMap;

pub const COLUMNS: u32 = 12;
/// A widget smaller than this shows nothing of use.
pub const MIN: u32 = 2;
pub const DENSITIES: [&str; 3] = ["compact", "cosy", "roomy"];

#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Entry {
    pub id: String,
    pub x: u32,
    pub y: u32,
    pub w: u32,
    pub h: u32,
    /// The widget, if it is not the id itself. That is so for a widget that can
    /// be on a dashboard more than once.
    #[serde(rename = "type", skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub opts: BTreeMap<String, String>,
}

impl Entry {
    pub fn new(id: &str, x: u32, y: u32, w: u32, h: u32) -> Self {
        Self {
            id: id.into(),
            x,
            y,
            w,
            h,
            ..Self::default()
        }
    }

    pub fn of(id: &str, kind: &str, opts: &[(&str, &str)], [x, y, w, h]: [u32; 4]) -> Self {
        Self {
            kind: kind.into(),
            opts: opts.iter().map(|(k, v)| (k.to_string(), v.to_string())).collect(),
            ..Self::new(id, x, y, w, h)
        }
    }

    pub fn kind(&self) -> &str {
        if self.kind.is_empty() {
            &self.id
        } else {
            &self.kind
        }
    }

    pub fn opt(&self, key: &str) -> &str {
        self.opts.get(key).map_or("", String::as_str)
    }

    fn hits(&self, o: &Self) -> bool {
        self.id != o.id
            && self.x < o.x + o.w
            && o.x < self.x + self.w
            && self.y < o.y + o.h
            && o.y < self.y + self.h
    }
}

#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Board {
    pub id: String,
    pub name: String,
    pub density: String,
    /// `None` shows the usual arrangement, also after Corral changes it.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub layout: Option<Vec<Entry>>,
}

/// The dashboards of one scope. There is always at least one.
#[derive(Clone, Debug, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Boards {
    pub at: usize,
    pub list: Vec<Board>,
}

impl Default for Boards {
    fn default() -> Self {
        Self {
            at: 0,
            list: vec![Board {
                id: "default".into(),
                name: "Default".into(),
                density: "cosy".into(),
                layout: None,
            }],
        }
    }
}

impl Boards {
    /// Makes a value from a file safe to use.
    pub fn repair(&mut self) {
        if self.list.is_empty() {
            *self = Self::default();
        }
        self.at = self.at.min(self.list.len() - 1);
        for b in &mut self.list {
            if !DENSITIES.contains(&b.density.as_str()) {
                b.density = "cosy".into();
            }
            if let Some(l) = &mut b.layout {
                l.truncate(100);
                for e in l.iter_mut() {
                    e.w = e.w.clamp(1, COLUMNS);
                    e.h = e.h.clamp(1, 60);
                    e.x = e.x.min(COLUMNS - e.w);
                    e.y = e.y.min(1000);
                }
                *l = pack(std::mem::take(l), "");
            }
        }
    }

    pub fn current(&self) -> &Board {
        &self.list[self.at.min(self.list.len() - 1)]
    }

    pub fn current_mut(&mut self) -> &mut Board {
        let at = self.at.min(self.list.len() - 1);
        &mut self.list[at]
    }

    /// Adds a dashboard and shows it. Two can have the same name.
    pub fn add(&mut self, name: &str, density: &str, layout: Option<Vec<Entry>>) {
        let id = fresh("d", |id| self.list.iter().any(|b| b.id == id));
        self.list.push(Board {
            id,
            name: name.into(),
            density: density.into(),
            layout,
        });
        self.at = self.list.len() - 1;
    }

    /// Deletes the dashboard that shows. The last one stays: a page needs one.
    pub fn delete(&mut self) {
        if self.list.len() > 1 {
            self.list.remove(self.at.min(self.list.len() - 1));
            self.at = 0;
        }
    }
}

/// The first of `d1`, `d2`, … that is free.
pub fn fresh(prefix: &str, taken: impl Fn(&str) -> bool) -> String {
    (1..)
        .map(|n| format!("{prefix}{n}"))
        .find(|id| !taken(id))
        .unwrap_or_default()
}

/// Moves every widget up as far as it goes. `held` keeps its place against the
/// others, so the widget under the pointer pushes and is not pushed.
pub fn pack(mut layout: Vec<Entry>, held: &str) -> Vec<Entry> {
    let order: Vec<String> = layout.iter().map(|e| e.id.clone()).collect();
    layout.sort_by_key(|e| (e.y, e.id != held, e.x));
    let mut done: Vec<Entry> = Vec::with_capacity(layout.len());
    // The held widget goes first, as high as the widgets above it allow.
    if let Some(i) = layout.iter().position(|e| e.id == held) {
        done.push(layout.remove(i));
    }
    for mut e in layout {
        let wanted = e.y;
        e.y = 0;
        // The rows below what is already placed are free, so this ends.
        while done.iter().any(|d| d.hits(&e)) {
            e.y += 1;
        }
        // A widget above the held one can fill the gap over it. That is right
        // only if it was above it.
        if let Some(h) = done.first().filter(|d| d.id == held)
            && wanted > h.y
            && e.y + e.h <= h.y
            && e.x < h.x + h.w
            && h.x < e.x + e.w
        {
            e.y = h.y + h.h;
            while done.iter().any(|d| d.hits(&e)) {
                e.y += 1;
            }
        }
        done.push(e);
    }
    // Now the held widget goes up too.
    if let Some(i) = done.iter().position(|e| e.id == held) {
        while done[i].y > 0 {
            let up = Entry {
                y: done[i].y - 1,
                ..done[i].clone()
            };
            if done.iter().any(|d| d.hits(&up)) {
                break;
            }
            done[i] = up;
        }
    }
    done.sort_by_key(|e| order.iter().position(|id| *id == e.id));
    if held.is_empty() {
        return done;
    }
    // The held widget pushed others down and then rose itself. They follow it,
    // as far as nothing is in the way.
    let mut rows: Vec<usize> = (0..done.len()).collect();
    rows.sort_by_key(|i| done[*i].y);
    for i in rows {
        let mut e = done[i].clone();
        while e.y > 0 {
            e.y -= 1;
            if done.iter().any(|d| d.id != e.id && d.hits(&e)) {
                e.y += 1;
                break;
            }
        }
        done[i] = e;
    }
    done
}

/// Puts one widget at a place and makes room for it.
pub fn place(layout: &[Entry], id: &str, x: i32, y: i32, w: i32, h: i32) -> Vec<Entry> {
    let mut layout = layout.to_vec();
    if let Some(e) = layout.iter_mut().find(|e| e.id == id) {
        e.w = w.clamp(MIN as i32, COLUMNS as i32) as u32;
        e.h = h.clamp(MIN as i32, 60) as u32;
        e.x = x.clamp(0, (COLUMNS - e.w) as i32) as u32;
        e.y = y.clamp(0, 1000) as u32;
    }
    pack(layout, id)
}

/// Puts a new widget in the first gap that is wide enough.
pub fn insert(layout: &[Entry], mut e: Entry) -> Vec<Entry> {
    let mut layout = layout.to_vec();
    'rows: for y in 0.. {
        for x in 0..=COLUMNS - e.w {
            (e.x, e.y) = (x, y);
            if !layout.iter().any(|o| o.hits(&e)) {
                break 'rows;
            }
        }
    }
    layout.push(e);
    layout
}

/// The layout for a window that has room for fewer columns. One column puts
/// the widgets under each other. Two give a wide widget both, and also one that
/// would leave a hole beside it.
pub fn reflow(layout: &[Entry], columns: u32) -> Vec<Entry> {
    if columns >= COLUMNS {
        return layout.to_vec();
    }
    let mut order = layout.to_vec();
    order.sort_by_key(|e| (e.y, e.x));
    let half = COLUMNS / 2;
    let mut open: Option<usize> = None;
    let mut spans: Vec<u32> = order
        .iter()
        .map(|e| if columns == 1 || e.w > half { COLUMNS } else { half })
        .collect();
    for i in 0..spans.len() {
        if spans[i] == half {
            open = if open.is_none() { Some(i) } else { None };
        } else if let Some(alone) = open.take() {
            spans[alone] = COLUMNS;
        }
    }
    if let Some(alone) = open {
        spans[alone] = COLUMNS;
    }
    let (mut y, mut left, mut row) = (0, false, 0);
    for (e, w) in order.iter_mut().zip(spans) {
        if left && w == half {
            (e.x, e.y) = (half, y);
            y += row.max(e.h);
            left = false;
        } else {
            (e.x, e.y) = (0, y);
            row = e.h;
            left = w == half;
            if !left {
                y += e.h;
            }
        }
        e.w = w;
    }
    order
}

pub fn height(layout: &[Entry]) -> u32 {
    layout.iter().map(|e| e.y + e.h).max().unwrap_or(0)
}

// ── A dashboard as a file ───────────────────────────────────────

pub fn to_file(scope: &str, board: &Board, layout: &[Entry]) -> String {
    let v = json!({
        "corralDashboard": 1,
        "scope": scope,
        "name": board.name,
        "density": board.density,
        "layout": layout,
    });
    serde_json::to_string_pretty(&v).unwrap_or_default()
}

/// Reads such a file. It comes from somebody else, so only what a layout can
/// hold gets through. The last value is how many widgets this client does not
/// know.
pub fn from_file(bytes: &[u8], known: impl Fn(&str) -> bool) -> Result<(Board, usize), String> {
    let v: Value = serde_json::from_slice(bytes)
        .map_err(|_| "This is not a dashboard file: it is not valid JSON.".to_string())?;
    let Some(list) = v["layout"].as_array().filter(|_| v["corralDashboard"] == 1) else {
        return Err("This is not a Corral dashboard file.".into());
    };
    let (mut layout, mut missing): (Vec<Entry>, usize) = (Vec::new(), 0);
    for n in list.iter().take(100) {
        let Some(id) = n["id"].as_str() else { continue };
        let kind = n["type"].as_str().unwrap_or(id);
        if !known(kind) {
            missing += 1;
            continue;
        }
        let whole = |key: &str, low: u64, high: u64| {
            n[key]
                .as_u64()
                .filter(|v| (low..=high).contains(v))
                .map(|v| v as u32)
        };
        let (Some(x), Some(y), Some(w), Some(h)) = (
            whole("x", 0, 1000),
            whole("y", 0, 1000),
            whole("w", 1, 12),
            whole("h", 1, 60),
        ) else {
            continue;
        };
        if layout.iter().any(|e| e.id == id) {
            continue;
        }
        let opts = n["opts"].as_object().into_iter().flatten();
        layout.push(Entry {
            kind: if kind == id { String::new() } else { kind.into() },
            opts: opts
                .filter_map(|(k, v)| Some((k.clone(), v.as_str()?.chars().take(4000).collect())))
                .collect(),
            ..Entry::new(id, x.min(COLUMNS - w), y, w, h)
        });
    }
    if layout.is_empty() && !list.is_empty() {
        return Err("This client has none of the widgets in that file.".into());
    }
    let name: String = v["name"]
        .as_str()
        .unwrap_or("Imported")
        .chars()
        .take(60)
        .collect();
    let density = v["density"]
        .as_str()
        .filter(|d| DENSITIES.contains(d))
        .unwrap_or("cosy");
    let board = Board {
        id: String::new(),
        name,
        density: density.into(),
        layout: Some(pack(layout, "")),
    };
    Ok((board, missing))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn at(l: &[Entry], id: &str) -> (u32, u32, u32, u32) {
        let e = l.iter().find(|e| e.id == id).unwrap();
        (e.x, e.y, e.w, e.h)
    }

    fn clear(l: &[Entry]) {
        for a in l {
            assert!(a.x + a.w <= COLUMNS, "{a:?} is past the edge");
            assert!(!l.iter().any(|b| a.hits(b)), "{a:?} covers another: {l:?}");
        }
    }

    fn three() -> Vec<Entry> {
        vec![
            Entry::new("a", 0, 0, 4, 2),
            Entry::new("b", 4, 0, 4, 2),
            Entry::new("c", 0, 2, 8, 3),
        ]
    }

    #[test]
    fn a_widget_that_moves_pushes_the_others_down() {
        let l = place(&three(), "a", 4, 0, 4, 2);
        clear(&l);
        assert_eq!(at(&l, "a"), (4, 0, 4, 2));
        assert_eq!(at(&l, "b"), (4, 2, 4, 2));
        assert_eq!(at(&l, "c"), (0, 4, 8, 3));
    }

    #[test]
    fn a_widget_can_go_below_the_ones_under_it() {
        let l = place(&three(), "a", 0, 5, 4, 2);
        clear(&l);
        assert_eq!(at(&l, "b"), (4, 0, 4, 2), "it had no reason to move");
        assert_eq!(at(&l, "c"), (0, 2, 8, 3), "b still holds it down");
        assert_eq!(at(&l, "a"), (0, 5, 4, 2));
    }

    #[test]
    fn sizes_and_places_stay_on_the_grid() {
        let l = place(&three(), "a", -5, -9, 1, 0);
        assert_eq!(at(&l, "a"), (0, 0, MIN, MIN));
        let l = place(&three(), "b", 11, 0, 40, 99);
        clear(&l);
        assert_eq!(at(&l, "b"), (0, 0, 12, 60));
    }

    /// Many moves in a row never leave two widgets on top of each other.
    #[test]
    fn no_order_of_moves_makes_widgets_overlap() {
        let mut l = three();
        for i in 0..8 {
            l = insert(&l, Entry::new(&format!("n{i}"), 0, 0, 2 + i % 4, 2 + i % 3));
        }
        clear(&l);
        let mut seed = 7u32;
        let mut next = |n: u32| {
            seed = seed.wrapping_mul(1_103_515_245).wrapping_add(12_345);
            (seed >> 16) % n
        };
        for _ in 0..500 {
            let id = l[next(l.len() as u32) as usize].id.clone();
            let (x, y, w, h) = (next(12), next(14), next(12), next(8));
            l = place(&l, &id, x as i32, y as i32, w as i32, h as i32);
            clear(&l);
        }
    }

    #[test]
    fn a_new_widget_takes_the_first_gap() {
        let l = insert(&three(), Entry::new("n", 0, 0, 4, 3));
        clear(&l);
        assert_eq!(at(&l, "n"), (8, 0, 4, 3));
    }

    #[test]
    fn a_narrow_window_gets_one_or_two_columns() {
        let l = reflow(&three(), 1);
        clear(&l);
        assert!(l.iter().all(|e| e.w == COLUMNS));
        let l = reflow(&three(), 2);
        clear(&l);
        assert_eq!(at(&l, "a").2, 6);
        assert_eq!(at(&l, "b"), (6, 0, 6, 2));
        assert_eq!(at(&l, "c"), (0, 2, 12, 3));
        let alone = reflow(&[Entry::new("a", 0, 0, 4, 2), Entry::new("c", 0, 2, 8, 3)], 2);
        assert_eq!(at(&alone, "a").2, 12, "no hole beside it");
    }

    #[test]
    fn the_last_dashboard_stays() {
        let mut b = Boards::default();
        b.delete();
        assert_eq!(b.list.len(), 1);
        b.add("Mine", "roomy", Some(three()));
        assert_eq!((b.at, b.current().name.as_str()), (1, "Mine"));
        b.delete();
        assert_eq!((b.at, b.current().id.as_str()), (0, "default"));
    }

    #[test]
    fn a_file_reads_back_and_a_bad_one_does_not() {
        let mut l = three();
        l.push(Entry::of("n1", "note", &[("text", "hello")], [8, 0, 4, 2]));
        let board = Board {
            name: "Mine".into(),
            density: "roomy".into(),
            ..Board::default()
        };
        let file = to_file("dc", &board, &l);
        let (got, missing) = from_file(file.as_bytes(), |_| true).unwrap();
        assert_eq!(
            (got.name.as_str(), got.density.as_str(), missing),
            ("Mine", "roomy", 0)
        );
        assert_eq!(got.layout.unwrap(), l);
        let (got, missing) = from_file(file.as_bytes(), |k| k == "note").unwrap();
        assert_eq!((got.layout.unwrap().len(), missing), (1, 3));
        for bad in ["", "{}", r#"{"corralDashboard":2,"layout":[]}"#] {
            assert!(from_file(bad.as_bytes(), |_| true).is_err());
        }
    }

    #[test]
    fn a_file_from_a_stranger_cannot_break_the_grid() {
        let file = br#"{"corralDashboard":1,"name":7,"density":"x","layout":[
            {"id":"a","x":0,"y":0,"w":99,"h":2},
            {"id":"b","x":-1,"y":0,"w":4,"h":2},
            {"id":"c","x":10,"y":0,"w":6,"h":2,"opts":{"text":5,"ok":"yes"}},
            {"id":"c","x":0,"y":0,"w":6,"h":2}, 5]}"#;
        let (b, _) = from_file(file, |_| true).unwrap();
        let l = b.layout.unwrap();
        clear(&l);
        assert_eq!(l.len(), 1);
        assert_eq!((l[0].x, l[0].opt("ok"), l[0].opt("text")), (6, "yes", ""));
        assert_eq!((b.name.as_str(), b.density.as_str()), ("Imported", "cosy"));
    }

    #[test]
    fn settings_with_a_broken_layout_are_repaired() {
        let mut b = Boards { at: 9, list: vec![] };
        b.repair();
        assert_eq!(b.current().id, "default");
        b.current_mut().layout = Some(vec![Entry::new("a", 50, 0, 50, 0), Entry::new("b", 0, 0, 4, 4)]);
        b.repair();
        clear(b.current().layout.as_ref().unwrap());
    }
}
