package vmtest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/registry"
	"github.com/tuna-os/corral/pkg/types"
)

// The run itself: image in, booted VM and a verdict out.

// Run executes spec and returns the result. The error is the run's failure;
// the result carries the exit code and is written to the artifact directory
// either way, so a caller reports both.
//
// Nothing here is interactive. Progress goes to out, evidence goes to the
// artifact directory, and the decision goes to the result.
//
// Run is the production composition: it wires the QEMU, bootc and registry
// adapters into a Runner. The sequencing itself lives on Runner.Run.
func Run(spec *Spec, out io.Writer) (*Result, error) {
	return NewRunner().Run(spec, out)
}

// Run executes spec with r's collaborators. See the package-level Run.
func (r *Runner) Run(spec *Spec, out io.Writer) (*Result, error) {
	if out == nil {
		out = io.Discard
	}
	progress := func(msg string) { _, _ = fmt.Fprintln(out, "==> "+msg) }

	spec.WithDefaults()
	if err := spec.Validate(); err != nil {
		result := &Result{Name: spec.Name, Started: r.Clock.Now()}
		return result, result.fail(ExitSpec, err)
	}

	// Keep generated scenarios local to this run: reusing a Spec must not
	// append them again or modify the caller's checks.
	runSpec := *spec
	runSpec.Checks = append(append([]string(nil), spec.Checks...), guestChecks(spec.GuestAssertions)...)
	spec = &runSpec

	artifacts, err := filepath.Abs(spec.Artifacts)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(artifacts, 0o755); err != nil {
		return nil, err
	}
	runID, err := newRunID()
	if err != nil {
		return nil, err
	}

	result := &Result{
		RunID:     runID,
		Name:      spec.Name,
		Image:     spec.Bootc,
		Backend:   "qemu",
		Started:   r.Clock.Now(),
		Artifacts: artifacts,
	}
	// The artifacts are the point of the run, so they are written whatever
	// happens — including a panic-free early return three lines from here.
	defer func() {
		if path, err := result.Write(artifacts); err != nil {
			_, _ = fmt.Fprintf(out, "warning: could not write the result file: %v\n", err)
		} else {
			progress("result: " + path)
		}
	}()

	// First, so that a refusal below does not leave an earlier run's raw logs
	// in a directory the caller may upload.
	clearErr := clearEvidence(artifacts)
	var published *publication
	if spec.Publish != "" {
		if published, err = openPublication(spec.Publish, artifacts); err != nil {
			return result, result.fail(ExitSpec, err)
		}
		defer published.close()
	}
	if clearErr != nil {
		return result, result.fail(ExitHost, clearErr)
	}

	// execute has cleaned up after itself by the time it returns, so the
	// receipt states what cleanup did and not what it was going to do.
	err = r.execute(spec, result, artifacts, out, progress)
	if published != nil {
		result.Finished = r.Clock.Now()
		if exportErr := published.export(spec, result, artifacts); exportErr != nil {
			result.Note("publishing the evidence: %v", exportErr)
			// The first failure is the one worth reading; this one only
			// stops a run that would otherwise have passed.
			if err == nil {
				err = result.fail(ExitEvidence, exportErr)
			}
		} else {
			result.Published = published.dir
			progress("published evidence: " + published.dir)
		}
	}
	return result, err
}

