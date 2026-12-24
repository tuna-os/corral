package export

import (
	"archive/tar"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tuna-os/corral/pkg/incus"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/nutanix"
	"github.com/tuna-os/corral/pkg/proxmoxbe"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/snapshot"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vsphere"
	"github.com/tuna-os/corral/pkg/xen"
)

// ── KubeVirt ──────────────────────────────────────────────────────
//
// virtctl vmexport against the VM's primary PVC. The pre-existing path, behind
// the contract. KubeVirt refuses to export a disk that a running VMI has
// attached, so an export here is always taken from a stopped instance.

type KubeVirt struct{}

func (KubeVirt) Formats() []Format { return []Format{RawGz, Qcow2} }

func (k KubeVirt) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("kubevirt", req.Format, k.Formats())
	if err != nil {
		return Result{}, err
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}
	client := kubevirt.NewClientForContext(req.Ref.Namespace, req.Ref.Context)

	progress.report("exporting disk", 0, 0)
	if format == Qcow2 {
		// qcow2 needs the raw image on disk first: qemu-img cannot convert a
		// stream. Scratch space sized to the uncompressed disk is required,
		// which is why raw.gz stays the native choice.
		raw := req.Dest + ".raw"
		defer os.Remove(raw)
		if _, err := client.ExportRaw(req.Ref.Name, "", raw); err != nil {
			return Result{}, err
		}
		if err := cancelled(ctx); err != nil {
			return Result{}, err
		}
		progress.report("converting to qcow2", 0, 0)
		if out, err := runner.Run(qemuImg(), "convert", "-f", "raw", "-O", "qcow2", "-c", raw, req.Dest); err != nil {
			return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(out, err))
		}
	} else if _, err := client.Export(req.Ref.Name, "", req.Dest); err != nil {
		return Result{}, err
	}
	// KubeVirt will not export a disk attached to a running VMI, so whatever
	// came out was taken from a stopped instance.
	return finish(req.Dest, format, snapshot.Offline)
}

// ── local QEMU ────────────────────────────────────────────────────
//
// qemu-img convert straight off the VM's disk. Same safety rule as the
// snapshot adapter and for the same reason: reading a disk while a guest
// writes to it produces a torn image that will not boot, so a running VM is
// refused rather than exported badly.

type QEMU struct{}

func (QEMU) Formats() []Format { return []Format{Qcow2, RawGz} }

func (q QEMU) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("qemu", req.Format, q.Formats())
	if err != nil {
		return Result{}, err
	}
	if req.Ref.Context != "" {
		return Result{}, unsupported("qemu", "the local backend has no contexts", "drop --context for local VMs")
	}
	disk := filepath.Join(qemu.VMHome(), req.Ref.Name, "disk.qcow2")
	if _, err := os.Stat(disk); err != nil {
		return Result{}, fmt.Errorf("local VM %q has no disk at %s: %w", req.Ref.Name, disk, err)
	}
	if running(req.Ref.Name) {
		return Result{}, unsupported("qemu",
			fmt.Sprintf("%s is running, and copying a disk the guest is writing to produces a torn image", req.Ref.Name),
			fmt.Sprintf("stop it first: corral stop %s", req.Ref.Name))
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	// qemu-img reports no incremental progress, but it can say how large the
	// uncompressed disk is — enough for a caller to show a meaningful total
	// rather than a spinner with no scale.
	progress.report("converting disk", 0, virtualSize(disk, ""))
	args := []string{"convert", "-O", "qcow2", "-c", disk, req.Dest}
	if format == RawGz {
		// qemu-img has no gzip output, so raw first and compress after.
		raw := req.Dest + ".raw"
		defer os.Remove(raw)
		if out, err := runner.Run(qemuImg(), "convert", "-O", "raw", disk, raw); err != nil {
			return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(out, err))
		}
		if err := cancelled(ctx); err != nil {
			return Result{}, err
		}
		progress.report("compressing", 0, 0)
		if err := gzipFile(raw, req.Dest); err != nil {
			return Result{}, err
		}
		return finish(req.Dest, format, snapshot.Offline)
	}
	if out, err := runner.Run(qemuImg(), args...); err != nil {
		return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(out, err))
	}
	return finish(req.Dest, format, snapshot.Offline)
}

func running(name string) bool {
	vms, err := qemu.List()
	if err != nil {
		return false
	}
	for _, vm := range vms {
		if vm.Name == name {
			return vm.Running
		}
	}
	return false
}

