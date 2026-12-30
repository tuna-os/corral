//go:build bootc

// Package-local bootc plugin. Compiled only with `-tags bootc`; registers its
// implementations into the always-present seam in bootc_core.go. See that file
// for why bootc is opt-in.
package kubevirt

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
)

func init() {
	bootcBuildFunc = bootcBuildDisk
	bootcVMFunc = func(k Kube, name, namespace, pvcName, imageURI, sshKey, mem string, cpu int, node string) map[string]any {
		return k.generateBootcVM(name, namespace, pvcName, imageURI, sshKey, mem, cpu, node)
	}
	bootcRebuildFunc = bootcRebuild
	bootcResumeFunc = bootcResumeState
	bootcCleanupFunc = func(k Kube, builderName, namespace string) {
		k.cleanupBuilder(builderName, namespace)
	}
}

// The bootc disk is built inside a short-lived **builder VM**, not a pod. The
// builder runs `bootc install to-disk` against a block-mode PVC attached as a
// raw device, so the VM's full kernel does all the filesystem work. This is the
// only way to install images whose root fs or initramfs the *node* kernel can't
// handle — e.g. Universal Blue desktop images (bluefin/dakota) need btrfs +
// composefs, which the Talos node kernel lacks. The finished disk is
// self-bootable (GPT + ESP + bootloader), so the final VM boots it via UEFI
// firmware — no kernelBoot, no kernel/initrd/cmdline capture.

// bootcBuildTimeout bounds how long we wait for the builder VM to finish. The
// in-VM image pull + `bootc install to-disk` (ostree checkout of a multi-GB
// desktop image) can run well over half an hour on slow links. Override with
// CORRAL_BOOTC_BUILD_TIMEOUT (minutes).
func bootcBuildTimeout() time.Duration {
	if v := os.Getenv("CORRAL_BOOTC_BUILD_TIMEOUT"); v != "" {
		if m, err := strconv.Atoi(v); err == nil && m > 0 {
			return time.Duration(m) * time.Minute
		}
	}
	return 45 * time.Minute
}

// bootcRebuild rebuilds name's bootc disk from imageURI and restarts it. Used by
// `corral bootc rebuild/switch/upgrade` and the web Upgrade button. Steps: stop
// the VM (frees the RWO block disk) → delete the old disk PVC → build a fresh one
// from the image → start. The final VM references the disk PVC by name and boots
// it via UEFI, so no manifest patch is needed — the rebuilt disk just takes the
// same name. Sizing/networks/node on the VM are preserved. provisionScript is
// applied inside the newly installed root filesystem before the VM starts.
func bootcRebuild(k Kube, name, namespace, imageURI, sshPublicKey, diskSize, provisionScript string, progress io.Writer) error {
	if progress == nil {
		progress = os.Stderr
	}
	// Before the old disk is gone.
	if _, err := builderCA(); err != nil {
		return err
	}
	c := k.client(namespace)
	pvc := name + "-bootc-disk"

	// `--wipe` destroys the disk (incl. /var where the composefs SSH key lives),
	// so rebuild must re-bake the key. Callers without one (the web server pod has
	// no ~/.ssh) fall back to the key recorded on the VM at create time.
	if strings.TrimSpace(sshPublicKey) == "" {
		if out, err := k.runPkg("kubectl", "get", "vm", name, "-n", namespace,
			"-o", `jsonpath={.metadata.annotations.corral\.bootc/ssh-key}`); err == nil {
			sshPublicKey = strings.TrimSpace(string(out))
		}
	}
	if strings.TrimSpace(sshPublicKey) == "" {
		return fmt.Errorf("no SSH key for rebuild of %q (none provided and none recorded on the VM) — pass --ssh-key, or the rebuilt VM would be unreachable", name)
	}

	// Reuse the existing disk size unless the caller overrides it.
	if diskSize == "" {
		if out, err := k.runPkg("kubectl", "get", "pvc", pvc, "-n", namespace,
			"-o", "jsonpath={.spec.resources.requests.storage}"); err == nil {
			diskSize = strings.TrimSpace(string(out))
		}
	}

	fmt.Fprintf(progress, "Rebuilding %s from %s\n", name, imageURI)
	fmt.Fprintf(progress, "  Stopping VM to free the disk...\n")
	c.StopVM(name) // ignore: may already be stopped
	c.waitStopped(name)

	fmt.Fprintf(progress, "  Removing the old disk (%s)...\n", pvc)
	if _, err := k.runPkg("kubectl", "delete", "pvc", pvc, "-n", namespace, "--ignore-not-found"); err != nil {
		if _, werr := fmt.Fprintf(progress, "  warning: deleting %s: %v\n", pvc, err); werr != nil {
			return fmt.Errorf("writing progress: %w", werr)
		}
	}
	// Wait for the PVC to actually disappear so the rebuild's fresh PVC isn't a
	// no-op against a terminating one.
	for i := 0; i < 60; i++ {
		if _, err := k.runPkg("kubectl", "get", "pvc", pvc, "-n", namespace); err != nil {
			break
		}
		time.Sleep(2 * time.Second)
	}

	// Rebuild keeps whatever storage class the existing PVC used — "" tells
	// bootcBuildDisk to fall back to PreferredStorageClass(), same as before
	// storageClass existed as an explicit override. The account provision
	// script is applied after bootc installs the replacement disk.
	if _, err := bootcBuildDisk(k, name, namespace, imageURI, sshPublicKey, diskSize, "", provisionScript, nil, "", progress); err != nil {
		return fmt.Errorf("rebuild: %w", err)
	}

	// Keep the recorded image current (switch points the VM at a new image).
	c.patchVMMerge(name, fmt.Sprintf(`{"metadata":{"annotations":{"corral.bootc/image":%q}}}`, imageURI))

	fmt.Fprintf(progress, "  Starting %s on the new disk...\n", name)
	return c.StartVM(name)
}

