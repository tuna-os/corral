package sunshine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/tuna-os/corral/pkg/tlspin"
)

// adminUser is the account that Setup creates in Sunshine.
const adminUser = "corral"

// configDir is Sunshine's configuration folder, in a guest script.
const configDir = `conf="${XDG_CONFIG_HOME:-$HOME/.config}/sunshine"
`

// probeScript reports the facts about a guest. It changes nothing.
const probeScript = configDir + `. /etc/os-release
echo "id=${ID:-}"
[ -e /run/ostree-booted ] && echo ostree=1
[ "$(id -u)" = 0 ] && echo root=1
command -v dnf >/dev/null 2>&1 && echo dnf=1
rpm -q Sunshine >/dev/null 2>&1 && echo installed=1
sudo -n true >/dev/null 2>&1 && echo sudo=1
for f in /sys/class/drm/card*/device/vendor; do
	case "$(cat "$f" 2>/dev/null)" in 0x10de|0x1002|0x8086) echo gpu=1 ;; esac
done
grep -Eqs '^[[:space:]]*(cert|file_state|credentials_file)[[:space:]]*=' "$conf/sunshine.conf" && echo custom=1
grep -qs '"username"' "$conf/sunshine_state.json" && echo account=1
true`

// installScript installs LizardByte's signed package
// (https://docs.lizardbyte.dev/projects/sunshine, "Install (Copr)").
const installScript = `set -e
sudo -n dnf -y copr enable lizardbyte/stable
sudo -n dnf -y install Sunshine`

// accountScript reads the password from stdin. Sunshine takes it only as an
// argument (docs/sunshine.md), and exits 0 even if it could not save it. It
// makes a new salt each time it saves an account, so an unchanged salt means
// that it did not: the name alone may be from an earlier account.
const accountScript = "set -e\n" + configDir + `salt() { sed -n 's/.*"salt": *"\([^"]*\)".*/\1/p' "$conf/sunshine_state.json" 2>/dev/null || true; }
IFS= read -r password
old=$(salt)
sunshine --creds ` + adminUser + ` "$password" >/dev/null 2>&1
new=$(salt)
[ -n "$new" ] && [ "$new" != "$old" ] && grep -q '"username": *"` + adminUser + `"' "$conf/sunshine_state.json" || {
	echo "Sunshine did not save the account" >&2
	exit 1
}`

// serviceScript starts Sunshine's user service and prints the fingerprint of
// its certificate, which Sunshine makes when it first starts. Older packages
// name the unit sunshine.service.
func serviceScript(action string) string {
	return "set -e\n" + configDir + `export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
unit=app-dev.lizardbyte.app.Sunshine.service
systemctl --user cat "$unit" >/dev/null 2>&1 || unit=sunshine.service
systemctl --user enable "$unit"
systemctl --user ` + action + ` "$unit"
cert="$conf/credentials/cacert.pem"
i=0
while [ ! -s "$cert" ]; do
	i=$((i+1))
	[ "$i" -le 60 ] || { echo "Sunshine made no certificate: log in to the desktop of the guest and run setup again" >&2; exit 1; }
	sleep 1
done
# systemctl succeeds for a program that stops right after it starts.
sleep 5
systemctl --user is-active --quiet "$unit" || { echo "Sunshine does not stay running: see journalctl --user -u $unit in the guest" >&2; exit 1; }
` + fingerprintScript
}

// fingerprintScript prints the SHA-256 of the certificate at $cert.
const fingerprintScript = `sum=$(sed -n '/BEGIN CERTIFICATE/,/END CERTIFICATE/{/-----/!p;}' "$cert" | base64 -d | sha256sum)
echo "fingerprint=${sum%% *}"`

var (
	startScript   = serviceScript("start")
	restartScript = serviceScript("restart")
)

// Guest runs a shell script in the guest and returns what it printed.
type Guest interface {
	Run(ctx context.Context, script, stdin string) ([]byte, error)
}

