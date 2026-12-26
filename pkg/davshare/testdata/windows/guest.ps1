# The Windows guest of TestWindowsGuestOpensTheFolder. It says on COM1 what it
# finds, one line each:
#
#   CORRAL-WIN PASS|FAIL <check>: <detail>
#   CORRAL-WIN AT <point>     the computer's side now changes the share
#   CORRAL-WIN DONE
#
# Stage 1 installs what the folder needs and restarts. Stage 2 opens it.
param([int]$Stage = 1)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$url = 'http://localhost:9843'

$port = New-Object System.IO.Ports.SerialPort 'COM1', 115200
$port.Open()
function Say([string]$text) { $port.WriteLine("CORRAL-WIN $text") }
function Check([string]$name, [bool]$ok, [string]$detail) {
    $word = if ($ok) { 'PASS' } else { 'FAIL' }
    Say "$word ${name}: $($detail -replace '\s+', ' ')"
}

# Runs a script block in another process, so that a folder that does not answer
# cannot hold up this one. It gives the block's result, or throws.
function Bounded([int]$seconds, [scriptblock]$block, [object[]]$with) {
    $job = Start-Job -ScriptBlock $block -ArgumentList $with
    try {
        if (-not (Wait-Job $job -Timeout $seconds)) { throw "no answer in $seconds seconds" }
        Receive-Job $job -ErrorAction Stop
    } finally {
        Remove-Job $job -Force
    }
}

