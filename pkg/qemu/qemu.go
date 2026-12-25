package qemu

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

// VMHome returns the QEMU VM directory.
func VMHome() string {
	if vmHomeOverride != "" {
		return vmHomeOverride
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "corral", "vms")
}

// State-dir + systemctl seams: demo mode (and tests) point the backend at
// throwaway directories and an in-memory service layer, so the full local
// lifecycle works without touching the host's real state (#91 Phase 4).
var (
	vmHomeOverride  string
	unitDirOverride string
	realSystemctl   = func(args ...string) ([]byte, error) {
		return exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	}
	systemctlRun = realSystemctl
)

// SetStateDirs overrides where VM state and systemd units live ("" = default).
func SetStateDirs(vmHome, unitDir string) { vmHomeOverride, unitDirOverride = vmHome, unitDir }

// SetSystemctl overrides the systemd --user command runner. Passing nil
// restores the real one: a test that left it nil used to be harmless and is
// not any more, since the lifecycle now asks systemd whether it is even there.
func SetSystemctl(f func(args ...string) ([]byte, error)) {
	if f == nil {
		systemctlRun = realSystemctl
		return
	}
	systemctlRun = f
}

// journalRun reads the journal. Its own seam rather than systemctlRun's,
// because it is a different binary with different arguments and tests script
// the two independently.
var realJournalctl = func(args ...string) ([]byte, error) {
	return exec.Command("journalctl", args...).CombinedOutput()
}

var journalRun = realJournalctl

// SetJournalctl overrides the journal reader (for tests). Passing nil restores
// the real one.
func SetJournalctl(f func(args ...string) ([]byte, error)) {
	if f == nil {
		journalRun = realJournalctl
		return
	}
	journalRun = f
}

// systemdUserDir returns the systemd user unit directory.
func systemdUserDir() string {
	if unitDirOverride != "" {
		return unitDirOverride
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user")
}

// List returns all QEMU VMs.
func List() ([]types.VM, error) {
	dir := VMHome()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil // no VMs yet
	}

	var vms []types.VM
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "cache" {
			continue
		}
		metaFile := filepath.Join(dir, e.Name(), "metadata.json")
		data, err := os.ReadFile(metaFile)
		if err != nil {
			continue
		}
		var meta struct {
			Name      string `json:"name"`
			CPU       int    `json:"cpu"`
			Memory    string `json:"memory"`
			Disk      string `json:"disk_size"`
			VncPort   int    `json:"vnc_port"`
			Tailscale string `json:"tailscale_ip"`
			Status    string `json:"status"`
			Serial    bool   `json:"serial_console"`
			GPU       bool   `json:"gpu"`
		}
		if json.Unmarshal(data, &meta) != nil {
			continue
		}

		if meta.Status == "Creating" {
			vms = append(vms, types.VM{
				Name:    meta.Name,
				Backend: "qemu",
				Status:  "◐ Creating",
				Ready:   false,
				Running: false,
				CPU:     meta.CPU,
				Mem:     meta.Memory,
				Disk:    meta.Disk,

				Capabilities: creatingCapabilities(),
			})
			continue
		}

		running := IsRunning(e.Name())

		status := "○ Stopped"
		if running {
			status = "● Running"
		}

		// A terminal is offered only by a VM that was made with one.
		caps := types.CapabilitiesForBackend("qemu")
		caps.TTY = meta.Serial

		vnc := fmt.Sprintf("%d", meta.VncPort)
		if meta.GPU {
			vnc, caps.VNC = "", false
		}

		vms = append(vms, types.VM{
			Name:    meta.Name,
			Backend: "qemu",
			Status:  status,
			Ready:   running,
			Running: running,
			CPU:     meta.CPU,
			Mem:     meta.Memory,
			Disk:    meta.Disk,
			VNC:     vnc,
			// Without VNC, QEMU's own display is the only one (see gpuEnabled).
			DirectDisplay: meta.GPU,
			IP:            meta.Tailscale,

			Capabilities: caps,
		})
	}
	return vms, nil
}

// creatingCapabilities are those of a VM that is still being made: it has no
// serial port yet, so no terminal.
func creatingCapabilities() types.InstanceCapabilities {
	caps := types.CapabilitiesForBackend("qemu")
	caps.TTY = false
	return caps
}

// Exists checks if a QEMU VM exists.
func Exists(name string) bool {
	info, err := os.Stat(filepath.Join(VMHome(), name))
	return err == nil && info.IsDir()
}

// RecordCreating writes an initial metadata.json recording that the VM is
// currently being created, so that corral list and the web UI can display
// it as in-progress rather than invisible during long image builds.
func RecordCreating(name string, opts types.CreateOpts) error {
	if err := ValidateVMName(name); err != nil {
		return err
	}
	arch, err := resolveGuestArch(opts.Arch)
	if err != nil {
		return err
	}
	vmDir := filepath.Join(VMHome(), name)
	if err := os.MkdirAll(vmDir, 0755); err != nil {
		return err
	}
	mem := plainSize(opts.Mem)
	if mem == "" {
		mem = "4G"
	}
	cpu := opts.CPU
	if cpu == 0 {
		cpu = 2
	}
	diskSize := plainSize(opts.Disk)
	if diskSize == "" {
		diskSize = "20G"
	}
	meta := map[string]any{
		"name":         name,
		"cpu":          cpu,
		"memory":       mem,
		"disk_size":    diskSize,
		"status":       "Creating",
		"architecture": arch,
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(vmDir, "metadata.json"), data, 0644)
}

