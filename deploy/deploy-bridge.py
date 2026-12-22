#!/usr/bin/env python3
"""Formal control-plane deploy script for bridge (11-container lineage).

Reconstructed inside the repo because control-plane ``/tmp/deploy-bridge-*.py``
is volatile and not readable from the pipeline-wiring lease. Source-difference
UNKNOWNs are recorded in reports/pipeline-wiring-20261222.md.

Design:
  * ``--target-sha`` and ``--image-tag`` are explicit parameters; image ref is
    ``<image-repo>:<image-tag>`` (default tag ``sha-<sha[:7]>``).
  * Spec count tolerance is ``10,11`` (default): the current declarative spec
    has 10 default services and 3 profile-gated services; enabling the laneq
    profile makes 11 desired services. An out-of-tolerance spec is a clear
    precondition failure (rc 2), never the old script's opaque ``specs!=10``
    rc 4.
  * ``reconciler-owner`` is always in the plan and is explicitly created when
    its container is missing (``create_missing_owner``).
  * A rollback point is written atomically before any mutation; it records the
    previous image/tag, target, and desired services. ``--rollback-from`` reads
    it back for a dry-run plan or compose rollback.
  * ``--dry-run`` / ``--self-check`` does all validation and prints the plan
    without calling docker or writing the rollback point.
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_SPEC = "deploy/docker/containers.spec.json"
DEFAULT_COMPOSE = "deploy/docker/compose.control.yml"
DEFAULT_ENV_FILE = "deploy/docker/control.env"
DEFAULT_IMAGE_REPO = "bridge-control"
OWNER_SERVICE = "reconciler-owner"
DEFAULT_ALLOWED_COUNTS = "10,11"
DEFAULT_RETENTION_LOG = "/home/collin/.local/state/bridge/disk-retention.log"
DEFAULT_RETENTION_CRON_DIR = "/etc/cron.d"
RETENTION_ACK_ENV = "BRIDGE_DISK_RETENTION_APPLY_ACK"
IMAGE_RETENTION_DISABLED_ENV = "BRIDGE_IMAGE_RETENTION_DISABLED"


class PlanError(Exception):
    """Precondition/validation failure (exit code 2)."""


def utcnow() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_counts(raw: str) -> list[int]:
    out = []
    for part in raw.split(","):
        part = part.strip()
        if not part:
            continue
        try:
            out.append(int(part))
        except ValueError as exc:
            raise PlanError(f"invalid --allowed-spec-counts entry: {part!r}") from exc
    if not out:
        raise PlanError("--allowed-spec-counts must contain at least one integer")
    return sorted(set(out))


def validate_sha(sha: str) -> str:
    s = (sha or "").strip().lower()
    if len(s) < 7 or len(s) > 40 or any(c not in "0123456789abcdef" for c in s):
        raise PlanError("--target-sha must be 7-40 hex characters")
    return s


def load_spec(path: Path) -> dict:
    if not path.is_file():
        raise PlanError(f"container spec not found: {path}")
    try:
        doc = json.loads(path.read_text(encoding="utf-8"))
    except Exception as exc:
        raise PlanError(f"container spec is not valid JSON: {path}: {exc}") from exc
    if not isinstance(doc, dict):
        raise PlanError("container spec must be a JSON object")
    for key in ("default_order", "services"):
        if key not in doc:
            raise PlanError(f"container spec missing {key!r}")
    if not isinstance(doc["default_order"], list) or not isinstance(doc["services"], dict):
        raise PlanError("container spec default_order/services have wrong types")
    return doc



def resolve_deploy_script(repo_root: Path, raw: str) -> Path:
    path = Path(raw).expanduser()
    if path.is_absolute():
        return path.resolve()
    local = repo_root / path
    if local.exists():
        return local.resolve()
    return (ROOT / path).resolve()


def env_file_value(path: Path, key: str) -> str | None:
    """Return the last literal KEY=value from an env file, or None if absent."""
    if not path.is_file():
        return None
    found = None
    try:
        for line in path.read_text(encoding="utf-8").splitlines():
            stripped = line.strip()
            if not stripped or stripped.startswith("#"):
                continue
            if stripped.startswith(key + "="):
                found = stripped.split("=", 1)[1].strip()
    except OSError:
        return None
    return found


def _truthy(raw: str | None) -> bool:
    return (raw or "").strip().lower() in ("1", "true", "yes", "on")


def build_retention_plan(args, repo_root: Path, env_path: Path) -> dict:
    """Resolve the production retention wiring (disk schedule + image prune).

    Mirrors run-control-compose.sh: shell env BRIDGE_DISK_RETENTION_APPLY_ACK
    wins even when explicitly empty (explicit empty means install dry-run
    preview only); otherwise control.env, otherwise policy apply_gate.ack.
    A non-empty ack that disagrees with the policy is a precondition failure
    (rc=2, zero host mutations).
    """
    policy = resolve_deploy_script(repo_root, args.retention_policy)
    if not policy.is_file():
        raise PlanError(f"disk-retention policy not found: {policy}")
    try:
        policy_doc = json.loads(policy.read_text(encoding="utf-8"))
    except Exception as exc:
        raise PlanError(f"disk-retention policy unreadable: {policy}: {exc}") from exc
    policy_ack = str((policy_doc.get("apply_gate") or {}).get("ack") or "")

    if RETENTION_ACK_ENV in os.environ:
        ack = os.environ[RETENTION_ACK_ENV]
        ack_source = "env"
    else:
        env_ack = env_file_value(env_path, RETENTION_ACK_ENV)
        if env_ack is not None:
            ack = env_ack
            ack_source = "env-file"
        else:
            ack = policy_ack
            ack_source = "policy"
    if ack and policy_ack and ack != policy_ack:
        raise PlanError(
            f"{RETENTION_ACK_ENV} does not match policy apply_gate.ack; refusing to wire retention"
        )
    mode = "apply" if ack else "dry-run"

    converge = resolve_deploy_script(repo_root, args.retention_converge_script)
    install = resolve_deploy_script(repo_root, args.retention_install_script)
    image = resolve_deploy_script(repo_root, args.image_retention_script)
    systemd_dir = (args.retention_systemd_dir or "").strip()
    image_disabled = _truthy(os.environ.get(IMAGE_RETENTION_DISABLED_ENV))
    return {
        "policy": {"path": str(policy), "present": policy.is_file()},
        "converge": {"path": str(converge), "present": converge.is_file()},
        "install": {"path": str(install), "present": install.is_file()},
        "mode": mode,
        "ack": ack,
        "ack_source": ack_source,
        "log": str(Path(args.retention_log).expanduser()),
        "cron_dir": str(args.retention_cron_dir),
        "systemd_dir": systemd_dir,
        "heartbeat": str(Path(args.retention_log).expanduser().parent / "disk-retention-heartbeat.json"),
        "image_retention": {
            "path": str(image),
            "present": image.is_file(),
            "mode": "disabled" if image_disabled else "apply",
        },
    }


def build_plan(args) -> dict:
    repo_root = Path(args.repo_root).resolve()
    spec_path = Path(args.spec)
    if not spec_path.is_absolute():
        spec_path = repo_root / spec_path
    compose_path = Path(args.compose)
    if not compose_path.is_absolute():
        compose_path = repo_root / compose_path
    env_path = Path(args.env_file)
    if not env_path.is_absolute():
        env_path = repo_root / env_path

    if not compose_path.is_file():
        raise PlanError(f"compose file not found: {compose_path}")
    spec = load_spec(spec_path)
    default_order = list(spec["default_order"])
    services = spec["services"]
    allowed = parse_counts(args.allowed_spec_counts)
    if len(default_order) not in allowed:
        raise PlanError(
            f"spec default_order count {len(default_order)} is outside tolerance {allowed} "
            f"(spec={spec_path}; accepted counts are intentional, not a hardcoded specs!=10 check)"
        )
    unknown_names = [n for n in default_order if n not in services]
    if unknown_names:
        raise PlanError(f"default_order names missing from services: {unknown_names}")

    profile_names = sorted({
        p for rec in services.values() for p in (rec.get("profiles") or [])
    })
    desired = list(default_order)
    included_profiles = []
    for prof in args.include_profile or []:
        prof = prof.strip()
        if not prof:
            continue
        if prof in services and not services[prof].get("profiles"):
            added = [prof]
        else:
            added = [
                name for name, rec in services.items()
                if prof in (rec.get("profiles") or [])
            ]
        if not added:
            raise PlanError(f"requested profile {prof!r} matches no service (known profiles: {profile_names})")
        included_profiles.append(prof)
        for name in added:
            if name not in desired:
                desired.append(name)
    if len(desired) not in allowed:
        raise PlanError(
            f"desired service count {len(desired)} is outside tolerance {allowed} "
            f"(default={len(default_order)}, profiles={included_profiles})"
        )
    if OWNER_SERVICE not in desired:
        raise PlanError(f"owner service {OWNER_SERVICE!r} must be in the desired service list")

    existing = None
    if args.existing_containers is not None:
        existing = {c.strip() for c in args.existing_containers.split(",") if c.strip()}
    elif args.dry_run or args.self_check:
        if shutil.which("docker"):
            existing = detect_existing_containers()
        else:
            existing = None
    else:
        if not shutil.which("docker"):
            raise PlanError("docker binary not found; refusing to start deploy")
        existing = detect_existing_containers()

    plan_services = []
    create_missing = []
    owner_create_missing = None
    for name in desired:
        rec = services[name]
        cname = rec.get("container_name") or f"bridge-{name}"
        if existing is None:
            state = "unknown"
        elif cname in existing:
            state = "exists"
        else:
            state = "create"
            create_missing.append(cname)
        if name == OWNER_SERVICE:
            owner_create_missing = None if existing is None else state == "create"
        plan_services.append({
            "service": name,
            "container_name": cname,
            "profiles": list(rec.get("profiles") or []),
            "state": state,
        })

    image_tag = (args.image_tag or f"sha-{args.target_sha[:7]}").strip()
    if not image_tag or "/" in image_tag or " " in image_tag:
        raise PlanError("--image-tag must be a non-empty docker tag without spaces or slashes")
    image_ref = f"{args.image_repo}:{image_tag}"

    rollback_path = Path(args.rollback_point).expanduser() if args.rollback_point else (
        Path.home() / ".local" / "state" / "bridge" / "deploy-rollback-point.json"
    )
    previous = None
    if rollback_path.is_file():
        try:
            previous = json.loads(rollback_path.read_text(encoding="utf-8"))
        except Exception:
            previous = {"warning": "existing rollback point is unreadable JSON; not modified in dry-run"}

    plan = {
        "schema": 1,
        "generated_at": utcnow(),
        "dry_run": bool(args.dry_run or args.self_check),
        "action": "deploy",
        "target_sha": args.target_sha,
        "image_tag": image_tag,
        "image_ref": image_ref,
        "repo_root": str(repo_root),
        "spec": {
            "path": str(spec_path),
            "default_order_count": len(default_order),
            "services_count": len(services),
            "desired_count": len(desired),
            "allowed_counts": allowed,
            "included_profiles": included_profiles,
            "known_profiles": profile_names,
            "order": list(spec.get("order") or default_order),
        },
        "compose": str(compose_path),
        "env_file": {"path": str(env_path), "present": env_path.is_file()},
        "retention": build_retention_plan(args, repo_root, env_path),
        "owner": {
            "service": OWNER_SERVICE,
            "container_name": services[OWNER_SERVICE].get("container_name") or "bridge-reconciler-owner",
            "create_missing": owner_create_missing,
            "action": "create-if-missing" if owner_create_missing else (
                "ensure-create-if-missing" if owner_create_missing is None else "keep-existing"
            ),
        },
        "services": plan_services,
        "create_missing_containers": create_missing,
        "rollback_point": {
            "path": str(rollback_path),
            "existing": previous,
        },
        "reconstructed": True,
        "source_difference": "UNKNOWN: control-plane /tmp/deploy-bridge-*.py not readable in lease; rebuilt from repo deploy code",
    }
    if args.rollback_from:
        point = Path(args.rollback_from).expanduser()
        if not point.is_file():
            raise PlanError(f"rollback point not found: {point}")
        try:
            saved = json.loads(point.read_text(encoding="utf-8"))
        except Exception as exc:
            raise PlanError(f"rollback point is unreadable: {exc}") from exc
        prev_ref = saved.get("previous_image_ref") or (saved.get("previous") or {}).get("image_ref")
        if not prev_ref:
            raise PlanError(f"rollback point has no previous_image_ref: {point}")
        plan["action"] = "rollback"
        plan["rollback_from"] = str(point)
        plan["rollback_image_ref"] = prev_ref
        plan["target_sha"] = saved.get("target_sha", "")
        plan["image_ref"] = prev_ref
    return plan


def detect_existing_containers() -> set[str] | None:
    try:
        proc = subprocess.run(
            ["docker", "ps", "-a", "--format", "{{.Names}}"],
            capture_output=True, text=True, timeout=15,
        )
    except Exception:
        return None
    if proc.returncode != 0:
        return None
    return {line.strip() for line in proc.stdout.splitlines() if line.strip()}


def write_json_atomic(path: Path, payload: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=f".{path.name}.", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(payload, fh, ensure_ascii=False, indent=2, sort_keys=True)
            fh.write("\n")
        os.replace(tmp, path)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def run_cmd(argv: list[str], *, env: dict | None = None, cwd: Path | None = None) -> int:
    print("+ " + " ".join(argv), file=sys.stderr, flush=True)
    proc = subprocess.run(argv, env=env, cwd=cwd)
    return proc.returncode


def retention_install_args(plan: dict, action: str) -> list[str]:
    ret = plan["retention"]
    argv = ["bash", ret["install"]["path"], action]
    if ret["mode"] == "apply":
        argv += ["--apply", "--apply-ack", ret["ack"]]
    if ret.get("systemd_dir"):
        argv += ["--systemd-dir", ret["systemd_dir"]]
    else:
        argv += ["--cron-dir", ret["cron_dir"]]
    argv += ["--log", ret["log"]]
    return argv


def run_retention_pre_switch(plan: dict) -> bool:
    ret = plan["retention"]
    for key in ("converge", "install"):
        if not ret[key]["present"]:
            print(f"ERROR: retention {key} script missing: {ret[key]['path']}; "
                  "refusing to deploy without retention wiring", file=sys.stderr)
            return False
    env = os.environ.copy()
    # retention-converge.sh honours RETENTION_CRON_DIR; mirror the installer target.
    env["RETENTION_CRON_DIR"] = ret["cron_dir"]
    rc = run_cmd(["bash", ret["converge"]["path"]], env=env, cwd=Path(plan["repo_root"]))
    if rc != 0:
        print(f"ERROR: retention converge failed rc={rc}; refusing to switch "
              "services without unified retention owner", file=sys.stderr)
        return False
    argv = retention_install_args(plan, "--enable")
    rc = run_cmd(argv, env=env, cwd=Path(plan["repo_root"]))
    if rc != 0:
        print(f"ERROR: disk-retention install failed rc={rc} (mode={ret['mode']}, "
              f"ack_source={ret['ack_source']}); nothing was switched", file=sys.stderr)
        return False
    return True


def run_retention_post_switch(plan: dict) -> bool:
    ret = plan["retention"]
    argv = retention_install_args(plan, "--check")
    if Path(ret["heartbeat"]).is_file():
        argv.append("--require-fresh")
    rc = run_cmd(argv, cwd=Path(plan["repo_root"]))
    if rc != 0:
        print(f"ERROR: disk-retention check failed rc={rc}; deployment is not "
              "complete (no retention files deleted by check)", file=sys.stderr)
        return False
    image = ret["image_retention"]
    if not image["present"]:
        print(f"ERROR: image-retention script missing: {image['path']}; "
              "deployment is not complete", file=sys.stderr)
        return False
    image_argv = [sys.executable, image["path"],
                  "--disabled" if image["mode"] == "disabled" else "--apply"]
    irc = run_cmd(image_argv, cwd=Path(plan["repo_root"]))
    if irc != 0:
        print(f"WARN: image-retention failed rc={irc} (non-fatal; old images kept "
              "for next deploy)", file=sys.stderr)
    return True


def execute_deploy(plan: dict, args) -> int:
    repo_root = Path(plan["repo_root"])
    env_path = Path(plan["env_file"]["path"])
    if not env_path.is_file():
        raise PlanError(f"env file not found for execute: {env_path}")
    if not plan["target_sha"]:
        raise PlanError("target SHA is required for deploy")
    # Validate target SHA exists in the checkout when it is a git repo.
    if (repo_root / ".git").exists():
        proc = subprocess.run(
            ["git", "-C", str(repo_root), "cat-file", "-e", f"{plan['target_sha']}^{{commit}}"],
            capture_output=True, text=True,
        )
        if proc.returncode != 0:
            raise PlanError(f"target SHA {plan['target_sha']} not found in {repo_root}")

    rollback_path = Path(plan["rollback_point"]["path"])
    point = {
        "schema": 1,
        "created_at": utcnow(),
        "target_sha": plan["target_sha"],
        "image_tag": plan["image_tag"],
        "image_ref": plan["image_ref"],
        "previous_image_ref": f"{DEFAULT_IMAGE_REPO}:local",
        "previous": plan["rollback_point"]["existing"],
        "services": [s["service"] for s in plan["services"]],
        "compose": plan["compose"],
        "env_file": str(env_path),
    }
    # Parse BRIDGE_CONTROL_IMAGE from the env file for a truthful rollback ref.
    try:
        for line in env_path.read_text(encoding="utf-8").splitlines():
            line = line.strip()
            if line.startswith("BRIDGE_CONTROL_IMAGE="):
                point["previous_image_ref"] = line.split("=", 1)[1].strip() or point["previous_image_ref"]
    except OSError:
        pass
    write_json_atomic(rollback_path, point)
    print(f"rollback point written: {rollback_path}", file=sys.stderr)
    if not run_retention_pre_switch(plan):
        return 1

    dockerfile = repo_root / "deploy" / "docker" / "Dockerfile"
    if dockerfile.is_file():
        rc = run_cmd([
            "docker", "build", "-f", str(dockerfile), "--target", "control",
            "--build-arg", f"VERSION={plan['image_tag']}",
            "-t", plan["image_ref"], ".",
        ], cwd=repo_root)
        if rc != 0:
            print(f"ERROR: docker build failed rc={rc}; nothing was switched", file=sys.stderr)
            return 1

    env = os.environ.copy()
    env["BRIDGE_CONTROL_IMAGE"] = plan["image_ref"]
    env["BRIDGE_VERSION"] = plan["image_tag"]
    base = ["docker", "compose", "-f", plan["compose"], "--env-file", str(env_path)]
    for svc in plan["services"]:
        rc = run_cmd(base + ["up", "-d", "--no-deps", svc["service"]], env=env, cwd=repo_root)
        if rc != 0:
            print(f"ERROR: service {svc['service']} failed rc={rc}; rollback point: {rollback_path}", file=sys.stderr)
            return 1
    if not run_retention_post_switch(plan):
        return 1
    print(f"deploy complete: {plan['image_ref']} ({len(plan['services'])} services)", file=sys.stderr)
    return 0


def execute_rollback(plan: dict) -> int:
    env_path = Path(plan["env_file"]["path"])
    if not env_path.is_file():
        raise PlanError(f"env file not found for rollback: {env_path}")
    env = os.environ.copy()
    tag = plan["rollback_image_ref"].rsplit(":", 1)[-1]
    env["BRIDGE_CONTROL_IMAGE"] = plan["rollback_image_ref"]
    env["BRIDGE_VERSION"] = tag
    base = ["docker", "compose", "-f", plan["compose"], "--env-file", str(env_path)]
    services = [s["service"] for s in plan["services"]]
    for svc in reversed(services):
        rc = run_cmd(base + ["up", "-d", "--no-deps", svc], env=env, cwd=Path(plan["repo_root"]))
        if rc != 0:
            print(f"ERROR: rollback failed at {svc} rc={rc}", file=sys.stderr)
            return 1
    print(f"rollback complete: {plan['rollback_image_ref']}", file=sys.stderr)
    return 0


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--target-sha", "--sha", dest="target_sha", default="")
    p.add_argument("--image-tag", default="")
    p.add_argument("--image-repo", default=DEFAULT_IMAGE_REPO)
    p.add_argument("--repo-root", default=str(ROOT))
    p.add_argument("--spec", default=DEFAULT_SPEC)
    p.add_argument("--compose", default=DEFAULT_COMPOSE)
    p.add_argument("--env-file", default=DEFAULT_ENV_FILE)
    p.add_argument("--rollback-point", default="")
    p.add_argument("--rollback-from", default="")
    p.add_argument("--allowed-spec-counts", default=DEFAULT_ALLOWED_COUNTS)
    p.add_argument("--include-profile", action="append", default=[],
                   help="enable a profile-gated service (e.g. laneq adds laneq-owner -> 11 desired)")
    p.add_argument("--existing-containers",
                   help="comma-separated live container names (for dry-run/self-check; avoids docker)")
    p.add_argument("--retention-log", default=DEFAULT_RETENTION_LOG)
    p.add_argument("--retention-cron-dir", default=DEFAULT_RETENTION_CRON_DIR)
    p.add_argument("--retention-systemd-dir", default="",
                   help="manage systemd owner units instead of cron (mutually exclusive with cron target)")
    p.add_argument("--retention-policy", default="deploy/disk-retention-policy.json")
    p.add_argument("--retention-converge-script", default="deploy/retention-converge.sh")
    p.add_argument("--retention-install-script", default="deploy/disk-retention-cron/install.sh")
    p.add_argument("--image-retention-script", default="deploy/image-retention.py")
    p.add_argument("--dry-run", "--self-check", dest="dry_run", action="store_true")
    p.add_argument("--json", action="store_true", help="alias: plan is always JSON on stdout in dry-run")
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        if args.rollback_from:
            args.dry_run = args.dry_run or False
        elif not args.target_sha:
            raise PlanError("--target-sha is required unless --rollback-from is used")
        else:
            args.target_sha = validate_sha(args.target_sha)
        args.self_check = bool(args.dry_run)
        plan = build_plan(args)
        if plan["dry_run"]:
            print(json.dumps(plan, ensure_ascii=False, indent=2, sort_keys=True))
            return 0
        print(json.dumps(plan, ensure_ascii=False, sort_keys=True))
        if plan["action"] == "rollback":
            return execute_rollback(plan)
        return execute_deploy(plan, args)
    except PlanError as exc:
        print(f"[deploy-bridge] PRECONDITION FAILED: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
