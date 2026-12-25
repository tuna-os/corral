//! The HTTP client for `corral web`.

use crate::model::{Ct, VdiDesktop, Vm};
use serde::de::DeserializeOwned;
use serde_json::Value;
use std::io::Read;
use std::time::Duration;

#[derive(Clone, Debug, PartialEq)]
pub struct ApiError {
    pub message: String,
    /// Zero when no server answered.
    pub status: u16,
}

impl std::fmt::Display for ApiError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.message)
    }
}

pub type Result<T> = std::result::Result<T, ApiError>;

#[derive(Clone)]
pub struct Client {
    base: String,
    token: Option<String>,
    agent: ureq::Agent,
    /// Uploads, downloads and moves take as long as the data takes.
    slow: ureq::Agent,
}

fn agent(limit: Option<Duration>) -> ureq::Agent {
    ureq::Agent::config_builder()
        .http_status_as_error(false)
        // A redirect could carry the token to another host.
        .max_redirects(0)
        .timeout_connect(Some(Duration::from_secs(10)))
        .timeout_global(limit)
        .build()
        .new_agent()
}

/// Escapes one path segment or query value.
pub fn escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => out.push(b as char),
            _ => out.push_str(&format!("%{b:02X}")),
        }
    }
    out
}

/// Turns what a person types into a base URL: `host:8006` becomes `http://host:8006`.
pub fn normalize_server(input: &str) -> std::result::Result<String, String> {
    let s = input.trim();
    if s.is_empty() {
        return Err("Enter the address of a Corral server.".into());
    }
    let s = if s.contains("://") {
        s.to_string()
    } else {
        format!("http://{s}")
    };
    let Some(host) = s.strip_prefix("http://").or_else(|| s.strip_prefix("https://")) else {
        return Err("The address must start with http:// or https://.".into());
    };
    let host = host.trim_end_matches('/');
    if host.is_empty()
        || host.contains(char::is_whitespace)
        || host.contains('@')
        || host.contains(['?', '#'])
    {
        return Err("That is not a server address.".into());
    }
    Ok(s.trim_end_matches('/').to_string())
}

/// True if a token sent to this server can be read on the way.
pub fn is_exposed(base: &str) -> bool {
    let Some(rest) = base.strip_prefix("http://") else {
        return false;
    };
    let authority = rest.split('/').next().unwrap_or("");
    let host = match authority.strip_prefix('[') {
        Some(v6) => v6.split(']').next().unwrap_or(""),
        None => authority.split(':').next().unwrap_or(""),
    };
    !(host == "localhost"
        || host == "::1"
        || host
            .parse::<std::net::Ipv4Addr>()
            .is_ok_and(|ip| ip.is_loopback()))
}

/// `/api/vms/{namespace}/{name}{suffix}`, with the guest's context and peer.
pub fn vm_path(vm: &Vm, suffix: &str) -> String {
    let ns = if vm.namespace.is_empty() {
        "-"
    } else {
        &vm.namespace
    };
    with_context(
        &format!("/api/vms/{}/{}{suffix}", escape(ns), escape(&vm.name)),
        vm,
    )
}

fn with_context(path: &str, vm: &Vm) -> String {
    let mut query = Vec::new();
    if !vm.context.is_empty() {
        query.push(format!("context={}", escape(&vm.context)));
    }
    join_query(path, &query)
}

pub fn join_query(path: &str, query: &[String]) -> String {
    if query.is_empty() {
        return path.to_string();
    }
    format!(
        "{path}{}{}",
        if path.contains('?') { '&' } else { '?' },
        query.join("&")
    )
}

pub fn ct_path(ct: &Ct, suffix: &str) -> String {
    let ns = if ct.namespace.is_empty() {
        "-"
    } else {
        &ct.namespace
    };
    format!("/api/cts/{}/{}{suffix}", escape(ns), escape(&ct.name))
}

/// Where the VDI broker has a pool or a desktop: `what` is `pools` or `desktops`.
/// An ID is `kind/namespace/name`, and the server takes each part on its own.
pub fn vdi_path(what: &str, id: &str, action: &str) -> String {
    let id: Vec<String> = id.split('/').map(escape).collect();
    format!("/api/vdi/{what}/{}/{action}", id.join("/"))
}

