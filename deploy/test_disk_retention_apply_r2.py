#!/usr/bin/python3
"""R2 regressions for production retention apply enablement.

Fail-first gaps closed on top of the merged 8067/8096 baselines:
  * apply-ready heartbeat check was mode-blind (a fresh dry-run heartbeat was
    accepted as proof that the active apply schedule ran);
  * the policy shadow exit_date was metadata only (expired apply still
    deleted data);
  * there was no retention-exit command to disable only the managed schedule.

Also exercises a real disposable-root apply round with reclaimed-byte and
atomic evidence assertions.
"""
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
DISK = HERE / "disk-retention.py"
WRAPPER = HERE / "retention-apply-prod.py"
INSTALLER = HERE / "disk-retention-cron" / "install.sh"
POLICY = HERE / "disk-retention-policy.json"
ACK = "keeper-reviewed-dryrun"
SCHEMA = "bridge-disk-retention-heartbeat/v1"


def parse_events(text):
    out = []
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            out.append(json.loads(line))
        except ValueError:
            pass
    return out


def last_event(events, name):
    found = [e for e in events if e.get("event") == name]
    return found[-1] if found else {}


def age_days(path, days):
    ts = time.time() - days * 86400
    os.utime(path, (ts, ts))


def write_transcript(path, days=40, pad=400):
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({"v": 1, "sessionId": path.stem}) + "\n")
        for i in range(20):
            fh.write(json.dumps({"kind": "progress", "i": i,
                                 "pad": "x" * pad}) + "\n")
        fh.write(json.dumps({"kind": "turn_end", "n": 20}) + "\n")
    age_days(path, days)


def sha256(path):
    import hashlib
    h = hashlib.sha256()
    h.update(Path(path).read_bytes())
    return h.hexdigest()


def tree_files(root):
    return sorted(str(p.relative_to(root)) for p in Path(root).rglob("*"))


