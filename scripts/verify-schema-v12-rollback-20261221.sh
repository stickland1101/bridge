#!/usr/bin/env bash
# schema v12 (dynconc_shadow_controller) upgrade/snapshot/rollback/downgrade fixtures.
# Uses the real bridge binary (writer/read consumers) plus sqlite3 only for fixture
# setup and evidence queries. Never touches production state paths.
set -u

REPO=$(cd "$(dirname "$0")/.." && pwd)
WORK=${SCHEMA_V12_WORK:-/tmp/lane-schemav12-1403/verify-$$}
mkdir -p "$WORK"
BIN="$WORK/bridge"
SCHEMA_BIN="$WORK/bridge-schema"
MANIFEST="$WORK/schema-manifest.json"
OLD_SRC="$WORK/old-v10-src"
OLD_BIN="$WORK/bridge-v10"
DBT="$WORK/dbt.py"
dbt() { python3 "$DBT" "$@"; }
PASSES=0
FAILS=0
UNKNOWNS=0

record() {
  local status=$1 id=$2; shift 2
  printf '%s %s: %s\n' "$status" "$id" "$*"
  case "$status" in
    PASS) PASSES=$((PASSES+1)) ;;
    FAIL) FAILS=$((FAILS+1)) ;;
    UNKNOWN) UNKNOWNS=$((UNKNOWNS+1)) ;;
  esac
}

cat >"$DBT" <<'PY'
import json, os, shutil, sqlite3, sys

def conn(path):
    c = sqlite3.connect(path, timeout=10)
    c.execute("PRAGMA busy_timeout=10000")
    return c

def meta(path):
    c = conn(path)
    try:
        maxv = c.execute("SELECT COALESCE(MAX(version),0) FROM schema_migrations").fetchone()[0]
        migs = c.execute("SELECT version,name,checksum FROM schema_migrations ORDER BY version").fetchall()
        tables = sorted(r[0] for r in c.execute("SELECT name FROM sqlite_master WHERE type='table'"))
        indexes = sorted(r[0] for r in c.execute("SELECT name FROM sqlite_master WHERE type='index' AND name NOT LIKE 'sqlite_%'"))
        print(json.dumps({"max": maxv, "migrations": migs, "tables": tables, "indexes": indexes}, sort_keys=True))
    finally:
        c.close()

def strip(path, target, manifest_path):
    target = int(target)
    manifest = json.load(open(manifest_path))
    c = conn(path)
    try:
        # Derive every object to drop from the built binary's registry
        # manifest. No layer number or table list is hardcoded here.
        layers = sorted(
            [m for m in manifest["migrations"] if int(m["version"]) > target],
            key=lambda m: int(m["version"]),
            reverse=True,
        )
        for layer in layers:
            for idx in layer.get("indexes", []):
                c.execute("DROP INDEX IF EXISTS " + idx)
            for table in layer.get("tables", []):
                c.execute("DROP TABLE IF EXISTS " + table)
        c.execute("DELETE FROM schema_migrations WHERE version > ?", (target,))
        c.commit()
    finally:
        c.close()

def old_data_set(path, ms):
    c = conn(path)
    try:
        c.execute("""INSERT INTO source_observations(source,revision,observed_at_ms,row_count,fingerprint)
                     VALUES('schema-v12-fixture',7,?,4,?)
                     ON CONFLICT(source) DO UPDATE SET
                       revision=excluded.revision, observed_at_ms=excluded.observed_at_ms,
                       row_count=excluded.row_count, fingerprint=excluded.fingerprint""",
                  (int(ms), "a" * 64))
        c.commit()
    finally:
        c.close()

def old_data_get(path):
    c = conn(path)
    try:
        row = c.execute("SELECT observed_at_ms FROM source_observations WHERE source='schema-v12-fixture'").fetchone()
        print(row[0] if row else "")
    finally:
        c.close()

def counts(path):
    c = conn(path)
    try:
        out = {}
        for t in ("dynconc_policy", "dynconc_state", "dynconc_ticks", "dynconc_metrics"):
            try:
                out[t] = c.execute("SELECT COUNT(*) FROM " + t).fetchone()[0]
            except sqlite3.Error:
                out[t] = None
        try:
            out["policy_revision"] = c.execute("SELECT revision FROM dynconc_policy WHERE id=1").fetchone()[0]
        except Exception:
            out["policy_revision"] = None
        try:
            out["lane_events"] = c.execute("SELECT COUNT(*) FROM lane_events").fetchone()[0]
        except sqlite3.Error:
            out["lane_events"] = None
        print(json.dumps(out, sort_keys=True))
    finally:
        c.close()

