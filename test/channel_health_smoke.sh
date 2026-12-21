#!/usr/bin/env bash
# End-to-end smoke for the finalized channel-health failover rules (v2).
# Uses only a local fake OpenAI-compatible upstream; never contacts a real model.
set -euo pipefail

BIN="${1:-}"
if [[ -z "$BIN" ]]; then
  echo "usage: $0 /path/to/bridge-binary" >&2
  exit 2
fi
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
FAKE="$ROOT/test/channel_health_fake_upstream.py"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/channel-health-smoke.XXXXXX")"
SERVER_PID=""
cleanup() {
  if [[ -n "$SERVER_PID" ]]; then kill "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT

PORT_FILE="$TMP/port"
python3 "$FAKE" "$PORT_FILE" &
SERVER_PID=$!
for _ in $(seq 1 100); do
  [[ -s "$PORT_FILE" ]] && break
  sleep 0.05
done
PORT="$(cat "$PORT_FILE")"
BASE="http://127.0.0.1:$PORT"

# Dummy env references only; values are generated locally and never printed.
export SMOKE_STABLE_KEY="smoke-dummy-stable-$(date +%s%N)"
export SMOKE_SUBQ_KEY="smoke-dummy-subq-$(date +%s%N)"
export SMOKE_TEMP_KEY="smoke-dummy-temp-$(date +%s%N)"

CFG="$TMP/config.json"
cat >"$CFG" <<JSON
{
  "lane_id": "channel-health-smoke",
  "freshness_s": 300,
  "auth_cooldown_s": 21600,
  "short_cooldown_s": 5,
  "max_cooldown_s": 20,
  "probe_timeout_s": 5,
  "stable_model_inflight_min": 1,
  "stable_model_inflight_max": 2,
  "stable_model_hard_cap": 2,
  "state_path": "$TMP/state/main.json",
  "inbox_root": "$TMP/inbox-main",
  "channels": [
    {"id":"STABLE_MODEL","provider":"gptload","base_url":"$BASE/stable","model":"deepseek-v4.1-flash","api_key_ref":"\$SMOKE_STABLE_KEY","paid":true},
    {"id":"subq","provider":"subq","base_url":"$BASE/subq","model":"smoke-subq-model","api_key_ref":"\$SMOKE_SUBQ_KEY"},
    {"id":"TEMP_MODEL","provider":"temp","base_url":"$BASE/temp","model":"smoke-temp-model","api_key_ref":"\$SMOKE_TEMP_KEY","placeholder":true},
    {"id":"openrouter/free","provider":"openrouter","base_url":"$BASE/openrouter","model":"openrouter/free","api_key_ref":"\$SMOKE_SUBQ_KEY"},
    {"id":"gemini-lite","provider":"gemini-lite","base_url":"$BASE/gemini","model":"gemini-lite-model","api_key_ref":"\$SMOKE_SUBQ_KEY"},
    {"id":"hy","provider":"hy","base_url":"$BASE/hy","model":"hy-model","api_key_ref":"\$SMOKE_SUBQ_KEY"},
    {"id":"claude","provider":"claude","base_url":"$BASE/claude","model":"claude-model","api_key_ref":"\$SMOKE_SUBQ_KEY"},
    {"id":"minimax","provider":"minimax","base_url":"$BASE/minimax","model":"minimax-model","api_key_ref":"\$SMOKE_SUBQ_KEY"}
  ],
  "chains": {
    "p0": ["subq","TEMP_MODEL","openrouter/free","gemini-lite","hy","claude","minimax"],
    "normal": ["subq","TEMP_MODEL","openrouter/free","gemini-lite","hy","claude","minimax"],
    "volume": ["subq","TEMP_MODEL","openrouter/free","gemini-lite","hy","claude","minimax"]
  }
}
JSON

ctl() { # key mode
  python3 - "$PORT" "$1" "$2" <<'PY' >/dev/null
import sys, urllib.request
port, key, mode = sys.argv[1], sys.argv[2], sys.argv[3]
urllib.request.urlopen(f"http://127.0.0.1:{port}/__control?key={key}&mode={mode}").read()
PY
}
ctl_all_ok() {
  for k in stable subq temp openrouter gemini hy claude minimax; do ctl "$k" ok; done
}
assert_py() { # description code args...
  local desc="$1" code="$2"; shift 2
  python3 - "$desc" "$code" "$@" <<'PY'
import json, sys
desc, code = sys.argv[1], sys.argv[2]
args = sys.argv[3:]
ns = {"json": json}
for i in range(0, len(args), 2):
    ns[args[i]] = args[i+1]
try:
    exec(code, ns)
except AssertionError as e:
    print(f"SMOKE ASSERT FAILED [{desc}]: {e}", file=sys.stderr)
    raise
print(f"SMOKE ASSERT OK: {desc}")
PY
}

echo "=== 1. missing state => no_data (not healthy), finalized usage policy + chain ==="
"$BIN" channel-health status -config "$CFG" -json >"$TMP/status_missing.json"
assert_py "missing state no_data + usage policy" '
s=json.load(open(fn))
assert s["ok"] is True and s["state_missing"] is True
assert s["summary"]["healthy"] == 0 and s["summary"]["no_data"] == 8, s["summary"]
assert all(not c["healthy"] and not c["fresh"] and c["state"] == "no_data" for c in s["channels"])
u=s["usage_policy"]
assert (u["primary"],u["stable_model"],u["stable_model_ref"],u["stable_model_inflight_min"],u["stable_model_inflight_max"],u["stable_model_hard_cap"]) == ("subq","STABLE_MODEL","gptload/deepseek-v4.1-flash",1,2,2), u
' fn "$TMP/status_missing.json"
head -c 900 "$TMP/status_missing.json"; echo

echo "=== 2. all ok => chat+tool probe observed PASS/quota=1, subq primary for p0/normal/volume, STABLE_MODEL binding untouched ==="
ctl_all_ok
"$BIN" channel-health probe -config "$CFG" -json >"$TMP/probe_ok.json"
assert_py "probe ok chat+tool observed PASS" '
s=json.load(open(fn)); assert s["ok"] is True and len(s["results"]) == 8, s
for r in s["results"]:
    assert (r["classification"],r["state"],r["requests"],r.get("cooldown_until_ms",0),r["observed_pass"],r["quota"]) == ("ok","closed",2,0,True,1), r
' fn "$TMP/probe_ok.json"
cat "$TMP/probe_ok.json"
for kind in p0 normal volume; do
  "$BIN" channel-health decide -config "$CFG" -kind "$kind" -json >"$TMP/decide_ok_$kind.json"
done
assert_py "decide finalized primary + chain + usage" '
chain=["subq","TEMP_MODEL","openrouter/free","gemini-lite","hy","claude","minimax"]
p0=json.load(open(p0)); normal=json.load(open(normal)); volume=json.load(open(volume))
for d,want,reason in ((p0,"p0","p0_primary_ok"),(normal,"normal","normal_primary_ok"),(volume,"volume","volume_primary_ok")):
    assert (d["action"],d["channel"],d["reason"],d["alert"],d["degraded"]) == ("dispatch","subq",reason,False,False), d
    assert d["chain"] == chain, d["chain"]
    assert d["stable_model_binding"] == "gptload/deepseek-v4.1-flash", d
    u=d["usage_policy"]
    assert (u["primary"],u["stable_model_inflight_min"],u["stable_model_inflight_max"],u["stable_model_hard_cap"]) == ("subq",1,2,2), u
' p0 "$TMP/decide_ok_p0.json" normal "$TMP/decide_ok_normal.json" volume "$TMP/decide_ok_volume.json"
cat "$TMP/decide_ok_p0.json"

echo "=== 3. 401/402 single confirmation => open 6h; 429/503 need two consecutive failures ==="
ctl stable auth; ctl openrouter payment; ctl subq rate; ctl temp down
for k in gemini hy claude minimax; do ctl "$k" ok; done
"$BIN" channel-health probe -config "$CFG" -state "$TMP/state/thresholds.json" -inbox-root "$TMP/inbox-thresholds" -json >"$TMP/probe_fail1.json"
assert_py "first probe: 401/402 open 6h; single 429/503 counts only" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}; now=s["generated_at_ms"]
assert (by["STABLE_MODEL"]["classification"],by["STABLE_MODEL"]["code"],by["STABLE_MODEL"]["state"]) == ("auth_disabled","API_KEY_DISABLED","open"), by["STABLE_MODEL"]
assert by["STABLE_MODEL"]["consecutive_failures"] == 1 and by["STABLE_MODEL"]["cooldown_until_ms"] - now >= 6*3600*1000, by["STABLE_MODEL"]
assert (by["openrouter/free"]["classification"],by["openrouter/free"]["code"],by["openrouter/free"]["state"]) == ("auth_disabled","PAYMENT_REQUIRED","open"), by["openrouter/free"]
assert by["openrouter/free"]["consecutive_failures"] == 1 and by["openrouter/free"]["cooldown_until_ms"] - now >= 6*3600*1000, by["openrouter/free"]
for cid,cls,code in (("subq","rate_limited","RATE_LIMITED"),("TEMP_MODEL","upstream_down","UPSTREAM_UNAVAILABLE")):
    r=by[cid]
    assert (r["classification"],r["code"],r["state"],r["consecutive_failures"],r["requests"]) == (cls,code,"closed",1,1), r
    assert r.get("cooldown_until_ms",0) == 0 and r["observed_pass"] is False and r["quota"] == 0, r
