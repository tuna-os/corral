//go:build !linux

package usbredir

import (
	"errors"
	"os"
)

// Open needs the device files of Linux.
func Open(*os.File) (Device, error) {
	return nil, errors.New("Corral can pass on USB devices only from Linux; use `corral usb listen` with the program usbredirect")
}
