#!/usr/bin/python3
"""Regression test: mcp-relay override is persisted in repo deployment defs.

Run:  python3 deploy/test_mcp_relay_override_persist.py
  or: python3 -m unittest discover -s deploy -p 'test_mcp_relay_override_persist.py'

Cover the Compose override bind and filters, deployment checker (including
mocked Docker inspection), and real relay startup refusal before listening.
"""
import hashlib
import importlib.util
import json
import os
import shutil
import sys
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

_HERE = Path(__file__).resolve().parent
_REPO = _HERE.parent
_CHECK_PATH = _HERE / "check_mcp_relay_override.py"

_spec = importlib.util.spec_from_file_location("mcp_relay_override_check",
                                               _CHECK_PATH)
check = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(check)

_FIXTURE_FILES = (
    "deploy/docker/Dockerfile",
    "deploy/docker/compose.control.yml",
    "deploy/docker/README.control-compose.md",
    "deploy/docker/run-control-compose.sh",
    "deploy/codeg-mcp-workspace.py",
    "deploy/codeg-mcp-relay.py",
    # relay.py (and the aggregator loader subprocess) import executor_target
    # from the script dir; without it fixtures fail to load and relay
    # mutations pass vacuously on the load-error text.
    "deploy/executor_target.py",
)

_relay_spec = importlib.util.spec_from_file_location(
    "relay_override", _HERE / "codeg-mcp-relay.py")
relay = importlib.util.module_from_spec(_relay_spec)
_relay_spec.loader.exec_module(relay)