class RetentionApplyR2Test(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="retention-apply-r2-")
        self.tmp = Path(self._tmp.name)
        self.addCleanup(self._tmp.cleanup)
        self.tree = self.tmp / "tree"
        (self.tree / "acp-transcripts" / "a").mkdir(parents=True)
        self.transcript = self.tree / "acp-transcripts" / "a" / "old.jsonl"
        write_transcript(self.transcript)
        self.idx = self.tmp / "index.jsonl"
        self.lock = self.tmp / "retention.lock"
        self.state = self.tmp / "state.json"
        self.heartbeat = self.tmp / "heartbeat.json"
        self.inbox = self.tmp / "lane-inbox"
        self.cron = self.tmp / "bridge-disk-retention"
        self.log = self.tmp / "disk-retention.log"
        self.base_env = dict(os.environ)
        for key in ("BRIDGE_RETENTION_APPLY_DISABLED",
                    "BRIDGE_DISK_RETENTION_DISABLED",
                    "BRIDGE_IMAGE_RETENTION_DISABLED",
                    "BRIDGE_DISK_RETENTION_APPLY_ACK"):
            self.base_env.pop(key, None)

    def policy_with_exit(self, date, name="policy.json"):
        doc = json.loads(POLICY.read_text(encoding="utf-8"))
        doc["shadow"]["exit_date"] = date
        path = self.tmp / name
        path.write_text(json.dumps(doc), encoding="utf-8")
        return path

    def run_cmd(self, cmd, env=None, timeout=120):
        e = dict(self.base_env)
        if env:
            e.update(env)
        return subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True,
                              env=e, timeout=timeout, check=False)

    def write_hb(self, path, mode="apply", gate="passed"):
        doc = {"schema": SCHEMA, "ts": int(time.time()), "mode": mode,
               "apply_gate": gate}
        Path(path).write_text(json.dumps(doc), encoding="utf-8")

    def install(self, *extra):
        return self.run_cmd(["bash", str(INSTALLER), "--enable",
                             "--cron-file", str(self.cron),
                             "--log", str(self.log), "--no-smoke"] + list(extra))

    def check(self, *extra, env=None):
        return self.run_cmd(["bash", str(INSTALLER), "--check",
                             "--cron-file", str(self.cron),
                             "--log", str(self.log), "--no-smoke"] + list(extra),
                            env=env)

    def wrapper_cmd(self, policy, *extra):
        return [sys.executable, str(WRAPPER), "--config", str(policy),
                "--root", str(self.tree), "--index", str(self.idx),
                "--lock", str(self.lock), "--state", str(self.state),
                "--heartbeat", str(self.heartbeat),
                "--df-path", str(self.tmp),
                "--lane-inbox-root", str(self.inbox),
                "--no-alert", "--skip-images"] + list(extra)

    def test_enable_check_fail_first_then_apply_then_exit(self):
        # Fail first: default installer is dry-run only, so an apply check
        # must reject it even when a fresh apply heartbeat exists.
        self.assertEqual(self.install().returncode, 0)
        self.write_hb(self.heartbeat)
        r = self.check("--apply", "--apply-ack", ACK,
                       "--heartbeat", str(self.heartbeat),
                       "--require-fresh")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("未启用 --apply", r.stderr)

        # Explicit apply activation is reachable and checked.
        r = self.install("--apply", "--apply-ack", ACK,
                         "--heartbeat", str(self.heartbeat))
        self.assertEqual(r.returncode, 0, r.stderr)
        r = self.check("--apply", "--apply-ack", ACK,
                       "--heartbeat", str(self.heartbeat),
                       "--require-fresh")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("apply 模式", r.stdout)

        # Retention exit removes the managed schedule; apply check now fails.
        r = self.run_cmd(["python3", str(WRAPPER), "--exit-schedule",
                          "--config", str(self.policy_with_exit("2099-12-31")),
                          "--cron-file", str(self.cron),
                          "--log", str(self.log)])
        self.assertEqual(r.returncode, 0, r.stderr)
        ev = last_event(parse_events(r.stdout), "summary")
        self.assertEqual(ev.get("mode"), "exit")
        self.assertFalse(self.cron.exists())
        self.assertTrue(self.log.exists())
        r = self.check("--apply", "--apply-ack", ACK,
                       "--heartbeat", str(self.heartbeat),
                       "--require-fresh")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("not installed", r.stderr)

    def test_fresh_dryrun_heartbeat_is_not_apply_proof(self):
        self.assertEqual(self.install("--apply", "--apply-ack", ACK,
                                      "--heartbeat", str(self.heartbeat)
                                      ).returncode, 0)
        # Fail first: fresh dry-run heartbeat used to pass rc=0.
        self.write_hb(self.heartbeat, mode="dry-run", gate="not-requested")
        r = self.check("--apply", "--apply-ack", ACK,
                       "--heartbeat", str(self.heartbeat),
                       "--require-fresh")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("heartbeat not apply", r.stderr)
        self.assertIn("mode='dry-run'", r.stderr)

        # A blocked apply heartbeat is also not proof.
        self.write_hb(self.heartbeat, mode="apply", gate="blocked")
        r = self.check("--apply", "--apply-ack", ACK,
                       "--heartbeat", str(self.heartbeat),
                       "--require-fresh")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("heartbeat not apply", r.stderr)

        # A real apply heartbeat passes strict check; dry-run check remains
        # compatible with a fresh dry-run heartbeat.
        self.write_hb(self.heartbeat)
        r = self.check("--apply", "--apply-ack", ACK,
                       "--heartbeat", str(self.heartbeat),
                       "--require-fresh")
        self.assertEqual(r.returncode, 0, r.stderr)
        r = self.install()
        self.assertEqual(r.returncode, 0)
        self.write_hb(self.heartbeat, mode="dry-run", gate="not-requested")
        r = self.check("--heartbeat", str(self.heartbeat),
                       "--require-fresh")
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_expired_exit_blocks_direct_apply_with_zero_writes(self):
        expired = self.policy_with_exit("2026-12-01", "expired.json")
        before = sha256(self.transcript)
        cmd = [sys.executable, str(DISK), "--config", str(expired),
               "--root", str(self.tree), "--index", str(self.idx),
               "--lock", str(self.lock), "--state", str(self.state),
               "--lane-inbox-root", str(self.inbox), "--no-alert",
               "--disk-free-gib", "8.0", "--apply", "--apply-ack", ACK,
               "--now", "1798000000"]
        r = self.run_cmd(cmd)
        self.assertEqual(r.returncode, 2, r.stderr)
        events = parse_events(r.stdout)
        exit_ev = last_event(events, "retention_exit")
        self.assertEqual(exit_ev.get("state"), "expired")
        self.assertEqual(exit_ev.get("action"), "halt")
        s = last_event(events, "summary")
        self.assertEqual(s.get("mode"), "dry-run")
        self.assertTrue(s.get("halted"))
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertEqual(s.get("skipped"), "retention-exit-expired")
        self.assertTrue(s.get("retention_exit", {}).get("expired"))
        self.assertEqual(sha256(self.transcript), before)
        self.assertFalse(self.lock.exists())
        self.assertFalse(self.state.exists())
        self.assertFalse(self.heartbeat.exists())
        self.assertFalse(Path(str(self.transcript) + ".gz").exists())

    def test_wrapper_expired_exit_blocks_before_schedule_evidence_and_tree(self):
        expired = self.policy_with_exit("2026-12-01", "expired.json")
        evidence = self.tmp / "evidence.json"
        before = sha256(self.transcript)
        r = self.run_cmd(self.wrapper_cmd(
            expired, "--apply", "--apply-ack", ACK,
            "--now", "1798000000", "--install-schedule",
            "--cron-file", str(self.cron), "--log", str(self.log),
            "--evidence", str(evidence)))
        self.assertEqual(r.returncode, 2, r.stderr)
        events = parse_events(r.stdout)
        self.assertEqual(last_event(events, "retention_exit").get("state"),
                         "expired")
        s = last_event(events, "summary")
        self.assertEqual(s.get("skipped"), "retention-exit-expired")
        self.assertEqual(s.get("writes"), 0)
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        self.assertFalse(self.cron.exists())
        self.assertFalse(evidence.exists())
        self.assertFalse(self.heartbeat.exists())
        self.assertEqual(sha256(self.transcript), before)

        # Escape switch stays fully inert and takes precedence.
        r = self.run_cmd(self.wrapper_cmd(
            expired, "--apply", "--apply-ack", ACK,
            "--now", "1798000000", "--disabled",
            "--install-schedule", "--cron-file", str(self.cron),
            "--evidence", str(evidence)))
        self.assertEqual(r.returncode, 0, r.stderr)
        s = last_event(parse_events(r.stdout), "summary")
        self.assertEqual(s.get("escape"), "on")
        self.assertEqual(s.get("writes"), 0)
        self.assertFalse(self.cron.exists())
        self.assertFalse(evidence.exists())

    def test_exit_schedule_preserves_unrelated_and_escape_remains_inert(self):
        other = self.tmp / "unrelated-cron"
        other.write_text("* * * * * true\n", encoding="utf-8")
        self.assertEqual(self.install("--apply", "--apply-ack", ACK,
                                      "--heartbeat", str(self.heartbeat)
                                      ).returncode, 0)
        self.assertTrue(self.cron.exists())

        # Escape blocks even the schedule-exit write.
        r = self.run_cmd(self.wrapper_cmd(
            POLICY, "--exit-schedule", "--cron-file", str(self.cron),
            "--log", str(self.log)), env={"BRIDGE_RETENTION_APPLY_DISABLED": "1"})
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertTrue(self.cron.exists())

        # Exit is allowed even after hard expiry (no ack needed) and only
        # removes the managed target; unrelated files/log stay.
        r = self.run_cmd(self.wrapper_cmd(
            self.policy_with_exit("2026-12-01", "expired.json"),
            "--exit-schedule", "--cron-file", str(self.cron),
            "--log", str(self.log), "--now", "1798000000"))
        self.assertEqual(r.returncode, 0, r.stderr)
        ev = last_event(parse_events(r.stdout), "retention_exit")
        self.assertEqual(ev.get("action"), "schedule-disabled")
        self.assertFalse(self.cron.exists())
        self.assertTrue(other.exists())
        self.assertEqual(other.read_text(encoding="utf-8"),
                         "* * * * * true\n")
        self.assertTrue(self.log.exists())

        # Conflicting apply + exit is refused, zero writes.
        self.assertEqual(self.install("--apply", "--apply-ack", ACK
                                      ).returncode, 0)
        r = self.run_cmd(self.wrapper_cmd(
            POLICY, "--exit-schedule", "--apply", "--apply-ack", ACK,
            "--cron-file", str(self.cron)))
        self.assertEqual(r.returncode, 2)
        self.assertTrue(self.cron.exists())

    def test_real_apply_round_reclaims_bytes_and_writes_0600_evidence(self):
        policy = self.policy_with_exit("2099-12-31", "future.json")
        evidence = self.tmp / "evidence.json"
        before_size = self.transcript.stat().st_size
        r = self.run_cmd(self.wrapper_cmd(
            policy, "--apply", "--apply-ack", ACK,
            "--disk-free-gib", "100", "--evidence", str(evidence)))
        self.assertEqual(r.returncode, 0, r.stderr)
        events = parse_events(r.stdout)
        s = last_event(events, "summary")
        self.assertEqual(s.get("mode"), "apply")
        self.assertGreater(s.get("reclaimed_bytes", 0), 0)
        self.assertFalse(self.transcript.exists())
        gz = Path(str(self.transcript) + ".gz")
        self.assertTrue(gz.exists())
        self.assertGreater(before_size, gz.stat().st_size)
        self.assertTrue(evidence.exists())
        self.assertEqual(stat.S_IMODE(evidence.stat().st_mode), 0o600)
        doc = json.loads(evidence.read_text(encoding="utf-8"))
        self.assertEqual(doc.get("schema"), "retention-apply-evidence/v1")
        self.assertEqual(doc.get("disk", {}).get("summary", {})
                         .get("reclaimed_bytes"), s.get("reclaimed_bytes"))
        self.assertFalse(doc.get("retention_exit", {}).get("expired"))
        self.assertIn("before", doc.get("df", {}))
        self.assertIn("after", doc.get("df", {}))


if __name__ == "__main__":
    unittest.main()
