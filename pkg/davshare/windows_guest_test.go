package davshare_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/davshare"
)

// A real Windows guest of plain QEMU opens the folder with spice-webdavd and
// the WebDAV client of Windows. It installs Windows first, so it takes long, and
// is skipped unless the environment names what it needs, as
// .github/workflows/windows-folder.yml does:
//
//	CORRAL_WINFOLDER_ISO     Windows Server 2022 evaluation
//	CORRAL_WINFOLDER_VIRTIO  virtio-win.iso
//	CORRAL_WINFOLDER_MSI     spice-webdavd for x64
//	CORRAL_WINFOLDER_CONSOLE where to keep what the guest says (not required)
//
// testdata/windows has the answer file and the script of the guest.
func TestWindowsGuestOpensTheFolder(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"ISO", "VIRTIO", "MSI"} {
		if env[name] = os.Getenv("CORRAL_WINFOLDER_" + name); env[name] == "" {
			t.Skip("set CORRAL_WINFOLDER_" + name + " to run a Windows guest that opens a folder")
		}
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Minute)
	defer cancel()
	shared := windowsFolder(t, dir)
	answers, disk := windowsMedia(ctx, t, dir, "testdata/windows/guest.ps1", env["MSI"])
	console := os.Getenv("CORRAL_WINFOLDER_CONSOLE")
	if console == "" {
		console = filepath.Join(dir, "console.txt")
	}
	sock := filepath.Join(dir, "webdav")
	guest := bootWindows(ctx, t, console, sock, disk, []string{env["ISO"], env["VIRTIO"], answers})
	share := func(write bool) func() { return shareOnPort(ctx, t, shared, sock, write) }

	closeShare := share(false)
	guest.waits(t, "AT write", 60*time.Minute)
	closeShare()
	for _, name := range []string{"guest.txt", "guest-http.txt"} {
		if _, err := os.Stat(filepath.Join(shared, name)); !os.IsNotExist(err) {
			t.Errorf("the guest wrote %s in a read-only folder: %v", name, err)
		}
	}
	put(t, filepath.Join(shared, "note2.txt"), []byte("report two"))
	closeShare = share(true)
	guest.waits(t, "AT close", 10*time.Minute)
	// The WebDAV client of Windows may send a file after the program has
	// closed it.
	var written []byte
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		written, _ = os.ReadFile(filepath.Join(shared, "written.txt"))
		if strings.TrimSpace(string(written)) == "from the guest" {
			break
		}
	}
	if got := strings.TrimSpace(string(written)); got != "from the guest" {
		t.Errorf("written.txt on the computer has %q", got)
	}
	closeShare()
	guest.waits(t, "DONE", 10*time.Minute)

	text := guest.said(t)
	for _, check := range []string{"services", "net-use", "read", "read-big", "read-only-drive", "read-only-put",
		"shared-again", "read-again", "write-drive", "gone-http", "gone-drive"} {
		if !strings.Contains(text, "CORRAL-WIN PASS "+check+":") {
			t.Errorf("the guest did not pass %q", check)
		}
	}
	if strings.Contains(text, "CORRAL-WIN FAIL ") {
		t.Error("the guest says that something failed")
	}
}

// A command of Setup that fails ends Setup, and the guest then waits at an
// error until the test gives up. Windows PE, which installs, has no COM1, so
// it must run none. Later commands must say that they succeeded.
func TestWindowsAnswerFileCannotEndSetup(t *testing.T) {
	data, err := os.ReadFile("testdata/windows/autounattend.xml")
	if err != nil {
		t.Fatal(err)
	}
	var answers struct {
		Settings []struct {
			Pass     string   `xml:"pass,attr"`
			Commands []string `xml:"component>RunSynchronous>RunSynchronousCommand>Path"`
		} `xml:"settings"`
	}
	if err := xml.Unmarshal(data, &answers); err != nil {
		t.Fatal(err)
	}
	for _, settings := range answers.Settings {
		for _, command := range settings.Commands {
			if settings.Pass == "windowsPE" {
				t.Errorf("Windows PE runs %q", command)
			} else if !strings.HasSuffix(command, "& exit /b 0") {
				t.Errorf("%s can end Setup: %q", settings.Pass, command)
			}
		}
	}
}

// put writes a file on the computer.
func put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// windowsFolder is the folder, with what the guest looks for.
func windowsFolder(t *testing.T, dir string) (shared string) {
	t.Helper()
	shared = filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	// Below the 50 MB that the WebDAV client of Windows takes by default.
	big := make([]byte, 5<<20)
	source := rand.NewChaCha8([32]byte{1})
	_, _ = source.Read(big)
	sum := sha256.Sum256(big)
	put(t, filepath.Join(shared, "note.txt"), []byte("report one"))
	put(t, filepath.Join(shared, "big.bin"), big)
	put(t, filepath.Join(shared, "big.sha256"), []byte(hex.EncodeToString(sum[:])))
	put(t, filepath.Join(shared, "unread.bin"), []byte("nobody read this"))
	return shared
}

