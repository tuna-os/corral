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
//
// Before that it says whether the port answers, and whether the printer answers
// a Get-Printer-Attributes of PowerShell, which tells a fault of the way there
// from one of what Windows asks or reads. If Add-Printer fails, it tries once
// more with the services of network discovery, which Windows Server leaves off
// and the error of Add-Printer names. That is a finding only: GUEST-ADD stays 1.
const windowsScript = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$port = New-Object System.IO.Ports.SerialPort 'COM1', 115200
$port.Open()
function Say($text) { $port.WriteLine(($text | Out-String -Width 200).TrimEnd()) }
$url = 'http://10.0.2.100:631/printers/QUEUE'

# The smallest Get-Printer-Attributes of RFC 8010.
function Ask-Printer {
    $ascii = [Text.Encoding]::ASCII
    [byte[]]$body = 2, 0, 0, 0x0b, 0, 0, 0, 1, 1
    foreach ($a in @(
        @(0x47, 'attributes-charset', 'utf-8'),
        @(0x48, 'attributes-natural-language', 'en'),
        @(0x45, 'printer-uri', 'ipp://10.0.2.100:631/printers/QUEUE'))) {
        $body += [byte[]]@($a[0], 0, $a[1].Length) + $ascii.GetBytes($a[1])
        $body += [byte[]]@(0, $a[2].Length) + $ascii.GetBytes($a[2])
    }
    $body += [byte]3
    $r = Invoke-WebRequest -Uri $url -Method Post -ContentType 'application/ipp' -Body $body -UseBasicParsing -TimeoutSec 60
    $answer = $r.RawContentStream.ToArray()
    Say ('GUEST-ASK HTTP {0}, {1} bytes, IPP status 0x{2:x2}{3:x2}' -f [int]$r.StatusCode, $answer.Length, $answer[2], $answer[3])
}

try {
    Say 'GUEST-LOGON'
    $added = 1; $printed = 1; $sent = 1
    $open = $false
    foreach ($try in 1..60) {
        $open = Test-NetConnection 10.0.2.100 -Port 631 -InformationLevel Quiet -WarningAction SilentlyContinue
        if ($open) { break }
        Start-Sleep 2
    }
    Say "GUEST-PORT open: $open"
    if (-not $open) { throw 'port 631 of 10.0.2.100 never answered' }
    # A failure here does not keep Add-Printer from its own try.
    try { Ask-Printer } catch { Say "GUEST-ASK failed: $_" }
    $before = @(Get-Printer | ForEach-Object Name)
    try {
        Add-Printer -IppURL $url
    } catch {
        $first = $_
        try {
            Get-Service fdPHost, FDResPub, DeviceAssociationService | ForEach-Object { Say "GUEST-SERVICE $($_.Name) $($_.Status) $($_.StartType)" }
            foreach ($name in 'fdPHost', 'FDResPub') { Set-Service $name -StartupType Manual; Start-Service $name }
            Add-Printer -IppURL $url
            Say 'GUEST-DISCOVERY Add-Printer works with network discovery'
        } catch {
            Say "GUEST-DISCOVERY Add-Printer fails with network discovery too: $_"
        }
        throw $first
    }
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
// environment names them, as windows-printer.yml does. CORRAL_PRINT_TRAFFIC is
// a file for what Windows and the printer said to each other.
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
	capture := filepath.Join(dir, "net0.pcap")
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
		// The guest reaches only the printers, so this is their traffic.
		"-object", "filter-dump,id=dump0,netdev=net0,file="+capture,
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
	// No capture is a finding too, so the error of reading it is not one.
	packets, _ := os.ReadFile(capture)
	traffic := printTraffic(packets)
	if file := os.Getenv("CORRAL_PRINT_TRAFFIC"); file != "" {
		if err := os.WriteFile(file, []byte(traffic), 0o644); err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		t.Log(console)
		t.Log(traffic)
	}
}
