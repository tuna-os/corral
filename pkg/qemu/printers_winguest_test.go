package qemu

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestLocalWindowsPrintDeliveryNeedsBothQueuesAndDocuments(t *testing.T) {
	tests := []struct {
		name      string
		completed map[string]string
		documents int
		want      bool
	}{
		{
			name: "both jobs and pages",
			completed: map[string]string{
				"eve":    "eve-1 corral-guest 1024 Mon Dec 1",
				"office": "office-2 corral-guest 1024 Mon Dec 1",
			},
			documents: 2,
			want:      true,
		},
		{
			name: "second job is pending",
			completed: map[string]string{
				"eve": "eve-1 corral-guest 1024 Mon Dec 1",
			},
			documents: 2,
		},
		{
			name: "one page has not arrived",
			completed: map[string]string{
				"eve":    "eve-1 corral-guest 1024 Mon Dec 1",
				"office": "office-2 corral-guest 1024 Mon Dec 1",
			},
			documents: 1,
		},
		{
			name: "job belongs to another user",
			completed: map[string]string{
				"eve":    "eve-1 corral-guest 1024 Mon Dec 1",
				"office": "office-2 somebody-else 1024 Mon Dec 1",
			},
			documents: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := localWindowsPrintsDelivered([]string{"eve", "office"}, tt.completed, tt.documents); got != tt.want {
				t.Fatalf("localWindowsPrintsDelivered() = %v, want %v", got, tt.want)
			}
		})
	}
}

func localWindowsPrintsDelivered(queues []string, completed map[string]string, documents int) bool {
	if documents < len(queues) {
		return false
	}
	for _, queue := range queues {
		line := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(queue) + `-[0-9]+\s+corral-guest(?:\s|$)`)
		if !line.MatchString(completed[queue]) {
			return false
		}
	}
	return true
}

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
// prints. QUEUE is the name of the queue, which needs no driver. Each result
// line has 0 for success. The printer gets its name from Windows, so it is the
// one that is new.
//
// Before that it says whether the port answers, and whether the printer answers
// a Get-Printer-Attributes of PowerShell, which tells a fault of the way there
// from one of what Windows asks or reads.
//
// Add-Printer can report an error such as "The specified printer already
// exists" with no printer to be seen. So the script looks for the new printer
// for a minute, whether or not there was an error, and prints on it if it comes.
// If none comes, it says which printers, ports, drivers and printer devices are
// there, before and after, and what the event logs say.
//
// After the page has left Windows, it tries to add the queue SECOND_NAME, if
// there is one: a queue with a generic driver. That only reports, on GUEST-HALL
// lines, and nothing is printed on it. Windows did not add such a queue in
// earlier runs, and did once the forwarder left out its incomplete device ID and
// the queue was enabled. Which of the two mattered is not known.
//
// Lines that start with GUEST-STATE and GUEST-EVENT are for the annotations of
// windows-printer.yml. The port writes them whole, so none is wrapped.
const windowsScript = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$port = New-Object System.IO.Ports.SerialPort 'COM1', 115200
$port.Open()
function Say($text) { $port.WriteLine(($text | Out-String -Width 200).TrimEnd()) }
$url = 'http://10.0.2.100:631/printers/QUEUE'
$second = 'SECOND_NAME'

# One line, cut, for an annotation.
function Line($text) {
    $text = "$text" -replace '\s+', ' '
    $port.WriteLine($text.Substring(0, [Math]::Min(300, $text.Length)))
}

# Each query has its own try, so that one that fails does not hide the others.
function Say-State($when) {
    foreach ($q in @(
        @('printers', { Get-Printer | ForEach-Object { "$($_.Name) [$($_.PortName); $($_.DriverName)]" } }),
        @('ports', { Get-PrinterPort | ForEach-Object Name }),
        @('drivers', { Get-PrinterDriver | ForEach-Object Name }),
        @('devices', { Get-PnpDevice | Where-Object { $_.Class -in 'Printer', 'PrintQueue' -or $_.InstanceId -match 'PRINT|IPP|DAF' } |
                ForEach-Object { "$($_.FriendlyName) [$($_.Class); $($_.Status); $($_.InstanceId)]" } }))) {
        $kind = $q[0]
        try {
            $items = @(& $q[1])
            if (-not $items) { Line "GUEST-STATE $when ${kind}: none" }
            foreach ($item in $items) { Line "GUEST-STATE $when ${kind}: $item" }
        } catch { Line "GUEST-STATE $when ${kind} failed: $_" }
    }
}