def backup(src, dst):
    s = sqlite3.connect(src, timeout=10)
    d = sqlite3.connect(dst)
    try:
        s.backup(d)
        d.commit()
        ic = d.execute("PRAGMA integrity_check").fetchone()[0]
        if ic != "ok":
            raise SystemExit("snapshot integrity_check=" + str(ic))
    finally:
        d.close()
        s.close()

def restore(snap, dst):
    for suffix in ("", "-wal", "-shm"):
        try:
            if suffix == "":
                shutil.copyfile(snap, dst)
            elif os.path.exists(dst + suffix):
                os.remove(dst + suffix)
        except FileNotFoundError:
            pass

def integrity(path):
    c = conn(path)
    try:
        print(c.execute("PRAGMA integrity_check").fetchone()[0])
    finally:
        c.close()

def half_drop_table(path):
    c = conn(path)
    try:
        c.execute("DROP TABLE dynconc_metrics")
        c.commit()
    finally:
        c.close()

def half_missing_row(path):
    c = conn(path)
    try:
        c.execute("DELETE FROM schema_migrations WHERE version=12")
        c.commit()
    finally:
        c.close()

def break_checksum(path):
    c = conn(path)
    try:
        c.execute("UPDATE schema_migrations SET checksum='deadbeef' WHERE version=12")
        c.commit()
    finally:
        c.close()

cmd = sys.argv[1]
args = sys.argv[2:]
if cmd == "meta": meta(args[0])
elif cmd == "strip": strip(args[0], args[1], args[2])
elif cmd == "old-set": old_data_set(args[0], args[1])
elif cmd == "old-get": old_data_get(args[0])
elif cmd == "counts": counts(args[0])
elif cmd == "backup": backup(args[0], args[1])
elif cmd == "restore": restore(args[0], args[1])
elif cmd == "integrity": integrity(args[0])
elif cmd == "half-drop-table": half_drop_table(args[0])
elif cmd == "half-missing-row": half_missing_row(args[0])
elif cmd == "break-checksum": break_checksum(args[0])
else: raise SystemExit("unknown dbt cmd: " + cmd)
PY

if ! go build -C "$REPO" -o "$BIN" ./cmd/bridge; then
  record FAIL build_current_binary "go build ./cmd/bridge failed"
  echo "SUMMARY pass=$PASSES fail=$FAILS unknown=$UNKNOWNS"
  exit 1
fi
record PASS build_current_binary "built current bridge binary"
if ! go build -C "$REPO" -o "$SCHEMA_BIN" ./cmd/bridge-schema; then
  record FAIL build_schema_binary "go build ./cmd/bridge-schema failed"
  echo "SUMMARY pass=$PASSES fail=$FAILS unknown=$UNKNOWNS"
  exit 1
fi
record PASS build_schema_binary "built bridge-schema manifest/verify binary"

# Current schema version and every per-layer table/index assertion are derived
# from the built binary's single migration registry manifest -- never from a
# hardcoded layer number. The migrated derivation DB cross-checks that the
# executor high-water agrees with the manifest.
DERIVE_DB="$WORK/derive-current.db"
if "$SCHEMA_BIN" manifest --json >"$MANIFEST" 2>"$WORK/manifest.err" &&
   CURRENT_SCHEMA=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["current_version"])' "$MANIFEST") &&
   "$BIN" db migrate -db "$DERIVE_DB" -json >"$WORK/derive.out" 2>"$WORK/derive.err"; then
  case "$CURRENT_SCHEMA" in
    ''|*[!0-9]*) record FAIL derive_current_schema "non-numeric CURRENT_SCHEMA='$CURRENT_SCHEMA'" ; echo "SUMMARY pass=$PASSES fail=$FAILS unknown=$UNKNOWNS" ; exit 1 ;;
  esac
  DERIVED_MAX=$(dbt meta "$DERIVE_DB" | python3 -c 'import json,sys; print(json.load(sys.stdin)["max"])')
  if [ "$DERIVED_MAX" != "$CURRENT_SCHEMA" ]; then
    record FAIL derive_current_schema "manifest current=$CURRENT_SCHEMA but migrated DB max=$DERIVED_MAX"
    echo "SUMMARY pass=$PASSES fail=$FAILS unknown=$UNKNOWNS"
    exit 1
  fi
  export CURRENT_SCHEMA MANIFEST
  record PASS derive_current_schema "CURRENT_SCHEMA=$CURRENT_SCHEMA from built binary registry manifest (single source of truth), migrated DB max=$DERIVED_MAX"
