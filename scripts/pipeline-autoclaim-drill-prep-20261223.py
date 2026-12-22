#!/usr/bin/env python3
"""Fail-first drill prep for pipeline auto-claim / UNKNOWN hold / escape hatch.

Runs the real ``deploy/deploy_agent.py`` CLI (``serve --once`` and ``trigger``)
against disposable temp SQLite DBs, a temp state dir, a temp fake repo root
(ACP sync stub), and a fake docker executable.  It never touches production
DB/state/containers/credentials and never enables auto-claim in production.

Required slice checks:
  1. DEPLOY_READY claim gate stays default-deny:
       - PIPELINE_ENABLED=0 (even with AUTO_CLAIM=1) claims nothing;
       - both env keys unset claims nothing (pipeline_enabled=true, auto_claim=false);
       - explicit PIPELINE_ENABLED=1 + AUTO_CLAIM=1 still claims through real CLI.
  2. Layer-1 observation UNKNOWN must hold, never roll back, and must not move
     the current deployment pointer or run cleanup.
  3. Escape switch is an audited bypass:
       - normal gate refusal has no docker side effects;
       - BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH=1 / --escape-hatch bypasses pre-deploy
         gates and records report.escape_hatch.used + meta.escape_hatch_used
         (the audit survives a later refused run);
       - it never bypasses MIN_AGENT_VERSION or ROLLED_BACK_SHA refusal.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass
from pathlib import Path

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parent.parent

FAKE_DOCKER = r'''#!/usr/bin/env python3
import hashlib, json, os, sys
from pathlib import Path
state_path = Path(os.environ["FAKE_DOCKER_STATE"])
log_path = Path(os.environ["FAKE_DOCKER_LOG"])
args = sys.argv[1:]
with log_path.open("a", encoding="utf-8") as fh:
    fh.write(json.dumps(args) + "\n")
state = json.loads(state_path.read_text()) if state_path.exists() else {"containers": {}, "images": {}}
state.setdefault("containers", {})
state.setdefault("images", {})

def save():
    state_path.write_text(json.dumps(state, sort_keys=True))

def ensure_image(ref):
    if ref in state["images"]:
        return ref
    for iid, info in state["images"].items():
        if info.get("ref") == ref:
            return iid
    iid = "img-" + hashlib.sha256(str(ref).encode()).hexdigest()[:16]
    state["images"][iid] = {
        "id": iid,
        "ref": str(ref),
        "digest": "sha256:" + hashlib.sha256(("drill:" + str(ref)).encode()).hexdigest(),
    }
    return iid

if not args:
    sys.exit(1)
cmd = args[0]
if cmd == "inspect":
    if state.get("always_unknown") or (state.get("unknown_after_run") and state.get("run_seen")):
        sys.stderr.write("daemon unavailable (simulated UNKNOWN)\n")
        sys.exit(1)
    name = args[1]
    cur = state["containers"].get(name)
    if not cur:
        print("[]")
        sys.exit(0)
    print(json.dumps([{
        "Id": cur["id"],
        "Image": cur["image_id"],
        "RestartCount": cur.get("restart_count", 0),
        "State": {"Running": cur.get("running", False), "Status": cur.get("status", "exited")},
        "Config": {"Image": cur.get("image_ref", ""), "Labels": cur.get("labels", {})},
    }]))
    sys.exit(0)
if cmd == "image" and len(args) >= 2 and args[1] == "inspect":
    ref = args[2]
    iid = ensure_image(ref)
    info = state["images"][iid]
    print(json.dumps([{"Id": iid, "RepoDigests": [info["ref"] + "@" + info["digest"]]}]))
    save()
    sys.exit(0)
if cmd == "pull":
    ensure_image(args[1])
    save()
    sys.exit(0)
if cmd == "run":
    value_opts = {
        "--name", "--label", "--restart", "--network", "--user", "--memory",
        "--env-file", "-e", "-v", "--stop-timeout", "--workdir", "--entrypoint",
        "--health-cmd", "--health-interval", "--health-timeout",
        "--health-start-period", "--health-retries", "--log-driver", "--log-opt",
        "--dns", "--pid", "--cap-drop", "--security-opt", "--sysctl", "--tmpfs",
    }
    name = None
    labels = {}
    positional = []
    i = 1
    while i < len(args):
        tok = args[i]
        if tok == "--name":
            name = args[i + 1]
            i += 2
        elif tok == "--label":
            key, _, value = args[i + 1].partition("=")
            labels[key] = value
            i += 2
        elif tok in value_opts:
            i += 2
        elif tok.startswith("-"):
            i += 1
        else:
            positional.append(tok)
            i += 1
    ref = positional[0] if positional else "unknown"
    iid = ensure_image(ref)
    state["containers"][name] = {
        "id": "cnt-" + str(name),
        "image_id": iid,
        "image_ref": ref,
        "running": True,
        "status": "running",
        "restart_count": 0,
        "labels": labels,
    }
    state["run_seen"] = True
    save()
    print("cnt-" + str(name))
    sys.exit(0)
if cmd == "tag":
    save()
    sys.exit(0)
if cmd == "stop":
    name = args[-1]
    cur = state["containers"].get(name)
    if cur is not None:
        cur["running"] = False
        cur["status"] = "exited"
    save()
    sys.exit(0)
if cmd == "rename":
    old, new = args[1], args[2]
    if old in state["containers"]:
        state["containers"][new] = state["containers"].pop(old)
    save()
    sys.exit(0)
if cmd == "rm":
    for tok in args[1:]:
        if not tok.startswith("-"):
            state["containers"].pop(tok, None)
    save()
    sys.exit(0)
if cmd == "start":
    name = args[-1]
    cur = state["containers"].get(name)
    if cur is not None:
        cur["running"] = True
        cur["status"] = "running"
    save()
    sys.exit(0)
if cmd in ("ps", "images"):
    save()
    sys.exit(0)
save()
sys.exit(0)
'''

ACP_STUB = r'''#!/usr/bin/env python3
import argparse, hashlib, json, sys
from pathlib import Path
p = argparse.ArgumentParser()
p.add_argument("--image")
p.add_argument("--docker")
p.add_argument("--cache-root")
p.add_argument("--backup-root")
p.add_argument("--manifest-out")
p.add_argument("--previous-image-id")
p.add_argument("--rollback")
a = p.parse_args()
if a.rollback:
    sys.exit(0)
target = Path(__TARGET__)
sha = hashlib.sha256(target.read_bytes()).hexdigest()
Path(a.manifest_out).parent.mkdir(parents=True, exist_ok=True)
Path(a.manifest_out).write_text(json.dumps({
    "schema": 1,
    "binary_sha256": sha,
    "targets": [{
        "target": str(target),
        "action": "unchanged",
        "new_sha256": sha,
        "old_sha256": sha,
    }],
    "image": {"ref": a.image, "new_id": ""},
}), encoding="utf-8")
'''


@dataclass
class Case:
    dir: Path
    repo_root: Path
    spec: Path
    db: Path
    state_dir: Path
    control_env: Path
    fake_docker: Path
    acp_target: Path
    docker_state: Path
    docker_log: Path
    home: Path
    tmp: Path


def load_agent(source_root: Path):
    deploy_dir = source_root / "deploy"
    if str(deploy_dir) not in sys.path:
        sys.path.insert(0, str(deploy_dir))
    import deploy_agent as da  # noqa: E402
    return da


def init_db(path: Path) -> None:
    conn = sqlite3.connect(str(path))
    try:
        conn.executescript(
            """
            CREATE TABLE receipts (
                receipt_id TEXT PRIMARY KEY,
                dispatch_id TEXT NOT NULL UNIQUE,
                trace TEXT NOT NULL DEFAULT '',
                session_id TEXT NOT NULL DEFAULT '',
                transcript_path TEXT NOT NULL DEFAULT '',
                transcript_sha256 TEXT NOT NULL DEFAULT '',
                accepted INTEGER NOT NULL DEFAULT 1,
                received_at INTEGER NOT NULL,
                archived_at INTEGER NOT NULL DEFAULT 0,
                metadata_json TEXT NOT NULL DEFAULT '{}'
            );
            CREATE TABLE idempotency_keys (
                scope TEXT NOT NULL,
                key TEXT NOT NULL,
                request_hash TEXT NOT NULL,
                response_code INTEGER NOT NULL DEFAULT 0,
                response_json TEXT NOT NULL DEFAULT '{}',
                created_at INTEGER NOT NULL,
                expires_at INTEGER NOT NULL,
                PRIMARY KEY (scope, key)
            );
            CREATE TABLE advisory_locks (
                lock_name TEXT PRIMARY KEY,
                owner_instance_id TEXT NOT NULL,
                acquired_at INTEGER NOT NULL,
                heartbeat_at INTEGER NOT NULL,
                expires_at INTEGER NOT NULL
            );
            CREATE TABLE schema_migrations (
                version INTEGER PRIMARY KEY,
                name TEXT NOT NULL,
                checksum TEXT NOT NULL
            );
            INSERT INTO schema_migrations(version, name, checksum)
            VALUES (1, 'drill-init', 'drill-checksum');
            """
        )
        conn.commit()
    finally:
        conn.close()


def make_case(parent: Path, name: str, source_root: Path, da) -> Case:
    case_dir = parent / name
    case_dir.mkdir(parents=True, exist_ok=False)
    repo_root = case_dir / "fake-repo"
    (repo_root / "deploy").mkdir(parents=True)
    home = case_dir / "home"
    home.mkdir()
    tmp = case_dir / "tmp"
    tmp.mkdir()
    acp_target = case_dir / "acp-target.bin"
    acp_target.write_text("acp-remote drill binary\n", encoding="utf-8")
    stub = repo_root / "deploy" / "sync-acp-remote-from-image.py"
    stub.write_text(ACP_STUB.replace("__TARGET__", repr(str(acp_target))), encoding="utf-8")
    stub.chmod(0o755)
    fake_docker = case_dir / "fake-docker.py"
    fake_docker.write_text(FAKE_DOCKER, encoding="utf-8")
    fake_docker.chmod(0o755)
    db = case_dir / "bridge.db"
    init_db(db)
    definition = {
        "image": "${BRIDGE_CONTROL_IMAGE}",
        "restart": "unless-stopped",
        "environment": {},
    }
    container_hash = da.spec_container_hash(definition)
    spec_doc = {
        "schema": da.SPEC_SCHEMA,
        "min_agent_version": "0.1.0",
        "order": ["worker"],
        "default_order": ["worker"],
        "services": {
            "worker": {
                "service": "worker",
                "container_name": "bridge-worker",
                "definition": definition,
                "container_hash": container_hash,
                "env_files": [],
                "profiles": [],
                "default_enabled": True,
            }
        },
        "unknown": [{"field": "image.digest", "reason": "resolved at runtime"}],
    }
    spec = case_dir / "containers.spec.json"
    spec.write_text(json.dumps(spec_doc, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    now = int(time.time())
    control_env = case_dir / "control.env"
    control_env.write_text(
        f"BRIDGE_CRED_EXPIRES={now + 7200}\nBRIDGE_CRED_MAX_EXPIRES={now + 9000}\n",
        encoding="utf-8",
    )
    docker_state = case_dir / "docker-state.json"
    docker_log = case_dir / "docker-log.jsonl"
    return Case(
        dir=case_dir,
        repo_root=repo_root,
        spec=spec,
        db=db,
        state_dir=case_dir / "state",
        control_env=control_env,
        fake_docker=fake_docker,
        acp_target=acp_target,
        docker_state=docker_state,
        docker_log=docker_log,
        home=home,
        tmp=tmp,
    )


def write_pending_request(case: Case, da, sha: str, **extra) -> None:
    conn = da.db_connect(str(case.db))
    try:
        payload = {
            "sha": sha,
            "state": "DEPLOY_READY",
            "requested_at": da.utcnow(),
            "requested_by": "drill-prep",
        }
        payload.update(extra)
        da.db_idem_put(conn, da.READY_SCOPE, sha, payload)
    finally:
        conn.close()


def seed_previous_deployment(case: Case, da, new_sha: str) -> dict:
    spec_ctx = da.load_spec(case.spec, ROOT)
    old_sha = "a" * 40
    old_ref = da.image_ref_for_sha(old_sha)
    old_digest = "sha256:" + "8" * 64
    container_hash = spec_ctx["services"]["worker"]["container_hash"]
    docker_state = {
        "containers": {
            "bridge-worker": {
                "id": "cnt-old",
                "image_id": "img-old",
                "image_ref": old_ref,
                "running": True,
                "status": "running",
                "restart_count": 0,
                "labels": {"bridge.deploy.spec_hash": container_hash},
            }
        },
        "images": {
            "img-old": {"id": "img-old", "ref": old_ref, "digest": old_digest}
        },
        "unknown_after_run": True,
    }
    case.docker_state.write_text(json.dumps(docker_state, sort_keys=True), encoding="utf-8")
    state_payload = {
        "schema": 1,
        "epoch": 0,
        "phase": "deployed",
        "rolled_back_shas": {},
        "current": {
            "sha": old_sha,
            "image_ref": old_ref,
            "image_id": "img-old",
            "digest": old_digest,
            "spec_path": str(case.spec),
            "spec_hash": spec_ctx["_hash"],
            "containers": {
                "worker": {
                    "container": "bridge-worker",
                    "hash": container_hash,
                    "image_id": "img-old",
                    "digest": old_digest,
                }
            },
            "acpbin": {},
            "db_backup": None,
            "applied_at": da.utcnow(),
            "agent_version": "0.1.0",
            "epoch": 0,
        },
        "known_good": {
            "sha": old_sha,
            "image_ref": old_ref,
            "image_ids": ["img-old"],
            "pinned_tag": "bridge-control:known-good",
            "containers": {
                "worker": {
                    "container": "bridge-worker",
                    "hash": container_hash,
                    "image_id": "img-old",
                }
            },
            "spec_path": str(case.spec),
            "spec_status": "known",
            "recorded_at": da.utcnow(),
        },
        "active_run": None,
    }
    conn = da.db_connect(str(case.db))
    try:
        da.save_state(conn, state_payload)
    finally:
        conn.close()
    write_pending_request(case, da, new_sha)
    return {"old_sha": old_sha, "old_ref": old_ref, "container_hash": container_hash}


def run_cli(case: Case, source_root: Path, subcommand: str, *, sha=None,
            extra_args=(), env_extra=None):
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(case.home),
        "LANG": "C.UTF-8",
        "PYTHONDONTWRITEBYTECODE": "1",
        "TMPDIR": str(case.tmp),
        "FAKE_DOCKER_STATE": str(case.docker_state),
        "FAKE_DOCKER_LOG": str(case.docker_log),
    }
    if env_extra:
        env.update(env_extra)
    cmd = [
        sys.executable, "-B", str(source_root / "deploy" / "deploy_agent.py"), subcommand,
    ]
    if subcommand == "serve":
        cmd.append("--once")
    if subcommand == "trigger":
        if not sha:
            raise ValueError("trigger requires sha")
        cmd += ["--sha", sha]
    cmd += [
        "--db", str(case.db),
        "--state-dir", str(case.state_dir),
        "--spec", str(case.spec),
        "--repo-root", str(case.repo_root),
        "--docker", str(case.fake_docker),
        "--control-env", str(case.control_env),
        "--df-path", str(case.dir),
        "--acp-cache-root", str(case.dir / "acp-cache"),
        "--acp-backup-root", str(case.dir / "acp-backups"),
        "--min-free-mb", "0",
        "--min-mem-mb", "0",
        "--min-cred-max-remaining-min", "0",
        "--min-cred-expires-min", "0",
        "--pull-retries", "1",
        "--pull-interval", "0",
        "--grace-seconds", "0",
        "--lock-ttl", "300",
    ]
    cmd.extend(extra_args)
    proc = subprocess.run(
        cmd, capture_output=True, text=True, env=env, timeout=120, check=False,
    )
    return proc, parse_json(proc.stdout), docker_log(case)


def parse_json(text: str):
    raw = (text or "").strip()
    if not raw:
        return None
    try:
        return json.loads(raw)
    except json.JSONDecodeError:
        start = raw.find("{")
        if start >= 0:
            try:
                return json.loads(raw[start:])
            except json.JSONDecodeError:
                return None
    return None


def docker_log(case: Case):
    if not case.docker_log.exists():
        return []
    entries = []
    for line in case.docker_log.read_text(encoding="utf-8").splitlines():
        if line.strip():
            try:
                entries.append(json.loads(line))
            except json.JSONDecodeError:
                entries.append(["<invalid-json>"])
    return entries


def db_state(case: Case, da) -> dict:
    conn = da.db_connect(str(case.db))
    try:
        return da.load_state(conn)
    finally:
        conn.close()


def request_state(case: Case, da, sha: str):
    conn = da.db_connect(str(case.db))
    try:
        row = conn.execute(
            "SELECT response_json FROM idempotency_keys WHERE scope=? AND key=?",
            (da.READY_SCOPE, sha),
        ).fetchone()
        if not row:
            return None
        return json.loads(row["response_json"]).get("state")
    finally:
        conn.close()


def meta_payload(case: Case, da):
    conn = da.db_connect(str(case.db))
    try:
        row = da.db_idem_get(conn, da.IDEM_SCOPE, "meta")
        return row["payload"] if row and isinstance(row["payload"], dict) else {}
    finally:
        conn.close()


class Checks:
    def __init__(self):
        self.passed = 0
        self.failed = 0

    def check(self, name: str, condition, detail="") -> bool:
        if condition:
            self.passed += 1
            print(f"PASS {name}")
            return True
        self.failed += 1
        clean = " ".join(str(detail or "").split())[:400]
        print(f"FAIL {name}: {clean}")
        return False


def check_claim_gate(chk: Checks, parent: Path, source_root: Path, da) -> None:
    sha = "d" * 40

    # 1a. Kill switch off beats the legacy/alias auto-claim flag.
    case = make_case(parent, "claim-off", source_root, da)
    case.docker_state.write_text(json.dumps({"always_unknown": True}), encoding="utf-8")
    write_pending_request(case, da, sha)
    proc, out, log = run_cli(
        case, source_root, "serve",
        env_extra={"PIPELINE_ENABLED": "0", "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM": "1"},
    )
    chk.check("claim_gate.off.rc0", proc.returncode == 0,
              f"rc={proc.returncode} stderr={proc.stderr[-200:]}")
    chk.check("claim_gate.off.pipeline_disabled",
              isinstance(out, dict) and out.get("pipeline_enabled") is False
              and out.get("auto_claim") is False,
              f"out={json.dumps(out)[:240] if out else None}")
    chk.check("claim_gate.off.no_claim", isinstance(out, dict) and out.get("claimed") is None,
              f"claimed={out.get('claimed') if isinstance(out, dict) else out}")
    chk.check("claim_gate.off.preserves_deploy_ready",
              request_state(case, da, sha) == "DEPLOY_READY",
              f"state={request_state(case, da, sha)}")
    chk.check("claim_gate.off.no_docker_side_effects", log == [],
              f"docker_calls={len(log)}")

    # 1b. Both keys unset: pipeline on but auto-claim stays OFF (default deny).
    case = make_case(parent, "claim-unset", source_root, da)
    case.docker_state.write_text(json.dumps({"always_unknown": True}), encoding="utf-8")
    write_pending_request(case, da, sha)
    proc, out, log = run_cli(case, source_root, "serve", env_extra={})
    chk.check("claim_gate.unset.rc0", proc.returncode == 0,
              f"rc={proc.returncode} stderr={proc.stderr[-200:]}")
    chk.check("claim_gate.unset.default_deny",
              isinstance(out, dict) and out.get("pipeline_enabled") is True
              and out.get("auto_claim") is False and out.get("claimed") is None,
              f"out={json.dumps(out)[:240] if out else None}")
    chk.check("claim_gate.unset.preserves_deploy_ready",
              request_state(case, da, sha) == "DEPLOY_READY",
              f"state={request_state(case, da, sha)}")
    chk.check("claim_gate.unset.no_docker_side_effects", log == [],
              f"docker_calls={len(log)}")

    # 1c. Positive control: explicit on claims through real serve --once path.
    case = make_case(parent, "claim-on", source_root, da)
    case.docker_state.write_text(json.dumps({"always_unknown": True}), encoding="utf-8")
    write_pending_request(case, da, sha)
    proc, out, log = run_cli(
        case, source_root, "serve",
        env_extra={"PIPELINE_ENABLED": "1", "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM": "1"},
    )
    chk.check("claim_gate.on.claims_sha",
              isinstance(out, dict) and out.get("auto_claim") is True
              and (out.get("claimed") or {}).get("sha") == sha,
              f"rc={proc.returncode} out={json.dumps(out)[:240] if out else None}")
    chk.check("claim_gate.on.request_marked_claimed",
              request_state(case, da, sha) == "CLAIMED",
              f"state={request_state(case, da, sha)}")
    chk.check("claim_gate.on.entered_real_deploy_path",
              isinstance(out, dict) and out.get("deploy_rc") == 2
              and (out.get("deploy") or {}).get("stage") == "pre_switch_inspect"
              and any(cmd and cmd[0] == "inspect" for cmd in log),
              f"deploy={json.dumps(out.get('deploy'))[:240] if isinstance(out, dict) else None} log={log}")


def check_unknown_hold(chk: Checks, parent: Path, source_root: Path, da) -> None:
    new_sha = "1" * 40
    case = make_case(parent, "unknown", source_root, da)
    seed = seed_previous_deployment(case, da, new_sha)
    proc, out, log = run_cli(case, source_root, "trigger", sha=new_sha, env_extra={})
    state = db_state(case, da)
    meta = meta_payload(case, da)
    container_state = json.loads(case.docker_state.read_text(encoding="utf-8"))
    run_indexes = [i for i, cmd in enumerate(log) if cmd and cmd[0] == "run"]
    tail_after_run = log[(run_indexes[0] + 1):] if run_indexes else log
    bad_tail = [cmd for cmd in tail_after_run
                if cmd and cmd[0] in ("stop", "rm", "rename", "start")]
    bak_names = [n for n in container_state.get("containers", {})
                 if n.startswith("bridge-worker-bak-")]
    active = state.get("active_run") or {}

    chk.check("unknown.rc2", proc.returncode == 2,
              f"rc={proc.returncode} stderr={proc.stderr[-200:]}")
    chk.check("unknown.report_status",
              isinstance(out, dict) and out.get("status") == "UNKNOWN"
              and out.get("rolled_back") is False,
              f"out={json.dumps(out)[:240] if out else None}")
    chk.check("unknown.state_hold", state.get("phase") == "UNKNOWN_HOLD",
              f"phase={state.get('phase')}")
    chk.check("unknown.active_run_hold",
              active.get("phase") == "unknown_hold"
              and active.get("rollback_attempted") is False,
              f"active_run={json.dumps(active)[:240]}")
    chk.check("unknown.no_rolled_back_shas", state.get("rolled_back_shas") == {},
              f"rolled_back_shas={state.get('rolled_back_shas')}")
    chk.check("unknown.pointer_unmoved",
              (state.get("current") or {}).get("sha") == seed["old_sha"]
              and (state.get("current") or {}).get("image_id") == "img-old",
              f"current={json.dumps(state.get('current'))[:240]}")
    chk.check("unknown.request_marked_unknown",
              request_state(case, da, new_sha) == "UNKNOWN",
              f"state={request_state(case, da, new_sha)}")
    chk.check("unknown.meta_unknown",
              meta.get("last_status") == "UNKNOWN" and meta.get("escape_hatch") is False,
              f"meta={json.dumps(meta)[:240]}")
    chk.check("unknown.had_switch_before_observation",
              bool(run_indexes) and any(cmd and cmd[0] == "stop" for cmd in log)
              and any(cmd and cmd[0] == "rename" for cmd in log)
              and any(cmd and cmd[0] == "run" for cmd in log),
              f"commands={[cmd[0] for cmd in log if cmd]}")
    chk.check("unknown.no_rollback_after_unknown", bad_tail == [],
              f"tail_commands={bad_tail}")
    chk.check("unknown.no_cleanup_on_unknown",
              not any(cmd and cmd[0] == "rm" for cmd in log),
              f"commands={[cmd[0] for cmd in log if cmd]}")
    chk.check("unknown.live_and_bak_not_rolled_back",
              bak_names and container_state["containers"].get("bridge-worker", {}).get("running") is True
              and container_state["containers"][bak_names[0]].get("running") is False,
              f"containers={sorted(container_state.get('containers', {}))}")


def check_escape_switch(chk: Checks, parent: Path, source_root: Path, da) -> None:
    # 3a. Gate refusal without escape: no bypass, no docker side effects.
    sha = "2" * 40
    case = make_case(parent, "escape-refused", source_root, da)
    proc, out, log = run_cli(
        case, source_root, "trigger", sha=sha,
        extra_args=["--min-free-mb", "999999999"], env_extra={},
    )
    state = db_state(case, da)
    meta = meta_payload(case, da)
    chk.check("escape.refused.rc1", proc.returncode == 1,
              f"rc={proc.returncode} stderr={proc.stderr[-200:]}")
    chk.check("escape.refused.status",
              isinstance(out, dict) and out.get("status") == "REFUSED"
              and "df free" in str(out.get("error") or ""),
              f"out={json.dumps(out)[:240] if out else None}")
    chk.check("escape.refused.no_docker_side_effects", log == [],
              f"docker_calls={len(log)}")
    chk.check("escape.refused.no_escape_audit",
              (out or {}).get("escape_hatch") is None
              and meta.get("escape_hatch") is False
              and "escape_hatch_used" not in meta,
              f"meta={json.dumps(meta)[:240]}")
    chk.check("escape.refused.gate_recorded",
              (state.get("last_gate_refusal") or {}).get("reasons"),
              f"last_gate_refusal={json.dumps(state.get('last_gate_refusal'))[:240]}")

    # 3b. Environment escape bypass + audit, then survives a later refused run.
    sha = "3" * 40
    case = make_case(parent, "escape-env", source_root, da)
    case.docker_state.write_text(json.dumps({"containers": {}, "images": {}}),
                                 encoding="utf-8")
    proc, out, log = run_cli(
        case, source_root, "trigger", sha=sha,
        extra_args=["--min-free-mb", "999999999", "--requested-by", "drill-operator"],
        env_extra={"BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH": "1"},
    )
    state = db_state(case, da)
    meta = meta_payload(case, da)
    escape_report = (out or {}).get("escape_hatch") or {}
    bypassed = escape_report.get("bypassed") or []
    chk.check("escape.env.rc0_pass",
              proc.returncode == 0 and isinstance(out, dict) and out.get("status") == "PASS",
              f"rc={proc.returncode} out={json.dumps(out)[:240] if out else None}")
    chk.check("escape.env.report_audit",
              escape_report.get("used") is True
              and any(str(r).startswith("df free") for r in bypassed)
              and bool(escape_report.get("recorded_at")),
              f"escape={json.dumps(escape_report)[:240]}")
    chk.check("escape.env.meta_audit",
              meta.get("escape_hatch") is True
              and meta.get("escape_hatch_used") == bypassed
              and meta.get("last_status") == "PASS",
              f"meta={json.dumps(meta)[:240]}")
    chk.check("escape.env.deployed_pointer",
              state.get("phase") == "deployed"
              and (state.get("current") or {}).get("sha") == sha
              and any(cmd and cmd[0] == "run" for cmd in log),
              f"phase={state.get('phase')} sha={(state.get('current') or {}).get('sha')}")

    second_sha = "4" * 40
    proc2, out2, _log2 = run_cli(
        case, source_root, "trigger", sha=second_sha,
        extra_args=["--min-free-mb", "999999999"], env_extra={},
    )
    meta2 = meta_payload(case, da)
    state2 = db_state(case, da)
    chk.check("escape.audit_survives_later_refusal",
              proc2.returncode == 1
              and isinstance(out2, dict) and out2.get("status") == "REFUSED"
              and meta2.get("escape_hatch") is False
              and meta2.get("escape_hatch_used") == bypassed,
              f"rc={proc2.returncode} meta={json.dumps(meta2)[:240]}")
    chk.check("escape.later_refusal_pointer_unmoved",
              (state2.get("current") or {}).get("sha") == sha,
              f"current={json.dumps(state2.get('current'))[:240]}")

    # 3c. CLI flag form also bypasses gates and records audit.
    flag_sha = "7" * 40
    case = make_case(parent, "escape-flag", source_root, da)
    case.docker_state.write_text(json.dumps({"containers": {}, "images": {}}),
                                 encoding="utf-8")
    proc, out, _log = run_cli(
        case, source_root, "trigger", sha=flag_sha,
        extra_args=["--escape-hatch", "--min-free-mb", "999999999"],
        env_extra={},
    )
    meta = meta_payload(case, da)
    escape_report = (out or {}).get("escape_hatch") or {}
    chk.check("escape.flag.rc0_pass",
              proc.returncode == 0 and isinstance(out, dict)
              and out.get("status") == "PASS" and escape_report.get("used") is True,
              f"rc={proc.returncode} out={json.dumps(out)[:240] if out else None}")
    chk.check("escape.flag.meta_audit",
              bool(meta.get("escape_hatch_used"))
              and any(str(r).startswith("df free") for r in meta.get("escape_hatch_used", [])),
              f"meta={json.dumps(meta)[:240]}")

    # 3d. Escape never bypasses MIN_AGENT_VERSION refusal.
    sha = "5" * 40
    case = make_case(parent, "escape-min-version", source_root, da)
    write_pending_request(case, da, sha, min_agent_version="99.0.0")
    proc, out, log = run_cli(
        case, source_root, "trigger", sha=sha,
        env_extra={"BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH": "1"},
    )
    state = db_state(case, da)
    chk.check("escape.min_version.rc1_refused",
              proc.returncode == 1 and isinstance(out, dict)
              and out.get("status") == "REFUSED"
              and "below request minimum" in str(out.get("error") or ""),
              f"rc={proc.returncode} out={json.dumps(out)[:240] if out else None}")
    chk.check("escape.min_version.not_bypassed",
              (state.get("last_refusal") or {}).get("code") == "MIN_AGENT_VERSION"
              and log == []
              and (out or {}).get("escape_hatch") is None,
              f"last_refusal={state.get('last_refusal')} docker_calls={len(log)}")

    # 3e. Escape never bypasses ROLLED_BACK_SHA refusal.
    sha = "6" * 40
    case = make_case(parent, "escape-rolled-back", source_root, da)
    conn = da.db_connect(str(case.db))
    try:
        da.save_state(conn, {
            "schema": 1, "epoch": 0, "phase": "rolled_back",
            "rolled_back_shas": {sha: {"reason": "drill", "at": da.utcnow()}},
            "current": None, "known_good": None, "active_run": None,
        })
    finally:
        conn.close()
    proc, out, log = run_cli(
        case, source_root, "trigger", sha=sha,
        env_extra={"BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH": "1"},
    )
    state = db_state(case, da)
    chk.check("escape.rolled_back.rc1_refused",
              proc.returncode == 1 and isinstance(out, dict)
              and out.get("status") == "REFUSED"
              and "ROLLED_BACK" in str(out.get("error") or ""),
              f"rc={proc.returncode} out={json.dumps(out)[:240] if out else None}")
    chk.check("escape.rolled_back.not_bypassed",
              (state.get("last_refusal") or {}).get("code") == "ROLLED_BACK_SHA"
              and log == []
              and (out or {}).get("escape_hatch") is None,
              f"last_refusal={state.get('last_refusal')} docker_calls={len(log)}")


def check_registration_face(chk: Checks, source_root: Path) -> None:
    registry = (source_root / "docs" / "lifecycle-registry.md").read_text(encoding="utf-8")
    needed_registry = (
        "PIPELINE_ENABLED",
        "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM",
        "BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH",
        "deploy-agent-escape-hatch",
        "deploy-pipeline-enabled-off",
        "每月演练",
    )
    missing_registry = [needle for needle in needed_registry if needle not in registry]
    chk.check("registration.registry_rows", not missing_registry,
              f"missing={missing_registry}")

    env_example = (source_root / "deploy" / "systemd" / "deploy-agent.env.example").read_text(encoding="utf-8")
    needed_env = (
        "PIPELINE_ENABLED=0",
        "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0",
        "BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH=0",
    )
    missing_env = [needle for needle in needed_env if needle not in env_example]
    chk.check("registration.env_example_defaults_off", not missing_env,
              f"missing={missing_env}")

    unit = (source_root / "deploy" / "systemd" / "bridge-deploy-agent.service").read_text(encoding="utf-8")
    needed_unit = (
        "Environment=PIPELINE_ENABLED=0",
        "Environment=BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0",
    )
    missing_unit = [needle for needle in needed_unit if needle not in unit]
    chk.check("registration.systemd_defaults_off", not missing_unit,
              f"missing={missing_unit}")


def guard_work_dir(path: Path) -> None:
    resolved = path.resolve()
    forbidden = [
        Path("/work/bridge"),
        Path("/home/collin/.local/share/bridge"),
        Path("/home/collin/.local/state/bridge"),
    ]
    for item in forbidden:
        item = item.resolve()
        if resolved == item or item in resolved.parents:
            raise SystemExit(f"refusing to use production/shared path as work dir: {resolved}")


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(
        description="Fail-first drill prep: auto-claim gate / UNKNOWN hold / escape hatch audit",
    )
    parser.add_argument("--repo-root", default=str(ROOT),
                        help="bridge checkout containing deploy/deploy_agent.py (read-only)")
    parser.add_argument("--work-dir", default=None,
                        help="disposable scratch root (default: fresh temp dir)")
    parser.add_argument("--keep-work-dir", action="store_true",
                        help="keep the disposable scratch root for inspection")
    args = parser.parse_args(argv)

    source_root = Path(args.repo_root).resolve()
    if not (source_root / "deploy" / "deploy_agent.py").is_file():
        raise SystemExit(f"deploy_agent.py not found under --repo-root: {source_root}")
    if args.work_dir:
        work_root = Path(args.work_dir).resolve()
        guard_work_dir(work_root)
        work_root.mkdir(parents=True, exist_ok=True)
        scratch = Path(tempfile.mkdtemp(prefix="pipeline-autoclaim-drill-prep-", dir=str(work_root)))
    else:
        scratch = Path(tempfile.mkdtemp(prefix="pipeline-autoclaim-drill-prep-"))

    da = load_agent(source_root)
    chk = Checks()
    try:
        check_claim_gate(chk, scratch, source_root, da)
        check_unknown_hold(chk, scratch, source_root, da)
        check_escape_switch(chk, scratch, source_root, da)
        check_registration_face(chk, source_root)
    finally:
        if args.keep_work_dir:
            print(f"WORK_DIR_KEPT={scratch}")
        else:
            shutil.rmtree(scratch, ignore_errors=True)

    total = chk.passed + chk.failed
    result = "PASS" if chk.failed == 0 else "FAIL"
    print(f"PIPELINE-AUTOCLAIM-DRILL-PREP={result} checks={total}/{total} "
          f"passed={chk.passed} failed={chk.failed}")
    return 0 if chk.failed == 0 else 1


if __name__ == "__main__":
    raise SystemExit(main())