function Say-Events($since) {
    # The device installation marks its errors with "!!!".
    try {
        Select-String -Path "$env:windir\INF\setupapi.dev.log" -Pattern '^!!!' -ErrorAction Stop |
            Select-Object -Last 12 | ForEach-Object { Line "GUEST-EVENT setup setupapi $($_.Line)" }
    } catch { Line "GUEST-EVENT setup setupapi failed: $_" }
    foreach ($log in @(
        @('print', 'Microsoft-Windows-PrintService/Operational'),
        @('print', 'Microsoft-Windows-PrintService/Admin'),
        @('setup', 'Microsoft-Windows-DeviceSetupManager/Admin'),
        @('setup', 'Microsoft-Windows-Kernel-PnP/Configuration'))) {
        $kind, $name = $log
        $short = $name -replace '^Microsoft-Windows-', ''
        # Event 603, a printer connection that cannot be reopened, comes with
        # each Get-Printer of Wait-Printer and would push out all others.
        try {
            $events = Get-WinEvent -FilterHashtable @{LogName = $name; StartTime = $since} -ErrorAction Stop |
                Where-Object Id -ne 603 | Sort-Object TimeCreated | Select-Object -First 8
            foreach ($e in $events) {
                Line ('GUEST-EVENT {0} {1} {2:HH:mm:ss} {3}: {4}' -f $kind, $short, $e.TimeCreated, $e.Id, $e.Message)
            }
        } catch { Line "GUEST-EVENT $kind $short failed: $_" }
    }
}

