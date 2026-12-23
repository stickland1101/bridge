#!/usr/bin/python3
"""Fail-first acceptance and boundary tests for session-backup zstd archiving.

Run: python3 deploy/test_session_backups_archive.py

RED before the implementation exists: the module import fails, so the zstd
magic/size checks cannot even run. After the change the same script is GREEN.

Contract under test (deploy/session-backups-archive.py):
  * snapshot trees are stored as content-addressed zstd blobs + one JSON
    manifest per snapshot; identical file content across snapshots is stored
    exactly once (incremental);
  * blobs are real zstd frames (magic 28 b5 2f fd), no gzip archive is
    produced, and the zstd total is smaller than the gzip-6 baseline for the
    same realistic JSONL payload;
  * restore rebuilds files/dirs/symlinks, verifies size+sha256, and is rc 0;
  * gc is the retention exit: count/age/bytes expire manifests, unreferenced
    blobs are deleted only on --apply, newest manifest is never deleted;
  * corrupt blobs and path-traversal manifests are rejected (fail closed).
"""
import gzip
import hashlib
import importlib.util
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
import unittest.mock
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_SCRIPT = _HERE / "session-backups-archive.py"
_RETENTION = _HERE / "session-backups-retention.py"
ZSTD_MAGIC = b"\x28\xb5\x2f\xfd"


def _load(path, name):
    if not path.exists():
        raise FileNotFoundError("module missing: %s" % path)
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _jsonl_payload(seed, rows=1200):
    out = []
    for i in range(rows):
        out.append(json.dumps({
            "type": "message", "id": "%s-%d" % (seed, i),
            "message": {"role": "assistant",
                        "content": "line %d of %s: %s" % (
                            i, seed, "abcdefghij" * ((i % 7) + 1)),
                        "stopReason": "stop"},
        }, sort_keys=True))
    return ("\n".join(out) + "\n").encode()


class SessionBackupsArchiveTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = _load(_SCRIPT, "session_backups_archive")

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.base = Path(self._tmp.name)
        self.src = self.base / "session-backups"
        self.src.mkdir()
        self.arch = self.base / "session-backups-archive"

    def make_snapshot(self, name, files, dirs=(), links=()):
        d = self.src / name
        d.mkdir()
        for rel in dirs:
            (d / rel).mkdir(parents=True)
        for rel, content in files.items():
            p = d / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(content)
        for rel, target in links:
            p = d / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            os.symlink(target, p)
        return d

    def snapshot_tree(self, root):
        out = {}
        for dirpath, dirnames, filenames in os.walk(root):
            dirnames.sort()
            rel_dir = os.path.relpath(dirpath, root)
            if rel_dir != ".":
                out[rel_dir] = ("dir", None)
            for n in sorted(filenames):
                p = Path(dirpath) / n
                rel = os.path.relpath(p, root)
                if p.is_symlink():
                    out[rel] = ("link", os.readlink(p))
                else:
                    out[rel] = ("file", p.read_bytes())
            for n in sorted(dirnames):
                p = Path(dirpath) / n
                if p.is_symlink():
                    out[os.path.relpath(p, root)] = ("link", os.readlink(p))
        return out

    def blobs(self):
        root = self.arch / "blobs"
        return sorted(p for p in root.rglob("*.zst")) if root.exists() else []

    def manifests(self):
        root = self.arch / "snapshots"
        return sorted(root.glob("*.json")) if root.exists() else []

    # --- fail-first: zstd frame, no gzip, smaller than gzip-6 ---------------
    def test_fail_first_zstd_frame_no_gzip_and_smaller_than_gzip(self):
        files = {"sessions/a.jsonl": _jsonl_payload("a"),
                 "sessions/b.jsonl": _jsonl_payload("b", rows=800)}
        snap = self.make_snapshot("20261223-010101", files)
        summary = self.mod.archive_snapshot(str(snap), str(self.arch),
                                           now=1_800_000_000.0)
        self.assertGreater(summary["blobs_new"], 0)
        blobs = self.blobs()
        self.assertEqual(len(blobs), summary["blobs_new"])
        for blob in blobs:
            head = blob.read_bytes()[:4]
            self.assertEqual(head, ZSTD_MAGIC, "not a zstd frame: %s" % blob)
        self.assertEqual(list(self.arch.rglob("*.gz")), [],
                         "archive must not produce gzip files")
        gzip_baseline = sum(len(gzip.compress(c, 6)) for c in files.values())
        zstd_total = sum(p.stat().st_size for p in blobs)
        self.assertLess(zstd_total, gzip_baseline,
                        "zstd=%d gzip=%d" % (zstd_total, gzip_baseline))

    # --- incremental: unchanged content is stored once ---------------------
    def test_incremental_second_snapshot_reuses_existing_blobs(self):
        a = {"one.txt": b"one" * 2000, "two.txt": b"two" * 2000,
             "three.txt": b"three" * 2000}
        s1 = self.make_snapshot("20261223-010101", a)
        first = self.mod.archive_snapshot(str(s1), str(self.arch))
        b = dict(a)
        b["two.txt"] = b"two-changed" * 2000
        b["four.txt"] = b"four" * 2000
        s2 = self.make_snapshot("20261223-020202", b)
        second = self.mod.archive_snapshot(str(s2), str(self.arch))
        self.assertEqual(first["blobs_new"], 3)
        self.assertEqual(second["blobs_new"], 2)       # changed + new only
        self.assertEqual(second["blobs_reused"], 2)    # one/three unchanged
        self.assertEqual(len(self.blobs()), 5)
        reused_digests = {hashlib.sha256(b"one" * 2000).hexdigest(),
                          hashlib.sha256(b"three" * 2000).hexdigest()}
        expected_reused = sum(
            self.arch.joinpath("blobs", d[:2], d + ".zst").stat().st_size
            for d in reused_digests)
        self.assertEqual(second["blob_bytes_reused"], expected_reused)

    # --- restore round trip ------------------------------------------------
    def test_restore_roundtrip_rc0(self):
        files = {"a/b.txt": b"hello" * 100, "top.jsonl": _jsonl_payload("r")}
        snap = self.make_snapshot("20261223-030303", files,
                                  dirs=("empty-dir",),
                                  links=(("link-to-b", "a/b.txt"),))
        os.chmod(snap / "a/b.txt", 0o640)
        original = self.snapshot_tree(snap)
        self.mod.archive_snapshot(str(snap), str(self.arch))
        dest = self.base / "restored"
        rc = self.mod.main(["restore", "--archive-root", str(self.arch),
                            "--snapshot", "20261223-030303",
                            "--dest", str(dest)])
        self.assertEqual(rc, 0)
        self.assertEqual(self.snapshot_tree(dest), original)
        self.assertEqual(os.stat(dest / "a/b.txt").st_mode & 0o777, 0o640)
        self.assertTrue((dest / "empty-dir").is_dir())

    def test_restore_refuses_nonempty_dest_without_force(self):
        snap = self.make_snapshot("20261223-040404", {"x.txt": b"x"})
        self.mod.archive_snapshot(str(snap), str(self.arch))
        dest = self.base / "dest"
        dest.mkdir()
        (dest / "keep.txt").write_text("keep")
        rc = self.mod.main(["restore", "--archive-root", str(self.arch),
                            "--snapshot", "20261223-040404",
                            "--dest", str(dest)])
        self.assertEqual(rc, 2)
        self.assertEqual((dest / "keep.txt").read_text(), "keep")

    # --- retention exit: gc -------------------------------------------------
    def test_gc_retention_exit_dry_run_then_apply(self):
        for i in range(5):
            snap = self.make_snapshot(
                "2026122%d-000000" % i,
                {"f.txt": ("snapshot-%d" % i).encode() * 500})
            self.mod.archive_snapshot(str(snap), str(self.arch),
                                      now=1_800_000_000.0 + i)
        # Age manifests so count/age are deterministic.
        for i, m in enumerate(self.manifests()):
            ts = 1_800_000_000.0 + i
            os.utime(m, (ts, ts))
        dry = self.mod.gc(str(self.arch), max_count=2, apply=False,
                          now=1_800_000_100.0)
        self.assertEqual(dry["would_delete"], 3)
        self.assertEqual(len(self.manifests()), 5)
        before = set(self.blobs())
        applied = self.mod.gc(str(self.arch), max_count=2, apply=True,
                              now=1_800_000_100.0)
        self.assertEqual(applied["deleted"], 3)
        self.assertEqual(len(self.manifests()), 2)
        remaining = set(self.blobs())
        self.assertTrue(remaining)
        self.assertTrue(remaining < before)
        # Every remaining blob is referenced by a remaining manifest.
        referenced = set()
        for m in self.manifests():
            doc = json.loads(m.read_text())
            for e in doc["entries"]:
                if e["type"] == "file":
                    referenced.add(e["blob"])
        self.assertEqual(referenced, {p.name[:-4] for p in remaining})

    def test_gc_never_deletes_newest_even_over_age_and_bytes(self):
        snap = self.make_snapshot("20261223-050505",
                                  {"new.bin": b"n" * 1000})
        self.mod.archive_snapshot(str(snap), str(self.arch))
        m = self.manifests()[0]
        os.utime(m, (1_700_000_000.0, 1_700_000_000.0))
        summary = self.mod.gc(str(self.arch), max_count=1, max_age_hours=1,
                              max_total_bytes=1, apply=True,
                              now=1_800_000_000.0)
        self.assertEqual(summary["deleted"], 0)
        self.assertEqual(len(self.manifests()), 1)

    # --- fail closed --------------------------------------------------------
    def test_corrupt_blob_fails_restore_and_verify(self):
        snap = self.make_snapshot("20261223-060606",
                                  {"x.jsonl": _jsonl_payload("corrupt")})
        self.mod.archive_snapshot(str(snap), str(self.arch))
        blob = self.blobs()[0]
        data = bytearray(blob.read_bytes())
        data[len(data) // 2] ^= 0xFF
        blob.write_bytes(bytes(data))
        dest = self.base / "restored-corrupt"
        with self.assertRaises(Exception):
            self.mod.restore_snapshot(str(self.arch), "20261223-060606",
                                      str(dest))
        rc = self.mod.main(["verify", "--archive-root", str(self.arch)])
        self.assertNotEqual(rc, 0)

    def test_manifest_path_traversal_rejected_on_restore(self):
        snap = self.make_snapshot("20261223-070707", {"ok.txt": b"ok"})
        self.mod.archive_snapshot(str(snap), str(self.arch))
        m = self.manifests()[0]
        doc = json.loads(m.read_text())
        doc["entries"].append({"path": "../escape.txt", "type": "file",
                               "size": 2, "sha256": "0" * 64,
                               "blob": "0" * 64, "mode": 0o644,
                               "mtime_ns": 0})
        m.write_text(json.dumps(doc))
        with self.assertRaises(Exception):
            self.mod.restore_snapshot(str(self.arch), "20261223-070707",
                                      str(self.base / "restored-escape"))
        self.assertFalse((self.base / "escape.txt").exists())

    def test_gc_apply_refuses_corrupt_manifest(self):
        for i in range(2):
            snap = self.make_snapshot("2026122%d-111111" % i,
                                      {"f.txt": ("c%d" % i).encode() * 100})
            self.mod.archive_snapshot(str(snap), str(self.arch))
        manifests = self.manifests()
        manifests[0].write_text("{not json")
        with self.assertRaises(Exception):
            self.mod.gc(str(self.arch), max_count=1, apply=True)
        self.assertEqual(len(self.manifests()), 2)
        self.assertTrue(self.blobs())

    def test_manifest_file_under_symlink_entry_rejected(self):
        snap = self.make_snapshot("20261223-121212", {"real.txt": b"x"})
        self.mod.archive_snapshot(str(snap), str(self.arch))
        m = self.manifests()[0]
        doc = json.loads(m.read_text())
        doc["entries"].append({"path": "link", "type": "symlink",
                               "target": "real.txt", "mtime_ns": 0})
        doc["entries"].append({"path": "link/evil.txt", "type": "file",
                               "size": 1, "sha256": "0" * 64,
                               "blob": "0" * 64, "mode": 0o644,
                               "mtime_ns": 0})
        m.write_text(json.dumps(doc))
        with self.assertRaises(Exception):
            self.mod.restore_snapshot(str(self.arch), "20261223-121212",
                                      str(self.base / "restore-symlink"))
        self.assertFalse((self.base / "restore-symlink" / "link" / "evil.txt")
                         .exists())

    def test_disabled_escape_writes_nothing(self):
        snap = self.make_snapshot("20261223-080808", {"x.txt": b"x"})
        out = self.mod.archive_snapshot(str(snap), str(self.arch),
                                        disabled=True)
        self.assertTrue(out.get("disabled"))
        self.assertFalse(self.arch.exists())
        rc = self.mod.main(["archive", "--snapshot", str(snap),
                            "--archive-root", str(self.arch), "--disabled"])
        self.assertEqual(rc, 0)
        self.assertFalse(self.arch.exists())

    def test_concurrent_archive_same_snapshot_is_safe(self):
        files = {"f%d.jsonl" % i: _jsonl_payload("conc-%d" % i, rows=400)
                 for i in range(4)}
        snap = self.make_snapshot("20261223-131313", files)
        procs = [subprocess.Popen(
            [sys.executable, str(_SCRIPT), "archive", "--snapshot", str(snap),
             "--archive-root", str(self.arch)],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            for _ in range(3)]
        for proc in procs:
            _out, err = proc.communicate(timeout=120)
            self.assertEqual(proc.returncode, 0, err)
        summary = self.mod.verify_archive(str(self.arch))
        self.assertEqual(summary["errors"], [])
        dest = self.base / "concurrent-restored"
        self.mod.restore_snapshot(str(self.arch), "20261223-131313", str(dest))
        self.assertEqual(self.snapshot_tree(dest), self.snapshot_tree(snap))

    def test_cold_start_empty_or_missing_root_is_noop(self):
        summary = self.mod.gc(str(self.arch), max_count=1, apply=True,
                              out=lambda _l: None)
        self.assertEqual(summary["manifests"], 0)
        self.assertEqual(summary["deleted"], 0)
        self.assertFalse(self.arch.exists(), "gc must not create a root")
        self.arch.mkdir()
        summary = self.mod.gc(str(self.arch), max_count=1, apply=True,
                              out=lambda _l: None)
        self.assertEqual((summary["manifests"], summary["deleted"]), (0, 0))
        self.assertEqual(self.mod.main(["ls", "--archive-root",
                                        str(self.arch)]), 0)

    def test_disk_full_during_compress_leaves_no_manifest(self):
        snap = self.make_snapshot("20261223-141414", {"x.txt": b"x" * 1000})
        with unittest.mock.patch.object(
                self.mod, "zstd_compress",
                side_effect=OSError(28, "No space left on device")):
            with self.assertRaises(OSError):
                self.mod.archive_snapshot(str(snap), str(self.arch))
        self.assertEqual(self.manifests(), [])
        self.assertEqual(self.blobs(), [])
        self.assertTrue((snap / "x.txt").is_file())

    # --- CLI smoke ----------------------------------------------------------
    def test_cli_archive_then_restore_smoke(self):
        snap = self.make_snapshot("20261223-090909",
                                  {"nested/f.txt": b"cli-smoke" * 1000})
        proc = subprocess.run(
            [sys.executable, str(_SCRIPT), "archive",
             "--snapshot", str(snap), "--archive-root", str(self.arch)],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        dest = self.base / "cli-restored"
        proc = subprocess.run(
            [sys.executable, str(_SCRIPT), "restore",
             "--archive-root", str(self.arch),
             "--snapshot", "20261223-090909", "--dest", str(dest)],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual((dest / "nested/f.txt").read_bytes(),
                         b"cli-smoke" * 1000)

    # --- integration with the session-backups retention exit ----------------
    def _retention(self):
        return _load(_RETENTION, "session_backups_retention_for_archive")

    def test_retention_archives_before_deleting(self):
        ret = self._retention()
        contents = {}
        for i in range(5):
            name = "20261217-%02d0000" % i
            contents[name] = ("payload-%d" % i).encode() * 300
            self.make_snapshot(name, {"f.txt": contents[name]})
            ts = 1_800_000_000.0 + i
            os.utime(self.src / name, (ts, ts))
        gate = self.src / "SETTLED-SESSIONS-MIGRATED"
        gate.write_text("migrated\n")
        cfg = ret.Config(max_count=3, max_age_hours=24.0,
                         max_total_bytes=1 << 30, warnings=[])
        summary = ret.run(str(self.src), cfg, apply=True, out=lambda _l: None,
                          now=1_800_000_100.0, archive_root=str(self.arch))
        self.assertEqual(summary["deleted"], 2)
        self.assertEqual(summary["archived"], 2)
        self.assertEqual(summary["archive_failed"], 0)
        self.assertEqual(len(self.manifests()), 2)
        for i in range(2):  # oldest two were the deletion candidates
            name = "20261217-%02d0000" % i
            dest = self.base / ("restore-" + name)
            self.mod.restore_snapshot(str(self.arch), name, str(dest))
            self.assertEqual((dest / "f.txt").read_bytes(), contents[name])

    def test_retention_archive_failure_keeps_snapshot(self):
        ret = self._retention()
        for i in range(5):
            name = "20261218-%02d0000" % i
            self.make_snapshot(name, {"f.txt": b"x" * 100})
            ts = 1_800_000_000.0 + i
            os.utime(self.src / name, (ts, ts))
        (self.src / "SETTLED-SESSIONS-MIGRATED").write_text("migrated\n")
        bad_archive = self.base / "archive-is-a-file"
        bad_archive.write_text("not a dir")
        cfg = ret.Config(max_count=3, max_age_hours=24.0,
                         max_total_bytes=1 << 30, warnings=[])
        summary = ret.run(str(self.src), cfg, apply=True, out=lambda _l: None,
                          now=1_800_000_100.0,
                          archive_root=str(bad_archive))
        self.assertEqual(summary["deleted"], 0)
        self.assertEqual(summary["archive_failed"], 2)
        self.assertEqual(len([p for p in self.src.iterdir()
                              if p.is_dir()]), 5)


if __name__ == "__main__":
    unittest.main()
