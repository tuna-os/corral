# Adds the printer that the person's computer shares to Windows, and removes it
# when it is gone: what pkg/bootc/printer.py does in a Linux desktop. The guest
# needs spice-webdavd. Run it once, as administrator:
#
#   powershell -ExecutionPolicy Bypass -File corral-printer.ps1
#
# It copies itself to Program Files\Corral and starts a task that runs as SYSTEM,
# now and at each start of Windows. -Uninstall removes the task, the printer that
# it added and the copy.
#
# The printer is at port 9843 of the guest. A shared folder can be there instead,
# so only an IPP answer counts. It adds the printer as corral, but Windows gives
# it the name of the shared printer instead (Windows Server 2022 did). So it
# knows its printer as the one that the add created, and records that name and
# port in the registry. It changes and removes only that printer. It does not
# make it the default.
# -Run is what the task runs. -Load only defines the functions, for tests.
param([switch]$Uninstall, [switch]$Run, [switch]$Load)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$queue = 'corral'
$task = 'corral-printer'
$url = 'http://localhost:9843/ipp/print'
$misses = 3     # Failed checks in a row before the printer is gone.
$interval = 5   # Seconds between checks.
$later = 60     # Seconds before a failed add or removal is tried again.
$hold = 3600    # Seconds for which a job keeps a printer that does not answer.
$key = 'HKLM:\SOFTWARE\Corral\Printer'
# Only administrators can write here, which matters for what SYSTEM runs.
$folder = "$env:ProgramFiles\Corral"
$installed = "$folder\corral-printer.ps1"

# The task has no console, so this is where it says what it did.
function Log([string]$text) {
    if ($text -eq $script:logged) { return }
    $script:logged = $text
    $file = "$folder\corral-printer.log"
    if ((Test-Path $file) -and (Get-Item $file).Length -gt 1MB) { Remove-Item $file }
    Add-Content $file "$(Get-Date -Format s) $text"
}

# Runs code in another PowerShell, which is killed at the limit: a call that
# waits for the print spooler may never return. It gives what the code gives,
# or throws.
function Bounded([int]$seconds, [string]$what, [string]$code, [object[]]$with = @()) {
    # Not beside this script, which a person may run from a CD.
    $in = Join-Path $folder "step-in-$PID.xml"
    $out = Join-Path $folder "step-out-$PID.xml"
    Remove-Item $in, $out -ErrorAction SilentlyContinue
    Export-Clixml -InputObject $with -Path $in
    $child = @"
`$ErrorActionPreference = 'Stop'
`$ProgressPreference = 'SilentlyContinue'
try {
    `$with = @(Import-Clixml '$in' | ForEach-Object { `$_ })
    `$result = @{ Out = @(& { $code } @with); Failed = '' }
} catch { `$result = @{ Out = @(); Failed = "`$_" } }
Export-Clixml -InputObject `$result -Path '$out'
"@
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($child))
    $p = Start-Process (Get-Process -Id $PID).Path -PassThru -NoNewWindow -ArgumentList '-NoProfile', '-NonInteractive', '-EncodedCommand', $encoded
    try {
        if (-not $p.WaitForExit($seconds * 1000)) {
            $p.Kill()
            throw "${what}: no answer in $seconds seconds"
        }
        if (-not (Test-Path $out)) { throw "${what}: ended with no result" }
        $result = Import-Clixml $out
        if ($result.Failed) { throw "${what}: $($result.Failed)" }
        $result.Out
    } finally {
        Remove-Item $in, $out -ErrorAction SilentlyContinue
    }
}

# The values of printer-uuid and printer-make-and-model in an IPP answer, which
# tell one printer from another.
function Get-Identity([byte[]]$answer) {
    $ascii = [Text.Encoding]::ASCII
    $found = @()
    $name = ''
    $at = 8
    while ($at -lt $answer.Length -and $answer[$at] -ne 3) {
        if ($answer[$at] -lt 0x10) { $at++; continue }  # the start of a group
        $length = 256 * $answer[$at + 1] + $answer[$at + 2]
        if ($length) { $name = $ascii.GetString($answer, $at + 3, $length) }  # none: one more value
        $at += 3 + $length
        $length = 256 * $answer[$at] + $answer[$at + 1]
        if ($name -eq 'printer-uuid' -or $name -eq 'printer-make-and-model') {
            $found += "$name=$([Text.Encoding]::UTF8.GetString($answer, $at + 2, $length))"
        }
        $at += 2 + $length
    }
    ($found | Sort-Object) -join ';'
}

# The identity of the printer that answers Get-Printer-Attributes with success,
# or $null if no printer does.
function Ask-Printer {
    $ascii = [Text.Encoding]::ASCII
    [byte[]]$body = 2, 0, 0, 0x0b, 0, 0, 0, 1, 1
    foreach ($a in @(
        @(0x47, 'attributes-charset', 'utf-8'),
        @(0x48, 'attributes-natural-language', 'en'),
        @(0x45, 'printer-uri', 'ipp://localhost:9843/ipp/print'),
        @(0x44, 'requested-attributes', 'printer-uuid'),
        @(0x44, '', 'printer-make-and-model'))) {
        $body += [byte[]]@($a[0], 0, $a[1].Length) + $ascii.GetBytes($a[1])
        $body += [byte[]]@(0, $a[2].Length) + $ascii.GetBytes($a[2])
    }
    $body += [byte]3
    try {
        $r = Invoke-WebRequest -Uri $url -Method Post -ContentType 'application/ipp' -Body $body `
            -UseBasicParsing -TimeoutSec 10 -DisableKeepAlive
        $answer = $r.RawContentStream.ToArray()
        # An IPP answer to request 1, with a status of success.
        if ($r.StatusCode -ne 200 -or "$($r.Headers['Content-Type'])" -ne 'application/ipp' -or
            $answer.Length -lt 8 -or $answer[2] -ne 0 -or $answer[7] -ne 1) { return $null }
        Get-Identity $answer
    } catch {
        $null
    }
}

