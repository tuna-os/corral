//! A serial terminal: the screen, its history and the selection.

use std::num::NonZeroU16;
use std::ops::Range;

const HISTORY: usize = 5000;

pub struct Term {
    parser: vt100::Parser,
    /// Row and column where a selection starts and ends, in the visible screen.
    selection: Option<((u16, u16), (u16, u16))>,
}

/// A stretch of one row with the same look.
#[derive(Clone, Debug, PartialEq)]
pub struct Run {
    /// Bytes in the row's text.
    pub range: Range<usize>,
    pub fg: vt100::Color,
    pub bg: vt100::Color,
    pub bold: bool,
    pub inverse: bool,
    pub selected: bool,
}

pub struct Row {
    pub text: String,
    pub runs: Vec<Run>,
}

fn at_least(n: u16, least: u16) -> NonZeroU16 {
    NonZeroU16::new(n.max(least)).unwrap_or(NonZeroU16::MIN)
}

impl Default for Term {
    fn default() -> Self {
        Self {
            parser: vt100::Parser::new(at_least(24, 1), at_least(80, 1), HISTORY),
            selection: None,
        }
    }
}

impl Term {
    pub fn feed(&mut self, bytes: &[u8]) {
        self.parser.process(bytes);
    }

    pub fn screen(&self) -> &vt100::Screen {
        self.parser.screen()
    }

    /// Rows and columns.
    pub fn size(&self) -> (u16, u16) {
        let (rows, cols) = self.screen().size();
        (rows.get(), cols.get())
    }

    pub fn resize(&mut self, rows: u16, cols: u16) {
        let size = (at_least(rows.min(500), 2), at_least(cols.min(1000), 10));
        if self.screen().size() != size {
            self.parser.screen_mut().set_size(size.0, size.1);
            self.selection = None;
        }
    }

    /// Moves through the history. A positive number goes back in time.
    pub fn scroll(&mut self, lines: i32) {
        let last = self.size().0 as i32 - 1;
        let screen = self.parser.screen_mut();
        let before = screen.scrollback();
        screen.set_scrollback(before.saturating_add_signed(lines as isize));
        let moved = screen.scrollback() as i32 - before as i32;
        if let Some((a, b)) = &mut self.selection {
            let (ra, rb) = (a.0 as i32 + moved, b.0 as i32 + moved);
            if ra.min(rb) < 0 || ra.max(rb) > last {
                self.selection = None;
            } else {
                (a.0, b.0) = (ra as u16, rb as u16);
            }
        }
    }

    pub fn show_newest(&mut self) {
        let back = self.screen().scrollback() as i32;
        self.scroll(-back);
    }

    pub fn select(&mut self, from: (u16, u16), to: (u16, u16)) {
        self.selection = Some((from, to));
    }

    pub fn clear_selection(&mut self) {
        self.selection = None;
    }

    fn ordered(&self) -> Option<((u16, u16), (u16, u16))> {
        self.selection.map(|(a, b)| if a <= b { (a, b) } else { (b, a) })
    }

    pub fn selected_text(&self) -> Option<String> {
        let ((r1, c1), (r2, c2)) = self.ordered()?;
        let text = self.screen().contents_between(r1, c1, r2, c2 + 1);
        (!text.is_empty()).then_some(text)
    }

    /// The word around a cell, for a double-click.
    pub fn select_word(&mut self, row: u16, col: u16) {
        let is_word = |c: u16| {
            self.screen()
                .cell(row, c)
                .is_some_and(|cell| cell.has_contents() && !cell.contents().contains(char::is_whitespace))
        };
        if !is_word(col) {
            self.selection = None;
            return;
        }
        let start = (0..=col).rev().take_while(|c| is_word(*c)).last().unwrap_or(col);
        let end = (col..self.size().1)
            .take_while(|c| is_word(*c))
            .last()
            .unwrap_or(col);
        self.selection = Some(((row, start), (row, end)));
    }

    pub fn select_line(&mut self, row: u16) {
        self.selection = Some(((row, 0), (row, self.size().1 - 1)));
    }

