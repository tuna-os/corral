package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/incus"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/libvirt"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/talos"
)

// kubeClient, incusClient, and libvirtClient bind a backend client to the
// context the request names and to the request itself, so the commands they
// run log the request ID.
func requestKubeContext(r *http.Request) string {
	context := r.URL.Query().Get("context")
	if context == "" {
		context = config.KubeContext()
	}
	return context
}

// requestKube is the context-bound package helper scope for a request. Like
// kubeClient, it honors the request's context selector and falls back to the
// configured default, without touching package globals.
func requestKube(r *http.Request) kubevirt.Kube {
	return kubevirt.InContext(requestKubeContext(r))
}

func kubeClient(r *http.Request, ns string) *kubevirt.Client {
	return kubevirt.NewClientForContext(ns, requestKubeContext(r)).WithContext(r.Context())
}

func incusClient(r *http.Request) incus.Client {
	return incus.NewClient(r.URL.Query().Get("context")).WithContext(r.Context())
}

func libvirtClient(r *http.Request) libvirt.Client {
	return libvirt.NewClient(r.URL.Query().Get("context")).WithContext(r.Context())
}

func handleVMInfo(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if peer, remoteNS, ok := parsePeerNamespace(ns); ok {
		proxyPeerVM(w, r, peer, remoteNS)
		return
	}
	if ns == "incus" {
		data, err := incusClient(r).Info(name)
		if err != nil {
			errResp(w, 404, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(data)
		return
	}
	if ns == "libvirt" {
		data, err := libvirtClient(r).Info(name)
		if err != nil {
			errResp(w, 404, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(data)
		return
	}
	if ns == talos.Namespace {
		handleTalosInfo(w, r, name)
		return
	}
	var data []byte
	var err error
	if ns == localNS {
		data, err = qemu.Info(name)
	} else {
		data, err = kubeClient(r, ns).VMInfo(name)
	}
	if err != nil {
		status := http.StatusNotFound
		if errors.Is(err, qemu.ErrInvalidVMName) {
			status = http.StatusBadRequest
		}
		errResp(w, status, err)
		return
	}
	if ns != localNS && !isAdmin(r) {
		data = redactCloudInit(data)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

// cloudInitSecretKeys are the cloud-init volume fields that can carry
// credentials. Only admins see them in a VM object.
var cloudInitSecretKeys = []string{"userData", "userDataBase64", "networkData", "networkDataBase64"}

// redactCloudInit removes cloudInitSecretKeys from every cloudInitNoCloud and
// cloudInitConfigDrive object in a VM's JSON. Input that is not JSON is
// replaced with an empty object rather than passed through.
func redactCloudInit(data []byte) []byte {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return []byte("{}")
	}
	var walk func(any)
	walk = func(n any) {
		switch t := n.(type) {
		case map[string]any:
			for k, child := range t {
				if k == "cloudInitNoCloud" || k == "cloudInitConfigDrive" {
					if m, ok := child.(map[string]any); ok {
						for _, key := range cloudInitSecretKeys {
							delete(m, key)
						}
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range t {
				walk(child)
			}
		}
	}
	walk(v)
	out, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return out
}

func handleVMAction(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if peer, remoteNS, ok := parsePeerNamespace(ns); ok {
		proxyPeerVM(w, r, peer, remoteNS)
		return
	}
	action := r.PathValue("action")
	if ns == "incus" {
		c := incusClient(r)
		var err error
		switch action {
		case "start":
			err = c.Start(name)
		case "stop":
			err = c.Stop(name)
		case "restart":
			if err = c.Stop(name); err == nil {
				err = c.Start(name)
			}
		default:
			errResp(w, 400, fmt.Errorf("%q is not supported for Incus instances", action))
			return
		}
		if err != nil {
			errResp(w, 500, err)
			return
		}
		jsonResp(w, 200, map[string]string{"status": "ok"})
		return
	}
	if ns == "libvirt" {
		c := libvirtClient(r)
		var err error
		switch action {
		case "start":
			err = c.Start(name)
		case "stop":
			err = c.Stop(name)
		case "restart":
			// Not Stop then Start: a shutdown returns before the guest is off,
			// so the start would fail and leave the guest off.
			err = c.Restart(name)
		default:
			errResp(w, 400, fmt.Errorf("%q is not supported for libvirt domains", action))
			return
		}
		if err != nil {
			errResp(w, 500, err)
			return
		}
		jsonResp(w, 200, map[string]string{"status": "ok"})
		return
	}
	if ns == talos.Namespace {
		handleTalosAction(w, r, name, action)
		return
	}
	if ns == localNS {
		localVMAction(w, requestUser(r), name, action)
		return
	}

	c := kubeClient(r, ns)
	var err error
	done := taskBegin(requestUser(r), action, ns+"/"+name)
	if err := limitBeforeStart(r, action, ns, name); err != nil {
		done(err)
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	switch action {
	case "start":
		err = c.StartVM(name)
	case "stop":
		err = c.StopVM(name)
	case "restart":
		err = c.RestartVM(name)
	case "pause":
		err = c.PauseVM(name)
	case "unpause":
		err = c.UnpauseVM(name)
	case "migrate":
		var b struct {
			TargetNode string `json:"targetNode"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b) // empty body is fine
		err = c.Migrate(name, b.TargetNode)
	default:
		done(fmt.Errorf("unknown action"))
		errResp(w, http.StatusBadRequest, fmt.Errorf("unknown action %q", action))
		return
	}
	done(err)
	if err != nil {
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	jsonResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

func handleDeleteVM(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	if peer, remoteNS, ok := parsePeerNamespace(ns); ok {
		proxyPeerVM(w, r, peer, remoteNS)
		return
	}
	ref := snapshotRef(r)
	ref.Namespace = ns // Registry identities follow inventory, not snapshot adapter inputs.
	if ns == "incus" {
		if err := incus.NewClient(ref.Context).WithContext(r.Context()).Delete(name); err != nil {
			errResp(w, 500, err)
			return
		}
		if store != nil {
			if err := store.RemoveRef(ref); err != nil {
				errResp(w, http.StatusInternalServerError, fmt.Errorf("VM %q was deleted but its saved credentials could not be retired: %w", name, err))
				return
			}
		}
		jsonResp(w, 200, map[string]string{"status": "deleted"})
		return
	}
	if ns == "libvirt" {
		if r.URL.Query().Get("destroyStorage") != "true" {
			errResp(w, http.StatusBadRequest, fmt.Errorf("libvirt deletion requires destroyStorage=true because it permanently removes domain disks"))
			return
		}
		if err := libvirt.NewClient(ref.Context).WithContext(r.Context()).Delete(name); err != nil {
			errResp(w, 500, err)
			return
		}
		if store != nil {
			if err := store.RemoveRef(ref); err != nil {
				errResp(w, http.StatusInternalServerError, fmt.Errorf("VM %q was deleted but its saved credentials could not be retired: %w", name, err))
				return
			}
		}
		jsonResp(w, 200, map[string]string{"status": "deleted"})
		return
	}
	if ns == talos.Namespace {
		handleTalosDelete(w, r, ref)
		return
	}
	done := taskBegin(requestUser(r), "delete", ns+"/"+name)
	if ns == localNS {
		if err := qemu.Delete(name); err != nil {
			done(err)
			errResp(w, localErrStatus(err), err)
			return
		}
		if store != nil {
			if err := store.RemoveRef(ref); err != nil {
				err = fmt.Errorf("VM %q was deleted but its saved credentials could not be retired: %w", name, err)
				done(err)
				errResp(w, http.StatusInternalServerError, err)
				return
			}
		}
		done(nil)
		jsonResp(w, http.StatusOK, map[string]string{"status": "deleted"})
		return
	}
	if err := kubevirt.NewClientForContext(ns, ref.Context).WithContext(r.Context()).DeleteVM(name); err != nil {
		done(err)
		errResp(w, http.StatusInternalServerError, err)
		return
	}
	if store != nil {
		if err := store.RemoveRef(ref); err != nil {
			err = fmt.Errorf("VM %q was deleted but its saved credentials could not be retired: %w", name, err)
			done(err)
			errResp(w, http.StatusInternalServerError, err)
			return
		}
	}
	done(nil)
	jsonResp(w, http.StatusOK, map[string]string{"status": "deleted"})
}
