#!/usr/bin/env bash
# Acceptance for fix/canary-owner-deploy-manifest-20261221.
#
# Exercises the real modules (no mocks):
#   1. deploy-manifest CLI validates the checked-in five-piece placeholder
#      manifest and reports UNKNOWN (rc=2), never PASS.
#   2. deploy-atomic.py preflight parks the placeholder manifest as UNKNOWN.
#   3. A fully filled fixture pin file passes precheck (rc=0) and drifts FAIL.
#   4. The rollback point pins f3d96344f2c4161f9efa5454f066d4bbc948657c.
#   5. postdeploy-five-table-canary-acceptance.py FAILS (rc=1) on missing DB
#      and on a freshly migrated schema with the five tables at 0 rows; it
#      also fails without a canary row, yields UNKNOWN (rc=2) for an UNKNOWN
#      canary, and PASSES (rc=0) only with five real rows + passed canary.
set -euo pipefail

repo="${REPO_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
base_tmp="${TMPDIR:-/tmp}"
work="$(mktemp -d "$base_tmp/canary-owner-deploy-manifest.XXXXXX")"
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

manifest="$repo/reports/canary-owner-deploy-manifest-20261221-manifest.json"
pins="$repo/reports/canary-owner-deploy-manifest-20261221-pins.json"
postdeploy="$repo/scripts/postdeploy-five-table-canary-acceptance.py"

dm="$work/deploy-manifest"
bridge="$work/bridge"
empty="$work/empty-observe"
mkdir -p "$empty"

echo "STEP build real CLIs"
(cd "$repo" && go build -o "$dm" ./cmd/deploy-manifest)
echo "BUILD_DEPLOY_MANIFEST_RC=0"
(cd "$repo" && go build -o "$bridge" ./cmd/bridge)
echo "BUILD_BRIDGE_RC=0"

echo "STEP checked-in manifest contract: five pieces UNKNOWN + pins + rollback commit"
python3 - "$manifest" "$pins" <<'PY'
import json, sys
manifest_path, pins_path = sys.argv[1:3]
with open(manifest_path, encoding="utf-8") as fh:
    m = json.load(fh)
with open(pins_path, encoding="utf-8") as fh:
    p = json.load(fh)
assert m["version"] == 1, "manifest version"
assert m["release_id"] == "canary-owner-deploy-20261221", m.get("release_id")
names = ["bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"]
tag_names = {"bridge_image", "colab_harness"}
for name in names:
    comp = m["components"][name]
    field = "tag" if name in tag_names else "version"
    assert comp == {field: "UNKNOWN", "sha256": "UNKNOWN"}, (name, comp)
    assert m["pins"][name] == {
        "probe": p["components"][name]["probe"],
        "source": p["components"][name]["source"],
    }, ("pin", name)
    assert set(m["pins"][name]) == {"probe", "source"}, ("pin fields", name)
point = m["rollback"]["point"]
commit = "f3d96344f2c4161f9efa5454f066d4bbc948657c"
assert point["rollback_commit"] == commit, point
assert point["previous_release_id"] == "main-f3d96344f2c4", point
assert point["status"] == "UNKNOWN", point
assert point["point_version"] == 1, point
assert "BRIDGE_CRED_TOKEN" not in json.dumps(m, ensure_ascii=False), "credential key leaked"
print("MANIFEST_CONTRACT_RC=0")
PY

if git -C "$repo" cat-file -e \
    f3d96344f2c4161f9efa5454f066d4bbc948657c^{commit} 2>/dev/null; then
  git -C "$repo" merge-base --is-ancestor \
    f3d96344f2c4161f9efa5454f066d4bbc948657c HEAD
  echo "ROLLBACK_COMMIT_GIT_CHECK=OK_ANCESTOR"
else
  echo "ROLLBACK_COMMIT_GIT_CHECK=SKIPPED_SHALLOW_CLONE"
fi