// plainSize rewrites a Kubernetes size ("30Gi", also "30GiB" and "30GB") the
// way QEMU spells it ("30G"). QEMU's units are powers of 1024, so "Gi" and "G"
// are the same amount. The web form sends Kubernetes sizes to every backend.
func plainSize(size string) string {
	size = strings.TrimSpace(size)
	for _, unit := range []string{"K", "M", "G", "T"} {
		for _, long := range []string{unit + "iB", unit + "i", unit + "B"} {
			if n, ok := strings.CutSuffix(size, long); ok {
				return n + unit
			}
		}
	}
	return size
}

// Create creates a new QEMU VM.
func Create(opts types.CreateOpts) error { return create(opts, gpuEnabled(), twoMonitors()) }

// create is Create with the choice of 3D graphics and of monitors, for a caller
// that has them from another VM.
func create(opts types.CreateOpts, gpu, twoMonitors bool) error {
	name := opts.Name
	if err := ValidateVMName(name); err != nil {
		return err
	}
	arch, err := resolveGuestArch(opts.Arch)
	if err != nil {
		return err
	}
	if arch == types.ArchARM64 && !opts.UEFI {
		return fmt.Errorf("arm64 guests require UEFI firmware; use --firmware uefi")
	}
	if opts.SecureBoot {
		if err := CheckSecureBoot(arch, opts.UEFI); err != nil {
			return err
		}
	}
	vmDir := filepath.Join(VMHome(), name)

	if Exists(name) && !opts.Force {
		return fmt.Errorf("VM %q already exists. Use --force to overwrite", name)
	}
	if opts.Force {
		if previous, err := readMetadata(name); err == nil && previous.Arch != "" && previous.Arch != arch {
			return fmt.Errorf("VM %q has architecture %s, not %s; use a new name or explicitly delete the stopped VM before recreating it", name, previous.Arch, arch)
		}
	}

	// Find QEMU binaries, and refuse what they cannot run, before anything is
	// written.
	qemuPath, qemuImgPath, err := findQEMU(arch)
	if err != nil {
		return err
	}
	if gpu {
		if err := checkGPUSupport(qemuPath); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(vmDir, 0755); err != nil {
		return fmt.Errorf("creating VM directory: %w", err)
	}

	mem := plainSize(opts.Mem)
	if mem == "" {
		mem = "4G"
	}
	cpu := opts.CPU
	if cpu == 0 {
		cpu = 2
	}
	diskSize := plainSize(opts.Disk)
	if diskSize == "" {
		diskSize = "20G"
	}

	// Create disk. Three sources, in precedence order:
	//   ExistingDisk — a prepared disk.qcow2 already sits in the VM dir
	//                  (bootc-built); booting it as-is is the whole point,
	//                  so never touch it.
	//   QCOW         — copy a template image and grow it to diskSize.
	//   default      — fresh empty disk.
	diskPath := filepath.Join(vmDir, "disk.qcow2")
	switch {
	case opts.ExistingDisk:
		if _, err := os.Stat(diskPath); err != nil {
			return fmt.Errorf("ExistingDisk set but %s is missing: %w", diskPath, err)
		}
	case opts.QCOW != "":
		format, err := checkStandaloneImage(qemuImgPath, opts.QCOW)
		if err != nil {
			return err
		}
		if out, err := exec.Command(qemuImgPath, "convert", "-f", format, "-O", "qcow2", opts.QCOW, diskPath).CombinedOutput(); err != nil {
			return fmt.Errorf("copying template %s: %s: %w", opts.QCOW, string(out), err)
		}
		if opts.Disk != "" {
			// Grow to the requested size (shrinking is refused by qemu-img).
			if out, err := exec.Command(qemuImgPath, "resize", diskPath, diskSize).CombinedOutput(); err != nil {
				return fmt.Errorf("resizing disk to %s: %s: %w", diskSize, string(out), err)
			}
		}
	default:
		if out, err := exec.Command(qemuImgPath, "create", "-f", "qcow2", diskPath, diskSize).CombinedOutput(); err != nil {
			return fmt.Errorf("creating disk: %s: %w", string(out), err)
		}
	}

	// Resolve ISO
	var isoPath string
	var hasISO bool
	if opts.ISO != "" {
		isoPath = opts.ISO
		hasISO = true
	}

	// VNC port: from a hash of the name for stability, but never one that
	// another VM has. SSH would then reach whichever of the two runs.
	displayMu.Lock()
	defer displayMu.Unlock()
	vncDisplay, err := freeDisplay(name)
	if err != nil {
		return err
	}
	vncPort := 5900 + vncDisplay
	sshPort := 2200 + vncDisplay // host port forwarded to guest :22

	// An explicit local-only launch must not expose an unauthenticated VNC
	// console on the user's tailnet merely because Tailscale is installed.
	tailscaleIP := "127.0.0.1"
	if !opts.Loopback {
		if ip, err := tailscaleIPv4(); err == nil {
			tailscaleIP = ip
		}
	}

	// QMP monitor socket — lets `corral screenshot` (and anything else that
	// wants programmatic monitor access) talk to the VM without a VNC client.
	qmpSocket := filepath.Join(vmDir, "qmp.sock")

	// Serial console log. The guest's ttyS0 is written to a file next to the
	// VM's other state, so a boot that never reaches SSH still leaves evidence
	// — the panic, the dracut emergency shell, the failed unit. `-display
	// none` means nobody is watching the console otherwise, and a CI job that
	// only reports "SSH never answered" wastes the run.
	//
	// The guest also needs a console=ttyS0 kernel argument to write there;
	// pkg/vmtest passes one at install time.
	serialLog := filepath.Join(vmDir, "serial.log")

	var serialSocket string
	if serialConsoleEnabled() && serialSocketFits(name) {
		serialSocket = serialSocketPath(name)
	}

	var uefiCode, uefiVars string
	firmware := "bios"
	if opts.UEFI {
		var code, varsTmpl string
		var err error
		if opts.SecureBoot {
			code, varsTmpl, err = FindSecureBootFirmware()
		} else {
			code, varsTmpl, err = FindUEFIFirmwareForArch(arch)
		}
		if err != nil {
			return fmt.Errorf("UEFI requested: %w", err)
		}
		uefiCode = code
		firmware = "uefi"
		if varsTmpl != "" {
			vmVarsPath := filepath.Join(vmDir, "vars.fd")
			// Secure Boot replaces old variables, which may have no keys.
			if _, err := os.Stat(vmVarsPath); os.IsNotExist(err) || opts.SecureBoot {
				if err := copyFile(varsTmpl, vmVarsPath); err != nil {
					return fmt.Errorf("copying UEFI vars template: %w", err)
				}
			}
			uefiVars = vmVarsPath
		}
	}

	// Vsock: per-VM CID + keypair, args add vhost-vsock-pci + SMBIOS credentials
	var vsockCID uint32
	var vsockArgs []string
	if opts.Vsock {
		vsockCID = VsockCID(name, opts.VsockCID)
		// Best-effort modprobe like iso-e2e.sh
		if _, err := os.Stat("/dev/vhost-vsock"); err != nil {
			_ = exec.Command("modprobe", "vhost_vsock").Run()
			_ = exec.Command("sudo", "-n", "modprobe", "vhost_vsock").Run()
		}
		if ok, reason := VsockHostAvailable(); !ok {
			return fmt.Errorf("vsock requested but not available: %s (install socat with vsock, ensure /dev/vhost-vsock is writable, and install ssh-keygen)", reason)
		}
		if _, err := EnsureVsockKey(name); err != nil {
			return fmt.Errorf("preparing vsock key: %w", err)
		}
		if args, err := VsockArgs(name, vsockCID); err != nil {
			return err
		} else {
			vsockArgs = args
		}
	}

	// TPM: per-VM swtpm state dir + device args
	var tpmArgs []string
	if opts.TPM {
		if ok, reason := TPMHostAvailable(); !ok {
			return fmt.Errorf("tpm requested but not available: %s", reason)
		}
		if err := EnsureTPMDir(name, false); err != nil {
			return fmt.Errorf("preparing TPM dir: %w", err)
		}
		tpmArgs = TPMArgs(name)
	}

	// Systemd unit
	acceleration := hostAccelerator(arch)
	unitOpts := generateUnitOpts{
		Name:         name,
		QemuPath:     qemuPath,
		Arch:         arch,
		Acceleration: acceleration,
		Mem:          mem,
		CPU:          cpu,
		DiskPath:     diskPath,
		ISOPath:      isoPath,
		HasISO:       hasISO,
		TailscaleIP:  tailscaleIP,
		VncDisplay:   vncDisplay,
		SSHPort:      sshPort,
		QMPSocket:    qmpSocket,
		SerialLog:    serialLog,
		SerialSocket: serialSocket,
		UEFICode:     uefiCode,
		UEFIVars:     uefiVars,
		SecureBoot:   opts.SecureBoot,
		VsockCID:     vsockCID,
		VsockArgs:    vsockArgs,
		TPMArgs:      tpmArgs,
		GPU:          gpu,
		TwoMonitors:  twoMonitors,
	}
	unit, err := generateUnit(unitOpts)
	if err != nil {
		return err
	}

	// Recorded next to the VM's state, so it can be started without a systemd
	// user session — a CI runner has none (see direct.go).
	command := launchCommand{Binary: qemuPath, Args: qemuArgs(unitOpts)}
	if err := writeLaunchCommand(vmDir, command.Binary, command.Args); err != nil {
		return fmt.Errorf("recording the QEMU command: %w", err)
	}
	if err := rebaseHardware(name, command, cpu, mem); err != nil {
		return fmt.Errorf("updating the settings of the VM that was there: %w", err)
	}

	unitPath := filepath.Join(systemdUserDir(), "corral-"+name+".service")
	if err := os.MkdirAll(systemdUserDir(), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath, []byte(unit), 0644); err != nil {
		return fmt.Errorf("writing unit file: %w", err)
	}

	// Reload systemd
	systemctlRun("daemon-reload")

	// Save metadata
	meta := map[string]any{
		"name":         name,
		"cpu":          cpu,
		"memory":       mem,
		"disk_size":    diskSize,
		"vnc_port":     vncPort,
		"vnc_display":  vncDisplay,
		"ssh_port":     sshPort,
		"tailscale_ip": tailscaleIP,
		"iso":          isoPath,
		"has_iso":      hasISO,
		"serial_log":   serialLog,
		"firmware":     firmware,
		"secure_boot":  opts.SecureBoot,
		"architecture": arch,
		"acceleration": acceleration,
		"vsock":        opts.Vsock,
		"vsock_cid":    vsockCID,
		"tpm":          opts.TPM,

		"serial_console": serialSocket != "",
		"gpu":            gpu,
		"two_monitors":   twoMonitors,
	}
	data, _ := json.MarshalIndent(meta, "", "  ")
	os.WriteFile(filepath.Join(vmDir, "metadata.json"), data, 0644)

	fmt.Fprintf(os.Stderr, "VM %q created.\n", name)
	fmt.Fprintf(os.Stderr, "  Start:   corral start %s\n", name)
	if !gpu {
		fmt.Fprintf(os.Stderr, "  VNC:     vnc://%s:%d\n", tailscaleIP, vncPort)
	}
	fmt.Fprintf(os.Stderr, "  SSH:     corral ssh %s  (forwarded %s:%d → guest :22)\n", name, tailscaleIP, sshPort)
	return nil
}

// Start starts a QEMU VM: through systemd where there is a user session, and
// as a detached process where there is not.
func Start(name string) error {
	if err := CheckVMName(name); err != nil {
		return err
	}
	// TPM daemon must be up before QEMU tries to connect to its socket.
	if meta, err := readMetadata(name); err == nil && meta.TPM {
		if err := EnsureTPMDir(name, true); err != nil {
			return err
		}
		if err := StartSwtpm(name); err != nil {
			return err
		}
	}
	if err := applyHardware(name); err != nil {
		return err
	}
	if !userSystemd() {
		// No unit can run here, so the VM's own state directory is what says
		// whether it exists.
		if !Exists(name) {
			return fmt.Errorf("VM %q does not exist", name)
		}
		return startDirect(name)
	}
	svc := "corral-" + name
	unitPath := filepath.Join(systemdUserDir(), svc+".service")
	if _, err := os.Stat(unitPath); err != nil {
		return fmt.Errorf("VM %q does not exist", name)
	}

	out, _ := systemctlRun("is-active", svc)
	if strings.TrimSpace(string(out)) == "active" {
		fmt.Fprintf(os.Stderr, "VM %q is already running.\n", name)
		return nil
	}

	if out, err := systemctlRun("start", svc); err != nil {
		return fmt.Errorf("starting VM: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if err := waitForMonitor(name, unitPath); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "VM %q started.\n", name)

	// Show VNC info
	if meta, err := readMetadata(name); err == nil && !meta.GPU {
		fmt.Fprintf(os.Stderr, "  VNC: vnc://%s:%d\n", meta.Tailscale, meta.VncPort)
	}
	return nil
}

// monitorWait is how long Start gives QEMU to open its monitor.
var monitorWait = 5 * time.Second

// waitForMonitor waits until QEMU answers. systemd says that the unit started
// as soon as the process exists, and a pause or a USB device right after that
// would find no monitor. A slow QEMU is not an error; one that ended is.
func waitForMonitor(name, unitPath string) error {
	socket := filepath.Join(VMHome(), name, "qmp.sock")
	if unit, err := os.ReadFile(unitPath); err != nil || !strings.Contains(string(unit), socket) {
		return nil // An older unit has no monitor to wait for.
	}
	for end := time.Now().Add(monitorWait); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if conn, err := net.Dial("unix", socket); err == nil {
			return conn.Close()
		}
		out, _ := systemctlRun("is-active", "corral-"+name)
		if state := strings.TrimSpace(string(out)); state == "failed" || state == "inactive" {
			return fmt.Errorf("QEMU ended right after the start. See: journalctl --user -u corral-%s", name)
		}
	}
	return nil
}

// Stop stops a QEMU VM, whichever way it was started.
func Stop(name string) error {
	if err := CheckVMName(name); err != nil {
		return err
	}
	if _, alive := directPID(name); alive || !userSystemd() {
		if err := stopDirect(name); err != nil {
			return err
		}
		_ = StopSwtpm(name)
		fmt.Fprintf(os.Stderr, "VM %q stopped.\n", name)
		return nil
	}
	svc := "corral-" + name
	if out, err := systemctlRun("stop", svc); err != nil {
		return fmt.Errorf("stopping VM: %w: %s", err, strings.TrimSpace(string(out)))
	}
	_ = StopSwtpm(name)
	fmt.Fprintf(os.Stderr, "VM %q stopped.\n", name)
	return nil
}

// Delete removes a QEMU VM and its files.
func Delete(name string) error {
	if err := CheckVMName(name); err != nil {
		return err
	}
	// A directly started VM has no unit to stop, and leaving the process
	// running while its disk is deleted is the worst of both.
	if err := stopDirect(name); err != nil {
		return err
	}
	svc := "corral-" + name
	stopOut, stopErr := systemctlRun("stop", svc)
	// Stop fails for a unit that systemd does not know, which is fine here.
	if state, _ := systemctlRun("is-active", svc); stopErr != nil && strings.TrimSpace(string(state)) == "active" {
		return fmt.Errorf("VM %s is still running, so it was not deleted: %w: %s", name, stopErr, strings.TrimSpace(string(stopOut)))
	}
	if err := StopSwtpm(name); err != nil {
		return fmt.Errorf("stopping the TPM of %s: %w", name, err)
	}
	systemctlRun("disable", svc)

	unitPath := filepath.Join(systemdUserDir(), svc+".service")
	unitErr := os.Remove(unitPath)
	if errors.Is(unitErr, os.ErrNotExist) {
		unitErr = nil
	}
	systemctlRun("daemon-reload")
	if err := errors.Join(unitErr, os.RemoveAll(filepath.Join(VMHome(), name))); err != nil {
		return fmt.Errorf("deleting VM %s: %w", name, err)
	}

	fmt.Fprintf(os.Stderr, "VM %q deleted.\n", name)
	return nil
}

// Info returns VM metadata.
func Info(name string) ([]byte, error) {
	if err := CheckVMName(name); err != nil {
		return nil, err
	}
	metaFile := filepath.Join(VMHome(), name, "metadata.json")
	return os.ReadFile(metaFile)
}

// SSH opens an SSH session to a QEMU VM. The guest's port 22 is forwarded
// to a host port (bound on the host's Tailscale IP) via QEMU user networking.
// localForwards are raw ssh -L specs ([bind_address:]port:host:hostport),
// passed straight through to the ssh client.
func SSH(name, username, identityFile, command string, port int, password string, localForwards []string) error {
	meta, err := readMetadata(name)
	if err != nil {
		return fmt.Errorf("VM %q not found: %w", name, err)
	}

	host := meta.Tailscale
	if host == "" {
		host = "127.0.0.1"
	}

	// Default to the forwarded SSH port; -p overrides
	if port == 22 || port == 0 {
		if meta.SSHPort == 0 {
			return fmt.Errorf("VM %q has no forwarded SSH port — recreate it with this corral version", name)
		}
		port = meta.SSHPort
	}

	sshBin, _ := exec.LookPath("ssh")
	if sshBin == "" {
		return fmt.Errorf("ssh not found in PATH")
	}

	args := sshArgs(username, identityFile, command, port, host, localForwards)

	if password != "" {
		return shell.RunWithSSHPass(password, sshBin, args...)
	}

	cmd := exec.Command(sshBin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// sshArgs builds the ssh(1) argv SSH execs, factored out for unit testing —
// the exec itself is a real interactive process, not mockable.
func sshArgs(username, identityFile, command string, port int, host string, localForwards []string) []string {
	args := []string{
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-p", fmt.Sprintf("%d", port),
	}
	if identityFile != "" {
		args = append(args, "-i", identityFile)
	}
	for _, fwd := range localForwards {
		args = append(args, "-L", fwd)
	}
	args = append(args, fmt.Sprintf("%s@%s", username, host))
	if command != "" {
		args = append(args, command)
	}
	return args
}

// WaitSSH polls the VM's forwarded SSH port until a non-interactive login
// succeeds or timeout elapses. Unlike SSH() it tolerates the 127.0.0.1
// fallback host — CI runners have no tailnet, and the hostfwd is bound to
// loopback there, which is exactly where we probe. Returns nil as soon as
// `ssh user@host true` exits 0.
func WaitSSH(name, username string, timeout time.Duration) error {
	meta, err := readMetadata(name)
	if err != nil {
		return fmt.Errorf("VM %q not found: %w", name, err)
	}
	if meta.SSHPort == 0 {
		return fmt.Errorf("VM %q has no forwarded SSH port — recreate it with this corral version", name)
	}
	host := meta.Tailscale
	if host == "" {
		host = "127.0.0.1"
	}
	sshBin, _ := exec.LookPath("ssh")
	if sshBin == "" {
		return fmt.Errorf("ssh not found in PATH")
	}

	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		probe := exec.Command(sshBin,
			"-o", "BatchMode=yes",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-o", "ConnectTimeout=5",
			"-p", fmt.Sprintf("%d", meta.SSHPort),
			fmt.Sprintf("%s@%s", username, host),
			"true")
		if out, err := probe.CombinedOutput(); err == nil {
			fmt.Fprintf(os.Stderr, "VM %q is reachable over SSH (%s@%s:%d).\n", name, username, host, meta.SSHPort)
			return nil
		} else {
			lastErr = fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
		}
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("VM %q not SSH-reachable within %s (last error: %v)", name, timeout, lastErr)
}

// vmMetadata is the on-disk metadata.json schema.
type vmMetadata struct {
	Name         string          `json:"name"`
	CPU          int             `json:"cpu"`
	Memory       string          `json:"memory"`
	Disk         string          `json:"disk_size"`
	VncPort      int             `json:"vnc_port"`
	SSHPort      int             `json:"ssh_port"`
	Tailscale    string          `json:"tailscale_ip"`
	SerialLog    string          `json:"serial_log"`
	Firmware     string          `json:"firmware,omitempty"`
	Arch         types.GuestArch `json:"architecture,omitempty"`
	Acceleration string          `json:"acceleration,omitempty"`
	Status       string          `json:"status,omitempty"`
	VsockCID     uint32          `json:"vsock_cid,omitempty"`
	Vsock        bool            `json:"vsock,omitempty"`
	TPM          bool            `json:"tpm,omitempty"`
	SecureBoot   bool            `json:"secure_boot,omitempty"`

	SerialConsole bool `json:"serial_console,omitempty"`
	GPU           bool `json:"gpu,omitempty"`
	TwoMonitors   bool `json:"two_monitors,omitempty"`
}

// readMetadata parses the VM metadata.json file.
func readMetadata(name string) (vmMetadata, error) {
	var meta vmMetadata
	data, err := os.ReadFile(filepath.Join(VMHome(), name, "metadata.json"))
	if err != nil {
		return meta, err
	}
	if json.Unmarshal(data, &meta) != nil {
		return meta, fmt.Errorf("invalid metadata")
	}
	return meta, nil
}

// VNCAddr returns the host:port a VM's VNC server listens on (the host's
// Tailscale IP — QEMU binds there, never 0.0.0.0). Used by the web UI's
// websocket bridge to serve a local VM's console in the browser (#91).
func VNCAddr(name string) (string, error) {
	if err := CheckVMName(name); err != nil {
		return "", err
	}
	meta, err := readMetadata(name)
	if err != nil {
		return "", err
	}
	if meta.VncPort == 0 || meta.GPU {
		return "", fmt.Errorf("VM %q has no VNC port", name)
	}
	host := meta.Tailscale
	if host == "" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("%s:%d", host, meta.VncPort), nil
}

// Available reports whether this host can run local VMs (QEMU binaries
// found). The web UI gates its "create on this host" target on it (#91).
func Available() bool {
	_, _, err := findQEMU("")
	return err == nil
}

// Viewer launches VNC viewer.
func Viewer(name string) error {
	meta, err := readMetadata(name)
	if err != nil {
		return err
	}

	if meta.GPU {
		return fmt.Errorf("VM %q has 3D graphics and no VNC port", name)
	}

	vncURL := fmt.Sprintf("vnc://%s:%d", meta.Tailscale, meta.VncPort)

	xdg, _ := exec.LookPath("xdg-open")
	if xdg != "" {
		exec.Command(xdg, vncURL).Start()
		fmt.Fprintf(os.Stderr, "VNC viewer launched: %s\n", vncURL)
		return nil
	}

	// Fallback: flatpak virt-viewer
	flatpak, _ := exec.LookPath("flatpak")
	if flatpak != "" {
		exec.Command(flatpak, "run", "org.virt_manager.virt-viewer", vncURL).Start()
		fmt.Fprintf(os.Stderr, "VNC viewer launched: %s\n", vncURL)
		return nil
	}

	fmt.Fprintf(os.Stderr, "Open VNC manually: %s\n", vncURL)
	return nil
}

// Logs tails the systemd journal for a VM.
func Logs(name string) error {
	svc := "corral-" + name
	cmd := exec.Command("journalctl", "--user", "-u", svc, "-n", "50", "-f")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// LogsSerial prints the guest serial console log. tail==0 prints all; else last N lines.
// Falls back to reporting the missing-log error that tells how to recreate the VM.
func LogsSerial(name string, tail int) error {
	data, err := SerialLog(name)
	if err != nil {
		return err
	}
	text := string(data)
	if tail > 0 {
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if len(lines) > tail {
			lines = lines[len(lines)-tail:]
		}
		text = strings.Join(lines, "\n") + "\n"
	}
	_, _ = os.Stdout.WriteString(text)
	return nil
}

// SSHViaVsock opens an SSH session via AF_VSOCK using the per-VM keypair.
// This is the fallback transport for live ISO / published-media guests whose
// TCP sshd is disabled and which instead listen via systemd-ssh-generator's
// AF_VSOCK listener (tuna-os/tunaos iso-e2e.sh setup_vsock).
func SSHViaVsock(name, username, command string) error {
	meta, err := readMetadata(name)
	if err != nil {
		return fmt.Errorf("VM %q not found: %w", name, err)
	}
	if !meta.Vsock {
		return fmt.Errorf("VM %q has no vsock — create with --vsock (or --vsock-cid)", name)
	}
	sshBin, _ := exec.LookPath("ssh")
	if sshBin == "" {
		return fmt.Errorf("ssh not found in PATH")
	}
	// Build vsock ProxyCommand args; VsockSSHArgs returns [ -i key -o ... user@host ]
	vsockArgs, err := VsockSSHArgs(name, meta.VsockCID, username)
	if err != nil {
		return err
	}
	// Append command if given.
	if command != "" {
		vsockArgs = append(vsockArgs, command)
	}
	cmd := exec.Command(sshBin, vsockArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func resolveGuestArch(arch types.GuestArch) (types.GuestArch, error) {
	if arch == "" {
		arch = types.GuestArch(runtime.GOARCH)
	}
	if err := arch.Validate(); err != nil {
		return "", err
	}
	return arch, nil
}

func qemuSystemBinary(arch types.GuestArch) string {
	switch arch {
	case "":
		return qemuSystemBinary(types.GuestArch(runtime.GOARCH))
	case types.ArchAMD64:
		return "qemu-system-x86_64"
	case types.ArchARM64:
		return "qemu-system-aarch64"
	default:
		return ""
	}
}

func findQEMU(arch types.GuestArch) (qemu, qemuImg string, err error) {
	arch, err = resolveGuestArch(arch)
	if err != nil {
		return "", "", err
	}
	qemuBin := qemuSystemBinary(arch)
	// PATH first — covers any install location (and lets tests inject fakes).
	if q, e1 := exec.LookPath(qemuBin); e1 == nil {
		if qi, e2 := exec.LookPath("qemu-img"); e2 == nil {
			return q, qi, nil
		}
	}
	// Fall back to known install locations not always on PATH.
	for _, base := range []string{
		"/home/linuxbrew/.linuxbrew/bin",
		"/usr/bin",
		"/usr/local/bin",
		"/opt/homebrew/bin",
	} {
		qemuPath := filepath.Join(base, qemuBin)
		qemuImgPath := filepath.Join(base, "qemu-img")
		if q, e := exec.LookPath(qemuPath); e == nil {
			if qi, e := exec.LookPath(qemuImgPath); e == nil {
				return q, qi, nil
			}
		}
	}
	return "", "", fmt.Errorf("%s and qemu-img not found for %s guest (install QEMU)", qemuBin, arch)
}

func tailscaleIPv4() (string, error) {
	out, err := exec.Command("tailscale", "ip", "-4").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func hashDisplay(name string) int {
	h := 0
	for _, c := range name {
		h = (h*31 + int(c)) % 100
	}
	return h
}

// displayMu covers the time from choosing a display to recording it.
var displayMu sync.Mutex

// maxDisplays keeps the SSH ports (2200 up) clear of the VNC ports (5900 up).
const maxDisplays = 1000

// freeDisplay gives the VM its display number: the one it has, else the hash
// of its name, else the next that no other VM recorded.
func freeDisplay(name string) (int, error) {
	if meta, err := readMetadata(name); err == nil && meta.VncPort >= 5900 {
		return meta.VncPort - 5900, nil
	}
	entries, err := os.ReadDir(VMHome())
	if err != nil {
		return 0, err
	}
	used := map[int]bool{}
	for _, entry := range entries {
		if meta, err := readMetadata(entry.Name()); err == nil && entry.Name() != name {
			used[meta.VncPort-5900] = true
		}
	}
	for i := range maxDisplays {
		if display := (hashDisplay(name) + i) % maxDisplays; !used[display] {
			return display, nil
		}
	}
	return 0, fmt.Errorf("no free display number: this host already has %d VMs", maxDisplays)
}

type generateUnitOpts struct {
	Name, QemuPath, Mem, DiskPath, ISOPath, TailscaleIP string
	Arch                                                types.GuestArch
	Acceleration                                        string
	CPU                                                 int
	HasISO                                              bool
	VncDisplay                                          int
	SSHPort                                             int
	QMPSocket                                           string
	SerialLog                                           string
	SerialSocket                                        string
	UEFICode                                            string
	UEFIVars                                            string
	SecureBoot                                          bool
	VsockCID                                            uint32
	VsockArgs                                           []string
	TPMArgs                                             []string
	GPU                                                 bool
	TwoMonitors                                         bool
}

// qemuArgs is the VM's argv, one place. The systemd unit renders it into
// ExecStart and the direct launcher execs it, so a VM started either way is
// the same VM — a second copy of this list would drift the day someone adds a
// device to one of them.
func qemuArgs(opts generateUnitOpts) []string {
	mem := opts.Mem
	if !strings.HasSuffix(mem, "M") && !strings.HasSuffix(mem, "G") {
		mem += "G"
	}

	args := []string{"-name", opts.Name, "-m", mem}
	arch := opts.Arch
	if arch == "" {
		arch = types.GuestArch(runtime.GOARCH)
	}
	acceleration := opts.Acceleration
	if acceleration == "" {
		acceleration = hostAccelerator(arch)
	}
	args = append(args, machineArgs(arch, acceleration, opts.CPU)...)
	if opts.SecureBoot {
		// The firmware protects its variables with system management mode.
		args[len(args)-1] += ",smm=on"
	}
	if opts.GPU {
		args[len(args)-1] += ",memory-backend=mem"
		args = append(args, "-object", sharedMemoryObject(mem))
	}
	args = append(args, "-drive", fmt.Sprintf("file=%s,if=virtio,format=qcow2", opts.DiskPath))
	if !opts.GPU {
		args = append(args, "-vnc", fmt.Sprintf("%s:%d", opts.TailscaleIP, opts.VncDisplay))
	}
	switch {
	case arch == types.ArchARM64:
		card := "virtio-gpu-pci"
		if opts.GPU {
			card = gpuPCI + gpuOptions
		} else if opts.TwoMonitors {
			card += secondOutput
		}
		args = append(args, "-device", card,
			"-device", "qemu-xhci,id=usb,p2=8,p3=8", "-device", "usb-kbd", "-device", "usb-tablet")
	case opts.GPU:
		args = append(args, "-vga", "none", "-device", gpuVGA+gpuOptions)
	case opts.TwoMonitors:
		// -vga cannot say how many monitors the card has.
		args = append(args, "-vga", "none", "-device", "virtio-vga"+secondOutput)
	default:
		args = append(args, "-vga", "virtio")
	}
	args = append(args,
		"-display", "none",
	)

	if opts.UEFICode != "" {
		if opts.SecureBoot {
			// Only the firmware in system management mode may write the flash.
			args = append(args, "-global", "driver=cfi.pflash01,property=secure,value=on")
		}
		args = append(args, "-drive", fmt.Sprintf("if=pflash,format=raw,readonly=on,file=%s", opts.UEFICode))
		if opts.UEFIVars != "" {
			args = append(args, "-drive", fmt.Sprintf("if=pflash,format=raw,file=%s", opts.UEFIVars))
		}
	}

	netdev := "user,id=net0"
	if opts.SSHPort != 0 {
		netdev += fmt.Sprintf(",hostfwd=tcp:%s:%d-:22", opts.TailscaleIP, opts.SSHPort)
	}
	args = append(args,
		"-netdev", netdev,
		"-device", "virtio-net-pci,netdev=net0",
		"-device", "virtio-rng-pci",
	)

	if opts.HasISO && opts.ISOPath != "" {
		if arch == types.ArchARM64 {
			args = append(args, "-device", "virtio-scsi-pci,id=scsi0",
				"-drive", fmt.Sprintf("file=%s,if=none,id=cdrom,media=cdrom,readonly=on", strings.ReplaceAll(opts.ISOPath, ",", ",,")),
				"-device", "scsi-cd,drive=cdrom,bootindex=1", "-boot", "menu=on")
		} else {
			args = append(args, "-cdrom", opts.ISOPath, "-boot", "once=d,menu=on")
		}
	}
	if opts.QMPSocket != "" {
		// server,nowait: QEMU listens and accepts connect/disconnect any
		// number of times over the VM's life, rather than requiring a client
		// at startup.
		args = append(args, "-qmp", "unix:"+opts.QMPSocket+",server,nowait")
	}
	if opts.SerialLog != "" {
		// append=on: a restart adds to the log rather than truncating it, so
		// the record of a failed first boot survives the retry that follows.
		chardev := serialLogChardev(opts.SerialLog)
		if opts.SerialSocket != "" {
			// The same log, also while nothing is connected to the socket.
			chardev = fmt.Sprintf("socket,id=serial0,path=%s,server=on,wait=off,logfile=%s,logappend=on",
				opts.SerialSocket, opts.SerialLog)
		}
		args = append(args, "-chardev", chardev, "-serial", "chardev:serial0")
	}
	if len(opts.VsockArgs) > 0 {
		args = append(args, opts.VsockArgs...)
	}
	if len(opts.TPMArgs) > 0 {
		args = append(args, opts.TPMArgs...)
	}
	return args
}

// Check the caller's actual device access, not mere node presence. A fresh
// desktop account may not yet belong to kvm; choose and record TCG explicitly.
func hostAccelerator(arch types.GuestArch) string {
	hasKVM := false
	if runtime.GOOS == "linux" && (arch == "" || string(arch) == runtime.GOARCH) {
		hasKVM = kvmDeviceAccessible("/dev/kvm")
	}
	return acceleratorFor(runtime.GOOS, runtime.GOARCH, arch, hasKVM)
}

func kvmDeviceAccessible(path string) bool {
	device, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	return device.Close() == nil
}

// Hardware acceleration is valid only when guest and host instruction sets
// match. Cross-architecture guests deliberately use TCG and its emulated CPU.
func acceleratorFor(goos, hostArch string, guestArch types.GuestArch, hasKVM bool) string {
	if guestArch == "" {
		guestArch = types.GuestArch(hostArch)
	}
	if string(guestArch) == hostArch {
		if goos == "darwin" {
			return "hvf"
		}
		if goos == "linux" && hasKVM {
			return "kvm"
		}
	}
	return "tcg"
}

func machineArgs(arch types.GuestArch, acceleration string, cpu int) []string {
	machine := "q35"
	if arch == types.ArchARM64 {
		machine = "virt"
	}
	model := "max"
	if acceleration == "kvm" || acceleration == "hvf" {
		model = "host"
	}
	return []string{"-cpu", model, "-smp", fmt.Sprintf("%d", cpu),
		"-machine", machine + ",accel=" + acceleration}
}

func accelArgs(cpu int, arch types.GuestArch) []string {
	if arch == "" {
		arch = types.GuestArch(runtime.GOARCH)
	}
	return machineArgs(arch, hostAccelerator(arch), cpu)
}

// accelArgsFor is the platform matrix used by the recorded runtime command.
func accelArgsFor(goos, hostArch string, guestArch types.GuestArch, hasKVM bool, cpu int) []string {
	if guestArch == "" {
		guestArch = types.GuestArch(hostArch)
	}
	return machineArgs(guestArch, acceleratorFor(goos, hostArch, guestArch, hasKVM), cpu)
}

// generateUnit renders the VM's systemd unit. Paths and sizes come from the
// request, so every argument is quoted, and one that would end the line, and
// with it start a new directive, is refused.
func generateUnit(opts generateUnitOpts) (string, error) {
	return renderUnit(opts.Name, opts.QemuPath, qemuArgs(opts))
}

func renderUnit(name, binary string, qemuArgs []string) (string, error) {
	args := append([]string{binary}, qemuArgs...)
	for i, arg := range args {
		if strings.ContainsFunc(arg, unicode.IsControl) {
			return "", fmt.Errorf("%q has a control character, which a VM's settings cannot hold", arg)
		}
		args[i] = unitArg(arg)
	}
	return fmt.Sprintf(`[Unit]
Description=TailVM: %s
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=no
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=default.target
`, name, strings.Join(args, " ")), nil
}

// plainUnitArg matches what systemd takes literally without quotes.
var plainUnitArg = regexp.MustCompile(`^[A-Za-z0-9_./:,=+@-]+$`)

// unitArg quotes one argument for ExecStart (systemd.service, "Command lines").
func unitArg(arg string) string {
	if plainUnitArg.MatchString(arg) {
		return arg
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(arg) + `"`
}

// standaloneFormats are the template formats accepted: raw cannot name
// another file, and qcow2 is checked for a backing file and a data file.
// Other formats (vmdk extents, vhdx parents, ...) can point at other files
// in shapes this check does not read, so they are refused.
var standaloneFormats = map[string]bool{"qcow2": true, "raw": true}

// checkStandaloneImage refuses an image that points at another file (a backing
// file or an external data file) before it is converted, and returns its
// format so the conversion does not probe it again.
func checkStandaloneImage(qemuImgPath, image string) (string, error) {
	out, err := exec.Command(qemuImgPath, "info", "--output=json", image).Output()
	if err != nil {
		return "", fmt.Errorf("inspecting template %s: %w", image, err)
	}
	return RefuseLinkedImage(image, out)
}

// RefuseLinkedImage reads the output of `qemu-img info --output=json` for
// image. It returns the image's format, or an error when the image is not a
// self-contained qcow2 or raw file.
func RefuseLinkedImage(image string, info []byte) (string, error) {
	var m map[string]any
	if err := json.Unmarshal(info, &m); err != nil {
		return "", fmt.Errorf("inspecting template %s: %w", image, err)
	}
	format, _ := m["format"].(string)
	if !standaloneFormats[format] {
		return "", fmt.Errorf("template %s is %q; convert it to qcow2 or raw first", image, format)
	}
	if _, ok := m["backing-filename"]; ok {
		return "", fmt.Errorf("template %s has a backing file; flatten it first", image)
	}
	if _, ok := m["full-backing-filename"]; ok {
		return "", fmt.Errorf("template %s has a backing file; flatten it first", image)
	}
	if fs, ok := m["format-specific"].(map[string]any); ok {
		if d, ok := fs["data"].(map[string]any); ok {
			if _, ok := d["data-file"]; ok {
				return "", fmt.Errorf("template %s has an external data file; flatten it first", image)
			}
		}
	}
	return format, nil
}
