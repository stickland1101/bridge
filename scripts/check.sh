#!/usr/bin/env bash
# check.sh - single zero-dependency check entry for the bridge repository.
#
# One entry point for lane / merge smoke checks. New checks are SHADOW by
# default: they are recorded in the JSON report but do not change the exit code.
# --strict gates on a *new* red, using scripts/check-baseline.json as the
# incremental ratchet for pre-existing reds.
#
# Profiles:
#   lane   : whole-tree Go build+vet, affected Go tests, affected race packages,
#            changed-module Python checks. This is the per-lane pre-push smoke.
#   merge  : same whole-tree gate, all packages listed in
#            scripts/check-race-packages.txt, affected tests. Used before a
#            merge batch lands on beta.
#   nightly: NOT IMPLEMENTED in this batch. Emits an explicit UNKNOWN case
#            (never a fake PASS); lane+merge are the implemented tiers.
#
# Whole-tree reuse/merge order: if scripts/merge-gate.sh exists (the 7464
# whole-tree build+vet gate) this script CALLS it instead of defining a second
# build/vet gate. Until that branch lands, the equivalent commands
# `go build ./...` then `go vet ./...` run inline and the report records
# source=inline. The merge order is: 7464 merge-gate first, then this entry
# delegates to it without changing its payload.
#
# Output: one JSON report (schema bridge.check.report.v1) plus optional JUnit.
# Every case has name / module / PASS-FAIL-UNKNOWN / duration_ms / pointer.
# A pointer is the per-case log file under the artifact directory.
#
# Usage: scripts/check.sh [options]
#   --profile lane|merge|nightly   default: lane
#   --strict                       gate (default: shadow, rc stays 0 on red)
#   --shadow                       force shadow
#   --json PATH|-                 JSON report (default: <artifact>/report.json)
#   --junit PATH                  optional JUnit XML
#   --base REF                    diff base (default: origin/beta, beta, ...)
#   --timeout DURATION            Go test timeout (default: 0 = unlimited)
#   --full                        force full Go test set (skip derivation)
#   --no-race                     skip race checks (recorded in metadata)
#   --artifact-dir DIR            logs/report directory
#   --write-baseline PATH         record current reds as the ratchet baseline
#   -C DIR                        repository root
#   -h|--help
#
# Baseline expiry: scripts/check-baseline.json carries review_after; after that
# date the report marks baseline.expired=true (a warning, not a silent pass).
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROFILE=lane
STRICT=0
SHADOW_FORCED=0
JSON_OUT=""
JUNIT_OUT=""
BASE_REF=""
TIMEOUT="0"
FULL=0
NO_RACE=0
ARTIFACT_DIR=""
WRITE_BASELINE=""

usage() { sed -n '2,60p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

while [ $# -gt 0 ]; do
  case "$1" in
    --profile) PROFILE="${2:-}"; shift 2 ;;
    --profile=*) PROFILE="${1#*=}"; shift ;;
    --strict) STRICT=1; shift ;;
    --shadow) SHADOW_FORCED=1; shift ;;
    --json) JSON_OUT="${2:-}"; shift 2 ;;
    --json=*) JSON_OUT="${1#*=}"; shift ;;
    --junit) JUNIT_OUT="${2:-}"; shift 2 ;;
    --junit=*) JUNIT_OUT="${1#*=}"; shift ;;
    --base) BASE_REF="${2:-}"; shift 2 ;;
    --base=*) BASE_REF="${1#*=}"; shift ;;
    --timeout) TIMEOUT="${2:-0}"; shift 2 ;;
    --timeout=*) TIMEOUT="${1#*=}"; shift ;;
    --full) FULL=1; shift ;;
    --no-race) NO_RACE=1; shift ;;
    --artifact-dir) ARTIFACT_DIR="${2:-}"; shift 2 ;;
    --artifact-dir=*) ARTIFACT_DIR="${1#*=}"; shift ;;
    --write-baseline) WRITE_BASELINE="${2:-}"; shift 2 ;;
    --write-baseline=*) WRITE_BASELINE="${1#*=}"; shift ;;
    -C) ROOT="${2:-}"; shift 2 ;;
    -C*) ROOT="${1#-C}"; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "check.sh: unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

case "$PROFILE" in lane|merge|nightly) ;; *) echo "check.sh: bad --profile '$PROFILE' (lane|merge|nightly)" >&2; exit 2 ;; esac
[ -d "$ROOT" ] || { echo "check.sh: repo root not found: $ROOT" >&2; exit 2; }
ROOT="$(cd "$ROOT" && pwd)"
cd "$ROOT" || exit 2