// bootcBuildDisk orchestrates the on-cluster bootc disk build: it creates a
// block-mode target PVC, runs a short-lived builder VM that installs imageURI
// onto it via `bootc install to-disk`, waits for that VM to finish, then deletes
// the builder (keeping the disk). Progress/builder logs go to progress.
// storageClass "" falls back to PreferredStorageClass().
func bootcBuildDisk(k Kube, name, namespace, imageURI, sshPublicKey, diskSize, storageClass, provisionScript string, kargs []string, node string, progress io.Writer) (*BootcBuildResult, error) {
	if progress == nil {
		progress = os.Stderr
	}
	if diskSize == "" {
		diskSize = "80Gi"
	}
	if storageClass == "" {
		storageClass = k.PreferredStorageClass()
	}
	if _, err := builderCA(); err != nil {
		return nil, err
	}

	pvcName := name + "-bootc-disk"
	builderName := name + "-bootc-builder"

	fmt.Fprintf(progress, "Building bootc disk from %s\n", imageURI)
	fmt.Fprintf(progress, "  Disk:   pvc/%s (%s, block mode)\n", pvcName, diskSize)

	// Step 1: block-mode target PVC the builder VM installs onto as a raw device.
	pvc := bootcTargetPVC(k, name, namespace, diskSize, storageClass)
	data, err := json.Marshal(pvc)
	if err != nil {
		return nil, fmt.Errorf("marshaling PVC: %w", err)
	}
	if err := k.applyManifest(string(data)); err != nil {
		return nil, fmt.Errorf("creating disk PVC: %w", err)
	}

	// Step 2: the builder VM. Clean up any stale one first so cloud-init re-runs.
	k.cleanupBuilder(builderName, namespace)
	c := k.client(namespace)
	c.waitStopped(builderName)

	// The cloud-init script is larger than KubeVirt's 2 KB inline userData limit,
	// so deliver it via a Secret the VM references with cloudInitNoCloud.secretRef.
	secret := labelForVM(k.generateBuilderSecret(builderName+"-cloudinit", namespace, imageURI, sshPublicKey, provisionScript, kargs), name)
	sdata, err := json.Marshal(secret)
	if err != nil {
		return nil, fmt.Errorf("marshaling builder secret: %w", err)
	}
	if err := k.applyManifest(string(sdata)); err != nil {
		return nil, fmt.Errorf("creating builder secret: %w", err)
	}

	builder := generateBuilderVM(builderName, namespace, pvcName, builderName+"-cloudinit", imageURI, kargs, node)
	bdata, err := json.Marshal(builder)
	if err != nil {
		return nil, fmt.Errorf("marshaling builder VM: %w", err)
	}
	if err := k.applyManifest(string(bdata)); err != nil {
		return nil, fmt.Errorf("creating builder VM: %w", err)
	}
	if err := c.StartVM(builderName); err != nil {
		k.bestEffort("kubectl", "delete", "vm", builderName, "-n", namespace, "--ignore-not-found")
		return nil, fmt.Errorf("starting builder VM: %w", err)
	}

	// Step 3: wait for the builder to install the disk (streaming its serial log).
	// If this process gets interrupted here (Ctrl+C, SSH drop), the builder VM
	// keeps running/finishes independently — see bootcResumeState, which lets a
	// later `corral bootc create --resume` pick up from here instead of Step 4.
	fmt.Fprintf(progress, "  Builder VM started — installing (this can take 20-40 min)...\n")
	if err := k.waitForBuilderVM(builderName, namespace, progress); err != nil {
		k.cleanupBuilder(builderName, namespace)
		return nil, fmt.Errorf("bootc build failed: %w", err)
	}

	// Step 4: delete the builder VM + its cloud-init secret (keeps the disk PVC).
	k.cleanupBuilder(builderName, namespace)

	fmt.Fprintf(progress, "  Disk ready: pvc/%s\n", pvcName)
	return &BootcBuildResult{PVCName: pvcName}, nil
}

// cleanupBuilder deletes the builder VM and its cloud-init secret, leaving
// the disk PVC (which the final VM boots from) untouched.
func (k Kube) cleanupBuilder(builderName, namespace string) {
	k.bestEffort("kubectl", "delete", "vm", builderName, "-n", namespace, "--ignore-not-found")
	k.bestEffort("kubectl", "delete", "secret", builderName+"-cloudinit", "-n", namespace, "--ignore-not-found")
}

