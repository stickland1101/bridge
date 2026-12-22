#!/usr/bin/env python3
"""Autodeploy drill r2: two manual shifts + bad-image rollback (shadow only).

This is the executable half of the drill package documented in
``docs/autodeploy-drill-r2-20261222.md``.  It never enables automatic claiming,
never deploys a real container and never writes a production path:

* claim simulation uses the REAL ``deploy/deploy_agent.py`` CLI against an
  isolated temp SQLite DB with ``PIPELINE_ENABLED=0`` and
  ``BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0``; the pending ``DEPLOY_READY`` request is
  shown to stay unclaimed, then the manual claim transition is simulated with
  the same ``set_request_state`` function the real claim path uses;
* the SHA is pinned twice: the train/request SHA in ``pin-<shift>.json`` and the
  five deployment components through the existing
  ``deploy/deploy-manifest.py`` pin-file contract;
* deployment/rollback runs through the REAL ``deploy/deploy-atomic.py`` state
  machine with hermetic apply/canary/rollback hooks in an isolated directory;
* "canary two gates" are two independently judged checks: gate1 = deployed
  artifact shape, gate2 = deep probe.  Shift B's injected bad image passes
  gate1 and fails gate2, which must trigger one rollback and retract the
  known-good pointer without touching git main/beta.

Exit codes: 0 PASS, 1 FAIL/ABORT, 2 UNKNOWN/usage, 3 BLOCKED (Gate0).
Every check prints ``DRILL <status> <id> <detail>``; the same records are
written as JSONL evidence under the isolated root.  Tokens are redacted by the
existing canary Redactor and are never read or copied.
"""

from __future__ import annotations

import argparse
import hashlib
import importlib.util
import json
import os
import re
import shlex
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parent.parent
DEPLOY = ROOT / "deploy"
if str(DEPLOY) not in sys.path:
    sys.path.insert(0, str(DEPLOY))

CONTROL_PLANE_HOST = "hcss-ecs-47d5"
MIN_FREE_BYTES = 20 * 1024 * 1024 * 1024
SHA_RE = re.compile(r"^[0-9a-f]{40}$")
COMPONENTS = ["bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"]
TAG_COMPONENTS = {"bridge_image", "colab_harness"}
PROD_PATHS = [
    Path.home() / ".local" / "state" / "bridge",
    Path("/etc/bridge"),
    Path("/var/lib/bridge"),
]


class DrillStop(Exception):
    def __init__(self, rc: int, status: str, check: str, detail: str):
        super().__init__(detail)
        self.rc = rc
        self.status = status
        self.check = check
        self.detail = detail


def load_local_module(name: str, filename: str):
    spec = importlib.util.spec_from_file_location(name, DEPLOY / filename)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"cannot load {filename}")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


# Reuse the existing production helpers instead of reimplementing them.
import deploy_agent as da  # noqa: E402
import deploy_canary_gate as canary  # noqa: E402
from test_deploy_agent import create_db  # noqa: E402
from test_pipeline_enabled_wiring import run_serve  # noqa: E402

DM = load_local_module("drill_deploy_manifest", "deploy-manifest.py")
ATOMIC = DEPLOY / "deploy-atomic.py"

REDACTOR = canary.Redactor()
for _name in (
    "BRIDGE_CRED_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "GIT_TOKEN",
    "CODEG_TOKEN", "BRIDGE_LANE_DISPATCH_TOKEN", "WEBHOOK_URL",
):
    REDACTOR.add_env_secret(_name)

EVIDENCE: list[dict] = []
EVIDENCE_PATH: Path | None = None
COUNTS = {"PASS": 0, "FAIL": 0, "UNKNOWN": 0, "BLOCKED": 0}


def now_utc() -> str:
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def record(status: str, check_id: str, detail: str) -> None:
    clean = REDACTOR.reason(detail)
    COUNTS[status] = COUNTS.get(status, 0) + 1
    print(f"DRILL {status:<7} {check_id:<34} {clean}", flush=True)
    entry = {"time": now_utc(), "status": status, "id": check_id, "detail": clean}
    EVIDENCE.append(entry)
    if EVIDENCE_PATH is not None:
        with EVIDENCE_PATH.open("a", encoding="utf-8") as fh:
            fh.write(json.dumps(entry, ensure_ascii=False, sort_keys=True) + "\n")


def require(cond: bool, check_id: str, detail: str, rc: int = 1) -> None:
    if cond:
        record("PASS", check_id, detail)
        return
    record("FAIL", check_id, detail)
    raise DrillStop(rc, "FAIL", check_id, detail)


