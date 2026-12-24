// Operations: power, snapshot, clone, migrate, export.
//
// Every method resolves the VM by name or UUID first, then invokes the
// matching XenAPI VM message. Signatures follow the XenAPI VM class
// (https://xapi-project.github.io/xen-api/classes/vm.html):
//
//	VM.start(session, ref, paused, force)
//	VM.clean_shutdown / VM.hard_shutdown(session, ref)
//	VM.clean_reboot / VM.hard_reboot(session, ref)
//	VM.suspend(session, ref)
//	VM.snapshot(session, ref, new_name, empty VDI set)
//	VM.revert(session, snapshot ref)
//	VM.clone(session, ref, new_name)
//	VM.pool_migrate(session, ref, host, options)
//
// VM export is not an XML-RPC method at all: it is an HTTP GET on /export
// authenticated by session_id
// (https://xapi-project.github.io/xen-api/importexport.html).

package xen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Start boots a halted VM (VM.start with paused=false, force=false — a plain
// boot, never a forced one).
func (c *Client) Start(name string) error {
	ref, err := c.VMRef(name)
	if err != nil {
		return err
	}
	_, err = c.call("VM.start", ref, false, false)
	return err
}

// Stop shuts the VM down gracefully via a clean shutdown first and falls
// back to a hard shutdown when the guest does not cooperate (a halted guest,
// a guest without tools). Graceful first gives the guest its shutdown
// ordering; hard only when graceful fails — the same policy pkg/virtualbox
// applies with ACPI-then-poweroff.
func (c *Client) Stop(name string) error {
	ref, err := c.VMRef(name)
	if err != nil {
		return err
	}
	if _, err := c.call("VM.clean_shutdown", ref); err == nil {
		return nil
	} else if !refused(err) {
		return err
	}
	_, err = c.call("VM.hard_shutdown", ref)
	return err
}

// refused reports whether the pool answered that the guest will not do it.
// Only that is a reason to cut the power. A timeout or a lost connection says
// nothing about the guest, which can be shutting down at this moment.
func refused(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code != "VM_BAD_POWER_STATE"
}

// Reboot asks the guest to reboot cleanly first and forces a hard reboot
// when the guest ignores the request.
func (c *Client) Reboot(name string) error {
	ref, err := c.VMRef(name)
	if err != nil {
		return err
	}
	if _, err := c.call("VM.clean_reboot", ref); err == nil {
		return nil
	} else if !refused(err) {
		return err
	}
	_, err = c.call("VM.hard_reboot", ref)
	return err
}

// Suspend freezes the guest in place; its memory stays allocated. Resume
// continues from that exact point. Distinct from Stop/Start, which is a
// reboot.
func (c *Client) Suspend(name string) error {
	ref, err := c.VMRef(name)
	if err != nil {
		return err
	}
	_, err = c.call("VM.suspend", ref)
	return err
}

// Resume continues a suspended VM on its current host.
func (c *Client) Resume(name string) error {
	ref, err := c.VMRef(name)
	if err != nil {
		return err
	}
	_, err = c.call("VM.resume", ref, false, false)
	return err
}

// Snapshot takes a VM snapshot named name, returning the snapshot's
// reference. The empty VDI set means "snapshot every disk", which is the
// documented default behavior of the VDI-set parameter.
func (c *Client) Snapshot(vmName, name string) (string, error) {
	ref, err := c.VMRef(vmName)
	if err != nil {
		return "", err
	}
	v, err := c.call("VM.snapshot", ref, name, []any{})
	if err != nil {
		return "", err
	}
	snap, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("xen: VM.snapshot returned %T, want a VM reference", v)
	}
	return snap, nil
}

// Revert rolls the VM back to its snapshot with the given name. The snapshot
// is looked up among the VM's own snapshots: two VMs can each have a snapshot
// with that name, and VM.revert acts on the VM that owns the one it is given.
func (c *Client) Revert(vmName, snapshot string) error {
	snaps, err := c.Snapshots(vmName)
	if err != nil {
		return err
	}
	ref := ""
	for _, s := range snaps {
		if s.Name != snapshot {
			continue
		}
		if ref != "" {
			return fmt.Errorf("xen: %q has more than one snapshot named %q", vmName, snapshot)
		}
		ref = s.Ref
	}
	if ref == "" {
		return fmt.Errorf("xen: %q has no snapshot named %q", vmName, snapshot)
	}
	_, err = c.call("VM.revert", ref)
	return err
}

// Clone copies the VM's metadata (and, for a template, provisions its
// disks), returning the new VM's reference under the given name.
func (c *Client) Clone(vmName, name string) (string, error) {
	ref, err := c.VMRef(vmName)
	if err != nil {
		return "", err
	}
	v, err := c.call("VM.clone", ref, name)
	if err != nil {
		return "", err
	}
	clone, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("xen: VM.clone returned %T, want a VM reference", v)
	}
	return clone, nil
}

// Migrate live-migrates a running VM to the named host
// (VM.pool_migrate with empty options — no VDI/VIF remapping, which is the
// cross-pool migrate_send path, not intra-pool motion).
func (c *Client) Migrate(vmName, host string) error {
	ref, err := c.VMRef(vmName)
	if err != nil {
		return err
	}
	hostRef, err := c.HostRef(host)
	if err != nil {
		return err
	}
	_, err = c.call("VM.pool_migrate", ref, hostRef, map[string]any{})
	return err
}

