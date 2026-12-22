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
INSTALLER = ROOT / "deploy/disk-retention-cron/install.sh"
APPLY_ACK = "keeper-reviewed-dryrun"


def service_argv():
    for line in SERVICE.read_text(encoding="utf-8").splitlines():
        if line.startswith("ExecStart="):
            cmd = line.split("=", 1)[1]
            return shlex.split(cmd.replace("%h/bridge", str(ROOT)))
    raise AssertionError("no ExecStart in %s" % SERVICE)


def dry_run_argv(argv):
    """Strip apply gate flags so the same entrypoint runs as dry-run preview."""
    out = []
    skip = False
    for arg in argv:
        if skip:
            skip = False
            continue
        if arg == "--apply-ack":
            skip = True
            continue
        if arg.startswith("--apply-ack=") or arg == "--apply":
            continue
        out.append(arg)
    return out


def cron_argv(path=CRON):
    for line in Path(path).read_text(encoding="utf-8").splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if "=" in stripped.split(None, 1)[0]:
            continue  # SHELL=/PATH=/MAILTO= env lines
        cmd = stripped.split(">>", 1)[0]  # drop log redirection
        argv = shlex.split(cmd)[6:]  # 5 schedule fields + user
        return [a.replace("/home/collin/bridge", str(ROOT)) for a in argv]
    raise AssertionError("no active schedule line in %s" % path)


