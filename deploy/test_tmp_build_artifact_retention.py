#!/usr/bin/python3
"""Unit tests for deploy/tmp-build-artifact-retention.py."""
import importlib.util
import json
import os
import shutil
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = importlib.util.spec_from_file_location(
    "tmp_build_artifact_retention",
    os.path.join(HERE, "tmp-build-artifact-retention.py"))
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


class TmpArtifactRetentionTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="tmp-artifact-test-")
        self.root = os.path.join(self.tmp, "tmp")
        os.makedirs(self.root)
        self.state = os.path.join(self.tmp, "deploy-state.json")
        self.old_now = time.time

    def tearDown(self):
        MOD.time.time = self.old_now
        shutil.rmtree(self.tmp, ignore_errors=True)

    def make(self, name, age_days, content=b"x"):
        path = os.path.join(self.root, name)
        with open(path, "wb") as fh:
            fh.write(content)
        ts = time.time() - age_days * 86400
        os.utime(path, (ts, ts))
        return path

    def run_module(self, *extra):
        lines = []
        rc = MOD.main(["--root", self.root,
                       "--deploy-state", self.state] + list(extra),
                      out=lines.append)
        return rc, "\n".join(lines)

    def test_default_dry_run_and_deterministic_delete(self):
        names = [
            "acp-remote-1111111", "acp-remote-2222222",
            "acp-remote-3333333", "acp-remote-4444444",
            "bridge-aaaaaaa", "bridge-bbbbbbb", "bridge-ccccccc",
            "bridge-bin.bak-1234567", "bridge-bin.bak-abcdef0",
        ]
        for idx, name in enumerate(names):
            self.make(name, age_days=30 - idx)
        untouched = [
            "acp-remote-ABCDEFG", "acp-remote-not-a-hash",
            "bridge-deploy-state.json", "unknown-1111111",
        ]
        for name in untouched:
            self.make(name, age_days=99)
        rc, text = self.run_module()
        self.assertEqual(rc, 0, text)
        self.assertIn("mode=dry-run", text)
        self.assertIn("matched=9", text)
        self.assertIn("candidates=3", text)
        self.assertEqual(len(os.listdir(self.root)), 13)

        rc, text = self.run_module("--apply")
        self.assertEqual(rc, 0, text)
        self.assertIn("deleted=3", text)
        remaining = sorted(os.listdir(self.root))
        # newest 2 per family kept; all unknown/non-hash names untouched
        for name in ("acp-remote-3333333", "acp-remote-4444444",
                     "bridge-bbbbbbb", "bridge-ccccccc",
                     "bridge-bin.bak-1234567", "bridge-bin.bak-abcdef0"):
            self.assertIn(name, remaining)
        for name in ("acp-remote-1111111", "acp-remote-2222222",
                     "bridge-aaaaaaa"):
            self.assertNotIn(name, remaining)
        for name in untouched:
            self.assertIn(name, remaining)

    def test_min_age_protect_deploy_state_and_hardlinks(self):
        old = self.make("acp-remote-abcdef1", age_days=30)
        young = self.make("acp-remote-abcdef2", age_days=0.1)
        other = self.make("acp-remote-abcdef3", age_days=30)
        linked = self.make("acp-remote-abcdef4", age_days=30)
        os.link(linked, os.path.join(self.tmp, "hardlink-outside"))
        with open(self.state, "w", encoding="utf-8") as fh:
            json.dump({"newbin": old}, fh)
        rc, text = self.run_module("--apply", "--keep", "1",
                                   "--min-age-hours", "24",
                                   "--protect", other)
        self.assertEqual(rc, 0, text)
        self.assertTrue(os.path.exists(old))
        self.assertTrue(os.path.exists(young))
        self.assertTrue(os.path.exists(other))
        self.assertTrue(os.path.exists(linked))
        # Keep newest (young), protect old/other/linked: nothing eligible.
        self.assertIn("deleted=0", text)

        # Without deploy-state protection, old is deleted; protected other
        # and hardlinked file remain.
        os.unlink(self.state)
        rc, text = self.run_module("--apply", "--keep", "1",
                                   "--min-age-hours", "24",
                                   "--protect", other)
        self.assertEqual(rc, 0, text)
        self.assertFalse(os.path.exists(old))
        self.assertTrue(os.path.exists(other))
        self.assertTrue(os.path.exists(linked))

    def test_symlink_root_and_unknown_entries_rejected_or_ignored(self):
        link_root = os.path.join(self.tmp, "link-root")
        os.symlink(self.root, link_root)
        lines = []
        rc = MOD.main(["--root", link_root, "--deploy-state", self.state],
                      out=lines.append)
        self.assertEqual(rc, 2)
        self.assertIn("cannot open root", "\n".join(lines))

        target = self.make("target", age_days=99)
        os.symlink(target, os.path.join(self.root, "acp-remote-deadbee"))
        os.mkdir(os.path.join(self.root, "acp-remote-feedbee"))
        rc, text = self.run_module("--apply", "--keep", "1")
        self.assertEqual(rc, 0, text)
        self.assertTrue(os.path.exists(target))
        self.assertTrue(os.path.islink(
            os.path.join(self.root, "acp-remote-deadbee")))
        self.assertTrue(os.path.isdir(
            os.path.join(self.root, "acp-remote-feedbee")))


if __name__ == "__main__":
    unittest.main(verbosity=2)
