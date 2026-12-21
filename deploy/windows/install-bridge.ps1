#Requires -Version 5.1
#Requires -RunAsAdministrator
<#
.SYNOPSIS
  Install bridge serve on a native Windows cloud desktop (no WSL2 / Docker).

.DESCRIPTION
  One-time enrollment code -> token (ACL restricted) -> bridge.exe -> Scheduled
  Task at startup -> serve connects out over WSS and registers itself.

  Enrollment contract (shared with the dash device UI):
    POST <Server>/api/device/enroll  {"code":"brg1_..."}
    -> { ok, name, token, connect_url, register_path, relay_host,
         max_concurrent, ... }
  The code is single-use. If the token file already exists this script reuses
  it and skips redemption, so re-running the installer is idempotent.

  This script is ASCII-only on purpose: Windows PowerShell 5.1 reads BOM-less
  UTF-8 files as ANSI, which would corrupt non-ASCII literals.

.PARAMETER EnrollCode
  One-time code from the dash UI. Optional when bridge.token already exists or
  -Token is supplied. Falls back to $env:BRIDGE_ENROLL_CODE (the dash Windows tab
  command exports it).

.PARAMETER Token
  Existing device token (for recovery when the enrollment code was already
  consumed). Prefer -EnrollCode on first install.

.PARAMETER Version
  Release tag, e.g. windows-v1.2.3, or "latest" (default).

.PARAMETER Sha256
  Expected SHA-256 of the binary. If omitted the .sha256 sidecar next to the
  asset is downloaded; installation fails closed if neither is available.

.PARAMETER Name
  Device name. Normally bound to the enrollment code; pass it explicitly when
  recovering with -Token and install.json is missing. Falls back to
  $env:BRIDGE_ENROLL_NAME (for `irm <script> | iex`, which cannot pass
  parameters).

.PARAMETER Roots
  Comma-separated absolute roots, default "%SystemDrive%\work,%TEMP%".
  ChildHome must live under one of them.

.PARAMETER ChildHome
  Persistent HOME for agents. Default: <first-root>\.home.

.PARAMETER ForceEnroll
  Ignore an existing bridge.token and redeem -EnrollCode again.

.PARAMETER NoStart
  Register the Scheduled Task but do not start it now.
#>
[CmdletBinding()]
param(
    [string]$EnrollCode = "",
    [string]$Token = "",
    [string]$Server = "https://code.stickland.top",
    [string]$Name = "",
    [string]$InstallDir = (Join-Path $env:ProgramData "bridge"),
    [string]$Version = "latest",
    [string]$ReleaseBase = "https://code.stickland.top/dl",
    [string]$Asset = "",
    [string]$Sha256 = "",
    [string]$DownloadUrl = "",
    [string]$Roots = "",
    [string]$ChildHome = "",
    [string]$ConnectUrl = "",
    [string]$TaskName = "bridge-serve",
    [int]$MaxConcurrent = 0,
    [int]$MaxJobs = 0,
    [int]$SessionMemMB = 2048,
    [int]$SessionMemReserveMB = 1024,
    [string]$GitBrokerBase = "",
    [switch]$SkipGitConfig,
    [switch]$ForceEnroll,
    [switch]$NoStart
)

$ErrorActionPreference = "Stop"

# The dash "Windows (PowerShell)" tab emits a one-liner that exports
# BRIDGE_ENROLL_CODE / BRIDGE_ENROLL_SERVER and then runs this script, so honor
# those variables unless the caller passed the corresponding parameter.
if (-not $EnrollCode -and $env:BRIDGE_ENROLL_CODE) { $EnrollCode = [string]$env:BRIDGE_ENROLL_CODE }
if (-not $Name -and $env:BRIDGE_ENROLL_NAME) { $Name = [string]$env:BRIDGE_ENROLL_NAME }
if (-not $PSBoundParameters.ContainsKey("Server") -and $env:BRIDGE_ENROLL_SERVER) { $Server = [string]$env:BRIDGE_ENROLL_SERVER }
# Default asset source is the verified mirror (https://code.stickland.top/dl).
# BRIDGE_RELEASE_BASE / BRIDGE_DOWNLOAD_URL remain for alternate mirrors.
if (-not $PSBoundParameters.ContainsKey("ReleaseBase") -and $env:BRIDGE_RELEASE_BASE) { $ReleaseBase = [string]$env:BRIDGE_RELEASE_BASE }
if (-not $DownloadUrl -and $env:BRIDGE_DOWNLOAD_URL) { $DownloadUrl = [string]$env:BRIDGE_DOWNLOAD_URL }

