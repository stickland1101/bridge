#!/usr/bin/env python3
"""RED-first fixtures for the disk-retention apply-gate fix (2026-12-22).

Two production-verify FAILs are pinned here before changing code:

1. expiry contradiction: policy shadow.exit_date=2026-12-29 exceeded the
   registry hard expiry 2026-12-28, and the cutover condition lacked a
   <=24h rollback/cutover exit;
2. apply unreachable / dual writers: checked-in cron+systemd and both deploy
   scripts left `--apply` opt-in only, while legacy archive/backups cron+units
   and the watermark governor still wrote through old `--apply` children.

After the fix the unified disk-retention owner is the single destructive
writer, deploy wiring defaults to the policy ack (CLI/installer stay dry-run
by default), legacy scheduled `--apply` lines are retired, and the shadow
exit has a <=24h rollback/verification exit.
"""
import json
import os
import re
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
POLICY = ROOT / "deploy/disk-retention-policy.json"
TOOL = ROOT / "deploy/disk-retention.py"
CRON = ROOT / "deploy/cron/bridge-disk-retention.cron"
SERVICE = ROOT / "deploy/systemd/bridge-disk-retention.service"
INSTALLER = ROOT / "deploy/disk-retention-cron/install.sh"
REGISTRY = ROOT / "docs/lifecycle-registry.md"
DOC = ROOT / "docs/disk-retention.md"
COMPOSE = ROOT / "deploy/docker/run-control-compose.sh"
DOCKER = ROOT / "deploy/docker/run-control-docker.sh"
ENV_EXAMPLE = ROOT / "deploy/docker/control.env.example"
GOVERNOR = ROOT / "deploy/disk-watermark-governor.py"
LEGACY_CRONS = [
    ROOT / "deploy/cron/bridge-session-archive-retention.cron",
    ROOT / "deploy/cron/bridge-session-backups-retention.cron",
]
LEGACY_SERVICES = [
    ROOT / "deploy/systemd/bridge-session-archive-retention.service",
    ROOT / "deploy/systemd/bridge-session-backups-retention.service",
]
ACK = "keeper-reviewed-dryrun"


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


def exec_start(path):
    for line in Path(path).read_text(encoding="utf-8").splitlines():
        if line.startswith("ExecStart="):
            return line
    return ""