// bootcResumeState checks whether name has a completed-but-unfinished bootc
// build: a builder VM that reports "Succeeded" (the guest shut itself down)
// and a disk PVC that says CORRAL_BUILD_OK — the state left behind when the CLI that
// started the build is interrupted (Ctrl+C, SSH drop) before it can run
// Step 4/create the final VM. imageURI is read back from the annotation
// generateBuilderVM records. ready=false means there's nothing to resume;
// failed=true means a builder exists but didn't succeed (don't resume, the
// caller should report the failure and let the user retry a fresh build).
func bootcResumeState(k Kube, name, namespace string) (imageURI, pvcName string, ready, failed bool) {
	builderName := name + "-bootc-builder"
	pvcName = name + "-bootc-disk"

	out, err := k.runPkg("kubectl", "get", "vm", builderName, "-n", namespace,
		"-o", `jsonpath={.metadata.annotations.corral\.bootc/image}`)
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return "", pvcName, false, false // no builder (or no annotation) — nothing to resume
	}
	imageURI = strings.TrimSpace(string(out))

	phase := k.builderVMIPhase(builderName, namespace)
	if phase != "Succeeded" {
		return imageURI, pvcName, false, phase == "Failed"
	}

	if _, err := k.runPkg("kubectl", "get", "pvc", pvcName, "-n", namespace); err != nil {
		return imageURI, pvcName, false, false // builder succeeded but the disk is gone — can't resume
	}
	// A build that failed powers off too.
	if result, err := k.bootcDiskResult(builderName, namespace); err != nil || result != buildOK {
		return imageURI, pvcName, false, true
	}
	return imageURI, pvcName, true, false
}

// bootcTargetPVC builds the target PVC manifest for a bootc disk build.
func bootcTargetPVC(k Kube, name, namespace, size, storageClass string) map[string]any {
	rawPVC := generateBlockPVC(name+"-bootc-disk", namespace, size, storageClass)
	// Keep RWO+Filesystem when RWX is only supported in Block mode:
	// generateBlockPVC pins volumeMode=Filesystem for disk.img (local-path
	// lacks Block support and bootcDiskResult mounts /disk/disk.img).
	if claim := k.storageClaimSpec(storageClass); claim.VolumeMode == "" {
		applyStorageClaimSpec(rawPVC["spec"].(map[string]any), storageClass, claim)
	}
	return labelForVM(rawPVC, name)
}

// generateBlockPVC returns a block-mode PVC manifest. The builder VM attaches it
// as a raw device so `bootc install to-disk` can partition and format it.
func generateBlockPVC(name, namespace, size, storageClass string) map[string]any {
	pvc := GeneratePVC(name, namespace, size)
	spec := pvc["spec"].(map[string]any)
	// Filesystem, not Block: KubeVirt file-backed disks work on every
	// provisioner (local-path can't do Block volumes at all), and the guest
	// still sees a plain virtio block device either way.
	spec["volumeMode"] = "Filesystem"
	if storageClass != "" {
		spec["storageClassName"] = storageClass
	}
	return pvc
}

// builderImage is the containerdisk the builder VM boots. It needs a full kernel
// (btrfs/loop), podman, and cloud-init — a stock Fedora cloud image fits.
func builderImage() string {
	if v := strings.TrimSpace(os.Getenv("CORRAL_BOOTC_BUILDER_IMAGE")); v != "" {
		return v
	}
	return "quay.io/containerdisks/fedora:42"
}

// generateBuilderVM builds the short-lived VM that installs imageURI onto the
// block PVC. cloud-init runs `bootc install to-disk` and the post-install fixups,
// then powers off; bootcBuildDisk watches the serial console for the result.
//
// The cloud-init script auto-detects the image's backend:
//   - composefs (Universal Blue desktop: no bootupd) → `--composefs-backend
//     --filesystem btrfs`, then re-extract the real kernel/initrd over bootc's
//     EROFS-zero-filled copies on the ESP, and inject the root SSH key manually
//     (--root-ssh-authorized-keys is a no-op on composefs).
//   - ostree (server bootc: ships bootupd) → plain `bootc install to-disk` (xfs).
//
// Both paths add `console=ttyS0 systemd.wants=sshd.service systemd.wants=ssh.service`
// to the BLS entries — desktop images ship sshd disabled, and corral reaches VMs
// over SSH. Debian and Ubuntu name the unit ssh.service; their sshd.service is
// only an alias that `systemctl enable` creates, so a disabled image has none.
// builderScript returns the cloud-init the builder VM runs, with the image,
// SSH key and kernel arguments substituted in.
func builderScript(imageURI, sshPublicKey, provisionScript string, kargs []string) string {
	return Kube{}.builderScript(imageURI, sshPublicKey, provisionScript, kargs)
}

func (k Kube) builderScript(imageURI, sshPublicKey, provisionScript string, kargs []string) string {
	return strings.NewReplacer(
		"__IMAGE__", imageURI,
		"__SSHKEY__", strings.TrimSpace(sshPublicKey),
		"__MIRRORCONF__", k.builderMirrorConf(),
		"__CAB64__", builderCAB64(),
		"__PROVISIONB64__", base64.StdEncoding.EncodeToString([]byte(provisionScript)),
		"__RUNNERB64__", base64.StdEncoding.EncodeToString([]byte(bootc.InstalledRootRunner)),
		"__KARGS__", BootcKargFlags(kargs),
	).Replace(builderCloudInit)
}

// registryCache identifies the in-cluster pull-through cache Service.
const (
	registryCacheService   = "registry-cache"
	registryCacheNamespace = "corral"
	registryCachePort      = "5000"
)

