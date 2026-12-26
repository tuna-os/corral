package davshare_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/ippshare"
)

// installedScript is what a person runs in a Windows guest.
const installedScript = "../ippshare/windows/corral-printer.ps1"

// A real Windows guest of plain QEMU adds the shared printer through
// spice-webdavd, with the script that a person installs, and prints on it: the way of `corral display printer`, without
// a cluster. It installs Windows first, so it takes long, and is skipped unless
// the environment names what it needs, as .github/workflows/windows-folder.yml
// does:
//
//	CORRAL_WINPRINT_ISO     Windows Server 2022 evaluation
//	CORRAL_WINPRINT_VIRTIO  virtio-win.iso
//	CORRAL_WINPRINT_MSI     spice-webdavd for x64
//	CORRAL_WINPRINT_CONSOLE where to keep what the guest says (not required)
//
// The computer needs a queue of CUPS named eve. The test sees that the job
// leaves the guest; the workflow sees that the page reaches the printer.
func TestWindowsGuestPrintsOnTheSharedPrinter(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"ISO", "VIRTIO", "MSI"} {
		if env[name] = os.Getenv("CORRAL_WINPRINT_" + name); env[name] == "" {
			t.Skip("set CORRAL_WINPRINT_" + name + " to run a Windows guest that prints")
		}
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Minute)
	defer cancel()
	printer, err := ippshare.Open("ipp://localhost/printers/eve")
	if err != nil {
		t.Fatal(err)
	}
	answers, disk := windowsMedia(ctx, t, dir, "testdata/windows/printer.ps1", env["MSI"], installedScript)
	console := os.Getenv("CORRAL_WINPRINT_CONSOLE")
	if console == "" {
		console = filepath.Join(dir, "console.txt")
	}
	sock := filepath.Join(dir, "webdav")
	guest := bootWindows(ctx, t, console, sock, disk, []string{env["ISO"], env["VIRTIO"], answers})

	closeShare := serveOnPort(ctx, t, sock, printer, func() error { return nil })
	guest.waits(t, "AT close", 60*time.Minute)
	closeShare()
	guest.waits(t, "DONE", 20*time.Minute)

	text := guest.said(t)
	for _, check := range []string{"services", "printer-answers", "add", "print", "sent", "uninstall", "add-again", "gone", "removed"} {
		if !strings.Contains(text, "CORRAL-WIN PASS "+check+":") {
			t.Errorf("the guest did not pass %q", check)
		}
	}
	if strings.Contains(text, "CORRAL-WIN FAIL ") {
		t.Error("the guest says that something failed")
	}
}

// A call that waits for the print spooler, a service or an event log may never
// return. The script then says nothing more, not even why, so it makes such
// calls only as code in quotes, which Bounded runs in a process that it can end.
func TestWindowsPrinterScriptCannotHang(t *testing.T) {
	for _, file := range []string{"testdata/windows/printer.ps1", installedScript} {
		cannotHang(t, file)
	}
}

func cannotHang(t *testing.T, file string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// Without the comments, which have apostrophes, then without the code in
	// quotes, keeping the lines.
	code := regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAllString(string(data), "")
	code = regexp.MustCompile(`'[^']*'`).ReplaceAllStringFunc(code, func(s string) string {
		return strings.Repeat("\n", strings.Count(s, "\n"))
	})
	hangs := regexp.MustCompile(`\b((Add|Get|Remove)-Printer|Get-PrintJob|Out-Printer|(Set|Start)-Service|Get-WinEvent|Get-PnpDevice)\b`)
	for i, line := range strings.Split(code, "\n") {
		if call := hangs.FindString(line); call != "" {
			t.Errorf("%s: line %d calls %s with no time limit", file, i+1, call)
		}
	}
}

// Bounded hands its arguments to the other process through a file. Each must
// arrive as itself, also at a compiled cmdlet, which takes no list for a string.
// The installed script keeps that file in its own folder: a person may start it
// from a place where nothing can be written, as a CD. PowerShell of any system
// shows this; the test is skipped without one.
func TestWindowsPrinterScriptPassesArguments(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh")
	}
	for _, file := range []string{"testdata/windows/printer.ps1", installedScript} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		bounded := regexp.MustCompile(`(?ms)^function Bounded\(.*?^}$`).FindString(string(data))
		if bounded == "" {
			t.Fatalf("%s has no function Bounded", file)
		}
		script := filepath.Join(t.TempDir(), "bounded.ps1")
		folder := t.TempDir()
		setup := "$ErrorActionPreference = 'Stop'\n$folder = '" + folder + "'\n"
		calls := `
Bounded 60 'none' '"$($with.Count) arguments"'
Bounded 60 'one' 'param($name) New-Variable -Name $name -Value set -PassThru | ForEach-Object Name' @('PRN')
Bounded 60 'two' 'param($name, $value) New-Variable -Name $name -Value $value -PassThru |
    ForEach-Object { "$($_.Name)=$($_.Value)" }' @('corral', 'http://localhost:9843/ipp/print')
Bounded 60 'three' 'param($text, $empty, $since) "$text,$($null -eq $empty),$($since.Year)"' @('a b', $null, (Get-Date '2001-02-03'))
`
		want := "0 arguments\nPRN\ncorral=http://localhost:9843/ipp/print\na b,True,2001\n"
		if file == installedScript {
			calls += "Bounded 60 'where' 'param($folder) @(Get-ChildItem $folder -Filter step-in-*).Count' @($folder)\n"
			want += "1\n"
		}
		if err := os.WriteFile(script, []byte(setup+bounded+calls), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, pwsh, "-NoProfile", "-NonInteractive", "-File", script).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", file, err, out)
		}
		if got := strings.ReplaceAll(string(out), "\r", ""); got != want {
			t.Errorf("%s: Bounded gave\n%s\nwant\n%s", file, got, want)
		}
	}
}

// Windows Server 2022 adds a printer by its address only with a name too, and
// asks for one that is missing. So the script and what a person is told to type
// give one.
func TestWindowsPrinterCommandHasAName(t *testing.T) {
	for _, file := range []string{installedScript, "../../cmd/display_share.go", "../../display/README.md"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		commands := regexp.MustCompile(`Add-Printer[^\n']*-IppURL[^\n']*`).FindAllString(string(data), -1)
		if len(commands) == 0 {
			t.Errorf("%s: no Add-Printer -IppURL", file)
		}
		for _, command := range commands {
			if !strings.Contains(command, " -Name ") {
				t.Errorf("%s: %q has no -Name", file, command)
			}
		}
	}
}

// The script adds, keeps and removes the printer as pkg/bootc/printer.py does.
// PowerShell of any system shows this, with a spooler and a record in memory;
// the test is skipped without one.
func TestWindowsPrinterScriptKeepsToItsOwnPrinter(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh")
	}
	path, err := filepath.Abs(installedScript)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, pwsh, "-NoProfile", "-NonInteractive", "-File",
		"testdata/windows/corral-printer_test.ps1", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
