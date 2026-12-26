# Adds the printer that the person's computer shares to Windows, and removes it
# when it is gone: what pkg/bootc/printer.py does in a Linux desktop. Use
# spice-webdavd, or -Local for a local QEMU VM. Run once, as administrator:
#
#   powershell -ExecutionPolicy Bypass -File corral-printer.ps1 [-Local]
#
# It copies itself to Program Files\Corral and starts a task that runs as SYSTEM,
# now and at each start of Windows. -Uninstall removes the task, the printer that
# it added and the copy.
#
# The printer is at port 9843 of a guest with spice-webdavd, or 631 of a local
# QEMU guest. A shared folder can be there instead, so only an IPP answer counts.
# It adds the printer as corral, but Windows gives it the name of the shared
# printer instead. It records the port, which stays when a person renames it,
# and changes and removes only that printer. It does not make it the default.
# -Run is what the task runs. -Load only defines the functions, for tests.
param([switch]$Uninstall, [switch]$Run, [switch]$Load, [switch]$Local)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$queue = 'corral'
$task = 'corral-printer'
$address = if ($Local) { '10.0.2.100:631' } else { 'localhost:9843' }
$url = "http://$address/ipp/print"
$printerURI = "ipp://$address/ipp/print"
$misses = 3     # Failed checks in a row before the printer is gone.
$interval = 5   # Seconds between checks.
$later = 60     # Seconds before a failed add or removal is tried again.
$hold = 3600    # Seconds for which a job keeps a printer that is gone or replaced.
$names = @()    # What the printer that last answered calls itself.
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

# The attributes of an IPP answer, each value as name=value.
function Get-Values([byte[]]$answer) {
    $ascii = [Text.Encoding]::ASCII
    $name = ''
    $at = 8
    while ($at -lt $answer.Length -and $answer[$at] -ne 3) {
        if ($answer[$at] -lt 0x10) { $at++; continue }  # the start of a group
        $length = 256 * $answer[$at + 1] + $answer[$at + 2]
        if ($length) { $name = $ascii.GetString($answer, $at + 3, $length) }  # none: one more value
        $at += 3 + $length
        $length = 256 * $answer[$at] + $answer[$at + 1]
        "$name=$([Text.Encoding]::UTF8.GetString($answer, $at + 2, $length))"
        $at += 2 + $length
    }
}

# The identity of the printer that answers Get-Printer-Attributes with success,
# which tells one printer from another, or $null if no printer does. It keeps the
# names of that printer, by one of which Windows names the printer that it adds.
function Ask-Printer {
    $ascii = [Text.Encoding]::ASCII
    [byte[]]$body = 2, 0, 0, 0x0b, 0, 0, 0, 1, 1
    foreach ($a in @(
        @(0x47, 'attributes-charset', 'utf-8'),
        @(0x48, 'attributes-natural-language', 'en'),
        @(0x45, 'printer-uri', $printerURI),
        @(0x44, 'requested-attributes', 'printer-uuid'),
        @(0x44, '', 'printer-make-and-model'),
        @(0x44, '', 'printer-name'),
        @(0x44, '', 'printer-info'))) {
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
        $values = @(Get-Values $answer)
        $script:names = @($values -match '^printer-(name|info|make-and-model)=.' -replace '^[^=]*=')
        (@($values -match '^printer-(uuid|make-and-model)=') | Sort-Object) -join ';'
    } catch {
        $null
    }
}

# What this added: the name and port of the printer, and the identity of the
# printer that answered. Until it knows which printer the add created, the name
# and port are empty, Before has the names and ports of the printers from before
# it, and Shared has the names of the printers that it was added for.
function Read-Record { Get-ItemProperty $key -ErrorAction SilentlyContinue }
function Write-Record([string]$name, [string]$port, [string]$identity, [string[]]$before, [string[]]$shared) {
    New-Item $key -Force | Out-Null
    # The port is last: with it, the record is complete.
    Set-ItemProperty $key Before $before -Type MultiString
    Set-ItemProperty $key Shared $shared -Type MultiString
    Set-ItemProperty $key Identity $identity
    Set-ItemProperty $key Name $name
    Set-ItemProperty $key Port $port
}
function Clear-Record { Remove-Item $key -ErrorAction SilentlyContinue }

function Get-Printers {
    Bounded 60 'list' 'Get-Printer | Select-Object Name, PortName, DriverName'
}

# The IPP printers whose name and port no printer had before the add.
function Get-New([object[]]$printers, [string[]]$before) {
    $printers | Where-Object {
        $_.DriverName -eq 'Microsoft IPP Class Driver' -and
        $before -notcontains $_.Name -and $before -notcontains $_.PortName }
}

