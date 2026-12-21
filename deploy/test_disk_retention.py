#!/usr/bin/python3
"""Acceptance tests for unified deploy/disk-retention.py policy/tool.

FAIL_TO_PASS: temp tree with in-flight transcript (recent mtime), settled old
transcript, excess session-backups, merged-session-git history, and an
uncertain/unmerged session-git snapshot. Before this tool existed nothing in
the repo reclaimed session-git at all and the hand cron only handled backups;
the fixture below therefore fails with missing tool / un-reclaimed tree.
After the fix: dry-run inventory selects zero in-flight/uncertain items,
real run (temp tree only) matches inventory reclaimed bytes, archive is
decompress+index verified, and a second run is idempotent.
"""
import fcntl
import gzip
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
TOOL = HERE / "disk-retention.py"
POLICY = HERE / "disk-retention-policy.json"
APPLY_ACK = "keeper-reviewed-dryrun"


def age_path(path, days):
    ts = time.time() - days * 86400
    os.utime(path, (ts, ts))


def write_transcript(path, kind="turn_end", body_lines=40):
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({"v": 1, "sessionId": path.stem}) + "\n")
        for i in range(body_lines):
            fh.write(json.dumps({"kind": "progress", "i": i,
                                 "pad": "x" * 120}) + "\n")
        fh.write(json.dumps({"kind": kind, "n": body_lines}) + "\n")


def run_git(path, *args):
    env = dict(os.environ)
    env.update({"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
                "GIT_COMMITTER_NAME": "t",
                "GIT_COMMITTER_EMAIL": "t@example.invalid"})
    subprocess.run(["git", "-C", str(path)] + list(args), check=True,
                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env)


def tree_digest(root):
    h = hashlib.sha256()
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        for name in sorted(filenames):
            p = Path(dirpath) / name
            h.update(str(p.relative_to(root)).encode())
            if p.is_symlink():
                h.update(b"L" + os.readlink(p).encode())
            else:
                h.update(b"F" + p.read_bytes())
    return h.hexdigest()


class DiskRetentionTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="disk-retention-test-")
        self.tmp = Path(self._tmp.name)
        self.addCleanup(self._tmp.cleanup)
        self.tree = self.tmp / "tree"
        self.tr = self.tree / "acp-transcripts" / "agent"
        self.backups = self.tree / "session-backups"
        self.gitroot = self.tree / "session-git"
        self.idx = self.tmp / "archive-index.jsonl"
        self.lock = self.tmp / "disk-retention.lock"
        self.state = self.tmp / "disk-retention-state.json"
        self.log = self.tmp / "disk-retention.log"

        # 1) in-flight transcript: fresh mtime even though tail says turn_end.
        self.inflight = self.tr / "inflight.jsonl"
        write_transcript(self.inflight)
        # 2) settled old transcript: old mtime + explicit turn_end tail.
        self.settled = self.tr / "settled-old.jsonl"
        write_transcript(self.settled)
        age_path(self.settled, 30)
        # 3) uncertain transcript: old mtime but no settled tail marker.
        self.unsettled = self.tr / "unsettled-old.jsonl"
        write_transcript(self.unsettled, kind="progress")
        age_path(self.unsettled, 30)
        self.settled_bytes = self.settled.read_bytes()

        # 4) excess backups: 10 timestamp dirs (policy keeps newest 6).
        self.backups.mkdir(parents=True)
        for i in range(10):
            d = self.backups / ("202612%02d-000000" % (10 + i))
            d.mkdir()
            (d / "payload.bin").write_bytes(b"B" * 4096)
            # all within max_age_hours=24; excess is by max_count=6
            age_h = 0.5 + (9 - i) * 0.5
            age_path(d, age_h / 24.0)
            age_path(d / "payload.bin", age_h / 24.0)
        (self.backups / "SETTLED-SESSIONS-MIGRATED").write_text(
            "settled-sessions-migrated: test\n")
        self.backups_keep = self.backups / "20261219-000000"

        # 5) real git repo: main + merged branch fix/merged + unmerged branch.
        self.repo = self.tree / "repo"
        self.repo.mkdir(parents=True)
        run_git(self.repo, "init", "-b", "main")
        (self.repo / "f.txt").write_text("base\n")
        run_git(self.repo, "add", "f.txt")
        run_git(self.repo, "commit", "-m", "base")
        run_git(self.repo, "branch", "fix/merged")
        run_git(self.repo, "checkout", "-b", "fix/unmerged")
        (self.repo / "u.txt").write_text("unmerged\n")
        run_git(self.repo, "add", "u.txt")
        run_git(self.repo, "commit", "-m", "unmerged")
        unmerged_head = subprocess.check_output(
            ["git", "-C", str(self.repo), "rev-parse", "HEAD"], text=True).strip()
        run_git(self.repo, "checkout", "main")
        merged_head = subprocess.check_output(
            ["git", "-C", str(self.repo), "rev-parse", "fix/merged"],
            text=True).strip()

        # 6) session-git: merged session has 10 history snapshots -> oldest 2
        # are reclaimable (newest 8 are protected by keep_per_session).
        # Uncertain session's branch is unmerged -> nothing selected.
        self.git_merged_dir = self.gitroot / "sid-merged"
        self.git_unmerged_dir = self.gitroot / "sid-unmerged"
        self.git_merged_dir.mkdir(parents=True)
        self.git_unmerged_dir.mkdir(parents=True)
        old_at = int(time.time() - 10 * 86400)
        self.merged_paths = []
        self.unmerged_paths = []
        for i in range(10):
            p = self.git_merged_dir / ("snapshot-%020d.json" % i)
            p.write_text(json.dumps({
                "version": 2, "sid": "sid-merged", "trace": "t-merged",
                "at": old_at + i, "dirty": False,
                "repos": [{"path": str(self.repo), "head": merged_head,
                           "branch": "fix/merged", "dirty": False}],
            }))
            age_path(p, 10 - i * 0.1)
            self.merged_paths.append(p)
        for i in range(10):
            p = self.git_unmerged_dir / ("snapshot-%020d.json" % i)
            p.write_text(json.dumps({
                "version": 2, "sid": "sid-unmerged", "trace": "t-unmerged",
                "at": old_at + i, "dirty": False,
                "repos": [{"path": str(self.repo), "head": unmerged_head,
                           "branch": "fix/unmerged", "dirty": False}],
            }))
            age_path(p, 10 - i * 0.1)
            self.unmerged_paths.append(p)

    def base_args(self, *extra):
        return [sys.executable, str(TOOL),
                "--root", str(self.tree),
                "--config", str(POLICY),
                "--index", str(self.idx),
                "--lock", str(self.lock),
                "--state", str(self.state),
                "--now", str(time.time())] + list(extra)

    def run_tool(self, *extra, env=None):
        e = dict(os.environ)
        e["TMPDIR"] = str(self.tmp)
        e.pop("BRIDGE_DISK_RETENTION_DISABLED", None)
        if env:
            e.update(env)
        proc = subprocess.run(self.base_args(*extra), stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True, env=e,
                              check=False)
        events = []
        for line in proc.stdout.splitlines():
            line = line.strip()
            if not line:
                continue
            try:
                events.append(json.loads(line))
            except json.JSONDecodeError:
                pass
        return proc, events

    @staticmethod
    def items(events):
        return [e for e in events if e.get("event") == "item"]

    @staticmethod
    def summary(events):
        found = [e for e in events if e.get("event") == "summary"]
        return found[-1] if found else {}

    def test_fixture_dry_run_apply_idempotent(self):
        before_digest = tree_digest(self.tree)
        inflight_before = self.inflight.read_bytes()
        # critical tier driven by injected measured df free (< 8.5 GiB)
        proc, events = self.run_tool("--disk-free-gib", "8.0")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before_digest,
                         "dry-run must not mutate tree")
        s = self.summary(events)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertEqual(s.get("tier"), "critical")
        items = self.items(events)
        cand = {e["path"]: e for e in items if e.get("action") != "skip"}
        # in-flight + uncertain transcripts never candidates
        self.assertNotIn(str(self.inflight), cand)
        self.assertNotIn(str(self.unsettled), cand)
        self.assertEqual(cand[str(self.settled)]["action"], "archive")
        # backups excess are candidates at critical
        b_cands = [e for e in items if e.get("data_class") == "session-backups"
                   and e.get("action") == "delete-backup"]
        self.assertEqual(len(b_cands), 4)
        self.assertNotIn(str(self.backups_keep),
                         [e["path"] for e in b_cands])
        # session-git only oldest 2 merged snapshots selected; unmerged none
        g_cands = [e for e in items if e.get("data_class") == "session-git"
                   and e.get("action") == "reclaim-session-git"]
        self.assertEqual(sorted(e["path"] for e in g_cands),
                         sorted(str(p) for p in self.merged_paths[:2]))
        self.assertFalse(any(e["path"].startswith(str(self.git_unmerged_dir))
                             for e in g_cands))
        # skip reasons for in-flight/uncertain explicitly present
        skip_by_path = {e["path"]: e for e in items
                        if e.get("action") == "skip"}
        self.assertIn("in-flight", skip_by_path[str(self.inflight)]["reason"])
        self.assertIn("skip-inflight", skip_by_path[str(self.unsettled)]["reason"])
        self.assertIn("uncertain", " ".join(
            e["reason"] for e in items
            if e.get("path", "").startswith(str(self.git_unmerged_dir))))
        predicted = s["reclaimed_bytes"]
        self.assertGreater(predicted, 0)

        # real run once on temp tree
        proc, events2 = self.run_tool("--disk-free-gib", "8.0", "--apply", "--apply-ack", APPLY_ACK)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s2 = self.summary(events2)
        self.assertEqual(s2.get("mode"), "apply")
        self.assertEqual(s2["reclaimed_bytes"], predicted,
                         "inventory reclaimed bytes must match actual run")
        self.assertEqual(self.inflight.read_bytes(), inflight_before)
        self.assertTrue(self.inflight.exists())
        self.assertTrue(self.unsettled.exists())
        self.assertFalse(self.settled.exists())
        gz = Path(str(self.settled) + ".gz")
        self.assertTrue(gz.exists())
        with gzip.open(gz, "rb") as fh:
            self.assertEqual(fh.read(), self.settled_bytes)
        # index queryable with archive_path
        records = [json.loads(x) for x in self.idx.read_text().splitlines()
                   if x.strip()]
        self.assertTrue(any(r.get("archive_path") == str(gz)
                            and r.get("action") == "archive"
                            for r in records))
        # backups kept newest 6
        kept = sorted(p.name for p in self.backups.iterdir()
                      if p.is_dir() and p.name.startswith("202612"))
        self.assertEqual(len(kept), 6)
        self.assertIn(self.backups_keep.name, kept)
        # session-git merged oldest 2 removed, rest + uncertain remain
        self.assertFalse(self.merged_paths[0].exists())
        self.assertFalse(self.merged_paths[1].exists())
        self.assertTrue(self.merged_paths[2].exists())
        self.assertTrue(all(p.exists() for p in self.unmerged_paths))

        # second apply: idempotent, zero reclaimed
        proc, events3 = self.run_tool("--disk-free-gib", "8.0", "--apply", "--apply-ack", APPLY_ACK)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s3 = self.summary(events3)
        self.assertEqual(s3["reclaimed_bytes"], 0)
        self.assertEqual(s3.get("actions"), 0)
        self.assertTrue(all(p.exists() for p in self.unmerged_paths))

    def test_tiers_normal_low_critical_and_escape_logged(self):
        # normal: transcripts archive only; backups/session-git deferred
        proc, ev = self.run_tool("--disk-free-gib", "100")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s = self.summary(ev)
        self.assertEqual((s["tier"], s["escape"]), ("normal", "off"))
        self.assertTrue(any(e.get("action") == "archive" for e in self.items(ev)))
        self.assertFalse(any(e.get("action") == "delete-backup"
                             for e in self.items(ev)))
        self.assertTrue(any("defer-tier-normal" in e.get("reason", "")
                            for e in self.items(ev)))
        # low: backups + session-git allowed, old-archive deletion still deferred
        proc, ev = self.run_tool("--disk-free-gib", "9.0")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(self.summary(ev)["tier"], "low")
        self.assertTrue(any(e.get("action") == "delete-backup"
                            for e in self.items(ev)))
        self.assertTrue(any(e.get("action") == "reclaim-session-git"
                            for e in self.items(ev)))
        # critical: delete-expired-archive action allowed (none in fixture)
        proc, ev = self.run_tool("--disk-free-gib", "8.0")
        s = self.summary(ev)
        self.assertEqual(s["tier"], "critical")
        self.assertIn("delete_expired_archives=True", s.get("actions_log", ""))
        # escape: halt all deletion/actions and log explicitly
        before = tree_digest(self.tree)
        proc, ev = self.run_tool("--disk-free-gib", "8.0", "--apply", "--apply-ack", APPLY_ACK,
                                 env={"BRIDGE_DISK_RETENTION_DISABLED": "1"})
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s = self.summary(ev)
        self.assertEqual(s.get("escape"), "on")
        self.assertEqual(s.get("halted"), True)
        self.assertEqual(tree_digest(self.tree), before)
        self.assertIn("escape", proc.stdout.lower())

    def test_lock_held_skips_cleanly(self):
        self.lock.parent.mkdir(parents=True, exist_ok=True)
        fd = os.open(str(self.lock), os.O_RDWR | os.O_CREAT, 0o600)
        self.addCleanup(os.close, fd)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        proc, ev = self.run_tool("--disk-free-gib", "8.0", "--apply", "--apply-ack", APPLY_ACK)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s = self.summary(ev)
        self.assertEqual(s.get("skipped"), "lock-held")
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertTrue(self.settled.exists())

    def test_watermark_recovery_written_after_normal(self):
        inbox = self.tmp / "lane-inbox"
        proc, ev = self.run_tool(
            "--disk-free-gib", "8.0",
            "--lane-inbox-root", str(inbox),
            "--alert-cooldown-seconds", "3600")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertTrue(self.summary(ev).get("alert_written"))
        proc, ev = self.run_tool(
            "--disk-free-gib", "100",
            "--lane-inbox-root", str(inbox))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s = self.summary(ev)
        self.assertFalse(s.get("alert_triggered"))
        self.assertTrue(s.get("alert_recovery_written"), s)
        done = sorted((inbox / "disk-watermark-alerts").glob("*-done-*.json"))
        self.assertEqual(len(done), 1, done)
        doc = json.loads(done[0].read_text(encoding="utf-8"))
        self.assertEqual(doc.get("kind"), "done")
        self.assertEqual(doc.get("marker"), "DISK-WATERMARK-RECOVERED")
        self.assertEqual(doc.get("external_id"), "disk-retention")

    def test_missing_config_and_empty_tree_do_not_crash(self):
        empty = self.tmp / "empty"
        empty.mkdir()
        proc, ev = self.run_tool("--root", str(empty), "--config",
                                 str(self.tmp / "missing-policy.json"))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s = self.summary(ev)
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        proc, ev = self.run_tool("--root", str(empty))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(self.summary(ev).get("reclaimed_bytes"), 0)

    def test_dry_run_over_watermark_lists_inventory_with_sources_and_no_deletes(self):
        before_digest = tree_digest(self.tree)
        proc, ev = self.run_tool("--disk-free-bytes", str(8 * 1024 ** 3))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before_digest,
                         "over-watermark dry-run must list inventory without deleting")
        s = self.summary(ev)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertEqual(s.get("tier"), "critical")
        self.assertEqual(s["watermark"]["free_bytes"], 8 * 1024 ** 3)
        self.assertEqual(s["watermark"]["source"], "injected-bytes")
        self.assertEqual(
            s["watermark"]["thresholds_source"],
            "policy:%s:watermark" % POLICY)
        self.assertTrue(s["threshold_hits"]["watermark_low"])
        self.assertTrue(s["threshold_hits"]["watermark_critical"])
        self.assertEqual(s["retention"]["source"], "policy:%s" % POLICY)
        self.assertEqual(s["retention"]["schema"],
                         "bridge-disk-retention-policy/v1")
        self.assertEqual(s["retention"]["roots"]["transcripts"],
                         str(self.tree / "acp-transcripts"))
        self.assertEqual(s["retention"]["transcripts"]["archive_after_days"], 14)
        self.assertEqual(s["retention"]["session_backups"]["max_count"], 6)
        self.assertEqual(s["retention"]["session_git"]["keep_per_session"], 8)
        self.assertEqual(s["retention"]["max_reclaim_bytes"], 2147483648)
        self.assertIn("policy:%s:defaults.max_reclaim_bytes_per_round" % POLICY,
                      s["retention"]["max_reclaim_bytes_source"])
        prot = s["protection"]
        self.assertIn(os.path.abspath(os.path.expanduser("~/.local/.codeg")),
                      prot["codeg_data_paths"])
        self.assertTrue(prot["rollback_images"]["keep_live"])
        self.assertEqual(prot["rollback_images"]["keep_rollbacks"], 2)
        self.assertEqual(prot["rollback_images"]["handled_by"],
                         "deploy/image-retention.py")
        self.assertEqual(s["limit_hits"]["round_cap"], 0)
        self.assertGreater(s["reclaimed_bytes"], 0)
        self.assertTrue(self.settled.exists())
        self.assertTrue(self.inflight.exists())
        self.assertTrue(self.unsettled.exists())
        self.assertTrue(all(p.exists() for p in self.merged_paths))

    def test_watermark_alert_written_then_cooldown_and_normal_silent(self):
        inbox = self.tmp / "lane-inbox"
        before_digest = tree_digest(self.tree)
        proc, ev = self.run_tool(
            "--disk-free-gib", "8.0",
            "--lane-inbox-root", str(inbox),
            "--alert-cooldown-seconds", "3600")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before_digest,
                         "alerting must never mutate the retention tree")
        s = self.summary(ev)
        self.assertTrue(s.get("alert_triggered"))
        self.assertTrue(s.get("alert_written"))
        alerts = sorted((inbox / "disk-watermark-alerts").glob(
            "*-blocked-*.json"))
        self.assertEqual(len(alerts), 1)
        doc = json.loads(alerts[0].read_text(encoding="utf-8"))
        self.assertEqual(doc.get("marker"), "DISK-WATERMARK-CRITICAL-ALERT")
        self.assertEqual(doc.get("source"), "disk-retention")
        self.assertEqual(doc.get("tier"), "critical")
        self.assertEqual(doc.get("kind"), "blocked")

        # Same lane inbox within the cooldown: trigger stays true, no new file.
        proc, ev = self.run_tool(
            "--disk-free-gib", "8.0",
            "--lane-inbox-root", str(inbox),
            "--alert-cooldown-seconds", "3600")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s = self.summary(ev)
        self.assertTrue(s.get("alert_triggered"))
        self.assertFalse(s.get("alert_written"))
        self.assertEqual(s.get("alert_skipped"), "cooldown")
        self.assertEqual(len(list((inbox / "disk-watermark-alerts").glob(
            "*-blocked-*.json"))), 1)

        # Above both watermarks: no alert attempt at all.
        proc, ev = self.run_tool(
            "--disk-free-gib", "100", "--lane-inbox-root", str(inbox))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertFalse(self.summary(ev).get("alert_triggered"))

    def test_apply_without_ack_gate_is_refused_with_zero_writes(self):
        before_digest = tree_digest(self.tree)
        proc, ev = self.run_tool("--disk-free-gib", "8.0", "--apply")
        self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before_digest,
                         "a blocked apply gate must not touch the tree")
        s = self.summary(ev)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertTrue(s.get("apply_requested"))
        self.assertEqual(s.get("apply_gate"), "blocked")
        self.assertEqual(s.get("reclaimed_bytes"), 0)

    def test_disk_full_injected_zero_is_critical_dry_run_zero_mutation(self):
        before_digest = tree_digest(self.tree)
        proc, ev = self.run_tool("--disk-free-bytes", "0")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before_digest,
                         "disk-full dry-run must not mutate tree")
        s = self.summary(ev)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertEqual(s.get("tier"), "critical")
        self.assertEqual(s["watermark"]["free_bytes"], 0)
        self.assertEqual(s["watermark"]["source"], "injected-bytes")
        self.assertTrue(s["threshold_hits"]["watermark_low"])
        self.assertTrue(s["threshold_hits"]["watermark_critical"])
        self.assertGreaterEqual(s["limit_hits"]["total"], 0)
        self.assertTrue(self.settled.exists())
        self.assertTrue(self.backups_keep.exists())
        self.assertTrue(self.merged_paths[0].exists())

    def test_missing_directories_are_counted_and_rc_zero(self):
        empty = self.tmp / "missing-tree"
        empty.mkdir()
        before_digest = tree_digest(empty)
        proc, ev = self.run_tool("--root", str(empty),
                                 "--disk-free-gib", "8.0")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(empty), before_digest)
        s = self.summary(ev)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertEqual(s.get("missing_roots"), 4)
        self.assertEqual(s.get("roots_scanned"), 0)
        self.assertEqual(s.get("errors"), 0)
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertEqual(s.get("items"), 0)

    def test_round_cap_hits_counted_with_zero_mutation(self):
        before_digest = tree_digest(self.tree)
        proc, ev = self.run_tool("--disk-free-gib", "8.0",
                                 "--max-reclaim-bytes", "1")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before_digest)
        s = self.summary(ev)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertGreater(s["limit_hits"]["round_cap"], 0)
        self.assertEqual(s["limit_hits"]["total"],
                         s["limit_hits"]["round_cap"] +
                         s["limit_hits"]["protected_paths"])
        self.assertEqual(s["retention"]["max_reclaim_bytes"], 1)
        self.assertEqual(s["retention"]["max_reclaim_bytes_source"],
                         "cli:--max-reclaim-bytes")
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertEqual(s.get("actions"), 0)
        self.assertTrue(self.settled.exists())
        self.assertTrue(any("round-cap" in e.get("reason", "")
                            for e in self.items(ev)))

    def test_protected_codeg_data_is_never_actioned(self):
        fake_home = self.tmp / "fake-home"
        protected_root = fake_home / ".local" / ".codeg" / "acp-transcripts"
        protected_file = protected_root / "agent" / "protected-old.jsonl"
        write_transcript(protected_file)
        age_path(protected_file, 30)
        before_digest = tree_digest(protected_root)
        proc, ev = self.run_tool(
            "--disk-free-gib", "8.0",
            "--transcripts-root", str(protected_root),
            "--pi-root", str(self.tmp / "no-pi"),
            "--backups-root", str(self.tmp / "no-backups"),
            "--session-git-root", str(self.tmp / "no-git"),
            env={"HOME": str(fake_home)})
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(protected_root), before_digest)
        self.assertTrue(protected_file.exists())
        s = self.summary(ev)
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertEqual(s["limit_hits"]["protected_paths"], 1)
        self.assertIn(str(fake_home / ".local" / ".codeg"),
                      s["protection"]["codeg_data_paths"])
        self.assertTrue(any(
            e.get("path") == str(protected_file)
            and e.get("reason", "").startswith("protected-path:")
            for e in self.items(ev)))

    def test_expired_archive_delete_requires_index_and_decompress_verify(self):
        gz = self.tr / "old-archived.jsonl.gz"
        payload = b'{"kind":"turn_end"}\n' * 100
        with gzip.open(gz, "wb") as fh:
            fh.write(payload)
        age_path(gz, 120)
        # without index record -> skip, never delete
        proc, ev = self.run_tool("--disk-free-gib", "8.0", "--apply", "--apply-ack", APPLY_ACK)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertTrue(gz.exists())
        self.assertTrue(any(e.get("path") == str(gz)
                            and "index" in e.get("reason", "")
                            for e in self.items(ev)))
        # add valid index record -> dry-run candidate then apply deletes
        self.idx.write_text(json.dumps({
            "v": 1, "schema": "bridge-session-archive-index/v1",
            "action": "archive", "source": "transcripts",
            "archive_path": str(gz),
            "original_path": str(self.tr / "old-archived.jsonl"),
            "bytes_in": len(payload), "bytes_out": gz.stat().st_size,
        }) + "\n")
        proc, ev = self.run_tool("--disk-free-gib", "8.0",
                                 "--transcripts-root", str(self.tree / "acp-transcripts"),
                                 "--backups-root", str(self.tmp / "no-backups"),
                                 "--session-git-root", str(self.tmp / "no-git"))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertTrue(any(e.get("path") == str(gz)
                            and e.get("action") == "delete-expired-archive"
                            for e in self.items(ev)))
        proc, ev = self.run_tool("--disk-free-gib", "8.0", "--apply", "--apply-ack", APPLY_ACK,
                                 "--transcripts-root", str(self.tree / "acp-transcripts"),
                                 "--backups-root", str(self.tmp / "no-backups"),
                                 "--session-git-root", str(self.tmp / "no-git"))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertFalse(gz.exists())


if __name__ == "__main__":
    unittest.main(verbosity=2)
