#!/usr/bin/env python3
"""Fail-first acceptance for bounded source-gone session-git retention.

Production shape (2026-12-23 control plane): session-git is multi-GiB and
most snapshots record repo paths from executor leases that no longer exist on
the control host. The old classifier returned ``uncertain-repo-missing``
forever, so the writer's per-session cap was never enforced on disk.

This test builds that shape and drives the real ``deploy/disk-retention.py``
CLI from a cold start (fresh lock/state/heartbeat/index for every run):

  * dry-run counts are explicit (files/bytes/candidates/source-gone),
  * age gate: recent source-gone rows stay inside the grace window,
  * size gate: newest recovery point and history byte budget are respected,
  * escape switch halts an apply invocation with zero writes,
  * apply on a disposable tree matches the inventory and is idempotent,
  * optional real-row evidence: set ``SG_REAL_ROOT`` to a real session-git
    directory; the test runs read-only dry-run, prints one evidence line and
    asserts the tree digest is unchanged.

On the pre-fix tree the dry-run summary has no ``session_git`` counters and
the production-shaped rows are all skipped, so the first test fails.
"""
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TOOL = ROOT / "deploy/disk-retention.py"
POLICY = ROOT / "deploy/disk-retention-policy.json"
APPLY_ACK = "keeper-reviewed-dryrun"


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


def age_path(path, hours):
    old = time.time() - float(hours) * 3600.0
    os.utime(path, (old, old))