def stop_unknown(check_id: str, detail: str) -> None:
    record("UNKNOWN", check_id, detail)
    raise DrillStop(2, "UNKNOWN", check_id, detail)


def stop_blocked(check_id: str, detail: str) -> None:
    record("BLOCKED", check_id, detail)
    raise DrillStop(3, "BLOCKED", check_id, detail)


def write_json(path: Path, payload: dict, mode: int = 0o600) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text(json.dumps(payload, ensure_ascii=False, indent=2, sort_keys=True) + "\n",
                   encoding="utf-8")
    os.chmod(tmp, mode)
    os.replace(tmp, path)


def read_json(path: Path) -> dict:
    return json.loads(path.read_text(encoding="utf-8"))


def git(repo: Path, *args: str, timeout: float = 60.0) -> subprocess.CompletedProcess:
    env = dict(os.environ)
    env.setdefault("GIT_TERMINAL_PROMPT", "0")
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    return subprocess.run(
        ["git", "-C", str(repo), *args], capture_output=True, text=True,
        timeout=timeout, env=env, stdin=subprocess.DEVNULL,
    )


# --------------------------------------------------------------------------
# Gate0 (positive landing checks, read-only)
# --------------------------------------------------------------------------

def gate0(repo: Path) -> None:
    host = socket.gethostname().strip()
    if host == CONTROL_PLANE_HOST:
        stop_blocked("gate0.host",
                     f"hostname={host} is the control plane; refuse to run drill")
    record("PASS", "gate0.host", f"hostname={host} (not control plane {CONTROL_PLANE_HOST})")

    if not Path("/work").is_dir():
        stop_blocked("gate0.work", "/work missing; zero-write stop")
    record("PASS", "gate0.work", "/work exists")

    top = git(repo, "rev-parse", "--show-toplevel")
    if top.returncode != 0:
        stop_blocked("gate0.repo",
                     f"{repo} is not a git checkout rc={top.returncode}: "
                     f"{top.stderr.strip()[:300]}; check insteadOf then isolated clone")
    record("PASS", "gate0.repo", f"git-top={top.stdout.strip()}")

    eff = git(repo, "ls-remote", "--get-url", "origin")
    effective = eff.stdout.strip()
    if eff.returncode != 0 or "code.stickland.top" not in effective:
        rewrites = git(repo, "config", "--get-regexp", r"url\..*\.insteadof")
        hint = "no GitHub->broker insteadOf found" if rewrites.returncode != 0 else \
            "insteadOf exists but effective origin is not the broker"
        stop_blocked("gate0.broker",
                     f"origin effective={effective or '<empty>'} rc={eff.returncode}; {hint}; "
                     "add rewrite then verify with git ls-remote --get-url origin")
    record("PASS", "gate0.broker", f"effective_origin={effective}")

    usage = shutil.disk_usage("/work")
    if usage.free < MIN_FREE_BYTES:
        stop_blocked("gate0.disk",
                     f"free={usage.free / (1 << 30):.2f}GiB < 20GiB at /work")
    record("PASS", "gate0.disk",
           f"free={usage.free / (1 << 30):.2f}GiB >= 20GiB at /work")


# --------------------------------------------------------------------------
# Shadow root / ref snapshots
# --------------------------------------------------------------------------

def guard_shadow_root(root: Path) -> None:
    resolved = root.expanduser().resolve()
    for prod in PROD_PATHS:
        prod_r = prod.expanduser().resolve()
        if resolved == prod_r or prod_r in resolved.parents:
            require(False, "shadow.root",
                    f"refuse production path {resolved} (under {prod_r})")
    if resolved == ROOT or ROOT in resolved.parents:
        require(False, "shadow.root",
                f"refuse drill root inside the task checkout {ROOT}; use /tmp or /work/<lane>")


def prepare_root(args) -> Path:
    if args.root:
        root = Path(args.root).expanduser().resolve()
        guard_shadow_root(root)
        root.mkdir(parents=True, exist_ok=True)
    else:
        if args.shift == "b":
            raise DrillStop(2, "UNKNOWN", "shadow.root",
                            "--shift b needs --root from the shift-a evidence directory")
        root = Path(tempfile.mkdtemp(prefix="autodeploy-drill-r2-", dir="/tmp"))
        guard_shadow_root(root)
    return root


