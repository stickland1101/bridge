#!/usr/bin/python3
"""Directed tests for the config-driven executor target (transcript-sync face).

Run:  python3 deploy/test_executor_target.py
  or: python3 -m unittest discover -s deploy -p 'test_executor_target.py'

Covers:
  (a) no target config -> empty targets / idle (transcript-sync --check exits 1,
      daemon stays alive without connecting);
  (b) configured target -> taken from config (not a hardcoded old IP);
  (c) unknown field / illegal value -> fail-closed (ConfigError).
"""
import importlib.util
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent


def _load(name, filename):
    spec = importlib.util.spec_from_file_location(name, _HERE / filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


et = _load("executor_target", "executor_target.py")


def _read(path):
    if not os.path.exists(path):
        return ""
    with open(path) as f:
        return f.read()

OLD_IP = "8.219.203.228"


class ParseTest(unittest.TestCase):
    def test_valid(self):
        cfg = ("version: 1\ntargets:\n"
               "  - name: a\n    host: 127.0.0.1\n    port: 2222\n    user: bob\n")
        t = et.parse_config(cfg)
        self.assertEqual(len(t), 1)
        self.assertEqual(t[0]["dest"], "bob@127.0.0.1")
        self.assertEqual(t[0]["port"], 2222)

    def test_defaults_port_user(self):
        t = et.parse_config("version: 1\ntargets:\n  - name: a\n    host: h\n")
        self.assertEqual(t[0]["port"], et.DEFAULT_SSH_PORT)
        self.assertEqual(t[0]["dest"], "root@h")

    def test_empty_and_comment_only(self):
        self.assertEqual(et.parse_config(""), [])
        self.assertEqual(et.parse_config("# only a comment\n"), [])

    def test_unknown_top_field_failclosed(self):
        with self.assertRaises(et.ConfigError):
            et.parse_config("version: 1\nbogus: 1\ntargets: []\n")

    def test_unknown_target_field_failclosed(self):
        with self.assertRaises(et.ConfigError):
            et.parse_config("version: 1\ntargets:\n  - name: a\n    host: h\n    zzz: 1\n")

    def test_unknown_forward_field_failclosed(self):
        with self.assertRaises(et.ConfigError):
            et.parse_config("version: 1\ntargets:\n  - name: a\n    host: h\n"
                            "    forwards:\n      - remote_port: 1\n        nope: 2\n")

    def test_bad_port_failclosed(self):
        with self.assertRaises(et.ConfigError):
            et.parse_config("version: 1\ntargets:\n  - name: a\n    host: h\n    port: 70000\n")

    def test_missing_name_failclosed(self):
        with self.assertRaises(et.ConfigError):
            et.parse_config("version: 1\ntargets:\n  - host: h\n")

    def test_version_mismatch_failclosed(self):
        with self.assertRaises(et.ConfigError):
            et.parse_config("version: 2\ntargets: []\n")

    def test_no_old_ip_default(self):
        # Empty config must not silently inject the retired executor IP.
        self.assertNotIn(OLD_IP, repr(et.parse_config("")))


class LoadResolveTest(unittest.TestCase):
    def setUp(self):
        self.home = tempfile.mkdtemp(prefix="et-home-")
        self._old_home = os.environ.get("HOME")
        os.environ["HOME"] = self.home
        os.environ.pop("BRIDGE_EXECUTOR", None)
        os.environ.pop("BRIDGE_EXECUTOR_LINK", None)

    def tearDown(self):
        if self._old_home is not None:
            os.environ["HOME"] = self._old_home
        os.environ.pop("BRIDGE_EXECUTOR", None)
        os.environ.pop("BRIDGE_EXECUTOR_LINK", None)

    def _write(self, text):
        d = os.path.join(self.home, ".config", "bridge")
        os.makedirs(d, exist_ok=True)
        p = os.path.join(d, "executor-link.yaml")
        with open(p, "w") as f:
            f.write(text)
        return p

    def test_missing_file_empty(self):
        self.assertEqual(et.load_targets(), [])

    def test_config_target_used(self):
        self._write("version: 1\ntargets:\n  - name: a\n    host: 127.0.0.1\n    port: 2\n")
        t = et.resolve_targets()
        self.assertEqual(t[0]["dest"], "root@127.0.0.1")
        self.assertNotEqual(t[0]["host"], OLD_IP)

    def test_env_override(self):
        os.environ["BRIDGE_EXECUTOR"] = "root@192.0.2.5"
        t = et.resolve_targets()
        self.assertEqual(t[0]["dest"], "root@192.0.2.5")

    def test_bad_config_raises(self):
        self._write("version: 1\ntargets:\n  - name: a\n    host: h\n    zzz: 1\n")
        with self.assertRaises(et.ConfigError):
            et.resolve_targets()


class ScriptBehaviourTest(unittest.TestCase):
    """End-to-end: run the real transcript-sync entrypoint as a subprocess."""

    def setUp(self):
        self.home = tempfile.mkdtemp(prefix="ts-home-")
        self.env = dict(os.environ)
        self.env["HOME"] = self.home
        self.env.pop("BRIDGE_EXECUTOR", None)
        self.env.pop("BRIDGE_EXECUTOR_LINK", None)
        self.script = str(_HERE / "claude-transcript-sync.py")

    def _write_cfg(self, text):
        d = os.path.join(self.home, ".config", "bridge")
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, "executor-link.yaml"), "w") as f:
            f.write(text)

    def test_no_target_check_exit1(self):
        # (a) no config -> --check exits 1 (same as "no serve found"), no old IP.
        r = subprocess.run([sys.executable, self.script, "--check"],
                           env=self.env, capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 1)
        self.assertNotIn(OLD_IP, r.stdout + r.stderr)

    def test_no_target_daemon_idle_alive(self):
        # (a) daemon with no target stays alive and does not connect anywhere.
        p = subprocess.Popen([sys.executable, self.script], env=self.env,
                             stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            time.sleep(2.5)
            self.assertIsNone(p.poll(), "daemon should stay alive with no target")
        finally:
            p.terminate()
            try:
                p.wait(timeout=5)
            except subprocess.TimeoutExpired:
                p.kill()
        log = os.path.join(self.home, ".local", "state", "bridge",
                           "claude-transcript-sync.log")
        body = _read(log)
        self.assertIn("idle", body)
        self.assertNotIn(OLD_IP, body)

    def test_configured_target_from_config(self):
        # (b) configured (unreachable) target is used, taken from config not old IP.
        self._write_cfg("version: 1\ntargets:\n  - name: fake\n    host: 127.0.0.1\n"
                        "    port: 1\n")
        p = subprocess.Popen([sys.executable, self.script], env=self.env,
                             stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            time.sleep(2.5)
            self.assertIsNone(p.poll(), "daemon must survive unreachable target")
        finally:
            p.terminate()
            try:
                p.wait(timeout=5)
            except subprocess.TimeoutExpired:
                p.kill()
        log = os.path.join(self.home, ".local", "state", "bridge",
                           "claude-transcript-sync.log")
        body = _read(log)
        self.assertIn("127.0.0.1", body)      # target from config
        self.assertNotIn(OLD_IP, body)        # never the retired IP

    def test_unknown_field_failclosed(self):
        # (c) unknown field -> fail-closed: non-zero exit, clear stderr, no connect.
        self._write_cfg("version: 1\ntargets:\n  - name: a\n    host: 127.0.0.1\n"
                        "    bogus: 1\n")
        r = subprocess.run([sys.executable, self.script, "--check"],
                           env=self.env, capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 1)
        self.assertIn("fail-closed", r.stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)