else
  record FAIL derive_current_schema "manifest/migrate derivation failed: $(cat "$WORK/manifest.err" "$WORK/derive.err" 2>/dev/null)"
  echo "SUMMARY pass=$PASSES fail=$FAILS unknown=$UNKNOWNS"
  exit 1
fi

# 1. Empty database cold start.
DB="$WORK/empty.db"
if "$BIN" db migrate -db "$DB" -json >"$WORK/empty.out" 2>"$WORK/empty.err" &&
   "$BIN" db health -db "$DB" -json >"$WORK/empty-health.out" 2>"$WORK/empty-health.err"; then
  meta=$(dbt meta "$DB")
  if META="$meta" HEALTH="$(cat "$WORK/empty-health.out")" CURRENT="$CURRENT_SCHEMA" MANIFEST="$MANIFEST" python3 - <<'PY'
import json, os
m = json.loads(os.environ["META"])
cur = int(os.environ["CURRENT"])
h = json.loads(os.environ["HEALTH"])
man = json.load(open(os.environ["MANIFEST"]))
ok = man["current_version"] == cur
ok = ok and m["max"] == cur and [x[0] for x in m["migrations"]] == list(range(1,cur+1))
ok = ok and h.get("health",{}).get("schema_version") == cur
ok = ok and h.get("health",{}).get("binary_schema_version") == cur
for layer in man["migrations"]:
    for t in layer.get("tables", []):
        ok = ok and t in m["tables"]
    for i in layer.get("indexes", []):
        ok = ok and i in m["indexes"]
raise SystemExit(0 if ok else 1)
PY
  then
    record PASS coldstart_empty_db "bridge db migrate+health rc=0, schema=$CURRENT_SCHEMA, all manifest tables/indexes present"
  else
    record FAIL coldstart_empty_db "schema shape mismatch: $meta"
  fi
else
  record FAIL coldstart_empty_db "migrate/health failed: $(cat "$WORK/empty.err" "$WORK/empty-health.err")"
fi

# 2. Highest constructible old version before v12 (v11 shape) upgrades through v12.
DB="$WORK/v11.db"
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
dbt strip "$DB" 11 "$MANIFEST"
dbt old-set "$DB" 424242
v11meta=$(dbt meta "$DB")
if "$BIN" db migrate -db "$DB" -json >"$WORK/v11-up.out" 2>"$WORK/v11-up.err"; then
  meta=$(dbt meta "$DB")
  got=$(dbt old-get "$DB")
  if V11="$v11meta" META="$meta" GOT="$got" CURRENT="$CURRENT_SCHEMA" MANIFEST="$MANIFEST" python3 - <<'PY'
import json, os
v11 = json.loads(os.environ["V11"]); m = json.loads(os.environ["META"])
cur = int(os.environ["CURRENT"])
man = json.load(open(os.environ["MANIFEST"]))
v12 = next(x["version"] for x in man["migrations"] if x["name"] == "dynconc_shadow_controller")
v13 = next(x["version"] for x in man["migrations"] if x["name"] == "lane_events")
ok = v11["max"] == 11 and "dynconc_policy" not in v11["tables"]
ok = ok and m["max"] == cur
names = {x[0]: x[1] for x in m["migrations"]}
ok = ok and names.get(v12) == "dynconc_shadow_controller" and names.get(v13) == "lane_events"
for t in ("dynconc_policy","dynconc_state","dynconc_ticks","dynconc_metrics","lane_events"):
    ok = ok and t in m["tables"]
ok = ok and os.environ["GOT"] == "424242"
raise SystemExit(0 if ok else 1)
PY
  then
    record PASS old_v11_upgrade_through_v12 "v11 -> v$CURRENT_SCHEMA applied v12 dynconc + v13 lane_events, old row preserved"
  else
    record FAIL old_v11_upgrade_through_v12 "post-upgrade mismatch meta=$meta old=$got"
  fi
