#!/usr/bin/env bash
# jscpd baseline shadow gate.
#
# Detection is done by jscpd (pinned, see REQUIRED_JSCPD_VERSION); this wrapper
# owns only the baseline policy:
#   - baseline fingerprints are jscpd's own (file pair + matched content, so
#     line-number shifts do not go red),
#   - shadow mode records new clones but exits 0,
#   - --strict exits 1 when new clones exist, 3 when the result is UNKNOWN
#     (no baseline), 0 otherwise,
#   - --update-baseline refreshes the baseline (review before running: it
#     accepts every current clone as baselined) and stamps owner/review dates.
#
# Usage:
#   scripts/jscpd-shadow.sh                 # shadow check (default)
#   scripts/jscpd-shadow.sh --strict        # blocking check
#   scripts/jscpd-shadow.sh --update-baseline
#   scripts/jscpd-shadow.sh --scan          # detection only, no baseline
#
# Environment overrides (used by scripts/jscpd-shadow-selftest.sh):
#   JSCPD_BIN, JSCPD_ROOT, JSCPD_CONFIG, JSCPD_BASELINE, JSCPD_OUT,
#   JSCPD_BASELINE_OWNER, JSCPD_BASELINE_REVIEW_DAYS, JSCPD_ALLOW_VERSION=1.
#
# Result JSON: $JSCPD_OUT/jscpd-shadow-run.json (schema jscpd-shadow-check/v1).
set -euo pipefail

REQUIRED_JSCPD_VERSION="5.4.4"
SELF_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=${JSCPD_ROOT:-$(cd -- "$SELF_DIR/.." && pwd)}
CONFIG=${JSCPD_CONFIG:-$ROOT/.jscpd.json}
BASELINE=${JSCPD_BASELINE:-$ROOT/scripts/jscpd-baseline.json}
JSCPD_BIN=${JSCPD_BIN:-jscpd}
OWNER=${JSCPD_BASELINE_OWNER:-bridge-duplicate-lane}
REVIEW_DAYS=${JSCPD_BASELINE_REVIEW_DAYS:-90}

ACTION=check
STRICT=0
OUT=${JSCPD_OUT:-}

usage() {
  sed -n '2,30p' "$0" | sed 's/^# \{0,1\}//'
}

die() {
  echo "jscpd-shadow: $*" >&2
  exit 2
}

while (($#)); do
  case "$1" in
    --strict) STRICT=1 ;;
    --shadow) STRICT=0 ;;
    --update-baseline) ACTION=update ;;
    --scan) ACTION=scan ;;
    --out)
      OUT=${2:?--out needs a directory}
      shift
      ;;
    --baseline)
      BASELINE=${2:?--baseline needs a file}
      shift
      ;;
    --config)
      CONFIG=${2:?--config needs a file}
      shift
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      echo "jscpd-shadow: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
  shift
done

[[ -f "$CONFIG" ]] || die "config not found: $CONFIG"
command -v "$JSCPD_BIN" >/dev/null 2>&1 || die "jscpd not found: $JSCPD_BIN (install jscpd@$REQUIRED_JSCPD_VERSION or set JSCPD_BIN)"

JSCPD_VERSION_LINE=$("$JSCPD_BIN" --version 2>/dev/null | head -1)
if [[ "$JSCPD_VERSION_LINE" != *"$REQUIRED_JSCPD_VERSION"* ]]; then
  if [[ "${JSCPD_ALLOW_VERSION:-0}" != "1" ]]; then
    die "jscpd version mismatch: got '$JSCPD_VERSION_LINE', want $REQUIRED_JSCPD_VERSION (set JSCPD_ALLOW_VERSION=1 to override)"
  fi
  echo "jscpd-shadow: WARN version mismatch: got '$JSCPD_VERSION_LINE', want $REQUIRED_JSCPD_VERSION" >&2
fi

OUT=${OUT:-${TMPDIR:-/tmp}/jscpd-shadow-$(date -u +%Y%m%dT%H%M%SZ)-$$}
mkdir -p "$OUT"
cd "$ROOT"

START_NS=$(date +%s%N)
STARTED_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
MIN_TOKENS=$(jq -r '.minTokens // 50' "$CONFIG")
MIN_LINES=$(jq -r '.minLines // 5' "$CONFIG")

