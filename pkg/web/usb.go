package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/usbredir"
)

// USB devices of a person's own computer, for KubeVirt VMs. The device is
// never on this server: the server relays the usbredir protocol between the
// client and the VM.
//
// A device can carry anything into a guest, so this is off until the operator
// sets CORRAL_USB=1. Then whoever may open the VM's console may give it a
// device.

func usbAllowed() bool { return envEnabled("CORRAL_USB") }

var errUSBOff = errors.New("USB devices are off on this server (set CORRAL_USB=1)")

func usbGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !usbAllowed() {
			errResp(w, http.StatusForbidden, errUSBOff)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func registerUSB(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/vms/{ns}/{name}/usb", noLocal(handleGetUSB))
	mux.HandleFunc("PUT /api/vms/{ns}/{name}/usb", noLocal(handleSetUSB))
	mux.Handle("GET /api/usb/{ns}/{name}", usbGate(requireConsole(vdiConsoleGate(consoleWebSocket(usbBridge)))))
}

// usbDial connects to the VM. Tests change it.
var usbDial = func(context, ns, name string) (io.ReadWriteCloser, error) {
	conn, err := kubevirt.InContext(context).DialUSB(ns, name)
	if err != nil {
		return nil, err // Not a nil pointer inside of an interface.
	}
	return conn, nil
}

// usbNamespace refuses the namespaces that stand for another hypervisor.
func usbNamespace(ns string) error {
	switch ns {
	case localNS, "libvirt", "incus", "talos":
		return fmt.Errorf("USB devices of a client need a KubeVirt VM, and this one is on %s", ns)
	}
	return nil
}

// usbBridge relays one device. Each connection takes one of the VM's ports.
func usbBridge(ws *websocket.Conn) {
	r := ws.Request()
	ns, name := r.PathValue("ns"), r.PathValue("name")
	done := taskBegin(requestUser(r), "USB device", ns+"/"+name)
	err := relayUSB(ws, ns, name)
	done(err)
	logging.Close(ws)
}

func relayUSB(ws *websocket.Conn, ns, name string) error {
	ws.PayloadType = websocket.BinaryFrame
	if conn, isPeer := dialPeerConsole(ws, "usb"); isPeer {
		if conn == nil {
			err := errors.New("the server that has this VM did not accept the USB device")
			return errors.Join(err, usbredir.WriteStatus(ws, err))
		}
		// The peer sends the status itself.
		copyWebsocket(ws, conn)
		return conn.Close()
	}
	err := usbNamespace(ns)
	var conn io.ReadWriteCloser
	if demoMode {
		err = errors.New("the demo has no USB")
	}
	if err == nil {
		conn, err = usbDial(requestKubeContext(ws.Request()), ns, name)
	}
	if status := usbredir.WriteStatus(ws, err); err == nil && status != nil {
		return errors.Join(status, conn.Close())
	}
	if err != nil {
		return err
	}
	copyWebsocket(ws, conn)
	return conn.Close()
}

type usbAnswer struct {
	kubevirt.USBState
	// Allowed says that this server relays USB devices.
	Allowed bool `json:"allowed"`
}

// GET /api/vms/{ns}/{name}/usb
func handleGetUSB(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if err := usbNamespace(ns); err != nil {
		errResp(w, http.StatusBadRequest, err)
		return
	}
	state, err := requestKube(r).USB(ns, name)
	if err != nil {
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	jsonResp(w, http.StatusOK, usbAnswer{USBState: state, Allowed: usbAllowed()})
}

// PUT /api/vms/{ns}/{name}/usb gives the VM USB ports, or takes them away.
func handleSetUSB(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if err := usbNamespace(ns); err != nil {
		errResp(w, http.StatusBadRequest, err)
		return
	}
	var b struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeSmall(r, &b); err != nil || b.Enabled == nil {
		errResp(w, http.StatusBadRequest, errors.New(`send {"enabled": true} or {"enabled": false}`))
		return
	}
	if *b.Enabled && !usbAllowed() {
		errResp(w, http.StatusForbidden, errUSBOff)
		return
	}
	done := taskBegin(requestUser(r), "USB ports", ns+"/"+name)
	err := requestKube(r).SetUSB(ns, name, *b.Enabled)
	done(err)
	if err != nil {
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}