else
  record FAIL old_v11_upgrade_through_v12 "upgrade rc!=0: $(cat "$WORK/v11-up.err")"
fi

# 3. v12-shaped database (with real dynconc consumer rows) upgrades to current.
DB="$WORK/v12.db"
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
"$BIN" dynconc policy -db "$DB" -set baseline=14 -json >/dev/null 2>&1
"$BIN" dynconc tick -db "$DB" -json >/dev/null 2>&1
dbt old-set "$DB" 515151
dbt strip "$DB" 12 "$MANIFEST"
v12meta=$(dbt meta "$DB")
v12counts=$(dbt counts "$DB")
if "$BIN" db migrate -db "$DB" -json >"$WORK/v12-up.out" 2>"$WORK/v12-up.err"; then
  meta=$(dbt meta "$DB")
  after=$(dbt counts "$DB")
  got=$(dbt old-get "$DB")
  if V12="$v12meta" V12C="$v12counts" META="$meta" AFTER="$after" GOT="$got" CURRENT="$CURRENT_SCHEMA" python3 - <<'PY'
import json, os
v = json.loads(os.environ["V12"]); m = json.loads(os.environ["META"])
vc = json.loads(os.environ["V12C"]); ac = json.loads(os.environ["AFTER"])
cur = int(os.environ["CURRENT"])
ok = v["max"] == 12 and m["max"] == cur
ok = ok and vc["dynconc_policy"] == 1 and vc["dynconc_ticks"] >= 1
ok = ok and ac["dynconc_policy"] == vc["dynconc_policy"]
ok = ok and ac["dynconc_ticks"] == vc["dynconc_ticks"]
ok = ok and ac["dynconc_metrics"] == vc["dynconc_metrics"]
ok = ok and ac["policy_revision"] == 1
ok = ok and os.environ["GOT"] == "515151"
raise SystemExit(0 if ok else 1)
PY
  then
    record PASS v12_upgrade_to_current "v12 -> v$CURRENT_SCHEMA, dynconc rows/policy and old row preserved"
  else
    record FAIL v12_upgrade_to_current "v12=$v12counts after=$after meta=$meta old=$got"
  fi
else
  record FAIL v12_upgrade_to_current "upgrade rc!=0: $(cat "$WORK/v12-up.err")"
fi

# 4. Online snapshot/backup of v12, upgrade original, restore snapshot, reopen.
V12SNAP_SRC="$WORK/v12-snapshot-source.db"
"$BIN" db migrate -db "$V12SNAP_SRC" -json >/dev/null 2>&1
"$BIN" dynconc policy -db "$V12SNAP_SRC" -set baseline=15 -json >/dev/null 2>&1
"$BIN" dynconc tick -db "$V12SNAP_SRC" -json >/dev/null 2>&1
dbt old-set "$V12SNAP_SRC" 616161
dbt strip "$V12SNAP_SRC" 12 "$MANIFEST"
SNAP="$WORK/v12-snapshot.db"
if dbt backup "$V12SNAP_SRC" "$SNAP" &&
   snapint=$(dbt integrity "$SNAP") && [ "$snapint" = "ok" ] &&
   snapcounts=$(dbt counts "$SNAP"); then
  # Advance the live path to v13 and add post-snapshot evidence.
  "$BIN" db migrate -db "$V12SNAP_SRC" -json >/dev/null 2>&1
  "$BIN" dynconc policy -db "$V12SNAP_SRC" -set baseline=16 -json >/dev/null 2>&1
  post=$(dbt counts "$V12SNAP_SRC")
  dbt restore "$SNAP" "$V12SNAP_SRC"
  if "$BIN" db migrate -db "$V12SNAP_SRC" -json >"$WORK/restore.out" 2>"$WORK/restore.err"; then
    restored=$(dbt counts "$V12SNAP_SRC")
    rint=$(dbt integrity "$V12SNAP_SRC")
    got=$(dbt old-get "$V12SNAP_SRC")
    if SNAP="$snapcounts" POST="$post" RESTORED="$restored" RINT="$rint" GOT="$got" python3 - <<'PY'