// bootcRegistryMirror is the pull-through cache host:port for the builder's
// podman. It is DEFAULT-ON when the cache is deployed: if the registry-cache
// Service exists, builds route ghcr.io through it automatically (deploy
// registry-cache.yaml to turn it on). When the cache is absent, this returns ""
// and builds pull directly exactly as before — so there's no regression for
// clusters without it. CORRAL_REGISTRY_MIRROR overrides the host; set it to
// "off"/"none" to force-disable even when the cache is present.
func bootcRegistryMirror() string {
	return Kube{}.bootcRegistryMirror()
}

func (k Kube) bootcRegistryMirror() string {
	switch v := strings.TrimSpace(os.Getenv("CORRAL_REGISTRY_MIRROR")); strings.ToLower(v) {
	case "":
		return k.detectRegistryCache() // default: use the cache when it's deployed
	case "off", "none", "false", "0":
		return ""
	default:
		return v
	}
}

// detectRegistryCache returns the cache Service's cluster DNS host:port when the
// Service exists, else "". Probed per build (builds are infrequent).
func (k Kube) detectRegistryCache() string {
	out, err := k.runPkg("kubectl", "get", "svc", registryCacheService,
		"-n", registryCacheNamespace, "-o", "jsonpath={.metadata.name}")
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return ""
	}
	return registryCacheService + "." + registryCacheNamespace + ".svc.cluster.local:" + registryCachePort
}

// builderMirrorConf renders the registries.conf.d body that points the builder's
// podman at the cache for ghcr.io (where the heavy desktop bootc images live),
// indented to sit under `content: |`. Empty (a harmless empty drop-in) when no
// mirror is configured. See deploy/registry-cache.yaml.
func (k Kube) builderMirrorConf() string {
	host := k.bootcRegistryMirror()
	if host == "" {
		return ""
	}
	lines := []string{
		`[[registry]]`,
		`prefix = "ghcr.io"`,
		`location = "ghcr.io"`,
		`[[registry.mirror]]`,
		fmt.Sprintf(`location = %q`, host),
	}
	// The cache in the cluster has no TLS. A mirror of the site, whose certificate
	// the builder knows, must have it.
	if builderCAB64() == "" || strings.TrimSpace(os.Getenv("CORRAL_REGISTRY_MIRROR")) == "" {
		lines = append(lines, `insecure = true`)
	}
	return strings.Join(lines, "\n      ") // 6-space indent under content: |
}

// generateBuilderSecret holds the cloud-init userData (too large for KubeVirt's
// 2 KB inline limit) for the builder VM to reference via cloudInitNoCloud.secretRef.
func generateBuilderSecret(name, namespace, imageURI, sshPublicKey, provisionScript string, kargs []string) map[string]any {
	return Kube{}.generateBuilderSecret(name, namespace, imageURI, sshPublicKey, provisionScript, kargs)
}

func (k Kube) generateBuilderSecret(name, namespace, imageURI, sshPublicKey, provisionScript string, kargs []string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels":    map[string]any{"corral-bootc-builder": name},
		},
		"stringData": map[string]any{"userdata": k.builderScript(imageURI, sshPublicKey, provisionScript, kargs)},
	}
}

// generateBuilderVM builds the short-lived builder VM manifest. imageURI is
// recorded as an annotation — not used by the builder itself (it's baked
// into the cloud-init secret instead) but read back by bootcResumeState if
// the CLI that started the build gets interrupted before it can create the
// final VM: the annotation is what lets a later `--resume` recover it. kargs
// are recorded the same way (see BootcBuiltKargs): a resume cannot install
// a kernel argument, so it checks the ones this build did.
func generateBuilderVM(name, namespace, pvcName, secretName, imageURI string, kargs []string, node string) map[string]any {
	disk := func(n string, extra map[string]any) map[string]any {
		d := map[string]any{"name": n, "disk": map[string]any{"bus": "virtio"}}
		for k, v := range extra {
			d[k] = v
		}
		return d
	}

	vmSpec := map[string]any{
		"runStrategy": "Manual",
		"template": map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"kubevirt.io/vm": name}},
			"spec": map[string]any{
				"domain": map[string]any{
					"cpu":    cpuSpec(2),
					"memory": memSpec(4096),
					"devices": map[string]any{
						"logSerialConsole": true,
						"disks": []map[string]any{
							disk("rootdisk", nil),
							disk("scratch", map[string]any{"serial": "scratch"}),
							disk("target", map[string]any{"serial": "target"}),
							disk("cloudinit", nil),
						},
						"interfaces": []map[string]any{
							{"name": "default", "masquerade": map[string]any{}},
						},
					},
				},
				"networks": []map[string]any{{"name": "default", "pod": map[string]any{}}},
				"volumes": []map[string]any{
					{"name": "rootdisk", "containerDisk": map[string]any{"image": builderImage()}},
					{"name": "scratch", "emptyDisk": map[string]any{"capacity": "40Gi"}},
					{"name": "target", "persistentVolumeClaim": map[string]any{"claimName": pvcName}},
					{"name": "cloudinit", "cloudInitNoCloud": map[string]any{
						"secretRef": map[string]any{"name": secretName},
					}},
				},
			},
		},
	}

	// Pin the builder to a node when asked. local-path disks are node-bound
	// (WaitForFirstConsumer), so pinning the builder guarantees the final VM —
	// which mounts that same PVC — can schedule on the same node.
	if node != "" {
		vmSpec["template"].(map[string]any)["spec"].(map[string]any)["nodeSelector"] =
			map[string]any{"kubernetes.io/hostname": node}
	}

	annotations := map[string]any{"corral.bootc/image": imageURI}
	if len(kargs) > 0 {
		annotations[bootcKargsAnnotation] = strings.Join(kargs, " ")
	}
	return map[string]any{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachine",
		"metadata": map[string]any{
			"name":        name,
			"namespace":   namespace,
			"labels":      map[string]any{"corral-bootc-builder": name},
			"annotations": annotations,
		},
		"spec": vmSpec,
	}
}

