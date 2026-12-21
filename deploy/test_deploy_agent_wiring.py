#!/usr/bin/env python3
"""Cold-start wiring tests for deploy/systemd/bridge-deploy-agent.service.

Run: python3 deploy/test_deploy_agent_wiring.py

Verifies the real systemd unit's ExecStart/Environment are consumable by the
actual deploy_agent.py CLI (not merely string-matched), that production
defaults keep automatic pipeline claim disabled, and that the real-Docker
smoke script fails closed with an honest UNKNOWN (rc=2) when Docker is absent.
"""

from __future__ import annotations

import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEPLOY_DIR = ROOT / "deploy"
if str(DEPLOY_DIR) not in sys.path:
    sys.path.insert(0, str(DEPLOY_DIR))

import deploy_agent as da  # noqa: E402
from test_deploy_agent import create_db  # noqa: E402

UNIT_PATH = ROOT / "deploy" / "systemd" / "bridge-deploy-agent.service"
ENV_EXAMPLE_PATH = ROOT / "deploy" / "systemd" / "deploy-agent.env.example"
SMOKE_PATH = ROOT / "deploy" / "docker" / "smoke-test-deploy-agent.sh"


def parse_unit(path: Path) -> dict:
    exec_start = ""
    env = {}
    env_files = []
    lines = path.read_text(encoding="utf-8").splitlines()
    i = 0
    while i < len(lines):
        line = lines[i].strip()
        if line.startswith("ExecStart="):
            parts = [line.split("=", 1)[1]]
            while parts[-1].endswith("\\") and i + 1 < len(lines):
                i += 1
                parts[-1] = parts[-1][:-1].rstrip()
                parts.append(lines[i].strip())
            exec_start = " ".join(parts)
        elif line.startswith("Environment="):
            for item in shlex.split(line.split("=", 1)[1]):
                key, _, value = item.partition("=")
                env[key] = value
        elif line.startswith("EnvironmentFile="):
            env_files.extend(shlex.split(line.split("=", 1)[1]))
        i += 1
    return {"exec_start": exec_start, "env": env, "env_files": env_files}