def refs_snapshot(repo: Path) -> dict:
    snap: dict = {"status": "OK", "refs": {}}
    for name in ("main", "beta"):
        local = None
        for ref in (f"refs/heads/{name}", f"refs/remotes/origin/{name}"):
            p = git(repo, "rev-parse", "--verify", ref)
            if p.returncode == 0 and p.stdout.strip():
                local = p.stdout.strip()
                break
        snap["refs"][f"local_{name}"] = local
    try:
        remote = git(repo, "ls-remote", "origin", "refs/heads/main", "refs/heads/beta")
    except subprocess.TimeoutExpired:
        snap["status"] = "UNKNOWN"
        snap["error"] = "git ls-remote timed out"
        return snap
    if remote.returncode != 0:
        snap["status"] = "UNKNOWN"
        snap["error"] = REDACTOR.reason(remote.stderr or remote.stdout)[:300]
        return snap
    for line in remote.stdout.splitlines():
        parts = line.split()
        if len(parts) == 2 and parts[1].startswith("refs/heads/"):
            snap["refs"]["remote_" + parts[1].removeprefix("refs/heads/")] = parts[0]
    for name in ("main", "beta"):
        snap["refs"].setdefault(f"remote_{name}", None)
    return snap


def require_refs_known(snap: dict, label: str) -> None:
    if snap.get("status") != "OK":
        stop_unknown(f"refs.{label}",
                     f"cannot read live main/beta refs: {snap.get('error', 'unknown')}")
    missing = [k for k, v in snap["refs"].items() if not v]
    if missing:
        stop_unknown(f"refs.{label}", f"missing ref values {missing}; UNKNOWN is not PASS")
    record("PASS", f"refs.{label}",
           " ".join(f"{k}={v[:12]}" for k, v in sorted(snap["refs"].items())))


def require_refs_unchanged(before: dict, after: dict, label: str) -> None:
    require(before["refs"] == after["refs"], f"refs.{label}.unchanged",
            "main/beta refs unchanged" if before["refs"] == after["refs"]
            else f"main/beta MOVED before={before['refs']} after={after['refs']}")


# --------------------------------------------------------------------------
# Claim simulation (auto-claim stays OFF)
# --------------------------------------------------------------------------

def idem_payload(db: Path, sha: str) -> dict:
    conn = da.db_connect(str(db))
    try:
        row = conn.execute(
            "SELECT response_json FROM idempotency_keys WHERE scope=? AND key=?",
            (da.READY_SCOPE, sha)).fetchone()
        return json.loads(row["response_json"]) if row else {}
    finally:
        conn.close()


def parse_serve_output(proc: subprocess.CompletedProcess) -> dict:
    text = (proc.stdout or "").strip()
    if not text:
        return {}
    try:
        return json.loads(text)
    except json.JSONDecodeError:
        start = text.find("{")
        if start < 0:
            return {}
        try:
            return json.loads(text[start:])
        except json.JSONDecodeError:
            return {}


def serve_once(root: Path, db: Path, label: str) -> tuple[subprocess.CompletedProcess, dict]:
    tmp = root / f"serve-{label}"
    tmp.mkdir(parents=True, exist_ok=True)
    proc = run_serve(tmp, db, {
        "PIPELINE_ENABLED": "0",
        "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM": "0",
        "PYTHONDONTWRITEBYTECODE": "1",
    })
    return proc, parse_serve_output(proc)


