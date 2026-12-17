#Requires -Version 5.1
<#
.SYNOPSIS
  Read-only capability probe for a native Windows bridge serve endpoint.

.DESCRIPTION
  Gate0 runs first and must pass before any capability probe:
    - hostname is not the control-plane host hcss-ecs-47d5
    - the work directory (default <SystemDrive>\work) exists
    - the work volume has at least MinFreeGB GiB available
  On failure the script prints BLOCKED and exits 2 without writing anything.

  The probe itself is read-only. It never creates, edits, deletes, starts or
  stops local state; it only queries OS, Node/pi, Git for Windows config,
  disks, hibernate/fast-startup, autostart, environment/TEMP isolation and
  TCP RTT. It never reads token/credential files and redacts credential.helper
  values. Use -Json for machine-readable output. Keep this file ASCII-only:
  Windows PowerShell 5.1 reads BOM-less UTF-8 as ANSI.

.PARAMETER WorkDir
  Work root to gate on. Default: <SystemDrive>\work (for example C:\work).

.PARAMETER MinFreeGB
  Minimum free space on the work volume in GiB. Default: 20.

.PARAMETER RelayHost
  Control-plane host used for DNS/TCP RTT probes. Default: code.stickland.top.

.PARAMETER RelayPort
  TCP port for RTT probes. Default: 443.

.PARAMETER RttSamples
  Number of TCP connect samples per host. Default: 3.

.PARAMETER Json
  Print one JSON object instead of the line-oriented report.
#>
[CmdletBinding()]
param(
    [string]$WorkDir = "",
    [int]$MinFreeGB = 20,
    [string]$RelayHost = "code.stickland.top",
    [int]$RelayPort = 443,
    [int]$RttSamples = 3,
    [switch]$Json
)

$ErrorActionPreference = "Continue"

function Get-LocalDriveForPath([string]$Path) {
    try {
        $full = [IO.Path]::GetFullPath($Path)
        $root = [IO.Path]::GetPathRoot($full)
        if (-not $root) { return $null }
        return New-Object System.IO.DriveInfo -ArgumentList $root
    } catch {
        return $null
    }
}

function Round2([double]$Value) {
    return [math]::Round($Value, 2)
}

function Protect-UrlText([string]$Value) {
    if (-not $Value) { return $Value }
    $v = [regex]::Replace($Value, '(?i)(https?://)[^/@\s]+@', '$1***@')
    $v = [regex]::Replace($v, '(?i)([?&](token|access_token|key|pat|secret)=)[^&\s]+', '$1***')
    return $v
}

function Get-ToolPath([string]$Name) {
    try {
        $c = Get-Command -Name $Name -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($c -and $c.PSObject.Properties["Path"] -and $c.Path) { return [string]$c.Path }
        if ($c -and $c.PSObject.Properties["Source"] -and $c.Source) { return [string]$c.Source }
        if ($c -and $c.Definition) { return [string]$c.Definition }
    } catch { }
    return $null
}

function Get-ToolVersion([string]$Path, [string]$Arg) {
    if (-not $Path) { return $null }
    try {
        $line = & $Path $Arg 2>$null | Select-Object -First 1
        if ($line) { return [string]$line }
    } catch { }
    return $null
}

function Get-DiskProbe([string]$Path) {
    $out = [ordered]@{
        Path         = $Path
        Volume       = $null
        TotalGB      = $null
        FreeGB       = $null
        FreePercent  = $null
        MeetsMin20GB = $false
        Error        = $null
    }
    try {
        $d = Get-LocalDriveForPath $Path
        if ($null -eq $d) {
            $out.Error = "cannot resolve volume"
            return $out
        }
        $out.Volume = $d.Name
        $out.TotalGB = Round2 ($d.TotalSize / 1GB)
        $out.FreeGB = Round2 ($d.AvailableFreeSpace / 1GB)
        if ($d.TotalSize -gt 0) {
            $out.FreePercent = Round2 (100.0 * $d.AvailableFreeSpace / $d.TotalSize)
        }
        $out.MeetsMin20GB = ($d.AvailableFreeSpace -ge ([int64]$MinFreeGB * 1GB))
    } catch {
        $out.Error = $_.Exception.Message
    }
    return $out
}

# ---- Gate0: must pass before probing (read-only, zero writes) -------------
if (-not $WorkDir) {
    $sysDrive = $env:SystemDrive
    if (-not $sysDrive) { $sysDrive = "C:" }
    $WorkDir = Join-Path $sysDrive "work"
}