class McpRelayOverridePersistTest(unittest.TestCase):
    def test_static_check_passes_on_repo(self):
        self.assertEqual([], check.static_errors(_REPO))

    def test_repo_aggregator_exposes_lane_notify(self):
        names = check._workspace_names(_HERE / "codeg-mcp-workspace.py")
        self.assertIn("lane_notify", names)

    def test_relay_default_blocked_excludes_lane_notify(self):
        blocked = check._relay_default_blocked(_HERE / "codeg-mcp-relay.py")
        self.assertEqual(blocked, set(check.EXPECTED_BLOCKED))
        self.assertNotIn("lane_notify", blocked)
        self.assertNotIn("check_user_feedback", blocked)

    def test_aggregator_broker_gate_covers_check_user_feedback(self):
        facts = check._aggregator_facts(_HERE / "codeg-mcp-workspace.py")
        self.assertIn("check_user_feedback", facts["broker_tools"])
        self.assertTrue(facts["lane_notify_callable"])
        self.assertNotIn("lane_notify", facts["retired_tools"])
        self.assertNotIn("check_user_feedback", facts["retired_tools"])

    def test_relay_default_mcp_bin_is_baked_path(self):
        text = (_HERE / "codeg-mcp-relay.py").read_text(encoding="utf-8")
        self.assertIn(
            'os.environ.get("CODEG_MCP_BIN", "%s")' % check.BAKED_PATH, text)
        self.assertNotIn(
            'os.environ.get("CODEG_MCP_BIN", "/home/collin/.local/bin/', text)

    def test_docs_document_rebuild_and_live_check(self):
        readme = (_HERE / "docker" / "README.control-compose.md").read_text(
            encoding="utf-8")
        inbox = (_HERE.parent / "docs" / "lane-notify-inbox.md").read_text(
            encoding="utf-8")
        for text in (readme, inbox):
            self.assertIn("up -d --force-recreate mcp-relay", text)
            self.assertIn("deploy/check_mcp_relay_override.py --live", text)

    def _fixture(self):
        tmp = tempfile.TemporaryDirectory(prefix="mcp-relay-override-test-")
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        for rel in _FIXTURE_FILES:
            dst = root / rel
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(_REPO / rel, dst)
        return root

    def _mutate(self, rel, old, new):
        root = self._fixture()
        path = root / rel
        text = path.read_text(encoding="utf-8")
        self.assertIn(old, text)
        path.write_text(text.replace(old, new, 1), encoding="utf-8")
        errors = check.static_errors(root)
        self.assertNotEqual([], errors, "static check missed mutation in %s" % rel)
        return errors

    def test_mutation_missing_dockerfile_copy_is_detected(self):
        errors = self._mutate(
            "deploy/docker/Dockerfile",
            "COPY deploy/codeg-mcp-workspace.py /usr/local/bin/codeg-mcp-workspace\n",
            "")
        self.assertTrue(any("does not COPY" in e for e in errors), errors)

    def test_mutation_old_host_bin_path_is_detected(self):
        errors = self._mutate(
            "deploy/docker/compose.control.yml",
            "CODEG_MCP_BIN: " + check.OVERRIDE_PATH,
            "CODEG_MCP_BIN: /home/collin/.local/bin/codeg-mcp-workspace")
        self.assertTrue(any("CODEG_MCP_BIN" in e for e in errors), errors)

    def test_mutation_override_mount_is_detected(self):
        bind = ("      - type: bind\n"
                "        source: ../codeg-mcp-workspace.py\n"
                "        target: /usr/local/bin/codeg-mcp-workspace-override\n"
                "        read_only: true\n"
                "        bind:\n"
                "          create_host_path: false\n")
        for replacement in ("", bind.replace("read_only: true", "read_only: false"),
                            bind.replace("create_host_path: false", "create_host_path: true"),
                            bind.replace("../codeg-mcp-workspace.py",
                                         "/home/collin/bridge/deploy/codeg-mcp-workspace.py"),
                            bind.replace(check.OVERRIDE_PATH, check.BAKED_PATH),
                            bind + bind):
            with self.subTest(replacement=replacement):
                errors = self._mutate("deploy/docker/compose.control.yml", bind, replacement)
                self.assertTrue(any("requires exactly one read-only repo override bind" in e
                                    for e in errors), errors)

    def test_mutation_baking_override_target_is_detected(self):
        copy = f"COPY {check.PAYLOAD} {check.BAKED_PATH}\n"
        errors = self._mutate("deploy/docker/Dockerfile", copy,
                              copy + f"COPY {check.PAYLOAD} {check.OVERRIDE_PATH}\n")
        self.assertTrue(any("bind-only path" in e for e in errors), errors)

    def test_missing_or_non_executable_repo_source_fails_static_check(self):
        root = self._fixture()
        path = root / check.PAYLOAD
        path.chmod(0o644)
        self.assertTrue(any("not executable" in e for e in check.static_errors(root)))
        path.unlink()
        self.assertTrue(any("missing file:" in e and check.PAYLOAD in e
                            for e in check.static_errors(root)))

    def test_mutation_old_single_file_mount_is_detected(self):
        errors = self._mutate(
            "deploy/docker/compose.control.yml",
            "      - /tmp:/tmp\n",
            "      - /tmp:/tmp\n"
            "      - /home/collin/.local/state/bridge/deploy-overrides/"
            "codeg-mcp-workspace.py:/home/collin/bridge/deploy/"
            "codeg-mcp-workspace.py:ro\n")
        self.assertTrue(any("still mounts host override" in e for e in errors),
                        errors)

    def test_mutation_missing_blocked_tools_pin_is_detected(self):
        errors = self._mutate(
            "deploy/docker/compose.control.yml",
            '      CODEG_MCP_RELAY_BLOCKED_TOOLS: "workspace_bash,workspace_sync,workspace_control_bash"\n',
            "")
        self.assertTrue(any("BLOCKED_TOOLS" in e for e in errors), errors)

    def test_mutation_blocking_lane_notify_is_detected(self):
        errors = self._mutate(
            "deploy/docker/compose.control.yml",
            'CODEG_MCP_RELAY_BLOCKED_TOOLS: "workspace_bash,workspace_sync,workspace_control_bash"',
            'CODEG_MCP_RELAY_BLOCKED_TOOLS: "workspace_bash,workspace_sync,workspace_control_bash,lane_notify"')
        self.assertTrue(any("lane_notify" in e for e in errors), errors)

    def test_mutation_removing_lane_notify_tool_is_detected(self):
        errors = self._mutate(
            "deploy/codeg-mcp-workspace.py",
            '"name": "lane_notify"',
            '"name": "lane_notify_removed"')
        self.assertTrue(any("lacks lane_notify" in e for e in errors), errors)

    def test_mutation_relay_default_blocking_lane_notify_is_detected(self):
        errors = self._mutate(
            "deploy/codeg-mcp-relay.py",
            '"workspace_bash,workspace_sync,workspace_control_bash"',
            '"workspace_bash,workspace_sync,workspace_control_bash,lane_notify"')
        self.assertTrue(any("BLOCKED_TOOLS" in e for e in errors), errors)

    # --- V2 mutations: gaps the pre-V2 check silently passed ---

    def test_mutation_relay_default_host_bin_is_detected(self):
        errors = self._mutate(
            "deploy/codeg-mcp-relay.py",
            'os.environ.get("CODEG_MCP_BIN", "/usr/local/bin/codeg-mcp-workspace")',
            'os.environ.get("CODEG_MCP_BIN", "/home/collin/.local/bin/codeg-mcp-workspace")')
        self.assertTrue(any("CODEG_MCP_BIN default" in e for e in errors), errors)

    def test_mutation_removing_startup_gate_is_detected(self):
        errors = self._mutate(
            "deploy/codeg-mcp-relay.py",
            "def aggregator_problems",
            "def aggregator_problems_disabled")
        self.assertTrue(any("aggregator_problems" in e for e in errors), errors)

    def test_mutation_removing_broker_check_user_feedback_is_detected(self):
        errors = self._mutate(
            "deploy/codeg-mcp-workspace.py",
            '{"check_user_feedback", "get_session_info"}',
            '{"get_session_info"}')
        self.assertTrue(any("BROKER_TOOLS lacks check_user_feedback" in e
                            for e in errors), errors)

    def test_mutation_removing_lane_notify_dispatch_is_detected(self):
        errors = self._mutate(
            "deploy/codeg-mcp-workspace.py",
            'if name == "lane_notify":',
            'if name == "lane_notify_disabled":')
        self.assertTrue(any("lane_notify dispatch" in e for e in errors), errors)

    def test_mutation_relay_default_blocking_check_user_feedback_is_detected(self):
        errors = self._mutate(
            "deploy/codeg-mcp-relay.py",
            '"workspace_bash,workspace_sync,workspace_control_bash"',
            '"workspace_bash,workspace_sync,workspace_control_bash,check_user_feedback"')
        self.assertTrue(any("check_user_feedback" in e for e in errors), errors)

    def test_mutation_dockerfile_grep_smoke_missing_is_detected(self):
        errors = self._mutate(
            "deploy/docker/Dockerfile",
            "    && grep -q '\"name\": \"lane_notify\"' /usr/local/bin/codeg-mcp-workspace \\\n",
            "")
        self.assertTrue(any("build-time grep" in e for e in errors), errors)

    def test_mutation_compose_skipping_startup_gate_is_detected(self):
        errors = self._mutate(
            "deploy/docker/compose.control.yml",
            f"      CODEG_MCP_BIN: {check.OVERRIDE_PATH}\n",
            f"      CODEG_MCP_BIN: {check.OVERRIDE_PATH}\n"
            "      CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK: \"1\"\n")
        self.assertTrue(any("SKIP_AGGREGATOR_CHECK" in e for e in errors), errors)

    def test_mutation_run_script_preflight_missing_is_detected(self):
        errors = self._mutate(
            "deploy/docker/run-control-compose.sh",
            "python3 deploy/check_mcp_relay_override.py\n",
            "")
        self.assertTrue(any("preflight static check" in e for e in errors), errors)

    def test_live_check_fails_closed_when_container_missing(self):
        # A nonexistent container must be a hard failure, never a silent pass.
        errors = check.live_errors("definitely-no-such-mcp-relay-container", _REPO)
        self.assertNotEqual([], errors)

    def _fake_live_run(self, container, sha256, tools, blocked, env_blocked=None,
                       extra_mounts=None, broker_tools=None,
                       lane_notify_callable=True, env_skip_check=False,
                       override_mount=True, mount_changes=None):
        env_list = [
            "CODEG_MCP_BIN=" + check.OVERRIDE_PATH,
            "CODEG_MCP_RELAY_BLOCKED_TOOLS=" + (
                env_blocked if env_blocked is not None
                else ",".join(check.EXPECTED_BLOCKED)),
        ]
        if env_skip_check:
            env_list.append("CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK=1")
        mounts = list(extra_mounts or [])
        if override_mount:
            mount = {"Type": "bind", "RW": False,
                     "Source": str((_REPO / check.PAYLOAD).resolve()),
                     "Destination": check.OVERRIDE_PATH}
            mount.update(mount_changes or {})
            mounts.append(mount)
        inspect_doc = [{"Config": {"Env": env_list}, "Mounts": mounts}]
        probe = {
            "sha256": sha256,
            "workspace_tools": tools,
            "broker_tools": (list(check.REQUIRED_BROKER_TOOLS)
                             if broker_tools is None else broker_tools),
            "lane_notify_callable": lane_notify_callable,
            "blocked_tools": blocked,
        }

        def fake_run(cmd, timeout=60):
            if cmd[:2] == ["docker", "inspect"]:
                return subprocess.CompletedProcess(cmd, 0, json.dumps(inspect_doc), "")
            if cmd[:2] == ["docker", "exec"]:
                self.assertEqual(check.OVERRIDE_PATH, cmd[-1])
                return subprocess.CompletedProcess(cmd, 0, json.dumps(probe), "")
            return subprocess.CompletedProcess(cmd, 127, "", "unexpected cmd")

        with mock.patch.object(check, "_run", side_effect=fake_run):
            return check.live_errors(container, _REPO)

    def _repo_sha(self):
        return hashlib.sha256(
            (_HERE / "codeg-mcp-workspace.py").read_bytes()).hexdigest()

    def test_live_check_passes_with_repo_bind_hash_and_lane_notify(self):
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent", "lane_notify"], list(check.EXPECTED_BLOCKED))
        self.assertEqual([], errors)

    def test_live_check_detects_stale_hash(self):
        errors = self._fake_live_run(
            "bridge-mcp-relay", "0" * 64,
            ["delegate_to_agent", "lane_notify"], list(check.EXPECTED_BLOCKED))
        self.assertTrue(any("sha256" in e for e in errors), errors)

    def test_live_check_detects_missing_lane_notify_tool(self):
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent"], list(check.EXPECTED_BLOCKED))
        self.assertTrue(any("lacks lane_notify" in e for e in errors), errors)

    def test_live_check_detects_missing_or_wrong_override_mount(self):
        for mount_opts in ({"override_mount": False},
                           {"mount_changes": {"RW": True}},
                           {"mount_changes": {"Type": "volume"}},
                           {"mount_changes": {"Source": "/old/checkout/deploy/codeg-mcp-workspace.py"}}):
            with self.subTest(mount_opts=mount_opts):
                errors = self._fake_live_run(
                    "bridge-mcp-relay", self._repo_sha(),
                    ["lane_notify"], list(check.EXPECTED_BLOCKED), **mount_opts)
                self.assertTrue(any("requires a read-only repo override bind" in e
                                    for e in errors), errors)

    def test_live_check_detects_old_override_mount(self):
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent", "lane_notify"], list(check.EXPECTED_BLOCKED),
            extra_mounts=[{"Source": "/home/collin/.local/state/bridge/"
                                     "deploy-overrides/codeg-mcp-workspace.py"}])
        self.assertTrue(any("still mounts host override" in e for e in errors),
                        errors)

    def test_live_check_detects_blocked_lane_notify(self):
        blocked = list(check.EXPECTED_BLOCKED) + ["lane_notify"]
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent", "lane_notify"], blocked,
            env_blocked=",".join(blocked))
        self.assertTrue(any("lane_notify" in e for e in errors), errors)

    def test_live_check_detects_missing_broker_check_user_feedback(self):
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent", "lane_notify"], list(check.EXPECTED_BLOCKED),
            broker_tools=["get_session_info"])
        self.assertTrue(any("BROKER_TOOLS lacks check_user_feedback" in e
                            for e in errors), errors)

    def test_live_check_detects_missing_lane_notify_handler(self):
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent", "lane_notify"], list(check.EXPECTED_BLOCKED),
            lane_notify_callable=False)
        self.assertTrue(any("lane_notify handler" in e for e in errors), errors)

    def test_live_check_detects_skipped_startup_gate(self):
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent", "lane_notify"], list(check.EXPECTED_BLOCKED),
            env_skip_check=True)
        self.assertTrue(any("SKIP_AGGREGATOR_CHECK" in e for e in errors), errors)

    def test_live_check_detects_blocked_check_user_feedback(self):
        blocked = list(check.EXPECTED_BLOCKED) + ["check_user_feedback"]
        errors = self._fake_live_run(
            "bridge-mcp-relay", self._repo_sha(),
            ["delegate_to_agent", "lane_notify"], blocked,
            env_blocked=",".join(blocked))
        self.assertTrue(any("check_user_feedback" in e for e in errors), errors)


