//! The notice before an unused VDI desktop loses its console. The broker of the
//! Corral server decides: this asks it when the notice comes, shows the notice,
//! and says that somebody is here. The browser has the same words, in
//! `pkg/web/static/console/idle.js`.

use crate::api::{ApiError, Client};
use serde::Deserialize;
use std::time::{Duration, Instant};

/// The answer of `GET` and `POST …/idle`. Times are in seconds from now.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct Status {
    /// False for a guest that is no claimed desktop of the broker.
    pub desktop: bool,
    pub notice_in: Option<f64>,
    pub closes_in: Option<f64>,
    pub closed: bool,
    pub grace: f64,
    pub released: bool,
    /// From then on it restarts for an update, also if somebody uses it.
    pub update_in: Option<f64>,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Method {
    /// Asks when the consoles close.
    Get,
    /// Says that somebody is here.
    Post,
}

impl Method {
    pub fn name(self) -> &'static str {
        match self {
            Method::Get => "GET",
            Method::Post => "POST",
        }
    }
}

/// One question to the server.
pub fn ask(client: &Client, method: Method, path: &str) -> Result<Status, ApiError> {
    let answer = client.call(method.name(), path, None)?;
    serde_json::from_value(answer).map_err(|e| ApiError {
        message: format!("The server's answer was not what this client expects: {e}"),
        status: 0,
    })
}

/// What stands over the console.
#[derive(Clone, Debug, PartialEq)]
pub enum Notice {
    /// It closes soon, unless somebody is here.
    Soon { title: String, text: String },
    /// Somebody was here just now.
    Here,
    /// It restarts for an update, whatever the person does.
    Update { title: String, text: String },
}

/// What one console knows about it.
#[derive(Debug, Default)]
pub struct Idle {
    /// The last question. An answer to an earlier one says nothing.
    turn: u64,
    last: Status,
    closes_at: Option<Instant>,
    here_at: Option<Instant>,
    /// Somebody is here, and the server does not know it yet.
    unsaid: bool,
    /// Where the pointer was when the notice came.
    pointer: Option<(f32, f32)>,
    /// The last of `STAGES` that the person was told of, and since when.
    update: Option<(f64, Instant)>,
    /// A clock moves the countdown.
    pub counting: bool,
}

const HERE: Duration = Duration::from_secs(2);

/// The person hears of a restart for an update this many seconds before.
const STAGES: [f64; 3] = [60.0, 600.0, 3600.0];
const UPDATE_NOTICE: Duration = Duration::from_secs(60);

impl Idle {
    /// The notice of a desktop, for the pictures and tests.
    #[cfg(any(test, debug_assertions))]
    pub fn nobody(&mut self) {
        let turn = self.turn();
        let soon = Status {
            desktop: true,
            closes_in: Some(100.0),
            grace: 900.0,
            ..Status::default()
        };
        self.answer(turn, Method::Get, Ok(soon), Instant::now());
    }

    /// Begins a question. Those before it end.
    pub fn turn(&mut self) -> u64 {
        self.turn += 1;
        self.turn
    }

    pub fn is_turn(&self, turn: u64) -> bool {
        self.turn == turn
    }

    pub fn method(&self) -> Method {
        if self.unsaid { Method::Post } else { Method::Get }
    }

    /// Takes an answer, and returns how long to wait before the next question.
    /// `None`: ask no more.
    pub fn answer(
        &mut self,
        turn: u64,
        method: Method,
        answer: Result<Status, ApiError>,
        now: Instant,
    ) -> Option<Duration> {
        if !self.is_turn(turn) {
            return None;
        }
        match answer {
            Ok(status) => {
                self.unsaid &= method != Method::Post;
                // The clock of this computer can be wrong, so the server sends no times of day.
                let closes = status.closes_in.map(|s| now + seconds(s));
                if closes.is_none() || self.closes_at.is_none() {
                    self.pointer = None;
                }
                self.closes_at = closes;
                self.last = status;
                self.tell_of_update(now);
                next_question(&self.last)
            }
            // A server from before there was a notice.
            Err(e) if e.status == 404 && method == Method::Get => {
                self.closes_at = None;
                None
            }
            // The server restarts, or the network is away.
            Err(e) => {
                if (400..500).contains(&e.status) {
                    self.unsaid = false; // It heard it, and there is nothing to keep.
                }
                let soon = method == Method::Post || self.closes_at.is_some();
                Some(Duration::from_secs(if soon { 2 } else { 60 }))
            }
        }
    }

