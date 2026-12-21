#!/usr/bin/env python3
"""Atomic deploy orchestration for the version=1 deploy manifest (PLAN §4 C).

This script wires the existing manifest pieces together; it deliberately does
NOT reimplement a canary gate or probes.  The deploy order is:

  validate target manifest (tri-state PASS/FAIL/UNKNOWN)
    -> optional drift check of observed deployment vs known-good baseline
    -> capture a non-secret rollback point
    -> apply
    -> post-apply readback comparison of observed artifacts vs target manifest
    -> invoke the existing deploy_canary_gate.py (or a supplied --canary-cmd)
    -> PASS: advance (write known-good pointer atomically)
       FAIL: rollback (reuse gate rollback result; otherwise run rollback hook once)
       UNKNOWN: stop; no advance, no rollback, no release

Exit codes follow the existing manifest tools: 0=PASS/DRY_RUN, 1=FAIL,
2=UNKNOWN.  Credential values are never written or printed: manifests carry
only key names/source/hash, and command output is redacted/truncated.
"""
from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import importlib.util
import json
import os
import re
import shlex
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

PASS = "PASS"
FAIL = "FAIL"
UNKNOWN = "UNKNOWN"
DRY_RUN = "DRY_RUN"
COMPONENT_NAMES = [
    "bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness",
]
TAG_COMPONENTS = {"bridge_image", "colab_harness"}
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
TOKEN_RE = re.compile(
    r"(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|cbt_[A-Za-z0-9._-]{20,})")
MAX_CAPTURE = 65536
MAX_MANIFEST_BYTES = 1 << 20
TARGET_BASE = Path(__file__).resolve().parent
DEFAULT_CANARY_SCRIPT = TARGET_BASE / "deploy_canary_gate.py"
DEFAULT_SYNC_SCRIPT = TARGET_BASE / "sync-acp-remote-from-image.py"


