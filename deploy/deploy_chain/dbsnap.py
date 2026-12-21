"""WAL-consistent SQLite snapshots and offline restore for bridge.db.

The unified database is forward-only: migrations v9/v10 cannot be replayed by
an older binary, and ``bridgedb.Open`` reports ``schema_newer`` instead of
downgrading in place.  A deploy therefore needs a pre-switch snapshot taken
from a live WAL database and a restore path that can put the old database
file back before the old binary starts.

Only metadata (paths, hashes, schema version) is ever printed/recorded here;
database rows are not copied into JSON reports or manifests.
"""

from __future__ import annotations

import json
import os
import shutil
import sqlite3
from datetime import datetime, timezone
from pathlib import Path

from .common import ChainError, ensure_dir, sha256_file, utcnow

DB_SNAPSHOT_SCHEMA = 1
FIVEPIECE_COMPONENTS = (
    "bridge_image",
    "acp_remote",
    "lease_bin",
    "local_bin",
    "colab_harness",
)


def _placeholder_component(name: str) -> dict:
    if name in ("bridge_image", "colab_harness"):
        return {"tag": "UNKNOWN", "sha256": "UNKNOWN"}
    return {"version": "UNKNOWN", "sha256": "UNKNOWN"}


def _readonly_uri(path: Path) -> str:
    return path.resolve().as_uri() + "?mode=ro"


def _db_metadata(path: Path) -> dict:
    conn = sqlite3.connect(_readonly_uri(path), uri=True, timeout=30.0)
    try:
        integrity_rows = conn.execute("PRAGMA integrity_check").fetchall()
        integrity = "; ".join(str(r[0]) for r in integrity_rows) if integrity_rows else "unknown"
        user_version = int(conn.execute("PRAGMA user_version").fetchone()[0])
        journal_mode = str(conn.execute("PRAGMA journal_mode").fetchone()[0])
        has_migrations = conn.execute(
            "SELECT 1 FROM sqlite_master WHERE type='table' AND name='schema_migrations'"
        ).fetchone()
        if has_migrations:
            row = conn.execute("SELECT COALESCE(MAX(version), 0) FROM schema_migrations").fetchone()
            schema_version = int(row[0] or 0)
        else:
            schema_version = 0
        return {
            "integrity": integrity,
            "schema_version": schema_version,
            "user_version": user_version,
            "journal_mode": journal_mode,
        }
    finally:
        conn.close()


def snapshot_sqlite_db(source: Path | str, destination: Path | str) -> dict:
    """Online-backup a live SQLite/WAL database to a standalone file.

    ``sqlite3.Connection.backup`` reads a consistent snapshot, including
    committed frames that are still in ``-wal`` (not yet checkpointed), while
    other writers continue.  The destination is switched to rollback-journal
    mode so restoring it does not require stale ``-wal``/``-shm`` sidecars.
    """
    src = Path(source).expanduser()
    dst = Path(destination).expanduser()
    if not src.is_file():
        raise ChainError(f"database not found: {src}")
    ensure_dir(dst.parent, 0o700)
    tmp = dst.with_name(f".{dst.name}.tmp-{os.getpid()}-{datetime.now(timezone.utc).strftime('%H%M%S%f')}")
    try:
        tmp.unlink(missing_ok=True)
        src_conn = sqlite3.connect(_readonly_uri(src), uri=True, timeout=30.0)
        try:
            src_conn.execute("PRAGMA busy_timeout=30000")
            dst_conn = sqlite3.connect(str(tmp), timeout=30.0)
            try:
                src_conn.backup(dst_conn, pages=-1)
                # A live bridge.db uses WAL.  The backup API copies page 1's
                # journal-mode bytes; switch the snapshot to DELETE so it is a
                # single self-contained file that can be renamed back into use.
                dst_conn.execute("PRAGMA journal_mode=DELETE")
                dst_conn.commit()
            finally:
                dst_conn.close()
        finally:
            src_conn.close()
        meta = _db_metadata(tmp)
        if meta["integrity"] != "ok":
            raise ChainError(f"snapshot integrity_check failed: {meta['integrity']}")
        os.chmod(tmp, 0o600)
        with tmp.open("rb") as fh:
            os.fsync(fh.fileno())
        os.replace(tmp, dst)
        try:
            dst.chmod(0o600)
        except OSError:
            pass
        stat = dst.stat()
        return {
            "schema": DB_SNAPSHOT_SCHEMA,
            "source_path": str(src.resolve()),
            "snapshot_path": str(dst.resolve()),
            "sha256": sha256_file(dst),
            "size": stat.st_size,
            "schema_version": meta["schema_version"],
            "user_version": meta["user_version"],
            "integrity": meta["integrity"],
            "journal_mode": meta["journal_mode"],
            "wal_consistent": True,
            "created_at": utcnow(),
        }
    except Exception:
        tmp.unlink(missing_ok=True)
        raise


