//go:build unix

package qemu

import "syscall"

// maxSocketPath is the room for a Unix socket's path: 108 bytes on Linux, 104
// on macOS.
const maxSocketPath = len(syscall.RawSockaddrUnix{}.Path)

// newSessionAttr puts the QEMU child in its own session, so the VM outlives
// the shell that started it.
func newSessionAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// freeSpace is what this account can still write to the file system of path.
func freeSpace(path string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}

// fdRights is the control message that carries a file descriptor to QEMU.
func fdRights(fd int) []byte { return syscall.UnixRights(fd) }