def claim_sim(root: Path, shift: str, sha: str) -> dict:
    db = root / f"claim-{shift}.db"
    create_db(db)
    conn = da.db_connect(str(db))
    try:
        da.db_idem_put(conn, da.READY_SCOPE, sha, {
            "sha": sha, "state": "DEPLOY_READY", "requested_at": da.utcnow(),
            "requested_by": f"drill-r2-{shift}", "min_agent_version": "",
            "trace_id": "autodeploy-drill-r2",
        })
    finally:
        conn.close()
    require(idem_payload(db, sha).get("state") == "DEPLOY_READY",
            f"claim.{shift}.seed", f"isolated DEPLOY_READY request sha={sha[:12]}")

    proc, out = serve_once(root, db, f"{shift}-before")
    require(proc.returncode == 0, f"claim.{shift}.serve_before_rc",
            f"rc={proc.returncode} stderr={REDACTOR.reason(proc.stderr)[-300:]}")
    require(out.get("auto_claim") is False, f"claim.{shift}.auto_claim_off",
            f"auto_claim={out.get('auto_claim')!r} (must be false)")
    require(out.get("claimed") is None, f"claim.{shift}.not_auto_claimed",
            f"claimed={out.get('claimed')!r} (must be null)")
    require((out.get("pending_request") or {}).get("sha") == sha,
            f"claim.{shift}.pending_preserved",
            f"pending_sha={(out.get('pending_request') or {}).get('sha')}")
    require(idem_payload(db, sha).get("state") == "DEPLOY_READY",
            f"claim.{shift}.state_before", "request still DEPLOY_READY after serve")

    # Manual claim simulation: same DB transition the real claim path uses,
    # but driven explicitly by the drill; no auto-claim switch is enabled.
    conn = da.db_connect(str(db))
    try:
        pending = da.pending_ready_request(conn)
        require(pending is not None and pending.get("sha") == sha,
                f"claim.{shift}.pending_read", f"pending={pending}")
        run_id = f"drill-r2-{shift}-{int(time.time())}"
        claimed = da.set_request_state(conn, sha, "CLAIMED", {
            "claimed_at": da.utcnow(), "run_id": run_id,
            "simulated": True, "auto_claim": False,
        })
    finally:
        conn.close()
    require(claimed is not None and claimed.get("state") == "CLAIMED",
            f"claim.{shift}.manual_claim", f"state=CLAIMED run_id={run_id} simulated=true")
    require(idem_payload(db, sha).get("state") == "CLAIMED",
            f"claim.{shift}.state_after", "request persisted as CLAIMED")

    proc2, out2 = serve_once(root, db, f"{shift}-after")
    require(proc2.returncode == 0, f"claim.{shift}.serve_after_rc",
            f"rc={proc2.returncode} stderr={REDACTOR.reason(proc2.stderr)[-300:]}")
    require(out2.get("auto_claim") is False, f"claim.{shift}.auto_claim_still_off",
            f"auto_claim={out2.get('auto_claim')!r}")
    require(out2.get("claimed") is None and out2.get("pending_request") is None,
            f"claim.{shift}.no_second_claim",
            f"claimed={out2.get('claimed')!r} pending={out2.get('pending_request')!r}")
    require(idem_payload(db, sha).get("state") == "CLAIMED",
            f"claim.{shift}.state_stable", "no claim/rollback churn after manual claim")
    return {"db": str(db), "sha": sha, "run_id": run_id, "claimed": claimed}


# --------------------------------------------------------------------------
# SHA pinning
# --------------------------------------------------------------------------

def make_obs(path: Path, tag: str, *, bad: bool = False) -> None:
    path.mkdir(parents=True, exist_ok=True)
    for name in COMPONENTS:
        (path / name).write_text(f"{name}-{tag}-bytes\n", encoding="utf-8")
        (path / f"{name}.version").write_text(f"{name}-{tag}\n", encoding="utf-8")
    (path / "config-keys.json").write_text(json.dumps(
        [{"name": "BRIDGE_MODE", "source": "env:BRIDGE_MODE"}]), encoding="utf-8")
    if bad:
        (path / "bad-image.flag").write_text("injected-bad-image\n", encoding="utf-8")


def component_pin_file(obs: Path, out: Path) -> Path:
    comps = {}
    for name in COMPONENTS:
        field = "tag" if name in TAG_COMPONENTS else "version"
        sidecar = obs / f"{name}.version"
        value = sidecar.read_text(encoding="utf-8").strip() if sidecar.is_file() else "UNKNOWN"
        comps[name] = {
            "probe": "docker-image" if name == "bridge_image" else "file",
            "source": f"drill-r2:{obs.name}/{name}",
            field: value,
            "sha256": DM.hash_path(obs / name),
        }
    write_json(out, {"version": 1, "components": comps}, mode=0o644)
    return out


def pin_shift(root: Path, shift: str, sha: str, release: str, obs: Path,
              claim: dict) -> dict:
    require(SHA_RE.fullmatch(sha) is not None, f"pin.{shift}.sha_shape",
            f"sha={sha} is 40 lowercase hex")
    comp_pin = component_pin_file(obs, root / f"pin-components-{shift}.json")
    payload = {
        "pin_version": 1, "shift": shift, "train_sha": sha, "release_id": release,
        "image_ref": da.image_ref_for_sha(sha),
        "request_sha": (claim.get("claimed") or {}).get("sha"),
        "request_state": (claim.get("claimed") or {}).get("state"),
        "components_pin": comp_pin.name,
        "components_pin_sha256": hashlib.sha256(comp_pin.read_bytes()).hexdigest(),
        "pinned_at": now_utc(), "auto_claim": False,
    }
    write_json(root / f"pin-{shift}.json", payload, mode=0o644)
    require(payload["request_sha"] == sha and payload["request_state"] == "CLAIMED",
            f"pin.{shift}.matches_claim",
            f"request_sha={payload['request_sha']} state={payload['request_state']}")
    return payload


