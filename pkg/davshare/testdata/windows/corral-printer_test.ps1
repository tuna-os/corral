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
    $script:asked = 'eve'
    $script:fails = ''
    $script:late = $false
    $script:calls = @()
    $script:state = New-State
    # What the shared printer calls itself.
    $script:names = @('eve')
}
function Read-Record { $script:record }
function Write-Record([string]$name, [string]$port, [string]$identity, [string[]]$before, [string[]]$shared) {
    $script:record = @{ Name = $name; Port = $port; Identity = $identity; Before = $before; Shared = $shared }
}
function Clear-Record { $script:record = $null }
function Log([string]$text) {}
function Start-Sleep {}
function Bounded([int]$seconds, [string]$what, [string]$code, [object[]]$with = @()) {
    if ($what -eq $script:fails) { throw "${what}: no answer" }
    switch ($what) {
        'list' { $script:printers }
        'jobs' { if ($script:jobs -and $with[0] -eq $script:asked) { 1..$script:jobs } }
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
# If the replacement add fails, returning to the first share must try its add.
Reset
Checks 1 'one'
$late = $true
Checks 1 'two' 120
$late = $false
Checks 1 'one' 120
Expect 'the first printer returns after a failed replacement add' 'add, remove eve, add, add' 'eve'
$jobs = 1
Checks 1 'three'
Expect 'another printer while a job is left' '' 'eve'
# A job does not keep the old printer for ever.
Checks 29 'three' 120
Expect 'another printer while a job is left, within the hour' '' 'eve'
Checks 2 'three' 120
Expect 'another printer while a job is left for an hour' 'remove eve, add' 'eve'
# The hour is counted again after the old printer came back.
Checks 1 'four'
Checks 1 'three' 3000
Checks 1 'four' 3000
Expect 'the old printer came back in between' '' 'eve'
# The hour is not counted from before a removal.
Reset
Checks 1 'one'
$jobs = 1
Checks 1 'two'
$jobs = 0
Checks 3 $null 30
Checks 1 'three' 3600
$jobs = 1
Checks 1 'four'
Expect 'a job is left, after a removal' 'add, remove eve, add' 'eve'
# Nor does a spooler that does not say which jobs are left.
$jobs = 0
$fails = 'jobs'
Checks 1 'five' 120
Checks 31 'five' 120
Expect 'another printer and no word about jobs' 'remove eve, add' 'eve'

# The script ended after the add, before it knew which printer came.
Reset
$printers = @((Printer 'office' 'WSD-old'), (Printer 'eve' 'WSD-1'))
$record = @{ Name = ''; Port = ''; Identity = 'one'; Before = @('office'); Shared = @('eve') }
Checks 3 $null
Expect 'a printer from an add that did not end' 'remove eve' 'office'
Reset
$printers = @(Printer 'text' 'LPT1:' 'Generic / Text Only')
$record = @{ Name = ''; Port = ''; Identity = 'one'; Before = @(); Shared = @('eve', 'a', 'b') }
Checks 3 $null
Expect 'another driver after an add that did not end' '' 'text'
Reset
$printers = @((Printer 'a' 'WSD-a'), (Printer 'b' 'WSD-b'))
$record = @{ Name = ''; Port = ''; Identity = 'one'; Before = @(); Shared = @('eve', 'a', 'b') }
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

# A person adds a printer of their own after an add that brought none. It is new
# and has the same driver, but not a name of the shared printer.
foreach ($end in 'share', 'uninstall') {
    Reset
    $late = $true
    Checks 1 'one'
    $printers = @(Printer 'my office' 'WSD-mine')
    Checks 1 'one' 120
    if ($end -eq 'share') { Checks 3 $null 30 } else { Remove-Shared }
    Expect "a person's printer after a failed add, then $end" 'add, add' 'my office'
}
# A printer from before the add that a person renames to that name is not new.
Reset
$printers = @(Printer 'text' 'WSD-old')
$late = $true
Checks 1 'one'
$printers = @(Printer 'eve' 'WSD-old')
Checks 3 $null 30
Expect 'a printer from before, renamed' 'add' 'eve'

# Windows gives the printer a name that the shared one does not report: it is
# not claimed, and no further one is added.
Reset
function Arrive { $script:printers += Printer 'unheard of' 'WSD-1' }
Checks 20 'one' 120
Checks 3 $null
Expect 'an added printer with an unknown name' 'add' 'unheard of'
function Arrive { $script:printers += Printer 'eve' 'WSD-1' }

# A person renames the printer. Its port still tells it.
foreach ($end in 'share', 'uninstall', 'restart') {
    Reset
    Checks 1 'one'
    $printers = @(Printer 'renamed' 'WSD-1')
    if ($end -eq 'restart') { $state = New-State; Checks 1 'one' }
    $jobs = 1
    $script:asked = 'renamed'
    if ($end -ne 'uninstall') {
        Checks 5 $null
        Expect "a renamed printer with a job, then $end" 'add' 'renamed'
        $jobs = 0
        Checks 1 $null
    } else {
        Remove-Shared
    }
    $want = if ($end -eq 'uninstall') { 'add, remove renamed' } else { 'remove renamed' }
    Expect "a renamed printer, then $end" $want ''
}

# Ask-Printer takes the identity and the names from the answer.
function Invoke-WebRequest {
    param(
        [string]$Uri, [string]$Method, [string]$ContentType, [byte[]]$Body,
        [switch]$UseBasicParsing, [int]$TimeoutSec, [switch]$DisableKeepAlive
    )
    $script:lastUri = $Uri
    $script:lastBody = $Body
    $ascii = [Text.Encoding]::ASCII
    [byte[]]$answer = 2, 0, 0, 0, 0, 0, 0, 1, 4
    foreach ($a in @(
        @('printer-info', 'Office printer'),
        @('printer-make-and-model', 'Maker 9'),
        @('printer-name', 'eve'),
        @('printer-uuid', 'urn:uuid:1'))) {
        $answer += [byte[]]@(0x42, 0, $a[0].Length) + $ascii.GetBytes($a[0])
        $answer += [byte[]]@(0, $a[1].Length) + $ascii.GetBytes($a[1])
    }
    $answer += [byte]3
    @{ StatusCode = 200; Headers = @{ 'Content-Type' = 'application/ipp' }
        RawContentStream = [IO.MemoryStream]::new($answer) }
}
$names = @()
$identity = Ask-Printer
if ($identity -ne 'printer-make-and-model=Maker 9;printer-uuid=urn:uuid:1') { throw "identity '$identity'" }
if (($names -join ', ') -ne 'Office printer, Maker 9, eve') { throw "names '$($names -join ', ')'" }
$request = [Text.Encoding]::ASCII.GetString($lastBody)
if ($url -ne 'http://localhost:9843/ipp/print' -or
    $lastUri -ne 'http://localhost:9843/ipp/print' -or
    -not $request.Contains('ipp://localhost:9843/ipp/print')) {
    throw 'the default printer URL or printer-uri changed'
}

. $Script -Load -Local
$null = Ask-Printer
$request = [Text.Encoding]::ASCII.GetString($lastBody)
if ($url -ne 'http://10.0.2.100:631/ipp/print' -or
    $lastUri -ne 'http://10.0.2.100:631/ipp/print' -or
    -not $request.Contains('ipp://10.0.2.100:631/ipp/print')) {
    throw 'the local printer URL or printer-uri is wrong'
}
