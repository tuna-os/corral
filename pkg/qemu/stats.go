package qemu

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tuna-os/corral/pkg/types"
)

// Stats counts what a running VM has used of this computer since it started.
// Two readings give a rate.
type Stats struct {
	// CPUMillis is processor time, in milliseconds.
	CPUMillis int64 `json:"cpuMillis"`
	// MemoryBytes is what QEMU holds in memory now.
	MemoryBytes int64 `json:"memoryBytes"`
	ReadBytes   int64 `json:"readBytes"`
	WriteBytes  int64 `json:"writeBytes"`
}

// clockTick is USER_HZ, which Linux fixes at 100 on the architectures here.
const clockTick = 100

// GetStats reads the counters of a running VM. Processor and memory come from
// /proc, so they are zero on other systems than Linux.
func GetStats(name string) (Stats, error) {
	var s Stats
	err := withQMP(name, func(m monitor) error {
		raw, err := m.run("query-blockstats", nil)
		if err != nil {
			return err
		}
		var drives []struct {
			Stats struct {
				Read  int64 `json:"rd_bytes"`
				Write int64 `json:"wr_bytes"`
			} `json:"stats"`
		}
		if err := json.Unmarshal(raw, &drives); err != nil {
			return err
		}
		for _, d := range drives {
			s.ReadBytes += d.Stats.Read
			s.WriteBytes += d.Stats.Write
		}
		return nil
	})
	if err != nil {
		return s, err
	}
	pid, ok := directPID(name)
	if !ok {
		main, _ := unitProperty("corral-"+name, "MainPID")
		pid = int(main)
	}
	if pid > 0 {
		s.CPUMillis, s.MemoryBytes = processUse(pid)
	}
	return s, nil
}

func processUse(pid int) (cpuMillis, memory int64) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0
	}
	// The program's name is in parentheses and can hold spaces.
	_, rest, _ := strings.Cut(string(stat[strings.LastIndexByte(string(stat), ')')+1:]), " ")
	fields := strings.Fields(rest)
	if len(fields) < 22 {
		return 0, 0
	}
	number := func(i int) int64 { n, _ := strconv.ParseInt(fields[i], 10, 64); return n }
	return (number(11) + number(12)) * 1000 / clockTick, number(21) * int64(os.Getpagesize())
}

// DiskSpace is what a VM's folder takes on this computer, and what is free
// there. A disk starts small and grows as the guest writes.
func DiskSpace(name string) (used, free int64, err error) {
	if err := CheckVMName(name); err != nil {
		return 0, 0, err
	}
	dir := filepath.Join(VMHome(), name)
	info, err := os.Stat(filepath.Join(dir, "disk.qcow2"))
	if err != nil {
		return 0, 0, err
	}
	free, err = freeSpace(dir)
	return info.Size(), free, err
}

// SSHPort is the port of this computer that leads to the guest's SSH, or 0.
func SSHPort(name string) int {
	meta, err := readMetadata(name)
	if err != nil {
		return 0
	}
	return meta.SSHPort
}

// Clone makes a new VM with a copy of a stopped VM's disk and settings. The
// guest inside keeps its host name and its keys.
func Clone(name, newName string) (err error) {
	if err := CheckVMName(name); err != nil {
		return err
	}
	state, err := readHardware(name)
	if err != nil {
		return err
	}
	if err := ValidateVMName(newName); err != nil {
		return err
	}
	if Exists(newName) {
		return fmt.Errorf("VM %q already exists", newName)
	}
	if IsRunning(name) {
		return errors.New("shut the VM down first: a disk in use cannot be copied")
	}
	dir, copied := filepath.Join(VMHome(), name), filepath.Join(VMHome(), newName)
	meta, err := readMetadata(name)
	if err != nil {
		return err
	}
	vars, varsErr := os.ReadFile(filepath.Join(dir, "vars.fd"))
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(copied))
		}
	}()
	err = create(types.CreateOpts{
		Name: newName, Backend: "qemu", Arch: meta.Arch, UEFI: varsErr == nil, SecureBoot: meta.SecureBoot,
		CPU: state.Hardware.CPU, Mem: state.Hardware.Memory,
		QCOW: filepath.Join(dir, "disk.qcow2"), TPM: meta.TPM,
	}, meta.GPU, meta.TwoMonitors)
	if err != nil {
		return err
	}
	if varsErr == nil {
		if err := os.WriteFile(filepath.Join(copied, "vars.fd"), vars, 0o644); err != nil {
			return err
		}
	}
	// A port or a USB device can go to one VM only.
	hw := state.Hardware
	hw.Forwards, hw.USB = nil, nil
	if err := updateMetadata(newName, map[string]any{"disk_size": meta.Disk}); err != nil {
		return err
	}
	return SetHardware(newName, hw)
}