$hostName = $env:COMPUTERNAME
if (-not $hostName) {
    try { $hostName = [System.Net.Dns]::GetHostName() } catch { $hostName = "" }
}

$gateReasons = @()
if ($hostName -and $hostName.ToLowerInvariant() -eq "hcss-ecs-47d5") {
    $gateReasons += "hostname is the control-plane host hcss-ecs-47d5"
}
$workExists = Test-Path -LiteralPath $WorkDir -PathType Container
if (-not $workExists) {
    $gateReasons += "work directory missing: $WorkDir"
}
$workDrive = Get-LocalDriveForPath $WorkDir
if ($null -eq $workDrive) {
    $gateReasons += "cannot resolve work volume for: $WorkDir"
} elseif ($workDrive.AvailableFreeSpace -lt ([int64]$MinFreeGB * 1GB)) {
    $freeGB = Round2 ($workDrive.AvailableFreeSpace / 1GB)
    $gateReasons += "work volume free space $freeGB GiB is below $MinFreeGB GiB"
}

if ($gateReasons.Count -gt 0) {
    if ($Json) {
        [ordered]@{
            gate        = "BLOCKED"
            host        = $hostName
            work_dir    = $WorkDir
            min_free_gb = $MinFreeGB
            reasons     = @($gateReasons)
            writes      = 0
        } | ConvertTo-Json -Depth 6
    } else {
        Write-Output ("BLOCKED host=" + $hostName + " work_dir=" + $WorkDir)
        foreach ($r in $gateReasons) { Write-Output ("  - " + $r) }
        Write-Output "No probe was run; this script performs zero writes."
    }
    exit 2
}

# ---- OS / PowerShell / encoding -------------------------------------------
$osInfo = $null
$csInfo = $null
try { $osInfo = Get-CimInstance Win32_OperatingSystem -ErrorAction SilentlyContinue } catch { }
try { $csInfo = Get-CimInstance Win32_ComputerSystem -ErrorAction SilentlyContinue } catch { }

$uptimeMin = $null
if ($osInfo -and $osInfo.LastBootUpTime) {
    try { $uptimeMin = [int64]((Get-Date) - $osInfo.LastBootUpTime).TotalMinutes } catch { }
}
$isAdmin = $false
try {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal -ArgumentList $id
    $isAdmin = $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
} catch { }

$chcpLine = $null
try {
    $chcpLine = (& chcp.com 2>$null | Select-Object -First 1)
    if ($chcpLine) { $chcpLine = ([string]$chcpLine).Trim() }
} catch { }
$consoleEncoding = $null
try { $consoleEncoding = [Console]::OutputEncoding.WebName } catch { }
$acp = $null
$oemcp = $null
try {
    $cp = Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Control\Nls\CodePage" -ErrorAction SilentlyContinue
    if ($cp) {
        if ($cp.PSObject.Properties["ACP"]) { $acp = [string]$cp.ACP }
        if ($cp.PSObject.Properties["OEMCP"]) { $oemcp = [string]$cp.OEMCP }
    }
} catch { }
$longPathsEnabled = $null
try {
    $fs = Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Control\FileSystem" -Name LongPathsEnabled -ErrorAction SilentlyContinue
    if ($fs -and $fs.PSObject.Properties["LongPathsEnabled"]) { $longPathsEnabled = [int]$fs.LongPathsEnabled }
} catch { }

$osCaption = $null
$osVersion = $null
$osBuild = $null
$lastBootUtc = $null
if ($osInfo) {
    $osCaption = $osInfo.Caption
    $osVersion = $osInfo.Version
    $osBuild = $osInfo.BuildNumber
    if ($osInfo.LastBootUpTime) {
        $lastBootUtc = $osInfo.LastBootUpTime.ToUniversalTime().ToString("o")
    }
}

$os = [ordered]@{
    hostname                = $hostName
    computer_name           = $env:COMPUTERNAME
    user_name               = $env:USERNAME
    is_admin                = $isAdmin
    caption                 = $osCaption
    version                 = $osVersion
    build_number            = $osBuild
    architecture            = $env:PROCESSOR_ARCHITECTURE
    powershell_version      = $PSVersionTable.PSVersion.ToString()
    last_boot_utc           = $lastBootUtc
    uptime_minutes          = $uptimeMin
    system_drive            = $env:SystemDrive
    current_time_utc        = (Get-Date).ToUniversalTime().ToString("o")
    console_code_page       = $chcpLine
    console_output_encoding = $consoleEncoding
    acp                     = $acp
    oemcp                   = $oemcp
    long_paths_enabled      = $longPathsEnabled
}

