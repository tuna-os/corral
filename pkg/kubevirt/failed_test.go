package kubevirt

import (
	"errors"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

// The commands say why they fail, not only "exit status 1".
func TestAFailedCommandSaysWhy(t *testing.T) {
	const why = "Unable to connect to the server: connection refused"
	exit := errors.New("exit status 1")
	fake := shell.NewFake()
	for _, prefix := range []string{"kubectl", "virtctl", "/fake/bin/virtctl"} {
		fake.AddPrefixResponse(prefix, "noise\n"+why+"\n", exit)
	}
	SetPackageRunner(fake)
	t.Cleanup(func() { SetPackageRunner(shell.Real{}) })
	client := NewClientWithRunner("vms", fake)

	_, list := client.ListVMs()
	_, status := Kube{}.USB("vms", "desk")
	for name, err := range map[string]error{
		"list":    list,
		"status":  status,
		"usb on":  Kube{}.SetUSB("vms", "desk", true),
		"restart": client.RestartVM("desk"),
	} {
		if !errors.Is(err, exit) || !strings.Contains(err.Error(), why) || strings.Contains(err.Error(), "noise") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A command that crashes says why above its trace, not on its last line.
func TestAFailedCommandSaysWhyItCrashed(t *testing.T) {
	const trace = "\ngoroutine 1 [running]:\n\tcrypto/opensslsetup.go:28 +0x7d\nexit status 2\n"
	for _, why := range []string{
		"panic: opensslcrypto: can't load libcrypto.so",
		"fatal error: runtime: out of memory",
	} {
		err := failed(errors.New("exit status 2"), []byte("noise\n"+why+"\n"+trace))
		if err.Error() != "exit status 2: "+why {
			t.Errorf("%q: %v", why, err)
		}
	}
}
