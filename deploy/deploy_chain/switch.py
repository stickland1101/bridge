"""Ordered switch and rollback.

The order is the safety property:

1. read-only preflight + immutable candidate image smoke;
2. sanitized snapshot of every container, mount and env *name*;
3. drain check (never stop first and discover later);
4. pull every immutable image (never build);
5. recreate one service at a time, health-gate it, and keep the previous
   configuration ready for an automatic reverse-order rollback.

This module follows 5630's finding: the old switch script stopped the old
service before building the image.  Here nothing is stopped until the image
has been pulled, smoke-tested and snapshotted.
"""

from __future__ import annotations

import socket
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

from .common import (
    ChainError,
    Checks,
    DEFAULT_SWITCH_ORDER,
    SERVICE_CONTAINERS,
    default_state_dir,
    emit,
    http_json,
    new_run_dir,
    read_json,
    run_cmd,
    shell_join,
    short_sha,
    tail,
    wait_until,
    which,
    write_json,
)
from .dbsnap import restore_db_snapshot, verify_db_snapshot
from .images import image_smoke_checks
from .preflight import preflight_checks
from .snapshot import collect_snapshot, verify_snapshot_files

DEFAULT_CONTROL_DB = Path("/home/collin/.local/state/bridge/bridge.db")


def compose_base(compose: Path, control_env: Path | None) -> list[str]:
    argv = ["docker", "compose", "-f", str(compose)]
    if control_env is not None:
        argv += ["--env-file", str(control_env)]
    return argv


def container_health(docker: str, name: str) -> str:
    proc = run_cmd(
        [docker, "inspect", "--format", "{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}", name],
        check=False,
    )
    if proc.returncode != 0:
        return "missing"
    return (proc.stdout or "").strip() or "unknown"


def wait_health(docker: str, name: str, *, timeout: float) -> str:
    def poll():
        status = container_health(docker, name)
        if status in ("healthy", "running"):
            return status
        if status in ("unhealthy", "exited", "dead", "missing"):
            raise ChainError(f"{name} is {status}")
        return None

    return wait_until(poll, timeout=timeout, interval=2, what=f"{name} healthy")


def probe_http(url: str, *, timeout: float = 5) -> tuple[bool, str]:
    try:
        with urllib.request.urlopen(url, timeout=timeout) as resp:  # noqa: S310 - local probe
            return 200 <= resp.status < 400, f"{url} -> {resp.status}"
    except (urllib.error.URLError, OSError) as exc:
        return False, f"{url} -> {exc}"


def probe_tcp(host: str, port: int, *, timeout: float = 3) -> tuple[bool, str]:
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return True, f"{host}:{port} tcp ok"
    except OSError as exc:
        return False, f"{host}:{port} -> {exc}"


HTTP_PROBES = {
    "relay": "http://127.0.0.1:18881/v1/health",
    "mcp-bridge": "http://127.0.0.1:18995/healthz",
    "dash": "http://127.0.0.1:8765/api/state",
    "a2a-server": "http://127.0.0.1:18993/healthz",
    "cred-broker": "http://127.0.0.1:18996/healthz",
}
TCP_PROBES = {
    "dash-tasks": ("127.0.0.1", 8767),
    "ui-proxy": ("127.0.0.1", 18771),
}


