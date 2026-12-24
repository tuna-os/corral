//go:build !unix

package qemu

import "syscall"

// newSessionAttr has no session to create off Unix. The only such build is
// the js/wasm demo (#284), which never starts a real QEMU.
func newSessionAttr() *syscall.SysProcAttr {
	return nil
}

// fdRights is nil: file descriptors cannot be sent here, and no Flatpak runs here.
func fdRights(int) []byte { return nil }