' fn "$TMP/probe_fail1.json"
"$BIN" channel-health probe -config "$CFG" -state "$TMP/state/thresholds.json" -inbox-root "$TMP/inbox-thresholds" -json >"$TMP/probe_fail2.json"
assert_py "second probe: 429/503 open at failures=2 with exponential 10s cooldown" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}; now=s["generated_at_ms"]
for cid in ("STABLE_MODEL","openrouter/free"):
    r=by[cid]; assert r["skipped"] is True and r["requests"] == 0 and r["state"] == "open", r
for cid,cls,code in (("subq","rate_limited","RATE_LIMITED"),("TEMP_MODEL","upstream_down","UPSTREAM_UNAVAILABLE")):
    r=by[cid]
    assert (r["classification"],r["code"],r["state"],r["consecutive_failures"]) == (cls,code,"open",2), r
    assert 8000 <= r["cooldown_until_ms"] - now <= 12000, r
    assert r["observed_pass"] is False and r["quota"] == 0, r
' fn "$TMP/probe_fail2.json"
assert_py "open transition events recorded" '
import glob, json
files=glob.glob(root+"/*-milestone-*.json")
assert len(files) >= 4, files
evs=[json.load(open(f)) for f in files]
assert any(e["channel"]=="STABLE_MODEL" and e["to_state"]=="open" and e["classification"]=="auth_disabled" and e.get("cooldown_until_ms") for e in evs), evs
assert any(e["channel"]=="openrouter/free" and e["to_state"]=="open" and e["classification"]=="auth_disabled" for e in evs), evs
assert sum(e["channel"] in ("subq","TEMP_MODEL") and e["to_state"]=="open" for e in evs) == 2, evs
' root "$TMP/inbox-thresholds/channel-health-smoke"
"$BIN" channel-health decide -config "$CFG" -state "$TMP/state/thresholds.json" -kind p0 -json >"$TMP/decide_alldown.json"
assert_py "P0 subq open/TEMP unobserved/openrouter open => gemini-lite degraded alert" '
d=json.load(open(fn))
assert (d["action"],d["channel"],d["reason"],d["alert"],d["degraded"]) == ("dispatch","gemini-lite","p0_primary_unhealthy_degraded_to_gemini-lite",True,True), d
assert any(x.startswith("TEMP_MODEL:") and ("placeholder_not_observed_quota_zero" in x or x.endswith(":no_data")) for x in d["rejected"]), d
assert "openrouter/free:open:auth_disabled" in d["rejected"], d
' fn "$TMP/decide_alldown.json"
cat "$TMP/probe_fail2.json"
cat "$TMP/decide_alldown.json"