echo "STEP placeholder manifest validates but parks UNKNOWN"
set +e
"$dm" validate --manifest "$manifest"
validate_rc=$?
"$dm" precheck --manifest "$manifest" --observe-dir "$empty" --json \
  > "$work/template-precheck.json" 2>&1
precheck_rc=$?
python3 "$repo/deploy/deploy-atomic.py" preflight --manifest "$manifest" --json \
  > "$work/template-preflight.json" 2>&1
atomic_rc=$?
set -e
echo "TEMPLATE_VALIDATE_RC=$validate_rc"
echo "TEMPLATE_PRECHECK_RC=$precheck_rc"
echo "TEMPLATE_ATOMIC_PREFLIGHT_RC=$atomic_rc"
[ "$validate_rc" -eq 0 ]
[ "$precheck_rc" -eq 2 ]
[ "$atomic_rc" -eq 2 ]
python3 - "$work/template-precheck.json" "$work/template-preflight.json" <<'PY'
import json, sys
pre, atom = sys.argv[1:3]
p = json.load(open(pre, encoding="utf-8"))
a = json.load(open(atom, encoding="utf-8"))
assert p["status"] == "UNKNOWN", p.get("status")
names = ["bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"]
checks = {c["name"]: c for c in p["checks"]}
for name in names:
    assert checks[name]["state"] == "UNKNOWN", checks.get(name)
    assert checks[name].get("probe"), checks.get(name)
assert a["status"] == "UNKNOWN", a.get("status")
print("TEMPLATE_UNKNOWN_SHAPE_RC=0")
PY

echo "STEP filled fixture pins: PASS then drift FAIL"
fixture="$work/fixture"
mkdir -p "$fixture"
for name in bridge_image acp_remote lease_bin local_bin colab_harness; do
  printf 'fivepiece-%s-prod-bytes\n' "$name" > "$fixture/$name"
  printf 'fivepiece-%s-v1\n' "$name" > "$fixture/$name.version"
done
python3 - "$fixture" "$work/pin-full.json" <<'PY'
import hashlib, json, os, sys
fixture, out_path = sys.argv[1:3]
tag_components = {"bridge_image", "colab_harness"}
components = {}
for name in ("bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"):
    path = os.path.join(fixture, name)
    digest = hashlib.sha256(open(path, "rb").read()).hexdigest()
    value = open(path + ".version", encoding="utf-8").read().strip()
    entry = {
        "probe": "file",
        "source": path,
        "sha256": digest,
    }
    entry["tag" if name in tag_components else "version"] = value
    components[name] = entry
with open(out_path, "w", encoding="utf-8") as fh:
    json.dump({"version": 1, "components": components}, fh, indent=2)
    fh.write("\n")
PY
set +e
"$dm" build --out "$work/pinned.json" --observe-dir "$empty" \
  --release-id rel-pinned --created-at 2026-12-21T00:00:00Z \
  --pin-file "$work/pin-full.json" --rollback-json '{}'
pin_build_rc=$?
"$dm" validate --manifest "$work/pinned.json"
pin_validate_rc=$?
"$dm" precheck --manifest "$work/pinned.json" --observe-dir "$empty" \
  > "$work/pinned-precheck.out" 2>&1
pin_precheck_rc=$?
python3 "$repo/deploy/deploy-atomic.py" preflight --manifest "$work/pinned.json" --json \
  > "$work/pinned-preflight.json" 2>&1
pin_atomic_rc=$?
set -e
echo "PIN_BUILD_RC=$pin_build_rc"
echo "PIN_VALIDATE_RC=$pin_validate_rc"
echo "PIN_PRECHECK_RC=$pin_precheck_rc"
echo "PIN_ATOMIC_PREFLIGHT_RC=$pin_atomic_rc"
[ "$pin_build_rc" -eq 0 ]
[ "$pin_validate_rc" -eq 0 ]
[ "$pin_precheck_rc" -eq 0 ]
[ "$pin_atomic_rc" -eq 0 ]
grep -q 'PRECHECK PASS' "$work/pinned-precheck.out"
python3 -c 'import json,sys; assert json.load(open(sys.argv[1]))["status"]=="PASS"' \
  "$work/pinned-preflight.json"
