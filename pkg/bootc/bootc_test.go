package bootc

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

func withFake(t *testing.T) *shell.Fake {
	t.Helper()
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })
	return fake
}

// ── the build/import split ────────────────────────────────────────

func TestTargetFor_ImplementedBackends(t *testing.T) {
	for _, backend := range []string{"qemu", "libvirt"} {
		if _, err := TargetFor(backend); err != nil {
			t.Errorf("no target for %q: %v", backend, err)
		}
		if !TargetSupported(backend) {
			t.Errorf("TargetSupported(%q) = false but a target exists", backend)
		}
		target, _ := TargetFor(backend)
		if len(target.Requires()) == 0 {
			t.Errorf("%s names no prerequisites, so a missing tool cannot be reported", backend)
		}
	}
}

// The issue allows "Incus VM support or a documented capability rejection".
// This is the rejection, and it has to explain itself and point somewhere —
// an Incus VM boots from Incus's own image store and cannot adopt a foreign
// pre-partitioned disk in any supported way.
func TestTargetFor_IncusIsADocumentedRejection(t *testing.T) {
	_, err := TargetFor("incus")
	var u *Unsupported
	if !errors.As(err, &u) {
		t.Fatalf("want *Unsupported, got %T: %v", err, err)
	}
	if !strings.Contains(u.Reason, "image store") {
		t.Errorf("rejection does not explain why Incus is different: %q", u.Reason)
	}
	if u.Remedy == "" {
		t.Error("rejection offers nowhere to go")
	}
	if TargetSupported("incus") {
		t.Error("TargetSupported reported a backend with no target")
	}
	// And the plugin must not advertise it.
	for _, b := range SupportedBackends {
		if b == "incus" {
			t.Error("SupportedBackends advertises incus, which has no target")
		}
	}
}

// KubeVirt still works, through its own path — that has to read as "look
// elsewhere", not as "unsupported", or the existing feature looks removed.
func TestTargetFor_KubeVirtPointsAtItsOwnPath(t *testing.T) {
	_, err := TargetFor("kubevirt")
	if err == nil {
		t.Fatal("want an error directing the caller to pkg/kubevirt")
	}
	var u *Unsupported
	if errors.As(err, &u) {
		t.Errorf("KubeVirt reported as unsupported, but its bootc path works: %v", err)
	}
	if !strings.Contains(err.Error(), "pkg/kubevirt") {
		t.Errorf("error does not say where the path lives: %v", err)
	}
	var advertised bool
	for _, b := range SupportedBackends {
		advertised = advertised || b == "kubevirt"
	}
	if !advertised {
		t.Error("SupportedBackends dropped kubevirt, whose path still works")
	}
}

// ── the builder's command ─────────────────────────────────────────

// Every one of these flags is load-bearing, and a silently dropped one
// produces a disk that does not boot — or a build that refuses to start.
func TestInstallArgs_CarriesWhatBootcNeeds(t *testing.T) {
	args := strings.Join(LocalBuilder{}.installArgs(BuildRequest{
		Image: "quay.io/fedora/fedora-bootc:41", Dest: "/tmp/disk.raw",
	}, ostreeBackend, ""), " ")

	for what, want := range map[string]string{
		"privileged, since bootc partitions and mounts": "--privileged",
		"the host's /dev, for loop devices":             "/dev:/dev",
		"loopback mode, since the target is a file":     "--via-loopback",
		"wipe, or bootc refuses a disk with a table":    "--wipe",
		"the bootc install subcommand":                  "bootc install to-disk",
		"the target image inside the container":         "/target.img",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("the podman invocation is missing %s (%q):\n%s", what, want, args)
		}
	}
}

// Found by a real build: quay.io/fedora/fedora-bootc:41 fails with
// "Creating rootfs: No root filesystem specified" unless --filesystem is
// given. The image carries no default, and bootc will not choose one.
//
// Which filesystem is not a free choice either — it comes from the backend the
// image needs, per the rule the cluster builder established in f63917e.
func TestInstallArgs_CarriesTheBackendsFilesystemAndFlag(t *testing.T) {
	for _, tc := range []struct {
		backend          Backend
		wantFS, wantFlag string
	}{
		{ostreeBackend, "--filesystem xfs", "--generic-image"},
		{composefsBackend, "--filesystem btrfs", "--composefs-backend"},
	} {
		args := strings.Join(LocalBuilder{}.installArgs(
			BuildRequest{Image: "img", Dest: "/tmp/d.raw"}, tc.backend, ""), " ")
		if !strings.Contains(args, tc.wantFS) {
			t.Errorf("%s backend: missing %q\n%s", tc.backend.Kind, tc.wantFS, args)
		}
		if !strings.Contains(args, tc.wantFlag) {
			t.Errorf("%s backend: missing %q\n%s", tc.backend.Kind, tc.wantFlag, args)
		}
	}
}

