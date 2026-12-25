package qemu

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// USBDevice is a device that is plugged into this computer.
type USBDevice struct {
	USBID
	// Port is where it is, as in "1-4.2": the bus and the ports to it.
	Port string `json:"port"`
}

func (u USBID) deviceID() string { return fmt.Sprintf("usb-%04x-%04x", u.Vendor, u.Product) }

// usbSysfs is where Linux describes the USB devices. Tests change it.
var usbSysfs = "/sys/bus/usb/devices"

// ParseUSBID reads "1050:0407", as lsusb writes it.
func ParseUSBID(s string) (USBID, error) {
	v, p, ok := strings.Cut(s, ":")
	vendor, err1 := strconv.ParseUint(v, 16, 16)
	product, err2 := strconv.ParseUint(p, 16, 16)
	if !ok || err1 != nil || err2 != nil {
		return USBID{}, fmt.Errorf("%q is not a USB device: write vendor and product, such as 1050:0407 (see `corral usb list`)", s)
	}
	return USBID{Vendor: uint16(vendor), Product: uint16(product)}, nil
}

// USBDevices lists the USB devices of this computer, without hubs.
func USBDevices() ([]USBDevice, error) {
	entries, err := os.ReadDir(usbSysfs)
	if errors.Is(err, os.ErrNotExist) {
		return []USBDevice{}, nil // no USB here
	}
	if err != nil {
		return nil, err
	}
	devices := []USBDevice{}
	for _, e := range entries {
		read := func(file string) string {
			data, _ := os.ReadFile(filepath.Join(usbSysfs, e.Name(), file))
			return strings.TrimSpace(string(data))
		}
		// "1-4:1.0" is an interface of 1-4, "usb1" a bus, class 09 a hub.
		if strings.Contains(e.Name(), ":") || !strings.Contains(e.Name(), "-") || read("bDeviceClass") == "09" {
			continue
		}
		vendor, err1 := strconv.ParseUint(read("idVendor"), 16, 16)
		product, err2 := strconv.ParseUint(read("idProduct"), 16, 16)
		if err1 != nil || err2 != nil {
			continue
		}
		id := USBID{Vendor: uint16(vendor), Product: uint16(product)}
		id.Name = strings.TrimSpace(read("manufacturer") + " " + read("product"))
		if id.Name == "" {
			id.Name = "USB device " + id.String()
		}
		devices = append(devices, USBDevice{USBID: id, Port: e.Name()})
	}
	slices.SortFunc(devices, func(a, b USBDevice) int { return strings.Compare(a.Name+a.Port, b.Name+b.Port) })
	return devices, nil
}

// AttachUSB gives a USB device to a VM, and remembers that for later starts.
func AttachUSB(name string, id USBID) error {
	return changeUSB(name, id, true)
}

// DetachUSB gives a USB device back to this computer.
func DetachUSB(name string, id USBID) error {
	return changeUSB(name, id, false)
}

func changeUSB(name string, id USBID, attach bool) error {
	if err := CheckVMName(name); err != nil {
		return err
	}
	hardwareMu.Lock()
	defer hardwareMu.Unlock()
	state, err := readHardware(name)
	if err != nil {
		return err
	}
	if attach {
		if err := usbFree(name, id); err != nil {
			return err
		}
	}
	if IsRunning(name) {
		if err := changeLiveUSB(name, id, attach); err != nil {
			return err
		}
	}
	same := func(u USBID) bool { return u.String() == id.String() }
	state.Hardware.USB = slices.DeleteFunc(state.Hardware.USB, same)
	if attach {
		state.Hardware.USB = append(state.Hardware.USB, id)
	}
	return writeHardware(name, state)
}

// usbFree refuses a device that another running VM has.
func usbFree(name string, id USBID) error {
	vms, err := List()
	if err != nil {
		return err
	}
	for _, vm := range vms {
		if vm.Name == name || !vm.Running {
			continue
		}
		state, err := readHardware(vm.Name)
		if err != nil {
			continue // a VM without a recorded command has no USB devices
		}
		if slices.ContainsFunc(state.Hardware.USB, func(u USBID) bool { return u.String() == id.String() }) {
			return fmt.Errorf("the VM %q uses this device", vm.Name)
		}
	}
	return nil
}

