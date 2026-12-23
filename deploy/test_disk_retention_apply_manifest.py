#!/usr/bin/python3
"""Fail-first acceptance for the retention apply minimal safety slice.

Pins four gaps that existed before this slice:
  * no per-apply manifest with per-item rollback instructions;
  * dry-run and apply were only incidentally aligned, with no plan digest /
    reconciliation gate that refuses an apply when the reviewed dry-run plan
    drifted;
  * over-limit (round cap), retention-period, and in-flight protection had no
    manifest-visible audit proving only reclaimable candidates were touched;
  * the escape switch was not exercised together with the new manifest path
    to prove it stays fully inert and off by default.

All runs use a disposable root under tempfile; no production path is touched.
"""
import gzip
import hashlib
import io
import json
import os
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
TOOL = HERE / "disk-retention.py"
POLICY = HERE / "disk-retention-policy.json"
ACK = "keeper-reviewed-dryrun"
NOW = 1797975000  # 2026-12-22 21:30:00 UTC, before shadow exit 2026-12-28
SCHEMA = "bridge-disk-retention-apply-manifest/v1"


def parse_events(text):
    events = []
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            events.append(json.loads(line))
        except ValueError:
            pass
    return events


def last_event(events, name):
    found = [e for e in events if e.get("event") == name]
    return found[-1] if found else {}


def age_path(path, days):
    ts = NOW - days * 86400
    os.utime(path, (ts, ts))


def write_transcript(path, days=40, settled=True, pad=400):
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({"v": 1, "sessionId": path.stem}) + "\n")
        for i in range(20):
            fh.write(json.dumps({"kind": "progress", "i": i,
                                 "pad": "x" * pad}) + "\n")
        if settled:
            fh.write(json.dumps({"kind": "turn_end", "n": 20}) + "\n")
    if days:
        age_path(path, days)


def tree_digest(root):
    h = hashlib.sha256()
    for p in sorted(Path(root).rglob("*")):
        rel = str(p.relative_to(root))
        h.update(rel.encode("utf-8"))
        if p.is_file():
            h.update(p.read_bytes())
        elif p.is_dir():
            h.update(b"<dir>")
    return h.hexdigest()


def write_archive(path, payload, days):
    path.parent.mkdir(parents=True, exist_ok=True)
    with gzip.open(path, "wb") as fh:
        fh.write(payload)
    age_path(path, days)


class RetentionApplyManifestTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="retention-manifest-")
        self.tmp = Path(self._tmp.name)
        self.addCleanup(self._tmp.cleanup)
        self.tree = self.tmp / "tree"
        self.tr = self.tree / "acp-transcripts" / "a"
        self.backups = self.tree / "session-backups"
        self.gitroot = self.tree / "session-git"
        self.inbox = self.tmp / "lane-inbox"
        self.idx = self.tmp / "index.jsonl"
        self.lock = self.tmp / "retention.lock"
        self.state = self.tmp / "state.json"
        self.base_env = dict(os.environ)
        for key in ("BRIDGE_RETENTION_APPLY_DISABLED",
                    "BRIDGE_DISK_RETENTION_DISABLED",
                    "BRIDGE_DISK_RETENTION_APPLY_ACK",
                    "BRIDGE_DISK_RETENTION_MAX_RECLAIM_BYTES"):
            self.base_env.pop(key, None)

    def cmd(self, *extra, manifest=None):
        cmd = [sys.executable, str(TOOL),
               "--config", str(POLICY),
               "--root", str(self.tree),
               "--index", str(self.idx),
               "--lock", str(self.lock),
               "--state", str(self.state),
               "--lane-inbox-root", str(self.inbox),
               "--bridge-db", str(self.tmp / "no-bridge.db"),
               "--no-alert",
               "--disk-free-gib", "8.0",
               "--now", str(NOW)]
        if manifest is not None:
            cmd += ["--apply-manifest", str(manifest)]
        cmd += list(extra)
        return cmd

    def run_cmd(self, cmd, env=None):
        e = dict(self.base_env)
        if env:
            e.update(env)
        return subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True,
                              env=e, timeout=120, check=False)

    def make_backups(self, count=5, payload_bytes=4096):
        self.backups.mkdir(parents=True, exist_ok=True)
        (self.backups / "SETTLED-SESSIONS-MIGRATED").write_text(
            "settled-sessions-migrated: test\n", encoding="utf-8")
        for i in range(count):
            d = self.backups / ("202612%02d-000000" % (18 + i))
            d.mkdir()
            payload = d / "payload.bin"
            payload.write_bytes(bytes([65 + i]) * payload_bytes)
            age_h = 1 + (count - 1 - i)
            ts = NOW - age_h * 3600
            os.utime(d, (ts, ts))
            os.utime(payload, (ts, ts))
        os.utime(self.backups, (NOW, NOW))

    def assert_manifest_common(self, doc, mode):
        self.assertEqual(doc.get("schema"), SCHEMA)
        self.assertEqual(doc.get("mode"), mode)
        self.assertEqual(len(doc.get("plan_sha256") or ""), 64)
        for item in doc.get("items", []):
            self.assertTrue(item.get("reclaimable"), item)
            self.assertTrue(item.get("rollback"), item)
            self.assertTrue(item.get("recovery"), item)
            self.assertIn(item.get("data_class"), {
                "transcripts", "session-backups", "session-git",
                "lane-inbox", "bridge-db-lane-events",
                "bridge-db-lane-inbox", "bridge-db-wal"})

    def test_dryrun_apply_manifest_same_caliber_reconciliation(self):
        old = self.tr / "settled-old.jsonl"
        write_transcript(old, days=40)
        inflight = self.tr / "fresh.jsonl"
        write_transcript(inflight, days=0)
        unsettled = self.tr / "unsettled-old.jsonl"
        write_transcript(unsettled, days=40, settled=False)
        self.make_backups(count=5)
        manifest = self.tmp / "apply-manifest.json"
        before = tree_digest(self.tree)

        dry = self.run_cmd(self.cmd("--apply-manifest", str(manifest)))
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        self.assertEqual(tree_digest(self.tree), before)
        dry_doc = json.loads(manifest.read_text(encoding="utf-8"))
        self.assertEqual(stat.S_IMODE(manifest.stat().st_mode), 0o600)
        self.assert_manifest_common(dry_doc, "dry-run")
        self.assertEqual(dry_doc.get("phase"), "planned")
        dry_actions = sorted((i["data_class"], i["action"], i["bytes"])
                             for i in dry_doc["items"])
        sink = io.BytesIO()
        with gzip.GzipFile(filename="", fileobj=sink, mode="wb",
                           compresslevel=6,
                           mtime=int(old.stat().st_mtime)) as gz:
            gz.write(old.read_bytes())
        self.assertIn(("transcripts", "archive", old.stat().st_size -
                       len(sink.getvalue())), dry_actions)
        self.assertEqual(
            len([i for i in dry_doc["items"]
                 if i["data_class"] == "session-backups"]), 2)
        self.assertNotIn(str(inflight), [i["path"] for i in dry_doc["items"]])
        self.assertNotIn(str(unsettled), [i["path"] for i in dry_doc["items"]])
        self.assertGreaterEqual(dry_doc["safety"]["in_flight"], 2)

        # Reusing the same manifest path makes apply load the dry-run plan and
        # reconcile it before touching any data.
        apply = self.run_cmd(self.cmd(
            "--apply", "--apply-ack", ACK,
            "--apply-manifest", str(manifest)))
        self.assertEqual(apply.returncode, 0, apply.stdout + apply.stderr)
        events = parse_events(apply.stdout)
        summary = last_event(events, "summary")
        self.assertEqual(summary.get("mode"), "apply")
        self.assertEqual(summary.get("escape"), "off")
        self.assertEqual(summary.get("manifest_path"), str(manifest))
        apply_doc = json.loads(manifest.read_text(encoding="utf-8"))
        self.assert_manifest_common(apply_doc, "apply")
        self.assertEqual(apply_doc.get("phase"), "completed")
        self.assertEqual(apply_doc["plan_sha256"], dry_doc["plan_sha256"])
        self.assertTrue(apply_doc["reconcile"]["matched"])
        self.assertTrue(apply_doc["reconcile"]["same_caliber"])
        self.assertEqual(apply_doc["reconcile"]["expected_plan_sha256"],
                         dry_doc["plan_sha256"])
        self.assertEqual(apply_doc["reconcile"]["actual_plan_sha256"],
                         dry_doc["plan_sha256"])
        self.assertTrue(all(i.get("applied") is True
                            for i in apply_doc["items"]))
        self.assertEqual(apply_doc["summary"]["planned_count"],
                         apply_doc["summary"]["applied_count"])
        self.assertEqual(apply_doc["summary"]["planned_bytes"],
                         apply_doc["summary"]["applied_bytes"])
        self.assertEqual(apply_doc["summary"]["planned_bytes"],
                         summary.get("reclaimed_bytes"))
        self.assertFalse(old.exists())
        self.assertTrue(Path(str(old) + ".gz").exists())
        self.assertEqual(inflight.read_bytes(),
                         (self.tr / "fresh.jsonl").read_bytes())
        self.assertTrue(unsettled.exists())
        kept = [p for p in self.backups.iterdir()
                if p.is_dir() and p.name.startswith("202612")]
        self.assertEqual(len(kept), 3)

    def test_apply_refuses_dryrun_plan_drift_zero_mutation(self):
        old = self.tr / "settled-old.jsonl"
        write_transcript(old, days=40)
        self.make_backups(count=4)
        manifest = self.tmp / "drift-manifest.json"
        dry = self.run_cmd(self.cmd("--apply-manifest", str(manifest)))
        self.assertEqual(dry.returncode, 0, dry.stdout + dry.stderr)
        dry_doc = json.loads(manifest.read_text(encoding="utf-8"))
        dry_digest = dry_doc["plan_sha256"]

        # New reclaimable data appears after the reviewed dry-run.
        late = self.tr / "late-old.jsonl"
        write_transcript(late, days=40)
        before = tree_digest(self.tree)
        r = self.run_cmd(self.cmd(
            "--apply", "--apply-ack", ACK,
            "--apply-manifest", str(manifest)))
        self.assertEqual(r.returncode, 2, r.stdout + r.stderr)
        events = parse_events(r.stdout)
        rec = last_event(events, "reconcile")
        self.assertEqual(rec.get("state"), "blocked")
        self.assertEqual(rec.get("reason"), "plan-drift")
        summary = last_event(events, "summary")
        self.assertEqual(summary.get("mode"), "dry-run")
        self.assertTrue(summary.get("halted"))
        self.assertEqual(summary.get("reclaimed_bytes"), 0)
        self.assertEqual(summary.get("skipped"), "plan-drift")
        self.assertEqual(tree_digest(self.tree), before)
        doc = json.loads(manifest.read_text(encoding="utf-8"))
        self.assertEqual(doc.get("mode"), "dry-run")
        self.assertEqual(doc.get("plan_sha256"), dry_digest)
        self.assertFalse(doc.get("reconcile", {}).get("matched", False))

    def test_round_cap_over_limit_applies_only_within_cap(self):
        old = self.tr / "settled-old.jsonl"
        write_transcript(old, days=40)
        self.make_backups(count=5)
        manifest = self.tmp / "cap-manifest.json"
        cap = 5000
        before = tree_digest(self.tree)
        r = self.run_cmd(self.cmd(
            "--apply", "--apply-ack", ACK,
            "--max-reclaim-bytes", str(cap),
            "--apply-manifest", str(manifest)))
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        events = parse_events(r.stdout)
        summary = last_event(events, "summary")
        self.assertEqual(summary.get("mode"), "apply")
        self.assertGreater(summary["limit_hits"]["round_cap"], 0)
        self.assertLessEqual(summary.get("reclaimed_bytes", 0), cap)
        doc = json.loads(manifest.read_text(encoding="utf-8"))
        self.assert_manifest_common(doc, "apply")
        self.assertTrue(doc["reconcile"]["same_caliber"])
        self.assertLessEqual(doc["summary"]["planned_bytes"], cap)
        self.assertLessEqual(doc["summary"]["applied_bytes"], cap)
        self.assertEqual(doc["summary"]["planned_bytes"],
                         summary["reclaimed_bytes"])
        self.assertGreaterEqual(doc["safety"]["round_cap"], 2)
        # Transcript archive is first in plan order and exceeds the cap, so it
        # stays untouched; exactly one 4096-byte backup fits.
        self.assertTrue(old.exists())
        self.assertFalse(Path(str(old) + ".gz").exists())
        kept = [p for p in self.backups.iterdir()
                if p.is_dir() and p.name.startswith("202612")]
        self.assertEqual(len(kept), 4)
        self.assertEqual(doc["summary"]["applied_bytes"], 4096)
        self.assertNotEqual(tree_digest(self.tree), before)

    def test_retention_period_and_inflight_protection_manifest(self):
        fresh = self.tr / "fresh.jsonl"
        write_transcript(fresh, days=0)
        unsettled = self.tr / "unsettled-old.jsonl"
        write_transcript(unsettled, days=40, settled=False)
        young = self.tr / "young-settled.jsonl"
        write_transcript(young, days=10)
        settled = self.tr / "settled-old.jsonl"
        write_transcript(settled, days=40)
        payload = b"archived transcript payload\n" * 40
        young_archive = self.tr / "young.jsonl.gz"
        write_archive(young_archive, payload, 30)
        expired_archive = self.tr / "expired.jsonl.gz"
        write_archive(expired_archive, payload, 100)
        unindexed_archive = self.tr / "unindexed.jsonl.gz"
        write_archive(unindexed_archive, payload, 100)
        self.idx.write_text("\n".join([
            json.dumps({
                "v": 1, "schema": "session-archive-index/v1",
                "action": "archive", "archive_path": str(expired_archive),
                "bytes_in": len(payload), "bytes_out": 10,
                "original_path": str(self.tr / "expired.jsonl")}),
        ]) + "\n", encoding="utf-8")
        manifest = self.tmp / "period-manifest.json"
        r = self.run_cmd(self.cmd(
            "--apply", "--apply-ack", ACK,
            "--apply-manifest", str(manifest)))
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        events = parse_events(r.stdout)
        summary = last_event(events, "summary")
        self.assertEqual(summary.get("mode"), "apply")
        self.assertEqual(summary.get("escape"), "off")
        doc = json.loads(manifest.read_text(encoding="utf-8"))
        self.assert_manifest_common(doc, "apply")
        paths = {i["path"] for i in doc["items"]}
        self.assertIn(str(settled), paths)
        self.assertIn(str(expired_archive), paths)
        for untouched in (fresh, unsettled, young, young_archive,
                          unindexed_archive):
            self.assertNotIn(str(untouched), paths)
        self.assertTrue(fresh.exists())
        self.assertTrue(unsettled.exists())
        self.assertTrue(young.exists())
        self.assertTrue(young_archive.exists())
        self.assertTrue(unindexed_archive.exists())
        self.assertFalse(settled.exists())
        self.assertFalse(expired_archive.exists())
        self.assertGreaterEqual(doc["safety"]["in_flight"], 2)
        self.assertGreaterEqual(doc["safety"]["not_expired"], 2)
        self.assertGreaterEqual(doc["safety"]["uncertain"], 1)
        expired_item = next(i for i in doc["items"]
                            if i["path"] == str(expired_archive))
        self.assertIn("external-backup", expired_item["recovery"])

        # Escape switch remains off by default (summary above) and fully inert
        # when set: no tree mutation, no manifest write, rc=0.
        esc_manifest = self.tmp / "escape-manifest.json"
        before = tree_digest(self.tree)
        esc = self.run_cmd(self.cmd(
            "--apply", "--apply-ack", ACK,
            "--apply-manifest", str(esc_manifest)),
            env={"BRIDGE_DISK_RETENTION_DISABLED": "1"})
        self.assertEqual(esc.returncode, 0, esc.stdout + esc.stderr)
        ev = parse_events(esc.stdout)
        s = last_event(ev, "summary")
        self.assertEqual(s.get("escape"), "on")
        self.assertTrue(s.get("halted"))
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertEqual(tree_digest(self.tree), before)
        self.assertFalse(esc_manifest.exists())


if __name__ == "__main__":
    unittest.main()
