"""Regression tests for WAL-consistent DB snapshots and rollback wiring."""

from __future__ import annotations

import contextlib
import io
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

DEPLOY_DIR = Path(__file__).resolve().parent
if str(DEPLOY_DIR) not in sys.path:
    sys.path.insert(0, str(DEPLOY_DIR))

from deploy_chain.common import ChainError  # noqa: E402
from deploy_chain.dbsnap import (  # noqa: E402
    FIVEPIECE_COMPONENTS,
    read_db_snapshot_meta,
    restore_db_snapshot,
    snapshot_sqlite_db,
    verify_db_snapshot,
    write_db_snapshot_meta,
    write_rollback_manifest,
)
from deploy_chain.snapshot import collect_snapshot  # noqa: E402
from deploy_chain.switch import rollback_containers  # noqa: E402


def make_db(path: Path, version: int, *, wal: bool = True, marker: str | None = None) -> sqlite3.Connection:
    conn = sqlite3.connect(path)
    if wal:
        conn.execute("PRAGMA journal_mode=WAL")
        conn.execute("PRAGMA wal_autocheckpoint=0")
    conn.execute(
        "CREATE TABLE IF NOT EXISTS schema_migrations("
        "version INTEGER PRIMARY KEY, name TEXT, checksum TEXT, applied_at INTEGER, applied_by TEXT)"
    )
    conn.execute("CREATE TABLE IF NOT EXISTS fixture_marker(value TEXT)")
    conn.execute(
        "INSERT OR REPLACE INTO schema_migrations VALUES(?, ?, ?, 1, 'fixture')",
        (version, f"v{version}", f"sum{version}"),
    )
    if marker is not None:
        conn.execute("INSERT INTO fixture_marker VALUES(?)", (marker,))
    conn.commit()
    return conn


