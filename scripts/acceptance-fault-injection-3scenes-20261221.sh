#!/usr/bin/env bash
# Fault-injection acceptance, three scenes, single nightly entry.
#
# Reuses the existing acceptance forms instead of growing a second harness:
#   - overlay _test.go fixture like scripts/acceptance/zombie-freeze-20261221
#   - PASS/FAIL/UNKNOWN tri-state like scripts/coldstart-canary
#   - unified JSON (run/cases/conclusion) as ingested by
#     `bridge db check-ingest -format unified` (lane fix/check-tracking-db-20261221)
#
# Scenes (see the fixture for the exact assertions):
#   1 pool-all-dead   all backends unreachable/empty -> queue + resume, no fake
#                     OK, never cancelled
#   2 deploy-window   cred-broker down / capability_unavailable -> hold with
#                     backoff, no lease burn, no dropped session (6246)
#   3 broker-death    probe transient -> bounded backoff; deterministic classes
#                     are terminal
#
# Everything runs in a throw-away TMPDIR: fake unix sockets, loopback httptest
# backends and an overlay file. It never touches the production control plane,
# the real lease pool or the real bridge.db.
#
# Usage:
#   scripts/acceptance-fault-injection-3scenes-20261221.sh [REPO]
#       [--json PATH] [--artifact-dir DIR] [--timeout DUR] [--keep]
#
#   REPO            repository root (default: this script's parent tree)
#   --json PATH     unified JSON output (default: <artifact-dir>/fault-inject-3scenes.json)
#   --artifact-dir  where JSON + raw go-test log live (default: mktemp -d)
#   --timeout DUR   go test timeout (default: 180s)
#   --fixture PATH  override the overlay fixture (tri-state self-test)
#   --keep          keep the temporary work dir
#
# Exit codes: 0 all PASS, 1 any FAIL, 2 any UNKNOWN (UNKNOWN is never PASS).
set -uo pipefail

SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$SELF_DIR/.."
JSON_OUT=""
ARTIFACT_DIR=""
TIMEOUT="180s"
FIXTURE_OVERRIDE=""
KEEP=0

usage() { sed -n '2,44p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

while [ $# -gt 0 ]; do
  case "$1" in
    --json) JSON_OUT="${2:-}"; shift 2 ;;
    --json=*) JSON_OUT="${1#*=}"; shift ;;
    --artifact-dir) ARTIFACT_DIR="${2:-}"; shift 2 ;;
    --artifact-dir=*) ARTIFACT_DIR="${1#*=}"; shift ;;
    --timeout) TIMEOUT="${2:-}"; shift 2 ;;
    --timeout=*) TIMEOUT="${1#*=}"; shift ;;
    --fixture) FIXTURE_OVERRIDE="${2:-}"; shift 2 ;;
    --fixture=*) FIXTURE_OVERRIDE="${1#*=}"; shift ;;
    --keep) KEEP=1; shift ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "fault-inject: unknown argument: $1" >&2; usage >&2; exit 2 ;;
    *) ROOT="$1"; shift ;;
  esac
done
ROOT="$(cd "$ROOT" && pwd)"
if [ ! -d "$ROOT/.git" ] && ! git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1; then
  echo "fault-inject: not a git repository: $ROOT" >&2
  exit 2
