//! After a live migration the integrated display is in another pod, and the
//! console connects to it by itself. The dashboard has the same rule, in
//! pkg/web/static/console/moved.js. Both desktop apps use this one.

use serde_json::Value;
use std::time::Duration;

/// About half a minute, for the cluster to say where the VM is.
pub const TRIES: u32 = 8;

/// How long to wait before the question number `attempt`, which starts at zero.
pub fn delay(attempt: u32) -> Duration {
    Duration::from_secs((1 << attempt.min(3)).min(5))
}

/// The pod of the integrated display, from the answer of GET …/rdp.
pub fn pod(answer: &Value) -> Option<String> {
    let pod = answer["pod"].as_str().filter(|p| !p.is_empty())?;
    (answer["display"] == true).then(|| pod.to_string())
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Next {
    Reconnect,
    /// Ask again, as the question with this number.
    Ask(u32),
    /// The pod is the same: another viewer can have taken the console.
    Stop,
}

/// What follows the answer to question `attempt` about a session with `from`.
pub fn next(from: &str, now: Option<&str>, attempt: u32) -> Next {
    match now {
        Some(now) if now != from => Next::Reconnect,
        _ if attempt + 1 < TRIES => Next::Ask(attempt + 1),
        _ => Next::Stop,
    }
}
