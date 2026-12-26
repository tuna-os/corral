package davshare_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/ippshare"
)

// A real Windows guest of plain QEMU adds the shared printer through
// spice-webdavd and prints on it: the way of `corral display printer`, without
// a cluster. It installs Windows first, so it takes long, and is skipped unless
// the environment names what it needs, as .github/workflows/windows-folder.yml
// does:
//
//	CORRAL_WINPRINT_ISO     Windows Server 2022 evaluation
//	CORRAL_WINPRINT_VIRTIO  virtio-win.iso
//	CORRAL_WINPRINT_MSI     spice-webdavd for x64
//	CORRAL_WINPRINT_CONSOLE where to keep what the guest says (not required)
//
// The computer needs a queue of CUPS named eve. The test sees that the job
// leaves the guest; the workflow sees that the page reaches the printer.
func TestWindowsGuestPrintsOnTheSharedPrinter(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"ISO", "VIRTIO", "MSI"} {
		if env[name] = os.Getenv("CORRAL_WINPRINT_" + name); env[name] == "" {
			t.Skip("set CORRAL_WINPRINT_" + name + " to run a Windows guest that prints")
		}
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Minute)
	defer cancel()
	printer, err := ippshare.Open("ipp://localhost/printers/eve")
	if err != nil {
		t.Fatal(err)
	}
	answers, disk := windowsMedia(ctx, t, dir, "testdata/windows/printer.ps1", env["MSI"])
	console := os.Getenv("CORRAL_WINPRINT_CONSOLE")
	if console == "" {
		console = filepath.Join(dir, "console.txt")
	}
	sock := filepath.Join(dir, "webdav")
	guest := bootWindows(ctx, t, console, sock, disk, []string{env["ISO"], env["VIRTIO"], answers})

	closeShare := serveOnPort(ctx, t, sock, printer, func() error { return nil })
	guest.waits(t, "AT close", 60*time.Minute)
	closeShare()
	guest.waits(t, "DONE", 10*time.Minute)

	text := guest.said(t)
	for _, check := range []string{"services", "printer-answers", "add", "print", "sent", "gone", "removed"} {
		if !strings.Contains(text, "CORRAL-WIN PASS "+check+":") {
			t.Errorf("the guest did not pass %q", check)
		}
	}
	if strings.Contains(text, "CORRAL-WIN FAIL ") {
		t.Error("the guest says that something failed")
	}
}
