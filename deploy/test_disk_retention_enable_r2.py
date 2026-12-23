#!/usr/bin/env python3
"""R2 production-enable wiring regressions for disk retention.

Fail-first gaps covered:
  * --check --apply used to pass with no heartbeat at all unless the caller
    remembered --require-fresh (compose skipped it when the file was absent).
  * the systemd ExecStart heartbeat uses the %h specifier, but the installer
    tested the literal string "%h/..." so an installed timer could never prove
    a real apply run.
  * the systemd installer only wrote unit files; it never enabled/started the
    timer, and --check --apply did not verify the timer was enabled+active.

Run: python3 deploy/test_disk_retention_enable_r2.py -v
"""
import json
import os
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
INSTALLER = ROOT / "deploy/disk-retention-cron/install.sh"
ACK = "keeper-reviewed-dryrun"
SCHEMA = "bridge-disk-retention-heartbeat/v1"


def write_heartbeat(path, mode="apply", gate="passed"):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps({
        "schema": SCHEMA,
        "ts": int(time.time()),
        "mode": mode,
        "apply_gate": gate,
    }) + "\n", encoding="utf-8")


class DiskRetentionEnableR2Test(unittest.TestCase):
    def run_installer(self, *args, env=None):
        e = dict(os.environ)
        if env:
            e.update(env)
        return subprocess.run(
            ["bash", str(INSTALLER), *map(str, args)],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            env=e, check=False)

    def fake_systemctl(self, root, timer_active=True):
        """Install a fake systemctl that records calls and reports timer state."""
        root = Path(root)
        bin_dir = root / "bin"
        bin_dir.mkdir()
        log = root / "systemctl.log"
        inactive_marker = root / "timer-inactive"
        if not timer_active:
            inactive_marker.write_text("inactive\n", encoding="utf-8")
        script = bin_dir / "systemctl"
        script.write_text(
            "#!/bin/sh\n"
            f"printf '%s\\n' \"$*\" >> {log}\n"
            "if [ \"$1\" = --user ]; then\n"
            "  shift\n"
            "  case \"$1\" in\n"
            "    is-enabled|is-active)\n"
            f"      [ -e {inactive_marker} ] && exit 1\n"
            "      exit 0 ;;\n"
            "  esac\n"
            "fi\n"
            "exit 0\n",
            encoding="utf-8")
        script.chmod(0o755)
        return bin_dir, log, inactive_marker

    def test_apply_check_requires_fresh_heartbeat_implicitly(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron = root / "cron.d/bridge-disk-retention"
            log = root / "state/disk-retention.log"
            heartbeat = root / "state/heartbeat.json"
            r = self.run_installer(
                "--enable", "--apply", "--apply-ack", ACK,
                "--cron-file", cron, "--log", log, "--no-smoke")
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            check = ("--check", "--apply", "--apply-ack", ACK,
                     "--cron-file", cron, "--log", log,
                     "--heartbeat", heartbeat, "--no-smoke")
            # Fail first: no --require-fresh was passed, but apply mode must
            # still refuse an installed schedule that never ran.
            r = self.run_installer(*check)
            self.assertNotEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("heartbeat missing", r.stderr)
            write_heartbeat(heartbeat)
            r = self.run_installer(*check)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("heartbeat fresh", r.stdout)
            write_heartbeat(heartbeat, mode="dry-run", gate="not-requested")
            r = self.run_installer(*check)
            self.assertNotEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("heartbeat not apply", r.stderr)

    def test_systemd_apply_check_expands_home_heartbeat(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            home = root / "home"
            home.mkdir()
            units = root / "units"
            env = {"HOME": str(home)}
            r = self.run_installer(
                "--enable", "--apply", "--apply-ack", ACK,
                "--systemd-dir", units, "--no-activate", env=env)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            heartbeat = (home / ".local/state/bridge/"
                         "disk-retention-heartbeat.json")
            write_heartbeat(heartbeat)
            # Fail first: ExecStart carries %h, which the installer used to
            # test literally, so this real fresh apply heartbeat was missed.
            r = self.run_installer(
                "--check", "--apply", "--apply-ack", ACK,
                "--systemd-dir", units, "--no-smoke", "--no-activate", env=env)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("heartbeat fresh", r.stdout)
            self.assertIn(str(heartbeat), r.stdout)

    def test_systemd_enable_activates_real_owner_timer(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            home = root / "home"
            home.mkdir()
            units = home / ".config/systemd/user"
            bin_dir, log, _ = self.fake_systemctl(root)
            env = {"HOME": str(home),
                   "PATH": "%s:%s" % (bin_dir, os.environ.get("PATH", ""))}
            # Fail first: previously --enable only wrote unit files and
            # printed a manual "next step", leaving the timer inactive.
            r = self.run_installer(
                "--enable", "--apply", "--apply-ack", ACK,
                "--systemd-dir", units, env=env)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertTrue(log.exists(), r.stdout + r.stderr)
            calls = log.read_text(encoding="utf-8")
            self.assertIn("--user daemon-reload", calls)
            self.assertIn("--user enable --now bridge-disk-retention.timer",
                          calls)

    def test_systemd_apply_check_requires_active_timer(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            home = root / "home"
            home.mkdir()
            units = home / ".config/systemd/user"
            bin_dir, _, inactive = self.fake_systemctl(root, timer_active=False)
            env = {"HOME": str(home),
                   "PATH": "%s:%s" % (bin_dir, os.environ.get("PATH", ""))}
            r = self.run_installer(
                "--enable", "--apply", "--apply-ack", ACK,
                "--systemd-dir", units, env=env)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            write_heartbeat(
                home / ".local/state/bridge/disk-retention-heartbeat.json")
            check = ("--check", "--apply", "--apply-ack", ACK,
                     "--systemd-dir", units, "--no-smoke")
            # Fail first: check used to ignore the inactive timer.
            r = self.run_installer(*check, env=env)
            self.assertNotEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("timer", r.stderr)
            inactive.unlink()
            r = self.run_installer(*check, env=env)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn("timer active", r.stdout)

    def test_compose_and_docker_require_fresh_for_apply(self):
        for rel in ("deploy/docker/run-control-compose.sh",
                    "deploy/docker/run-control-docker.sh"):
            text = (ROOT / rel).read_text(encoding="utf-8")
            self.assertIn('"$RETENTION_MODE" = apply', text, rel)
            self.assertNotIn(
                'if [ -f "$STATE/disk-retention-heartbeat.json" ]; then',
                text, rel)


if __name__ == "__main__":
    unittest.main()
