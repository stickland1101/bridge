# Gate0 for a native Windows bridge executor (no WSL2 / Docker).
#
# Positively verifies the things a sandbox claim must rest on:
#   * we are on the lease host (machine name printed; a 12-hex name alone is
#     only a hint, never proof),
#   * the checkout is a real git repo,
#   * origin is rewritten through insteadOf to the credential broker,
#   * the workspace volume has enough free space,
#   * node / pi / git are visible to a SYSTEM scheduled task.
#
# Read-only: exits 0 with GATE0-OK, or 1 with GATE0-BLOCKED. No secret value
# is printed (no tokens, no credential helper output beyond its command name).
#
#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$BridgeRoot = "C:\work\bridge",
    [string]$Server = "https://code.stickland.top",
    [string]$ExpectedHost = "",
    [int64]$MinFreeGB = 20,
    [switch]$RequireAdmin,
    [switch]$StrictHost
)

$ErrorActionPreference = "Stop"
$script:failed = New-Object System.Collections.Generic.List[string]

function Check([string]$Name, [bool]$OK, [string]$Detail) {
    if ($OK) {
        Write-Host ("OK   {0} {1}" -f $Name, $Detail)
    } else {
        Write-Host ("FAIL {0} {1}" -f $Name, $Detail) -ForegroundColor Red
        $script:failed.Add("$Name: $Detail")
    }
}

function Warn([string]$Message) { Write-Host ("WARN " + $Message) -ForegroundColor Yellow }

Write-Host "== bridge Windows Gate0 =="
$hostName = [Environment]::MachineName
Write-Host ("host={0} time={1:o}" -f $hostName, (Get-Date))
if ($ExpectedHost) {
    Check "host" ($hostName -ieq $ExpectedHost) "expected=$ExpectedHost actual=$hostName"
} elseif ($hostName -match '^[0-9a-fA-F]{12}$') {
    Write-Host "HOSTNAME-HINT 12-hex name is not proof of a sandbox; verify the lease/provider outside the VM."
}

$admin = $false
try {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($id)
    $admin = $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
} catch { }
Check "admin" ($admin -or -not $RequireAdmin) "is_admin=$admin required=$([bool]$RequireAdmin)"

# ---- repo + remote rewrite -------------------------------------------------
$git = Get-Command git.exe -ErrorAction SilentlyContinue | Select-Object -First 1
Check "git" ($null -ne $git) ($(if ($git) { $git.Source } else { "git.exe not found" }))
Check "root" (Test-Path -LiteralPath $BridgeRoot -PathType Container) $BridgeRoot
if ($git -and (Test-Path -LiteralPath $BridgeRoot -PathType Container)) {
    $inside = (& $git.Source -C $BridgeRoot rev-parse --is-inside-work-tree 2>$null)
    Check "git-repo" ($LASTEXITCODE -eq 0 -and "$inside".Trim() -eq "true") "rev-parse=$inside"
    $raw = (& $git.Source -C $BridgeRoot remote get-url origin 2>$null)
    $effective = (& $git.Source -C $BridgeRoot ls-remote --get-url origin 2>$null)
    Write-Host ("INFO origin_raw={0}" -f $raw)
    Write-Host ("INFO origin_effective={0}" -f $effective)
    $brokerHost = ([Uri]$Server).GetLeftPart([UriPartial]::Authority)
    Check "origin-broker" ("$effective".StartsWith($brokerHost + "/", [StringComparison]::OrdinalIgnoreCase)) "effective=$effective broker=$brokerHost"
    Write-Host "INFO insteadOf:"
    & $git.Source -C $BridgeRoot config --get-regexp '^url\..*\.insteadof$' 2>$null | ForEach-Object { Write-Host ("  " + $_) }
    $helpers = @(& $git.Source -C $BridgeRoot config --get-all 'credential.helper' 2>$null)
    $helpers += @(& $git.Source -C $BridgeRoot config --get-all ("credential." + $brokerHost + ".helper") 2>$null)
    if ($helpers.Count -eq 0) { Warn "no credential.helper configured for $brokerHost" }
    else { $helpers | Where-Object { $_ } | ForEach-Object { Write-Host ("INFO credential.helper=" + $_) } }
}

# ---- disk / memory / cpu ---------------------------------------------------
if (Test-Path -LiteralPath $BridgeRoot) {
    try {
        $di = New-Object IO.DriveInfo([IO.Path]::GetPathRoot((Resolve-Path -LiteralPath $BridgeRoot).Path))
        $freeGB = [math]::Round($di.AvailableFreeSpace / 1GB, 1)
        Check "disk-free" ($freeGB -ge $MinFreeGB) ("{0} GB available (need >= {1} GB)" -f $freeGB, $MinFreeGB)
    } catch {
        Warn "could not read free space for $BridgeRoot : $_"
    }
}
try {
    $os = Get-CimInstance Win32_OperatingSystem
    $totalGB = [math]::Round($os.TotalVisibleMemorySize / 1MB, 2)
    $freeGB = [math]::Round($os.FreePhysicalMemory / 1MB, 2)
    Write-Host ("INFO memory total={0} GB free={1} GB" -f $totalGB, $freeGB)
    $cpu = (Get-CimInstance Win32_Processor | Measure-Object -Property NumberOfLogicalProcessors -Sum).Sum
    Write-Host ("INFO cpu logical={0}" -f $cpu)
} catch {
    Warn "could not read memory/CPU via CIM: $_"
}

# ---- agent runtimes (SYSTEM task sees machine PATH only) -------------------
foreach ($tool in @("node.exe", "npm.cmd", "pi.cmd", "pi.exe")) {
    $c = Get-Command $tool -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($c) {
        Write-Host ("OK   runtime {0} -> {1}" -f $tool, $c.Source)
    } elseif ($tool -match '^pi') {
        Warn "pi not found on PATH. SYSTEM tasks do not see a per-user npm install. Install machine-wide: npm install -g @earendil-works/pi-coding-agent"
    } else {
        Warn "$tool not found on PATH. Install Node LTS machine-wide: winget install OpenJS.NodeJS.LTS (or the nodejs.org MSI)."
    }
}

if ($script:failed.Count -gt 0) {
    Write-Host ("GATE0-BLOCKED failures={0}" -f $script:failed.Count) -ForegroundColor Red
    $script:failed | ForEach-Object { Write-Host ("  - " + $_) }
    exit 1
}
Write-Host "GATE0-OK"
exit 0
