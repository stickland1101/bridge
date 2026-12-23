#!/usr/bin/env python3
"""Regression tests for the channel-health probe schedule wiring.

Covers deploy/channel-health-probe/{install.sh,run-probe.sh} and the checked-in
systemd/cron shapes. Run: python3 deploy/test_channel_health_probe_install.py
"""
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
INSTALLER = ROOT / "deploy/channel-health-probe/install.sh"
RUNNER = ROOT / "deploy/channel-health-probe/run-probe.sh"
CRON = ROOT / "deploy/cron/bridge-channel-health-probe.cron"
SYSTEMD = ROOT / "deploy/systemd"
UNITS = ("bridge-channel-health-probe.service", "bridge-channel-health-probe.timer")


def run(args, env=None, check=False):
    full_env = os.environ.copy()
    if env:
        full_env.update(env)
    p = subprocess.run(args, text=True, capture_output=True, env=full_env)
    if check and p.returncode != 0:
        raise AssertionError(f"{args} rc={p.returncode}\nstdout={p.stdout}\nstderr={p.stderr}")
    return p


class InstallTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="channel-health-probe-test."))
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.cron_dir = self.tmp / "cron.d"
        self.systemd_dir = self.tmp / "systemd/user"
        self.log = self.tmp / "probe.log"

    def installer(self, *args, env=None, check=False):
        return run(["bash", str(INSTALLER), *args], env=env, check=check)

    def cron_target(self):
        return self.cron_dir / "bridge-channel-health-probe"

    def test_ensure_creates_then_idempotent_and_check(self):
        p = self.installer("--ensure", "--cron-dir", str(self.cron_dir), "--log", str(self.log))
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(self.cron_target().read_bytes(), CRON.read_bytes())
        self.assertIn(f"created {self.cron_target()}", p.stdout)

        p2 = self.installer("--ensure", "--cron-dir", str(self.cron_dir), "--log", str(self.log))
        self.assertEqual((p2.returncode, p2.stdout), (0, ""), p2.stderr)

        p3 = self.installer("--check", "--cron-dir", str(self.cron_dir), "--log", str(self.log))
        self.assertEqual(p3.returncode, 0, p3.stderr)
        self.assertIn("OK bridge-channel-health-probe", p3.stdout)

    def test_conflict_refused_then_enable_adopts(self):
        self.installer("--ensure", "--cron-dir", str(self.cron_dir), check=True)
        drifted = self.cron_target().read_text() + "# local drift\n"
        self.cron_target().write_text(drifted)

        p = self.installer("--ensure", "--cron-dir", str(self.cron_dir))
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("CONFLICT", p.stderr)
        self.assertEqual(self.cron_target().read_text(), drifted, "ensure must never overwrite a conflict")

        p2 = self.installer("--enable", "--cron-dir", str(self.cron_dir))
        self.assertEqual(p2.returncode, 0, p2.stderr)
        self.assertEqual(self.cron_target().read_bytes(), CRON.read_bytes())

    def test_escape_switch_removes_and_blocks_recreate(self):
        self.installer("--ensure", "--cron-dir", str(self.cron_dir), check=True)
        env = {"BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED": "1"}
        p = self.installer("--ensure", "--cron-dir", str(self.cron_dir), env=env)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertFalse(self.cron_target().exists())
        self.assertIn("removed", p.stdout)

        self.installer("--ensure", "--cron-dir", str(self.cron_dir), env=env, check=True)
        self.assertFalse(self.cron_target().exists())

        self.assertEqual(self.installer("--check", "--cron-dir", str(self.cron_dir), env=env).returncode, 0)
        self.assertNotEqual(self.installer("--check", "--cron-dir", str(self.cron_dir)).returncode, 0)

    def test_dry_run_writes_nothing(self):
        p = self.installer("--enable", "--dry-run", "--cron-dir", str(self.cron_dir))
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("dry-run:", p.stdout)
        self.assertFalse(self.cron_target().exists())

    def test_systemd_units_and_shape_agreement(self):
        p = self.installer("--ensure", "--systemd-dir", str(self.systemd_dir), "--no-activate")
        self.assertEqual(p.returncode, 0, p.stderr)
        for unit in UNITS:
            self.assertEqual((self.systemd_dir / unit).read_bytes(), (SYSTEMD / unit).read_bytes(), unit)
        p2 = self.installer("--check", "--systemd-dir", str(self.systemd_dir), "--no-activate")
        self.assertEqual(p2.returncode, 0, p2.stderr)

    def test_dual_scheduler_check_fails(self):
        self.installer("--ensure", "--cron-dir", str(self.cron_dir), check=True)
        self.installer("--ensure", "--systemd-dir", str(self.systemd_dir), "--no-activate", check=True)
        p = self.installer("--check", "--systemd-dir", str(self.systemd_dir),
                           "--cron-dir", str(self.cron_dir), "--no-activate")
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("DUAL-SCHEDULER", p.stderr)

    @unittest.skipUnless(Path("/usr/bin/flock").exists() and Path("/usr/bin/timeout").exists(),
                         "flock/timeout required for the runtime entrypoint")
    def test_runner_args_env_file_and_escape(self):
        home = self.tmp / "home"
        (home / ".config/bridge").mkdir(parents=True)
        record = self.tmp / "calls"
        fake = self.tmp / "bridge"
        fake.write_text(f"#!/bin/sh\nprintf '%s\\n' \"$*\" >> {record}\n")
        fake.chmod(0o755)
        env = {
            "HOME": str(home),
            "BRIDGE_BIN": str(fake),
            "BRIDGE_CHANNEL_HEALTH_LOCK": str(self.tmp / "probe.lock"),
            "BRIDGE_CHANNEL_HEALTH_TIMEOUT": "5",
        }

        p = run(["bash", str(RUNNER)], env=env)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(record.read_text().strip(), "channel-health probe")

        (home / ".config/bridge/channel-health.env").write_text(
            "BRIDGE_CHANNEL_HEALTH_CONFIG=/tmp/channel-health.json\n")
        p = run(["bash", str(RUNNER)], env=env)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertEqual(record.read_text().splitlines()[-1],
                         "channel-health probe -config /tmp/channel-health.json")

        # Escape is read from the sourced env file too, before any probe runs.
        (home / ".config/bridge/channel-health.env").write_text(
            "BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED=1\n")
        before = record.read_text()
        p = run(["bash", str(RUNNER)], env=env)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn("disabled", p.stderr)
        self.assertEqual(record.read_text(), before)


if __name__ == "__main__":
    unittest.main(verbosity=2)
