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