# --------------------------------------------------------------------------
# Deploy / canary / rollback hooks (hermetic side effects)
# --------------------------------------------------------------------------

def hook_apply(args) -> int:
    src = Path(args.hook_source)
    live = Path(args.hook_live)
    pointer = Path(args.hook_pointer)
    if live.exists():
        shutil.rmtree(live)
    shutil.copytree(src, live)
    write_json(pointer, {
        "release_id": args.hook_release, "train_sha": args.hook_sha,
        "updated_at": now_utc(), "source": "drill-apply",
    }, mode=0o644)
    print(f"APPLY_OK release={args.hook_release} sha={args.hook_sha} live={live}")
    return 0


def hook_canary(args) -> int:
    obs = Path(args.hook_obs)
    missing = [n for n in COMPONENTS
               if not (obs / n).is_file() or (obs / n).stat().st_size == 0]
    gate1 = not missing
    bad = (obs / "bad-image.flag").exists()
    gate2 = not bad
    # Drill-only fault injection (negative control for the UNKNOWN decision).
    if os.environ.get("DRILL_CANARY_FAULT") == "unknown" and gate1:
        payload = {
            "mode": args.hook_mode, "observed_at": now_utc(),
            "gate1": "PASS", "gate2": "UNKNOWN", "missing": missing,
            "bad_image_flag": bad, "fault_injected": "unknown",
        }
        write_json(Path(args.hook_evidence), payload, mode=0o644)
        print("CANARY_GATE1=PASS CANARY_GATE2=UNKNOWN fault=unknown")
        return 3
    payload = {
        "mode": args.hook_mode, "observed_at": now_utc(),
        "gate1": "PASS" if gate1 else "FAIL",
        "gate2": "PASS" if gate2 else "FAIL",
        "missing": missing, "bad_image_flag": bad,
    }
    write_json(Path(args.hook_evidence), payload, mode=0o644)
    print(f"CANARY_GATE1={payload['gate1']} CANARY_GATE2={payload['gate2']} "
          f"mode={args.hook_mode} missing={missing} bad_flag={bad}")
    if not gate1:
        return 1
    return 0 if gate2 else 1


def hook_rollback(args) -> int:
    # Drill-only fault injection (negative control for the FAIL decision).
    if os.environ.get("DRILL_ROLLBACK_FAULT") == "fail":
        print("ROLLBACK_FAULT injected=fail")
        return 1
    request = read_json(Path(args.hook_request)) if Path(args.hook_request).is_file() else {}
    live = Path(args.hook_live)
    backup = Path(args.hook_backup_obs)
    if live.exists():
        shutil.rmtree(live)
    shutil.copytree(backup, live)
    pointer = Path(args.hook_pointer)
    pointer_backup = Path(args.hook_pointer_backup)
    pointer_before = read_json(pointer) if pointer.is_file() else {}
    if pointer_backup.is_file():
        shutil.copy2(pointer_backup, pointer)
        retracted = read_json(pointer)
    else:
        pointer.unlink(missing_ok=True)
        retracted = {}
    write_json(pointer.parent / "rollback-evidence.json", {
        "request_release": request.get("release_id"),
        "request_reason": request.get("reason"),
        "restored_obs_from": str(backup),
        "pointer_before": pointer_before,
        "pointer_after": retracted,
        "retracted_at": now_utc(),
    }, mode=0o644)
    print(f"ROLLBACK_OK request_release={request.get('release_id')} "
          f"pointer_release={(retracted or {}).get('release_id')}")
    return 0


def build_manifest(release: str, *, known_good: str | None, obs: Path,
                   pin_file: Path | None = None,
                   previous_manifest: Path | None = None) -> dict:
    manifest = DM.build_manifest(
        release, known_good=known_good, observe_dir=str(obs),
        env={"BRIDGE_MODE": "prod"}, which=lambda _n: None,
        pin_file=str(pin_file) if pin_file else None,
        previous_manifest=str(previous_manifest) if previous_manifest else None,
    )
    return manifest