    /// The bytes for pasted text. Control characters are removed, so pasted
    /// text cannot end a bracketed paste early or press Ctrl+C.
    pub fn paste(&self, text: &str) -> Vec<u8> {
        let clean: String = text
            .replace("\r\n", "\r")
            .replace('\n', "\r")
            .chars()
            .filter(|c| !c.is_control() || matches!(c, '\r' | '\t'))
            .collect();
        if self.screen().bracketed_paste() {
            format!("\x1b[200~{clean}\x1b[201~").into_bytes()
        } else {
            clean.into_bytes()
        }
    }

    pub fn rows(&self) -> Vec<Row> {
        let screen = self.screen();
        let (rows, cols) = self.size();
        let cursor = (!screen.hide_cursor() && screen.scrollback() == 0).then(|| screen.cursor_position());
        let sel = self.ordered();
        (0..rows)
            .map(|r| {
                let mut row = Row {
                    text: String::new(),
                    runs: Vec::new(),
                };
                for c in 0..cols {
                    let Some(cell) = screen.cell(r, c) else { continue };
                    if cell.is_wide_continuation() {
                        continue;
                    }
                    let from = row.text.len();
                    row.text
                        .push_str(if cell.has_contents() { cell.contents() } else { " " });
                    let run = Run {
                        range: from..row.text.len(),
                        fg: cell.fgcolor(),
                        bg: cell.bgcolor(),
                        bold: cell.bold(),
                        inverse: cell.inverse() ^ (cursor == Some((r, c))),
                        selected: sel.is_some_and(|(a, b)| (r, c) >= a && (r, c) <= b),
                    };
                    match row.runs.last_mut() {
                        Some(last)
                            if {
                                Run {
                                    range: run.range.clone(),
                                    ..last.clone()
                                } == run
                            } =>
                        {
                            last.range.end = run.range.end
                        }
                        _ => row.runs.push(run),
                    }
                }
                row
            })
            .collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn term(text: &str) -> Term {
        let mut t = Term::default();
        t.feed(text.as_bytes());
        t
    }

    #[test]
    fn a_selection_reads_the_same_in_both_directions() {
        let mut t = term("hello world\r\nnext");
        t.select((0, 6), (1, 1));
        let forward = t.selected_text().unwrap();
        t.select((1, 1), (0, 6));
        assert_eq!(t.selected_text().unwrap(), forward);
        assert_eq!(forward, "world\nne");
    }

    #[test]
    fn a_double_click_selects_a_word() {
        let mut t = term("cd /var/log now");
        t.select_word(0, 5);
        assert_eq!(t.selected_text().unwrap(), "/var/log");
        t.select_word(0, 2);
        assert_eq!(t.selected_text(), None);
    }

    #[test]
    fn a_paste_cannot_press_keys() {
        let mut t = term("");
        assert_eq!(t.paste("a\nb\x03\x1b[201~"), b"a\rb[201~");
        t.feed(b"\x1b[?2004h");
        assert_eq!(t.paste("x\x1b[201~y"), b"\x1b[200~x[201~y\x1b[201~");
    }

    #[test]
    fn history_moves_and_the_selection_follows() {
        let mut t = Term::default();
        for i in 0..60 {
            t.feed(format!("line {i}\r\n").as_bytes());
        }
        t.scroll(10);
        assert_eq!(t.screen().scrollback(), 10);
        let first = t.rows()[0].text.clone();
        t.select((0, 0), (0, 3));
        t.scroll(3);
        assert_eq!(t.rows()[3].text, first);
        assert_eq!(t.selected_text().unwrap(), "line");
        t.scroll(99_999);
        assert_eq!(t.selected_text(), None, "the selected row left the screen");
        t.show_newest();
        assert_eq!(t.screen().scrollback(), 0);
    }

    #[test]
    fn rows_join_cells_that_look_the_same() {
        let t = term("\x1b[31mred\x1b[0m plain");
        let row = &t.rows()[0];
        assert_eq!(&row.text[row.runs[0].range.clone()], "red");
        assert_eq!(row.runs[0].fg, vt100::Color::Idx(1));
        assert_eq!(row.text.chars().count(), 80);
        assert!(row.runs.iter().any(|r| r.inverse), "the cursor shows");
    }

    #[test]
    fn a_very_small_size_does_not_crash() {
        let mut t = term("text");
        t.resize(0, 0);
        t.feed(b"more\r\nand more");
        t.rows();
    }
}
