#!/usr/bin/env python3
"""Pre-deploy bridge.db snapshot / rollback command.

Examples:
  python3 deploy/db-snapshot.py snapshot --db /path/bridge.db \
    --out /path/snapshots/bridge.db.snapshot \
    --manifest reports/candidate-manifest.json \
    --manifest-out /path/snapshots/rollback-manifest.json

  python3 deploy/db-snapshot.py restore --meta /path/snapshots/bridge.db.snapshot.json \
    --db /path/bridge.db --execute --yes
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

DEPLOY_DIR = Path(__file__).resolve().parent
if str(DEPLOY_DIR) not in sys.path:
    sys.path.insert(0, str(DEPLOY_DIR))

from deploy_chain.common import ChainError, utcnow  # noqa: E402
from deploy_chain.dbsnap import (  # noqa: E402
    load_manifest_context,
    read_db_snapshot_meta,
    restore_db_snapshot,
    snapshot_sqlite_db,
    write_db_snapshot_meta,
    write_rollback_manifest,
)


def cmd_snapshot(args) -> int:
    meta = snapshot_sqlite_db(args.db, args.out)
    manifest_ctx = load_manifest_context(args.manifest) if args.manifest else None
    if manifest_ctx:
        meta["manifest_context"] = manifest_ctx
    if args.manifest_out:
        if not args.manifest:
            raise ChainError("--manifest-out requires --manifest")
        meta["rollback_manifest"] = write_rollback_manifest(args.manifest, meta, args.manifest_out)
    meta["meta_path"] = str(write_db_snapshot_meta(args.meta or (str(args.out) + ".json"), meta))
    out = {"status": "PASS", "command": "db-snapshot", "time": utcnow(), "db_snapshot": meta}
    if args.json:
        print(json.dumps(out, ensure_ascii=False, indent=2, sort_keys=True))
    else:
        print(
            f"DB_SNAPSHOT_OK schema_version={meta['schema_version']} integrity={meta['integrity']} "
            f"sha256={meta['sha256']} path={meta['snapshot_path']} meta={meta['meta_path']}"
        )
        if meta.get("rollback_manifest"):
            print(f"ROLLBACK_MANIFEST_OK path={meta['rollback_manifest']['path']}")
    return 0


def cmd_restore(args) -> int:
    meta = read_db_snapshot_meta(args.meta)
    if args.execute and not args.yes:
        raise ChainError("restore --execute requires --yes in non-interactive mode")
    rec = restore_db_snapshot(
        meta,
        args.db or meta.get("source_path"),
        execute=bool(args.execute),
        force=bool(args.force),
    )
    status = "PASS" if rec.get("restored") or rec.get("dry_run") else "FAIL"
    out = {"status": status, "command": "db-rollback", "time": utcnow(), "rollback": rec}
    if args.json:
        print(json.dumps(out, ensure_ascii=False, indent=2, sort_keys=True))
    else:
        if rec.get("dry_run"):
            print(
                f"DB_ROLLBACK_DRY_RUN status=PASS target={rec['target_path']} "
                f"snapshot={rec['snapshot_path']} schema={rec['schema_version']} sha256={rec['sha256']}"
            )
        else:
            print(
                f"DB_ROLLBACK_OK status=PASS target={rec['target_path']} "
                f"schema_version={rec['restored_schema_version']} "
                f"integrity={rec['restored_integrity']} sha256={rec['restored_sha256']} "
                f"pre_restore={rec.get('pre_restore_path')}"
            )
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="WAL-consistent bridge.db snapshot/rollback")
    sub = parser.add_subparsers(dest="command", required=True)

    snap = sub.add_parser("snapshot", help="online WAL-consistent snapshot")
    snap.add_argument("--db", required=True, help="source bridge.db")
    snap.add_argument("--out", required=True, help="destination snapshot file")
    snap.add_argument("--meta", help="metadata JSON path (default: <out>.json)")
    snap.add_argument("--manifest", help="candidate manifest (preserved for context)")
    snap.add_argument("--manifest-out", help="write manifest copy with rollback.db_snapshot")
    snap.add_argument("--json", action="store_true")
    snap.set_defaults(func=cmd_snapshot)

    rb = sub.add_parser("restore", aliases=["rollback"], help="restore DB snapshot")
    rb.add_argument("--meta", required=True, help="snapshot metadata JSON")
    rb.add_argument("--db", help="target bridge.db (default: source_path in metadata)")
    rb.add_argument("--execute", action="store_true", help="actually replace the DB file")
    rb.add_argument("--yes", action="store_true", help="confirm --execute")
    rb.add_argument("--force", action="store_true", help="accepted for operator parity")
    rb.add_argument("--json", action="store_true")
    rb.set_defaults(func=cmd_restore)
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return args.func(args)
    except ChainError as exc:
        print(f"[db-snapshot] ERROR: {exc}", file=sys.stderr)
        return 2
    except Exception as exc:  # noqa: BLE001 - CLI must fail closed with a clean code
        print(f"[db-snapshot] ERROR: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
