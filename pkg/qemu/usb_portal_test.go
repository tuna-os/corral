package qemu

import (
	"bufio"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/tuna-os/corral/pkg/testenv"
)

// fakePortal answers like xdg-desktop-portal's USB interface, version 1.
type fakePortal struct {
	bus      *dbus.Conn
	allow    atomic.Bool
	file     *os.File
	asked    chan []portalDevice
	released chan []string
}

func (p *fakePortal) EnumerateDevices(map[string]dbus.Variant) ([]portalDevice, *dbus.Error) {
	device := func(id, vendor, product string) portalDevice {
		return portalDevice{ID: id, Props: map[string]dbus.Variant{"properties": dbus.MakeVariant(map[string]dbus.Variant{
			"ID_VENDOR_ID": dbus.MakeVariant(vendor), "ID_MODEL_ID": dbus.MakeVariant(product)})}}
	}
	return []portalDevice{device("a", "1d6b", "0002"), device("b", "0781", "5583")}, nil
}

func (p *fakePortal) AcquireDevices(sender dbus.Sender, _ string, devices []portalDevice, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	p.asked <- devices
	caller := strings.ReplaceAll(strings.TrimPrefix(string(sender), ":"), ".", "_")
	request := dbus.ObjectPath(portalPath + "/request/" + caller + "/" + options["handle_token"].Value().(string))
	code := uint32(1)
	if p.allow.Load() {
		code = 0
	}
	// Before the reply, as a portal that remembers the answer may do.
	if err := p.bus.Emit(request, "org.freedesktop.portal.Request.Response", code, map[string]dbus.Variant{}); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return request, nil
}

func (p *fakePortal) FinishAcquireDevices(dbus.ObjectPath, map[string]dbus.Variant) ([]portalDevice, bool, *dbus.Error) {
	return []portalDevice{{ID: "b", Props: map[string]dbus.Variant{
		"success": dbus.MakeVariant(true), "fd": dbus.MakeVariant(dbus.UnixFD(p.file.Fd()))}}}, true, nil
}

func (p *fakePortal) ReleaseDevices(ids []string, _ map[string]dbus.Variant) *dbus.Error {
	p.released <- ids
	return nil
}

func startPortal(t *testing.T) *fakePortal {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		testenv.Skip(t, "dbus-daemon", err.Error())
	}
	daemon := exec.Command("dbus-daemon", "--session", "--nofork", "--print-address=1")
	out, err := daemon.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = daemon.Process.Kill(); _ = daemon.Wait() })
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	connect := func() *dbus.Conn {
		bus, err := dbus.Connect(strings.TrimSpace(address))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = bus.Close() })
		return bus
	}
	file, err := os.CreateTemp(t.TempDir(), "device")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	p := &fakePortal{bus: connect(), file: file, asked: make(chan []portalDevice, 1), released: make(chan []string, 1)}
	p.allow.Store(true)
	if err := p.bus.Export(p, portalPath, portalUsb); err != nil {
		t.Fatal(err)
	}
	if _, err := p.bus.RequestName(portalName, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	client, original := connect(), portalBus
	portalBus = func() (*dbus.Conn, error) { return client, nil }
	t.Cleanup(func() { portalBus = original })
	return p
}

func TestPortalUSB_HandsOverTheDeviceThatAPersonAllows(t *testing.T) {
	p := startPortal(t)
	stick := USBID{Vendor: 0x781, Product: 0x5583}
	fd, err := portalUSB(stick)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "device")
	defer func() { _ = f.Close() }()
	got, err1 := f.Stat()
	want, err2 := p.file.Stat()
	if err1 != nil || err2 != nil || !os.SameFile(got, want) {
		t.Errorf("another file came back: %v, %v", err1, err2)
	}
	if asked := <-p.asked; len(asked) != 1 || asked[0].ID != "b" || asked[0].Props["writable"].Value() != true {
		t.Errorf("asked for %v", asked)
	}
	releaseUSB(stick)
	if ids := <-p.released; len(ids) != 1 || ids[0] != "b" {
		t.Errorf("released %v", ids)
	}
}

func TestPortalUSB_SaysWhyThereIsNoDevice(t *testing.T) {
	p := startPortal(t)
	p.allow.Store(false)
	if _, err := portalUSB(USBID{Vendor: 0x781, Product: 0x5583}); err == nil || !strings.Contains(err.Error(), "did not allow") {
		t.Errorf("refused: %v", err)
	}
	if _, err := portalUSB(USBID{Vendor: 1, Product: 1}); err == nil || !strings.Contains(err.Error(), "not plugged in") {
		t.Errorf("missing: %v", err)
	}
}