fi
FIXTURE="${FIXTURE_OVERRIDE:-$ROOT/scripts/acceptance/fault-injection-3scenes-20261221/fault_inject_3scenes_test.go.fixture}"
[ -f "$FIXTURE" ] || { echo "fault-inject: fixture missing: $FIXTURE" >&2; exit 2; }
command -v go >/dev/null 2>&1 || { echo "fault-inject: go not found in PATH" >&2; exit 2; }
command -v python3 >/dev/null 2>&1 || { echo "fault-inject: python3 not found in PATH" >&2; exit 2; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/fault-inject-3scenes.XXXXXX")"
cleanup() { [ "$KEEP" -eq 1 ] || rm -rf "$WORK"; }
trap cleanup EXIT
[ -n "$ARTIFACT_DIR" ] || ARTIFACT_DIR="$WORK/artifacts"
mkdir -p "$ARTIFACT_DIR"
[ -n "$JSON_OUT" ] || JSON_OUT="$ARTIFACT_DIR/fault-inject-3scenes.json"
RAWLOG="$ARTIFACT_DIR/fault-inject-3scenes.go-test.log"
OVERLAY="$WORK/overlay.json"
TARGET="$ROOT/cmd/acp-remote/zz_fault_inject_3scenes_test.go"

python3 - "$FIXTURE" "$TARGET" "$OVERLAY" <<'PY'
import json, sys
fixture, target, out = sys.argv[1:4]
json.dump({"Replace": {target: fixture}}, open(out, "w"))
PY

HEAD="$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || echo unknown)"
BRANCH="$(git -C "$ROOT" symbolic-ref --short -q HEAD 2>/dev/null || echo detached)"
START_MS="$(python3 -c 'import time; print(int(time.time()*1000))')"
START_NS="$(date +%s%N)"
echo "repo=$ROOT head=$HEAD branch=$BRANCH"
echo "work=$WORK"

set +e
go test -json -overlay "$OVERLAY" ./cmd/acp-remote \
  -run '^TestAcceptanceFaultInject' -count=1 -timeout "$TIMEOUT" 2>&1 | tee "$RAWLOG"
RC=${PIPESTATUS[0]}
END_NS="$(date +%s%N)"
DUR_MS=$(( (END_NS - START_NS) / 1000000 ))
echo "go-test rc=$RC duration_ms=$DUR_MS raw=$RAWLOG"

set +e
python3 - "$RAWLOG" "$JSON_OUT" "$RC" "$DUR_MS" "$START_MS" "$HEAD" "$BRANCH" <<'PY'
import json, re, sys, time

raw_path, json_path, rc, dur_ms, start_ms, head, branch = sys.argv[1:8]
rc, dur_ms, start_ms = int(rc), int(dur_ms), int(start_ms)

# scene -> go test name prefix. Missing/skipped cases are UNKNOWN, not PASS.
SCENES = [
    ("scene1-pool-all-dead", "TestAcceptanceFaultInjectPool", "queues on an all-dead pool, resumes, never fake OK/cancelled"),
    ("scene2-deploy-window", "TestAcceptanceFaultInjectDeploy", "cred-broker deploy window holds, never burns capability/drops"),
    ("scene3-broker-death", "TestAcceptanceFaultInjectBrokerDeath", "transient probe backs off, deterministic is terminal"),
]

events = []
parse_errors = []
with open(raw_path, encoding="utf-8", errors="replace") as fh:
    for line in fh:
        line = line.rstrip("\n")
        if not line.startswith("{"):
            if line:
                parse_errors.append(line)
            continue
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            parse_errors.append(line)

def redact(text):
    text = re.sub(r"(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+", r"\1<redacted>", text)
    text = re.sub(r"(?i)\b(token|capability|secret|password|authorization)(\s*[=:]\s*)\S+", r"\1\2<redacted>", text)
    return text

outputs = {}   # test name -> [lines]
results = {}   # test name -> (action, elapsed)
pkg_output = []  # package-level output (build errors, panics before a test)
for ev in events:
    test = ev.get("Test", "")
    action = ev.get("Action", "")
    if not test:
        if action == "output":
            pkg_output.append(ev.get("Output", ""))
        continue
    if action == "output":
        outputs.setdefault(test, []).append(ev.get("Output", ""))
    elif action in ("pass", "fail", "skip"):
        results[test] = (action, ev.get("Elapsed", 0.0))

cases = []
any_fail = any_unknown = False
for scene, prefix, what in SCENES:
    matched = sorted(n for n in results if n.startswith(prefix))
    if not matched:
        # A build failure or a panic before any test event: honest UNKNOWN.
        detail = redact("\n".join(pkg_output[-40:] + parse_errors[-40:])).strip()
        cases.append({
            "name": scene, "module": "cmd/acp-remote", "attempt": 1,
            "conclusion": "UNKNOWN", "duration_ms": 0,
            "failure": (detail or f"no go test result for {prefix}* (go test rc={rc})"),
            "source_ref": "fixture:fault-injection-3scenes",
        })
        any_unknown = True
        continue
    conclusions = [results[n][0] for n in matched]
    if "fail" in conclusions:
        conclusion = "FAIL"
        any_fail = True
    elif all(c == "pass" for c in conclusions):
        conclusion = "PASS"
    else:
        conclusion = "UNKNOWN"
        any_unknown = True
    detail = ""
    if conclusion != "PASS":
        chunks = []
        for n in matched:
            if results[n][0] == "pass":
                continue
            tail = "".join(outputs.get(n, []))
            chunks.append(f"--- {n} [{results[n][0]}] ---\n{tail}")
        detail = redact("\n".join(chunks)).strip()
        if not detail:
            detail = redact("\n".join(pkg_output[-40:] + parse_errors[-40:])).strip() or f"{what}: no detail (rc={rc})"
    ms = int(round(sum(results[n][1] for n in matched) * 1000))
    cases.append({
        "name": scene, "module": "cmd/acp-remote", "attempt": 1,
        "conclusion": conclusion, "duration_ms": ms,
        "failure": detail,
        "source_ref": "fixture:fault-injection-3scenes",
    })

if any_fail:
    overall = "FAIL"
elif any_unknown:
    overall = "UNKNOWN"
else:
    overall = "PASS"

doc = {
    "run": {
        "id": f"fault-inject-{head[:7]}-{start_ms}",
        "repo": "bridge",
        "head": head,
        "suite": "fault-injection-3scenes",
        "trigger": "nightly",
        "lane_id": "lane-fault-1447",
        "lane": "fix/bridge-fault-injection-3scenes-20261221",
        "started_at_ms": start_ms,
        "duration_ms": dur_ms,
        "source_ref": "scripts/acceptance-fault-injection-3scenes-20261221.sh",
    },
    "cases": cases,
    "conclusion": overall,
}
with open(json_path, "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2, ensure_ascii=False)
    fh.write("\n")

for c in cases:
    first = c["failure"].splitlines()[0][:160] if c["failure"] else ""
    detail = "" if c["conclusion"] == "PASS" else " " + first
    print(f"{c['name']}\t{c['conclusion']}\t{c['duration_ms']}\t{c['module']}{detail}")
print(f"conclusion={overall} json={json_path}")

if overall == "FAIL":
    sys.exit(1)
if overall == "UNKNOWN":
    sys.exit(2)
sys.exit(0)
PY
PARSER_RC=$?
if [ "$PARSER_RC" -ne 0 ] && [ "$PARSER_RC" -ne 1 ] && [ "$PARSER_RC" -ne 2 ]; then
  echo "fault-inject: report parser failed rc=$PARSER_RC" >&2
  exit 2
fi
if [ "$RC" -ne 0 ] && [ "$PARSER_RC" -eq 0 ]; then
  # go test red but the report saw only PASS: never hide the raw rc.
  echo "fault-inject: go test rc=$RC but report is PASS; forcing FAIL" >&2
  exit 1
fi
exit "$PARSER_RC"