import json, os
s = json.loads(os.environ["SNAP"]); p = json.loads(os.environ["POST"]); r = json.loads(os.environ["RESTORED"])
ok = s["dynconc_policy"] == 1 and s["dynconc_ticks"] >= 1 and p["policy_revision"] == 2
ok = ok and os.environ["RINT"] == "ok"
ok = ok and r["policy_revision"] == 1 and r["dynconc_ticks"] == s["dynconc_ticks"]
ok = ok and os.environ["GOT"] == "616161"
raise SystemExit(0 if ok else 1)
PY
    then
      record PASS snapshot_backup_restore_v12 "online snapshot/restore rolled v13 path back to v12 snapshot then reopened cleanly"
    else
      record FAIL snapshot_backup_restore_v12 "snap=$snapcounts post=$post restored=$restored integrity=$rint old=$got"
    fi
  else
    record FAIL snapshot_backup_restore_v12 "restored v12 reopen failed: $(cat "$WORK/restore.err")"
  fi
else
  record FAIL snapshot_backup_restore_v12 "backup/integrity failed snapint=${snapint:-?}"
fi

# 5. Explicit schema downgrade v12 -> v11 -> reapply v12/v13 (documented reverse-drop path).
DB="$WORK/downgrade.db"
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
"$BIN" dynconc policy -db "$DB" -set baseline=13 -json >/dev/null 2>&1
dbt old-set "$DB" 727272
dbt strip "$DB" 12 "$MANIFEST"
before_meta=$(dbt meta "$DB")
dbt strip "$DB" 11 "$MANIFEST"
down_meta=$(dbt meta "$DB")
if "$BIN" db migrate -db "$DB" -json >"$WORK/down-up.out" 2>"$WORK/down-up.err"; then
  up_meta=$(dbt meta "$DB")
  got=$(dbt old-get "$DB")
  if DOWN="$down_meta" UP="$up_meta" GOT="$got" CURRENT="$CURRENT_SCHEMA" python3 - <<'PY'
import json, os
d = json.loads(os.environ["DOWN"]); u = json.loads(os.environ["UP"])
cur = int(os.environ["CURRENT"])
ok = d["max"] == 11 and "dynconc_policy" not in d["tables"] and "lane_events" not in d["tables"]
ok = ok and u["max"] == cur and "dynconc_policy" in u["tables"] and "lane_events" in u["tables"]
ok = ok and os.environ["GOT"] == "727272"
raise SystemExit(0 if ok else 1)
PY
  then
    record PASS schema_downgrade_v12_to_v11_reapply "dropped v13/v12 additive tables+rows to v11, reapply rebuilt cleanly preserving older row"
  else
    record FAIL schema_downgrade_v12_to_v11_reapply "down=$down_meta up=$up_meta old=$got"
  fi
else
  record FAIL schema_downgrade_v12_to_v11_reapply "reapply failed: $(cat "$WORK/down-up.err")"
fi

# 6. Older v10 binary pointed at a v12 database must degrade read-only and not overwrite.
if [ ! -x "$OLD_BIN" ]; then
  mkdir -p "$OLD_SRC"
  if git -C "$REPO" archive 09bff67 | tar -x -C "$OLD_SRC" &&
     go build -C "$OLD_SRC" -o "$OLD_BIN" ./cmd/bridge >/dev/null 2>&1; then
    :
  fi
fi
if [ -x "$OLD_BIN" ]; then
  DB="$WORK/old-on-v12.db"
  "$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
  "$BIN" dynconc policy -db "$DB" -set baseline=14 -json >/dev/null 2>&1
  "$BIN" dynconc tick -db "$DB" -json >/dev/null 2>&1
  dbt strip "$DB" 12 "$MANIFEST"
  pre_meta=$(dbt meta "$DB")
  pre_counts=$(dbt counts "$DB")
  "$OLD_BIN" db health -db "$DB" -json >"$WORK/old-health.out" 2>"$WORK/old-health.err"
  hrc=$?
  "$OLD_BIN" db migrate -db "$DB" -json >"$WORK/old-mig.out" 2>"$WORK/old-mig.err"
  mrc=$?
  post_meta=$(dbt meta "$DB")
  post_counts=$(dbt counts "$DB")
  if PREH="$(cat "$WORK/old-health.out")" PREM="$(cat "$WORK/old-mig.out")" HRC="$hrc" MRC="$mrc" PRE="$pre_meta" POST="$post_meta" PREC="$pre_counts" POSTC="$post_counts" python3 - <<'PY'