class DiskRetentionWiringTest(unittest.TestCase):
    def run_entrypoint(self, argv, tmp):
        home = tmp / "home"
        home.mkdir()
        inbox = tmp / "lane-inbox"
        env = dict(os.environ)
        env.update({"HOME": str(home), "TMPDIR": str(tmp / "tmpdir")})
        (tmp / "tmpdir").mkdir()
        env.pop("BRIDGE_DISK_RETENTION_DISABLED", None)
        # Remap every owner path spelling into the isolated HOME: %h for the
        # systemd unit and /home/collin for the cron line (heartbeat/log).
        args = [a.replace("%h", str(home)).replace("/home/collin", str(home))
                for a in argv] + [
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

    def test_owner_and_cron_entrypoints_are_the_same_apply_tool(self):
        svc = service_argv()
        cron = cron_argv()
        for argv in (svc, cron):
            self.assertEqual(Path(argv[1]).resolve(), TOOL.resolve(), argv)
            self.assertIn("--apply", argv)
            ack_idx = argv.index("--apply-ack")
            self.assertEqual(argv[ack_idx + 1], APPLY_ACK)
            self.assertIn("--heartbeat", argv)
        self.assertEqual(Path(svc[0]).name, "python3")
        self.assertIn("Unit=bridge-disk-retention.service",
                      TIMER.read_text(encoding="utf-8"))

    def test_each_entrypoint_really_starts_in_isolated_state(self):
        for label, argv in (("systemd", service_argv()), ("cron", cron_argv())):
            with self.subTest(label), tempfile.TemporaryDirectory() as td:
                proc, s = self.run_entrypoint(dry_run_argv(argv), Path(td))
                self.assertEqual(s.get("alert_lane_id"),
                                 "disk-watermark-alerts")
                self.assertEqual(s.get("alert_skipped"), "")
                self.assertEqual(proc.returncode, 0)

    def test_apply_entrypoints_escape_switch_halts_zero_writes(self):
        ack = APPLY_ACK
        for label, argv in (("systemd", service_argv()), ("cron", cron_argv())):
            with self.subTest(label), tempfile.TemporaryDirectory() as td:
                tmp = Path(td)
                home = tmp / "home"
                home.mkdir()
                env = dict(os.environ)
                env.update({"HOME": str(home), "TMPDIR": str(tmp / "tmpdir"),
                            "BRIDGE_DISK_RETENTION_DISABLED": "1"})
                (tmp / "tmpdir").mkdir()
                args = [a.replace("%h", str(home)).replace("/home/collin", str(home))
                        for a in argv] + [
                    "--root", str(tmp / "missing-tree"),
                    "--index", str(tmp / "index.jsonl"),
                    "--lock", str(tmp / "lock"),
                    "--state", str(tmp / "state.json"),
                    "--disk-free-bytes", "0",
                    "--lane-inbox-root", str(tmp / "lane-inbox"),
                ]
                proc = subprocess.run(args, stdout=subprocess.PIPE,
                                      stderr=subprocess.PIPE, text=True,
                                      env=env, check=False)
                events = [json.loads(l) for l in proc.stdout.splitlines()
                          if l.startswith("{")]
                summaries = [e for e in events if e.get("event") == "summary"]
                self.assertTrue(summaries, proc.stdout + proc.stderr)
                s = summaries[-1]
                self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                self.assertEqual(s.get("mode"), "dry-run")
                self.assertEqual(s.get("escape"), "on")
                self.assertTrue(s.get("halted"), s)
                self.assertEqual(s.get("reclaimed_bytes"), 0)
                self.assertFalse((tmp / "missing-tree").exists())
                self.assertFalse((tmp / "lock").exists())
                self.assertFalse((tmp / "state.json").exists())
                self.assertFalse((tmp / "lane-inbox").exists())
                self.assertFalse(
                    (home / ".local/state/bridge/disk-retention-heartbeat.json").exists(),
                    "escape switch must not write heartbeat")


    def test_installed_apply_owner_reclaims_synthetic_tree_and_records_watermark(self):
        """The installed owner, not a subcommand self-test, must really reclaim.

        Installs the apply owner into a temp cron target, takes the active line
        back out of that installed file, and runs it against a synthetic HOME
        tree (old settled transcript + excess backups). Asserts actual cleanup,
        the watermark heartbeat/state row and the alert, all isolated.
        """
        import time
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            home = tmp / "home"
            tr = home / ".local/share/codeg/acp-transcripts/agent"
            backups = home / ".local/state/colab-lab/session-backups"
            tr.mkdir(parents=True)
            backups.mkdir(parents=True)
            settled = tr / "settled-old.jsonl"
            settled.write_text(
                json.dumps({"v": 1, "sessionId": "s1"}) + "\n"
                + "".join(json.dumps({"kind": "progress", "i": i,
                                      "pad": "x" * 120}) + "\n"
                          for i in range(40))
                + json.dumps({"kind": "turn_end"}) + "\n")
            old = time.time() - 30 * 86400
            os.utime(settled, (old, old))
            for i in range(10):
                d = backups / ("202612%02d-000000" % (10 + i))
                d.mkdir()
                (d / "payload.bin").write_bytes(b"B" * 4096)
            (backups / "SETTLED-SESSIONS-MIGRATED").write_text("ok\n")
            cron_file = tmp / "cron.d/bridge-disk-retention"
            log = tmp / "state/disk-retention.log"
            proc = subprocess.run(
                ["bash", str(INSTALLER), "--enable", "--apply",
                 "--apply-ack", APPLY_ACK, "--cron-file", str(cron_file),
                 "--log", str(log)],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                check=False)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            argv = cron_argv(cron_file)
            state = tmp / "state.json"
            heartbeat = tmp / "heartbeat.json"
            inbox = tmp / "lane-inbox"
            args = argv + [
                "--index", str(tmp / "index.jsonl"),
                "--lock", str(tmp / "lock"),
                "--state", str(state),
                "--heartbeat", str(heartbeat),
                "--disk-free-gib", "8.0",
                "--lane-inbox-root", str(inbox),
            ]
            env = dict(os.environ)
            env.update({"HOME": str(home), "TMPDIR": str(tmp)})
            env.pop("BRIDGE_DISK_RETENTION_DISABLED", None)
            run = subprocess.run(args, stdout=subprocess.PIPE,
                                 stderr=subprocess.PIPE, text=True, env=env,
                                 check=False)
            self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
            events = []
            for line in run.stdout.splitlines():
                try:
                    events.append(json.loads(line))
                except json.JSONDecodeError:
                    pass
            summaries = [e for e in events if e.get("event") == "summary"]
            self.assertTrue(summaries, run.stdout + run.stderr)
            summary = summaries[-1]
            self.assertEqual(summary.get("mode"), "apply")
            self.assertGreater(summary.get("reclaimed_bytes", 0), 0)
            self.assertGreaterEqual(summary.get("actions", 0), 1)
            self.assertFalse(settled.exists(), "settled transcript not archived")
            self.assertTrue(Path(str(settled) + ".gz").exists())
            kept = [d for d in backups.iterdir()
                    if d.is_dir() and d.name.startswith("202612")]
            self.assertEqual(len(kept), 3, sorted(d.name for d in kept))  # count 6->3 metric correction
            saved = json.loads(state.read_text(encoding="utf-8"))
            self.assertEqual(saved["watermark"]["tier"], "critical")
            self.assertEqual(saved["mode"], "apply")
            beat = json.loads(heartbeat.read_text(encoding="utf-8"))
            self.assertEqual(beat["watermark"]["tier"], "critical")
            alerts = glob.glob(str(inbox / "disk-watermark-alerts" /
                                  "*-blocked-*.json"))
            self.assertEqual(len(alerts), 1, alerts)

if __name__ == "__main__":
    unittest.main()
