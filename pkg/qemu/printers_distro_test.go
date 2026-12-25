package qemu

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// distroUserData is the cloud-init of the guest. It installs CUPS, adds the
// printer with the command of docs/user-guide.md, and prints. QUEUE is the name
// of the queue.
//
// lp only puts the page into the queue of the guest. CUPS in the guest says
// cups-waiting-for-job-completed when the printer has all of it.
//
// The printer of the test is stopped, so the job stays there, and CUPS in the
// guest waits for it. A CUPS that stops in order then cancels the job, so the
// guest powers off with -f, which stops no service.
const distroUserData = `#cloud-config
package_update: true
packages: [cups]
write_files:
  - path: /root/print.sh
    content: |
      exec >/dev/ttyS0 2>&1
      export LC_ALL=C
      lpadmin -p QUEUE -E -v ipp://10.0.2.100:631/printers/QUEUE -m everywhere
      echo "GUEST-LPADMIN $?"
      echo "a letter from the guest" >/root/letter.txt
      lp -d QUEUE /root/letter.txt
      echo "GUEST-LP $?"
      for _ in $(seq 120); do
        lpstat -l -p QUEUE | grep -q cups-waiting-for-job-completed && break
        sleep 1
      done
      lpstat -l -p QUEUE | grep -q cups-waiting-for-job-completed
      echo "GUEST-SENT $?"
      lpstat -l -p QUEUE
      tail -n 40 /var/log/cups/error_log
      echo GUEST-DONE
      sleep 2
      poweroff -f
runcmd:
  - [sh, /root/print.sh]
`

// A real Linux distribution adds a printer through the guestfwd of printForward
// with lpadmin -m everywhere, and prints on it. It needs QEMU, genisoimage,
// CUPS on this computer, the internet for the guest, and a cloud image of the
// distribution, so it is skipped unless the environment names them, as the
// distro-printer job in kubevirt-display.yml does.
func TestLocalDistroPrints(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"IMAGE", "CORRAL", "QUEUE"} {
		if env[name] = os.Getenv("CORRAL_PRINT_" + name); env[name] == "" {
			t.Skip("set CORRAL_PRINT_" + name + " to run a distribution that prints")
		}
	}
	original := corralBinary
	corralBinary = func() string { return env["CORRAL"] }
	t.Cleanup(func() { corralBinary = original })

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	userData, metaData := filepath.Join(dir, "user-data"), filepath.Join(dir, "meta-data")
	for file, content := range map[string]string{
		userData: strings.ReplaceAll(distroUserData, "QUEUE", env["QUEUE"]),
		metaData: "instance-id: corral-print\nlocal-hostname: corral-print\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seed, disk := filepath.Join(dir, "seed.iso"), filepath.Join(dir, "disk.qcow2")
	run("genisoimage", "-output", seed, "-volid", "cidata", "-joliet", "-rock", userData, metaData)
	image, err := filepath.Abs(env["IMAGE"])
	if err != nil {
		t.Fatal(err)
	}
	// The image stays as it is, and the overlay has room for CUPS.
	run("qemu-img", "create", "-f", "qcow2", "-b", image, "-F", "qcow2", disk, "10G")

	out, err := exec.CommandContext(ctx, "qemu-system-x86_64",
		"-accel", "kvm", "-accel", "tcg", "-m", "2G", "-smp", "2", "-display", "none", "-monitor", "none",
		"-serial", "stdio", "-no-reboot",
		"-drive", "if=virtio,format=qcow2,file="+disk,
		"-drive", "if=virtio,format=raw,readonly=on,file="+seed,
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
		"lpadmin adds the printer":  `GUEST-LPADMIN 0\n`,
		"lp takes the page":         `GUEST-LP 0\n`,
		"the printer has the page":  `GUEST-SENT 0\n`,
		"the script came to an end": `GUEST-DONE`,
	} {
		if !regexp.MustCompile(want).MatchString(console) {
			t.Errorf("%s: the guest did not say %q", what, want)
		}
	}
	jobs, err := filepath.Glob(filepath.Join(dir, "print-jobs", env["QUEUE"], "*"))
	if err != nil || len(jobs) != 1 {
		t.Errorf("want the number of the guest's one job under %s, have %v (%v)", dir, jobs, err)
	}
	if t.Failed() {
		t.Log(console)
	}
}