// execute is the run between a checked spec and the published evidence.
func (r *Runner) execute(spec *Spec, result *Result, artifacts string, out io.Writer, progress func(string)) error {
	notes, err := r.Image.Preflight(spec)
	if err != nil {
		return result.fail(ExitHost, err)
	}
	for _, note := range notes {
		result.Note("%s", note)
		progress(note)
	}

	keyDir, err := os.MkdirTemp("", "corral-vmtest-ssh-")
	if err != nil {
		return result.fail(ExitHost, fmt.Errorf("creating temporary SSH key directory: %w", err))
	}
	keepKeyDir := false
	defer func() {
		if keepKeyDir {
			result.Cleanup.SSHIdentity = CleanupKept
			return
		}
		result.Cleanup.SSHIdentity = CleanupRemoved
		if err := os.RemoveAll(keyDir); err != nil {
			result.Cleanup.SSHIdentity = CleanupFailed
			result.Note("could not remove temporary SSH identity: %v", err)
		}
	}()
	keys, err := r.Image.Keypair(keyDir)
	if err != nil {
		return result.fail(ExitHost, err)
	}
	result.SSH.IdentityFile = keys.PrivatePath

	layerDir, err := os.MkdirTemp("", "corral-vmtest-layer-")
	if err != nil {
		return result.fail(ExitHost, fmt.Errorf("creating temporary layer context: %w", err))
	}
	defer func() {
		result.Cleanup.LayerContext = CleanupRemoved
		if err := os.RemoveAll(layerDir); err != nil {
			result.Cleanup.LayerContext = CleanupFailed
			result.Note("could not remove temporary layer context: %v", err)
		}
	}()
	layered, err := r.Image.Layer(spec, keys.AuthorizedKeys(), layerDir, progress)
	result.Layer = layered
	// The generated context can contain account hashes and user-supplied files.
	// Keep it out of the result and remove it after the build.
	result.Layer.ContextDir = ""
	if err != nil {
		return result.fail(ExitLayer, err)
	}

	if result.ImageSource, err = r.Image.BuildAndImport(spec, layered, keys, progress); err != nil {
		code := ExitBuild
		if strings.Contains(err.Error(), "creating the VM") {
			code = ExitStart
		}
		return result.fail(code, err)
	}
	result.Cleanup.VM = CleanupKept
	r.identify(spec, result)
	r.Registry.Record(spec, out)

	// Capture starts before the VM does, so the first frames show the firmware
	// and a disk that never boots is not a run with no screenshots.
	frames := r.Evidence.StartFrames(spec, artifacts)
	defer func() {
		frames.stop()
		result.Frames = frames.frames()
	}()

	bootStarted := r.Clock.Now()
	progress("starting " + spec.Name)
	if err := r.VM.Start(spec.Name); err != nil {
		return result.fail(ExitStart, fmt.Errorf("starting the VM: %w", err))
	}

	readyErr := r.VM.WaitReady(spec, keys, result, progress)
	// The console log is evidence in both directions, so it is copied before
	// the first chance to return.
	if path, err := r.Evidence.CopySerialLog(spec.Name, artifacts); err == nil {
		result.SerialLog = path
	} else {
		result.Note("no console log: %v", err)
	}
	if readyErr != nil {
		frames.stop()
		r.capture(spec, artifacts, labelFailure, 0, result, progress, func() string { return "" })
		return result.fail(ExitNotReady, readyErr)
	}
	result.Ready = true
	result.BootSeconds = r.Clock.Now().Sub(bootStarted).Seconds()
	progress(fmt.Sprintf("%s is ready after %.0fs (%s)", spec.Name, result.BootSeconds, result.ReadyBy))
	if endpoint, err := r.VM.SSHEndpoint(spec.Name); err == nil {
		result.SSH.User, result.SSH.Host, result.SSH.Port = spec.SSHUser, endpoint.Host, endpoint.Port
		result.SSH.Command = fmt.Sprintf("ssh -i %s -p %d %s@%s", keys.PrivatePath, endpoint.Port, spec.SSHUser, endpoint.Host)
	}

	// Frames stop once the guest is ready: a timelapse of an idle login screen
	// is not worth the disk.
	frames.stop()
	result.Frames = frames.frames()

	// What is left of the timeout, which the boot, the SSH wait and the wait for
	// a first paint share.
	remaining := func() time.Duration { return spec.Timeout.Duration() - r.Clock.Now().Sub(bootStarted) }
	sshReachable := r.reachSSH(spec, keys, result, remaining())
	bootID := func() string {
		if !sshReachable {
			return ""
		}
		return r.Probes.BootID(spec, keys)
	}
	r.capture(spec, artifacts, labelReady, remaining(), result, progress, bootID)
	result.BootID = result.Capture.BootID
	if video, err := r.Evidence.AssembleVideo(spec, artifacts); err != nil {
		result.Note("no timelapse: %v", err)
	} else if video != "" {
		result.Video = video
		progress("timelapse: " + video)
	}

	if path, err := r.Evidence.CopySerialLog(spec.Name, artifacts); err == nil {
		result.SerialLog = path
	}

	if layered.Derived {
		result.Hook = r.Probes.Hook(spec, keys, sshReachable, progress)
	}
	if sshReachable {
		if result.BootID == "" {
			result.BootID = r.Probes.BootID(spec, keys)
		}
		r.Probes.Diagnostics(spec, keys, artifacts)
		result.Checks = r.Probes.Checks(spec, keys, progress)
	} else if len(spec.Checks) > 0 {
		result.Note("skipped %d checks: SSH never answered", len(spec.Checks))
	}

	result.Kept = spec.Keep
	keepKeyDir = spec.Keep
	if !spec.Keep {
		progress("deleting " + spec.Name)
		result.Cleanup.VM = CleanupRemoved
		if err := r.VM.Delete(spec.Name); err != nil {
			result.Cleanup.VM = CleanupFailed
			result.Note("could not delete the VM: %v", err)
		}
	}

	// verdict decides the run's outcome from what was already collected; it
	// touches nothing on the host.
	return verdict(spec, result, sshReachable)
}