if [ "$STRICT" -eq 1 ] && [ "$SHADOW_FORCED" -eq 1 ]; then
  echo "check.sh: --strict and --shadow are mutually exclusive" >&2
  exit 2
fi
SHADOW=1
[ "$STRICT" -eq 1 ] && SHADOW=0
MODE=shadow
[ "$SHADOW" -eq 0 ] && MODE=strict

RUN_ID="$(date -u +%Y%m%dT%H%M%SZ)-$$"
START_MS=$(date +%s%3N)
STARTED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
ARTIFACT_DIR="${ARTIFACT_DIR:-${TMPDIR:-/tmp}/bridge-check/$RUN_ID}"
mkdir -p "$ARTIFACT_DIR/logs" || exit 2
CASES="$ARTIFACT_DIR/cases.tsv"
META="$ARTIFACT_DIR/meta.tsv"
: >"$CASES"
: >"$META"

san() { printf '%s' "$1" | tr '\t\r\n' '   ' | cut -c1-4000; }
meta() { printf '%s\t%s\n' "$1" "$(san "$2")" >>"$META"; }

meta run_id "$RUN_ID"
meta lane_id "${LANE_ID:-${BRIDGE_LANE_ID:-}}"
meta trace "${BRIDGE_TRACE_ID:-}"
meta profile "$PROFILE"
meta mode "$MODE"
meta strict "$STRICT"
meta shadow "$SHADOW"
meta repo_root "$ROOT"
meta repo_branch "$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo '')"
meta repo_commit "$(git rev-parse HEAD 2>/dev/null || echo '')"
meta repo_dirty "$( [ -n "$(git status --porcelain 2>/dev/null)" ] && echo true || echo false )"
meta repo_remote "$(git config --get remote.origin.url 2>/dev/null || echo '')"
meta artifact_dir "$ARTIFACT_DIR"
meta started_at "$STARTED_AT"
meta timeout_go_test "$TIMEOUT"
if [ "$TIMEOUT" = "0" ]; then
  meta timeout_source "default 0 = unlimited (go test -timeout 0); override with --timeout"
else
  meta timeout_source "explicit --timeout $TIMEOUT"
fi
meta go_version "$(go version 2>/dev/null || echo '')"
meta python_version "$(python3 --version 2>&1 || echo '')"
meta ruff_version "$(command -v ruff >/dev/null 2>&1 && ruff --version 2>&1 | head -1 || true)"
meta pytest_version "$(python3 -m pytest --version 2>&1 | head -1 || echo '')"
meta git_version "$(git --version 2>/dev/null || echo '')"
meta gcc_version "$(gcc --version 2>/dev/null | head -1 || echo '')"
meta merge_gate_present "$( [ -f scripts/merge-gate.sh ] && echo true || echo false )"
meta no_race "$NO_RACE"

# Ingest alignment: the A-lane branch is looked up, never assumed.
INGEST_REF="fix/check-tracking-db-20261221"
INGEST_HEAD=""
if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  INGEST_HEAD="$(git ls-remote origin "refs/heads/$INGEST_REF" 2>/dev/null | awk '{print $1}' | head -1)"
fi
meta ingest_ref "$INGEST_REF"
meta ingest_head "$INGEST_HEAD"
if [ -n "$INGEST_HEAD" ]; then
  meta ingest_note "branch published at run time; fields follow the task spec until it can be read (head recorded, no cross-checkout mutation)"
else
  meta ingest_note "A-lane branch not published on origin at run time; schema follows the task spec + lane_notify fields (lane_id/kind/branch/commit/marker/summary/trace). Re-check before ingest."
fi

record_case() { # name module status duration_ms rc log command detail
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
    "$1" "$2" "$3" "$4" "$5" "$6" "$(san "$7")" "$(san "$8")" >>"$CASES"
}

note_case() { # name module status detail [rc]
  local name="$1" module="$2" status="$3" detail="$4" rc="${5:-0}"
  local log="$ARTIFACT_DIR/logs/$(printf '%s-%s' "$name" "$module" | tr '/: ' '___').log"
  printf '%s\n' "$detail" >"$log"
  [ "$status" = PASS ] && rc=0
  [ "$status" = FAIL ] && rc=1
  [ "$status" = UNKNOWN ] && rc="${5:-2}"
  record_case "$name" "$module" "$status" 0 "$rc" "$log" "" "$detail"
}

