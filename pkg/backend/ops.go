package backend

// The operation contract.
//
// docs/backend-parity.md names this as the structural fix behind every other
// parity gap: `types.Backend` has nine methods, and everything richer —
// snapshots, migrate, scale, volumes, metrics, clone, template, export, events —
// was reached through `if backend == "kubevirt"` branches. There was no contract
// to fail to satisfy, so nothing failed, and the gaps were invisible.
//
// pkg/snapshot proved the alternative: one small interface per backend, and the
// registry made libvirt's absence obvious enough that somebody filled it. These
// are the same shape, one interface per operation family, deliberately small so
// a backend can implement Power without pretending to do Storage.
//
// Two rules make this more than documentation:
//
//  1. The adapters below are the only place a backend's own signature is
//     translated. A surface asks For(ref) for an adapter and type-asserts the
//     family it needs; it never switches on a backend name again.
//  2. Capabilities are *derived* from those assertions (see Derived), and the
//     conformance tests fail when the matrix, the derivation, and
//     types.CapabilitiesForBackend disagree. Adding a method to an adapter flips
//     the matrix; the flags follow or CI stops.

import (
	"fmt"
	"time"

	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/types"
)

// ── the families ──────────────────────────────────────────────────

// Power is the lifecycle every backend has. A backend that cannot do this is
// not a backend.
type Power interface {
	Start(name string) error
	Stop(name string) error
	Delete(name string) error
}

// Purger is Power.Delete for a backend whose guest is spread over several
// objects, as a KubeVirt VM is over disks, Secrets and proxies. Purge deletes
// the guest and everything the backend created for it, including the debris
// of an interrupted create, and names each object it removed. WaitRemoved
// blocks until those objects are actually gone. Not a Family: the matrix
// already gates delete on Power; this is what `corral delete --json` and
// `--wait` ask for when a backend can answer.
type Purger interface {
	Purge(name string) (removed []string, err error)
	WaitRemoved(removed []string, timeout time.Duration) error
}

// NoticeDeleter is Power.Delete for a backend that leaves something behind on
// purpose. The notice tells the operator what stays and how to remove it, and
// is empty when nothing does. Not a Family, for the same reason as Purger.
type NoticeDeleter interface {
	DeleteWithNotice(name string) (notice string, err error)
}

// Restarter reboots a guest through the backend's own mechanism. Separate from
// Power on purpose: two backends only fake it by stopping and starting, which
// loses the guest's shutdown ordering, and a fake is exactly what the contract
// should not let a backend claim.
type Restarter interface {
	Restart(name string) error
}

// Suspender pauses a guest to memory. Distinct from Power because four of the
// six backends can do it and Corral only ever wired one.
type Suspender interface {
	Pause(name string) error
	Resume(name string) error
}

// Sizer changes CPU and memory. HotplugsLive reports whether the change applies
// without a restart, which the hardware form already promises and until now
// guessed at.
type Sizer interface {
	Scale(name string, cores int, mem string) error
	HotplugsLive(name string) bool
}

// Storer manages disks.
type Storer interface {
	AddDisk(name, size string) error
	RemoveDisk(name, disk string) error
	ExpandDisk(name, disk, size string) error
}

// Mover migrates a guest to another node. An empty target means "wherever the
// backend thinks it can go", and CanMigrate is the pre-flight — PVE answers it
// properly, KubeVirt approximates, and a backend with one host says no.
type Mover interface {
	Migrate(name, target string) error
	CanMigrate(name string) (bool, string)
}

// Cloner copies a guest.
type Cloner interface {
	Clone(source, target string) error
}

// Templater marks a guest as a golden template to clone from.
type Templater interface {
	MarkTemplate(name string, on bool) error
}

// Tagger attaches free-form labels.
type Tagger interface {
	SetTag(name, tag string, on bool) error
}

