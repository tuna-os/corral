# The Windows guest of TestWindowsGuestPrintsOnTheSharedPrinter. The test puts it
# on the CD as guest.ps1. It says on COM1 what it finds, one line each:
#
#   CORRAL-WIN PASS|FAIL <check>: <detail>
#   CORRAL-WIN EVENT <event>  of the print service or device setup, on failure
#   CORRAL-WIN AT close       the computer's side now closes the share
#   CORRAL-WIN DONE
#
# Stage 1 installs what the port needs and restarts. Stage 2 prints.
param([int]$Stage = 1)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$url = 'http://localhost:9843/ipp/print'

$port = New-Object System.IO.Ports.SerialPort 'COM1', 115200
$port.Open()
function Say([string]$text) { $port.WriteLine("CORRAL-WIN $text") }
# One line, cut, for an annotation.
function Line([string]$text) {
    $text = $text -replace '\s+', ' '
    Say $text.Substring(0, [Math]::Min(300, $text.Length))
}
function Check([string]$name, [bool]$ok, [string]$detail) {
    $word = if ($ok) { 'PASS' } else { 'FAIL' }
    Line "$word ${name}: $detail"
}

function Until([int]$seconds, [scriptblock]$done) {
    $end = (Get-Date).AddSeconds($seconds)
    do {
        if (& $done) { return $true }
        Start-Sleep -Seconds 2
    } while ((Get-Date) -lt $end)
    return $false
}

function Run([string]$program, [string[]]$with, [int[]]$good) {
    $p = Start-Process $program -ArgumentList $with -PassThru -WindowStyle Hidden
    if (-not $p.WaitForExit(600000)) { $p.Kill(); throw "$program does not end" }
    if ($good -notcontains $p.ExitCode) { throw "$program $with ended with $($p.ExitCode)" }
}