run_jscpd() {
  local log="$OUT/jscpd.log"
  set +e
  "$JSCPD_BIN" . -c "$CONFIG" -r json,sarif -o "$OUT" "$@" >"$log" 2>&1
  local rc=$?
  set -e
  cat "$log"
  return "$rc"
}

json_report="$OUT/jscpd-report.json"
sarif_report="$OUT/jscpd-report.sarif"

baseline_present=0
baseline_count=0
baseline_reviewed=""
baseline_expires=""
baseline_expired=false
tmp_base=""
jscpd_rc=0
case_status="PASS"
blocking=false
added=0
removed=0

cleanup() {
  [[ -n "$tmp_base" && -f "$tmp_base" ]] && rm -f "$tmp_base"
  return 0
}
trap cleanup EXIT

if [[ -f "$BASELINE" ]]; then
  baseline_present=1
  baseline_count=$(jq -r '.fingerprints | length' "$BASELINE")
  baseline_reviewed=$(jq -r '._meta.reviewed_at // ""' "$BASELINE")
  baseline_expires=$(jq -r '._meta.expires_at // ""' "$BASELINE")
  if [[ -n "$baseline_expires" && "$baseline_expires" < "$(date -u +%F)" ]]; then
    baseline_expired=true
    echo "jscpd-shadow: WARN baseline expired on $baseline_expires (owner: $OWNER); review and update it" >&2
  fi
fi

case "$ACTION" in
  scan)
    set +e
    run_jscpd || jscpd_rc=$?
    set -e
    ;;
  update)
    mkdir -p "$(dirname -- "$BASELINE")"
    tmp_base=$(mktemp "${TMPDIR:-/tmp}/jscpd-baseline.XXXXXX")
    if ((baseline_present)); then
      jq '{version: (.version // 2), fingerprints: (.fingerprints // {})}' "$BASELINE" >"$tmp_base"
    else
      printf '{"version":2,"fingerprints":{}}\n' >"$tmp_base"
    fi
    old_fp=$(mktemp "${TMPDIR:-/tmp}/jscpd-old-fp.XXXXXX")
    jq '.fingerprints // {}' "$tmp_base" >"$old_fp"
    set +e
    run_jscpd --baseline "$tmp_base" --update-baseline || jscpd_rc=$?
    set -e
    if ((jscpd_rc == 0)); then
      added=$(jq -n --slurpfile old "$old_fp" --slurpfile new "$tmp_base" '([$new[0].fingerprints | keys[]] - [$old[0] | keys[]]) | length')
      removed=$(jq -n --slurpfile old "$old_fp" --slurpfile new "$tmp_base" '([$old[0] | keys[]] - [$new[0].fingerprints | keys[]]) | length')
      rm -f "$old_fp"
      today=$(date -u +%F)
      expires=$(date -u -d "+$REVIEW_DAYS days" +%F)
      jq \
        --arg owner "$OWNER" \
        --arg reviewed "$today" \
        --arg expires "$expires" \
        --arg tool "jscpd $REQUIRED_JSCPD_VERSION" \
        '{
          version: (.version // 2),
          fingerprints: (.fingerprints // {}),
          _meta: {
            schema: "jscpd-shadow-baseline-meta/v1",
            tool: $tool,
            owner: $owner,
            reviewed_at: $reviewed,
            expires_at: $expires,
            update_command: "scripts/jscpd-shadow.sh --update-baseline",
            check_command: "scripts/jscpd-shadow.sh [--strict]",
            fingerprint: "jscpd clone fingerprint: file pair + matched content; line-number shifts keep it stable (covered by scripts/jscpd-shadow-selftest.sh)",
            note: "Updating accepts every current clone as baselined. Review the listed new clones before refreshing."
          }
        }' "$tmp_base" >"$BASELINE.tmp.$$"
      mv "$BASELINE.tmp.$$" "$BASELINE"
      baseline_present=1
      baseline_count=$(jq '.fingerprints | length' "$BASELINE")
      baseline_reviewed=$(jq -r '._meta.reviewed_at' "$BASELINE")
      baseline_expires=$(jq -r '._meta.expires_at' "$BASELINE")
    fi
    ;;
  check)
    if ((baseline_present)); then
      tmp_base=$(mktemp "${TMPDIR:-/tmp}/jscpd-baseline.XXXXXX")
      jq '{version: (.version // 2), fingerprints: (.fingerprints // {})}' "$BASELINE" >"$tmp_base"
      set +e
      run_jscpd --baseline "$tmp_base" --new-only || jscpd_rc=$?
      set -e
    else
      echo "jscpd-shadow: WARN no baseline at $BASELINE; result is UNKNOWN" >&2
      set +e
      run_jscpd || jscpd_rc=$?
      set -e
      case_status="UNKNOWN"
    fi
    ;;