def service_probe(
    service: str,
    *,
    docker: str,
    repo_root: Path,
    timeout: float = 10,
) -> tuple[bool, str]:
    if service in HTTP_PROBES:
        return probe_http(HTTP_PROBES[service], timeout=timeout)
    if service in TCP_PROBES:
        host, port = TCP_PROBES[service]
        return probe_tcp(host, port, timeout=timeout)
    if service == "mcp-relay":
        script = repo_root / "deploy" / "check_mcp_relay_override.py"
        proc = run_cmd(["python3", str(script), "--live"], cwd=repo_root, check=False)
        out = ((proc.stdout or "") + (proc.stderr or "")).strip()
        return proc.returncode == 0, tail(out, 400) or f"exit {proc.returncode}"
    if service == "relay":
        name = SERVICE_CONTAINERS["relay"]
        proc = run_cmd([docker, "exec", name, "id", "-u"], check=False)
        uid = (proc.stdout or "").strip()
        ok_uid = proc.returncode == 0 and uid == "1000"
        proc = run_cmd(
            [
                docker,
                "exec",
                name,
                "sh",
                "-c",
                "d=/home/bridge/.config/bridge/executors; "
                "[ ! -d \"$d\" ] || test -r \"$d\"",
            ],
            check=False,
        )
        return ok_uid and proc.returncode == 0, f"uid={uid}; policy-dir-readable={proc.returncode == 0}"
    if service == "cred-lease":
        name = SERVICE_CONTAINERS["cred-lease"]
        proc = run_cmd(
            [
                docker,
                "exec",
                name,
                "sh",
                "-c",
                "test -s /home/bridge/.local/state/bridge/cred-broker/lease.token && "
                "test -s /home/bridge/.local/state/bridge/cred-broker/lane.env",
            ],
            check=False,
        )
        return proc.returncode == 0, f"lease files exit={proc.returncode}"
    return True, "no dedicated probe; health status checked"


def live_sessions(dash_url: str) -> int | None:
    try:
        state = http_json(dash_url.rstrip("/") + "/api/state?full=1", timeout=5)
    except (urllib.error.URLError, OSError, ValueError):
        return None
    overview = state.get("overview") or {}
    try:
        return int(overview.get("sessions"))
    except (TypeError, ValueError):
        return None


def drain_check(*, dash_url: str, max_live: int, timeout: float) -> tuple[bool, str]:
    if max_live < 0:
        return True, "drain check skipped (--max-live -1)"
    deadline = time.time() + timeout
    last = None
    while True:
        last = live_sessions(dash_url)
        if last is None:
            return False, f"cannot read live sessions from {dash_url}"
        if last <= max_live:
            return True, f"live sessions={last} <= {max_live}"
        if time.time() >= deadline:
            return False, f"live sessions={last} > {max_live} after {timeout}s drain wait"
        time.sleep(5)


def _image_env(args, compose_is_control: bool, short: str) -> dict:
    base = f"{args.registry}/{args.owner}"
    if compose_is_control:
        return {"BRIDGE_CONTROL_IMAGE": f"{base}/bridge-control:sha-{short}"}
    return {"BRIDGE_RELAY_IMAGE": f"{base}/bridge-relay:sha-{short}"}


def rollback_containers(
    snapshot: dict,
    services: list[str],
    *,
    repo_root: Path,
    compose: Path,
    control_env: Path,
    execute: bool,
    force: bool = False,
    health_timeout: float = 180,
    db_target: Path | None = None,
) -> None:
    verify_snapshot_files(snapshot, repo_root, force=force)
    docker = which("docker") or "docker"
    compose_is_control = "compose.control" in compose.name
    base = compose_base(compose, control_env if compose_is_control else None)
    db_meta = snapshot.get("db_snapshot")
    if isinstance(db_meta, dict) and db_meta.get("snapshot_path"):
        verify_db_snapshot(db_meta)
        target_db = Path(db_target).expanduser() if db_target else None
        if execute:
            # Restore the old DB only after the writers being replaced are
            # stopped, and before any old-binary container is started again.
            stop_services = []
            for svc in services:
                container = SERVICE_CONTAINERS.get(svc)
                if not container:
                    continue
                snap = (snapshot.get("containers") or {}).get(container) or {}
                if snap.get("exists", True):
                    stop_services.append(svc)
            if stop_services:
                run_cmd(base + ["stop", *stop_services], check=False)
            rec = restore_db_snapshot(
                db_meta,
                target_db or db_meta.get("source_path"),
                execute=True,
                force=force,
            )
            print(
                "[deploy-chain] DB_ROLLBACK_OK "
                f"target={rec['target_path']} schema_version={rec['restored_schema_version']} "
                f"integrity={rec['restored_integrity']} sha256={rec['restored_sha256']}",
                flush=True,
            )
        else:
            rec = restore_db_snapshot(
                db_meta,
                target_db or db_meta.get("source_path"),
                execute=False,
                force=force,
            )
            print(
                "[deploy-chain] DRY-RUN: restore-db "
                f"target={rec['target_path']} snapshot={rec['snapshot_path']} "
                f"schema={rec['schema_version']} sha256={rec['sha256']}",
                flush=True,
            )
    for service in reversed(services):
        container = SERVICE_CONTAINERS.get(service)
        if not container:
            continue
        snap = (snapshot.get("containers") or {}).get(container) or {}
        if not snap.get("exists"):
            argv = base + ["rm", "-sf", service]
            if execute:
                run_cmd(argv, check=False)
            else:
                print(f"[deploy-chain] DRY-RUN: {shell_join(argv)}")
            continue
        old_image = snap.get("config_image") or snap.get("image_id")
        env = {}
        if old_image:
            key = "BRIDGE_CONTROL_IMAGE" if compose_is_control else "BRIDGE_RELAY_IMAGE"
            env[key] = old_image
        argv = base + ["up", "-d", "--no-deps", "--force-recreate", service]
        if execute:
            run_cmd(argv, env=env)
            wait_health(docker, container, timeout=health_timeout)
        else:
            print(f"[deploy-chain] DRY-RUN: {shell_join(argv)}  # {env}")
    if execute and "mcp-relay" in services:
        proc = run_cmd(
            ["python3", str(repo_root / "deploy" / "check_mcp_relay_override.py"), "--live"],
            cwd=repo_root,
            check=False,
        )
        if proc.returncode != 0:
            raise ChainError("mcp-relay live override check failed after rollback")