run_case() { # name module logname command...
  local name="$1" module="$2" logname="$3"
  shift 3
  local log="$ARTIFACT_DIR/logs/$logname.log"
  local t0 t1 rc=0 status=PASS
  t0=$(date +%s%3N)
  "$@" >"$log" 2>&1 || rc=$?
  t1=$(date +%s%3N)
  [ "$rc" -ne 0 ] && status=FAIL
  record_case "$name" "$module" "$status" "$((t1 - t0))" "$rc" "$log" "$*" ""
}

# ---------------------------------------------------------------------------
# nightly placeholder: explicit UNKNOWN, never a fake PASS
# ---------------------------------------------------------------------------
if [ "$PROFILE" = nightly ]; then
  note_case nightly-profile "" UNKNOWN \
    "nightly tier is a spec placeholder in this batch; lane+merge are implemented. Explicit UNKNOWN, no fake PASS."
fi

# ---------------------------------------------------------------------------
# toolchain gate
# ---------------------------------------------------------------------------
HAVE_GO=0
if command -v go >/dev/null 2>&1; then HAVE_GO=1; fi
HAVE_PY=0
if command -v python3 >/dev/null 2>&1; then HAVE_PY=1; fi

if [ "$PROFILE" != nightly ]; then
  if [ "$HAVE_GO" -eq 0 ]; then
    note_case go-build "./..." UNKNOWN "go toolchain not found in PATH (environment UNKNOWN, not PASS)"
    note_case go-vet "./..." UNKNOWN "go toolchain not found in PATH (environment UNKNOWN, not PASS)"
    note_case go-test affected UNKNOWN "go toolchain not found in PATH (environment UNKNOWN, not PASS)"
  else
    # Whole tree: delegate to the 7464 gate when present, else equivalent inline.
    if [ -f scripts/merge-gate.sh ]; then
      log="$ARTIFACT_DIR/logs/go-whole-tree.log"
      t0=$(date +%s%3N)
      rc=0
      bash scripts/merge-gate.sh -C "$ROOT" >"$log" 2>&1 || rc=$?
      t1=$(date +%s%3N)
      status=PASS
      if [ "$rc" -ne 0 ]; then
        if grep -q 'MERGE_GATE=UNKNOWN' "$log"; then status=UNKNOWN; else status=FAIL; fi
      fi
      record_case go-whole-tree "./..." "$status" "$((t1 - t0))" "$rc" "$log" \
        "bash scripts/merge-gate.sh -C $ROOT" "reused 7464 whole-tree gate (build+vet)"
    else
      run_case go-build "./..." go-build go build ./...
      run_case go-vet "./..." go-vet go vet ./...
    fi
  fi
fi

