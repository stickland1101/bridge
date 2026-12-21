#!/usr/bin/env python3
"""Offline regression tests for deploy/deploy-chain.py (no docker, no network)."""

from __future__ import annotations

import contextlib
import io
import json
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "deploy"))

from deploy_chain.backtest import (  # noqa: E402
    dash_session_checks,
    gate0_checks,
    work_repo_checks,
)
from deploy_chain.common import Checks, load_env_file, sanitize_env  # noqa: E402
from deploy_chain.images import fetch_manifest  # noqa: E402
from deploy_chain.preflight import (  # noqa: E402
    mcp_mount_guard,
    relay_contract_checks,
)
from deploy_chain.promote import promote_gate_checks  # noqa: E402
from deploy_chain.snapshot import container_snapshot  # noqa: E402
from deploy_chain.switch import rollback_containers  # noqa: E402


def run(cmd, cwd=None):
    return subprocess.run(cmd, cwd=cwd, check=True, text=True, capture_output=True)


def make_repo(tmp: Path) -> Path:
    repo = tmp / "repo"
    repo.mkdir()
    run(["git", "init", "-q", "-b", "main", str(repo)])
    run(["git", "-C", str(repo), "config", "user.email", "test@example.com"])
    run(["git", "-C", str(repo), "config", "user.name", "test"])
    (repo / ".cnb.yml").write_text(
        "main:\n  push:\n    - name: docker-images-main-push\n"
        "      script: |\n        SHORT7=abc1234\n"
        "        for target in control relay executor; do echo sha-${SHORT7}; done\n"
    )
    run(["git", "-C", str(repo), "add", ".cnb.yml"])
    run(["git", "-C", str(repo), "commit", "-q", "-m", "init"])
    run(["git", "-C", str(repo), "checkout", "-q", "-b", "beta"])
    (repo / "feature.txt").write_text("beta change\n")
    run(["git", "-C", str(repo), "add", "feature.txt"])
    run(["git", "-C", str(repo), "commit", "-q", "-m", "beta feature"])
    return repo