pub fn console_path(kind: &str, vm: &Vm) -> String {
    let ns = if vm.namespace.is_empty() {
        "-"
    } else {
        &vm.namespace
    };
    with_context(&format!("/api/{kind}/{}/{}", escape(ns), escape(&vm.name)), vm)
}

/// Where the VDI broker says when the console of a desktop closes. None for a
/// guest of another Corral, whose desktops this server does not know.
pub fn idle_path(vm: &Vm) -> Option<String> {
    let kind = match &*vm.backend {
        "container" | "ct" => "ct",
        _ => "vm",
    };
    let id = format!("{kind}/{}/{}", vm.namespace, vm.name);
    let known = vm.peer.is_empty() && !vm.namespace.is_empty();
    known.then(|| with_context(&vdi_path("desktops", &id, "idle"), vm))
}

/// Where a guest with Corral's display takes a file. None when it takes none:
/// a VM that another Corral relays has to be opened there.
pub fn guest_file_path(vm: &Vm, file: &str) -> Option<String> {
    let path = console_path("files", vm);
    let name = [format!("name={}", escape(file))];
    (vm.display_files && vm.peer.is_empty()).then(|| join_query(&path, &name))
}

fn error_from(status: u16, body: &str) -> ApiError {
    let message = serde_json::from_str::<Value>(body)
        .ok()
        .and_then(|v| v.get("error").and_then(Value::as_str).map(str::to_string))
        .filter(|m| !m.is_empty())
        .unwrap_or_else(|| match status {
            401 => "The server needs a token, or the token is wrong.".into(),
            403 => "You do not have permission to do this.".into(),
            300..=399 => "The server sent a redirect. Use the address it redirects to.".into(),
            _ => format!("The server answered with an error ({status})."),
        });
    ApiError { message, status }
}

/// A pool's answer to a person who asks for a desktop.
#[derive(Clone, Debug, PartialEq)]
pub enum Claim {
    Desktop(Box<VdiDesktop>),
    /// The pool makes one for them: what it says, and when to ask again.
    Making(String, Duration),
}

fn claim_from(status: u16, text: &str) -> Result<Claim> {
    if (200..300).contains(&status) {
        return parse(text).map(|d| Claim::Desktop(Box::new(d)));
    }
    let answer: Value = serde_json::from_str(text).unwrap_or_default();
    let refused = error_from(status, text);
    if answer["making"] != true {
        return Err(refused);
    }
    let seconds = answer["retryAfter"].as_u64().unwrap_or(5).clamp(1, 60);
    Ok(Claim::Making(refused.message, Duration::from_secs(seconds)))
}

fn unreachable(e: impl std::fmt::Display) -> ApiError {
    ApiError {
        message: format!("Cannot reach the server: {e}"),
        status: 0,
    }
}

impl Client {
    pub fn new(base: String, token: Option<String>) -> Self {
        Self {
            base,
            token: token.map(|t| t.trim().to_string()).filter(|t| !t.is_empty()),
            agent: agent(Some(Duration::from_secs(60))),
            slow: agent(None),
        }
    }

    pub fn base(&self) -> &str {
        &self.base
    }

    pub fn token(&self) -> Option<&str> {
        self.token.as_deref()
    }

    /// The address of a WebSocket on the same server.
    pub fn ws_url(&self, path: &str) -> String {
        let base = match self.base.strip_prefix("https") {
            Some(rest) => format!("wss{rest}"),
            None => format!("ws{}", self.base.strip_prefix("http").unwrap_or(&self.base)),
        };
        format!("{base}{path}")
    }

    fn send(&self, agent: &ureq::Agent, method: &str, path: &str, body: Option<&Value>) -> Result<String> {
        let (status, text) = self.exchange(agent, method, path, body)?;
        if !(200..300).contains(&status) {
            return Err(error_from(status, &text));
        }
        Ok(text)
    }

