#!/usr/bin/env python3
"""Cold-start wiring acceptance for disk retention.

FAIL_TO_PASS: no checked-in owner/cron entrypoint used to be executable as a
single command with an isolated state root, and no run proved the watermark
alert. This test extracts the real ExecStart from
deploy/systemd/bridge-disk-retention.service and the active schedule line from
deploy/cron/bridge-disk-retention.cron, asserts both are dry-run invocations of
the same tool, then executes each one with %h / the production repo prefix
remapped into this checkout and all mutable state redirected to a temp tree.

After the fix each entrypoint really starts: rc=0, summary mode=dry-run,
tier=critical from injected bytes, reclaimed_bytes=0, and exactly one
lane-inbox alert event written. No production path is touched.
"""
import glob
import json
import os
import shlex
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SERVICE = ROOT / "deploy/systemd/bridge-disk-retention.service"
TIMER = ROOT / "deploy/systemd/bridge-disk-retention.timer"
CRON = ROOT / "deploy/cron/bridge-disk-retention.cron"
TOOL = ROOT / "deploy/disk-retention.py"


def service_argv():
    for line in SERVICE.read_text(encoding="utf-8").splitlines():
        if line.startswith("ExecStart="):
            cmd = line.split("=", 1)[1]
            return shlex.split(cmd.replace("%h/bridge", str(ROOT)))
    raise AssertionError("no ExecStart in %s" % SERVICE)


def cron_argv():
    for line in CRON.read_text(encoding="utf-8").splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if "=" in stripped.split(None, 1)[0]:
            continue  # SHELL=/PATH=/MAILTO= env lines
        cmd = stripped.split(">>", 1)[0]  # drop log redirection
        argv = shlex.split(cmd)[6:]  # 5 schedule fields + user
        return [a.replace("/home/collin/bridge", str(ROOT)) for a in argv]
    raise AssertionError("no active schedule line in %s" % CRON)


class DiskRetentionWiringTest(unittest.TestCase):
    def run_entrypoint(self, argv, tmp):
        home = tmp / "home"
        home.mkdir()
        inbox = tmp / "lane-inbox"
        env = dict(os.environ)
        env.update({"HOME": str(home), "TMPDIR": str(tmp / "tmpdir")})
        (tmp / "tmpdir").mkdir()
        env.pop("BRIDGE_DISK_RETENTION_DISABLED", None)
        args = list(argv) + [
            "--root", str(tmp / "missing-tree"),
            "--index", str(tmp / "index.jsonl"),
            "--lock", str(tmp / "lock"),
            "--state", str(tmp / "state.json"),
            "--disk-free-bytes", "0",
            "--lane-inbox-root", str(inbox),
        ]
        proc = subprocess.run(args, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True, env=env,
                              check=False)
        events = []
        for line in proc.stdout.splitlines():
            try:
                events.append(json.loads(line))
            except json.JSONDecodeError:
                pass
        summaries = [e for e in events if e.get("event") == "summary"]
        self.assertTrue(summaries, proc.stdout + proc.stderr)
        s = summaries[-1]
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertEqual(s.get("tier"), "critical")
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertTrue(s.get("alert_triggered"), s)
        self.assertTrue(s.get("alert_written"), s)
        alerts = glob.glob(str(inbox / "disk-watermark-alerts" /
                              "*-blocked-*.json"))
        self.assertEqual(len(alerts), 1, alerts)
        doc = json.loads(Path(alerts[0]).read_text(encoding="utf-8"))
        self.assertEqual(doc.get("source"), "disk-retention")
        self.assertEqual(doc.get("marker"), "DISK-WATERMARK-CRITICAL-ALERT")
        return proc, s

    def test_owner_and_cron_entrypoints_are_the_same_dry_run_tool(self):
        svc = service_argv()
        cron = cron_argv()
        for argv in (svc, cron):
            self.assertEqual(Path(argv[1]).resolve(), TOOL.resolve(), argv)
            self.assertNotIn("--apply", argv)
            self.assertNotIn("--apply-ack", argv)
        self.assertEqual(Path(svc[0]).name, "python3")
        self.assertIn("Unit=bridge-disk-retention.service",
                      TIMER.read_text(encoding="utf-8"))

    def test_each_entrypoint_really_starts_in_isolated_state(self):
        for label, argv in (("systemd", service_argv()), ("cron", cron_argv())):
            with self.subTest(label), tempfile.TemporaryDirectory() as td:
                proc, s = self.run_entrypoint(argv, Path(td))
                self.assertEqual(s.get("alert_lane_id"),
                                 "disk-watermark-alerts")
                self.assertEqual(s.get("alert_skipped"), "")
                self.assertEqual(proc.returncode, 0)


if __name__ == "__main__":
    unittest.main()
