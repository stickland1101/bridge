#!/usr/bin/env bash
# merge-gate.sh - single source of truth for the whole-tree merge gate.
#
# Runs, on the target tree (the post-merge tree when called by a merge lane):
#
#   go build ./...
#   go vet ./...
#
# Any build/vet red -> exit 1 with a red-packet list and the original output
# tail. Only build/vet are blocked: no gofmt, no golangci-lint, no coverage, no
# full `go test ./...` (related-package tests stay the merge lane's job).
#
# Exit codes:
#   0  PASS, or the explicit escape hatch was used (printed as ESCAPED, never PASS)
#   1  RED: build and/or vet failed for code reasons
#   2  UNKNOWN: toolchain/environment/timeout failure (never reported as PASS)
#   3  usage/config error
#
# Environment:
#   MERGE_GATE_TIMEOUT       timeout for each phase (default 30m)
#   MERGE_GATE_CACHE_DIR     GOCACHE (default $TMPDIR/bridge-merge-gate/gocache)
#   MERGE_GATE_TMPDIR        GOTMPDIR (default $TMPDIR/bridge-merge-gate/gotmp)
#   MERGE_GATE_GOMODCACHE    optional GOMODCACHE override; inherited by default
#                            (module cache is content-addressed/read-mostly; the
#                            build cache and go tmp dir are the session-isolated
#                            ones)
#   MERGE_GATE_ESCAPE=1      escape hatch (main-session finalization only)
#   MERGE_GATE_ESCAPE_REASON required non-empty reason when escaping; logged
#
# Usage: scripts/merge-gate.sh [-C DIR]
set -uo pipefail

tree=.
timeout_dur="${MERGE_GATE_TIMEOUT:-30m}"
escape="${MERGE_GATE_ESCAPE:-0}"
escape_reason="${MERGE_GATE_ESCAPE_REASON:-}"

usage() {
  cat <<'EOF'
usage: merge-gate.sh [-C DIR] [-h]

Whole-tree merge gate: go build ./... + go vet ./... on DIR (default: cwd).
exit 0 PASS (or logged escape hatch), 1 RED, 2 UNKNOWN (env/toolchain/timeout),
3 usage/config error.
Env: MERGE_GATE_TIMEOUT, MERGE_GATE_CACHE_DIR, MERGE_GATE_TMPDIR,
     MERGE_GATE_GOMODCACHE, MERGE_GATE_ESCAPE, MERGE_GATE_ESCAPE_REASON.
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    -C|--dir)
      if [ "$#" -lt 2 ]; then
        echo "merge-gate: $1 requires a directory" >&2
        exit 3
      fi
      tree=$2
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "merge-gate: unknown argument: $1" >&2
      usage >&2
      exit 3
      ;;
  esac
done

ts() { date -u +%Y-%m-%dT%H:%M:%SZ; }
log() { printf '[merge-gate %s] %s\n' "$(ts)" "$*" >&2; }

if [ ! -d "$tree" ]; then
  echo "MERGE_GATE=UNKNOWN"
  echo "MERGE_GATE_CLASS=config"
  echo "merge-gate: not a directory: $tree" >&2
  exit 3
fi
tree=$(cd "$tree" && pwd)

# Escape hatch is explicit, requires a reason, and is logged with the tree and
# timestamp. It is for main-session finalization only; it does not claim PASS.
case "$escape" in
  1|true|yes)
    if [ -z "${escape_reason//[[:space:]]/}" ]; then
      echo "MERGE_GATE=UNKNOWN"
      echo "MERGE_GATE_CLASS=config"
      echo "merge-gate: MERGE_GATE_ESCAPE=$escape requires non-empty MERGE_GATE_ESCAPE_REASON" >&2
      exit 3
    fi
    log "ESCAPE HATCH USED tree=$tree reason=$escape_reason"
    log "escape hatch skips build/vet; result is ESCAPED, not PASS"
    echo "MERGE_GATE=ESCAPED"
    echo "MERGE_GATE_TREE=$tree"
    echo "MERGE_GATE_ESCAPE_REASON=$escape_reason"
    exit 0
    ;;
esac

if ! command -v go >/dev/null 2>&1; then
  echo "MERGE_GATE=UNKNOWN"
  echo "MERGE_GATE_CLASS=toolchain-missing"
  echo "MERGE_GATE_TREE=$tree"
  echo "merge-gate: go not found in PATH" >&2
  exit 2
fi
if ! command -v timeout >/dev/null 2>&1; then
  echo "MERGE_GATE=UNKNOWN"
  echo "MERGE_GATE_CLASS=toolchain-missing"
  echo "MERGE_GATE_TREE=$tree"
  echo "merge-gate: timeout(1) not found in PATH; refusing to run unbounded" >&2
  exit 2
fi

cache_dir="${MERGE_GATE_CACHE_DIR:-${TMPDIR:-/tmp}/bridge-merge-gate/gocache}"
tmp_dir="${MERGE_GATE_TMPDIR:-${TMPDIR:-/tmp}/bridge-merge-gate/gotmp}"
if ! mkdir -p "$cache_dir" "$tmp_dir"; then
  echo "MERGE_GATE=UNKNOWN"
  echo "MERGE_GATE_CLASS=environment"
  echo "MERGE_GATE_TREE=$tree"
  echo "merge-gate: cannot create cache dirs: $cache_dir $tmp_dir" >&2
  exit 2
fi
export GOCACHE="$cache_dir"
export GOTMPDIR="$tmp_dir"
if [ -n "${MERGE_GATE_GOMODCACHE:-}" ]; then
  export GOMODCACHE="$MERGE_GATE_GOMODCACHE"