    fn tell_of_update(&mut self, now: Instant) {
        let left = self.last.update_in;
        let stage = left.and_then(|left| STAGES.into_iter().find(|s| left <= *s));
        match (stage, self.update) {
            (None, _) => self.update = None,
            // The other notice is there. This one comes after it.
            _ if self.closes_at.is_some() => {}
            (Some(stage), Some((told, _))) if stage >= told => {}
            (Some(stage), _) => self.update = Some((stage, now)),
        }
    }

    pub fn notice(&self, now: Instant) -> Option<Notice> {
        if let Some(at) = self.closes_at {
            let left = at.saturating_duration_since(now).as_secs_f64().ceil() as u64;
            let when = match left {
                0 => "now".into(),
                n => format!("in {}:{:02}", n / 60, n % 60),
            };
            return Some(Notice::Soon {
                title: format!("Nobody uses this desktop. The console closes {when}"),
                text: format!(
                    "Press a key or move the mouse to stay connected.{}",
                    match self.last.grace > 0.0 {
                        true => format!(
                            " Without that, the desktop {} {} after the console closes. {}",
                            ends(&self.last),
                            duration(self.last.grace),
                            lost(&self.last)
                        ),
                        false => String::new(),
                    }
                ),
            });
        }
        let here = self.here_at.is_some_and(|at| now.duration_since(at) < HERE);
        if here {
            return Some(Notice::Here);
        }
        let (_, since) = self.update?;
        let left = self.last.update_in?;
        (now.duration_since(since) < UPDATE_NOTICE).then(|| Notice::Update {
            title: match left > 0.0 {
                true => format!("This desktop restarts for an update in {}", duration(left)),
                false => "This desktop restarts for an update soon".into(),
            },
            text: "Save your work before that.".into(),
        })
    }

    /// Somebody used a key, a button or a finger. True if that has to go to the
    /// server now: only a notice makes it matter.
    pub fn here(&mut self, now: Instant) -> bool {
        let soon = self.closes_at.take().is_some();
        if soon {
            (self.here_at, self.unsaid) = (Some(now), true);
        }
        soon
    }

    /// The pointer is at `at`. The first place does not count: a pointer that rests
    /// can be reported when something appears under it.
    pub fn moved(&mut self, at: (f32, f32), now: Instant) -> bool {
        let before = self.pointer.replace(at);
        before.is_some_and(|b| b != at) && self.here(now)
    }

    /// The console closed. True if the server may know why.
    pub fn ended(&mut self) -> bool {
        self.turn();
        (self.closes_at, self.here_at, self.unsaid) = (None, None, false);
        self.update = None;
        self.last.desktop
    }
}

/// Why the console closed, if nobody used the desktop.
pub fn closed_text(status: &Status) -> Option<String> {
    let mut text = "Corral closed this console because nobody used the desktop.".to_string();
    if status.grace > 0.0 {
        text = format!(
            "{text} It {} in {} unless you connect again. {}",
            ends(status),
            duration(status.grace),
            lost(status)
        );
    }
    status.closed.then_some(text)
}

/// The notice lasts two minutes, so a question each minute does not miss it.
fn next_question(s: &Status) -> Option<Duration> {
    if !s.desktop {
        return None;
    }
    if s.closes_in.is_some() || s.closed {
        return Some(Duration::from_secs(5));
    }
    // The notice of an update comes at STAGES, if one of them is next.
    let update = s.update_in.and_then(|left| {
        let next = STAGES.into_iter().rev().find(|s| *s < left)?;
        Some(left - next)
    });
    let next = s.notice_in.unwrap_or(60.0).min(update.unwrap_or(60.0));
    Some(seconds(next.ceil().clamp(5.0, 60.0)))
}