// ── libvirt ───────────────────────────────────────────────────────
//
// virsh reports the domain's disk path; qemu-img copies it. This only works
// when the disk is on a filesystem this machine can read — a remote
// qemu+ssh:// host's disks are not, and pretending otherwise would produce a
// confusing "no such file" from qemu-img instead of an explanation.

type Libvirt struct{}

func (Libvirt) Formats() []Format { return []Format{Qcow2, RawGz} }

func (l Libvirt) virsh(ref types.InstanceRef, args ...string) ([]byte, error) {
	uri := ref.Context
	if uri == "" {
		uri = "qemu:///system"
	}
	return runner.Run("virsh", append([]string{"-c", uri}, args...)...)
}

func (l Libvirt) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("libvirt", req.Format, l.Formats())
	if err != nil {
		return Result{}, err
	}
	if isRemoteURI(req.Ref.Context) {
		return Result{}, unsupported("libvirt",
			fmt.Sprintf("%s is a remote hypervisor and its disks are not on this filesystem", req.Ref.Context),
			"export from the hypervisor host itself, or use a shared storage pool")
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}

	disk, err := l.diskPath(req.Ref)
	if err != nil {
		return Result{}, err
	}
	diskFormat, err := l.diskFormat(req.Ref, disk)
	if err != nil {
		return Result{}, err
	}
	consistency := snapshot.Offline
	if out, err := l.virsh(req.Ref, "domstate", req.Ref.Name); err == nil &&
		strings.Contains(strings.ToLower(string(out)), "running") {
		// Unlike the local QEMU backend there is no cheap way to stop here on
		// the caller's behalf, so this is disclosed rather than refused — the
		// issue asks for exactly that: preserve semantics where supported and
		// disclose the crash-consistent fallback.
		consistency = snapshot.Crash
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	progress.report("converting disk", 0, virtualSize(disk, diskFormat))
	target := "qcow2"
	out := req.Dest
	if format == RawGz {
		target, out = "raw", req.Dest+".raw"
		defer os.Remove(out)
	}
	args := []string{"convert", "-f", diskFormat, "-O", target}
	if target == "qcow2" {
		args = append(args, "-c")
	}
	args = append(args, disk, out)
	if o, err := runner.Run(qemuImg(), args...); err != nil {
		return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(o, err))
	}
	if format == RawGz {
		progress.report("compressing", 0, 0)
		if err := gzipFile(out, req.Dest); err != nil {
			return Result{}, err
		}
	}
	return finish(req.Dest, format, consistency)
}

// diskPath reads the domain's first disk from `virsh domblklist`, whose output
// is a two-column table after a dashed separator.
func (l Libvirt) diskPath(ref types.InstanceRef) (string, error) {
	out, err := l.virsh(ref, "domblklist", ref.Name, "--details")
	if err != nil {
		return "", fmt.Errorf("virsh domblklist: %s", commandError(out, err))
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		// Type Device Target Source — only file-backed disks can be copied.
		if len(fields) == 4 && fields[0] == "file" && fields[1] == "disk" {
			return fields[3], nil
		}
	}
	return "", unsupported("libvirt",
		fmt.Sprintf("%s has no file-backed disk to export", ref.Name),
		"network- or volume-backed disks must be exported through their storage system")
}

// diskFormatPattern is what an image format name in a domain XML may look
// like. The name becomes an argument of qemu-img.
var diskFormatPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// diskFormat returns the image format libvirt runs the disk at path with: the
// type of its <driver> element in the domain XML. qemu-img must get it with
// -f. Without -f it takes the format from the first bytes of the file, and
// the guest wrote those bytes when the disk is raw: a qcow2 header there can
// name a file of this host as its backing file, and the export would hold
// that file's content.
func (l Libvirt) diskFormat(ref types.InstanceRef, path string) (string, error) {
	out, err := l.virsh(ref, "dumpxml", ref.Name)
	if err != nil {
		return "", fmt.Errorf("virsh dumpxml: %s", commandError(out, err))
	}
	var domain struct {
		Disks []struct {
			Driver struct {
				Type string `xml:"type,attr"`
			} `xml:"driver"`
			Source struct {
				File string `xml:"file,attr"`
			} `xml:"source"`
		} `xml:"devices>disk"`
	}
	if err := xml.Unmarshal(out, &domain); err != nil {
		return "", fmt.Errorf("virsh dumpxml: %w", err)
	}
	for _, disk := range domain.Disks {
		if disk.Source.File == path && diskFormatPattern.MatchString(disk.Driver.Type) {
			return disk.Driver.Type, nil
		}
	}
	return "", unsupported("libvirt",
		fmt.Sprintf("the domain XML of %s does not name the image format of %s", ref.Name, path),
		"set the type of the disk's <driver> element in the domain XML")
}

