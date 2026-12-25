package sunshine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGuest answers the scripts of Setup and records them.
type fakeGuest struct {
	probe          string
	fail           string // the script that fails
	scripts, stdin []string
}

func (g *fakeGuest) Run(_ context.Context, script, stdin string) ([]byte, error) {
	g.scripts, g.stdin = append(g.scripts, script), append(g.stdin, stdin)
	if script == g.fail {
		return nil, errors.New("connection lost")
	}
	switch script {
	case probeScript:
		return []byte(g.probe), nil
	case startScript, restartScript:
		return []byte("fingerprint=" + strings.Repeat("ab", 32) + "\n"), nil
	}
	return nil, nil
}

func (g *fakeGuest) ran(script string) int {
	n := 0
	for _, s := range g.scripts {
		if s == script {
			n++
		}
	}
	return n
}

const freshFedora = "id=fedora\ndnf=1\nsudo=1\ngpu=1\n"

func setup(t *testing.T, g *fakeGuest, path string, reset bool) (string, error) {
	t.Helper()
	var log bytes.Buffer
	err := Setup{Guest: g, Path: path, Reset: reset, Log: &log}.Run(context.Background())
	return log.String(), err
}

func TestSetupInstallsAndSavesPrivately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sunshine", "vm.json")
	g := &fakeGuest{probe: freshFedora}
	log, err := setup(t, g, path, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{installScript, accountScript, restartScript} {
		if g.ran(script) != 1 {
			t.Errorf("did not run once:\n%s", script)
		}
	}
	saved, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.User != "corral" || len(saved.Password) < 20 || saved.Fingerprint != strings.Repeat("ab", 32) {
		t.Fatalf("saved user %q, fingerprint %q", saved.User, saved.Fingerprint)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("saved file: %v, %v", info.Mode(), err)
	}
	if strings.Contains(log+strings.Join(g.scripts, "\n"), saved.Password) {
		t.Error("the password is in a command or in the log")
	}
	if !strings.Contains(strings.Join(g.stdin, ""), saved.Password+"\n") {
		t.Error("the password did not go to the guest on stdin")
	}
	if strings.Contains(log, "GPU") {
		t.Errorf("warned about the GPU:\n%s", log)
	}

	// A second run installs nothing, and keeps the account and the password.
	again := &fakeGuest{probe: freshFedora + "installed=1\naccount=1\n"}
	if _, err := setup(t, again, path, false); err != nil {
		t.Fatal(err)
	}
	if again.ran(installScript)+again.ran(accountScript)+again.ran(restartScript) != 0 || again.ran(startScript) != 1 {
		t.Errorf("second run ran:\n%s", strings.Join(again.scripts, "\n"))
	}
	if second, err := Load(path); err != nil || second != saved {
		t.Errorf("second run changed the saved settings: %v", err)
	}
}

func TestSetupRefusesUnsupportedGuestsBeforeAnyChange(t *testing.T) {
	for name, probe := range map[string]string{
		"ubuntu":       "id=ubuntu\nsudo=1\n",
		"image-based":  freshFedora + "ostree=1\n",
		"no dnf":       "id=fedora\nsudo=1\n",
		"root":         freshFedora + "root=1\n",
		"no sudo":      "id=fedora\ndnf=1\n",
		"custom paths": freshFedora + "custom=1\n",
	} {
		g := &fakeGuest{probe: probe}
		path := filepath.Join(t.TempDir(), "vm.json")
		_, err := setup(t, g, path, false)
		if err == nil || !strings.Contains(err.Error(), "not supported yet") {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(g.scripts) != 1 {
			t.Errorf("%s: ran more than the probe", name)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s: saved a file", name)
		}
	}
}

func TestSetupLeavesAnExistingAccountAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vm.json")
	g := &fakeGuest{probe: "id=fedora\ndnf=1\ninstalled=1\naccount=1\n"}
	log, err := setup(t, g, path, false)
	if err != nil {
		t.Fatal(err)
	}
	if g.ran(accountScript) != 0 {
		t.Error("overwrote the account")
	}
	for _, want := range []string{"CORRAL_SUNSHINE_USER", "CORRAL_SUNSHINE_PASSWORD", "--reset-account", "no GPU"} {
		if !strings.Contains(log, want) {
			t.Errorf("log does not name %q:\n%s", want, log)
		}
	}
	saved, err := Load(path)
	if err != nil || saved.User != "" || saved.Password != "" || saved.Fingerprint == "" {
		t.Errorf("saved %q, %v", saved.User, err)
	}

	reset := &fakeGuest{probe: g.probe}
	if _, err := setup(t, reset, path, true); err != nil {
		t.Fatal(err)
	}
	if reset.ran(accountScript) != 1 || reset.ran(restartScript) != 1 {
		t.Error("--reset-account did not replace the account")
	}
}

