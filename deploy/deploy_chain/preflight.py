"""Read-only preflight for a control-plane switch.

Everything here is a *precondition* check.  Nothing is stopped or restarted.
The destructive step lives in switch.py and only runs after these checks plus
the immutable image smoke have passed.
"""

from __future__ import annotations

import json
import re
import shutil
from pathlib import Path

from .common import (
    Checks,
    can_uid_read,
    default_state_dir,
    emit,
    file_meta,
    load_env_file,
    new_run_dir,
    run_cmd,
    tail,
    which,
)

SERVICE_RE_TMPL = r"(?ms)^  {name}:\n(?P<body>.*?)(?=^  [A-Za-z0-9_.-]+:\n|\Z)"


def compose_service_block(text: str, service: str) -> str:
    match = re.search(SERVICE_RE_TMPL.format(name=re.escape(service)), text)
    return match.group("body") if match else ""


def compose_env_value(block: str, key: str) -> str | None:
    match = re.search(rf"(?m)^\s+{re.escape(key)}:\s*(.+?)\s*$", block)
    if not match:
        return None
    return match.group(1).strip().strip('"').strip("'")


def compose_list_values(block: str, key: str) -> list[str]:
    """Read a short YAML list such as ``env_file:`` from a service block."""
    lines = block.splitlines()
    out: list[str] = []
    for idx, line in enumerate(lines):
        if re.match(rf"^\s+{re.escape(key)}:\s*$", line):
            base_indent = len(line) - len(line.lstrip())
            for follow in lines[idx + 1 :]:
                if not follow.strip():
                    continue
                indent = len(follow) - len(follow.lstrip())
                if indent <= base_indent:
                    break
                item = follow.strip()
                if item.startswith("- "):
                    item = item[2:].strip()
                item = item.strip('"').strip("'")
                if item:
                    out.append(item)
            break
        match = re.match(rf"^\s+{re.escape(key)}:\s*\[(.*)\]\s*$", line)
        if match:
            out.extend(x.strip().strip('"').strip("'") for x in match.group(1).split(",") if x.strip())
            break
    return out


def compose_service_volumes(block: str) -> list[str]:
    return compose_list_values(block, "volumes")


def relay_contract_checks(
    checks: Checks,
    *,
    compose_text: str,
    relay_env: Path,
    relay_mode: str,
    control_env: Path | None = None,
) -> None:
    """Encode the 2026-12-16 relay incident lessons per launch path.

    - standalone ``compose.relay.yml``: ``user: "1000:1000"`` AND
      ``env_file: relay.env``;
    - merged control plane ``compose.control.yml``: ``user: "1000:1000"`` and
      ``HOME=/home/bridge``.  relay.env is explicitly documented in the repo as
      *not* the control-plane merged-relay path; control.env is the env file
      that ``run-control-compose.sh`` forces.
    """
    relay = compose_service_block(compose_text, "relay")
    checks.add("relay:service-present", bool(relay), "relay service in compose")
    if not relay:
        return
    user = compose_env_value(relay, "user")
    checks.add("relay:user-1000", user in ("1000:1000", "1000"), f"user={user!r}")
    home = compose_env_value(relay, "HOME")
    checks.add("relay:home", home == "/home/bridge", f"HOME={home!r}")
    env_files = compose_list_values(relay, "env_file")
    if relay_mode == "standalone":
        checks.add(
            "relay:env-file",
            any(Path(x).name == "relay.env" for x in env_files),
            f"env_file={env_files}",
        )
    else:
        checks.add(
            "relay:env-file",
            True,
            f"control compose env_file={env_files} (relay.env is standalone-only per relay.env.example)",
            fatal=False,
        )
    meta = file_meta(relay_env)
    if relay_mode == "standalone":
        checks.add("relay-env:exists", meta["exists"], str(relay_env))
        if meta["exists"]:
            checks.add(
                "relay-env:mode",
                int(meta["mode"], 8) & 0o077 == 0,
                f"mode={meta['mode']} (want 0600/no group/other)",
            )
    else:
        checks.add(
            "relay-env:exists",
            True,
            str(relay_env) if meta["exists"] else "not required in control mode",
            fatal=False,
        )
        if meta["exists"]:
            checks.add(
                "relay-env:mode",
                int(meta["mode"], 8) & 0o077 == 0,
                f"mode={meta['mode']} (want 0600/no group/other)",
            )
        if control_env is not None:
            cmeta = file_meta(control_env)
            checks.add("control-env:exists", cmeta["exists"], str(control_env))
            if cmeta["exists"]:
                checks.add(
                    "control-env:mode",
                    int(cmeta["mode"], 8) & 0o077 == 0,
                    f"mode={cmeta['mode']} (want 0600/no group/other)",
                )