def run_switch(args) -> int:
    repo_root = Path(args.repo_root).resolve()
    compose = Path(args.compose)
    if not compose.is_absolute():
        compose = repo_root / compose
    control_env = Path(args.control_env)
    if not control_env.is_absolute():
        control_env = repo_root / control_env
    relay_env = Path(args.relay_env)
    if not relay_env.is_absolute():
        relay_env = repo_root / relay_env
    short = short_sha(args.candidate)
    services = [x.strip() for x in args.services.split(",") if x.strip()] if args.services else list(DEFAULT_SWITCH_ORDER)
    compose_is_control = "compose.control" in compose.name
    image_env = _image_env(args, compose_is_control, short)

    checks = Checks()
    db_explicit = False
    db_path: Path | None = None
    if not getattr(args, "no_db_snapshot", False):
        if getattr(args, "db", None):
            db_path = Path(args.db).expanduser()
            db_explicit = True
        elif compose_is_control:
            db_path = DEFAULT_CONTROL_DB
        if db_path is not None and not db_path.is_file():
            checks.add(
                "db-snapshot",
                False,
                f"database not found: {db_path}",
                fatal=db_explicit,
            )
            if db_explicit:
                return emit("switch", checks, json_out=args.json)
            db_path = None
    if compose_is_control:
        checks.add("control-env-exists", control_env.is_file(), str(control_env))
    else:
        checks.add(
            "control-env-exists",
            True,
            "not required for standalone relay compose",
            fatal=False,
        )
    pre_checks, pre_extra = preflight_checks(
        repo_root=repo_root,
        compose_path=compose,
        relay_env=relay_env,
        relay_mode=args.relay_mode,
        control_env=control_env,
        broker_config=Path(args.broker_config).expanduser() if args.broker_config else None,
        executors_dir=Path(args.executors_dir).expanduser() if args.executors_dir else None,
        docker_required=args.execute,
        allow_mcp_override_drop=args.allow_mcp_override_drop,
        min_free_gb=args.min_free_gb,
    )
    checks.extend(pre_checks)
    smoke_checks, smoke_extra = image_smoke_checks(
        candidate=args.candidate,
        registry=args.registry,
        owner=args.owner,
        images=args.images,
        latest_must_match=not args.no_latest_check,
        docker_smoke=bool(args.execute and args.docker_smoke),
        require_version=not args.allow_version_mismatch,
        timeout=args.timeout,
    )
    checks.extend(smoke_checks)
    extra = {"preflight": pre_extra, "image_smoke": smoke_extra, "services": services, "image_env": image_env}

    snapshot_path = Path(args.snapshot).expanduser() if args.snapshot else None
    if snapshot_path is None and not args.no_state:
        snapshot_path = new_run_dir(default_state_dir(args.state_dir), "switch") / "snapshot.json"
    extra["snapshot_path"] = str(snapshot_path) if snapshot_path else None

    if not checks.ok():
        return emit("switch", checks, extra=extra, json_out=args.json)

    if not args.execute:
        checks.add("dry-run", True, "no pull, no stop, no start; pass --execute to run")
        print("[deploy-chain] switch plan (forward order):", flush=True)
        for idx, svc in enumerate(services, 1):
            print(f"  {idx:2d}. {svc} -> {SERVICE_CONTAINERS.get(svc, '?')}", flush=True)
        print("[deploy-chain] rollback order is the reverse of the services actually switched", flush=True)
        print(f"[deploy-chain] image env: {image_env}", flush=True)
        return emit("switch", checks, extra=extra, json_out=args.json)

    if not args.yes:
        if sys.stdin.isatty():
            answer = input("Switch production services now? type 'switch' to continue: ")
            if answer.strip() != "switch":
                raise ChainError("operator did not confirm")
        else:
            raise ChainError("--execute in non-interactive mode requires --yes")

    docker = which("docker")
    if not docker:
        raise ChainError("docker not found")

    ok, detail = drain_check(dash_url=args.dash_url, max_live=args.max_live, timeout=args.drain_timeout)
    checks.add("drain", ok, detail)
    if not ok:
        return emit("switch", checks, extra=extra, json_out=args.json)

    # Pull immutable images BEFORE stopping anything.
    base_registry = f"{args.registry}/{args.owner}"
    pull_refs = [f"{base_registry}/bridge-{name}:sha-{short}" for name in ("control", "relay", "executor")]
    if compose_is_control:
        pull_refs = [f"{base_registry}/bridge-control:sha-{short}"]
    for ref in pull_refs:
        run_cmd([docker, "pull", ref], timeout=args.timeout * 20)
        checks.add(f"pulled:{ref}", True, "immutable tag")

    db_snapshot_path = None
    if db_path is not None:
        if snapshot_path is not None:
            db_snapshot_path = snapshot_path.parent / (db_path.name + ".snapshot")
        else:
            db_snapshot_path = new_run_dir(default_state_dir(args.state_dir), "switch-db") / (
                db_path.name + ".snapshot"
            )
    manifest_path = Path(args.manifest).expanduser() if getattr(args, "manifest", None) else None
    manifest_out = (
        Path(args.manifest_out).expanduser()
        if getattr(args, "manifest_out", None)
        else (snapshot_path.parent / "rollback-manifest.json" if manifest_path and snapshot_path else None)
    )
    snapshot = collect_snapshot(
        containers=[SERVICE_CONTAINERS[s] for s in services if s in SERVICE_CONTAINERS],
        compose_path=compose,
        files=[compose] + ([control_env] if compose_is_control else [relay_env]),
        docker=docker,
        order=services,
        db_path=db_path,
        db_snapshot_path=db_snapshot_path,
        manifest_path=manifest_path,
        manifest_out=manifest_out,
    )
    if snapshot_path is not None:
        write_json(snapshot_path, snapshot)
    checks.add("snapshot", True, str(snapshot_path) if snapshot_path else "in memory")
    if snapshot.get("db_snapshot"):
        meta = snapshot["db_snapshot"]
        checks.add(
            "db-snapshot",
            True,
            f"path={meta['snapshot_path']} schema={meta['schema_version']} "
            f"integrity={meta['integrity']} sha256={meta['sha256']} wal_consistent=true",
        )
        if meta.get("rollback_manifest"):
            checks.add("db-snapshot-manifest", True, str(meta["rollback_manifest"]["path"]))
    elif getattr(args, "no_db_snapshot", False):
        checks.add("db-snapshot", True, "skipped by --no-db-snapshot (escape hatch)", fatal=False)
    else:
        checks.add("db-snapshot", True, "database absent; nothing to snapshot", fatal=False)

    base = compose_base(compose, control_env if compose_is_control else None)
    switched: list[str] = []
    try:
        for service in services:
            container = SERVICE_CONTAINERS.get(service)
            if not container:
                checks.add(f"{service}:known", False, "not in SERVICE_CONTAINERS", fatal=False)
                continue
            snap = (snapshot.get("containers") or {}).get(container) or {}
            if not snap.get("exists") and not args.include_missing:
                checks.add(f"{service}:skipped", True, "container absent; --include-missing to create", fatal=False)
                continue
            run_cmd(base + ["up", "-d", "--no-deps", "--force-recreate", service], env=image_env)
            switched.append(service)
            status = wait_health(docker, container, timeout=args.health_timeout)
            checks.add(f"{service}:health", True, status)
            probe_ok, probe_detail = service_probe(
                service, docker=docker, repo_root=repo_root, timeout=args.probe_timeout
            )
            checks.add(f"{service}:probe", probe_ok, probe_detail)
            if not probe_ok:
                raise ChainError(f"{service} probe failed: {probe_detail}")
    except Exception as exc:  # noqa: BLE001 - must rollback on any failure
        checks.add("switch", False, str(exc))
        if args.rollback_on_fail and switched:
            print(f"[deploy-chain] switch failed; rolling back {switched} in reverse order", flush=True)
            try:
                rollback_containers(
                    snapshot,
                    switched,
                    repo_root=repo_root,
                    compose=compose,
                    control_env=control_env,
                    execute=True,
                    force=True,
                    health_timeout=args.health_timeout,
                )
                checks.add("rollback", True, f"restored {switched}")
            except Exception as rb_exc:  # noqa: BLE001
                checks.add("rollback", False, str(rb_exc))
        return emit("switch", checks, extra=extra, json_out=args.json)

    checks.add("switch", True, f"{len(switched)} service(s): {switched}")
    return emit("switch", checks, extra=extra, json_out=args.json)


