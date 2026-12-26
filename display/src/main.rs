//! Shows the screen of a QEMU virtual machine over RDP.
//!
//! It runs in a container beside the VM. QEMU gives it the picture, sound and
//! clipboard over D-Bus, and it speaks RDP on a Unix socket. Nothing listens
//! on the network: `corral-display connect` joins that socket to its own
//! standard input and output, and Corral starts it with `kubectl exec`. So the
//! rights of the cluster decide who sees the screen.
//!
//! The D-Bus and RDP parts come from qemu-rdp. See `NOTICE`.

mod agent;
mod clipboard;
mod display;
mod domain;
#[cfg(test)]
mod fake;
mod graphics;
mod idle;
mod input;
mod peer;
mod screen;
mod serve;
mod sound;
mod utils;

use anyhow::{Context, Result, bail};
use std::path::PathBuf;

const HELP: &str = "corral-display: the screen of a QEMU virtual machine over RDP

  corral-display serve --bus ADDRESS --socket FILE   serve the VM on that D-Bus
                       [--keys DIR]                  where QEMU keeps its D-Bus cookies
                       [--agent FILE]                the port of the guest agent
                       [--files FILE]                where Corral can send files to the guest
                       [--idle FILE]                 where Corral can ask when somebody last used the VM
                       [--allow clipboard,files,folder,printer,monitor]  what the viewer may do; nothing without it
  corral-display connect --socket FILE               join the socket to stdin and stdout
                       [--exclusive]               say so first, or refuse a second one
  corral-display on-define-domain --domain XML       print the VM with a D-Bus display
";

/// The value after `name`, also when it is written `name=value`.
fn option(args: &[String], name: &str) -> Option<String> {
    args.iter()
        .enumerate()
        .find_map(|(i, a)| match a.strip_prefix(name) {
            Some("") => args.get(i + 1).cloned(),
            Some(rest) => rest.strip_prefix('=').map(str::to_string),
            None => None,
        })
}

fn main() -> Result<()> {
    let args: Vec<String> = std::env::args().collect();
    // KubeVirt's sidecar-shim starts hooks by their name, with no command.
    let hook = args.first().is_some_and(|a| a.ends_with("onDefineDomain"));
    let command = if hook {
        "on-define-domain"
    } else {
        args.get(1).map(String::as_str).unwrap_or_default()
    };
    let need = |name: &str| option(&args, name).with_context(|| format!("{name} is missing"));
    match command {
        "on-define-domain" => {
            print!(
                "{}",
                domain::with_dbus_display(
                    &need("--domain")?,
                    &need("--vmi")?,
                    domain::BUS,
                    domain::KEYS
                )?
            );
            Ok(())
        }
        "serve" => runtime()?.block_on(serve::run(
            &need("--bus")?,
            serve::Files {
                socket: PathBuf::from(need("--socket")?),
                keys: option(&args, "--keys").map(PathBuf::from),
                port: option(&args, "--agent").map(PathBuf::from),
                files: option(&args, "--files").map(PathBuf::from),
                idle: option(&args, "--idle").map(PathBuf::from),
            },
            serve::Allow::from(&option(&args, "--allow").unwrap_or_default())?,
        )),
        "connect" => runtime()?.block_on(serve::connect(
            PathBuf::from(need("--socket")?),
            args.iter().any(|a| a == "--exclusive"),
        )),
        "" | "help" | "--help" | "-h" => {
            print!("{HELP}");
            Ok(())
        }
        other => bail!("unknown command {other}\n\n{HELP}"),
    }
}

fn runtime() -> Result<tokio::runtime::Runtime> {
    tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_env("CORRAL_DISPLAY_LOG")
                .unwrap_or_else(|_| "warn".into()),
        )
        .init();
    Ok(tokio::runtime::Runtime::new()?)
}

#[cfg(test)]
mod tests {
    use super::option;

    #[test]
    fn options_come_with_a_space_or_an_equals_sign() {
        let args: Vec<String> = ["x", "--vmi", "{}", "--domain=<domain/>"]
            .map(String::from)
            .into();
        assert_eq!(option(&args, "--vmi").as_deref(), Some("{}"));
        assert_eq!(option(&args, "--domain").as_deref(), Some("<domain/>"));
        assert_eq!(option(&args, "--bus"), None);
    }
}