# The printer that is not one of $before, or nothing after a minute.
function Wait-Printer($before) {
    foreach ($try in 1..30) {
        $new = Get-Printer | Where-Object { $before -notcontains $_.Name } | Select-Object -First 1
        if ($new) { return $new }
        Start-Sleep 2
    }
}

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
    $reported = $false
    $start = Get-Date
    # The log of each step of the print service is off unless asked for.
    try {
        wevtutil.exe sl Microsoft-Windows-PrintService/Operational /e:true
        if ($LASTEXITCODE) { throw "wevtutil exit $LASTEXITCODE" }
    } catch { Line "GUEST-EVENT print enabling PrintService/Operational failed: $_" }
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
    Say-State 'before'
    $before = @(Get-Printer | ForEach-Object Name)
    $failed = $null
    $start = Get-Date
    try {
        Add-Printer -IppURL $url
    } catch {
        $failed = $_
        Line "GUEST-FIRST Add-Printer failed: $_"
    }
    # An error of Add-Printer does not fail the test if the printer comes all
    # the same: the person in the guest has the printer then.
    $printer = Wait-Printer $before
    if (-not $printer) {
        Say-State 'after'
        Say-Events $start
        $reported = $true
        if ($failed) { throw $failed }
        throw 'Add-Printer added no printer'
    }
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

    # A report only: nothing here changes a result. The list of printers is new,
    # so that the printer above cannot count.
    if ($sent -eq 0 -and $second) {
        try {
            $others = @(Get-Printer | ForEach-Object Name)
            $start = Get-Date
            $failure = $null
            try {
                Add-Printer -IppURL ($url -replace '[^/]+$', $second)
            } catch {
                $failure = $_
            }
            if (Wait-Printer $others) {
                if ($failure) { Line "GUEST-HALL Add-Printer adds the printer, with an error: $failure" }
                else { Line 'GUEST-HALL Add-Printer adds the printer' }
            } else {
                if ($failure) { Line "GUEST-HALL Add-Printer fails: $failure" }
                else { Line 'GUEST-HALL Add-Printer reports no error and adds no printer' }
                Say-State 'hall'
                Say-Events $start
            }
        } catch { Line "GUEST-HALL could not be tried: $_" }
    }
} catch {
    Say "GUEST-ERROR $_"
    Say ($_ | Format-List * -Force)
} finally {
    Say "GUEST-ADD $added"
    Say "GUEST-PRINT $printed"
    Say "GUEST-SENT $sent"
    if ($added + $printed + $sent) {
        $ErrorActionPreference = 'Continue'
        try { Say (ipconfig) } catch { Say "ipconfig failed: $_" }
        if (-not $reported) {
            Say-State 'at the end'
            Say-Events $start
        }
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
// environment names them. windows-printer.yml runs the combined local Windows
// case below. CORRAL_PRINT_TRAFFIC is a file for what Windows and the printer
// said to each other, and CORRAL_PRINT_SECOND is the name of a second queue,
// which is tried and reported
// but need not work.
func TestLocalWindowsPrints(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"WINDOWS_ISO", "CORRAL", "QUEUE"} {
		if env[name] = os.Getenv("CORRAL_PRINT_" + name); env[name] == "" {
			t.Skip("set CORRAL_PRINT_" + name + " to run a Windows guest that prints")
		}
	}
	runLocalWindowsPrintsByAddress(t, env)
}

const windowsLocalPrinterScript = `$ErrorActionPreference = 'Stop'
	$ProgressPreference = 'SilentlyContinue'
	$port = New-Object System.IO.Ports.SerialPort 'COM1', 115200
	$port.Open()
	function Say($text) { $port.WriteLine(($text | Out-String -Width 200).TrimEnd()) }

	try {
	    $install = 'C:\corral-printer.ps1'
	    # Snapshot before install starts the task, which may add the printer at once.
	    $before = @(Get-Printer | ForEach-Object Name)
	    $script = Join-Path $PSScriptRoot 'corral-printer.ps1'
	    Copy-Item $script $install -Force
	    & $install -Local
	    $task = Get-ScheduledTask -TaskName corral-printer
	    if (($task.Actions | ForEach-Object Arguments) -notmatch '-Run\s+-Local') {
	        throw 'the task did not keep -Local'
	    }

	    $printer = $null
	    foreach ($try in 1..300) {
	        $printer = Get-Printer | Where-Object {
	            $before -notcontains $_.Name -and $_.DriverName -eq 'Microsoft IPP Class Driver'
	        } | Select-Object -First 1
	        if ($printer) { break }
	        Start-Sleep 2
	    }
	    if (-not $printer) { throw 'the task did not add the default printer' }
	    Say "GUEST-PRINTER $($printer.Name)"

	    'a letter from the guest' | Out-Printer -Name $printer.Name
	    $sent = $false
	    foreach ($try in 1..120) {
	        Start-Sleep 2
	        if (@(Get-PrintJob -PrinterName $printer.Name).Count -eq 0) {
	            $sent = $true
	            break
	        }
	    }
	    if (-not $sent) { throw 'the guest print job did not leave the spooler' }

	    $namedBefore = @(Get-Printer | ForEach-Object Name)
	    $namedFailure = $null
	    try {
	        Add-Printer -Name office -IppURL 'http://10.0.2.100:631/printers/office'
	    } catch {
	        $namedFailure = $_
	        Say "GUEST-NAMED-ADD-ERROR $_"
	    }
	    $named = $null
	    foreach ($try in 1..60) {
	        $named = Get-Printer | Where-Object {
	            $namedBefore -notcontains $_.Name -and $_.DriverName -eq 'Microsoft IPP Class Driver'
	        } | Select-Object -First 1
	        if ($named) { break }
	        Start-Sleep 2
	    }
	    if (-not $named) {
	        if ($namedFailure) { throw $namedFailure }
	        throw 'the manual by-address setup added no named queue'
	    }
	    Say "GUEST-NAMED-PRINTER $($named.Name)"
	    'a letter from the guest by address' | Out-Printer -Name $named.Name
	    $sent = $false
	    foreach ($try in 1..120) {
	        Start-Sleep 2
	        if (@(Get-PrintJob -PrinterName $named.Name).Count -eq 0) {
	            $sent = $true
	            break
	        }
	    }
	    if (-not $sent) { throw 'the by-address print job did not leave the spooler' }
	    Say 'GUEST-PRINTED'

	    $removed = $false
	    foreach ($try in 1..180) {
	        if (-not (Get-Printer -Name $printer.Name -ErrorAction SilentlyContinue)) {
	            $removed = $true
	            break
	        }
	        Start-Sleep 2
	    }
	    if (-not $removed) { throw 'the task did not remove the printer after it went away' }
	    Say 'GUEST-REMOVED'

	} catch {
	    Say "GUEST-ERROR $_"
	    try {
	        foreach ($printer in Get-Printer) {
	            Say "GUEST-STATE printer: $($printer.Name) [$($printer.PortName); $($printer.DriverName); $($printer.PrinterStatus)]"
	        }
	        if (-not (Get-Printer)) { Say 'GUEST-STATE printers: none' }
	    } catch { Say "GUEST-STATE printers failed: $_" }
	    try {
	        Get-Content 'C:\Program Files\Corral\corral-printer.log' -Tail 20 -ErrorAction Stop |
	            ForEach-Object { Say "GUEST-LOG $_" }
	    } catch { Say "GUEST-LOG unavailable: $_" }
	    foreach ($name in @('Microsoft-Windows-PrintService/Operational', 'Microsoft-Windows-PrintService/Admin')) {
	        try {
	            Get-WinEvent -FilterHashtable @{ LogName = $name; StartTime = (Get-Date).AddHours(-1) } -MaxEvents 8 |
	                ForEach-Object { Say "GUEST-EVENT $name $($_.Id): $($_.Message)" }
	        } catch { Say "GUEST-EVENT $name unavailable: $_" }
	    }
	} finally {
	    if (Test-Path $install) {
	        try {
	            & $install -Uninstall
	            if (Get-ScheduledTask -TaskName corral-printer -ErrorAction SilentlyContinue) {
	                throw 'uninstall left the scheduled task'
	            }
	            Say 'GUEST-UNINSTALLED'
	        } catch { Say "GUEST-UNINSTALL-ERROR $_" }
	    }
	    Say 'GUEST-DONE'
	    Start-Sleep 2
	    $port.Close()
	    shutdown.exe /s /t 0 /f
	}
	`

func runPrinterTestCommand(ctx context.Context, t *testing.T, name string, args ...string) error {
	t.Helper()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w\n%s", name, err, out)
	}
	return nil
}

