package qemu

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/tuna-os/corral/pkg/types"
)

// Hardware is what a person can change about a local VM after its creation.
//
// Create records one QEMU command. The first change copies it to
// hardware.json as the base, and from then on each start makes the command
// from the base and these settings. So a change to a running VM waits for its
// next start, except for the disc and USB devices, which QEMU changes live.
type Hardware struct {
	CPU    int    `json:"cpu"`
	Memory string `json:"memory"`
	// ISO is the file in the CD drive, or empty.
	ISO string `json:"iso"`
	// BootDisc starts from the disc and not from the disk: a rescue system, or
	// a new installation over an old one.
	BootDisc bool `json:"bootDisc"`
	// Sound plays the guest's sound on this computer.
	Sound bool `json:"sound"`
	// Microphone lets the guest record on this computer. It needs Sound.
	Microphone bool `json:"microphone"`
	// Clipboard connects the guest agent, for the clipboard and for files. The
	// guest needs spice-vdagent, or the SPICE guest tools on Windows.
	Clipboard bool `json:"clipboard"`
	// Printers lets the guest print on the CUPS queues of this computer. See
	// printers.go.
	Printers bool      `json:"printers"`
	Forwards []Forward `json:"forwards"`
	Shares   []Share   `json:"shares"`
	// USB devices go to the VM whenever they are plugged in and it runs.
	USB []USBID `json:"usb"`
}

// Forward passes a port of this computer (loopback only) on to the guest.
type Forward struct {
	Protocol string `json:"protocol"` // tcp or udp
	Host     int    `json:"host"`
	Guest    int    `json:"guest"`
}

// Share is a folder of this computer that the guest can mount, over 9p.
type Share struct {
	Path     string `json:"path"`
	Tag      string `json:"tag"`
	ReadOnly bool   `json:"readOnly"`
}

// USBID names a kind of USB device, as in lsusb.
type USBID struct {
	Vendor  uint16 `json:"vendor"`
	Product uint16 `json:"product"`
	Name    string `json:"name"`
}

func (u USBID) String() string { return fmt.Sprintf("%04x:%04x", u.Vendor, u.Product) }

const hardwareFile = "hardware.json"

type hardwareState struct {
	Base     launchCommand `json:"base"`
	Hardware Hardware      `json:"hardware"`
}

// hardwareMu serializes the changes of hardware.json in this process.
var hardwareMu sync.Mutex

// ErrInvalidHardware is a setting that a VM cannot have.
var ErrInvalidHardware = errors.New("invalid hardware")

func invalidHardware(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidHardware, fmt.Sprintf(format, args...))
}

func readHardware(name string) (hardwareState, error) {
	var state hardwareState
	data, err := os.ReadFile(filepath.Join(VMHome(), name, hardwareFile))
	if err == nil {
		if err := json.Unmarshal(data, &state); err != nil {
			return state, fmt.Errorf("VM %q has an unreadable %s: %w", name, hardwareFile, err)
		}
		return state, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return state, err
	}
	if state.Base, err = readLaunchCommand(name); err != nil {
		return state, err
	}
	meta, err := readMetadata(name)
	if err != nil {
		return state, err
	}
	state.Hardware = Hardware{CPU: meta.CPU, Memory: meta.Memory, ISO: discOf(state.Base.Args)}
	return state, nil
}

// GetHardware returns a VM's settings, and whether some of them wait for the
// next start.
func GetHardware(name string) (hw Hardware, pending bool, err error) {
	if err := CheckVMName(name); err != nil {
		return hw, false, err
	}
	state, err := readHardware(name)
	if err != nil {
		return hw, false, err
	}
	if _, err := os.Stat(filepath.Join(VMHome(), name, hardwareFile)); err != nil || !IsRunning(name) {
		return state.Hardware, false, nil
	}
	now, err := readLaunchCommand(name)
	if err != nil {
		return hw, false, err
	}
	return state.Hardware, !slices.Equal(fixedArgs(composeArgs(filepath.Join(VMHome(), name), state.Base, state.Hardware)), fixedArgs(now.Args)), nil
}

// isOutlet reports the arguments that Corral chooses at each start.
func isOutlet(flag string) bool { return flag == "-display" || flag == "-audiodev" }

// fixedArgs is a command without the parts that QEMU changes while it runs,
// and those that nobody set.
func fixedArgs(args []string) []string {
	var fixed []string
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) && (isDisc(args[i], args[i+1]) || isOutlet(args[i]) || args[i] == "-device" && strings.HasPrefix(args[i+1], "usb-host,")) {
			i++
			continue
		}
		fixed = append(fixed, args[i])
	}
	return fixed
}