class ApplyGateContractTest(unittest.TestCase):
    def test_shadow_exit_date_matches_registry_hard_expiry_and_24h_exit(self):
        policy = json.loads(POLICY.read_text(encoding="utf-8"))
        shadow = policy["shadow"]
        row = next(line for line in REGISTRY.read_text(encoding="utf-8").splitlines()
                   if line.startswith("| disk-retention-dryrun-owner |"))
        cells = [c.strip() for c in row.strip().strip("|").split("|")]
        expires = cells[5]
        self.assertEqual(shadow["exit_date"], "2026-12-28", shadow)
        self.assertTrue(expires.startswith("2026-12-28"), expires)
        self.assertLessEqual(shadow["exit_date"], "2026-12-28")
        self.assertIn("24h", shadow["cutover_condition"])
        self.assertIn("≤24h", shadow["cutover_condition"])
        for path in (POLICY, TOOL, DOC, REGISTRY):
            self.assertNotIn("2026-12-29", path.read_text(encoding="utf-8"),
                             f"stale shadow exit date in {path}")
        self.assertNotIn("production apply NOT enabled", row)
        self.assertNotIn("NOT an extension", row)
        # Control-plane evidence is absent, so the registry must not claim
        # production apply is enabled; repo wiring readiness is separate.
        self.assertIn("production apply enable is UNKNOWN", row)
        self.assertNotIn("production apply enabled", row)
        self.assertIn("≤24h", row)

    def test_production_apply_wiring_is_check_in_and_deploy_reachable(self):
        cron_line = schedule_lines(CRON)[0]
        self.assertIn("--apply", cron_line)
        self.assertIn(f"--apply-ack {ACK}", cron_line)
        self.assertIn("--heartbeat", cron_line)
        svc = exec_start(SERVICE)
        self.assertIn("--apply", svc)
        self.assertIn(f"--apply-ack {ACK}", svc)
        self.assertIn("--heartbeat", svc)
        for script in (COMPOSE, DOCKER):
            text = script.read_text(encoding="utf-8")
            self.assertIn("BRIDGE_DISK_RETENTION_APPLY_ACK", text)
            self.assertIn("RETENTION_ACK", text)
            self.assertIn("--apply --apply-ack", text)
            self.assertIn("disk-retention-policy.json", text)
            self.assertNotIn("审核后按 docs/disk-retention.md 切 --apply", text)
        env_text = ENV_EXAMPLE.read_text(encoding="utf-8")
        self.assertIn("BRIDGE_DISK_RETENTION_APPLY_ACK", env_text)

    def test_cli_and_installer_remain_safe_dry_run_defaults(self):
        # CLI without --apply is dry-run; installer --enable without --apply is
        # dry-run even when the checked-in source carries the active apply line.
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            cron_file = tmp / "bridge-disk-retention"
            log = tmp / "disk-retention.log"
            proc = subprocess.run(
                ["bash", str(INSTALLER), "--enable", "--cron-file", str(cron_file),
                 "--log", str(log)],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                check=False)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            lines = schedule_lines(cron_file)
            self.assertEqual(len(lines), 1, lines)
            self.assertNotIn("--apply", lines[0])
            self.assertIn("--heartbeat", lines[0])
            # Apply is reachable only with explicit ack.
            proc = subprocess.run(
                ["bash", str(INSTALLER), "--enable", "--apply", "--cron-file",
                 str(cron_file), "--log", str(log)],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                check=False)
            self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
            proc = subprocess.run(
                ["bash", str(INSTALLER), "--enable", "--apply", "--apply-ack",
                 ACK, "--cron-file", str(cron_file), "--log", str(log)],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                check=False)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            lines = schedule_lines(cron_file)
            self.assertEqual(len(lines), 1, lines)
            self.assertIn("--apply", lines[0])
            self.assertIn(f"--apply-ack {ACK}", lines[0])
            # Escape switch halts installed apply with zero writes.
            tool = subprocess.run(
                ["python3", str(TOOL), "--root", str(tmp / "missing-tree"),
                 "--index", str(tmp / "idx"), "--lock", str(tmp / "lock"),
                 "--state", str(tmp / "state.json"),
                 "--heartbeat", str(tmp / "heartbeat.json"),
                 "--disk-free-bytes", "0",
                 "--lane-inbox-root", str(tmp / "lane-inbox"),
                 "--apply", "--apply-ack", ACK],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                env={**os.environ, "BRIDGE_DISK_RETENTION_DISABLED": "1"},
                check=False)
            self.assertEqual(tool.returncode, 0, tool.stdout + tool.stderr)
            events = [json.loads(l) for l in tool.stdout.splitlines()
                      if l.startswith("{")]
            summary = [e for e in events if e.get("event") == "summary"][-1]
            self.assertEqual(summary.get("escape"), "on")
            self.assertTrue(summary.get("halted"))
            self.assertEqual(summary.get("reclaimed_bytes"), 0)
            self.assertFalse((tmp / "heartbeat.json").exists(),
                             "escape switch must not write heartbeat")
            self.assertFalse((tmp / "lock").exists())
            self.assertFalse((tmp / "state.json").exists())

    def test_legacy_scheduled_apply_writers_are_retired(self):
        for path in LEGACY_CRONS:
            for line in schedule_lines(path):
                self.assertNotIn("--apply", line, f"legacy dual writer: {path}")
        for path in LEGACY_SERVICES:
            self.assertNotIn("--apply", exec_start(path),
                             f"legacy dual writer: {path}")
        gov_text = GOVERNOR.read_text(encoding="utf-8")
        self.assertNotIn('"--apply"', gov_text)
        self.assertNotIn("tmp_retention_ran = True", gov_text)

    def test_watermark_governor_does_not_double_write_archive_or_tmp(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            tr = tmp / "transcripts"
            pi = tmp / "pi"
            tr.mkdir()
            pi.mkdir()
            old = tr / "agent" / "conv-old.jsonl"
            old.parent.mkdir(parents=True)
            old.write_text(
                json.dumps({"v": 1, "sessionId": "s1"}) + "\n"
                + json.dumps({"k": "turn_end", "n": 1}) + "\n",
                encoding="utf-8")
            ts = time.time() - 30 * 86400
            os.utime(old, (ts, ts))
            missing_tmp = tmp / "missing-tmp-root"
            proc = subprocess.run(
                ["python3", str(GOVERNOR), "--disk-free-gib", "9.0",
                 "--state", str(tmp / "state.json"),
                 "--lane-inbox-root", str(tmp / "lane-inbox"),
                 "--transcripts-root", str(tr), "--pi-root", str(pi),
                 "--archive-index", str(tmp / "archive-index.jsonl"),
                 "--archive-settle-seconds", "0",
                 "--tmp-artifacts-root", str(missing_tmp)],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                check=False)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            self.assertTrue(old.exists(), "governor must not archive directly")
            self.assertFalse(Path(str(old) + ".gz").exists())
            self.assertFalse((tmp / "archive-index.jsonl").exists())
            self.assertIn("delegated", proc.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