func waitForLocalWindowsPrints(ctx context.Context, outputDir string, queues []string) error {
	var last map[string]string
	for attempt := 0; attempt < 60; attempt++ {
		last = make(map[string]string, len(queues))
		for _, queue := range queues {
			out, err := exec.CommandContext(ctx, "sudo", "lpstat", "-W", "completed", "-o", queue).CombinedOutput()
			if err != nil {
				return fmt.Errorf("list completed jobs for %s: %w\n%s", queue, err, out)
			}
			last[queue] = string(out)
		}
		entries, err := os.ReadDir(outputDir)
		if err != nil {
			return fmt.Errorf("list stand-in printer output: %w", err)
		}
		documents := 0
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				return fmt.Errorf("stat stand-in output %s: %w", entry.Name(), err)
			}
			if info.Mode().IsRegular() && info.Size() > 0 {
				documents++
			}
		}
		if localWindowsPrintsDelivered(queues, last, documents) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for host print delivery: %w", ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("host did not receive completed jobs and pages: queues=%v, jobs=%v", queues, last)
}

func checkWindowsPrinterGuestConsole(t *testing.T, console string) {
	t.Helper()
	for _, marker := range []string{"GUEST-PRINTER ", "GUEST-NAMED-PRINTER ", "GUEST-PRINTED", "GUEST-REMOVED", "GUEST-UNINSTALLED", "GUEST-DONE"} {
		if !strings.Contains(console, marker) {
			t.Errorf("the guest did not report %q", marker)
		}
	}
	if strings.Contains(console, "GUEST-ERROR") || strings.Contains(console, "GUEST-UNINSTALL-ERROR") {
		t.Error("the guest says that something failed")
	}
}