def _load_local(name: str, filename: str):
    spec = importlib.util.spec_from_file_location(name, TARGET_BASE / filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


DM = _load_local("deploy_manifest_atomic", "deploy-manifest.py")
MC = _load_local("manifest_compare_atomic", "manifest_compare.py")

if str(Path(__file__).resolve().parent) not in sys.path:
    sys.path.insert(0, str(Path(__file__).resolve().parent))
from deploy_chain.dbsnap import (  # noqa: E402
    load_manifest_context,
    read_db_snapshot_meta,
    restore_db_snapshot,
    snapshot_sqlite_db,
    verify_db_snapshot,
)


class Redactor:
    def __init__(self) -> None:
        self.secrets: list[str] = []
        for name in ("BRIDGE_CRED_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "GIT_TOKEN",
                     "BRIDGE_TOKEN", "WEBHOOK_URL"):
            val = os.environ.get(name, "").strip()
            if len(val) >= 8:
                self.secrets.append(val)

    def text(self, value: str) -> str:
        out = TOKEN_RE.sub("<redacted>", value or "")
        for secret in self.secrets:
            out = out.replace(secret, "<redacted>")
        return out

    def clip(self, value: str, limit: int = 4000) -> str:
        clean = self.text(value or "")
        return clean[-limit:] if len(clean) > limit else clean


def now_utc() -> str:
    return dt.datetime.now(dt.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def sha256_bytes(raw: bytes) -> str:
    return hashlib.sha256(raw).hexdigest()


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def write_json_atomic(path: Path, data: dict, mode: int = 0o600) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix="." + path.name + "-", suffix=".tmp",
                                    dir=str(path.parent))
    tmp = Path(tmp_name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(data, fh, ensure_ascii=False, indent=2, sort_keys=True)
            fh.write("\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except Exception:
        try:
            tmp.unlink()
        except OSError:
            pass
        raise


def _valid_time(value: str) -> bool:
    if not isinstance(value, str) or not value.strip():
        return False
    text = value.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    try:
        dt.datetime.fromisoformat(text)
        return True
    except ValueError:
        return False


def _validate_pins_schema(pins) -> list[str]:
    errors = []
    if not isinstance(pins, dict):
        return ["pins must be an object"]
    extra = set(pins) - set(COMPONENT_NAMES)
    if extra:
        errors.append("unexpected pins components: " + ",".join(sorted(extra)))
    for name, pin in pins.items():
        if name not in COMPONENT_NAMES:
            continue
        if not isinstance(pin, dict):
            errors.append(f"pin {name}: entry must be an object")
            continue
        if set(pin) != {"probe", "source"}:
            errors.append(f"pin {name}: expected only probe and source")
            continue
        probe = pin.get("probe")
        source = pin.get("source")
        if probe not in ("file", "docker-image"):
            errors.append(f"pin {name}: probe must be file or docker-image")
        if probe == "docker-image" and name != "bridge_image":
            errors.append(f"pin {name}: docker-image probe only valid for bridge_image")
        if not isinstance(source, str) or not source.strip():
            errors.append(f"pin {name}: source is required")
        elif len(source) > 4096 or "\x00" in source or "\n" in source or "\r" in source:
            errors.append(f"pin {name}: source invalid or too long")
    return errors


def validate_target_schema(m) -> tuple[str, list[str]]:
    """Return (state, reasons). UNKNOWN=missing/unjudgeable; FAIL=known bad."""
    if not isinstance(m, dict):
        return UNKNOWN, ["manifest root is not an object"]
    unknown: list[str] = []
    fail: list[str] = []
    required = ["version", "created_at", "release_id", "components", "config",
                "known_good", "rollback"]
    for key in required:
        if key not in m:
            unknown.append(f"required field {key!r} missing")
    allowed_top = set(required) | {"pins"}
    extra = set(m) - allowed_top
    if extra:
        fail.append("unexpected top-level fields: " + ",".join(sorted(extra)))
    if "pins" in m:
        fail.extend(_validate_pins_schema(m.get("pins")))
    if "version" in m and m.get("version") != 1:
        fail.append(f"unsupported manifest version {m.get('version')!r}")
    if "created_at" in m and m.get("created_at") not in (None, "") and not _valid_time(m.get("created_at")):
        fail.append("created_at is not RFC3339")
    if "release_id" in m and not (isinstance(m.get("release_id"), str) and m["release_id"].strip()):
        fail.append("release_id is required")
    kg = m.get("known_good")
    if kg is not None and not (isinstance(kg, str) and kg.strip()):
        fail.append("known_good must be null or a release_id")
    if "rollback" in m and not isinstance(m.get("rollback"), dict):
        fail.append("rollback must be an object")
    comps = m.get("components")
    if not isinstance(comps, dict):
        if "components" in m:
            unknown.append("components missing or invalid")
    else:
        for name in COMPONENT_NAMES:
            comp = comps.get(name)
            if not isinstance(comp, dict):
                unknown.append(f"component {name} missing")
                continue
            field = "tag" if name in TAG_COMPONENTS else "version"
            other = "version" if field == "tag" else "tag"
            if other in comp and comp.get(other):
                fail.append(f"component {name}: {other} field not allowed")
            ver = comp.get(field)
            if not isinstance(ver, str) or not ver.strip() or ver == UNKNOWN:
                unknown.append(f"component {name}: {field} missing or UNKNOWN")
            sha = comp.get("sha256")
            if not isinstance(sha, str) or not sha.strip() or sha == UNKNOWN:
                unknown.append(f"component {name}: sha256 missing or UNKNOWN")
            elif not SHA256_RE.match(sha):
                fail.append(f"component {name}: sha256 invalid")
            if set(comp) - {field, "sha256"}:
                fail.append(f"component {name}: unexpected fields")
        extra_comps = set(comps) - set(COMPONENT_NAMES)
        if extra_comps:
            fail.append("unexpected components: " + ",".join(sorted(extra_comps)))
    cfg = m.get("config")
    if not isinstance(cfg, dict):
        if "config" in m:
            unknown.append("config section missing or invalid")
    else:
        keys = cfg.get("keys")
        if not isinstance(keys, list):
            if "keys" in cfg:
                unknown.append("config.keys invalid")
            else:
                unknown.append("config.keys missing")
        else:
            seen = set()
            for idx, item in enumerate(keys):
                if not isinstance(item, dict):
                    fail.append(f"config.keys[{idx}] invalid")
                    continue
                if "value" in item:
                    fail.append(f"config.keys[{idx}] must not carry value")
                if set(item) - {"name", "source", "hash"}:
                    fail.append(f"config.keys[{idx}] unexpected fields")
                name = item.get("name")
                source = item.get("source")
                digest = item.get("hash")
                if not isinstance(name, str) or not name.strip():
                    fail.append(f"config.keys[{idx}].name required")
                elif name in seen:
                    fail.append(f"config key {name} duplicated")
                else:
                    seen.add(name)
                if not isinstance(source, str) or not source.strip() or source == UNKNOWN:
                    unknown.append(f"config key {name or idx}: source missing or UNKNOWN")
                if not isinstance(digest, str) or not digest.strip() or digest == UNKNOWN:
                    unknown.append(f"config key {name or idx}: hash missing or UNKNOWN")
                elif not SHA256_RE.match(digest):
                    fail.append(f"config key {name or idx}: hash invalid")
    if fail:
        return FAIL, fail + unknown
    if unknown:
        return UNKNOWN, unknown
    return PASS, []


def inspect_target(path: str) -> dict:
    data, err = MC.load_manifest(path)
    file_sha = None
    try:
        p = Path(path)
        if p.is_file() and p.stat().st_size <= MAX_MANIFEST_BYTES:
            file_sha = sha256_file(p)
    except OSError:
        pass
    if err:
        return {"status": UNKNOWN, "reason": err, "manifest": data,
                "manifest_sha256": file_sha}
    schema_state, reasons = validate_target_schema(data)
    if schema_state != PASS:
        return {"status": schema_state, "reason": "; ".join(reasons[:12]),
                "manifest": data, "manifest_sha256": file_sha}
    status = DM.overall_status(data)
    reasons = []
    if status == UNKNOWN:
        reasons.append("manifest contains UNKNOWN or missing values")
    elif status == FAIL:
        reasons.append("manifest failed schema/value validation")
    return {"status": status, "reason": "; ".join(reasons),
            "manifest": data, "manifest_sha256": file_sha}


def observe_manifest(observe_dir: str, release_id: str = "observed",
                     env: dict | None = None) -> dict:
    created = now_utc()
    components = DM.collect_components(observe_dir=observe_dir, env=env,
                                       which=lambda _name: None)
    keys = DM.collect_config_keys(observe_dir=observe_dir, env=env)
    return {
        "version": 1,
        "created_at": created,
        "release_id": release_id,
        "components": components,
        "config": {"keys": keys},
        "known_good": None,
        "rollback": {},
    }


def readback_report(observe_dir: str, target: dict, env: dict | None = None) -> dict:
    observed = observe_manifest(observe_dir, release_id=target.get("release_id") or "observed",
                                env=env)
    return MC.compare_manifests(observed, target)


def aggregate_states(*states: str) -> str:
    if FAIL in states:
        return FAIL
    if any(s != PASS for s in states):
        return UNKNOWN
    return PASS


def status_to_exit(status: str) -> int:
    if status in (PASS, DRY_RUN):
        return 0
    if status == FAIL:
        return 1
    return 2


def run_command(command: str, timeout: float, redactor: Redactor, *,
                cwd: str | None = None, env_extra: dict[str, str] | None = None):
    start = time.monotonic()
    env = os.environ.copy()
    env.setdefault("GIT_TERMINAL_PROMPT", "0")
    if env_extra:
        env.update(env_extra)
    with tempfile.TemporaryFile() as out_f, tempfile.TemporaryFile() as err_f:
        try:
            proc = subprocess.Popen(
                command, shell=True, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                stdout=out_f, stderr=err_f, start_new_session=True,
            )
        except OSError as exc:
            return 127, "", redactor.clip(f"start failed: {exc}"), False, \
                int((time.monotonic() - start) * 1000)
        timed_out = False
        try:
            code = proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            code = -1
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except OSError:
                try:
                    proc.kill()
                except OSError:
                    pass
            try:
                proc.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass
        out_f.seek(0)
        err_f.seek(0)
        out = redactor.clip(out_f.read(MAX_CAPTURE).decode("utf-8", "replace"))
        err = redactor.clip(err_f.read(MAX_CAPTURE).decode("utf-8", "replace"))
    return code, out, err, timed_out, int((time.monotonic() - start) * 1000)


def capture_rollback_point(previous_manifest: str | None, observe_dir: str,
                           baseline_data: dict | None, env: dict | None,
                           *, db_path: str | None = None,
                           db_snapshot_path: str | None = None,
                           manifest_path: str | None = None) -> dict:
    if previous_manifest:
        point = DM.build_rollback_point(previous_manifest)
    elif baseline_data is not None:
        raw = json.dumps(baseline_data, ensure_ascii=False, sort_keys=True).encode("utf-8")
        point = {
            "point_version": 1,
            "captured_at": now_utc(),
            "previous_manifest": None,
            "previous_manifest_sha256": sha256_bytes(raw),
            "previous_release_id": baseline_data.get("release_id") or UNKNOWN,
            "previous_known_good": baseline_data.get("known_good"),
            "previous_components": {},
            "previous_config_keys": [],
            "status": "OK",
        }
        comps = baseline_data.get("components", {})
        for name in COMPONENT_NAMES:
            comp = comps.get(name) if isinstance(comps, dict) else None
            field = "tag" if name in TAG_COMPONENTS else "version"
            if isinstance(comp, dict):
                point["previous_components"][name] = {
                    field: comp.get(field) or UNKNOWN,
                    "sha256": comp.get("sha256") or UNKNOWN,
                }
        cfg = baseline_data.get("config", {})
        if isinstance(cfg, dict) and isinstance(cfg.get("keys"), list):
            point["previous_config_keys"] = [
                {k: item.get(k) for k in ("name", "source", "hash")}
                for item in cfg["keys"] if isinstance(item, dict)
            ]
    else:
        obs = observe_manifest(observe_dir, release_id="previous-observed", env=env)
        raw = json.dumps({k: obs[k] for k in ("components", "config")},
                         ensure_ascii=False, sort_keys=True).encode("utf-8")
        point = {
            "point_version": 1,
            "captured_at": now_utc(),
            "previous_manifest": None,
            "previous_manifest_sha256": sha256_bytes(raw),
            "previous_release_id": obs["release_id"],
            "previous_known_good": None,
            "previous_components": obs["components"],
            "previous_config_keys": obs["config"]["keys"],
            "status": "OK" if obs["components"] else UNKNOWN,
        }
    if db_path and point.get("status") == "OK":
        try:
            snapshot_path = db_snapshot_path or (
                str(Path(previous_manifest).parent / "bridge.db.snapshot")
                if previous_manifest else str(Path(db_path).with_suffix(".snapshot"))
            )
            meta = snapshot_sqlite_db(db_path, snapshot_path)
            if manifest_path:
                meta["manifest_context"] = load_manifest_context(manifest_path)
            point["db_snapshot"] = meta
        except Exception as exc:  # noqa: BLE001 - missing DB fails closed before apply
            point = {
                "point_version": 1,
                "captured_at": now_utc(),
                "status": UNKNOWN,
                "reason": f"db snapshot failed: {exc}",
            }
    return point


def execute_rollback(args, request: dict, redactor: Redactor, state_path: Path | None,
                     rollback_point: dict | None = None) -> dict:
    dry_run = bool(getattr(args, "rollback_dry_run", False) or getattr(args, "dry_run", False))
    db_restore = None
    db_meta = (rollback_point or {}).get("db_snapshot")
    if not isinstance(db_meta, dict) and getattr(args, "db_snapshot_meta", ""):
        try:
            db_meta = read_db_snapshot_meta(args.db_snapshot_meta)
        except Exception as exc:  # noqa: BLE001
            return {"attempted": True, "ok": False, "dry_run": dry_run,
                    "command": "db-rollback", "reason": f"db snapshot metadata unreadable: {exc}",
                    "duration_ms": 0}
    if isinstance(db_meta, dict) and db_meta.get("snapshot_path"):
        try:
            verify_db_snapshot(db_meta)
            db_target = getattr(args, "db_path", "") or db_meta.get("source_path")
            db_restore = restore_db_snapshot(db_meta, db_target, execute=not dry_run)
        except Exception as exc:  # noqa: BLE001 - fail closed before touching other artifacts
            return {"attempted": True, "ok": False, "dry_run": dry_run,
                    "command": "db-rollback",
                    "reason": f"db rollback failed: {exc}", "duration_ms": 0}
    request_path = (state_path.parent if state_path else Path(tempfile.gettempdir())) / \
        f"rollback-request-{request.get('release_id', 'unknown')}.json"
    try:
        write_json_atomic(request_path, request)
    except OSError:
        request_path = None
    env_extra = {
        "DEPLOY_ATOMIC_ROLLBACK_DRY_RUN": "1" if dry_run else "0",
        "DEPLOY_CANARY_ROLLBACK_DRY_RUN": "1" if dry_run else "0",
    }
    if request_path is not None:
        env_extra["DEPLOY_ATOMIC_ROLLBACK_REQUEST"] = str(request_path)
        env_extra["DEPLOY_CANARY_ROLLBACK_REQUEST"] = str(request_path)
    if args.rollback_cmd:
        cmd = args.rollback_cmd
        if "{request}" in cmd and request_path is not None:
            cmd = cmd.replace("{request}", shlex.quote(str(request_path)))
        elif request_path is not None:
            cmd = cmd + " " + shlex.quote(str(request_path))
        label = Path(args.rollback_cmd.split()[0]).name or "rollback-cmd"
        code, out, err, timed_out, dur = run_command(
            cmd, args.rollback_timeout, redactor, env_extra=env_extra)
    else:
        manifest = args.rollback_manifest or ""
        script = Path(args.sync_script)
        if not manifest:
            rec = {"attempted": True, "ok": False, "dry_run": dry_run,
                   "command": "sync-acp-remote-rollback",
                   "reason": "rollback manifest not configured (--rollback-manifest)",
                   "duration_ms": 0}
            if db_restore is not None:
                rec["db_restore"] = db_restore
            return rec
        if not script.is_file():
            rec = {"attempted": True, "ok": False, "dry_run": dry_run,
                   "command": "sync-acp-remote-rollback", "manifest": manifest,
                   "reason": f"rollback dependency missing: {script}", "duration_ms": 0}
            if db_restore is not None:
                rec["db_restore"] = db_restore
            return rec
        argv = [sys.executable, str(script), "--rollback", manifest,
                "--docker", args.docker]
        if dry_run:
            argv.append("--dry-run")
        cmd = " ".join(shlex.quote(a) for a in argv)
        label = "sync-acp-remote-rollback"
        code, out, err, timed_out, dur = run_command(
            cmd, args.rollback_timeout, redactor, env_extra=env_extra)
    if timed_out:
        rec = {"attempted": True, "ok": False, "dry_run": dry_run,
               "command": label, "exit_code": code,
               "reason": f"rollback timed out after {args.rollback_timeout:g}s",
               "duration_ms": dur, "stdout": out, "stderr": err}
        if db_restore is not None:
            rec["db_restore"] = db_restore
        return rec
    reason = "rollback dry-run ok" if (dry_run and code == 0) else (
        "rollback ok" if code == 0 else f"rollback exit={code}: {redactor.clip(err or out, 800)}")
    rec = {"attempted": True, "ok": code == 0, "dry_run": dry_run,
           "command": label, "exit_code": code, "reason": reason,
           "duration_ms": dur, "stdout": out, "stderr": err,
           "manifest": getattr(args, "rollback_manifest", "") or None}
    if db_restore is not None:
        rec["db_restore"] = db_restore
    return rec


def _has_opt(argv: list[str], name: str) -> bool:
    return any(a == name or a.startswith(name + "=") for a in argv)


def _opt_value(argv: list[str], name: str) -> str | None:
    for idx, arg in enumerate(argv):
        if arg == name and idx + 1 < len(argv):
            return argv[idx + 1]
        if arg.startswith(name + "="):
            return arg.split("=", 1)[1]
    return None


def run_canary(args, redactor: Redactor, default_run_dir: Path | None):
    canary_args = list(args.canary_arg or [])
    if args.canary_cmd:
        cmd = args.canary_cmd
        label = "canary-cmd"
    else:
        script = Path(args.canary_script)
        if not script.is_file():
            return {"status": UNKNOWN, "exit_code": None, "reason": f"canary script missing: {script}",
                    "result": None}
        # Align with existing canary gate CLI: forward rollback options so the
        # gate owns rollback/alarm/DB; atomic only reads result.json.
        if args.rollback_manifest and not _has_opt(canary_args, "--rollback-manifest"):
            canary_args.extend(["--rollback-manifest", args.rollback_manifest])
        if args.rollback_cmd and not _has_opt(canary_args, "--rollback-cmd"):
            canary_args.extend(["--rollback-cmd", args.rollback_cmd])
        if args.rollback_dry_run and not _has_opt(canary_args, "--rollback-dry-run"):
            canary_args.append("--rollback-dry-run")
        if args.canary_run_dir and not _has_opt(canary_args, "--run-dir"):
            canary_args.extend(["--run-dir", args.canary_run_dir])
        argv = [sys.executable, str(script)] + canary_args
        cmd = " ".join(shlex.quote(a) for a in argv)
        label = "deploy-canary-gate"
    code, out, err, timed_out, dur = run_command(cmd, args.canary_timeout, redactor)
    result = None
    run_dir_str = args.canary_run_dir or _opt_value(canary_args, "--run-dir")
    run_dir = Path(run_dir_str) if run_dir_str else None
    result_path = run_dir / "result.json" if run_dir else None
    if result_path and result_path.is_file() and result_path.stat().st_size <= MAX_MANIFEST_BYTES:
        try:
            result = json.loads(result_path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            result = None
    if timed_out:
        status = UNKNOWN
        reason = f"canary timed out after {args.canary_timeout:g}s"
    else:
        rc_state = PASS if code == 0 else (UNKNOWN if code == 3 else FAIL)
        res_state = None
        if isinstance(result, dict):
            overall = str(result.get("overall", "")).lower()
            res_state = {"pass": PASS, "fail": FAIL, "unknown": UNKNOWN}.get(overall)
        if rc_state == PASS and res_state in (None, PASS):
            status = PASS
        elif rc_state == FAIL or res_state == FAIL:
            status = FAIL
        else:
            status = UNKNOWN
        reason = f"canary exit={code}" + (f" overall={result.get('overall')}" if isinstance(result, dict) else "")
    return {"status": status, "exit_code": code, "timed_out": timed_out,
            "duration_ms": dur, "command": label, "reason": reason,
            "stdout": out, "stderr": err, "result": result}


def load_state(path: Path):
    if not path.exists():
        return None
    raw = path.read_text(encoding="utf-8")
    st = json.loads(raw)
    if not isinstance(st, dict) or st.get("version") != 1:
        raise ValueError("invalid state file")
    return st


PHASE_NEW = "new"
PHASE_PRECHECK_PASSED = "precheck_passed"
PHASE_APPLIED = "applied"
PHASE_DONE = "done"
PHASE_ROLLED_BACK = "rolled_back"
PHASE_ROLLBACK_FAILED = "rollback_failed"
PHASE_STOPPED_UNKNOWN = "stopped_unknown"
PHASE_PRECHECK_FAILED = "precheck_failed"


def result_for_state(st: dict, steps: list[str]) -> dict:
    phase = st.get("phase")
    status = st.get("status") or {
        PHASE_DONE: PASS,
        PHASE_ROLLED_BACK: FAIL,
        PHASE_ROLLBACK_FAILED: FAIL,
        PHASE_PRECHECK_FAILED: FAIL,
        PHASE_STOPPED_UNKNOWN: UNKNOWN,
    }.get(phase, DRY_RUN)
    return {
        "status": status,
        "phase": phase,
        "release_id": st.get("release_id"),
        "steps": steps,
        "state_path": st.get("state_path"),
        "rollback_point": st.get("rollback_point"),
        "readback": st.get("readback"),
        "drift": st.get("drift"),
        "canary": st.get("canary"),
        "rollback": st.get("rollback"),
        "known_good": st.get("known_good"),
        "reason": st.get("reason", ""),
    }


def _state_update(st: dict, phase: str, status: str, state_path: Path, **fields) -> None:
    st["phase"] = phase
    st["status"] = status
    st["updated_at"] = now_utc()
    st.update(fields)
    write_json_atomic(state_path, st)


def cmd_preflight(args, redactor: Redactor) -> int:
    target = inspect_target(args.manifest)
    report = {
        "status": target["status"],
        "manifest": os.path.abspath(args.manifest),
        "manifest_sha256": target.get("manifest_sha256"),
        "release_id": (target.get("manifest") or {}).get("release_id")
        if isinstance(target.get("manifest"), dict) else None,
        "reason": target.get("reason", ""),
        "readback": None,
        "drift": None,
    }
    states = [target["status"]]
    if args.observe_dir and isinstance(target.get("manifest"), dict):
        rb = readback_report(args.observe_dir, target["manifest"])
        report["readback"] = rb
        states.append(rb["status"])
    if args.known_good and isinstance(target.get("manifest"), dict):
        baseline, base_err = MC.load_manifest(args.known_good)
        if base_err:
            drift = {"status": UNKNOWN, "reason": base_err, "checks": []}
        else:
            drift = MC.compare_manifests(target["manifest"], baseline)
        report["drift"] = drift
        states.append(drift["status"])
    report["status"] = aggregate_states(*states)
    if args.json:
        print(json.dumps(report, ensure_ascii=False, indent=2))
    else:
        print(f"DEPLOY_ATOMIC_PREFLIGHT status={report['status']} "
              f"release_id={report['release_id'] or UNKNOWN} manifest={report['manifest']}")
        if report["reason"]:
            print("REASON " + redactor.clip(report["reason"]))
        for section in ("readback", "drift"):
            if isinstance(report.get(section), dict):
                sec = report[section]
                print(f"{section.upper()} status={sec.get('status')} summary={sec.get('summary')}")
                for chk in sec.get("checks", []):
                    if chk.get("state") != PASS:
                        print(f"  {chk.get('state')} {chk.get('name')}: {chk.get('reason', '')}")
    return status_to_exit(report["status"])


def cmd_rollback(args, redactor: Redactor) -> int:
    request = {
        "release_id": args.release_id or "manual-rollback",
        "time": now_utc(),
        "action": "rollback whole set",
        "dry_run": bool(args.dry_run),
        "manifest": args.rollback_manifest or "",
        "reason": args.reason or "manual rollback request",
    }
    rec = execute_rollback(args, request, redactor, None)
    out = {"status": PASS if rec.get("ok") else FAIL, "dry_run": bool(args.dry_run),
           "rollback": rec, "request": request, "time": now_utc()}
    if args.out:
        write_json_atomic(Path(args.out), out, mode=0o644)
    if args.json:
        print(json.dumps(out, ensure_ascii=False, indent=2))
    else:
        print(f"DEPLOY_ATOMIC_ROLLBACK status={out['status']} dry_run={out['dry_run']} "
              f"ok={rec.get('ok')} exit={rec.get('exit_code')} reason={rec.get('reason')}")
        if rec.get("stdout"):
            print(redactor.clip(rec["stdout"], 2000).rstrip())
        if rec.get("stderr"):
            print(redactor.clip(rec["stderr"], 2000).rstrip(), file=sys.stderr)
    return 0 if rec.get("ok") else 1


def cmd_run(args, redactor: Redactor) -> int:
    state_path = Path(args.state).expanduser() if args.state else None
    if not args.dry_run and state_path is None:
        print("deploy-atomic: --state is required unless --dry-run", file=sys.stderr)
        return 2
    target = inspect_target(args.manifest)
    target_data = target.get("manifest")
    release_id = target_data.get("release_id") if isinstance(target_data, dict) else None
    steps: list[str] = []

    if args.dry_run:
        steps = [
            "validate_target=" + target["status"],
            "drift_check_observed_vs_baseline" if args.baseline else "drift_check=skipped",
            "capture_rollback_point" + (" (with DB snapshot)" if getattr(args, "db_path", "") and not getattr(args, "no_db_snapshot", False) else ""),
            "apply",
            "readback_observed_vs_target",
            "invoke_canary_gate (no probe reimplementation)",
            "if FAIL: rollback once; if UNKNOWN: stop no rollback; if PASS: advance",
        ]
        result = {"status": DRY_RUN, "phase": PHASE_NEW, "release_id": release_id,
                  "steps": steps, "dry_run": True,
                  "target": target["status"], "reason": target.get("reason", ""),
                  "state_path": str(state_path) if state_path else None,
                  "rollback_point": None, "readback": None, "drift": None,
                  "canary": None, "rollback": None, "known_good": None}
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return 0

    try:
        st = load_state(state_path)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print(f"deploy-atomic: state unreadable: {exc}", file=sys.stderr)
        return 2
    if st is not None and st.get("release_id") != release_id:
        print(f"deploy-atomic: state belongs to release {st.get('release_id')!r}, not {release_id!r}",
              file=sys.stderr)
        return 2
    if st is not None and st.get("phase") in (PHASE_DONE, PHASE_ROLLED_BACK,
                                              PHASE_ROLLBACK_FAILED, PHASE_PRECHECK_FAILED,
                                              PHASE_STOPPED_UNKNOWN):
        res = result_for_state(st, steps + [f"no-op: already {st.get('phase')}"])
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return status_to_exit(res["status"])
    if st is None:
        st = {"version": 1, "release_id": release_id, "phase": PHASE_NEW,
              "status": DRY_RUN, "created_at": now_utc(), "state_path": str(state_path)}

    if target["status"] != PASS:
        phase = PHASE_STOPPED_UNKNOWN if target["status"] == UNKNOWN else PHASE_PRECHECK_FAILED
        _state_update(st, phase, target["status"], state_path,
                      reason=target.get("reason", ""), target_sha256=target.get("manifest_sha256"))
        res = result_for_state(st, steps + ["validate_target=" + target["status"]])
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return status_to_exit(target["status"])

    baseline_data = None
    drift = None
    if args.baseline:
        baseline_data, base_err = MC.load_manifest(args.baseline)
        if base_err:
            drift = {"status": UNKNOWN, "reason": base_err, "checks": []}
        else:
            obs_before = observe_manifest(args.observe_dir,
                                          release_id=baseline_data.get("release_id") or "baseline",
                                          env=os.environ)
            drift = MC.compare_manifests(obs_before, baseline_data)
        if drift["status"] != PASS:
            phase = PHASE_STOPPED_UNKNOWN if drift["status"] == UNKNOWN else PHASE_PRECHECK_FAILED
            _state_update(st, phase, drift["status"], state_path,
                          drift=drift, reason="pre-apply drift check: " + drift["status"])
            res = result_for_state(st, steps + ["drift_check=" + drift["status"]])
            print(json.dumps(res, ensure_ascii=False, indent=2))
            return status_to_exit(drift["status"])
        steps.append("drift_check=PASS")

    if not st.get("rollback_point"):
        db_path = None if getattr(args, "no_db_snapshot", False) else (getattr(args, "db_path", "") or None)
        db_snapshot_path = getattr(args, "db_snapshot", "") or None
        if db_path and not db_snapshot_path:
            db_snapshot_path = str(state_path.parent / (Path(db_path).name + ".snapshot"))
        point = capture_rollback_point(
            args.previous_manifest, args.observe_dir, baseline_data, os.environ,
            db_path=db_path, db_snapshot_path=db_snapshot_path,
            manifest_path=args.manifest,
        )
        if point.get("status") != "OK":
            _state_update(st, PHASE_STOPPED_UNKNOWN, UNKNOWN, state_path,
                          rollback_point=point, reason="rollback point unavailable")
            res = result_for_state(st, steps + ["rollback_point=UNKNOWN"])
            print(json.dumps(res, ensure_ascii=False, indent=2))
            return 2
        if getattr(args, "no_db_snapshot", False) and getattr(args, "db_path", ""):
            steps.append("db_snapshot=skipped(escape_hatch)")
        _state_update(st, PHASE_PRECHECK_PASSED, DRY_RUN, state_path,
                      rollback_point=point, drift=drift, target_sha256=target.get("manifest_sha256"))
        steps.append("capture_rollback_point=OK")
    else:
        steps.append("rollback_point=reused")

    if st.get("phase") == PHASE_PRECHECK_PASSED:
        if not args.apply_cmd:
            _state_update(st, PHASE_STOPPED_UNKNOWN, UNKNOWN, state_path,
                          reason="apply command not configured (--apply-cmd)")
            res = result_for_state(st, steps + ["apply=UNKNOWN"])
            print(json.dumps(res, ensure_ascii=False, indent=2))
            return 2
        code, out, err, timed_out, dur = run_command(
            args.apply_cmd, args.apply_timeout, redactor)
        st["apply"] = {"exit_code": code, "timed_out": timed_out, "duration_ms": dur,
                       "stdout": out, "stderr": err}
        if timed_out or code != 0:
            steps.append(f"apply=FAIL(exit={code if not timed_out else 'timeout'})")
            _state_update(st, PHASE_ROLLBACK_FAILED, FAIL, state_path,
                          reason="apply failed", apply=st["apply"])
            request = {"release_id": release_id, "time": now_utc(),
                       "action": "rollback after apply failure",
                       "dry_run": bool(args.rollback_dry_run),
                       "manifest": args.rollback_manifest or "", "apply": st["apply"]}
            rec = execute_rollback(args, request, redactor, state_path, st.get("rollback_point"))
            _state_update(st, PHASE_ROLLED_BACK if rec.get("ok") else PHASE_ROLLBACK_FAILED,
                          FAIL, state_path, rollback=rec,
                          reason="apply failed; rollback " + ("ok" if rec.get("ok") else "failed"))
            res = result_for_state(st, steps + ["rollback=" + ("ok" if rec.get("ok") else "failed")])
            print(json.dumps(res, ensure_ascii=False, indent=2))
            return 1
        steps.append("apply=PASS")
        _state_update(st, PHASE_APPLIED, DRY_RUN, state_path, apply=st["apply"])
    elif st.get("phase") == PHASE_APPLIED:
        steps.append("apply=reused")
    else:
        _state_update(st, PHASE_STOPPED_UNKNOWN, UNKNOWN, state_path,
                      reason=f"unexpected state phase {st.get('phase')!r}")
        return 2

    if not args.observe_dir:
        _state_update(st, PHASE_STOPPED_UNKNOWN, UNKNOWN, state_path,
                      reason="observe dir missing for post-apply readback")
        res = result_for_state(st, steps + ["readback=UNKNOWN"])
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return 2
    rb = readback_report(args.observe_dir, target_data, env=os.environ)
    st["readback"] = rb
    steps.append("readback=" + rb["status"])
    if rb["status"] == UNKNOWN:
        _state_update(st, PHASE_STOPPED_UNKNOWN, UNKNOWN, state_path,
                      readback=rb, reason="post-apply readback UNKNOWN; stopped without rollback")
        res = result_for_state(st, steps)
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return 2
    if rb["status"] == FAIL:
        request = {"release_id": release_id, "time": now_utc(),
                   "action": "rollback after post-apply readback FAIL",
                   "dry_run": bool(args.rollback_dry_run),
                   "manifest": args.rollback_manifest or "", "readback": rb}
        rec = execute_rollback(args, request, redactor, state_path, st.get("rollback_point"))
        _state_update(st, PHASE_ROLLED_BACK if rec.get("ok") else PHASE_ROLLBACK_FAILED,
                      FAIL, state_path, readback=rb, rollback=rec,
                      reason="readback FAIL; rollback " + ("ok" if rec.get("ok") else "failed"))
        res = result_for_state(st, steps + ["rollback=" + ("ok" if rec.get("ok") else "failed")])
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return 1

    canary = run_canary(args, redactor, state_path.parent)
    st["canary"] = {k: v for k, v in canary.items() if k != "result"}
    if isinstance(canary.get("result"), dict):
        st["canary"]["gate_overall"] = canary["result"].get("overall")
        st["canary"]["gate_decision"] = canary["result"].get("decision")
        st["canary"]["gate_rollback"] = canary["result"].get("rollback")
    steps.append("canary=" + canary["status"])
    if canary["status"] == UNKNOWN:
        _state_update(st, PHASE_STOPPED_UNKNOWN, UNKNOWN, state_path,
                      canary=st["canary"],
                      reason="canary UNKNOWN; stopped without advance or rollback")
        res = result_for_state(st, steps)
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return 2
    if canary["status"] == FAIL:
        gate_rollback = None
        if isinstance(canary.get("result"), dict):
            gate_rollback = canary["result"].get("rollback")
        if isinstance(gate_rollback, dict) and gate_rollback.get("attempted"):
            rec = gate_rollback
            rec.setdefault("command", "canary-gate-rollback")
            steps.append("rollback=gate_result")
        else:
            request = {"release_id": release_id, "time": now_utc(),
                       "action": "rollback after canary FAIL",
                       "dry_run": bool(args.rollback_dry_run),
                       "manifest": args.rollback_manifest or "", "canary": st["canary"]}
            rec = execute_rollback(args, request, redactor, state_path, st.get("rollback_point"))
            steps.append("rollback=" + ("ok" if rec.get("ok") else "failed"))
        _state_update(st, PHASE_ROLLED_BACK if rec.get("ok") else PHASE_ROLLBACK_FAILED,
                      FAIL, state_path, canary=st["canary"], rollback=rec,
                      reason="canary FAIL; rollback " + ("ok" if rec.get("ok") else "failed"))
        res = result_for_state(st, steps)
        print(json.dumps(res, ensure_ascii=False, indent=2))
        return 1

    kg_payload = None
    if args.known_good_pointer:
        kg_payload = {
            "release_id": release_id,
            "manifest": os.path.abspath(args.manifest),
            "manifest_sha256": target.get("manifest_sha256"),
            "updated_at": now_utc(),
        }
        write_json_atomic(Path(args.known_good_pointer), kg_payload, mode=0o644)
        st["known_good"] = kg_payload
        steps.append("known_good_pointer=updated")
    steps.append("advance=done")
    _state_update(st, PHASE_DONE, PASS, state_path,
                  canary=st["canary"], known_good=st.get("known_good"))
    res = result_for_state(st, steps)
    print(json.dumps(res, ensure_ascii=False, indent=2))
    return 0


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        description="Atomic deploy orchestration for version=1 deploy manifest (PLAN §4 C)")
    sub = p.add_subparsers(dest="command", required=True)

    pf = sub.add_parser("preflight", aliases=["verify"],
                        help="validate manifest and compare readback/drift (no writes)")
    pf.add_argument("--manifest", required=True)
    pf.add_argument("--observe-dir")
    pf.add_argument("--known-good", help="known-good baseline manifest for drift diff")
    pf.add_argument("--json", action="store_true")

    rb = sub.add_parser("rollback", help="run rollback hook (optionally --dry-run)")
    rb.add_argument("--rollback-manifest", default="")
    rb.add_argument("--rollback-cmd", default=os.environ.get("DEPLOY_ATOMIC_ROLLBACK_CMD", ""))
    rb.add_argument("--db-path", default="", help="override target bridge.db for --db-snapshot-meta")
    rb.add_argument("--db-snapshot-meta", default="", help="DB snapshot metadata JSON to restore")
    rb.add_argument("--sync-script", default=str(DEFAULT_SYNC_SCRIPT))
    rb.add_argument("--docker", default=os.environ.get("DEPLOY_ATOMIC_DOCKER", "docker"))
    rb.add_argument("--dry-run", action="store_true")
    rb.add_argument("--rollback-timeout", type=float, default=120.0)
    rb.add_argument("--release-id", default="")
    rb.add_argument("--reason", default="")
    rb.add_argument("--out", default="")
    rb.add_argument("--json", action="store_true")

    run = sub.add_parser("run", help="run ordered atomic deploy state machine")
    run.add_argument("--manifest", required=True)
    run.add_argument("--observe-dir", required=True)
    run.add_argument("--state", default="")
    run.add_argument("--baseline", help="known-good baseline manifest for pre-apply drift check")
    run.add_argument("--previous-manifest", help="previous manifest for rollback point")
    run.add_argument("--apply-cmd", default=os.environ.get("DEPLOY_ATOMIC_APPLY_CMD", ""))
    run.add_argument("--apply-timeout", type=float, default=120.0)
    run.add_argument("--canary-script", default=str(DEFAULT_CANARY_SCRIPT))
    run.add_argument("--canary-arg", action="append", default=[])
    run.add_argument("--canary-cmd", default=os.environ.get("DEPLOY_ATOMIC_CANARY_CMD", ""))
    run.add_argument("--canary-run-dir", default="")
    run.add_argument("--canary-timeout", type=float, default=300.0)
    run.add_argument("--rollback-manifest", default="")
    run.add_argument("--rollback-cmd", default=os.environ.get("DEPLOY_ATOMIC_ROLLBACK_CMD", ""))
    run.add_argument("--db-path", default="", help="bridge.db to WAL-snapshot before apply and restore on rollback")
    run.add_argument("--db-snapshot", default="", help="destination DB snapshot path (default under state dir)")
    run.add_argument("--no-db-snapshot", action="store_true", help="escape hatch: skip DB snapshot")
    run.add_argument("--sync-script", default=str(DEFAULT_SYNC_SCRIPT))
    run.add_argument("--docker", default=os.environ.get("DEPLOY_ATOMIC_DOCKER", "docker"))
    run.add_argument("--rollback-dry-run", action="store_true")
    run.add_argument("--rollback-timeout", type=float, default=120.0)
    run.add_argument("--known-good-pointer", default="")
    run.add_argument("--dry-run", action="store_true")
    return p


def main(argv=None) -> int:
    args = build_parser().parse_args(argv)
    redactor = Redactor()
    if args.command in ("preflight", "verify"):
        return cmd_preflight(args, redactor)
    if args.command == "rollback":
        return cmd_rollback(args, redactor)
    if args.command == "run":
        return cmd_run(args, redactor)
    return 2


if __name__ == "__main__":
    sys.exit(main())