# The smallest Get-Printer-Attributes of RFC 8010. It says what the answer was,
# and whether that is a success.
function Ask-Printer {
    $ascii = [Text.Encoding]::ASCII
    [byte[]]$body = 2, 0, 0, 0x0b, 0, 0, 0, 1, 1
    foreach ($a in @(
        @(0x47, 'attributes-charset', 'utf-8'),
        @(0x48, 'attributes-natural-language', 'en'),
        @(0x45, 'printer-uri', 'ipp://localhost:9843/ipp/print'))) {
        $body += [byte[]]@($a[0], 0, $a[1].Length) + $ascii.GetBytes($a[1])
        $body += [byte[]]@(0, $a[2].Length) + $ascii.GetBytes($a[2])
    }
    $body += [byte]3
    try {
        $r = Invoke-WebRequest -Uri $url -Method Post -ContentType 'application/ipp' -Body $body `
            -UseBasicParsing -TimeoutSec 10 -DisableKeepAlive
        $answer = $r.RawContentStream.ToArray()
        @{ Ok = ($answer[2] -eq 0); Text = ('IPP status 0x{0:x2}{1:x2}, {2} bytes' -f $answer[2], $answer[3], $answer.Length) }
    } catch {
        @{ Ok = $false; Text = "$($_.Exception.Message)" }
    }
}

function Say-Events($since) {
    foreach ($name in @(
        'Microsoft-Windows-PrintService/Operational',
        'Microsoft-Windows-PrintService/Admin',
        'Microsoft-Windows-DeviceSetupManager/Admin')) {
        $short = $name -replace '^Microsoft-Windows-', ''
        # Event 603, a connection that cannot be reopened, would push out all others.
        try {
            Get-WinEvent -FilterHashtable @{LogName = $name; StartTime = $since} -ErrorAction Stop |
                Where-Object Id -ne 603 | Sort-Object TimeCreated | Select-Object -First 8 |
                ForEach-Object { Line ('EVENT {0} {1:HH:mm:ss} {2}: {3}' -f $short, $_.TimeCreated, $_.Id, $_.Message) }
        } catch { Line "EVENT $short failed: $_" }
    }
}

$start = Get-Date
try {
    if ($Stage -eq 1) {
        Say 'stage 1: the driver and spice-webdavd'
        New-Item -ItemType Directory -Force C:\corral | Out-Null
        Copy-Item "$PSScriptRoot\guest.ps1", "$PSScriptRoot\webdavd.msi" C:\corral
        $inf = Get-PSDrive -PSProvider FileSystem |
            ForEach-Object { "$($_.Root)vioserial\2k22\amd64\vioser.inf" } |
            Where-Object { Test-Path $_ } | Select-Object -First 1
        if (-not $inf) { throw 'no drive has the vioserial driver' }
        Run pnputil.exe @('/add-driver', $inf, '/install') @(0, 259, 3010)
        Run msiexec.exe @('/i', 'C:\corral\webdavd.msi', '/qn', '/norestart') @(0, 3010)
        Set-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce' corral `
            'powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\corral\guest.ps1 -Stage 2'
        Say 'stage 1: restarting'
        $port.Close()
        Restart-Computer -Force
        exit
    }

    Say 'stage 2: printing'
    # The log of each step of the print service is off unless asked for.
    try {
        Run wevtutil.exe @('sl', 'Microsoft-Windows-PrintService/Operational', '/e:true') @(0)
    } catch { Line "EVENT enabling PrintService/Operational failed: $_" }
    Start-Service Spooler
    Start-Service spice-webdavd
    Check 'services' $true ((Get-Service Spooler, spice-webdavd | ForEach-Object { "$($_.Name)=$($_.Status)" }) -join ' ')

    $answers = Until 180 { $script:answer = Ask-Printer; $script:answer.Ok }
    Check 'printer-answers' $answers $answer.Text
    if (-not $answers) { throw 'the printer does not answer' }

    $before = @(Get-Printer | ForEach-Object Name)
    $start = Get-Date
    $failure = ''
    try { Add-Printer -IppURL $url } catch { $failure = "$_"; Line "Add-Printer failed: $_" }
    # An error of Add-Printer does not count if the printer comes all the same.
    $added = Until 60 {
        $script:printer = Get-Printer | Where-Object { $before -notcontains $_.Name } | Select-Object -First 1
        [bool]$script:printer
    }
    if (-not $added) { throw "Add-Printer added no printer. $failure" }
    Check 'add' $true "$($printer.Name) [$($printer.PortName); $($printer.DriverName)]"

    'a letter from the guest' | Out-Printer -Name $printer.Name
    Check 'print' $true 'Windows took the page'
    $sent = Until 300 { @(Get-PrintJob -PrinterName $printer.Name).Count -eq 0 }
    $left = @(Get-PrintJob -PrinterName $printer.Name | ForEach-Object { "job $($_.Id): $($_.JobStatus)" }) -join '; '
    Check 'sent' $sent "jobs left: $left"
    if (-not $sent) { Say-Events $start }
    # The last request of the job may still be on its way.
    Start-Sleep -Seconds 30

    # The computer closes the share. The guest then drops the printer.
    Say 'AT close'
    $gone = Until 180 { -not (Ask-Printer).Ok }
    Check 'gone' $gone (Ask-Printer).Text
    Remove-Printer -Name $printer.Name
    $removed = Until 60 { @(Get-Printer | Where-Object Name -eq $printer.Name).Count -eq 0 }
    Check 'removed' $removed $printer.Name
} catch {
    if (-not $port.IsOpen) { $port.Open() }
    Check 'script' $false "stage ${Stage}: $_ at $($_.InvocationInfo.PositionMessage)"
    Get-Service Spooler, spice-webdavd -ErrorAction SilentlyContinue |
        ForEach-Object { Say "service $($_.Name) $($_.Status)" }
    Get-PnpDevice -ErrorAction SilentlyContinue | Where-Object { $_.FriendlyName -match 'VirtIO' } |
        ForEach-Object { Say "device $($_.FriendlyName) $($_.Status)" }
    if ($Stage -eq 2) { Say-Events $start }
}
Say 'DONE'
$port.Close()
Stop-Computer -Force