// windowsMedia makes an empty disk, and a CD with the answer file, the script,
// which the guest runs at its first logon, spice-webdavd and more files under
// their own names.
func windowsMedia(ctx context.Context, t *testing.T, dir, script, msi string, more ...string) (answers, disk string) {
	t.Helper()
	cd := filepath.Join(dir, "cd")
	if err := os.Mkdir(cd, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"autounattend.xml": "testdata/windows/autounattend.xml",
		"guest.ps1":        script,
		"webdavd.msi":      msi,
	}
	for _, from := range more {
		files[filepath.Base(from)] = from
	}
	for name, from := range files {
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cd, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	answers, disk = filepath.Join(dir, "answers.iso"), filepath.Join(dir, "disk.qcow2")
	run("genisoimage", "-J", "-r", "-iso-level", "4", "-V", "UNATTEND", "-o", answers, cd)
	run("qemu-img", "create", "-f", "qcow2", disk, "40G")
	return answers, disk
}

// windowsGuest is a QEMU that runs.
type windowsGuest struct {
	console, disk string
	ended         chan struct{}
	err           error // Of QEMU, once it ended.
}

// bootWindows starts QEMU with an empty disk, the ISOs of Setup, of the drivers
// and of the answer file, and the port of the folder at sock.
func bootWindows(ctx context.Context, t *testing.T, console, sock, disk string, isos []string) *windowsGuest {
	t.Helper()
	args := []string{
		"-machine", "q35", "-accel", "kvm", "-cpu", "host,hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_time",
		"-m", "4G", "-smp", "4", "-display", "none", "-monitor", "none", "-nic", "none",
		"-serial", "file:" + console,
		"-drive", "if=none,id=disk,format=qcow2,file=" + disk,
		"-device", "ide-hd,drive=disk,bus=ide.0,bootindex=1",
	}
	for i, iso := range isos {
		id := []string{"setup", "virtio", "answers"}[i]
		cdrom := "ide-cd,drive=" + id + ",bus=ide." + []string{"1", "2", "3"}[i]
		if id == "setup" {
			cdrom += ",bootindex=2"
		}
		args = append(args, "-drive", "if=none,id="+id+",media=cdrom,readonly=on,file="+iso, "-device", cdrom)
	}
	args = append(args,
		"-device", "virtio-serial-pci",
		"-chardev", "socket,id=webdav,server=on,wait=off,path="+sock,
		"-device", "virtserialport,chardev=webdav,name="+davshare.Port)

	qemu := exec.CommandContext(ctx, "qemu-system-x86_64", args...)
	qemu.Stdout, qemu.Stderr = os.Stderr, os.Stderr
	if err := qemu.Start(); err != nil {
		t.Fatal(err)
	}
	guest := &windowsGuest{console: console, disk: disk, ended: make(chan struct{})}
	go func() { guest.err = qemu.Wait(); close(guest.ended) }()
	t.Cleanup(func() { _ = qemu.Process.Kill(); <-guest.ended })
	// After a failure, the log of the test alone says what the guest said.
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the guest's console:\n%s", guest.said(t))
		}
	})
	return guest
}

// said is what the guest has said on its serial port.
func (g *windowsGuest) said(t *testing.T) string {
	data, err := os.ReadFile(g.console)
	if err != nil && !os.IsNotExist(err) {
		t.Error(err)
	}
	return strings.ReplaceAll(string(data), "\r", "")
}

// waits until the guest says line, and fails when it cannot say it any more.
func (g *windowsGuest) waits(t *testing.T, line string, limit time.Duration) {
	t.Helper()
	start, last := time.Now(), time.Now()
	for {
		text := g.said(t)
		if strings.Contains(text, "CORRAL-WIN "+line+"\n") {
			return
		}
		select {
		case <-g.ended:
			t.Fatalf("QEMU ended (%v) before the guest said %q", g.err, line)
		default:
		}
		if strings.Contains(text, "CORRAL-WIN DONE\n") || time.Since(start) > limit {
			t.Fatalf("the guest did not say %q in %v", line, time.Since(start).Round(time.Second))
		}
		// Setup says little, so say that the disk grows.
		if time.Since(last) > 2*time.Minute {
			last = time.Now()
			if info, err := os.Stat(g.disk); err == nil {
				t.Logf("after %v the disk has %d MB", time.Since(start).Round(time.Second), info.Size()>>20)
			}
		}
		time.Sleep(time.Second)
	}
}

// shareOnPort serves the folder on the port, until the function that it returns
// is called: what the console does when it opens and closes.
func shareOnPort(ctx context.Context, t *testing.T, shared, sock string, write bool) (closeShare func()) {
	t.Helper()
	folder, err := davshare.Open(shared, write)
	if err != nil {
		t.Fatal(err)
	}
	return serveOnPort(ctx, t, sock, folder, folder.Close)
}

// serveOnPort answers the guest on the port with h, until the function that it
// returns is called, which then calls ended.
func serveOnPort(ctx context.Context, t *testing.T, sock string, h http.Handler, ended func() error) (closeShare func()) {
	t.Helper()
	var port net.Conn
	var err error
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
	go func() { done <- davshare.ServeHandler(serving, port, h) }()
	closed := false
	closeShare = func() {
		if closed {
			return
		}
		closed = true
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serving: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("serving does not end")
		}
		if err := ended(); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(closeShare)
	return closeShare
}
