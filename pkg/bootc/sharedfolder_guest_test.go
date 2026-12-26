package bootc

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/davshare"
)

// A real AlmaLinux 10 guest of plain QEMU, which has no spice-webdavd, gets
// what a built desktop gets (sharedFolderSetup) and opens a folder with it.
// cloud-init installs it, then the guest restarts, so that udev starts the
// service. It is skipped unless the environment names the image, as
// .github/workflows/alma-folder.yml does:
//
//	CORRAL_ALMAFOLDER_IMAGE   AlmaLinux 10 GenericCloud, qcow2; it stays as it is
//	CORRAL_ALMAFOLDER_CONSOLE where to keep what the guest says (not required)
//	CORRAL_ALMAFOLDER_ACCEL   kvm (without it) or tcg, which is slow
//
// It needs qemu-system-x86_64, qemu-img and xorrisofs.
// testdata/sharedfolder-guest.sh is what the guest does.
func TestSharedFolderInAlmaLinux(t *testing.T) {
	image := os.Getenv("CORRAL_ALMAFOLDER_IMAGE")
	if image == "" {
		t.Skip("set CORRAL_ALMAFOLDER_IMAGE to run an AlmaLinux guest that opens a folder")
	}
	image, err := filepath.Abs(image)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(shared, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	random := make([]byte, 5<<20)
	source := rand.NewChaCha8([32]byte{1})
	_, _ = source.Read(random)
	sum := sha256.Sum256(random)
	put("note.txt", []byte("report one"))
	put("big.bin", random)
	put("big.sha256", []byte(hex.EncodeToString(sum[:])))

	disk, seed := almaMedia(ctx, t, dir, image)
	console := os.Getenv("CORRAL_ALMAFOLDER_CONSOLE")
	if console == "" {
		console = filepath.Join(dir, "console.txt")
	}
	sock := filepath.Join(dir, "webdav")
	guest := bootAlma(ctx, t, console, sock, disk, seed)

	closeShare := shareWithGuest(ctx, t, shared, sock, false)
	guest.waits(t, "AT write", 20*time.Minute)
	closeShare()
	if _, err := os.Stat(filepath.Join(shared, "guest.txt")); !os.IsNotExist(err) {
		t.Errorf("the guest wrote in a read-only folder: %v", err)
	}
	put("note2.txt", []byte("report two"))
	closeShare = shareWithGuest(ctx, t, shared, sock, true)
	guest.waits(t, "AT close", 5*time.Minute)
	if got, err := os.ReadFile(filepath.Join(shared, "written.txt")); string(got) != "from the guest" {
		t.Errorf("written.txt on the computer has %q: %v", got, err)
	}
	closeShare()
	guest.waits(t, "DONE", 5*time.Minute)

	text := guest.said(t)
	for _, check := range []string{"no-spice-webdavd", "enforcing", "service", "list", "read", "read-big",
		"read-only-put", "read-again", "write", "gone", "selinux"} {
		if !strings.Contains(text, "CORRAL-ALMA PASS "+check+"\n") {
			t.Errorf("the guest did not pass %q", check)
		}
	}
	if strings.Contains(text, "CORRAL-ALMA FAIL ") {
		t.Error("the guest says that something failed")
	}
}

// almaMedia makes a disk on top of the image, and the CD from which cloud-init
// installs Corral's program and the guest's part of the test.
func almaMedia(ctx context.Context, t *testing.T, dir, image string) (disk, seed string) {
	t.Helper()
	script, err := os.ReadFile("testdata/sharedfolder-guest.sh")
	if err != nil {
		t.Fatal(err)
	}
	unit := `[Service]
ExecStart=/bin/sh /etc/corral-test.sh
[Install]
WantedBy=multi-user.target
`
	file := func(path, content string) map[string]string {
		return map[string]string{"path": path, "encoding": "b64",
			"content": base64.StdEncoding.EncodeToString([]byte(content))}
	}
	config, err := json.Marshal(map[string]any{ // JSON is YAML too.
		"write_files": []any{
			file("/root/corral-setup.sh", "set -eu\n"+sharedFolderSetup),
			file("/etc/corral-test.sh", string(script)),
			file("/etc/systemd/system/corral-test.service", unit),
		},
		"runcmd": []string{
			"sh /root/corral-setup.sh >/dev/ttyS0 2>&1",
			"systemctl enable corral-test.service",
			// A login prompt would write between the lines of the test.
			"systemctl mask serial-getty@ttyS0.service",
		},
		"power_state": map[string]any{"mode": "reboot"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cd := filepath.Join(dir, "cd")
	if err := os.Mkdir(cd, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"user-data": "#cloud-config\n" + string(config),
		"meta-data": "instance-id: corral-shared-folder\n",
	} {
		if err := os.WriteFile(filepath.Join(cd, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	disk, seed = filepath.Join(dir, "disk.qcow2"), filepath.Join(dir, "seed.iso")
	run("xorrisofs", "-quiet", "-J", "-r", "-V", "cidata", "-o", seed, cd)
	run("qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", image, disk)
	return disk, seed
}

// almaGuest is a QEMU that runs.
type almaGuest struct {
	console string
	ended   chan struct{}
	err     error // Of QEMU, once it ended.
}

// bootAlma starts QEMU with the disk, the CD, and the port of the folder at sock.
func bootAlma(ctx context.Context, t *testing.T, console, sock, disk, seed string) *almaGuest {
	t.Helper()
	accel, cpu := "kvm", "host"
	if os.Getenv("CORRAL_ALMAFOLDER_ACCEL") == "tcg" {
		accel, cpu = "tcg", "max" // AlmaLinux 10 needs x86-64-v3.
	}
	qemu := exec.CommandContext(ctx, "qemu-system-x86_64",
		"-machine", "q35", "-accel", accel, "-cpu", cpu, "-m", "2G", "-smp", "2",
		"-display", "none", "-monitor", "none", "-nic", "none", "-serial", "file:"+console,
		"-drive", "if=virtio,format=qcow2,file="+disk,
		"-drive", "if=virtio,format=raw,readonly=on,file="+seed,
		"-device", "virtio-serial-pci",
		"-chardev", "socket,id=webdav,server=on,wait=off,path="+sock,
		"-device", "virtserialport,chardev=webdav,name="+davshare.Port)
	qemu.Stdout, qemu.Stderr = os.Stderr, os.Stderr
	if err := qemu.Start(); err != nil {
		t.Fatal(err)
	}
	guest := &almaGuest{console: console, ended: make(chan struct{})}
	go func() { guest.err = qemu.Wait(); close(guest.ended) }()
	t.Cleanup(func() { _ = qemu.Process.Kill(); <-guest.ended })
	t.Cleanup(func() {
		if t.Failed() {
			text := guest.said(t)
			t.Logf("the end of the guest's console:\n%s", text[max(0, len(text)-8000):])
		}
	})
	return guest
}

// said is what the guest has said on its serial port.
func (g *almaGuest) said(t *testing.T) string {
	data, err := os.ReadFile(g.console)
	if err != nil && !os.IsNotExist(err) {
		t.Error(err)
	}
	return strings.ReplaceAll(string(data), "\r", "")
}

// waits until the guest says line, and fails when it cannot say it any more.
func (g *almaGuest) waits(t *testing.T, line string, limit time.Duration) {
	t.Helper()
	start := time.Now()
	for {
		text := g.said(t)
		if strings.Contains(text, "CORRAL-ALMA "+line+"\n") {
			t.Logf("the guest says %q after %v", line, time.Since(start).Round(time.Second))
			return
		}
		select {
		case <-g.ended:
			t.Fatalf("QEMU ended (%v) before the guest said %q", g.err, line)
		default:
		}
		if strings.Contains(text, "CORRAL-ALMA DONE\n") || time.Since(start) > limit {
			t.Fatalf("the guest did not say %q in %v", line, time.Since(start).Round(time.Second))
		}
		time.Sleep(time.Second)
	}
}

// shareWithGuest serves the folder on the port, until the function that it
// returns is called: what the console does when it opens and closes.
func shareWithGuest(ctx context.Context, t *testing.T, shared, sock string, write bool) (closeShare func()) {
	t.Helper()
	folder, err := davshare.Open(shared, write)
	if err != nil {
		t.Fatal(err)
	}
	var port net.Conn
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if port, err = net.Dial("unix", sock); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the port of the guest: %v", err)
		}
	}
	serving, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- folder.Serve(serving, port) }()
	var once sync.Once
	closeShare = func() {
		once.Do(func() {
			stop()
			if err := <-done; err != nil {
				t.Errorf("serving: %v", err)
			}
			if err := folder.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(closeShare)
	return closeShare
}
