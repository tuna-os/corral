package qemu

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func writeFirmware(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("firmware "+name), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFindUEFIFirmwareOverrideWithoutVarsTemplate(t *testing.T) {
	code := writeFirmware(t, "code.fd")
	t.Setenv("CORRAL_OVMF_CODE", code)
	t.Setenv("CORRAL_OVMF_VARS", "")
	for _, arch := range []types.GuestArch{types.ArchAMD64, types.ArchARM64} {
		gotCode, gotVars, err := FindUEFIFirmwareForArch(arch)
		if err != nil || gotCode != code || gotVars != "" {
			t.Errorf("FindUEFIFirmwareForArch(%s) = %q, %q, %v; want %q with no vars template", arch, gotCode, gotVars, err, code)
		}
	}
	if !UEFIAvailable() {
		t.Error("UEFIAvailable() = false with a readable CORRAL_OVMF_CODE override")
	}
}

func TestFindUEFIFirmwareOverrideWithVarsTemplate(t *testing.T) {
	code, vars := writeFirmware(t, "code.fd"), writeFirmware(t, "vars.fd")
	t.Setenv("CORRAL_OVMF_CODE", code)
	t.Setenv("CORRAL_OVMF_VARS", vars)
	gotCode, gotVars, err := FindUEFIFirmwareForArch(types.ArchAMD64)
	if err != nil || gotCode != code || gotVars != vars {
		t.Errorf("FindUEFIFirmwareForArch = %q, %q, %v; want %q, %q", gotCode, gotVars, err, code, vars)
	}
}

func TestFindUEFIFirmwareOverrideWithMissingVarsDoesNotFallBack(t *testing.T) {
	// A present code image paired with an absent vars template is not a usable
	// pair, and an explicit override must not fall back to host firmware.
	t.Setenv("CORRAL_OVMF_CODE", writeFirmware(t, "code.fd"))
	t.Setenv("CORRAL_OVMF_VARS", filepath.Join(t.TempDir(), "missing-vars.fd"))
	for _, arch := range []types.GuestArch{types.ArchAMD64, types.ArchARM64} {
		if code, vars, err := FindUEFIFirmwareForArch(arch); err == nil {
			t.Errorf("FindUEFIFirmwareForArch(%s) = %q, %q, nil; want an error for the missing vars template", arch, code, vars)
		}
	}
	if UEFIAvailable() {
		t.Error("UEFIAvailable() = true although the override's vars template is missing")
	}
}

func TestCopyFile(t *testing.T) {
	src := writeFirmware(t, "vars.fd")
	dst := filepath.Join(t.TempDir(), "copy.fd")
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "firmware vars.fd" {
		t.Errorf("copy = %q, %v; want the source contents", got, err)
	}
	if err := copyFile(filepath.Join(t.TempDir(), "absent.fd"), dst); err == nil {
		t.Error("copyFile of a missing source should fail")
	}
	if err := copyFile(src, filepath.Join(t.TempDir(), "no-such-dir", "copy.fd")); err == nil {
		t.Error("copyFile into a missing directory should fail")
	}
}