class SessionGitNextAcceptance(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(
            prefix="session-git-next-acceptance-")
        self.tmp = Path(self._tmp.name)
        self.addCleanup(self._tmp.cleanup)
        self.tree = self.tmp / "tree"
        self.gitroot = self.tree / "session-git"
        self.gitroot.mkdir(parents=True)
        self.run_seq = 0

    # ---------------------------------------------------------------- helpers
    def snapshot(self, path, sid, trace, age_h, repo_path, dirty=False,
                 malformed=False, at=None):
        path.parent.mkdir(parents=True, exist_ok=True)
        if malformed:
            path.write_text("{not-json", encoding="utf-8")
        else:
            stamp = int(at if at is not None else time.time() - age_h * 3600)
            path.write_text(json.dumps({
                "version": 2, "sid": sid, "trace": trace, "at": stamp,
                "dirty": dirty,
                "repos": [{"path": str(repo_path), "head": "a" * 40,
                           "branch": "fix/next-1118", "dirty": dirty}],
            }), encoding="utf-8")
        age_path(path, age_h)
        return path

    def gone_path(self, tag):
        # Never create it: mirrors a reclaimed executor lease on the control
        # host, where the recorded worktree path no longer exists.
        return self.tmp / "gone" / tag

    def policy_with(self, **session_git):
        doc = json.loads(POLICY.read_text(encoding="utf-8"))
        doc.setdefault("session_git", {}).update(session_git)
        path = self.tmp / ("policy-%d.json" % self.run_seq)
        path.write_text(json.dumps(doc), encoding="utf-8")
        return path

    def run_tool(self, *extra, env=None, root=None, session_git_root=None,
                 policy=None):
        self.run_seq += 1
        d = self.tmp / ("run-%d" % self.run_seq)
        d.mkdir()
        cmd = [sys.executable, str(TOOL),
               "--config", str(policy or POLICY),
               "--root", str(root or self.tree),
               "--session-git-root", str(session_git_root or self.gitroot),
               "--index", str(d / "index.jsonl"),
               "--lock", str(d / "lock"),
               "--state", str(d / "state.json"),
               "--heartbeat", str(d / "heartbeat.json"),
               "--shadow-records", str(d / "shadow.json"),
               "--lane-inbox-root", str(d / "lane-inbox"),
               "--bridge-db", str(d / "bridge.db"),
               "--disk-free-gib", "8.0"] + list(extra)
        proc = subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True,
                              env=env, check=False)
        events = []
        for line in proc.stdout.splitlines():
            try:
                events.append(json.loads(line))
            except json.JSONDecodeError:
                pass
        summaries = [e for e in events if e.get("event") == "summary"]
        self.assertTrue(summaries, proc.stdout + proc.stderr)
        return proc, summaries[-1], d

    # ------------------------------------------------------------------ tests
    def test_current_production_shape_is_counted_and_reclaimable(self):
        """FAIL_TO_PASS: source-gone history must be counted, not kept forever."""
        sid = "01a2-real-shape"
        for i in range(8):
            self.snapshot(self.gitroot / sid / ("snapshot-%020d.json" % i),
                          sid, "trace-real", 240 - i * 6,
                          self.gone_path("lane-%d" % i))
        self.snapshot(self.gitroot / "trace-real.json", sid, "trace-real",
                      240, self.gone_path("latest"))
        before = tree_digest(self.tree)
        proc, s, d = self.run_tool()
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertEqual(s.get("tier"), "critical")
        sg = s.get("session_git") or {}
        self.assertGreaterEqual(sg.get("candidate_files", 0), 8, sg)
        self.assertGreater(sg.get("candidate_bytes", 0), 0, sg)
        self.assertGreaterEqual(sg.get("source_gone_candidate_files", 0), 8, sg)
        self.assertGreaterEqual(sg.get("source_gone_files", 0), 9, sg)
        self.assertGreater(s.get("reclaimed_bytes", 0), 0, s)
        # Cold-start evidence: no prior shadow record, dry-run writes the
        # would-delete inventory and predicts the same amount as the summary.
        shadow = json.loads((d / "shadow.json").read_text(encoding="utf-8"))
        self.assertGreaterEqual(shadow.get("would_delete_count", 0), 8)
        self.assertEqual(shadow.get("would_reclaim_bytes"),
                         s.get("reclaimed_bytes"))
        self.assertEqual(tree_digest(self.tree), before,
                         "dry-run must not change the tree")

    def test_age_gate_keeps_recent_source_gone_rows(self):
        sid = "01a2-recent"
        for i in range(3):
            self.snapshot(self.gitroot / sid / ("snapshot-%020d.json" % i),
                          sid, "trace-recent", 3 - i, self.gone_path("r%d" % i))
        proc, s, _ = self.run_tool()
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        sg = s.get("session_git") or {}
        self.assertEqual(sg.get("candidate_files"), 0, sg)
        self.assertGreaterEqual(sg.get("source_gone_files", 0), 3, sg)
        reasons = sg.get("skip_reasons") or {}
        # On the merged tree the 8272 ordering wins: a session whose newest
        # snapshot is inside settled_after_hours is protected as in-flight
        # before per-file classification, so the rows are kept via
        # protected_files instead of a source-gone skip reason.
        self.assertTrue(
            reasons.get("uncertain-source-gone-grace")
            or reasons.get("uncertain-not-settled")
            or sg.get("protected_files", 0) >= 3, sg)

    def test_size_gate_keeps_newest_and_honors_history_budget(self):
        # A real, merged repo keeps the visible-repo path active; a tiny byte
        # budget proves newest-first contiguous protection stops at the cap.
        repo = self.tmp / "repo"
        repo.mkdir()
        run = lambda *a: subprocess.run(["git", "-C", str(repo)] + list(a),
                                       stdout=subprocess.PIPE,
                                       stderr=subprocess.PIPE, check=True)
        run("init", "-b", "main")
        run("config", "user.email", "acceptance@example.invalid")
        run("config", "user.name", "acceptance")
        (repo / "f").write_text("x\n")
        run("add", "f")
        run("commit", "-m", "base")
        head = subprocess.check_output(
            ["git", "-C", str(repo), "rev-parse", "HEAD"], text=True).strip()
        sid = "01a2-visible"
        for i in range(6):
            p = self.gitroot / sid / ("snapshot-%020d.json" % i)
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(json.dumps({
                "version": 2, "sid": sid, "trace": "trace-visible",
                "at": int(time.time() - (100 - i) * 3600), "dirty": False,
                "repos": [{"path": str(repo), "head": head,
                           "branch": "main", "dirty": False}],
            }), encoding="utf-8")
            p.write_bytes(p.read_bytes() + b" " * 900)
            age_path(p, 100 - i)
        policy = self.policy_with(history_max_bytes=2500, keep_per_session=8)
        proc, s, _ = self.run_tool(policy=policy)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        sg = s.get("session_git") or {}
        # 1KiB newest + 1KiB second fit; the third would exceed 2500 bytes.
        self.assertEqual(sg.get("protected_files"), 2, sg)
        self.assertGreaterEqual(sg.get("candidate_files", 0), 4, sg)

    def test_escape_switch_halts_apply_with_zero_writes(self):
        sid = "01a2-escape"
        for i in range(4):
            self.snapshot(self.gitroot / sid / ("snapshot-%020d.json" % i),
                          sid, "trace-escape", 240 - i, self.gone_path("e%d" % i))
        before = tree_digest(self.tree)
        env = dict(os.environ, BRIDGE_DISK_RETENTION_DISABLED="1")
        proc, s, d = self.run_tool("--apply", "--apply-ack", APPLY_ACK,
                                  env=env)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(s.get("escape"), "on")
        self.assertTrue(s.get("halted"), s)
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertEqual(tree_digest(self.tree), before)
        for name in ("lock", "state.json", "heartbeat.json", "index.jsonl"):
            self.assertFalse((d / name).exists(), name)

    def test_apply_disposable_tree_matches_inventory_and_is_idempotent(self):
        sid = "01a2-apply"
        paths = []
        for i in range(6):
            paths.append(self.snapshot(
                self.gitroot / sid / ("snapshot-%020d.json" % i),
                sid, "trace-apply", 240 - i, self.gone_path("a%d" % i)))
        proc, s, _ = self.run_tool()
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        predicted = s.get("reclaimed_bytes", 0)
        self.assertGreater(predicted, 0)
        proc, s2, _ = self.run_tool("--apply", "--apply-ack", APPLY_ACK)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(s2.get("mode"), "apply")
        self.assertEqual(s2.get("reclaimed_bytes"), predicted)
        self.assertTrue(paths[-1].exists(), "newest recovery point must stay")
        self.assertFalse(paths[0].exists())
        proc, s3, _ = self.run_tool("--apply", "--apply-ack", APPLY_ACK)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(s3.get("reclaimed_bytes"), 0)
        self.assertEqual(s3.get("actions"), 0)

    @unittest.skipUnless(os.environ.get("SG_REAL_ROOT"),
                         "SG_REAL_ROOT not set (real-row evidence path)")
    def test_real_rows_coldstart_evidence_is_readonly(self):
        real = Path(os.environ["SG_REAL_ROOT"])
        if not real.is_dir():
            self.skipTest("SG_REAL_ROOT is not a directory: %s" % real)
        before = tree_digest(real)
        proc, s, _ = self.run_tool(session_git_root=real)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        sg = s.get("session_git") or {}
        self.assertGreater(sg.get("files", 0), 0, sg)
        self.assertGreater(sg.get("bytes", 0), 0, sg)
        self.assertEqual(tree_digest(real), before,
                         "real-row evidence must be read-only")
        print("REAL_ROWS_EVIDENCE " + json.dumps({
            "root": str(real),
            "files": sg.get("files"),
            "bytes": sg.get("bytes"),
            "source_gone_files": sg.get("source_gone_files"),
            "candidate_files": sg.get("candidate_files"),
            "candidate_bytes": sg.get("candidate_bytes"),
            "reclaimed_bytes": s.get("reclaimed_bytes"),
            "tree_unchanged": True,
        }, sort_keys=True))


if __name__ == "__main__":
    unittest.main(verbosity=2)