// Metricser reports a guest's live resource usage.
//
// The values are display strings, not numbers: each backend measures
// differently — kubectl top gives millicores and MiB, a cgroup gives bytes and
// cumulative nanoseconds — and inventing a common unit would mean converting
// figures that do not mean quite the same thing. The surfaces render them as
// text, so the honest interface hands over text.
type Metricser interface {
	Metrics(name string) (map[string]string, error)
}

// Eventer reports a guest's recent activity.
//
// Separate from Metricser, and the split is load-bearing rather than tidiness.
// libvirt and Incus can both report live usage, but neither keeps event
// *history* — `virsh event` and `incus monitor` are subscriptions to what
// happens next, with nothing to ask about what already happened. Under a
// combined interface those two backends could not report metrics either,
// which is how both operations came to be gaps together. Same principle as
// Restarter being separate from Power: a backend should not have to fake half
// a contract to satisfy the other half.
type Eventer interface {
	Events(name string) ([]Event, error)
}

// Observer is both halves, for a caller that wants them together.
type Observer interface {
	Metricser
	Eventer
}

// Event is one entry of a guest's recent activity, flattened from whatever the
// backend calls it — Kubernetes events, PVE tasks, journal lines.
type Event struct {
	Time    string
	Kind    string // "Normal" | "Warning"
	Reason  string
	Object  string
	Message string
}

// Addresser reports the guest's own network address, which is what SSH and the
// RDP probe need. It is not a Family: how a backend reaches a guest differs too
// much to gate one matrix row on (KubeVirt tunnels through virtctl and needs no
// address at all), so this is a capability callers ask for, not one the matrix
// derives from.
type Addresser interface {
	Address(name string) (string, error)
}

// Creator makes a new guest from the backend-neutral create options; the
// adapter is already bound to its context, so opts.Name is all it needs to
// place one. Like Addresser it is not a Family: the local QEMU, KubeVirt, Incus
// and libvirt creators take flags types.CreateOpts does not describe, and the
// CLI still drives those directly. Every other backend reaches `corral create`
// through this interface or gets a refusal naming the backend; it never falls
// through to a different backend's creator (#493).
type Creator interface {
	Create(opts types.CreateOpts) error
}

// Viewer opens the guest's graphical console for the person at this terminal,
// through the backend's own client: virtctl vnc, virt-viewer against the
// domain's URI, `incus console --type=vga`. Not a Family, for the same reason
// as Addresser: it hands the terminal to an external program rather than
// performing an operation the matrix could gate a row on.
type Viewer interface {
	View(name string) error
}

// GameStreamer marks a backend whose guests `corral sunshine setup` can set
// up for a game stream (#923). Not a Family, for the same reason as Viewer.
type GameStreamer interface {
	GameStream()
}

// Screenshotter saves the guest's framebuffer as a PNG and reports what it
// shows: over the QMP monitor for local QEMU, through the vnc/screenshot
// subresource for KubeVirt. Not a Family, for the same reason as Viewer. The
// frame carries the blank verdict `corral screenshot --require-paint` gates on.
type Screenshotter interface {
	Screenshot(name, outPath string) (qemu.Frame, error)
}

// Logger shows the guest's log through the backend's own source of one: the
// virt-launcher pod, the unit's journal, the instance console log. A backend
// without one has no Logger, and `corral logs` says so instead of reading some
// other backend's log for a guest that was never there (#489).
type Logger interface {
	Logs(name string) error
}

// SerialLogger shows the guest's serial console as captured to a file, the
// evidence that survives a boot that never reached SSH. Only local QEMU keeps
// one; `corral logs --serial` asserts for it.
type SerialLogger interface {
	SerialLogs(name string, tail int) error
}

// Describer returns the backend's own description of a guest, verbatim: the
// VirtualMachine object, `incus info`, `virsh dominfo`, the QEMU metadata.
// `corral info` prints it as-is, so it is bytes rather than a parsed shape —
// unlike Inspector, which extracts the two facts a move needs. Not a Family:
// it is a diagnostic read, not an operation the matrix gates.
type Describer interface {
	Describe(name string) ([]byte, error)
}

