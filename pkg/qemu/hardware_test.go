package qemu

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/testenv"
	"github.com/tuna-os/corral/pkg/types"
)

func stubAudio(t *testing.T, driver string) {
	t.Helper()
	original := audioDriver
	audioDriver = func() string { return driver }
	t.Cleanup(func() { audioDriver = original })
}

func stubSandbox(t *testing.T, on bool) {
	t.Helper()
	original := sandboxed
	sandboxed = func() bool { return on }
	t.Cleanup(func() { sandboxed = original })
}

// recordedVM is a stopped VM as Create leaves it, without QEMU.
func recordedVM(t *testing.T, name string, base ...string) string {
	t.Helper()
	dir := directVM(t, name)
	if err := writeLaunchCommand(dir, "qemu", base); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"),
		[]byte(`{"name":"`+name+`","cpu":2,"memory":"4G","disk_size":"20G","ssh_port":2207,"kept":"yes"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

var x86Base = []string{"-name", "vm", "-m", "4G", "-cpu", "max", "-smp", "2", "-machine", "q35,accel=tcg",
	"-netdev", "user,id=net0,hostfwd=tcp:127.0.0.1:2207-:22", "-cdrom", "/old.iso", "-boot", "once=d,menu=on",
	"-qmp", "unix:/q,server,nowait"}

func TestComposeArgs_PutsTheSettingsIntoTheCommand(t *testing.T) {
	stubAudio(t, "pipewire")
	stubSandbox(t, false)
	got := strings.Join(composeArgs("/vm,s/vm", launchCommand{Args: x86Base}, Hardware{
		CPU: 6, Memory: "2048M", ISO: "/new,disc.iso", Sound: true, Clipboard: true,
		Forwards: []Forward{{"udp", 5353, 53}},
		Shares:   []Share{{Path: "/srv/a,b", Tag: "music", ReadOnly: true}},
		USB:      []USBID{{Vendor: 0x46d, Product: 0xc52b}},
	}), " ")
	for _, want := range []string{
		"-m 2048M", "-smp 6", "hostfwd=tcp:127.0.0.1:2207-:22,hostfwd=udp:127.0.0.1:5353-:53",
		"-cdrom /new,disc.iso -boot order=cd,menu=on", "qemu-xhci,id=usb", "usb-tablet,bus=usb.0",
		"-audiodev pipewire,id=sound0", "socket,id=vdagent0,path=/vm,,s/vm/vda.sock,server=on,wait=off", "path=/srv/a,,b,mount_tag=music,security_model=mapped-xattr,readonly=on",
		"usb-host,id=usb-046d-c52b,bus=usb.0,vendorid=0x046d,productid=0xc52b", "-qmp unix:/q,server,nowait",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in\n%s", want, got)
		}
	}
	for _, no := range []string{"old.iso", "once=d"} {
		if strings.Contains(got, no) {
			t.Errorf("%q is still in\n%s", no, got)
		}
	}
}

func TestComposeArgs_IsStable(t *testing.T) {
	stubAudio(t, "pa")
	stubSandbox(t, true)
	for _, arch := range []types.GuestArch{types.ArchAMD64, types.ArchARM64} {
		base := qemuArgs(generateUnitOpts{Name: "vm", Arch: arch, Acceleration: "tcg", Mem: "2G", CPU: 2, HasISO: true, ISOPath: "/a,b.iso", TailscaleIP: "127.0.0.1"})
		if got := discOf(base); got != "/a,b.iso" {
			t.Errorf("%s: disc = %q", arch, got)
		}
		hw := Hardware{CPU: 4, Memory: "3G", ISO: discOf(base), Sound: true, USB: []USBID{{Vendor: 1, Product: 2}}}
		once := composeArgs("/vm", launchCommand{Args: base}, hw)
		if n := strings.Count(strings.Join(once, " "), "qemu-xhci"); n != 1 {
			t.Errorf("%s: %d USB controllers", arch, n)
		}
		if discOf(once) != "/a,b.iso" {
			t.Errorf("%s: the disc is %q after composing", arch, discOf(once))
		}
		if strings.Contains(strings.Join(once, " "), "usb-host") {
			t.Errorf("%s: a sandboxed QEMU cannot open the device by its number", arch)
		}
		if !slices.Equal(once, composeArgs("/vm", launchCommand{Args: base}, hw)) {
			t.Errorf("%s: two results for the same settings", arch)
		}
	}
}

func TestSetHardware_RefusesWhatAVMCannotHave(t *testing.T) {
	dir := recordedVM(t, "vm", x86Base...)
	home := t.TempDir()
	t.Setenv("HOME", home)
	docs := filepath.Join(home, "docs")
	if err := os.Mkdir(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(docs, "up")); err != nil {
		t.Fatal(err)
	}
	ok := Hardware{CPU: 2, Memory: "4Gi"}
	share := func(path string) func(*Hardware) {
		return func(h *Hardware) { h.Shares = []Share{{Path: path, Tag: "x"}} }
	}
	for name, change := range map[string]func(*Hardware){
		"no CPU":           func(h *Hardware) { h.CPU = 0 },
		"memory":           func(h *Hardware) { h.Memory = "lots" },
		"tiny memory":      func(h *Hardware) { h.Memory = "1M" },
		"SSH's port":       func(h *Hardware) { h.Forwards = []Forward{{"tcp", 2207, 80}} },
		"port twice":       func(h *Hardware) { h.Forwards = []Forward{{"tcp", 8080, 80}, {"tcp", 8080, 81}} },
		"privileged port":  func(h *Hardware) { h.Forwards = []Forward{{"tcp", 80, 80}} },
		"protocol":         func(h *Hardware) { h.Forwards = []Forward{{"tcp:1-:1,x", 8080, 80}} },
		"home":             share(home),
		"above home":       share("/"),
		"link to home":     share(filepath.Join(docs, "up")),
		"the VMs":          share(filepath.Dir(dir)),
		"missing folder":   share(filepath.Join(home, "none")),
		"relative folder":  share("docs"),
		"tag with a comma": func(h *Hardware) { h.Shares = []Share{{Path: docs, Tag: "a,b"}} },
		"disc is a folder": func(h *Hardware) { h.ISO = docs },
		"relative disc":    func(h *Hardware) { h.ISO = "a.iso" },
		"USB twice":        func(h *Hardware) { h.USB = []USBID{{1, 2, ""}, {1, 2, ""}} },
	} {
		hw := ok
		change(&hw)
		if err := SetHardware("vm", hw); !errors.Is(err, ErrInvalidHardware) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, hardwareFile)); err == nil {
		t.Error("a refused setting was saved")
	}
	ok.Shares = []Share{{Path: docs, Tag: "docs"}}
	if err := SetHardware("vm", ok); err != nil {
		t.Fatal(err)
	}
	if err := applyHardware("vm"); err != nil {
		t.Fatal(err)
	}
	command, err := readLaunchCommand("vm")
	if err != nil || !slices.Contains(command.Args, "4G") {
		t.Errorf("command = %v, %v", command.Args, err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if !strings.Contains(string(data), `"kept": "yes"`) {
		t.Errorf("other metadata was lost: %s", data)
	}
}

func TestApplyHardware_LeavesAnUnchangedVMAlone(t *testing.T) {
	recordedVM(t, "vm", x86Base...)
	if err := applyHardware("vm"); err != nil {
		t.Fatal(err)
	}
	command, err := readLaunchCommand("vm")
	if err != nil || !slices.Equal(command.Args, x86Base) {
		t.Errorf("command = %v, %v", command.Args, err)
	}
}

func fakeUSB(t *testing.T, devices map[string]map[string]string) {
	t.Helper()
	original := usbSysfs
	usbSysfs = t.TempDir()
	t.Cleanup(func() { usbSysfs = original })
	for port, files := range devices {
		dir := filepath.Join(usbSysfs, port)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, value := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestUSBDevices_ListsDevicesWithoutHubs(t *testing.T) {
	fakeUSB(t, map[string]map[string]string{
		"usb1":    {"idVendor": "1d6b", "idProduct": "0002", "bDeviceClass": "09"},
		"1-1":     {"idVendor": "05e3", "idProduct": "0608", "bDeviceClass": "09"},
		"1-1.2":   {"idVendor": "0781", "idProduct": "5583", "bDeviceClass": "00", "manufacturer": "SanDisk", "product": "Ultra Fit"},
		"1-1:1.0": {"bInterfaceClass": "09"},
		"2-3":     {"idVendor": "046d", "idProduct": "c52b", "bDeviceClass": "00"},
	})
	got, err := USBDevices()
	want := []USBDevice{
		{USBID{0x781, 0x5583, "SanDisk Ultra Fit"}, "1-1.2"},
		{USBID{0x46d, 0xc52b, "USB device 046d:c52b"}, "2-3"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v", got, err)
	}
}

// TestHardware_RunningVM drives a real QEMU through every live change.
func TestHardware_RunningVM(t *testing.T) {
	for _, tool := range []string{"qemu-system-x86_64", "qemu-img"} {
		if _, err := exec.LookPath(tool); err != nil {
			testenv.Skip(t, tool, err.Error())
		}
	}
	stubAudio(t, "")
	stubSandbox(t, false)
	dir := directVM(t, "live")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	disc := func(name string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, make([]byte, 1<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first, second := disc("one,1.iso"), disc("two.iso")
	if err := Create(types.CreateOpts{Name: "live", ISO: first, Mem: "128M", CPU: 1, Disk: "1G", Arch: types.ArchAMD64, Loopback: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Delete("live") })
	shared := t.TempDir()
	hw := Hardware{CPU: 2, Memory: "256M", ISO: first, Clipboard: true, Shares: []Share{{Path: shared, Tag: "stuff"}},
		USB: []USBID{{Vendor: 0xdead, Product: 0xbeef}}}
	if err := SetHardware("live", hw); err != nil {
		t.Fatal(err)
	}
	if err := Start("live"); err != nil {
		t.Fatal(err)
	}
	discIn := func() string {
		out := ""
		if err := withQMP("live", func(m monitor) error {
			raw, err := m.run("query-block", nil)
			out = string(raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The socket is there a moment after the process.
	for i := 0; ; i++ {
		if _, err := QMPStatus("live"); err == nil {
			break
		} else if i > 50 {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, pending, err := GetHardware("live"); err != nil || pending {
		t.Errorf("pending = %v, %v right after the start", pending, err)
	}

	hw.ISO = second
	if err := SetHardware("live", hw); err != nil {
		t.Fatal(err)
	}
	if got := discIn(); !strings.Contains(got, "two.iso") {
		t.Errorf("the new disc is not in the drive: %s", got)
	}
	hw.ISO = ""
	if err := SetHardware("live", hw); err != nil {
		t.Fatal(err)
	}
	if got := discIn(); strings.Contains(got, ".iso") {
		t.Errorf("the disc is still in the drive: %s", got)
	}
	if _, pending, _ := GetHardware("live"); pending {
		t.Error("a disc does not need a restart")
	}
	hw.CPU = 3
	if err := SetHardware("live", hw); err != nil {
		t.Fatal(err)
	}
	if _, pending, _ := GetHardware("live"); !pending {
		t.Error("more CPUs need a restart")
	}

	if err := GrowDisk("live", "2G"); err != nil {
		t.Error(err)
	}
	if err := GrowDisk("live", "1G"); !errors.Is(err, ErrInvalidHardware) {
		t.Errorf("shrinking: %v", err)
	}
	if out, err := exec.Command("qemu-img", "info", "-U", "--output=json", filepath.Join(dir, "disk.qcow2")).Output(); err != nil ||
		!strings.Contains(string(out), `"virtual-size": 2147483648`) {
		t.Errorf("disk: %s, %v", out, err)
	}

	// Both displays at the same time, if this QEMU has both.
	if qemuOffers("qemu-system-x86_64", "-display", "dbus") {
		if socket, err := DirectDisplay("live"); err != nil || socket != filepath.Join(dir, "qmp.sock") {
			t.Errorf("direct display: %q, %v", socket, err)
		}
	} else if _, err := DirectDisplay("live"); !errors.Is(err, ErrNoDirectDisplay) {
		t.Errorf("direct display without one: %v", err)
	}
	if addr, err := VNCAddr("live"); err != nil {
		t.Error(err)
	} else if conn, err := net.Dial("tcp", addr); err != nil {
		t.Errorf("VNC: %v", err)
	} else if err := conn.Close(); err != nil {
		t.Error(err)
	}

	if err := Pause("live"); err != nil || !Paused("live") {
		t.Errorf("pause: %v", err)
	}
	if err := Resume("live"); err != nil || Paused("live") {
		t.Errorf("resume: %v", err)
	}

	checkLiveUSB(t)
	if use, err := GetStats("live"); err != nil || use.MemoryBytes == 0 || use.CPUMillis == 0 {
		t.Errorf("stats: %+v, %v", use, err)
	}

	if err := Clone("live", "copy"); err == nil {
		t.Error("cloned a running VM")
	}
	if err := Stop("live"); err != nil {
		t.Fatal(err)
	}
	if state, err := readHardware("live"); err != nil || len(state.Hardware.USB) != 1 {
		t.Errorf("remembered: %v, %v", state.Hardware.USB, err)
	}
	t.Cleanup(func() { _ = Delete("copy") })
	if err := Clone("live", "copy"); err != nil {
		t.Fatal(err)
	}
	copied, _, err := GetHardware("copy")
	if err != nil || copied.CPU != 3 || !copied.Clipboard || len(copied.Shares) != 1 || len(copied.USB) != 0 {
		t.Errorf("the clone has %+v, %v", copied, err)
	}
	if err := Clone("live", "copy"); err == nil {
		t.Error("cloned over another VM")
	}
	if _, err := os.Stat(filepath.Join(VMHome(), "copy", "disk.qcow2")); err != nil {
		t.Errorf("the second clone took the first one's disk: %v", err)
	}
}

// checkLiveUSB changes the USB devices of the running VM "live", which started
// with one that is not plugged in.
func checkLiveUSB(t *testing.T) {
	t.Helper()
	usb := func() []string {
		var ids []string
		if err := withQMP("live", func(m monitor) (err error) { ids, err = usbDevicesOf(m); return }); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got := usb(); !slices.Equal(got, []string{"usb-dead-beef"}) {
		t.Errorf("USB after the start: %v", got)
	}
	if err := DetachUSB("live", USBID{Vendor: 0xdead, Product: 0xbeef}); err != nil {
		t.Fatal(err)
	}
	if got := usb(); len(got) != 0 {
		t.Errorf("USB after detaching: %v", got)
	}
	// A plugged-in device that this account may open.
	fakeUSB(t, map[string]map[string]string{"1-2": {"idVendor": "0781", "idProduct": "5583", "busnum": "1", "devnum": "7"}})
	nodes := usbNodes
	usbNodes = t.TempDir()
	t.Cleanup(func() { usbNodes = nodes })
	stick := USBID{Vendor: 0x781, Product: 0x5583, Name: "Stick"}
	if err := AttachUSB("live", stick); err == nil {
		t.Error("a device without a node was attached")
	}
	if err := os.MkdirAll(filepath.Join(usbNodes, "001"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(usbNodes, "001", "007"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AttachUSB("live", stick); err != nil {
		t.Fatal(err)
	}
	if got := usb(); !slices.Equal(got, []string{"usb-0781-5583"}) {
		t.Errorf("USB after attaching: %v", got)
	}

	// A sandbox passes the device as a descriptor.
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	err = withQMP("live", func(m monitor) error { return m.addUSB(USBID{Vendor: 1, Product: 1}, int(null.Fd())) })
	// QEMU opened the descriptor, and libusb then refused what is not a device.
	if err == nil || !strings.Contains(err.Error(), "failed to open host usb device /dev/fdset/") {
		t.Errorf("a descriptor that is no USB device: %v", err)
	}
}

func TestComposeArgs_GivesTheGuestThePrintersOnlyWhenOn(t *testing.T) {
	stubAudio(t, "pa")
	original := corralBinary
	corralBinary = func() string { return "/opt/my apps/corral" }
	t.Cleanup(func() { corralBinary = original })
	off := composeArgs("/vm,s/vm", launchCommand{Args: x86Base}, Hardware{CPU: 2, Memory: "4G"})
	if got := strings.Join(off, " "); strings.Contains(got, "guestfwd") {
		t.Errorf("printers are off, but %s", got)
	}
	on := strings.Join(composeArgs("/vm,s/vm", launchCommand{Args: x86Base}, Hardware{CPU: 2, Memory: "4G", Printers: true}), " ")
	want := "guestfwd=tcp:10.0.2.100:631-cmd:'/opt/my apps/corral' ipp-forward '/vm,,s/vm/print-jobs'"
	if !strings.Contains(on, "user,id=net0,hostfwd=tcp:127.0.0.1:2207-:22,"+want) {
		t.Errorf("%q is not in\n%s", want, on)
	}
}