esac

if ((jscpd_rc != 0)); then
  echo "jscpd-shadow: jscpd failed with rc=$jscpd_rc" >&2
  exit 2
fi

total=0
new_clones=0
duplicated_lines=0
duplicated_tokens=0
percentage=0
sources=0
if [[ -s "$json_report" ]]; then
  total=$(jq -r '.statistics.total.clones // 0' "$json_report")
  new_clones=$(jq -r '.statistics.total.newClones // 0' "$json_report")
  duplicated_lines=$(jq -r '.statistics.total.duplicatedLines // 0' "$json_report")
  duplicated_tokens=$(jq -r '.statistics.total.duplicatedTokens // 0' "$json_report")
  percentage=$(jq -r '.statistics.total.percentage // 0' "$json_report")
  sources=$(jq -r '.statistics.total.sources // 0' "$json_report")
fi

if [[ "$ACTION" == "check" ]]; then
  if ((baseline_present)); then
    fail_count=$new_clones
    unknown_count=0
  else
    fail_count=0
    unknown_count=$total
  fi
  pass_count=$((total - fail_count - unknown_count))
  ((pass_count < 0)) && pass_count=0
  ((STRICT)) && blocking=true

  if [[ -s "$sarif_report" ]]; then
    jq '[.runs[0].results[]? | {
      fingerprint: (.partialFingerprints["jscpdCloneHash/v1"] // .properties.clone_hash // "unknown"),
      content_hash: (.properties.clone_hash // ""),
      format: ((.ruleId // "jscpd/unknown") | sub("^jscpd/"; "") | sub("-code$"; "")),
      kind: (if (.ruleId // "") == "jscpd/renamed-code" then "renamed" elif (.ruleId // "") == "jscpd/duplicate-code" then "exact" else ((.ruleId // "unknown") | sub("^jscpd/"; "")) end),
      tokens: (.properties.token_count // 0),
      files: ([.locations[], .relatedLocations[]] | map({
        path: .physicalLocation.artifactLocation.uri,
        start: .physicalLocation.region.startLine,
        end: .physicalLocation.region.endLine
      }))
    }]' "$sarif_report" >"$OUT/cases.raw.json"
  else
    printf '[]\n' >"$OUT/cases.raw.json"
  fi

  status="$case_status"
  if ((baseline_present)); then
    status="FAIL"
  fi
  jq --arg status "$status" --argjson blocking "$blocking" '
    to_entries | map(.value + {
      case_id: ("jscpd-" + (.value.fingerprint | tostring) + "-" + (.key | tostring)),
      status: $status,
      blocking: ($blocking and $status == "FAIL")
    })' "$OUT/cases.raw.json" >"$OUT/cases.json"

  while IFS=$'\t' read -r fp kind tokens a as ae b bs be; do
    printf 'NEW %s:%s-%s <-> %s:%s-%s kind=%s tokens=%s fp=%s\n' \
      "$a" "$as" "$ae" "$b" "$bs" "$be" "$kind" "$tokens" "$fp"
  done < <(jq -r '.[] | select(.status != "PASS") | [.fingerprint, .kind, .tokens, .files[0].path, .files[0].start, .files[0].end, .files[1].path, .files[1].start, .files[1].end] | @tsv' "$OUT/cases.json")

  END_NS=$(date +%s%N)
  DURATION_MS=$(( (END_NS - START_NS) / 1000000 ))
  mode="shadow"
  ((STRICT)) && mode="strict"
  if ((STRICT)); then
    if ((fail_count > 0)); then
      rc=1
    elif ((unknown_count > 0)); then
      rc=3
    else
      rc=0
    fi
  else
    rc=0
  fi
  jq -n \
    --arg mode "$mode" \
    --arg started "$STARTED_AT" \
    --argjson duration "$DURATION_MS" \
    --argjson rc "$rc" \
    --argjson blocking "$blocking" \
    --argjson minTokens "$MIN_TOKENS" \
    --argjson minLines "$MIN_LINES" \
    --arg baseline "$BASELINE" \
    --argjson baselinePresent "$baseline_present" \
    --argjson baselineCount "$baseline_count" \
    --arg baselineReviewed "$baseline_reviewed" \
    --arg baselineExpires "$baseline_expires" \
    --argjson baselineExpired "$baseline_expired" \
    --arg tool "$JSCPD_VERSION_LINE" \
    --argjson total "$total" \
    --argjson pass "$pass_count" \
    --argjson fail "$fail_count" \
    --argjson unknown "$unknown_count" \
    --argjson newClones "$new_clones" \
    --argjson dupLines "$duplicated_lines" \
    --argjson dupTokens "$duplicated_tokens" \
    --argjson percentage "$percentage" \
    --argjson sources "$sources" \
    --slurpfile cases "$OUT/cases.json" \
    '{
      schema: "jscpd-shadow-check/v1",
      run: {
        tool: $tool,
        mode: $mode,
        blocking: $blocking,
        started_at: $started,
        duration_ms: $duration,
        rc: $rc,
        min_tokens: $minTokens,
        min_lines: $minLines,
        baseline: {
          path: $baseline,
          present: ($baselinePresent == 1),
          fingerprints: $baselineCount,
          reviewed_at: $baselineReviewed,
          expires_at: $baselineExpires,
          expired: $baselineExpired
        }
      },
      summary: {
        total: $total,
        PASS: $pass,
        FAIL: $fail,
        UNKNOWN: $unknown,
        new_clones: $newClones,
        duplicated_lines: $dupLines,
        duplicated_tokens: $dupTokens,
        percentage: $percentage,
        sources: $sources
      },
      cases: $cases[0]
    }' >"$OUT/jscpd-shadow-run.json"

  echo "jscpd-shadow: mode=$mode minTokens=$MIN_TOKENS minLines=$MIN_LINES baseline=$BASELINE fingerprints=$baseline_count"
  echo "jscpd-shadow: total=$total PASS=$pass_count FAIL=$fail_count UNKNOWN=$unknown_count"
  if ((STRICT)); then
    if ((rc == 0)); then
      echo "jscpd-shadow: STRICT PASS (no new clones)"
    elif ((rc == 1)); then
      echo "jscpd-shadow: STRICT FAIL ($fail_count new clone(s))"
    else
      echo "jscpd-shadow: STRICT UNKNOWN (no baseline); see $OUT/jscpd-shadow-run.json"
    fi
  else
    echo "jscpd-shadow: SHADOW: $fail_count new clone(s), not blocking (rc=0)"
  fi
  echo "jscpd-shadow: result $OUT/jscpd-shadow-run.json"
  exit "$rc"
fi

# scan / update: always 0 unless jscpd itself failed (handled above).
END_NS=$(date +%s%N)
DURATION_MS=$(( (END_NS - START_NS) / 1000000 ))
jq -n \
  --arg action "$ACTION" \
  --arg started "$STARTED_AT" \
  --argjson duration "$DURATION_MS" \
  --arg tool "$JSCPD_VERSION_LINE" \
  --argjson minTokens "$MIN_TOKENS" \
  --argjson minLines "$MIN_LINES" \
  --arg baseline "$BASELINE" \
  --argjson baselineCount "$baseline_count" \
  --arg baselineReviewed "$baseline_reviewed" \
  --arg baselineExpires "$baseline_expires" \
  --argjson added "$added" \
  --argjson removed "$removed" \
  --argjson total "$total" \
  --argjson dupLines "$duplicated_lines" \
  --argjson dupTokens "$duplicated_tokens" \
  --argjson percentage "$percentage" \
  --argjson sources "$sources" \
  '{
    schema: "jscpd-shadow-run/v1",
    run: {
      action: $action,
      tool: $tool,
      started_at: $started,
      duration_ms: $duration,
      rc: 0,
      min_tokens: $minTokens,
      min_lines: $minLines
    },
    baseline: {
      path: $baseline,
      fingerprints: $baselineCount,
      reviewed_at: $baselineReviewed,
      expires_at: $baselineExpires,
      added: $added,
      removed: $removed
    },
    summary: {
      total: $total,
      duplicated_lines: $dupLines,
      duplicated_tokens: $dupTokens,
      percentage: $percentage,
      sources: $sources
    }
  }' >"$OUT/jscpd-shadow-run.json"

echo "jscpd-shadow: action=$ACTION total=$total duplicatedLines=$duplicated_lines percentage=$percentage sources=$sources"
echo "jscpd-shadow: result $OUT/jscpd-shadow-run.json"