var shareTag = regexp.MustCompile(`^[A-Za-z0-9_-]{1,31}$`)

func (h Hardware) validate(sshPort int) error {
	if h.CPU < 1 || h.CPU > 255 {
		return invalidHardware("a VM needs 1 to 255 CPUs, not %d", h.CPU)
	}
	if size, err := types.ParseSize(h.Memory); err != nil || size < 64<<20 {
		return invalidHardware("%q is not an amount of memory", h.Memory)
	}
	if h.ISO != "" && !filepath.IsAbs(h.ISO) {
		return invalidHardware("the disc needs a full path, not %q", h.ISO)
	}
	seen := map[string]bool{fmt.Sprintf("tcp/%d", sshPort): true}
	for _, f := range h.Forwards {
		if f.Protocol != "tcp" && f.Protocol != "udp" {
			return invalidHardware("a port forward is tcp or udp, not %q", f.Protocol)
		}
		if f.Host < 1024 || f.Host > 65535 || f.Guest < 1 || f.Guest > 65535 {
			return invalidHardware("port %d to %d: ports here are 1024 to 65535, and in the guest 1 to 65535", f.Host, f.Guest)
		}
		key := fmt.Sprintf("%s/%d", f.Protocol, f.Host)
		if seen[key] {
			return invalidHardware("port %d is already forwarded", f.Host)
		}
		seen[key] = true
	}
	tags := map[string]bool{}
	for _, s := range h.Shares {
		if err := s.validate(); err != nil {
			return err
		}
		if tags[s.Tag] {
			return invalidHardware("two folders are called %q", s.Tag)
		}
		tags[s.Tag] = true
	}
	ids := map[string]bool{}
	for _, u := range h.USB {
		if u.Vendor == 0 || ids[u.String()] {
			return invalidHardware("USB device %s is not valid here, or is there twice", u)
		}
		ids[u.String()] = true
	}
	return nil
}

// validate refuses the folders that would hand the guest this whole account.
func (s Share) validate() error {
	if !shareTag.MatchString(s.Tag) {
		return invalidHardware("a shared folder's name has letters, digits, - and _ only, not %q", s.Tag)
	}
	if !filepath.IsAbs(s.Path) || strings.ContainsFunc(s.Path, unicode.IsControl) {
		return invalidHardware("%q is not a full path", s.Path)
	}
	real, err := filepath.EvalSymlinks(s.Path)
	if err != nil {
		return invalidHardware("the shared folder: %v", err)
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return invalidHardware("%s is not a folder", s.Path)
	}
	for _, private := range []string{os.Getenv("HOME"), VMHome()} {
		if private == "" {
			continue
		}
		if p, err := filepath.EvalSymlinks(private); err == nil {
			private = p
		}
		if within(real, private) {
			return invalidHardware("%s holds your whole home folder or the VMs; share a folder inside it", s.Path)
		}
	}
	return nil
}

// within reports whether path is dir or inside it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// SetHardware saves a VM's settings. It changes a running VM's disc at once.
func SetHardware(name string, hw Hardware) error {
	if err := CheckVMName(name); err != nil {
		return err
	}
	hardwareMu.Lock()
	defer hardwareMu.Unlock()
	state, err := readHardware(name)
	if err != nil {
		return err
	}
	meta, err := readMetadata(name)
	if err != nil {
		return err
	}
	hw.Memory = plainSize(hw.Memory)
	if err := hw.validate(meta.SSHPort); err != nil {
		return err
	}
	if hw.ISO != state.Hardware.ISO {
		if hw.ISO != "" {
			if info, err := os.Stat(hw.ISO); err != nil || !info.Mode().IsRegular() {
				return invalidHardware("%s is not a disc image", hw.ISO)
			}
		}
		if IsRunning(name) {
			if err := changeDisc(name, hw.ISO); err != nil {
				return err
			}
		}
	}
	state.Hardware = hw
	return writeHardware(name, state)
}

func writeHardware(name string, state hardwareState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(VMHome(), name, hardwareFile), append(data, '\n'))
}