# ---- Work root / disk ------------------------------------------------------
$workInfo = [ordered]@{
    path              = $WorkDir
    exists            = (Test-Path -LiteralPath $WorkDir -PathType Container)
    child_home        = (Join-Path $WorkDir ".home")
    child_home_exists = (Test-Path -LiteralPath (Join-Path $WorkDir ".home") -PathType Container)
}
$workDisk = Get-DiskProbe $WorkDir
$systemDisk = Get-DiskProbe ($env:SystemDrive + "\")
$disks = [ordered]@{
    work_volume   = $workDisk
    system_volume = $systemDisk
}

# ---- Node / pi / agent CLIs -------------------------------------------------
$toolNames = @("node.exe", "node", "npm.cmd", "npm", "pi.cmd", "pi.exe", "pi", "claude.cmd", "claude.exe", "claude")
$toolPaths = [ordered]@{}
foreach ($n in $toolNames) {
    $toolPaths[$n] = Get-ToolPath $n
}
$nodePath = $null
if ($toolPaths["node.exe"]) {
    $nodePath = $toolPaths["node.exe"]
} else {
    $nodePath = $toolPaths["node"]
}
$piPath = $null
if ($toolPaths["pi.cmd"]) {
    $piPath = $toolPaths["pi.cmd"]
} elseif ($toolPaths["pi.exe"]) {
    $piPath = $toolPaths["pi.exe"]
} else {
    $piPath = $toolPaths["pi"]
}
$claudePath = $null
if ($toolPaths["claude.cmd"]) {
    $claudePath = $toolPaths["claude.cmd"]
} elseif ($toolPaths["claude.exe"]) {
    $claudePath = $toolPaths["claude.exe"]
} else {
    $claudePath = $toolPaths["claude"]
}

$machineRoots = @()
foreach ($rootVar in @("ProgramFiles", "ProgramW6432", "ProgramFiles(x86)")) {
    $v = [Environment]::GetEnvironmentVariable($rootVar)
    if ($v) { $machineRoots += $v.ToLowerInvariant() }
}
if ($env:SystemRoot) { $machineRoots += $env:SystemRoot.ToLowerInvariant() }
$nodeMachineWide = $false
if ($nodePath) {
    $nl = $nodePath.ToLowerInvariant()
    foreach ($r in $machineRoots) {
        if ($r -and $nl.StartsWith($r)) { $nodeMachineWide = $true; break }
    }
}
$piMachineWide = $false
if ($piPath) {
    $pl = $piPath.ToLowerInvariant()
    foreach ($r in $machineRoots) {
        if ($r -and $pl.StartsWith($r)) { $piMachineWide = $true; break }
    }
}

$nodeVersion = Get-ToolVersion $nodePath "--version"
$piVersion = Get-ToolVersion $piPath "--version"
$claudeVersion = Get-ToolVersion $claudePath "--version"

$runtime = [ordered]@{
    paths             = $toolPaths
    node_path         = $nodePath
    node_version      = $nodeVersion
    node_machine_wide = $nodeMachineWide
    pi_path           = $piPath
    pi_version        = $piVersion
    pi_machine_wide   = $piMachineWide
    claude_path       = $claudePath
    claude_version    = $claudeVersion
}

# ---- Git for Windows --------------------------------------------------------
$gitPath = $null
if ($toolPaths["git.exe"]) {
    $gitPath = $toolPaths["git.exe"]
} else {
    $gitPath = Get-ToolPath "git.exe"
}
if (-not $gitPath) { $gitPath = Get-ToolPath "git" }
$gitVersion = Get-ToolVersion $gitPath "--version"
$gitExecPath = $null
if ($gitPath) {
    try {
        $line = & $gitPath --exec-path 2>$null | Select-Object -First 1
        if ($line) { $gitExecPath = ([string]$line).Trim() }
    } catch { }
}

function Get-GitGlobalValues([string]$GitExe, [string[]]$ConfigArgs) {
    $vals = @()
    if (-not $GitExe) { return $vals }
    try {
        $out = & $GitExe @ConfigArgs 2>$null
        foreach ($line in @($out)) {
            if ($null -ne $line -and [string]$line -ne "") { $vals += [string]$line }
        }
    } catch { }
    return $vals
}

$credHelperPresent = $false
$credHelperCount = 0
if ($gitPath) {
    try {
        $out = & $gitPath config --global --get credential.helper 2>$null
        foreach ($line in @($out)) {
            if ($null -ne $line -and [string]$line -ne "") {
                $credHelperPresent = $true
                $credHelperCount = $credHelperCount + 1
            }
        }
    } catch { }
}

$insteadOfLines = @()
if ($gitPath) {
    try {
        $out = & $gitPath config --global --get-regexp "^url\..*\.insteadof$" 2>$null
        foreach ($line in @($out)) {
            if ($null -eq $line) { continue }
            $text = [string]$line
            if (-not $text) { continue }
            $idx = $text.IndexOf(" ")
            if ($idx -gt 0) {
                $k = $text.Substring(0, $idx)
                $v = $text.Substring($idx + 1).Trim()
                $insteadOfLines += ($k + " = " + (Protect-UrlText $v))
            } else {
                $insteadOfLines += (Protect-UrlText $text)
            }
        }
    } catch { }
}

$brokerInsteadOfOk = $false
foreach ($line in $insteadOfLines) {
    if ($line -match '^url\.https://code\.stickland\.top/v1/cred/v1/git/git/github/\.insteadof = https://github\.com/$') {
        $brokerInsteadOfOk = $true
        break
    }
}

function Get-GitGlobalSingle([string]$GitExe, [string]$Key) {
    if (-not $GitExe) { return $null }
    try {
        $out = & $GitExe config --global --get $Key 2>$null
        $line = $out | Select-Object -First 1
        if ($LASTEXITCODE -eq 0 -and $null -ne $line) { return [string]$line }
    } catch { }
    return "unset"
}

$safeDirs = @(Get-GitGlobalValues $gitPath @("config", "--global", "--get-all", "safe.directory"))

$git = [ordered]@{
    path                       = $gitPath
    version                    = $gitVersion
    exec_path                  = $gitExecPath
    credential_helper_present = $credHelperPresent
    credential_helper_entries = $credHelperCount
    credential_helper_value   = "<redacted>"
    instead_of                 = $insteadOfLines
    broker_github_insteadof_ok = $brokerInsteadOfOk
    core_autocrlf              = Get-GitGlobalSingle $gitPath "core.autocrlf"
    core_longpaths             = Get-GitGlobalSingle $gitPath "core.longpaths"
    core_symlinks              = Get-GitGlobalSingle $gitPath "core.symlinks"
    safe_directories           = $safeDirs
}

# ---- Hibernate / fast startup ----------------------------------------------
$hibernateEnabled = $null
$hiberbootEnabled = $null
try {
    $pk = Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Control\Power" -ErrorAction SilentlyContinue
    if ($pk -and $pk.PSObject.Properties["HibernateEnabled"]) { $hibernateEnabled = [int]$pk.HibernateEnabled }
} catch { }
try {
    $sk = Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Power" -Name HiberbootEnabled -ErrorAction SilentlyContinue
    if ($sk -and $sk.PSObject.Properties["HiberbootEnabled"]) { $hiberbootEnabled = [int]$sk.HiberbootEnabled }
} catch { }
$powercfgLines = @()
try {
    $powercfgLines = @(& powercfg.exe /a 2>&1 | ForEach-Object { [string]$_ } | Select-Object -First 40)
} catch { }

$power = [ordered]@{
    hibernate_enabled      = $hibernateEnabled
    fast_startup_enabled   = $hiberbootEnabled
    powercfg_available_raw = $powercfgLines
}

# ---- Autostart / existing install ------------------------------------------
$scheduledTasks = @()
try {
    $allTasks = Get-ScheduledTask -ErrorAction SilentlyContinue
    if ($allTasks) {
        $scheduledTasks = @($allTasks | Where-Object { $_.TaskName -match "bridge" } | ForEach-Object {
            [ordered]@{
                task_name = [string]$_.TaskName
                task_path = [string]$_.TaskPath
                state     = [string]$_.State
            }
        })
    }
} catch { }
$bridgeTaskState = $null
try {
    $bt = Get-ScheduledTask -TaskName "bridge-serve" -ErrorAction SilentlyContinue
    if ($bt) { $bridgeTaskState = [string]$bt.State }
} catch { }

$bridgeServices = @()
try {
    $svcs = Get-Service -ErrorAction SilentlyContinue | Where-Object { $_.Name -match "bridge" -or $_.DisplayName -match "bridge" }
    if ($svcs) {
        $bridgeServices = @($svcs | ForEach-Object {
            [ordered]@{ name = [string]$_.Name; display_name = [string]$_.DisplayName; status = [string]$_.Status }
        })
    }
} catch { }

$installDir = Join-Path $env:ProgramData "bridge"
$installFiles = [ordered]@{
    install_dir_exists  = (Test-Path -LiteralPath $installDir -PathType Container)
    bridge_exe_exists   = (Test-Path -LiteralPath (Join-Path $installDir "bridge.exe"))
    serve_cmd_exists    = (Test-Path -LiteralPath (Join-Path $installDir "serve.cmd"))
    install_json_exists = (Test-Path -LiteralPath (Join-Path $installDir "install.json"))
    serve_log_exists    = (Test-Path -LiteralPath (Join-Path $installDir "serve.log"))
    token_file_exists   = (Test-Path -LiteralPath (Join-Path $installDir "bridge.token"))
}

$autostart = [ordered]@{
    bridge_task_state = $bridgeTaskState
    scheduled_tasks   = $scheduledTasks
    bridge_services   = $bridgeServices
    install_dir       = $installFiles
}

# ---- Environment / TEMP isolation ------------------------------------------
$tempUnderUser = $false
if ($env:TEMP -and $env:USERPROFILE) {
    $tempUnderUser = $env:TEMP.ToLowerInvariant().StartsWith($env:USERPROFILE.ToLowerInvariant())
}
$tempUnderWindows = $false
if ($env:TEMP -and $env:SystemRoot) {
    $tempUnderWindows = $env:TEMP.ToLowerInvariant().StartsWith((Join-Path $env:SystemRoot "Temp").ToLowerInvariant())
}
$tempInfo = [ordered]@{
    TEMP                    = $env:TEMP
    TMP                     = $env:TMP
    TMPDIR                  = $env:TMPDIR
    USERPROFILE             = $env:USERPROFILE
    HOME                    = $env:HOME
    PI_CODING_AGENT_DIR     = $env:PI_CODING_AGENT_DIR
    temp_under_user_profile = $tempUnderUser
    temp_under_windows_temp = $tempUnderWindows
}

# ---- Network RTT ------------------------------------------------------------
function Measure-TcpRtt([string]$TargetHost, [int]$Port, [int]$Samples) {
    $out = [ordered]@{
        host       = $TargetHost
        port       = $Port
        resolved   = @()
        samples_ms = @()
        success    = 0
        min_ms     = $null
        avg_ms     = $null
        max_ms     = $null
        error      = $null
    }
    try {
        $addrs = [System.Net.Dns]::GetHostAddresses($TargetHost)
        $out.resolved = @($addrs | ForEach-Object { $_.IPAddressToString })
    } catch {
        $out.error = "dns: " + $_.Exception.Message
        return $out
    }
    $samples = @()
    $sw = New-Object System.Diagnostics.Stopwatch
    $count = $Samples
    if ($count -lt 1) { $count = 1 }
    for ($i = 0; $i -lt $count; $i++) {
        $client = New-Object System.Net.Sockets.TcpClient
        try {
            $sw.Reset()
            $sw.Start()
            $iar = $client.BeginConnect($TargetHost, $Port, $null, $null)
            if (-not $iar.AsyncWaitHandle.WaitOne(5000, $false)) {
                throw "connect timeout after 5000ms"
            }
            $client.EndConnect($iar)
            $sw.Stop()
            $ms = Round2 $sw.Elapsed.TotalMilliseconds
            $samples += $ms
        } catch {
            if (-not $out.error) { $out.error = $_.Exception.Message }
        } finally {
            $client.Close()
        }
    }
    $out.samples_ms = $samples
    $out.success = $samples.Count
    if ($samples.Count -gt 0) {
        $sum = 0.0
        $min = $samples[0]
        $max = $samples[0]
        foreach ($s in $samples) {
            $sum += [double]$s
            if ($s -lt $min) { $min = $s }
            if ($s -gt $max) { $max = $s }
        }
        $out.min_ms = Round2 $min
        $out.max_ms = Round2 $max
        $out.avg_ms = Round2 ($sum / $samples.Count)
    }
    return $out
}

$rttHosts = @($RelayHost)
if ($RelayHost -and $RelayHost.ToLowerInvariant() -ne "github.com") { $rttHosts += "github.com" }
$rttResults = @()
foreach ($h in $rttHosts) {
    $rttResults += Measure-TcpRtt $h $RelayPort $RttSamples
}

$network = [ordered]@{
    proxy = [ordered]@{
        HTTPS_PROXY = Protect-UrlText $env:HTTPS_PROXY
        HTTP_PROXY  = Protect-UrlText $env:HTTP_PROXY
        NO_PROXY    = Protect-UrlText $env:NO_PROXY
    }
    rtt = $rttResults
}

# ---- Report ------------------------------------------------------------------
$report = [ordered]@{
    gate         = "PASS"
    generated_at = (Get-Date).ToUniversalTime().ToString("o")
    work_dir     = $WorkDir
    min_free_gb  = $MinFreeGB
    writes       = 0
    os           = $os
    work         = $workInfo
    disks        = $disks
    runtime      = $runtime
    git          = $git
    power        = $power
    autostart    = $autostart
    temp         = $tempInfo
    network      = $network
}

if ($Json) {
    $report | ConvertTo-Json -Depth 8
    exit 0
}

Write-Output "GATE0=PASS host=$hostName work=$WorkDir min_free_gb=$MinFreeGB writes=0"
Write-Output ("OS: " + $os.caption + " build=" + $os.build_number + " arch=" + $os.architecture + " ps=" + $os.powershell_version + " admin=" + $os.is_admin)
Write-Output ("ENCODING: chcp=" + $os.console_code_page + " console=" + $os.console_output_encoding + " acp=" + $os.acp + " oemcp=" + $os.oemcp)
Write-Output ("LONGPATHS: LongPathsEnabled=" + $os.long_paths_enabled)
Write-Output ("WORK: exists=" + $workInfo.exists + " child_home_exists=" + $workInfo.child_home_exists)
Write-Output ("DISK(work): volume=" + $disks.work_volume.Volume + " free_gb=" + $disks.work_volume.FreeGB + " total_gb=" + $disks.work_volume.TotalGB + " meets_min=" + $disks.work_volume.MeetsMin20GB)
Write-Output ("DISK(system): volume=" + $disks.system_volume.Volume + " free_gb=" + $disks.system_volume.FreeGB + " total_gb=" + $disks.system_volume.TotalGB)
Write-Output ("NODE: path=" + $runtime.node_path + " version=" + $runtime.node_version + " machine_wide=" + $runtime.node_machine_wide)
Write-Output ("PI: path=" + $runtime.pi_path + " version=" + $runtime.pi_version + " machine_wide=" + $runtime.pi_machine_wide)
Write-Output ("GIT: path=" + $git.path + " version=" + $git.version + " exec_path=" + $git.exec_path)
Write-Output ("GIT-CONFIG: credential.helper_present=" + $git.credential_helper_present + " value=<redacted> autocrlf=" + $git.core_autocrlf + " longpaths=" + $git.core_longpaths + " broker_insteadof_ok=" + $git.broker_github_insteadof_ok)
foreach ($line in $git.instead_of) { Write-Output ("GIT-INSTEADOF: " + $line) }
Write-Output ("POWER: hibernate_enabled=" + $power.hibernate_enabled + " fast_startup_enabled=" + $power.fast_startup_enabled)
foreach ($line in $power.powercfg_available_raw) { Write-Output ("POWERCFG: " + $line) }
Write-Output ("AUTOSTART: bridge-serve_state=" + $autostart.bridge_task_state + " tasks=" + $autostart.scheduled_tasks.Count + " services=" + $autostart.bridge_services.Count + " install_dir_exists=" + $autostart.install_dir.install_dir_exists + " token_file_exists=" + $autostart.install_dir.token_file_exists)
foreach ($t in $autostart.scheduled_tasks) { Write-Output ("TASK: " + $t.task_path + $t.task_name + " state=" + $t.state) }
Write-Output ("TEMP: TEMP=" + $tempInfo.TEMP + " TMP=" + $tempInfo.TMP + " TMPDIR=" + $tempInfo.TMPDIR + " under_user=" + $tempInfo.temp_under_user_profile + " under_windows_temp=" + $tempInfo.temp_under_windows_temp)
foreach ($r in $network.rtt) {
    Write-Output ("RTT: host=" + $r.host + " port=" + $r.port + " success=" + $r.success + " min_ms=" + $r.min_ms + " avg_ms=" + $r.avg_ms + " max_ms=" + $r.max_ms + " resolved=" + ($r.resolved -join ","))
}