// isRemoteURI reports whether a libvirt URI names another host, whose disk
// files this process cannot open.
func isRemoteURI(uri string) bool {
	if uri == "" {
		return false
	}
	// qemu+ssh://host/system, qemu+tcp://…, qemu://host/system all carry a
	// host; qemu:///system and qemu:///session do not.
	scheme, rest, found := strings.Cut(uri, "://")
	if !found {
		return false
	}
	_ = scheme
	return !strings.HasPrefix(rest, "/")
}

// ── Incus ─────────────────────────────────────────────────────────
//
// `incus export` produces Incus's own instance archive: configuration plus
// volumes, restorable with `incus import` and nothing else. That is genuinely
// a different artifact from a disk image, so it gets its own format rather
// than being labelled qcow2 and disappointing whoever tries to boot it.

type Incus struct{}

// Formats returns the native archive first, then qcow2 for a VM.
//
// qcow2 is what makes an Incus VM movable to another backend (ADR-0010) — an
// instance tarball restores only into Incus, so without this the whole Incus
// row of the move table is closed. It is second, not first, because the
// tarball is the right artifact for a backup: it carries the configuration and
// every volume, and the qcow2 carries only the boot disk.
func (Incus) Formats() []Format { return []Format{IncusTar, Qcow2} }

func (i Incus) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("incus", req.Format, i.Formats())
	if err != nil {
		return Result{}, err
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}
	remote := req.Ref.Context
	if remote == "" {
		remote = "local"
	}

	consistency := snapshot.Offline
	if i.running(remote, req.Ref.Name) {
		// `incus export` of a running instance snapshots it statelessly first,
		// which is crash consistency by another name.
		consistency = snapshot.Crash
	}

	if format == Qcow2 {
		return i.exportDisk(ctx, req, remote, consistency, progress)
	}

	progress.report("exporting instance", 0, 0)
	out, err := runner.Run("incus", "export", remote+":"+req.Ref.Name, req.Dest, "--instance-only")
	if err != nil {
		return Result{}, fmt.Errorf("incus export: %s", commandError(out, err))
	}
	return finish(req.Dest, format, consistency)
}

// exportDisk pulls the VM's boot disk out of an instance archive and converts
// it to qcow2.
//
// Going through the archive rather than reaching into the storage pool is
// deliberate: the pool layout differs per driver (zfs, btrfs, dir, lvm), often
// needs root, and is not reachable at all for a remote instance. `incus export`
// works the same way everywhere and over the network, at the cost of writing
// the archive to scratch first. The caller's destination directory is where
// that lands, so a caller that has checked for space has checked for this too.
func (i Incus) exportDisk(ctx context.Context, req Request, remote string, consistency snapshot.Consistency, progress ProgressFunc) (Result, error) {
	archive := req.Dest + ".tar"
	defer os.Remove(archive)

	progress.report("exporting instance", 0, 0)
	// --compression=none because we immediately read the archive back: gzipping
	// several gigabytes only to gunzip them a second later is pure cost.
	out, err := runner.Run("incus", "export", remote+":"+req.Ref.Name, archive,
		"--instance-only", "--compression=none")
	if err != nil {
		return Result{}, fmt.Errorf("incus export: %s", commandError(out, err))
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	progress.report("extracting disk", 0, 0)
	raw := req.Dest + ".img"
	defer os.Remove(raw)
	if err := extractInstanceDisk(archive, raw); err != nil {
		return Result{}, err
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	progress.report("converting disk", 0, virtualSize(raw, "raw"))
	if out, err := runner.Run(qemuImg(), "convert", "-f", "raw", "-O", "qcow2", "-c", raw, req.Dest); err != nil {
		return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(out, err))
	}
	return finish(req.Dest, Qcow2, consistency)
}

// instanceDiskPaths are where Incus puts a VM's boot disk inside an instance
// archive. Both spellings exist across versions, and matching on the basename
// keeps this working if the prefix moves again.
var instanceDiskNames = []string{"virtual-machine.img", "root.img"}

// extractInstanceDisk copies the VM disk out of an instance archive.
//
// A container archive has no such member, and that is the error worth getting
// right: "this is a container, and a container has no disk image" is actionable,
// where a generic "not found in tar" is not.
func extractInstanceDisk(archive, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("reading the exported archive: %w", err)
	}
	defer f.Close()

	reader := tar.NewReader(f)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("reading the exported archive: %w", err)
		}
		if header.Typeflag != tar.TypeReg || !containsString(instanceDiskNames, filepath.Base(header.Name)) {
			continue
		}
		disk, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer disk.Close()
		if _, err := io.Copy(disk, reader); err != nil {
			return fmt.Errorf("extracting %s: %w", header.Name, err)
		}
		return nil
	}
	return unsupported("incus",
		"the exported archive holds no VM disk image, which means this instance is a container",
		"a container is a filesystem, not a disk; export it as incus-tar, or rebuild it as a VM")
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