def verify_db_snapshot(meta: dict) -> dict:
    """Verify a snapshot file matches its recorded hash/schema/integrity."""
    if not isinstance(meta, dict) or not meta.get("snapshot_path"):
        raise ChainError("db snapshot metadata is missing snapshot_path")
    path = Path(meta["snapshot_path"]).expanduser()
    if not path.is_file():
        raise ChainError(f"db snapshot missing: {path}")
    size = path.stat().st_size
    if meta.get("size") is not None and int(meta["size"]) != size:
        raise ChainError(f"db snapshot size mismatch: recorded={meta.get('size')} actual={size}")
    digest = sha256_file(path)
    if not meta.get("sha256") or digest != meta["sha256"]:
        raise ChainError(
            f"db snapshot sha256 mismatch: recorded={meta.get('sha256')} actual={digest}"
        )
    info = _db_metadata(path)
    if info["integrity"] != "ok":
        raise ChainError(f"db snapshot integrity_check failed: {info['integrity']}")
    if meta.get("schema_version") is not None and info["schema_version"] != int(meta["schema_version"]):
        raise ChainError(
            "db snapshot schema_version mismatch: "
            f"recorded={meta['schema_version']} actual={info['schema_version']}"
        )
    return {
        "path": str(path.resolve()),
        "sha256": digest,
        "size": size,
        "schema_version": info["schema_version"],
        "integrity": info["integrity"],
    }


def _manifest_with_fivepiece(manifest: dict) -> dict:
    if not isinstance(manifest, dict):
        raise ChainError("manifest must be a JSON object")
    components = manifest.get("components")
    if not isinstance(components, dict):
        components = {}
    for name in FIVEPIECE_COMPONENTS:
        if name not in components:
            components[name] = _placeholder_component(name)
    manifest["components"] = components
    if "known_good" not in manifest:
        manifest["known_good"] = None
    if not isinstance(manifest.get("rollback"), dict):
        manifest["rollback"] = {}
    return manifest


def load_manifest_context(manifest_path: Path | str) -> dict:
    path = Path(manifest_path).expanduser()
    try:
        manifest = json.loads(path.read_text())
    except FileNotFoundError as exc:
        raise ChainError(f"manifest not found: {path}") from exc
    except json.JSONDecodeError as exc:
        raise ChainError(f"invalid manifest JSON {path}: {exc}") from exc
    manifest = _manifest_with_fivepiece(manifest)
    return {
        "source": str(path.resolve()),
        "release_id": manifest.get("release_id"),
        "known_good": manifest.get("known_good"),
        "components": manifest.get("components"),
        "fivepiece_keys": list(FIVEPIECE_COMPONENTS),
        "config_keys": len((manifest.get("config") or {}).get("keys") or []),
        "rollback": manifest.get("rollback"),
    }


def write_rollback_manifest(
    manifest_path: Path | str,
    db_meta: dict,
    out_path: Path | str,
) -> dict:
    """Copy a candidate manifest preserving known_good + five components and
    recording the DB snapshot under rollback.db_snapshot."""
    src = Path(manifest_path).expanduser()
    out = Path(out_path).expanduser()
    try:
        manifest = json.loads(src.read_text())
    except FileNotFoundError as exc:
        raise ChainError(f"manifest not found: {src}") from exc
    except json.JSONDecodeError as exc:
        raise ChainError(f"invalid manifest JSON {src}: {exc}") from exc
    manifest = _manifest_with_fivepiece(manifest)
    before_known_good = manifest.get("known_good")
    before_components = json.loads(json.dumps(manifest.get("components")))
    rollback = manifest.setdefault("rollback", {})
    rollback["db_snapshot"] = {
        "snapshot_path": db_meta["snapshot_path"],
        "sha256": db_meta["sha256"],
        "size": db_meta["size"],
        "schema_version": db_meta["schema_version"],
        "integrity": db_meta["integrity"],
        "created_at": db_meta["created_at"],
    }
    # Assert the safety contract before writing: this helper only adds the DB
    # snapshot pointer; it must not rewrite known_good or the five components.
    if manifest.get("known_good") != before_known_good:
        raise ChainError("refusing to write manifest: known_good changed")
    if manifest.get("components") != before_components:
        raise ChainError("refusing to write manifest: fivepiece components changed")
    ensure_dir(out.parent, 0o700)
    mode = 0o600
    if out.exists():
        mode = out.stat().st_mode & 0o777
    tmp = out.with_name(f".{out.name}.tmp-{os.getpid()}")
    tmp.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n")
    tmp.chmod(mode)
    tmp.replace(out)
    return {
        "source": str(src.resolve()),
        "path": str(out.resolve()),
        "known_good": manifest.get("known_good"),
        "fivepiece_keys": list(FIVEPIECE_COMPONENTS),
        "db_snapshot": rollback["db_snapshot"],
    }


