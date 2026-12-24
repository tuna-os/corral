package qemu

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// USB devices in a sandbox.
//
// A Flatpak cannot open a USB device. The desktop's USB portal asks the
// person, opens the device, and hands over a file descriptor. That goes to
// QEMU as an "fd set", and QEMU opens /dev/fdset/N in place of the device.

const (
	portalName = "org.freedesktop.portal.Desktop"
	portalPath = "/org/freedesktop/portal/desktop"
	portalUsb  = "org.freedesktop.portal.Usb"
)

// sandboxed reports whether this runs in a Flatpak. Tests change it.
var sandboxed = sync.OnceValue(func() bool {
	_, err := os.Stat("/.flatpak-info")
	return err == nil
})

// portalAnswer is how long a person has to answer the permission dialog.
const portalAnswer = 2 * time.Minute

type portalDevice struct {
	ID    string
	Props map[string]dbus.Variant
}

// portalBus is one connection for the whole life of the process: the portal
// takes the devices back when it closes.
var portalBus = sync.OnceValues(func() (*dbus.Conn, error) { return dbus.ConnectSessionBus() })

var (
	portalMu   sync.Mutex
	portalHeld = map[string]string{} // vendor:product → the portal's id
)

// portalUSB asks for a device, and returns it open.
func portalUSB(id USBID) (int, error) {
	bus, err := portalBus()
	if err != nil {
		return 0, fmt.Errorf("asking for the USB device: %w", err)
	}
	fd, portalID, err := acquireUSB(bus, id)
	if err != nil {
		return 0, err
	}
	portalMu.Lock()
	portalHeld[id.String()] = portalID
	portalMu.Unlock()
	return fd, nil
}

func releaseUSB(id USBID) {
	portalMu.Lock()
	held, ok := portalHeld[id.String()]
	delete(portalHeld, id.String())
	portalMu.Unlock()
	if !ok {
		return
	}
	if bus, err := portalBus(); err == nil {
		// The device is out of the VM already, so a failure changes nothing.
		bus.Object(portalName, portalPath).Go(portalUsb+".ReleaseDevices", 0, nil, []string{held}, map[string]dbus.Variant{})
	}
}

func acquireUSB(bus *dbus.Conn, id USBID) (fd int, portalID string, err error) {
	portal := bus.Object(portalName, portalPath)
	none := map[string]dbus.Variant{}
	var devices []portalDevice
	if err := portal.Call(portalUsb+".EnumerateDevices", 0, none).Store(&devices); err != nil {
		return 0, "", fmt.Errorf("this desktop cannot pass on USB devices (it needs xdg-desktop-portal 1.20 and Flatpak 1.16): %w", err)
	}
	for _, d := range devices {
		if portalMatches(d, id) {
			portalID = d.ID
			break
		}
	}
	if portalID == "" {
		return 0, "", errors.New("the USB device is not plugged in")
	}

	token := "corral" + strconv.FormatInt(time.Now().UnixNano(), 36)
	sender := strings.ReplaceAll(strings.TrimPrefix(bus.Names()[0], ":"), ".", "_")
	request := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + sender + "/" + token)
	match := []dbus.MatchOption{dbus.WithMatchObjectPath(request), dbus.WithMatchInterface("org.freedesktop.portal.Request"), dbus.WithMatchMember("Response")}
	if err := bus.AddMatchSignal(match...); err != nil {
		return 0, "", err
	}
	defer func() { _ = bus.RemoveMatchSignal(match...) }()
	signals := make(chan *dbus.Signal, 16)
	bus.Signal(signals)
	defer bus.RemoveSignal(signals)

	ask := []portalDevice{{ID: portalID, Props: map[string]dbus.Variant{"writable": dbus.MakeVariant(true)}}}
	options := map[string]dbus.Variant{"handle_token": dbus.MakeVariant(token)}
	if err := portal.Call(portalUsb+".AcquireDevices", 0, "", ask, options).Err; err != nil {
		return 0, "", fmt.Errorf("asking for the USB device: %w", err)
	}
	if err := portalResponse(signals, request); err != nil {
		return 0, "", err
	}
	var results []portalDevice
	var finished bool
	if err := portal.Call(portalUsb+".FinishAcquireDevices", 0, request, none).Store(&results, &finished); err != nil {
		return 0, "", fmt.Errorf("getting the USB device: %w", err)
	}
	for _, r := range results {
		if r.ID != portalID {
			continue
		}
		if h, ok := r.Props["fd"].Value().(dbus.UnixFD); ok {
			return int(h), portalID, nil
		}
		return 0, "", fmt.Errorf("the desktop could not open the USB device: %v", r.Props["error"].Value())
	}
	return 0, "", errors.New("the desktop did not hand over the USB device")
}

func portalResponse(signals <-chan *dbus.Signal, request dbus.ObjectPath) error {
	timeout := time.After(portalAnswer)
	for {
		select {
		case s, ok := <-signals:
			if !ok {
				return errors.New("the connection to the desktop was lost")
			}
			if s.Path != request || len(s.Body) == 0 {
				continue
			}
			if code, _ := s.Body[0].(uint32); code != 0 {
				return errors.New("you did not allow the USB device")
			}
			return nil
		case <-timeout:
			return errors.New("nobody answered the question about the USB device")
		}
	}
}

func portalMatches(d portalDevice, id USBID) bool {
	props, _ := d.Props["properties"].Value().(map[string]dbus.Variant)
	text := func(key string) string { s, _ := props[key].Value().(string); return s }
	return strings.EqualFold(text("ID_VENDOR_ID")+":"+text("ID_MODEL_ID"), id.String())
}

// addFD gives QEMU a file descriptor, and returns the number of its set.
func (m monitor) addFD(fd int) (int, error) {
	unix, ok := m.conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("the VM's monitor is not a unix socket")
	}
	// The descriptor travels with the bytes of the command that uses it.
	if _, _, err := unix.WriteMsgUnix([]byte(`{"execute":"add-fd"}`+"\n"), syscall.UnixRights(fd), nil); err != nil {
		return 0, err
	}
	resp, err := readQMPMessage(m.reader)
	if err != nil {
		return 0, err
	}
	if resp.Error != nil {
		return 0, fmt.Errorf("add-fd: %s", resp.Error.Desc)
	}
	return fdSetOf(resp.Return)
}

func fdSetOf(raw json.RawMessage) (int, error) {
	var set struct {
		ID *int `json:"fdset-id"`
	}
	if err := json.Unmarshal(raw, &set); err != nil || set.ID == nil {
		return 0, fmt.Errorf("add-fd answered %s", raw)
	}
	return *set.ID, nil
}

// AttachRemembered gives a VM that just started the USB devices that it had.
// Only a sandbox needs it: elsewhere QEMU takes them by itself.
func AttachRemembered(name string) error {
	if !sandboxed() {
		return nil
	}
	state, err := readHardware(name)
	if err != nil {
		return err
	}
	devices, err := USBDevices()
	if err != nil {
		return err
	}
	var errs []error
	for _, u := range state.Hardware.USB {
		if slices.ContainsFunc(devices, func(d USBDevice) bool { return d.String() == u.String() }) {
			errs = append(errs, changeLiveUSB(name, u, true))
		}
	}
	return errors.Join(errs...)
}
