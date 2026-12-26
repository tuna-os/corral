package qemu

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// windowsAnswerFile installs the second image of the evaluation ISO (Standard
// with a desktop) with no questions, on a BIOS machine with one disk, and runs
// print.ps1 at the first logon. It is not pkg/windows.AutounattendXML, which is
// for UEFI and KubeVirt: a BIOS boots an empty disk's CD without a key press.
// The echo command says on the serial port that Setup installed the system. A
// command that fails ends Setup, so it must not, and Windows PE, which installs,
// has no COM1.
const windowsAnswerFile = `<?xml version="1.0" encoding="utf-8"?>
<unattend xmlns="urn:schemas-microsoft-com:unattend" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State">
  <settings pass="windowsPE">
    <component name="Microsoft-Windows-International-Core-WinPE" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <SetupUILanguage><UILanguage>en-US</UILanguage></SetupUILanguage>
      <InputLocale>en-US</InputLocale>
      <SystemLocale>en-US</SystemLocale>
      <UILanguage>en-US</UILanguage>
      <UserLocale>en-US</UserLocale>
    </component>
    <component name="Microsoft-Windows-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <DiskConfiguration>
        <Disk wcm:action="add">
          <DiskID>0</DiskID>
          <WillWipeDisk>true</WillWipeDisk>
          <CreatePartitions>
            <CreatePartition wcm:action="add">
              <Order>1</Order>
              <Type>Primary</Type>
              <Extend>true</Extend>
            </CreatePartition>
          </CreatePartitions>
          <ModifyPartitions>
            <ModifyPartition wcm:action="add">
              <Order>1</Order>
              <PartitionID>1</PartitionID>
              <Active>true</Active>
              <Format>NTFS</Format>
              <Letter>C</Letter>
            </ModifyPartition>
          </ModifyPartitions>
        </Disk>
      </DiskConfiguration>
      <ImageInstall>
        <OSImage>
          <InstallFrom>
            <MetaData wcm:action="add">
              <Key>/IMAGE/INDEX</Key>
              <Value>2</Value>
            </MetaData>
          </InstallFrom>
          <InstallTo>
            <DiskID>0</DiskID>
            <PartitionID>1</PartitionID>
          </InstallTo>
        </OSImage>
      </ImageInstall>
      <UserData>
        <AcceptEula>true</AcceptEula>
      </UserData>
    </component>
  </settings>
  <settings pass="specialize">
    <component name="Microsoft-Windows-Deployment" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add">
          <Order>1</Order>
          <Path>cmd /c echo GUEST-SPECIALIZE &gt; COM1 &amp; exit /b 0</Path>
        </RunSynchronousCommand>
      </RunSynchronous>
    </component>
  </settings>
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <ProtectYourPC>3</ProtectYourPC>
      </OOBE>
      <UserAccounts>
        <AdministratorPassword>
          <Value>Corral-print-1</Value>
          <PlainText>true</PlainText>
        </AdministratorPassword>
      </UserAccounts>
      <AutoLogon>
        <Password>
          <Value>Corral-print-1</Value>
          <PlainText>true</PlainText>
        </Password>
        <Enabled>true</Enabled>
        <Username>Administrator</Username>
        <LogonCount>1</LogonCount>
      </AutoLogon>
      <FirstLogonCommands>
        <SynchronousCommand wcm:action="add">
          <Order>1</Order>
          <CommandLine>cmd /c for %d in (D E F G) do @if exist %d:\print.ps1 powershell -NoProfile -ExecutionPolicy Bypass -File %d:\print.ps1</CommandLine>
        </SynchronousCommand>
      </FirstLogonCommands>
    </component>
  </settings>
</unattend>
`

// windowsScript adds the printer by the address of docs/user-guide.md, and
// prints. QUEUE is the name of the queue. Each result line has 0 for success.
// The printer gets its name from Windows, so it is the one that is new.
const windowsScript = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$port = New-Object System.IO.Ports.SerialPort 'COM1', 115200
$port.Open()
function Say($text) { $port.WriteLine(($text | Out-String -Width 200).TrimEnd()) }

