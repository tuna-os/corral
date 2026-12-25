package bootc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHomeDiskProvisionScript_IsValidShell(t *testing.T) {
	for name, script := range map[string]string{"provision": HomeDiskProvisionScript(), "guest": homeDiskScript} {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
	for _, want := range []string{"virtio-corral-home", "Before=systemd-user-sessions.service", "systemd-user-sessions.service.requires/corral-home.service"} {
		if !strings.Contains(HomeDiskProvisionScript(), want) {
			t.Errorf("the script has no %q", want)
		}
	}
}

// homeDisk is a real block device, so the guest script runs as in a guest.
type homeDisk struct {
	t                *testing.T
	script, dev, dir string
}

func newHomeDisk(t *testing.T) *homeDisk {
	t.Helper()
	if os.Getuid() != 0 {
		t.Skip("needs root for a loop device")
	}
	for _, tool := range []string{"losetup", "mkfs.ext4", "blkid", "mount"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	dir := t.TempDir()
	h := &homeDisk{t: t, script: filepath.Join(dir, "home-disk.sh"), dir: filepath.Join(dir, "home")}
	img := filepath.Join(dir, "disk.img")
	h.write(h.script, homeDiskScript)
	h.write(img, "")
	if err := os.Truncate(img, 64<<20); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("losetup", "--find", "--show", img).Output()
	if err != nil {
		t.Skipf("no loop device: %v", err)
	}
	h.dev = strings.TrimSpace(string(out))
	t.Cleanup(func() {
		_ = exec.Command("umount", h.dir).Run()
		if out, err := exec.Command("losetup", "-d", h.dev).CombinedOutput(); err != nil {
			t.Errorf("losetup -d: %v: %s", err, out)
		}
	})
	if out, err := exec.Command("mkfs.ext4", "-n", h.dev).CombinedOutput(); err != nil {
		t.Skipf("loop devices do not work here: %s", out)
	}
	return h
}

func (h *homeDisk) write(path, text string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *homeDisk) read(name string) string {
	data, err := os.ReadFile(filepath.Join(h.dir, name))
	if err != nil {
		return ""
	}
	return string(data)
}

// boot runs the guest script as a start of the desktop does.
func (h *homeDisk) boot(disk string) (string, error) {
	out, err := exec.Command("sh", h.script, disk, h.dir).CombinedOutput()
	return string(out), err
}

// next is another desktop: its own home folder, without the disk.
func (h *homeDisk) next() {
	h.t.Helper()
	if out, err := exec.Command("umount", h.dir).CombinedOutput(); err != nil {
		h.t.Fatalf("umount: %v: %s", err, out)
	}
	if err := os.RemoveAll(h.dir); err != nil {
		h.t.Fatal(err)
	}
	h.write(filepath.Join(h.dir, "user/.bashrc"), "from the image")
}

func TestHomeDiskScript_FilesFollowTheDisk(t *testing.T) {
	h := newHomeDisk(t)
	h.write(filepath.Join(h.dir, "user/.bashrc"), "from the image")
	if out, err := h.boot(h.dev); err != nil {
		t.Fatalf("first start: %v: %s", err, out)
	}
	if h.read("user/.bashrc") != "from the image" {
		t.Error("the home of the image did not go to the new disk")
	}
	h.write(filepath.Join(h.dir, "user/letter"), "hello")
	h.write(filepath.Join(h.dir, "user/.bashrc"), "changed")

	h.next()
	if out, err := h.boot(h.dev); err != nil {
		t.Fatalf("second start: %v: %s", err, out)
	}
	if h.read("user/letter") != "hello" || h.read("user/.bashrc") != "changed" {
		t.Errorf("the files are not as the person left them: %q, %q", h.read("user/letter"), h.read("user/.bashrc"))
	}
}

func TestHomeDiskScript_StartsWithoutADisk(t *testing.T) {
	h := newHomeDisk(t)
	if out, err := h.boot("/dev/disk/by-id/virtio-not-here"); err != nil {
		t.Fatalf("a free desktop does not start: %v: %s", err, out)
	}
}

func TestHomeDiskScript_KeepsADiskItDoesNotKnow(t *testing.T) {
	h := newHomeDisk(t)
	const secret = "not a file system, but somebody's data"
	if err := os.WriteFile(h.dev, []byte(strings.Repeat("\x00", 5<<20)+secret), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := h.boot(h.dev)
	if err == nil || !strings.Contains(out, "stays as it is") {
		t.Fatalf("start = %v: %s", err, out)
	}
	data, err := os.ReadFile(h.dev)
	if err != nil || !strings.Contains(string(data), secret) {
		t.Fatalf("the data is gone: %v", err)
	}
}
