#!/usr/bin/env bash
# FAIL-ACCEPTANCE DRAFT for InstaBox executor shadow checkpoint
# (fix/instabox-executor-shadow-20261223).
#
# Scope: relay reconnect, cooldown, and real-lane canary criteria. This script
# does NOT enter routing and never touches production config/paid resources.
#
# Contract:
#   * local contract tests + real `bridge executor onboard` dry-run smoke must PASS;
#   * real-lane canary is UNKNOWN (exit 2) until a real, credential-free evidence
#     JSON is supplied via --real-evidence; UNKNOWN != PASS;
#   * --local-only returns 0 only for the local smoke (real-lane still UNKNOWN).
#
# Exit codes: 0 PASS (local PASS + real evidence PASS, or --local-only local PASS),
#             1 FAIL, 2 UNKNOWN (missing real-lane evidence/path), 3 MISSING binary.
set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

BIN=${BRIDGE_BIN:-}
REAL_EVIDENCE=${INSTABOX_REAL_EVIDENCE:-}
LOCAL_ONLY=0
SKIP_GO=0
KEEP=0
SUBTEST_TIMEOUT=${INSTABOX_SUBTEST_TIMEOUT:-600}

usage() {
  sed -n '2,/^$/p' "$0" | sed 's/^# \{0,1\}//'
  cat <<'EOF'

Options:
  --binary PATH         existing bridge binary (otherwise build to temp)
  --real-evidence PATH  JSON evidence from the real free InstaBox lane
  --local-only          local tests + CLI smoke only; rc=0 even though real lane is UNKNOWN
  --skip-go             skip go test subtests (CLI smoke still runs)
  --keep                keep temporary HOME/state directory
  -h, --help            show this help
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --binary) BIN=${2:?}; shift 2 ;;
    --real-evidence) REAL_EVIDENCE=${2:?}; shift 2 ;;
    --local-only) LOCAL_ONLY=1; shift ;;
    --skip-go) SKIP_GO=1; shift ;;
    --keep) KEEP=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

FAIL=0
pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*"; FAIL=1; }
unknown() { echo "UNKNOWN: $*"; }

run_case() { # name command...
  local name=$1; shift
  echo "== $name =="
  if command -v timeout >/dev/null 2>&1; then
    timeout "$SUBTEST_TIMEOUT" "$@"
  else
    "$@"
  fi
  local rc=$?
  if [ "$rc" -eq 0 ]; then pass "$name rc=$rc"; else fail "$name rc=$rc"; fi
  return 0
}

# --- 1. Relay reconnect contract -------------------------------------------
if [ "$SKIP_GO" = 0 ]; then
  command -v go >/dev/null 2>&1 || { echo "MISSING: go toolchain"; exit 3; }
  run_case "relay-reconnect/executorlink" \
    go test ./internal/executorlink -count=1 -v \
    -run '^(TestEmptyTargetsIdleHealthy|TestPerTargetIsolation|TestBackoffGrowsAndCaps)$'
  run_case "relay-reconnect/serve-backoff-cli" \
    go test ./cmd/bridge -count=1 -v \
    -run '^(TestBackoffAfterSession|TestReconnectBackoffBounds|TestRunReversePermanentRejectCleansUp|TestRunReversePermanentRejectCleanupErrorStillStops|TestRunReverseTransientKeepsBackoff)$'

  # --- 2. Cooldown / half-open contract ------------------------------------
  run_case "cooldown/sched-halfopen" \
    go test ./internal/sched -count=1 -v \
    -run '^(TestOverflowHalfOpenIdleHealthPollDoesNotRenew|TestOverflowHalfOpenProbeFailureRenewsCapped|TestOverflowCooldownOldInstanceDoesNotBlockNewInstance|TestCooldownHalfOpenProbeFailureRenewsAtBase|TestRenewCheckoutQuarantineForDoesNotExtendOtherInstance|TestResidentFailureCooldownBlocksAdmission)$'
  run_case "cooldown/acp-remote-terminal" \
    go test ./cmd/acp-remote -count=1 -v \
    -run '^(TestMigCool5881ExpiredCooldownHalfOpenProbe|TestMigCool5881HealthyPreferredOverHalfOpen|TestMigrationTerminalCooldownBacksOffAndResumes|TestMigCoolCombinedGateCooldownFailsFastWithGrace)$'

  # --- 3. Bootstrap path / onboard contract --------------------------------
  run_case "bootstrap/executor-onboard" \
    go test ./internal/executor -count=1 -v \
    -run '^(TestPlanOnboardPrizedDefaults|TestPlanOnboardAllocatesAndOverridesPorts|TestRegisterPathDerivation|TestResidentAndLeasedValidation|TestBootstrapProfilesRender|TestTokenAndPolicyWriteRoundTrip)$'
