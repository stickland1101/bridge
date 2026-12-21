#!/usr/bin/python3
"""Regression: codeg-mcp death must not take lane_notify/workspace_* down.

LANE-NOTIFY-SOCKET-V2: a lease whose /tmp/codeg-delegation-*.sock is
missing used to lose the whole MCP tool surface (workspace_* and
lane_notify included), because the aggregator exited with its native
codeg-mcp child.  This drives the real aggregator script end-to-end
over stdio with CODEG_MCP_BIN pointing at a fake child:

  1. --socket-path does not exist -> the child is not spawned; the
     initialize handshake, tools/list and lane_notify still work, while
     broker/native calls fail loud with a clear error.
  2. socket path exists but the child exits immediately -> the
     aggregator survives the exit (no os._exit) and behaves the same.
  3. socket path exists and the child stays alive but never answers ->
     tools/list must fall back to the local tool table well inside the
     MCP client's request timeout, so lane_notify still registers.

Run:  python3 deploy/test_codeg_mcp_workspace_degraded.py
"""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
AGGREGATOR = HERE / "codeg-mcp-workspace.py"


def _jsonl(messages):
    return "".join(json.dumps(m) + "\n" for m in messages).encode()


class DegradedAggregatorTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="ws-degraded-")
        self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name)
        self.home = root / "home"
        self.home.mkdir()
        self.state = self.home / ".local" / "state" / "bridge"
        self.proc_root = root / "proc"
        self.proc_root.mkdir()
        self.spawn_marker = root / "child-spawned"
        self.fake_child = root / "fake-codeg-mcp"
        self.fake_child.write_text(
            "#!/usr/bin/env python3\n"
            "from pathlib import Path\n"
            "Path(%r).write_text('spawned')\n"
            "raise SystemExit(3)\n" % str(self.spawn_marker))
        self.fake_child.chmod(0o755)

    def _run(self, socket_path, messages=None, extra_env=None):
        env = dict(os.environ)
        env.update({
            "HOME": str(self.home),
            "CODEG_MCP_BIN": str(self.fake_child),
            "CODEG_PROC_ROOT": str(self.proc_root),
            # Do not read the host's real bridge config in a unit test.
            "CODEG_BRIDGE_CONFIG": str(Path(self.tmp.name) / "no-config.json"),
            "WORKSPACE_ALLOW_CONTROL_BASH": "1",
        })
        env.update(extra_env or {})
        argv = [sys.executable, str(AGGREGATOR),
                "--parent-connection-id", "conn-degraded",
                "--socket-path", socket_path,
                "--token", "test-token",
                "--parent-pid", "999999",
                "--features", "feedback,sessions,lane"]
        if messages is None:
            messages = [
                {"jsonrpc": "2.0", "id": 1, "method": "initialize",
                 "params": {"protocolVersion": "2024-11-05",
                            "capabilities": {},
                            "clientInfo": {"name": "regression",
                                           "version": "1"}}},
                {"jsonrpc": "2.0", "id": 2, "method": "tools/list",
                 "params": {}},
                {"jsonrpc": "2.0", "id": 3, "method": "tools/call",
                 "params": {"name": "lane_notify",
                            "arguments": {"lane_id": "lane-notifysock1818",
                                          "kind": "milestone",
                                          "external_id": "ext-degraded",
                                          "summary": "degraded regression"}}},
                {"jsonrpc": "2.0", "id": 4, "method": "tools/call",
                 "params": {"name": "check_user_feedback",
                            "arguments": {}}},
                {"jsonrpc": "2.0", "id": 5, "method": "tools/call",
                 "params": {"name": "delegate_to_agent", "arguments": {}}},
            ]
        proc = subprocess.Popen(argv, stdin=subprocess.PIPE,
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                env=env)
        try:
            out, err = proc.communicate(_jsonl(messages), timeout=30)
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
        self.assertEqual(proc.returncode, 0, err.decode("utf-8", "replace"))
        responses = {}
        for line in out.decode("utf-8", "replace").splitlines():
            if not line.strip():
                continue
            msg = json.loads(line)
            if "id" in msg:
                responses[msg["id"]] = msg
        log = ""
        log_path = self.state / "workspace-mcp.log"
        if log_path.exists():
            log = log_path.read_text()
        return responses, log

    def _assert_lane_surface(self, responses):
        self.assertIn(1, responses)
        self.assertIn("result", responses[1], responses[1])
        self.assertIn("instructions", responses[1]["result"])

        self.assertIn(2, responses)
        tools = {t["name"] for t in responses[2]["result"]["tools"]}
        self.assertIn("lane_notify", tools)
        self.assertIn("workspace_info", tools)

        self.assertIn(3, responses)
        self.assertFalse(responses[3]["result"].get("isError"), responses[3])
        lane_dir = self.state / "lane-inbox" / "lane-notifysock1818"
        events = list(lane_dir.glob("*-milestone-*.json")) if lane_dir.exists() else []
        self.assertEqual(len(events), 1, events)

        self.assertIn(5, responses)
        self.assertTrue(responses[5]["result"].get("isError"), responses[5])
        self.assertIn("codeg-mcp unavailable",
                      responses[5]["result"]["content"][0]["text"])

    def test_missing_socket_keeps_lane_tools_and_fails_loud(self):
        missing = str(Path(self.tmp.name) / "no-such-dir" /
                      "codeg-delegation-8.sock")
        responses, log = self._run(missing)
        self.assertFalse(self.spawn_marker.exists(),
                         "doomed codeg-mcp child must not be spawned")
        self._assert_lane_surface(responses)

        self.assertIn(4, responses)
        broker_text = responses[4]["result"]["content"][0]["text"]
        self.assertTrue(responses[4]["result"].get("isError"), responses[4])
        self.assertIn("socket unavailable", broker_text)

        self.assertIn("MCP-SOCKET-MISSING", log)
        self.assertIn("MCP-DEGRADED", log)
        self.assertIn("delegation socket unavailable", log)

    def test_child_exit_keeps_lane_tools_and_fails_loud(self):
        socket_path = Path(self.tmp.name) / "codeg-delegation-8.sock"
        socket_path.touch()  # presence check only; fake child never connects
        responses, log = self._run(str(socket_path))
        self.assertTrue(self.spawn_marker.exists(),
                        "child should have been spawned when the socket exists")
        self._assert_lane_surface(responses)

        self.assertIn(4, responses)
        self.assertTrue(responses[4]["result"].get("isError"), responses[4])
        self.assertIn("codeg-mcp unavailable",
                      responses[4]["result"]["content"][0]["text"])

        self.assertIn("MCP-DEGRADED", log)
        self.assertTrue("child exited" in log or "child write failed" in log
                        or "child stdout closed" in log, log)

    def test_hung_child_keeps_lane_tools_within_client_budget(self):
        # The child never answers tools/list, like a ws wrapper retrying an
        # unreachable relay URL forever.  pi-mcp times requests out at 30s by
        # default, so the aggregator must fall back well before that.
        self.fake_child.write_text(
            "#!/usr/bin/env python3\n"
            "import sys\n"
            "sys.stdin.buffer.read()\n")
        self.fake_child.chmod(0o755)
        socket_path = Path(self.tmp.name) / "codeg-delegation-8.sock"
        socket_path.touch()  # presence check only; fake child never connects
        messages = [
            {"jsonrpc": "2.0", "id": 1, "method": "initialize",
             "params": {"protocolVersion": "2024-11-05", "capabilities": {},
                        "clientInfo": {"name": "regression", "version": "1"}}},
            {"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}},
            {"jsonrpc": "2.0", "id": 3, "method": "tools/call",
             "params": {"name": "lane_notify",
                        "arguments": {"lane_id": "lane-notifysock1818",
                                      "kind": "milestone",
                                      "external_id": "ext-hung",
                                      "summary": "hung child regression"}}},
        ]
        responses, log = self._run(
            str(socket_path), messages=messages,
            extra_env={"CODEG_MCP_CHILD_LIST_TIMEOUT": "1"})
        tools = {t["name"] for t in responses[2]["result"]["tools"]}
        self.assertIn("lane_notify", tools)
        self.assertIn("workspace_info", tools)
        self.assertIn(3, responses)
        self.assertFalse(responses[3]["result"].get("isError"), responses[3])
        self.assertIn("MCP-DEGRADED tools/list fallback", log)


if __name__ == "__main__":
    unittest.main(verbosity=2)