# ---------------------------------------------------------------------------
# changed files / affected packages
# ---------------------------------------------------------------------------
CHANGED="$ARTIFACT_DIR/changed-files.txt"
: >"$CHANGED"
AFFECTED_MODE=full-fallback
AFFECTED_REASON="not evaluated"
BASE_REF_USED=""
BASE_COMMIT=""
MERGE_BASE=""
if [ "$PROFILE" != nightly ]; then
  if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    AFFECTED_REASON="not a git repository: cannot derive changed packages; full fallback"
  else
    if [ -n "$BASE_REF" ]; then
      BASE_REF_USED="$BASE_REF"
    else
      for ref in origin/beta beta origin/main main; do
        if git rev-parse --verify "$ref" >/dev/null 2>&1; then BASE_REF_USED="$ref"; break; fi
      done
    fi
    if [ -z "$BASE_REF_USED" ]; then
      AFFECTED_REASON="no diff base found (origin/beta, beta, origin/main, main): full fallback"
    elif ! BASE_COMMIT="$(git rev-parse "$BASE_REF_USED" 2>/dev/null)"; then
      AFFECTED_REASON="diff base '$BASE_REF_USED' does not resolve: full fallback"
    elif ! MERGE_BASE="$(git merge-base "$BASE_COMMIT" HEAD 2>/dev/null)"; then
      AFFECTED_REASON="no merge-base with '$BASE_REF_USED': full fallback"
    else
      {
        git diff --name-only --diff-filter=ACMRTD "$MERGE_BASE" 2>/dev/null
        git ls-files --others --exclude-standard 2>/dev/null
      } | sed '/^$/d' | sort -u >"$CHANGED"
      AFFECTED_MODE=changed
      AFFECTED_REASON="derived from $(wc -l <"$CHANGED" | tr -d ' ') changed files vs $BASE_REF_USED ($MERGE_BASE)"
    fi
  fi
  meta base_ref "$BASE_REF_USED"
  meta base_commit "$BASE_COMMIT"
  meta merge_base "$MERGE_BASE"
  meta changed_files "$(wc -l <"$CHANGED" | tr -d ' ')"

  if [ "$FULL" -eq 1 ]; then
    AFFECTED_MODE=full-forced
    AFFECTED_REASON="--full forced the full Go test set"
  elif [ "$AFFECTED_MODE" = changed ]; then
    while IFS= read -r f; do
      case "$f" in
        go.mod|go.sum|*/testdata/*|*.sql|*.tmpl|*.golden)
          AFFECTED_MODE=full-fallback
          AFFECTED_REASON="Go-affecting non-Go change '$f': full fallback"
          break ;;
        cmd/*|internal/*|test/*|deploy/*)
          case "$f" in *.go) ;; *)
            AFFECTED_MODE=full-fallback
            AFFECTED_REASON="non-Go change under a Go tree '$f': full fallback"
            break ;;
          esac ;;
      esac
    done <"$CHANGED"
  fi

  AFFECTED_PKGS=""
  if [ "$PROFILE" != nightly ] && [ "$HAVE_GO" -eq 1 ] && [ "$AFFECTED_MODE" = changed ]; then
    dirs="$(sed -n 's#^\(.*\)/[^/]*\.go$#\1#p; s#^\([^/]*\.go\)$#.#p' "$CHANGED" | sort -u)"
    pkgs=""
    while IFS= read -r d; do
      [ -n "$d" ] || continue
      if p="$(go list -f '{{.ImportPath}}' "./$d" 2>/dev/null)"; then
        pkgs="$pkgs$p
"
      else
        AFFECTED_MODE=full-fallback
        AFFECTED_REASON="go list failed for changed dir '$d': full fallback"
        break
      fi
    done <<<"$dirs"
    if [ "$AFFECTED_MODE" = changed ]; then
      AFFECTED_PKGS="$(printf '%s' "$pkgs" | sed '/^$/d' | sort -u)"
    fi
  fi
  meta affected_mode "$AFFECTED_MODE"
  meta affected_reason "$AFFECTED_REASON"
  meta affected_packages "$(printf '%s' "${AFFECTED_PKGS:-}" | tr '\n' ',')"

  # -------------------------------------------------------------------------
  # affected Go tests
  # -------------------------------------------------------------------------
  if [ "$HAVE_GO" -eq 1 ]; then
    case "$AFFECTED_MODE" in
      changed)
        if [ -n "${AFFECTED_PKGS:-}" ]; then
          # shellcheck disable=SC2086
          run_case go-test affected go-test go test -count=1 -timeout "$TIMEOUT" $AFFECTED_PKGS
        else
          note_case go-test affected PASS "no changed Go packages (changed files: $(wc -l <"$CHANGED" | tr -d ' ')); nothing to run"
        fi ;;
      *)
        run_case go-test affected go-test go test -count=1 -timeout "$TIMEOUT" ./... ;;
    esac
  fi

  # -------------------------------------------------------------------------
  # race packages (manifest is the single source, not an inline list)
  # -------------------------------------------------------------------------
  RACE_MANIFEST="$ROOT/scripts/check-race-packages.txt"
  RACE_PKGS=()
  if [ -f "$RACE_MANIFEST" ]; then
    while IFS= read -r line; do
      line="${line%%#*}"
      line="$(printf '%s' "$line" | tr -d '[:space:]')"
      [ -n "$line" ] && RACE_PKGS+=("$line")
    done <"$RACE_MANIFEST"
  fi
  meta race_manifest "$RACE_MANIFEST"
  meta race_manifest_count "${#RACE_PKGS[@]}"
  if [ "$NO_RACE" -eq 0 ] && [ "$HAVE_GO" -eq 1 ] && [ "$PROFILE" != nightly ]; then
    RACE_RUN=()
    if [ "$PROFILE" = merge ]; then
      RACE_RUN=("${RACE_PKGS[@]}")
    elif [ "$AFFECTED_MODE" != changed ]; then
      RACE_RUN=("${RACE_PKGS[@]}")
    else
      for p in "${RACE_PKGS[@]}"; do
        hit=0
        while IFS= read -r a; do
          [ -n "$a" ] || continue
          if [ "$a" = "$p" ] || [ "${a#"$p"/}" != "$a" ]; then hit=1; break; fi
        done <<<"${AFFECTED_PKGS:-}"
        [ "$hit" -eq 1 ] && RACE_RUN+=("$p")
      done
    fi
    if [ "${#RACE_RUN[@]}" -eq 0 ]; then
      note_case go-race-selection manifest PASS "no affected package from the ${#RACE_PKGS[@]}-entry race manifest; nothing to run"
    fi
    for p in "${RACE_RUN[@]}"; do
      if ! go list "./$p" >/dev/null 2>&1; then
        note_case "go-race" "$p" UNKNOWN "manifest entry '$p' is not a package in this tree (stale manifest, not a code red)"
        continue
      fi
      log="$ARTIFACT_DIR/logs/go-race-${p//\//_}.log"
      t0=$(date +%s%3N); rc=0
      go test -race -count=1 -timeout "$TIMEOUT" "./$p" >"$log" 2>&1 || rc=$?
      t1=$(date +%s%3N)
      status=PASS; [ "$rc" -ne 0 ] && status=FAIL
      if [ "$rc" -ne 0 ] && grep -Eq 'requires cgo|C compiler|gcc.*(not found|No such)|cgo: exec' "$log"; then
        status=UNKNOWN
      fi
      record_case go-race "$p" "$status" "$((t1 - t0))" "$rc" "$log" "go test -race -count=1 -timeout $TIMEOUT ./$p" ""
    done
  fi

  # -------------------------------------------------------------------------
  # Python: bridge has Python, so changed modules get ruff/pytest. Missing
  # tools are environment UNKNOWN, never PASS. No cross-repo edits.
  # -------------------------------------------------------------------------
  PY_CHANGED="$ARTIFACT_DIR/changed-python.txt"
  grep -E '\.py$' "$CHANGED" 2>/dev/null | sort -u >"$PY_CHANGED" || true
  if [ "$HAVE_PY" -eq 0 ]; then
    note_case python-changed changed-python UNKNOWN "python3 not found in PATH (environment UNKNOWN)"
  elif [ ! -s "$PY_CHANGED" ]; then
    note_case python-changed changed-python PASS "no changed Python modules; ruff/pytest not applicable"
  else
    if command -v ruff >/dev/null 2>&1; then
      # shellcheck disable=SC2046
      run_case python-ruff changed-python python-ruff ruff check $(cat "$PY_CHANGED")
    else
      note_case python-ruff changed-python UNKNOWN "ruff not installed (zero-dependency batch: existing tools only; environment UNKNOWN, not code red)"
    fi
    if python3 -m pytest --version >/dev/null 2>&1; then
      TEST_FILES=""
      while IFS= read -r f; do
        stem="$(basename "$f" .py)"
        dir="$(dirname "$f")"
        cands=""
        case "$f" in
          tests/test_*.py) cands="$f" ;;
          tests/*.py|scripts/*.py|deploy/*.py)
            cands="tests/test_$stem.py scripts/test_$stem.py deploy/test_$stem.py $dir/test_$stem.py" ;;
          *) cands="tests/test_$stem.py scripts/test_$stem.py deploy/test_$stem.py" ;;
        esac
        for c in $cands; do
          [ -f "$c" ] && TEST_FILES="$TEST_FILES$c
"
        done
      done <"$PY_CHANGED"
      TEST_FILES="$(printf '%s' "$TEST_FILES" | sed '/^$/d' | sort -u)"
      if [ -n "$TEST_FILES" ]; then
        # shellcheck disable=SC2086
        run_case python-pytest changed-python python-pytest python3 -m pytest -q $TEST_FILES
      else
        note_case python-pytest changed-python UNKNOWN "no pytest file mapped for changed modules: $(tr '\n' ' ' <"$PY_CHANGED")"
      fi
    else
      note_case python-pytest changed-python UNKNOWN "pytest not installed (environment UNKNOWN)"
    fi
  fi
fi

# ---------------------------------------------------------------------------
# report
# ---------------------------------------------------------------------------
END_MS=$(date +%s%3N)
meta finished_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
meta duration_ms "$((END_MS - START_MS))"
[ -n "$JSON_OUT" ] || JSON_OUT="$ARTIFACT_DIR/report.json"
REPORT_ARGS=(--cases "$CASES" --meta "$META" --json "$JSON_OUT")
[ -n "$JUNIT_OUT" ] && REPORT_ARGS+=(--junit "$JUNIT_OUT")
[ -n "$WRITE_BASELINE" ] && REPORT_ARGS+=(--write-baseline "$WRITE_BASELINE")
python3 "$SELF_DIR/check_report.py" "${REPORT_ARGS[@]}"
RC=$?
echo "check.sh: profile=$PROFILE mode=$MODE rc=$RC report=$JSON_OUT artifacts=$ARTIFACT_DIR" >&2
exit "$RC"