def mcp_mount_guard(
    checks: Checks,
    *,
    old_mounts: list[dict],
    new_volumes: list[str],
    allow_drop: bool,
) -> None:
    """Never silently drop a legacy lane_notify single-file override.

    Current beta bakes the aggregator into the control image and the repo
    explicitly forbids the stale single-file mount.  If an *older* running
    container still has one, a rebuild must preserve it (or fail loudly) until
    the operator consciously migrates.
    """
    legacy = [
        m
        for m in old_mounts
        if ("codeg-mcp-workspace" in (m.get("Destination") or "") or "deploy-overrides" in (m.get("Destination") or ""))
        and (m.get("Type") or "") == "bind"
    ]
    if not legacy:
        checks.add("mcp-relay:legacy-override", True, "no legacy single-file override mount")
        return
    destinations = set()
    for volume in new_volumes:
        parts = volume.split(":")
        if len(parts) >= 2:
            destinations.add(parts[1])
    missing = [m for m in legacy if m.get("Destination") not in destinations]
    detail = "; ".join(f"{m.get('Source')}->{m.get('Destination')}" for m in legacy)
    if allow_drop:
        checks.add("mcp-relay:legacy-override", True, f"drop explicitly allowed: {detail}", fatal=False)
    else:
        checks.add(
            "mcp-relay:legacy-override",
            not missing,
            f"legacy mounts={detail}; missing from new compose={[m.get('Destination') for m in missing]}",
        )


def inspect_container(docker: str, name: str) -> dict | None:
    proc = run_cmd([docker, "inspect", name], check=False)
    if proc.returncode != 0 or not (proc.stdout or "").strip():
        return None
    try:
        data = json.loads(proc.stdout)
    except json.JSONDecodeError:
        return None
    return data[0] if data else None