// Detailer returns a guest's placement and hardware as a structured shape:
// `corral info --json` prints it, so scripts read node, CPU topology and
// pinning, disks, and input devices without parsing a backend's own object.
// Not a Family, for the same reason as Describer. A backend without one makes
// `corral info --json` refuse by name; its human `corral info` still works.
type Detailer interface {
	Details(name string) (types.VMDetails, error)
}

// SSHOptions carries `corral ssh`'s flags to whichever client a backend
// shells in with. A backend uses what its client understands and ignores the
// rest: `incus exec` has no user or identity, and only local QEMU has vsock.
type SSHOptions struct {
	User          string
	Identity      string
	Command       string
	Port          int
	Password      string
	LocalForwards []string
	// Vsock asks for the AF_VSOCK transport instead of the network. Only
	// local QEMU has one; other backends ignore it.
	Vsock bool
}

// Sheller opens an interactive shell in the guest for the person at this
// terminal: virtctl ssh through the API server, `incus exec`, ssh to the
// guest's address. Not a Family, for the same reason as Viewer.
type Sheller interface {
	SSH(name string, opts SSHOptions) error
}

// Copier transfers literal files or directory trees between this machine and a
// guest. It is independent of Sheller: an exec console is not an SSH transport.
// Like Sheller, this terminal capability is not a matrix operation family.
type Copier interface {
	Copy(name string, opts types.CopyOptions) error
}

// Execer runs one command in the guest with no terminal and hands back its
// combined output, for a caller that is a program rather than a person:
// `corral wait` asking whether a unit is active. opts.Command is the command;
// LocalForwards and Password do not apply, because nothing can answer a
// prompt. A nonzero exit, of the command or of the client that carries it, is
// the error. Not a Family, for the same reason as Sheller.
type Execer interface {
	Exec(name string, opts SSHOptions) ([]byte, error)
}

// Keyboarder sends keys to the guest's console: through the QMP monitor for
// local QEMU, as RFB key events on the VNC console for KubeVirt. It reaches
// what only a keyboard reaches — a greeter, a LUKS prompt, a guest with no
// SSH. Keys are QEMU key names ("ret", "ctrl", "f2"); text is refused if a
// character has no US-keyboard mapping (qemu.TextKeys). Not a Family, for the
// same reason as Viewer: it drives the console rather than performing an
// operation the matrix gates a row on.
type Keyboarder interface {
	// PressKeys presses one combination together, e.g. "ctrl", "alt", "f2".
	PressKeys(name string, keys ...string) error
	// TypeText types text one character at a time.
	TypeText(name, text string) error
}

// Clicker moves the guest's pointer to an absolute position in framebuffer
// pixels and clicks there. KubeVirt sends RFB pointer events and needs a
// tablet in the VMI. Local QEMU has no Clicker: its VM has only the relative
// PS/2 mouse, so an absolute position cannot be placed.
type Clicker interface {
	MovePointer(name string, x, y int) error
	// Click clicks button ("left", "middle", "right") at (x, y), twice when
	// double is set.
	Click(name string, x, y int, button string, double bool) error
}

// ── the registry ──────────────────────────────────────────────────

// Adapter is what For returns: a backend bound to one instance's context, which
// then satisfies whichever families it implements. It is deliberately narrow —
// everything else is discovered by assertion.
type Adapter interface {
	// Backend names the backend, so an error message can say which one refused.
	Backend() string
}

// factories build an adapter per backend. Registering here is what makes a
// backend reachable through the contract; a backend absent from this map is
// reachable only through types.Backend's nine methods, which the matrix records.
var factories = map[string]func(types.InstanceRef) (Adapter, error){}

