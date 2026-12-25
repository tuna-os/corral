package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/tuna-os/corral/pkg/qemu"
)

// The hardware of local VMs: what a desktop client shows for a VM on the same
// computer.
//
// These routes hand this computer's folders and USB devices to a guest. That
// is right for the server that a desktop app starts for itself, and wrong for
// a dashboard that other people reach. So they need CORRAL_DESKTOP=1, which
// only the desktop app sets, and an admin, reads included.

func desktopServer() bool { return os.Getenv("CORRAL_DESKTOP") == "1" }

func desktopOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !desktopServer() {
			errResp(w, http.StatusNotFound, errors.New("this server does not offer the hardware of local VMs"))
			return
		}
		if !isAdmin(r) {
			errResp(w, http.StatusForbidden, errReadOnly(callerOrAnonymous(r)))
			return
		}
		h(w, r)
	}
}

func registerLocalHardware(mux *http.ServeMux) {
	registerLocalAgent(mux)
	registerRemoteUSB(mux)
	registerRemoteFolders(mux)
	mux.HandleFunc("GET /api/local/usb", desktopOnly(handleUSBDevices))
	mux.HandleFunc("GET /api/local/vms/{name}/hardware", desktopOnly(handleGetHardware))
	mux.HandleFunc("PUT /api/local/vms/{name}/hardware", desktopOnly(handleSetHardware))
	mux.HandleFunc("POST /api/local/vms/{name}/usb", desktopOnly(handleAttachUSB))
	mux.HandleFunc("DELETE /api/local/vms/{name}/usb/{id}", desktopOnly(handleDetachUSB))
	mux.HandleFunc("POST /api/local/vms/{name}/disk", desktopOnly(handleGrowDisk))
	mux.HandleFunc("POST /api/local/vms/{name}/power/{action}", desktopOnly(handleLocalPower))
	mux.HandleFunc("GET /api/local/vms/{name}/screenshot", desktopOnly(handleLocalScreenshot))
	mux.HandleFunc("GET /api/local/vms/{name}/display", desktopOnly(handleLocalDisplay))
	mux.HandleFunc("GET /api/local/vms/{name}/logs", desktopOnly(handleLocalLogs))
	mux.HandleFunc("GET /api/local/vms/{name}/stats", desktopOnly(handleLocalStats))
	mux.HandleFunc("POST /api/local/vms/{name}/clone", desktopOnly(handleLocalClone))
	mux.HandleFunc("POST /api/local/vms/{name}/rename", desktopOnly(handleLocalRename))
}

func hardwareErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, qemu.ErrInvalidHardware), errors.Is(err, qemu.ErrInvalidVMName):
		status = http.StatusBadRequest
	case errors.Is(err, os.ErrNotExist), errors.Is(err, qemu.ErrNoDirectDisplay):
		status = http.StatusNotFound
	}
	errResp(w, status, err)
}

func decodeSmall(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		return fmt.Errorf("%w: %w", qemu.ErrInvalidHardware, err)
	}
	return nil
}

func handleUSBDevices(w http.ResponseWriter, _ *http.Request) {
	devices, err := qemu.USBDevices()
	if err != nil {
		hardwareErr(w, err)
		return
	}
	jsonResp(w, http.StatusOK, devices)
}

type localHardware struct {
	qemu.Hardware
	Running bool `json:"running"`
	Paused  bool `json:"paused"`
	// Pending says that some settings wait for the next start.
	Pending bool `json:"pending"`
	// Bytes. Zero if unknown.
	DiskUsed int64 `json:"diskUsed"`
	DiskFree int64 `json:"diskFree"`
	// SSHPort on this computer leads to port 22 of the guest.
	SSHPort int `json:"sshPort"`
}

func handleGetHardware(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	hw, pending, err := qemu.GetHardware(name)
	if err != nil {
		hardwareErr(w, err)
		return
	}
	running := qemu.IsRunning(name)
	used, free, err := qemu.DiskSpace(name)
	if err != nil {
		// The settings matter more than this.
		slog.Debug("disk space", "vm", name, "error", err)
	}
	jsonResp(w, http.StatusOK, localHardware{Hardware: hw, Running: running, Paused: running && qemu.Paused(name),
		Pending: pending, DiskUsed: used, DiskFree: free, SSHPort: qemu.SSHPort(name)})
}