# Whose the printers are: 'ours' if ours is among them, 'other' if it is not and
# one that it may not touch is in its way, else 'none'. An add can end after this
# script gave up on it, or the script can end first, so a record with no port is
# completed here. A person can add a printer of their own meanwhile, so a new one
# is ours only with a name of the shared printer. It throws if Windows does not
# say.
function Get-Owner {
    $printers = @(Get-Printers)
    $record = Read-Record
    if ($record -and $record.Port) {
        # The port tells ours, also with another name.
        $found = @($printers | Where-Object PortName -eq $record.Port)
        $named = @($found | Where-Object Name -eq $record.Name)
        if ($named) { return 'ours' }
        if ($found.Count -eq 1) {
            Write-Record $found[0].Name $record.Port $record.Identity @($record.Before) @($record.Shared)
            Log "the printer $($record.Name) is now $($found[0].Name)"
            return 'ours'
        }
        if ($found.Count -gt 1) { return 'other' }
    } elseif ($record -and $null -ne $record.Before) {
        $shared = @($record.Shared) + $queue
        # Windows adds (Copy 1) and so on to a name that is taken.
        $new = @(Get-New $printers @($record.Before) |
            Where-Object { $shared -contains ($_.Name -replace ' \(Copy \d+\)$') })
        # With more than one, which is ours is not known, so none is claimed, and
        # no further one is added.
        if ($new.Count -gt 1) { return 'other' }
        if ($new.Count -eq 1) {
            Write-Record $new[0].Name $new[0].PortName $record.Identity @($record.Before) @($record.Shared)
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

# Adds the printer, or at the second $now makes it again for another one.
# Reports whether there is no more to do for this printer.
function Add-Shared($state, [string]$identity, [double]$now) {
    $whose = Get-Owner
    if ($whose -eq 'other') {
        Log "a printer $queue of somebody else, or more than one that may be ours, stays"
        return $false
    }
    if ($whose -eq 'ours') {
        if ((Read-Record).Identity -ceq $identity) { $state.Since = $null; return $true }
        # A job keeps the old printer, but not for ever: it may never end.
        if ($null -eq $state.Since) { $state.Since = $now }
        if ($now - $state.Since -lt $hold -and (Test-Printing)) { return $false }
        Remove-Shared
        $state.Made = $null
    }
    $state.Since = $null  # No other printer waits for ours to go.
    # An earlier add may still bring its printer, so its list stays.
    $record = Read-Record
    if ($record -and -not $record.Port -and $null -ne $record.Before) {
        $before = @($record.Before)
        $shared = @(@($record.Shared) + $names | Select-Object -Unique)
    } else {
        $before = @(Get-Printers | ForEach-Object { $_.Name; $_.PortName })
        $shared = $names
    }
    Write-Record '' '' $identity $before $shared
    $added = $false
    try {
        Bounded 180 'add' 'param($name, $url) Add-Printer -Name $name -IppURL $url' @($queue, $url)
        $added = $true
    } catch {
        Log "$_"  # An error does not count if the printer comes all the same.
    }
    for ($i = 0; $i -lt 12; $i++) {
        if ((Get-Owner) -eq 'ours') { return $true }
        Start-Sleep -Seconds $interval
    }
    # The record stays: the printer may come later.
    $unknown = @(Get-New @(Get-Printers) $before)
    if (-not $added -or -not $unknown) { return $false }
    # Another add could bring one more such printer each time.
    Log "$($unknown[0].Name) is new, but has no name of the shared printer: it stays"
    return $true
}

# Left: a printer of ours may be there. Made: the identity of the printer for
# which it was added or found in this run. Since: when another printer was first
# there in place of ours, while a job keeps ours.
function New-State { @{ Misses = 0; Seen = $null; Later = 0; Left = $true; Made = $null; Since = $null } }

# One step after a check, which gave $there at the second $now.
function Update-Printer($state, $there, [double]$now) {
    if ($null -eq $state.Seen) { $state.Seen = $now }
    if ($null -eq $there) { $state.Misses++ } else { $state.Misses = 0; $state.Seen = $now }
    if ($null -ne $there -and $state.Made -ceq $there) { $state.Since = $null }
    if ($now -lt $state.Later) { return }
    try {
        if ($null -ne $there) {
            if ($state.Made -cne $there) {
                # A printer can be there, or come later, even if the add fails.
                $state.Left = $true
                if (Add-Shared $state $there $now) {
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
            $state.Since = $null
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
$services = if ($Local) {
    'Start-Service Spooler'
} else {
    'Set-Service spice-webdavd -StartupType Automatic
    Start-Service Spooler, spice-webdavd'
}
Bounded 120 'services' $services
$mode = if ($Local) { ' -Local' } else { '' }
$action = New-ScheduledTaskAction -Execute 'powershell.exe' `
    -Argument "-NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$installed`" -Run$mode"
# With no limit of time: the default ends a task after three days.
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries `
    -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName $task -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) `
    -User 'SYSTEM' -RunLevel Highest -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $task
Write-Output "Installed $task. A printer comes while the computer shares one, under the name of the shared printer."
