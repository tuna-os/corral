package qemu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Rename gives a stopped VM another name. The guest keeps its own host name.
func Rename(name, newName string) (err error) {
	if err := CheckVMName(name); err != nil {
		return err
	}
	if err := ValidateVMName(newName); err != nil {
		return err
	}
	if IsRunning(name) {
		return errors.New("shut the VM down first: a running VM keeps its name")
	}
	hardwareMu.Lock()
	defer hardwareMu.Unlock()
	state, err := readHardware(name)
	if err != nil {
		return err
	}
	now, err := readLaunchCommand(name)
	if err != nil {
		return err
	}
	from, to := filepath.Join(VMHome(), name), filepath.Join(VMHome(), newName)
	// Not only VMs: anything there would be lost.
	if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%q already exists", newName)
	}
	if err := StopSwtpm(name); err != nil {
		return fmt.Errorf("stopping the TPM of %s: %w", name, err)
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	units := systemdUserDir()
	oldUnit, newUnit := filepath.Join(units, "corral-"+name+".service"), filepath.Join(units, "corral-"+newName+".service")
	files := map[string][]byte{}
	for _, f := range []string{commandFile, hardwareFile, "metadata.json"} {
		data, err := os.ReadFile(filepath.Join(to, f))
		if err == nil {
			files[f] = data
		}
	}
	defer func() {
		if err == nil {
			return
		}
		// Back to how it was.
		for f, data := range files {
			err = errors.Join(err, os.WriteFile(filepath.Join(to, f), data, 0o644))
		}
		err = errors.Join(err, os.Rename(to, from))
		if gone := os.Remove(newUnit); !errors.Is(gone, os.ErrNotExist) {
			err = errors.Join(err, gone)
		}
	}()

	base := renamedArgs(state.Base.Args, name, newName, from, to)
	args := renamedArgs(now.Args, name, newName, from, to)
	log := filepath.Join(to, "serial.log")
	values := map[string]any{"name": newName, "serial_log": log}
	// The longer name can put the serial socket past what a Unix socket takes.
	if !serialSocketFits(newName) {
		socket := serialSocketPath(newName)
		base, args = logOnlySerial(base, socket, log), logOnlySerial(args, socket, log)
		values["serial_console"] = false
	}
	if _, ok := files[hardwareFile]; ok {
		state.Base.Args = base
		state.Hardware.ISO = movedPath(state.Hardware.ISO, from, to)
		if err := writeHardware(newName, state); err != nil {
			return err
		}
	}
	if err := writeLaunchCommand(to, now.Binary, args); err != nil {
		return err
	}
	values["iso"] = discOf(args)
	if err := updateMetadata(newName, values); err != nil {
		return err
	}
	unit, err := renderUnit(newName, now.Binary, args)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(units, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(newUnit, []byte(unit), 0o644); err != nil {
		return err
	}
	// The VM has its new name now. What is left over does no harm.
	if gone := os.Remove(oldUnit); gone != nil && !errors.Is(gone, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "the old unit stays: %v\n", gone)
	}
	if userSystemd() {
		if out, err := systemctlRun("daemon-reload"); err != nil {
			fmt.Fprintf(os.Stderr, "reloading systemd: %v: %s\n", err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func movedPath(path, from, to string) string {
	if rest, ok := strings.CutPrefix(path, from+"/"); ok {
		return to + "/" + rest
	}
	return path
}

// renamedArgs is a QEMU command with the VM's name and folder replaced.
func renamedArgs(args []string, name, newName, from, to string) []string {
	// In an option with commas, QEMU wants a comma in a path twice.
	twice := func(s string) string { return strings.ReplaceAll(s, ",", ",,") }
	out := make([]string, len(args))
	for i, a := range args {
		if i > 0 && args[i-1] == "-name" && a == name {
			out[i] = newName
			continue
		}
		a = strings.ReplaceAll(a, from+"/", to+"/")
		if twice(from) != from {
			a = strings.ReplaceAll(a, twice(from)+"/", twice(to)+"/")
		}
		out[i] = a
	}
	return out
}
