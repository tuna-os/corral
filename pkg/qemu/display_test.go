package qemu

import (
	"slices"
	"strings"
	"testing"
)

// stubOffers says what every QEMU offers.
func stubOffers(t *testing.T, offers ...string) {
	t.Helper()
	original := qemuOffers
	qemuOffers = func(_, flag, name string) bool { return slices.Contains(offers, flag+" "+name) }
	t.Cleanup(func() { qemuOffers = original })
}

func TestOutlets(t *testing.T) {
	stubSandbox(t, false)
	all := []string{"-display dbus", "-audiodev dbus"}
	for name, c := range map[string]struct {
		offers     []string
		app, sound bool
		want, no   []string
	}{
		"the app": {all, true, true, []string{"-display dbus,p2p=yes,audiodev=sound0", "-audiodev dbus,id=sound0,", "hda-output,audiodev=sound0"}, []string{"pipewire"}},
		// Nobody but the app would play the sound.
		"the command":   {all, false, true, []string{"-display dbus,p2p=yes -", "-audiodev pipewire,id=sound0"}, []string{"-audiodev dbus"}},
		"no sound":      {all, true, false, []string{"-display dbus,p2p=yes -"}, []string{"-audiodev"}},
		"an older QEMU": {nil, true, true, []string{"-display none", "-audiodev pipewire,id=sound0"}, []string{"dbus"}},
		"no sound part": {all[:1], true, true, []string{"-display dbus,p2p=yes -", "-audiodev pipewire,id=sound0"}, []string{"-audiodev dbus"}},
	} {
		t.Run(name, func(t *testing.T) {
			stubAudio(t, "pipewire")
			stubOffers(t, c.offers...)
			if c.app {
				t.Setenv("CORRAL_DESKTOP", "1")
			} else {
				t.Setenv("CORRAL_DESKTOP", "")
			}
			base := qemuArgs(generateUnitOpts{Name: "vm", Acceleration: "tcg", Mem: "2G", CPU: 1, TailscaleIP: "127.0.0.1"})
			hw := Hardware{CPU: 1, Memory: "2G", Sound: c.sound}
			args := composeArgs("/vm", launchCommand{Binary: "q", Args: base}, hw)
			got := strings.Join(args, " ")
			for _, want := range append(c.want, "-vnc 127.0.0.1:0") {
				if !strings.Contains(got, want) {
					t.Errorf("%q is not in\n%s", want, got)
				}
			}
			for _, no := range c.no {
				if strings.Contains(got, no) {
					t.Errorf("%q is in\n%s", no, got)
				}
			}
			// The next start can have another QEMU, and goes back.
			stubOffers(t)
			if back := withDisplay(args, outletsFor("q")); !strings.Contains(strings.Join(back, " "), "-display none") {
				t.Errorf("an older QEMU would get %v", back)
			}
		})
	}
}

func TestApplyHardware_GivesAnUnchangedVMTheDirectDisplay(t *testing.T) {
	stubOffers(t, "-display dbus")
	for was, want := range map[string]string{"none": "dbus,p2p=yes", "gtk": "gtk"} {
		recordedVM(t, "vm", append([]string{"-display", was}, x86Base...)...)
		if err := applyHardware("vm"); err != nil {
			t.Fatal(err)
		}
		if cmd, err := readLaunchCommand("vm"); err != nil || cmd.Args[1] != want {
			t.Errorf("%s became %v, %v", was, cmd.Args, err)
		}
	}
}

func TestTheGuestHasAMicrophoneOnlyWhenSomebodySaysSo(t *testing.T) {
	for _, driver := range []string{"dbus", "pa", "pipewire"} {
		o := outlets{direct: true, audio: driver}
		if args := strings.Join(o.soundArgs(false), " "); !strings.Contains(args, "-device hda-output,") || strings.Contains(args, "duplex") {
			t.Errorf("%s: a card with an input without being asked: %s", driver, args)
		}
		if args := strings.Join(o.soundArgs(true), " "); !strings.Contains(args, "-device hda-duplex,") {
			t.Errorf("%s: no microphone: %s", driver, args)
		}
	}
}