// Setup installs and configures Sunshine in one guest.
type Setup struct {
	Guest Guest
	Path  string // where the settings of this VM are saved
	Reset bool   // replace an admin account that exists
	Log   io.Writer
}

// Run is safe to repeat: it installs only what is missing and replaces an
// account only with Reset.
func (s Setup) Run(ctx context.Context) error {
	out, err := s.Guest.Run(ctx, probeScript, "")
	if err != nil {
		return fmt.Errorf("looking at the guest: %w", err)
	}
	facts := strings.Fields(string(out))
	has := func(fact string) bool { return slices.Contains(facts, fact) }
	unsupported := ""
	switch {
	case !has("id=fedora"):
		unsupported = "a guest that is not Fedora"
	case has("ostree=1"):
		unsupported = "an image-based (ostree or bootc) guest"
	case has("root=1"):
		unsupported = "signing in as root (give the desktop's user with --user)"
	case !has("installed=1") && !has("dnf=1"):
		unsupported = "a guest without dnf"
	case !has("installed=1") && !has("sudo=1"):
		unsupported = "a user that needs a password for sudo"
	case has("custom=1"):
		unsupported = "a sunshine.conf that sets cert, file_state or credentials_file"
	}
	if unsupported != "" {
		return fmt.Errorf("not supported yet: %s; nothing was changed", unsupported)
	}
	saved, err := Load(s.Path)
	if err != nil {
		return fmt.Errorf("reading %s: %w", s.Path, err)
	}
	if saved.Unconfirmed && has("account=1") && !s.Reset {
		return errors.New("an earlier run did not confirm that Sunshine saved the new account; " +
			"run setup again with --reset-account")
	}
	if !has("gpu=1") {
		if _, err := fmt.Fprintln(s.Log, "Warning: the guest shows no GPU; a game stream will be slow or fail."); err != nil {
			return err
		}
	}
	if !has("installed=1") {
		if _, err := s.Guest.Run(ctx, installScript, ""); err != nil {
			return fmt.Errorf("installing Sunshine: %w", err)
		}
	}
	create := s.Reset || !has("account=1")
	if create {
		password := rand.Text()
		// Recorded first: if the script fails, or the connection drops, the
		// guest may or may not have the new account.
		saved.Unconfirmed = true
		if err := saved.save(s.Path); err != nil {
			return fmt.Errorf("saving the settings: %w", err)
		}
		if _, err := s.Guest.Run(ctx, accountScript, password+"\n"); err != nil {
			return fmt.Errorf("creating Sunshine's admin account: %w", err)
		}
		// The running Sunshine has the old account until it restarts.
		saved.User, saved.Password, saved.Unconfirmed, saved.Restart = adminUser, password, false, true
		// Saved now, so that a failure below does not lose the password.
		if err := saved.save(s.Path); err != nil {
			return fmt.Errorf("saving the account (run setup again with --reset-account): %w", err)
		}
	}
	service := startScript
	if saved.Restart {
		service = restartScript
	}
	out, err = s.Guest.Run(ctx, service, "")
	if err != nil {
		return fmt.Errorf("starting Sunshine: %w", err)
	}
	_, value, _ := strings.Cut(string(out), "fingerprint=")
	value = strings.TrimSpace(value)
	if _, err := tlspin.Parse(value); err != nil {
		return errors.New("the guest gave no certificate fingerprint")
	}
	saved.Fingerprint, saved.Restart = value, false
	if err := saved.save(s.Path); err != nil {
		return err
	}
	if !create && saved.Password == "" {
		_, err = fmt.Fprintln(s.Log, "Sunshine already has an admin account, which was left alone. Set CORRAL_SUNSHINE_USER and\n"+
			"CORRAL_SUNSHINE_PASSWORD to it before you stream, or run setup with --reset-account to replace it.")
	}
	return err
}
