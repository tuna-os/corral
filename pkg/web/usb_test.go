package web

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/relay"
	"github.com/tuna-os/corral/pkg/usbredir"
)

// fakeUSBPort stands for the VM: a connection whose other end the test has.
func fakeUSBPort(t *testing.T, fail error) <-chan net.Conn {
	t.Helper()
	old := usbDial
	t.Cleanup(func() { usbDial = old })
	guests := make(chan net.Conn, 1)
	usbDial = func(kubeContext, ns, name string) (io.ReadWriteCloser, error) {
		if fail != nil {
			return nil, fail
		}
		if got := kubeContext + " " + ns + "/" + name; got != "prod vms/desk" {
			t.Errorf("the server connects to %q", got)
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer func() { _ = l.Close() }()
		ours, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			return nil, err
		}
		theirs, err := l.Accept()
		guests <- theirs
		return ours, err
	}
	return guests
}

const usbPath = "/api/usb/vms/desk?context=prod"

func TestUSBRelay(t *testing.T) {
	t.Setenv("CORRAL_USB", "1")
	guests := fakeUSBPort(t, nil)
	fx := NewTestFixture()
	defer fx.Close()
	conn, err := relay.Dial(context.Background(), fx.Server.URL, "", usbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	guest := <-guests
	for _, way := range [][2]net.Conn{{conn, guest}, {guest, conn}} {
		if _, err := way[0].Write([]byte{0, 0xff, 'x'}); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, 3)
		if _, err := io.ReadFull(way[1], got); err != nil || string(got) != "\x00\xffx" {
			t.Errorf("got %q, %v", got, err)
		}
	}
	// Either end closes the other one.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := guest.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("err = %v", err)
	}
}

