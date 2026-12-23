//! What fingers on a console mean. Rules T1 to T8 of docs/client-gestures.md.
//!
//! It takes the touches and gives actions back, and it knows nothing of the
//! window, so a test can drive it. It follows pkg/web/static/console/touch.js,
//! so a hand that learned one client knows the other.

use std::time::Duration;

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Mode {
    /// The pointer is where the finger is.
    #[default]
    Direct,
    /// The finger moves a cursor, as on a laptop's trackpad.
    Trackpad,
    /// One finger moves the zoomed view, for a hand that cannot use three.
    Pan,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Finger {
    Left,
    Middle,
    Right,
}

/// A place is absent in trackpad mode, where the cursor has its own.
type At = Option<(f32, f32)>;

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Action {
    Click(Finger, At),
    Press(At),
    Release(At),
    Move(f32, f32),
    Nudge(f32, f32),
    Scroll {
        x: f32,
        y: f32,
        dx: f32,
        dy: f32,
    },
    Zoom {
        factor: f32,
        x: f32,
        y: f32,
    },
    Pan(f32, f32),
    /// A long press has begun.
    Hold,
}

/// How far a finger wanders during a tap.
const SLOP: f32 = 12.0;
pub const HOLD: Duration = Duration::from_millis(550);
/// A tap with several fingers may take this long.
const TAP: Duration = Duration::from_millis(700);
/// A second tap this soon is a double-click…
const AGAIN: Duration = Duration::from_millis(450);
/// …and this near it lands exactly on the first one.
const AGAIN_NEAR: f32 = 40.0;

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
enum Kind {
    #[default]
    None,
    Wait,
    Drag,
    Hold,
    Scroll,
    Zoom,
    Pan,
    Done,
}

#[derive(Clone, Copy, Debug, Default)]
struct Mark {
    x: f32,
    y: f32,
    gap: f32,
}

#[derive(Default)]
pub struct Touch {
    pub mode: Mode,
    fingers: Vec<(u64, f32, f32)>,
    kind: Kind,
    /// The mode when the gesture began.
    how: Mode,
    most: usize,
    began: Duration,
    /// Counts gestures, so a timer that is late does nothing.
    turn: u64,
    first: (f32, f32),
    from: Mark,
    last: Mark,
    pressed: bool,
    tapped: Option<(f32, f32, Duration)>,
}

fn far(a: (f32, f32), b: (f32, f32)) -> f32 {
    (a.0 - b.0).hypot(a.1 - b.1)
}

impl Touch {
    fn mark(&self) -> Mark {
        let n = self.fingers.len().max(1) as f32;
        let sum = |f: fn(&(u64, f32, f32)) -> f32| self.fingers.iter().map(f).sum::<f32>() / n;
        let gap = match self.fingers.as_slice() {
            [a, b, ..] => far((a.1, a.2), (b.1, b.2)),
            _ => 0.0,
        };
        Mark {
            x: sum(|f| f.1),
            y: sum(|f| f.2),
            gap,
        }
    }

    fn place(&self, p: (f32, f32)) -> At {
        (self.how != Mode::Trackpad).then_some(p)
    }

    fn let_go(&mut self, p: (f32, f32), out: &mut Vec<Action>) {
        if std::mem::take(&mut self.pressed) {
            out.push(Action::Release(self.place(p)));
        }
    }

    /// Fingers are on the screen.
    pub fn busy(&self) -> bool {
        !self.fingers.is_empty()
    }

    /// A finger came down. If it starts a gesture, call [`Self::held`] with the
    /// number after [`HOLD`].
    pub fn start(&mut self, id: u64, x: f32, y: f32, now: Duration) -> Option<u64> {
        self.fingers.retain(|f| f.0 != id);
        self.fingers.push((id, x, y));
        let mut timer = None;
        if self.fingers.len() == 1 {
            (self.kind, self.how, self.most) = (Kind::Wait, self.mode, 1);
            (self.began, self.first) = (now, (x, y));
            self.turn += 1;
            timer = Some(self.turn);
        } else if self.kind == Kind::Wait || (self.kind == Kind::Drag && self.how == Mode::Trackpad) {
            // In trackpad mode a finger that moved early only moved the cursor,
            // so the gesture can still turn into one with two fingers.
            self.kind = Kind::Wait;
            self.most = self.most.max(self.fingers.len());
        }
        self.from = self.mark();
        self.last = self.from;
        timer
    }

    /// The time of [`HOLD`] is over for the gesture `turn`.
    pub fn held(&mut self, turn: u64) -> Vec<Action> {
        if turn != self.turn || self.kind != Kind::Wait || self.most != 1 || self.how == Mode::Pan {
            return Vec::new();
        }
        self.kind = Kind::Hold;
        let mut out = vec![Action::Hold];
        if self.how == Mode::Trackpad {
            self.pressed = true;
            out.push(Action::Press(None));
        }
        out
    }

    /// Decides what a gesture that has begun to move is.
    fn begin(&mut self, now: Mark, out: &mut Vec<Action>) -> bool {
        if self.most == 1 {
            self.kind = if self.how == Mode::Pan {
                Kind::Pan
            } else {
                Kind::Drag
            };
            if self.how == Mode::Direct {
                self.pressed = true;
                out.push(Action::Press(Some(self.first)));
            }
            return true;
        }
        let moved = far((now.x, now.y), (self.from.x, self.from.y));
        let stretched = (now.gap - self.from.gap).abs();
        self.kind = if self.most == 2 && stretched > SLOP * 1.5 && stretched > moved {
            Kind::Zoom
        } else if moved > SLOP {
            if self.most == 2 { Kind::Scroll } else { Kind::Pan }
        } else {
            return false;
        };
        true
    }

    pub fn slide(&mut self, id: u64, x: f32, y: f32) -> Vec<Action> {
        let mut out = Vec::new();
        let Some(f) = self.fingers.iter_mut().find(|f| f.0 == id) else {
            return out;
        };
        (f.1, f.2) = (x, y);
        if matches!(self.kind, Kind::None | Kind::Done) {
            return out;
        }
        let now = self.mark();
        if self.kind == Kind::Wait
            && ((self.most == 1 && far((x, y), self.first) <= SLOP) || !self.begin(now, &mut out))
        {
            return out;
        }
        let (dx, dy) = (now.x - self.last.x, now.y - self.last.y);
        match (self.kind, self.how) {
            (Kind::Drag, Mode::Direct) => out.push(Action::Move(x, y)),
            (Kind::Drag, _) | (Kind::Hold, Mode::Trackpad) => out.push(Action::Nudge(dx, dy)),
            // A4: to move away takes a long press back.
            (Kind::Hold, _) if far((x, y), self.first) > SLOP * 2.0 => self.kind = Kind::Done,
            (Kind::Scroll, _) => out.push(Action::Scroll {
                x: now.x,
                y: now.y,
                dx,
                dy,
            }),
            (Kind::Pan, _) => out.push(Action::Pan(dx, dy)),
            (Kind::Zoom, _) if self.last.gap > 0.0 => {
                out.push(Action::Zoom {
                    factor: now.gap / self.last.gap,
                    x: now.x,
                    y: now.y,
                });
                if dx != 0.0 || dy != 0.0 {
                    out.push(Action::Pan(dx, dy));
                }
            }
            _ => {}
        }
        self.last = now;
        out
    }

    pub fn end(&mut self, id: u64, now: Duration) -> Vec<Action> {
        let mut out = Vec::new();
        let Some(i) = self.fingers.iter().position(|f| f.0 == id) else {
            return out;
        };
        let (_, x, y) = self.fingers.remove(i);
        if self.busy() {
            // One finger is up. What the others do now is the end of this
            // gesture and not a new one.
            if self.kind != Kind::Wait {
                self.let_go((x, y), &mut out);
                self.kind = Kind::Done;
            }
            return out;
        }
        let quick = self.most == 1 || now.saturating_sub(self.began) < TAP;
        if self.kind == Kind::Wait && quick {
            let button = match self.most {
                1 => Finger::Left,
                2 => Finger::Right,
                _ => Finger::Middle,
            };
            let mut at = self.place(self.first);
            if at.is_some() {
                let again = self.tapped.filter(|t| {
                    button == Finger::Left
                        && now.saturating_sub(t.2) < AGAIN
                        && far(self.first, (t.0, t.1)) < AGAIN_NEAR
                });
                let (x, y) = again.map_or(self.first, |t| (t.0, t.1));
                at = Some((x, y));
                self.tapped = (button == Finger::Left).then_some((x, y, now));
            }
            out.push(Action::Click(button, at));
        } else if self.kind == Kind::Hold && self.how == Mode::Direct {
            out.push(Action::Click(Finger::Right, Some(self.first)));
        }
        self.let_go((x, y), &mut out);
        self.kind = Kind::None;
        out
    }

    /// The system took the touches away.
    pub fn cancel(&mut self) -> Vec<Action> {
        let mut out = Vec::new();
        let p = self.fingers.first().map_or(self.first, |f| (f.1, f.2));
        self.fingers.clear();
        self.let_go(p, &mut out);
        self.kind = Kind::None;
        out
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const A: (f32, f32) = (100.0, 100.0);
    const B: (f32, f32) = (160.0, 100.0);
    const C: (f32, f32) = (220.0, 100.0);

    /// Fingers and a clock that the test turns.
    struct Rig {
        t: Touch,
        now: Duration,
        timer: Option<(u64, Duration)>,
        out: Vec<Action>,
    }

    fn rig(mode: Mode) -> Rig {
        Rig {
            t: Touch {
                mode,
                ..Touch::default()
            },
            now: Duration::from_secs(9),
            timer: None,
            out: Vec::new(),
        }
    }

    impl Rig {
        fn down(&mut self, at: &[(f32, f32)]) {
            for (i, p) in at.iter().enumerate() {
                if let Some(turn) = self.t.start(i as u64, p.0, p.1, self.now) {
                    self.timer = Some((turn, self.now + HOLD));
                }
            }
        }
        fn wait(&mut self, ms: u64) {
            self.now += Duration::from_millis(ms);
            if let Some((turn, _)) = self.timer.take_if(|t| t.1 <= self.now) {
                self.out.extend(self.t.held(turn));
            }
        }
        fn slide(&mut self, from: &[(f32, f32)], to: &[(f32, f32)]) {
            for step in 1..=5 {
                for (i, (a, b)) in from.iter().zip(to).enumerate() {
                    let part = step as f32 / 5.0;
                    let (x, y) = (a.0 + (b.0 - a.0) * part, a.1 + (b.1 - a.1) * part);
                    self.out.extend(self.t.slide(i as u64, x, y));
                }
            }
        }
        fn up(&mut self, n: u64) {
            for id in 0..n {
                self.out.extend(self.t.end(id, self.now));
            }
        }
        /// The kinds of action, each named once.
        fn kinds(&self) -> Vec<&'static str> {
            let mut names = Vec::new();
            for a in &self.out {
                let name = match a {
                    Action::Click(..) => "click",
                    Action::Press(_) => "press",
                    Action::Release(_) => "release",
                    Action::Move(..) => "move",
                    Action::Nudge(..) => "nudge",
                    Action::Scroll { .. } => "scroll",
                    Action::Zoom { .. } => "zoom",
                    Action::Pan(..) => "pan",
                    Action::Hold => "hold",
                };
                if !names.contains(&name) {
                    names.push(name);
                }
            }
            names
        }
    }

    #[test]
    fn one_two_and_three_fingers_tap_left_right_and_middle() {
        for (at, button) in [
            (&[A][..], Finger::Left),
            (&[A, B], Finger::Right),
            (&[A, B, C], Finger::Middle),
        ] {
            let mut r = rig(Mode::Direct);
            r.down(at);
            r.wait(60);
            r.up(at.len() as u64);
            assert_eq!(r.out, [Action::Click(button, Some(A))]);
        }
    }

    #[test]
    fn a_tap_in_trackpad_mode_has_no_place() {
        let mut r = rig(Mode::Trackpad);
        r.down(&[A]);
        r.up(1);
        assert_eq!(r.out, [Action::Click(Finger::Left, None)]);
    }

    #[test]
    fn a_finger_that_trembles_still_taps() {
        let mut r = rig(Mode::Direct);
        r.down(&[A]);
        r.slide(&[A], &[(106.0, 104.0)]);
        r.up(1);
        assert_eq!(r.kinds(), ["click"]);
    }

    #[test]
    fn the_second_tap_of_two_lands_on_the_first() {
        let mut r = rig(Mode::Direct);
        let near = (118.0, 90.0);
        for (at, pause) in [(A, 200), (near, 2000), (near, 0)] {
            r.down(&[at]);
            r.up(1);
            r.wait(pause);
        }
        let click = |at| Action::Click(Finger::Left, Some(at));
        assert_eq!(r.out, [click(A), click(A), click(near)]);
    }

    #[test]
    fn a_drag_presses_the_button_from_where_it_began() {
        let mut r = rig(Mode::Direct);
        r.down(&[A]);
        r.slide(&[A], &[(200.0, 140.0)]);
        r.up(1);
        assert_eq!(r.out[0], Action::Press(Some(A)));
        assert_eq!(r.kinds(), ["press", "move", "release"]);
        assert_eq!(r.out.last(), Some(&Action::Release(Some((200.0, 140.0)))));
    }

    #[test]
    fn a_drag_in_trackpad_mode_only_moves_the_cursor() {
        let mut r = rig(Mode::Trackpad);
        r.down(&[A]);
        r.slide(&[A], &[(200.0, 140.0)]);
        r.up(1);
        assert_eq!(r.kinds(), ["nudge"]);
    }

    #[test]
    fn two_fingers_scroll_and_three_move_the_view() {
        let mut r = rig(Mode::Direct);
        r.down(&[A, B]);
        r.slide(&[A, B], &[(100.0, 200.0), (160.0, 200.0)]);
        r.up(2);
        assert_eq!(r.kinds(), ["scroll"]);
        let mut r = rig(Mode::Direct);
        r.down(&[A, B, C]);
        r.slide(&[A, B, C], &[(40.0, 100.0), (100.0, 100.0), (160.0, 100.0)]);
        r.up(3);
        assert_eq!(r.kinds(), ["pan"]);
    }

    #[test]
    fn a_long_press_is_a_right_click_and_moving_away_takes_it_back() {
        let mut r = rig(Mode::Direct);
        r.down(&[A]);
        r.wait(550);
        assert_eq!(r.kinds(), ["hold"]);
        r.up(1);
        assert_eq!(r.out.last(), Some(&Action::Click(Finger::Right, Some(A))));
        let mut r = rig(Mode::Direct);
        r.down(&[A]);
        r.wait(550);
        r.slide(&[A], &[(180.0, 100.0)]);
        r.up(1);
        assert_eq!(r.kinds(), ["hold"]);
    }

    #[test]
    fn a_long_press_in_trackpad_mode_holds_the_button() {
        let mut r = rig(Mode::Trackpad);
        r.down(&[A]);
        r.wait(550);
        r.slide(&[A], &[(180.0, 100.0)]);
        r.up(1);
        assert_eq!(r.kinds(), ["hold", "press", "nudge", "release"]);
    }

    #[test]
    fn a_timer_of_an_earlier_gesture_does_nothing() {
        let mut r = rig(Mode::Direct);
        r.down(&[A]);
        let (old, _) = r.timer.unwrap();
        r.up(1);
        r.down(&[A]);
        assert!(r.t.held(old).is_empty());
    }

    #[test]
    fn a_pinch_zooms_around_the_fingers() {
        let mut r = rig(Mode::Direct);
        r.down(&[A, B]);
        r.slide(&[A, B], &[(70.0, 100.0), (190.0, 100.0)]);
        r.up(2);
        assert!(r.kinds().iter().all(|k| ["zoom", "pan"].contains(k)));
        let zooms: Vec<(f32, f32)> = r
            .out
            .iter()
            .filter_map(|a| match a {
                Action::Zoom { factor, x, .. } => Some((*factor, *x)),
                _ => None,
            })
            .collect();
        let factor: f32 = zooms.iter().map(|z| z.0).product();
        assert!(factor > 1.3 && factor < 2.001, "zoomed by {factor}");
        assert_eq!(zooms.last().unwrap().1, 130.0);
    }

    #[test]
    fn one_finger_moves_the_view_when_the_bar_says_so() {
        let mut r = rig(Mode::Pan);
        r.down(&[A]);
        r.wait(550);
        r.slide(&[A], &[(180.0, 100.0)]);
        r.up(1);
        assert_eq!(r.kinds(), ["pan"]);
    }

    #[test]
    fn lifting_one_finger_of_two_does_not_turn_into_a_drag() {
        let mut r = rig(Mode::Direct);
        r.down(&[A, B]);
        r.slide(&[A, B], &[(100.0, 200.0), (160.0, 200.0)]);
        r.out.extend(r.t.end(1, r.now));
        let before = r.out.len();
        r.slide(&[(100.0, 200.0)], &[(100.0, 300.0)]);
        r.up(1);
        assert_eq!(r.out.len(), before);
    }

    #[test]
    fn a_touch_that_the_system_takes_away_lets_go_of_the_button() {
        let mut r = rig(Mode::Direct);
        r.down(&[A]);
        r.slide(&[A], &[(200.0, 140.0)]);
        let end = r.t.cancel();
        assert_eq!(end, [Action::Release(Some((200.0, 140.0)))]);
        r.down(&[A]);
        r.up(1);
        assert!(matches!(r.out.last(), Some(Action::Click(..))));
    }
}