function Write-Step([string]$Message) { Write-Host "==> $Message" -ForegroundColor Cyan }
function Write-Warn([string]$Message) { Write-Host "WARN: $Message" -ForegroundColor Yellow }

function Test-Admin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    $p = New-Object Security.Principal.WindowsPrincipal($id)
    return $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

if (-not (Test-Admin)) { throw "Run this script in an elevated PowerShell (Run as Administrator)." }
try { [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 } catch { }

$Server = $Server.TrimEnd("/")
$InstallDir = [IO.Path]::GetFullPath($InstallDir)
$exePath = Join-Path $InstallDir "bridge.exe"
$tokenPath = Join-Path $InstallDir "bridge.token"
$configPath = Join-Path $InstallDir "install.json"
$wrapperPath = Join-Path $InstallDir "serve.cmd"
$logPath = Join-Path $InstallDir "serve.log"

# Re-running the installer should keep the device identity/roots from the
# first install unless the operator explicitly overrides them.
$saved = $null
if (Test-Path -LiteralPath $configPath) {
    try { $saved = Get-Content -LiteralPath $configPath -Raw | ConvertFrom-Json } catch { $saved = $null }
}
if ($saved) {
    if (-not $Name -and $saved.name) { $Name = [string]$saved.name }
    if (-not $ConnectUrl -and $saved.connect_url) { $ConnectUrl = [string]$saved.connect_url }
    if (-not $Roots -and $saved.roots) { $Roots = [string]$saved.roots }
    if (-not $ChildHome -and $saved.child_home) { $ChildHome = [string]$saved.child_home }
}

function Invoke-JsonPost([string]$Uri, [string]$Body) {
    try {
        return Invoke-RestMethod -Method Post -Uri $Uri -ContentType "application/json" -Body $Body -UseBasicParsing
    } catch {
        $detail = $_.Exception.Message
        $resp = $_.Exception.Response
        if ($null -ne $resp) {
            try {
                $reader = New-Object IO.StreamReader($resp.GetResponseStream())
                $text = $reader.ReadToEnd()
                if ($text) { $detail = "$detail :: $text" }
                if ($text -match "already_enrolled") {
                    throw "Code already enrolled. The token is returned only once; use -Token, or delete the device in the UI and generate a new code. Detail: $detail"
                }
            } catch {
                if ($_.Exception.Message -like "Code already enrolled*") { throw }
            }
        }
        throw "POST $Uri failed: $detail"
    }
}

function Get-Arch {
    try {
        $a = [Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
    } catch {
        $a = $env:PROCESSOR_ARCHITECTURE
    }
    switch ($a.ToUpperInvariant()) {
        "X64"   { return "amd64" }
        "AMD64" { return "amd64" }
        "ARM64" { return "arm64" }
        default { throw "Unsupported CPU architecture: $a (need x64 or arm64)." }
    }
}

function Resolve-DownloadUrl([string]$arch) {
    if ($DownloadUrl) { return $DownloadUrl }
    $file = $Asset
    if (-not $file) { $file = "bridge-windows-$arch.exe" }
    $base = $ReleaseBase.TrimEnd("/")
    # Legacy release-style layout (.../releases + version tag). The verified
    # mirror at code.stickland.top/dl is flat and always serves the same asset.
    if ($base -match "/releases$") {
        if ($Version -eq "latest") {
            return "$base/latest/download/$file"
        }
        return "$base/download/$Version/$file"
    }
    return "$base/$file"
}

function Get-ExpectedSha([string]$url) {
    if ($Sha256) { return (($Sha256 -split "\s+")[0]).ToLowerInvariant() }
    $sidecar = "$url.sha256"
    try {
        $raw = (Invoke-WebRequest -Uri $sidecar -UseBasicParsing).Content
        $first = (($raw -split "\s+") | Where-Object { $_ } | Select-Object -First 1)
        if ($first -match "^[0-9a-fA-F]{64}$") { return $first.ToLowerInvariant() }
        throw "sidecar does not start with a SHA-256"
    } catch {
        throw "No -Sha256 supplied and checksum sidecar $sidecar is unavailable: $($_.Exception.Message)"
    }
}

function Stop-Existing {
    $task = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    if ($task) {
        Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    }
    # The task may have been started manually with another name; only match our exe path.
    $procs = Get-CimInstance Win32_Process -Filter "Name='bridge.exe'" -ErrorAction SilentlyContinue |
        Where-Object { $_.ExecutablePath -and ($_.ExecutablePath -ieq $exePath) }
    foreach ($p in $procs) {
        Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue
    }
    if ($procs) { Start-Sleep -Seconds 1 }
}

function Protect-Path([string]$Path, [switch]$Directory) {
    $inheritance = if ($Directory) { "(OI)(CI)" } else { "" }
    & icacls.exe $Path /inheritance:r /grant:r "*S-1-5-18:$inheritance(F)" "*S-1-5-32-544:$inheritance(F)" | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "icacls failed for $Path (exit $LASTEXITCODE)" }
}

function Normalize-Dir([string]$Path) {
    $full = [IO.Path]::GetFullPath($Path)
    if ($full.Length -gt 3) { $full = $full.TrimEnd("\") }
    return $full
}

function Save-InstallConfig {
    $meta = [ordered]@{
        name         = $deviceName
        server       = $Server
        connect_url  = $connect
        install_dir  = $InstallDir
        task_name    = $TaskName
        version      = $Version
        roots        = $Roots
        child_home   = $childHome
        installed_at = (Get-Date).ToUniversalTime().ToString("o")
    }
    $meta | ConvertTo-Json | Set-Content -LiteralPath $configPath -Encoding UTF8
    Protect-Path $configPath
}

Write-Step "Installing bridge serve into $InstallDir"
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
Protect-Path $InstallDir -Directory

Stop-Existing

# ---- token / enrollment -------------------------------------------------
$haveTokenFile = Test-Path -LiteralPath $tokenPath
$deviceName = $Name
$connect = $ConnectUrl
$maxConcurrent = $MaxConcurrent

if (-not $Token -and $haveTokenFile -and -not $ForceEnroll) {
    $Token = ([IO.File]::ReadAllText($tokenPath)).Trim()
    Write-Step "Reusing existing token file $tokenPath (no enrollment redemption)"
}

if (-not $Token) {
    if (-not $EnrollCode) {
        throw "No token and no -EnrollCode. Generate a one-time code in the dash device UI (profile=windows), then pass -EnrollCode brg1_..."
    }
    Write-Step "Redeeming one-time enrollment code"
    $body = @{ code = $EnrollCode } | ConvertTo-Json -Compress
    $res = Invoke-JsonPost "$Server/api/device/enroll" $body
    if (-not $res -or -not $res.token) {
        throw "Enrollment response did not contain a token."
    }
    $Token = [string]$res.token
    if ($res.name) { $deviceName = [string]$res.name }
    if (-not $ConnectUrl) {
        if ($res.connect_url) {
            $connect = [string]$res.connect_url
        } else {
            $hostName = if ($res.relay_host) { [string]$res.relay_host } else { ([Uri]$Server).Host }
            $regPath = if ($res.register_path) { [string]$res.register_path } else { "/v1/tunnel/register-windows" }
            if (-not $regPath.StartsWith("/")) { $regPath = "/" + $regPath }
            $connect = "wss://$hostName$regPath"
        }
    }
    if ($maxConcurrent -le 0 -and $res.max_concurrent) { $maxConcurrent = [int]$res.max_concurrent }
    # Persist immediately: the code is now single-use.
    [IO.File]::WriteAllText($tokenPath, $Token, (New-Object System.Text.UTF8Encoding($false)))
    Protect-Path $tokenPath
} else {
    [IO.File]::WriteAllText($tokenPath, $Token, (New-Object System.Text.UTF8Encoding($false)))
    Protect-Path $tokenPath
}

if ($Token.Length -lt 24) { throw "Token is shorter than 24 characters; refusing to install." }
if (-not $deviceName) { $deviceName = ($env:COMPUTERNAME).ToLowerInvariant() }
if ($deviceName -notmatch "^[a-z0-9_-]{1,32}$") {
    throw "Device name '$deviceName' is invalid: lowercase letters, digits, '-' and '_' only, max 32. Pass -Name or use the name bound to the enrollment code."
}
# max-jobs and max-sessions stay explicitly supplied by the caller or unlimited (0).
# Session capacity is derived from -session-mem-mb at runtime when configured.
if ($SessionMemReserveMB -lt 0) { $SessionMemReserveMB = 0 }

if (-not $connect) {
    $hostName = ([Uri]$Server).Host
    $connect = "wss://$hostName/v1/tunnel/register-windows"
}
if (-not $connect.StartsWith("wss://") -and -not $connect.StartsWith("ws://")) {
    throw "-ConnectUrl must be ws:// or wss://, got '$connect'"
}
$connectUri = [Uri]$connect
if (-not $connectUri.AbsolutePath -or $connectUri.AbsolutePath -eq "/") {
    $connect = $connect.TrimEnd("/") + "/v1/tunnel/register-windows"
}

if (-not $Roots) {
    $work = Join-Path $env:SystemDrive "work"
    $Roots = "$work,$env:TEMP"
}
$rootList = New-Object System.Collections.Generic.List[string]
foreach ($r in ($Roots -split ",")) {
    $r = $r.Trim()
    if (-not $r) { continue }
    if (-not [IO.Path]::IsPathRooted($r) -or ($r -notmatch '^[A-Za-z]:[\\/]' -and -not $r.StartsWith('\\'))) {
        throw "-Roots entry '$r' is not an absolute Windows path (use C:\... or \\server\share)."
    }
    $full = Normalize-Dir $r
    if (-not $rootList.Contains($full)) { $rootList.Add($full) }
}
if ($rootList.Count -eq 0) { throw "-Roots must contain at least one absolute path." }
$Roots = $rootList -join ","
foreach ($r in $rootList) { New-Item -ItemType Directory -Force -Path $r | Out-Null }

# Child home must live under one of the allowed roots, otherwise /v1/fs and
# exec to the pi config/session directory are rejected with 403. Keep the same
# layout as Linux: <first-root>\.home.
if (-not $ChildHome) {
    $ChildHome = Join-Path $rootList[0] ".home"
}
$childHome = Normalize-Dir $ChildHome
$childHomeInside = $false
foreach ($r in $rootList) {
    if ($childHome -ieq $r -or $childHome.StartsWith($r + "\", [StringComparison]::OrdinalIgnoreCase)) {
        $childHomeInside = $true
        break
    }
}
if (-not $childHomeInside) {
    throw "-ChildHome '$childHome' must be under one of -Roots ($($rootList -join ', ')); otherwise /v1/fs and exec get 403."
}
New-Item -ItemType Directory -Force -Path $childHome | Out-Null
# Persist identity before downloading: if the download fails, the consumed
# one-time code still leaves enough state for an idempotent retry.
Save-InstallConfig

# ---- binary download / checksum -----------------------------------------
$arch = Get-Arch
$url = Resolve-DownloadUrl $arch
$expected = Get-ExpectedSha $url
$tmp = Join-Path $env:TEMP ("bridge-windows-" + [Guid]::NewGuid().ToString("N") + ".exe")
Write-Step "Downloading $url"
try {
    Invoke-WebRequest -Uri $url -OutFile $tmp -UseBasicParsing
    $actual = (Get-FileHash -Algorithm SHA256 -Path $tmp).Hash.ToLowerInvariant()
    if ($actual -ne $expected) {
        throw "SHA-256 mismatch: expected $expected, got $actual"
    }
    Unblock-File -Path $tmp -ErrorAction SilentlyContinue
    Copy-Item -LiteralPath $tmp -Destination $exePath -Force
} finally {
    Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
}
Protect-Path $exePath
Write-Step "Binary verified: $actual"

# ---- serve wrapper (keeps arguments out of the task XML) ----------------
$pathDirs = New-Object System.Collections.Generic.List[string]
foreach ($bin in @("node.exe", "pi.cmd", "pi.exe", "claude.cmd", "claude.exe", "qoder.cmd", "codex.cmd")) {
    $cmd = Get-Command $bin -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($cmd) {
        $dir = Split-Path -Parent $cmd.Source
        if ($dir -and -not $pathDirs.Contains($dir)) { $pathDirs.Add($dir) }
    }
}
if (-not (Get-Command "node.exe" -ErrorAction SilentlyContinue)) {
    Write-Warn "node.exe is not on the installer PATH. Scheduled Task runs as SYSTEM, so install Node/pi machine-wide (C:\Program Files\nodejs) or edit $wrapperPath to add the directory."
    Write-Warn "  Node LTS: winget install OpenJS.NodeJS.LTS  (or the MSI from nodejs.org)"
}
if (-not (Get-Command "pi.cmd" -ErrorAction SilentlyContinue) -and -not (Get-Command "pi.exe" -ErrorAction SilentlyContinue)) {
    Write-Warn "pi was not found on the installer PATH. A per-user npm install under %APPDATA% is NOT visible to the SYSTEM task; install pi machine-wide or add its directory to $wrapperPath."
    Write-Warn "  pi: npm install -g @earendil-works/pi-coding-agent"
}

$lines = New-Object System.Collections.Generic.List[string]
$lines.Add("@echo off")
$lines.Add("setlocal")
$lines.Add("cd /d `"%~dp0`"")
if ($pathDirs.Count -gt 0) {
    $joined = ($pathDirs -join ";")
    $lines.Add("set `"PATH=$joined;%PATH%`"")
}
$capacityArgs = ""
if ($SessionMemMB -gt 0) {
    $capacityArgs = " -session-mem-mb $SessionMemMB -session-mem-reserve-mb $SessionMemReserveMB"
}
$serve = '"{0}" serve -name "{1}" -connect "{2}" -token-file "{3}" -roots "{4}" -child-home "{5}" -max-jobs {6} -max-sessions {7}{8} -session-idle 45m -reconnect-delay 1s -watchdog-timeout 3m -orphan-scan-interval 0 >> "{9}" 2>&1' -f `
    $exePath, $deviceName, $connect, $tokenPath, $Roots, $childHome, $MaxJobs, $maxConcurrent, $capacityArgs, $logPath
$lines.Add($serve)
$lines.Add("exit /b %ERRORLEVEL%")
[IO.File]::WriteAllLines($wrapperPath, $lines, (New-Object System.Text.UTF8Encoding($false)))
Protect-Path $wrapperPath

# ---- git credential plane (optional) -----------------------------------
# The broker rewrites github.com to <Server>/v1/cred/.../github; scoping the
# helper to the broker host leaves any existing corporate helper untouched.
# BRIDGE_CRED_TOKEN is injected into agent sessions at spawn time, so the
# helper has no token of its own on disk.
if (-not $SkipGitConfig) {
    $git = Get-Command "git.exe" -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $git) {
        Write-Warn "git.exe not found; skipping insteadOf/credential helper. Install Git for Windows, then re-run with -SkipGitConfig:`$false."
    } else {
        if (-not $GitBrokerBase) {
            $GitBrokerBase = $Server.TrimEnd("/") + "/v1/cred/v1/git/git/github/"
        }
        $brokerBase = $GitBrokerBase.TrimEnd("/") + "/"
        foreach ($src in @("https://github.com/", "git@github.com:")) {
            & $git.Source config --system --replace-all "url.$brokerBase.insteadOf" $src
            if ($LASTEXITCODE -ne 0) { Write-Warn "git config insteadOf failed for $src (exit $LASTEXITCODE)" }
        }
        $helper = '!"' + ($exePath -replace '\\', '/') + '" cred git-helper'
        $credHost = ([Uri]$Server).GetLeftPart([UriPartial]::Authority)
        $credKey = "credential.$credHost.helper"
        $existing = @(& $git.Source config --system --get-all $credKey 2>$null)
        if (-not ($existing -contains $helper)) {
            & $git.Source config --system --add $credKey $helper
            if ($LASTEXITCODE -ne 0) { Write-Warn "git config credential helper failed (exit $LASTEXITCODE)" }
        }
        Write-Step "Git insteadOf -> $brokerBase (helper scoped to $credHost)"
    }
}

# ---- autostart: Scheduled Task (see docs/windows-serve.md) --------------
# Rationale: bridge serve is a console program; a real SCM service needs a
# service wrapper and StopServiceCtrlDispatcher plumbing. A Task Scheduler
# startup task gives boot start, SYSTEM account, restart-on-failure and log
# capture without adding a second binary. The task runs serve.cmd so the token
# never appears in the task XML/command line.
Write-Step "Registering Scheduled Task $TaskName (AtStartup, SYSTEM)"
$taskArgs = '/d /s /c ""' + $wrapperPath + '""'
$action = New-ScheduledTaskAction -Execute (Join-Path $env:SystemRoot "System32\cmd.exe") -Argument $taskArgs -WorkingDirectory $InstallDir
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId "SYSTEM" -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
    -MultipleInstances IgnoreNew
Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Principal $principal -Settings $settings `
    -Description "bridge serve execution endpoint ($deviceName) - outbound WSS only" -Force | Out-Null

Save-InstallConfig

if ($NoStart) {
    Write-Step "Registered (not started because -NoStart). Start with: Start-ScheduledTask -TaskName $TaskName"
} else {
    Start-ScheduledTask -TaskName $TaskName
    Start-Sleep -Seconds 3
    $info = Get-ScheduledTaskInfo -TaskName $TaskName
    Write-Step "Task state: $($info.LastTaskResult)"
    $proc = Get-CimInstance Win32_Process -Filter "Name='bridge.exe'" -ErrorAction SilentlyContinue |
        Where-Object { $_.ExecutablePath -and ($_.ExecutablePath -ieq $exePath) }
    if ($proc) {
        Write-Host "bridge.exe running, pid=$($proc.ProcessId)" -ForegroundColor Green
    } else {
        Write-Warn "bridge.exe is not running yet. Inspect $logPath and Get-ScheduledTaskInfo -TaskName $TaskName."
    }
    if (Test-Path -LiteralPath $logPath) {
        Write-Host "---- last log lines ----"
        Get-Content -LiteralPath $logPath -Tail 20
    }
}

Write-Host ""
Write-Host "Installed device '$deviceName'." -ForegroundColor Green
Write-Host "  config : $configPath"
Write-Host "  token  : $tokenPath (SYSTEM + Administrators only)"
Write-Host "  log    : $logPath"
Write-Host "  task   : $TaskName"
Write-Host "Next: confirm the device card turns online in the dash UI, then run a harmless command from the UI."
