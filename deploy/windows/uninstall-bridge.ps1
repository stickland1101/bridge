#Requires -Version 5.1
#Requires -RunAsAdministrator
<#
.SYNOPSIS
  Stop and remove bridge serve from a native Windows cloud desktop.

.DESCRIPTION
  Stops the Scheduled Task, terminates only processes running our installed
  bridge.exe, unregisters autostart, and deletes the device token. The token is
  the credential the relay verifies, so after this the endpoint can no longer
  reconnect. Also delete/offboard the device in the dash UI to revoke the
  control-plane side and remove the device card.

  User data (C:\work, child home) is never deleted unless -Purge is passed.
#>
[CmdletBinding()]
param(
    [string]$InstallDir = (Join-Path $env:ProgramData "bridge"),
    [string]$TaskName = "",
    [switch]$KeepBinary,
    [switch]$KeepLogs,
    [switch]$Purge,
    [switch]$KeepToken
)

$ErrorActionPreference = "Stop"
$InstallDir = [IO.Path]::GetFullPath($InstallDir)
$exePath = Join-Path $InstallDir "bridge.exe"
$tokenPath = Join-Path $InstallDir "bridge.token"
$configPath = Join-Path $InstallDir "install.json"
$wrapperPath = Join-Path $InstallDir "serve.cmd"
$logPath = Join-Path $InstallDir "serve.log"

function Test-Admin {
    $id = [Security.Principal.WindowsIdentity]::GetCurrent()
    $p = New-Object Security.Principal.WindowsPrincipal($id)
    return $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}
if (-not (Test-Admin)) { throw "Run this script in an elevated PowerShell (Run as Administrator)." }

if (-not $TaskName) {
    $TaskName = "bridge-serve"
    if (Test-Path -LiteralPath $configPath) {
        try {
            $meta = Get-Content -LiteralPath $configPath -Raw | ConvertFrom-Json
            if ($meta.task_name) { $TaskName = [string]$meta.task_name }
        } catch { }
    }
}

Write-Host "==> Stopping Scheduled Task $TaskName" -ForegroundColor Cyan
$task = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
if ($task) {
    Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
}

# Only kill the binary under this install dir; never other bridge instances.
$procs = Get-CimInstance Win32_Process -Filter "Name='bridge.exe'" -ErrorAction SilentlyContinue |
    Where-Object { $_.ExecutablePath -and ($_.ExecutablePath -ieq $exePath) }
foreach ($p in $procs) {
    Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue
}
if ($procs) { Start-Sleep -Seconds 1 }

if ($task) {
    Write-Host "==> Unregistering Scheduled Task $TaskName" -ForegroundColor Cyan
    Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
}

if (-not $KeepToken) {
    if (Test-Path -LiteralPath $tokenPath) {
        Write-Host "==> Deleting token $tokenPath" -ForegroundColor Cyan
        Remove-Item -LiteralPath $tokenPath -Force
    }
}

foreach ($f in @($wrapperPath, $configPath)) {
    if (Test-Path -LiteralPath $f) { Remove-Item -LiteralPath $f -Force }
}
if (-not $KeepLogs -and (Test-Path -LiteralPath $logPath)) {
    Remove-Item -LiteralPath $logPath -Force
}
if (-not $KeepBinary -and (Test-Path -LiteralPath $exePath)) {
    Write-Host "==> Removing $exePath" -ForegroundColor Cyan
    Remove-Item -LiteralPath $exePath -Force
}

if ($Purge -and (Test-Path -LiteralPath $InstallDir)) {
    Write-Host "==> Purging $InstallDir (C:\work is untouched)" -ForegroundColor Yellow
    Remove-Item -LiteralPath $InstallDir -Recurse -Force
}

Write-Host ""
Write-Host "bridge serve removed. It can no longer reconnect (token deleted)." -ForegroundColor Green
Write-Host "Finish offboarding in the dash UI: delete the device (revokes the control-plane token/policy)."
Write-Host "If -KeepToken was used, delete $tokenPath manually before offboarding."