func changeLiveUSB(name string, id USBID, attach bool) error {
	if !attach {
		return withQMP(name, func(m monitor) error {
			ids, err := usbDevicesOf(m)
			if err != nil || !slices.Contains(ids, id.deviceID()) {
				return err
			}
			if _, err := m.run("device_del", map[string]any{"id": id.deviceID()}); err != nil {
				return err
			}
			if err := waitGone(m, id.deviceID()); err != nil {
				return err
			}
			releaseUSB(id)
			return nil
		})
	}
	fd := -1
	if sandboxed() {
		// Before the monitor connection: a person may take a while to answer,
		// and the monitor serves one client at a time.
		var err error
		if fd, err = portalUSB(id); err != nil {
			return err
		}
		defer func() { _ = syscall.Close(fd) }()
	} else if err := usbReadable(id); err != nil {
		return err
	}
	err := withQMP(name, func(m monitor) error { return m.addUSB(id, fd) })
	if err != nil {
		releaseUSB(id)
	}
	return err
}

// addUSB attaches a device: the one that fd has open, or any that QEMU finds.
func (m monitor) addUSB(id USBID, fd int) error {
	ids, err := usbDevicesOf(m)
	if err != nil || slices.Contains(ids, id.deviceID()) {
		return err
	}
	device := map[string]any{"driver": "usb-host", "id": id.deviceID(), "bus": "usb.0"}
	if fd >= 0 {
		// QEMU drops the descriptor when this connection closes, unless a
		// device has it open by then.
		set, err := m.addFD(fd)
		if err != nil {
			return err
		}
		device["hostdevice"] = "/dev/fdset/" + strconv.Itoa(set)
	} else {
		device["vendorid"], device["productid"] = int(id.Vendor), int(id.Product)
	}
	if _, err := m.run("device_add", device); err != nil {
		if strings.Contains(err.Error(), "'usb.0' not found") {
			return errors.New("the VM gets its USB ports when it starts again")
		}
		return fmt.Errorf("attaching the USB device: %w", err)
	}
	return nil
}

// usbDevicesOf lists the ids of the host's devices in a running VM.
func usbDevicesOf(m monitor) ([]string, error) {
	raw, err := m.run("qom-list", map[string]any{"path": "/machine/peripheral"})
	if err != nil {
		return nil, err
	}
	var nodes []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &nodes); err != nil {
		return nil, err
	}
	ids := []string{}
	for _, n := range nodes {
		if n.Type == "child<usb-host>" {
			ids = append(ids, n.Name)
		}
	}
	return ids, nil
}

// usbReadable explains why this account may not open a device. QEMU itself
// says nothing: it waits for a device that it can open.
func usbReadable(id USBID) error {
	f, err := openUSBNode(id)
	if err != nil {
		return err
	}
	return f.Close()
}

// openUSBNode opens the file of a device that is plugged in.
func openUSBNode(id USBID) (*os.File, error) {
	devices, err := USBDevices()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(devices, func(d USBDevice) bool { return d.String() == id.String() })
	if i < 0 {
		return nil, errors.New("the USB device is not plugged in")
	}
	number := func(file string) int {
		data, _ := os.ReadFile(filepath.Join(usbSysfs, devices[i].Port, file))
		n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return n
	}
	node := filepath.Join(usbNodes, fmt.Sprintf("%03d", number("busnum")), fmt.Sprintf("%03d", number("devnum")))
	f, err := os.OpenFile(node, os.O_RDWR, 0)
	if errors.Is(err, os.ErrPermission) {
		return nil, fmt.Errorf("your account may not use this USB device. Allow it with a udev rule, for example: "+
			`SUBSYSTEM=="usb", ATTR{idVendor}=="%04x", ATTR{idProduct}=="%04x", TAG+="uaccess"`, id.Vendor, id.Product)
	}
	return f, err
}

// OpenUSB opens a USB device of this computer for use outside of QEMU: in a
// Flatpak through the desktop, which asks the person. Close the file, and
// then call release.
func OpenUSB(id USBID) (file *os.File, release func(), err error) {
	if err := usbFree("", id); err != nil {
		return nil, nil, err
	}
	if sandboxed() {
		fd, err := portalUSB(id)
		if err != nil {
			return nil, nil, err
		}
		return os.NewFile(uintptr(fd), "usb "+id.String()), func() { releaseUSB(id) }, nil
	}
	if file, err = openUSBNode(id); err != nil {
		return nil, nil, err
	}
	return file, func() {}, nil
}

// usbNodes holds the device files. Tests change it.
var usbNodes = "/dev/bus/usb"