func handleSetHardware(w http.ResponseWriter, r *http.Request) {
	var hw qemu.Hardware
	if err := decodeSmall(r, &hw); err != nil {
		hardwareErr(w, err)
		return
	}
	localTask(w, r, "hardware", func(name string) error { return qemu.SetHardware(name, hw) })
}

// localTask runs a change of a local VM, and puts it into the task log.
func localTask(w http.ResponseWriter, r *http.Request, action string, change func(name string) error) {
	name := r.PathValue("name")
	done := taskBegin(requestUser(r), action, localNS+"/"+name)
	err := change(name)
	done(err)
	if err != nil {
		hardwareErr(w, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

func handleAttachUSB(w http.ResponseWriter, r *http.Request) {
	var id qemu.USBID
	if err := decodeSmall(r, &id); err != nil {
		hardwareErr(w, err)
		return
	}
	localTask(w, r, "attach USB", func(name string) error { return qemu.AttachUSB(name, id) })
}

func handleDetachUSB(w http.ResponseWriter, r *http.Request) {
	var id qemu.USBID
	n, err := strconv.ParseUint(r.PathValue("id"), 16, 32)
	if err != nil {
		hardwareErr(w, fmt.Errorf("%w: a USB device is 8 hexadecimal digits", qemu.ErrInvalidHardware))
		return
	}
	id.Vendor, id.Product = uint16(n>>16), uint16(n)
	localTask(w, r, "detach USB", func(name string) error { return qemu.DetachUSB(name, id) })
}

func handleGrowDisk(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Size string `json:"size"`
	}
	if err := decodeSmall(r, &b); err != nil {
		hardwareErr(w, err)
		return
	}
	localTask(w, r, "grow disk", func(name string) error { return qemu.GrowDisk(name, b.Size) })
}

func handleLocalPower(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	change, ok := map[string]func(string) error{
		"pause": qemu.Pause, "resume": qemu.Resume, "shutdown": qemu.Shutdown, "reset": qemu.Reset,
	}[action]
	if !ok {
		errResp(w, http.StatusBadRequest, fmt.Errorf("unknown action %q", action))
		return
	}
	localTask(w, r, action, func(name string) error {
		if err := qemu.CheckVMName(name); err != nil {
			return err
		}
		return change(name)
	})
}

func handleLocalScreenshot(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := qemu.CheckVMName(name); err != nil {
		hardwareErr(w, err)
		return
	}
	dir, err := os.MkdirTemp("", "corral-screenshot-")
	if err != nil {
		hardwareErr(w, err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	file := filepath.Join(dir, "screen.png")
	if err := qemu.Screenshot(name, file); err != nil {
		errResp(w, http.StatusConflict, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, file)
}

// handleLocalDisplay says where the app can ask QEMU itself for the display.
func handleLocalDisplay(w http.ResponseWriter, r *http.Request) {
	socket, err := qemu.DirectDisplay(r.PathValue("name"))
	if err != nil {
		hardwareErr(w, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"socket": socket})
}

// handleLocalLogs answers with the ends of the VM's two logs: what QEMU said,
// and what the guest wrote to its serial port.
func handleLocalLogs(w http.ResponseWriter, r *http.Request) {
	logs, err := qemu.GetLogs(r.PathValue("name"))
	if err != nil {
		hardwareErr(w, err)
		return
	}
	jsonResp(w, http.StatusOK, logs)
}

type localStats struct {
	qemu.Stats
	// Agent says that the guest's agent answers. The clipboard and files work.
	Agent bool `json:"agent"`
}

func handleLocalStats(w http.ResponseWriter, r *http.Request) {
	stats, err := qemu.GetStats(r.PathValue("name"))
	if err != nil {
		hardwareErr(w, err)
		return
	}
	agent, err := qemu.Agent(r.PathValue("name"))
	jsonResp(w, http.StatusOK, localStats{Stats: stats, Agent: err == nil && agent.Ready()})
}

func handleLocalRename(w http.ResponseWriter, r *http.Request) {
	var b struct {
		NewName string `json:"newName"`
	}
	if err := decodeSmall(r, &b); err != nil {
		hardwareErr(w, err)
		return
	}
	localTask(w, r, "rename", func(name string) error { return qemu.Rename(name, b.NewName) })
}

func handleLocalClone(w http.ResponseWriter, r *http.Request) {
	var b struct {
		NewName string `json:"newName"`
	}
	if err := decodeSmall(r, &b); err != nil {
		hardwareErr(w, err)
		return
	}
	localTask(w, r, "clone", func(name string) error { return qemu.Clone(name, b.NewName) })
}