# What this added: the name and port of the printer, and the identity of the
# printer that answered. Until it knows which printer the add created, the name
# and port are empty, and Before has the names of the printers from before it.
function Read-Record { Get-ItemProperty $key -ErrorAction SilentlyContinue }
function Write-Record([string]$name, [string]$port, [string]$identity, [string[]]$before) {
    New-Item $key -Force | Out-Null
    # The port is last: with it, the record is complete.
    Set-ItemProperty $key Before $before -Type MultiString
    Set-ItemProperty $key Identity $identity
    Set-ItemProperty $key Name $name
    Set-ItemProperty $key Port $port
}
function Clear-Record { Remove-Item $key -ErrorAction SilentlyContinue }

function Get-Printers {
    Bounded 60 'list' 'Get-Printer | Select-Object Name, PortName, DriverName'
}

# Whose the printers are: 'ours' if ours is among them, 'other' if it is not and
# one that it may not touch is in its way, else 'none'. An add can end after this
# script gave up on it, or the script can end first, so a record with no port is
# completed here. It throws if Windows does not say.
function Get-Owner {
    $printers = @(Get-Printers)
    $record = Read-Record
    if ($record -and $record.Port) {
        foreach ($p in $printers) {
            if ($p.Name -eq $record.Name -and $p.PortName -eq $record.Port) { return 'ours' }
        }
    } elseif ($record -and $null -ne $record.Before) {
        $new = @($printers | Where-Object {
                $_.DriverName -eq 'Microsoft IPP Class Driver' -and @($record.Before) -notcontains $_.Name })
        # With more than one, which is ours is not known, so none is claimed, and
        # no further one is added.
        if ($new.Count -gt 1) { return 'other' }
        if ($new.Count -eq 1) {
            Write-Record $new[0].Name $new[0].PortName $record.Identity @($record.Before)
            Log "added the printer $($new[0].Name) on $($new[0].PortName)"
            return 'ours'
        }
    }
    if ($printers | Where-Object Name -eq $queue) { return 'other' }
    return 'none'
}