# A request that no cache of the WebDAV client answers.
function Request([string]$method, [string]$path, [string]$body) {
    $request = @{ Uri = "$url/$path"; Method = $method; UseBasicParsing = $true; TimeoutSec = 10; DisableKeepAlive = $true }
    if ($body) { $request.Body = $body }
    try {
        $answer = Invoke-WebRequest @request
        $text = $answer.Content
        if ($text -is [byte[]]) { $text = [Text.Encoding]::UTF8.GetString($text) }
        @{ Status = [int]$answer.StatusCode; Text = $text.Trim() }
    } catch {
        $status = 0
        if ($_.Exception.Response) { $status = [int]$_.Exception.Response.StatusCode }
        @{ Status = $status; Text = "$($_.Exception.Message)" }
    }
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

try {
    if ($Stage -eq 1) {
        Say 'stage 1: the driver, spice-webdavd and the WebDAV client'
        New-Item -ItemType Directory -Force C:\corral | Out-Null
        Copy-Item "$PSScriptRoot\guest.ps1", "$PSScriptRoot\webdavd.msi" C:\corral
        $inf = Get-PSDrive -PSProvider FileSystem |
            ForEach-Object { "$($_.Root)vioserial\2k22\amd64\vioser.inf" } |
            Where-Object { Test-Path $_ } | Select-Object -First 1
        if (-not $inf) { throw 'no drive has the vioserial driver' }
        Run pnputil.exe @('/add-driver', $inf, '/install') @(0, 259, 3010)
        Run msiexec.exe @('/i', 'C:\corral\webdavd.msi', '/qn', '/norestart') @(0, 3010)
        $feature = Install-WindowsFeature WebDAV-Redirector
        if (-not $feature.Success) { throw 'WebDAV-Redirector is not installed' }
        Set-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce' corral `
            'powershell.exe -NoProfile -ExecutionPolicy Bypass -File C:\corral\guest.ps1 -Stage 2'
        Say 'stage 1: restarting'
        $port.Close()
        Restart-Computer -Force
        exit
    }

    Say 'stage 2: opening the folder'
    Start-Service WebClient
    Start-Service spice-webdavd
    Check 'services' $true ((Get-Service WebClient, spice-webdavd | ForEach-Object { "$($_.Name)=$($_.Status)" }) -join ' ')

    if (-not (Until 180 { (Request GET 'note.txt').Text -eq 'report one' })) {
        throw "the folder does not answer: $((Request GET 'note.txt').Text)"
    }
    $drive = $null
    $mapped = Until 120 {
        try {
            $use = Bounded 60 {
                $text = net.exe use '*' 'http://localhost:9843/' 2>&1 | Out-String
                @{ Code = $LASTEXITCODE; Text = $text }
            }
        } catch {
            $script:why = "$_"
            return $false
        }
        # The case matters: the address has "p:" and "t:" in it.
        if ($use.Code -eq 0 -and $use.Text -cmatch '\b([A-Z]:)') { $script:drive = $Matches[1]; return $true }
        $script:why = "exit $($use.Code): $($use.Text)"
        return $false
    }
    if (-not $mapped) { throw "net use: $why" }
    Check 'net-use' $true "the folder is $drive"

    $note = "$(Bounded 60 { param($d) Get-Content -Raw "$d\note.txt" } @($drive))".Trim()
    Check 'read' ($note -eq 'report one') "note.txt says '$note'"

    $sum = "$(Bounded 180 { param($d)
        Copy-Item "$d\big.bin" C:\corral\big.bin
        (Get-FileHash C:\corral\big.bin -Algorithm SHA256).Hash } @($drive))".ToLower()
    $want = (Request GET 'big.sha256').Text
    Check 'read-big' ($sum -eq $want) "big.bin has $sum, want $want"

    $refused = $false
    $why = 'the write was accepted'
    try {
        Bounded 60 { param($d) Set-Content -Path "$d\guest.txt" -Value 'from the guest' -ErrorAction Stop } @($drive)
    } catch {
        $why = "$_"
        # No answer is not a refusal.
        $refused = $why -notlike '*no answer in*'
    }
    Check 'read-only-drive' $refused $why
    $put = Request PUT 'guest-http.txt' 'from the guest'
    Check 'read-only-put' ($put.Status -eq 403) "PUT is $($put.Status)"

    # The computer closes the share and opens it again, with writing allowed.
    Say 'AT write'
    $again = Until 180 { (Request GET 'note2.txt').Text -eq 'report two' }
    Check 'shared-again' $again (Request GET 'note2.txt').Text
    try {
        # The client may remember for a minute that a file was not there.
        $seen = Until 150 { try { "$(Bounded 30 { param($d) Get-Content -Raw "$d\note2.txt" -ErrorAction Stop } @($drive))".Trim() -eq 'report two' } catch { $false } }
        Check 'read-again' $seen 'note2.txt on the drive'
        Bounded 60 { param($d) Set-Content -Path "$d\written.txt" -Value 'from the guest' -ErrorAction Stop } @($drive)
        Check 'write-drive' $true 'written.txt'
    } catch {
        Check 'write-drive' $false "$_"
    }

    # The computer closes the share. unread.bin was never opened, so no cache
    # has what is in it.
    Say 'AT close'
    $gone = Until 180 { (Request GET 'note2.txt').Status -ne 200 }
    Check 'gone-http' $gone (Request GET 'note2.txt').Text
    $opened = $true
    $why = 'unread.bin still opens'
    try {
        Bounded 90 { param($d) Get-Content -Raw "$d\unread.bin" -ErrorAction Stop } @($drive) | Out-Null
    } catch {
        $opened = $false
        $why = "$_"
    }
    Check 'gone-drive' (-not $opened) $why
} catch {
    if (-not $port.IsOpen) { $port.Open() }
    Check 'script' $false "stage ${Stage}: $_ at $($_.InvocationInfo.PositionMessage)"
    Get-Service WebClient, spice-webdavd -ErrorAction SilentlyContinue |
        ForEach-Object { Say "service $($_.Name) $($_.Status)" }
    Get-PnpDevice -ErrorAction SilentlyContinue | Where-Object { $_.FriendlyName -match 'VirtIO' } |
        ForEach-Object { Say "device $($_.FriendlyName) $($_.Status)" }
}
Say 'DONE'
$port.Close()
Stop-Computer -Force