def write_db_snapshot_meta(path: Path | str, meta: dict) -> Path:
    out = Path(path).expanduser()
    ensure_dir(out.parent, 0o700)
    tmp = out.with_name(f".{out.name}.tmp-{os.getpid()}")
    tmp.write_text(json.dumps(meta, ensure_ascii=False, indent=2, sort_keys=True) + "\n")
    tmp.chmod(0o600)
    tmp.replace(out)
    return out


def read_db_snapshot_meta(path: Path | str) -> dict:
    src = Path(path).expanduser()
    try:
        data = json.loads(src.read_text())
    except FileNotFoundError as exc:
        raise ChainError(f"db snapshot metadata not found: {src}") from exc
    except json.JSONDecodeError as exc:
        raise ChainError(f"invalid db snapshot metadata {src}: {exc}") from exc
    if isinstance(data, dict) and isinstance(data.get("db_snapshot"), dict):
        return data["db_snapshot"]
    if isinstance(data, dict) and data.get("snapshot_path"):
        return data
    raise ChainError(f"{src} does not contain db_snapshot metadata")


def _check_writer_lock(target: Path) -> None:
    lock_path = Path(str(target) + ".writer.lock")
    if not lock_path.exists():
        return
    try:
        import fcntl

        with lock_path.open("r+b") as fh:
            try:
                fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            except OSError as exc:
                raise ChainError(
                    f"database writer lock is active ({lock_path}); stop the writer before restore"
                ) from exc
            finally:
                try:
                    fcntl.flock(fh.fileno(), fcntl.LOCK_UN)
                except OSError:
                    pass
    except FileNotFoundError:
        return


def restore_db_snapshot(
    meta: dict,
    target_path: Path | str | None = None,
    *,
    execute: bool = False,
    force: bool = False,
) -> dict:
    """Restore a snapshot atomically after moving the current DB + sidecars aside."""
    verified = verify_db_snapshot(meta)
    target = Path(target_path or meta.get("source_path") or "").expanduser()
    if not str(target):
        raise ChainError("restore target database path is required")
    result = {
        "dry_run": not execute,
        "target_path": str(target.resolve()) if target.exists() else str(target),
        "snapshot_path": verified["path"],
        "sha256": verified["sha256"],
        "schema_version": verified["schema_version"],
        "integrity": verified["integrity"],
        "force": bool(force),
    }
    if not execute:
        result["would_restore"] = True
        return result
    ensure_dir(target.parent, 0o700)
    _check_writer_lock(target)
    source = Path(verified["path"])
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    tmp = target.with_name(f".{target.name}.restore-{os.getpid()}-{stamp}")
    backup = target.with_name(f"{target.name}.pre-restore-{stamp}-{os.getpid()}")
    try:
        shutil.copyfile(source, tmp)
        os.chmod(tmp, 0o600)
        with tmp.open("rb") as fh:
            os.fsync(fh.fileno())
        if sha256_file(tmp) != verified["sha256"]:
            raise ChainError("copied restore file sha256 mismatch")
        moved = []
        if target.exists():
            os.replace(target, backup)
            moved.append(str(backup))
        for suffix in ("-wal", "-shm"):
            sidecar = Path(str(target) + suffix)
            if sidecar.exists():
                sidecar_backup = Path(str(backup) + suffix)
                os.replace(sidecar, sidecar_backup)
                moved.append(str(sidecar_backup))
        os.replace(tmp, target)
        try:
            target.chmod(0o600)
        except OSError:
            pass
        check = _db_metadata(target)
        if check["integrity"] != "ok":
            raise ChainError(f"restored database integrity_check failed: {check['integrity']}")
        if check["schema_version"] != verified["schema_version"]:
            raise ChainError(
                "restored database schema mismatch: "
                f"want={verified['schema_version']} got={check['schema_version']}"
            )
        result.update(
            {
                "restored": True,
                "restored_sha256": sha256_file(target),
                "restored_schema_version": check["schema_version"],
                "restored_integrity": check["integrity"],
                "pre_restore_path": str(backup) if target.exists() and moved else None,
                "moved_aside": moved,
            }
        )
        return result
    except Exception:
        tmp.unlink(missing_ok=True)
        raise


def rollback_manifest_context_update(meta: dict, manifest_ctx: dict | None) -> dict:
    """Compact metadata embedded in switch snapshots; preserves manifest context."""
    out = {"schema": DB_SNAPSHOT_SCHEMA, "snapshot": meta}
    if manifest_ctx:
        out["manifest_context"] = manifest_ctx
    return out


def snapshot_record(source: Path | str, destination: Path | str) -> dict:
    """Snapshot source -> destination and return self-contained metadata."""
    return snapshot_sqlite_db(source, destination)