def run_rollback(args) -> int:
    snapshot_path = Path(args.snapshot).expanduser()
    checks = Checks()
    checks.add("snapshot-exists", snapshot_path.is_file(), str(snapshot_path))
    if not snapshot_path.is_file():
        return emit("rollback", checks, json_out=args.json)
    try:
        snapshot = read_json(snapshot_path)
    except (OSError, ValueError) as exc:
        raise ChainError(f"cannot read snapshot {snapshot_path}: {exc}") from exc
    services = (
        [x.strip() for x in args.services.split(",") if x.strip()]
        if args.services
        else [s for s in (snapshot.get("switch_order") or DEFAULT_SWITCH_ORDER) if s in SERVICE_CONTAINERS]
    )
    repo_root = Path(args.repo_root).resolve()
    compose = Path(args.compose)
    if not compose.is_absolute():
        compose = repo_root / compose
    control_env = Path(args.control_env)
    if not control_env.is_absolute():
        control_env = repo_root / control_env
    checks.add(
        "execute",
        True,
        "dry-run (no DB/container mutation)" if not args.execute else "rollback will run",
        fatal=False,
    )
    db_target = Path(args.db).expanduser() if getattr(args, "db", None) else None
    db_meta = snapshot.get("db_snapshot")
    if isinstance(db_meta, dict) and db_meta.get("snapshot_path"):
        checks.add(
            "db-snapshot",
            True,
            f"snapshot={db_meta['snapshot_path']} schema={db_meta.get('schema_version')} "
            f"sha256={db_meta.get('sha256')}",
        )
    if not args.execute:
        try:
            verify_snapshot_files(snapshot, repo_root, force=args.force)
            checks.add("snapshot-files", True, "match current compose/env hashes")
        except ChainError as exc:
            checks.add("snapshot-files", False, str(exc))
        rollback_containers(
            snapshot,
            services,
            repo_root=repo_root,
            compose=compose,
            control_env=control_env,
            execute=False,
            force=args.force,
            health_timeout=args.health_timeout,
            db_target=db_target,
        )
        return emit("rollback", checks, json_out=args.json)
    if not args.yes:
        raise ChainError("rollback --execute requires --yes in non-interactive mode")
    try:
        rollback_containers(
            snapshot,
            services,
            repo_root=repo_root,
            compose=compose,
            control_env=control_env,
            execute=True,
            force=args.force,
            health_timeout=args.health_timeout,
            db_target=db_target,
        )
        checks.add("rollback", True, f"restored {services}")
    except ChainError as exc:
        checks.add("rollback", False, str(exc))
    return emit("rollback", checks, json_out=args.json)
