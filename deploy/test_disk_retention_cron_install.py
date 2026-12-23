#!/usr/bin/env python3
"""Regression tests for deploy/disk-retention-cron/install.sh.

Run: python3 deploy/test_disk_retention_cron_install.py
"""
import hashlib
import json
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
INSTALLER = ROOT / "deploy/disk-retention-cron/install.sh"
CRON = ROOT / "deploy/cron/bridge-disk-retention.cron"
SYSTEMD_SERVICE = ROOT / "deploy/systemd/bridge-disk-retention.service"
SYSTEMD_TIMER = ROOT / "deploy/systemd/bridge-disk-retention.timer"


def sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def schedule_lines(path):
    lines = []
    for line in Path(path).read_text(encoding="utf-8").splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        first = stripped.split(None, 1)[0]
        if "=" in first:
            continue
        lines.append(line)
    return lines


class DiskRetentionCronInstallTest(unittest.TestCase):
    def run_installer(self, *args):
        return subprocess.run(
            ["bash", str(INSTALLER), *map(str, args)],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )

    def test_source_is_single_apply_schedule_line_with_dry_run_preview(self):
        lines = schedule_lines(CRON)
        self.assertEqual(len(lines), 1)
        line = lines[0]
        self.assertIn("--apply", line)
        self.assertIn("--apply-ack keeper-reviewed-dryrun", line)
        self.assertIn("--heartbeat", line)
        self.assertIn("/home/collin/bridge/deploy/disk-retention.py", line)
        self.assertIn("/home/collin/.local/state/bridge/disk-retention.log", line)
        # The commented dry-run preview line stays available for rollback /
        # installer default.
        self.assertIn("# */15 * * * * collin", CRON.read_text(encoding="utf-8"))

    def test_dry_run_is_write_free_and_previews_enable(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "etc/cron.d"
            log = root / "state/disk-retention.log"
            proc = self.run_installer(
                "--enable", "--dry-run", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("[dry-run] would create:", proc.stdout)
            self.assertIn("disk-retention.py", proc.stdout)
            self.assertFalse(cron_dir.exists())
            self.assertFalse(log.exists())

    def test_enable_is_idempotent_and_disable_removes_only_managed_file(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "cron.d"
            log = root / "state/disk-retention.log"
            cron_dir.mkdir()
            unrelated = cron_dir / "keep-me"
            unrelated.write_text("keep\n", encoding="utf-8")
            target = cron_dir / "bridge-disk-retention"

            for _ in range(2):
                proc = self.run_installer(
                    "--enable", "--cron-dir", cron_dir, "--log", log)
                self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertNotEqual(sha256(target), sha256(CRON))
            lines = schedule_lines(target)
            self.assertEqual(len(lines), 1)
            self.assertNotIn("--apply", lines[0])
            self.assertTrue(log.exists())

            proc = self.run_installer(
                "--status", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("与仓库源一致", proc.stdout)

            proc = self.run_installer(
                "--disable", "--dry-run", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue(target.exists())
            self.assertIn("[dry-run] would remove:", proc.stdout)

            proc = self.run_installer(
                "--disable", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse(target.exists())
            self.assertTrue(unrelated.exists())
            self.assertTrue(log.exists())

    def test_enable_overwrites_stale_duplicate_or_apply_lines(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            target = root / "bridge-disk-retention"
            target.write_text(
                (schedule_lines(CRON)[0] + " --apply\n") * 2,
                encoding="utf-8",
            )
            proc = self.run_installer(
                "--enable", "--cron-dir", root, "--log", root / "state/log")
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertNotEqual(sha256(target), sha256(CRON))
            self.assertEqual(len(schedule_lines(target)), 1)
            self.assertNotIn("--apply", schedule_lines(target)[0])

    def test_check_verifies_match_and_runs_readonly_dry_run_smoke(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/disk-retention.log"
            proc = self.run_installer(
                "--enable", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)

            proc = self.run_installer(
                "--check", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("installed:", proc.stdout)
            self.assertIn("默认 dry-run", proc.stdout)
            self.assertIn("dry-run smoke: ok", proc.stdout)

            with cron_file.open("a", encoding="utf-8") as fh:
                fh.write("\n# drift\n")
            proc = self.run_installer(
                "--check", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("drift:", proc.stderr)

    def test_check_no_smoke_skips_tool_and_rejects_apply_line(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/disk-retention.log"
            self.assertEqual(self.run_installer(
                "--enable", "--cron-file", cron_file, "--log", log).returncode, 0)
            proc = self.run_installer(
                "--check", "--no-smoke", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertNotIn("dry-run smoke", proc.stdout)

            unsafe_source = root / "unsafe.cron"
            unsafe_source.write_text(
                CRON.read_text(encoding="utf-8").replace(
                    "disk-retention.py ",
                    "disk-retention.py --apply ", 1),
                encoding="utf-8")
            with cron_file.open("w", encoding="utf-8") as fh:
                fh.write(unsafe_source.read_text(encoding="utf-8"))
            proc = self.run_installer(
                "--check", "--no-smoke", "--source", unsafe_source,
                "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("unsafe:", proc.stderr)

    def test_systemd_owner_enable_check_status_disable(self):
        with tempfile.TemporaryDirectory() as td:
            unit_dir = Path(td) / "systemd/user"
            proc = self.run_installer(
                "--enable", "--dry-run", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("[dry-run] would create:", proc.stdout)
            self.assertFalse(unit_dir.exists())

            for _ in range(2):
                proc = self.run_installer(
                    "--enable", "--systemd-dir", unit_dir)
                self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertNotEqual(sha256(unit_dir / SYSTEMD_SERVICE.name),
                                sha256(SYSTEMD_SERVICE))
            active_exec = [l for l in (unit_dir / SYSTEMD_SERVICE.name)
                           .read_text(encoding="utf-8").splitlines()
                           if l.startswith("ExecStart=")]
            self.assertEqual(len(active_exec), 1, active_exec)
            self.assertNotIn("--apply", active_exec[0])
            self.assertEqual(sha256(unit_dir / SYSTEMD_TIMER.name),
                             sha256(SYSTEMD_TIMER))

            proc = self.run_installer(
                "--check", "--no-smoke", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("installed:", proc.stdout)

            with (unit_dir / SYSTEMD_TIMER.name).open("a") as fh:
                fh.write("\n# drift\n")
            proc = self.run_installer(
                "--check", "--no-smoke", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("drift:", proc.stderr)

            proc = self.run_installer(
                "--disable", "--dry-run", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue((unit_dir / SYSTEMD_SERVICE.name).exists())
            self.assertIn("[dry-run] would remove:", proc.stdout)

            proc = self.run_installer("--disable", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse((unit_dir / SYSTEMD_SERVICE.name).exists())
            self.assertFalse((unit_dir / SYSTEMD_TIMER.name).exists())

    def test_systemd_check_smoke_writes_alert_and_rejects_apply(self):
        with tempfile.TemporaryDirectory() as td:
            unit_dir = Path(td) / "units"
            proc = self.run_installer("--enable", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            proc = self.run_installer("--check", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("alert=written", proc.stdout)

            svc = unit_dir / SYSTEMD_SERVICE.name
            lines = svc.read_text(encoding="utf-8").splitlines()
            for i, line in enumerate(lines):
                if line.startswith("ExecStart=") and "--apply" not in line:
                    lines[i] = line + " --apply"
                    break
            svc.write_text("\n".join(lines) + "\n", encoding="utf-8")
            proc = self.run_installer(
                "--check", "--no-smoke", "--systemd-dir", unit_dir)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("unsafe:", proc.stderr)

    def test_deploy_scripts_and_makefile_wire_disk_retention_cron(self):
        compose = (ROOT / "deploy/docker/run-control-compose.sh").read_text(encoding="utf-8")
        docker = (ROOT / "deploy/docker/run-control-docker.sh").read_text(encoding="utf-8")
        makefile = (ROOT / "Makefile").read_text(encoding="utf-8")
        for text in (compose, docker):
            self.assertIn("deploy/disk-retention-cron/install.sh --enable", text)
        self.assertIn("deploy/disk-retention-cron/install.sh --check", compose)
        for target in ("test-disk-retention-cron", "disk-retention-cron-install",
                       "disk-retention-cron-check",
                       "disk-retention-systemd-install",
                       "disk-retention-systemd-check"):
            self.assertIn(f"{target}:", makefile)
        # The owner path (systemd units) and the shadow registration must be
        # wired by the same installer / registry, not left as loose files.
        self.assertIn("--systemd-dir", INSTALLER.read_text(encoding="utf-8"))
        self.assertIn("disk-retention.py", SYSTEMD_SERVICE.read_text(encoding="utf-8"))
        self.assertIn("Unit=bridge-disk-retention.service",
                      SYSTEMD_TIMER.read_text(encoding="utf-8"))
        self.assertIn("disk-retention-dryrun-owner",
                      (ROOT / "docs/lifecycle-registry.md").read_text(encoding="utf-8"))

    def test_apply_activation_requires_ack_and_check_tracks_mode(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/disk-retention.log"
            # No ack: refused before any write.
            proc = self.run_installer(
                "--enable", "--apply", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
            self.assertFalse(cron_file.exists())
            # Wrong ack: refused before any write.
            proc = self.run_installer(
                "--enable", "--apply", "--apply-ack", "wrong",
                "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
            self.assertFalse(cron_file.exists())
            # Correct ack installs exactly one apply schedule.
            proc = self.run_installer(
                "--enable", "--apply", "--apply-ack", "keeper-reviewed-dryrun",
                "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            lines = schedule_lines(cron_file)
            self.assertEqual(len(lines), 1, lines)
            self.assertIn("--apply", lines[0])
            self.assertIn("--apply-ack keeper-reviewed-dryrun", lines[0])
            self.assertIn("--heartbeat", lines[0])
            # Checker must be told the intended mode; dry-run expectation on an
            # apply target is unsafe, not silently accepted.
            proc = self.run_installer(
                "--check", "--no-smoke", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("unsafe:", proc.stderr)
            heartbeat = root / "state/heartbeat.json"
            check_apply = (
                "--check", "--no-smoke", "--apply", "--apply-ack",
                "keeper-reviewed-dryrun", "--cron-file", cron_file,
                "--log", log, "--heartbeat", heartbeat)
            # --check --apply now always proves a real apply run, even without
            # an explicit --require-fresh (compose used to skip it when the
            # heartbeat file did not exist yet).
            proc = self.run_installer(*check_apply)
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("heartbeat missing", proc.stderr)
            heartbeat.parent.mkdir(parents=True, exist_ok=True)
            heartbeat.write_text(json.dumps({
                "schema": "bridge-disk-retention-heartbeat/v1",
                "ts": int(time.time()), "mode": "apply",
                "apply_gate": "passed"}), encoding="utf-8")
            proc = self.run_installer(*check_apply)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)

    def test_check_detects_missing_then_fresh_then_stale_heartbeat(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/disk-retention.log"
            heartbeat = root / "state/disk-retention-heartbeat.json"
            self.assertEqual(self.run_installer(
                "--enable", "--cron-file", cron_file, "--log", log).returncode, 0)
            base = ["--check", "--no-smoke", "--cron-file", cron_file,
                    "--log", log, "--heartbeat", heartbeat, "--require-fresh"]
            proc = self.run_installer(*base)
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("heartbeat missing", proc.stderr)
            heartbeat.parent.mkdir(parents=True, exist_ok=True)
            heartbeat.write_text('{"schema": "bridge-disk-retention-heartbeat/v1", "ts": %d}\n'
                                 % int(__import__("time").time()), encoding="utf-8")
            proc = self.run_installer(*base)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            self.assertIn("heartbeat fresh", proc.stdout)
            old = __import__("time").time() - 2 * 3600
            __import__("os").utime(heartbeat, (old, old))
            proc = self.run_installer(*base)
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("heartbeat stale", proc.stderr)

    def test_temp_crontab_file_two_installs_disable_and_uninstall(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/disk-retention.log"
            sums = []
            for _ in range(2):
                proc = self.run_installer(
                    "--enable", "--cron-file", cron_file, "--log", log)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                sums.append(sha256(cron_file))
            self.assertEqual(sums[0], sums[1])
            self.assertNotEqual(sha256(cron_file), sha256(CRON))
            self.assertEqual(len(schedule_lines(cron_file)), 1)
            self.assertNotIn("--apply", schedule_lines(cron_file)[0])

            proc = self.run_installer(
                "--enable", "--dry-run", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("[dry-run] would unchanged:", proc.stdout)

            proc = self.run_installer(
                "--uninstall", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse(cron_file.exists())
            self.assertTrue(log.exists())
            self.assertEqual(len(schedule_lines(log)), 0)

            proc = self.run_installer(
                "--disable", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("未安装", proc.stdout)


if __name__ == "__main__":
    unittest.main()