// rebaseHardware gives the settings of a VM that is made again its new command,
// so that the next start does not bring the old one back. What a person added
// stays. The size and the disc are those of the new VM.
func rebaseHardware(name string, base launchCommand, cpu int, memory string) error {
	path := filepath.Join(VMHome(), name, hardwareFile)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	hardwareMu.Lock()
	defer hardwareMu.Unlock()
	state, err := readHardware(name)
	if err != nil {
		// Settings that nobody can read do not outlive the VM.
		return os.Remove(path)
	}
	state.Base = base
	state.Hardware.CPU, state.Hardware.Memory = cpu, memory
	state.Hardware.ISO, state.Hardware.BootDisc = discOf(base.Args), false
	return writeHardware(name, state)
}

// replaceFile writes a file whole or not at all.
func replaceFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// applyHardware makes the command of a stopped VM from its settings. A VM
// that nobody changed keeps the command from its creation, but for the display.
func applyHardware(name string) error {
	vmDir := filepath.Join(VMHome(), name)
	if IsRunning(name) {
		return nil
	}
	if _, err := os.Stat(filepath.Join(vmDir, hardwareFile)); err != nil {
		cmd, err := readLaunchCommand(name)
		if err != nil {
			// A VM of an older Corral has only its unit.
			return nil
		}
		args := withDisplay(cmd.Args, outletsFor(cmd.Binary))
		if slices.Equal(args, cmd.Args) {
			return nil
		}
		return writeCommand(name, cmd.Binary, args)
	}
	hardwareMu.Lock()
	defer hardwareMu.Unlock()
	state, err := readHardware(name)
	if err != nil {
		return err
	}
	hw := state.Hardware
	for _, s := range hw.Shares {
		if err := s.validate(); err != nil {
			return err
		}
	}
	if hw.ISO != "" {
		// A disc image that is gone must not keep the VM from starting.
		if _, err := os.Stat(hw.ISO); err != nil {
			fmt.Fprintf(os.Stderr, "VM %q starts without its disc: %v\n", name, err)
			hw.ISO = ""
		}
	}
	if err := writeCommand(name, state.Base.Binary, composeArgs(vmDir, state.Base, hw)); err != nil {
		return err
	}
	return updateMetadata(name, map[string]any{"cpu": hw.CPU, "memory": hw.Memory, "iso": hw.ISO, "has_iso": hw.ISO != ""})
}