/// A number of the server, whatever it is.
fn seconds(s: f64) -> Duration {
    Duration::from_secs_f64(if s.is_finite() { s.clamp(0.0, 86400.0) } else { 0.0 })
}

fn ends(s: &Status) -> &'static str {
    if s.released { "is released" } else { "stops" }
}

fn lost(s: &Status) -> &'static str {
    if s.released {
        "You lose everything on it."
    } else {
        "Unsaved work is then lost."
    }
}

/// How long a time is, as `timeParts` in `pkg/web/static/duration.js` says it:
/// minutes up to two hours, then hours and minutes, and from two days on days
/// and hours.
fn duration(seconds: f64) -> String {
    if seconds < 90.0 {
        return format!("{seconds:.0} seconds");
    }
    let mins = (seconds / 60.0).round() as u64;
    let hours = (mins + 30) / 60;
    let parts = match mins {
        ..120 => [(mins, "minute"), (0, "")],
        120..2880 => [(mins / 60, "hour"), (mins % 60, "minute")],
        _ => [(hours / 24, "day"), (hours % 24, "hour")],
    };
    let said = parts.into_iter().filter(|(n, _)| *n > 0);
    let said = said.map(|(n, unit)| format!("{n} {unit}{}", if n == 1 { "" } else { "s" }));
    said.collect::<Vec<_>>().join(" ")
}

#[cfg(test)]
mod tests {
    use super::*;

    fn soon(seconds: f64) -> Status {
        Status {
            desktop: true,
            closes_in: Some(seconds),
            grace: 900.0,
            ..Status::default()
        }
    }

    fn error(status: u16) -> Result<Status, ApiError> {
        Err(ApiError {
            message: "no".into(),
            status,
        })
    }