// sshGrace is the longest a guest that is ready by its console may take to
// answer SSH.
const sshGrace = time.Minute

// reachSSH reports whether SSH answers in a ready guest. The marker gate does
// not prove that it does, and "ready but unreachable" is worth reporting as
// itself.
//
// Only a run that asked for something that needs SSH tries it, within what
// remains of the timeout. One attempt against an image with no sshd can take
// many seconds, so any other run makes none, and has no boot ID or diagnostics.
func (r *Runner) reachSSH(spec *Spec, keys Keypair, result *Result, remaining time.Duration) bool {
	if result.ReadyBy == readyBySSH {
		return true
	}
	if len(spec.Checks) == 0 && !spec.Screenshots.RequirePaint && !result.Layer.Derived {
		result.Note("SSH was not tried, because nothing in this run needs it: there is no boot ID and there are no diagnostics")
		return false
	}
	wait := min(sshGrace, remaining)
	if wait <= 0 {
		result.Note("SSH was not tried: the guest reported ready on its console with none of the timeout left")
		return false
	}
	if err := r.VM.WaitSSH(spec.Name, spec.SSHUser, keys.PrivatePath, wait); err != nil {
		result.Note("the guest reported ready on its console but SSH did not answer: %v", err)
		return false
	}
	return true
}

// verdict decides Run's outcome from the state already collected in result,
// in the order a reader cares about them: a hook that never reported or
// failed, checks that could not run at all, an individual failing check,
// then a guest that did not provably paint anything. It performs no I/O and
// mutates only result's own status fields (via Result.fail/Result.pass), so
// ordering and precedence between failure modes can be tested directly
// without a VM, an SSH connection, or a host.
func verdict(spec *Spec, result *Result, sshReachable bool) error {
	switch {
	case result.Hook != nil && !result.Hook.Ran:
		return result.fail(ExitHook, fmt.Errorf(
			"the post-boot hook never reported — see %s in the guest, and the console log. "+
				"A hook that waits for the boot to finish (systemctl is-system-running --wait) "+
				"never returns: the hook is part of the boot", StatusFile))
	case result.Hook != nil && result.Hook.ExitCode != 0:
		return result.fail(ExitHook, fmt.Errorf("the post-boot hook failed (exit %d)", result.Hook.ExitCode))
	case !sshReachable && len(spec.Checks) > 0:
		return result.fail(ExitCheck, fmt.Errorf("the checks could not run: SSH never answered"))
	}
	for _, check := range result.Checks {
		if !check.Passed {
			return result.fail(ExitCheck, fmt.Errorf("check failed: %s", check.Command))
		}
	}
	if spec.Screenshots.RequirePaint {
		if err := paintFailure(result); err != nil {
			return result.fail(ExitBlank, err)
		}
	}
	result.pass()
	return nil
}