func (Incus) running(remote, name string) bool {
	instances, err := incus.NewClient(remote).ListInstances()
	if err != nil {
		return false
	}
	for _, inst := range instances {
		if inst.Name == name {
			return strings.EqualFold(inst.Status, "running")
		}
	}
	return false
}

// ── Proxmox ───────────────────────────────────────────────────────
//
// vzdump writes a full backup of the VM (not just the boot disk) into a VMA
// archive on storage, the archive is downloaded, and the first disk is
// extracted and converted to qcow2.
//
// VMA extraction uses the `vma` tool (from pve-qemu-kvm). When it is not
// installed the adapter refuses with the package name, so an operator on a
// non-PVE host knows what to install rather than receiving a generic command-
// not-found.

type PVE struct{}

func (PVE) Formats() []Format { return []Format{Qcow2, RawGz} }

func (p PVE) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("proxmox", req.Format, p.Formats())
	if err != nil {
		return Result{}, err
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	client, err := proxmoxbe.ClientForContext(req.Ref.Context)
	if err != nil {
		return Result{}, fmt.Errorf("proxmox: no client for context %q: %w", req.Ref.Context, err)
	}

	progress.report("resolving guest", 0, 0)
	guest, err := client.Resolve(req.Ref.Name)
	if err != nil {
		return Result{}, err
	}

	// A container has no disk image — the same distinction the Incus adapter
	// already draws.
	if guest.Kind == proxmoxbe.KindLXC {
		return Result{}, unsupported("proxmox",
			fmt.Sprintf("%s is a container, and a container has no disk image", req.Ref.Name),
			"export it as a rootfs tarball from the container itself")
	}

	consistency := snapshot.Offline
	status, err := client.Status(req.Ref.Name)
	if err == nil && status.Status == "running" {
		// vzdump in snapshot mode snapshots the running guest first, producing
		// a crash-consistent capture.
		consistency = snapshot.Crash
	}

	archive := req.Dest + ".vma.zst"
	defer os.Remove(archive)

	progress.report("creating backup (vzdump)", 0, 0)
	if err := client.ExportDisk(req.Ref.Name, archive); err != nil {
		return Result{}, fmt.Errorf("proxmox: exporting %s: %w", req.Ref.Name, err)
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	// Extract the first disk from the VMA archive and convert to the
	// requested format.
	progress.report("extracting disk", 0, 0)
	raw := req.Dest + ".img"
	defer os.Remove(raw)
	if err := extractVMADisk(archive, raw); err != nil {
		return Result{}, fmt.Errorf("proxmox: extracting the disk from the backup: %w", err)
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	target := "qcow2"
	dest := req.Dest
	if format == RawGz {
		target, dest = "raw", req.Dest+".raw"
		defer os.Remove(dest)
	}

	progress.report("converting disk", 0, virtualSize(raw, "raw"))
	args := []string{"convert", "-f", "raw", "-O", target}
	if target == "qcow2" {
		args = append(args, "-c")
	}
	args = append(args, raw, dest)
	if out, err := runner.Run(qemuImg(), args...); err != nil {
		return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(out, err))
	}

	if format == RawGz {
		progress.report("compressing", 0, 0)
		if err := gzipFile(dest, req.Dest); err != nil {
			return Result{}, err
		}
	}
	return finish(req.Dest, format, consistency)
}

// extractVMADisk decompresses a vzdump archive (possibly zstd-compressed) and
// extracts the first disk image into destPath.
//
// The vma tool is part of pve-qemu-kvm and provides the only supported way to
// extract a disk image from a VMA archive without implementing the format
// ourselves.
func extractVMADisk(archive, dest string) error {
	// Check for the vma tool first, so a user on a non-PVE host gets a clear
	// message rather than a generic "not found".
	vmaBin := vmaBinaryFn()
	if vmaBin == "" {
		return unsupported("proxmox",
			"the vma tool is not installed (pve-qemu-kvm package)",
			"install pve-qemu-kvm or extract the archive manually with: vma extract <archive> <dir>")
	}

	workDir, err := os.MkdirTemp(filepath.Dir(dest), "corral-vma-")
	if err != nil {
		return fmt.Errorf("creating temp dir for vma extraction: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()
	// vma creates its target directory and refuses one that exists.
	extractDir := filepath.Join(workDir, "backup")

	// Decompress zst first if needed (vma can read .zst but the tool may not be
	// built with zstd support everywhere).
	vmaFile := archive
	if strings.HasSuffix(archive, ".zst") {
		decompressed := strings.TrimSuffix(archive, ".zst")
		defer os.Remove(decompressed)
		if out, err := runner.Run("zstd", "-d", archive, "-o", decompressed, "-f", "--no-progress"); err != nil {
			return fmt.Errorf("decompressing backup: %s", commandError(out, err))
		}
		vmaFile = decompressed
	}

	// Extract all files from the VMA archive into the temp dir.
	if out, err := runner.Run(vmaBin, "extract", vmaFile, extractDir); err != nil {
		return fmt.Errorf("vma extract: %s", commandError(out, err))
	}

	name, err := bootDiskOf(extractDir)
	if err != nil {
		return err
	}
	src := filepath.Join(extractDir, name)
	if err := os.Rename(src, dest); err != nil {
		// Cross-filesystem rename; fall back to copy. workDir goes at the end.
		if err := copyFile(src, dest); err != nil {
			return fmt.Errorf("moving extracted disk %s: %w", name, err)
		}
	}
	return nil
}

// vmaDiskName matches the disk images vma writes: disk-drive-scsi0.raw, or
// drive-scsi0.img. The group is the disk's slot. An efidisk or tpmstate image
// holds firmware state, not the guest's data, and does not match.
var vmaDiskName = regexp.MustCompile(`^(?:disk-)?drive-((?:scsi|virtio|sata|ide)[0-9]+)\.(?:raw|img)$`)

// bootDiskOf names the image of the guest's boot disk in an extracted backup:
// the first disk in the boot order of the guest's configuration, which vma
// extracts next to the images, or else the first disk there is.
func bootDiskOf(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("reading extracted backup: %w", err)
	}
	images := map[string]string{}
	first := ""
	for _, entry := range entries {
		if match := vmaDiskName.FindStringSubmatch(entry.Name()); match != nil {
			images[match[1]] = entry.Name()
			if first == "" {
				first = entry.Name()
			}
		}
	}
	if first == "" {
		return "", fmt.Errorf("no disk image found in the backup archive (expected drive-*.img or disk-drive-*.raw)")
	}
	conf, err := os.ReadFile(filepath.Join(dir, "qemu-server.conf"))
	if err != nil {
		return first, nil // an archive without a configuration has no boot order
	}
	for _, line := range strings.Split(string(conf), "\n") {
		if strings.HasPrefix(line, "[") {
			break // the sections below are snapshots
		}
		order, ok := strings.CutPrefix(line, "boot: order=")
		if !ok {
			continue
		}
		for _, slot := range strings.Split(strings.TrimSpace(order), ";") {
			if image, ok := images[slot]; ok {
				return image, nil
			}
		}
	}
	return first, nil
}

// TEST SEAM (no behavior change): lets tests simulate a host without the vma
// tool; production keeps the default lookup.
var vmaBinaryFn = vmaBinary

// vmaBinary looks for the vma tool the same way qemuImg looks for qemu-img.
func vmaBinary() string {
	if bin, err := runner.LookPath("vma"); err == nil {
		return bin
	}
	for _, base := range []string{"/usr/bin", "/usr/local/bin", "/usr/libexec/pve"} {
		candidate := filepath.Join(base, "vma")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

// copyFile copies a file from src to dst.
func copyFile(src, dst string) error {
	s, err := os.Open(src)
	if err != nil {
		return err
	}
	defer s.Close()
	d, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer d.Close()
	_, err = io.Copy(d, s)
	return err
}

// ── tool helpers ──────────────────────────────────────────────────

// qemuImg resolves qemu-img the way pkg/qemu does, so a brew-only host behaves
// the same here.
func qemuImg() string {
	if bin, err := runner.LookPath("qemu-img"); err == nil {
		return bin
	}
	for _, base := range []string{"/home/linuxbrew/.linuxbrew/bin", "/usr/bin", "/usr/local/bin"} {
		candidate := filepath.Join(base, "qemu-img")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "qemu-img"
}

// diskInfo is here for adapters that want the uncompressed size for progress.
type diskInfo struct {
	VirtualSize int64 `json:"virtual-size"`
}

// virtualSize reports a disk's uncompressed size, or 0 when qemu-img won't say.
// format names the image format when the caller knows it, so qemu-img does
// not guess it from the file's content.
func virtualSize(path, format string) int64 {
	args := []string{"info", "--output=json"}
	if format != "" {
		args = append(args, "-f", format)
	}
	out, err := runner.Run(qemuImg(), append(args, path)...)
	if err != nil {
		return 0
	}
	var info diskInfo
	if json.Unmarshal(out, &info) != nil {
		return 0
	}
	return info.VirtualSize
}

// ── VirtualBox ────────────────────────────────────────────────────
//
// VBoxManage export writes an OVA appliance: the OVF descriptor and every
// disk in one archive. A running or paused VM holds the session lock that
// export needs, so it is refused with the remedy rather than failing inside
// VBoxManage. A powered-off or saved VM exports offline-consistent.

type VirtualBox struct{}

func (VirtualBox) Formats() []Format { return []Format{OVA} }

func (v VirtualBox) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("virtualbox", req.Format, v.Formats())
	if err != nil {
		return Result{}, err
	}
	out, err := runner.Run("VBoxManage", "showvminfo", req.Ref.Name, "--machinereadable")
	if err != nil {
		return Result{}, fmt.Errorf("VBoxManage showvminfo %s: %s", req.Ref.Name, commandError(out, err))
	}
	switch state := vboxState(string(out)); state {
	case "running", "paused":
		return Result{}, unsupported("virtualbox",
			fmt.Sprintf("%s is %s, and VirtualBox exports only a powered-off or saved VM", req.Ref.Name, state),
			fmt.Sprintf("stop it first: corral stop %s", req.Ref.Name))
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}
	// VBoxManage refuses to overwrite an existing appliance.
	if err := os.Remove(req.Dest); err != nil && !os.IsNotExist(err) {
		return Result{}, err
	}
	progress.report("exporting appliance", 0, 0)
	if out, err := runner.Run("VBoxManage", "export", req.Ref.Name, "--output", req.Dest); err != nil {
		return Result{}, fmt.Errorf("VBoxManage export: %s", commandError(out, err))
	}
	return finish(req.Dest, format, snapshot.Offline)
}

// vboxState reads VMState from showvminfo --machinereadable output.
func vboxState(info string) string {
	for _, line := range strings.Split(info, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "VMState="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// ── XenServer/XCP-ng ──────────────────────────────────────────────
//
// The pool serves an XVA archive on its /export HTTP endpoint. XenAPI exports
// only a halted or suspended VM, so a running or paused one is refused with
// the remedy here rather than as a mid-download failure; what comes out is
// offline-consistent.

type Xen struct{}

func (Xen) Formats() []Format { return []Format{XVA} }

func (x Xen) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("xen", req.Format, x.Formats())
	if err != nil {
		return Result{}, err
	}
	client, err := xen.ClientForContext(req.Ref.Context)
	if err != nil {
		return Result{}, fmt.Errorf("xen: no client for context %q: %w", req.Ref.Context, err)
	}
	progress.report("resolving guest", 0, 0)
	ref, err := client.VMRef(req.Ref.Name)
	if err != nil {
		return Result{}, err
	}
	rec, err := client.VMRecord(ref)
	if err != nil {
		return Result{}, err
	}
	if rec.PowerState != "Halted" && rec.PowerState != "Suspended" {
		return Result{}, unsupported("xen",
			fmt.Sprintf("%s is %s, and the pool exports only a halted or suspended VM", req.Ref.Name, strings.ToLower(rec.PowerState)),
			fmt.Sprintf("stop it first: corral stop %s", req.Ref.Name))
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}
	progress.report("downloading XVA", 0, 0)
	body, err := client.Export(ctx, ref)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = body.Close() }()
	out, err := os.Create(req.Dest)
	if err != nil {
		return Result{}, err
	}
	if _, err := io.Copy(out, body); err != nil {
		_ = out.Close()
		_ = os.Remove(req.Dest)
		return Result{}, fmt.Errorf("xen: downloading %s: %w", req.Ref.Name, err)
	}
	if err := out.Close(); err != nil {
		return Result{}, err
	}
	return finish(req.Dest, format, snapshot.Offline)
}

// ── vSphere ───────────────────────────────────────────────────────
//
// vCenter serves the disk as a stream-optimized VMDK over an NFC lease on a
// temporary snapshot (pkg/vsphere.ExportDisk), and qemu-img converts it. A
// running guest keeps running: the export is quiesced when VMware Tools is
// there, crash-consistent when it is not, and says which.

type VSphere struct{}

func (VSphere) Formats() []Format { return []Format{Qcow2, RawGz} }

func (v VSphere) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("vsphere", req.Format, v.Formats())
	if err != nil {
		return Result{}, err
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	client, err := vsphere.ClientForContext(req.Ref.Context)
	if err != nil {
		return Result{}, fmt.Errorf("vsphere: no client for context %q: %w", req.Ref.Context, err)
	}
	if err := client.Connect(ctx); err != nil {
		return Result{}, err
	}

	vmdk := req.Dest + ".vmdk"
	defer func() { _ = os.Remove(vmdk) }()
	progress.report("downloading disk", 0, 0)
	exported, err := client.ExportDisk(ctx, req.Ref.Name, vmdk)
	if err != nil {
		return Result{}, err
	}
	consistency := snapshot.Crash
	switch exported {
	case vsphere.ExportOffline:
		consistency = snapshot.Offline
	case vsphere.ExportQuiesced:
		consistency = snapshot.Filesystem
	}
	if err := cancelled(ctx); err != nil {
		return Result{}, err
	}

	progress.report("converting disk", 0, virtualSize(vmdk, ""))
	if format == RawGz {
		raw := req.Dest + ".raw"
		defer func() { _ = os.Remove(raw) }()
		if out, err := runner.Run(qemuImg(), "convert", "-O", "raw", vmdk, raw); err != nil {
			return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(out, err))
		}
		progress.report("compressing", 0, 0)
		if err := gzipFile(raw, req.Dest); err != nil {
			return Result{}, err
		}
		return finish(req.Dest, format, consistency)
	}
	if out, err := runner.Run(qemuImg(), "convert", "-O", "qcow2", "-c", vmdk, req.Dest); err != nil {
		return Result{}, fmt.Errorf("qemu-img convert: %s", commandError(out, err))
	}
	return finish(req.Dest, format, consistency)
}

// ── Nutanix ───────────────────────────────────────────────────────
//
// Prism Central builds an OVA of the VM (vmm v4.1 content/ovas) and serves
// it for download; pkg/nutanix.ExportOVA deletes it from the catalog after.
// Prism Central does not document how it reads a running VM's disks, so a
// running source is disclosed as crash-consistent.

type Nutanix struct{}

func (Nutanix) Formats() []Format { return []Format{OVA} }

func (n Nutanix) Export(ctx context.Context, req Request, progress ProgressFunc) (Result, error) {
	format, err := pickFormat("nutanix", req.Format, n.Formats())
	if err != nil {
		return Result{}, err
	}
	if err := ensureDestDir(req.Dest); err != nil {
		return Result{}, err
	}
	client, err := nutanix.ClientForContext(req.Ref.Context)
	if err != nil {
		return Result{}, fmt.Errorf("nutanix: no client for context %q: %w", req.Ref.Context, err)
	}
	progress.report("building OVA", 0, 0)
	running, err := client.ExportOVA(ctx, req.Ref.Name, req.Dest)
	if err != nil {
		return Result{}, err
	}
	consistency := snapshot.Offline
	if running {
		consistency = snapshot.Crash
	}
	return finish(req.Dest, format, consistency)
}
