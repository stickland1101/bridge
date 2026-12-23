#!/usr/bin/python3
"""Tests for deploy/disk-growth-attribution.py.

Run: python3 deploy/test_disk_growth_attribution.py
"""
import contextlib
import copy
import importlib.util
import io
import json
import os
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(HERE)
FIXTURES = os.path.join(REPO, "tests", "fixtures", "disk-memory-audit")
SCRIPT = os.path.join(HERE, "disk-growth-attribution.py")

SPEC = importlib.util.spec_from_file_location("disk_growth_attribution", SCRIPT)
GROWTH = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(GROWTH)


def _write_file(path, size):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as fh:
        remaining = size
        while remaining > 0:
            chunk = b"x" * min(4096, remaining)
            fh.write(chunk)
            remaining -= len(chunk)


class DiskGrowthAttributionTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="test-disk-growth-")
        self.root = os.path.join(self.tmp.name, "fs")

    def tearDown(self):
        self.tmp.cleanup()

    def _empty_policy(self):
        path = os.path.join(self.tmp.name, "empty-policy.json")
        if not os.path.exists(path):
            with open(path, "w", encoding="utf-8") as fh:
                json.dump({}, fh)
        return path

    def _watermark_policy(self):
        path = os.path.join(self.tmp.name, "watermark-policy.json")
        with open(path, "w", encoding="utf-8") as fh:
            json.dump({"watermark": {"low_below_gib": 9.5,
                                     "critical_below_gib": 8.5}}, fh)
        return path

    def test_measure_class_children_and_missing_is_unknown(self):
        inbox = os.path.join(self.root, "lane-inbox")
        _write_file(os.path.join(inbox, "lane-a", "1.json"), 100)
        _write_file(os.path.join(inbox, "lane-b", "2.json"), 300)
        result = GROWTH.measure_class(inbox, top_children=5)
        self.assertEqual(result["status"], "ok")
        self.assertEqual(result["bytes"], 400)
        self.assertEqual(result["file_count"], 2)
        children = {row["name"]: row["bytes"] for row in result["children"]}
        self.assertEqual(children["lane-a"], 100)
        self.assertEqual(children["lane-b"], 300)

        missing = GROWTH.measure_class(
            os.path.join(self.root, "does-not-exist"), top_children=5)
        self.assertEqual(missing["status"], "UNKNOWN")
        self.assertEqual(missing["bytes"], "UNKNOWN")
        self.assertEqual(missing["file_count"], "UNKNOWN")

    def test_policy_classes_and_cli_overrides(self):
        policy = {
            "transcripts": {
                "acp_root": "/data/acp",
                "pi_root": "/data/pi",
                "index_path": "/data/index.jsonl",
            },
            "lane_inbox": {"root": "/data/lane-inbox"},
            "bridge_db": {"path": "/data/bridge.db"},
        }
        specs = GROWTH.class_specs(policy)
        self.assertEqual(specs["transcripts-acp"]["category"], "transcripts")
        self.assertEqual(specs["transcripts-acp"]["path"], "/data/acp")
        self.assertEqual(specs["lane-inbox"]["category"], "inbox")
        self.assertEqual(specs["bridge-db"]["path"], "/data/bridge.db")
        self.assertEqual(specs["bridge-db-wal"]["path"], "/data/bridge.db-wal")

        overridden = GROWTH.class_specs(
            policy, ["transcripts-acp=/tmp/override", "tmp-build=/tmp/build"])
        self.assertEqual(overridden["transcripts-acp"]["path"], "/tmp/override")
        self.assertEqual(overridden["tmp-build"]["category"], "tmp")

    def _base_snapshot(self):
        return {
            "schema": GROWTH.SNAPSHOT_SCHEMA,
            "generated_at": "2026-12-23T00:00:00Z",
            "host": "test-host",
            "read_only": True,
            "disk": {
                "path": "/",
                "status": "ok",
                "free_bytes": 20 * GROWTH.GIB,
                "free_gib": 20.0,
                "used_bytes": 10 * GROWTH.GIB,
                "used_gib": 10.0,
                "total_bytes": 30 * GROWTH.GIB,
                "total_gib": 30.0,
                "level": "ok",
            },
            "classes": {
                "transcripts-acp": {
                    "path": "/data/acp",
                    "category": "transcripts",
                    "status": "ok",
                    "bytes": 1000,
                    "gib": 0.0,
                    "file_count": 1,
                    "errors": 0,
                    "children": [],
                },
                "lane-inbox": {
                    "path": "/data/lane-inbox",
                    "category": "inbox",
                    "status": "ok",
                    "bytes": 500,
                    "gib": 0.0,
                    "file_count": 1,
                    "errors": 0,
                    "children": [],
                },
            },
            "images": {
                "status": "ok",
                "counts": {"running": 1, "rollback": 1,
                           "regenerable": 1, "unknown": 0},
                "images": [
                    {"id": "run", "repository": "bridge-control",
                     "tag": "20261217", "classification": "running",
                     "size_bytes": 100, "size_gib": 0.0},
                    {"id": "rb", "repository": "bridge-control",
                     "tag": "rollback-20261216", "classification": "rollback",
                     "size_bytes": 90, "size_gib": 0.0},
                    {"id": "gen", "repository": "<none>", "tag": "<none>",
                     "classification": "regenerable",
                     "size_bytes": 80, "size_gib": 0.0},
                ],
            },
        }

    def test_compare_attributes_growth_and_projects_watermark(self):
        baseline = self._base_snapshot()
        current = copy.deepcopy(baseline)
        current["generated_at"] = "2026-12-23T01:00:00Z"
        current["classes"]["transcripts-acp"]["bytes"] += GROWTH.GIB
        current["classes"]["lane-inbox"]["bytes"] += 256 * GROWTH.MIB
        current["disk"].update({
            "free_bytes": 19 * GROWTH.GIB,
            "free_gib": 19.0,
            "used_bytes": 11 * GROWTH.GIB,
            "used_gib": 11.0,
            "level": "ok",
        })
        report = GROWTH.compare_snapshots(
            baseline, current, warn_gib=12.0, critical_gib=8.0,
            projection_hours=24.0, growth_warn_gib_per_hour=0.5)

        self.assertTrue(report["read_only"])
        self.assertEqual(report["window_seconds"], 3600)
        classes = {row["name"]: row for row in report["growth"]["classes"]}
        self.assertEqual(classes["transcripts-acp"]["delta_bytes"], GROWTH.GIB)
        self.assertEqual(classes["lane-inbox"]["delta_bytes"], 256 * GROWTH.MIB)
        by_cat = {row["category"]: row for row in report["growth"]["categories"]}
        self.assertEqual(by_cat["transcripts"]["delta_bytes"], GROWTH.GIB)
        self.assertEqual(by_cat["inbox"]["delta_bytes"], 256 * GROWTH.MIB)
        self.assertEqual(report["watermark"]["level"], "ok")
        self.assertTrue(report["watermark"]["alert_required"])
        self.assertIn("projected-to-critical-within-24h",
                      report["watermark"]["reasons"])
        regenerable = [row for row in report["regenerable"]
                       if row["kind"] == "image_reclaim_candidate"]
        self.assertEqual(len(regenerable), 1)
        self.assertFalse(regenerable[0]["executed"])

    def test_new_and_removed_classes_are_unknown_not_zero(self):
        baseline = self._base_snapshot()
        current = copy.deepcopy(baseline)
        current["generated_at"] = "2026-12-23T00:30:00Z"
        current["classes"]["transcripts-acp"]["bytes"] += GROWTH.GIB
        del current["classes"]["lane-inbox"]
        current["classes"]["brand-new"] = {
            "path": "/data/new",
            "category": "other",
            "status": "ok",
            "bytes": 5 * GROWTH.GIB,
            "gib": 5.0,
            "file_count": 1,
            "errors": 0,
            "children": [],
        }
        report = GROWTH.compare_snapshots(
            baseline, current, warn_gib=12.0, critical_gib=8.0,
            projection_hours=24.0, growth_warn_gib_per_hour=0.5)
        classes = {row["name"]: row for row in report["growth"]["classes"]}
        self.assertEqual(classes["lane-inbox"]["status"], "removed")
        self.assertEqual(classes["lane-inbox"]["delta_bytes"], "UNKNOWN")
        self.assertEqual(classes["brand-new"]["status"], "new")
        self.assertEqual(classes["brand-new"]["delta_bytes"], "UNKNOWN")
        # A new class must not be counted as growth from an assumed zero.
        self.assertNotIn("brand-new", [
            row["category"] for row in report["growth"]["categories"]])
        self.assertEqual(report["growth"]["total_positive_bytes"], GROWTH.GIB)
        self.assertTrue(report["unknowns"])

    def test_cli_snapshot_then_compare_is_read_only_without_write_flag(self):
        acp = os.path.join(self.root, "acp")
        inbox = os.path.join(self.root, "inbox")
        _write_file(os.path.join(acp, "a.jsonl"), 1000)
        _write_file(os.path.join(inbox, "lane", "1.json"), 500)
        snap = os.path.join(self.tmp.name, "snapshot.json")
        policy = self._empty_policy()
        class_args = [
            "--class", "transcripts-acp=" + acp,
            "--class", "lane-inbox=" + inbox,
        ]
        argv = [
            "--json", "--no-images", "--disk-path", self.root,
            "--policy", policy,
            "--now", "2026-12-23T00:00:00Z",
            "--write-snapshot", snap,
        ] + class_args
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = GROWTH.main(argv)
        self.assertEqual(rc, 0)
        self.assertTrue(os.path.isfile(snap))
        json.loads(out.getvalue())

        _write_file(os.path.join(acp, "b.jsonl"), 2048)
        before = {}
        for base, _dirs, files in os.walk(self.root):
            for name in files:
                path = os.path.join(base, name)
                st = os.stat(path)
                before[path] = (st.st_size, st.st_mtime_ns)
        argv2 = [
            "--json", "--no-images", "--disk-path", self.root,
            "--policy", policy,
            "--now", "2026-12-23T01:00:00Z",
            "--snapshot", snap,
        ] + class_args
        out2 = io.StringIO()
        with contextlib.redirect_stdout(out2):
            rc = GROWTH.main(argv2)
        self.assertEqual(rc, 0)
        report = json.loads(out2.getvalue())
        classes = {row["name"]: row for row in report["growth"]["classes"]}
        self.assertEqual(classes["transcripts-acp"]["delta_bytes"], 2048)
        self.assertEqual(classes["lane-inbox"]["delta_bytes"], 0)
        after = {}
        for base, _dirs, files in os.walk(self.root):
            for name in files:
                path = os.path.join(base, name)
                st = os.stat(path)
                after[path] = (st.st_size, st.st_mtime_ns)
        self.assertEqual(before, after)

    def test_cli_watermark_defaults_to_policy_then_explicit_flag_wins(self):
        empty = os.path.join(self.root, "empty")
        os.makedirs(empty, exist_ok=True)
        base = [
            "--json", "--no-images", "--disk-path", self.root,
            "--class", "tmp-build=" + empty,
            "--disk-free-bytes", str(10 * GROWTH.GIB),
        ]
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = GROWTH.main(base + ["--policy", self._watermark_policy()])
        self.assertEqual(rc, 0)
        report = json.loads(out.getvalue())
        self.assertEqual(report["watermark"]["level"], "ok")

        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = GROWTH.main(base + [
                "--policy", self._watermark_policy(),
                "--disk-warn-gib", "12"])
        self.assertEqual(rc, 0)
        report = json.loads(out.getvalue())
        self.assertEqual(report["watermark"]["level"], "warn")

    def test_cli_fail_on_alert_returns_critical_rc(self):
        empty = os.path.join(self.root, "empty")
        os.makedirs(empty, exist_ok=True)
        argv = [
            "--json", "--no-images", "--disk-path", self.root,
            "--policy", self._empty_policy(),
            "--class", "tmp-build=" + empty,
            "--disk-free-bytes", str(4 * GROWTH.GIB),
            "--fail-on-alert",
        ]
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = GROWTH.main(argv)
        self.assertEqual(rc, 3)
        report = json.loads(out.getvalue())
        self.assertEqual(report["watermark"]["level"], "critical")
        self.assertTrue(report["watermark"]["alert_required"])

    def test_write_snapshot_inside_audited_root_is_refused(self):
        acp = os.path.join(self.root, "acp")
        _write_file(os.path.join(acp, "a.jsonl"), 10)
        argv = [
            "--json", "--no-images", "--disk-path", self.root,
            "--policy", self._empty_policy(),
            "--class", "transcripts-acp=" + acp,
            "--write-snapshot", os.path.join(acp, "snapshot.json"),
        ]
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            rc = GROWTH.main(argv)
        self.assertEqual(rc, 2)
        self.assertFalse(os.path.exists(os.path.join(acp, "snapshot.json")))
        self.assertIn("refusing", err.getvalue())


if __name__ == "__main__":
    unittest.main(verbosity=2)
