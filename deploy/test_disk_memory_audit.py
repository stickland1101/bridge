#!/usr/bin/python3
"""FAIL_TO_PASS fixture tests for deploy/disk_memory_audit.py.

Run: python3 deploy/test_disk_memory_audit.py
"""
import contextlib
import importlib.util
import io
import json
import os
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(HERE)
FIXTURES = os.path.join(REPO, "tests", "fixtures", "disk-memory-audit")
SCRIPT = os.path.join(HERE, "disk_memory_audit.py")

SPEC = importlib.util.spec_from_file_location("disk_memory_audit", SCRIPT)
AUDIT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(AUDIT)


def _write_file(path, size, fill=b"x"):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as fh:
        remaining = size
        while remaining > 0:
            chunk = fill * min(1024, remaining)
            fh.write(chunk)
            remaining -= len(chunk)


class DiskMemoryAuditFixtureTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="test-disk-audit-")
        self.root = os.path.join(self.tmp.name, "fs")
        self.home = os.path.join(self.root, "home", "collin")
        self.var = os.path.join(self.root, "var")
        # Fixture tree with protected paths (~/.local, ~/.codeg, .disk-reserve).
        _write_file(os.path.join(self.home, ".codeg", "sessions", "a.bin"), 9000)
        _write_file(os.path.join(self.home, ".codeg", "state", "b.bin"), 1000)
        _write_file(os.path.join(self.home, ".local", "share", "c.bin"), 7000)
        _write_file(os.path.join(self.home, ".disk-reserve", "keep.bin"), 4000)
        _write_file(os.path.join(self.home, "work", "d.bin"), 3000)
        _write_file(os.path.join(self.home, "data", "e.bin"), 2000)
        _write_file(os.path.join(self.var, "lib", "docker", "f.bin"), 6000)
        _write_file(os.path.join(self.var, "lib", "docker", "rollback", "g.bin"), 1500)

    def tearDown(self):
        self.tmp.cleanup()

    def _audit_kwargs(self):
        return dict(
            disk_path=self.root,
            meminfo_path=os.path.join(FIXTURES, "meminfo"),
            roots=[self.home, self.var],
            docker_ps_fixture=os.path.join(FIXTURES, "docker_ps.jsonl"),
            docker_images_fixture=os.path.join(FIXTURES, "docker_images.jsonl"),
            large_dir_bytes=2500,
        )

    def test_fixture_image_classification_running_rollback_regenerable(self):
        report = AUDIT.audit(**self._audit_kwargs())
        images = report["images"]
        self.assertEqual(images["status"], "ok")
        by_tag = {
            f"{row['repository']}:{row['tag']}": row
            for row in images["images"]
        }
        self.assertEqual(by_tag["bridge-control:20261217"]["classification"], "running")
        self.assertEqual(by_tag["bridge-lane:20261217"]["classification"], "running")
        self.assertEqual(by_tag["bridge-control:20261216"]["classification"], "rollback")
        self.assertEqual(by_tag["bridge-control:rollback-20261215"]["classification"], "rollback")
        self.assertEqual(by_tag["<none>:<none>"]["classification"], "regenerable")
        self.assertEqual(by_tag["bridge-lane:20261210"]["classification"], "regenerable")
        self.assertEqual(images["counts"]["running"], 2)
        self.assertEqual(images["counts"]["rollback"], 2)
        self.assertEqual(images["counts"]["regenerable"], 2)
        self.assertEqual(images["counts"]["unknown"], 0)

        reclaim_targets = [
            s for s in report["suggestions"]
            if s.get("kind") == "image_reclaim_candidate"
        ]
        self.assertEqual(len(reclaim_targets), 2)
        for suggestion in reclaim_targets:
            self.assertFalse(suggestion["executed"])
            self.assertEqual(suggestion["risk"], "low")
            self.assertIn("docker image rm", suggestion["suggested_command"])
            self.assertNotIn("prune", suggestion["suggested_command"])

    def test_fixture_disk_memory_and_directory_composition(self):
        report = AUDIT.audit(**self._audit_kwargs())
        self.assertTrue(report["read_only"])
        self.assertEqual(report["disk"]["status"], "ok")
        self.assertEqual(report["memory"]["status"], "ok")
        self.assertAlmostEqual(report["memory"]["available_mib"], 300.0, places=1)
        self.assertEqual(report["memory"]["level"], "warn")

        dirs = report["directories"]
        self.assertEqual(dirs["status"], "ok")
        root_by_path = {r["path"]: r for r in dirs["roots"]}
        home = root_by_path[self.home]
        self.assertEqual(home["status"], "ok")
        self.assertEqual(home["total_bytes"], 26000)
        entries = {os.path.basename(e["path"]): e for e in home["entries"]}
        self.assertEqual(entries[".codeg"]["bytes"], 10000)
        self.assertEqual(entries[".local"]["bytes"], 7000)
        self.assertEqual(entries[".disk-reserve"]["bytes"], 4000)
        self.assertTrue(entries[".codeg"]["protected"])
        self.assertTrue(entries[".local"]["protected"])
        self.assertTrue(entries[".disk-reserve"]["protected"])
        self.assertFalse(entries["work"]["protected"])

        # Protected paths must never be cleanup suggestions.
        targets = " ".join(str(s.get("target", "")) for s in report["suggestions"])
        self.assertNotIn(".codeg", targets)
        self.assertNotIn(".local", targets)
        self.assertNotIn(".disk-reserve", targets)
        # Non-protected large dirs are surfaced for manual review only.
        work_suggestions = [
            s for s in report["suggestions"]
            if s.get("kind") == "directory_review_candidate"
            and s.get("target", "").endswith("/work")
        ]
        self.assertEqual(len(work_suggestions), 1)
        self.assertFalse(work_suggestions[0]["executed"])

    def test_missing_sources_are_explicit_unknown_tristate(self):
        out = io.StringIO()
        missing = os.path.join(self.tmp.name, "does-not-exist")
        argv = [
            "--json",
            "--disk-path", missing,
            "--meminfo", missing,
            "--root", missing,
            "--docker-ps-fixture", missing,
            "--docker-images-fixture", missing,
        ]
        with contextlib.redirect_stdout(out):
            rc = AUDIT.main(argv)
        self.assertEqual(rc, 0)
        report = json.loads(out.getvalue())
        self.assertEqual(report["status"], "UNKNOWN")
        self.assertEqual(report["disk"]["status"], "UNKNOWN")
        self.assertEqual(report["disk"]["free_bytes"], "UNKNOWN")
        self.assertEqual(report["memory"]["status"], "UNKNOWN")
        self.assertEqual(report["memory"]["available_bytes"], "UNKNOWN")
        self.assertEqual(report["directories"]["status"], "UNKNOWN")
        self.assertEqual(report["directories"]["total_bytes"], "UNKNOWN")
        self.assertEqual(report["images"]["status"], "UNKNOWN")
        self.assertEqual(report["images"]["counts"]["running"], "UNKNOWN")
        self.assertEqual(report["suggestions"], [])
        self.assertTrue(report["unknowns"])

    def test_cli_json_is_read_only(self):
        before = {}
        for base, _dirs, files in os.walk(self.root):
            for name in files:
                path = os.path.join(base, name)
                st = os.stat(path)
                before[path] = (st.st_size, st.st_mtime_ns)
        fixture_before = {}
        for name in ("meminfo", "docker_ps.jsonl", "docker_images.jsonl"):
            path = os.path.join(FIXTURES, name)
            st = os.stat(path)
            fixture_before[path] = (st.st_size, st.st_mtime_ns)

        out = io.StringIO()
        argv = [
            "--json",
            "--disk-path", self.root,
            "--meminfo", os.path.join(FIXTURES, "meminfo"),
            "--root", self.home,
            "--root", self.var,
            "--docker-ps-fixture", os.path.join(FIXTURES, "docker_ps.jsonl"),
            "--docker-images-fixture", os.path.join(FIXTURES, "docker_images.jsonl"),
            "--large-dir-bytes", "2500",
        ]
        with contextlib.redirect_stdout(out):
            rc = AUDIT.main(argv)
        self.assertEqual(rc, 0)
        report = json.loads(out.getvalue())
        self.assertTrue(report["read_only"])
        self.assertEqual(report["images"]["status"], "ok")
        self.assertEqual(report["directories"]["status"], "ok")
        for suggestion in report["suggestions"]:
            self.assertFalse(suggestion["executed"])

        after = {}
        for base, _dirs, files in os.walk(self.root):
            for name in files:
                path = os.path.join(base, name)
                st = os.stat(path)
                after[path] = (st.st_size, st.st_mtime_ns)
        self.assertEqual(before, after)
        fixture_after = {}
        for name in ("meminfo", "docker_ps.jsonl", "docker_images.jsonl"):
            path = os.path.join(FIXTURES, name)
            st = os.stat(path)
            fixture_after[path] = (st.st_size, st.st_mtime_ns)
        self.assertEqual(fixture_before, fixture_after)

    def test_malformed_image_fixture_is_partial_not_silent_zero(self):
        bad = os.path.join(self.tmp.name, "bad-images.jsonl")
        with open(bad, "w", encoding="utf-8") as fh:
            fh.write('{"ID":"sha256:ok","Repository":"bridge-control","Tag":"20261217","Size":"1GB"}\n')
            fh.write("not-json\n")
        report = AUDIT.audit(**{
            **self._audit_kwargs(),
            "docker_images_fixture": bad,
        })
        self.assertEqual(report["images"]["status"], "partial")
        self.assertEqual(report["images"]["counts"]["unknown"], 1)
        self.assertIn("UNKNOWN", [u for u in report["unknowns"]] or [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
