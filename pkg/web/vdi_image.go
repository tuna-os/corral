package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
	"github.com/tuna-os/corral/pkg/catalog"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

// A new image for a pool, from the dashboard. The work takes minutes or an hour, so
// it is a task. It ends with the server: what an update left half done goes on with
// the name of the template.

// canBuildTemplate and buildTemplate are vars so that tests need no cluster.
var (
	canBuildTemplate = kubevirt.BootcAvailable
	buildTemplate    = buildTemplateVM
)

// GET /api/vdi/pools/{kind}/{ns}/{pool}/image — what an ephemeral VM pool is made
// from, for admins.
func handleVDIPoolImage(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	now, err := b.ImageNow(a, poolRef(r))
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	now.CanBuild = canBuildTemplate()
	jsonResp(w, http.StatusOK, now)
}

// POST /api/vdi/pools/{kind}/{ns}/{pool}/image — give the pool a new image. 202
// {"task": id}; GET /api/vdi/pools says how far it is, too.
func handleVDIPoolNewImage(w http.ResponseWriter, r *http.Request, b *vdi.Broker, a vdi.Actor) {
	var form vdi.ImageForm
	if !readForm(w, r, &form) {
		return
	}
	pool := poolRef(r)
	id := fmt.Sprintf("vdi-image-%s-%s-%d", pool.Namespace, pool.Name, time.Now().UnixNano())
	var log io.Writer
	var build func(vdi.TemplateBuild) error
	if canBuildTemplate() {
		build = func(t vdi.TemplateBuild) error { return buildTemplate(t, log) }
	}
	give, err := b.BeginImage(a, pool, form, build)
	if err != nil {
		errResp(w, vdiStatus(err), err)
		return
	}
	task := tasks.start(r.Context(), id)
	log = task
	go func() { task.finish(give(task)) }()
	jsonResp(w, http.StatusAccepted, map[string]string{"task": id, "pool": pool.ID()})
}

// buildTemplateVM makes a template as `corral bootc create` does, and leaves it off.
// It gets no way in from the tailnet: nobody uses it.
func buildTemplateVM(t vdi.TemplateBuild, log io.Writer) error {
	image, key := catalog.ResolveBootc(t.Image), t.Size.SSHKey
	if key == "" {
		key = kubevirt.LoadSSHPublicKey()
	}
	if key == "" {
		return errors.New("the template in use has no SSH key to take over, and this server has none: build the new template with `corral bootc create --ssh-key`, and then give its name here")
	}
	disk, err := kubevirt.BootcBuildDisk(t.Name, t.Namespace, image, key, t.Size.Disk, t.Size.StorageClass, bootc.DesktopProvisionScript(t.Home, t.Accounts), nil, "", log)
	if err != nil {
		return fmt.Errorf("building %s from %s: %w", t.Name, image, err)
	}
	if err := kubevirt.Apply(kubevirt.GenerateBootcVM(t.Name, t.Namespace, disk.PVCName, image, key, t.Size.Mem, t.Size.CPU, "")); err != nil {
		return fmt.Errorf("creating VM %s: %w", t.Name, err)
	}
	return saveCreated(t.Name, t.Namespace, "", types.RegistryEntry{})
}