// readyBy values.
const (
	readyBySSH    = "ssh"
	readyByMarker = "console-marker"
)

// Preflight reports why this host cannot run the spec, and what a reader should
// know before waiting ten minutes for the answer.
//
// Checked before the pull, not after: a runner with no KVM or no loop device
// fails the same way every time, and finding that out after a four-gigabyte
// download is the difference between a useful error and a wasted run.
func Preflight(spec *Spec) (notes []string, err error) {
	// First, because a run builds the image and deletes the VM of its name
	// before it makes the new one.
	if err := qemu.CheckGPU(""); err != nil {
		return nil, err
	}
	if err := (bootc.LocalBuilder{Sudo: spec.Sudo}).Available(); err != nil {
		return nil, err
	}
	if !qemu.Available() {
		return nil, fmt.Errorf("qemu-system-x86_64 and qemu-img are not installed, and the VM runs under QEMU")
	}
	if _, err := lookPath("ssh"); err != nil {
		return nil, fmt.Errorf("the OpenSSH client is not installed, and every probe and check logs in over SSH")
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		// Not fatal: TCG boots, eventually. Said out loud because the usual
		// symptom is a timeout that looks like a broken image.
		notes = append(notes, "no /dev/kvm: the guest will run under software emulation, which is slow enough that the default timeout may not be enough")
	}
	if !qemu.UEFIAvailable() {
		// Not fatal: an ostree image installed with --generic-image carries a
		// BIOS bootloader too. A composefs image (systemd-boot) does not, and
		// boots to nothing.
		notes = append(notes, "no UEFI firmware (install ovmf): the guest boots with legacy BIOS, which a composefs image cannot boot from")
	}
	return notes, nil
}

// buildAndImport turns the image into this VM's disk, and says where the image
// came from.
func buildAndImport(spec *Spec, layered Layered, keys Keypair, progress func(string)) (bootc.ImageSource, error) {
	builder := bootc.LocalBuilder{Sudo: spec.Sudo}
	workDir := filepath.Join(qemu.VMHome(), "cache", "vmtest")
	dest := filepath.Join(workDir, spec.Name+".raw")
	built, err := builder.Build(bootc.BuildRequest{
		Image:      layered.Image,
		Dest:       dest,
		Size:       spec.Disk,
		SSHKey:     keys.AuthorizedKeys(),
		Filesystem: spec.Filesystem,
		// Without a serial console the boot log goes nowhere, and a guest that
		// fails before sshd has no way to say so.
		Kargs: spec.kargs(),
	}, progress)
	if err != nil {
		return "", err
	}
	// The disk is consumed by Import, which converts it into the backend's own
	// storage; what is left is a copy nothing reads again.
	defer func() { _ = os.Remove(built.Path) }()

	// Import creates the VM, and Create refuses to overwrite. A test VM is
	// disposable by definition, so the old one goes.
	if qemu.Exists(spec.Name) {
		report(progress, "replacing the existing VM named %s", spec.Name)
		if err := qemu.Delete(spec.Name); err != nil {
			return built.Source, fmt.Errorf("creating the VM: replacing %s: %w", spec.Name, err)
		}
	}
	target := bootc.QEMUTarget{}
	if err := target.Import(types.InstanceRef{Backend: "qemu", Name: spec.Name}, built.Path, bootc.CreateOpts{
		CPU: spec.CPUs, Memory: spec.Memory, Disk: spec.Disk, SSHKey: keys.AuthorizedKeys(),
		// bootc installs a UEFI bootloader, and only an ostree image adds a
		// BIOS one beside it, so UEFI is the firmware every image boots on.
		UEFI: qemu.UEFIAvailable(),
	}); err != nil {
		return built.Source, fmt.Errorf("creating the VM: %w", err)
	}
	return built.Source, nil
}