class DeployChainTest(unittest.TestCase):
    def test_env_file_parsing_and_redaction(self):
        with tempfile.TemporaryDirectory() as td:
            path = Path(td) / "relay.env"
            path.write_text(
                "# comment\nRELAY_TOKEN=super-secret-value\nHOME=/home/bridge\nexport QUOTED='x y'\n"
            )
            env = load_env_file(path)
            self.assertEqual(env["RELAY_TOKEN"], "super-secret-value")
            self.assertEqual(env["QUOTED"], "x y")
            sanitized = json.dumps(sanitize_env([f"{k}={v}" for k, v in env.items()]))
            self.assertNotIn("super-secret-value", sanitized)
            self.assertIn("RELAY_TOKEN", sanitized)

    def test_promote_gate_ff_only(self):
        with tempfile.TemporaryDirectory() as td:
            repo = make_repo(Path(td))
            checks, manifest = promote_gate_checks(repo=repo, main_ref="main", beta_ref="beta")
            self.assertTrue(checks.ok(), checks.items)
            self.assertTrue(manifest["ff_only"])
            self.assertEqual(manifest["candidate_sha"], manifest["beta"])
            self.assertEqual(manifest["main_only_commits"], 0)
            self.assertGreaterEqual(manifest["beta_only_commits"], 1)

    def test_promote_gate_rejects_main_ahead(self):
        with tempfile.TemporaryDirectory() as td:
            repo = make_repo(Path(td))
            run(["git", "-C", str(repo), "checkout", "-q", "main"])
            (repo / "hotfix.txt").write_text("main only\n")
            run(["git", "-C", str(repo), "add", "hotfix.txt"])
            run(["git", "-C", str(repo), "commit", "-q", "-m", "main hotfix"])
            checks, manifest = promote_gate_checks(repo=repo, main_ref="main", beta_ref="beta")
            self.assertFalse(checks.ok())
            self.assertFalse(manifest["ff_only"])
            self.assertTrue(any(c["name"] == "main-not-ahead" and not c["ok"] for c in checks.items))

    def test_promote_gate_rejects_nothing_to_promote(self):
        with tempfile.TemporaryDirectory() as td:
            repo = make_repo(Path(td))
            checks, _ = promote_gate_checks(repo=repo, main_ref="main", beta_ref="main")
            self.assertFalse(checks.ok())
            self.assertTrue(any(c["name"] == "beta-has-new-commits" and not c["ok"] for c in checks.items))

    def test_promote_gate_rejects_dirty_expectation_and_failing_test(self):
        with tempfile.TemporaryDirectory() as td:
            repo = make_repo(Path(td))
            checks, _ = promote_gate_checks(
                repo=repo, main_ref="main", beta_ref="beta", expect_beta="deadbeef"
            )
            self.assertFalse(checks.ok())
            checks, _ = promote_gate_checks(
                repo=repo, main_ref="main", beta_ref="beta", test_cmds=["false"]
            )
            self.assertFalse(checks.ok())
            self.assertTrue(any(c["name"] == "test-1" and not c["ok"] for c in checks.items))
            (repo / "feature.txt").write_text("dirty\n")
            checks, _ = promote_gate_checks(repo=repo, main_ref="main", beta_ref="beta")
            self.assertFalse(checks.ok())

    def test_promote_gate_rejects_stale_remote_tracking_ref(self):
        with tempfile.TemporaryDirectory() as td:
            repo = make_repo(Path(td))
            bare = Path(td) / "remote.git"
            run(["git", "init", "--bare", "-q", str(bare)])
            run(["git", "-C", str(repo), "remote", "add", "origin", str(bare)])
            run(["git", "-C", str(repo), "push", "-q", "origin", "main", "beta"])
            run(["git", "-C", str(repo), "fetch", "-q", "origin"])
            checks, _ = promote_gate_checks(
                repo=repo, main_ref="origin/main", beta_ref="origin/beta"
            )
            self.assertTrue(checks.ok(), checks.items)

            stale = run(["git", "-C", str(repo), "rev-parse", "origin/main"]).stdout.strip()
            run(["git", "-C", str(repo), "push", "-q", "origin", "beta:main"])
            run(["git", "-C", str(repo), "update-ref", "refs/remotes/origin/main", stale])
            checks, _ = promote_gate_checks(
                repo=repo, main_ref="origin/main", beta_ref="origin/beta"
            )
            self.assertFalse(checks.ok())
            self.assertTrue(any(c["name"] == "main-ref-fresh" and not c["ok"] for c in checks.items))

    def test_relay_contract_per_launch_path(self):
        with tempfile.TemporaryDirectory() as td:
            env = Path(td) / "relay.env"
            env.write_text("RELAY_TOKEN=x\n")
            env.chmod(0o600)
            standalone = """
services:
  relay:
    user: "1000:1000"
    environment:
      HOME: /home/bridge
    env_file:
      - relay.env
"""
            checks = Checks()
            relay_contract_checks(checks, compose_text=standalone, relay_env=env, relay_mode="standalone")
            self.assertTrue(checks.ok(), checks.items)

            checks = Checks()
            relay_contract_checks(
                checks,
                compose_text=standalone.replace("    env_file:\n      - relay.env\n", ""),
                relay_env=env,
                relay_mode="standalone",
            )
            self.assertFalse(checks.ok())

            control = standalone.replace("    env_file:\n      - relay.env\n", "")
            checks = Checks()
            relay_contract_checks(
                checks,
                compose_text=control,
                relay_env=Path(td) / "not-used-in-control-mode.env",
                relay_mode="control",
                control_env=env,
            )
            self.assertTrue(checks.ok(), checks.items)
            self.assertTrue(any(c["name"] == "relay-env:exists" and not c["fatal"] for c in checks.items))

            checks = Checks()
            relay_contract_checks(
                checks,
                compose_text=control,
                relay_env=env,
                relay_mode="control",
                control_env=Path(td) / "missing-control.env",
            )
            self.assertFalse(checks.ok())

    def test_mcp_mount_guard(self):
        legacy = [
            {
                "Type": "bind",
                "Source": "/old/codeg-mcp-workspace.py",
                "Destination": "/usr/local/bin/codeg-mcp-workspace",
            }
        ]
        checks = Checks()
        mcp_mount_guard(checks, old_mounts=legacy, new_volumes=[], allow_drop=False)
        self.assertFalse(checks.ok())

        checks = Checks()
        mcp_mount_guard(
            checks,
            old_mounts=legacy,
            new_volumes=["/old/codeg-mcp-workspace.py:/usr/local/bin/codeg-mcp-workspace:ro"],
            allow_drop=False,
        )
        self.assertTrue(checks.ok(), checks.items)

        checks = Checks()
        mcp_mount_guard(checks, old_mounts=legacy, new_volumes=[], allow_drop=True)
        self.assertTrue(checks.ok())
        self.assertTrue(
            any((not c["fatal"]) and "drop explicitly allowed" in c["detail"] for c in checks.items)
        )

        checks = Checks()
        mcp_mount_guard(checks, old_mounts=[], new_volumes=[], allow_drop=False)
        self.assertTrue(checks.ok())

    def test_dash_session_reconciliation(self):
        good = {
            "overview": {
                "sessions": 13,
                "pools": [{"sessions": 10}, {"sessions": 3}],
                "session_reconcile": {
                    "ok": True,
                    "mismatch": False,
                    "degraded": False,
                    "checks": [
                        {
                            "key": "registry_vs_codeg",
                            "status": "ok",
                            "delta": 0,
                            "message": "13 vs 13",
                        }
                    ],
                },
            },
            "session_registry": {"known": True, "live": 13},
        }
        checks = dash_session_checks(good, expect_live=13)
        self.assertTrue(checks.ok(), checks.items)

        bad = json.loads(json.dumps(good))
        bad["overview"]["sessions"] = 12
        bad["session_registry"]["live"] = 12
        bad["overview"]["session_reconcile"]["ok"] = False
        bad["overview"]["session_reconcile"]["mismatch"] = True
        bad["overview"]["session_reconcile"]["checks"][0].update({"status": "mismatch", "delta": 1})
        checks = dash_session_checks(bad, expect_live=13)
        self.assertFalse(checks.ok())

    def test_gate0_and_work_repos(self):
        with tempfile.TemporaryDirectory() as td:
            work = Path(td) / "work"
            work.mkdir()
            checks = gate0_checks(work_root=work, hostname="lane-host", allow_empty_checkout=True)
            self.assertTrue(checks.ok(), checks.items)
            checks = gate0_checks(work_root=work, hostname="hcss-ecs-47d5", allow_empty_checkout=True)
            self.assertFalse(checks.ok())

            for i in range(4):
                repo = work / f"repo{i}"
                run(["git", "init", "-q", str(repo)])
            checks, found = work_repo_checks(work_root=work, min_count=4)
            self.assertTrue(checks.ok(), checks.items)
            self.assertEqual(len(found), 4)
            checks, _ = work_repo_checks(work_root=work, expected=["repo0", "missing"], min_count=4)
            self.assertFalse(checks.ok())

    def test_snapshot_redacts_env_values(self):
        with tempfile.TemporaryDirectory() as td:
            fake = Path(td) / "docker"
            fake.write_text(
                "#!/bin/sh\n"
                "cat <<'JSON'\n"
                '[{"Id":"abc","Image":"sha256:111","Config":{"Image":"bridge-control:old",'
                '"User":"1000:1000","Env":["BRIDGE_CRED_TOKEN=cbt_do_not_leak","HOME=/home/bridge"],'
                '"Labels":{"org.opencontainers.image.version":"old"},"Entrypoint":["/x"],"Cmd":["y"]},'
                '"Mounts":[{"Type":"bind","Source":"/s","Destination":"/d","RW":true,"Mode":"rw"}],'
                '"State":{"Status":"running","Health":{"Status":"healthy"}},"RestartCount":0,'
                '"RepoDigests":[],"Created":"now"}]\n'
                "JSON\n"
            )
            fake.chmod(0o755)
            snap = container_snapshot(str(fake), "bridge-relay")
            rendered = json.dumps(snap)
            self.assertNotIn("cbt_do_not_leak", rendered)
            self.assertIn("BRIDGE_CRED_TOKEN", rendered)
            self.assertEqual(snap["user"], "1000:1000")

    def test_fetch_manifest_offline(self):
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):  # noqa: N802
                if self.path.startswith("/token"):
                    body = json.dumps({"token": "t"}).encode()
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                elif self.path == "/v2/owner/image/manifests/good":
                    body = b'{"schemaVersion":2}'
                    self.send_response(200)
                    self.send_header("Docker-Content-Digest", "sha256:deadbeef")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                else:
                    self.send_response(404)
                    self.end_headers()

            def log_message(self, *args):
                return

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            base = f"http://127.0.0.1:{server.server_port}"
            good = fetch_manifest(base, base + "/token", "owner/image", "good")
            self.assertEqual(good["status"], 200)
            self.assertEqual(good["digest"], "sha256:deadbeef")
            missing = fetch_manifest(base, base + "/token", "owner/image", "missing")
            self.assertEqual(missing["status"], 404)
        finally:
            server.shutdown()
            server.server_close()

    def test_rollback_dry_run_is_reverse_order(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            snapshot = {
                "files": [],
                "containers": {
                    "bridge-relay": {"exists": True, "config_image": "bridge-control:old-relay"},
                    "bridge-dash": {"exists": True, "config_image": "bridge-control:old-dash"},
                },
            }
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rollback_containers(
                    snapshot,
                    ["relay", "dash"],
                    repo_root=tmp,
                    compose=tmp / "compose.control.yml",
                    control_env=tmp / "control.env",
                    execute=False,
                )
            out = buf.getvalue()
            self.assertLess(out.index(" dash"), out.index(" relay"))
            self.assertIn("BRIDGE_CONTROL_IMAGE", out)
            self.assertNotIn("docker compose", out.split("DRY-RUN:")[0])


if __name__ == "__main__":
    unittest.main()