printf 'drifted-local-bin\n' > "$fixture/local_bin"
set +e
"$dm" precheck --manifest "$work/pinned.json" --observe-dir "$empty" \
  > "$work/drift-precheck.out" 2>&1
drift_rc=$?
set -e
echo "DRIFT_PRECHECK_RC=$drift_rc"
[ "$drift_rc" -eq 1 ]
printf 'fivepiece-local_bin-prod-bytes\n' > "$fixture/local_bin"

echo "STEP postdeploy acceptance RED: missing DB"
set +e
python3 "$postdeploy" --db "$work/no-such-bridge.db" > "$work/red-missing.out" 2>&1
red_missing_rc=$?
set -e
cat "$work/red-missing.out"
echo "RED_MISSING_DB_RC=$red_missing_rc"
[ "$red_missing_rc" -eq 1 ]
grep -q 'OVERALL status=FAIL rc=1' "$work/red-missing.out"

echo "STEP postdeploy acceptance RED: migrated schema, five tables still 0 rows"
empty_db="$work/empty.db"
"$bridge" db -db "$empty_db" migrate
migrate_rc=$?
echo "MIGRATE_EMPTY_DB_RC=$migrate_rc"
[ "$migrate_rc" -eq 0 ]
set +e
python3 "$postdeploy" --db "$empty_db" > "$work/red-zero.out" 2>&1
red_zero_rc=$?
set -e
cat "$work/red-zero.out"
echo "RED_ZERO_ROWS_RC=$red_zero_rc"
[ "$red_zero_rc" -eq 1 ]
grep -q 'TABLE lanes rows=0 status=FAIL reason=zero rows' "$work/red-zero.out"
grep -q 'TABLE lane_events rows=0 status=FAIL reason=zero rows' "$work/red-zero.out"
grep -q 'TABLE dynconc_ticks rows=0 status=FAIL reason=zero rows' "$work/red-zero.out"
grep -q 'TABLE dynconc_state rows=0 status=FAIL reason=zero rows' "$work/red-zero.out"
grep -q 'TABLE dynconc_metrics rows=0 status=FAIL reason=zero rows' "$work/red-zero.out"
grep -q 'CANARY .*status=FAIL reason=no persisted deploy_canary_results row' \
  "$work/red-zero.out"
grep -q 'OVERALL status=FAIL rc=1' "$work/red-zero.out"

echo "STEP five tables real rows but no canary row still FAIL"
seeded_db="$work/seeded.db"
cp "$empty_db" "$seeded_db"
python3 - "$seeded_db" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
ts = 1797856000000
con.execute(
    "INSERT INTO lanes(lane_id,state,source,created_at,updated_at) VALUES(?,?,?,?,?)",
    ("lane-smoke-1", "active", "bridge", ts, ts),
)
con.execute(
    "INSERT INTO lane_events(lane_id,kind,created_at) VALUES(?,?,?)",
    ("lane-smoke-1", "reconciled", ts),
)
con.execute(
    "INSERT INTO dynconc_ticks(tick_id,at_ms,mode,old_target,desired,clamped,created_at_ms) "
    "VALUES(?,?,?,?,?,?,?)",
    ("tick-smoke-1", ts, "shadow", 0, 1, 1, ts),
)
con.execute(
    "INSERT INTO dynconc_state(id,target,updated_at_ms) VALUES(1,?,?)",
    (1, ts),
)
con.execute(
    "INSERT INTO dynconc_metrics(tick_id,group_name,known,source,observed_at_ms,payload_json) "
    "VALUES(?,?,?,?,?,?)",
    ("tick-smoke-1", "supply", 1, "smoke", ts, "{}"),
)
con.commit()
con.close()
PY
set +e
python3 "$postdeploy" --db "$seeded_db" > "$work/rows-no-canary.out" 2>&1
no_canary_rc=$?
set -e
cat "$work/rows-no-canary.out"
echo "ROWS_NO_CANARY_RC=$no_canary_rc"
[ "$no_canary_rc" -eq 1 ]
grep -q 'OVERALL status=FAIL rc=1' "$work/rows-no-canary.out"