    #[test]
    fn the_next_question_comes_before_the_notice_ends() {
        let status = |json: &str| serde_json::from_str::<Status>(json).unwrap();
        for (json, wait) in [
            (r#"{"desktop":false,"after":0,"grace":0}"#, None),
            (r#"{"desktop":true,"after":0,"grace":900}"#, Some(60)),
            (r#"{"desktop":true,"noticeIn":1700.5}"#, Some(60)),
            (r#"{"desktop":true,"noticeIn":30.2}"#, Some(31)),
            (r#"{"desktop":true,"noticeIn":0}"#, Some(5)),
            (r#"{"desktop":true,"closesIn":90}"#, Some(5)),
            (r#"{"desktop":true,"updateIn":3620.5}"#, Some(21)),
            (r#"{"desktop":true,"updateIn":90,"noticeIn":50}"#, Some(30)),
            (r#"{"desktop":true,"updateIn":30}"#, Some(60)),
            (r#"{"desktop":true,"closesIn":-1e300}"#, Some(5)),
        ] {
            let mut idle = Idle::default();
            let turn = idle.turn();
            let next = idle.answer(turn, Method::Get, Ok(status(json)), Instant::now());
            assert_eq!(next, wait.map(Duration::from_secs), "{json}");
        }
    }

    #[test]
    fn the_notice_counts_down_and_says_what_is_lost() {
        let (mut idle, now) = (Idle::default(), Instant::now());
        let turn = idle.turn();
        idle.answer(turn, Method::Get, Ok(soon(65.0)), now);
        let Some(Notice::Soon { title, text }) = idle.notice(now) else {
            panic!("no notice");
        };
        assert!(title.ends_with("The console closes in 1:05"), "{title}");
        assert_eq!(
            text,
            "Press a key or move the mouse to stay connected. Without that, the desktop stops 15 minutes after the console closes. Unsaved work is then lost."
        );
        let Some(Notice::Soon { title, .. }) = idle.notice(now + Duration::from_secs(80)) else {
            panic!("it stays until the server says more");
        };
        assert!(title.ends_with("closes now"), "{title}");
        let mut status = soon(1.0);
        (status.released, status.closed) = (true, true);
        assert!(
            closed_text(&status).unwrap().contains(
                "It is released in 15 minutes unless you connect again. You lose everything on it."
            )
        );
        assert_eq!(closed_text(&soon(1.0)), None);
    }

    #[test]
    fn a_long_grace_time_is_said_in_hours_and_days() {
        for (grace, says) in [
            (60.0, "60 seconds"),
            (119.0 * 60.0, "119 minutes"),
            (7200.0, "2 hours"),
            (7260.0, "2 hours 1 minute"),
            (4.0 * 3600.0, "4 hours"),
            (25.0 * 3600.0, "25 hours"),
            (48.0 * 3600.0, "2 days"),
            (49.0 * 3600.0, "2 days 1 hour"),
            (168.0 * 3600.0, "7 days"),
        ] {
            let (mut idle, now) = (Idle::default(), Instant::now());
            let turn = idle.turn();
            let status = Status {
                grace,
                closed: true,
                ..soon(100.0)
            };
            idle.answer(turn, Method::Get, Ok(status.clone()), now);
            let Some(Notice::Soon { text, .. }) = idle.notice(now) else {
                panic!("no notice");
            };
            let stops = format!("the desktop stops {says} after the console closes.");
            assert!(text.contains(&stops), "{grace}: {text}");
            let closed = closed_text(&status).unwrap();
            let stops = format!("It stops in {says} unless you connect again.");
            assert!(closed.contains(&stops), "{grace}: {closed}");
        }
    }

    #[test]
    fn somebody_here_is_said_until_the_server_hears_it() {
        let (mut idle, now) = (Idle::default(), Instant::now());
        assert!(!idle.here(now), "nobody asked");
        let first = idle.turn();
        idle.answer(first, Method::Get, Ok(soon(100.0)), now);
        // The pointer rests where the notice appears.
        assert!(!idle.moved((5.0, 5.0), now) && !idle.moved((5.0, 5.0), now));
        assert!(idle.moved((6.0, 5.0), now));
        assert_eq!(
            (idle.notice(now), idle.method()),
            (Some(Notice::Here), Method::Post)
        );
        assert!(!idle.here(now), "once is enough");
        let post = idle.turn();
        // An answer from before does not bring the notice back.
        assert_eq!(idle.answer(first, Method::Get, Ok(soon(99.0)), now), None);
        // The server does not hear it. This does not wait a minute.
        let wait = idle.answer(post, Method::Post, error(0), now).unwrap();
        assert!(wait <= Duration::from_secs(5));
        assert_eq!(idle.method(), Method::Post);
        let status = Status {
            desktop: true,
            notice_in: Some(1800.0),
            ..Status::default()
        };
        idle.answer(post, Method::Post, Ok(status), now);
        assert_eq!(idle.method(), Method::Get);
        assert_eq!(idle.notice(now + HERE), None);
    }

    #[test]
    fn a_restart_for_an_update_is_told_three_times() {
        let (mut idle, start) = (Idle::default(), Instant::now());
        let mut seen: Vec<String> = Vec::new();
        for minute in 0..70 {
            let now = start + Duration::from_secs(minute * 60);
            let status = Status {
                desktop: true,
                update_in: Some((3720.0 - minute as f64 * 60.0).max(0.0)),
                ..Status::default()
            };
            let turn = idle.turn();
            idle.answer(turn, Method::Get, Ok(status), now);
            if let Some(Notice::Update { title, .. }) = idle.notice(now) {
                seen.push(title.replace("This desktop restarts for an update ", ""));
            }
            assert_eq!(idle.notice(now + UPDATE_NOTICE), None, "it does not stay");
            assert!(!idle.here(now), "a key is no yes to the update");
        }
        assert_eq!(seen, ["in 60 minutes", "in 10 minutes", "in 60 seconds"]);
    }

    #[test]
    fn a_server_that_does_not_know_it_is_not_asked_again() {
        let (mut idle, now) = (Idle::default(), Instant::now());
        let turn = idle.turn();
        assert_eq!(idle.answer(turn, Method::Get, error(404), now), None);
        // One that restarts is.
        for status in [0, 401, 502] {
            let wait = idle.answer(turn, Method::Get, error(status), now);
            assert_eq!(wait, Some(Duration::from_secs(60)), "{status}");
        }
    }
}
