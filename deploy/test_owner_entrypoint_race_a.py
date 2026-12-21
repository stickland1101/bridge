#!/usr/bin/env python3
"""Regression checks for the owner-entrypoint-race-a fix.

Root cause pinned by this suite: deploy-chain switch silently skipped an absent
`bridge-reconciler-owner` container (pre-existing 10-container deploy), so the
compose entrypoint never ran and bridge.db stayed at zero rows. The fix makes
the owner a default-created required service, gives the entrypoint an explicit
default-ON/disable-able switch, and keeps a dedicated health probe.
"""

from __future__ import annotations

import os
import stat
import subprocess
import sys
import tempfile
import time
import types
import unittest
from pathlib import Path
from unittest import mock

import yaml

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "deploy"))

import deploy_chain.switch as sw  # noqa: E402
from deploy_chain.common import Checks, DEFAULT_CREATE_MISSING, SERVICE_CONTAINERS  # noqa: E402

ENTRYPOINT = ROOT / "deploy/docker/entrypoint-reconciler-owner.sh"
HEALTHCHECK = ROOT / "deploy/docker/healthcheck-reconciler-owner.sh"
COMPOSE = ROOT / "deploy/docker/compose.control.yml"
ENV_EXAMPLE = ROOT / "deploy/docker/control.env.example"
README = ROOT / "deploy/docker/README.control-compose.md"
CHAIN_README = ROOT / "deploy/deploy_chain/README.md"


def _write_exec(path: Path, body: str) -> None:
    path.write_text("#!/bin/bash\n" + body, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)