echo "STEP UNKNOWN canary stays UNKNOWN (never PASS)"
sha="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
cat > "$work/canary-unknown.json" <<EOF
{
  "run_id": "smoke-unknown-1",
  "observed_at_ms": 1797856001000,
  "tag": "bridge-control:local",
  "sha256": "$sha",
  "checks": {
    "spawn": {"ok": true, "duration_ms": 1, "reason": "ok"},
    "capability_exact_repo": {"ok": true, "duration_ms": 1, "reason": "ok"},
    "four_repo_read": {"ok": true, "duration_ms": 1, "reason": "ok"},
    "insteadof": {"ok": false, "unknown": true, "duration_ms": 1, "reason": "probe unavailable"}
  },
  "overall": "unknown",
  "rollback": {"attempted": false, "ok": false},
  "alarm": {"delivered": false}
}
EOF
"$bridge" db -db "$seeded_db" deploy-canary-record -file "$work/canary-unknown.json"
record_unknown_rc=$?
echo "RECORD_UNKNOWN_CANARY_RC=$record_unknown_rc"
[ "$record_unknown_rc" -eq 0 ]
set +e
python3 "$postdeploy" --db "$seeded_db" > "$work/unknown-canary.out" 2>&1
unknown_rc=$?
set -e
cat "$work/unknown-canary.out"
echo "UNKNOWN_CANARY_RC=$unknown_rc"
[ "$unknown_rc" -eq 2 ]
grep -q 'OVERALL status=UNKNOWN rc=2' "$work/unknown-canary.out"

echo "STEP PASS canary + five tables has rows -> PASS"
cat > "$work/canary-pass.json" <<EOF
{
  "run_id": "smoke-pass-1",
  "observed_at_ms": 1797856002000,
  "tag": "bridge-control:local",
  "sha256": "$sha",
  "checks": {
    "spawn": {"ok": true, "duration_ms": 1, "reason": "ok"},
    "capability_exact_repo": {"ok": true, "duration_ms": 1, "reason": "ok"},
    "four_repo_read": {"ok": true, "duration_ms": 1, "reason": "ok"},
    "insteadof": {"ok": true, "duration_ms": 1, "reason": "ok"}
  },
  "overall": "pass",
  "rollback": {"attempted": false, "ok": false},
  "alarm": {"delivered": false}
}
EOF
"$bridge" db -db "$seeded_db" deploy-canary-record -file "$work/canary-pass.json"
record_pass_rc=$?
echo "RECORD_PASS_CANARY_RC=$record_pass_rc"
[ "$record_pass_rc" -eq 0 ]
set +e
python3 "$postdeploy" --db "$seeded_db" \
  --expected-tag bridge-control:local --expected-sha256 "$sha" \
  > "$work/green-canary.out" 2>&1
green_rc=$?
set -e
cat "$work/green-canary.out"
echo "GREEN_FIVE_ROWS_CANARY_RC=$green_rc"
[ "$green_rc" -eq 0 ]
grep -q 'OVERALL status=PASS rc=0' "$work/green-canary.out"
grep -q 'CANARY run_id=smoke-pass-1 overall=pass status=PASS' "$work/green-canary.out"

set +e
python3 "$postdeploy" --db "$seeded_db" --expected-tag other-tag \
  > "$work/mismatch-tag.out" 2>&1
mismatch_rc=$?
set -e
echo "EXPECTED_TAG_MISMATCH_RC=$mismatch_rc"
[ "$mismatch_rc" -eq 1 ]
grep -q 'reason=tag mismatch' "$work/mismatch-tag.out"

echo "ACCEPTANCE_CANARY_OWNER_DEPLOY_MANIFEST_RC=0"
