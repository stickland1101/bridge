#!/usr/bin/python3
"""Unit tests for codeg-mcp-workspace.py socket-path rewrite + tool retirement.

Run:  python3 deploy/test_codeg_mcp_workspace_socket.py
  or: python3 -m unittest discover -s deploy -p 'test_codeg_mcp_workspace_socket.py'

A fake proc tree is built in a temp dir and CODEG_PROC_ROOT points at it;
the rewrite function reads that env var at call time.
"""
import importlib.util
import json
import os
import socket
import sys
import tempfile
import threading
import unittest
from pathlib import Path

# Isolate ~ (STATE/log) before importing the module under test.
_FAKE_HOME = tempfile.mkdtemp(prefix="ws-test-home-")
os.environ["HOME"] = _FAKE_HOME
os.environ.pop("CODEG_PROC_ROOT", None)

_HERE = Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location(
    "codeg_mcp_workspace", _HERE / "codeg-mcp-workspace.py")
mod = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(mod)


class SocketRewriteTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="ws-test-")
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.proc = self.root / "proc"
        self.proc.mkdir()
        self._prev = os.environ.get("CODEG_PROC_ROOT")
        os.environ["CODEG_PROC_ROOT"] = str(self.proc)
        self.addCleanup(self._restore_env)
        # A direct socket path that (initially) does not exist.
        self.direct = str(self.root / "codeg-delegation-8.sock")

    def _restore_env(self):
        if self._prev is None:
            os.environ.pop("CODEG_PROC_ROOT", None)
        else:
            os.environ["CODEG_PROC_ROOT"] = self._prev

    def _fake_pid(self, pid, first_token, socket_path=None, create_socket=False):
        """Create <proc>/<pid>/cmdline; optionally mirror socket_path under root/."""
        pid_dir = self.proc / str(pid)
        pid_dir.mkdir(parents=True, exist_ok=True)
        (pid_dir / "cmdline").write_bytes(
            first_token.encode() + b"\x00--flag\x00")
        if create_socket:
            cand = str(pid_dir / "root") + socket_path
            Path(cand).parent.mkdir(parents=True, exist_ok=True)
            Path(cand).touch()
            return cand
        return None

    def test_direct_exists_not_rewritten(self):
        Path(self.direct).touch()
        # Even with a proc candidate present, an existing direct path wins.
        self._fake_pid(30599, "/usr/local/bin/codeg-server",
                       self.direct, create_socket=True)
        argv = ["--socket-path", self.direct, "--token", "t"]
        self.assertEqual(mod._rewrite_socket_path(argv), argv)
        argv_eq = ["--socket-path=" + self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv_eq), argv_eq)

    def test_missing_direct_rewritten_separate_form(self):
        self.assertFalse(os.path.exists(self.direct))
        # Decoy with a lower pid whose first token is NOT strictly
        # codeg-server must be skipped even though its candidate exists.
        self._fake_pid(100, "/usr/local/bin/codeg-server-evil",
                       self.direct, create_socket=True)
        cand = self._fake_pid(30599, "/usr/local/bin/codeg-server",
                              self.direct, create_socket=True)
        argv = ["--socket-path", self.direct, "--token", "t"]
        self.assertEqual(mod._rewrite_socket_path(argv),
                         ["--socket-path", cand, "--token", "t"])

    def test_missing_direct_rewritten_equals_form(self):
        self.assertFalse(os.path.exists(self.direct))
        cand = self._fake_pid(30599, "/usr/local/bin/codeg-server",
                              self.direct, create_socket=True)
        argv = ["--socket-path=" + self.direct, "--x"]
        self.assertEqual(mod._rewrite_socket_path(argv),
                         ["--socket-path=" + cand, "--x"])

    def test_no_codeg_pid_keeps_original(self):
        self.assertFalse(os.path.exists(self.direct))
        # Proc tree exists but no codeg-server pid and NO candidate
        # socket under any pid root (decoy names do not count).
        self._fake_pid(999, "python3")
        self._fake_pid(1234, "/usr/local/bin/codeg-server2")
        argv = ["--socket-path", self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv), argv)
        argv_eq = ["--socket-path=" + self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv_eq), argv_eq)

    def test_nonstandard_codeg_server_path_rewritten(self):
        # Containerised codeg-server launched from another path:
        # basename widening must still find it (production pids=[] bug).
        self.assertFalse(os.path.exists(self.direct))
        cand = self._fake_pid(4242, "/opt/codeg/codeg-server",
                              self.direct, create_socket=True)
        argv = ["--socket-path", self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv),
                         ["--socket-path", cand])

    def test_any_pid_root_fallback_when_cmdline_not_codeg(self):
        # No pid looks like codeg-server, but exactly one pid root
        # actually contains the delegation socket (the codeg
        # container's rootfs): phase-2 fallback must use it.
        self.assertFalse(os.path.exists(self.direct))
        cand = self._fake_pid(999, "python3", self.direct,
                              create_socket=True)
        self._fake_pid(1234, "/usr/local/bin/codeg-server-evil")
        argv = ["--socket-path", self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv),
                         ["--socket-path", cand])

    def test_socket_name_drift_single_candidate_recovered(self):
        # codeg restarted in-container: socket renamed
        # delegation-8.sock -> delegation-587.sock, argv still -8.
        self.assertFalse(os.path.exists(self.direct))
        pid_dir = self.proc / "30599"
        self._fake_pid(30599, "/usr/local/bin/codeg-server")
        cand_dir = Path(str(pid_dir / "root") + os.path.dirname(self.direct))
        cand_dir.mkdir(parents=True, exist_ok=True)
        cand = cand_dir / "codeg-delegation-587.sock"
        cand.touch()
        argv = ["--socket-path", self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv),
                         ["--socket-path", str(cand)])

    def test_socket_name_drift_ambiguous_keeps_original(self):
        self.assertFalse(os.path.exists(self.direct))
        pid_dir = self.proc / "30599"
        self._fake_pid(30599, "/usr/local/bin/codeg-server")
        cand_dir = Path(str(pid_dir / "root") + os.path.dirname(self.direct))
        cand_dir.mkdir(parents=True, exist_ok=True)
        (cand_dir / "codeg-delegation-587.sock").touch()
        (cand_dir / "codeg-delegation-900.sock").touch()
        argv = ["--socket-path", self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv), argv)

    def test_broker_gate_missing_socket_clear_error(self):
        missing = self.direct
        self.assertFalse(os.path.exists(missing))
        res = mod.broker_unavailable("check_user_feedback", missing,
                                     "orig=%s no candidate" % missing)
        self.assertIsNotNone(res)
        self.assertTrue(res.get("isError"), res)
        text = res["content"][0]["text"]
        self.assertIn("check_user_feedback", text)
        self.assertIn("broker socket unavailable", text)
        self.assertIn(missing, text)
        self.assertIn("os error 2", text)
        # Non-broker tools are never gated, and an existing socket
        # (broker back / recovered) lets the call through.
        self.assertIsNone(mod.broker_unavailable("workspace_read", missing))
        self.assertIsNone(mod.broker_unavailable("check_user_feedback", ""))
        Path(missing).touch()
        self.assertIsNone(mod.broker_unavailable("check_user_feedback", missing))

    def test_mock_broker_roundtrip_over_rewritten_path(self):
        # Normal path: real UDS mock broker at the rewritten candidate;
        # rewrite must point there and a round-trip must succeed.
        if os.path.exists("/tmp/codeg-delegation-9.sock"):
            self.skipTest("host already has /tmp/codeg-delegation-9.sock")
        orig = "/tmp/codeg-delegation-9.sock"
        cand = self._fake_pid(30599, "/usr/local/bin/codeg-server",
                              orig, create_socket=True)
        Path(cand).unlink()  # replace placeholder file with a real socket
        srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        srv.bind(cand)
        srv.listen(1)
        srv.settimeout(10)
        received = {}

        def serve():
            try:
                conn, _ = srv.accept()
                with conn:
                    data = conn.recv(4096)
                    received["req"] = data
                    conn.sendall(b'{"ok":true,"feedback":[]}\n')
            except OSError as e:  # surfaced via assert below
                received["err"] = e

        t = threading.Thread(target=serve, daemon=True)
        t.start()
        try:
            argv = mod._rewrite_socket_path(["--socket-path", orig])
            self.assertEqual(argv, ["--socket-path", cand])
            self.assertEqual(mod._extract_socket_path(argv), cand)
            self.assertIsNone(mod.broker_unavailable(
                "check_user_feedback", cand))
            client = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            client.settimeout(10)
            client.connect(cand)
            with client:
                client.sendall(b'{"method":"check_user_feedback"}\n')
                reply = client.recv(4096)
            t.join(timeout=10)
            self.assertNotIn("err", received)
            self.assertIn(b"check_user_feedback", received.get("req", b""))
            self.assertEqual(json.loads(reply), {"ok": True, "feedback": []})
        finally:
            srv.close()

    def test_extract_socket_path_forms(self):
        self.assertEqual(mod._extract_socket_path([]), "")
        self.assertEqual(
            mod._extract_socket_path(["--socket-path", "/tmp/a.sock"]),
            "/tmp/a.sock")
        self.assertEqual(
            mod._extract_socket_path(["--socket-path=/tmp/b.sock", "--x"]),
            "/tmp/b.sock")

    def test_codeg_pid_without_candidate_keeps_original(self):
        self.assertFalse(os.path.exists(self.direct))
        self._fake_pid(30599, "/usr/local/bin/codeg-server")  # no socket file
        argv = ["--socket-path", self.direct]
        self.assertEqual(mod._rewrite_socket_path(argv), argv)

    def test_no_socket_path_unchanged(self):
        self.assertEqual(mod._rewrite_socket_path([]), [])
        argv = ["--token", "t", "--parent-pid=9"]
        self.assertEqual(mod._rewrite_socket_path(argv), argv)
        argv2 = ["--socket-path"]  # flag without a value
        self.assertEqual(mod._rewrite_socket_path(argv2), argv2)


