package qemu

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// The display of a local VM for a program on the same computer.
//
// QEMU has VNC, for the dashboard and for `corral vnc`, except for a VM with 3D
// graphics (see gpuEnabled). Where it can, it also offers its D-Bus display: a program hands it one end of a socket through
// QMP and gets the picture, the sound and the input over the other end. There
// is no bus, and nothing listens. Who may use the QMP socket may use it.

// ErrNoDirectDisplay is a VM whose QEMU offers VNC only.
var ErrNoDirectDisplay = errors.New("this VM has no direct display")

const (
	displayNone = "none"
	displayDBus = "dbus,p2p=yes"
	soundID     = "sound0"
)

// outlets is where a VM's picture and sound go.
type outlets struct {
	// direct is QEMU's D-Bus display.
	direct bool
	// audio is QEMU's name for the sound system, or "" for none.
	audio string
	// gl is OpenGL in the display, for a VM with the 3D card.
	gl bool
}

// qemuOffers reports whether a QEMU knows a display or a sound system. A
// distribution can have them in packages of their own.
var qemuOffers = func() func(binary, flag, name string) bool {
	var known sync.Map
	return func(binary, flag, name string) bool {
		if binary == "" || runtime.GOOS != "linux" {
			return false
		}
		out, ok := known.Load(binary + flag)
		if !ok {
			// It lists them on stdout, and what it cannot load on stderr. Without an
			// answer the VM keeps what it had, so the error does not matter.
			text, _ := exec.Command(binary, flag, "help").Output()
			out, _ = known.LoadOrStore(binary+flag, strings.Fields(string(text)))
		}
		names, _ := out.([]string)
		return slices.Contains(names, name)
	}
}()

// outletsFor chooses them for a VM that starts now.
func outletsFor(binary string) outlets {
	o := outlets{direct: qemuOffers(binary, "-display", "dbus"), audio: audioDriver()}
	// The sound goes to the program that shows the picture, so only a VM that
	// the desktop app starts has it there. Others play it themselves.
	if o.direct && os.Getenv("CORRAL_DESKTOP") == "1" && qemuOffers(binary, "-audiodev", "dbus") {
		o.audio = "dbus"
	}
	return o
}

// display is the value of -display in place of was. One that Corral did not
// write stays.
func (o outlets) display(was string, sound bool) string {
	if was != displayNone && was != displayDBus && !strings.HasPrefix(was, displayDBus+",") {
		return was
	}
	if !o.direct {
		return displayNone
	}
	now := displayDBus
	if o.gl {
		now += ",gl=on"
	}
	if sound && o.audio == "dbus" {
		now += ",audiodev=" + soundID
	}
	return now
}

// soundArgs is the sound card of a VM. Without the microphone the card has no
// input at all, so nothing in the guest can turn it on.
func (o outlets) soundArgs(microphone bool) []string {
	if o.audio == "" {
		return nil
	}
	dev := o.audio + ",id=" + soundID
	if o.audio == "dbus" {
		// What guests use, so nothing has to be converted.
		dev += ",out.frequency=48000,in.frequency=48000"
	}
	card := "hda-output"
	if microphone {
		card = "hda-duplex"
	}
	return []string{"-audiodev", dev, "-device", "ich9-intel-hda", "-device", card + ",audiodev=" + soundID}
}

// withDisplay is a command that nobody changed, with the display of today.
func withDisplay(args []string, o outlets) []string {
	args = slices.Clone(args)
	o.gl = hasGPU(args)
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-display" {
			args[i+1] = o.display(args[i+1], false)
			i++
		}
	}
	return args
}

// DirectDisplay returns the QMP socket over which a program can ask a running
// VM for its D-Bus display.
func DirectDisplay(name string) (socket string, err error) {
	var display struct {
		Type string `json:"type"`
		P2P  bool   `json:"p2p"`
	}
	err = withQMP(name, func(m monitor) error {
		raw, err := m.run("query-display-options", nil)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &display)
	})
	if err != nil {
		return "", err
	}
	if display.Type != "dbus" || !display.P2P {
		return "", ErrNoDirectDisplay
	}
	return filepath.Join(VMHome(), name, "qmp.sock"), nil
}