class DbSnapshotTest(unittest.TestCase):
    def test_wal_snapshot_captures_uncheckpointed_frames_and_restore(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            db = tmp / "bridge.db"
            writer = make_db(db, 8, marker="in-wal-not-checkpointed")
            wal = Path(str(db) + "-wal")
            self.assertTrue(wal.exists())
            self.assertGreater(wal.stat().st_size, 0)
            snap_path = tmp / "snapshots" / "bridge.db.snapshot"
            meta = snapshot_sqlite_db(db, snap_path)
            self.assertEqual(meta["schema_version"], 8)
            self.assertEqual(meta["integrity"], "ok")
            self.assertEqual(meta["journal_mode"], "delete")
            self.assertTrue(meta["wal_consistent"])
            self.assertTrue(snap_path.exists())
            self.assertEqual(snap_path.stat().st_mode & 0o777, 0o600)

            # Simulate beta forward-only migration to v10 while source remains WAL.
            writer.execute("CREATE TABLE v10_only(x TEXT)")
            writer.execute("INSERT INTO schema_migrations VALUES(10, 'v10', 'sum10', 2, 'beta')")
            writer.commit()
            writer.close()
            self.assertNotEqual(verify_db_snapshot(meta)["schema_version"], 10)
            self.assertEqual(verify_db_snapshot(meta)["schema_version"], 8)

            rec = restore_db_snapshot(meta, db, execute=False)
            self.assertTrue(rec["dry_run"])
            self.assertEqual(rec["schema_version"], 8)
            rec = restore_db_snapshot(meta, db, execute=True)
            self.assertTrue(rec["restored"])
            self.assertEqual(rec["restored_schema_version"], 8)
            self.assertEqual(rec["restored_integrity"], "ok")
            self.assertTrue(Path(rec["pre_restore_path"]).exists())

            conn = sqlite3.connect(db)
            try:
                self.assertEqual(conn.execute("SELECT value FROM fixture_marker").fetchall(), [("in-wal-not-checkpointed",)])
                self.assertEqual(conn.execute("SELECT MAX(version) FROM schema_migrations").fetchone()[0], 8)
                self.assertIsNone(
                    conn.execute("SELECT name FROM sqlite_master WHERE name='v10_only'").fetchone()
                )
            finally:
                conn.close()
            self.assertFalse(Path(str(db) + "-wal").exists())
            self.assertFalse(Path(str(db) + "-shm").exists())

    def test_restore_fails_closed_on_hash_mismatch_and_writer_lock(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            db = tmp / "bridge.db"
            writer = make_db(db, 8, marker="m")
            writer.close()
            meta = snapshot_sqlite_db(db, tmp / "snap.db")
            Path(meta["snapshot_path"]).write_bytes(b"corrupt")
            with self.assertRaisesRegex(ChainError, "mismatch"):
                verify_db_snapshot(meta)
            with self.assertRaisesRegex(ChainError, "mismatch"):
                restore_db_snapshot(meta, db, execute=True)

            meta2 = snapshot_sqlite_db(db, tmp / "snap2.db")
            lock = Path(str(db) + ".writer.lock")
            import fcntl

            fh = lock.open("w+b")
            fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            try:
                with self.assertRaisesRegex(ChainError, "writer lock is active"):
                    restore_db_snapshot(meta2, db, execute=True)
            finally:
                fcntl.flock(fh.fileno(), fcntl.LOCK_UN)
                fh.close()

    def test_manifest_preserves_known_good_and_fivepiece_placeholders(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            db = tmp / "bridge.db"
            writer = make_db(db, 8)
            writer.close()
            components = {
                "bridge_image": {"tag": "UNKNOWN", "sha256": "UNKNOWN"},
                "acp_remote": {"version": "UNKNOWN", "sha256": "UNKNOWN"},
                "lease_bin": {"version": "UNKNOWN", "sha256": "UNKNOWN"},
                "local_bin": {"version": "UNKNOWN", "sha256": "UNKNOWN"},
                "colab_harness": {"tag": "UNKNOWN", "sha256": "UNKNOWN"},
            }
            manifest = {
                "schema_version": 1,
                "release_id": "rel-candidate",
                "created_at": "2026-12-21T00:00:00Z",
                "components": components,
                "known_good": "rel-known-good-prev",
                "rollback": {"previous_release_id": "rel-known-good-prev"},
            }
            mpath = tmp / "manifest.json"
            mpath.write_text(json.dumps(manifest))
            snap = snapshot_sqlite_db(db, tmp / "snap.db")
            out = write_rollback_manifest(mpath, snap, tmp / "rollback-manifest.json")
            self.assertEqual(out["known_good"], "rel-known-good-prev")
            self.assertEqual(out["fivepiece_keys"], list(FIVEPIECE_COMPONENTS))
            written = json.loads((tmp / "rollback-manifest.json").read_text())
            self.assertEqual(written["known_good"], "rel-known-good-prev")
            self.assertEqual(written["components"], components)
            self.assertEqual(written["rollback"]["previous_release_id"], "rel-known-good-prev")
            self.assertEqual(written["rollback"]["db_snapshot"]["sha256"], snap["sha256"])

    def test_collect_snapshot_with_db_and_manifest(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            fake = tmp / "docker"
            fake.write_text(
                "#!/bin/sh\n"
                "cat <<'JSON'\n"
                '[{"Id":"abc","Image":"sha256:111","Config":{"Image":"bridge-control:old",'
                '"User":"1000:1000","Env":["BRIDGE_CRED_TOKEN=cbt_do_not_leak"],'
                '"Labels":{},"Entrypoint":["/x"],"Cmd":["y"]},'
                '"Mounts":[],"State":{"Status":"running","Health":{"Status":"healthy"}},'
                '"RestartCount":0,"RepoDigests":[],"Created":"now"}]\n'
                "JSON\n"
            )
            fake.chmod(0o755)
            db = tmp / "bridge.db"
            writer = make_db(db, 9, marker="x")
            writer.close()
            compose = tmp / "compose.control.yml"
            compose.write_text("services: {}\n")
            manifest = {
                "schema_version": 1,
                "release_id": "rel-c",
                "created_at": "2026-12-21T00:00:00Z",
                "components": {},
                "known_good": None,
                "rollback": {},
            }
            mpath = tmp / "candidate.json"
            mpath.write_text(json.dumps(manifest))
            data = collect_snapshot(
                containers=["bridge-relay"],
                compose_path=compose,
                files=[compose],
                docker=str(fake),
                order=["relay"],
                db_path=db,
                db_snapshot_path=tmp / "snap.db",
                manifest_path=mpath,
                manifest_out=tmp / "rollback.json",
            )
            self.assertEqual(data["db_snapshot"]["schema_version"], 9)
            self.assertEqual(data["db_snapshot"]["manifest_context"]["known_good"], None)
            rendered = json.dumps(data)
            self.assertNotIn("cbt_do_not_leak", rendered)
            out = json.loads((tmp / "rollback.json").read_text())
            self.assertEqual(set(out["components"]), set(FIVEPIECE_COMPONENTS))
            self.assertEqual(out["rollback"]["db_snapshot"]["schema_version"], 9)

    def test_deploy_chain_snapshot_orders_only_requested_containers(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            fake = tmp / "docker"
            fake.write_text(
                "#!/bin/sh\n"
                "cat <<'JSON'\n"
                '[{"Id":"abc","Image":"sha256:111","Config":{"Image":"bridge-control:old",'
                '"User":"1000:1000","Env":[],"Labels":{},"Entrypoint":["/x"],"Cmd":["y"]},'
                '"Mounts":[],"State":{"Status":"running","Health":{"Status":"healthy"}},'
                '"RestartCount":0,"RepoDigests":[],"Created":"now"}]\n'
                "JSON\n"
            )
            fake.chmod(0o755)
            compose = tmp / "compose.control.yml"
            compose.write_text("services: {}\n")
            db = tmp / "bridge.db"
            make_db(db, 8).close()
            out_path = tmp / "snapshot.json"
            env = os.environ.copy()
            env["PATH"] = f"{tmp}:{env['PATH']}"
            proc = subprocess.run(
                [
                    sys.executable,
                    str(DEPLOY_DIR / "deploy-chain.py"),
                    "snapshot",
                    "--repo-root",
                    str(tmp),
                    "--compose",
                    "compose.control.yml",
                    "--containers",
                    "bridge-relay",
                    "--file",
                    "compose.control.yml",
                    "--db",
                    str(db),
                    "--out",
                    str(out_path),
                    "--json",
                ],
                text=True,
                capture_output=True,
                env=env,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            payload = json.loads(out_path.read_text())
            self.assertEqual(payload["switch_order"], ["relay"])
            self.assertEqual(payload["db_snapshot"]["schema_version"], 8)

    def test_rollback_containers_restores_db_before_old_containers_start(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            db = tmp / "bridge.db"
            writer = make_db(db, 8, marker="old-v8")
            writer.close()
            snap = snapshot_sqlite_db(db, tmp / "bridge.db.snapshot")
            # Simulate beta migration to v10 after snapshot.
            upgrade = make_db(db, 10, wal=False)
            upgrade.execute("CREATE TABLE v10_only(x)")
            upgrade.close()
            meta_path = write_db_snapshot_meta(tmp / "snap.json", snap)
            loaded = read_db_snapshot_meta(meta_path)

            log = tmp / "docker.log"
            fake = tmp / "docker"
            fake.write_text(
                "#!/bin/sh\n"
                f"printf '%s\\n' \"$*\" >> {log}\n"
                "if [ \"$1\" = inspect ]; then echo healthy; fi\n"
                "exit 0\n"
            )
            fake.chmod(0o755)
            snapshot = {
                "schema": 1,
                "files": [],
                "containers": {
                    "bridge-relay": {"exists": True, "config_image": "bridge-control:old-relay"},
                    "bridge-dash": {"exists": True, "config_image": "bridge-control:old-dash"},
                },
                "db_snapshot": loaded,
            }
            compose = tmp / "compose.control.yml"
            compose.write_text("services: {}\n")
            env = tmp / "control.env"
            env.write_text("X=1\n")
            buf = io.StringIO()
            with mock.patch.dict(os.environ, {"PATH": f"{tmp}:{os.environ['PATH']}"}):
                with contextlib.redirect_stdout(buf):
                    rollback_containers(
                        snapshot,
                        ["relay", "dash"],
                        repo_root=tmp,
                        compose=compose,
                        control_env=env,
                        execute=True,
                        health_timeout=5,
                    )
            out = buf.getvalue()
            self.assertIn("DB_ROLLBACK_OK", out)
            self.assertIn("schema_version=8", out)
            lines = [line for line in log.read_text().splitlines() if line.strip()]
            stop_idx = next(i for i, line in enumerate(lines) if " stop " in line)
            up_indices = [i for i, line in enumerate(lines) if " up " in line]
            self.assertTrue(up_indices)
            self.assertLess(stop_idx, min(up_indices))
            # Reverse order: dash is recreated before relay.
            self.assertLess(
                next(i for i, line in enumerate(lines) if " up " in line and line.endswith(" dash")),
                next(i for i, line in enumerate(lines) if " up " in line and line.endswith(" relay")),
            )
            conn = sqlite3.connect(db)
            try:
                self.assertEqual(conn.execute("SELECT MAX(version) FROM schema_migrations").fetchone()[0], 8)
                self.assertIsNone(
                    conn.execute("SELECT name FROM sqlite_master WHERE name='v10_only'").fetchone()
                )
            finally:
                conn.close()

    def test_cli_snapshot_and_rollback_json(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            db = tmp / "bridge.db"
            writer = make_db(db, 8, marker="cli")
            writer.close()
            out = subprocess.run(
                [
                    sys.executable,
                    str(DEPLOY_DIR / "db-snapshot.py"),
                    "snapshot",
                    "--db",
                    str(db),
                    "--out",
                    str(tmp / "snap.db"),
                    "--json",
                ],
                text=True,
                capture_output=True,
                check=False,
            )
            self.assertEqual(out.returncode, 0, out.stderr)
            payload = json.loads(out.stdout)
            self.assertEqual(payload["status"], "PASS")
            self.assertEqual(payload["db_snapshot"]["schema_version"], 8)
            meta_path = payload["db_snapshot"]["meta_path"]
            upgrade = make_db(db, 10, wal=False)
            upgrade.close()
            dry = subprocess.run(
                [
                    sys.executable,
                    str(DEPLOY_DIR / "db-snapshot.py"),
                    "restore",
                    "--meta",
                    meta_path,
                    "--db",
                    str(db),
                    "--json",
                ],
                text=True,
                capture_output=True,
                check=False,
            )
            self.assertEqual(dry.returncode, 0, dry.stderr)
            self.assertTrue(json.loads(dry.stdout)["rollback"]["dry_run"])
            denied = subprocess.run(
                [
                    sys.executable,
                    str(DEPLOY_DIR / "db-snapshot.py"),
                    "restore",
                    "--meta",
                    meta_path,
                    "--db",
                    str(db),
                    "--execute",
                ],
                text=True,
                capture_output=True,
                check=False,
            )
            self.assertEqual(denied.returncode, 2)
            self.assertIn("requires --yes", denied.stderr)
            done = subprocess.run(
                [
                    sys.executable,
                    str(DEPLOY_DIR / "db-snapshot.py"),
                    "restore",
                    "--meta",
                    meta_path,
                    "--db",
                    str(db),
                    "--execute",
                    "--yes",
                    "--json",
                ],
                text=True,
                capture_output=True,
                check=False,
            )
            self.assertEqual(done.returncode, 0, done.stderr)
            payload = json.loads(done.stdout)
            self.assertEqual(payload["rollback"]["restored_schema_version"], 8)


if __name__ == "__main__":
    unittest.main()