class WiringAndEscapeHatchTest(unittest.TestCase):
    def test_compose_defaults_owner_enabled_and_documented(self) -> None:
        svc = yaml.safe_load(COMPOSE.read_text(encoding="utf-8"))["services"]["reconciler-owner"]
        env = svc["environment"]
        self.assertEqual(env.get("BRIDGE_RECONCILER_ENABLED"), "${BRIDGE_RECONCILER_ENABLED:-1}")
        self.assertEqual(env.get("BRIDGE_OWNER_MATERIALIZE"), "${BRIDGE_OWNER_MATERIALIZE:-1}")
        env_example = ENV_EXAMPLE.read_text(encoding="utf-8")
        self.assertIn("BRIDGE_RECONCILER_ENABLED", env_example)
        self.assertIn("BRIDGE_OWNER_MATERIALIZE", env_example)
        readme = README.read_text(encoding="utf-8")
        self.assertIn("BRIDGE_RECONCILER_ENABLED=1", readme)
        self.assertIn("BRIDGE_RECONCILER_ENABLED=0", readme)
        self.assertIn("BRIDGE_OWNER_MATERIALIZE=1", readme)
        self.assertIn("BRIDGE_OWNER_MATERIALIZE=0", readme)
        self.assertIn("reconciler-owner", DEFAULT_CREATE_MISSING)
        self.assertIn("reconciler-owner", CHAIN_README.read_text(encoding="utf-8"))

    def test_entrypoint_disabled_once_is_noop_without_invoking_binary(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            log = tmp / "args.log"
            _write_exec(tmp / "bin/bridge", f'printf "%s\\n" "$*" >> "{log}"\n')
            env = os.environ.copy()
            env.update(
                {
                    "BRIDGE_BIN": str(tmp / "bin/bridge"),
                    "BRIDGE_DB": str(tmp / "state/bridge.db"),
                    "BRIDGE_RECONCILER_ENABLED": "0",
                    "BRIDGE_RECONCILER_ONCE": "1",
                }
            )
            proc = subprocess.run(
                [str(ENTRYPOINT)], env=env, capture_output=True, text=True, timeout=5, check=False
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("disabled via BRIDGE_RECONCILER_ENABLED=0", proc.stderr)
            self.assertFalse(log.exists(), "disabled escape hatch must not invoke bridge")
            self.assertFalse((tmp / "state/bridge.db").exists())

    def test_entrypoint_disabled_resident_stays_alive_and_exits_on_term(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            log = tmp / "args.log"
            _write_exec(tmp / "bin/bridge", f'printf "%s\\n" "$*" >> "{log}"\n')
            env = os.environ.copy()
            env.update(
                {
                    "BRIDGE_BIN": str(tmp / "bin/bridge"),
                    "BRIDGE_DB": str(tmp / "state/bridge.db"),
                    "BRIDGE_RECONCILER_ENABLED": "false",
                }
            )
            proc = subprocess.Popen(
                [str(ENTRYPOINT)], env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True
            )
            try:
                time.sleep(0.5)
                self.assertIsNone(proc.poll(), "disabled resident entrypoint must stay Up, not hot-loop")
                self.assertFalse(log.exists(), "disabled resident must not invoke bridge")
            finally:
                proc.terminate()
                try:
                    _, stderr = proc.communicate(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    _, stderr = proc.communicate()
            self.assertEqual(proc.returncode, 0, stderr)
            self.assertIn("disabled via BRIDGE_RECONCILER_ENABLED=false", stderr)

    def test_entrypoint_rejects_invalid_enabled_value(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            _write_exec(tmp / "bin/bridge", "exit 0\n")
            env = os.environ.copy()
            env.update(
                {
                    "BRIDGE_BIN": str(tmp / "bin/bridge"),
                    "BRIDGE_DB": str(tmp / "state/bridge.db"),
                    "BRIDGE_RECONCILER_ENABLED": "maybe",
                }
            )
            proc = subprocess.run(
                [str(ENTRYPOINT)], env=env, capture_output=True, text=True, timeout=5, check=False
            )
            self.assertEqual(proc.returncode, 2)
            self.assertIn("BRIDGE_RECONCILER_ENABLED must be", proc.stderr)

    def test_healthcheck_disabled_is_healthy_without_binary_or_db(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            env = os.environ.copy()
            env.update(
                {
                    "BRIDGE_BIN": str(Path(raw) / "missing-bridge"),
                    "BRIDGE_DB": str(Path(raw) / "missing.db"),
                    "BRIDGE_RECONCILER_ENABLED": "off",
                }
            )
            proc = subprocess.run(
                [str(HEALTHCHECK)], env=env, capture_output=True, text=True, timeout=5, check=False
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("disabled via BRIDGE_RECONCILER_ENABLED", proc.stdout)


class DeploySwitchMissingOwnerTest(unittest.TestCase):
    def test_missing_owner_is_auto_created_and_probed_but_optional_absent_still_skipped(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            bindir = tmp / "bin"
            bindir.mkdir()
            docker_log = tmp / "docker.log"
            _write_exec(bindir / "docker", f'printf "%s\\n" "$*" >> "{docker_log}"\n')
            control_env = tmp / "control.env"
            control_env.write_text("BRIDGE_CONTROL_IMAGE=bridge-control:old\n", encoding="utf-8")
            relay_env = tmp / "relay.env"
            relay_env.write_text("RELAY_TOKEN=synthetic\n", encoding="utf-8")
            services = list(sw.DEFAULT_SWITCH_ORDER)
            absent = {"reconciler-owner", "cred-broker"}
            snapshot = {
                "files": [],
                "switch_order": services,
                "containers": {
                    SERVICE_CONTAINERS[s]: {"exists": s not in absent}
                    for s in services
                },
            }
            args = types.SimpleNamespace(
                repo_root=str(ROOT),
                compose=str(COMPOSE),
                control_env=str(control_env),
                relay_env=str(relay_env),
                relay_mode="auto",
                broker_config=None,
                executors_dir=None,
                allow_mcp_override_drop=False,
                min_free_gb=0.0,
                candidate="6e16c990f561f366b89eff60513c6ed94fa47a55",
                registry="ghcr.io",
                owner="stickland1101",
                images="control,relay,executor",
                no_latest_check=True,
                allow_version_mismatch=False,
                docker_smoke=False,
                services=None,
                include_missing=False,
                max_live=-1,
                drain_timeout=1,
                dash_url="http://127.0.0.1:8765",
                health_timeout=1,
                probe_timeout=1,
                snapshot=str(tmp / "snapshot.json"),
                execute=True,
                yes=True,
                timeout=1,
                rollback_on_fail=True,
                json=True,
                no_state=True,
                state_dir=str(tmp / "state"),
            )
            probed: list[str] = []

            def fake_probe(service, **kwargs):
                probed.append(service)
                return True, "ok"

            env = {"PATH": str(bindir) + os.pathsep + os.environ.get("PATH", "")}
            with mock.patch.dict(os.environ, env, clear=False), \
                 mock.patch.object(sw, "preflight_checks", return_value=(Checks(), {})), \
                 mock.patch.object(sw, "image_smoke_checks", return_value=(Checks(), {})), \
                 mock.patch.object(sw, "drain_check", return_value=(True, "skip")), \
                 mock.patch.object(sw, "collect_snapshot", return_value=snapshot), \
                 mock.patch.object(sw, "wait_health", return_value="healthy"), \
                 mock.patch.object(sw, "service_probe", side_effect=fake_probe), \
                 mock.patch.object(sw, "which", return_value=str(bindir / "docker")):
                rc = sw.run_switch(args)
            self.assertEqual(rc, 0)
            ops = docker_log.read_text(encoding="utf-8").splitlines()
            ups = [line for line in ops if " up " in f" {line} "]
            self.assertTrue(
                any(" reconciler-owner" in line for line in ups),
                f"missing reconciler-owner must be auto-created; docker ops={ops}",
            )
            self.assertFalse(
                any(" cred-broker" in line for line in ups),
                "profile-gated cred-broker absent must still require --include-missing",
            )
            self.assertIn("reconciler-owner", probed)
            self.assertNotIn("cred-broker", probed)

    def test_owner_probe_runs_dedicated_fail_closed_healthcheck(self) -> None:
        proc = types.SimpleNamespace(returncode=0, stdout="mode=shadow rows=5\n", stderr="")
        with mock.patch.object(sw, "run_cmd", return_value=proc) as run_cmd:
            ok, detail = sw.service_probe(
                "reconciler-owner", docker="docker-test", repo_root=ROOT, timeout=2
            )
        self.assertTrue(ok)
        self.assertIn("mode=shadow rows=5", detail)
        argv = run_cmd.call_args.args[0]
        self.assertEqual(
            argv,
            [
                "docker-test",
                "exec",
                SERVICE_CONTAINERS["reconciler-owner"],
                "/usr/local/bin/healthcheck-reconciler-owner",
            ],
        )

    def test_owner_probe_passes_through_failure(self) -> None:
        proc = types.SimpleNamespace(returncode=1, stdout="", stderr="stale tick\n")
        with mock.patch.object(sw, "run_cmd", return_value=proc):
            ok, detail = sw.service_probe(
                "reconciler-owner", docker="docker-test", repo_root=ROOT, timeout=2
            )
        self.assertFalse(ok)
        self.assertIn("stale tick", detail)


if __name__ == "__main__":
    unittest.main()
