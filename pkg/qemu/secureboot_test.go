package qemu

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func secureFirmware(t *testing.T) (code, vars string) {
	t.Helper()
	code, vars = writeFirmware(t, "code.secboot.fd"), writeFirmware(t, "vars.secboot.fd")
	t.Setenv("CORRAL_OVMF_SECBOOT_CODE", code)
	t.Setenv("CORRAL_OVMF_SECBOOT_VARS", vars)
	return code, vars
}

func TestFindSecureBootFirmwareOverride(t *testing.T) {
	code, vars := secureFirmware(t)
	gotCode, gotVars, err := FindSecureBootFirmware()
	if err != nil || gotCode != code || gotVars != vars {
		t.Fatalf("FindSecureBootFirmware = %q, %q, %v; want %q, %q", gotCode, gotVars, err, code, vars)
	}
}

func TestFindSecureBootFirmwareMissingDoesNotFallBack(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.fd")
	present := writeFirmware(t, "present.fd")
	for name, pair := range map[string][2]string{
		"no code":   {missing, present},
		"no vars":   {present, missing},
		"code only": {present, ""},
		"vars only": {"", present},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CORRAL_OVMF_SECBOOT_CODE", pair[0])
			t.Setenv("CORRAL_OVMF_SECBOOT_VARS", pair[1])
			code, vars, err := FindSecureBootFirmware()
			if err == nil || !strings.Contains(err.Error(), "Secure Boot firmware was not found") {
				t.Fatalf("FindSecureBootFirmware = %q, %q, %v", code, vars, err)
			}
		})
	}
}

func TestSecureBootCandidatesAreEnrolledPairs(t *testing.T) {
	t.Setenv("CORRAL_OVMF_SECBOOT_CODE", "")
	t.Setenv("CORRAL_OVMF_SECBOOT_VARS", "")
	list := candidateSecureBootFirmwares()
	if len(list) == 0 {
		t.Fatal("no candidates")
	}
	for _, c := range list {
		if !strings.Contains(c.code, ".secboot.") && !strings.Contains(c.code, ".ms.") {
			t.Errorf("code %q is not a Secure Boot build", c.code)
		}
		if !strings.Contains(c.vars, ".secboot.") && !strings.Contains(c.vars, ".ms.") {
			t.Errorf("vars %q has no enrolled keys", c.vars)
		}
	}
}

// The Flatpak cannot see the host's firmware, so it ships its own pair.
func TestSecureBootCandidatesStartWithFlatpakPair(t *testing.T) {
	t.Setenv("CORRAL_OVMF_SECBOOT_CODE", "")
	t.Setenv("CORRAL_OVMF_SECBOOT_VARS", "")
	want := firmwarePair{"/app/share/OVMF/OVMF_CODE_4M.secboot.fd", "/app/share/OVMF/OVMF_VARS_4M.ms.fd"}
	if got := candidateSecureBootFirmwares()[0]; got != want {
		t.Fatalf("first candidate = %+v, want %+v", got, want)
	}
}

const secureFlashGlobal = "driver=cfi.pflash01,property=secure,value=on"

func TestQEMUArgsSecureBoot(t *testing.T) {
	opts := generateUnitOpts{Name: "vm", Arch: types.ArchAMD64, Acceleration: "tcg", Mem: "2G", CPU: 1,
		UEFICode: "/code.fd", UEFIVars: "/vars.fd"}
	plain := qemuArgs(opts)
	if joined := strings.Join(plain, " "); strings.Contains(joined, "smm=") || strings.Contains(joined, "-global") {
		t.Fatalf("default arguments changed: %s", joined)
	}
	opts.SecureBoot = true
	secure := qemuArgs(opts)
	want := slices.Clone(plain)
	i := slices.Index(want, "q35,accel=tcg")
	want[i] += ",smm=on"
	j := slices.Index(want, "if=pflash,format=raw,readonly=on,file=/code.fd") - 1
	want = slices.Insert(want, j, "-global", secureFlashGlobal)
	if !slices.Equal(secure, want) {
		t.Fatalf("args = %q\nwant %q", secure, want)
	}
}

func TestCreateSecureBoot(t *testing.T) {
	fakeHost(t)
	_, vars := secureFirmware(t)
	plain := writeFirmware(t, "plain.fd")
	t.Setenv("CORRAL_OVMF_CODE", plain)
	t.Setenv("CORRAL_OVMF_VARS", plain)

	opts := types.CreateOpts{Name: "sb", Arch: types.ArchAMD64, UEFI: true}
	if err := Create(opts); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(VMHome(), "sb")
	opts.SecureBoot, opts.Force = true, true
	if err := Create(opts); err != nil {
		t.Fatal(err)
	}
	check := func(name string) {
		t.Helper()
		dir := filepath.Join(VMHome(), name)
		got, err := os.ReadFile(filepath.Join(dir, "vars.fd"))
		want, _ := os.ReadFile(vars)
		if err != nil || string(got) != string(want) {
			t.Errorf("%s vars.fd = %q, %v; want the enrolled template", name, got, err)
		}
		meta, err := readMetadata(name)
		if err != nil || !meta.SecureBoot {
			t.Errorf("%s metadata secure_boot = %v, %v", name, meta.SecureBoot, err)
		}
		cmd, err := readLaunchCommand(name)
		if err != nil || !slices.Contains(cmd.Args, secureFlashGlobal) {
			t.Errorf("%s recorded command = %q, %v", name, cmd.Args, err)
		}
		unit, err := os.ReadFile(filepath.Join(systemdUserDir(), "corral-"+name+".service"))
		if err != nil || !strings.Contains(string(unit), secureFlashGlobal) || !strings.Contains(string(unit), "smm=on") {
			t.Errorf("%s unit = %s, %v", name, unit, err)
		}
	}
	check("sb")

	// A copy of a Secure Boot VM is one too.
	if err := os.WriteFile(filepath.Join(dir, "disk.qcow2"), []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Clone("sb", "copy"); err != nil {
		t.Fatal(err)
	}
	check("copy")
}

func TestCreateSecureBootRefusals(t *testing.T) {
	fakeHost(t)
	missing := filepath.Join(t.TempDir(), "missing.fd")
	for _, tc := range []struct {
		name  string
		opts  types.CreateOpts
		found bool
		want  string
	}{
		{"bios", types.CreateOpts{Arch: types.ArchAMD64}, true, "requires UEFI"},
		{"arm", types.CreateOpts{Arch: types.ArchARM64, UEFI: true}, true, "amd64"},
		{"nofirmware", types.CreateOpts{Arch: types.ArchAMD64, UEFI: true}, false, "Secure Boot firmware was not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secureFirmware(t)
			if !tc.found {
				t.Setenv("CORRAL_OVMF_SECBOOT_CODE", missing)
			}
			tc.opts.Name, tc.opts.SecureBoot = tc.name, true
			if err := Create(tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if Exists(tc.name) {
				t.Error("a refused create left a VM directory")
			}
		})
	}
}
