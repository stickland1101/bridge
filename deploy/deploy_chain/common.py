"""Shared helpers for the Bridge deploy chain.

The deploy chain is deliberately boring: it only *pulls* immutable images that
CNB built from GitHub main.  It never builds an image locally and it never
touches main/beta itself (promotion is a separate, explicit command).
"""

from __future__ import annotations

import hashlib
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

SCHEMA = 1

# Control-plane compose service -> container name.  Keep in sync with
# deploy/docker/compose.control.yml; the snapshot/rollback path fails closed if
# a service is listed here but has no container and was explicitly requested.
SERVICE_CONTAINERS = {
    "relay": "bridge-relay",
    "a2a-server": "bridge-a2a-server",
    "dash": "bridge-dash",
    "dash-tasks": "bridge-dash-tasks",
    "mcp-relay": "bridge-mcp-relay",
    "mcp-bridge": "bridge-mcp-bridge",
    "transcript-sync": "bridge-transcript-sync",
    "ui-proxy": "bridge-ui-proxy",
    "cred-broker": "bridge-cred-broker",
    "cred-lease": "bridge-cred-lease",
    "executor-link": "bridge-executor-link",
    "reconciler-owner": "bridge-reconciler-owner",
}

# Forward order matters.  The credential plane is verified before the relay
# and MCP path, and each service must become healthy before the next one is
# touched.  Rollback walks this list backwards.
DEFAULT_SWITCH_ORDER = [
    "cred-broker",
    "cred-lease",
    "relay",
    "mcp-relay",
    "mcp-bridge",
    "dash",
    "dash-tasks",
    "ui-proxy",
    "a2a-server",
    "executor-link",
    "transcript-sync",
    "reconciler-owner",
]

# Services that must be auto-created when their container is absent even without
# --include-missing. reconciler-owner is a required default resident service:
# on the 2026-12-21 main deploy all ten pre-existing containers were recreated
# with sha-6e16c99 but the absent owner container was silently skipped, leaving
# bridge.db lanes/lane_events/dynconc_* at zero rows. Profile-gated first-enable
# services (cred-broker/cred-lease/laneq) intentionally remain opt-in via
# --include-missing or a profile.
DEFAULT_CREATE_MISSING = ("reconciler-owner",)

SECRET_ENV_RE = re.compile(
    r"(TOKEN|SECRET|PASSW|PASSWORD|PASS$|_PASS|KEY$|_KEY|CRED|AUTH|PAT$|_PAT|COOKIE|PRIVATE)",
    re.IGNORECASE,
)


class ChainError(RuntimeError):
    """A fatal deploy-chain error with an operator-readable message."""


def utcnow() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def short_sha(value: str) -> str:
    value = (value or "").strip()
    return value[:7]


def sha256_text(value: str) -> str:
    return hashlib.sha256(value.encode("utf-8", "replace")).hexdigest()


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def ensure_dir(path: Path, mode: int = 0o700) -> Path:
    path.mkdir(parents=True, exist_ok=True)
    try:
        path.chmod(mode)
    except OSError:
        pass
    return path


def write_json(path: Path, payload: dict, mode: int = 0o600) -> None:
    ensure_dir(path.parent)
    tmp = path.with_name(path.name + ".tmp")
    tmp.write_text(json.dumps(payload, ensure_ascii=False, indent=2, sort_keys=True) + "\n")
    tmp.chmod(mode)
    tmp.replace(path)


def read_json(path: Path) -> dict:
    try:
        return json.loads(path.read_text())
    except FileNotFoundError as exc:
        raise ChainError(f"file not found: {path}") from exc
    except json.JSONDecodeError as exc:
        raise ChainError(f"invalid JSON in {path}: {exc}") from exc


def shell_join(argv) -> str:
    return " ".join(shlex.quote(str(x)) for x in argv)


def which(name: str) -> str | None:
    return shutil.which(name)


def run_cmd(
    argv,
    *,
    cwd: Path | str | None = None,
    env: dict | None = None,
    check: bool = True,
    capture: bool = True,
    dry_run: bool = False,
    timeout: float | None = None,
    input_text: str | None = None,
):
    """Run a command, or print it in dry-run mode.

    Never pass credential *values* through argv.  Commands in this tool only use
    file paths for tokens (``--auth-file`` / ``--bearer-token-file``).
    """
    argv = [str(x) for x in argv]
    if dry_run:
        print(f"[deploy-chain] DRY-RUN: {shell_join(argv)}", flush=True)
        return subprocess.CompletedProcess(argv, 0, "", "")
    child_env = dict(os.environ)
    child_env.setdefault("GIT_TERMINAL_PROMPT", "0")
    if env:
        child_env.update({str(k): str(v) for k, v in env.items()})
    try:
        proc = subprocess.run(
            argv,
            cwd=str(cwd) if cwd is not None else None,
            env=child_env,
            text=True,
            capture_output=capture,
            timeout=timeout,
            input=input_text,
        )
    except FileNotFoundError as exc:
        raise ChainError(f"command not found: {argv[0]}") from exc
    except subprocess.TimeoutExpired as exc:
        raise ChainError(f"command timed out after {timeout}s: {shell_join(argv)}") from exc
    if check and proc.returncode != 0:
        detail = ((proc.stderr or "") + (proc.stdout or "")).strip()
        raise ChainError(
            f"command failed ({proc.returncode}): {shell_join(argv)}"
            + (f": {tail(detail, 1200)}" if detail else "")
        )
    return proc


def tail(text: str, limit: int = 1200) -> str:
    text = (text or "").strip()
    if len(text) <= limit:
        return text
    return "…" + text[-limit:]