// builderCloudInit is the #cloud-config the builder VM runs. __IMAGE__,
// __SSHKEY__, __MIRRORCONF__, __PROVISIONB64__ and __KARGS__ are substituted
// by builderScript. Markers CORRAL_BUILD_OK / CORRAL_BUILD_FAIL on the serial
// console and in sector 40 of the disk signal the result to waitForBuilderVM.
const builderCloudInit = `#cloud-config
write_files:
  - path: /etc/containers/registries.conf.d/corral-mirror.conf
    content: |
      __MIRRORCONF__
  - path: /root/corral-ca.b64
    content: "__CAB64__"
  - path: /root/buildkey.pub
    content: "__SSHKEY__"
  - path: /root/provision.b64
    content: "__PROVISIONB64__"
  - path: /root/runner.b64
    content: "__RUNNERB64__"
  - path: /root/build.sh
    permissions: '0755'
    content: |
      #!/bin/bash
      exec > >(tee /dev/ttyS0) 2>&1
      set -x
      # Corral reads the result from the disk: the console can lose it. Sector 40
      # is between the partition table and the first partition, which begins at 1 MiB.
      result() {
        echo "$1"
        echo "$1" > /dev/ttyS0 2>/dev/null || true
        printf '%-512s' "$1" | dd of=/dev/disk/by-id/virtio-target bs=512 seek=40 conv=notrunc,fsync status=none
      }
      # A disk that was built before has a result, which must go first.
      result CORRAL_BUILD_START
      mkfs.xfs -f /dev/disk/by-id/virtio-scratch
      mount /dev/disk/by-id/virtio-scratch /var/lib/containers
      # Blob downloads stage in $TMPDIR (default /var/tmp) before landing in
      # storage — on the ~4G containerdisk rootfs that ENOSPCs on desktop
      # images. Stage on the scratch disk instead.
      mkdir -p /var/lib/containers/tmp
      export TMPDIR=/var/lib/containers/tmp
      # Disable zstd:chunked partial pulls: they need multi-range HTTP GETs,
      # GHCR's blob CDN answers those with 501 Unsupported client range, and
      # this podman errors out instead of falling back to a full pull.
      printf '[storage]\ndriver = "overlay"\nrunroot = "/run/containers/storage"\ngraphroot = "/var/lib/containers/storage"\n\n[storage.options.pull_options]\nenable_partial_images = "false"\n' > /etc/containers/storage.conf
      # A registry with a certificate of the site.
      if [ -s /root/corral-ca.b64 ]; then
        base64 -d /root/corral-ca.b64 > /etc/pki/ca-trust/source/anchors/corral.pem && update-ca-trust \
          || { result "CORRAL_BUILD_FAIL ca"; sync; sleep 2; poweroff; exit 1; }
      fi
      IMG=__IMAGE__
      podman pull "$IMG" || { result "CORRAL_BUILD_FAIL pull"; sync; sleep 2; poweroff; exit 1; }
      # Inspect real GRUB update payloads, not just bootupctl: Marlin ships
      # both executables but installs with systemd-boot/composefs. Never run
      # image commands for this probe (foreign architecture/uutils).
      CTR=$(podman create "$IMG" /corral-probe-does-not-execute) || { result "CORRAL_BUILD_FAIL probe"; sync; sleep 2; poweroff; exit 1; }
      imghas() { podman cp "$CTR:$1" - >/dev/null 2>&1; }
      imgEFI() { podman cp "$CTR:$1" - 2>/dev/null | tar -tf - 2>/dev/null | grep -Eq "/$2[^/]*\\.efi$"; }
      if imgEFI /usr/lib/bootupd/updates/EFI grub \
        || { imghas /usr/lib/bootupd/updates/EFI.json && imgEFI /usr/lib/efi/grub2 grub && imgEFI /usr/lib/efi/shim shim; }; then
        BACKEND_KIND=ostree
      elif imghas /usr/lib/systemd/boot/efi/systemd-bootx64.efi \
        || imghas /usr/lib/systemd/boot/efi/systemd-bootaa64.efi; then
        BACKEND_KIND=composefs
      else
        BACKEND_KIND=ostree
      fi
      echo "CORRAL_BACKEND=$BACKEND_KIND"
      if [ "$BACKEND_KIND" = composefs ]; then
        # composefs backend installs systemd-boot to the ESP removable path itself.
        COMPOSEFS=1; FS=btrfs; BACKEND=--composefs-backend
        if imghas /usr/sbin/mkfs.ext4 || imghas /usr/bin/mkfs.ext4; then FS=ext4; fi
      else
        # ostree backend installs the bootloader via bootupd, which by default
        # only writes EFI/<vendor>/ + an efibootmgr NVRAM entry. A fresh VM has
        # empty NVRAM, so it needs the removable fallback path EFI/BOOT/BOOTX64.EFI
        # — that's exactly what --generic-image adds (and it skips firmware changes).
        COMPOSEFS=0; FS=xfs; BACKEND=--generic-image
        # bootc formats the root with the image's own mkfs, so an image that
        # ships no xfsprogs (Hummingbird-based desktops carry btrfs-progs
        # only) fails "Creating rootfs: No such file or directory" on xfs.
        if ! imghas /usr/sbin/mkfs.xfs && ! imghas /usr/bin/mkfs.xfs; then
          if imghas /usr/sbin/mkfs.btrfs || imghas /usr/bin/mkfs.btrfs; then FS=btrfs; fi
        fi
      fi
      echo "CORRAL_COMPOSEFS=$COMPOSEFS FS=$FS"
      podman run --rm --privileged --pid=host --security-opt label=type:unconfined_t \
        -v /var/lib/containers:/var/lib/containers -v /dev:/dev -v /root/buildkey.pub:/buildkey.pub:ro \
        "$IMG" bootc install to-disk $BACKEND --filesystem "$FS" --wipe__KARGS__ \
        --root-ssh-authorized-keys /buildkey.pub /dev/disk/by-id/virtio-target \
        || { result "CORRAL_BUILD_FAIL install"; sync; sleep 2; poweroff; exit 1; }
      udevadm settle
      # ESP partition index varies by layout (--generic-image, backend);
      # probe for the FAT partition that actually contains /EFI.
      mkdir -p /mnt/esp
      ESP_OK=0
      for P in 1 2 3; do
        if mount /dev/disk/by-id/virtio-target-part$P /mnt/esp 2>/dev/null; then
          if [ -d /mnt/esp/EFI ]; then ESP_OK=1; break; fi
          umount /mnt/esp
        fi
      done
      [ "$ESP_OK" = 1 ] || { result "CORRAL_BUILD_FAIL espmount"; sync; sleep 2; poweroff; exit 1; }
      if [ "$COMPOSEFS" = 1 ]; then
        # bootc's composefs backend writes the ESP kernel/initrd from the EROFS
        # store, which zero-fills large files past the inline threshold (corrupt
        # 200MB initrd -> "Volume corrupt" at boot). Re-extract the real bytes
        # from $CTR (created for detection above).
        podman cp "$CTR":/usr/lib/modules /scratch_mods
        KVER=$(ls /scratch_mods | head -1)
        D=$(ls -d /mnt/esp/EFI/Linux/bootc_composefs-* | head -1)
        cp -f /scratch_mods/$KVER/vmlinuz "$D/vmlinuz"
        cp -f /scratch_mods/$KVER/initramfs.img "$D/initrd"
        # --root-ssh-authorized-keys is a no-op on composefs; /root -> /var/roothome
        # and /var comes from state/os/default/var. Write the key where it lands.
        mkdir -p /mnt/root; mount /dev/disk/by-id/virtio-target-part3 /mnt/root
        SSHDIR=/mnt/root/state/os/default/var/roothome/.ssh
        mkdir -p "$SSHDIR"; chmod 700 "$SSHDIR"
        cp /root/buildkey.pub "$SSHDIR/authorized_keys"; chmod 600 "$SSHDIR/authorized_keys"; chown -R 0:0 "$SSHDIR"
        sync; umount /mnt/root
      fi
      # console + sshd on the BLS entries (composefs: on ESP).
      for E in /mnt/esp/loader/entries/*.conf; do
        [ -f "$E" ] && (grep -q 'systemd.wants=sshd.service' "$E" \
          || sed -i 's#^options #options console=ttyS0 systemd.wants=sshd.service systemd.wants=ssh.service #' "$E")
      done
      sync; umount /mnt/esp
      if [ "$COMPOSEFS" != 1 ]; then
        # ostree keeps BLS under the root /boot.
        mkdir -p /mnt/root; mount /dev/disk/by-id/virtio-target-part3 /mnt/root 2>/dev/null
        for E in /mnt/root/boot/loader/entries/*.conf; do
          [ -f "$E" ] && (grep -q 'systemd.wants=sshd.service' "$E" \
            || sed -i 's#^options #options console=ttyS0 systemd.wants=sshd.service systemd.wants=ssh.service #' "$E")
        done
        sync; umount /mnt/root 2>/dev/null
      fi
      # Run the provisioning script against the installed deployment. The
      # script and its runner travel base64-encoded in their own write_files
      # entries: embedding them verbatim here put their lines at column 0,
      # which terminated this YAML block literal and broke the cloud-config.
      # The runner executes in the image's own container (its /usr is the
      # deployment's /usr) and assembles the booted view: deployment /etc,
      # stateroot /var. The raw root partition is not a usable chroot.
      # The runner's own output never reaches the console (the tee to ttyS0
      # above can die early), so it is traced into a file and, on failure,
      # its tail goes straight to ttyS0 as CORRAL_PROVISION_OUT lines.
      if [ -s /root/provision.b64 ]; then
        mkdir -p /root/corral-provision /mnt/root
        base64 -d /root/provision.b64 > /root/corral-provision/provision.sh
        base64 -d /root/runner.b64 > /root/corral-provision/runner.sh
        chmod 0600 /root/corral-provision/provision.sh /root/corral-provision/runner.sh
        mount /dev/disk/by-id/virtio-target-part3 /mnt/root || {
          result "CORRAL_BUILD_FAIL rootmount"
          sync; sleep 2; poweroff; exit 1
        }
        if ! podman run --rm --privileged --network=none --security-opt label=type:unconfined_t \
          -v /mnt/root:/corral-sysroot -v /root/corral-provision:/corral-provision:ro \
          "$IMG" sh -x /corral-provision/runner.sh /corral-sysroot /corral-provision/provision.sh > /root/provision.out 2>&1; then
          sed 's/^/CORRAL_PROVISION_OUT: /' /root/provision.out | tail -n 80 > /dev/ttyS0 2>/dev/null || true
          result "CORRAL_BUILD_FAIL provision"
          sync; sleep 2; poweroff; exit 1
        fi
        grep '^CORRAL_BUILD_NOTE ' /root/provision.out > /dev/ttyS0 2>/dev/null || true
        rm -rf /root/corral-provision
        sync; umount /mnt/root
      fi

      result CORRAL_BUILD_OK
      sync; sleep 2; poweroff
runcmd:
  - [ bash, -c, "nohup /root/build.sh &" ]
`

