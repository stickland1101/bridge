#!/usr/bin/python3
"""Unit tests for deploy/disk-watermark-governor.py (stdlib unittest)."""
import importlib.util
import json
import os
import shutil
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = importlib.util.spec_from_file_location(
    "disk_watermark_governor",
    os.path.join(HERE, "disk-watermark-governor.py"))
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


def transcript(path, kind="turn_end"):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({"v": 1, "sessionId": "conv-gov"}) + "\n")
        fh.write(json.dumps({"k": kind, "n": 1}) + "\n")


def age(path, days):
    ts = time.time() - days * 86400
    os.utime(path, (ts, ts))


class GovernorTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="disk-governor-test-")
        self.tr = os.path.join(self.tmp, "transcripts")
        self.pi = os.path.join(self.tmp, "pi")
        os.makedirs(self.tr)
        os.makedirs(self.pi)
        self.state = os.path.join(self.tmp, "state", "governor.json")
        self.lane_root = os.path.join(self.tmp, "lane-inbox")
        self.idx = os.path.join(self.tmp, "state", "archive-index.jsonl")
        self.old_env = {k: os.environ.get(k) for k in (
            MOD.ENV_DISABLED, MOD.ENV_RUN_BELOW, MOD.ENV_ALERT_BELOW,
            MOD.ENV_COOLDOWN, MOD.ENV_ALERT_COOLDOWN, MOD.ENV_STATE,
            MOD.ENV_LANE_ROOT, MOD.ENV_TMP_ARTIFACTS_ROOT)}
        for k in self.old_env:
            os.environ.pop(k, None)

    def tearDown(self):
        for k, v in self.old_env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        shutil.rmtree(self.tmp, ignore_errors=True)

    def run_main(self, *extra):
        lines = []
        rc = MOD.main([
            "--state", self.state,
            "--lane-inbox-root", self.lane_root,
            "--transcripts-root", self.tr,
            "--pi-root", self.pi,
            "--archive-index", self.idx,
            "--archive-settle-seconds", "0",
        ] + list(extra), out=lines.append)
        return rc, "\n".join(lines)

    def test_defaults_and_threshold_validation(self):
        cfg = MOD.resolve_config(env={})
        self.assertEqual(cfg["run_below_gib"], 9.5)
        self.assertEqual(cfg["alert_below_gib"], 8.5)
        self.assertEqual(cfg["cooldown_seconds"], 3600)
        cfg = MOD.resolve_config("8", "9", env={})
        self.assertEqual((cfg["run_below_gib"], cfg["alert_below_gib"]),
                         (9.5, 8.5))
        self.assertTrue(cfg["warnings"])

    def test_below_run_delegates_archive_once_then_cooldown(self):
        old = os.path.join(self.tr, "agent", "conv-old.jsonl")
        transcript(old)
        age(old, 20)
        rc, text = self.run_main(
            "--disk-free-gib", "9.0", "--cooldown-seconds", "3600",
            "--alert-cooldown-seconds", "3600")
        self.assertEqual(rc, 0, text)
        self.assertIn("level=run", text)
        self.assertIn("retention triggered=true ran=false "
                      "skipped=delegated-to-disk-retention rc=none", text)
        # Single-writer convergence: governor never archives/deletes directly.
        self.assertTrue(os.path.exists(old))
        self.assertFalse(os.path.exists(old + ".gz"))
        self.assertFalse(os.path.exists(self.idx))
        self.assertIn("alert triggered=false", text)
        self.assertFalse(os.path.exists(self.lane_root))
        with open(self.state, "r", encoding="utf-8") as fh:
            state1 = json.load(fh)
        self.assertEqual(state1["last_status"]["level"], "run")
        self.assertFalse(state1["last_status"]["retention_ran"])
        self.assertEqual(state1["last_status"]["retention_skipped_reason"],
                         "delegated-to-disk-retention")
        # second immediate run: cooldown, still no child, no alert
        recent = os.path.join(self.tr, "agent", "conv-old2.jsonl")
        transcript(recent)
        age(recent, 20)
        rc, text = self.run_main("--disk-free-gib", "9.0",
                                 "--cooldown-seconds", "3600")
        self.assertEqual(rc, 0, text)
        self.assertIn("skipped=cooldown", text)
        self.assertTrue(os.path.exists(recent))
        self.assertTrue(os.path.exists(old))

    def test_below_alert_writes_lane_inbox_and_throttles(self):
        old = os.path.join(self.tr, "agent", "conv-crit.jsonl")
        transcript(old)
        age(old, 20)
        rc, text = self.run_main(
            "--disk-free-gib", "8.0", "--cooldown-seconds", "3600",
            "--alert-cooldown-seconds", "3600")
        self.assertEqual(rc, 0, text)
        self.assertIn("level=critical", text)
        self.assertIn("alert triggered=true written=true", text)
        self.assertTrue(os.path.exists(old))
        lane_dir = os.path.join(self.lane_root, MOD.LANE_ID)
        events = [n for n in os.listdir(lane_dir) if n.endswith(".json")]
        self.assertEqual(len(events), 1)
        self.assertRegex(events[0], r"^1-blocked-\d{8}T\d{6}Z\.json$")
        with open(os.path.join(lane_dir, events[0]), "r",
                  encoding="utf-8") as fh:
            ev = json.load(fh)
        self.assertEqual(ev["v"], 1)
        self.assertEqual(ev["lane_id"], MOD.LANE_ID)
        self.assertEqual(ev["external_id"], "disk-watermark-governor")
        self.assertEqual(ev["seq"], 1)
        self.assertEqual(ev["kind"], "blocked")
        self.assertEqual(ev["marker"], "DISK-WATERMARK-CRITICAL-ALERT")
        self.assertLess(ev["free_gib"], 8.5)
        # immediate second run: archive cooldown + alert cooldown, still one event
        rc, text = self.run_main("--disk-free-gib", "8.0")
        self.assertEqual(rc, 0, text)
        self.assertIn("skipped=cooldown", text)
        self.assertIn("written=false skipped=cooldown", text)
        events = [n for n in os.listdir(lane_dir) if n.endswith(".json")]
        self.assertEqual(len(events), 1)

    def test_alert_falls_back_to_status_file_when_lane_root_unwritable(self):
        blocker = os.path.join(self.tmp, "not-a-dir")
        with open(blocker, "w", encoding="utf-8") as fh:
            fh.write("x")
        rc, text = self.run_main("--disk-free-gib", "8.0",
                                 "--lane-inbox-root", blocker,
                                 "--dry-run")
        self.assertEqual(rc, 0, text)
        self.assertIn("alert triggered=true written=false", text)
        # dry-run writes nothing at all
        self.assertFalse(os.path.exists(self.state))
        rc, text = self.run_main("--disk-free-gib", "8.0",
                                 "--lane-inbox-root", blocker)
        self.assertEqual(rc, 0, text)
        self.assertIn("alert_fallback=true", text)
        with open(self.state, "r", encoding="utf-8") as fh:
            st = json.load(fh)["last_status"]
        self.assertTrue(st["alert_fallback"])
        self.assertEqual(st["alert_channel"], "status-file")
        self.assertTrue(st["alert_error"])

    def test_above_threshold_and_unknown_do_nothing(self):
        old = os.path.join(self.tr, "agent", "conv-ok.jsonl")
        transcript(old)
        age(old, 20)
        rc, text = self.run_main("--disk-free-gib", "9.6")
        self.assertEqual(rc, 0, text)
        self.assertIn("level=ok", text)
        self.assertTrue(os.path.exists(old))
        self.assertFalse(os.path.exists(self.lane_root))
        rc, text = self.run_main("--disk-path",
                                 os.path.join(self.tmp, "missing-path"))
        self.assertEqual(rc, 0, text)
        self.assertIn("level=unknown", text)
        self.assertTrue(os.path.exists(old))
        self.assertFalse(os.path.exists(self.lane_root))
        self.assertTrue(os.path.exists(self.state))


    def test_below_run_delegates_tmp_binaries_without_deleting(self):
        tmp_root = os.path.join(self.tmp, "host-tmp")
        os.makedirs(tmp_root)
        deploy_state = os.path.join(self.tmp, "bridge-deploy-state.json")

        def put(name, age_days):
            path = os.path.join(tmp_root, name)
            with open(path, "wb") as fh:
                fh.write(b"bin")
            ts = time.time() - age_days * 86400
            os.utime(path, (ts, ts))
            return path

        protected_old = put("acp-remote-aaaaaaa", 40)
        candidate = put("acp-remote-bbbbbbb", 30)
        keep1 = put("acp-remote-ccccccc", 20)
        keep2 = put("acp-remote-ddddddd", 10)
        unknown = put("acp-remote-NOTHEX1", 99)
        with open(deploy_state, "w", encoding="utf-8") as fh:
            json.dump({"newbin": protected_old}, fh)
        rc, text = self.run_main(
            "--disk-free-gib", "9.0",
            "--cooldown-seconds", "3600", "--alert-cooldown-seconds", "3600",
            "--tmp-artifacts-root", tmp_root,
            "--tmp-artifacts-min-age-hours", "24",
            "--tmp-artifacts-keep", "2",
            "--tmp-artifacts-deploy-state", deploy_state)
        self.assertEqual(rc, 0, text)
        self.assertIn("tmp-artifacts triggered=true ran=false "
                      "skipped=delegated-to-disk-retention rc=none", text)
        # Alert/delegated only: nothing under /tmp is deleted here.
        self.assertTrue(os.path.exists(protected_old))
        self.assertTrue(os.path.exists(candidate))
        self.assertTrue(os.path.exists(keep1))
        self.assertTrue(os.path.exists(keep2))
        self.assertTrue(os.path.exists(unknown))
        with open(self.state, "r", encoding="utf-8") as fh:
            st = json.load(fh)["last_status"]
        self.assertFalse(st["tmp_retention_ran"])
        self.assertIsNone(st["tmp_retention_rc"])
        self.assertEqual(st["tmp_retention_skipped_reason"],
                         "delegated-to-disk-retention")

        # Cooldown skips both delegated branches.
        candidate2 = put("acp-remote-eeeeeee", 31)
        rc, text = self.run_main(
            "--disk-free-gib", "9.0", "--cooldown-seconds", "3600",
            "--tmp-artifacts-root", tmp_root,
            "--tmp-artifacts-min-age-hours", "24",
            "--tmp-artifacts-keep", "2",
            "--tmp-artifacts-deploy-state", deploy_state)
        self.assertEqual(rc, 0, text)
        self.assertIn("tmp-artifacts triggered=true ran=false skipped=cooldown",
                      text)
        self.assertTrue(os.path.exists(candidate2))

    def test_tmp_root_missing_is_inert_and_returns_0(self):
        rc, text = self.run_main(
            "--disk-free-gib", "9.0", "--cooldown-seconds", "3600",
            "--tmp-artifacts-root",
            os.path.join(self.tmp, "missing-tmp-root"))
        self.assertEqual(rc, 0, text)
        self.assertIn("tmp-artifacts triggered=true ran=false "
                      "skipped=delegated-to-disk-retention rc=none", text)
        self.assertTrue(os.path.exists(self.state))

    def test_recovery_done_event_closes_critical(self):
        rc, text = self.run_main("--disk-free-gib", "8.0",
                                 "--alert-cooldown-seconds", "3600")
        self.assertEqual(rc, 0, text)
        lane_dir = os.path.join(self.lane_root, MOD.LANE_ID)
        self.assertEqual(len([n for n in os.listdir(lane_dir)
                              if n.endswith(".json")]), 1)
        # Disk recovers above the alert watermark: a done/close event must be
        # written so the consumer can clear the stale critical automatically.
        rc, text = self.run_main("--disk-free-gib", "9.0")
        self.assertEqual(rc, 0, text)
        self.assertIn("recovery written=true", text)
        events = sorted(n for n in os.listdir(lane_dir) if n.endswith(".json"))
        self.assertEqual(len(events), 2, events)
        self.assertRegex(events[1], r"^2-done-\d{8}T\d{6}Z\.json$")
        with open(os.path.join(lane_dir, events[1]), "r",
                  encoding="utf-8") as fh:
            ev = json.load(fh)
        self.assertEqual(ev["kind"], "done")
        self.assertEqual(ev["marker"], MOD.RECOVERY_MARKER)
        self.assertEqual(ev["external_id"], "disk-watermark-governor")
        # No second recovery event once the episode is closed.
        rc, text = self.run_main("--disk-free-gib", "9.0")
        self.assertEqual(rc, 0, text)
        self.assertEqual(len([n for n in os.listdir(lane_dir)
                              if n.endswith(".json")]), 2)

    def test_status_file_records_recovery_when_lane_unwritable(self):
        blocker = os.path.join(self.tmp, "not-a-dir")
        with open(blocker, "w", encoding="utf-8") as fh:
            fh.write("x")
        rc, text = self.run_main("--disk-free-gib", "8.0",
                                 "--lane-inbox-root", blocker)
        self.assertEqual(rc, 0, text)
        with open(self.state, "r", encoding="utf-8") as fh:
            st = json.load(fh)["last_status"]
        self.assertEqual(st["external_id"], "disk-watermark-governor")
        self.assertTrue(st["alert_fallback"])
        self.assertEqual(st["alert_event_kind"], "blocked")
        rc, text = self.run_main("--disk-free-gib", "99",
                                 "--lane-inbox-root", blocker)
        self.assertEqual(rc, 0, text)
        with open(self.state, "r", encoding="utf-8") as fh:
            st = json.load(fh)["last_status"]
        self.assertEqual(st["alert_event_kind"], "done")
        self.assertTrue(st["alert_recovery_fallback"])
        self.assertFalse(st["alert_fallback"])

    def test_escape_switch_zero_writes(self):
        os.environ[MOD.ENV_DISABLED] = "true"
        old = os.path.join(self.tr, "agent", "conv-esc.jsonl")
        transcript(old)
        age(old, 20)
        rc, text = self.run_main("--disk-free-gib", "7.0", "--archive-index",
                                 self.idx)
        self.assertEqual(rc, 0)
        self.assertIn("disabled=true", text)
        self.assertTrue(os.path.exists(old))
        self.assertFalse(os.path.exists(self.state))
        self.assertFalse(os.path.exists(self.lane_root))
        self.assertFalse(os.path.exists(self.idx))


if __name__ == "__main__":
    unittest.main(verbosity=2)