def git(repo: Path, *args: str, check: bool = True) -> str:
    proc = run_cmd(["git", "-C", str(repo), *args], check=check)
    return (proc.stdout or "").strip()


def load_env_file(path: Path) -> dict[str, str]:
    """Parse a simple KEY=VALUE env file without exporting or printing values."""
    out: dict[str, str] = {}
    if not path.is_file():
        return out
    for raw in path.read_text().splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export ") :].strip()
        key, sep, value = line.partition("=")
        if not sep:
            continue
        key = key.strip()
        if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", key):
            continue
        value = value.strip()
        if len(value) >= 2 and value[0] == value[-1] and value[0] in ("'", '"'):
            value = value[1:-1]
        out[key] = value
    return out


def sanitize_env(env_list) -> list[dict]:
    """Return env *names* plus hashes.  Values must never reach a report."""
    out = []
    for item in env_list or []:
        name, _, value = str(item).partition("=")
        out.append(
            {
                "name": name,
                "sha256": sha256_text(value),
                "secret_name": bool(SECRET_ENV_RE.search(name)),
            }
        )
    return sorted(out, key=lambda x: x["name"])


def file_meta(path: Path) -> dict:
    meta = {"path": str(path), "exists": path.exists()}
    if not path.exists():
        return meta
    st = path.stat()
    meta.update(
        {
            "mode": f"{st.st_mode & 0o7777:04o}",
            "uid": st.st_uid,
            "gid": st.st_gid,
            "size": st.st_size,
            "sha256": sha256_file(path) if path.is_file() else None,
            "is_dir": path.is_dir(),
        }
    )
    return meta


def can_uid_read(path: Path, uid: int = 1000, gid: int = 1000) -> tuple[bool, str]:
    """Approximate access(2) for a target uid/gid without switching users."""
    try:
        st = path.stat()
    except OSError as exc:
        return False, f"stat failed: {exc}"
    mode = st.st_mode
    if uid == 0:
        return True, "root"
    if st.st_uid == uid:
        bits = (mode >> 6) & 0o7
        who = "owner"
    elif st.st_gid == gid:
        bits = (mode >> 3) & 0o7
        who = "group"
    else:
        bits = mode & 0o7
        who = "other"
    ok = bool(bits & 0o4)
    return ok, f"{who} mode={mode & 0o7777:04o} uid={st.st_uid} gid={st.st_gid}"


class Checks:
    """Small PASS/FAIL accumulator shared by every subcommand."""

    def __init__(self):
        self.items: list[dict] = []

    def add(self, name: str, ok: bool, detail: str = "", fatal: bool = True) -> bool:
        self.items.append(
            {"name": name, "ok": bool(ok), "detail": detail, "fatal": bool(fatal)}
        )
        return bool(ok)

    def extend(self, other: "Checks") -> None:
        self.items.extend(other.items)

    def ok(self) -> bool:
        return all(item["ok"] or not item["fatal"] for item in self.items)

    def failures(self) -> list[dict]:
        return [item for item in self.items if not item["ok"] and item["fatal"]]

    def warnings(self) -> list[dict]:
        return [item for item in self.items if not item["ok"] and not item["fatal"]]

    def print(self) -> None:
        for item in self.items:
            if item["ok"]:
                status = "PASS"
            elif item["fatal"]:
                status = "FAIL"
            else:
                status = "WARN"
            suffix = f": {item['detail']}" if item["detail"] else ""
            print(f"[{status}] {item['name']}{suffix}", flush=True)


def payload(command: str, checks: Checks, extra: dict | None = None) -> dict:
    data = {
        "schema": SCHEMA,
        "command": command,
        "generated_at": utcnow(),
        "ok": checks.ok(),
        "checks": checks.items,
    }
    if extra:
        data.update(extra)
    return data


def emit(
    command: str,
    checks: Checks,
    *,
    extra: dict | None = None,
    json_out: bool = False,
    report: Path | None = None,
    summary: str | None = None,
) -> int:
    data = payload(command, checks, extra)
    if report is not None:
        write_json(report, data)
    if json_out:
        print(json.dumps(data, ensure_ascii=False, indent=2, sort_keys=True))
    else:
        checks.print()
        if summary:
            print(summary)
        print(f"[deploy-chain] {command}: {'OK' if data['ok'] else 'FAILED'}", flush=True)
    return 0 if data["ok"] else 1


def default_state_dir(explicit: str | None = None) -> Path:
    if explicit:
        return Path(explicit).expanduser()
    base = os.environ.get("BRIDGE_STATE_DIR")
    if base:
        return Path(base).expanduser() / "deploy-chain"
    return Path.home() / ".local" / "state" / "bridge" / "deploy-chain"


def new_run_dir(state_dir: Path, label: str) -> Path:
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    path = state_dir / f"{stamp}-{label}-{os.getpid()}"
    ensure_dir(path, 0o700)
    return path


def http_json(url: str, timeout: float = 10.0) -> dict:
    import urllib.request

    req = urllib.request.Request(url, headers={"Accept": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as resp:  # noqa: S310 - fixed local/registry URL
        return json.loads(resp.read().decode("utf-8", "replace"))


def wait_until(predicate, *, timeout: float, interval: float = 2.0, what: str = "condition"):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = predicate()
        if last:
            return last
        time.sleep(interval)
    raise ChainError(f"timeout after {timeout}s waiting for {what} (last={last!r})")


def is_truthy(value) -> bool:
    return str(value).strip().lower() in ("1", "true", "yes", "on")


def eprint(*args) -> None:
    print(*args, file=sys.stderr, flush=True)