// A local Windows guest installs the real printer task, prints on the default
// CUPS queue and by-address queue, and removes its printer when the host stops
// sharing that queue. The workflow supplies the evaluation ISO, Corral, and CUPS.
func TestLocalWindowsAutoAddsPrinter(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"WINDOWS_ISO", "CORRAL", "OUTPUT"} {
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

	answers, script := filepath.Join(dir, "autounattend.xml"), filepath.Join(dir, "print.ps1")
	if err := os.WriteFile(answers, []byte(windowsAnswerFile), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(windowsLocalPrinterScript), 0o600); err != nil {
		t.Fatal(err)
	}
	printerScript, err := filepath.Abs("../ippshare/windows/corral-printer.ps1")
	if err != nil {
		t.Fatal(err)
	}
	seed, disk := filepath.Join(dir, "seed.iso"), filepath.Join(dir, "disk.qcow2")
	capture := filepath.Join(dir, "net0.pcap")
	if err := runPrinterTestCommand(ctx, t, "genisoimage", "-output", seed, "-joliet", "-rock", answers, script, printerScript); err != nil {
		t.Fatal(err)
	}
	if err := runPrinterTestCommand(ctx, t, "qemu-img", "create", "-f", "qcow2", disk, "40G"); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(ctx, "qemu-system-x86_64",
		"-machine", "q35", "-accel", "kvm", "-cpu", "host", "-m", "4G", "-smp", "4",
		"-display", "none", "-monitor", "none", "-serial", "stdio",
		"-drive", "if=none,id=disk,format=qcow2,file="+disk, "-device", "ide-hd,drive=disk,bus=ide.0,bootindex=0",
		"-drive", "if=none,id=setup,media=cdrom,readonly=on,file="+env["WINDOWS_ISO"], "-device", "ide-cd,drive=setup,bus=ide.1,bootindex=1",
		"-drive", "if=none,id=seed,media=cdrom,readonly=on,file="+seed, "-device", "ide-cd,drive=seed,bus=ide.2",
		"-netdev", "user,id=net0,restrict=on"+printForward(dir), "-device", "e1000,netdev=net0,romfile=",
		"-object", "filter-dump,id=dump0,netdev=net0,file="+capture,
	)
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	lines := make(chan string, 128)
	scanDone := make(chan error, 1)
	var console strings.Builder
	go func() {
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			line := strings.TrimSuffix(scanner.Text(), "\r")
			console.WriteString(line + "\n")
			lines <- line
		}
		scanDone <- scanner.Err()
		close(lines)
	}()
	waited := make(chan error, 1)
	go func() {
		waited <- cmd.Wait()
		_ = writer.Close()
	}()

	cupsStopped := false
	var hostDeliveryErr error
	t.Cleanup(func() {
		if cupsStopped {
			out, err := exec.Command("sudo", "systemctl", "start", "cups.socket", "cups.service").CombinedOutput()
			if err != nil {
				t.Errorf("restart CUPS: %v\n%s", err, out)
			}
		}
	})
	waitDone, linesDone := false, false
	var waitErr error
	for !waitDone || !linesDone {
		select {
		case line, ok := <-lines:
			if !ok {
				linesDone = true
				lines = nil
				continue
			}
			switch line {
			case "GUEST-PRINTED":
				hostDeliveryErr = waitForLocalWindowsPrints(ctx, env["OUTPUT"], []string{"eve", "office"})
				cupsStopped = true
				if err := runPrinterTestCommand(ctx, t, "sudo", "systemctl", "stop", "cups.service", "cups.socket"); err != nil {
					t.Errorf("stop CUPS after checking host delivery: %v", err)
				}
			case "GUEST-REMOVED":
				if err := runPrinterTestCommand(ctx, t, "sudo", "systemctl", "start", "cups.socket", "cups.service"); err != nil {
					t.Errorf("restart CUPS after the task removed its printer: %v", err)
				} else {
					cupsStopped = false
				}
			}
		case waitErr = <-waited:
			waitDone = true
			waited = nil
		case <-ctx.Done():
			t.Fatalf("Windows guest timed out: %v", ctx.Err())
		}
	}
	if err := <-scanDone; err != nil {
		t.Errorf("read Windows guest console: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Errorf("close Windows guest console: %v", err)
	}
	if waitErr != nil {
		t.Errorf("QEMU: %v", waitErr)
	}
	if cupsStopped {
		t.Error("CUPS remained stopped after the guest test")
	}
	if hostDeliveryErr != nil {
		t.Errorf("host did not receive both Windows print jobs before CUPS stopped: %v", hostDeliveryErr)
	}
	if file := os.Getenv("CORRAL_PRINT_CONSOLE"); file != "" {
		if err := os.WriteFile(file, []byte(console.String()), 0o644); err != nil {
			t.Error(err)
		}
	}
	if file := os.Getenv("CORRAL_PRINT_TRAFFIC"); file != "" {
		packets, _ := os.ReadFile(capture)
		if err := os.WriteFile(file, []byte(printTraffic(packets)), 0o644); err != nil {
			t.Error(err)
		}
	}
	checkWindowsPrinterGuestConsole(t, console.String())
	if t.Failed() {
		t.Log(console.String())
		t.Log(stderr.String())
	}
}

func runLocalWindowsPrintsByAddress(t *testing.T, env map[string]string) {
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
		script: strings.NewReplacer("QUEUE", env["QUEUE"],
			"SECOND_NAME", os.Getenv("CORRAL_PRINT_SECOND")).Replace(windowsScript),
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
