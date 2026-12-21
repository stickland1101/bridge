#!/usr/bin/env bash
# SCHED-TELEMETRY-POLICY phase-0 acceptance: real collect pass + CLI queries +
# backward-compatible policy skeleton. Must fail on pre-implementation tree.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="${TMPDIR:-/tmp}/sched-telemetry-policy-acc-$$"
mkdir -p "$TMP"
trap 'rm -rf "$TMP"' EXIT
BIN="$TMP/bridge"
(cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)

FIX="$TMP/fixture"
mkdir -p "$FIX"
cat > "$FIX/backends.json" <<'JSON'
{"backends":[
 {"name":"local-a","local":true,"priority":10,"session":true,"exec":true,"max_concurrent":2},
 {"name":"colab-a","url":"http://127.0.0.1:19001","priority":5,"kind":"colab","session":true,"max_concurrent":1}
]}
JSON
cat > "$FIX/leases.json" <<'JSON'
{"version":1,"leases":{"k1":{
 "key":"k1","agent":"pi","backend":"local","mode":"local","pid":123,
 "created_at":1700000000,"heartbeat_at":1700000005
}}}
JSON
cat > "$FIX/colab-lease.json" <<'JSON'
{"version":1,"leases":[
 {"id":"cl-dead","kind":"colab","backend":"colab-a","status":"lost","role":"active",
  "started":1700000000,"updated":1700000050,"expires_at":1700003600},
 {"id":"cl-repl","kind":"colab","backend":"colab-a","status":"active","role":"active",
  "started":1700000060,"updated":1700000070,"expires_at":1700003600},
 {"id":"cl-drain","kind":"colab","backend":"colab-a","status":"active","role":"active",
  "draining":true,"draining_since":1700000100,"started":1700000000,
  "updated":1700000100,"expires_at":1700003600},
 {"id":"cl-warm","kind":"colab","backend":"colab-b","status":"active","role":"warm",
  "started":1700000200,"updated":1700000210,"expires_at":1700003600},
 {"id":"kg-drain","kind":"kaggle","backend":"kaggle-a","status":"active","role":"active",
  "draining":true,"draining_since":1700000100,"started":1700000000,
  "updated":1700000100,"expires_at":1700003600}
]}
JSON
printf '{"version":1,"leases":[]}\n' > "$FIX/kaggle-lease.json"
printf '{"version":1,"leases":[]}\n' > "$FIX/modelscope-lease.json"
cat > "$FIX/sessions.jsonl" <<'JSONL'
{"ts":1700000000,"id":"s1","kind":"START","trace":"tr-1"}
{"ts":1700000001,"id":"s1","kind":"CONNECT","backend":"colab-a","trace":"tr-1"}
{"ts":1700000005,"id":"s1","kind":"END","backend":"colab-a","code":0,"trace":"tr-1","ms":5000}
JSONL

DB="$TMP/bridge.db"
COMMON=(-db "$DB" -backends "$FIX/backends.json" -leases "$FIX/leases.json"
  -colab-lease "$FIX/colab-lease.json" -kaggle-lease "$FIX/kaggle-lease.json"
  -modelscope-lease "$FIX/modelscope-lease.json" -sessions "$FIX/sessions.jsonl")

"$BIN" db collect-dash "${COMMON[@]}" -once -json > "$TMP/collect1.json"
"$BIN" db collect-dash "${COMMON[@]}" -once -json > "$TMP/collect2.json"
"$BIN" db sched-telemetry -db "$DB" -json > "$TMP/telemetry.json"

cat > "$FIX/old-sched.json" <<'JSON'
{"mode":"observe","local":{"max_local_cli":0}}
JSON
cat > "$FIX/new-sched.json" <<'JSON'
{"mode":"observe","dynamic":{"capacity":7,"breaker":{"enabled":true,"window_s":60,"min_samples":5,"failure_ratio":0.6,"cooldown_s":120}}}
JSON
"$BIN" sched policy -config "$FIX/old-sched.json" -json > "$TMP/policy-old.json"
"$BIN" sched policy -config "$FIX/new-sched.json" -json > "$TMP/policy-new.json"

python3 - "$TMP" <<'PY'
import json, sys
from pathlib import Path
tmp = Path(sys.argv[1])
for name in ("collect1.json", "collect2.json"):
    c = json.loads((tmp / name).read_text())
    assert c.get("ok") is True, (name, c)
    assert c["telemetry"]["present"] is True and c["telemetry"]["rows"] >= 8, (name, c["telemetry"])

t = json.loads((tmp / "telemetry.json").read_text())
assert t.get("ok") is True, t
assert t["schema_version"] == 10, t
life = {r["lease_id"]: r for r in t["lease_lifecycle"]}
assert len(life) >= 5, life
for lid in ("k1", "cl-drain", "cl-warm", "cl-repl"):
    r = life[lid]
    assert r["life_state"] == "alive" and r["censored"] is True, (lid, r)
    assert r["born_at_ms"] > 0 and r["censor_reason"], (lid, r)
dead = life["cl-dead"]
assert dead["life_state"] == "dead" and dead["censored"] is False, dead
assert dead["died_at_ms"] > 0 and dead["death_reason"], dead

rep = {r["observation_key"]: r for r in t["replenish_observations"]}
drain = rep["drain:colab:cl-drain"]
assert drain["status"] == "completed" and drain["duration_ms"] == 110000, drain
assert drain["trigger_kind"] == "drain" and drain["replacement_lease_id"] == "cl-warm", drain
death = rep["death:colab:cl-dead"]
assert death["status"] == "completed" and death["duration_ms"] == 20000, death
assert death["replacement_lease_id"] == "cl-repl", death
cens = rep["drain:kaggle:kg-drain"]
assert cens["status"] == "in_progress" and cens["duration_ms"] is None and cens["censor_reason"], cens

old = json.loads((tmp / "policy-old.json").read_text())
assert old["ok"] is True and old["policy"]["mode"] == "observe", old
d = old["policy"]["dynamic"]
assert d["capacity"] == 0, d
assert d["breaker"]["window_s"] > 0 and d["breaker"]["min_samples"] > 0, d
assert 0 < d["breaker"]["failure_ratio"] <= 1 and d["breaker"]["cooldown_s"] > 0, d

new = json.loads((tmp / "policy-new.json").read_text())
dn = new["policy"]["dynamic"]
assert dn["capacity"] == 7 and dn["breaker"]["window_s"] == 60, dn
assert dn["breaker"]["min_samples"] == 5 and abs(dn["breaker"]["failure_ratio"] - 0.6) < 1e-9, dn
print("ACCEPTANCE_OK lifecycle=%d replenish=%d schema=%d capacity=%d" % (
    len(life), len(rep), t["schema_version"], d["capacity"]))
PY
