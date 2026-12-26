# Runs the functions of corral-printer.ps1 with a spooler and a record that are
# in memory. See TestWindowsPrinterScriptKeepsToItsOwnPrinter.
param([string]$Script)

$ErrorActionPreference = 'Stop'
. $Script -Load

$ipp = 'Microsoft IPP Class Driver'
function Reset {
    $script:printer = $null
    $script:record = $null
    $script:jobs = 0
    $script:fails = ''
    $script:calls = @()
    $script:state = New-State
}
function Read-Record { $script:record }
function Write-Record([string]$port, [string]$identity) { $script:record = @{ Port = $port; Identity = $identity } }
function Clear-Record { $script:record = $null }
function Log([string]$text) {}
function Bounded([int]$seconds, [string]$what, [string]$code, [object[]]$with = @()) {
    if ($what -eq $script:fails) { throw "${what}: no answer" }
    switch ($what) {
        'find' { $script:printer }
        'jobs' { if ($script:jobs) { 1..$script:jobs } }
        'add' { $script:calls += 'add'; $script:printer = @{ Name = 'corral'; PortName = 'ours'; DriverName = $ipp } }
        'remove' { $script:calls += 'remove'; $script:printer = $null }
        default { throw "unknown call $what" }
    }
}
function Expect([string]$case, [string]$calls) {
    $got = $script:calls -join ' '
    if ($got -ne $calls) { throw "${case}: calls '$got', want '$calls'" }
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
Checks 3 'one'
Expect 'a printer answers' 'add'
if ($record.Port -ne 'ours') { throw "the record has port '$($record.Port)'" }
Checks 2 $null
Expect 'two failed checks' ''
Checks 1 $null
Expect 'three failed checks' 'remove'
if ($record) { throw 'a record stays after the removal' }

Reset
$printer = @{ Name = 'corral'; PortName = 'theirs'; DriverName = $ipp }
Checks 3 'one'
Checks 3 $null
Expect 'a printer of somebody else' ''

# A restart of the guest keeps the record.
Reset
$printer = @{ Name = 'corral'; PortName = 'ours'; DriverName = $ipp }
$record = @{ Port = 'ours'; Identity = 'one' }
Checks 1 'one'
Expect 'the same printer after a restart' ''
Checks 1 'two'
Expect 'another printer' 'remove add'
$jobs = 1
Checks 1 'three'
Expect 'another printer while a job is left' ''

# The script ended while it added.
Reset
$printer = @{ Name = 'corral'; PortName = 'ours'; DriverName = $ipp }
$record = @{ Port = ''; Identity = 'one' }
Checks 3 $null
Expect 'a printer from an add that did not end' 'remove'
Reset
$printer = @{ Name = 'corral'; PortName = 'LPT1:'; DriverName = 'Generic / Text Only' }
$record = @{ Port = ''; Identity = 'one' }
Checks 3 $null
Expect 'another driver after an add that did not end' ''

Reset
Checks 1 'one'
$calls = @()
$jobs = 1
Checks 5 $null
Expect 'a job is left' ''
Checks 1 $null 3600
Expect 'a job is left for an hour' 'remove'

Reset
Checks 1 'one'
$calls = @()
$fails = 'jobs'
Checks 5 $null
Expect 'the spooler does not say which jobs are left' ''

Reset
$fails = 'find'
Checks 1 'one'
Expect 'the spooler does not say which printers there are' ''
$fails = ''
Checks 1 'one' 120
Expect 'the spooler answers again' 'add'