try {
    Say 'GUEST-LOGON'
    $added = 1; $printed = 1; $sent = 1
    foreach ($try in 1..60) {
        if (Test-NetConnection 10.0.2.100 -Port 631 -InformationLevel Quiet -WarningAction SilentlyContinue) { break }
        Start-Sleep 2
    }
    $before = @(Get-Printer | ForEach-Object Name)
    Add-Printer -IppURL 'http://10.0.2.100:631/printers/QUEUE'
    $printer = Get-Printer | Where-Object { $before -notcontains $_.Name } | Select-Object -First 1
    if (-not $printer) { throw 'Add-Printer added no printer' }
    $added = 0
    Say ($printer | Format-List Name, DriverName, PortName, PrinterStatus)

    'a letter from the guest' | Out-Printer -Name $printer.Name
    $printed = 0
    foreach ($try in 1..150) {
        $jobs = @(Get-PrintJob -PrinterName $printer.Name)
        if ($jobs.Count -eq 0) { $sent = 0; break }
        Start-Sleep 2
    }
    if ($sent -ne 0) { Say ($jobs | Format-List Id, JobStatus, Size, TotalPages) }
} catch {
    Say "GUEST-ERROR $_"
    Say ($_ | Format-List * -Force)
} finally {
    Say "GUEST-ADD $added"
    Say "GUEST-PRINT $printed"
    Say "GUEST-SENT $sent"
    if ($added + $printed + $sent) {
        $ErrorActionPreference = 'Continue'
        Say (ipconfig)
        Say (Get-Printer | Format-List Name, DriverName, PortName, PrinterStatus)
        Say (Get-WinEvent -LogName 'Microsoft-Windows-PrintService/Admin' -MaxEvents 20 | Format-List TimeCreated, Id, Message)
    }
    # The last request of the job may still be on its way.
    Start-Sleep 30
    Say 'GUEST-DONE'
    $port.Close()
    shutdown.exe /s /t 0 /f
}
`

// A Windows guest adds a printer by its address through the guestfwd of
// printForward, and prints on it. It installs Windows first, which takes a long
// time. It needs QEMU with KVM, genisoimage, CUPS on this computer and an
// evaluation ISO of Windows Server 2025, so it is skipped unless the
// environment names them, as windows-printer.yml does.
func TestLocalWindowsPrints(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"WINDOWS_ISO", "CORRAL", "QUEUE"} {
		if env[name] = os.Getenv("CORRAL_PRINT_" + name); env[name] == "" {
			t.Skip("set CORRAL_PRINT_" + name + " to run a Windows guest that prints")
		}
	}
	original := corralBinary
	corralBinary = func() string { return env["CORRAL"] }
	t.Cleanup(func() { corralBinary = original })

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	answers, script := filepath.Join(dir, "autounattend.xml"), filepath.Join(dir, "print.ps1")
	for file, content := range map[string]string{
		answers: windowsAnswerFile,
		script:  strings.ReplaceAll(windowsScript, "QUEUE", env["QUEUE"]),
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seed, disk := filepath.Join(dir, "seed.iso"), filepath.Join(dir, "disk.qcow2")
	run("genisoimage", "-output", seed, "-joliet", "-rock", answers, script)
	run("qemu-img", "create", "-f", "qcow2", disk, "40G")

	// Only devices that Windows has drivers for. Each AHCI port of q35 holds one
	// device, so each drive names its port. The network reaches nothing but the
	// printers (restrict=on), so Windows fetches no driver. Windows restarts while
	// it installs, so there is no -no-reboot.
	out, err := exec.CommandContext(ctx, "qemu-system-x86_64",
		"-machine", "q35", "-accel", "kvm", "-cpu", "host", "-m", "4G", "-smp", "4",
		"-display", "none", "-monitor", "none", "-serial", "stdio",
		"-drive", "if=none,id=disk,format=qcow2,file="+disk, "-device", "ide-hd,drive=disk,bus=ide.0,bootindex=0",
		"-drive", "if=none,id=setup,media=cdrom,readonly=on,file="+env["WINDOWS_ISO"], "-device", "ide-cd,drive=setup,bus=ide.1,bootindex=1",
		"-drive", "if=none,id=seed,media=cdrom,readonly=on,file="+seed, "-device", "ide-cd,drive=seed,bus=ide.2",
		"-netdev", "user,id=net0,restrict=on"+printForward(dir), "-device", "e1000,netdev=net0,romfile=",
	).CombinedOutput()
	console := strings.ReplaceAll(string(out), "\r", "")
	if file := os.Getenv("CORRAL_PRINT_CONSOLE"); file != "" {
		if err := os.WriteFile(file, []byte(console), 0o644); err != nil {
			t.Error(err)
		}
	}
	if err != nil {
		t.Errorf("QEMU: %v", err)
	}

	for what, want := range map[string]string{
		"Add-Printer adds the printer": `GUEST-ADD 0\n`,
		"Windows takes the page":       `GUEST-PRINT 0\n`,
		"the job leaves Windows":       `GUEST-SENT 0\n`,
		"the script came to an end":    `GUEST-DONE`,
	} {
		if !regexp.MustCompile(want).MatchString(console) {
			t.Errorf("%s: the guest did not say %q", what, want)
		}
	}
	jobs, err := filepath.Glob(filepath.Join(dir, "print-jobs", env["QUEUE"], "*"))
	if err != nil || len(jobs) != 1 {
		t.Errorf("want the number of the guest's one job under %s, have %v (%v)", dir, jobs, err)
	}
	if t.Failed() {
		t.Log(console)
	}
}