echo "=== 4. timeout single failure counts only, second consecutive opens ==="
ctl_all_ok; ctl subq slow
"$BIN" channel-health probe -config "$CFG" -state "$TMP/state/timeout.json" -inbox-root "$TMP/inbox-timeout" -timeout 100ms -json >"$TMP/probe_timeout1.json"
assert_py "timeout classification + count only" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}
r=by["subq"]; assert (r["classification"],r["code"],r["stage"],r["state"],r["consecutive_failures"]) == ("timeout","timeout","chat","closed",1), r
assert r.get("cooldown_until_ms",0)==0 and r["observed_pass"] is False and r["quota"]==0, r
assert by["TEMP_MODEL"]["classification"]=="ok", by["TEMP_MODEL"]
' fn "$TMP/probe_timeout1.json"
"$BIN" channel-health probe -config "$CFG" -state "$TMP/state/timeout.json" -inbox-root "$TMP/inbox-timeout" -timeout 100ms -json >"$TMP/probe_timeout2.json"
assert_py "second timeout opens" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}
r=by["subq"]; assert (r["classification"],r["state"],r["consecutive_failures"])==("timeout","open",2), r
assert 8000 <= r["cooldown_until_ms"] - s["generated_at_ms"] <= 12000, r
' fn "$TMP/probe_timeout2.json"

