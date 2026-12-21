#!/usr/bin/python3
"""Tests for deploy/promote-manifest-check.py (temp dirs only)."""
import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "promote-manifest-check.py")
COMPONENTS = ["bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"]


def write(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(text)


def make_obs(root):
    obs = os.path.join(root, "obs")
    for name in COMPONENTS:
        write(os.path.join(obs, name), name + "-artifact\n")
        write(os.path.join(obs, name + ".version"), name + "-v1\n")
    write(os.path.join(obs, "conf", "mode"), "prod\n")
    write(os.path.join(obs, "config-keys.json"),
          json.dumps([{"name": "BRIDGE_MODE", "source": "file:conf/mode"}]))
    return obs


class PromoteManifestCheckTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="test-promote-manifest-")
        self.root = self.tmp.name
        self.obs = make_obs(self.root)

    def tearDown(self):
        self.tmp.cleanup()

    def run_cli(self, *args, env=None):
        proc = subprocess.run(
            [sys.executable, SCRIPT, *args, "--work-dir", self.root],
            capture_output=True, text=True, timeout=30, env=env,
        )
        return proc, json.loads(proc.stdout) if proc.stdout.strip() else None

    def base_args(self, release="rel-test"):
        return ["--release-id", release, "--observe-dir", self.obs,
                "--config-key", "BRIDGE_MODE"]

    def test_no_baseline_is_unknown_exit_two(self):
        proc, report = self.run_cli(*self.base_args())
        self.assertEqual(proc.returncode, 2)
        self.assertEqual(report["status"], "UNKNOWN")
        self.assertEqual(report["comparison"]["status"], "UNKNOWN")
        self.assertEqual(report["rollback_point"]["status"], "UNKNOWN")

    def test_same_manifest_and_rollback_pass_exit_zero(self):
        proc, report = self.run_cli(*self.base_args())
        baseline = os.path.join(self.root, "baseline.json")
        write(baseline, json.dumps(report["manifest"], indent=2))
        proc, report = self.run_cli(
            *self.base_args(), "--baseline", baseline, "--previous-manifest", baseline)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(report["status"], "PASS")
        self.assertEqual(report["comparison"]["status"], "PASS")
        self.assertEqual(report["rollback_point"]["status"], "OK")
        self.assertEqual(report["config_diff_key_names"], ["BRIDGE_MODE"])
        for name in COMPONENTS:
            self.assertEqual(report["components"][name]["state"], "PASS")

    def test_drift_is_fail_exit_one(self):
        proc, report = self.run_cli(*self.base_args())
        baseline = os.path.join(self.root, "baseline.json")
        write(baseline, json.dumps(report["manifest"], indent=2))
        write(os.path.join(self.obs, "local_bin"), "drifted\n")
        proc, report = self.run_cli(*self.base_args(), "--baseline", baseline)
        self.assertEqual(proc.returncode, 1)
        self.assertEqual(report["status"], "FAIL")
        check = {c["name"]: c for c in report["comparison"]["checks"]}
        self.assertEqual(check["component:local_bin"]["state"], "FAIL")

    def test_missing_artifacts_are_unknown_never_pass(self):
        empty = os.path.join(self.root, "empty-obs")
        os.makedirs(empty)
        proc, report = self.run_cli(
            "--release-id", "rel-empty", "--observe-dir", empty,
            "--config-key", "BRIDGE_MODE")
        self.assertEqual(proc.returncode, 2)
        for name in COMPONENTS:
            self.assertEqual(report["components"][name]["state"], "UNKNOWN")
        self.assertEqual(report["control_plane"]["state"], "UNKNOWN")

    def test_config_secret_value_is_not_emitted(self):
        secret = "sk-FAKE_PROMOTE_SECRET_7c1d"
        env = dict(os.environ, PROMOTE_TEST_SECRET=secret)
        proc, report = self.run_cli(
            "--release-id", "rel-secret", "--observe-dir", self.obs,
            "--config-key", "PROMOTE_TEST_SECRET", env=env)
        self.assertEqual(proc.returncode, 2)
        self.assertNotIn(secret, proc.stdout)
        self.assertNotIn(secret, proc.stderr)
        keys = {k["name"]: k for k in report["manifest"]["config"]["keys"]}
        self.assertEqual(keys["PROMOTE_TEST_SECRET"]["source"], "env:PROMOTE_TEST_SECRET")
        self.assertRegex(keys["PROMOTE_TEST_SECRET"]["hash"], r"^[0-9a-f]{64}$")


if __name__ == "__main__":
    unittest.main()
