#!/usr/bin/python3
"""Acceptance and boundary tests for deploy/session-backups-retention.py.

Run: python3 deploy/test_session_backups_retention.py

FAIL_TO_PASS fixture: a backup root with 20 timestamp snapshots must be
trimmed down to the configured count after --apply once the settled-session
migration gate marker is open. Before the retention tool existed this failed
(tool missing / no cleanup). Boundary cases: empty root, non-matching names
untouched, symlinks never followed, newest snapshot never deleted, age and
total-byte limits, dry-run writes nothing, and closed migration gate blocks
all destructive deletion.
"""
import importlib.util
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_SCRIPT = _HERE / "session-backups-retention.py"


def _load():
    if not _SCRIPT.exists():
        raise FileNotFoundError("retention tool missing: %s" % _SCRIPT)
    spec = importlib.util.spec_from_file_location("session_backups_retention",
                                                  _SCRIPT)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class SessionBackupsRetentionTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = _load()

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name) / "session-backups"
        self.root.mkdir(parents=True)
        self.now = 1_800_000_000.0
        self.gate = Path(self._tmp.name) / "gate-ok"

    def make_gate(self, path=None, content="settled-sessions-migrated\n"):
        path = self.gate if path is None else path
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)
        return path

    def make_backup(self, name, *, age_hours=0.0, size=32, nfiles=1):
        d = self.root / name
        d.mkdir()
        for i in range(nfiles):
            p = d / ("file-%d" % i)
            p.write_bytes(b"x" * size)
        ts = self.now - age_hours * 3600
        os.utime(d, (ts, ts))
        return d

    def names(self, suffix=""):
        return sorted(p.name for p in self.root.iterdir()
                      if p.name.endswith(suffix))

    def run_tool(self, **kw):
        lines = []
        gate_path = kw.pop("gate_path", self.gate)
        if kw.pop("write_gate", True) and gate_path is not None:
            self.make_gate(gate_path)
        cfg = self.mod.Config(
            max_count=kw.pop("max_count", 6),
            max_age_hours=kw.pop("max_age_hours", 24.0),
            max_total_bytes=kw.pop("max_total_bytes", 1 << 30),
            warnings=[],
        )
        summary = self.mod.run(str(self.root), cfg,
                               apply=kw.pop("apply", True),
                               out=lines.append, now=self.now,
                               gate_path=gate_path, **kw)
        return summary, lines

    # --- FAIL_TO_PASS fixture: 20 snapshots trimmed to 6 newest ----------
    def test_fixture_20_backups_trimmed_to_count_by_apply(self):
        # Names spread over 2026-12-17, same naming shape as writer.
        for i in range(20):
            hh, mm = divmod(i * 30, 60)
            name = "20261217-%02d%02d00" % (17 + hh, mm) if hh < 7 \
                else "20261218-%02d%02d00" % (hh - 7, mm)
            self.make_backup(name, age_hours=(20 - i) * 0.25)
        foreign = self.root / "README.txt"
        foreign.write_text("keep me")
        latest = self.root / "latest"
        latest.symlink_to(self.root / "20261218-003000")

        summary, lines = self.run_tool(apply=True, max_count=6)
        backups = sorted(p.name for p in self.root.iterdir()
                         if p.is_dir() and not p.is_symlink())
        self.assertEqual(summary["deleted"], 14)
        self.assertEqual(len(backups), 6)
        self.assertEqual(len(lines), 1, "日志应只有一行：%r" % lines)
        self.assertIn("deleted=14", lines[0])
        # Newest snapshot must survive, foreign file/symlink untouched.
        self.assertIn("20261218-023000", backups)  # newest
        self.assertIn("20261218-003000", backups)  # latest target
        self.assertTrue((self.root / "20261218-023000").is_dir())
        self.assertEqual(foreign.read_text(), "keep me")
        self.assertTrue(latest.is_symlink())
        self.assertTrue(latest.resolve().is_dir())

    def test_dry_run_writes_nothing(self):
        for i in range(20):
            self.make_backup("20261217-%02d0000" % i)
        summary, lines = self.run_tool(apply=False, max_count=6)
        self.assertEqual(len([p for p in self.root.iterdir()
                              if p.is_dir()]), 20)
        self.assertEqual(summary["deleted"], 0)
        self.assertEqual(summary["would_delete"], 14)
        self.assertEqual(len(lines), 1)
        self.assertIn("mode=dry-run", lines[0])

    # --- age limit, newest never deleted ---------------------------------
    def test_age_limit_keeps_newest_even_if_all_expired(self):
        for i, age in enumerate([72.0, 48.0, 30.0]):
            self.make_backup("2026121%d-000000" % i, age_hours=age)
        summary, _ = self.run_tool(max_age_hours=24.0)
        remaining = sorted(p.name for p in self.root.iterdir() if p.is_dir())
        self.assertEqual(remaining, ["20261212-000000"])
        self.assertEqual(summary["deleted"], 2)
        self.assertEqual(summary["deleted_by_age"], 2)

    # --- total byte limit -------------------------------------------------
    def test_total_bytes_limit_keeps_newest_and_under_budget(self):
        for i in range(5):
            self.make_backup("20261217-%02d0000" % i, age_hours=5 - i,
                             size=50, nfiles=2)  # 100 bytes each
        summary, _ = self.run_tool(max_count=10, max_age_hours=24.0,
                                   max_total_bytes=250)
        remaining = sorted(p.name for p in self.root.iterdir() if p.is_dir())
        self.assertEqual(len(remaining), 2)
        self.assertIn("20261217-040000", remaining)  # newest kept
        self.assertGreaterEqual(summary["deleted_by_bytes"], 1)
        self.assertLessEqual(summary["remaining_bytes"], 250)

    # --- boundaries: empty root, foreign names, symlinks -----------------
    def test_empty_root_is_noop(self):
        summary, lines = self.run_tool()
        self.assertEqual(summary["kept"], 0)
        self.assertEqual(summary["deleted"], 0)
        self.assertEqual(len(lines), 1)
        self.assertEqual(list(self.root.iterdir()), [])

    def test_foreign_names_and_non_dirs_untouched(self):
        for i in range(8):
            self.make_backup("20261217-%02d0000" % i, age_hours=8 - i)
        foreign_dir = self.root / "not-a-backup"
        foreign_dir.mkdir()
        (foreign_dir / "keep").write_text("x")
        bad_short = self.root / "20261217-00000"
        bad_short.mkdir()
        file_like = self.root / "20261217-999999"
        file_like.write_text("regular file")
        self.run_tool(max_count=2)
        for p in (foreign_dir, bad_short, file_like):
            self.assertTrue(p.exists(), "%s 应保持不动" % p)
        backups = [p for p in self.root.iterdir()
                   if p.is_dir() and p.name.count("-") == 1
                   and len(p.name) == 15 and p.name != "not-a-backup"]
        self.assertEqual(len(backups), 2)
        self.assertIn("20261217-070000", [p.name for p in backups])

    def test_symlinks_are_never_followed_or_deleted_target(self):
        outside = Path(self._tmp.name) / "outside"
        outside.mkdir()
        sentinel = outside / "sentinel.txt"
        sentinel.write_text("do not delete")
        # A valid-looking timestamp name that is a symlink to outside.
        link_backup = self.root / "20261217-000000"
        link_backup.symlink_to(outside)
        # Real backups, newest kept; one contains a symlink to outside file.
        for i in range(1, 5):
            d = self.make_backup("20261217-%02d0000" % i, age_hours=5 - i)
            if i == 1:
                (d / "link-out").symlink_to(sentinel)
        summary, _ = self.run_tool(max_count=2)
        self.assertTrue(link_backup.is_symlink())
        self.assertTrue(sentinel.exists())
        self.assertEqual(sentinel.read_text(), "do not delete")
        self.assertEqual(summary["skipped"], 1)

    # --- settled-session migration gate ----------------------------------
    def test_apply_blocked_without_migration_gate_deletes_nothing(self):
        for i in range(5):
            self.make_backup("20261217-%02d0000" % i, age_hours=5 - i)
        summary, lines = self.run_tool(max_count=2, apply=True,
                                       write_gate=False)
        self.assertEqual(summary["gate"], "blocked")
        self.assertEqual(summary["gate_reason"], "gate-missing")
        self.assertEqual(summary["deleted"], 0)
        self.assertEqual(summary["would_delete"], 3)
        self.assertEqual(len([p for p in self.root.iterdir()
                              if p.is_dir()]), 5)
        self.assertIn("gate=blocked", lines[0])
        self.assertIn("gate_reason=gate-missing", lines[0])

    def test_dry_run_with_closed_gate_only_reports_candidates(self):
        for i in range(5):
            self.make_backup("20261217-%02d0000" % i, age_hours=5 - i)
        summary, lines = self.run_tool(max_count=2, apply=False,
                                       write_gate=False)
        self.assertEqual(summary["gate"], "blocked")
        self.assertEqual(summary["deleted"], 0)
        self.assertEqual(summary["would_delete"], 3)
        self.assertEqual(len([p for p in self.root.iterdir()
                              if p.is_dir()]), 5)
        self.assertIn("mode=dry-run", lines[0])
        self.assertIn("gate=blocked", lines[0])

    def test_default_root_gate_rejects_empty_and_symlink_markers(self):
        for i in range(3):
            self.make_backup("20261217-%02d0000" % i, age_hours=3 - i)
        gate = self.root / "SETTLED-SESSIONS-MIGRATED"
        summary, _ = self.run_tool(max_count=1, apply=True, gate_path=None,
                                   write_gate=False)
        self.assertEqual((summary["gate"], summary["gate_reason"]),
                         ("blocked", "gate-missing"))

        gate.write_text("")
        summary, _ = self.run_tool(max_count=1, apply=True, gate_path=None,
                                   write_gate=False)
        self.assertEqual(summary["gate_reason"], "gate-empty")

        gate.unlink()
        outside = Path(self._tmp.name) / "outside-gate"
        outside.write_text("ok")
        gate.symlink_to(outside)
        summary, _ = self.run_tool(max_count=1, apply=True, gate_path=None,
                                   write_gate=False)
        self.assertEqual(summary["gate_reason"], "gate-symlink")
        self.assertEqual(len([p for p in self.root.iterdir()
                              if p.is_dir()]), 3)

        gate.unlink()
        gate.write_text("settled sessions migrated\n")
        summary, _ = self.run_tool(max_count=1, apply=True, gate_path=None,
                                   write_gate=False)
        self.assertEqual(summary["gate"], "open")
        self.assertEqual(summary["deleted"], 2)
        self.assertTrue(gate.is_file())
        self.assertEqual(len([p for p in self.root.iterdir()
                              if p.is_dir()]), 1)

    def test_refuses_root_slash_or_symlink_root(self):
        rc = self.mod.main(["--root", "/"])
        self.assertEqual(rc, 2)
        link_root = Path(self._tmp.name) / "root-link"
        link_root.symlink_to(self.root)
        rc = self.mod.main(["--root", str(link_root)])
        self.assertEqual(rc, 2)

    def test_cli_apply_requires_gate_then_logs_one_line(self):
        for i in range(10):
            self.make_backup("20261217-%02d0000" % i, age_hours=10 - i)
        cmd = [sys.executable, str(_SCRIPT), "--root", str(self.root),
               "--max-count", "3", "--apply"]
        proc = subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True, check=False)
        self.assertEqual(proc.returncode, 3, proc.stderr)
        self.assertIn("migration gate closed", proc.stderr)
        self.assertEqual(len(proc.stdout.strip().splitlines()), 1,
                         proc.stdout)
        self.assertIn("gate=blocked", proc.stdout)
        self.assertIn("deleted=0", proc.stdout)
        self.assertEqual(len([p for p in self.root.iterdir()
                              if p.is_dir()]), 10)

        gate = self.root / "SETTLED-SESSIONS-MIGRATED"
        gate.write_text("settled sessions migrated\n")
        proc = subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True, check=False)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(len(proc.stdout.strip().splitlines()), 1,
                         proc.stdout)
        self.assertIn("gate=open", proc.stdout)
        self.assertIn("deleted=7", proc.stdout)
        self.assertEqual(len([p for p in self.root.iterdir()
                              if p.is_dir()]), 3)
        self.assertTrue(gate.is_file())


if __name__ == "__main__":
    unittest.main()