def preflight_checks(
    *,
    repo_root: Path,
    compose_path: Path,
    relay_env: Path,
    relay_mode: str = "auto",
    control_env: Path | None = None,
    broker_config: Path | None = None,
    executors_dir: Path | None = None,
    docker_required: bool = True,
    allow_mcp_override_drop: bool = False,
    min_free_gb: float = 10.0,
) -> tuple[Checks, dict]:
    checks = Checks()
    repo_root = repo_root.resolve()
    extra: dict = {"repo_root": str(repo_root), "compose": str(compose_path), "relay_mode": relay_mode}

    checks.add("repo-root", repo_root.is_dir(), str(repo_root))
    checks.add("compose-exists", compose_path.is_file(), str(compose_path))
    compose_text = compose_path.read_text() if compose_path.is_file() else ""

    if relay_mode == "auto":
        relay_mode = "standalone" if "compose.relay" in compose_path.name else "control"
    extra["relay_mode"] = relay_mode

    docker = which("docker")
    checks.add("docker-available", bool(docker) or not docker_required, docker or "docker not in PATH")
    if docker:
        proc = run_cmd([docker, "compose", "version"], check=False)
        checks.add(
            "docker-compose",
            proc.returncode == 0,
            tail((proc.stdout or "") + (proc.stderr or ""), 200) or f"exit {proc.returncode}",
        )

    relay_contract_checks(
        checks,
        compose_text=compose_text,
        relay_env=relay_env,
        relay_mode=relay_mode,
        control_env=control_env,
    )

    if executors_dir is not None:
        checks.add("executors-dir:exists", executors_dir.is_dir(), str(executors_dir))
        if executors_dir.is_dir():
            ok, detail = can_uid_read(executors_dir, uid=1000, gid=1000)
            checks.add("executors-dir:uid1000-readable", ok, detail)

    broker_config = broker_config or Path.home() / ".config" / "bridge" / "cred-broker.json"
    if broker_config.exists():
        meta = file_meta(broker_config)
        checks.add(
            "broker-config:mode",
            int(meta["mode"], 8) & 0o077 == 0,
            f"{broker_config} mode={meta['mode']}",
        )
        ok, detail = can_uid_read(broker_config, uid=1000, gid=1000)
        checks.add("broker-config:uid1000-readable", ok, detail)
    else:
        checks.add("broker-config:exists", False, f"{broker_config} (cred-broker profile may be off)", fatal=False)

    mcp_check = repo_root / "deploy" / "check_mcp_relay_override.py"
    if mcp_check.is_file():
        proc = run_cmd(["python3", str(mcp_check)], cwd=repo_root, check=False)
        out = ((proc.stdout or "") + (proc.stderr or "")).strip()
        checks.add(
            "mcp-relay:static-override-check",
            proc.returncode == 0,
            tail(out, 500) or f"exit {proc.returncode}",
        )
    else:
        checks.add("mcp-relay:static-override-check", False, f"missing {mcp_check}")

    if docker:
        relay_ct = inspect_container(docker, "bridge-relay")
        mcp_ct = inspect_container(docker, "bridge-mcp-relay")
        new_volumes = compose_service_volumes(compose_service_block(compose_text, "mcp-relay"))
        mcp_mount_guard(
            checks,
            old_mounts=(mcp_ct.get("Mounts") or []) if mcp_ct else [],
            new_volumes=new_volumes,
            allow_drop=allow_mcp_override_drop,
        )
        if mcp_ct:
            proc = run_cmd(["python3", str(mcp_check), "--live"], cwd=repo_root, check=False)
            out = ((proc.stdout or "") + (proc.stderr or "")).strip()
            checks.add(
                "mcp-relay:live-override-check",
                proc.returncode == 0,
                tail(out, 500) or f"exit {proc.returncode}",
            )
        else:
            checks.add("mcp-relay:live-override-check", False, "bridge-mcp-relay not running", fatal=False)
        if relay_ct:
            user = (relay_ct.get("Config") or {}).get("User") or ""
            checks.add("relay-container:user-1000", user in ("1000:1000", "1000"), f"User={user!r}")
            env_names = {
                str(x).split("=", 1)[0] for x in ((relay_ct.get("Config") or {}).get("Env") or [])
            }
            wanted = set(load_env_file(relay_env).keys())
            missing = sorted(wanted - env_names)
            checks.add(
                "relay-container:env-preserved",
                not missing,
                f"missing env names={missing}" if missing else f"{len(wanted)} relay.env names present",
            )
        else:
            checks.add("relay-container:present", False, "bridge-relay not running (fresh host?)", fatal=False)
        broker_ct = inspect_container(docker, "bridge-cred-broker")
        if broker_ct:
            health = ((broker_ct.get("State") or {}).get("Health") or {}).get("Status")
            checks.add("cred-broker:healthy", health in (None, "healthy"), f"health={health!r}")
        else:
            checks.add("cred-broker:present", False, "bridge-cred-broker not running", fatal=False)

    usage = shutil.disk_usage(repo_root if repo_root.exists() else Path("/"))
    free_gb = usage.free / (1024**3)
    extra["free_gb"] = round(free_gb, 2)
    checks.add("disk-free", free_gb >= min_free_gb, f"{free_gb:.2f} GiB free (min {min_free_gb})")
    return checks, extra


def run_preflight(args) -> int:
    state = default_state_dir(getattr(args, "state_dir", None))
    report = Path(args.report).expanduser() if getattr(args, "report", None) else None
    if report is None and not getattr(args, "no_state", False):
        report = new_run_dir(state, "preflight") / "preflight.json"
    repo_root = Path(args.repo_root).resolve()
    compose = Path(args.compose)
    if not compose.is_absolute():
        compose = repo_root / compose
    relay_env = Path(args.relay_env)
    if not relay_env.is_absolute():
        relay_env = repo_root / relay_env
    control_env = Path(args.control_env)
    if not control_env.is_absolute():
        control_env = repo_root / control_env
    broker_config = Path(args.broker_config).expanduser() if args.broker_config else None
    executors = Path(args.executors_dir).expanduser() if args.executors_dir else None
    checks, extra = preflight_checks(
        repo_root=repo_root,
        compose_path=compose,
        relay_env=relay_env,
        relay_mode=args.relay_mode,
        control_env=control_env,
        broker_config=broker_config,
        executors_dir=executors,
        docker_required=not args.no_docker,
        allow_mcp_override_drop=args.allow_mcp_override_drop,
        min_free_gb=args.min_free_gb,
    )
    return emit("preflight", checks, extra=extra, json_out=args.json, report=report)