// recordInRegistry retains scoped credentials for the actual local VM. Backend
// inventory, not credentials, establishes its liveness. Failure here does not
// fail the run: the VM exists either way.
func recordInRegistry(spec *Spec, out io.Writer) {
	store, err := registry.NewStore()
	if err != nil {
		_, _ = fmt.Fprintf(out, "warning: %s is not in the registry: %v\n", spec.Name, err)
		return
	}
	entry := types.RegistryEntry{Backend: "qemu", Password: spec.RootPassword}
	if err := store.SetRef(types.InstanceRef{Backend: "qemu", Namespace: "local", Name: spec.Name}, entry); err != nil {
		_, _ = fmt.Fprintf(out, "warning: %s is not in the registry: %v\n", spec.Name, err)
	}
}

// waitReady blocks until the guest says it is up, by whichever gate the spec
// chose, or until the console shows the spec's failure marker.
func waitReady(spec *Spec, keys Keypair, result *Result, progress func(string)) error {
	timeout := spec.Timeout.Duration()
	ready, err := spec.readyPattern()
	if err != nil {
		return err
	}
	failed, err := spec.failPattern()
	if err != nil {
		return err
	}
	switch {
	case failed != nil:
		if ready != nil {
			report(progress, "waiting up to %s for /%s/ on the console", timeout, spec.ReadyMarker)
		} else {
			report(progress, "waiting up to %s for SSH as %s", timeout, spec.SSHUser)
		}
		report(progress, "failing at once on /%s/ on the console", spec.FailMarker)
		return pollReady(spec, keys, result, ready, failed, timeout)
	case ready != nil:
		report(progress, "waiting up to %s for /%s/ on the console", timeout, spec.ReadyMarker)
		line, err := qemu.WaitSerial(spec.Name, ready, timeout)
		if err != nil {
			return err
		}
		result.ReadyBy = readyByMarker
		result.ReadyEvidence = strings.TrimSpace(line)
		return nil
	}
	report(progress, "waiting up to %s for SSH as %s", timeout, spec.SSHUser)
	if err := qemu.WaitSSHKey(spec.Name, spec.SSHUser, keys.PrivatePath, timeout); err != nil {
		return fmt.Errorf("%w\n%s", err, consoleTail(spec.Name, 25))
	}
	result.ReadyBy = readyBySSH
	return nil
}