// writeCommand records what a stopped VM runs at its next start.
func writeCommand(name, binary string, args []string) error {
	unit, err := renderUnit(name, binary, args)
	if err != nil {
		return err
	}
	if err := writeLaunchCommand(filepath.Join(VMHome(), name), binary, args); err != nil {
		return err
	}
	unitPath := filepath.Join(systemdUserDir(), "corral-"+name+".service")
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	if userSystemd() {
		if out, err := systemctlRun("daemon-reload"); err != nil {
			return fmt.Errorf("reloading systemd: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func updateMetadata(name string, values map[string]any) error {
	path := filepath.Join(VMHome(), name, "metadata.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	meta := map[string]any{}
	if err := json.Unmarshal(data, &meta); err != nil {
		return err
	}
	for k, v := range values {
		meta[k] = v
	}
	if data, err = json.MarshalIndent(meta, "", "  "); err != nil {
		return err
	}
	return replaceFile(path, data)
}

// ── The command ───────────────────────────────────────────────────

// isDisc reports the arguments that make up the CD drive.
func isDisc(flag, value string) bool {
	return flag == "-cdrom" || flag == "-boot" ||
		flag == "-drive" && strings.Contains(value, ",id=cdrom,") ||
		flag == "-device" && (value == "virtio-scsi-pci,id=scsi0" || strings.HasPrefix(value, "scsi-cd,drive=cdrom"))
}

func discOf(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-cdrom" {
			return args[i+1]
		}
		if args[i] == "-drive" && strings.Contains(args[i+1], ",id=cdrom,") {
			file, _, _ := strings.Cut(strings.TrimPrefix(args[i+1], "file="), ",if=none")
			return strings.ReplaceAll(file, ",,", ",")
		}
	}
	return ""
}

// composeArgs is the base command with the settings put into it. The result
// for the same input is always the same. dir is the folder of the VM.
func composeArgs(dir string, cmd launchCommand, hw Hardware) []string {
	var args []string
	base, out := cmd.Args, outletsFor(cmd.Binary)
	out.gl = hasGPU(base)
	arm, xhci := false, false
	for i := 0; i < len(base); i++ {
		if i+1 >= len(base) || !strings.HasPrefix(base[i], "-") || strings.HasPrefix(base[i+1], "-") {
			args = append(args, base[i])
			continue
		}
		flag, value := base[i], base[i+1]
		i++
		switch {
		case isDisc(flag, value):
			continue
		case flag == "-m" && hw.Memory != "":
			value = hw.Memory
			if !strings.HasSuffix(value, "M") && !strings.HasSuffix(value, "G") {
				value += "G"
			}
		case flag == "-object" && strings.HasPrefix(value, sharedMemory) && hw.Memory != "":
			// It is the whole of the guest's memory, so it follows -m.
			size := hw.Memory
			if !strings.HasSuffix(size, "M") && !strings.HasSuffix(size, "G") {
				size += "G"
			}
			value = sharedMemoryObject(size)
		case flag == "-smp" && hw.CPU > 0:
			value = strconv.Itoa(hw.CPU)
		case flag == "-netdev" && strings.HasPrefix(value, "user,id=net0"):
			for _, f := range hw.Forwards {
				value += fmt.Sprintf(",hostfwd=%s:127.0.0.1:%d-:%d", f.Protocol, f.Host, f.Guest)
			}
			if hw.Printers {
				value += printForward(dir)
			}
		case flag == "-display":
			value = out.display(value, hw.Sound)
		case flag == "-machine":
			arm = strings.HasPrefix(value, "virt,")
		case flag == "-device" && strings.HasPrefix(value, "qemu-xhci"):
			xhci = true
		}
		args = append(args, flag, value)
	}
	if hw.ISO != "" {
		args = append(args, discArgs(arm, hw.BootDisc, hw.ISO)...)
	}
	if !xhci {
		args = append(args, usbControllerArgs()...)
	}
	if hw.Sound {
		args = append(args, out.soundArgs(hw.Microphone)...)
	}
	if hw.Clipboard {
		args = append(args, agentArgs(dir)...)
	}
	for i, s := range hw.Shares {
		value := fmt.Sprintf("local,id=share%d,path=%s,mount_tag=%s,security_model=mapped-xattr", i, strings.ReplaceAll(s.Path, ",", ",,"), s.Tag)
		if s.ReadOnly {
			value += ",readonly=on"
		}
		args = append(args, "-virtfs", value)
	}
	for _, u := range hw.USB {
		// In a sandbox QEMU cannot open the device by itself. See usb_portal.go.
		if !sandboxed() {
			args = append(args, "-device", fmt.Sprintf("usb-host,id=%s,bus=usb.0,vendorid=0x%04x,productid=0x%04x", u.deviceID(), u.Vendor, u.Product))
		}
	}
	return args
}

// usbControllerArgs is a USB 3 controller with room for devices from this
// computer, and a pointer that is where the console's pointer is.
func usbControllerArgs() []string {
	return []string{"-device", "qemu-xhci,id=usb,p2=8,p3=8", "-device", "usb-tablet,bus=usb.0"}
}

func discArgs(arm, first bool, iso string) []string {
	if arm {
		return []string{"-device", "virtio-scsi-pci,id=scsi0",
			"-drive", fmt.Sprintf("file=%s,if=none,id=cdrom,media=cdrom,readonly=on", strings.ReplaceAll(iso, ",", ",,")),
			"-device", "scsi-cd,drive=cdrom,bootindex=1", "-boot", "menu=on"}
	}
	if first {
		// UEFI looks at the number of a device and not at -boot.
		return []string{"-drive", fmt.Sprintf("file=%s,if=none,id=cdrom,media=cdrom,readonly=on", strings.ReplaceAll(iso, ",", ",,")),
			"-device", "ide-cd,drive=cdrom,bootindex=0", "-boot", "menu=on"}
	}
	// The disk first: an empty one falls through to the disc, and a VM that was
	// installed does not boot its installer again.
	return []string{"-cdrom", iso, "-boot", "order=cd,menu=on"}
}

// audioDriver is the sound system that this computer has, or "".
var audioDriver = sync.OnceValue(func() string {
	if runtime.GOOS == "darwin" {
		return "coreaudio"
	}
	// A Flatpak has its PulseAudio socket elsewhere and names it here.
	if os.Getenv("PULSE_SERVER") != "" && qemuHasAudio("pa") {
		return "pa"
	}
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		return ""
	}
	for _, d := range []struct{ driver, socket string }{{"pipewire", "pipewire-0"}, {"pa", "pulse/native"}} {
		if _, err := os.Stat(filepath.Join(run, d.socket)); err == nil && qemuHasAudio(d.driver) {
			return d.driver
		}
	}
	return ""
})

func qemuHasAudio(driver string) bool {
	bin, _, err := findQEMU(types.GuestArch(runtime.GOARCH))
	if err != nil {
		return false
	}
	out, _ := exec.Command(bin, "-audiodev", "help").CombinedOutput()
	return slices.Contains(strings.Fields(string(out)), driver)
}

// ── A running VM ──────────────────────────────────────────────────

// monitor is one connection to a running VM's QMP monitor.
type monitor struct {
	conn   net.Conn
	reader *bufio.Reader
}

func (m monitor) run(command string, args map[string]any) (json.RawMessage, error) {
	return qmpExecute(m.conn, m.reader, command, args)
}

// withQMP runs f with a monitor connection to a running VM.
func withQMP(name string, f func(m monitor) error) error {
	if err := CheckVMName(name); err != nil {
		return err
	}
	conn, reader, err := qmpDial(filepath.Join(VMHome(), name, "qmp.sock"))
	if err != nil {
		return fmt.Errorf("VM %q does not answer. Is it running? %w", name, err)
	}
	defer func() { _ = conn.Close() }()
	return f(monitor{conn, reader})
}

func changeDisc(name, iso string) error {
	return withQMP(name, func(m monitor) error {
		// Its name depends on the machine and on how the drive was made.
		raw, err := m.run("query-block", nil)
		if err != nil {
			return err
		}
		type drive struct {
			Device    string `json:"device"`
			Removable bool   `json:"removable"`
		}
		var drives []drive
		if err := json.Unmarshal(raw, &drives); err != nil {
			return err
		}
		i := slices.IndexFunc(drives, func(d drive) bool {
			return d.Removable && (d.Device == "cdrom" || strings.HasSuffix(d.Device, "-cd0"))
		})
		if i < 0 {
			return fmt.Errorf("VM %q has no CD drive until it starts again", name)
		}
		if iso == "" {
			_, err = m.run("eject", map[string]any{"device": drives[i].Device, "force": true})
		} else {
			_, err = m.run("blockdev-change-medium", map[string]any{"device": drives[i].Device, "filename": iso, "format": "raw"})
		}
		if err != nil {
			return fmt.Errorf("changing the disc: %w", err)
		}
		return nil
	})
}

// Shutdown asks the guest to turn itself off, like a power button.
func Shutdown(name string) error { return qmpSimple(name, "system_powerdown", "shut down") }

// Reset restarts the guest at once, like a reset button.
func Reset(name string) error { return qmpSimple(name, "system_reset", "reset") }

// Paused reports whether a running guest is paused.
func Paused(name string) bool {
	paused := false
	err := withQMP(name, func(m monitor) error {
		raw, err := m.run("query-status", nil)
		var status struct {
			Status string `json:"status"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &status)
		}
		paused = status.Status == "paused"
		return err
	})
	return err == nil && paused
}

// GrowDisk makes a VM's disk larger. The guest must then grow its partition.
func GrowDisk(name, size string) error {
	if err := CheckVMName(name); err != nil {
		return err
	}
	bytes, err := types.ParseSize(size)
	if err != nil {
		return invalidHardware("%q is not a size", size)
	}
	disk := filepath.Join(VMHome(), name, "disk.qcow2")
	_, img, err := findQEMU(types.GuestArch(runtime.GOARCH))
	if err != nil {
		return err
	}
	out, err := exec.Command(img, "info", "-U", "--output=json", disk).Output()
	if err != nil {
		return fmt.Errorf("reading the disk: %w", err)
	}
	var info struct {
		Size int64 `json:"virtual-size"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return err
	}
	if bytes <= info.Size {
		return invalidHardware("the disk already has %d GB, and can only grow", info.Size>>30)
	}
	if IsRunning(name) {
		err = withQMP(name, func(m monitor) error {
			_, err := m.run("block_resize", map[string]any{"device": "virtio0", "size": bytes})
			return err
		})
	} else if msg, failed := exec.Command(img, "resize", disk, strconv.FormatInt(bytes, 10)).CombinedOutput(); failed != nil {
		err = fmt.Errorf("%w: %s", failed, strings.TrimSpace(string(msg)))
	}
	if err != nil {
		return fmt.Errorf("growing the disk: %w", err)
	}
	return updateMetadata(name, map[string]any{"disk_size": plainSize(size)})
}

// PortFree reports whether nothing on this computer listens on a TCP port.
func PortFree(port int) bool {
	l, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	return err == nil && l.Close() == nil
}

// waitGone waits for a device to leave a running VM.
func waitGone(m monitor, id string) error {
	for range 30 {
		ids, err := usbDevicesOf(m)
		if err != nil || !slices.Contains(ids, id) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the guest still uses the device")
}