// A run that fails after it replaced the account leaves a Sunshine that still
// runs with the old one, so the next run restarts it.
func TestSetupRestartsOnTheNextRunAfterAFailedRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vm.json")
	existing := freshFedora + "installed=1\naccount=1\n"
	if _, err := setup(t, &fakeGuest{probe: existing, fail: restartScript}, path, true); err == nil {
		t.Fatal("no error from a failed restart")
	}
	again := &fakeGuest{probe: existing}
	if _, err := setup(t, again, path, false); err != nil {
		t.Fatal(err)
	}
	if again.ran(restartScript) != 1 || again.ran(accountScript) != 0 {
		t.Errorf("second run ran:\n%s", strings.Join(again.scripts, "\n"))
	}
	third := &fakeGuest{probe: existing}
	if _, err := setup(t, third, path, false); err != nil {
		t.Fatal(err)
	}
	if third.ran(startScript) != 1 || third.ran(restartScript) != 0 {
		t.Error("restarted again after a restart that worked")
	}
}

// When the account script fails, the guest may or may not have the new account:
// a later run must not call that a success.
func TestSetupDoesNotTrustAnUnconfirmedAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vm.json")
	if _, err := setup(t, &fakeGuest{probe: freshFedora}, path, false); err != nil {
		t.Fatal(err)
	}
	old, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	existing := freshFedora + "installed=1\naccount=1\n"
	if _, err := setup(t, &fakeGuest{probe: existing, fail: accountScript}, path, true); err == nil {
		t.Fatal("no error from a failed account script")
	}
	if saved, err := Load(path); err != nil || saved.Password != old.Password {
		t.Errorf("lost the password that worked: %v", err)
	}
	again := &fakeGuest{probe: existing}
	if _, err := setup(t, again, path, false); err == nil || !strings.Contains(err.Error(), "--reset-account") {
		t.Errorf("err = %v", err)
	}
	if len(again.scripts) != 1 {
		t.Error("ran more than the probe")
	}
	if _, err := setup(t, &fakeGuest{probe: existing}, path, true); err != nil {
		t.Fatal(err)
	}
	if _, err := setup(t, &fakeGuest{probe: existing}, path, false); err != nil {
		t.Errorf("after --reset-account: %v", err)
	}

	// With no account in the guest, the next run can just create one.
	fresh := filepath.Join(t.TempDir(), "vm.json")
	if _, err := setup(t, &fakeGuest{probe: freshFedora, fail: accountScript}, fresh, false); err == nil {
		t.Fatal("no error from a failed account script")
	}
	if _, err := setup(t, &fakeGuest{probe: freshFedora}, fresh, false); err != nil {
		t.Error(err)
	}
}

// The account and start scripts run here in a real shell, with a fake
// sunshine and systemctl.
func TestGuestScripts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the guest is Linux")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, "sunshine")
	der := []byte("a certificate")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{bin, filepath.Join(conf, "credentials")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("sunshine/credentials/cacert.pem", string(cert))
	// The unit is dead while the file "dead" exists.
	write("bin/systemctl", "#!/bin/sh\n[ \"$2\" != is-active ] || [ ! -e \"$HOME/dead\" ]\n")
	write("bin/sleep", "#!/bin/sh\nexit 0\n")
	// Like Sunshine, it exits 0 whether or not it saved the account.
	// A new salt each time it saves, as Sunshine makes one.
	write("bin/sunshine", "#!/bin/sh\n[ \"$3\" != wrong ] && printf '{\\n    \"username\": \"%s\",\\n    \"salt\": \"%s\"\\n}\\n' \"$2\" \"$$\" >\"$XDG_CONFIG_HOME/sunshine/sunshine_state.json\"\nexit 0\n")
	run := func(script, stdin string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + dir}
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(accountScript, "wrong\n"); err == nil {
		t.Errorf("an account that was not saved is not an error: %s", out)
	}
	// The second time, an account of the same name is replaced.
	for range 2 {
		if out, err := run(accountScript, "se cret\n"); err != nil {
			t.Fatalf("account: %v: %s", err, out)
		}
	}
	if out, err := run(accountScript, "wrong\n"); err == nil {
		t.Errorf("keeping the old account is not an error: %s", out)
	}
	sum := sha256.Sum256(der)
	for _, script := range []string{startScript, restartScript} {
		out, err := run(script, "")
		if err != nil || !strings.Contains(out, "fingerprint="+hex.EncodeToString(sum[:])) {
			t.Errorf("start: %v: %q", err, out)
		}
	}
	write("dead", "")
	for _, script := range []string{startScript, restartScript} {
		if out, err := run(script, ""); err == nil {
			t.Errorf("a Sunshine that does not run is not an error: %s", out)
		}
	}
	out, err := run(probeScript, "")
	if err != nil || !strings.Contains(out, "account=1\n") {
		t.Errorf("probe: %v: %s", err, out)
	}
}
