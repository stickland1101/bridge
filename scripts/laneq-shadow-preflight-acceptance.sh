#!/usr/bin/env bash
# Read-only shadow preflight acceptance for laneq (no writes, no service start).
# Exit: 0 all PASS; 1 any FAIL; 2 no FAIL but UNKNOWN; 3 Gate0 BLOCKED.
set -u
export LC_ALL=C
PASS_N=0; FAIL_N=0; UNKNOWN_N=0
record() {
  local st="$1" id="$2"; shift 2
  printf '%-7s %-42s %s\n' "$st" "$id" "$*"
  case "$st" in PASS) PASS_N=$((PASS_N+1));; FAIL) FAIL_N=$((FAIL_N+1));; UNKNOWN) UNKNOWN_N=$((UNKNOWN_N+1));; esac
}
blocked() { printf 'BLOCKED: %s\n' "$*"; exit 3; }
check() { # id, command...
  local id="$1"; shift
  if "$@" >/dev/null 2>&1; then record PASS "$id" "static contract present"; else record FAIL "$id" "static contract missing (see report evidence)"; fi
}

# ---- Gate0 (read-only) ----
HOST="$(hostname 2>/dev/null || true)"
PWD_NOW="$PWD"
case "$PWD_NOW" in /work/*) ;; *) blocked "cwd is not under /work ($PWD_NOW)";; esac
ROOT="$(git -C "$PWD_NOW" rev-parse --show-toplevel 2>/dev/null || true)"
[ -n "$ROOT" ] || blocked "cwd is not inside a git worktree"
case "$ROOT" in /work/*) ;; *) blocked "git root is not under /work ($ROOT)";; esac
WT="$(git -C "$ROOT" rev-parse --is-inside-work-tree 2>/dev/null || true)"
[ "$WT" = "true" ] || blocked "git worktree verification failed"
AW="$(df -Pk /work 2>/dev/null | awk 'NR==2{print $4}')"
AT="$(df -Pk /tmp 2>/dev/null | awk 'NR==2{print $4}')"
case "${AW:-}" in ''|*[!0-9]*) blocked "cannot read free space for /work";; esac
case "${AT:-}" in ''|*[!0-9]*) blocked "cannot read free space for /tmp";; esac
MIN_KB=$((20*1024*1024))
{ [ "$AW" -ge "$MIN_KB" ] && [ "$AT" -ge "$MIN_KB" ]; } || blocked "free space below 20GiB"
record PASS "gate0" "host=$HOST cwd=$PWD_NOW root=$ROOT worktree=true avail_work_kb=$AW avail_tmp_kb=$AT (>=20971520)"

# ---- Static evidence: sink / serve contracts ----
check_source() { # id, file, fixed-string (optional second file+string via source_extra)
  local id="$1" file="$2" pat="$3"
  [ -s "$ROOT/$file" ] && grep -Fq -- "$pat" "$ROOT/$file" && record PASS "$id" "source contract present" || record FAIL "$id" "missing contract in $file"
}
check_source "source.sink_default_shadow" "cmd/bridge/laneq.go" 'envOr("BRIDGE_LANE_SINK_MODE", "shadow")'
if grep -Fq 'cfg.Mode = "shadow"' "$ROOT/internal/laneqsink/sink.go" \
   && grep -Fq 'BRIDGE_LANE_SINK_MODE:-shadow' "$ROOT/deploy/docker/compose.control.yml" \
   && grep -Fq -- '-sink-mode shadow' "$ROOT/deploy/systemd/bridge-laneq-sink.service"; then
  record PASS "source.shadow_defaults_all_modes" "Go default + compose default + systemd default all shadow"
else
  record FAIL "source.shadow_defaults_all_modes" "one deployment surface lacks shadow default"
fi
if grep -Fq 'BRIDGE_LANE_ALLOW_REAL' "$ROOT/deploy/docker/entrypoint-laneq-owner.sh" \
   && grep -Fq 'CODEG_TOKEN' "$ROOT/deploy/docker/entrypoint-laneq-owner.sh" \
   && grep -Fq 'mode must be shadow or real' "$ROOT/internal/laneqsink/sink.go"; then
  record PASS "source.real_fail_closed" "real requires allow flag+token and invalid mode rejected"
else
  record FAIL "source.real_fail_closed" "real mode fail-closed guard missing"
fi
if grep -Fq 'ip.IsLoopback()' "$ROOT/cmd/bridge/laneq.go" \
   && grep -Fq '!ip.IsLoopback()' "$ROOT/cmd/bridge/laneq_health.go" \
   && grep -Fq 'validate_loopback_addr "BRIDGE_LANE_SINK_LISTEN"' "$ROOT/deploy/docker/entrypoint-laneq-owner.sh" \
   && grep -Fq 'validate_loopback_addr "BRIDGE_LANE_HEALTH_LISTEN"' "$ROOT/deploy/docker/entrypoint-laneq-owner.sh"; then
  record PASS "source.loopback_only" "sink/serve/health listeners reject non-loopback"
else
  record FAIL "source.loopback_only" "a listener/URL guard is missing"
fi
if awk '/disp.Check\(\)/{a=NR} /store, err := lanequeue\.Open/{b=NR} END{exit !(a>0 && b>0 && a<b)}' "$ROOT/cmd/bridge/laneq.go"; then
  record PASS "source.serve_fail_closed_pre_db" "HTTP dispatcher Check before lanequeue.Open"
else
  record FAIL "source.serve_fail_closed_pre_db" "serve does not fail-closed before opening DB"
fi
if grep -Fq -- '-dispatch-token-env BRIDGE_LANE_DISPATCH_TOKEN' "$ROOT/deploy/docker/entrypoint-laneq-owner.sh" \
   && grep -Fq 'assertNotIn("synthetic-", joined' "$ROOT/deploy/test_laneq_deploy_owner.py"; then
  record PASS "source.token_not_in_argv" "token by env name; deploy test asserts token absent from argv"
else
  record FAIL "source.token_not_in_argv" "token argv/env contract not fully evidenced"
fi
if python3 - "$ROOT/internal/laneqsink/sink.go" <<'PY'
import sys
s=open(sys.argv[1]).read()
a=s.index("func (s *Service) dispatchShadow")
b=s.find("\nfunc ", a+1)
body=s[a:b if b>0 else len(s)]
ok = ('Outcome = "shadow"' in body and 's.codeg' not in body
      and 's.appendRecord' in body and 'http.StatusOK' in body)
sys.exit(0 if ok else 1)
PY
then
  record PASS "source.shadow_no_codeg" "dispatchShadow records shadow/200 and never calls codeg"
else
  record FAIL "source.shadow_no_codeg" "shadow path code contract mismatch"
fi
if grep -Fq 'func (s *ColabRuntimeState) ReleaseInflightFor' "$ROOT/internal/sched/colab_pool.go" \
   && grep -Fq 'func (e *Engine) releaseTerminalInflight' "$ROOT/internal/lanequeue/dispatcher.go" \
   && grep -Fq 'func TestEngineReleasesInflightOnDefiniteFailure' "$ROOT/internal/lanequeue/lanequeue_test.go" \
   && grep -Fq 'func TestInflightReleasedOnCompleteStaticHealth' "$ROOT/internal/lanequeue/inflight_ledger_repro_test.go" \
   && grep -Fq 'func TestInflightNoDoubleDeductionWhenHealthReflects' "$ROOT/internal/lanequeue/inflight_ledger_repro_test.go" \
   && grep -Fq 'func TestInflightForV1FileCompat' "$ROOT/internal/sched/inflight_for_test.go"; then
  record PASS "source.inflight_release_contract" "release on terminal states + v1/v2 compat tests present"
else
  record FAIL "source.inflight_release_contract" "inflight release code/test contract incomplete"
fi
if grep -Fq 'KindSettled = "settled"' "$ROOT/internal/dispatch/ledger.go" \
   && grep -Fq 'dispatch.Settle(s.opts.LedgerPath' "$ROOT/internal/lanequeue/store.go" \
   && grep -Fq 'func TestClaimDoesNotReapAcceptedOwner' "$ROOT/internal/dispatch/accepted_owner_test.go" \
   && grep -Fq 'func TestSettledTerminatesStarted' "$ROOT/internal/dispatch/accepted_owner_test.go" \
   && grep -Fq 'func TestCompleteWritesLedgerSettlement' "$ROOT/internal/lanequeue/store_settle_test.go" \
   && grep -Fq 'func TestCompleteSettlementFailureIsReported' "$ROOT/internal/lanequeue/store_settle_test.go"; then
  record PASS "source.ledger_reap_settled" "settled terminal record + accepted owner retained tests present"
else
  record FAIL "source.ledger_reap_settled" "ledger terminal/owner contract incomplete"
fi
if grep -Fq 'envBool("BRIDGE_LANE_SETTLE", true)' "$ROOT/cmd/bridge/laneq.go" \
   && grep -Fq 'engine.Settler = lanequeue.NewSettler' "$ROOT/cmd/bridge/laneq.go" \
   && python3 - "$ROOT/internal/lanequeue/dispatcher.go" <<'PY'
import sys,re
s=open(sys.argv[1]).read()
m=re.search(r'func \(e \*Engine\) tick\([^)]*\)[^{]*\{', s)
if not m: sys.exit(1)
a=m.start(); b=s.find('\nfunc ', a+1); body=s[a:b if b>0 else len(s)]
pos_settle=body.find('Settler.Run')
pos_pause=body.find('Paused')
pos_rec=body.find('RecoverStaleDispatched')
sys.exit(0 if (0 <= pos_settle < pos_rec and pos_pause > pos_rec) else 1)
PY
then
  record PASS "source.auto_settle_tick_order" "settle default on; Settler->recover->release->pause guard order"
else
  record FAIL "source.auto_settle_tick_order" "auto-settle wiring/order mismatch"
fi
if grep -Fq 'func TestEngineSettlesWhilePaused' "$ROOT/internal/lanequeue/settle_test.go" \
   && grep -Fq 'func TestPauseBlocksDispatchAndResumeRollsBack' "$ROOT/internal/lanequeue/control_test.go" \
   && grep -Fq 'func TestInflightKeptForUnknownUntilTTL' "$ROOT/internal/lanequeue/inflight_ledger_repro_test.go"; then
  record PASS "source.pause_settle_tests" "pause blocks dispatch; settle continues; unknown TTL retained tests present"
else
  record FAIL "source.pause_settle_tests" "pause/settle tests missing"
fi
if grep -Fq 'profiles: ["laneq"]' "$ROOT/deploy/docker/compose.control.yml" \
   && grep -Fq 'container_name: bridge-laneq-owner' "$ROOT/deploy/docker/compose.control.yml" \
   && grep -Fq 'entrypoint-laneq-owner.sh' "$ROOT/deploy/docker/Dockerfile" \
   && grep -Fq 'healthcheck-laneq' "$ROOT/deploy/docker/Dockerfile" \
   && [ -s "$ROOT/deploy/systemd/bridge-laneq-owner.service" ] \
   && [ -s "$ROOT/deploy/systemd/bridge-laneq-sink.service" ]; then
  record PASS "source.deploy_owner_wiring" "compose profile, Dockerfile installs, systemd units present"
else
  record FAIL "source.deploy_owner_wiring" "deploy owner wiring incomplete"
fi
NT="$(grep -Ec '^[[:space:]]*def test_' "$ROOT/deploy/test_laneq_deploy_owner.py" 2>/dev/null || true)"
if [ "${NT:-0}" -ge 6 ]; then
  record PASS "source.deploy_owner_tests" "deploy owner regression tests count=$NT"
else
  record FAIL "source.deploy_owner_tests" "expected >=6 deploy owner tests, found ${NT:-0}"
fi
if grep -Fq 'func MissingView' "$ROOT/internal/lanequeue/store.go" \
   && grep -Fq 'func ReadView' "$ROOT/internal/lanequeue/store.go" \
   && grep -Fq 'func ReadPreferredView' "$ROOT/internal/lanequeue/unified.go" \
   && grep -Fq 'TestLaneQueueMissingAPIEmptyWithDataSourceAnnotation' "$ROOT/internal/dash/dash_test.go" \
   && grep -Fq 'func TestProviderStatusEnvelopeMissingColabPoolNotOK' "$ROOT/internal/dash/provider_status_envelope_test.go"; then
  record PASS "source.missing_db_empty_state" "missing DB returns canonical empty annotated state; tests present"
else
  record FAIL "source.missing_db_empty_state" "missing DB empty-state contract/test incomplete"
fi
# Residual gaps found in static review
if grep -Eq 'BRIDGE_LANE_QUEUE|BRIDGE_DISPATCH_LEDGER' "$ROOT/deploy/docker/entrypoint-laneq-owner.sh" \
   || grep -REq 'shadow.*(queue|settle)|isolat.*queue' "$ROOT/internal/lanequeue" "$ROOT/cmd/bridge/laneq.go" 2>/dev/null; then
  record PASS "source.shadow_queue_isolation_guard" "explicit isolation guard found"
else
  record FAIL "source.shadow_queue_isolation_guard" "no guard: shadow 2xx can mark/auto-settle production queue/ledger unless operator isolates env"
fi
if grep -RFq 'reason=shutdown' "$ROOT/cmd/bridge/laneq.go" "$ROOT/cmd/bridge/laneq_health.go" "$ROOT/internal/laneqsink" "$ROOT/deploy/docker/entrypoint-laneq-owner.sh" 2>/dev/null; then
  record PASS "source.shutdown_marker" "shutdown marker emitted with reason=shutdown"
else
  record FAIL "source.shutdown_marker" "no reason=shutdown marker at owner/serve/sink shutdown boundary"
fi
if grep -Fq 'children_stopped=yes' "$ROOT/scripts/laneq-deploy-owner-smoke.sh" \
   && grep -Fq 'ports_closed=yes' "$ROOT/scripts/laneq-deploy-owner-smoke.sh"; then
  record PASS "source.smoke_no_orphan_check" "owner smoke asserts children stopped and ports closed"
else
  record FAIL "source.smoke_no_orphan_check" "owner smoke lacks orphan/port assertion"
fi
if python3 - "$ROOT/internal/laneqsink/sink.go" <<'PY'
import sys
s=open(sys.argv[1]).read()
a=s.index('func (s *Service) ServeHTTP')
b=s.find('\nfunc ', a+1); body=s[a:b if b>0 else len(s)]
# Inspect only the /healthz branch, up to /dispatch path check.
h=body.find('r.URL.Path == "/healthz"')
d=body.find('r.URL.Path != "/dispatch"')
seg=body[h:d if d>h else h+500]
sys.exit(0 if ('paused' in seg.lower() or 'Paused' in seg) else 1)
PY
then
  record PASS "source.sink_health_paused_observable" "sink /healthz exposes paused/mode"
else
  record FAIL "source.sink_health_paused_observable" "sink /healthz exposes only detail=ok mode=...; paused cannot be verified from health"
fi
if grep -Eq 'mode.?=.?shadow|json|python' "$ROOT/deploy/docker/healthcheck-laneq.sh"; then
  record PASS "source.healthcheck_mode_guard" "healthcheck asserts shadow mode or parses JSON"
else
  record FAIL "source.healthcheck_mode_guard" "healthcheck only curl -f; a misconfigured real sink still passes"
fi
REQ=( \
 "reports/laneq-dispatch-sink-20261219.md" "reports/laneq-inflight-ledger-20261219.md" \
 "reports/laneq-auto-settle-20261219.md" "reports/laneq-deploy-owner-20261219.md" \
 "reports/lane-queue-db-missing-20261218.md" \
 "deploy/docker/entrypoint-laneq-owner.sh" "deploy/docker/compose.control.yml" \
 "deploy/docker/healthcheck-laneq.sh" "deploy/systemd/bridge-laneq-owner.service" \
 "deploy/systemd/bridge-laneq-sink.service" "deploy/test_laneq_deploy_owner.py" \
 "scripts/laneq-deploy-owner-smoke.sh" "internal/laneqsink/sink.go" \
 "internal/lanequeue/dispatcher.go" "internal/lanequeue/settle.go" \
 "internal/lanequeue/store.go" "internal/dispatch/ledger.go" \
 "internal/sched/colab_pool.go" "cmd/bridge/laneq.go" )
MISS=0; for f in "${REQ[@]}"; do [ -s "$ROOT/$f" ] || { MISS=$((MISS+1)); echo "missing:$f"; }; done
if [ "$MISS" -eq 0 ] \
   && grep -Fq 'LANEQ-DISPATCH-SINK-DONE' "$ROOT/reports/laneq-dispatch-sink-20261219.md" \
   && grep -Fq 'LANEQ-INFLIGHT-LEDGER-DONE' "$ROOT/reports/laneq-inflight-ledger-20261219.md" \
   && grep -Fq 'LANEQ-AUTO-SETTLE-DONE' "$ROOT/reports/laneq-auto-settle-20261219.md" \
   && grep -Fq 'LANEQ-DEPLOY-OWNER-DONE' "$ROOT/reports/laneq-deploy-owner-20261219.md"; then
  record PASS "source.docs_evidence_present" "all required files and prior markers present"
else
  record FAIL "source.docs_evidence_present" "required evidence file/marker missing count=$MISS"
fi
# ---- Runtime observations (read-only) ----
ISO_PASS=0
ENV_FILE="${LANEQ_ENV_FILE:-}"
if [ -n "$ENV_FILE" ]; then
  [ -f "$ENV_FILE" ] || record FAIL "runtime.env_file" "explicit LANEQ_ENV_FILE is not a regular file"
else
  for c in /home/collin/.config/bridge/laneq.env /home/bridge/.config/bridge/laneq.env /etc/bridge/laneq.env; do
    [ -e "$c" ] && { ENV_FILE="$c"; break; }
  done
  [ -n "$ENV_FILE" ] || record UNKNOWN "runtime.env_file" "no laneq.env at collin/bridge/systemd paths"
fi
if [ -n "$ENV_FILE" ] && [ -f "$ENV_FILE" ]; then
  EMODE="$(stat -c '%a' "$ENV_FILE" 2>/dev/null || echo xxx)"
  if [ "$EMODE" = "600" ] || [ "$EMODE" = "400" ]; then
    record PASS "runtime.env_permissions" "laneq.env mode=$EMODE"
  else
    record FAIL "runtime.env_permissions" "laneq.env mode=$EMODE (require 600/400)"
  fi
  PARSED="$(python3 - "$ENV_FILE" <<'PY'
import sys
p=sys.argv[1]
keys={}; parse="ok"
for raw in open(p, encoding="utf-8", errors="replace"):
    line=raw.strip()
    if not line or line.startswith("#"): continue
    if line.startswith("export "): line=line[7:].strip()
    if "=" not in line: parse="bad"; continue
    k,v=line.split("=",1); k=k.strip(); v=v.strip()
    if len(v)>=2 and v[0]==v[-1] and v[0] in "\"'": v=v[1:-1]
    if not k or k[0].isdigit(): parse="bad"; continue
    keys[k]=v
truthy=lambda v: v.strip().lower() in ("1","true","yes","on")
q=keys.get("BRIDGE_LANE_QUEUE","").strip()
d=keys.get("BRIDGE_DISPATCH_LEDGER","").strip()
s=keys.get("BRIDGE_LANE_SINK_LEDGER","").strip()
db=keys.get("BRIDGE_DB","").strip()
defaults_q={"/home/collin/.local/state/bridge/lane-queue.db","/home/bridge/.local/state/bridge/lane-queue.db","/root/.local/state/bridge/lane-queue.db","/tmp/bridge-state/lane-queue.db"}
defaults_d={"/home/collin/.local/state/bridge/dispatches.jsonl","/home/bridge/.local/state/bridge/dispatches.jsonl","/root/.local/state/bridge/dispatches.jsonl","/tmp/bridge-state/dispatches.jsonl"}
defaults_s={"/home/collin/.local/state/bridge/laneq-sink.jsonl","/home/bridge/.local/state/bridge/laneq-sink.jsonl","/root/.local/state/bridge/laneq-sink.jsonl","/tmp/bridge-state/laneq-sink.jsonl"}
base_bad=lambda v, defaults: (not v) or (not v.startswith("/")) or v in defaults or any(v.startswith(x) for x in ("/home/collin/.local/state/bridge/", "/home/bridge/.local/state/bridge/", "/root/.local/state/bridge/"))
missing=[]
if base_bad(q, defaults_q): missing.append("BRIDGE_LANE_QUEUE")
if base_bad(d, defaults_d): missing.append("BRIDGE_DISPATCH_LEDGER")
if base_bad(s, defaults_s): missing.append("BRIDGE_LANE_SINK_LEDGER")
# Unified DB writes must also be off or isolated when lane_queue is enabled.
enable=keys.get("BRIDGE_DB_ENABLE","").strip().lower()
dual=truthy(keys.get("BRIDGE_DB_DUAL_WRITE",""))
write=keys.get("BRIDGE_DB_WRITE","").strip().lower()
laneq_on=(enable=="" and dual) or enable in ("all","lane_queue") or (enable!="" and "lane_queue" in [x.strip() for x in enable.split(",")])
if not enable and not dual: laneq_on=bool(db)
if laneq_on and write not in ("0","false","off","no"):
    if base_bad(db, {"/home/collin/.local/state/bridge/bridge.db","/home/bridge/.local/state/bridge/bridge.db","/root/.local/state/bridge/bridge.db","/tmp/bridge-state/bridge.db"}):
        missing.append("BRIDGE_DB")
tok=keys.get("BRIDGE_LANE_DISPATCH_TOKEN","").strip()
tok_ok=bool(tok) and tok.lower() not in ("changeme","change-me","replace-me","example") and "replace" not in tok.lower() and "example" not in tok.lower()
print("parse=%s token=%s mode=%s allow_real=%s paused=%s missing=%s qpath=%s" % (
 parse, "present" if tok_ok else "missing", keys.get("BRIDGE_LANE_SINK_MODE","").strip().lower() or "shadow",
 "1" if truthy(keys.get("BRIDGE_LANE_ALLOW_REAL","")) else "0",
 "1" if truthy(keys.get("BRIDGE_LANE_SINK_PAUSED","")) else "0",
 ",".join(missing) or "none", q or "/home/collin/.local/state/bridge/lane-queue.db"))
PY
  )"
  field() { printf '%s\n' "$PARSED" | tr ' ' '\n' | awk -F= -v k="$1" '$1==k{print substr($0, length(k)+2); exit}'; }
  if [ "$(field parse)" = "ok" ]; then record PASS "runtime.env_parse" "laneq.env parsed with restricted KEY=VALUE rules"; else record FAIL "runtime.env_parse" "laneq.env has malformed/unsafe line"; fi
  case "$(field mode)" in shadow) record PASS "runtime.mode_safe" "effective stored mode shadow";; *) record FAIL "runtime.mode_safe" "env file mode is not shadow";; esac
  case "${BRIDGE_LANE_SINK_MODE:-}" in ''|shadow) record PASS "runtime.proc_mode_safe" "process override unset or shadow";; *) record FAIL "runtime.proc_mode_safe" "process env overrides sink mode away from shadow";; esac
  if [ "$(field allow_real)" = 0 ] && [ "${BRIDGE_LANE_ALLOW_REAL:-}" != 1 ]; then record PASS "runtime.real_flag_off" "BRIDGE_LANE_ALLOW_REAL unset/off"; else record FAIL "runtime.real_flag_off" "real-mode allow flag is set"; fi
  pf=0; case "${BRIDGE_LANE_SINK_PAUSED:-}" in 1|true|TRUE|yes|on) pf=1;; esac
  if [ "$(field paused)" = 0 ] && [ "$pf" = 0 ]; then record PASS "runtime.paused_off" "sink not started paused"; else record FAIL "runtime.paused_off" "sink paused flag set for preflight"; fi
  pt=0; [ -n "${BRIDGE_LANE_DISPATCH_TOKEN:-}" ] && pt=1
  if [ "$(field token)" = present ] || [ "$pt" = 1 ]; then record PASS "runtime.token_present" "dispatch token present (value redacted)"; else record FAIL "runtime.token_present" "dispatch token missing/placeholder"; fi
  MISS_ISO="$(field missing)"
  if [ "$MISS_ISO" = none ]; then
    ISO_PASS=1
    record PASS "runtime.queue_isolation" "queue/dispatch-ledger/sink-ledger/unified DB all explicitly isolated"
  else
    record FAIL "runtime.queue_isolation" "not isolated: $MISS_ISO (default paths can mix shadow with production)"
  fi
  Q_PATH="$(field qpath)"
  if [ -e "$Q_PATH" ]; then
    if [ -f "$Q_PATH" ] && [ -r "$Q_PATH" ]; then
      QMODE="$(stat -c '%a' "$Q_PATH" 2>/dev/null || echo xxx)"
      case "$QMODE" in ?[2367]|??[2367]) record FAIL "runtime.queue_db" "queue DB group/other writable mode=$QMODE";; *) record PASS "runtime.queue_db" "existing queue DB is regular/readable mode=$QMODE";; esac
    else record FAIL "runtime.queue_db" "queue DB exists but is not a readable regular file"; fi
  else
    record UNKNOWN "runtime.queue_db" "queue DB not provisioned yet (empty-state accepted)"
  fi
fi
# Backends config (content not printed)
BJ=""
for c in /home/collin/.config/bridge/backends.json /home/bridge/.config/bridge/backends.json /etc/bridge/backends.json; do [ -f "$c" ] && { BJ="$c"; break; }; done
if [ -z "$BJ" ]; then
  record UNKNOWN "runtime.backends_json" "backends.json absent from collin/bridge/systemd paths"
elif [ -r "$BJ" ] && python3 -c 'import json,sys; json.load(open(sys.argv[1]))' "$BJ" >/dev/null 2>&1; then
  record PASS "runtime.backends_json" "backends.json readable and valid JSON"
else
  record FAIL "runtime.backends_json" "backends.json unreadable or invalid JSON"
fi
# Existing state dirs
SD=""
for c in /home/collin/.local/state/bridge /home/bridge/.local/state/bridge; do [ -d "$c" ] && { SD="$c"; break; }; done
if [ -z "$SD" ]; then
  if [ "$ISO_PASS" = 1 ] && [ -n "${Q_PATH:-}" ]; then
    PP="$(dirname "$Q_PATH")"
    while [ ! -e "$PP" ] && [ "$PP" != "/" ]; do PP="$(dirname "$PP")"; done
    if [ -d "$PP" ] && [ -w "$PP" ]; then
      record PASS "runtime.state_dir" "default state dir absent; isolated queue ancestor=$PP writable"
    else
      record FAIL "runtime.state_dir" "default state dir absent and isolated queue ancestor not writable"
    fi
  else
    record UNKNOWN "runtime.state_dir" "no state directory yet (empty state when service starts)"
  fi
elif [ -w "$SD" ]; then record PASS "runtime.state_dir" "state directory exists and is writable"; else record FAIL "runtime.state_dir" "state directory exists but not writable"; fi
# Deployment manager availability (either systemd unit or compose container is enough)
ACTIVE_MGR=""
if command -v systemctl >/dev/null 2>&1 && { systemctl is-active --quiet bridge-laneq-owner.service 2>/dev/null || systemctl is-active --quiet bridge-laneq-sink.service 2>/dev/null; }; then
  ACTIVE_MGR="systemd"
elif command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1 && docker ps --format '{{.Names}}' 2>/dev/null | grep -qx 'bridge-laneq-owner'; then
  ACTIVE_MGR="compose"
fi
if [ -n "$ACTIVE_MGR" ]; then
  record PASS "runtime.deployment_manager" "$ACTIVE_MGR laneq owner is active"
elif ! command -v systemctl >/dev/null 2>&1 && ! command -v docker >/dev/null 2>&1; then
  record UNKNOWN "runtime.deployment_manager" "neither docker nor systemctl installed"
else
  record UNKNOWN "runtime.deployment_manager" "no active systemd laneq unit or compose bridge-laneq-owner container"
fi
# Loopback listeners + live JSON health probes
H_ADDR="${BRIDGE_LANE_HEALTH_LISTEN:-127.0.0.1:8790}"
S_ADDR="${BRIDGE_LANE_SINK_LISTEN:-127.0.0.1:8791}"
loop_ok() { case "$1" in 127.*:*|localhost:*|\[::1\]:*) return 0;; *) return 1;; esac; }
SERVE_REACH=0; SINK_REACH=0
if loop_ok "$H_ADDR" && loop_ok "$S_ADDR"; then
  record PASS "runtime.listeners_loopback" "serve=$H_ADDR sink=$S_ADDR loopback"
else
  record FAIL "runtime.listeners_loopback" "configured listener is not loopback"
fi
if ! command -v curl >/dev/null 2>&1; then
  record UNKNOWN "runtime.serve_health" "curl unavailable"
  record UNKNOWN "runtime.sink_health" "curl unavailable"
else
  probe() {
    local addr="$1" out rc code
    if ! loop_ok "$addr"; then PROBE_RC=99; PROBE_CODE=000; PROBE_BODY=""; return; fi
    out="$(curl -sS --max-time 2 -w $'\n%{http_code}' "http://$addr/healthz" 2>/dev/null)"; rc=$?
    PROBE_RC=$rc; PROBE_CODE="${out##*$'\n'}"; PROBE_BODY="${out%$'\n'*}"
    [ "$rc" -eq 0 ] || [ "$PROBE_CODE" != "000" ] || PROBE_BODY=""
  }
  if loop_ok "$H_ADDR"; then
    probe "$H_ADDR"
    if [ "$PROBE_RC" -ne 0 ] || [ "$PROBE_CODE" = 000 ]; then
      record UNKNOWN "runtime.serve_health" "health endpoint unreachable (curl_rc=$PROBE_RC http=$PROBE_CODE)"
    elif [ "$PROBE_CODE" != 200 ]; then
      SERVE_REACH=1; record FAIL "runtime.serve_health" "HTTP $PROBE_CODE (expected 200)"
    else
      SERVE_REACH=1
      RES="$(printf '%s' "$PROBE_BODY" | python3 -c 'import json,sys
raw=sys.stdin.read()
try: j=json.loads(raw)
except Exception: print("invalid JSON"); sys.exit(1)
bad=[]
for k in ("ok","paused","role","loop_started","degraded","consecutive_errors","ticks"):
    if k not in j: bad.append("missing:"+k)
if j.get("ok") is not True: bad.append("ok!=true")
if j.get("paused") is not False: bad.append("paused!=false")
if j.get("role") != "laneq-serve": bad.append("role!=laneq-serve")
if j.get("loop_started") is not True: bad.append("loop_started!=true")
if j.get("degraded") is not False: bad.append("degraded!=false")
if j.get("consecutive_errors") != 0: bad.append("consecutive_errors!=0")
if not isinstance(j.get("ticks"), int) or j.get("ticks",0) < 1: bad.append("ticks<1")
print(",".join(bad) if bad else "ok"); sys.exit(1 if bad else 0)' 2>/dev/null)"; hrc=$?
      if [ "$hrc" -eq 0 ]; then record PASS "runtime.serve_health" "200 ok role=laneq-serve paused=false loop_started=true ticks>=1"; else record FAIL "runtime.serve_health" "200 but contract failures: ${RES:-parse error}"; fi
    fi
  fi
  if loop_ok "$S_ADDR"; then
    probe "$S_ADDR"
    if [ "$PROBE_RC" -ne 0 ] || [ "$PROBE_CODE" = 000 ]; then
      record UNKNOWN "runtime.sink_health" "health endpoint unreachable (curl_rc=$PROBE_RC http=$PROBE_CODE)"
    elif [ "$PROBE_CODE" != 200 ]; then
      SINK_REACH=1; record FAIL "runtime.sink_health" "HTTP $PROBE_CODE (expected 200)"
    else
      SINK_REACH=1
      RES="$(printf '%s' "$PROBE_BODY" | python3 -c 'import json,sys
raw=sys.stdin.read()
try: j=json.loads(raw)
except Exception: print("invalid JSON"); sys.exit(1)
d=j.get("detail","")
print("ok" if d=="ok mode=shadow" else "detail mismatch"); sys.exit(0 if d=="ok mode=shadow" else 1)' 2>/dev/null)"; hrc=$?
      if [ "$hrc" -eq 0 ]; then record PASS "runtime.sink_health" "200 detail=ok mode=shadow (shadow, no codeg)"; else record FAIL "runtime.sink_health" "200 but ${RES:-parse error} (not shadow)"; fi
    fi
  fi
fi
# No orphan/phantom process when endpoints are down
PROCS="$(ps -eo pid=,args= 2>/dev/null | awk '/bridge laneq (serve|sink)( |$)/ && !/awk/ {print}' || true)"
if [ -n "$PROCS" ]; then
  if [ "$SERVE_REACH" = 1 ] && [ "$SINK_REACH" = 1 ]; then
    record PASS "runtime.process_no_orphan" "live laneq process matches both healthy loopback endpoints"
  else
    record UNKNOWN "runtime.process_no_orphan" "laneq process exists but both health endpoints did not answer 200"
  fi
elif [ "$SERVE_REACH" = 1 ] || [ "$SINK_REACH" = 1 ]; then
  record FAIL "runtime.process_no_orphan" "health endpoint answered without a matching live process"
else
  record PASS "runtime.process_no_orphan" "no bridge laneq serve/sink process and both endpoints refused/absent"
fi

printf '\nSUMMARY pass=%d fail=%d unknown=%d\n' "$PASS_N" "$FAIL_N" "$UNKNOWN_N"
if [ "$FAIL_N" -gt 0 ]; then exit 1; fi
if [ "$UNKNOWN_N" -gt 0 ]; then exit 2; fi
exit 0