func TestUSBRelay_WhoMay(t *testing.T) {
	token := "0123456789"
	t.Setenv("CORRAL_AUTH_REQUIRED", "1")
	t.Setenv("CORRAL_ADMINS", "alice")
	t.Setenv("CORRAL_PEER_TOKEN", token)
	fx := NewTestFixture()
	defer fx.Close()
	status := func(login string) int {
		req, err := http.NewRequest("GET", fx.Server.URL+usbPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		if login != "" {
			req.Header.Set("Tailscale-User-Login", login)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	// Without the switch nobody may, whoever asks.
	if got := status("alice"); got != http.StatusForbidden {
		t.Errorf("off: %d", got)
	}
	if _, err := relay.Dial(context.Background(), fx.Server.URL, token, usbPath, ""); err == nil {
		t.Error("the switch is off")
	}
	t.Setenv("CORRAL_USB", "1")
	if got := status(""); got != http.StatusUnauthorized {
		t.Errorf("nobody: %d", got)
	}
	if got := status("bob"); got != http.StatusForbidden {
		t.Errorf("not an admin: %d", got)
	}
	// An admin gets as far as the websocket, which this request is not.
	if got := status("alice"); got != http.StatusBadRequest {
		t.Errorf("admin: %d", got)
	}
	guests := fakeUSBPort(t, nil)
	if _, err := relay.Dial(context.Background(), fx.Server.URL, "wrong", usbPath, ""); err == nil {
		t.Error("a wrong token")
	}
	conn, err := relay.Dial(context.Background(), fx.Server.URL, token, usbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = (<-guests).Close()
	_ = conn.Close()
}

func TestUSBRelay_SaysWhyItFailed(t *testing.T) {
	t.Setenv("CORRAL_USB", "1")
	fakeUSBPort(t, errors.New("Not configured with USB Redirection"))
	fx := NewTestFixture()
	defer fx.Close()
	dial := func(path string) string {
		_, err := relay.Dial(context.Background(), fx.Server.URL, "", path, "")
		if err == nil {
			t.Fatal("it must fail")
		}
		return err.Error()
	}
	if got := dial(usbPath); !strings.Contains(got, "Not configured") {
		t.Errorf("err = %s", got)
	}
	if got := dial("/api/usb/local/desk"); !strings.Contains(got, "needs a KubeVirt VM") && !strings.Contains(got, "need a KubeVirt VM") {
		t.Errorf("err = %s", got)
	}
}

func TestUSBSetting(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	fx.Runner.AddPrefixResponse("kubectl get vm desk", `{"spec":{"template":{"spec":{"domain":{"devices":{"clientPassthrough":{}}}}}}}`, nil)
	fx.Runner.AddPrefixResponse("kubectl get vmi desk", "", nil)
	fx.Runner.AddPrefixResponse("kubectl patch vm desk", "", nil)
	send := func(method, body string) (int, string) {
		req, err := http.NewRequest(method, fx.Server.URL+"/api/vms/vms/desk/usb", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	if code, body := send("GET", ""); code != 200 || body != `{"enabled":true,"ready":false,"running":false,"allowed":false}` {
		t.Errorf("%d %s", code, body)
	}
	if code, body := send("PUT", `{"enabled":true}`); code != http.StatusForbidden {
		t.Errorf("the switch is off: %d %s", code, body)
	}
	if code, body := send("PUT", `{"enabled":false}`); code != 200 {
		t.Errorf("off is always right: %d %s", code, body)
	}
	t.Setenv("CORRAL_USB", "1")
	if code, body := send("PUT", `{"enabled":true}`); code != 200 {
		t.Errorf("%d %s", code, body)
	}
	if code, _ := send("PUT", `{}`); code != http.StatusBadRequest {
		t.Errorf("nothing to do: %d", code)
	}
}

// idleDevice is a USB device that does nothing.
type idleDevice struct {
	gone, closed chan struct{}
}

func (d idleDevice) Descriptors() []byte {
	return []byte{18, 1, 0, 2, 0, 0, 0, 64, 0x81, 0x07, 0x83, 0x55, 0, 1, 0, 0, 0, 0}
}
func (idleDevice) Speed() uint8                    { return 2 }
func (idleDevice) Configuration() (uint8, error)   { return 1, nil }
func (idleDevice) SetConfiguration(uint8) error    { return nil }
func (idleDevice) SetInterface(uint8, uint8) error { return nil }
func (idleDevice) ClearHalt(uint8) error           { return nil }
func (idleDevice) Reset() error                    { return nil }
func (idleDevice) Submit(*usbredir.Transfer) error { return errors.New("it does nothing") }
func (idleDevice) Cancel(*usbredir.Transfer)       {}
func (d idleDevice) Gone() <-chan struct{}         { return d.gone }
func (d idleDevice) Close() error                  { close(d.closed); return nil }

// The whole way: the desktop app's server has the device, another server has
// the VM.
func TestShareUSB(t *testing.T) {
	t.Setenv("CORRAL_USB", "1")
	guests := fakeUSBPort(t, nil)
	remote := NewTestFixture()
	defer remote.Close()
	t.Setenv("CORRAL_DESKTOP", "1")

	old := openUSBDevice
	t.Cleanup(func() { openUSBDevice = old })
	dev := idleDevice{gone: make(chan struct{}), closed: make(chan struct{})}
	released := make(chan struct{}, 4)
	openUSBDevice = func(qemu.USBID) (usbredir.Device, func(), error) {
		return dev, func() { released <- struct{}{} }, nil
	}
	send := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		remote.Server.Config.Handler.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	body := `{"server":"` + remote.Server.URL + `","token":"secret","namespace":"vms","name":"desk","context":"prod","device":{"vendor":1921,"product":21891,"name":"Stick"}}`
	attached := make(chan struct{})
	go func() {
		defer close(attached)
		if code, answer := send("POST", "/api/local/usb/remote", body); code != 200 {
			t.Errorf("%d %s", code, answer)
		}
	}()
	guest := <-guests
	_ = guest.SetDeadline(time.Now().Add(10 * time.Second))
	hello := make([]byte, 12+68)
	if _, err := io.ReadFull(guest, hello); err != nil || binary.LittleEndian.Uint32(hello[4:]) != 68 {
		t.Fatalf("hello = %v, %v", hello, err)
	}
	if _, err := guest.Write(hello); err != nil {
		t.Fatal(err)
	}
	<-attached

	list := func() []usbShare {
		_, answer := send("GET", "/api/local/usb/remote", "")
		if strings.Contains(answer, "secret") {
			t.Errorf("the token must stay here: %s", answer)
		}
		var all []usbShare
		if err := json.Unmarshal([]byte(answer), &all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	if all := list(); len(all) != 1 || !all[0].Active || all[0].Name != "desk" {
		t.Fatalf("list = %+v", all)
	}
	if code, answer := send("POST", "/api/local/usb/remote", body); code == 200 || !strings.Contains(answer, "has this device") {
		t.Errorf("a device is for one VM: %d %s", code, answer)
	}
	// The person pulls it out. The app must be able to say so.
	close(dev.gone)
	<-released
	deadline := time.Now().Add(10 * time.Second)
	for list()[0].Active && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	all := list()
	if all[0].Active || !strings.Contains(all[0].Error, "unplugged") {
		t.Errorf("list = %+v", all)
	}
	if code, answer := send("DELETE", "/api/local/usb/remote/"+jsonNumber(all[0].ID), ""); code != 200 {
		t.Errorf("%d %s", code, answer)
	}
	if len(list()) != 0 {
		t.Error("it is still there")
	}
	if code, _ := send("DELETE", "/api/local/usb/remote/99", ""); code != http.StatusNotFound {
		t.Errorf("code = %d", code)
	}
}

func jsonNumber(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestShareUSB_OnlyForTheDesktopApp(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	resp, err := http.Get(fx.Server.URL + "/api/local/usb/remote")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("code = %d", resp.StatusCode)
	}
}