echo "=== 5. cooldown skip, half-open double-200 recovery, events ==="
ctl_all_ok; ctl subq down; ctl temp down
S5="$TMP/state/recovery.json"; I5="$TMP/inbox-recovery"
"$BIN" channel-health probe -config "$CFG" -state "$S5" -inbox-root "$I5" -json >/dev/null
"$BIN" channel-health probe -config "$CFG" -state "$S5" -inbox-root "$I5" -json >/dev/null
"$BIN" channel-health probe -config "$CFG" -state "$S5" -inbox-root "$I5" -json >"$TMP/probe_skip.json"
assert_py "inside cooldown skipped zero requests" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}
for cid in ("subq","TEMP_MODEL"):
    r=by[cid]; assert r["skipped"] is True and r["requests"]==0 and r["state"]=="open", r
' fn "$TMP/probe_skip.json"
sleep 10.2
ctl subq ok; ctl temp ok
"$BIN" channel-health probe -config "$CFG" -state "$S5" -inbox-root "$I5" -json >"$TMP/probe_halfopen.json"
assert_py "half-open recovers only after chat+tool double-200" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}
for cid in ("subq","TEMP_MODEL"):
    r=by[cid]; assert (r["classification"],r["state"],r["requests"],r.get("consecutive_failures",0),r["observed_pass"],r["quota"]) == ("ok","closed",2,0,True,1), r
' fn "$TMP/probe_halfopen.json"
assert_py "half-open transition events include open->half_open->closed probe_ok" '
import glob, json
evs=[json.load(open(f)) for f in glob.glob(root+"/*-milestone-*.json")]
for cid in ("subq","TEMP_MODEL"):
    assert any(e["channel"]==cid and e["from_state"]=="open" and e["to_state"]=="half_open" and e["reason"]=="cooldown_elapsed" for e in evs), (cid, evs)
    assert any(e["channel"]==cid and e["from_state"]=="half_open" and e["to_state"]=="closed" and e["reason"]=="probe_ok" for e in evs), (cid, evs)
' root "$I5/channel-health-smoke"

