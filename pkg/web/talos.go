package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/talos"
	"github.com/tuna-os/corral/pkg/types"
)

// The Talos side of the VM routes. targetGate has already checked the guest
// name and that ?context= is a configured Talos host.

func talosClient(r *http.Request) talos.Client {
	return talos.NewClient(rURLContext(r)).WithContext(r.Context())
}

func handleTalosInfo(w http.ResponseWriter, r *http.Request, name string) {
	data, err := talosClient(r).Info(name)
	if err != nil {
		errResp(w, http.StatusNotFound, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(data); err != nil {
		slog.WarnContext(r.Context(), "write Talos VM details", "error", err)
	}
}

func handleTalosAction(w http.ResponseWriter, r *http.Request, name, action string) {
	c := talosClient(r)
	run, ok := map[string]func(string) error{"start": c.Start, "stop": c.Stop, "restart": c.Restart}[action]
	if !ok {
		errResp(w, http.StatusBadRequest, fmt.Errorf("%q is not supported for Talos VMs", action))
		return
	}
	done := taskBegin(requestUser(r), action, talos.Namespace+"/"+name)
	err := run(name)
	done(err)
	if err != nil {
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

func handleTalosDelete(w http.ResponseWriter, r *http.Request, ref types.InstanceRef) {
	done := taskBegin(requestUser(r), "delete", talos.Namespace+"/"+ref.Name)
	notice, err := talosClient(r).Delete(ref.Name)
	if err == nil && store != nil {
		if storeErr := store.RemoveRef(ref); storeErr != nil {
			err = fmt.Errorf("VM %q was deleted but its saved credentials could not be retired: %w", ref.Name, storeErr)
		}
	}
	done(err)
	if err != nil {
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "deleted", "notice": notice})
}

// createTalosVM creates from a URL, which this host downloads and uploads to
// the content library, or from a file already in the library. A path on this
// host is refused: any user who may create a VM could otherwise boot a guest
// from a file of the web server and read it there.
func createTalosVM(req createRequest, target config.ContextConfig) error {
	source := req.ISO
	if source == "" {
		source = req.Import
	}
	switch {
	case source == "":
		return fmt.Errorf("talos creation needs an installer ISO or a disk image")
	case strings.HasPrefix(source, "http://"), strings.HasPrefix(source, "https://"):
		path, err := downloadToCache(source)
		if err != nil {
			return err
		}
		source = path
	case strings.Contains(source, "/"):
		return fmt.Errorf("give a URL or the name of a file in the content library, not a path")
	default:
		source = talos.LibraryPrefix + source
	}
	opts := types.CreateOpts{
		Name: req.Name, CPU: req.CPU, Mem: req.Mem, Disk: req.Disk,
		UEFI: req.UEFI || req.Firmware == "uefi", SSHPublicKey: req.SSHKey, CloudInitExtra: req.CloudInit,
	}
	if req.ISO != "" {
		opts.ISO = source
	} else {
		opts.QCOW = source
	}
	return talos.NewClient(target.Context).WithContext(req.ctx).Create(opts)
}