def run_atomic(root: Path, shift: str, manifest: Path, live: Path, state: Path,
               baseline: Path, previous: Path, pointer: Path,
               canary_mode: str, release: str, sha: str,
               pointer_backup: Path | None = None) -> tuple[subprocess.CompletedProcess, dict]:
    apply_cmd = " ".join(shlex.quote(x) for x in [
        sys.executable, str(Path(__file__).resolve()), "--internal-hook", "apply",
        "--hook-source", str(root / f"obs-{canary_mode}"),
        "--hook-live", str(live), "--hook-pointer", str(pointer),
        "--hook-release", release, "--hook-sha", sha,
    ])
    canary_cmd = " ".join(shlex.quote(x) for x in [
        sys.executable, str(Path(__file__).resolve()), "--internal-hook", "canary",
        "--hook-mode", canary_mode, "--hook-obs", str(live),
        "--hook-evidence", str(root / f"canary-{shift}.json"),
    ])
    rollback_cmd = " ".join(shlex.quote(x) for x in [
        sys.executable, str(Path(__file__).resolve()), "--internal-hook", "rollback",
        "--hook-request", "{request}", "--hook-live", str(live),
        "--hook-backup-obs", str(root / "obs-good"),
        "--hook-pointer", str(pointer),
        "--hook-pointer-backup", str(pointer_backup or (root / "known-good-a.json")),
    ])
    cmd = [
        sys.executable, str(ATOMIC), "run",
        "--manifest", str(manifest), "--observe-dir", str(live),
        "--state", str(state), "--baseline", str(baseline),
        "--previous-manifest", str(previous),
        "--apply-cmd", apply_cmd, "--canary-cmd", canary_cmd,
        "--rollback-cmd", rollback_cmd, "--known-good-pointer", str(pointer),
        "--apply-timeout", "30", "--canary-timeout", "30", "--rollback-timeout", "30",
    ]
    env = dict(os.environ)
    env.update({"PYTHONDONTWRITEBYTECODE": "1", "BRIDGE_MODE": "prod"})
    proc = subprocess.run(cmd, capture_output=True, text=True, env=env,
                          stdin=subprocess.DEVNULL, timeout=180)
    try:
        data = json.loads(proc.stdout)
    except json.JSONDecodeError:
        data = {}
    return proc, data


# --------------------------------------------------------------------------
# Shifts
# --------------------------------------------------------------------------

def shift_a(root: Path) -> dict:
    sha = "a" * 40
    release = f"train-a-{sha[:12]}"
    refs_before = refs_snapshot(ROOT)
    require_refs_known(refs_before, "a.before")

    claim = claim_sim(root, "a", sha)
    obs_good = root / "obs-good"
    make_obs(obs_good, "good")
    pin = pin_shift(root, "a", sha, release, obs_good, claim)

    obs_old = root / "obs-old"
    make_obs(obs_old, "old")
    baseline = root / "manifest-old.json"
    write_json(baseline, build_manifest("rel-old", known_good=None, obs=obs_old), mode=0o644)
    target = root / "manifest-a.json"
    write_json(target, build_manifest(
        release, known_good="rel-old", obs=obs_good,
        pin_file=root / f"pin-components-a.json", previous_manifest=baseline), mode=0o644)

    live = root / "live"
    if not live.exists():
        shutil.copytree(obs_old, live)
    pointer = root / "known-good.json"
    state = root / "state-a.json"
    proc, data = run_atomic(root, "a", target, live, state, baseline, baseline,
                            pointer, "good", release, sha)
    if data.get("status") == "UNKNOWN":
        stop_unknown("shift.a.deploy_unknown",
                     f"deploy-atomic rc={proc.returncode} UNKNOWN; no advance, no rollback")
    require(proc.returncode == 0, "shift.a.deploy_rc",
            f"deploy-atomic rc={proc.returncode} status={data.get('status')} "
            f"stderr={REDACTOR.reason(proc.stderr)[-300:]}")
    require(data.get("status") == "PASS" and data.get("phase") == "done",
            "shift.a.deploy_state", f"status={data.get('status')} phase={data.get('phase')}")
    canary_a = read_json(root / "canary-a.json")
    require(canary_a.get("gate1") == "PASS" and canary_a.get("gate2") == "PASS",
            "shift.a.canary_two_gates", f"gate1={canary_a.get('gate1')} gate2={canary_a.get('gate2')}")
    ptr = read_json(pointer)
    require(ptr.get("release_id") == release, "shift.a.pointer_advance",
            f"known-good pointer release={ptr.get('release_id')} want={release}")

    refs_after = refs_snapshot(ROOT)
    require_refs_known(refs_after, "a.after")
    require_refs_unchanged(refs_before, refs_after, "a")

    evidence = {"shift": "a", "train_sha": sha, "release_id": release,
                "pin": pin, "deploy": {"rc": proc.returncode, "status": data.get("status"),
                                      "phase": data.get("phase")},
                "canary": canary_a, "pointer": ptr,
                "refs_before": refs_before, "refs_after": refs_after,
                "finished_at": now_utc()}
    write_json(root / "shift-a.json", evidence, mode=0o644)
    return evidence


