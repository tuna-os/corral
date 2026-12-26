# Runs the functions of corral-printer.ps1 with a spooler and a record that are
# in memory. See TestWindowsPrinterScriptKeepsToItsOwnPrinter.
#
# The spooler does what Windows Server 2022 did in CI: an added printer has the
# name of the shared queue, eve, whatever name Add-Printer was given.
param([string]$Script)

$ErrorActionPreference = 'Stop'
. $Script -Load

$ipp = 'Microsoft IPP Class Driver'
function Printer([string]$name, [string]$port, [string]$driver = $ipp) {
    @{ Name = $name; PortName = $port; DriverName = $driver }
}
function Reset {
    $script:printers = @()
    $script:record = $null
    $script:jobs = 0
    $script:fails = ''
    $script:late = $false
    $script:calls = @()
    $script:state = New-State
}
function Read-Record { $script:record }
function Write-Record([string]$name, [string]$port, [string]$identity, [string[]]$before) {
    $script:record = @{ Name = $name; Port = $port; Identity = $identity; Before = $before }
}
function Clear-Record { $script:record = $null }
function Log([string]$text) {}
function Start-Sleep {}
function Bounded([int]$seconds, [string]$what, [string]$code, [object[]]$with = @()) {
    if ($what -eq $script:fails) { throw "${what}: no answer" }
    switch ($what) {
        'list' { $script:printers }
        'jobs' { if ($script:jobs -and $with[0] -eq 'eve') { 1..$script:jobs } }
        'add' {
            $script:calls += 'add'
            if ($script:late) { throw 'add: no answer' }
            Arrive
        }
        'remove' {
            $script:calls += "remove $($with[0])"
            $script:printers = @($script:printers | Where-Object { $_.Name -ne $with[0] })
        }
        default { throw "unknown call $what" }
    }
}
# The added printer comes.
function Arrive { $script:printers += Printer 'eve' 'WSD-1' }
function Names { ($script:printers | ForEach-Object { $_.Name }) -join ' ' }
function Expect([string]$case, [string]$calls, [string]$names) {
    $got = $script:calls -join ', '
    if ($got -ne $calls) { throw "${case}: calls '$got', want '$calls'" }
    if ((Names) -ne $names) { throw "${case}: printers '$(Names)', want '$names'" }
    $script:calls = @()
}
# Checks of the printer, one each $seconds after the one before.
function Checks([int]$count, $identity, [int]$seconds = 5) {
    for ($i = 0; $i -lt $count; $i++) {
        $script:now += $seconds
        Update-Printer $script:state $identity $script:now
    }
}
$script:now = 1000

Reset
Checks 20 'one'
Expect 'a printer answers' 'add' 'eve'
if ($record.Name -ne 'eve' -or $record.Port -ne 'WSD-1') { throw "the record has '$($record.Name)' on '$($record.Port)'" }
Checks 2 $null
Expect 'two failed checks' '' 'eve'
Checks 1 $null
Expect 'three failed checks' 'remove eve' ''
if ($record) { throw 'a record stays after the removal' }

Reset
Checks 1 'one'
$calls = @()
Remove-Shared
Expect 'uninstall' 'remove eve' ''

# A printer of somebody else that has the name of the shared queue.
Reset
$printers = @(Printer 'eve' 'WSD-theirs')
function Arrive { $script:printers += Printer 'eve (Copy 1)' 'WSD-1' }
Checks 1 'one'
Checks 3 $null
Expect 'somebody else has eve' 'add, remove eve (Copy 1)' 'eve'
Remove-Shared
Expect 'uninstall beside their eve' '' 'eve'
function Arrive { $script:printers += Printer 'eve' 'WSD-1' }

Reset
$printers = @(Printer 'corral' 'theirs')
Checks 3 'one'
Checks 3 $null
Remove-Shared
Expect 'a printer corral of somebody else' '' 'corral'

# The add times out, and the printer comes long after.
Reset
$late = $true
Checks 1 'one'
Expect 'an add that fails' 'add' ''
Arrive
Checks 1 'one' 120
Expect 'a late printer' '' 'eve'
Checks 3 $null
Expect 'a late printer, share gone' 'remove eve' ''
# The share ends before the next try.
Reset
$late = $true
Checks 1 'one'
Arrive
Checks 3 $null 30
Expect 'a late printer at the end of the share' 'add, remove eve' ''
Reset
$late = $true
Checks 1 'one'
Arrive
Remove-Shared
Expect 'a late printer at uninstall' 'add, remove eve' ''
# It does not come at all, and is tried again.
Reset
$late = $true
Checks 1 'one'
Checks 1 'one' 120
Expect 'no printer comes' 'add, add' ''
Checks 3 $null 30
Expect 'no printer, share gone' '' ''
if ($record) { throw 'a record of nothing stays' }

# A restart of the guest keeps the record.
Reset
$printers = @(Printer 'eve' 'WSD-1')
$record = @{ Name = 'eve'; Port = 'WSD-1'; Identity = 'one' }
Checks 1 'one'
Expect 'the same printer after a restart' '' 'eve'
Checks 1 'two'
Expect 'another printer' 'remove eve, add' 'eve'
$jobs = 1
Checks 1 'three'
Expect 'another printer while a job is left' '' 'eve'

# The script ended after the add, before it knew which printer came.
Reset
$printers = @((Printer 'office' 'WSD-old'), (Printer 'eve' 'WSD-1'))
$record = @{ Name = ''; Port = ''; Identity = 'one'; Before = @('office') }
Checks 3 $null
Expect 'a printer from an add that did not end' 'remove eve' 'office'
Reset
$printers = @(Printer 'text' 'LPT1:' 'Generic / Text Only')
$record = @{ Name = ''; Port = ''; Identity = 'one'; Before = @() }
Checks 3 $null
Expect 'another driver after an add that did not end' '' 'text'
Reset
$printers = @((Printer 'a' 'WSD-a'), (Printer 'b' 'WSD-b'))
$record = @{ Name = ''; Port = ''; Identity = 'one'; Before = @() }
Checks 3 'one'
Checks 3 $null
Expect 'two new printers, so none is known to be ours' '' 'a b'
# The record was not written to the end, so nothing was added.
Reset
$printers = @(Printer 'office' 'WSD-old')
$record = @{ Identity = 'one' }
Checks 3 $null
Expect 'half a record' '' 'office'

Reset
Checks 1 'one'
$calls = @()
$jobs = 1
Checks 5 $null
Expect 'a job is left' '' 'eve'
Checks 1 $null 3600
Expect 'a job is left for an hour' 'remove eve' ''

Reset
Checks 1 'one'
$calls = @()
$fails = 'jobs'
Checks 5 $null
Expect 'the spooler does not say which jobs are left' '' 'eve'

Reset
$fails = 'list'
Checks 1 'one'
Expect 'the spooler does not say which printers there are' '' ''
$fails = ''
Checks 1 'one' 120
Expect 'the spooler answers again' 'add' 'eve'