// builderProgressRe selects the meaningful build lines worth streaming to the
// caller from the (very verbose) serial console.
var builderProgressRe = regexp.MustCompile(`CORRAL_|bootc install|Installing|Initializing|Creating root|Bootloader|systemd-boot|Finalizing|podman pull|KVER=|error|[Ff]ail`)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;:]*[a-zA-Z]`)

// buildOK is what a build that is done says.
const buildOK = "CORRAL_BUILD_OK"

var builderPoll = 5 * time.Second // tests make it short

// waitForBuilderVM polls the builder VM's serial console (via the virt-launcher
// pod's guest-console-log) until it prints CORRAL_BUILD_OK or CORRAL_BUILD_FAIL,
// or the VMI ends, streaming relevant lines to progress. A builder that ended
// without a word on the console has its result on the disk. Without a result, the
// build failed. Times out per bootcBuildTimeout.
func (k Kube) waitForBuilderVM(name, namespace string, progress io.Writer) error {
	deadline := time.Now().Add(bootcBuildTimeout())
	seen := map[string]bool{}
	var lastFail string
	var pull pullTrouble

	emit := func(log string) (ok, fail bool) {
		for _, line := range strings.Split(log, "\n") {
			clean := strings.TrimRight(ansiRe.ReplaceAllString(line, ""), "\r")
			if strings.Contains(clean, "CORRAL_BUILD_OK") {
				ok = true
			}
			if i := strings.Index(clean, "CORRAL_BUILD_FAIL"); i >= 0 {
				lastFail = strings.TrimSpace(clean[i:])
				fail = true
			}
			if builderProgressRe.MatchString(clean) && !seen[clean] {
				seen[clean] = true
				fmt.Fprintf(progress, "  %s\n", strings.TrimSpace(clean))
			}
		}
		return
	}

	for time.Now().Before(deadline) {
		log := k.builderSerialLog(name, namespace)
		if log == "" {
			if err := pull.check(k, name, namespace, progress); err != nil {
				return err
			}
		} else {
			ok, fail := emit(log)
			if ok {
				return nil
			}
			if fail {
				return fmt.Errorf("builder reported failure (%s)", lastFail)
			}
		}
		if phase := k.builderVMIPhase(name, namespace); phase == "Succeeded" || phase == "Failed" {
			result, err := k.bootcDiskResult(name, namespace)
			if err != nil {
				// Then the console is all there is. Right after poweroff the
				// logs of the virt-launcher pod can be empty for some seconds.
				for range 12 {
					time.Sleep(builderPoll)
					if log := k.builderSerialLog(name, namespace); log != "" {
						ok, fail := emit(log)
						if ok {
							return nil
						}
						if fail {
							return fmt.Errorf("builder reported failure (%s)", lastFail)
						}
						break
					}
				}
				return fmt.Errorf("the builder VM ended (%s), and its result cannot be read: %w", phase, err)
			}
			switch {
			case result == buildOK:
				return nil
			case strings.HasPrefix(result, "CORRAL_BUILD_FAIL"):
				return fmt.Errorf("builder reported failure (%s)", result)
			}
			return fmt.Errorf("the builder VM ended (%s) before the build was done", phase)
		}
		time.Sleep(builderPoll)
	}
	return fmt.Errorf("timeout waiting for bootc build (%d minutes)", int(bootcBuildTimeout()/time.Minute))
}

// bootcDiskResult reads the result that the builder wrote on the disk, with a
// short-lived pod. It is empty when there is none. An error means that nobody knows.
func (k Kube) bootcDiskResult(builderName, namespace string) (string, error) {
	base := strings.TrimSuffix(builderName, "-bootc-builder")
	podName := base + "-sizecheck" // delete.go knows this name

	manifest := fmt.Sprintf(`{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": {"name": %q, "namespace": %q, "labels": {%q: %q}},
		"spec": {
			"restartPolicy": "Never",
			"containers": [{"name": "c", "image": %q,
				"securityContext": {"runAsUser": 0},
				"command": ["sh", "-c", "set -o pipefail; dd if=/disk/disk.img bs=512 skip=40 count=1 status=none | tr -cd 'A-Za-z_ '"],
				"volumeMounts": [{"name": "d", "mountPath": "/disk", "readOnly": true}]}],
			"volumes": [{"name": "d", "persistentVolumeClaim": {"claimName": %q}}]
		}
	}`, podName, namespace, VMLabel, base, k.diskReaderImage(builderName, namespace), base+"-bootc-disk")

	// One from a prior attempt would answer for the prior build.
	remove := func() {
		k.bestEffort("kubectl", "delete", "pod", podName, "-n", namespace, "--ignore-not-found")
	}
	remove()
	if _, err := k.runPkgStdin(manifest, "kubectl", "apply", "-f", "-"); err != nil {
		return "", fmt.Errorf("start pod %s: %w", podName, err)
	}
	defer remove()

	phase := ""
	for range 40 {
		out, err := k.runPkg("kubectl", "get", "pod", podName, "-n", namespace, "-o", "jsonpath={.status.phase}")
		if phase = strings.TrimSpace(string(out)); err == nil && (phase == "Succeeded" || phase == "Failed") {
			break
		}
		time.Sleep(builderPoll)
	}
	if phase != "Succeeded" {
		return "", fmt.Errorf("pod %s, which reads the disk, is %q", podName, phase)
	}
	out, err := k.runPkg("kubectl", "logs", podName, "-c", "c", "-n", namespace)
	if err != nil {
		return "", fmt.Errorf("read the log of pod %s: %w", podName, err)
	}
	for _, line := range strings.Split(string(out), "\n") { // dd counts its records too
		if i := strings.Index(line, "CORRAL_BUILD_"); i >= 0 {
			return strings.TrimSpace(line[i:]), nil
		}
	}
	return "", nil
}

// builderSerialLog returns the captured serial console of the builder VM, read
// from its virt-launcher pod's guest-console-log container. Empty if not ready.
func (k Kube) builderSerialLog(name, namespace string) string {
	pod := k.builderLauncherPod(name, namespace)
	if pod == "" {
		return ""
	}
	out, err := k.runPkg("kubectl", "logs", pod, "-c", "guest-console-log", "-n", namespace)
	if err != nil {
		return ""
	}
	return string(out)
}

func (k Kube) builderLauncherPod(name, namespace string) string {
	out, err := k.runPkg("kubectl", "get", "pod", "-n", namespace,
		"-l", "kubevirt.io/created-by",
		"--field-selector=status.phase!=Failed",
		"-o", "jsonpath={range .items[*]}{.metadata.name}{\"\n\"}{end}")
	if err != nil {
		return ""
	}
	want := "virt-launcher-" + name + "-"
	for _, p := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.HasPrefix(p, want) {
			return p
		}
	}
	return ""
}

func (k Kube) builderVMIPhase(name, namespace string) string {
	out, err := k.runPkg("kubectl", "get", "vmi", name, "-n", namespace,
		"-o", "jsonpath={.status.phase}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// generateBootcVM builds the final VM manifest: it boots the installed block-mode
// disk PVC via UEFI firmware + the bootloader bootc installed (systemd-boot or
// GRUB). No kernelBoot — the disk is fully self-bootable.
func generateBootcVM(name, namespace, pvcName, imageURI, sshKey, mem string, cpu int, node string) map[string]any {
	return Kube{}.generateBootcVM(name, namespace, pvcName, imageURI, sshKey, mem, cpu, node)
}

// generateBootcVM is the context-bound form of the package-level helper.
func (k Kube) generateBootcVM(name, namespace, pvcName, imageURI, sshKey, mem string, cpu int, node string) map[string]any {
	if mem == "" {
		mem = "4Gi"
	}
	if cpu == 0 {
		cpu = 2
	}

	spec := map[string]any{
		"running": false,
		"template": map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"kubevirt.io/vm": name}},
			"spec": map[string]any{
				"domain": map[string]any{
					"cpu":     cpuSpec(cpu),
					"memory":  memSpec(parseMem(mem)),
					"machine": map[string]any{"type": "q35"},
					"firmware": map[string]any{
						"bootloader": map[string]any{
							"efi": map[string]any{"secureBoot": false},
						},
					},
					"devices": map[string]any{
						"disks": []map[string]any{
							{
								"name":      "rootdisk",
								"disk":      map[string]any{"bus": "virtio"},
								"bootOrder": 1,
							},
						},
						"interfaces": []map[string]any{
							{"name": "default", "masquerade": map[string]any{}},
						},
						// An absolute pointer, as GenerateVM gives every other VM:
						// the default PS/2 mouse is relative, so noVNC clicks on a
						// bootc desktop land far from where they were aimed.
						"inputs": []map[string]any{
							{"type": "tablet", "bus": "usb", "name": "tablet"},
						},
					},
				},
				"networks": []map[string]any{{"name": "default", "pod": map[string]any{}}},
				"volumes": []map[string]any{
					{"name": "rootdisk", "persistentVolumeClaim": map[string]any{"claimName": pvcName}},
				},
			},
		},
	}

	if node != "" {
		spec["template"].(map[string]any)["spec"].(map[string]any)["nodeSelector"] = map[string]any{
			"kubernetes.io/hostname": node,
		}
	}

	return map[string]any{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachine",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels":    map[string]any{"corral": name, "corral-bootc-image": ""},
			"annotations": map[string]any{
				"corral.bootc/image": imageURI,
				// Record the SSH key so `bootc rebuild/upgrade/switch` can re-bake
				// it: --wipe destroys /var (where the composefs key lives), and the
				// web server pod has no ~/.ssh to fall back on.
				"corral.bootc/ssh-key": strings.TrimSpace(sshKey),
			},
		},
		"spec": spec,
	}
}
