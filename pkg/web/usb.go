package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/vdi"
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
	mux.Handle("GET /api/usb/{ns}/{name}", usbGate(requireConsole(vdiConsoleGate(ruleGate(vdi.RuleUSB, consoleWebSocket(usbBridge))))))
}

// usbDial connects to the VM. Tests change it.
var usbDial = func(context, ns, name string) (io.ReadWriteCloser, error) {
	conn, err := kubevirt.InContext(context).DialUSB(ns, name)
	if err != nil {
		return nil, err // Not a nil pointer inside of an interface.
	}
	return conn, nil
}

// onlyKubeVirt refuses the namespaces that stand for another hypervisor.
func onlyKubeVirt(ns string) error {
	switch ns {
	case localNS, "libvirt", "incus", "talos":
		return fmt.Errorf("this needs a KubeVirt VM, and this one is on %s", ns)
	}
	return nil
}

// usbBridge relays one device. Each connection takes one of the VM's ports.
func usbBridge(ws *websocket.Conn) {
	r := ws.Request()
	ns, name := r.PathValue("ns"), r.PathValue("name")
	done := taskBegin(requestUser(r), "USB device", ns+"/"+name)
	done(relayPort(ws, "usb", func() (io.ReadWriteCloser, error) {
		return usbDial(requestKubeContext(r), ns, name)
	}))
	logging.Close(ws)
}

type usbAnswer struct {
	kubevirt.USBState
	// Allowed says that this server relays USB devices.
	Allowed bool `json:"allowed"`
}

// GET /api/vms/{ns}/{name}/usb
func handleGetUSB(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if err := onlyKubeVirt(ns); err != nil {
		errResp(w, http.StatusBadRequest, err)
		return
	}
	state, err := requestKube(r).USB(ns, name)
	if err != nil {
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	allowed := usbAllowed()
	if desktopRules(r, ns, name).Off(vdi.RuleUSB) {
		// The switch of the VM does nothing then, and nobody should offer it.
		state.Enabled, state.Ready, allowed = false, false, false
	}
	jsonResp(w, http.StatusOK, usbAnswer{USBState: state, Allowed: allowed})
}

// PUT /api/vms/{ns}/{name}/usb gives the VM USB ports, or takes them away.
func handleSetUSB(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if err := onlyKubeVirt(ns); err != nil {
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
	if err := desktopRules(r, ns, name).Err(vdi.RuleUSB); *b.Enabled && err != nil {
		errResp(w, http.StatusForbidden, err)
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