// pollReady is the gate when a failure marker can end the wait early. The
// console is read every round and the failure checked before readiness, so a
// guest that printed both is not called ready. Without a ready marker, the
// SSH probe gets one attempt per round, and none outlasts the timeout.
func pollReady(spec *Spec, keys Keypair, result *Result, ready, failed *regexp.Regexp, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastSSH error
	for {
		console, err := qemu.SerialLog(spec.Name)
		if err != nil && !errors.Is(err, qemu.ErrNoSerialLog) {
			return err
		}
		if failed != nil {
			if line := failed.Find(console); line != nil {
				return fmt.Errorf("the console showed the failure marker: %s\n%s",
					strings.TrimSpace(string(line)), consoleTail(spec.Name, 25))
			}
		}
		if ready != nil {
			if line := ready.Find(console); line != nil {
				result.ReadyBy = readyByMarker
				result.ReadyEvidence = strings.TrimSpace(string(line))
				return nil
			}
		} else if lastSSH == nil || time.Now().Before(deadline) {
			if lastSSH = qemu.TrySSHKey(spec.Name, spec.SSHUser, keys.PrivatePath, deadline); lastSSH == nil {
				result.ReadyBy = readyBySSH
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			if ready != nil {
				if errors.Is(err, qemu.ErrNoSerialLog) {
					return qemu.ErrNoSerialLog
				}
				return fmt.Errorf("%q did not appear on %s's console within %s", ready, spec.Name, timeout)
			}
			return fmt.Errorf("%q not SSH-reachable within %s (last error: %w)\n%s", spec.Name, timeout, lastSSH, consoleTail(spec.Name, 25))
		}
		time.Sleep(min(pollInterval, time.Until(deadline)))
	}
}

// pollInterval is how often pollReady reads the console. A variable so a test
// need not sleep.
var pollInterval = 2 * time.Second

// consoleTail is the last lines of the guest console, for the error message of
// a boot that never answered. The whole log is in the artifacts; this is the
// part that says why without making the reader go and look.
func consoleTail(name string, lines int) string {
	data, err := qemu.SerialLog(name)
	if err != nil {
		return "(no console log: " + err.Error() + ")"
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	if len(all) == 0 || (len(all) == 1 && all[0] == "") {
		return "(the guest console said nothing — it may not have reached the bootloader)"
	}
	return "last console output:\n  " + strings.Join(all, "\n  ")
}

// hookOutcome reads the post-boot hook's verdict: from the status file when
// SSH works, from the console markers when it does not.
func hookOutcome(spec *Spec, keys Keypair, sshReachable bool, progress func(string)) *HookResult {
	if sshReachable {
		// The unit runs after sshd, so SSH can answer before the hook has
		// finished. Poll rather than read once.
		deadline := time.Now().Add(3 * time.Minute)
		for {
			out, err := qemu.Exec(spec.Name, "cat "+StatusFile, qemu.ExecOpts{
				User: spec.SSHUser, IdentityFile: keys.PrivatePath, Timeout: 20 * time.Second,
			})
			if err == nil {
				code, convErr := strconv.Atoi(strings.TrimSpace(string(out)))
				if convErr == nil {
					log, _ := qemu.Exec(spec.Name, "cat "+HookLogFile, qemu.ExecOpts{
						User: spec.SSHUser, IdentityFile: keys.PrivatePath, Timeout: 30 * time.Second,
					})
					report(progress, "post-boot hook exited %d", code)
					return &HookResult{Ran: true, ExitCode: code, Log: string(log), Source: "status-file"}
				}
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(5 * time.Second)
		}
	}
	// Fall back to the console, which is all a guest with no SSH has.
	data, err := qemu.SerialLog(spec.Name)
	if err != nil {
		return &HookResult{Ran: false}
	}
	log := string(data)
	switch {
	case strings.Contains(log, HookOKMarker):
		return &HookResult{Ran: true, ExitCode: 0, Source: "console"}
	case strings.Contains(log, HookFailMarker):
		code := 1
		if _, after, found := strings.Cut(log, HookFailMarker+" rc="); found {
			if parsed, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(after, "\n", 2)[0])); err == nil {
				code = parsed
			}
		}
		return &HookResult{Ran: true, ExitCode: code, Source: "console"}
	}
	return &HookResult{Ran: false}
}

// runChecks runs the spec's assertions in order and keeps going after a
// failure: one run should report every broken thing, not the first.
func runChecks(spec *Spec, keys Keypair, progress func(string)) []CheckResult {
	var results []CheckResult
	for _, command := range spec.Checks {
		out, err := qemu.Exec(spec.Name, command, qemu.ExecOpts{
			User: spec.SSHUser, IdentityFile: keys.PrivatePath, Timeout: 2 * time.Minute,
		})
		check := CheckResult{Command: command, Passed: err == nil, Output: strings.TrimRight(string(out), "\n")}
		if err != nil {
			check.Error = err.Error()
			report(progress, "check FAILED: %s", command)
		} else {
			report(progress, "check passed: %s", command)
		}
		results = append(results, check)
	}
	return results
}

// diagnostics are collected from every guest that answers, passing or not.
// They are the questions a human asks first, and asking them now costs one SSH
// round trip while the VM is definitely up.
var diagnostics = []struct{ name, command string }{
	{"failed-units.txt", "systemctl --failed --no-legend --no-pager || true"},
	{"bootc-status.json", "bootc status --format json 2>/dev/null || echo '{}'"},
	{"journal-warnings.txt", "journalctl -b -p warning --no-pager 2>/dev/null | tail -300 || true"},
}

// bootIDPattern is the UUID the kernel prints. The guest is under test, so its
// answer is checked before it is quoted as an identity.
var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// bootIDTimeout is the hard limit on one boot ID read. It is fixed, and not cut
// to what is left of the run's timeout: a desktop that paints in the last
// second must still get a chance to prove its boot. A variable so that a test
// need not wait.
var bootIDTimeout = 20 * time.Second

// guestBootID reads the ID the guest's kernel gave this boot, or "" when the
// guest does not say within bootIDTimeout.
func guestBootID(spec *Spec, keys Keypair) string {
	out, err := qemu.ExecWithin(spec.Name, "cat /proc/sys/kernel/random/boot_id", bootIDTimeout, qemu.ExecOpts{
		User: spec.SSHUser, IdentityFile: keys.PrivatePath, Timeout: bootIDTimeout,
	})
	id := strings.TrimSpace(string(out))
	if err != nil || !bootIDPattern.MatchString(id) {
		return ""
	}
	return id
}

func collectDiagnostics(spec *Spec, keys Keypair, artifacts string) {
	dir := filepath.Join(artifacts, "diagnostics")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	for _, d := range diagnostics {
		out, _ := qemu.Exec(spec.Name, d.command, qemu.ExecOpts{
			User: spec.SSHUser, IdentityFile: keys.PrivatePath, Timeout: time.Minute,
		})
		_ = os.WriteFile(filepath.Join(dir, d.name), out, 0o644)
	}
}

// copySerialLog puts the guest console in the artifact directory, where it
// survives the VM being deleted.
func copySerialLog(name, artifacts string) (string, error) {
	data, err := qemu.SerialLog(name)
	if err != nil {
		return "", err
	}
	path := filepath.Join(artifacts, "serial.log")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// operatorKey returns the caller's own public key, so the VM the run leaves
// behind is reachable with the key they already use. Best effort — a runner
// with no key is the normal case, not an error.
func operatorKey() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	for _, name := range []string{"id_ed25519.pub", "id_rsa.pub", "id_ecdsa.pub"} {
		if data, err := os.ReadFile(filepath.Join(home, ".ssh", name)); err == nil {
			return strings.TrimSpace(string(data))
		}
	}
	return ""
}

// ── frames and the timelapse ──────────────────────────────────────

// frameRecorder captures the framebuffer on an interval while the guest boots.
//
// A boot nobody watched is the hardest failure to explain, and the frames are
// what turn "SSH never answered" into "it sat in the UEFI setup menu". TunaOS
// and wootc both build their CI evidence this way — screendump on a timer, then
// ffmpeg — so this does the capture in Go and leaves only the encode to ffmpeg.
type frameRecorder struct {
	name     string
	dir      string
	interval time.Duration

	mu        sync.Mutex
	collected []qemu.Frame

	stopOnce sync.Once
	done     chan struct{}
	finished chan struct{}
}

func newFrameRecorder(spec *Spec, artifacts string) *frameRecorder {
	return &frameRecorder{
		name:     spec.Name,
		dir:      filepath.Join(artifacts, "frames"),
		interval: spec.Screenshots.Interval.Duration(),
		done:     make(chan struct{}),
		finished: make(chan struct{}),
	}
}

func (f *frameRecorder) start() {
	if f.interval <= 0 {
		close(f.finished)
		return
	}
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		close(f.finished)
		return
	}
	go func() {
		defer close(f.finished)
		ticker := time.NewTicker(f.interval)
		defer ticker.Stop()
		for index := 0; ; index++ {
			select {
			case <-f.done:
				return
			case <-ticker.C:
			}
			// A failure is expected and ignored: before the VM starts there is
			// no monitor socket, and a guest in a mode with no surface has no
			// frame to give. Either way the next tick tries again.
			frame, err := qemu.Capture(f.name, filepath.Join(f.dir, fmt.Sprintf("f%06d.png", index)))
			if err != nil {
				index--
				continue
			}
			f.mu.Lock()
			f.collected = append(f.collected, frame)
			f.mu.Unlock()
		}
	}()
}