fi

# --- 4. Real bridge binary onboarding dry-run smoke ------------------------
if [ -z "$BIN" ]; then
  command -v go >/dev/null 2>&1 || { echo "MISSING: go toolchain (or pass --binary)"; exit 3; }
  TMPB=$(mktemp -d "${TMPDIR:-/tmp}/instabox-accept-build-XXXXXX")
  if ! go build -o "$TMPB/bridge" ./cmd/bridge; then
    echo "MISSING: bridge build failed"
    rm -rf "$TMPB"
    exit 3
  fi
  BIN="$TMPB/bridge"
fi
[ -x "$BIN" ] || { echo "MISSING: bridge binary not executable: $BIN"; exit 3; }

SM=$(mktemp -d "${TMPDIR:-/tmp}/instabox-accept-smoke-XXXXXX")
cleanup() {
  [ "$KEEP" = 1 ] && echo "kept=$SM"
  [ -z "${TMPB:-}" ] || rm -rf "$TMPB"
  rm -rf "$SM"
}
trap cleanup EXIT

mkdir -p "$SM/home" "$SM/executors" "$SM/state"
echo "== bootstrap/onboard-CLI-dry-run =="
OUT="$SM/onboard.json"
ERR="$SM/onboard.err"
HOME="$SM/home" BRIDGE_EXECUTORS="$SM/executors" BRIDGE_STATE_DIR="$SM/state" \
  "$BIN" executor onboard \
    -provider instabox -name instabox-free -profile vm-systemd \
    -dry-run -json >"$OUT" 2>"$ERR"
rc=$?
if [ "$rc" -ne 0 ]; then
  fail "onboard-ib-dry-run rc=$rc stderr=$(head -c 400 "$ERR" | tr '\n' ' ')"
else
  python3 - "$OUT" "$ERR" "$SM" <<'PY' && pass "onboard-ib-dry-run rc=0" || fail "onboard-ib-dry-run assertions"
import json, os, re, sys
out_path, err_path, sm = sys.argv[1:4]
raw = open(out_path, encoding="utf-8").read()
err = open(err_path, encoding="utf-8").read()
doc = json.loads(raw)
assert doc.get("dry_run") is True, doc.get("dry_run")
plan = doc["plan"]
p = plan["policy"]
assert p["name"] == "instabox-free", p.get("name")
assert p["provider"] == "instabox", p.get("provider")
assert p["kind"] == "resident", p.get("kind")
assert p["bootstrap"]["profile"] == "vm-systemd", p.get("bootstrap")
assert plan["register_path"] == "/v1/tunnel/register-instabox", plan.get("register_path")
assert p["tunnel"] == "wss://code.stickland.top/v1/tunnel/register-instabox", p.get("tunnel")
assert plan["bootstrap_package"].count("systemd unit") >= 1
assert "-connect wss://code.stickland.top/v1/tunnel/register-instabox" in plan["bootstrap_package"]
assert plan["token_file"].endswith("/.config/bridge/instabox-free.token"), plan.get("token_file")
# Token value must never be emitted; the generated token is 64 hex chars.
# Reject any 64-hex literal that is not a path/commit-like field.
blob = raw + "\n" + err
hex64 = re.findall(r"(?<![0-9a-fA-F])[0-9a-fA-F]{64}(?![0-9a-fA-F])", blob)
assert hex64 == [], f"possible token value leaked: {hex64[:1]}"
assert not os.path.exists(os.path.join(sm, "executors", "instabox-free.json")), "dry-run wrote policy"
assert not os.path.exists(os.path.join(sm, "home", ".config", "bridge", "instabox-free.token")), "dry-run wrote token"
print("ONBOARD_DRY_RUN=instabox-free provider=instabox kind=resident register=/v1/tunnel/register-instabox files_written=0")
PY
fi

