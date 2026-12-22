#!/usr/bin/env python3
"""Deployment-form cold-start two-state test for PIPELINE_ENABLED.

Runs the real deploy_agent.py CLI (`serve --once`) against a real temp SQLite
DB with a pending DEPLOY_READY request, comparing PIPELINE_ENABLED=0 (off) and
PIPELINE_ENABLED=1 (on). Also verifies the lifecycle registry registers the
env keys involved.

Run: python3 deploy/test_pipeline_enabled_wiring.py
"""

from __future__ import annotations

import json
import os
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

SCRIPT = ROOT / "deploy" / "deploy_agent.py"
SPEC = ROOT / "deploy" / "docker" / "containers.spec.json"
REGISTRY = ROOT / "docs" / "lifecycle-registry.md"
SHA = "d" * 40


def make_db_with_pending(tmp: Path, extra: dict | None = None) -> Path:
    db = tmp / "bridge.db"
    create_db(db)
    conn = da.db_connect(str(db))
    try:
        payload = {
            "sha": SHA,
            "state": "DEPLOY_READY",
            "requested_at": da.utcnow(),
            "requested_by": "pipeline-enabled-wiring-test",
        }
        payload.update(extra or {})
        da.db_idem_put(conn, da.READY_SCOPE, SHA, payload)
    finally:
        conn.close()
    return db


def run_serve(tmp: Path, db: Path, extra_env: dict[str, str]):
    control_env = tmp / "control.env"
    now = int(__import__("time").time())
    control_env.write_text(
        f"BRIDGE_CRED_EXPIRES={now + 3600}\nBRIDGE_CRED_MAX_EXPIRES={now + 7200}\n",
        encoding="utf-8",
    )
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(tmp / "home"),
        "LANG": "C.UTF-8",
        "BRIDGE_DOCKER": str(tmp / "no-such-docker"),
    }
    env.update(extra_env)
    (tmp / "home").mkdir(exist_ok=True)
    cmd = [
        sys.executable, str(SCRIPT), "serve", "--once",
        "--db", str(db),
        "--state-dir", str(tmp / "state"),
        "--spec", str(SPEC),
        "--repo-root", str(ROOT),
        "--control-env", str(control_env),
        "--df-path", str(tmp),
        "--acp-cache-root", str(tmp / "acp-cache"),
        "--acp-backup-root", str(tmp / "acp-backups"),
        "--docker", str(tmp / "no-such-docker"),
    ]
    return subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=60)


def request_state(db: Path) -> str:
    conn = da.db_connect(str(db))
    try:
        row = conn.execute(
            "SELECT response_json FROM idempotency_keys WHERE scope=? AND key=?",
            (da.READY_SCOPE, SHA),
        ).fetchone()
        return json.loads(row["response_json"]).get("state") if row else ""
    finally:
        conn.close()


class PipelineEnabledWiringTest(unittest.TestCase):
    def _parse_output(self, proc: subprocess.CompletedProcess) -> dict:
        text = proc.stdout.strip()
        if not text:
            self.fail(f"no stdout rc={proc.returncode} stderr={proc.stderr[-800:]}")
        try:
            return json.loads(text)
        except json.JSONDecodeError:
            # execute_deploy report path may print JSON after an earlier line;
            # accept the last complete JSON object.
            start = text.find("{")
            return json.loads(text[start:])

    def test_off_state_claims_nothing_and_preserves_request(self):
        with tempfile.TemporaryDirectory(prefix="pipeline-enabled-off-") as td:
            tmp = Path(td)
            db = make_db_with_pending(tmp)
            proc = run_serve(tmp, db, {
                "PIPELINE_ENABLED": "0",
                "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM": "1",
            })
            self.assertEqual(proc.returncode, 0, proc.stderr[-800:] + proc.stdout[-800:])
            out = self._parse_output(proc)
            self.assertIs(out.get("pipeline_enabled"), False)
            self.assertIs(out.get("auto_claim"), False)
            self.assertIsNone(out.get("claimed"))
            self.assertEqual((out.get("pending_request") or {}).get("sha"), SHA)
            self.assertEqual(request_state(db), "DEPLOY_READY")

    def test_on_state_claims_deploy_ready_through_real_cli(self):
        with tempfile.TemporaryDirectory(prefix="pipeline-enabled-on-") as td:
            tmp = Path(td)
            db = make_db_with_pending(tmp)
            proc = run_serve(tmp, db, {"PIPELINE_ENABLED": "1"})
            out = self._parse_output(proc)
            self.assertIs(out.get("pipeline_enabled"), True)
            self.assertIs(out.get("auto_claim"), True)
            self.assertEqual((out.get("claimed") or {}).get("sha"), SHA)
            # Claiming moves the request out of DEPLOY_READY before any deploy
            # gate/docker work; docker is intentionally absent on this host.
            self.assertEqual(request_state(db), "CLAIMED")
            self.assertIn("deploy_rc", out)

    def test_min_agent_version_is_checked_before_claim(self):
        # A request that this agent cannot satisfy must not be marked CLAIMED:
        # the claim precondition (version) is evaluated first, and the request
        # becomes a terminal REFUSED instead of looking like an active deploy.
        with tempfile.TemporaryDirectory(prefix="pipeline-enabled-minver-") as td:
            tmp = Path(td)
            db = make_db_with_pending(tmp, {"min_agent_version": "999.0.0"})
            proc = run_serve(tmp, db, {"PIPELINE_ENABLED": "1"})
            out = self._parse_output(proc)
            self.assertIs(out.get("auto_claim"), True)
            self.assertEqual((out.get("deploy") or {}).get("status"), "REFUSED")
            self.assertEqual(request_state(db), "REFUSED")

    def test_auto_claim_alias_and_unset_policy(self):
        with tempfile.TemporaryDirectory(prefix="pipeline-enabled-alias-") as td:
            tmp = Path(td)
            db = make_db_with_pending(tmp)
            proc = run_serve(tmp, db, {"BRIDGE_DEPLOY_AGENT_AUTO_CLAIM": "1"})
            out = self._parse_output(proc)
            self.assertIs(out.get("pipeline_enabled"), True)
            self.assertIs(out.get("auto_claim"), True)
            self.assertEqual((out.get("claimed") or {}).get("sha"), SHA)
            self.assertEqual(request_state(db), "CLAIMED")

        with tempfile.TemporaryDirectory(prefix="pipeline-enabled-unset-") as td:
            tmp = Path(td)
            db = make_db_with_pending(tmp)
            proc = run_serve(tmp, db, {})
            self.assertEqual(proc.returncode, 0, proc.stderr[-800:])
            out = self._parse_output(proc)
            self.assertIs(out.get("pipeline_enabled"), True)
            self.assertIs(out.get("auto_claim"), False)
            self.assertIsNone(out.get("claimed"))
            self.assertEqual(request_state(db), "DEPLOY_READY")

    def test_env_registered_in_lifecycle_registry(self):
        text = REGISTRY.read_text(encoding="utf-8")
        for needle in (
            "deploy-pipeline-enabled-off",
            "PIPELINE_ENABLED",
            "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM",
            "deploy/deploy_agent.py:",
            "每月演练",
        ):
            self.assertIn(needle, text)
        # escape hatch row is registered explicitly (added by this lane)
        self.assertIn("deploy-agent-escape-hatch", text)
        self.assertIn("BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH", text)


if __name__ == "__main__":
    unittest.main(verbosity=2)
