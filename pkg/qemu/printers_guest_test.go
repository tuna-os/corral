package qemu

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A real Linux guest prints through the guestfwd of printForward. It needs QEMU,
// CUPS and the guest of display/e2e/guest, so it is skipped unless the
// environment names them, as the guest-printer job in kubevirt-display.yml does.
//
// The queue must be stopped and hold one job, job 1, of a user carol.
func TestLocalGuestPrints(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"KERNEL", "INITRD", "CORRAL", "QUEUE"} {
		if env[name] = os.Getenv("CORRAL_PRINT_" + name); env[name] == "" {
			t.Skip("set CORRAL_PRINT_" + name + " to run a guest that prints")
		}
	}
	original := corralBinary
	corralBinary = func() string { return env["CORRAL"] }
	t.Cleanup(func() { corralBinary = original })

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "qemu-system-x86_64",
		"-accel", "kvm", "-accel", "tcg", "-m", "1G", "-display", "none", "-monitor", "none",
		"-serial", "stdio", "-no-reboot",
		"-kernel", env["KERNEL"], "-initrd", env["INITRD"],
		"-append", "console=ttyS0 panic=-1 corral.print="+env["QUEUE"],
		"-netdev", "user,id=net0"+printForward(dir), "-device", "virtio-net-pci,netdev=net0,romfile=",
	).CombinedOutput()
	console := strings.ReplaceAll(string(out), "\r", "")
	if file := os.Getenv("CORRAL_PRINT_CONSOLE"); file != "" {
		if err := os.WriteFile(file, []byte(console), 0o644); err != nil {
			t.Error(err)
		}
	}
	if err != nil {
		t.Fatalf("QEMU: %v\n%s", err, console)
	}

	for what, want := range map[string]string{
		"the end of the guest":    `GUEST-PRINTED`,
		"the printer answers":     `GUEST-PRINTER .*status-code = successful-ok`,
		"the address it has here": `GUEST-PRINTER .*printer-uri-supported .*ipp://10\.0\.2\.100:631/printers/`,
		"the page was taken":      `GUEST-PRINTS .*PASS`,
		"no other's job to end":   `GUEST-CANCELS .*client-error-not-found`,
	} {
		if !regexp.MustCompile(want).MatchString(console) {
			t.Errorf("%s: the guest did not say %q", what, want)
		}
	}
	if strings.Contains(strings.ToLower(console), "carol") {
		t.Error("the guest sees the job of somebody else")
	}
	jobs, err := filepath.Glob(filepath.Join(dir, "print-jobs", env["QUEUE"], "*"))
	if err != nil || len(jobs) != 1 {
		t.Fatalf("want the number of the guest's one job under %s, have %v (%v)\n%s", dir, jobs, err, console)
	}
	// Its list has that job and no other. Not the name of the job: not every CUPS
	// tells it to an owner who did not sign in.
	var listed []string
	for _, m := range regexp.MustCompile(`GUEST-JOB .*job-id \(integer\) = (\d+)`).FindAllStringSubmatch(console, -1) {
		listed = append(listed, m[1])
	}
	if own := filepath.Base(jobs[0]); own == "1" || !slices.Equal(listed, []string{own}) {
		t.Errorf("the guest's job is %s, and its list has %v", own, listed)
	}
	if t.Failed() {
		t.Log(console)
	}
}