// HostRef returns the opaque reference for a host by name, label, or
// hostname.
func (c *Client) HostRef(name string) (string, error) {
	hosts, err := c.Hosts()
	if err != nil {
		return "", err
	}
	for ref, h := range hosts {
		if h.Name == name || h.Hostname == name || h.UUID == name || ref == name {
			return ref, nil
		}
	}
	return "", fmt.Errorf("xen: no host named %q", name)
}

// Export downloads the VM as an XVA image via the /export HTTP endpoint,
// streaming the body so a multi-GB disk never sits in memory. The caller
// closes the stream. The download is bound to ctx, not to Timeout: Timeout
// bounds a whole request including its body, and an XVA takes minutes.
func (c *Client) Export(ctx context.Context, name string) (io.ReadCloser, error) {
	vmRef, err := c.VMRef(name)
	if err != nil {
		return nil, err
	}
	sess := c.cachedSession()
	if sess == "" {
		if sess, err = c.Login(); err != nil {
			return nil, err
		}
	}
	endpoint := c.base + "export?" + url.Values{
		"session_id": {sess},
		"ref":        {vmRef},
	}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("xen: export %q: %w", name, err)
	}
	download := &http.Client{Transport: c.http.Transport}
	resp, err := download.Do(req)
	if err != nil {
		// A *url.Error carries the request URL; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("xen: export %q: %w", name, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("xen: export %q: unexpected HTTP status %s", name, resp.Status)
	}
	return resp.Body, nil
}

// Destroy removes the VM and its disks. VM.destroy takes only the halted
// guest's record — attached VDIs survive it — so each VDI behind the VM's
// VBDs is destroyed afterwards, mirroring libvirt's undefine
// --remove-all-storage and VirtualBox's unregistervm --delete.
func (c *Client) Destroy(name string) error {
	ref, err := c.VMRef(name)
	if err != nil {
		return err
	}
	rec, err := c.VMRecord(ref)
	if err != nil {
		return err
	}
	var vdis []string
	for _, vbd := range rec.VBDs {
		v, err := c.call("VBD.get_record", vbd)
		if err != nil {
			return err
		}
		record, _ := v.(map[string]any)
		// A CD drive holds an ISO from a shared library. It is not this VM's.
		if kind, _ := record["type"].(string); kind == "CD" {
			continue
		}
		vdi, _ := record["VDI"].(string)
		if vdi == "" || vdi == "OpaqueRef:NULL" {
			continue
		}
		vdis = append(vdis, vdi)
	}
	if _, err := c.call("VM.destroy", ref); err != nil {
		return err
	}
	// The VM is gone, so nothing points at its disks any more. One that cannot
	// be removed must not leave the others behind unnamed.
	var failed []error
	for _, vdi := range vdis {
		if _, err := c.call("VDI.destroy", vdi); err != nil {
			failed = append(failed, fmt.Errorf("disk %s is left behind: %w", vdi, err))
		}
	}
	return errors.Join(failed...)
}

// CanMigrate is the pre-flight for Migrate: the guest must be running (Xen
// live-migrates running guests; a halted guest moves by other means) and
// the pool must hold another host to receive it.
func (c *Client) CanMigrate(name string) (bool, string) {
	ref, err := c.VMRef(name)
	if err != nil {
		return false, err.Error()
	}
	rec, err := c.VMRecord(ref)
	if err != nil {
		return false, err.Error()
	}
	if !strings.EqualFold(rec.PowerState, "Running") {
		return false, fmt.Sprintf("VM %q is %s; live migration needs a running guest", name, rec.PowerState)
	}
	hosts, err := c.Hosts()
	if err != nil {
		return false, err.Error()
	}
	if len(hosts) < 2 {
		return false, fmt.Sprintf("pool holds %d host(s); migration needs a second host", len(hosts))
	}
	return true, ""
}

// SnapshotInfo is one VM snapshot: its display name and its reference.
type SnapshotInfo struct {
	Name string
	Ref  string
}

// Snapshots lists the VM's snapshots via VM.get_snapshots, oldest first as
// the pool returns them.
func (c *Client) Snapshots(name string) ([]SnapshotInfo, error) {
	ref, err := c.VMRef(name)
	if err != nil {
		return nil, err
	}
	v, err := c.call("VM.get_snapshots", ref)
	if err != nil {
		return nil, err
	}
	var out []SnapshotInfo
	for _, snapRef := range asStrings(v) {
		rec, err := c.VMRecord(snapRef)
		if err != nil {
			continue
		}
		out = append(out, SnapshotInfo{Name: rec.Name, Ref: snapRef})
	}
	return out, nil
}

// DestroySnapshot removes one snapshot by name. A snapshot that is already
// gone is not an error — retention races with a human clearing up.
func (c *Client) DestroySnapshot(vmName, name string) error {
	snaps, err := c.Snapshots(vmName)
	if err != nil {
		return err
	}
	for _, s := range snaps {
		if s.Name == name {
			_, err := c.call("VM.destroy", s.Ref)
			return err
		}
	}
	return nil
}