# --- 5. Real-lane canary criteria (fail-closed evidence gate) -------------
# The real free InstaBox lane is BLOCKED until an approved account/network path
# exists. A missing file is UNKNOWN (exit 2), never PASS.
check_real_evidence() {
  local path=$1
  python3 - "$path" <<'PY'
import json, re, sys
path = sys.argv[1]
d = json.load(open(path, encoding="utf-8"))
errs = []
def req(cond, msg):
    if not cond: errs.append(msg)

def truthy(obj, key, prefix=""):
    req(bool(obj.get(key)) is True, f"{prefix}{key} must be true")

g = d.get("gate0", {})
for k in ("lease_host", "work_dir", "git_repo", "broker_remote", "disk_ge_20g"):
    truthy(g, k, "gate0.")
req(isinstance(d.get("approved_account_path"), str) and d["approved_account_path"].strip(),
    "approved_account_path missing: real InstaBox account/bootstrap path not provided")
truthy(d, "free_only")
req(d.get("paid_resources_used", 0) == 0, "paid_resources_used must be 0")
req(d.get("card_bound") is False, "card_bound must be false")

r = d.get("relay_reconnect", {})
for k in ("base_delay_ge_1s", "short_lived_ge_5s", "cap_le_5m", "per_target_isolation",
          "path_mirror_on_reconnect", "permanent_reject_stops", "cleanup_ok", "no_token_leak"):
    truthy(r, k, "relay_reconnect.")
c = d.get("cooldown", {})
for k in ("expired_half_open_ok", "idle_poll_not_extend", "failure_renews_capped",
          "cross_instance_not_extended", "preserved_across_reconnect"):
    truthy(c, k, "cooldown.")

t = d.get("bootstrap", {})
req(t.get("dry_run_rc") == 0, "bootstrap.dry_run_rc must be 0")
req(t.get("executor_check_rc") == 0, "bootstrap.executor_check_rc must be 0")
req(t.get("token_mode") == "0600", "bootstrap.token_mode must be 0600")
truthy(t, "no_token_leak", "bootstrap.")
req(t.get("provider") == "instabox", "bootstrap.provider must be instabox")

s = d.get("shadow", {})
req(s.get("relay_health_status") == 200, "shadow.relay_health_status must be 200")
req(s.get("exec_roundtrip_rc") == 0, "shadow.exec_roundtrip_rc must be 0")
req(isinstance(s.get("heartbeat_frames_ok"), int) and s["heartbeat_frames_ok"] >= 1,
    "shadow.heartbeat_frames_ok must be >=1")
truthy(s, "heartbeat_single_writer", "shadow.")
truthy(s, "state_persisted", "shadow.")
truthy(s, "routing_unchanged", "shadow.")
truthy(s, "production_dispatch_unchanged", "shadow.")
req(isinstance(d.get("observation_seconds"), (int, float)) and 0 <= d["observation_seconds"] <= 1800,
    "observation_seconds must be 0..1800")

b = d.get("branch", {})
req(isinstance(b.get("name"), str) and b["name"].startswith("fix/"), "branch.name must be fix/*")
req(isinstance(b.get("commit"), str) and re.fullmatch(r"[0-9a-f]{7,40}", b["commit"]) is not None,
    "branch.commit must be 7-40 hex")
truthy(b, "head_verified", "branch.")

req(isinstance(d.get("new_issues"), list), "new_issues list required (may be empty)")
if errs:
    for e in errs:
        print("REAL_EVIDENCE_INVALID:", e)
    sys.exit(1)
print("REAL_LANE_CANARY=PASS free_only=true paid=0 card=false routing_unchanged=true")
PY
}

if [ -z "$REAL_EVIDENCE" ]; then
  unknown "real-lane canary blocked: missing approved InstaBox account/network path and --real-evidence file (hidden_files/instabox-lease-investigation-20261223.md absent)"
elif [ ! -f "$REAL_EVIDENCE" ]; then
  unknown "real-lane canary blocked: evidence file not found: $REAL_EVIDENCE"
else
  echo "== real-lane-canary-evidence =="
  if check_real_evidence "$REAL_EVIDENCE"; then
    pass "real-lane canary evidence"
  else
    fail "real-lane canary evidence invalid"
  fi
fi

if [ "$FAIL" != 0 ]; then
  echo "acceptance_rc=1"
  exit 1
fi
if [ -z "$REAL_EVIDENCE" ] || [ ! -f "$REAL_EVIDENCE" ]; then
  if [ "$LOCAL_ONLY" = 1 ]; then
    echo "LOCAL_ONLY=1 real_lane_canary=UNKNOWN acceptance_rc=0"
    exit 0
  fi
  echo "real_lane_canary=UNKNOWN acceptance_rc=2"
  exit 2
fi
echo "acceptance_rc=0"
exit 0