    /// The status and the text of the answer, also of a refusal.
    fn exchange(
        &self,
        agent: &ureq::Agent,
        method: &str,
        path: &str,
        body: Option<&Value>,
    ) -> Result<(u16, String)> {
        let mut req = ureq::http::Request::builder()
            .method(method)
            .uri(format!("{}{path}", self.base))
            .header("Accept", "application/json");
        if let Some(t) = &self.token {
            req = req.header("Authorization", format!("Bearer {t}"));
        }
        let answer = match body {
            Some(v) => {
                let req = req
                    .header("Content-Type", "application/json")
                    .body(v.to_string())
                    .map_err(unreachable)?;
                agent.run(req)
            }
            None => agent.run(req.body(()).map_err(unreachable)?),
        };
        let mut answer = answer.map_err(unreachable)?;
        let status = answer.status().as_u16();
        let text = answer
            .body_mut()
            .with_config()
            .limit(64 << 20)
            .read_to_string()
            .map_err(unreachable)?;
        Ok((status, text))
    }

    /// Asks a pool for a desktop.
    pub fn claim(&self, pool: &str) -> Result<Claim> {
        let path = vdi_path("pools", pool, "claim");
        let (status, text) = self.exchange(&self.slow, "POST", &path, None)?;
        claim_from(status, &text)
    }

    pub fn get<T: DeserializeOwned>(&self, path: &str) -> Result<T> {
        parse(&self.send(&self.agent, "GET", path, None)?)
    }

    /// Sends a change. An empty answer reads as `null`.
    pub fn call(&self, method: &str, path: &str, body: Option<Value>) -> Result<Value> {
        parse(&self.send(&self.agent, method, path, body.as_ref())?)
    }

    pub fn call_slow(&self, method: &str, path: &str, body: Option<Value>) -> Result<Value> {
        parse(&self.send(&self.slow, method, path, body.as_ref())?)
    }

    /// Streams a download to a file. The file appears only when it is complete.
    pub fn download(&self, path: &str, to: &std::path::Path) -> Result<u64> {
        let mut req = self.slow.get(format!("{}{path}", self.base));
        if let Some(t) = &self.token {
            req = req.header("Authorization", format!("Bearer {t}"));
        }
        let mut answer = req.call().map_err(unreachable)?;
        let status = answer.status().as_u16();
        if !(200..300).contains(&status) {
            let text = answer.body_mut().read_to_string().unwrap_or_default();
            return Err(error_from(status, &text));
        }
        let local = |e: std::io::Error| ApiError {
            message: format!("Cannot write {}: {e}", to.display()),
            status: 0,
        };
        let mut part = to.as_os_str().to_owned();
        part.push(".part");
        let part = std::path::PathBuf::from(part);
        let copied = std::fs::File::create(&part)
            .and_then(|mut f| std::io::copy(&mut answer.body_mut().as_reader(), &mut f))
            .and_then(|n| std::fs::rename(&part, to).map(|()| n));
        if copied.is_err() {
            let _ = std::fs::remove_file(&part);
        }
        copied.map_err(local)
    }

    /// Streams a file to the upload endpoint, which reads the raw body.
    pub fn upload(&self, path: &str, from: &std::path::Path) -> Result<Value> {
        let local = |e: std::io::Error| ApiError {
            message: format!("Cannot read {}: {e}", from.display()),
            status: 0,
        };
        let file = std::fs::File::open(from).map_err(local)?;
        let size = file.metadata().map_err(local)?.len();
        let mut req = self
            .slow
            .post(format!("{}{path}", self.base))
            .header("Content-Type", "application/octet-stream")
            .header("Content-Length", size.to_string());
        if let Some(t) = &self.token {
            req = req.header("Authorization", format!("Bearer {t}"));
        }
        let mut answer = req
            .send(ureq::SendBody::from_owned_reader(file.take(size)))
            .map_err(unreachable)?;
        let status = answer.status().as_u16();
        let text = answer.body_mut().read_to_string().map_err(unreachable)?;
        if !(200..300).contains(&status) {
            return Err(error_from(status, &text));
        }
        parse(&text)
    }
}