echo "=== 6. TEMP_MODEL failure resets observation/quota and normal switches back to subq ==="
ctl_all_ok
S6="$TMP/state/tempfail.json"; I6="$TMP/inbox-tempfail"
"$BIN" channel-health probe -config "$CFG" -state "$S6" -inbox-root "$I6" -json >/dev/null
ctl temp down
"$BIN" channel-health probe -config "$CFG" -state "$S6" -inbox-root "$I6" -json >"$TMP/probe_tempfail.json"
assert_py "TEMP failure resets observation quota while counting" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}
r=by["TEMP_MODEL"]; assert (r["state"],r["classification"],r["consecutive_failures"],r["observed_pass"],r["quota"]) == ("closed","upstream_down",1,False,0), r
' fn "$TMP/probe_tempfail.json"
"$BIN" channel-health decide -config "$CFG" -state "$S6" -kind normal -json >"$TMP/decide_temp_fallback.json"
assert_py "TEMP failed => normal falls back to subq" '
d=json.load(open(fn)); assert (d["action"],d["channel"],d["reason"],d["degraded"]) == ("dispatch","subq","temp_model_failed_fallback_subq",True), d
' fn "$TMP/decide_temp_fallback.json"
cat "$TMP/decide_temp_fallback.json"

echo "=== 7. unobserved TEMP (quota 0) skipped; STABLE_MODEL fallback; volume refuses paid STABLE_MODEL ==="
CFG_FB="$TMP/fallback-config.json"
cat >"$CFG_FB" <<JSON
{
  "lane_id": "channel-health-smoke-fallback",
  "state_path": "$TMP/state/fallback.json",
  "inbox_root": "$TMP/inbox-fallback",
  "channels": [
    {"id":"STABLE_MODEL","provider":"gptload","base_url":"$BASE/stable","model":"deepseek-v4.1-flash","api_key_ref":"\$SMOKE_STABLE_KEY","paid":true},
    {"id":"subq","provider":"subq","base_url":"$BASE/subq","model":"smoke-subq-model","api_key_ref":"\$SMOKE_SUBQ_KEY"},
    {"id":"TEMP_MODEL","provider":"temp","base_url":"$BASE/temp","model":"smoke-temp-model","api_key_ref":"\$SMOKE_UNSET_TEMP_KEY","placeholder":true}
  ],
  "chains": {
    "p0": ["subq","TEMP_MODEL"],
    "normal": ["subq","TEMP_MODEL"],
    "volume": ["subq","TEMP_MODEL"]
  }
}
JSON
ctl_all_ok; ctl subq down
"$BIN" channel-health probe -config "$CFG_FB" -json >/dev/null
"$BIN" channel-health probe -config "$CFG_FB" -json >"$TMP/probe_fallback.json"
assert_py "TEMP unresolved no_data, subq open, STABLE observed" '
s=json.load(open(fn)); by={r["channel"]:r for r in s["results"]}
assert (by["subq"]["state"],by["subq"]["consecutive_failures"]) == ("open",2), by["subq"]
assert by["TEMP_MODEL"]["classification"]=="no_data" and by["TEMP_MODEL"]["observed_pass"] is False and by["TEMP_MODEL"]["quota"]==0, by["TEMP_MODEL"]
assert by["STABLE_MODEL"]["classification"]=="ok" and by["STABLE_MODEL"]["observed_pass"] is True and by["STABLE_MODEL"]["quota"]==1, by["STABLE_MODEL"]
' fn "$TMP/probe_fallback.json"
for kind in p0 normal volume; do
  "$BIN" channel-health decide -config "$CFG_FB" -kind "$kind" -json >"$TMP/decide_fb_$kind.json"
done
assert_py "fallback STABLE_MODEL binding unchanged; volume suppresses paid" '
p0=json.load(open(p0)); normal=json.load(open(normal)); volume=json.load(open(volume))
assert (p0["action"],p0["channel"],p0["reason"],p0["degraded"],p0["alert"]) == ("dispatch","STABLE_MODEL","stable_model_fallback",True,True), p0
assert (normal["action"],normal["channel"],normal["reason"],normal["degraded"],normal["alert"]) == ("dispatch","STABLE_MODEL","stable_model_fallback",True,False), normal
for d in (p0,normal):
    assert d["stable_model_binding"] == "gptload/deepseek-v4.1-flash", d
    assert any(x.startswith("TEMP_MODEL:") and ("placeholder_not_observed_quota_zero" in x or x.endswith(":no_data")) for x in d["rejected"]), d
