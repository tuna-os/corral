//go:build !unix

package qemu

import (
	"errors"
	"syscall"
)

// maxSocketPath is the smallest limit of the Unix builds: js/wasm has no
// sockaddr_un to take one from.
const maxSocketPath = 104

// newSessionAttr has no session to create off Unix. The only such build is
// the js/wasm demo (#284), which never starts a real QEMU.
func newSessionAttr() *syscall.SysProcAttr {
	return nil
}

func freeSpace(string) (int64, error) { return 0, errors.ErrUnsupported }

// fdRights is nil: file descriptors cannot be sent here, and no Flatpak runs here.
func fdRights(int) []byte { return nil }