def shift_b(root: Path) -> dict:
    a_path = root / "shift-a.json"
    if not a_path.is_file():
        raise DrillStop(2, "UNKNOWN", "shift.b.previous",
                        f"{a_path} missing; run --shift a first (two manual shifts)")
    shift_a_ev = read_json(a_path)
    pointer = root / "known-good.json"
    pointer_a = root / "known-good-a.json"
    require(read_json(pointer).get("release_id") == shift_a_ev["release_id"],
            "shift.b.pointer_a", "known-good pointer still at shift-a release")
    shutil.copy2(pointer, pointer_a)

    sha = "b" * 40
    release = f"train-b-{sha[:12]}"
    refs_before = refs_snapshot(ROOT)
    require_refs_known(refs_before, "b.before")

    claim = claim_sim(root, "b", sha)
    obs_bad = root / "obs-bad"
    make_obs(obs_bad, "bad", bad=True)
    pin = pin_shift(root, "b", sha, release, obs_bad, claim)

    target_a = root / "manifest-a.json"
    target_b = root / "manifest-b.json"
    write_json(target_b, build_manifest(
        release, known_good=shift_a_ev["release_id"], obs=obs_bad,
        pin_file=root / "pin-components-b.json", previous_manifest=target_a), mode=0o644)

    live = root / "live"
    state = root / "state-b.json"
    proc, data = run_atomic(root, "b", target_b, live, state, target_a, target_a,
                            pointer, "bad", release, sha, pointer_backup=pointer_a)
    if data.get("status") == "UNKNOWN" or proc.returncode == 3:
        stop_unknown("shift.b.deploy_unknown",
                     f"deploy-atomic rc={proc.returncode} UNKNOWN; rollback state unknown")
    require(proc.returncode == 1, "shift.b.deploy_rc",
            f"deploy-atomic rc={proc.returncode} (bad image must be FAIL=1) "
            f"status={data.get('status')}")
    require(data.get("status") == "FAIL" and data.get("phase") == "rolled_back",
            "shift.b.deploy_state",
            f"status={data.get('status')} phase={data.get('phase')} reason={data.get('reason')}")
    rollback = data.get("rollback") or {}
    require(rollback.get("attempted") is True and rollback.get("ok") is True,
            "shift.b.rollback_once",
            f"attempted={rollback.get('attempted')} ok={rollback.get('ok')} "
            f"reason={rollback.get('reason')}")
    canary_b = read_json(root / "canary-b.json")
    require(canary_b.get("gate1") == "PASS" and canary_b.get("gate2") == "FAIL",
            "shift.b.canary_two_gates",
            f"gate1={canary_b.get('gate1')} (must PASS) gate2={canary_b.get('gate2')} (must FAIL)")

    ptr = read_json(pointer)
    rollback_ev = read_json(root / "rollback-evidence.json")
    require((rollback_ev.get("pointer_before") or {}).get("release_id") == release,
            "shift.b.pointer_was_bad",
            f"pointer before rollback={(rollback_ev.get('pointer_before') or {}).get('release_id')} "
            f"want injected={release}")
    require(ptr.get("release_id") == shift_a_ev["release_id"],
            "shift.b.pointer_retracted",
            f"pointer after rollback={ptr.get('release_id')} "
            f"want previous={shift_a_ev['release_id']}")
    for name in COMPONENTS:
        require(DM.hash_path(live / name) == DM.hash_path(root / "obs-good" / name),
                f"shift.b.restored.{name}", "live artifact restored to shift-a bytes")

    refs_after = refs_snapshot(ROOT)
    require_refs_known(refs_after, "b.after")
    require_refs_unchanged(refs_before, refs_after, "b")

    evidence = {"shift": "b", "train_sha": sha, "release_id": release,
                "pin": pin, "deploy": {"rc": proc.returncode, "status": data.get("status"),
                                      "phase": data.get("phase")},
                "rollback": rollback, "canary": canary_b,
                "pointer_after": ptr, "pointer_expected": shift_a_ev["release_id"],
                "refs_before": refs_before, "refs_after": refs_after,
                "finished_at": now_utc()}
    write_json(root / "shift-b.json", evidence, mode=0o644)
    return evidence


# --------------------------------------------------------------------------
# CLI
# --------------------------------------------------------------------------