assert (volume["action"],volume.get("channel",""),volume["reason"],volume["alert"]) == ("no_dispatch","","volume_no_healthy_free_channel_paid_suppressed",True), volume
assert "STABLE_MODEL:paid_fallback_suppressed" in volume["rejected"], volume
assert volume["stable_model_binding"] == "gptload/deepseek-v4.1-flash", volume
' p0 "$TMP/decide_fb_p0.json" normal "$TMP/decide_fb_normal.json" volume "$TMP/decide_fb_volume.json"
cat "$TMP/decide_fb_volume.json"

echo "=== 8. forbidden models/families rejected at config validation (1214, gpt family, apimoor) ==="
for spec in "bad1214|DS|gptload|gptload/deepseek-v4.1-flash-1214|deepseek-v4.1-flash-1214" \
            "badgpt|ds|openai|gpt-5|gpt" \
            "badapimoor|apimoor|apimoor|apimoor-model|apimoor"; do
  IFS='|' read -r tag cid prov model token <<<"$spec"
  BADCFG="$TMP/$tag.json"
  cat >"$BADCFG" <<JSON
{
  "state_path": "$TMP/state/$tag.json",
  "channels": [
    {"id":"$cid","provider":"$prov","base_url":"$BASE/stable","model":"$model","api_key_ref":"\$SMOKE_STABLE_KEY"}
  ],
  "chains": {"p0":["$cid"],"normal":["$cid"],"volume":["$cid"]}
}
JSON
  set +e
  "$BIN" channel-health probe -config "$BADCFG" -json >"$TMP/$tag.out" 2>"$TMP/$tag.err"
  BAD_RC=$?
  set -e
  assert_py "forbidden $token rejected" '
raw=open(out).read()+open(err).read()
assert rc != 0, rc
assert "FORBIDDEN" in raw and token in raw, raw
obj=json.load(open(out)); assert obj["ok"] is False and any(token in w for w in obj.get("warnings",[])), obj
' out "$TMP/$tag.out" err "$TMP/$tag.err" rc "$BAD_RC" token "$token"
  cat "$TMP/$tag.out"
done

echo "=== 9. keeper health JSON freshness/usage on all-healthy main state ==="
"$BIN" channel-health status -config "$CFG" -json >"$TMP/status_final.json"
assert_py "status JSON freshness + usage" '
s=json.load(open(fn)); assert s["ok"] is True and s["state_missing"] is False
assert s["summary"]["healthy"] == 8 and s["summary"]["unhealthy"] == 0 and s["summary"]["no_data"] == 0, s["summary"]
for c in s["channels"]:
    assert c["healthy"] is True and c["fresh"] is True and c["last_probe_at"] and c["observed_pass"] is True and c["quota"] == 1, c
u=s["usage_policy"]
assert (u["stable_model_ref"],u["stable_model_inflight_min"],u["stable_model_inflight_max"],u["stable_model_hard_cap"]) == ("gptload/deepseek-v4.1-flash",1,2,2), u
' fn "$TMP/status_final.json"
cat "$TMP/status_final.json"

echo "=== 10. no secret/raw response body in outputs, state, events, or configs ==="
for secret in "$SMOKE_STABLE_KEY" "$SMOKE_SUBQ_KEY" "$SMOKE_TEMP_KEY"; do
  if grep -R -q -- "$secret" "$TMP"; then
    echo "SMOKE ASSERT FAILED: secret leaked into output/state/events" >&2
    exit 1
  fi
done
if grep -R -q -- "RAW_BODY_LEAK_MARKER" "$TMP"; then
  echo "SMOKE ASSERT FAILED: raw upstream response body leaked" >&2
  exit 1
fi
echo "SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed"