// --generic-image is the difference between a disk that boots and one that
// does not. bootupd writes EFI/<vendor>/ plus an efibootmgr NVRAM entry; a
// fresh VM has empty NVRAM, so without the removable EFI/BOOT/BOOTX64.EFI
// fallback the build succeeds and the guest boots to nothing.
func TestInstallArgs_OstreeGetsTheRemovableBootloaderPath(t *testing.T) {
	args := strings.Join(LocalBuilder{}.installArgs(
		BuildRequest{Image: "img", Dest: "/tmp/d.raw"}, ostreeBackend, ""), " ")
	if !strings.Contains(args, "--generic-image") {
		t.Errorf("no --generic-image: the disk will build and then not boot\n%s", args)
	}
}

// A bootc disk built with no key has no way in at all — the request carries
// one, and it has to reach bootc.
func TestInstallArgs_InjectsTheSSHKey(t *testing.T) {
	args := strings.Join(LocalBuilder{}.installArgs(
		BuildRequest{Image: "img", Dest: "/tmp/d.raw"}, ostreeBackend, "/tmp/key.pub"), " ")
	if !strings.Contains(args, "--root-ssh-authorized-keys /buildkey.pub") {
		t.Errorf("the SSH key never reaches bootc, so the disk has no way in:\n%s", args)
	}
	if !strings.Contains(args, "/tmp/key.pub:/buildkey.pub:ro") {
		t.Errorf("the key file is not mounted into the build container:\n%s", args)
	}
}

// A composefs disk needs a second pass after bootc install: the real kernel
// and initrd back on the ESP, and the root key where /var/roothome lives.
// The pass runs in the image under test, with the disk and the key mounted.
func TestComposefsFixupArgs_RunsInTheImageWithTheDiskAndKey(t *testing.T) {
	args := LocalBuilder{}.composefsFixupArgs(BuildRequest{Image: "ghcr.io/x/desk:1", Dest: "/tmp/d.raw"}, "/tmp/key.pub")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--privileged",
		"-v /dev:/dev",
		"-v /tmp/d.raw:/target.img",
		"-v /tmp/key.pub:/buildkey.pub:ro",
		"ghcr.io/x/desk:1 sh -c",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("fixup args are missing %q:\n%s", want, joined)
		}
	}
	if args[len(args)-1] != composefsFixupScript {
		t.Errorf("the script should be the last argument")
	}
	// The script names /buildkey.pub; the mounts before it must not.
	noKeyArgs := LocalBuilder{}.composefsFixupArgs(BuildRequest{Image: "img", Dest: "/tmp/d.raw"}, "")
	if noKey := strings.Join(noKeyArgs[:len(noKeyArgs)-1], " "); strings.Contains(noKey, "buildkey.pub") {
		t.Errorf("no key means no key mount:\n%s", noKey)
	}
}

// The script restores both boot files and installs the key under
// state/os/default/var, finds partitions by content, and refuses a disk
// where it found no ESP entry or no root.
func TestComposefsFixupScript(t *testing.T) {
	for _, want := range []string{
		`cp -f "${KDIR}vmlinuz" "$entry/vmlinuz"`,
		`cp -f "${KDIR}initramfs.img" "$entry/initrd"`,
		`EFI/Linux/bootc_composefs-*`,
		`state/os/default/var/roothome/.ssh`,
		`losetup --find --show --partscan /target.img`,
		`[ "$ESP" = 1 ] ||`,
		`[ "$ROOT" = 1 ] ||`,
	} {
		if !strings.Contains(composefsFixupScript, want) {
			t.Errorf("fixup script is missing %q", want)
		}
	}
	if strings.Contains(composefsFixupScript, "p3") {
		t.Error("the root partition must be found by content, not assumed to be the third")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to parse the script with")
	}
	if out, err := exec.Command(sh, "-n", "-c", composefsFixupScript).CombinedOutput(); err != nil {
		t.Errorf("the fixup script does not parse: %v\n%s", err, out)
	}
}

