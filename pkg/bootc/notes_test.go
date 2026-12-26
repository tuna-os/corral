package bootc

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSessionDiskProvisionScript_GivesTheGuestASharedFolder(t *testing.T) {
	if !strings.Contains(SessionDiskProvisionScript(), sharedFolderSetup) {
		t.Fatal("a desktop is built without it")
	}
	check := exec.Command("sh", "-n")
	check.Stdin = strings.NewReader(sharedFolderSetup)
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name, tc := range map[string]struct {
		has     []string
		install bool
		note    bool
	}{
		"spice-webdavd": {has: []string{"spice-webdavd", "python3"}},
		"python3":       {has: []string{"python3"}, install: true},
		"neither":       {note: true},
	} {
		t.Run(name, func(t *testing.T) {
			bin, etc := t.TempDir(), t.TempDir()
			for _, tool := range []string{"mkdir", "cat"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skip(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			for _, tool := range tc.has {
				if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("/bin/sh", "-c", "set -eu\n"+strings.ReplaceAll(sharedFolderSetup, "/etc/", etc+"/"))
			cmd.Env = []string{"PATH=" + bin}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got := strings.HasPrefix(string(out), buildNote) && strings.Contains(string(out), "shared folder"); got != tc.note || !tc.note && len(out) > 0 {
				t.Errorf("said %q", out)
			}
			read := func(name string) string {
				data, err := os.ReadFile(filepath.Join(etc, name))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return string(data)
			}
			script := read("corral/shared-folder.py")
			unit := read("systemd/system/corral-shared-folder.service")
			rule := read("udev/rules.d/90-corral-shared-folder.rules")
			if !tc.install {
				if script+unit+rule != "" {
					t.Error("it installed the program")
				}
				return
			}
			if script != sharedFolderScript {
				t.Error("the image has another program")
			}
			if !strings.Contains(unit, "/shared-folder.py") {
				t.Errorf("unit:\n%s", unit)
			}
			for _, want := range []string{`ATTR{name}=="org.spice-space.webdav.0"`, `ENV{SYSTEMD_WANTS}="corral-shared-folder.service"`} {
				if !strings.Contains(rule, want) {
					t.Errorf("the rule has no %s:\n%s", want, rule)
				}
			}
		})
	}
}

func TestSessionDiskProvisionScript_AddsASharedPrinter(t *testing.T) {
	if !strings.Contains(SessionDiskProvisionScript(), printerSetup) {
		t.Fatal("a desktop is built without it")
	}
	check := exec.Command("sh", "-n")
	check.Stdin = strings.NewReader(printerSetup)
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name, tc := range map[string]struct {
		has     []string
		install bool
	}{
		"spice-webdavd": {has: []string{"spice-webdavd", "python3", "lpadmin", "lpstat"}, install: true},
		"Corral's own":  {has: []string{"python3", "lpadmin", "lpstat"}, install: true},
		"no python3":    {has: []string{"spice-webdavd", "lpadmin", "lpstat"}},
		"no lpadmin":    {has: []string{"python3", "lpstat"}},
		"no lpstat":     {has: []string{"python3", "lpadmin"}},
	} {
		t.Run(name, func(t *testing.T) {
			out, read := provision(t, printerSetup, tc.has)
			note := strings.HasPrefix(out, buildNote) && strings.Contains(out, "printer")
			if tc.install && out != "" || !tc.install && !note {
				t.Errorf("said %q", out)
			}
			script := read("corral/printer.py")
			unit := read("systemd/system/corral-printer.service")
			localUnit := read("systemd/system/corral-printer-local.service")
			enabledLocalUnit := read("systemd/system/multi-user.target.wants/corral-printer-local.service")
			rule := read("udev/rules.d/91-corral-printer.rules")
			if !tc.install {
				if script+unit+localUnit+enabledLocalUnit+rule != "" {
					t.Error("it installed the program")
				}
				return
			}
			if script != printerScript {
				t.Error("the image has another program")
			}
			if localUnit+enabledLocalUnit != "" {
				t.Error("KubeVirt setup installed the local-VM printer service")
			}
			if !strings.Contains(unit, "/printer.py") {
				t.Errorf("unit:\n%s", unit)
			}
			// It comes after the rule of the shared folder, and adds to it.
			for _, want := range []string{`ATTR{name}=="org.spice-space.webdav.0"`, `ENV{SYSTEMD_WANTS}+="corral-printer.service"`} {
				if !strings.Contains(rule, want) {
					t.Errorf("the rule has no %s:\n%s", want, rule)
				}
			}
		})
	}
}

func TestLocalPrinterProvisionScript_InstallsOnlyLocalService(t *testing.T) {
	setup := LocalPrinterProvisionScript()
	check := exec.Command("sh", "-n")
	check.Stdin = strings.NewReader(setup)
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	out, read := provision(t, setup, []string{"python3", "lpadmin", "lpstat"})
	if out != "" {
		t.Errorf("said %q", out)
	}
	script := read("corral/printer.py")
	localUnit := read("systemd/system/corral-printer-local.service")
	enabled := read("systemd/system/multi-user.target.wants/corral-printer-local.service")
	if script != printerScript || read("systemd/system/corral-printer.service") != "" ||
		read("udev/rules.d/91-corral-printer.rules") != "" {
		t.Error("local setup installed the wrong printer files")
	}
	for _, want := range []string{
		"/printer.py --local",
		"After=network-online.target cups.socket cups.service",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(localUnit, want) {
			t.Errorf("local unit has no %q:\n%s", want, localUnit)
		}
	}
	for _, want := range []string{"LOCAL_ADDRESS = \"10.0.2.100:631\"", "LOCAL_URI = \"ipp://10.0.2.100:631/ipp/print\""} {
		if !strings.Contains(script, want) {
			t.Errorf("printer script has no %q", want)
		}
	}
	if enabled != localUnit {
		t.Errorf("local printer service is not enabled at boot")
	}
}

// provision runs a part of the provisioning in an image with these tools, and
// returns what it said and the files that it wrote below /etc.
func provision(t *testing.T, setup string, has []string) (string, func(name string) string) {
	t.Helper()
	bin, etc := t.TempDir(), t.TempDir()
	for _, tool := range []string{"mkdir", "cat", "ln"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skip(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range has {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("/bin/sh", "-c", "set -eu\n"+strings.NewReplacer("/etc/", etc+"/", ":/usr/sbin", "").Replace(setup))
	cmd.Env = []string{"PATH=" + bin}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out), func(name string) string {
		data, err := os.ReadFile(filepath.Join(etc, name))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(data)
	}
}

// A build that succeeds shows nothing of what the provisioning printed, except
// its notes.
func TestReportNotes(t *testing.T) {
	var got []string
	reportNotes([]byte("+ echo 'CORRAL_BUILD_NOTE traced'\nnoise\r\nCORRAL_BUILD_NOTE something is missing\r\n"),
		func(m string) { got = append(got, m) })
	if want := []string{"something is missing"}; !slices.Equal(got, want) {
		t.Errorf("notes = %q, want %q", got, want)
	}
}
