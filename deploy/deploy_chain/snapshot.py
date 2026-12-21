"""Sanitized rollback snapshot.

Only names/hashes of environment values are stored; a snapshot must never
contain a credential.  Rollback refuses to run if the compose/env files drifted
since the snapshot, because the old image plus a new compose file is not the
configuration that was running before the switch.
"""

from __future__ import annotations

import json
from pathlib import Path

from .common import (
    ChainError,
    Checks,
    SERVICE_CONTAINERS,
    default_state_dir,
    emit,
    file_meta,
    new_run_dir,
    run_cmd,
    sanitize_env,
    utcnow,
    which,
    write_json,
)


def container_snapshot(docker: str, name: str) -> dict:
    proc = run_cmd([docker, "inspect", name], check=False)
    if proc.returncode != 0 or not (proc.stdout or "").strip():
        return {"name": name, "exists": False}
    data = json.loads(proc.stdout)
    if not data:
        return {"name": name, "exists": False}
    item = data[0]
    config = item.get("Config") or {}
    state = item.get("State") or {}
    health = (state.get("Health") or {}).get("Status")
    labels = config.get("Labels") or {}
    keep_labels = {
        k: v
        for k, v in labels.items()
        if k.startswith("org.opencontainers.image.")
    }
    return {
        "name": name,
        "exists": True,
        "id": item.get("Id"),
        "image_id": item.get("Image"),
        "config_image": config.get("Image"),
        "repo_digests": item.get("RepoDigests") or [],
        "user": config.get("User"),
        "entrypoint": config.get("Entrypoint"),
        "cmd": config.get("Cmd"),
        "labels": keep_labels,
        "env": sanitize_env(config.get("Env") or []),
        "mounts": [
            {
                "type": m.get("Type"),
                "source": m.get("Source"),
                "destination": m.get("Destination"),
                "rw": m.get("RW"),
                "mode": m.get("Mode"),
            }
            for m in (item.get("Mounts") or [])
        ],
        "state": state.get("Status"),
        "health": health,
        "restart_count": item.get("RestartCount"),
        "created": item.get("Created"),
    }


def collect_snapshot(
    *,
    containers: list[str],
    compose_path: Path,
    files: list[Path],
    docker: str | None = None,
    order: list[str] | None = None,
) -> dict:
    docker = docker or which("docker")
    data = {
        "schema": 1,
        "created_at": utcnow(),
        "compose": str(compose_path),
        "compose_sha256": file_meta(compose_path).get("sha256"),
        "files": [file_meta(p) for p in files],
        "containers": {},
        "switch_order": order or [],
        "docker": docker,
    }
    if not docker:
        raise ChainError("docker not found; cannot snapshot containers")
    for name in containers:
        data["containers"][name] = container_snapshot(docker, name)
    return data


def run_snapshot(args) -> int:
    checks = Checks()
    state = default_state_dir(getattr(args, "state_dir", None))
    run_dir = new_run_dir(state, "snapshot")
    out = Path(args.out).expanduser() if args.out else run_dir / "snapshot.json"
    containers = (
        [x.strip() for x in args.containers.split(",") if x.strip()]
        if args.containers
        else list(SERVICE_CONTAINERS.values())
    )
    repo_root = Path(args.repo_root).resolve()
    compose = Path(args.compose)
    if not compose.is_absolute():
        compose = repo_root / compose
    files = []
    for raw in args.file or []:
        p = Path(raw).expanduser()
        files.append(p if p.is_absolute() else repo_root / p)
    try:
        data = collect_snapshot(
            containers=containers,
            compose_path=compose,
            files=files,
            docker=which("docker"),
            order=list(SERVICE_CONTAINERS.keys()),
        )
        write_json(out, data)
        checks.add("snapshot-written", True, str(out))
    except ChainError as exc:
        checks.add("snapshot", False, str(exc))
    return emit(
        "snapshot",
        checks,
        extra={"path": str(out)},
        json_out=args.json,
        report=None,
    )


def verify_snapshot_files(snapshot: dict, repo_root: Path, force: bool = False) -> list[str]:
    drift = []
    for meta in snapshot.get("files") or []:
        path = Path(meta["path"])
        if not path.is_absolute():
            path = repo_root / path
        now = file_meta(path)
        if now.get("sha256") != meta.get("sha256") or now.get("exists") != meta.get("exists"):
            drift.append(f"{path}: {meta.get('sha256')} -> {now.get('sha256')}")
    if drift and not force:
        raise ChainError("snapshot inputs drifted; refusing rollback:\n  " + "\n  ".join(drift))
    return drift
