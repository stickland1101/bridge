#!/usr/bin/python3
"""Tests for the read-only beta ancestor audit tri-state helper.

Run:  python3 deploy/test_beta_ancestor_audit.py
  or: python3 -m unittest discover -s deploy -p 'test_beta_ancestor_audit.py'

Fixtures create disposable local git repositories covering the three states:
  (a) ancestor     - beta tip is an ancestor of main (main ahead);
  (b) not_ancestor - beta has commits not reachable from main;
  (c) missing      - beta (or main) ref/object is absent -> UNKNOWN/missing.
"""
import importlib.util
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent


def _load(name, filename):
    spec = importlib.util.spec_from_file_location(name, _HERE / filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


audit_mod = _load("beta_ancestor_audit", "beta_ancestor_audit.py")


def _git(repo, *args):
    r = subprocess.run(["git", "-C", str(repo)] + list(args),
                       capture_output=True, text=True)
    if r.returncode != 0:
        raise AssertionError("git %s failed: %s" % (" ".join(args), r.stderr))
    return r.stdout.strip()


def _init_repo(repo):
    _git(repo, "init", "-q", "-b", "main")
    _git(repo, "config", "user.email", "audit@example.invalid")
    _git(repo, "config", "user.name", "audit")
    _git(repo, "commit", "-q", "--allow-empty", "-m", "root")
    return _git(repo, "rev-parse", "HEAD")


class TriStateTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="beta-ancestor-audit-")
        self.repo = self.tmp.name

    def tearDown(self):
        self.tmp.cleanup()

    def test_ancestor(self):
        root = _init_repo(self.repo)
        _git(self.repo, "branch", "beta", root)
        _git(self.repo, "commit", "-q", "--allow-empty", "-m", "main ahead")
        main_head = _git(self.repo, "rev-parse", "main")

        res = audit_mod.audit(self.repo, "main", "beta")
        self.assertEqual(res["state"], "ancestor")
        self.assertIs(res["beta_is_ancestor_of_main"], True)
        self.assertEqual(res["beta"]["commit"], root)
        self.assertEqual(res["main"]["commit"], main_head)
        self.assertEqual(res["beta_only_commits"], [])
        self.assertEqual(res["beta_only_count"], 0)
        self.assertEqual(res["main_only_count"], 1)

    def test_not_ancestor(self):
        root = _init_repo(self.repo)
        _git(self.repo, "branch", "beta", root)
        _git(self.repo, "switch", "-q", "beta")
        _git(self.repo, "commit", "-q", "--allow-empty", "-m", "beta only")
        beta_head = _git(self.repo, "rev-parse", "beta")
        _git(self.repo, "switch", "-q", "main")
        _git(self.repo, "commit", "-q", "--allow-empty", "-m", "main only")

        res = audit_mod.audit(self.repo, "main", "beta")
        self.assertEqual(res["state"], "not_ancestor")
        self.assertIs(res["beta_is_ancestor_of_main"], False)
        self.assertEqual(res["beta_only_count"], 1)
        self.assertEqual(res["beta_only_commits"][0]["commit"], beta_head)
        self.assertIn("beta only", res["beta_only_commits"][0]["subject"])
        self.assertEqual(res["merge_base"], root)

    def test_missing(self):
        _init_repo(self.repo)
        res = audit_mod.audit(self.repo, "main", "no-such-beta")
        self.assertEqual(res["state"], "missing")
        self.assertIsNone(res["beta_is_ancestor_of_main"])
        self.assertFalse(res["beta"]["exists"])
        self.assertTrue(res["main"]["exists"])
        self.assertIsNone(res["merge_base"])
        self.assertEqual(res["beta_only_commits"], [])

    def test_missing_repo_is_not_modified(self):
        # Missing repository also degrades to the missing/UNKNOWN state.
        res = audit_mod.audit(str(Path(self.repo) / "does-not-exist"), "main", "beta")
        self.assertEqual(res["state"], "missing")
        self.assertIsNone(res["beta_is_ancestor_of_main"])


class CliTest(unittest.TestCase):
    def test_cli_outputs_json_for_all_states(self):
        script = str(_HERE / "beta_ancestor_audit.py")
        with tempfile.TemporaryDirectory(prefix="beta-ancestor-cli-") as repo:
            _init_repo(repo)
            _git(repo, "commit", "-q", "--allow-empty", "-m", "main ahead")
            # Ancestor fixture: create beta at HEAD~1.
            root = _git(repo, "rev-parse", "HEAD~1")
            _git(repo, "branch", "beta", root)
            cases = [
                ("main", "beta", "ancestor"),
                ("main", "missing-ref", "missing"),
            ]
            for main_ref, beta_ref, want in cases:
                r = subprocess.run(
                    [sys.executable, script, "--repo", repo,
                     "--main", main_ref, "--beta", beta_ref],
                    capture_output=True, text=True, timeout=30)
                self.assertEqual(r.returncode, 0, r.stderr)
                payload = json.loads(r.stdout)
                self.assertEqual(payload["state"], want)


if __name__ == "__main__":
    unittest.main()