class RelayStartupGateTest(unittest.TestCase):
    """aggregator_problems(): relay main() refuse-to-listen gate."""

    _GOOD = (
        "BROKER_TOOLS = frozenset({\"check_user_feedback\", \"get_session_info\"})\n"
        "def lane_notify(args):\n    pass\n"
        "WORKSPACE_TOOLS = [{\"name\": \"lane_notify\"}]\n"
        "def handle_workspace_tool(name, args):\n"
        '    if name == "lane_notify":\n        return lane_notify(args)\n'
    )

    def _fixture_bin(self, text=None, executable=True):
        tmp = tempfile.TemporaryDirectory(prefix="relay-gate-test-")
        self.addCleanup(tmp.cleanup)
        path = Path(tmp.name) / "codeg-mcp-workspace"
        path.write_text(self._GOOD if text is None else text, encoding="utf-8")
        path.chmod(0o755 if executable else 0o644)
        return str(path)

    def test_repo_aggregator_passes_gate(self):
        problems = relay.aggregator_problems(
            _REPO / check.PAYLOAD, blocked=set(check.EXPECTED_BLOCKED))
        self.assertEqual([], problems)

    def test_good_fixture_passes(self):
        # Validation must never execute the aggregator at relay startup.
        path = self._fixture_bin(self._GOOD + 'raise RuntimeError("not for import")\n')
        self.assertEqual([], relay.aggregator_problems(path, blocked=[]))

    def test_missing_bin_fails_loud(self):
        problems = relay.aggregator_problems("/nonexistent/codeg-mcp-workspace")
        self.assertTrue(any("does not exist" in p for p in problems), problems)

    def test_non_executable_bin_fails(self):
        problems = relay.aggregator_problems(self._fixture_bin(executable=False))
        self.assertTrue(any("not executable" in p for p in problems), problems)

    def test_missing_dispatch_fails(self):
        text = self._GOOD.replace('if name == "lane_notify":',
                                  'if name == "other":')
        problems = relay.aggregator_problems(self._fixture_bin(text))
        self.assertTrue(any("dispatch" in p for p in problems), problems)

    def test_missing_broker_gate_fails(self):
        text = self._GOOD.replace('"check_user_feedback", ', "")
        problems = relay.aggregator_problems(self._fixture_bin(text))
        self.assertTrue(any("BROKER_TOOLS lacks check_user_feedback" in p
                            for p in problems), problems)

    def test_blocked_required_tools_fail(self):
        for tool in ("lane_notify", "check_user_feedback"):
            problems = relay.aggregator_problems(
                self._fixture_bin(), blocked={tool})
            self.assertTrue(
                any("blocks required tool %s" % tool in p for p in problems),
                problems)

    def test_main_refuses_to_listen_with_missing_or_stale_override(self):
        with tempfile.TemporaryDirectory(prefix="relay-main-test-") as td:
            path = Path(td) / Path(check.OVERRIDE_PATH).name
            # A valid baked sibling must not mask the missing bind, and mere
            # mentions of lane_notify in a stale file aren't a definition.
            baked = Path(td) / Path(check.BAKED_PATH).name
            baked.write_text(self._GOOD, encoding="utf-8")
            baked.chmod(0o755)
            stale = self._GOOD.replace('WORKSPACE_TOOLS =', '# WORKSPACE_TOOLS =')
            env = dict(os.environ, CODEG_MCP_BIN=str(path),
                       CODEG_MCP_RELAY_LOG=os.path.join(td, "relay.log"),
                       CODEG_MCP_RELAY_BLOCKED_TOOLS=",".join(check.EXPECTED_BLOCKED),
                       CODEG_MCP_RELAY_LISTEN="127.0.0.1:0")
            env.pop("CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK", None)
            for source, detail in ((None, "does not exist"),
                                   (stale, "lacks lane_notify tool definition"),
                                   ("def unfinished(\n", "cannot parse aggregator")):
                with self.subTest(detail=detail):
                    if source is not None:
                        path.write_text(source, encoding="utf-8")
                        path.chmod(0o755)
                    res = subprocess.run(
                        [sys.executable, str(_HERE / "codeg-mcp-relay.py")],
                        env=env, capture_output=True, text=True, timeout=5)
                    self.assertEqual(1, res.returncode, res.stdout + res.stderr)
                    self.assertIn("aggregator check failed", res.stderr)
                    self.assertIn(str(path), res.stderr)
                    self.assertIn(detail, res.stderr)
                    self.assertNotIn("listening ", res.stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)
