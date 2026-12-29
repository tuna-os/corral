package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/types"
)

type createRequest struct {
	Name          string `json:"name"`
	Namespace     string `json:"namespace"`
	CPU           int    `json:"cpu"`
	Mem           string `json:"mem"`
	Disk          string `json:"disk"`
	ContainerDisk string `json:"containerDisk"`
	Image         string `json:"image"`  // catalog name
	Import        string `json:"import"` // qcow2/raw URL
	ISO           string `json:"iso"`
	PVC           string `json:"pvc"`
	Bootc         string `json:"bootc"`
	SSHKey        string `json:"sshKey"`
	Node          string `json:"node"`
	CloudInit     string `json:"cloudInit"`
	InstanceType  string `json:"instancetype"`
	Preference    string `json:"preference"`
	Windows       bool   `json:"windows"`      // Windows installer flow (windows plugin)
	ISOPVC        string `json:"isoPvc"`       // Windows: an existing PVC holding the installer ISO, instead of ISO
	Unattended    *bool  `json:"unattended"`   // Windows: inject autounattend.xml; default true
	VirtioImage   string `json:"virtioImage"`  // Windows: custom VirtIO driver containerdisk image
	Template      string `json:"template"`     // KubeVirt: golden-image template VM to clone
	StorageClass  string `json:"storageClass"` // overrides the cluster-preferred StorageClass
	Target        string `json:"target"`       // named Corral context; legacy "cluster" and "local" remain accepted
	Firmware      string `json:"firmware"`     // "uefi" or "bios"
	UEFI          bool   `json:"uefi"`         // UEFI boot
	TPM           bool   `json:"tpm"`          // a TPM 2.0 chip; local VMs only
	SecureBoot    bool   `json:"secureBoot"`   // UEFI Secure Boot; local VMs only
	// user is the caller's login, for the task log, and ctx the request, for
	// the request ID of the task it starts. The handler sets both; neither is
	// read from the request body.
	user string
	ctx  context.Context
}

// refuseExistingVM returns an error unless the cluster says that ns has no VM
// called name. The create strategies apply their manifests, so on a name that
// is taken they would rewrite someone's VM and its credentials.
func refuseExistingVM(req createRequest, ns, kubeContext string) error {
	out, err := kubeRunner(req.ctx, kubeContext).Run("kubectl", "get", "vm",
		"--ignore-not-found", "-o", "name", "-n", ns, req.Name)
	if err != nil {
		return &httpError{status: http.StatusBadGateway, err: fmt.Errorf(
			"cannot tell whether VM %q already exists, so it was not created: %s (%w)", req.Name, strings.TrimSpace(string(out)), err)}
	}
	// kubectl may print warnings too; only a resource name is an answer.
	for _, line := range strings.Fields(string(out)) {
		if strings.HasSuffix(line, "/"+req.Name) {
			return &httpError{status: http.StatusConflict, err: fmt.Errorf("VM %q already exists in namespace %q", req.Name, ns)}
		}
	}
	return nil
}

// saveCreated records a VM this server has just created. The error says that
// the VM exists, because the caller cannot get a password that was not saved
// back any other way.
func saveCreated(name, ns, kubeContext string, entry types.RegistryEntry) error {
	if store == nil {
		return nil
	}
	entry.Backend, entry.Context, entry.Namespace = "kubevirt", kubeContext, ns
	ref := types.InstanceRef{Backend: "kubevirt", Context: kubeContext, Namespace: ns, Name: name}
	if err := store.SetRef(ref, entry); err != nil {
		return fmt.Errorf("VM %q was created but its registry data, including any generated password, could not be saved: %w", name, err)
	}
	return nil
}