import json, os
ok = os.environ["HRC"] != "0" and os.environ["MRC"] != "0"
try:
    h = json.loads(os.environ["PREH"])
    m = json.loads(os.environ["PREM"])
    ok = ok and h.get("ok") is False and h.get("health",{}).get("degraded_reason") == "schema_newer"
    ok = ok and h.get("health",{}).get("schema_version") == 12 and h.get("health",{}).get("binary_schema_version") == 10
    ok = ok and m.get("ok") is False and m.get("health",{}).get("degraded_reason") == "schema_newer"
except Exception:
    ok = False
ok = ok and os.environ["PRE"] == os.environ["POST"] and os.environ["PREC"] == os.environ["POSTC"]
raise SystemExit(0 if ok else 1)
PY
  then
    record PASS old_v10_binary_on_v12 "v10 health/migrate exit non-zero degraded=schema_newer, v12 DB logical state unchanged"
  else
    record FAIL old_v10_binary_on_v12 "hrc=$hrc mrc=$mrc health=$(cat "$WORK/old-health.out") mig=$(cat "$WORK/old-mig.out")"
  fi
else
  record UNKNOWN old_v10_binary_on_v12 "could not build v10 binary from git 09bff67 offline; owner=environment/network"
fi

# 7. Repeated startup idempotency.
DB="$WORK/idempotent.db"
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
"$BIN" dynconc policy -db "$DB" -set baseline=13 -json >/dev/null 2>&1
dbt old-set "$DB" 838383
meta1=$(dbt meta "$DB")
cnt1=$(dbt counts "$DB")
ok1=0; ok2=0
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1 && ok1=1
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1 && ok2=1
meta2=$(dbt meta "$DB")
cnt2=$(dbt counts "$DB")
got=$(dbt old-get "$DB")
if [ "$ok1" = 1 ] && [ "$ok2" = 1 ] && [ "$meta1" = "$meta2" ] && [ "$cnt1" = "$cnt2" ] && [ "$got" = "838383" ]; then
  record PASS repeated_start_idempotent "two extra db migrate runs rc=0; migration rows/checksums and v12 rows unchanged"
else
  record FAIL repeated_start_idempotent "ok1=$ok1 ok2=$ok2 meta_equal=$([ "$meta1" = "$meta2" ] && echo y || echo n) count=$cnt1/$cnt2 old=$got"
fi

# 8. Bad/corrupt DB must error and not overwrite.
DB="$WORK/corrupt.db"
printf 'NOT-A-SQLITE-DATABASE-schema-v12-preserve-marker\n' >"$DB"
h1=$(sha256sum "$DB" | awk '{print $1}')
"$BIN" db migrate -db "$DB" -json >"$WORK/corrupt.out" 2>"$WORK/corrupt.err"
rc=$?
h2=$(sha256sum "$DB" | awk '{print $1}')
if [ "$rc" != 0 ] && [ "$h1" = "$h2" ]; then
  record PASS bad_corrupt_file "migrate rc=$rc, file hash unchanged"
else
  record FAIL bad_corrupt_file "rc=$rc hash_equal=$([ "$h1" = "$h2" ] && echo y || echo n)"
fi

# 9. Half-completed DB: schema_migrations advertises v12 but a v12 table is missing.
DB="$WORK/half-missing-table.db"
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
"$BIN" dynconc policy -db "$DB" -set baseline=14 -json >/dev/null 2>&1
dbt old-set "$DB" 949494
dbt strip "$DB" 12 "$MANIFEST"
dbt half-drop-table "$DB"
pre_meta=$(dbt meta "$DB")
pre_counts=$(dbt counts "$DB")
"$BIN" db migrate -db "$DB" -json >"$WORK/half-mig.out" 2>"$WORK/half-mig.err"
mrc=$?
"$BIN" db health -db "$DB" -json >"$WORK/half-health.out" 2>"$WORK/half-health.err"
hrc=$?
post_meta=$(dbt meta "$DB")
post_counts=$(dbt counts "$DB")
if [ "$mrc" != 0 ] && [ "$hrc" != 0 ] && [ "$pre_meta" = "$post_meta" ] && [ "$pre_counts" = "$post_counts" ]; then
  record PASS bad_half_missing_v12_table "migrate rc=$mrc health rc=$hrc, migration rows/checksums and data unchanged"
else
  record FAIL bad_half_missing_v12_table "migrate rc=$mrc health rc=$hrc; expected non-zero and no-overwrite. health_out=$(cat "$WORK/half-health.out")"