func (f *frameRecorder) stop() {
	f.stopOnce.Do(func() { close(f.done) })
	<-f.finished
}

func (f *frameRecorder) frames() []qemu.Frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]qemu.Frame(nil), f.collected...)
}

// captureFrame takes one screenshot. A variable so a test needs no VM.
var captureFrame = qemu.Capture

// captureRetryInterval is how long captureFinal waits after a blank frame.
const captureRetryInterval = time.Second

// captureFinal takes the frame that shows how the run ended.
//
// A guest can pass its readiness gate before its compositor has painted, so a
// blank frame is taken again until something shows or budget runs out. No
// retry starts once the budget is spent. The file always holds the last good
// frame. A failed retry is not the end of the wait, but a guest that gives no
// frame at all is not asked twice.
func captureFinal(spec *Spec, artifacts, label string, budget time.Duration, result *Result, progress func(string)) (*qemu.Frame, error) {
	path := filepath.Join(artifacts, label+".png")
	deadline := time.Now().Add(budget)
	result.FinalFrameAttempts = 1
	last, err := captureReplacing(spec.Name, path)
	if err != nil {
		return nil, err
	}
	if last.Blank() && budget > 0 {
		report(progress, "the screen is blank: waiting up to %s for it to paint", budget.Round(time.Second))
	}
	var retryErr error
	for last.Blank() {
		time.Sleep(min(captureRetryInterval, time.Until(deadline)))
		// Checked after the sleep, which may have used up what was left.
		if time.Until(deadline) <= 0 {
			result.Note("the %s screenshot is blank after %d attempt(s) (framebuffer deviation %.4f): nothing was painted",
				label, result.FinalFrameAttempts, last.StdDev)
			if retryErr != nil {
				result.Note("the last retry failed: %v", retryErr)
			}
			break
		}
		result.FinalFrameAttempts++
		var frame qemu.Frame
		if frame, retryErr = captureReplacing(spec.Name, path); retryErr == nil {
			last = frame
		}
	}
	return &last, nil
}