fn parse<T: DeserializeOwned>(text: &str) -> Result<T> {
    let text = if text.trim().is_empty() { "null" } else { text };
    serde_json::from_str(text).map_err(|e| ApiError {
        message: format!("The server's answer was not what this client expects: {e}"),
        status: 0,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_pool_that_makes_a_desktop_is_not_a_failure() {
        let made = claim_from(200, r#"{"id":"vm/lab/desk-1"}"#);
        assert!(matches!(made, Ok(Claim::Desktop(d)) if d.id == "vm/lab/desk-1"));
        let making = r#"{"error":"Your desktop is being made","making":true,"retryAfter":7}"#;
        assert_eq!(
            claim_from(409, making),
            Ok(Claim::Making(
                "Your desktop is being made".into(),
                Duration::from_secs(7)
            ))
        );
        let none = claim_from(409, r#"{"error":"no free desktop"}"#).unwrap_err();
        assert_eq!((none.status, &*none.message), (409, "no free desktop"));
        assert!(claim_from(502, "<html>").is_err());
    }

    #[test]
    fn a_desktop_keeps_the_slashes_of_its_id() {
        // The server's route is /api/vdi/desktops/{kind}/{ns}/{member}/start.
        let path = vdi_path("desktops", "vm/lab/desk-1", "start");
        assert_eq!(path, "/api/vdi/desktops/vm/lab/desk-1/start");
        assert_eq!(
            vdi_path("pools", "vm/a b/?", "claim"),
            "/api/vdi/pools/vm/a%20b/%3F/claim"
        );
    }

    #[test]
    fn the_broker_is_asked_about_its_own_desktops() {
        let mut vm = Vm {
            name: "desk-1".into(),
            namespace: "lab".into(),
            backend: "kubevirt".into(),
            ..Vm::default()
        };
        assert_eq!(idle_path(&vm).unwrap(), "/api/vdi/desktops/vm/lab/desk-1/idle");
        vm.context = "c d".into();
        assert!(idle_path(&vm).unwrap().ends_with("/idle?context=c%20d"));
        (vm.context, vm.backend) = (String::new(), "container".into());
        assert_eq!(idle_path(&vm).unwrap(), "/api/vdi/desktops/ct/lab/desk-1/idle");
        vm.peer = "east".into();
        assert_eq!(idle_path(&vm), None);
    }

    #[test]
    fn an_address_gets_a_scheme() {
        assert_eq!(
            normalize_server(" localhost:8006/ ").unwrap(),
            "http://localhost:8006"
        );
        assert_eq!(
            normalize_server("https://corral.example").unwrap(),
            "https://corral.example"
        );
        for bad in ["", "ftp://x", "http://", "http://a b", "http://user:pw@host"] {
            assert!(normalize_server(bad).is_err(), "{bad}");
        }
    }

    #[test]
    fn only_plain_http_to_another_host_is_exposed() {
        assert!(!is_exposed("http://127.0.0.1:8006"));
        assert!(!is_exposed("http://[::1]:8006"));
        assert!(!is_exposed("https://corral.example"));
        assert!(is_exposed("http://corral.example"));
        assert!(is_exposed("http://127.evil.example"));
        assert!(is_exposed("http://localhost.example"));
    }

    #[test]
    fn a_guest_path_escapes_each_part() {
        let vm = Vm {
            name: "a/b".into(),
            context: "c d".into(),
            ..Vm::default()
        };
        assert_eq!(vm_path(&vm, "/start"), "/api/vms/-/a%2Fb/start?context=c%20d");
        assert_eq!(console_path("vnc", &vm), "/api/vnc/-/a%2Fb?context=c%20d");
    }

    #[test]
    fn a_file_goes_only_where_somebody_allowed_it() {
        let mut vm = Vm {
            name: "desk".into(),
            namespace: "vms".into(),
            ..Vm::default()
        };
        assert_eq!(guest_file_path(&vm, "a"), None);
        vm.display_files = true;
        let path = guest_file_path(&vm, "a&b.txt").unwrap();
        assert_eq!(path, "/api/files/vms/desk?name=a%26b.txt");
        vm.context = "c".into();
        let path = guest_file_path(&vm, "a").unwrap();
        assert_eq!(path, "/api/files/vms/desk?context=c&name=a");
        vm.peer = "east".into();
        assert_eq!(guest_file_path(&vm, "a"), None);
    }

    #[test]
    fn a_websocket_uses_the_same_security() {
        assert_eq!(Client::new("https://h".into(), None).ws_url("/x"), "wss://h/x");
        assert_eq!(Client::new("http://h:1".into(), None).ws_url("/x"), "ws://h:1/x");
    }

    #[test]
    fn the_servers_own_words_win() {
        assert_eq!(error_from(502, r#"{"error":"no such VM"}"#).message, "no such VM");
        assert!(error_from(500, "<html>").message.contains("500"));
    }
}