fi
log "tree=$tree gocache=$GOCACHE gotmpdir=$GOTMPDIR gomodcache=${GOMODCACHE:-<inherited>} timeout=$timeout_dur"

build_out="$tmp_dir/build.out.$$"
vet_out="$tmp_dir/vet.out.$$"
trap 'rm -f "$build_out" "$vet_out"' EXIT

build_rc=0
( cd "$tree" && timeout "$timeout_dur" go build ./... ) >"$build_out" 2>&1 || build_rc=$?

# Do not spend a second timeout window if build itself timed out.
vet_rc=0
vet_skipped=""
if [ "$build_rc" -eq 124 ]; then
  vet_skipped="yes (build timed out)"
else
  ( cd "$tree" && timeout "$timeout_dur" go vet ./... ) >"$vet_out" 2>&1 || vet_rc=$?
fi

# Environment/toolchain failure patterns. These are matched only when a phase
# exited non-zero; they must never turn a code red into PASS (they turn it into
# UNKNOWN instead).
env_failure() {
  grep -Eq \
    'dial tcp|i/o timeout|connection refused|no such host|network is unreachable|TLS handshake timeout|proxyconnect tcp|context deadline exceeded|no space left on device|cannot allocate memory|permission denied|module lookup disabled|proxy\.golang\.org|sum\.golang\.org|GOPROXY|go: cannot find main module|go\.mod file not found|requires go >=|GOTOOLCHAIN|toolchain not available|unsupported GOOS/GOARCH|command not found|executable file not found|C compiler .*not found|gcc: not found|signal: killed' \
    "$1"
}

phase_class() { # <rc> <outfile> -> PASS|RED|UNKNOWN
  local rc=$1 out=$2
  if [ "$rc" -eq 0 ]; then
    echo PASS
    return
  fi
  if [ "$rc" -eq 124 ] || [ "$rc" -eq 125 ]; then
    echo UNKNOWN
    return
  fi
  if env_failure "$out"; then
    echo UNKNOWN
    return
  fi
  echo RED
}

build_class=$(phase_class "$build_rc" "$build_out")
if [ -n "$vet_skipped" ]; then
  vet_class=UNKNOWN
else
  vet_class=$(phase_class "$vet_rc" "$vet_out")
fi

packets() {
  local file=$1 headers
  headers=$(awk '/^# / { print $2 }' "$file" | sort -u)
  if [ -n "$headers" ]; then
    printf '%s\n' "$headers"
    return
  fi
  awk -v tree="$tree" '
    /found packages .* in / { line=$0; sub(/.* in /, "", line); if (substr(line, 1, length(tree)+1) == tree "/") line=substr(line, length(tree)+2); print "dir:" line; next }
    /no Go files in / { line=$0; sub(/.*no Go files in /, "", line); if (substr(line, 1, length(tree)+1) == tree "/") line=substr(line, length(tree)+2); print "dir:" line; next }
    {
      line=$0
      sub(/^vet: /, "", line)
      if (match(line, /^[^ ]+\.go:[0-9]+:[0-9]+: /)) {
        file=line
        sub(/:[0-9]+:[0-9]+: .*/, "", file)
        sub(/^\.\//, "", file)
        if (substr(file, 1, length(tree)+1) == tree "/") file=substr(file, length(tree)+2)
        dir=file
        sub(/\/[^\/]*$/, "", dir)
        if (dir != "" && dir != file) print "dir:" dir
      }
    }
  ' "$file" | sort -u
}
build_packets=$(packets "$build_out")
vet_packets=$(packets "$vet_out")
all_packets=$(printf '%s\n%s\n' "$build_packets" "$vet_packets" | sed '/^$/d' | sort -u)

tail_phase() { # <name> <rc> <class> <file>
  local name=$1 rc=$2 class=$3 file=$4 lines
  lines=$(wc -l <"$file" 2>/dev/null || echo 0)
  echo "--- $name rc=$rc class=$class lines=$lines (tail 40) ---"
  tail -40 "$file" 2>/dev/null || true
}

echo "MERGE_GATE_TREE=$tree"
echo "MERGE_GATE_BUILD_RC=$build_rc"
echo "MERGE_GATE_BUILD_CLASS=$build_class"
vet_rc_out=$vet_rc
[ -n "$vet_skipped" ] && vet_rc_out=skipped
echo "MERGE_GATE_VET_RC=$vet_rc_out"
echo "MERGE_GATE_VET_CLASS=$vet_class"
[ -n "$vet_skipped" ] && echo "MERGE_GATE_VET_SKIPPED=$vet_skipped"
echo "MERGE_GATE_RED_PACKETS:"
if [ -n "$all_packets" ]; then
  printf '%s\n' "$all_packets" | sed 's/^/RED_PACKET: /'
else
  echo "(none)"
fi
tail_phase "go build ./..." "$build_rc" "$build_class" "$build_out"
tail_phase "go vet ./..." "$vet_rc" "$vet_class" "$vet_out"

if [ "$build_class" = RED ] || [ "$vet_class" = RED ]; then
  echo "MERGE_GATE=RED"
  exit 1
fi
if [ "$build_class" = UNKNOWN ] || [ "$vet_class" = UNKNOWN ]; then
  echo "MERGE_GATE=UNKNOWN"
  echo "MERGE_GATE_CLASS=environment"
  exit 2
fi
echo "MERGE_GATE=PASS"
exit 0