// captureReplacing captures to path, and leaves what is already there alone
// unless the capture succeeds. qemu.Capture truncates its destination before
// it encodes, so a failure there would destroy the previous frame.
func captureReplacing(name, path string) (qemu.Frame, error) {
	partial := path + ".partial"
	frame, err := captureFrame(name, partial)
	if err == nil {
		err = os.Rename(partial, path)
	}
	if err != nil {
		// A capture that failed early never made the file.
		if removeErr := os.Remove(partial); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = fmt.Errorf("%w (and cleaning up: %w)", err, removeErr)
		}
		return qemu.Frame{}, err
	}
	frame.Path = path
	return frame, nil
}

// assembleVideo encodes the captured frames into a WebM timelapse.
//
// Optional on purpose. ffmpeg is not something a boot gate should require, so
// its absence is a note in the result rather than a failed run — but where it
// is present, one file that shows the whole boot is worth more than two hundred
// PNGs nobody opens.
func assembleVideo(spec *Spec, artifacts string) (string, error) {
	if !spec.Screenshots.Video {
		return "", nil
	}
	ffmpeg, err := lookPath("ffmpeg")
	if err != nil {
		return "", fmt.Errorf("ffmpeg is not installed")
	}
	frames := filepath.Join(artifacts, "frames")
	entries, err := os.ReadDir(frames)
	if err != nil || len(entries) == 0 {
		return "", fmt.Errorf("no frames were captured")
	}
	video := filepath.Join(artifacts, "timelapse.webm")
	cmd := exec.Command(ffmpeg, "-y", "-loglevel", "error",
		"-framerate", "10", "-i", filepath.Join(frames, "f%06d.png"),
		// yuv420p needs even dimensions, and a guest framebuffer is not
		// guaranteed to have them.
		"-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2",
		"-c:v", "libvpx-vp9", "-b:v", "1M", "-pix_fmt", "yuv420p", video)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("ffmpeg: %s", commandOutput(out, err))
	}
	return video, nil
}