fi

# 10. Half-completed DB: v12 tables exist but migration row 12 is absent.
DB="$WORK/half-missing-row.db"
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
"$BIN" dynconc policy -db "$DB" -set baseline=14 -json >/dev/null 2>&1
dbt old-set "$DB" 959595
dbt strip "$DB" 12 "$MANIFEST"
dbt half-missing-row "$DB"
pre_meta=$(dbt meta "$DB")
pre_counts=$(dbt counts "$DB")
"$BIN" db migrate -db "$DB" -json >"$WORK/half-row.out" 2>"$WORK/half-row.err"
rc=$?
post_meta=$(dbt meta "$DB")
post_counts=$(dbt counts "$DB")
if [ "$rc" != 0 ] && [ "$pre_meta" = "$post_meta" ] && [ "$pre_counts" = "$post_counts" ]; then
  record PASS bad_half_missing_v12_row "migrate rc=$rc, no row12 inserted and data/meta unchanged"
else
  record FAIL bad_half_missing_v12_row "rc=$rc meta_same=$([ "$pre_meta" = "$post_meta" ] && echo y || echo n) counts_same=$([ "$pre_counts" = "$post_counts" ] && echo y || echo n)"
fi

# 11. Applied v12 checksum drift must error and not overwrite.
DB="$WORK/checksum.db"
"$BIN" db migrate -db "$DB" -json >/dev/null 2>&1
"$BIN" dynconc policy -db "$DB" -set baseline=14 -json >/dev/null 2>&1
dbt old-set "$DB" 969696
dbt strip "$DB" 12 "$MANIFEST"
dbt break-checksum "$DB"
pre_meta=$(dbt meta "$DB")
pre_counts=$(dbt counts "$DB")
"$BIN" db migrate -db "$DB" -json >"$WORK/chk.out" 2>"$WORK/chk.err"
rc=$?
post_meta=$(dbt meta "$DB")
post_counts=$(dbt counts "$DB")
if [ "$rc" != 0 ] && [ "$pre_meta" = "$post_meta" ] && [ "$pre_counts" = "$post_counts" ]; then
  record PASS bad_v12_checksum_drift "migrate rc=$rc, checksum/data unchanged"
else
  record FAIL bad_v12_checksum_drift "rc=$rc meta_same=$([ "$pre_meta" = "$post_meta" ] && echo y || echo n)"
fi

# 12. Real consumer smoke on a v12 snapshot restored to v13: status + tick read/write.
DB="$WORK/smoke.db"
if dbt restore "$SNAP" "$DB" &&
   "$BIN" db migrate -db "$DB" -json >"$WORK/smoke-mig.out" 2>"$WORK/smoke-mig.err" &&
   "$BIN" dynconc status -db "$DB" -json >"$WORK/smoke-status.out" 2>"$WORK/smoke-status.err" &&
   "$BIN" dynconc tick -db "$DB" -json >"$WORK/smoke-tick.out" 2>"$WORK/smoke-tick.err"; then
  if CURRENT="$CURRENT_SCHEMA" python3 - <<'PY' "$WORK/smoke-status.out" "$WORK/smoke-tick.out" "$WORK/smoke-mig.out"
import json, os, sys
st = json.load(open(sys.argv[1]))
tk = json.load(open(sys.argv[2]))
mg = json.load(open(sys.argv[3]))
cur = int(os.environ["CURRENT"])
ok = st.get("policy",{}).get("baseline") == 15 and st.get("policy",{}).get("revision") == 1
ok = ok and tk.get("decision",{}).get("tick_id","") != ""
ok = ok and mg.get("health",{}).get("status") == "ok" and mg.get("health",{}).get("schema_version") == cur
raise SystemExit(0 if ok else 1)
PY
  then
    record PASS real_consumer_smoke "bridge db migrate + bridge dynconc status + bridge dynconc tick rc=0 on restored snapshot"
  else
    record FAIL real_consumer_smoke "consumer output mismatch"
  fi
else
  record FAIL real_consumer_smoke "smoke command failed: $(cat "$WORK"/smoke-*.err 2>/dev/null | head -5)"
fi

echo "SUMMARY pass=$PASSES fail=$FAILS unknown=$UNKNOWNS work=$WORK"
if [ "$FAILS" != 0 ] || [ "$UNKNOWNS" != 0 ]; then
  exit 1
fi
exit 0