// The detection rule, mirrored from the cluster builder: bootupd means ostree,
// systemd-boot without bootupd means composefs.
func TestDetectBackend_FollowsTheClusterRule(t *testing.T) {
	for name, tc := range map[string]struct {
		present []string
		want    Backend
	}{
		"bootupd present":          {[]string{"/usr/sbin/bootupctl"}, ostreeBackend},
		"bootupd in /usr/bin":      {[]string{"/usr/bin/bootupctl"}, ostreeBackend},
		"systemd-boot, no bootupd": {[]string{"/usr/lib/systemd/boot/efi/systemd-bootx64.efi"}, composefsBackend},
		"Marlin ships both tools":  {[]string{"/usr/bin/bootupctl", "/usr/lib/systemd/boot/efi/systemd-bootx64.efi", "/usr/bin/mkfs.ext4"}, Backend{Kind: "composefs", Filesystem: "ext4", Flag: "--composefs-backend"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := withFake(t)
			fake.AddPrefixResponse("podman create", "container123", nil)
			fake.AddPrefixResponse("podman rm", "", nil)
			// Everything absent unless listed.
			fake.AddPrefixResponse("podman cp", "", errors.New("no such file"))
			for _, path := range tc.present {
				fake.AddResponse("podman cp container123:"+path+" -", "", nil)
			}

			got, err := LocalBuilder{}.DetectBackend("img")
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != tc.want.Kind || got.Filesystem != tc.want.Filesystem {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The probe must never execute anything in the image: Universal Blue desktop
// images ship Rust uutils, where /usr/bin/test is a symlink into a multicall
// binary podman --entrypoint cannot dispatch — so an execution-based probe
// misdetects exactly the images this matters most for.
func TestDetectBackend_NeverExecutesTheImage(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("podman create", "container123", nil)
	fake.AddPrefixResponse("podman rm", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("absent"))
	fake.AddResponse("podman cp container123:/usr/bin/bootupctl -", "", nil)

	if _, err := (LocalBuilder{}).DetectBackend("img"); err != nil {
		t.Fatal(err)
	}
	for _, call := range fake.Calls() {
		joined := strings.Join(call.Args, " ")
		if strings.HasPrefix(joined, "run ") || strings.Contains(joined, "--entrypoint") {
			t.Errorf("the probe executed the image: %v", call.Args)
		}
	}
}

func TestPodman_UsesSudoOnlyWhenAsked(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root, where sudo is never added")
	}
	name, args := LocalBuilder{Sudo: true}.podman("pull", "img")
	if name != "sudo" || args[0] != "-n" {
		t.Errorf("sudo builder ran %q %v", name, args)
	}
	name, _ = LocalBuilder{}.podman("pull", "img")
	if name != "podman" {
		t.Errorf("non-sudo builder ran %q", name)
	}
}

// Available has to fail before a multi-gigabyte pull, not after, and say
// which prerequisite is missing.
func TestAvailable_RefusesUnprivilegedWithAReason(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root, where the privilege check passes")
	}
	err := LocalBuilder{}.Available()
	if err == nil {
		t.Skip("podman absent here, so a different check fired first")
	}
	var u *Unsupported
	if !errors.As(err, &u) {
		t.Fatalf("want *Unsupported, got %T: %v", err, err)
	}
	if u.Remedy == "" {
		t.Errorf("refusal offers no way forward: %v", u)
	}
}

func TestBuild_RequiresAnImageAndDestination(t *testing.T) {
	withFake(t)
	b := LocalBuilder{Sudo: true}
	if b.Available() != nil {
		t.Skip("no local builder here")
	}
	if _, err := b.Build(BuildRequest{Dest: "/tmp/d.raw"}, nil); err == nil {
		t.Error("built with no image")
	}
	if _, err := b.Build(BuildRequest{Image: "img"}, nil); err == nil {
		t.Error("built with no destination")
	}
}

func TestParseSize(t *testing.T) {
	for input, want := range map[string]int64{
		"20G":   20 << 30,
		"20Gi":  20 << 30,
		"512M":  512 << 20,
		"1T":    1 << 40,
		"20GiB": 20 << 30,
	} {
		got, err := types.ParseSize(input)
		if err != nil {
			t.Errorf("parseSize(%q): %v", input, err)
			continue
		}
		if got != want {
			t.Errorf("parseSize(%q) = %d, want %d", input, got, want)
		}
	}
	for _, bad := range []string{"", "twenty", "-5G", "0G"} {
		if _, err := types.ParseSize(bad); err == nil {
			t.Errorf("parseSize(%q) accepted nonsense", bad)
		}
	}
}

// ── the local QEMU target ─────────────────────────────────────────

// The whole build is wasted if Create makes a fresh disk over the top, and
// the symptom is a VM that boots to nothing.
func TestQEMUTarget_AdoptsRatherThanRecreates(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("/fake/bin/qemu-img", "", nil)
	fake.AddPrefixResponse("/fake/bin/qemu-img info", `{"format":"raw"}`, nil)

	home := t.TempDir()
	restoreHome, restoreCreate := vmHome, createLocalVM
	vmHome = func() string { return home }
	var got types.CreateOpts
	createLocalVM = func(opts types.CreateOpts) error { got = opts; return nil }
	t.Cleanup(func() { vmHome, createLocalVM = restoreHome, restoreCreate })

	built := filepath.Join(t.TempDir(), "built.raw")
	if err := os.WriteFile(built, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := (QEMUTarget{}).Import(types.InstanceRef{Backend: "qemu", Name: "dev"}, built,
		CreateOpts{CPU: 2, Memory: "4Gi"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.ExistingDisk {
		t.Error("Create was not told the disk already exists — it would overwrite the build")
	}
	// Import makes the VM directory itself, so qemu.Exists() is true by the
	// time Create runs. Without Force every import fails with "VM already
	// exists" — a VM that exists only because this function is creating it.
	// A CI run reached exactly that point and stopped there.
	if !got.Force {
		t.Error("Create must be forced: Import created the VM directory it is about to be refused for")
	}

	// The conversion has to target where pkg/qemu looks for a VM's disk.
	var converted bool
	for _, call := range fake.Calls() {
		joined := strings.Join(call.Args, " ")
		if strings.Contains(joined, "convert") && strings.Contains(joined, filepath.Join(home, "dev", "disk.qcow2")) {
			converted = true
		}
	}
	if !converted {
		t.Errorf("the disk was not converted into the VM's own directory: %v", fake.Calls())
	}
}

func TestQEMUTarget_RefusesAContext(t *testing.T) {
	withFake(t)
	err := (QEMUTarget{}).Import(types.InstanceRef{Backend: "qemu", Context: "somewhere", Name: "dev"},
		"/tmp/built.raw", CreateOpts{})
	var u *Unsupported
	if !errors.As(err, &u) {
		t.Fatalf("want *Unsupported, got %T: %v", err, err)
	}
}

func TestQEMUTarget_ReportsAMissingBuild(t *testing.T) {
	withFake(t)
	err := (QEMUTarget{}).Import(types.InstanceRef{Backend: "qemu", Name: "dev"},
		filepath.Join(t.TempDir(), "never-built.raw"), CreateOpts{})
	if err == nil {
		t.Fatal("imported a disk that does not exist")
	}
}

// ── the libvirt target ────────────────────────────────────────────

// A bootc image installs a UEFI bootloader. A BIOS domain boots it to a blank
// screen with no error, which is the worst way to find out.
func TestLibvirtTarget_DomainIsUEFI(t *testing.T) {
	// No firmware on the host: ask libvirt to auto-select an EFI firmware.
	t.Setenv("CORRAL_OVMF_CODE", "/nonexistent/OVMF_CODE.fd")
	t.Setenv("CORRAL_OVMF_VARS", "/nonexistent/OVMF_VARS.fd")
	doc := (LibvirtTarget{}).DomainXML("qemu:///system", "dev", "/disks/dev.qcow2", CreateOpts{CPU: 2, Memory: "4Gi"})
	if !strings.Contains(doc, "firmware='efi'") {
		t.Errorf("without host firmware the domain should request auto-selected EFI, got:\n%s", doc)
	}
	assertDomainShape(t, doc)

	// Firmware on the host: name the loader explicitly. Auto-selection
	// depends on the daemon's firmware-descriptor cache, which a
	// qemu:///session daemon can lack while qemu:///system defines fine
	// (e2e-incus #482) — an explicit pflash loader defines on either URI.
	dir := t.TempDir()
	code := filepath.Join(dir, "OVMF_CODE.fd")
	vars := filepath.Join(dir, "OVMF_VARS.fd")
	for _, p := range []string{code, vars} {
		if err := os.WriteFile(p, []byte("firmware"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CORRAL_OVMF_CODE", code)
	t.Setenv("CORRAL_OVMF_VARS", vars)
	for _, uri := range []string{"qemu:///system", "qemu:///session", ""} {
		doc = (LibvirtTarget{}).DomainXML(uri, "dev", "/disks/dev.qcow2", CreateOpts{CPU: 2, Memory: "4Gi"})
		for what, want := range map[string]string{
			"explicit pflash loader": "<loader readonly='yes' type='pflash'>" + code + "</loader>",
			"vars template":          "<nvram template='" + vars + "'/>",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("uri %q: domain is missing the %s (%q):\n%s", uri, what, want, doc)
			}
		}
		if strings.Contains(doc, "firmware='efi'") {
			t.Errorf("uri %q: explicit loader and auto-selection must not be mixed:\n%s", uri, doc)
		}
		assertDomainShape(t, doc)
	}
}

// Import keeps the domain's disk next to the built disk unless the caller
// names a directory. A move names one: its built disk is in scratch space,
// which is the system temp directory by default and which the move clears.
func TestLibvirtTarget_ImportKeepsTheDiskWhereTheCallerSays(t *testing.T) {
	built := filepath.Join(t.TempDir(), "built.qcow2")
	if err := os.WriteFile(built, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	diskDir := filepath.Join(t.TempDir(), "disks")

	for _, tc := range []struct {
		name   string
		target LibvirtTarget
		want   string
	}{
		{"no directory named", LibvirtTarget{}, filepath.Join(filepath.Dir(built), "dev.qcow2")},
		{"directory named", LibvirtTarget{DiskDir: diskDir}, filepath.Join(diskDir, "dev.qcow2")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := withFake(t)
			fake.AddPrefixResponse("/fake/bin/qemu-img", "", nil)
			fake.AddPrefixResponse("/fake/bin/qemu-img info", `{"format":"raw"}`, nil)
			fake.AddPrefixResponse("virsh", "", nil)

			ref := types.InstanceRef{Backend: "libvirt", Name: "dev"}
			if err := tc.target.Import(ref, built, CreateOpts{CPU: 2, Memory: "4Gi"}); err != nil {
				t.Fatal(err)
			}
			var got string
			for _, call := range fake.Calls() {
				if len(call.Args) > 0 && call.Args[0] == "convert" {
					got = call.Args[len(call.Args)-1]
				}
			}
			if got != tc.want {
				t.Fatalf("the disk was converted to %q, want %q", got, tc.want)
			}
			if _, err := os.Stat(filepath.Dir(tc.want)); err != nil {
				t.Fatalf("the directory for the disk is missing: %v", err)
			}
		})
	}
}

// A remote hypervisor (qemu+ssh, qemu+tcp, …) has its own filesystem: the
// manager's local OVMF paths may not exist there, so they must never leak
// into the domain — the target daemon auto-selects from its own descriptors.
func TestLibvirtTarget_RemoteTargetKeepsAutoSelectedFirmware(t *testing.T) {
	dir := t.TempDir()
	code := filepath.Join(dir, "OVMF_CODE.fd")
	vars := filepath.Join(dir, "OVMF_VARS.fd")
	for _, p := range []string{code, vars} {
		if err := os.WriteFile(p, []byte("firmware"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CORRAL_OVMF_CODE", code)
	t.Setenv("CORRAL_OVMF_VARS", vars)
	for _, uri := range []string{"qemu+ssh://hypervisor/system", "qemu+tcp://hypervisor:16509/system"} {
		doc := (LibvirtTarget{}).DomainXML(uri, "dev", "/disks/dev.qcow2", CreateOpts{CPU: 2, Memory: "4Gi"})
		if !strings.Contains(doc, "firmware='efi'") {
			t.Errorf("uri %q: remote domain should request auto-selected EFI, got:\n%s", uri, doc)
		}
		for _, leaked := range []string{dir, "/usr/share/", "<loader", "<nvram"} {
			if strings.Contains(doc, leaked) {
				t.Errorf("uri %q: local firmware path %q leaked into remote XML:\n%s", uri, leaked, doc)
			}
		}
		assertDomainShape(t, doc)
	}
}

func assertDomainShape(t *testing.T, doc string) {
	t.Helper()
	for what, want := range map[string]string{
		"q35 machine type": "machine='q35'",
		"virtio boot disk": "bus='virtio'",
		"the built disk":   "/disks/dev.qcow2",
		"boot from disk":   "<boot dev='hd'/>",
		// An absolute pointer, so VNC clicks land where they are aimed.
		"USB tablet": "<input type='tablet' bus='usb'/>",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("domain is missing the %s (%q)", what, want)
		}
	}
}

func TestLibvirtTarget_DomainXMLIsWellFormed(t *testing.T) {
	// Every firmware spelling must parse: the auto-selection fallback
	// without host firmware, the explicit loader with code and vars, and
	// the explicit loader with code alone.
	code := filepath.Join(t.TempDir(), "OVMF_CODE.fd")
	if err := os.WriteFile(code, []byte("firmware"), 0o644); err != nil {
		t.Fatal(err)
	}
	vars := filepath.Join(t.TempDir(), "OVMF_VARS.fd")
	if err := os.WriteFile(vars, []byte("firmware"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string][2]string{
		"auto-selection fallback": {"/nonexistent/OVMF_CODE.fd", "/nonexistent/OVMF_VARS.fd"},
		"explicit loader":         {code, vars},
		"loader without vars":     {code, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CORRAL_OVMF_CODE", env[0])
			t.Setenv("CORRAL_OVMF_VARS", env[1])
			doc := (LibvirtTarget{}).DomainXML("qemu:///system", "dev", "/disks/dev.qcow2", CreateOpts{})
			if err := wellFormed(doc); err != nil {
				t.Fatalf("generated domain XML is not well-formed: %v\n%s", err, doc)
			}
		})
	}
}

func TestMemoryMiB(t *testing.T) {
	for input, want := range map[string]string{
		"4Gi":  "4096",
		"4G":   "4096",
		"2048": "2048",
		"":     "4096",
		"junk": "4096",
	} {
		if got := memoryMiB(input); got != want {
			t.Errorf("memoryMiB(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestInstallArgs_Kargs(t *testing.T) {
	// Kernel arguments are baked into the installed bootloader entry, which is
	// what makes a console=ttyS0 survive the reboot a -append would not.
	args := strings.Join(LocalBuilder{}.installArgs(BuildRequest{
		Image: "example.com/os:1",
		Dest:  "/tmp/disk.raw",
		Kargs: []string{"console=ttyS0,115200n8", "  ", "systemd.log_level=debug"},
	}, ostreeBackend, ""), " ")

	if !strings.Contains(args, "--karg console=ttyS0,115200n8") {
		t.Errorf("the console karg is missing: %s", args)
	}
	if !strings.Contains(args, "--karg systemd.log_level=debug") {
		t.Errorf("a second karg should be passed too: %s", args)
	}
	if strings.Count(args, "--karg") != 2 {
		t.Errorf("a blank karg must not reach bootc: %s", args)
	}
}

// A locally built image must never be pulled: podman reads "localhost/..." as a
// registry named localhost and fails against https://localhost/v2/, which is how
// a CI run died after its layer built perfectly.
//
// These exercise fetch and installError rather than Build. Build refuses to run
// without root and loop devices, so a test that drove it passed on a root shell
// and proved nothing on a CI runner — which is exactly what the first version of
// this test did.
func TestFetch_DoesNotPullALocalReference(t *testing.T) {
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })

	var progress []string
	if source, err := (LocalBuilder{}).fetch("localhost/corral-vmtest/gate:latest", func(m string) {
		progress = append(progress, m)
	}); err != nil || source != SourceLocal {
		t.Fatalf("fetch = %q, %v; want %q", source, err, SourceLocal)
	}
	if len(fake.Calls()) != 0 {
		t.Errorf("a localhost/ reference needs no commands at all, ran %v", fake.Calls())
	}
	if len(progress) != 1 || !strings.Contains(progress[0], "from local storage") {
		t.Errorf("progress = %v", progress)
	}
}

// A pull that fails over an image already in storage is a network problem, not a
// missing image.
func TestFetch_ToleratesAFailedPullWhenTheImageIsLocal(t *testing.T) {
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })
	fake.AddPrefixResponse("podman pull", "no route to host", errors.New("exit 125"))
	fake.AddPrefixResponse("podman image exists", "", nil)

	var progress []string
	if source, err := (LocalBuilder{}).fetch("example.com/os:1", func(m string) {
		progress = append(progress, m)
	}); err != nil || source != SourceLocal {
		t.Fatalf("fetch = %q, %v; want it to carry on with a local copy and say so", source, err)
	}
	var noted bool
	for _, msg := range progress {
		if strings.Contains(msg, "using the copy in local storage") {
			noted = true
		}
	}
	if !noted {
		t.Errorf("the run should say it fell back to local storage: %v", progress)
	}
}

// And a pull that fails with no local copy is still a failure.
func TestFetch_FailsWhenThePullFailsAndNothingIsLocal(t *testing.T) {
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })
	fake.AddPrefixResponse("podman pull", "manifest unknown", errors.New("exit 125"))
	fake.AddPrefixResponse("podman image exists", "", errors.New("exit 1"))

	_, err := (LocalBuilder{}).fetch("example.com/nope:1", nil)
	if err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("expected the pull failure to fail the fetch, got %v", err)
	}
}

// Only a pull that a registry served makes the image a registry's.
func TestFetch_ReportsTheSourceOfAPull(t *testing.T) {
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })
	fake.AddPrefixResponse("podman pull", "", nil)
	for image, want := range map[string]ImageSource{
		"example.com/os:1":          SourceRegistry,
		"docker://example.com/os:1": SourceRegistry,
		"localhost:5000/os:1":       SourceRegistry,
		"oci:/tmp/layout":           SourceLocal,
		"docker-archive:/tmp/a.tar": SourceLocal,
	} {
		if got, err := (LocalBuilder{}).fetch(image, nil); err != nil || got != want {
			t.Errorf("fetch(%q) = %q, %v; want %q", image, got, err, want)
		}
	}
}

func TestIsLocalRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"localhost/corral-vmtest/gate:latest": true,
		"containers-storage:localhost/x":      true,
		"quay.io/fedora/fedora-bootc:41":      false,
		"ghcr.io/tuna-os/yellowfin:latest":    false,
	} {
		if got := isLocalRef(ref); got != want {
			t.Errorf("isLocalRef(%q) = %v, want %v", ref, got, want)
		}
	}
}

// bootc re-execs in the host's mount namespace, which a container inside a
// container does not have. Its own message names a pid and a permission and
// leaves the reader guessing, so the build says where to run it instead.
func TestInstallError_ExplainsANestedContainer(t *testing.T) {
	err := installError([]byte("error: Re-exec in host mountns: open pid1 mountns: Permission denied (os error 13)"),
		errors.New("exit 1"))
	if !strings.Contains(err.Error(), "mount namespace") {
		t.Errorf("the error should explain what the install needs: %v", err)
	}
	if !strings.Contains(err.Error(), "os error 13") {
		t.Errorf("bootc's own message should survive: %v", err)
	}

	// Any other failure passes through as it is.
	plain := installError([]byte("error: no space left on device"), errors.New("exit 1"))
	if strings.Contains(plain.Error(), "mount namespace") {
		t.Errorf("an unrelated failure should not gain that explanation: %v", plain)
	}
	if !strings.Contains(plain.Error(), "no space left") {
		t.Errorf("plain = %v", plain)
	}
}

// A bootc OS image is not an application container: it ships neither CMD nor
// ENTRYPOINT, and `podman create` refuses such an image with "no command or
// entrypoint provided, and no CMD or ENTRYPOINT from image". That made the
// backend probe fatal (exit 4) for the whole Universal Blue family — the
// images the probe was written for.
//
// The container is never started, so a placeholder argv satisfies podman and
// changes nothing else. `--entrypoint ""` does not work: podman still reports
// the image as having no command.
func TestDetectBackend_GivesPodmanACommandToRecord(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("podman create", "container123", nil)
	fake.AddPrefixResponse("podman rm", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("absent"))
	fake.AddResponse("podman cp container123:/usr/bin/bootupctl -", "", nil)

	if _, err := (LocalBuilder{}).DetectBackend("ghcr.io/ublue-os/bluefin:stable"); err != nil {
		t.Fatal(err)
	}
	var created []string
	for _, call := range fake.Calls() {
		if len(call.Args) > 0 && call.Args[0] == "create" {
			created = call.Args
		}
	}
	if created == nil {
		t.Fatal("podman create never ran")
	}
	if len(created) < 3 || created[len(created)-1] != probeCommand[len(probeCommand)-1] {
		t.Errorf("podman create got no placeholder command: %v", created)
	}
	// It must stay a path nothing can run, so a container that somehow started
	// would fail loudly rather than execute something real.
	if !strings.HasPrefix(probeCommand[0], "/corral-probe") {
		t.Errorf("the placeholder should be an obviously fake path: %q", probeCommand[0])
	}
}

// GRUB payloads win over systemd-boot binaries installed by the same systemd
// package. Cover both bootupd layouts without requiring a container engine.
func TestDetectBackend_GRUBPayloadWins(t *testing.T) {
	for _, modern := range []bool{false, true} {
		t.Run(fmt.Sprint(modern), func(t *testing.T) {
			fake := withFake(t)
			fake.AddPrefixResponse("podman create", "container123", nil)
			fake.AddPrefixResponse("podman rm", "", nil)
			fake.AddPrefixResponse("podman cp", "", errors.New("absent"))
			for _, p := range []string{"/usr/lib/systemd/boot/efi/systemd-bootx64.efi", "/usr/bin/mkfs.xfs"} {
				fake.AddResponse("podman cp container123:"+p+" -", "", nil)
			}
			addTar := func(dir, filename string) {
				var b bytes.Buffer
				tw := tar.NewWriter(&b)
				if err := tw.WriteHeader(&tar.Header{Name: filename, Mode: 0644, Size: 1}); err != nil {
					t.Fatal(err)
				}
				if _, err := tw.Write([]byte("x")); err != nil {
					t.Fatal(err)
				}
				if err := tw.Close(); err != nil {
					t.Fatal(err)
				}
				fake.AddResponse("podman cp container123:"+dir+" -", b.String(), nil)
			}
			if modern {
				fake.AddResponse("podman cp container123:/usr/lib/bootupd/updates/EFI.json -", "", nil)
				addTar("/usr/lib/efi/grub2", "grub2/2.14/grubaa64.efi")
				addTar("/usr/lib/efi/shim", "shim/16/shimaa64.efi")
			} else {
				addTar("/usr/lib/bootupd/updates/EFI", "EFI/fedora/grubx64.efi")
			}
			got, err := (LocalBuilder{}).DetectBackend("img")
			if err != nil || got != ostreeBackend {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
func TestDetectBackend_RejectsUnknownImage(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("podman create", "container123", nil)
	fake.AddPrefixResponse("podman rm", "", nil)
	fake.AddPrefixResponse("podman cp", "", errors.New("absent"))
	if _, err := (LocalBuilder{}).DetectBackend("img"); err == nil {
		t.Fatal("unknown image silently chose OSTree")
	}
}

// A bootc disk always carries a UEFI bootloader. Importing it as BIOS
// produces a VM that hangs at SeaBIOS instead of booting — the failure a
// try-tuna drive hit on a host whose plain-create default is BIOS.
func TestQEMUTarget_ForcesUEFI(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("/fake/bin/qemu-img", "", nil)
	fake.AddPrefixResponse("/fake/bin/qemu-img info", `{"format":"raw"}`, nil)

	home := t.TempDir()
	restoreHome, restoreCreate := vmHome, createLocalVM
	vmHome = func() string { return home }
	var got types.CreateOpts
	createLocalVM = func(opts types.CreateOpts) error { got = opts; return nil }
	t.Cleanup(func() { vmHome, createLocalVM = restoreHome, restoreCreate })

	built := filepath.Join(t.TempDir(), "built.raw")
	if err := os.WriteFile(built, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := (QEMUTarget{}).Import(types.InstanceRef{Backend: "qemu", Name: "dev"}, built,
		CreateOpts{CPU: 2, Memory: "4Gi", UEFI: false})
	if err != nil {
		t.Fatal(err)
	}
	if !got.UEFI {
		t.Error("Import inherited UEFI=false — the VM would hang at SeaBIOS instead of booting its UEFI bootloader")
	}
}
