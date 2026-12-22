#!/usr/bin/env python3
"""Bridge host deploy agent: declarative converge + layer-1 auto-rollback.

Installed as a thin launcher in ~/.local/bin/bridge-deploy-agent, or run
directly via the systemd user unit deploy/systemd/bridge-deploy-agent.service.
Production defaults automatic pipeline claim/deploy OFF (PIPELINE_ENABLED=0);
manual trigger remains available.  The agent is versioned independently from
the control image and never self-updates.

Seven owner preconditions gate auto-deploy: single-writer lock, minimum agent
version, ROLLED_BACK SHA bar, disk free, available memory, credential window,
and drain flag.  Post-switch layer-1 FAIL (canary hard failure) triggers
exactly one automatic rollback; UNKNOWN holds and never rolls back.
``PIPELINE_ENABLED=0`` is the emergency escape hatch that disables automatic
claim/deploy (manual trigger remains available) and is the default in production
unit/env wiring; ``BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0`` also defaults off.
``--escape-hatch`` / ``BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH`` bypasses pre-deploy
gates with an audited reason.

Reuses existing tables: advisory_locks (single writer + epoch),
idempotency_keys (state/meta/requests/runs/drain), receipts (run summary),
and deploy/sync-acp-remote-from-image.py (acp-remote backup+swap+rollback).
No new database tables are introduced.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shlex
import shutil
import socket
import sqlite3
import subprocess
import sys
import time
import uuid
from datetime import datetime, timezone
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(REPO_ROOT / "deploy"))
from deploy_chain.common import SECRET_ENV_RE, load_env_file, sha256_file, sha256_text, utcnow  # noqa: E402
from deploy_chain.backtest import parse_expiry, redact  # noqa: E402

AGENT_VERSION = "0.1.0"
SPEC_SCHEMA = 1
LOCK_NAME = "bridge-deploy-agent"
IDEM_SCOPE = "deploy_agent"
READY_SCOPE = "deploy_ready"
FAR_EXPIRES = 4102444800
MAX_IDEM_BYTES = 65536
MAX_RECEIPT_META = 4096
DEFAULT_ORDER_DOC = "default_order comes from deploy/docker/containers.spec.json"
TOKEN_RE = re.compile(r"(gh[pousr]_[A-Za-z0-9_]{12,}|github_pat_[A-Za-z0-9_]{12,}|cbt_[A-Za-z0-9_]{12,})")
EXPR_RE = re.compile(r"\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?-|:?\?)([^}]*))?\}")


class AgentError(Exception):
    pass


class SpecError(AgentError):
    pass


class GateRefused(AgentError):
    def __init__(self, code, message, details=None):
        super().__init__(message)
        self.code = code
        self.details = details or {}


class LockBusy(AgentError):
    pass


class UnknownObservation(AgentError):
    pass


class RecreateFailure(AgentError):
    pass


def now_epoch() -> float:
    return time.time()


def semver_tuple(v: str):
    m = re.match(r"^\s*v?(\d+)\.(\d+)\.(\d+)", str(v or ""))
    if not m:
        raise SpecError(f"invalid semver: {v!r}")
    return tuple(int(x) for x in m.groups())


def parse_report_expiry(value):
    if value is None or str(value).strip() == "":
        return None
    s = str(value).strip()
    if s.isdigit():
        return float(s)
    dt = parse_expiry(s)
    if dt is not None:
        return dt.timestamp()
    try:
        return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()
    except Exception:
        return None


def redact_obj(obj):
    if isinstance(obj, dict):
        out = {}
        for k, v in obj.items():
            if SECRET_ENV_RE.search(str(k)):
                out[k] = "<redacted>"
            else:
                out[k] = redact_obj(v)
        return out
    if isinstance(obj, list):
        return [redact_obj(x) for x in obj]
    if isinstance(obj, str):
        return TOKEN_RE.sub("<redacted>", redact(obj))
    return obj


def resolve_expressions(value, env):
    if isinstance(value, dict):
        return {k: resolve_expressions(v, env) for k, v in value.items()}
    if isinstance(value, list):
        return [resolve_expressions(v, env) for v in value]
    if not isinstance(value, str):
        return value

    def repl(m):
        if m.group(0) == "$$":
            return "$"
        name = m.group(1)
        op = m.group(2) or ""
        arg = m.group(3) or ""
        if op.startswith(":?") or op == "?":
            have = name in env and (env[name] != "" if op.startswith(":") else True)
            if not have:
                raise SpecError(f"required env var {name} is not set: {arg or 'missing'}")
            return env[name]
        if op in (":-", "-"):
            have = name in env and (env[name] != "" if op == ":-" else True)
            return env[name] if have else arg
        if name in env:
            return env[name]
        return ""
    return EXPR_RE.sub(repl, value)


def canonical_json(obj) -> str:
    return json.dumps(obj, ensure_ascii=False, sort_keys=True, separators=(",", ":"))


def spec_container_hash(definition) -> str:
    return hashlib.sha256(canonical_json(definition).encode("utf-8")).hexdigest()


def validate_spec(spec: dict, spec_path: Path, repo_root: Path) -> dict:
    if not isinstance(spec, dict) or spec.get("schema") != SPEC_SCHEMA:
        raise SpecError(f"unsupported spec schema in {spec_path}")
    min_ver = spec.get("min_agent_version")
    semver_tuple(min_ver)
    if semver_tuple(AGENT_VERSION) < semver_tuple(min_ver):
        raise SpecError(
            f"agent {AGENT_VERSION} is below spec minimum {min_ver}; refusing (update host agent first)")
    services = spec.get("services")
    if not isinstance(services, dict) or not services:
        raise SpecError("spec has no services")
    names = set()
    for name, rec in services.items():
        if not isinstance(rec, dict):
            raise SpecError(f"service {name} is not an object")
        cname = rec.get("container_name")
        if not cname or cname in names:
            raise SpecError(f"invalid/duplicate container_name for {name}: {cname!r}")
        names.add(cname)
        definition = rec.get("definition")
        if not isinstance(definition, dict):
            raise SpecError(f"service {name} missing definition")
        need = spec_container_hash(definition)
        if rec.get("container_hash") != need:
            raise SpecError(
                f"service {name} container_hash mismatch (declared {rec.get('container_hash')}, computed {need}); regenerate with deploy/generate_container_spec.py")
        env = definition.get("environment") or {}
        if not isinstance(env, dict):
            raise SpecError(f"service {name} environment must be a map")
        for k, v in env.items():
            if TOKEN_RE.search(str(v)):
                raise SpecError(f"service {name} environment {k} appears to contain a secret value; spec must only reference env files/expressions")
        if rec.get("env_files") and not all(isinstance(x, str) and x for x in rec["env_files"]):
            raise SpecError(f"service {name} env_files must be path strings")
    order = spec.get("order")
    if not isinstance(order, list) or set(order) != set(services):
        raise SpecError("spec order must list every service exactly once")
    default_order = spec.get("default_order")
    if not isinstance(default_order, list) or any(n not in services for n in default_order):
        raise SpecError("spec default_order contains unknown services")
    spec["_path"] = str(spec_path)
    spec["_repo_root"] = str(repo_root)
    spec["_hash"] = sha256_file(spec_path)
    return spec


def load_spec(path: Path, repo_root: Path) -> dict:
    try:
        spec = json.loads(Path(path).read_text(encoding="utf-8"))
    except Exception as exc:
        raise SpecError(f"cannot read spec {path}: {exc}") from exc
    return validate_spec(spec, Path(path), repo_root)


def referenced_unknown(spec: dict) -> list:
    return list(spec.get("unknown") or [])


# ---------------------------- database helpers ----------------------------

def db_connect(db_path: str) -> sqlite3.Connection:
    p = Path(db_path)
    if not p.exists():
        raise AgentError(f"database not found: {db_path}")
    conn = sqlite3.connect(str(p), timeout=30, isolation_level=None)
    conn.row_factory = sqlite3.Row
    try:
        conn.execute("PRAGMA busy_timeout=30000")
    except Exception:
        pass
    return conn


def require_tables(conn: sqlite3.Connection):
    names = {r[0] for r in conn.execute("SELECT name FROM sqlite_master WHERE type='table'")}
    missing = {"advisory_locks", "idempotency_keys", "receipts"} - names
    if missing:
        raise AgentError(f"database missing required tables: {sorted(missing)}; run bridge db migrate")


def db_idem_get(conn, scope, key):
    row = conn.execute(
        "SELECT response_json, response_code, expires_at FROM idempotency_keys WHERE scope=? AND key=?",
        (scope, key)).fetchone()
    if not row:
        return None
    raw = row["response_json"]
    try:
        payload = json.loads(raw) if raw else None
    except Exception:
        payload = raw
    return {"payload": payload, "code": row["response_code"], "expires_at": row["expires_at"]}


def db_idem_put(conn, scope, key, payload, request_hash="", expires_at=FAR_EXPIRES, code=0):
    raw = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    if len(raw.encode("utf-8")) > MAX_IDEM_BYTES:
        raise AgentError(f"state payload too large for idempotency_keys ({len(raw)} bytes): {scope}/{key}")
    conn.execute(
        """INSERT INTO idempotency_keys(scope,key,request_hash,response_json,response_code,created_at,expires_at)
           VALUES(?,?,?,?,?,?,?)
           ON CONFLICT(scope,key) DO UPDATE SET
             request_hash=excluded.request_hash,
             response_json=excluded.response_json,
             response_code=excluded.response_code,
             expires_at=excluded.expires_at""",
        (scope, key, request_hash, raw, int(code), int(now_epoch()), int(expires_at)))


def load_state(conn) -> dict:
    row = db_idem_get(conn, IDEM_SCOPE, "state")
    state = row["payload"] if row and isinstance(row["payload"], dict) else {}
    state.setdefault("schema", 1)
    state.setdefault("epoch", 0)
    state.setdefault("phase", "idle")
    state.setdefault("rolled_back_shas", {})
    state.setdefault("known_good", None)
    state.setdefault("current", None)
    return state


def save_state(conn, state: dict):
    state["updated_at"] = utcnow()
    db_idem_put(conn, IDEM_SCOPE, "state", state)


def write_meta(conn, state, extra=None):
    meta = {
        "agent_version": AGENT_VERSION,
        "host": socket.gethostname(),
        "pid": os.getpid(),
        "epoch": state.get("epoch", 0),
        "updated_at": utcnow(),
        "pipeline_enabled": pipeline_enabled(),
        "auto_claim": auto_claim_enabled(),
        "escape_hatch": env_truthy("BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH"),
    }
    prev = db_idem_get(conn, IDEM_SCOPE, "meta")
    old = prev["payload"] if prev and isinstance(prev["payload"], dict) else {}
    if "escape_hatch_used" in old:
        # Keep the audited bypass reasons across later last_status writes.
        meta["escape_hatch_used"] = old["escape_hatch_used"]
    if extra:
        meta.update(extra)
    db_idem_put(conn, IDEM_SCOPE, "meta", meta)
    return meta


def env_truthy(name: str) -> bool:
    return str(os.environ.get(name, "")).strip().lower() in ("1", "true", "yes", "on")


def pipeline_enabled() -> bool:
    """Emergency escape hatch: PIPELINE_ENABLED=0 disables auto claim/deploy.

    Unset means no kill switch is active; explicit false tokens turn automatic
    pipeline processing off while keeping manual trigger/operations available.
    """
    raw = os.environ.get("PIPELINE_ENABLED")
    if raw is None or not str(raw).strip():
        return True
    return str(raw).strip().lower() in ("1", "true", "yes", "on")


def auto_claim_enabled() -> bool:
    if not pipeline_enabled():
        return False
    return env_truthy("PIPELINE_ENABLED") or env_truthy("BRIDGE_DEPLOY_AGENT_AUTO_CLAIM")


class AgentLock:
    def __init__(self, conn, ttl=3600):
        self.conn = conn
        self.ttl = ttl
        self.owner = None
        self.epoch = None

    def acquire(self, state):
        host = socket.gethostname()
        now = now_epoch()
        self.conn.execute("BEGIN IMMEDIATE")
        try:
            row = self.conn.execute(
                "SELECT owner_instance_id, expires_at FROM advisory_locks WHERE lock_name=?",
                (LOCK_NAME,)).fetchone()
            if row and float(row["expires_at"] or 0) > now and row["owner_instance_id"]:
                raise LockBusy(f"deploy agent lock held by {row['owner_instance_id']} until {int(row['expires_at'])}")
            epoch = int(state.get("epoch", 0)) + 1
            owner = f"{host}:{os.getpid()}:{uuid.uuid4().hex[:8]}:{epoch}"
            self.conn.execute(
                """INSERT INTO advisory_locks(lock_name,owner_instance_id,acquired_at,heartbeat_at,expires_at)
                   VALUES(?,?,?,?,?)
                   ON CONFLICT(lock_name) DO UPDATE SET
                     owner_instance_id=excluded.owner_instance_id,
                     acquired_at=excluded.acquired_at,
                     heartbeat_at=excluded.heartbeat_at,
                     expires_at=excluded.expires_at""",
                (LOCK_NAME, owner, now, now, now + self.ttl))
            state["epoch"] = epoch
            state["agent_version"] = AGENT_VERSION
            save_state(self.conn, state)
            self.conn.execute("COMMIT")
            self.owner = owner
            self.epoch = epoch
            return epoch
        except Exception:
            self.conn.execute("ROLLBACK")
            raise

    def heartbeat(self, state=None):
        if not self.owner:
            return
        now = now_epoch()
        cur = self.conn.execute(
            "UPDATE advisory_locks SET heartbeat_at=?, expires_at=? WHERE lock_name=? AND owner_instance_id=?",
            (now, now + self.ttl, LOCK_NAME, self.owner))
        if cur.rowcount != 1:
            raise LockBusy("deploy agent lock lost/stolen")
        if state is not None:
            save_state(self.conn, state)

    def release(self):
        if not self.owner:
            return
        try:
            self.conn.execute(
                "DELETE FROM advisory_locks WHERE lock_name=? AND owner_instance_id=?",
                (LOCK_NAME, self.owner))
        finally:
            self.owner = None

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.release()


# ---------------------------- docker helpers ----------------------------

class Docker:
    def __init__(self, binary, log=None):
        self.binary = str(binary or "docker")
        self.log = log if log is not None else []
        parts = shlex.split(self.binary) or ["docker"]

    def argv(self, args):
        return (shlex.split(self.binary) or ["docker"]) + [str(a) for a in args]

    def run(self, args, timeout=600, input_text=None):
        argv = self.argv(args)
        shown = [redact(TOKEN_RE.sub("<redacted>", str(a))) for a in args]
        entry = {"argv": shown, "rc": None}
        try:
            p = subprocess.run(argv, capture_output=True, text=True, timeout=timeout,
                               input=input_text, env=os.environ.copy())
            entry["rc"] = p.returncode
            entry["stdout_tail"] = redact((p.stdout or "")[-800:])
            entry["stderr_tail"] = redact((p.stderr or "")[-800:])
            self.log.append(entry)
            return p
        except FileNotFoundError as exc:
            entry["rc"] = 127
            entry["error"] = f"docker binary not found: {self.binary}"
            self.log.append(entry)
            raise UnknownObservation(f"docker unavailable: {exc}") from exc
        except subprocess.TimeoutExpired as exc:
            entry["rc"] = 124
            entry["error"] = f"docker command timed out after {timeout}s"
            self.log.append(entry)
            raise UnknownObservation(f"docker command timed out: {args[:2]}") from exc

    def inspect_container(self, name):
        p = self.run(["inspect", name], timeout=60)
        if p.returncode != 0:
            txt = ((p.stdout or "") + " " + (p.stderr or "")).lower()
            if "no such" in txt or "not found" in txt or "no such object" in txt:
                return None
            raise UnknownObservation(f"docker inspect {name} failed rc={p.returncode}: {redact((p.stderr or p.stdout or '')[:240])}")
        try:
            arr = json.loads(p.stdout or "[]")
        except Exception as exc:
            raise UnknownObservation(f"docker inspect {name} returned invalid JSON: {exc}") from exc
        if not arr:
            return None
        item = arr[0]
        st = item.get("State") or {}
        cfg = item.get("Config") or {}
        return {
            "name": name,
            "id": item.get("Id") or "",
            "image_id": item.get("Image") or "",
            "image_ref": cfg.get("Image") or "",
            "running": bool(st.get("Running")),
            "status": str(st.get("Status") or "").lower(),
            "restart_count": int(item.get("RestartCount") or st.get("RestartCount") or 0),
            "started_at": st.get("StartedAt") or "",
            "labels": cfg.get("Labels") or {},
            "raw": item,
        }

    def inspect_image(self, ref):
        p = self.run(["image", "inspect", ref], timeout=60)
        if p.returncode != 0:
            return None
        try:
            arr = json.loads(p.stdout or "[]")
        except Exception:
            return None
        if not arr:
            return None
        item = arr[0]
        repo_digests = item.get("RepoDigests") or []
        digest = ""
        if repo_digests:
            digest = str(repo_digests[0]).split("@", 1)[-1]
        if not digest:
            # image id is not a registry digest; report missing digest explicitly
            digest = ""
        return {"id": item.get("Id") or "", "digest": digest, "repo_digests": repo_digests}


def resolve_host_path(value: str, repo_root: Path) -> str:
    if not value:
        return value
    if value.startswith("/") or value.startswith("$"):
        return value
    return str((repo_root / "deploy" / "docker" / value).resolve())


def normalize_volumes(volumes, repo_root: Path):
    out = []
    for item in volumes or []:
        if isinstance(item, str):
            parts = item.split(":")
            if len(parts) >= 2 and parts[0] and not parts[0].startswith("$"):
                if parts[0].startswith(".") or "/" in parts[0]:
                    parts[0] = resolve_host_path(parts[0], repo_root)
            out.append(":".join(parts))
        elif isinstance(item, dict):
            rec = dict(item)
            src = rec.get("source")
            if isinstance(src, str) and src and not src.startswith("/"):
                rec["source"] = resolve_host_path(src, repo_root)
            out.append(rec)
    return out


def health_cmd_string(test) -> str:
    if isinstance(test, list):
        if not test:
            return ""
        if test[0] == "CMD-SHELL" and len(test) > 1:
            return str(test[1])
        if test[0] == "CMD":
            return " ".join(shlex.quote(str(x)) for x in test[1:])
        return " ".join(shlex.quote(str(x)) for x in test)
    return str(test or "")


def duration_seconds(value: str, default=None):
    s = str(value or "").strip()
    if not s:
        return default
    m = re.match(r"^(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)$", s)
    if not m:
        return default
    n = float(m.group(1))
    unit = m.group(2)
    factor = {"ns": 1e-9, "us": 1e-6, "µs": 1e-6, "ms": 1e-3, "s": 1, "m": 60, "h": 3600}[unit]
    return n * factor


def service_runtime(rec: dict, spec: dict, control_env: dict, image_ref: str, state_dir: Path,
                    service_name: str, candidate_sha: str, secrets_written: list):
    repo_root = Path(spec["_repo_root"])
    base = dict(os.environ)
    base.update(control_env or {})
    base["BRIDGE_CONTROL_IMAGE"] = image_ref
    definition = resolve_expressions(rec["definition"], base)
    definition["volumes"] = normalize_volumes(definition.get("volumes") or [], repo_root)
    env = definition.get("environment") or {}
    secret_lines = []
    public_env = {}
    for k, v in sorted(env.items()):
        sv = "" if v is None else str(v)
        if "\n" in sv or "\r" in sv:
            raise SpecError(f"service {service_name} env {k} contains newline")
        if SECRET_ENV_RE.search(k) or TOKEN_RE.search(sv):
            secret_lines.append(f"{k}={sv}")
        else:
            public_env[k] = sv
    runtime_env_file = None
    if secret_lines:
        run_dir = state_dir / "run"
        run_dir.mkdir(parents=True, exist_ok=True)
        runtime_env_file = run_dir / f"{service_name}-{candidate_sha[:8]}-{uuid.uuid4().hex[:6]}.env"
        fd = os.open(str(runtime_env_file), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write("\n".join(secret_lines) + "\n")
        secrets_written.append(str(runtime_env_file))
    return definition, public_env, runtime_env_file, rec.get("env_files") or []


def docker_run_args(container_name: str, definition: dict, public_env: dict, env_files: list,
                    runtime_env_file, image_ref: str, service_name: str, spec_hash: str,
                    candidate_sha: str):
    args = ["run", "-d", "--name", container_name]
    args += ["--label", "bridge.deploy.managed=true",
             "--label", f"bridge.deploy.service={service_name}",
             "--label", f"bridge.deploy.spec_hash={spec_hash}",
             "--label", f"bridge.deploy.candidate={candidate_sha[:12]}"]
    if definition.get("restart"):
        args += ["--restart", str(definition["restart"])]
    if definition.get("network_mode"):
        args += ["--network", str(definition["network_mode"])]
    if definition.get("user"):
        args += ["--user", str(definition["user"])]
    if definition.get("init"):
        args += ["--init"]
    if definition.get("read_only"):
        args += ["--read-only"]
    if definition.get("pid"):
        args += ["--pid", str(definition["pid"])]
    for cap in definition.get("cap_drop") or []:
        args += ["--cap-drop", str(cap)]
    for opt in definition.get("security_opt") or []:
        args += ["--security-opt", str(opt)]
    for opt in definition.get("sysctls") or []:
        args += ["--sysctl", str(opt)]
    mem = str(definition.get("mem_limit") or "").strip()
    if mem and mem not in ("0", "0b", "0m"):
        args += ["--memory", mem]
    for ef in env_files:
        args += ["--env-file", str(ef)]
    if runtime_env_file:
        args += ["--env-file", str(runtime_env_file)]
    for k, v in public_env.items():
        args += ["-e", f"{k}={v}"]
    for vol in definition.get("volumes") or []:
        if isinstance(vol, str):
            args += ["-v", vol]
        elif isinstance(vol, dict):
            typ = vol.get("type") or "bind"
            if typ == "bind":
                specv = f"{vol.get('source','')}:{vol.get('target','')}"
                if vol.get("read_only"):
                    specv += ":ro"
                args += ["-v", specv]
            elif typ == "volume":
                args += ["-v", f"{vol.get('source','')}:{vol.get('target','')}"]
            elif typ == "tmpfs":
                args += ["--tmpfs", vol.get("target") or "/tmp"]
            else:
                raise SpecError(f"unsupported volume type {typ} in service {service_name}")
    if definition.get("tmpfs"):
        tmp = definition["tmpfs"]
        vals = tmp if isinstance(tmp, list) else [tmp]
        for val in vals:
            args += ["--tmpfs", str(val)]
    hc = definition.get("healthcheck")
    if isinstance(hc, dict) and not hc.get("disable"):
        test = hc.get("test")
        cmd = health_cmd_string(test)
        if cmd:
            args += ["--health-cmd", cmd]
        for key, flag in (("interval", "--health-interval"), ("timeout", "--health-timeout"),
                          ("start_period", "--health-start-period")):
            if hc.get(key) is not None:
                secs = duration_seconds(hc.get(key))
                if secs is not None:
                    args += [flag, f"{max(1, int(round(secs)))}s"]
        if hc.get("retries") is not None:
            args += ["--health-retries", str(int(hc["retries"]))]
    logging_cfg = definition.get("logging")
    if isinstance(logging_cfg, dict):
        if logging_cfg.get("driver"):
            args += ["--log-driver", str(logging_cfg["driver"])]
        opts = logging_cfg.get("options") or {}
        if isinstance(opts, dict):
            for k, v in opts.items():
                args += ["--log-opt", f"{k}={v}"]
    entrypoint = definition.get("entrypoint")
    cmd = definition.get("command")
    if isinstance(entrypoint, list):
        if len(entrypoint) == 1:
            args += ["--entrypoint", str(entrypoint[0])]
        elif len(entrypoint) > 1:
            args += ["--entrypoint", str(entrypoint[0])]
            cmd = list(entrypoint[1:]) + (list(cmd) if isinstance(cmd, list) else ([cmd] if cmd else []))
    elif isinstance(entrypoint, str) and entrypoint:
        args += ["--entrypoint", entrypoint]
    for part in (definition.get("dns") or []):
        args += ["--dns", str(part)]
    if definition.get("stop_grace_period") is not None:
        secs = duration_seconds(definition["stop_grace_period"], 10) or 10
        args += ["--stop-timeout", str(max(1, int(round(secs))))]
    if definition.get("working_dir"):
        args += ["--workdir", str(definition["working_dir"])]
    args.append(image_ref)
    if cmd is not None and cmd != "" and cmd != []:
        if isinstance(cmd, list):
            args += [str(x) for x in cmd]
        else:
            args += shlex.split(str(cmd))
    return args


# ---------------------------- pre-deploy gates ----------------------------

def read_mem_available_mb():
    try:
        for line in Path("/proc/meminfo").read_text(encoding="utf-8").splitlines():
            if line.startswith("MemAvailable:"):
                return int(line.split()[1]) / 1024.0
    except OSError:
        return None
    return None


def disk_free_mb(path: Path):
    try:
        st = os.statvfs(str(path))
        return (st.f_bavail * st.f_frsize) / (1024.0 * 1024.0)
    except OSError:
        return None


def check_gates(args, state_dir: Path, control_env: dict, conn, state, persist=True):
    reasons = []
    details = {}
    free_mb = disk_free_mb(Path(args.df_path or args.repo_root))
    details["df"] = {"path": args.df_path or args.repo_root, "free_mb": None if free_mb is None else round(free_mb, 1),
                     "min_free_mb": args.min_free_mb}
    if free_mb is None:
        reasons.append("df unavailable")
    elif free_mb < float(args.min_free_mb):
        reasons.append(f"df free {free_mb:.0f}MB < {args.min_free_mb}MB")

    mem_mb = read_mem_available_mb()
    details["mem"] = {"available_mb": None if mem_mb is None else round(mem_mb, 1), "min_mem_mb": args.min_mem_mb}
    if mem_mb is None:
        reasons.append("MemAvailable unavailable")
    elif mem_mb < float(args.min_mem_mb):
        reasons.append(f"MemAvailable {mem_mb:.0f}MB < {args.min_mem_mb}MB")

    cred_env = dict(control_env or {})
    if args.cred_env_file:
        try:
            cred_env.update(load_env_file(Path(args.cred_env_file)))
        except Exception as exc:
            details["cred"] = {"error": f"cred env file unreadable: {exc}"}
            reasons.append("cred window UNKNOWN (cred env file)")
    if "BRIDGE_CRED_EXPIRES" not in cred_env:
        try:
            cred_env.update(load_env_file(Path("/home/collin/.config/bridge/relay.env")))
        except Exception:
            pass
    expires = parse_report_expiry(cred_env.get("BRIDGE_CRED_EXPIRES"))
    max_expires = parse_report_expiry(cred_env.get("BRIDGE_CRED_MAX_EXPIRES"))
    now = now_epoch()
    cred = {"observed_at": utcnow(), "expires": expires, "max_expires": max_expires,
            "min_expires_min": args.min_cred_expires_min, "min_max_remaining_min": args.min_cred_max_remaining_min}
    if expires is not None:
        cred["expires_remaining_sec"] = int(expires - now)
    if max_expires is not None:
        cred["max_remaining_sec"] = int(max_expires - now)
    if expires is None or max_expires is None:
        cred["status"] = "UNKNOWN"
        reasons.append("cred window UNKNOWN (BRIDGE_CRED_EXPIRES/BRIDGE_CRED_MAX_EXPIRES missing)")
    else:
        rem_e = expires - now
        rem_m = max_expires - now
        if rem_m < args.min_cred_max_remaining_min * 60 or rem_e < args.min_cred_expires_min * 60:
            cred["status"] = "REFUSED"
            cred["estimate"] = {
                "reason": "cred window too short for normal launch",
                "expires_remaining_min": round(rem_e / 60.0, 1),
                "max_remaining_min": round(rem_m / 60.0, 1),
                "thresholds_min": {"expires": args.min_cred_expires_min, "max_remaining": args.min_cred_max_remaining_min},
                "review_after": datetime.fromtimestamp(max(expires, max_expires), timezone.utc).isoformat(),
            }
            reasons.append(f"cred window too close: expires_remaining={rem_e/60:.1f}min max_remaining={rem_m/60:.1f}min")
            if persist and conn is not None:
                try:
                    db_idem_put(conn, IDEM_SCOPE, "cred_estimate", cred)
                except Exception:
                    pass
        else:
            cred["status"] = "PASS"
    details["cred"] = cred

    drain = db_idem_get(conn, IDEM_SCOPE, "drain") if conn is not None else None
    drain_active = False
    if drain and isinstance(drain["payload"], dict):
        until = float(drain["payload"].get("until") or 0)
        if until > now:
            drain_active = True
            reasons.append(f"drain active until {int(until)} ({drain['payload'].get('reason','')})")
    details["drain"] = {"active": drain_active, "payload": drain["payload"] if drain else None}
    return reasons, details


def run_deployment_cleanup(args, state_dir: Path, run_id: str, status: str):
    """Run deploy/deploy-cleanup.py on the post-deploy PASS path.

    Keeps live image + 2 rollbacks, newest 1 DB snapshot (+ current run), and
    removes stale -bak-* containers. Never called on FAIL/ROLLED_BACK/UNKNOWN;
    the script itself also refuses destructive work unless --status PASS.
    Failures are reported in the deploy report, never converted into a failed
    deploy after the new version is already live.
    """
    script = Path(__file__).resolve().parent / "deploy-cleanup.py"
    if not script.is_file():
        return {"error": "cleanup-script-missing", "path": str(script)}
    argv = [sys.executable, str(script), "--status", status,
            "--state-dir", str(state_dir), "--current-run-id", run_id]
    docker_bin = getattr(args, "docker", None)
    if docker_bin and docker_bin != "docker":
        argv += ["--docker-bin", str(docker_bin)]
    if status == "PASS":
        argv.append("--apply")
    try:
        proc = subprocess.run(argv, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True,
                              timeout=180, check=False)
    except (OSError, subprocess.SubprocessError) as exc:
        return {"error": "cleanup-exec-failed:%s" % exc}
    events = []
    for line in proc.stdout.splitlines():
        try:
            events.append(json.loads(line))
        except ValueError:
            pass
    summaries = [e for e in events if e.get("event") == "summary"]
    result = {"rc": proc.returncode,
              "summary": summaries[-1] if summaries else None,
              "events": len(events)}
    if proc.returncode != 0 or not summaries:
        result["stderr_tail"] = proc.stderr[-400:]
    return result


def snapshot_db(db_path: str, state_dir: Path, run_id: str):
    src = db_connect(db_path)
    try:
        outdir = state_dir / "db-backups"
        outdir.mkdir(parents=True, exist_ok=True)
        out = outdir / f"bridge-{run_id}.db"
        if out.exists():
            out.unlink()
        dst = sqlite3.connect(str(out))
        try:
            src.backup(dst)
            dst.execute("PRAGMA wal_checkpoint(TRUNCATE)")
        finally:
            dst.close()
        verify = sqlite3.connect(f"file:{out}?mode=ro", uri=True)
        try:
            ok = verify.execute("PRAGMA integrity_check").fetchone()[0]
        finally:
            verify.close()
        if str(ok).lower() != "ok":
            raise AgentError(f"DB snapshot integrity_check failed: {ok}")
        return {"path": str(out), "sha256": sha256_file(out), "size": out.stat().st_size, "restore": "manual only"}
    finally:
        src.close()


# ---------------------------- spec converge / diff ----------------------------

def desired_services(spec: dict, service_override=None, existing=None):
    if service_override:
        names = [s.strip() for s in service_override.split(",") if s.strip()]
        for n in names:
            if n not in spec["services"]:
                raise SpecError(f"unknown service in --services: {n}")
        return [n for n in spec["order"] if n in names]
    base = list(spec["default_order"])
    existing = existing or {}
    for n in spec["order"]:
        rec = spec["services"][n]
        if n in base:
            continue
        if existing.get(rec["container_name"]):
            base.append(n)
    return [n for n in spec["order"] if n in set(base)]


def effective_spec_hash(rec: dict, spec: dict, image_ref: str) -> str:
    # container hash is over the declarative runtime definition.  image ref is
    # the candidate-wide image; definition includes Compose image expression
    # which resolves to same image for every service.
    return rec["container_hash"]


def compute_diff(spec: dict, services: list, docker: Docker, state: dict, desired_image_id=None,
                 desired_image_ref=None, inspect_cache=None):
    applied = ((state.get("current") or {}).get("containers") or {})
    cache = inspect_cache if inspect_cache is not None else {}
    diff = {"unchanged": [], "create": [], "recreate": [], "details": {}}
    for name in services:
        rec = spec["services"][name]
        cname = rec["container_name"]
        if cname not in cache:
            cache[cname] = docker.inspect_container(cname)
        cur = cache[cname]
        h = rec["container_hash"]
        d = {"service": name, "container": cname, "desired_hash": h}
        if cur is None:
            d["action"] = "create"
            d["reason"] = "missing"
            diff["create"].append(name)
        else:
            actual_hash = (cur.get("labels") or {}).get("bridge.deploy.spec_hash")
            state_hash = (applied.get(name) or {}).get("hash")
            known_hash = actual_hash or state_hash
            d["actual_hash"] = known_hash
            d["actual_image_id"] = cur.get("image_id")
            d["status"] = cur.get("status")
            running = cur.get("running") and cur.get("status") in ("running", "up", "healthy", "")
            reason = None
            if desired_image_id:
                if cur.get("image_id") != desired_image_id:
                    reason = "image_changed"
            elif desired_image_ref and cur.get("image_ref") != desired_image_ref:
                reason = "image_ref_changed"
            if reason is None:
                if known_hash != h:
                    reason = "hash_unknown" if known_hash is None else "hash_changed"
                elif not running:
                    reason = "not_running"
            if reason:
                d["action"] = "recreate"
                d["reason"] = reason
                diff["recreate"].append(name)
            else:
                d["action"] = "unchanged"
                diff["unchanged"].append(name)
        diff["details"][name] = d
    return diff


def run_acp_sync(args, image_ref, previous_image_id, run_id):
    script = Path(args.repo_root) / "deploy" / "sync-acp-remote-from-image.py"
    if not script.exists():
        raise AgentError(f"acp sync script missing: {script}")
    manifest = Path(args.state_dir) / "acp-manifests" / f"acp-{run_id}.json"
    manifest.parent.mkdir(parents=True, exist_ok=True)
    cmd = [sys.executable, str(script), "--image", image_ref, "--docker", args.docker,
           "--cache-root", str(args.acp_cache_root),
           "--backup-root", str(args.acp_backup_root),
           "--manifest-out", str(manifest)]
    if previous_image_id:
        cmd += ["--previous-image-id", previous_image_id]
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=300)
    log = {"cmd": [redact(x) for x in cmd], "rc": p.returncode,
           "stdout_tail": redact((p.stdout or "")[-500:]), "stderr_tail": redact((p.stderr or "")[-500:])}
    if p.returncode != 0:
        return None, log, AgentError(f"acp sync failed rc={p.returncode}")
    try:
        data = json.loads(manifest.read_text(encoding="utf-8"))
    except Exception as exc:
        return None, log, AgentError(f"acp manifest unreadable: {exc}")
    return {"path": str(manifest), "data": data}, log, None


def run_acp_rollback(args, manifest_path):
    script = Path(args.repo_root) / "deploy" / "sync-acp-remote-from-image.py"
    cmd = [sys.executable, str(script), "--rollback", str(manifest_path), "--docker", args.docker]
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=180)
    log = {"cmd": [redact(x) for x in cmd], "rc": p.returncode,
           "stdout_tail": redact((p.stdout or "")[-500:]), "stderr_tail": redact((p.stderr or "")[-500:])}
    return p.returncode, log


def check_acp_manifest(manifest_path: str, expect="new"):
    if not manifest_path or not Path(manifest_path).exists():
        return {"status": "UNKNOWN", "reason": "acp manifest missing"}
    try:
        data = json.loads(Path(manifest_path).read_text(encoding="utf-8"))
    except Exception as exc:
        return {"status": "FAIL", "reason": f"acp manifest unreadable: {exc}"}
    binary_sha = data.get("binary_sha256")
    targets = data.get("targets") or []
    if not binary_sha or not targets:
        return {"status": "FAIL", "reason": "acp manifest incomplete"}
    failures = []
    for t in targets:
        raw_target = t.get("target") or t.get("path")
        if not raw_target:
            failures.append("target path missing in manifest record")
            continue
        path = Path(raw_target)
        if not path.exists():
            failures.append(f"target missing: {path}")
            continue
        actual = sha256_file(path)
        if expect == "old" and t.get("action") == "updated":
            expected = t.get("old_sha256")
        else:
            expected = t.get("new_sha256") or binary_sha
        if expect == "new":
            expected = binary_sha
        if not expected or actual != expected:
            failures.append(f"sha mismatch {path}: actual={actual[:12]} expected={str(expected)[:12]}")
    if failures:
        return {"status": "FAIL", "reason": "; ".join(failures), "targets": len(targets)}
    return {"status": "PASS", "binary_sha256": binary_sha, "targets": len(targets)}


def probe_tcp_port(port: int, host="127.0.0.1", timeout=2.0):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.settimeout(timeout)
    try:
        s.connect((host, port))
        return True, None
    except OSError as exc:
        return False, f"{host}:{port} unreachable: {exc}"
    finally:
        s.close()


def check_db_opens(db_path: str):
    p = Path(db_path)
    if not p.exists():
        return {"status": "FAIL", "reason": f"db missing: {db_path}"}
    try:
        conn = sqlite3.connect(f"file:{p}?mode=ro", uri=True, timeout=5)
        try:
            qc = conn.execute("PRAGMA quick_check").fetchone()[0]
            if str(qc).lower() != "ok":
                return {"status": "FAIL", "reason": f"quick_check: {qc}"}
            tables = {r[0] for r in conn.execute("SELECT name FROM sqlite_master WHERE type='table'")}
            if "schema_migrations" not in tables:
                return {"status": "FAIL", "reason": "schema_migrations table missing (migration error)"}
            rows = conn.execute("SELECT version, name, checksum FROM schema_migrations ORDER BY version").fetchall()
            if not rows:
                return {"status": "FAIL", "reason": "schema_migrations empty (migration error)"}
        finally:
            conn.close()
        return {"status": "PASS", "migrations": len(rows)}
    except sqlite3.DatabaseError as exc:
        return {"status": "FAIL", "reason": f"db open/migration error: {exc}"}


# ---------------------------- layer-1 hard-failure checks ----------------------------

def evaluate_layer1(args, spec, services_present, expected_image_by_container, image_digest_map,
                    baseline_restarts, acp_manifest_path, acp_expect, recreate_failures,
                    expected_absent_containers=None):
    """Return tri-state layer-1 evaluation: PASS / FAIL / UNKNOWN.

    FAIL is reserved for hard failures enumerated in the batch-0 brief; any
    observation that could not be made (docker probe error, missing acp
    manifest, etc.) is UNKNOWN and must never trigger rollback.
    """
    checks = []
    unknown = False
    failed = False

    def add(name, status, reason="", **extra):
        nonlocal unknown, failed
        if status == "FAIL":
            failed = True
        elif status == "UNKNOWN":
            unknown = True
        rec = {"name": name, "status": status}
        if reason:
            rec["reason"] = reason
        rec.update(extra)
        checks.append(rec)

    if recreate_failures:
        add("recreate_rc", "FAIL", "; ".join(recreate_failures))

    docker = Docker(args.docker)
    for cname in expected_absent_containers or []:
        try:
            cur = docker.inspect_container(cname)
        except UnknownObservation as exc:
            add(f"rollback_absent:{cname}", "UNKNOWN", str(exc))
            continue
        add(f"rollback_absent:{cname}", "PASS" if cur is None else "FAIL",
            "" if cur is None else "newly created container still present after rollback")

    for service in services_present:
        cname = spec["services"][service]["container_name"]
        try:
            cur = docker.inspect_container(cname)
        except UnknownObservation as exc:
            add(f"container:{cname}", "UNKNOWN", str(exc))
            continue
        if cur is None:
            add(f"container:{cname}", "FAIL", "container missing after switch")
            continue
        status = cur.get("status")
        running = bool(cur.get("running")) and status in ("running", "up", "healthy")
        if not running:
            add(f"container:{cname}", "FAIL", f"not Up after grace (status={status})")
            continue
        base_rc = int((baseline_restarts or {}).get(cname, 0))
        if cur.get("restart_count", 0) > base_rc:
            add(f"container:{cname}", "FAIL",
                f"RestartCount increasing: {cur.get('restart_count')} > {base_rc}")
            continue
        exp_id = (expected_image_by_container or {}).get(cname)
        if exp_id and cur.get("image_id") != exp_id:
            add(f"container:{cname}", "FAIL",
                f"image id mismatch: got {cur.get('image_id')} expected {exp_id}")
            continue
        add(f"container:{cname}", "PASS")

    for service, port, label in (("cred-broker", args.broker_port, "broker"),
                                 ("relay", args.relay_port, "relay"),
                                 ("dash", args.dash_port, "dash")):
        if service not in services_present:
            # Profile-gated / subset deploys do not manage this service; a
            # port probe for an unmanaged service must not hold the train in
            # UNKNOWN forever.
            checks.append({"name": f"port:{label}", "status": "SKIP",
                           "reason": f"{service} not in desired service set"})
            continue
        ok, why = probe_tcp_port(int(port))
        add(f"port:{label}", "PASS" if ok else "FAIL", "" if ok else why, port=int(port))

    db_res = check_db_opens(args.db)
    add("db_open_migration", db_res["status"], db_res.get("reason", ""),
        migrations=db_res.get("migrations"))

    if acp_manifest_path:
        acp_res = check_acp_manifest(acp_manifest_path, expect=acp_expect)
        add("acpbin_sha", acp_res["status"], acp_res.get("reason", ""),
            targets=acp_res.get("targets"))
    else:
        add("acpbin_sha", "UNKNOWN", "no acp manifest recorded for this train")

    # Per-container immutable image digests must be complete.
    digest_failures = []
    for service in services_present:
        cname = spec["services"][service]["container_name"]
        try:
            cur = docker.inspect_container(cname)
        except UnknownObservation as exc:
            add(f"digest:{cname}", "UNKNOWN", str(exc))
            continue
        if cur is None:
            digest_failures.append(f"{cname}: container missing")
            continue
        img_id = cur.get("image_id") or ""
        digest = (image_digest_map or {}).get(img_id) or (image_digest_map or {}).get(cname)
        if not img_id or not digest:
            digest_failures.append(f"{cname}: image_id={img_id or 'missing'} digest={digest or 'missing'}")
    if digest_failures:
        add("per_container_digests", "FAIL", "; ".join(digest_failures))
    else:
        add("per_container_digests", "PASS")

    status = "FAIL" if failed else ("UNKNOWN" if unknown else "PASS")
    return {"status": status, "checks": checks}


def collect_service_image_inputs(args, spec, services, spec_ctx):
    """Inspect current containers + images, returning image digests keyed by id/name."""
    docker = Docker(args.docker)
    digest_map = {}
    image_by_container = {}
    for name in services:
        cname = spec["services"][name]["container_name"]
        cur = docker.inspect_container(cname)
        if not cur:
            continue
        iid = cur.get("image_id") or ""
        image_by_container[cname] = iid
        if iid:
            info = docker.inspect_image(iid)
            if info and info.get("digest"):
                digest_map[iid] = info["digest"]
                digest_map[cname] = info["digest"]
    if spec_ctx.get("desired_image_id"):
        info = docker.inspect_image(spec_ctx["desired_image_id"]) or docker.inspect_image(spec_ctx["image_ref"])
        if info and info.get("digest"):
            digest_map[spec_ctx["desired_image_id"]] = info["digest"]
            for name in services:
                cname = spec["services"][name]["container_name"]
                digest_map[cname] = info["digest"]
    return image_by_container, digest_map


def db_insert_receipt(conn, run_id, sha, status, summary):
    meta = json.dumps(summary, ensure_ascii=False, separators=(",", ":"))
    if len(meta.encode("utf-8")) > MAX_RECEIPT_META:
        meta = json.dumps({"summary_truncated": True, "status": status, "sha": sha,
                           "run_id": run_id}, separators=(",", ":"))
    accepted = 1 if status in ("PASS", "DEPLOYED") else 0
    try:
        conn.execute(
            """INSERT OR IGNORE INTO receipts
               (receipt_id, dispatch_id, trace, session_id, transcript_path, transcript_sha256,
                accepted, received_at, archived_at, metadata_json)
               VALUES (?,?,?,?,?,?,?,?,?,?)""",
            (run_id, run_id, sha, "deploy-agent", "", "", accepted,
             int(now_epoch()), 0, meta))
    except Exception:
        # receipts table requires NOT NULL optional fields on older schemas;
        # a receipt failure must be visible in the report, not silently pass.
        raise


def set_request_state(conn, sha, new_state, extra=None):
    row = db_idem_get(conn, READY_SCOPE, sha)
    if not row or not isinstance(row["payload"], dict):
        return None
    payload = dict(row["payload"])
    payload["state"] = new_state
    payload["updated_at"] = utcnow()
    if extra:
        payload.update(extra)
    db_idem_put(conn, READY_SCOPE, sha, payload)
    return payload


def mark_requests_for_run(conn, sha, new_state, extra=None):
    if sha:
        set_request_state(conn, sha, new_state, extra)


def layer1_failure_reasons(layer1):
    return [c for c in layer1.get("checks", []) if c.get("status") == "FAIL"]


def perform_rollback(args, conn, state, lock, active_run, spec, run_ctx, layer1, reason):
    """Restore previous LIVE once.  Never called for UNKNOWN or acceptance failures."""
    if active_run.get("rollback_attempted"):
        detail = run_ctx.get("rollback") or {}
        detail["skipped"] = "max 1 rollback per train already used"
        run_ctx["rollback"] = detail
        return {"status": "FAIL", "rollback": "skipped_max1",
                "post_rollback_layer1": None, "details": detail}
    active_run["rollback_attempted"] = True
    state["phase"] = "rolling_back"
    state["active_run"] = active_run
    save_state(conn, state)
    lock.heartbeat(state)
    docker = run_ctx["docker"]
    report = {"attempted": True, "reason": reason, "layer1_before": layer1,
              "actions": [], "acp_rollback": None, "post_rollback_layer1": None}
    manifest_path = active_run.get("acp_manifest_path")

    # 1) restore acp-remote binary via existing sync script --rollback
    if manifest_path and Path(manifest_path).exists():
        try:
            mdata = json.loads(Path(manifest_path).read_text(encoding="utf-8"))
            if any(t.get("action") == "updated" for t in (mdata.get("targets") or [])):
                rc, log = run_acp_rollback(args, manifest_path)
                report["acp_rollback"] = {"rc": rc, "log": log}
            else:
                report["acp_rollback"] = {"rc": 0, "skipped": "no updated targets"}
        except Exception as exc:
            report["acp_rollback"] = {"rc": 1, "error": str(exc)}
    else:
        report["acp_rollback"] = {"rc": 0, "skipped": "no manifest"}

    # 2) restore containers in reverse order using quarantined bak/name
    for sw in reversed(active_run.get("switches") or []):
        cname = sw["container"]
        act = sw.get("action")
        rec = {"service": sw.get("service"), "container": cname, "action": act, "steps": []}
        try:
            if act == "create":
                cur = docker.inspect_container(cname)
                if cur is not None:
                    p = docker.run(["rm", "-f", cname], timeout=120)
                    rec["steps"].append({"cmd": "rm -f", "rc": p.returncode})
                # newly created container did not exist in previous LIVE
            elif act == "recreate":
                bak = sw.get("bak")
                bak_cur = docker.inspect_container(bak) if bak else None
                cur = docker.inspect_container(cname)
                if bak and bak_cur is not None:
                    if cur is not None:
                        p = docker.run(["rm", "-f", cname], timeout=120)
                        rec["steps"].append({"cmd": "rm -f new", "rc": p.returncode})
                    p = docker.run(["rename", bak, cname], timeout=60)
                    rec["steps"].append({"cmd": "rename bak", "rc": p.returncode})
                    pstart = docker.run(["start", cname], timeout=120)
                    rec["steps"].append({"cmd": "start restored", "rc": pstart.returncode})
                else:
                    # Stop/rename failed before a backup existed: preserve the
                    # old live container (never delete it) and only restart if
                    # the failed switch left it stopped.
                    if cur is not None and not cur.get("running"):
                        pstart = docker.run(["start", cname], timeout=120)
                        rec["steps"].append({"cmd": "start existing", "rc": pstart.returncode})
                    elif cur is not None:
                        rec["steps"].append({"cmd": "kept existing running", "rc": 0})
                    else:
                        rec["steps"].append({"cmd": "no bak found", "rc": 1})
        except Exception as exc:
            rec["error"] = str(exc)
        report["actions"].append(rec)
        lock.heartbeat(state)

    # 3) re-run layer 1 against the restored previous LIVE
    prev_present = active_run.get("previous_present") or []
    prev_info = active_run.get("previous_containers") or {}
    prev_image_by_c = {spec["services"][n]["container_name"]:
                       (prev_info.get(n) or {}).get("image_id")
                       for n in prev_present if (prev_info.get(n) or {}).get("image_id")}
    prev_restarts = {spec["services"][n]["container_name"]:
                     int((prev_info.get(n) or {}).get("restart_count") or 0)
                     for n in prev_present}
    digest_map = {}
    for n in prev_present:
        cname = spec["services"][n]["container_name"]
        iid = prev_image_by_c.get(cname)
        if iid:
            info = docker.inspect_image(iid)
            if info and info.get("digest"):
                digest_map[iid] = info["digest"]
                digest_map[cname] = info["digest"]
    created_containers = [sw["container"] for sw in (active_run.get("switches") or [])
                          if sw.get("action") == "create"]
    post = evaluate_layer1(
        args, spec, prev_present, prev_image_by_c, digest_map, prev_restarts,
        manifest_path, "old", [], expected_absent_containers=created_containers)
    report["post_rollback_layer1"] = post

    # 4) persist ROLLED_BACK state and bar the SHA from redeploy
    sha = active_run["sha"]
    state.setdefault("rolled_back_shas", {})[sha] = {
        "run_id": active_run["run_id"],
        "at": utcnow(),
        "reason": reason,
        "post_rollback_status": post["status"],
        "failed_checks": layer1_failure_reasons(layer1),
    }
    prev_current = active_run.get("previous_current_snapshot")
    if state.get("current") is None and prev_current:
        state["current"] = prev_current
    state["phase"] = "ROLLED_BACK"
    state["last_rolled_back"] = {"sha": sha, "run_id": active_run["run_id"],
                                 "at": utcnow(), "reason": reason}
    state["active_run"] = None
    state["last_run"] = {
        "run_id": active_run["run_id"], "sha": sha, "status": "ROLLED_BACK",
        "rollback_attempts": 1, "post_rollback_layer1": post["status"],
        "finished_at": utcnow(),
    }
    save_state(conn, state)
    mark_requests_for_run(conn, sha, "ROLLED_BACK", {"run_id": active_run["run_id"]})
    db_insert_receipt(conn, active_run["run_id"], sha, "ROLLED_BACK", {
        "status": "ROLLED_BACK", "sha": sha, "reason": reason,
        "failed_checks": [c.get("name") for c in layer1_failure_reasons(layer1)],
        "rollback_attempts": 1, "post_rollback_layer1": post["status"],
    })
    write_meta(conn, state, {"last_status": "ROLLED_BACK", "last_sha": sha})
    run_ctx["rollback"] = report
    return {"status": "ROLLED_BACK", "rollback": report,
            "post_rollback_layer1": post}


def image_ref_for_sha(sha: str, repo: str = "ghcr.io/stickland1101/bridge-control"):
    return f"{repo}:sha-{sha[:7]}"


def dry_run_plan(args, spec):
    db_path = args.db
    state = {"current": None, "rolled_back_shas": {}}
    conn = None
    try:
        conn = db_connect(db_path)
        require_tables(conn)
        state = load_state(conn)
    finally:
        if conn:
            conn.close()
    image_ref = image_ref_for_sha(args.sha)
    docker = Docker(args.docker)
    all_inspect = {}
    for name, rec in spec["services"].items():
        all_inspect[rec["container_name"]] = docker.inspect_container(rec["container_name"])
    existing = {name: bool(all_inspect[rec["container_name"]])
                for name, rec in spec["services"].items()}
    desired = desired_services(spec, args.services, existing)
    diff = compute_diff(spec, desired, docker, state, None, image_ref, inspect_cache=all_inspect)
    reasons, gates = check_gates(args, Path(args.state_dir), load_control_env(args), None, state, persist=False)
    return {
        "status": "DRY_RUN", "sha": args.sha, "image_ref": image_ref,
        "agent_version": AGENT_VERSION, "spec": {"path": spec["_path"], "hash": spec["_hash"],
                                                  "services": len(spec["services"])},
        "desired_services": desired, "diff": diff,
        "gates": gates, "gate_refusals": reasons,
        "unknown": spec.get("unknown", []),
        "would_rollback_on": "only layer-1 hard failures (FAIL); UNKNOWN never rolls back",
        "pipeline_enabled": pipeline_enabled(),
        "dry_run_no_writes": True,
    }


def load_control_env(args):
    env = {}
    p = Path(args.control_env) if getattr(args, "control_env", None) else None
    if p and p.exists():
        env.update(load_env_file(p))
    return env


def execute_deploy(args, spec, request_sha=None, request_min_agent_version=None):
    sha = args.sha
    run_id = f"dep-{sha[:12]}-{int(now_epoch())}-{uuid.uuid4().hex[:6]}"
    state_dir = Path(args.state_dir)
    state_dir.mkdir(parents=True, exist_ok=True)
    if (state_dir / "run").exists():
        try:
            os.chmod(state_dir / "run", 0o700)
        except OSError:
            pass
    image_ref = image_ref_for_sha(sha)
    control_env = load_control_env(args)
    conn = db_connect(args.db)
    require_tables(conn)
    state = load_state(conn)
    lock = AgentLock(conn, ttl=args.lock_ttl)
    report = {"run_id": run_id, "sha": sha, "image_ref": image_ref,
              "agent_version": AGENT_VERSION, "spec": {"path": spec["_path"], "hash": spec["_hash"]},
              "unknown": spec.get("unknown", [])}
    try:
        lock.acquire(state)
        write_meta(conn, state, {"last_run_id": run_id, "last_sha": sha})
    except LockBusy as exc:
        conn.close()
        return {"status": "LOCKED", "error": str(exc), "run_id": run_id}, 1
    except Exception:
        conn.close()
        raise

    docker = Docker(args.docker)
    run_ctx = {"docker": docker, "rollback": None}
    try:
        # version/manifest refusal (no escape hatch)
        if request_min_agent_version and semver_tuple(AGENT_VERSION) < semver_tuple(request_min_agent_version):
            msg = f"agent {AGENT_VERSION} below request minimum {request_min_agent_version}; refusing and alerting"
            state["last_refusal"] = {"at": utcnow(), "code": "MIN_AGENT_VERSION", "message": msg}
            save_state(conn, state)
            write_meta(conn, state, {"alert": msg})
            if request_sha:
                set_request_state(conn, request_sha, "REFUSED", {
                    "refused_at": utcnow(), "code": "MIN_AGENT_VERSION", "message": msg})
            return {"status": "REFUSED", "error": msg, "run_id": run_id,
                    "agent_version": AGENT_VERSION}, 1
        if sha in (state.get("rolled_back_shas") or {}):
            msg = f"SHA {sha} was ROLLED_BACK and is barred from redeploy"
            state["last_refusal"] = {"at": utcnow(), "code": "ROLLED_BACK_SHA", "message": msg}
            save_state(conn, state)
            write_meta(conn, state, {"alert": msg})
            if request_sha:
                set_request_state(conn, request_sha, "REFUSED", {
                    "refused_at": utcnow(), "code": "ROLLED_BACK_SHA", "message": msg})
            return {"status": "REFUSED", "error": msg, "run_id": run_id}, 1

        # Only after the no-escape preconditions above may a DEPLOY_READY
        # request become CLAIMED. A refused request must not look in-flight.
        if request_sha:
            held = db_idem_get(conn, READY_SCOPE, request_sha)
            if held and isinstance(held["payload"], dict):
                set_request_state(conn, request_sha, "CLAIMED", {"claimed_at": utcnow(), "run_id": run_id})
            else:
                db_idem_put(conn, READY_SCOPE, request_sha, {
                    "sha": request_sha, "state": "CLAIMED", "requested_at": utcnow(),
                    "requested_by": "manual-trigger", "run_id": run_id})

        # pre-deploy gates
        escape = bool(args.escape_hatch or env_truthy("BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH"))
        reasons, gates = check_gates(args, state_dir, control_env, conn, state, persist=True)
        report["gates"] = gates
        if reasons and not escape:
            state["last_gate_refusal"] = {"at": utcnow(), "reasons": reasons, "details": gates}
            save_state(conn, state)
            write_meta(conn, state, {"alert": "gate refusal: " + "; ".join(reasons)})
            mark_requests_for_run(conn, sha, "GATE_REFUSED", {"reasons": reasons})
            return {"status": "REFUSED", "error": "; ".join(reasons), "run_id": run_id,
                    "gates": gates, "agent_version": AGENT_VERSION}, 1
        if reasons and escape:
            report["escape_hatch"] = {"used": True, "bypassed": reasons,
                                      "recorded_at": utcnow()}
            write_meta(conn, state, {"escape_hatch_used": reasons})
        lock.heartbeat(state)

        # DB snapshot before any deploy work; restore is always manual.
        try:
            db_backup = snapshot_db(args.db, state_dir, run_id)
        except Exception as exc:
            state["last_prepare_failure"] = {"at": utcnow(), "stage": "db_snapshot",
                                             "error": str(exc)}
            save_state(conn, state)
            return {"status": "FAILED", "stage": "db_snapshot", "error": str(exc),
                    "run_id": run_id}, 1
        report["db_backup"] = db_backup

        # Inspect current live containers (no changes yet).
        all_inspect = {}
        for name, rec in spec["services"].items():
            try:
                all_inspect[rec["container_name"]] = docker.inspect_container(rec["container_name"])
            except UnknownObservation as exc:
                state["last_prepare_failure"] = {"at": utcnow(), "stage": "inspect",
                                                 "error": str(exc)}
                save_state(conn, state)
                return {"status": "UNKNOWN", "stage": "pre_switch_inspect",
                        "error": str(exc), "run_id": run_id}, 2
        existing_by_service = {name: all_inspect[rec["container_name"]]
                               for name, rec in spec["services"].items()}
        desired = desired_services(spec, args.services,
                                   {k: bool(v) for k, v in existing_by_service.items()})
        report["desired_services"] = desired
        pre_diff = compute_diff(spec, desired, docker, state, None, image_ref, inspect_cache=all_inspect)
        report["planned_diff"] = pre_diff

        prev_present = [n for n in desired if existing_by_service.get(n) is not None]
        prev_containers = {}
        prev_img_ids = set()
        for n in desired:
            cur = existing_by_service.get(n)
            if cur is None:
                prev_containers[n] = {"exists": False}
                continue
            prev_img_ids.add(cur.get("image_id") or "")
            prev_containers[n] = {
                "exists": True, "id": cur.get("id"), "image_id": cur.get("image_id"),
                "image_ref": cur.get("image_ref"), "status": cur.get("status"),
                "running": cur.get("running"), "restart_count": cur.get("restart_count", 0),
                "hash": (cur.get("labels") or {}).get("bridge.deploy.spec_hash"),
            }
        prev_present = [n for n in desired if prev_containers.get(n, {}).get("exists")]
        prev_current_snapshot = None
        if state.get("current") is None and prev_present:
            prev_current_snapshot = {
                "sha": None, "image_ref": None, "image_id": None, "digest": None,
                "spec_path": None, "spec_status": "UNKNOWN",
                "containers": {
                    n: {"container": spec["services"][n]["container_name"],
                        "hash": prev_containers[n].get("hash"),
                        "image_id": prev_containers[n].get("image_id"), "digest": None}
                    for n in prev_present
                },
                "applied_at": None, "note": "adopted previous LIVE restored via quarantine bak; declarative spec unknown",
            }

        # Persist active run before pulling/switching so restart can reconcile/resume.
        spec_dir = state_dir / "specs"
        spec_dir.mkdir(parents=True, exist_ok=True)
        spec_snapshot = spec_dir / f"spec-{run_id}.json"
        shutil.copyfile(spec["_path"], spec_snapshot)
        rollback_spec_path = ((state.get("current") or {}).get("path") or
                              (state.get("current") or {}).get("spec_path"))
        active_run = {
            "run_id": run_id, "sha": sha, "image_ref": image_ref,
            "spec_snapshot": str(spec_snapshot), "spec_hash": spec["_hash"],
            "rollback_spec_path": rollback_spec_path,
            "desired": desired, "previous_present": prev_present,
            "previous_containers": prev_containers,
            "previous_current_snapshot": prev_current_snapshot,
            "previous_image_ids": sorted(x for x in prev_img_ids if x),
            "switches": [], "created": [], "acp_manifest_path": None,
            "acp_binary_sha": None, "db_backup": db_backup,
            "rollback_attempted": False, "phase": "deploying",
            "started_at": utcnow(), "agent_version": AGENT_VERSION,
            "escape_hatch": report.get("escape_hatch"),
        }
        state["phase"] = "deploying"
        state["active_run"] = active_run
        save_state(conn, state)
        lock.heartbeat(state)

        # Pull immutable image with retry (nothing live changed).
        pull_ok = False
        pull_attempts = []
        for attempt in range(1, int(args.pull_retries) + 1):
            try:
                p = docker.run(["pull", image_ref], timeout=1800)
                rc = p.returncode
            except UnknownObservation as exc:
                rc = 127
                p = None
            pull_attempts.append({"attempt": attempt, "rc": rc})
            if rc == 0:
                pull_ok = True
                break
            if attempt < int(args.pull_retries):
                time.sleep(float(args.pull_interval))
            lock.heartbeat(state)
        report["pull"] = {"ref": image_ref, "attempts": len(pull_attempts), "ok": pull_ok}
        if not pull_ok:
            active_run["phase"] = "prepare_failed"
            state["active_run"] = None
            state["phase"] = "idle"
            state["last_run"] = {"run_id": run_id, "sha": sha, "status": "FAILED",
                                 "stage": "pull", "finished_at": utcnow()}
            save_state(conn, state)
            mark_requests_for_run(conn, sha, "FAILED", {"stage": "pull"})
            db_insert_receipt(conn, run_id, sha, "FAILED", {"status": "FAILED", "stage": "pull"})
            return {"status": "FAILED", "stage": "pull", "run_id": run_id,
                    "pull": report["pull"]}, 1

        image_info = docker.inspect_image(image_ref) or {}
        image_id = image_info.get("id") or ""
        image_digest = image_info.get("digest") or ""
        report["image"] = {"id": image_id, "digest": image_digest or None,
                           "digest_incomplete": not bool(image_digest)}
        active_run["image_id"] = image_id
        active_run["image_digest"] = image_digest
        save_state(conn, state)

        # acp-remote sync (existing script handles extract/backup/atomic swap).
        acp_manifest = None
        prev_img_for_acp = next((x for x in sorted(prev_img_ids) if x), None)
        prev_manifest = ((state.get("current") or {}).get("acpbin") or {}).get("manifest_path")
        acp_info, acp_log, acp_err = run_acp_sync(args, image_ref, prev_img_for_acp, run_id)
        report["acp_sync"] = acp_log
        if acp_err:
            # Sync failure occurs before container switch; script restores any
            # partially replaced targets itself.  No container rollback needed.
            state["active_run"] = None
            state["phase"] = "idle"
            state["last_prepare_failure"] = {"at": utcnow(), "stage": "acp_sync",
                                             "error": str(acp_err)}
            state["last_run"] = {"run_id": run_id, "sha": sha, "status": "FAILED",
                                 "stage": "acp_sync", "finished_at": utcnow()}
            save_state(conn, state)
            mark_requests_for_run(conn, sha, "FAILED", {"stage": "acp_sync"})
            db_insert_receipt(conn, run_id, sha, "FAILED", {"status": "FAILED", "stage": "acp_sync"})
            return {"status": "FAILED", "stage": "acp_sync", "error": str(acp_err),
                    "run_id": run_id, "acp_sync": acp_log}, 1
        acp_manifest = acp_info["path"] if acp_info else None
        acp_binary_sha = (acp_info or {}).get("data", {}).get("binary_sha256") if acp_info else None
        active_run["acp_manifest_path"] = acp_manifest
        active_run["acp_binary_sha"] = acp_binary_sha
        report["acp_manifest"] = {"path": acp_manifest, "binary_sha256": acp_binary_sha}
        save_state(conn, state)

        # Pin previous LIVE image out of retention before switching.
        pinned = []
        for pid in sorted(x for x in prev_img_ids if x):
            ptag = docker.run(["tag", pid, "bridge-control:known-good"], timeout=60)
            pinned.append({"image_id": pid, "tag": "bridge-control:known-good", "rc": ptag.returncode})
            if ptag.returncode != 0:
                state["active_run"] = None
                state["phase"] = "idle"
                state["last_prepare_failure"] = {"at": utcnow(), "stage": "pin_known_good",
                                                 "error": f"docker tag failed rc={ptag.returncode}"}
                save_state(conn, state)
                return {"status": "FAILED", "stage": "pin_known_good",
                        "pinned": pinned, "run_id": run_id}, 1
        report["known_good_pin"] = pinned

        # Converge services in declared order (create missing, recreate changed).
        recreate_failures = []
        current_inspect = dict(all_inspect)
        secrets_written = []
        stopped_before_fail = False
        for name in desired:
            rec = spec["services"][name]
            cname = rec["container_name"]
            one_diff = compute_diff(spec, [name], docker, state, image_id, image_ref,
                                    inspect_cache={cname: current_inspect.get(cname)})
            action = one_diff["details"][name]["action"]
            if action == "unchanged":
                report.setdefault("applied", []).append({"service": name, "action": "unchanged"})
                lock.heartbeat(state)
                continue
            switch = {"service": name, "container": cname, "action": action,
                      "bak": None, "hash": rec["container_hash"], "rc": None,
                      "new_image_id": image_id, "started_at": utcnow()}
            if action == "recreate":
                bak = f"{cname}-bak-{run_id[:12]}"
                switch["bak"] = bak
                active_run["switches"].append(switch)
                save_state(conn, state)
                lock.heartbeat(state)
                secs = duration_seconds(rec["definition"].get("stop_grace_period"), 10) or 10
                pstop = docker.run(["stop", "-t", str(max(1, int(round(secs)))), cname], timeout=120)
                switch["stop_rc"] = pstop.returncode
                if pstop.returncode != 0:
                    switch["error"] = f"stop rc={pstop.returncode}"
                    recreate_failures.append(f"{name} stop rc={pstop.returncode}")
                    save_state(conn, state)
                    stopped_before_fail = True
                    break
                pren = docker.run(["rename", cname, bak], timeout=60)
                switch["rename_rc"] = pren.returncode
                if pren.returncode != 0:
                    switch["error"] = f"rename rc={pren.returncode}"
                    recreate_failures.append(f"{name} rename rc={pren.returncode}")
                    save_state(conn, state)
                    stopped_before_fail = True
                    break
            else:
                active_run["switches"].append(switch)
                active_run["created"].append(cname)
                save_state(conn, state)
                lock.heartbeat(state)
            try:
                definition, public_env, runtime_env, env_files = service_runtime(
                    rec, spec, control_env, image_ref, state_dir, name, sha, secrets_written)
                run_args = docker_run_args(cname, definition, public_env, env_files,
                                           runtime_env, image_ref, name, rec["container_hash"], sha)
                p = docker.run(run_args, timeout=600)
                switch["rc"] = p.returncode
                switch["error"] = None if p.returncode == 0 else redact((p.stderr or p.stdout or "")[-300:])
                if p.returncode == 0:
                    switch["new_container_id"] = (p.stdout or "").strip()[:80]
            except Exception as exc:
                switch["rc"] = 1
                switch["error"] = f"run exception: {exc}"
                p = None
            finally:
                if runtime_env and Path(runtime_env).exists():
                    try:
                        Path(runtime_env).unlink()
                    except OSError:
                        pass
            if switch.get("rc") != 0:
                recreate_failures.append(f"{name} rc={switch.get('rc')}")
            active_run["switches"][-1].update(switch)
            save_state(conn, state)
            lock.heartbeat(state)
            diff_done = one_diff["details"][name]
            report.setdefault("applied", []).append({
                "service": name, "action": action, "rc": switch.get("rc"),
                "bak": switch.get("bak")})
            if switch.get("rc") != 0:
                break
            current_inspect[cname] = None

        # Wait grace then evaluate layer-1.
        if float(args.grace_seconds) > 0:
            time.sleep(float(args.grace_seconds))
        expected_by_container = {spec["services"][n]["container_name"]: image_id for n in desired}
        digest_map = {}
        if image_digest:
            digest_map[image_id] = image_digest
            for n in desired:
                digest_map[spec["services"][n]["container_name"]] = image_digest
        baseline_restarts = {}
        for n in desired:
            cname = spec["services"][n]["container_name"]
            pc = prev_containers.get(n) or {}
            baseline_restarts[cname] = int(pc.get("restart_count") or 0)
        layer1 = evaluate_layer1(
            args, spec, desired, expected_by_container, digest_map, baseline_restarts,
            active_run.get("acp_manifest_path"), "new", recreate_failures)
        report["layer1"] = layer1
        report["diff"] = {
            "unchanged": pre_diff["unchanged"], "create": pre_diff["create"],
            "recreate": pre_diff["recreate"],
            "final_details": pre_diff["details"],
        }

        if layer1["status"] == "PASS":
            # Cleanup quarantine backups only after full layer-1 PASS.
            cleanup = []
            for sw in active_run.get("switches") or []:
                if sw.get("bak"):
                    prm = docker.run(["rm", "-f", sw["bak"]], timeout=120)
                    cleanup.append({"bak": sw["bak"], "rc": prm.returncode})
            report["quarantine_cleanup"] = cleanup
            prev_live_ids = sorted(x for x in prev_img_ids if x)
            known_good = state.get("known_good")
            if prev_present:
                old_current = state.get("current") or {}
                known_good = {
                    "sha": old_current.get("sha"),
                    "image_ref": old_current.get("image_ref") or
                                 prev_containers[prev_present[0]].get("image_ref"),
                    "image_ids": prev_live_ids,
                    "pinned_tag": "bridge-control:known-good",
                    "containers": {
                        n: {"container": spec["services"][n]["container_name"],
                            "hash": prev_containers[n].get("hash"),
                            "image_id": prev_containers[n].get("image_id")}
                        for n in prev_present
                    },
                    "spec_path": old_current.get("spec_path"),
                    "spec_status": "known" if old_current.get("spec_path") else "UNKNOWN",
                    "recorded_at": utcnow(),
                }
            acp_backups = []
            if acp_info:
                for t in acp_info["data"].get("targets") or []:
                    bpath = t.get("backup_path") or t.get("backup")
                    if bpath:
                        acp_backups.append(bpath)
            state["known_good"] = known_good
            state["current"] = {
                "sha": sha, "image_ref": image_ref, "image_id": image_id,
                "digest": image_digest or None,
                "spec_path": str(spec_snapshot), "spec_hash": spec["_hash"],
                "containers": {
                    n: {"container": spec["services"][n]["container_name"],
                        "hash": spec["services"][n]["container_hash"],
                        "image_id": image_id, "digest": image_digest or None}
                    for n in desired
                },
                "acpbin": {"manifest_path": acp_manifest, "binary_sha256": acp_binary_sha,
                           "backup_paths": acp_backups},
                "db_backup": db_backup,
                "applied_at": utcnow(),
                "agent_version": AGENT_VERSION, "epoch": state.get("epoch"),
            }
            state["phase"] = "deployed"
            state["active_run"] = None
            state["last_run"] = {
                "run_id": run_id, "sha": sha, "status": "PASS",
                "diff": {"unchanged": len(pre_diff["unchanged"]),
                         "create": len(pre_diff["create"]), "recreate": len(pre_diff["recreate"])},
                "finished_at": utcnow(),
            }
            save_state(conn, state)
            mark_requests_for_run(conn, sha, "DONE", {"run_id": run_id})
            db_insert_receipt(conn, run_id, sha, "PASS", {
                "status": "PASS", "sha": sha,
                "diff": {"unchanged": len(pre_diff["unchanged"]),
                         "create": len(pre_diff["create"]),
                         "recreate": len(pre_diff["recreate"])},
                "layer1": "PASS", "image_id": image_id, "digest": image_digest[:19] if image_digest else None,
            })
            write_meta(conn, state, {"last_status": "PASS", "last_sha": sha})
            report["status"] = "PASS"
            report["state"] = {"phase": "deployed", "epoch": state.get("epoch"),
                               "known_good": known_good}
            report["deploy_cleanup"] = run_deployment_cleanup(
                args, state_dir, run_id, "PASS")
            report["commands"] = docker.log
            return report, 0

        if layer1["status"] == "UNKNOWN":
            # UNKNOWN is never rolled back and never promoted to PASS.
            active_run["phase"] = "unknown_hold"
            state["phase"] = "UNKNOWN_HOLD"
            state["active_run"] = active_run
            state["last_run"] = {"run_id": run_id, "sha": sha, "status": "UNKNOWN",
                                 "finished_at": utcnow()}
            save_state(conn, state)
            mark_requests_for_run(conn, sha, "UNKNOWN", {"run_id": run_id})
            db_insert_receipt(conn, run_id, sha, "UNKNOWN", {
                "status": "UNKNOWN", "sha": sha,
                "unknown_checks": [c.get("name") for c in layer1["checks"]
                                   if c.get("status") == "UNKNOWN"],
            })
            write_meta(conn, state, {"last_status": "UNKNOWN", "last_sha": sha})
            report["status"] = "UNKNOWN"
            report["state"] = {"phase": "UNKNOWN_HOLD", "epoch": state.get("epoch")}
            report["rolled_back"] = False
            report["commands"] = docker.log
            return report, 2

        # FAIL -> exactly one rollback per train, unless already attempted.
        fail_reason = "; ".join(f"{c['name']}: {c.get('reason','')}"
                                for c in layer1_failure_reasons(layer1)) or "layer1 FAIL"
        rb = perform_rollback(args, conn, state, lock, active_run, spec, run_ctx, layer1, fail_reason)
        report["status"] = "ROLLED_BACK" if rb.get("rollback", {}).get("attempted") else "FAILED"
        report["rollback"] = rb
        report["commands"] = docker.log
        report["state"] = {"phase": state.get("phase"), "epoch": state.get("epoch")}
        return report, 1
    finally:
        try:
            lock.release()
        except Exception:
            pass
        conn.close()


# ---------------------------- request / drain / status / serve ----------------------------

def cmd_version(args):
    print(json.dumps({"agent_version": AGENT_VERSION}, indent=2))
    return 0


def cmd_status(args):
    conn = db_connect(args.db)
    try:
        require_tables(conn)
        state = load_state(conn)
        meta = db_idem_get(conn, IDEM_SCOPE, "meta")
        drain = db_idem_get(conn, IDEM_SCOPE, "drain")
        lock_row = conn.execute(
            "SELECT lock_name, owner_instance_id, acquired_at, heartbeat_at, expires_at FROM advisory_locks WHERE lock_name=?",
            (LOCK_NAME,)).fetchone()
        requests = []
        for r in conn.execute(
            "SELECT key, response_json, expires_at FROM idempotency_keys WHERE scope=?", (READY_SCOPE,)):
            try:
                payload = json.loads(r["response_json"] or "{}")
            except Exception:
                payload = {}
            requests.append(payload)
        out = {
            "agent_version": AGENT_VERSION,
            "db": args.db,
            "schema": state.get("schema"),
            "phase": state.get("phase"),
            "epoch": state.get("epoch"),
            "current": state.get("current"),
            "known_good": state.get("known_good"),
            "rolled_back_shas": state.get("rolled_back_shas"),
            "last_run": state.get("last_run"),
            "last_reconcile": state.get("last_reconcile"),
            "active_run": {
                "run_id": (state.get("active_run") or {}).get("run_id"),
                "sha": (state.get("active_run") or {}).get("sha"),
                "phase": (state.get("active_run") or {}).get("phase"),
                "rollback_attempted": (state.get("active_run") or {}).get("rollback_attempted"),
            } if state.get("active_run") else None,
            "meta": meta["payload"] if meta else None,
            "drain": drain["payload"] if drain else None,
            "lock": dict(lock_row) if lock_row else None,
            "requests": requests,
        }
        print(json.dumps(redact_obj(out), indent=2, sort_keys=True))
        return 0
    finally:
        conn.close()


def cmd_request(args):
    if not args.sha:
        raise AgentError("--sha is required")
    if not re.match(r"^[0-9a-fA-F]{7,40}$", args.sha):
        raise AgentError("--sha must be 7-40 hex chars")
    sha = args.sha.lower()
    conn = db_connect(args.db)
    try:
        require_tables(conn)
        state = load_state(conn)
        if sha in (state.get("rolled_back_shas") or {}):
            print(json.dumps({"status": "REFUSED",
                              "error": f"SHA {sha} was ROLLED_BACK and is barred from redeploy"}))
            return 1
        existing = db_idem_get(conn, READY_SCOPE, sha)
        if existing and isinstance(existing["payload"], dict) and existing["payload"].get("state") in ("DEPLOY_READY", "CLAIMED"):
            out = {"status": "EXISTS", "request": existing["payload"]}
        else:
            payload = {"sha": sha, "state": "DEPLOY_READY", "requested_at": utcnow(),
                       "requested_by": args.requested_by, "min_agent_version": args.min_agent_version,
                       "trace_id": os.environ.get("BRIDGE_TRACE_ID", "")}
            db_idem_put(conn, READY_SCOPE, sha, payload)
            out = {"status": "REQUESTED", "request": payload}
        print(json.dumps(redact_obj(out), indent=2))
        return 0
    finally:
        conn.close()


def cmd_drain(args):
    conn = db_connect(args.db)
    try:
        require_tables(conn)
        until = now_epoch() + float(args.ttl)
        payload = {"state": "DRAIN", "set_at": utcnow(), "until": until, "ttl_sec": int(args.ttl),
                   "reason": args.reason or "manual drain", "set_by": args.requested_by}
        db_idem_put(conn, IDEM_SCOPE, "drain", payload)
        print(json.dumps({"status": "DRAINED", "until": until, "until_iso": datetime.fromtimestamp(until, timezone.utc).isoformat(),
                          "ttl_sec": int(args.ttl)}, indent=2))
        return 0
    finally:
        conn.close()


def cmd_undrain(args):
    conn = db_connect(args.db)
    try:
        require_tables(conn)
        payload = {"state": "ACTIVE", "cleared_at": utcnow(), "until": 0, "reason": "cleared"}
        db_idem_put(conn, IDEM_SCOPE, "drain", payload)
        print(json.dumps({"status": "UNDRAINED"}, indent=2))
        return 0
    finally:
        conn.close()


def cmd_trigger(args, spec):
    if not args.sha:
        raise AgentError("--sha is required")
    if not re.match(r"^[0-9a-fA-F]{7,40}$", args.sha):
        raise AgentError("--sha must be 7-40 hex chars")
    args.sha = args.sha.lower()
    if args.dry_run:
        out = dry_run_plan(args, spec)
        print(json.dumps(redact_obj(out), indent=2, sort_keys=True))
        return 0
    conn = db_connect(args.db)
    try:
        require_tables(conn)
        req = db_idem_get(conn, READY_SCOPE, args.sha)
        req_payload = req["payload"] if req and isinstance(req["payload"], dict) else None
    finally:
        conn.close()
    req_min = req_payload.get("min_agent_version") if req_payload else None
    report, rc = execute_deploy(args, spec, request_sha=args.sha,
                                request_min_agent_version=req_min)
    print(json.dumps(redact_obj(report), indent=2, sort_keys=True))
    return rc


def cmd_restore_db(args):
    if not args.confirm_restore:
        raise AgentError("restore-db is manual only; pass --confirm-restore explicitly")
    if not args.backup or not args.target_db:
        raise AgentError("--backup and --target-db are required")
    srcp = Path(args.backup)
    if not srcp.exists():
        raise AgentError(f"backup not found: {srcp}")
    verify = sqlite3.connect(f"file:{srcp}?mode=ro", uri=True)
    try:
        qc = verify.execute("PRAGMA integrity_check").fetchone()[0]
    finally:
        verify.close()
    if str(qc).lower() != "ok":
        raise AgentError(f"backup integrity_check failed: {qc}")
    tmp = Path(str(args.target_db) + ".restore-tmp")
    if tmp.exists():
        tmp.unlink()
    src = sqlite3.connect(f"file:{srcp}?mode=ro", uri=True)
    dst = sqlite3.connect(str(tmp))
    try:
        src.backup(dst)
    finally:
        dst.close()
        src.close()
    os.replace(tmp, args.target_db)
    print(json.dumps({"status": "RESTORED", "backup": str(srcp),
                      "target_db": args.target_db, "sha256": sha256_file(srcp),
                      "manual": True}, indent=2))
    return 0


def stable_reconcile(args, conn, state, spec, docker):
    cur = state.get("current")
    if not cur:
        return {"checked_at": utcnow(), "drift": False, "note": "no current deployment recorded"}
    drift = []
    for name, info in (cur.get("containers") or {}).items():
        cname = info.get("container") or spec["services"][name]["container_name"]
        try:
            live = docker.inspect_container(cname)
        except UnknownObservation as exc:
            drift.append({"container": cname, "reason": f"inspect UNKNOWN: {exc}"})
            continue
        if live is None:
            drift.append({"container": cname, "reason": "missing"})
        elif live.get("image_id") != info.get("image_id"):
            drift.append({"container": cname, "reason": "image drift"})
        elif (live.get("labels") or {}).get("bridge.deploy.spec_hash") != info.get("hash"):
            drift.append({"container": cname, "reason": "spec hash drift"})
        elif not live.get("running"):
            drift.append({"container": cname, "reason": f"not running ({live.get('status')})"})
    out = {"checked_at": utcnow(), "drift": bool(drift), "diffs": drift,
           "containers_checked": len(cur.get("containers") or {}),
           "restart_reconcile": True}
    return out


def resume_active_run(args, conn, state, lock, spec):
    active = state.get("active_run")
    if not active:
        return None
    run_ctx = {"docker": Docker(args.docker), "rollback": None}
    docker = run_ctx["docker"]
    phase = active.get("phase")
    if phase == "rolling_back":
        # Complete the same single rollback after restart; never issue a second.
        active_copy = dict(active)
        active_copy["rollback_attempted"] = False
        rb = perform_rollback(args, conn, state, lock, active_copy, spec, run_ctx,
                              {"status": "FAIL", "checks": [
                                  {"name": "resumed_rollback", "status": "FAIL",
                                   "reason": "restart during rollback"}]},
                              "restart during rollback (resume)")
        return {"resumed": "rolling_back", "result": rb}
    if phase != "deploying":
        return None
    run_id = active["run_id"]
    phase_note = []
    # Need image id + acp manifest; if crash happened before prep, fail safe.
    image_id = active.get("image_id")
    if not image_id:
        info = docker.inspect_image(active.get("image_ref"))
        image_id = (info or {}).get("id") or ""
    if not image_id or not active.get("acp_manifest_path"):
        state["active_run"] = None
        state["phase"] = "idle"
        state["last_run"] = {"run_id": run_id, "sha": active.get("sha"),
                             "status": "FAILED", "stage": "resume_prepare_incomplete",
                             "finished_at": utcnow()}
        save_state(conn, state)
        return {"resumed": "prepare_failed"}
    desired = active.get("desired") or spec["default_order"]
    recreate_failures = []
    for name in desired:
        rec = spec["services"][name]
        cname = rec["container_name"]
        try:
            cur = docker.inspect_container(cname)
        except UnknownObservation as exc:
            recreate_failures.append(f"{name} inspect UNKNOWN: {exc}")
            break
        if cur is not None:
            same_hash = (cur.get("labels") or {}).get("bridge.deploy.spec_hash") == rec["container_hash"]
            if same_hash and cur.get("image_id") == image_id and cur.get("running"):
                continue
            if same_hash and cur.get("image_id") == image_id and not cur.get("running"):
                pstart = docker.run(["start", cname], timeout=120)
                phase_note.append({"service": name, "action": "start", "rc": pstart.returncode})
                if pstart.returncode != 0:
                    recreate_failures.append(f"{name} start rc={pstart.returncode}")
                    break
                continue
        # Find existing switch record / bak for this service.
        sw = next((s for s in (active.get("switches") or []) if s.get("service") == name), None)
        if cur is not None:
            # Existing container does not match target: switch it now.
            bak = f"{cname}-bak-{run_id[4:16]}"
            if sw is None:
                sw = {"service": name, "container": cname, "action": "recreate",
                      "bak": bak, "hash": rec["container_hash"], "rc": None,
                      "new_image_id": image_id, "started_at": utcnow()}
                active["switches"].append(sw)
            elif not sw.get("bak"):
                sw["bak"] = bak
            else:
                bak = sw["bak"]
            save_state(conn, state)
            pstop = docker.run(["stop", "-t", "10", cname], timeout=120)
            if pstop.returncode != 0:
                recreate_failures.append(f"{name} stop rc={pstop.returncode}")
                break
            pren = docker.run(["rename", cname, bak], timeout=60)
            if pren.returncode != 0:
                recreate_failures.append(f"{name} rename rc={pren.returncode}")
                break
            phase_note.append({"service": name, "action": "recreate_after_restart"})
        else:
            if sw is None:
                sw = {"service": name, "container": cname, "action": "create",
                      "bak": None, "hash": rec["container_hash"], "rc": None,
                      "new_image_id": image_id, "started_at": utcnow()}
                active["switches"].append(sw)
                active.setdefault("created", []).append(cname)
            elif sw.get("bak") and sw.get("action") == "create":
                sw["action"] = "recreate"
                sw["bak"] = sw.get("bak")
            save_state(conn, state)
        control_env = load_control_env(args)
        role_secrets = []
        runtime_env = None
        try:
            definition, public_env, runtime_env, env_files = service_runtime(
                rec, spec, control_env, active["image_ref"], Path(args.state_dir),
                name, active["sha"], role_secrets)
            run_args = docker_run_args(cname, definition, public_env, env_files,
                                       runtime_env, active["image_ref"], name,
                                       rec["container_hash"], active["sha"])
            p = docker.run(run_args, timeout=600)
            sw["rc"] = p.returncode
            if p.returncode != 0:
                recreate_failures.append(f"{name} rc={p.returncode}")
        finally:
            if runtime_env and Path(runtime_env).exists():
                try:
                    Path(runtime_env).unlink()
                except OSError:
                    pass
        save_state(conn, state)
        lock.heartbeat(state)
        if sw.get("rc") != 0:
            break
    if float(args.grace_seconds) > 0:
        time.sleep(float(args.grace_seconds))
    image_info = docker.inspect_image(image_id) or {}
    image_digest = image_info.get("digest") or active.get("image_digest") or ""
    digest_map = {}
    if image_digest:
        digest_map[image_id] = image_digest
        for n in desired:
            digest_map[spec["services"][n]["container_name"]] = image_digest
    expected_by_c = {spec["services"][n]["container_name"]: image_id for n in desired}
    prev_info = active.get("previous_containers") or {}
    prev_present = active.get("previous_present") or []
    for n in desired:
        cname = spec["services"][n]["container_name"]
        if cname not in expected_by_c:
            continue
    baseline = {spec["services"][n]["container_name"]:
                int((prev_info.get(n) or {}).get("restart_count") or 0) for n in desired}
    layer1 = evaluate_layer1(args, spec, desired, expected_by_c, digest_map, baseline,
                             active.get("acp_manifest_path"), "new", recreate_failures)
    if layer1["status"] == "PASS":
        cleanup = []
        for sw in active.get("switches") or []:
            if sw.get("bak"):
                prm = docker.run(["rm", "-f", sw["bak"]], timeout=120)
                cleanup.append({"bak": sw["bak"], "rc": prm.returncode})
        old_current = state.get("current") or {}
        known_good = state.get("known_good")
        if prev_present:
            known_good = {
                "sha": old_current.get("sha"),
                "image_ref": old_current.get("image_ref") or
                             prev_info.get(prev_present[0], {}).get("image_ref"),
                "image_ids": sorted(x for x in (active.get("previous_image_ids") or [])),
                "pinned_tag": "bridge-control:known-good",
                "containers": {n: {"container": spec["services"][n]["container_name"],
                                   "hash": (prev_info.get(n) or {}).get("hash"),
                                   "image_id": (prev_info.get(n) or {}).get("image_id")}
                               for n in prev_present},
                "spec_path": old_current.get("spec_path"),
                "spec_status": "known" if old_current.get("spec_path") else "UNKNOWN",
                "recorded_at": utcnow(),
            }
        state["known_good"] = known_good
        state["current"] = {
            "sha": active["sha"], "image_ref": active["image_ref"],
            "image_id": image_id, "digest": image_digest or None,
            "spec_path": active.get("spec_snapshot"), "spec_hash": active.get("spec_hash"),
            "containers": {n: {"container": spec["services"][n]["container_name"],
                               "hash": spec["services"][n]["container_hash"],
                               "image_id": image_id, "digest": image_digest or None}
                           for n in desired},
            "acpbin": {"manifest_path": active.get("acp_manifest_path"),
                       "binary_sha256": active.get("acp_binary_sha"),
                       "backup_paths": []},
            "db_backup": active.get("db_backup"),
            "applied_at": utcnow(), "agent_version": AGENT_VERSION,
            "epoch": state.get("epoch"), "resumed": True,
        }
        state["phase"] = "deployed"
        state["active_run"] = None
        state["last_run"] = {"run_id": run_id, "sha": active["sha"], "status": "PASS",
                             "resumed": True, "finished_at": utcnow()}
        save_state(conn, state)
        mark_requests_for_run(conn, active["sha"], "DONE", {"run_id": run_id, "resumed": True})
        db_insert_receipt(conn, run_id, active["sha"], "PASS",
                          {"status": "PASS", "resumed": True, "sha": active["sha"]})
        return {"resumed": "deploying", "status": "PASS", "layer1": layer1,
                "cleanup": cleanup, "notes": phase_note,
                "deploy_cleanup": run_deployment_cleanup(
                    args, Path(args.state_dir), run_id, "PASS")}
    if layer1["status"] == "UNKNOWN":
        state["phase"] = "UNKNOWN_HOLD"
        state["active_run"] = active
        save_state(conn, state)
        return {"resumed": "deploying", "status": "UNKNOWN", "layer1": layer1}
    rb = perform_rollback(args, conn, state, lock, active, spec, run_ctx, layer1,
                          "restart resume layer1 FAIL")
    return {"resumed": "deploying", "status": "ROLLED_BACK", "rollback": rb}


def pending_ready_request(conn):
    rows = conn.execute(
        "SELECT key, response_json, expires_at FROM idempotency_keys WHERE scope=?",
        (READY_SCOPE,)).fetchall()
    pending = []
    for r in rows:
        try:
            payload = json.loads(r["response_json"] or "{}")
        except Exception:
            continue
        if isinstance(payload, dict) and payload.get("state") == "DEPLOY_READY":
            pending.append(payload)
    pending.sort(key=lambda p: str(p.get("requested_at") or ""))
    return pending[0] if pending else None


def serve_tick(args, spec):
    conn = db_connect(args.db)
    try:
        require_tables(conn)
        state = load_state(conn)
        lock = AgentLock(conn, ttl=args.lock_ttl)
        try:
            lock.acquire(state)
        except LockBusy as exc:
            return {"status": "LOCKED", "error": str(exc)}, 0
        try:
            write_meta(conn, state)
            docker = Docker(args.docker)
            resumed = None
            if state.get("active_run"):
                resumed = resume_active_run(args, conn, state, lock, spec)
                state = load_state(conn)
            recon = stable_reconcile(args, conn, state, spec, docker)
            state["last_reconcile"] = recon
            save_state(conn, state)
            auto = auto_claim_enabled()
            pending = pending_ready_request(conn)
            claim = None
            if pending and auto:
                claim = pending
            out = {"status": "OK", "reconciled": recon, "resumed": resumed,
                   "pipeline_enabled": pipeline_enabled(),
                   "auto_claim": auto, "pending_request": pending,
                   "claimed": claim, "agent_version": AGENT_VERSION,
                   "epoch": state.get("epoch")}
            if resumed:
                out["resumed_result"] = resumed
            return out, claim
        finally:
            lock.release()
    finally:
        conn.close()


def cmd_serve(args, spec):
    if args.once:
        out, claim = serve_tick(args, spec)
        if claim:
            args.sha = str(claim.get("sha") or "").lower()
            if args.sha and re.match(r"^[0-9a-f]{7,40}$", args.sha):
                report, rc = execute_deploy(args, spec, request_sha=args.sha,
                                            request_min_agent_version=claim.get("min_agent_version"))
                out["deploy"] = report
                out["deploy_rc"] = rc
                print(json.dumps(redact_obj(out), indent=2, sort_keys=True))
                return rc
        print(json.dumps(redact_obj(out), indent=2, sort_keys=True))
        return 0
    while True:
        try:
            args.sha = None
            out, claim = serve_tick(args, spec)
            if claim:
                sha = str(claim.get("sha") or "").lower()
                if sha and re.match(r"^[0-9a-f]{7,40}$", sha):
                    args.sha = sha
                    report, rc = execute_deploy(
                        args, spec, request_sha=sha,
                        request_min_agent_version=claim.get("min_agent_version"))
                    out["deploy"] = {"status": report.get("status"),
                                     "run_id": report.get("run_id"), "rc": rc}
            print(json.dumps(redact_obj(out), sort_keys=True), flush=True)
        except Exception as exc:
            print(json.dumps({"status": "ERROR", "error": str(exc),
                              "agent_version": AGENT_VERSION}, sort_keys=True), flush=True)
        time.sleep(float(args.interval))


# ---------------------------- CLI ----------------------------

DEFAULTS = {
    "db": os.environ.get("BRIDGE_DB", "/home/collin/.local/share/bridge/bridge.db"),
    "state_dir": os.environ.get("BRIDGE_STATE_DIR", "/home/collin/.local/state/bridge/deploy-agent"),
    "spec": str(REPO_ROOT / "deploy" / "docker" / "containers.spec.json"),
    "repo_root": str(REPO_ROOT),
    "docker": os.environ.get("BRIDGE_DOCKER", "docker"),
    "control_env": os.environ.get("BRIDGE_CONTROL_ENV_FILE", str(REPO_ROOT / "deploy" / "docker" / "control.env")),
    "acp_cache_root": os.environ.get(
        "CODEG_ACP_BINARIES", str(Path.home() / ".local" / "share" / "codeg" / "acp-binaries")),
    "acp_backup_root": None,
    "cred_env_file": None,
    "df_path": str(REPO_ROOT),
    "min_free_mb": 1024,
    "min_mem_mb": 512,
    "min_cred_max_remaining_min": 30,
    "min_cred_expires_min": 15,
    "pull_retries": 26,
    "pull_interval": 60,
    "grace_seconds": 15,
    "lock_ttl": 3600,
    "broker_port": 18996,
    "relay_port": 18881,
    "dash_port": 8765,
    "services": None,
    "escape_hatch": False,
    "sha": None,
    "dry_run": False,
    "requested_by": f"{os.environ.get('USER', 'collin')}@{socket.gethostname()}",
    "min_agent_version": None,
    "ttl": 3600,
    "reason": "",
    "interval": 5,
    "once": False,
    "backup": None,
    "target_db": None,
    "confirm_restore": False,
}


def add_common(p):
    def opt(*flags, **kw):
        kw.setdefault("default", argparse.SUPPRESS)
        p.add_argument(*flags, **kw)
    opt("--db")
    opt("--state-dir")
    opt("--spec")
    opt("--repo-root")
    opt("--docker")
    opt("--control-env")
    opt("--acp-cache-root")
    opt("--acp-backup-root")
    opt("--cred-env-file")
    opt("--df-path")
    opt("--min-free-mb", type=float)
    opt("--min-mem-mb", type=float)
    opt("--min-cred-max-remaining-min", type=float)
    opt("--min-cred-expires-min", type=float)
    opt("--pull-retries", type=int)
    opt("--pull-interval", type=float)
    opt("--grace-seconds", type=float)
    opt("--lock-ttl", type=int)
    opt("--broker-port", type=int)
    opt("--relay-port", type=int)
    opt("--dash-port", type=int)
    opt("--services")
    opt("--escape-hatch", action="store_true")
    opt("--requested-by")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    add_common(parser)
    sub = parser.add_subparsers(dest="command", required=True)

    def subparser(name, help_text):
        sp = sub.add_parser(name, help=help_text)
        add_common(sp)
        return sp

    subparser("version", "print agent version")
    subparser("status", "show deploy state from DB")
    sp = subparser("trigger", "manual one-command deploy (or dry-run plan)")
    sp.add_argument("--sha", required=True)
    sp.add_argument("--dry-run", action="store_true")
    sp.add_argument("--execute", action="store_true", help="accepted for explicitness; default executes")
    sp = subparser("request", "write DEPLOY_READY request into DB")
    sp.add_argument("--sha", required=True)
    sp.add_argument("--min-agent-version")
    sp = subparser("drain", "set drain flag with TTL")
    sp.add_argument("--ttl", type=float, required=True)
    sp.add_argument("--reason")
    subparser("undrain", "clear drain flag")
    sp = subparser("serve", "poll/reconcile daemon (auto-claim is env-gated)")
    sp.add_argument("--once", action="store_true")
    sp.add_argument("--interval", type=float)
    sp = subparser("restore-db", "manual DB restore (never automatic)")
    sp.add_argument("--backup", required=True)
    sp.add_argument("--target-db", required=True)
    sp.add_argument("--confirm-restore", action="store_true")

    args = parser.parse_args(argv)
    for k, v in DEFAULTS.items():
        if not hasattr(args, k):
            setattr(args, k, v)
    if args.acp_backup_root is None:
        args.acp_backup_root = str(Path(args.state_dir) / "acp-backups")
    try:
        if args.command == "version":
            return cmd_version(args)
        if args.command == "status":
            return cmd_status(args)
        if args.command == "request":
            return cmd_request(args)
        if args.command == "drain":
            return cmd_drain(args)
        if args.command == "undrain":
            return cmd_undrain(args)
        if args.command == "restore-db":
            return cmd_restore_db(args)
        spec = load_spec(Path(args.spec), Path(args.repo_root))
        if args.command == "trigger":
            return cmd_trigger(args, spec)
        if args.command == "serve":
            return cmd_serve(args, spec)
        raise AgentError(f"unknown command {args.command}")
    except (AgentError, SpecError, GateRefused) as exc:
        print(json.dumps(redact_obj({"status": "ERROR", "error": str(exc),
                                     "agent_version": AGENT_VERSION}), indent=2))
        return 1
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    raise SystemExit(main())
