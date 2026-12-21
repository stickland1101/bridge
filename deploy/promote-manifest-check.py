#!/usr/bin/env python3
"""Lease-side promote manifest check.

Builds the version=1 deploy manifest for the five deployed pieces
(``bridge_image`` / ``acp_remote`` / ``lease_bin`` / ``local_bin`` /
``colab_harness``) from artifacts that are really observable on the host,
optionally compares it with a known-good baseline, and emits one JSON report.

Nothing is guessed: a piece that cannot be observed is recorded as ``UNKNOWN``
with the reason.  Control-plane-only values stay ``UNKNOWN`` on a lease host.
Credential values are never stored or printed; config entries carry only key
name, source and sha256, exactly like ``deploy-manifest.py``.

Exit codes match the rest of the manifest tooling:
0=PASS, 1=FAIL, 2=UNKNOWN.
"""
from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import importlib.util
import json
import os
import socket
import sys
from pathlib import Path

PASS = "PASS"
FAIL = "FAIL"
UNKNOWN = "UNKNOWN"
SCHEMA = "bridge-promote-manifest-check/1"
BASE = Path(__file__).resolve().parent

# Config key names that affect the five-piece deployment.  They are compared
# by name/source/hash only; values never leave the process.  BRIDGE_CRED_TOKEN
# is deliberately absent: it is a rotating credential, not deploy config.
DEFAULT_CONFIG_KEYS = (
    "BRIDGE_MODE",
    "BRIDGE_IMAGE_REF",
    "BRIDGE_ACP_REMOTE_BIN",
    "BRIDGE_LEASE_BIN",
    "BRIDGE_LEASE_VOLUME",
    "BRIDGE_LEASE_VERSION",
    "BRIDGE_LOCAL_BIN",
    "BRIDGE_LOCAL_VERSION",
    "BRIDGE_COLAB_HARNESS_VERSION",
    "COLAB_HARNESS_PATH",
    "BRIDGE_CRED_URL",
    "BRIDGE_CRED_LANE",
    "BRIDGE_CRED_LEASE",
    "BRIDGE_CRED_ID",
    "BRIDGE_CRED_EXPIRES",
    "BRIDGE_CRED_MAX_EXPIRES",
)

COMPONENT_METHODS = {
    "bridge_image": {
        "artifact": "bridge control container image",
        "collect": "container runtime inspect of the image id (sha256); tag is the image ref",
        "lease_side": "only with a container runtime and a local image",
        "unknown_reason": "no container runtime/image on this lease host",
    },
    "acp_remote": {
        "artifact": "acp-remote binary",
        "collect": "sha256(file); version from sidecar, parent version dir, or --version",
        "lease_side": "only when an explicit acp-remote path is supplied",
        "unknown_reason": "acp-remote is a control-plane artifact and no path was supplied",
    },
    "lease_bin": {
        "artifact": "bridge binary from the lease volume",
        "collect": "sha256(file/dir); version from BRIDGE_LEASE_VERSION, sidecar, or --version",
        "lease_side": "yes, when the lease volume path exists",
        "unknown_reason": "lease volume binary path not present",
    },
    "local_bin": {
        "artifact": "~/.local/bin/bridge (or BRIDGE_LOCAL_BIN)",
        "collect": "sha256(file); version from BRIDGE_LOCAL_VERSION, sidecar, or `bridge version`",
        "lease_side": "yes",
        "unknown_reason": "local bridge binary path not present",
    },
    "colab_harness": {
        "artifact": "colab harness file/directory",
        "collect": "sha256(deterministic dir hash or file); tag from BRIDGE_COLAB_HARNESS_VERSION or sidecar",
        "lease_side": "only when an explicit harness path is supplied",
        "unknown_reason": "colab harness path not present on this host",
    },
}

TAG_COMPONENTS = {"bridge_image", "colab_harness"}


