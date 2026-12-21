#!/usr/bin/env bash
# Deploy-shape cold-start contract for real lane_queue/lane_bindings rows.
#
# The owner writer is only useful in production if the deploy form actually
# exposes the materialization switch and the deploy health gate cannot report
# green while lane_queue/lane_bindings are still empty. This fixture renders
# the reconciler-owner environment from deploy/docker/compose.control.yml (the
# same allowlist Docker Compose passes into the container), starts from an
# absent bridge.db through the real entrypoint + binary, and verifies:
#   1. default deploy shape writes real queue/binding rows;
#   2. BRIDGE_OWNER_MATERIALIZE=0 reaches the container as an escape hatch and
#      leaves lane_queue/lane_bindings at 0 rows;
#   3. when materialization is ON, healthcheck fails closed on those 0 rows;
#   4. when materialization is OFF, healthcheck remains healthy-idle.
# Also pins the compose/systemd/container-spec/docs wiring of the escape key.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/queue-bindings-deploy.XXXXXX")"
BIN="${BRIDGE_BIN:-$WORK/bridge}"
if [ ! -x "$BIN" ]; then
  (cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
fi

echo "fixture_work=$WORK"
echo "binary=$BIN"

python3 - "$ROOT" "$BIN" "$WORK" <<'PY'
from __future__ import annotations

import os
import re
import sqlite3
import subprocess
import sys
from pathlib import Path

import yaml

root = Path(sys.argv[1])
bin_path = Path(sys.argv[2])
work = Path(sys.argv[3])
errors: list[str] = []


def record(ok: bool, label: str, detail: str) -> None:
    print(("PASS " if ok else "FAIL ") + label + ": " + detail)
    if not ok:
        errors.append(label + ": " + detail)


compose_path = root / "deploy/docker/compose.control.yml"
compose = yaml.safe_load(compose_path.read_text(encoding="utf-8"))
svc = (compose.get("services") or {}).get("reconciler-owner") or {}
raw_env = svc.get("environment") or {}

record(
    raw_env.get("BRIDGE_OWNER_MATERIALIZE") == "${BRIDGE_OWNER_MATERIALIZE:-1}",
    "compose.materialize",
    "BRIDGE_OWNER_MATERIALIZE=%r" % raw_env.get("BRIDGE_OWNER_MATERIALIZE"),
)

systemd = (root / "deploy/systemd/bridge-reconciler-owner.service").read_text(encoding="utf-8")
record(
    "Environment=BRIDGE_OWNER_MATERIALIZE=1" in systemd,
    "systemd.materialize",
    "unit must expose Environment=BRIDGE_OWNER_MATERIALIZE=1",
)

spec_text = (root / "deploy/docker/containers.spec.json").read_text(encoding="utf-8")
record(
    "BRIDGE_OWNER_MATERIALIZE" in spec_text,
    "containers.spec.materialize",
    "generated spec must carry the materialization key",
)

env_example = (root / "deploy/docker/control.env.example").read_text(encoding="utf-8")
record(
    "BRIDGE_OWNER_MATERIALIZE" in env_example,
    "doc.env_example",
    "control.env.example must document BRIDGE_OWNER_MATERIALIZE",
)

readme = (root / "deploy/docker/README.control-compose.md").read_text(encoding="utf-8")
record(
    "BRIDGE_OWNER_MATERIALIZE" in readme,
    "doc.readme",
    "README.control-compose.md must document BRIDGE_OWNER_MATERIALIZE",
)

INTERP = re.compile(r"^\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}$")


def resolve(value, overrides: dict[str, str]) -> str:
    if not isinstance(value, str):
        value = str(value)
    m = INTERP.match(value)
    if not m:
        return value
    name, default = m.group(1), m.group(2) or ""
    if name in overrides:
        return overrides[name]
    return os.environ.get(name) or default


def fixture_inputs(tag: str) -> dict[str, str]:
    base = work / tag
    dirs = {
        "home": base / "home",
        "transcripts": base / "transcripts",
        "inbox": base / "inbox",
    }
    for path in dirs.values():
        path.mkdir(parents=True, exist_ok=True)
    ledger = base / "dispatches.jsonl"
    ledger.write_text(
        '{"dispatch_id":"disp-deploy-%s","execution_ref":"exec-deploy-%s","seq":1,'
        '"ts_ms":1766361600000,"kind":"started","agent":"pi",'
        '"lane_id":"lane-deploy-%s","external_id":"ext-deploy-%s"}\n'
        % (tag, tag, tag, tag),
        encoding="utf-8",
    )
    return {
        "HOME": str(dirs["home"]),
        "BRIDGE_DB": str(base / "state/bridge.db"),
        "CODEG_ACP_TRANSCRIPTS": str(dirs["transcripts"]),
        "BRIDGE_LANE_INBOX": str(dirs["inbox"]),
        "BRIDGE_DISPATCH_LEDGER": str(ledger),
        "BRIDGE_TASKS": str(base / "missing-tasks.jsonl"),
        "CODEG_DB": str(base / "missing-codeg.db"),
        "BRIDGE_LANE_QUEUE": str(base / "missing-lane-queue.db"),
        "BRIDGE_PLAN_PATH": "",
        "BRIDGE_RECONCILER_ONCE": "1",
        "BRIDGE_BIN": str(bin_path),
    }


def compose_env(tag: str, *, materialize: str | None = None) -> tuple[dict[str, str], str]:
    fix = fixture_inputs(tag)
    overrides: dict[str, str] = {}
    if materialize is not None:
        overrides["BRIDGE_OWNER_MATERIALIZE"] = materialize
    env: dict[str, str] = {"PATH": os.environ.get("PATH", "/usr/bin:/bin")}
    # Only keys declared in the compose service environment cross the container
    # boundary. Host BRIDGE_OWNER_MATERIALIZE=0 is intentionally NOT copied by
    # hand: it must appear in compose for the escape hatch to be real.
    for key, expr in raw_env.items():
        env[key] = resolve(expr, overrides)
    for key in list(env):
        if key in fix:
            env[key] = fix[key]
    # Harness-only knobs mirror what the local smoke injects for running the
    # built binary outside Docker; they are not materialization switches.
    for key in ("BRIDGE_BIN", "BRIDGE_RECONCILER_ONCE", "HOME"):
        env[key] = fix[key]
    return env, fix["BRIDGE_DB"]


def run_entrypoint(env: dict[str, str], tag: str) -> subprocess.CompletedProcess:
    proc = subprocess.run(
        [str(root / "deploy/docker/entrypoint-reconciler-owner.sh")],
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    print("entrypoint[%s]_rc=%d" % (tag, proc.returncode))
    if proc.stderr:
        print(proc.stderr.strip())
    if proc.stdout:
        print(proc.stdout.strip())
    return proc


def counts(db: str) -> dict[str, int]:
    con = sqlite3.connect("file:%s?mode=ro" % db, uri=True)
    try:
        tables = ["lanes", "lane_events", "dynconc_ticks", "lane_queue", "lane_bindings"]
        return {t: con.execute("SELECT COUNT(*) FROM %s" % t).fetchone()[0] for t in tables}
    finally:
        con.close()


# 1. Default compose-form cold start on an absent DB.
env_on, db_on = compose_env("on")
record(not Path(db_on).exists(), "coldstart.db_absent", "db_before=ABSENT")
proc = run_entrypoint(env_on, "on")
c_on = counts(db_on) if Path(db_on).exists() else {}
print("counts[on]=%r" % (c_on,))
record(proc.returncode == 0, "coldstart.on_rc", "rc=%d" % proc.returncode)
record(
    bool(c_on) and all(c_on.get(t, 0) >= 1 for t in ("lanes", "lane_events", "dynconc_ticks", "lane_queue", "lane_bindings")),
    "coldstart.on_rows",
    "lanes/events/ticks/queue/bindings must all be >=1",
)

# 2. Escape hatch must travel through the compose environment and suppress
# queue/binding materialization while the owner still ticks baseline tables.
env_off, db_off = compose_env("off", materialize="0")
proc = run_entrypoint(env_off, "off")
c_off = counts(db_off) if Path(db_off).exists() else {}
print("counts[off]=%r" % (c_off,))
record(proc.returncode == 0, "escape.entrypoint_rc", "rc=%d" % proc.returncode)
record(
    c_off.get("lane_queue", -1) == 0 and c_off.get("lane_bindings", -1) == 0,
    "escape.zero_queue_bindings",
    "queue=%r bindings=%r (want 0/0)" % (c_off.get("lane_queue"), c_off.get("lane_bindings")),
)
record(
    c_off.get("lanes", 0) >= 1
    and c_off.get("lane_events", 0) >= 1
    and c_off.get("dynconc_ticks", 0) >= 1,
    "escape.still_ticks",
    "lanes/events/ticks must remain >=1",
)

# 3. With materialization ON the deploy health gate must fail closed when the
# queue/binding tables are still empty (using the escape DB above as the RED DB).
hc_env_on = dict(env_on)
hc_env_on.pop("BRIDGE_RECONCILER_ONCE", None)
hc_env_on["BRIDGE_DB"] = db_off
hc = subprocess.run(
    [str(root / "deploy/docker/healthcheck-reconciler-owner.sh")],
    env=hc_env_on,
    capture_output=True,
    text=True,
    check=False,
)
print("healthcheck[on_zero_queue]_rc=%d stderr=%s" % (hc.returncode, hc.stderr.strip()))
record(
    hc.returncode != 0
    and "lane_queue" in hc.stderr
    and "lane_bindings" in hc.stderr,
    "healthcheck.fail_closed_zero_rows",
    "rc=%d stderr=%r" % (hc.returncode, hc.stderr.strip()),
)

# 4. With the escape hatch explicitly OFF, healthy-idle is allowed.
hc_env_off = dict(env_off)
hc_env_off.pop("BRIDGE_RECONCILER_ONCE", None)
hc_env_off["BRIDGE_DB"] = db_off
hc_off = subprocess.run(
    [str(root / "deploy/docker/healthcheck-reconciler-owner.sh")],
    env=hc_env_off,
    capture_output=True,
    text=True,
    check=False,
)
print("healthcheck[off_zero_queue]_rc=%d" % hc_off.returncode)
record(
    hc_off.returncode == 0,
    "healthcheck.escape_healthy_idle",
    "rc=%d stderr=%r" % (hc_off.returncode, hc_off.stderr.strip()),
)

if errors:
    print("RESULT=FAIL queue_bindings_deploy_contract failures=%d" % len(errors))
    sys.exit(1)
print("RESULT=PASS queue_bindings_deploy_contract")
PY