def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        description="Autodeploy drill r2 (shadow only: no real deploy, auto-claim forbidden)")
    p.add_argument("--shift", choices=["a", "b", "both"], default="both",
                   help="manual shift to run; b needs the shift-a root")
    p.add_argument("--root", default="", help="evidence directory (must be outside production state)")
    p.add_argument("--keep", action="store_true", help="keep the isolated evidence directory")
    p.add_argument("--dry-run", action="store_true",
                   help="shadow smoke only; never deploys (the only supported mode)")
    p.add_argument("--json", action="store_true", help="print the final summary as JSON")
    # Hidden hooks invoked by deploy-atomic inside the isolated drill root.
    p.add_argument("--internal-hook", choices=["apply", "canary", "rollback"],
                   default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-source", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-live", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-pointer", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-release", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-sha", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-mode", default="good", help=argparse.SUPPRESS)
    p.add_argument("--hook-obs", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-evidence", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-request", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-backup-obs", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-pointer-backup", default="", help=argparse.SUPPRESS)
    return p


def env_auto_claim_truthy() -> list[str]:
    hits = []
    for name in ("PIPELINE_ENABLED", "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM"):
        value = str(os.environ.get(name, "")).strip().lower()
        if value in ("1", "true", "yes", "on"):
            hits.append(f"{name}={value}")
    return hits


def main(argv=None) -> int:
    global EVIDENCE_PATH
    args = build_parser().parse_args(argv)

    if args.internal_hook == "apply":
        return hook_apply(args)
    if args.internal_hook == "canary":
        return hook_canary(args)
    if args.internal_hook == "rollback":
        return hook_rollback(args)

    root: Path | None = None
    keep_root = False
    try:
        gate0(ROOT)
        hits = env_auto_claim_truthy()
        require(not hits, "auto_claim.env_off",
                "auto-claim env unset/off" if not hits
                else f"refuse truthy auto-claim env {hits}; never enable it for a drill")

        root = prepare_root(args)
        keep_root = bool(args.keep or args.shift == "a")
        EVIDENCE_PATH = root / "evidence.jsonl"
        EVIDENCE_PATH.write_text("", encoding="utf-8")
        record("PASS", "shadow.root",
               f"isolated_root={root} dry_run={bool(args.dry_run)} keep={keep_root}")
        record("PASS", "shadow.mode",
               "shadow: no real deploy, no auto-claim, no production DB/docker writes")

        if args.shift in ("a", "both"):
            shift_a(root)
        if args.shift in ("b", "both"):
            shift_b(root)

        summary = {
            "overall": "PASS", "rc": 0, "counts": dict(COUNTS),
            "root": str(root), "shift": args.shift,
            "finished_at": now_utc(),
        }
        write_json(root / "summary.json", summary, mode=0o644)
        print(f"DRILL_SUMMARY overall=PASS pass={COUNTS['PASS']} "
              f"fail={COUNTS['FAIL']} unknown={COUNTS['UNKNOWN']} "
              f"blocked={COUNTS['BLOCKED']} rc=0 root={root}")
        if args.json:
            print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
        return 0
    except DrillStop as exc:
        summary = {
            "overall": exc.status, "rc": exc.rc, "counts": dict(COUNTS),
            "root": str(root) if root else None, "shift": args.shift,
            "stopped_at": exc.check, "detail": REDACTOR.reason(exc.detail),
            "finished_at": now_utc(),
        }
        if root is not None:
            write_json(root / "summary.json", summary, mode=0o644)
        print(f"DRILL_SUMMARY overall={exc.status} pass={COUNTS['PASS']} "
              f"fail={COUNTS['FAIL']} unknown={COUNTS['UNKNOWN']} "
              f"blocked={COUNTS['BLOCKED']} rc={exc.rc} stopped_at={exc.check}")
        if args.json:
            print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
        return exc.rc
    except Exception as exc:  # keep a drill failure visible and non-zero
        detail = f"{type(exc).__name__}: {exc}"
        record("FAIL", "drill.unexpected", detail)
        summary = {"overall": "FAIL", "rc": 1, "counts": dict(COUNTS),
                   "root": str(root) if root else None, "shift": args.shift,
                   "detail": REDACTOR.reason(detail), "finished_at": now_utc()}
        if root is not None:
            write_json(root / "summary.json", summary, mode=0o644)
        print(f"DRILL_SUMMARY overall=FAIL pass={COUNTS['PASS']} fail={COUNTS['FAIL']} "
              f"unknown={COUNTS['UNKNOWN']} blocked={COUNTS['BLOCKED']} rc=1")
        return 1
    finally:
        if root is not None and not keep_root:
            shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
