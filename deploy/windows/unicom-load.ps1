# Drive a native Windows bridge host until a resource failure signal, one
# worker at a time. Each worker is a node process that commits -PerWorkerMB
# and holds it, which is a stand-in for a pi/claude ACP session's resident
# memory. This measures the machine envelope (free RAM, worker RSS); it does
# not enroll a device or open relay sessions.
#
# Typical use on the Unicom 4C/8G desktop, with bridge serve already running:
#   .\unicom-load.ps1 -PerWorkerMB 1024 -MaxWorkers 8
#   Get-Content C:\ProgramData\bridge\serve.log -Tail 100
#
# Stop conditions (printed as LOAD-SIGNAL):
#   worker-exit  a worker died (real failure signal)
#   reserve      free RAM fell below -ReserveMB
#   headroom     the next worker would not fit above reserve
#   max-workers  no failure before -MaxWorkers
#
#Requires -Version 5.1
[CmdletBinding()]
param(
    [int]$PerWorkerMB = 1024,
    [int]$MaxWorkers = 8,
    [int]$ReserveMB = 2048,
    [int]$HoldSeconds = 45,
    [int]$WarmupSeconds = 6,
    [int]$CpuWorkers = 0,
    [string]$BridgeLog = "C:\ProgramData\bridge\serve.log"
)

$ErrorActionPreference = "Stop"
if ($PerWorkerMB -lt 64) { throw "-PerWorkerMB must be >= 64" }
if ($MaxWorkers -lt 1) { throw "-MaxWorkers must be >= 1" }

$node = Get-Command node.exe -ErrorAction SilentlyContinue | Select-Object -First 1
if (-not $node) { throw "node.exe not found on PATH" }

$os = Get-CimInstance Win32_OperatingSystem
$totalMB = [int]($os.TotalVisibleMemorySize / 1KB)
$baselineMB = [int]($os.FreePhysicalMemory / 1KB)
Write-Host ("LOAD-BASELINE total_mb={0} free_mb={1} reserve_mb={2} per_worker_mb={3}" -f $totalMB, $baselineMB, $ReserveMB, $PerWorkerMB)

$js = Join-Path $env:TEMP ("bridge-load-{0}.js" -f $PID)
@'
const mb = Number(process.argv[2]);
const hold = Number(process.argv[3]);
const chunks = [];
const chunkMB = 64;
for (let i = 0; i < Math.ceil(mb / chunkMB); i++) {
  chunks.push(Buffer.alloc(chunkMB * 1024 * 1024, 1));
}
setTimeout(() => process.exit(0), hold * 1000);
'@ | Set-Content -LiteralPath $js -Encoding ASCII

$workers = New-Object System.Collections.Generic.List[object]
$cpuProcs = New-Object System.Collections.Generic.List[object]
$signal = "max-workers"
$peakRSS = 0
$totalRSS = 0
$freeMB = $baselineMB

function Get-FreeMB {
    $o = Get-CimInstance Win32_OperatingSystem
    return [int]($o.FreePhysicalMemory / 1KB)
}

function Get-LiveRSSMB([object[]]$Procs) {
    $sum = 0
    foreach ($p in $Procs) {
        $live = Get-Process -Id $p.Id -ErrorAction SilentlyContinue
        if ($live) { $sum += [int]($live.WorkingSet64 / 1MB) }
    }
    return $sum
}

try {
    for ($i = 0; $i -lt $CpuWorkers; $i++) {
        $cpuProcs.Add((Start-Process -FilePath $node.Source -ArgumentList @("-e", "while(true){}") -PassThru -WindowStyle Hidden))
    }
    for ($n = 1; $n -le $MaxWorkers; $n++) {
        $freeMB = Get-FreeMB
        if ($freeMB -lt ($ReserveMB + $PerWorkerMB)) {
            $signal = "headroom"
            Write-Host ("LOAD-SIGNAL headroom free_mb={0} next_worker_mb={1} reserve_mb={2}" -f $freeMB, $PerWorkerMB, $ReserveMB)
            break
        }
        $out = Join-Path $env:TEMP ("bridge-load-{0}-{1}.log" -f $PID, $n)
        $p = Start-Process -FilePath $node.Source -ArgumentList @($js, $PerWorkerMB, $HoldSeconds) `
            -PassThru -WindowStyle Hidden -RedirectStandardError $out
        $workers.Add($p)
        Start-Sleep -Seconds $WarmupSeconds
        $alive = Get-Process -Id $p.Id -ErrorAction SilentlyContinue
        if ($alive) { $rss = [int]($alive.WorkingSet64 / 1MB) } else { $rss = 0 }
        $freeMB = Get-FreeMB
        $totalRSS = Get-LiveRSSMB $workers
        if ($rss -gt $peakRSS) { $peakRSS = $rss }
        Write-Host ("LOAD-STEP workers={0} worker_rss_mb={1} total_worker_rss_mb={2} free_mb={3}" -f $n, $rss, $totalRSS, $freeMB)
        if (-not $alive) {
            $signal = "worker-exit"
            Write-Host ("LOAD-SIGNAL worker-exit worker={0} exit={1} log={2}" -f $n, $p.ExitCode, $out)
            break
        }
        if ($freeMB -lt $ReserveMB) {
            $signal = "reserve"
            Write-Host ("LOAD-SIGNAL reserve free_mb={0} reserve_mb={1}" -f $freeMB, $ReserveMB)
            break
        }
    }
} finally {
    foreach ($p in $workers) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    foreach ($p in $cpuProcs) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    Remove-Item -LiteralPath $js -Force -ErrorAction SilentlyContinue
}

$avg = 0
if ($workers.Count -gt 0) { $avg = [int]($totalRSS / $workers.Count) }
$usable = [Math]::Max(0, $baselineMB - $ReserveMB)
$suggested = 0
if ($avg -gt 0) { $suggested = [Math]::Min(64, [Math]::Floor($usable / $avg)) }
Write-Host ("LOAD-SUMMARY workers={0} peak_worker_rss_mb={1} total_worker_rss_mb={2} free_mb={3} signal={4}" -f $workers.Count, $peakRSS, $totalRSS, $freeMB, $signal)
Write-Host ("LOAD-RECOMMEND per_session_mb={0} reserve_mb={1} suggested_max_sessions={2}" -f $avg, $ReserveMB, $suggested)
if (Test-Path -LiteralPath $BridgeLog) {
    Write-Host "LOAD-BRIDGE-LOG tail:"
    Get-Content -LiteralPath $BridgeLog -Tail 200 | Select-String -Pattern 'SESSION-MEM|capacity|SESSION-TMP|WINDOWS-AGENT|PREFLIGHT' | ForEach-Object { Write-Host ("  " + $_.Line) }
}