// handleCreateVM dispatches to the strategy matching the request shape —
// bootc build, Windows guided install, or everything else (catalog images,
// container disks, import URLs, ISO installs, PVC-backed) — and translates
// the result into the right HTTP response. The strategies themselves
// (createBootc/createWindows/createGeneric) don't touch http.ResponseWriter,
// so tests can call them directly instead of racing a goroutine through a
// full HTTP round-trip.
func handleCreateVM(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errResp(w, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Template = strings.TrimSpace(req.Template)
	req.VirtioImage = strings.TrimSpace(req.VirtioImage)
	req.user, req.ctx = requestUser(r), r.Context()
	if req.Name == "" {
		errResp(w, http.StatusBadRequest, fmt.Errorf("name is required"))
		return
	}
	// The new guest's name and namespace reach the command lines that
	// create it (kubectl create ns, kubectl get vm, incus launch).
	if optionValue(req.Name, req.Namespace, req.Template, req.VirtioImage) {
		errResp(w, http.StatusBadRequest, errOptionValue)
		return
	}
	ns := req.Namespace
	if ns == "" {
		ns = kubevirt.DefaultNamespace
	}

	target, err := resolveCreateTarget(req.Target, req)
	if err != nil {
		errResp(w, http.StatusBadRequest, err)
		return
	}
	// virtioImage belongs to the Windows installer flow, which only KubeVirt
	// has. Anywhere else it would be dropped while the request succeeded.
	if req.VirtioImage != "" && !req.Windows {
		errResp(w, http.StatusBadRequest, fmt.Errorf("virtioImage applies only to a Windows install: set windows to true"))
		return
	}
	if req.VirtioImage != "" && target.Backend != "kubevirt" {
		errResp(w, http.StatusBadRequest, fmt.Errorf("virtioImage is supported only on a KubeVirt target, not backend %s", target.Backend))
		return
	}
	if req.SecureBoot && target.Backend != "qemu" {
		errResp(w, http.StatusBadRequest, fmt.Errorf("UEFI Secure Boot is supported only for local VMs, not backend %s", target.Backend))
		return
	}
	if target.Backend == "qemu" {
		createLocalVM(w, req)
		return
	}
	if target.Backend != "kubevirt" {
		createBackendVM(w, req, target)
		return
	}

	switch {
	case req.Template != "":
		if err := createTemplateInContext(req, ns, target.Context); err != nil {
			errResp(w, statusFor(err), err)
			return
		}
		jsonResp(w, http.StatusCreated, map[string]string{"name": req.Name, "namespace": ns})

	case req.Bootc != "":
		id, _, err := createBootcInContext(req, ns, target.Context)
		if err != nil {
			errResp(w, statusFor(err), err)
			return
		}
		jsonResp(w, http.StatusAccepted, map[string]string{"task": id})

	case req.Windows:
		if err := createWindowsInContext(req, ns, target.Context); err != nil {
			errResp(w, statusFor(err), err)
			return
		}
		jsonResp(w, http.StatusCreated, map[string]string{"name": req.Name, "namespace": ns})

	default:
		if err := createGenericInContext(req, ns, target.Context); err != nil {
			errResp(w, statusFor(err), err)
			return
		}
		jsonResp(w, http.StatusCreated, map[string]string{"name": req.Name, "namespace": ns})
	}
}

func createTemplateInContext(req createRequest, ns, context string) error {
	if req.ContainerDisk != "" || req.Image != "" || req.Import != "" ||
		req.ISO != "" || req.PVC != "" || req.Bootc != "" ||
		req.Windows || req.ISOPVC != "" || req.VirtioImage != "" {
		return badRequest(fmt.Errorf("template cannot be combined with another boot source"))
	}
	// A clone is the template as it stands. Sizing, placement, guest and
	// installer options would be dropped while the request returned 201.
	var ignored []string
	for _, f := range []struct {
		set  bool
		name string
	}{
		{req.CPU != 0, "cpu"}, {req.Mem != "", "mem"}, {req.Disk != "", "disk"},
		{req.StorageClass != "", "storageClass"}, {req.Node != "", "node"},
		{req.CloudInit != "", "cloudInit"}, {req.SSHKey != "", "sshKey"},
		{req.InstanceType != "", "instancetype"}, {req.Preference != "", "preference"},
		{req.Firmware != "", "firmware"}, {req.UEFI, "uefi"}, {req.TPM, "tpm"}, {req.SecureBoot, "secureBoot"},
		{req.Unattended != nil, "unattended"},
	} {
		if f.set {
			ignored = append(ignored, f.name)
		}
	}
	if len(ignored) > 0 {
		return badRequest(fmt.Errorf("template clones the template VM as it is, so it cannot be combined with %s", strings.Join(ignored, ", ")))
	}
	if err := refuseExistingVM(req, ns, context); err != nil {
		return err
	}
	done := taskBegin(req.user, "create template", ns+"/"+req.Name)
	err := kubevirt.NewClientForContext(ns, context).WithContext(req.ctx).CreateFromTemplate(req.Template, req.Name)
	if err == nil {
		err = saveCreated(req.Name, ns, context, types.RegistryEntry{})
	}
	done(err)
	if err != nil {
		return err
	}
	// Tailnet-by-default, as for the generic path and `corral create
	// --template`. Best-effort and async: ApplyProxy retries for up to a minute.
	go func() {
		dp := taskBegin(req.user, "tailnet expose", ns+"/"+req.Name)
		dp(kubevirt.InContext(context).ApplyProxy(req.Name, ns, kubevirt.ConsolePorts))
	}()
	return nil
}