# Whether our printer has a job that is not done, or may have one. Removing the
# printer cancels its jobs.
function Test-Printing {
    try {
        $jobs = @(Bounded 60 'jobs' 'param($name) Get-PrintJob -PrinterName $name |
            Where-Object { "$($_.JobStatus)" -notmatch "Printed|Completed" } | ForEach-Object Id' @((Read-Record).Name))
        return $jobs.Count -gt 0
    } catch {
        Log "$_"
        return $true
    }
}

# Removes the printer if it is ours, and forgets the add.
function Remove-Shared {
    if ((Get-Owner) -eq 'ours') {
        $name = (Read-Record).Name
        Bounded 120 'remove' 'param($name) Remove-Printer -Name $name' @($name)
        Log "removed the printer $name"
    }
    Clear-Record
}

# Adds the printer, or makes it again for another one. Reports whether ours is there.
function Add-Shared([string]$identity) {
    $whose = Get-Owner
    if ($whose -eq 'other') {
        Log "a printer $queue of somebody else, or more than one new printer, stays"
        return $false
    }
    if ($whose -eq 'ours') {
        if ((Read-Record).Identity -ceq $identity) { return $true }
        if (Test-Printing) { return $false }
        Remove-Shared
    }
    # An earlier add may still bring its printer, so its list stays.
    $record = Read-Record
    if ($record -and -not $record.Port -and $null -ne $record.Before) {
        $before = @($record.Before)
    } else {
        $before = @(Get-Printers | ForEach-Object { $_.Name })
    }
    Write-Record '' '' $identity $before
    try {
        Bounded 180 'add' 'param($name, $url) Add-Printer -Name $name -IppURL $url' @($queue, $url)
    } catch {
        Log "$_"  # An error does not count if the printer comes all the same.
    }
    for ($i = 0; $i -lt 12; $i++) {
        if ((Get-Owner) -eq 'ours') { return $true }
        Start-Sleep -Seconds $interval
    }
    # The record stays: the printer may come later.
    return $false
}

# Left: a printer of ours may be there. Made: the identity of the printer for
# which it was added or found in this run.
function New-State { @{ Misses = 0; Seen = $null; Later = 0; Left = $true; Made = $null } }

# One step after a check, which gave $there at the second $now.
function Update-Printer($state, $there, [double]$now) {
    if ($null -eq $state.Seen) { $state.Seen = $now }
    if ($null -eq $there) { $state.Misses++ } else { $state.Misses = 0; $state.Seen = $now }
    if ($now -lt $state.Later) { return }
    try {
        if ($null -ne $there) {
            if ($state.Made -cne $there) {
                # A printer can be there, or come later, even if the add fails.
                $state.Left = $true
                if (Add-Shared $there) {
                    $state.Made = $there
                } else {
                    $state.Later = $now + $later
                }
            }
        } elseif ($state.Misses -ge $misses -and $state.Left) {
            # A check can also fail while a job prints. So a job keeps the
            # printer, but not for ever: the computer may have gone.
            if ($now - $state.Seen -lt $hold -and (Get-Owner) -eq 'ours' -and (Test-Printing)) { return }
            Remove-Shared
            $state.Left = $false
            $state.Made = $null
        }
    } catch {
        Log "$_"
        $state.Later = $now + $later
    }
}

if ($Load) { return }

if ($Run) {
    $state = New-State
    $clock = [Diagnostics.Stopwatch]::StartNew()
    while ($true) {
        Update-Printer $state (Ask-Printer) $clock.Elapsed.TotalSeconds
        Start-Sleep -Seconds $interval
    }
}

$admin = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
if (-not $admin.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'run this as administrator'
}

if (Get-ScheduledTask -TaskName $task -ErrorAction SilentlyContinue) {
    Stop-ScheduledTask -TaskName $task
}

if ($Uninstall) {
    Unregister-ScheduledTask -TaskName $task -Confirm:$false -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Force $folder | Out-Null
    # A failure ends here, and keeps the record, so that this can be run again.
    Remove-Shared
    Remove-Item $folder -Recurse -Force
    Write-Output "Removed $task."
    return
}

New-Item -ItemType Directory -Force $folder | Out-Null
if ($PSCommandPath -ne $installed) { Copy-Item $PSCommandPath $installed -Force }
Bounded 120 'services' 'Set-Service spice-webdavd -StartupType Automatic
    Start-Service Spooler, spice-webdavd'
$action = New-ScheduledTaskAction -Execute 'powershell.exe' `
    -Argument "-NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$installed`" -Run"
# With no limit of time: the default ends a task after three days.
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries `
    -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName $task -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) `
    -User 'SYSTEM' -RunLevel Highest -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $task
Write-Output "Installed $task. A printer comes while the computer shares one, under the name of the shared printer."
