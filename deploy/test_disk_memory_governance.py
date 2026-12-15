#!/usr/bin/python3
"""Tests for deploy/disk-memory-governance.py (no network, temp dirs only)."""
import contextlib
import importlib.util
import io
import json
import os
import tempfile
import types
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = importlib.util.spec_from_file_location(
    "disk_memory_governance", os.path.join(HERE, "disk-memory-governance.py"))
GOV = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(GOV)

GIB = 1 << 30
MIB = 1 << 20


class DiskMemoryGovernanceTests(unittest.TestCase):
    def setUp(self):
        self.cfg = GOV.resolve_config(env={})
        self.tmp = tempfile.TemporaryDirectory(prefix="test-gov-")
        self.meminfo = os.path.join(self.tmp.name, "meminfo")
        self.write_meminfo(4000 * MIB)

    def tearDown(self):
        self.tmp.cleanup()

    def write_meminfo(self, available_bytes):
        with open(self.meminfo, "w", encoding="utf-8") as fh:
            fh.write(f"MemTotal:       16384000 kB\n"
                     f"MemAvailable:   {available_bytes // 1024} kB\n")

    def test_default_thresholds(self):
        self.assertEqual(self.cfg["disk_warn_gib"], 12.0)
        self.assertEqual(self.cfg["disk_critical_gib"], 8.0)
        self.assertEqual(self.cfg["mem_warn_mib"], 512)
        self.assertEqual(self.cfg["mem_critical_mib"], 256)

    def test_disk_boundaries_are_inclusive(self):
        for free_gib, expected in [
            (12.0, "warn"), (8.0, "critical"), (8.24, "warn"),
            (12.1, "ok"), (7.9, "critical"),
        ]:
            result = GOV.evaluate(int(free_gib * GIB), 108 * GIB, 4000 * MIB, self.cfg)
            self.assertEqual(result["disk"]["level"], expected, free_gib)

    def test_memory_boundaries_are_inclusive(self):
        for avail_mib, expected in [
            (512, "warn"), (256, "critical"), (512.1, "ok"),
            (256.1, "warn"), (600, "ok"),
        ]:
            result = GOV.evaluate(100 * GIB, 108 * GIB, int(avail_mib * MIB), self.cfg)
            self.assertEqual(result["mem"]["level"], expected, avail_mib)

    def test_disk_warn_triggers_low_risk_cleanup(self):
        result = GOV.evaluate(10 * GIB, 108 * GIB, 4000 * MIB, self.cfg)
        self.assertEqual(result["level"], "warn")
        self.assertTrue(result["cleanup_triggered"])
        self.assertIn("disk_free<=12.0GiB", result["triggers"])

    def test_memory_pressure_alone_alerts_without_cleanup(self):
        result = GOV.evaluate(100 * GIB, 108 * GIB, 200 * MIB, self.cfg)
        self.assertEqual(result["mem"]["level"], "critical")
        self.assertEqual(result["level"], "critical")
        self.assertFalse(result["cleanup_triggered"])
        self.assertEqual(result["triggers"], ["mem_available<=256MiB"])

    def test_overall_takes_worst_level(self):
        result = GOV.evaluate(100 * GIB, 108 * GIB, 400 * MIB, self.cfg)
        self.assertEqual(result["level"], "warn")
        self.assertFalse(result["cleanup_triggered"])
        result2 = GOV.evaluate(5 * GIB, 108 * GIB, 400 * MIB, self.cfg)
        self.assertEqual(result2["level"], "critical")
        self.assertTrue(result2["cleanup_triggered"])

    def test_unknown_probe_does_not_trigger_actions(self):
        result = GOV.evaluate(None, None, None, self.cfg)
        self.assertEqual(result["level"], "unknown")
        self.assertFalse(result["cleanup_triggered"])
        self.assertEqual(result["triggers"], [])

    def test_config_invalid_and_ordering_fallbacks(self):
        cfg = GOV.resolve_config("bad", "bad", "bad", "bad", env={})
        self.assertEqual(cfg["disk_warn_gib"], GOV.DEFAULT_DISK_WARN_GIB)
        self.assertEqual(cfg["disk_critical_gib"], GOV.DEFAULT_DISK_CRITICAL_GIB)
        self.assertEqual(cfg["mem_warn_mib"], GOV.DEFAULT_MEM_WARN_MIB)
        self.assertEqual(cfg["mem_critical_mib"], GOV.DEFAULT_MEM_CRITICAL_MIB)
        self.assertEqual(len(cfg["warnings"]), 4)
        cfg2 = GOV.resolve_config("10", "10", "512", "512", env={})
        self.assertEqual(len(cfg2["warnings"]), 2)
        self.assertEqual(cfg2["disk_warn_gib"], GOV.DEFAULT_DISK_WARN_GIB)

    def test_env_thresholds_override_defaults(self):
        cfg = GOV.resolve_config(env={
            GOV.ENV_DISK_WARN: "20",
            GOV.ENV_DISK_CRITICAL: "10",
            GOV.ENV_MEM_WARN: "600",
            GOV.ENV_MEM_CRITICAL: "300",
        })
        self.assertEqual(cfg["disk_warn_gib"], 20.0)
        self.assertEqual(cfg["disk_critical_gib"], 10.0)
        self.assertEqual(cfg["mem_warn_mib"], 600)
        self.assertEqual(cfg["mem_critical_mib"], 300)

    def test_read_mem_available(self):
        self.write_meminfo(333 * MIB)
        self.assertEqual(GOV.read_mem_available(self.meminfo), 333 * MIB)
        with tempfile.NamedTemporaryFile("w", delete=False) as fh:
            fh.write("MemTotal: 1 kB\n")
            name = fh.name
        try:
            self.assertIsNone(GOV.read_mem_available(name))
        finally:
            os.unlink(name)

    def test_default_actions_are_fixed_and_never_delete(self):
        actions = GOV.default_scripts()
        self.assertEqual([a[0] for a in actions],
                         ["transcript-retention", "provider-status-retention"])
        for _, script, args in actions:
            self.assertEqual(args, ["--apply"])
            self.assertNotIn("--apply-delete", args)
            self.assertTrue(script.endswith(".py"))
        self.assertFalse(any("rm" == arg for _, _, args in actions for arg in args))

    def test_run_actions_order_and_fake_runner(self):
        calls = []

        def runner(cmd):
            calls.append(cmd)
            return types.SimpleNamespace(returncode=0, stdout="ok\n", stderr="")

        lines = []
        results = GOV.run_actions(GOV.default_scripts(), runner=runner, out=lines.append)
        self.assertEqual(len(calls), 2)
        self.assertEqual([r["name"] for r in results],
                         ["transcript-retention", "provider-status-retention"])
        self.assertTrue(all(r["rc"] == 0 for r in results))
        self.assertEqual(lines[0].split()[1], "transcript-retention")

    def test_run_actions_reports_missing_script_and_exception(self):
        lines = []
        results = GOV.run_actions(
            [("missing", os.path.join(self.tmp.name, "missing.py"), ["--apply"])],
            runner=lambda cmd: None, out=lines.append)
        self.assertEqual(results[0]["rc"], 127)
        self.assertEqual(results[0]["error"], "script missing")

        script = os.path.join(self.tmp.name, "boom.py")
        with open(script, "w", encoding="utf-8") as fh:
            fh.write("")
        results2 = GOV.run_actions(
            [("boom", script, ["--apply"])],
            runner=lambda cmd: (_ for _ in ()).throw(RuntimeError("boom")),
            out=lambda _line: None)
        self.assertEqual(results2[0]["rc"], 126)
        self.assertIn("boom", results2[0]["error"])

    def test_cli_ok_does_not_run_actions(self):
        out = io.StringIO()
        with mock.patch.object(GOV, "read_disk_free", return_value=(100 * GIB, 108 * GIB)):
            with contextlib.redirect_stdout(out):
                rc = GOV.main(["--meminfo", self.meminfo, "--apply", "--json"])
        self.assertEqual(rc, 0)
        summary = json.loads(out.getvalue())
        self.assertFalse(summary["applied"])
        self.assertEqual(summary["action_results"], [])
        self.assertEqual(summary["level"], "ok")

    def test_cli_disk_warn_runs_both_actions(self):
        transcript = os.path.join(self.tmp.name, "tr.py")
        provider = os.path.join(self.tmp.name, "ps.py")
        for path in (transcript, provider):
            with open(path, "w", encoding="utf-8") as fh:
                fh.write("print('child-ok')\n")
        calls = []

        def runner(cmd):
            calls.append(cmd)
            return types.SimpleNamespace(returncode=0, stdout="child-ok\n", stderr="")

        out = io.StringIO()
        original_run_actions = GOV.run_actions
        with mock.patch.object(GOV, "read_disk_free", return_value=(10 * GIB, 108 * GIB)):
            with mock.patch.object(GOV, "run_actions") as run_actions:
                # Exercise the real orchestrator with a fake runner via main's
                # script overrides and a patched run_actions wrapper.
                def fake_run(scripts, out=None):
                    return original_run_actions(scripts, runner=runner,
                                                out=out or (lambda _l: None))
                run_actions.side_effect = fake_run
                with contextlib.redirect_stdout(out):
                    rc = GOV.main([
                        "--meminfo", self.meminfo, "--apply",
                        "--transcript-script", transcript,
                        "--provider-status-script", provider,
                    ])
        self.assertEqual(rc, 0)
        self.assertEqual(len(calls), 2)
        self.assertEqual(calls[0][1], transcript)
        self.assertEqual(calls[0][2], "--apply")
        self.assertEqual(calls[1][1], provider)
        self.assertEqual(calls[1][2], "--apply")
        self.assertIn("action transcript-retention rc=0", out.getvalue())
        self.assertNotIn("--apply-delete", " ".join(" ".join(c) for c in calls))

    def test_cli_memory_warn_only_does_not_run_actions(self):
        self.write_meminfo(400 * MIB)
        out = io.StringIO()
        with mock.patch.object(GOV, "read_disk_free", return_value=(100 * GIB, 108 * GIB)):
            with mock.patch.object(GOV, "run_actions") as run_actions:
                with contextlib.redirect_stdout(out):
                    rc = GOV.main(["--meminfo", self.meminfo, "--apply"])
        self.assertEqual(rc, 0)
        run_actions.assert_not_called()
        self.assertIn("actions=skipped", out.getvalue())

    def test_cli_action_failure_returns_3(self):
        provider = os.path.join(self.tmp.name, "ps.py")
        transcript = os.path.join(self.tmp.name, "tr.py")
        for path in (transcript, provider):
            with open(path, "w", encoding="utf-8") as fh:
                fh.write("")
        out = io.StringIO()
        with mock.patch.object(GOV, "read_disk_free", return_value=(5 * GIB, 108 * GIB)):
            with mock.patch.object(GOV, "run_actions") as run_actions:
                run_actions.return_value = [
                    {"name": "transcript-retention", "rc": 1},
                    {"name": "provider-status-retention", "rc": 0},
                ]
                with contextlib.redirect_stdout(out):
                    rc = GOV.main([
                        "--meminfo", self.meminfo, "--apply",
                        "--transcript-script", transcript,
                        "--provider-status-script", provider,
                    ])
        self.assertEqual(rc, 3)

    def test_cli_no_actions_and_unknown_probe(self):
        out = io.StringIO()
        with mock.patch.object(GOV, "read_disk_free", side_effect=OSError("probe-fail")):
            with contextlib.redirect_stdout(out):
                rc = GOV.main(["--meminfo", self.meminfo, "--no-actions"])
        self.assertEqual(rc, 0)
        self.assertIn("level=unknown", out.getvalue())


if __name__ == "__main__":
    unittest.main(verbosity=2)
