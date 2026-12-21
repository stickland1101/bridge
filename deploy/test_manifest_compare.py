#!/usr/bin/python3
"""Tests for deploy/manifest_compare.py (no network, temp dirs only)."""
import copy
import importlib.util
import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "manifest_compare.py")
SPEC = importlib.util.spec_from_file_location("manifest_compare", SCRIPT)
MC = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MC)

COMPONENTS = ["bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"]
TAG_COMPONENTS = {"bridge_image", "colab_harness"}
FAKE_SECRET = "ghp_FAKE_MANIFEST_COMPARE_SECRET_91af4c"
FAKE_CONFIG_VALUE = "sk-FAKE_COMPARE_FILE_SECRET_31b7e2"


def sha(ch):
    return (ch * 64)[:64]


def make_manifest(release_id="rel-current"):
    components = {}
    for idx, name in enumerate(COMPONENTS):
        field = "tag" if name in TAG_COMPONENTS else "version"
        components[name] = {
            field: f"{name}-v1",
            "sha256": sha(str(idx + 1)),
        }
    return {
        "version": 1,
        "created_at": "2026-12-18T00:00:00Z",
        "release_id": release_id,
        "components": components,
        "config": {
            "keys": [
                {"name": "BRIDGE_MODE", "source": "env:BRIDGE_MODE", "hash": sha("a")},
                {"name": "BRIDGE_TOKEN", "source": "file:/etc/bridge/relay.env", "hash": sha("b")},
            ]
        },
        "known_good": "rel-baseline",
        "rollback": {},
    }


def write_manifest(root, name, manifest):
    path = os.path.join(root, name)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(manifest, fh, indent=2)
        fh.write("\n")
    return path


class ManifestCompareTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="test-manifest-compare-")
        self.root = self.tmp.name

    def tearDown(self):
        self.tmp.cleanup()

    def run_cli(self, current, baseline):
        return subprocess.run(
            [sys.executable, SCRIPT, current, baseline],
            capture_output=True, text=True, timeout=20,
        )

    def run_pair(self, current, baseline):
        current_path = write_manifest(self.root, "current.json", current)
        baseline_path = write_manifest(self.root, "baseline.json", baseline)
        proc = self.run_cli(current_path, baseline_path)
        report = json.loads(proc.stdout)
        return proc, report

    def test_identical_manifests_are_pass_exit_zero(self):
        manifest = make_manifest()
        proc, report = self.run_pair(copy.deepcopy(manifest), copy.deepcopy(manifest))
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(report["status"], "PASS")
        self.assertEqual(len(report["checks"]), 7)
        self.assertTrue(all(c["state"] == "PASS" for c in report["checks"]))
        self.assertEqual(report["summary"], {"PASS": 7, "FAIL": 0, "UNKNOWN": 0})

    def test_component_drift_is_fail_exit_one(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        current["components"]["lease_bin"]["version"] = "lease-bin-v2"
        current["components"]["bridge_image"]["sha256"] = sha("f")
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(report["status"], "FAIL")
        by_name = {c["name"]: c for c in report["checks"]}
        self.assertEqual(by_name["component:lease_bin"]["state"], "FAIL")
        self.assertIn("lease-bin-v2", by_name["component:lease_bin"]["actual"])
        self.assertEqual(by_name["component:bridge_image"]["state"], "FAIL")
        self.assertEqual(by_name["component:local_bin"]["state"], "PASS")

    def test_config_hash_drift_is_fail_exit_one(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        current["config"]["keys"][1]["hash"] = sha("c")
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 1, proc.stderr)
        by_name = {c["name"]: c for c in report["checks"]}
        self.assertEqual(by_name["config:BRIDGE_TOKEN"]["state"], "FAIL")
        self.assertIn("hash mismatch", by_name["config:BRIDGE_TOKEN"]["reason"])
        self.assertEqual(by_name["config:BRIDGE_MODE"]["state"], "PASS")

    def test_missing_component_is_unknown_exit_two_not_pass(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        del current["components"]["lease_bin"]
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 2, proc.stderr)
        self.assertEqual(report["status"], "UNKNOWN")
        by_name = {c["name"]: c for c in report["checks"]}
        self.assertEqual(by_name["component:lease_bin"]["state"], "UNKNOWN")
        self.assertNotEqual(by_name["component:lease_bin"]["state"], "PASS")
        self.assertEqual(by_name["component:bridge_image"]["state"], "PASS")

    def test_unknown_component_value_is_unknown_exit_two(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        current["components"]["acp_remote"]["sha256"] = "UNKNOWN"
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 2, proc.stderr)
        by_name = {c["name"]: c for c in report["checks"]}
        self.assertEqual(by_name["component:acp_remote"]["state"], "UNKNOWN")

    def test_missing_manifest_file_is_unknown_exit_two(self):
        baseline_path = write_manifest(self.root, "baseline.json", make_manifest())
        missing = os.path.join(self.root, "does-not-exist.json")
        proc = self.run_cli(missing, baseline_path)
        self.assertEqual(proc.returncode, 2, proc.stderr)
        report = json.loads(proc.stdout)
        self.assertEqual(report["status"], "UNKNOWN")
        self.assertTrue(report["checks"])
        self.assertTrue(all(c["state"] == "UNKNOWN" for c in report["checks"]))
        self.assertIn("missing", json.dumps(report).lower())

    def test_malformed_manifest_json_is_unknown_exit_two(self):
        current_path = os.path.join(self.root, "bad.json")
        with open(current_path, "w", encoding="utf-8") as fh:
            fh.write("{not json")
        baseline_path = write_manifest(self.root, "baseline.json", make_manifest())
        proc = self.run_cli(current_path, baseline_path)
        self.assertEqual(proc.returncode, 2, proc.stderr)
        report = json.loads(proc.stdout)
        self.assertEqual(report["status"], "UNKNOWN")

    def test_missing_config_key_in_current_is_unknown_exit_two(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        current["config"]["keys"] = [k for k in current["config"]["keys"]
                                     if k["name"] != "BRIDGE_TOKEN"]
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 2, proc.stderr)
        by_name = {c["name"]: c for c in report["checks"]}
        self.assertEqual(by_name["config:BRIDGE_TOKEN"]["state"], "UNKNOWN")
        self.assertIn("missing", by_name["config:BRIDGE_TOKEN"]["reason"])

    def test_unexpected_config_key_in_current_is_fail_exit_one(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        current["config"]["keys"].append({
            "name": "UNEXPECTED_FLAG",
            "source": "env:UNEXPECTED_FLAG",
            "hash": sha("d"),
        })
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 1, proc.stderr)
        by_name = {c["name"]: c for c in report["checks"]}
        self.assertEqual(by_name["config:UNEXPECTED_FLAG"]["state"], "FAIL")
        self.assertIn("unexpected", by_name["config:UNEXPECTED_FLAG"]["reason"])

    def test_missing_config_section_is_unknown_not_pass(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        del current["config"]
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 2, proc.stderr)
        self.assertEqual(report["status"], "UNKNOWN")

    def test_fail_dominates_unknown_exit_one(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        current["components"]["lease_bin"]["version"] = "lease-bin-v2"
        del current["components"]["local_bin"]
        proc, report = self.run_pair(current, baseline)
        self.assertEqual(proc.returncode, 1, proc.stderr)
        self.assertEqual(report["status"], "FAIL")

    def test_credential_values_are_never_emitted(self):
        baseline = make_manifest("rel-baseline")
        current = make_manifest("rel-current")
        current["config"]["keys"][0]["value"] = FAKE_CONFIG_VALUE
        current["config"]["keys"][0]["secret_value"] = FAKE_SECRET
        current["secret_top_level"] = FAKE_SECRET
        baseline["config"]["keys"][0]["value"] = FAKE_CONFIG_VALUE
        baseline["secret_top_level"] = FAKE_SECRET
        proc, report = self.run_pair(current, baseline)
        combined = proc.stdout + proc.stderr + json.dumps(report)
        self.assertNotIn(FAKE_SECRET, combined)
        self.assertNotIn(FAKE_CONFIG_VALUE, combined)
        self.assertNotIn("secret_top_level", combined)
        self.assertEqual(proc.returncode, 0, proc.stderr)


if __name__ == "__main__":
    unittest.main()