// Register adds a backend's adapter factory. Called from adapters.go rather than
// from the backend packages themselves, so pkg/backend keeps the only import
// edge and no backend has to know this package exists.
func Register(backend string, factory func(types.InstanceRef) (Adapter, error)) {
	factories[backend] = factory
}

// For returns the adapter for an instance. The error names what is missing
// rather than returning nil, because a nil adapter turns into a panic three
// frames later in whichever surface asked.
func For(ref types.InstanceRef) (Adapter, error) {
	if ref.Backend == "" {
		return nil, fmt.Errorf("instance reference has no backend")
	}
	factory, ok := factories[ref.Backend]
	if !ok {
		return nil, fmt.Errorf("backend %q has no adapter (have: %s); see docs/backend-parity.md",
			ref.Backend, backendNames())
	}
	return factory(ref)
}

// Registered reports whether a backend has an adapter at all.
func Registered(backend string) bool {
	_, ok := factories[backend]
	return ok
}

// ── derivation ────────────────────────────────────────────────────

// Family is one operation family, paired with the assertion that detects it.
// The matrix operation IDs it covers are listed so a conformance test can tie
// "implements Sizer" to "the matrix says scale is shipped".
type Family struct {
	Name string
	// Operations are the matrix operation IDs this family provides.
	Operations []string
	// Implements reports whether an adapter satisfies the family.
	Implements func(Adapter) bool
}

// Families is every family, in the order docs/backend-parity.md lists them.
var Families = []Family{
	{"Power", []string{"start", "stop", "delete"}, func(a Adapter) bool { _, ok := a.(Power); return ok }},
	{"Restarter", []string{"restart"}, func(a Adapter) bool { _, ok := a.(Restarter); return ok }},
	{"Suspender", []string{"pause"}, func(a Adapter) bool { _, ok := a.(Suspender); return ok }},
	{"Sizer", []string{"scale"}, func(a Adapter) bool { _, ok := a.(Sizer); return ok }},
	{"Storer", []string{"volumes", "expand"}, func(a Adapter) bool { _, ok := a.(Storer); return ok }},
	{"Mover", []string{"migrate"}, func(a Adapter) bool { _, ok := a.(Mover); return ok }},
	{"Cloner", []string{"clone"}, func(a Adapter) bool { _, ok := a.(Cloner); return ok }},
	{"Templater", []string{"template"}, func(a Adapter) bool { _, ok := a.(Templater); return ok }},
	{"Tagger", []string{"tags"}, func(a Adapter) bool { _, ok := a.(Tagger); return ok }},
	{"Metricser", []string{"metrics"}, func(a Adapter) bool { _, ok := a.(Metricser); return ok }},
	{"Eventer", []string{"events"}, func(a Adapter) bool { _, ok := a.(Eventer); return ok }},
}

// Implemented returns the families a backend's adapter satisfies. It builds a
// probe adapter with an empty reference: the families are a property of the
// type, not of a live connection, so nothing here talks to a cluster.
func Implemented(backend string) []string {
	adapter, err := probe(backend)
	if err != nil {
		return nil
	}
	var out []string
	for _, family := range Families {
		if family.Implements(adapter) {
			out = append(out, family.Name)
		}
	}
	return out
}

// Provides reports whether a backend's adapter implements the family covering
// an operation.
func Provides(backend, operation string) bool {
	adapter, err := probe(backend)
	if err != nil {
		return false
	}
	for _, family := range Families {
		if !contains(family.Operations, operation) {
			continue
		}
		if family.Implements(adapter) {
			return true
		}
	}
	return false
}

// probe builds an adapter for capability derivation only. Adapters must be
// constructible from a bare reference for this to work, which is a constraint
// worth keeping: an adapter that needs a live connection to exist cannot be
// asked what it supports.
func probe(backend string) (Adapter, error) {
	return For(types.InstanceRef{Backend: backend, Name: "probe"})
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