class RetiredToolsTest(unittest.TestCase):
    def test_retired_tools_not_exposed(self):
        names = [t["name"] for t in mod.WORKSPACE_TOOLS]
        self.assertNotIn("workspace_bash", names)
        self.assertNotIn("workspace_sync", names)
        self.assertNotIn("workspace_bash", mod.WORKSPACE_NAMES)
        self.assertNotIn("workspace_sync", mod.WORKSPACE_NAMES)
        # control-plane tool remains exposed (CONTROL_BASH defaults on)
        self.assertIn("workspace_control_bash", names)
        self.assertIn("workspace_write", names)
        # lane_notify is part of the lane toolset (LANE-NOTIFY-TOOLSET); the
        # relay deny-list blocks it for nobody, while the trio above is
        # filtered at the relay layer (see test_codeg_mcp_relay_filter.py).
        self.assertIn("lane_notify", names)
        self.assertIn("lane_notify", mod.WORKSPACE_NAMES)

    def test_retired_tools_return_retired_error(self):
        for name in ("workspace_bash", "workspace_sync"):
            res = mod.handle_workspace_tool(name, {"command": "ls"})
            self.assertTrue(res.get("isError"), (name, res))
            text = res["content"][0]["text"]
            self.assertIn("retired", text.lower())
            self.assertIn("terminal", text.lower())
            self.assertIn(name, text)

    def test_dead_executor_symbols_removed(self):
        for attr in ("_sync", "_rsync", "_rsync_one", "push_file",
                     "bridge_exec", "EXECUTOR", "BRIDGE_BIN"):
            self.assertFalse(hasattr(mod, attr), attr)

    def test_workspace_write_local_only(self):
        p = os.path.join(mod.LOCAL_HOME, "ws-write-test.txt")
        res = mod.handle_workspace_tool(
            "workspace_write", {"path": p, "content": "hello\n"})
        self.assertFalse(res.get("isError"), res)
        self.assertEqual(res["content"][0]["text"], "wrote %s" % p)
        self.assertEqual(Path(p).read_text(), "hello\n")


if __name__ == "__main__":
    unittest.main(verbosity=2)
