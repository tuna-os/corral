# The Windows guest of TestWindowsGuestPrintsOnTheSharedPrinter. The test puts it
# on the CD as guest.ps1, with corral-printer.ps1, which adds and removes the
# printer. It says on COM1 what it finds, one line each:
#
#   CORRAL-WIN PASS|FAIL <check>: <detail>
#   CORRAL-WIN step <call>: <what became of it>
#   CORRAL-WIN EVENT <event>  of the print service or device setup, on failure
#   CORRAL-WIN AT close       the computer's side now closes the share
#   CORRAL-WIN DONE
#
# Stage 1 installs what the port needs and restarts. Stage 2 installs the script
# and prints.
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

# Runs code in another PowerShell, which is killed at the limit: a call that
# waits for the print spooler may never return, and stopping a job of Start-Job
# would wait for it too. It gives what the code gives, or throws.
function Bounded([int]$seconds, [string]$what, [string]$code, [object[]]$with = @()) {
    $in = Join-Path $PSScriptRoot 'step-in.xml'
    $out = Join-Path $PSScriptRoot 'step-out.xml'
    Remove-Item $in, $out -ErrorAction SilentlyContinue
    Export-Clixml -InputObject $with -Path $in
    $child = @"
`$ErrorActionPreference = 'Stop'
`$ProgressPreference = 'SilentlyContinue'
try {
    # The file gives the arguments back as one list. Its items are the arguments.
    `$with = @(Import-Clixml '$in' | ForEach-Object { `$_ })
    `$result = @{ Out = @(& { $code } @with); Failed = '' }
} catch { `$result = @{ Out = @(); Failed = "`$_" } }
Export-Clixml -InputObject `$result -Path '$out'
"@
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($child))
    $p = Start-Process (Get-Process -Id $PID).Path -PassThru -NoNewWindow -ArgumentList '-NoProfile', '-NonInteractive', '-EncodedCommand', $encoded
    if (-not $p.WaitForExit($seconds * 1000)) {
        $p.Kill()
        throw "${what}: no answer in $seconds seconds"
    }
    if (-not (Test-Path $out)) { throw "${what}: ended with no result" }
    $result = Import-Clixml $out
    if ($result.Failed) { throw "${what}: $($result.Failed)" }
    $result.Out
}

# A bounded call that is said before and after, so that the console shows which
# one did not return.
function Step([int]$seconds, [string]$what, [string]$code, [object[]]$with = @()) {
    Line "step ${what}: started"
    try {
        Bounded $seconds $what $code $with
    } catch {
        Line "step $_"
        throw
    }
    Line "step ${what}: returned"
}

# Runs the block until it gives true, or for so long. A failure of the block, as
# a query with no answer, is said once and kept in $why.
function Until([int]$seconds, [scriptblock]$done) {
    $script:why = ''
    $end = (Get-Date).AddSeconds($seconds)
    do {
        try {
            if (& $done) { return $true }
        } catch {
            if ($script:why -ne "$_") { Line "step $_" }
            $script:why = "$_"
        }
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

# The events since the last time, so that none is said twice.
function Say-Events {
    $since = $script:since
    $script:since = Get-Date
    foreach ($name in @(
        'Microsoft-Windows-PrintService/Operational',
        'Microsoft-Windows-PrintService/Admin',
        'Microsoft-Windows-DeviceSetupManager/Admin')) {
        $short = $name -replace '^Microsoft-Windows-', ''
        # Event 603, a connection that cannot be reopened, would push out all others.
        try {
            Bounded 60 'events' 'param($name, $short, $since)
                Get-WinEvent -FilterHashtable @{LogName = $name; StartTime = $since} |
                    Where-Object Id -ne 603 | Sort-Object TimeCreated | Select-Object -First 8 |
                    ForEach-Object { "EVENT {0} {1:HH:mm:ss} {2}: {3}" -f $short, $_.TimeCreated, $_.Id, $_.Message }
            ' @($name, $short, $since) | ForEach-Object { Line $_ }
        } catch { Line "EVENT $short failed: $_" }
    }
}

# What corral-printer.ps1 says that it did. Not as EVENT lines, which the
# workflow cuts off behind the events of Windows.
function Say-Log {
    Get-Content "$env:ProgramFiles\Corral\corral-printer.log" -Tail 8 -ErrorAction SilentlyContinue |
        ForEach-Object { Line "corral-printer: $_" }
}

# The printers that were not there before the script.
function New-Printers {
    Bounded 60 'list' 'Get-Printer | Select-Object Name, PortName, DriverName' |
        Where-Object { $before -notcontains $_.Name }
}

# Waits for the script to add one printer, from its task, and to record it as
# its own. This user sees it. Windows names it, so the name is not fixed.
function Wait-Added {
    Until 300 {
        $script:new = @(New-Printers)
        $record = Get-ItemProperty 'HKLM:\SOFTWARE\Corral\Printer' -ErrorAction SilentlyContinue
        $new.Count -eq 1 -and $record.Name -eq $new[0].Name -and $record.Port -eq $new[0].PortName
    }
}

# What Wait-Added saw last.
function Show-New { ($new | ForEach-Object { "$($_.Name) [$($_.PortName); $($_.DriverName)]" }) -join ', ' }

# Runs corral-printer.ps1 as a person does.
function Setup([string]$what, [string]$option = '') {
    Step 300 $what 'param($option)
        $ErrorActionPreference = "Continue"
        $more = @(if ($option) { $option })
        $said = powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File C:\corral\corral-printer.ps1 @more 2>&1 | Out-String
        if ($LASTEXITCODE) { throw "ended with ${LASTEXITCODE}: $said" }
        $said' @($option) | ForEach-Object { Line "step ${what}: $_" }
}

$script:since = Get-Date
try {
    if ($Stage -eq 1) {
        Say 'stage 1: the driver and spice-webdavd'
        New-Item -ItemType Directory -Force C:\corral | Out-Null
        Copy-Item "$PSScriptRoot\guest.ps1", "$PSScriptRoot\webdavd.msi", "$PSScriptRoot\corral-printer.ps1" C:\corral
        $inf = Get-PSDrive -PSProvider FileSystem |
            ForEach-Object { "$($_.Root)vioserial\2k22\amd64\vioser.inf" } |
            Where-Object { Test-Path $_ } | Select-Object -First 1
        if (-not $inf) { throw 'no drive has the vioserial driver' }
        Run pnputil.exe @('/add-driver', $inf, '/install') @(0, 259, 3010)
        Run msiexec.exe @('/i', 'C:\corral\webdavd.msi', '/qn', '/norestart') @(0, 3010)
        Set-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce' corral `
            'powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File C:\corral\guest.ps1 -Stage 2'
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
    Step 180 'Start-Service' 'Start-Service Spooler, spice-webdavd'
    Check 'services' $true ((Get-Service Spooler, spice-webdavd | ForEach-Object { "$($_.Name)=$($_.Status)" }) -join ' ')

    $answers = Until 180 { $script:answer = Ask-Printer; $script:answer.Ok }
    Check 'printer-answers' $answers $answer.Text
    if (-not $answers) { throw 'the printer does not answer' }

    $before = @(Step 60 'list' 'Get-Printer | ForEach-Object Name')
    $script:since = Get-Date
    Setup 'install'
    $added = Wait-Added
    $runsAs = (Get-ScheduledTask -TaskName corral-printer).Principal.UserId
    Check 'add' ($added -and $runsAs -eq 'SYSTEM') "$(Show-New) by a task of $runsAs $why"
    if (-not $added) {
        Say-Log
        throw 'the script did not add a printer that it knows as its own'
    }
    $name = $new[0].Name

    $took = $false
    try {
        Step 180 'print' 'param($name) "a letter from the guest" | Out-Printer -Name $name' @($name)
        $took = $true
        Check 'print' $true 'Windows took the page'
    } catch {
        Check 'print' $false "$_"
        Say-Events
    }
    if ($took) {
        $script:left = @()
        $sent = Until 300 {
            $script:left = @(Bounded 60 'jobs' 'param($name)
                Get-PrintJob -PrinterName $name | ForEach-Object { "job $($_.Id): $($_.JobStatus)" }' @($name))
            $script:left.Count -eq 0
        }
        Check 'sent' $sent "jobs left: $($left -join '; ') $why"
        if (-not $sent) { Say-Events }
        # The last request of the job may still be on its way.
        Start-Sleep -Seconds 30
    }

    # -Uninstall while the printer is shared, so that it is what removes it.
    Say-Log
    Setup 'uninstall' '-Uninstall'
    $unused = Until 120 { @(New-Printers).Count -eq 0 }
    $task = Get-ScheduledTask -TaskName corral-printer -ErrorAction SilentlyContinue
    $files = Test-Path "$env:ProgramFiles\Corral"
    Check 'uninstall' ($unused -and -not $task -and -not $files) "printer gone: $unused, task: $([bool]$task), files: $files $why"

    Setup 'install-again' ''
    $added = Wait-Added
    Check 'add-again' $added "$(Show-New) $why"
    if (-not $added) {
        Say-Log
        throw 'the script did not add the printer again'
    }

    # The computer closes the share. The guest then drops the printer.
    Say 'AT close'
    $gone = Until 180 { $script:answer = Ask-Printer; -not $script:answer.Ok }
    Check 'gone' $gone $answer.Text
    if (-not $gone) { Say-Events }
    $removed = Until 300 { @(New-Printers).Count -eq 0 }
    Check 'removed' $removed "$($new[0].Name) $why"
    if (-not $removed) {
        Say-Events
        Say-Log
    }
} catch {
    if (-not $port.IsOpen) { $port.Open() }
    Check 'script' $false "stage ${Stage}: $_ at $($_.InvocationInfo.PositionMessage)"
    Get-Service Spooler, spice-webdavd -ErrorAction SilentlyContinue |
        ForEach-Object { Say "service $($_.Name) $($_.Status)" }
    try {
        Bounded 60 'devices' 'Get-PnpDevice | Where-Object { $_.FriendlyName -match "VirtIO" } |
            ForEach-Object { "device $($_.FriendlyName) $($_.Status)" }' | ForEach-Object { Line $_ }
    } catch { Line "step $_" }
    if ($Stage -eq 2) {
        Say-Events
        Say-Log
    }
}
Say 'DONE'
$port.Close()
Stop-Computer -Force
