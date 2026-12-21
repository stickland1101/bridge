#!/usr/bin/env bash
# bridge dedup inventory evidence index.
# Read-only: greps source trees, never edits product code.
# Usage (from repo root): bash reports/dedup-inventory-20261221/inventory.sh
set -u
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT" || exit 2
SRC=(internal cmd scripts test tests deploy)
EXCL=(-g '*.go' -g '!vendor/**' -g '!node_modules/**' -g '!reports/**' -g '!docs/**' -g '!*.min.js' -g '!*.generated.go')

sec() { printf '\n===== %s =====\n' "$*"; }

# per-file hit counts, highest first
cnt() { # cnt <label> <rg args...>
  local label="$1"; shift
  printf '\n--- %s\n' "$label"
  printf '$ rg -c --no-heading %s %s\n' "$*" "${SRC[*]}"
  # shellcheck disable=SC2086
  rg -c --no-heading "${EXCL[@]}" "$@" "${SRC[@]}" 2>/dev/null | sort -t: -k2,2nr | head -40
  printf 'files=%s hits=%s\n' \
    "$(rg -l --no-heading "${EXCL[@]}" "$@" "${SRC[@]}" 2>/dev/null | wc -l)" \
    "$(rg --no-heading "${EXCL[@]}" "$@" "${SRC[@]}" 2>/dev/null | wc -l)"
}

sec "baseline"
git rev-parse --short=12 HEAD
git ls-remote origin refs/heads/beta 2>/dev/null | cut -f1

sec "1. git operations"
cnt 'exec git call sites' 'exec\.Command(Context)?\([^)]*("git"|gitBin)'
cnt 'git ls-remote' '"ls-remote"'
cnt 'git merge-base / ancestry' 'merge-base|--is-ancestor'
cnt 'git clone' '"clone"'
cnt 'git fetch' '"fetch"'

sec "2. cred capability"
cnt 'Capability type/authorize methods' 'func \(c \*Capability\)|type Capability struct'
cnt 'auditAllow implementations' 'func .*auditAllow'
cnt 'deny implementations' 'func .*\) deny\('
cnt 'capability binding structs' 'capabilityBinding|LeaseBinding'
cnt 'capability token checks' 'isCapabilityToken|parseCapabilityOnly|CapabilityOnly'

sec "3. probe liveness"
cnt 'probe funcs' '^func .*[Pp]robe'
cnt 'Health() call sites' '\.Health\('
cnt '/v1/health endpoints' '/v1/health'
cnt 'timeout classification' 'isTimeoutErr|originIsTimeout|timeoutError'

sec "4. collect/state/DB helpers"
cnt 'sql.Open sites' 'sql\.Open\('
cnt 'sqlite DSN funcs' 'func .*sqlite.*DSN'
cnt 'schema version reads' 'MAX\(version\)'
cnt 'PRAGMA statements' 'PRAGMA'
cnt 'freshness predicates' 'func .*([Ff]resh|[Ff]reshness)'
cnt 'stale prune funcs' 'func .*PruneStale|func .*ExpireStale|func .*RecoverStale|func .*SweepStale'

sec "5. HTTP helpers"
cnt 'http.NewRequest sites' 'http\.NewRequest'
cnt 'http.Client literals' 'http\.Client\{'
cnt 'bounded response reads' 'io\.LimitReader\((resp|r)\.Body'
cnt 'writeJSON helpers' '^func .*writeJSON'
cnt 'atomic JSON writers' '^func .*writeJSONAtomic'
cnt 'JSON error writers' '^func .*write(AI|API)?(Error|Denial)'

sec "6. retry/backoff/AIMD/breaker"
cnt 'backoff funcs/types' '^func .*[Bb]ackoff|^type .*Backoff'
cnt 'breaker funcs/types' '^func .*[Bb]reaker|^type .*[Bb]reaker'
cnt 'full-jitter math' 'math\.Pow|full.?jitter|FullJitter'
cnt 'AIMD mentions' -i 'aimd'
cnt 'circuit half-open' 'half.?open|HalfOpen'

sec "7. logging"
cnt 'logx users' 'internal/logx'
cnt 'std log import' '^\s*"log"$'
cnt 'slog import' 'log/slog'
cnt 'log.Printf/Println' 'log\.(Printf|Println|Fatalf)'

sec "8. config loading"
cnt 'env reads' 'os\.Getenv\(|os\.LookupEnv\('
cnt 'on/off parsers' 'func .*parse(OnOff|Bool|CapabilityOnly)'
cnt 'env int/bool/duration helpers' 'func env(Int64|Int|Bool|Duration|Seconds)'
cnt 'JSON config loaders' 'func .*(Load|Read).*(Config|Settings)\('

sec "9. dispatch/queue/reconciler predicates"
cnt 'live/alive/stale predicates' '^func .*([Ll]ive|[Aa]live|[Ss]tale|[Zz]ombie|[Ss]ilent)'
cnt 'PID starttime liveness' 'PIDAlive|pidAlive|ProcStartTicks|procStartTicks'
cnt 'claim/lease state transitions' 'Claim(Started|Adopted|Duplicate)|StateGranted|StateUnknown'
cnt 'reconciler entrypoints' 'func .*[Rr]econcil'

sec "10. smoke/test fixtures"
cnt 'httptest servers' 'httptest\.NewServer'
cnt 'fixture/store helpers' '^func (new|make|setup|open|test)[A-Za-z]*(Fixture|Store|Backend|Server|Broker)'
cnt 'temp dirs' 't\.TempDir\(\)'
cnt 'fake backends' 'fakeBackend|fakeExecServer|fakeLease|fakeSessionServer'

sec "11. dash frontend/backend helpers"
cnt 'inline JS functions in dash' 'function [A-Za-z_][A-Za-z0-9_]*\('
cnt 'dash writeJSON variants' '^func .*writeJSON'
cnt 'dash envelope/freshness helpers' 'DataSourceEnvelope|newDataSourceEnvelope|fileSourceEnvelope|freshness'
cnt 'dash probe helpers' 'func .*[Pp]robe'

sec "12. atomic file writers (extra family)"
cnt 'os.CreateTemp' 'os\.CreateTemp'
cnt 'os.Rename' 'os\.Rename'
printf '\n--- files with both CreateTemp and Rename (atomic-writer shape)\n'
n=0
for f in $(rg -l --no-heading "${EXCL[@]}" 'os\.CreateTemp' "${SRC[@]}" 2>/dev/null); do
  rg -q 'os\.Rename' "$f" 2>/dev/null && n=$((n+1))
done
echo "files=$n"

sec "scope: go files / lines"
find "${SRC[@]}" -name '*.go' -print0 2>/dev/null | xargs -0 wc -l | tail -1