def _load_local(name: str, filename: str):
    spec = importlib.util.spec_from_file_location(name, BASE / filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


DM = _load_local("deploy_manifest_promote", "deploy-manifest.py")
MC = _load_local("manifest_compare_promote", "manifest_compare.py")


def now_utc() -> str:
    return dt.datetime.now(dt.timezone.utc).replace(microsecond=0).isoformat().replace(
        "+00:00", "Z")


def _sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def _component_state(name: str, comp: dict) -> str:
    field = "tag" if name in TAG_COMPONENTS else "version"
    value = comp.get(field)
    digest = comp.get("sha256")
    if not value or value == UNKNOWN or not digest or digest == UNKNOWN:
        return UNKNOWN
    return PASS


def _component_summary(manifest: dict) -> dict:
    out = {}
    components = manifest.get("components", {})
    for name in DM.COMPONENT_NAMES:
        comp = components.get(name, {}) if isinstance(components, dict) else {}
        field = "tag" if name in TAG_COMPONENTS else "version"
        state = _component_state(name, comp)
        method = dict(COMPONENT_METHODS[name])
        if state != UNKNOWN:
            method.pop("unknown_reason", None)
        out[name] = {
            "state": state,
            "field": field,
            "value": comp.get(field, UNKNOWN),
            "sha256": comp.get("sha256", UNKNOWN),
            "collection": method,
        }
    return out


def _known_good(baseline_path: str | None) -> dict:
    if not baseline_path:
        return {
            "release_id": UNKNOWN,
            "manifest": UNKNOWN,
            "manifest_sha256": UNKNOWN,
            "status": UNKNOWN,
            "reason": "no --baseline supplied",
        }
    path = Path(baseline_path)
    data, error = MC.load_manifest(str(path))
    release = MC._release_id(data) if data else None
    try:
        digest = _sha256_file(path)
    except OSError:
        digest = UNKNOWN
    status = PASS if release and digest != UNKNOWN else UNKNOWN
    if error:
        reason = error
    elif not release:
        reason = "baseline release_id missing or UNKNOWN"
    elif digest == UNKNOWN:
        reason = "baseline manifest unreadable for hashing"
    else:
        reason = ""
    return {
        "release_id": release or UNKNOWN,
        "manifest": str(path.resolve()),
        "manifest_sha256": digest,
        "status": status,
        "reason": reason,
    }


def _rollback_point(previous_manifest: str | None, created_at: str) -> dict:
    if previous_manifest:
        return DM.build_rollback_point(previous_manifest, created_at)
    return {
        "point_version": 1,
        "captured_at": created_at,
        "previous_manifest": UNKNOWN,
        "previous_manifest_sha256": UNKNOWN,
        "previous_release_id": UNKNOWN,
        "previous_known_good": None,
        "previous_components": {},
        "previous_config_keys": [],
        "status": UNKNOWN,
        "reason": "no --previous-manifest supplied",
    }


def _aggregate(states) -> str:
    states = list(states)
    if FAIL in states:
        return FAIL
    if not states or UNKNOWN in states:
        return UNKNOWN
    return PASS


def _exit_code(status: str) -> int:
    if status == PASS:
        return 0
    if status == FAIL:
        return 1
    return 2


def check(args) -> dict:
    created_at = args.created_at or now_utc()
    config_keys = args.config_key if args.config_key else list(DEFAULT_CONFIG_KEYS)
    manifest = DM.build_manifest(
        release_id=args.release_id,
        created_at=created_at,
        known_good=args.known_good,
        observe_dir=args.observe_dir,
        image_ref=args.image_ref,
        acp_path=args.acp_remote,
        lease_path=args.lease_bin,
        local_path=args.local_bin,
        colab_path=args.colab_harness,
        config_env_files=args.config_env_file,
        config_keys=config_keys,
        previous_manifest=args.previous_manifest,
    )

    if args.baseline:
        current_path = _write_temp_manifest(manifest, args.work_dir)
        try:
            comparison = MC.compare_files(current_path, args.baseline)
        finally:
            try:
                os.unlink(current_path)
            except OSError:
                pass
    else:
        comparison = {
            "status": UNKNOWN,
            "reason": "no --baseline supplied; nothing promoted on UNKNOWN",
            "current_release_id": manifest.get("release_id"),
            "baseline_release_id": None,
            "summary": {PASS: 0, FAIL: 0, UNKNOWN: len(DM.COMPONENT_NAMES)},
            "checks": [],
        }

    known_good = _known_good(args.baseline)
    rollback = _rollback_point(args.previous_manifest, created_at)
    overall = _aggregate([
        comparison.get("status", UNKNOWN),
        known_good.get("status", UNKNOWN),
        rollback.get("status", UNKNOWN),
    ])
    return {
        "schema": SCHEMA,
        "generated_at": now_utc(),
        "host": socket.gethostname(),
        "mode": "lease-side",
        "release_id": manifest.get("release_id"),
        "manifest": manifest,
        "components": _component_summary(manifest),
        "config_diff_key_names": [key["name"] for key in manifest.get("config", {}).get("keys", [])],
        "comparison": comparison,
        "known_good": known_good,
        "rollback_point": rollback,
        "control_plane": {
            "state": UNKNOWN,
            "reason": "control-plane values are not observable from the lease host; not guessed",
        },
        "status": overall,
        "exit_code": _exit_code(overall),
    }


def _write_temp_manifest(manifest: dict, work_dir: str | None) -> str:
    root = Path(work_dir) if work_dir else Path(os.environ.get("TMPDIR", "/tmp"))
    root.mkdir(parents=True, exist_ok=True)
    path = root / f"promote-current-{os.getpid()}.json"
    path.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n",
                    encoding="utf-8")
    return str(path)


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(
        description="Lease-side five-piece promote manifest check (JSON output)")
    parser.add_argument("--release-id", required=True)
    parser.add_argument("--created-at")
    parser.add_argument("--baseline", help="known-good manifest JSON")
    parser.add_argument("--previous-manifest", help="previous manifest for rollback point")
    parser.add_argument("--known-good", help="known-good release id recorded in the manifest")
    parser.add_argument("--observe-dir", help="pre-observed artifact directory")
    parser.add_argument("--image-ref")
    parser.add_argument("--acp-remote")
    parser.add_argument("--lease-bin")
    parser.add_argument("--local-bin")
    parser.add_argument("--colab-harness")
    parser.add_argument("--config-key", action="append", default=None)
    parser.add_argument("--config-env-file", action="append", default=[])
    parser.add_argument("--work-dir", help="directory for the temporary current manifest")
    parser.add_argument("--out", default="-")
    args = parser.parse_args(argv)
    try:
        report = check(args)
    except (ValueError, OSError) as exc:
        sys.stderr.write(f"promote-manifest-check: {exc}\n")
        return 2
    raw = json.dumps(report, ensure_ascii=False, indent=2) + "\n"
    if args.out == "-":
        sys.stdout.write(raw)
    else:
        path = Path(args.out)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(raw, encoding="utf-8")
    return report["exit_code"]


if __name__ == "__main__":
    sys.exit(main())