class DeployAgentWiringTest(unittest.TestCase):
    def test_service_execstart_is_real_agent_serve_and_unit_defaults_off(self):
        self.assertTrue(UNIT_PATH.is_file(), f"missing unit: {UNIT_PATH}")
        parsed = parse_unit(UNIT_PATH)
        self.assertEqual(
            parsed["exec_start"],
            "/usr/bin/python3 %h/bridge/deploy/deploy_agent.py serve",
        )
        self.assertTrue(parsed["env_files"])
        self.assertIn("-%h/.config/bridge/deploy-agent.env", parsed["env_files"])
        self.assertEqual(parsed["env"].get("PIPELINE_ENABLED"), "0")
        self.assertEqual(parsed["env"].get("BRIDGE_DEPLOY_AGENT_AUTO_CLAIM"), "0")
        self.assertEqual(parsed["env"].get("BRIDGE_DOCKER"), "docker")
        self.assertEqual(
            parsed["env"].get("BRIDGE_CONTROL_ENV_FILE"),
            "%h/bridge/deploy/docker/control.env",
        )
        unit_text = UNIT_PATH.read_text(encoding="utf-8")
        self.assertIn("Restart=always", unit_text)
        self.assertIn("WantedBy=default.target", unit_text)
        self.assertTrue(Path(parsed["exec_start"].split()[1].replace("%h/bridge", str(ROOT))).is_file())
        example = ENV_EXAMPLE_PATH.read_text(encoding="utf-8")
        self.assertIn("PIPELINE_ENABLED=0", example)
        self.assertIn("BRIDGE_DEPLOY_AGENT_AUTO_CLAIM=0", example)

    def test_real_consumer_loads_unit_pipeline_enabled_default_off(self):
        parsed = parse_unit(UNIT_PATH)
        env_parts = shlex.split(parsed["exec_start"])
        program = env_parts[0]
        script = Path(env_parts[1].replace("%h/bridge", str(ROOT)))
        self.assertTrue(script.is_file(), f"ExecStart script missing: {script}")
        subcommand = env_parts[2]
        if not Path(program).exists():
            program = sys.executable

        with tempfile.TemporaryDirectory(prefix="deploy-agent-wiring-") as td:
            tmp = Path(td)
            home = tmp / "home"
            home.mkdir()
            db = tmp / "bridge.db"
            create_db(db)
            sha = "c" * 40
            conn = da.db_connect(str(db))
            try:
                da.db_idem_put(conn, da.READY_SCOPE, sha, {
                    "sha": sha,
                    "state": "DEPLOY_READY",
                    "requested_at": da.utcnow(),
                    "requested_by": "wiring-test",
                })
            finally:
                conn.close()

            env = {
                "PATH": "/usr/bin:/bin",
                "HOME": str(home),
                "LANG": "C.UTF-8",
            }
            for key, value in parsed["env"].items():
                env[key] = value.replace("%h", str(home))

            cmd = [
                program, str(script), subcommand, "--once",
                "--db", str(db),
                "--state-dir", str(tmp / "state"),
                "--spec", str(ROOT / "deploy" / "docker" / "containers.spec.json"),
                "--repo-root", str(ROOT),
                "--control-env", str(tmp / "missing-control.env"),
                "--df-path", str(tmp),
                "--acp-cache-root", str(tmp / "acp-cache"),
                "--acp-backup-root", str(tmp / "acp-backups"),
            ]
            proc = subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=60)
            self.assertEqual(
                proc.returncode, 0,
                f"real CLI failed rc={proc.returncode}: {proc.stderr[-800:]}",
            )
            try:
                out = json.loads(proc.stdout)
            except json.JSONDecodeError as exc:
                self.fail(f"CLI did not emit JSON ({exc}): {proc.stdout[-600:]}")
            self.assertEqual(out.get("status"), "OK")
            self.assertIs(out.get("pipeline_enabled"), False)
            self.assertIs(out.get("auto_claim"), False)
            self.assertIsNone(out.get("claimed"))
            self.assertEqual((out.get("pending_request") or {}).get("sha"), sha)

            conn = da.db_connect(str(db))
            try:
                meta_row = conn.execute(
                    "SELECT response_json FROM idempotency_keys WHERE scope=? AND key=?",
                    (da.IDEM_SCOPE, "meta"),
                ).fetchone()
                self.assertIsNotNone(meta_row, "serve --once did not write meta row")
                meta = json.loads(meta_row["response_json"])
                self.assertIs(meta.get("pipeline_enabled"), False)
                self.assertIs(meta.get("auto_claim"), False)
                req_row = conn.execute(
                    "SELECT response_json FROM idempotency_keys WHERE scope=? AND key=?",
                    (da.READY_SCOPE, sha),
                ).fetchone()
                self.assertIsNotNone(req_row, "pending request disappeared under kill switch")
                self.assertEqual(json.loads(req_row["response_json"]).get("state"), "DEPLOY_READY")
            finally:
                conn.close()

    def test_smoke_script_is_real_docker_and_reports_unknown_without_docker(self):
        self.assertTrue(SMOKE_PATH.is_file(), f"missing smoke script: {SMOKE_PATH}")
        text = SMOKE_PATH.read_text(encoding="utf-8")
        self.assertNotIn("FakeDocker", text)
        self.assertNotIn("unittest.mock", text)
        self.assertIn("da.Docker(docker_bin)", text)
        self.assertIn('root / "deploy" / "deploy_agent.py"', text)
        self.assertIn("d.inspect_image(image)", text)
        self.assertIn("d.inspect_container(ctr)", text)
        self.assertIn('["stop", "-t", "1", ctr]', text)
        self.assertIn('["rm", "-f", ctr]', text)
        self.assertIn("DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN", text)
        self.assertIn("exit 2", text)
        self.assertTrue(os.access(SMOKE_PATH, os.X_OK))

        missing_docker = str(Path(tempfile.gettempdir()) / "no-such-docker-binary")
        env = os.environ.copy()
        env["DOCKER_BIN"] = missing_docker
        proc = subprocess.run(
            ["bash", str(SMOKE_PATH)], capture_output=True, text=True, env=env, timeout=30,
        )
        combined = proc.stdout + proc.stderr
        self.assertEqual(proc.returncode, 2, combined)
        self.assertIn("DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN", combined)
        self.assertIn("reason=docker-binary-absent", combined)
        self.assertNotIn("DEPLOY-AGENT-DOCKER-SMOKE=OK", combined)
        self.assertNotIn("=PASS", combined)

        if shutil.which("docker") is None:
            self.assertIn("UNKNOWN", combined)


if __name__ == "__main__":
    unittest.main(verbosity=2)
