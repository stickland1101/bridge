#!/usr/bin/env python3
"""Regression checks for default reconciler-owner deploy wiring.

Run: python3 deploy/test_reconciler_owner_deploy.py
Background: lane 25067a6 added the `reconciler-owner serve/status` CLI and its
cold-start DB test, but no entrypoint/compose/systemd/deploy-chain wiring, so a
default deploy never started the owner or produced a shadow tick. This test pins
the wiring contract:
  - compose has a resident (profile-less) `reconciler-owner` service that is
    started by plain `docker compose up -d`, in shadow mode, single writer,
    with state rw + codeg ro mounts and unlimited
    `${BRIDGE_RECONCILER_MEM_LIMIT:-0}` default;
  - Dockerfile installs the entrypoint and healthcheck;
  - systemd unit mirrors the same resident shadow loop;
  - deploy chain / memory tests know the container and default switch order;
  - entrypoint passes the canonical paths/flags to the real CLI, supports only
    shadow, and fails closed on missing binary/mode;
  - healthcheck fails closed on stale/zero-row/non-shadow status.

Execute the real cold-start five-table smoke with
scripts/reconciler-owner-coldstart-smoke.sh.
"""

from __future__ import annotations

import json
import os
import re
import stat
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent
ENTRYPOINT = ROOT / "deploy/docker/entrypoint-reconciler-owner.sh"
HEALTHCHECK = ROOT / "deploy/docker/healthcheck-reconciler-owner.sh"
COMPOSE = ROOT / "deploy/docker/compose.control.yml"
DOCKERFILE = ROOT / "deploy/docker/Dockerfile"
RUN_COMPOSE = ROOT / "deploy/docker/run-control-compose.sh"
SYSTEMD = ROOT / "deploy/systemd/bridge-reconciler-owner.service"
ENV_EXAMPLE = ROOT / "deploy/docker/control.env.example"
README = ROOT / "deploy/docker/README.control-compose.md"
REGISTRY = ROOT / "docs/lifecycle-registry.md"
MEMORY_DOC = ROOT / "docs/container-memory-limits.md"
COMMON_PY = ROOT / "deploy/deploy_chain/common.py"
SMOKE = ROOT / "scripts/reconciler-owner-coldstart-smoke.sh"


def _load_compose() -> dict:
    with COMPOSE.open(encoding="utf-8") as f:
        return yaml.safe_load(f)


def _write_fake_bridge(path: Path, body: str) -> None:
    path.write_text("#!/bin/bash\n" + body, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)


class WiringTest(unittest.TestCase):
    def test_reconciler_owner_is_default_resident_shadow_service(self) -> None:
        svc = _load_compose()["services"].get("reconciler-owner")
        self.assertIsNotNone(svc, "compose.control.yml must define reconciler-owner")
        self.assertNotIn("profiles", svc, "reconciler-owner must start on plain `up -d`")
        self.assertEqual(svc.get("restart"), "unless-stopped")
        self.assertEqual(svc.get("network_mode"), "host")
        self.assertEqual(svc.get("user"), "1000:1000")
        self.assertTrue(svc.get("read_only"))
        self.assertIn("ALL", svc.get("cap_drop", []))
        self.assertEqual(svc.get("mem_limit"), "${BRIDGE_RECONCILER_MEM_LIMIT:-0}")
        self.assertEqual(svc.get("container_name"), "bridge-reconciler-owner")
        self.assertEqual(
            svc.get("entrypoint"),
            ["/usr/local/bin/entrypoint-reconciler-owner.sh"],
        )

        env = svc.get("environment") or {}
        self.assertEqual(env.get("BRIDGE_OWNER_MATERIALIZE"), "${BRIDGE_OWNER_MATERIALIZE:-1}")
        self.assertEqual(env.get("BRIDGE_RECONCILER_MODE"), "${BRIDGE_RECONCILER_MODE:-shadow}")
        self.assertEqual(env.get("BRIDGE_RECONCILER_INTERVAL"), "${BRIDGE_RECONCILER_INTERVAL:-60s}")
        self.assertEqual(env.get("BRIDGE_OWNER_PIPELINE"), "${BRIDGE_OWNER_PIPELINE:-1}")
        self.assertIn("bridge.db", env.get("BRIDGE_DB", ""))
        self.assertIn("dispatches.jsonl", env.get("BRIDGE_DISPATCH_LEDGER", ""))
        self.assertNotIn("BRIDGE_DB_WRITE", env, "owner must not inherit the shadow kill switch")
        self.assertNotIn("BRIDGE_LANE_ALLOW_REAL", env, "owner is observation-only")
        self.assertNotIn("BRIDGE_LANE_DISPATCH_TOKEN", env)

        joined = "\n".join(str(v) for v in svc.get("volumes") or [])
        self.assertIn("/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw", joined)
        self.assertIn("/home/collin/.local/share/codeg:/home/bridge/.local/share/codeg:ro", joined)
        self.assertTrue(svc.get("healthcheck", {}).get("test"))
        self.assertEqual(
            svc["healthcheck"]["test"],
            ["CMD", "/usr/local/bin/healthcheck-reconciler-owner"],
        )

    def test_dockerfile_and_run_compose_wire_owner(self) -> None:
        dockerfile = DOCKERFILE.read_text(encoding="utf-8")
        self.assertIn(
            "COPY deploy/docker/entrypoint-reconciler-owner.sh /usr/local/bin/entrypoint-reconciler-owner.sh",
            dockerfile,
        )
        self.assertIn(
            "COPY deploy/docker/healthcheck-reconciler-owner.sh /usr/local/bin/healthcheck-reconciler-owner",
            dockerfile,
        )
        run_compose = RUN_COMPOSE.read_text(encoding="utf-8")
        self.assertIn("systemctl stop bridge-reconciler-owner.service", run_compose)
        self.assertIn("exec -T reconciler-owner /usr/local/bin/healthcheck-reconciler-owner", run_compose)
        self.assertIn("refusing to claim deploy complete", run_compose)

    def test_systemd_unit_is_resident_shadow(self) -> None:
        text = SYSTEMD.read_text(encoding="utf-8")
        self.assertIn("ExecStart=/usr/local/bin/bridge reconciler-owner serve", text)
        self.assertIn("-db /home/collin/.local/state/bridge/bridge.db", text)
        self.assertIn("Environment=BRIDGE_RECONCILER_MODE=shadow", text)
        self.assertIn("Environment=BRIDGE_OWNER_MATERIALIZE=1", text)
        self.assertIn("Environment=BRIDGE_OWNER_PIPELINE=1", text)
        self.assertIn("Restart=always", text)
        self.assertIn("MemoryAccounting=yes", text)
        self.assertNotIn("MemoryMax=", text)
        self.assertNotIn("MemoryHigh=", text)
        self.assertIn("UMask=0077", text)

    def test_inventory_and_docs_reflect_default_service(self) -> None:
        common = COMMON_PY.read_text(encoding="utf-8")
        self.assertIn('"reconciler-owner": "bridge-reconciler-owner"', common)
        self.assertIn('"reconciler-owner",\n]', common)
        memory_doc = MEMORY_DOC.read_text(encoding="utf-8")
        self.assertIn("`reconciler-owner`", memory_doc)
        self.assertIn("`BRIDGE_RECONCILER_MEM_LIMIT`", memory_doc)
        self.assertIn("bridge-reconciler-owner.service", memory_doc)
        readme = README.read_text(encoding="utf-8")
        self.assertIn("reconciler-owner（常驻默认）", readme)
        self.assertIn("10 个常驻胶水 service", readme)
        env_example = ENV_EXAMPLE.read_text(encoding="utf-8")
        self.assertIn("BRIDGE_RECONCILER_MEM_LIMIT", env_example)
        self.assertIn("BRIDGE_RECONCILER_MODE", env_example)
        self.assertIn("BRIDGE_OWNER_MATERIALIZE", env_example)
        self.assertIn("BRIDGE_OWNER_PIPELINE", env_example)
        self.assertIn("BRIDGE_OWNER_MATERIALIZE", readme)
        self.assertIn("BRIDGE_OWNER_PIPELINE", readme)
        self.assertTrue(os.access(SMOKE, os.X_OK), "cold-start smoke script must be executable")

    def test_owner_shell_env_is_registered(self) -> None:
        registry = REGISTRY.read_text(encoding="utf-8")
        registered = set(re.findall(r"^\| ([A-Z][A-Z0-9_]*) \|", registry, re.MULTILINE))
        ref = re.compile(r"\$\{?([A-Z][A-Z0-9_]*)")
        assign = re.compile(r"(?:^|[\s;])([A-Z][A-Z0-9_]*)=([^\n]*)", re.MULTILINE)
        consumed: set[str] = set()
        for path in (ENTRYPOINT, HEALTHCHECK):
            text = path.read_text(encoding="utf-8")
            # A name assigned to a value that mentions itself (DB="${DB:-...}")
            # is an env override; a pure local (BIN="${BRIDGE_BIN:-...}") is not.
            assigned = {m.group(1): m.group(2) for m in assign.finditer(text)}
            local = {
                name
                for name, rhs in assigned.items()
                if not re.search(r"\$\{?" + re.escape(name) + r"(?![A-Za-z0-9_])", rhs)
            }
            consumed.update(set(ref.findall(text)) - local)
        self.assertTrue(consumed, "expected owner entrypoint/healthcheck env references")
        self.assertEqual(
            sorted(consumed - registered),
            [],
            "owner shell env must be registered in docs/lifecycle-registry.md",
        )

    def test_scripts_are_executable_and_syntax_valid(self) -> None:
        for script in (ENTRYPOINT, HEALTHCHECK, SMOKE):
            self.assertTrue(os.access(script, os.X_OK), f"{script} must be executable")
        for script in (ENTRYPOINT, SMOKE):
            proc = subprocess.run(
                ["bash", "-n", str(script)],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
        proc = subprocess.run(
            ["sh", "-n", str(HEALTHCHECK)],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)


class EntrypointTest(unittest.TestCase):
    def _env(self, tmp: Path, **overrides: str) -> dict[str, str]:
        env = os.environ.copy()
        env.update(
            {
                "HOME": str(tmp / "home"),
                "BRIDGE_BIN": str(tmp / "bin/bridge"),
                "BRIDGE_RECONCILER_MODE": "shadow",
                "BRIDGE_DB": str(tmp / "state/bridge.db"),
                "CODEG_ACP_TRANSCRIPTS": str(tmp / "transcripts"),
                "BRIDGE_LANE_INBOX": str(tmp / "inbox"),
                "BRIDGE_DISPATCH_LEDGER": str(tmp / "dispatches.jsonl"),
                "BRIDGE_TASKS": str(tmp / "tasks.jsonl"),
                "CODEG_DB": str(tmp / "codeg.db"),
                "BRIDGE_LANE_QUEUE": str(tmp / "lane-queue.db"),
                "BRIDGE_PLAN_PATH": "",
                "BRIDGE_RECONCILER_INTERVAL": "30s",
            }
        )
        env.update(overrides)
        return env

    def test_once_invokes_real_serve_contract(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            log = tmp / "args.log"
            _write_fake_bridge(
                tmp / "bin/bridge",
                f'printf "%s\\n" "$*" > "{log}"\n',
            )
            env = self._env(tmp, BRIDGE_RECONCILER_ONCE="1")
            proc = subprocess.run(
                [str(ENTRYPOINT)],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            args = log.read_text(encoding="utf-8").strip()
            for want in (
                "reconciler-owner serve",
                "-once",
                f"-db {tmp / 'state/bridge.db'}",
                "-transcript-root",
                "-inbox-root",
                "-dispatch-ledger",
                "-tasks",
                "-codeg-db",
                "-legacy-db",
                "-interval 30s",
                "-materialize-queue-bindings=true",
                "-materialize-pipeline=true",
            ):
                self.assertIn(want, args)
            self.assertTrue((tmp / "state").is_dir())

    def test_materialize_escape_reaches_explicit_cli_flag(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            log = tmp / "args.log"
            _write_fake_bridge(
                tmp / "bin/bridge",
                f'printf "%s\n" "$*" > "{log}"\n',
            )
            env = self._env(
                tmp,
                BRIDGE_RECONCILER_ONCE="1",
                BRIDGE_OWNER_MATERIALIZE="0",
            )
            proc = subprocess.run(
                [str(ENTRYPOINT)],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            args = log.read_text(encoding="utf-8").strip()
            self.assertIn("-materialize-queue-bindings=false", args)
            self.assertIn("materialize=false", proc.stderr)

    def test_pipeline_escape_reaches_explicit_cli_flag(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            log = tmp / "args.log"
            _write_fake_bridge(
                tmp / "bin/bridge",
                f'printf "%s\\n" "$*" > "{log}"\n',
            )
            env = self._env(
                tmp,
                BRIDGE_RECONCILER_ONCE="1",
                BRIDGE_OWNER_PIPELINE="0",
            )
            proc = subprocess.run(
                [str(ENTRYPOINT)],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            args = log.read_text(encoding="utf-8").strip()
            self.assertIn("-materialize-queue-bindings=true", args)
            self.assertIn("-materialize-pipeline=false", args)
            self.assertIn("pipeline=false", proc.stderr)

    def test_rejects_invalid_materialize_escape(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            _write_fake_bridge(tmp / "bin/bridge", "exit 0\n")
            for switch in ("BRIDGE_OWNER_MATERIALIZE", "BRIDGE_OWNER_PIPELINE"):
                proc = subprocess.run(
                    [str(ENTRYPOINT)],
                    env=self._env(tmp, **{switch: "maybe"}),
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(proc.returncode, 2)
                self.assertIn(f"{switch} must be", proc.stderr)

    def test_resident_default_does_not_pass_once(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            log = tmp / "args.log"
            _write_fake_bridge(
                tmp / "bin/bridge",
                f'printf "%s\\n" "$*" > "{log}"\n'
                "trap 'exit 0' TERM INT\n"
                "while :; do sleep 0.1; done\n",
            )
            env = self._env(tmp)
            proc = subprocess.Popen(
                [str(ENTRYPOINT)],
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            try:
                deadline = time.time() + 5
                while time.time() < deadline and not log.exists():
                    time.sleep(0.05)
                self.assertTrue(log.exists(), "entrypoint never invoked bridge")
            finally:
                proc.terminate()
                try:
                    _, stderr = proc.communicate(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    _, stderr = proc.communicate()
            args = log.read_text(encoding="utf-8")
            self.assertIn("reconciler-owner serve", args)
            self.assertNotIn("-once", args)
            self.assertIn("mode=shadow", stderr)

    def test_disabled_reconciler_once_skips_binary(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            log = tmp / "args.log"
            _write_fake_bridge(
                tmp / "bin/bridge",
                f'printf "%s\\n" "$*" > "{log}"\n',
            )
            proc = subprocess.run(
                [str(ENTRYPOINT)],
                env=self._env(
                    tmp,
                    BRIDGE_RECONCILER_ENABLED="0",
                    BRIDGE_RECONCILER_ONCE="1",
                ),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("disabled via BRIDGE_RECONCILER_ENABLED", proc.stderr)
            self.assertFalse(log.exists(), "disabled owner must not invoke the bridge binary")

    def test_rejects_non_shadow_and_missing_binary(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            tmp = Path(raw)
            (tmp / "bin").mkdir()
            _write_fake_bridge(tmp / "bin/bridge", "exit 0\n")
            proc = subprocess.run(
                [str(ENTRYPOINT)],
                env=self._env(tmp, BRIDGE_RECONCILER_MODE="enforce"),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 2)
            self.assertIn("must be shadow", proc.stderr)
            proc = subprocess.run(
                [str(ENTRYPOINT)],
                env=self._env(tmp, BRIDGE_BIN=str(tmp / "missing-bridge")),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 2)
            self.assertIn("not executable", proc.stderr)
            for switch in ("BRIDGE_OWNER_MATERIALIZE", "BRIDGE_OWNER_PIPELINE"):
                proc = subprocess.run(
                    [str(ENTRYPOINT)],
                    env=self._env(tmp, **{switch: "maybe"}),
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(proc.returncode, 2)
                self.assertIn(switch, proc.stderr)


class HealthcheckTest(unittest.TestCase):
    def _run(
        self,
        tmp: Path,
        status: dict,
        *,
        real_db: bool = True,
        max_age_expect: str = "3m",
        materialize: str = "1",
        extra_env: dict[str, str] | None = None,
    ):
        (tmp / "bin").mkdir(exist_ok=True)
        db = tmp / "bridge.db"
        if real_db:
            import sqlite3

            con = sqlite3.connect(db)
            con.execute("CREATE TABLE dynconc_metrics (group_name TEXT PRIMARY KEY, tick_id TEXT)")
            con.execute("INSERT INTO dynconc_metrics VALUES ('queue', 'tick-1')")
            con.commit()
            con.close()
        status_path = tmp / "status.json"
        status_path.write_text(json.dumps(status), encoding="utf-8")
        _write_fake_bridge(
            tmp / "bin/bridge",
            f'printf "%s" "$(cat {status_path})"\n'
            f'case "$*" in *"-max-age 3m"*) ;; *) echo "bad max-age: $*" >&2; exit 9;; esac\n',
        )
        env = os.environ.copy()
        env.update(
            {
                "BRIDGE_BIN": str(tmp / "bin/bridge"),
                "BRIDGE_DB": str(db),
                "BRIDGE_RECONCILER_HEALTH_MAX_AGE": "3m",
                "BRIDGE_OWNER_MATERIALIZE": materialize,
            }
        )
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            [str(HEALTHCHECK)],
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )

    def _good(self) -> dict:
        return {
            "mode": "shadow",
            "status": "ok",
            "fresh": True,
            "latest_tick": "tick-1",
            "counts": {
                "lanes": 1,
                "lane_events": 1,
                "lane_queue": 1,
                "lane_bindings": 1,
                "dynconc_ticks": 1,
                "dynconc_state": 1,
                "changes": 1,
                "trains": 1,
                "train_changes": 1,
                "pipeline_events": 2,
            },
        }

    def test_accepts_fresh_shadow_with_five_tables(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            proc = self._run(Path(raw), self._good())
            self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_rejects_stale_non_shadow_and_zero_rows(self) -> None:
        cases = {
            "stale": lambda s: s.update(fresh=False),
            "mode": lambda s: s.update(mode="enforce"),
            "status": lambda s: s.update(status="no_data"),
            "zero_lanes": lambda s: s["counts"].update(lanes=0),
            "zero_ticks": lambda s: s["counts"].update(dynconc_ticks=0),
            "zero_queue": lambda s: s["counts"].update(lane_queue=0),
            "zero_bindings": lambda s: s["counts"].update(lane_bindings=0),
            "zero_changes": lambda s: s["counts"].update(changes=0),
            "zero_trains": lambda s: s["counts"].update(trains=0),
            "zero_train_changes": lambda s: s["counts"].update(train_changes=0),
            "zero_pipeline_events": lambda s: s["counts"].update(pipeline_events=0),
        }
        for name, mutate in cases.items():
            with self.subTest(name=name), tempfile.TemporaryDirectory() as raw:
                status = self._good()
                mutate(status)
                proc = self._run(Path(raw), status)
                self.assertNotEqual(proc.returncode, 0, f"{name} must fail closed")

    def test_pipeline_escape_switch_is_honored_and_invalid_fails_closed(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            status = self._good()
            status["counts"].update(changes=0, trains=0, train_changes=0, pipeline_events=0)
            proc = self._run(
                Path(raw),
                status,
                extra_env={"BRIDGE_OWNER_PIPELINE": "0"},
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
        with tempfile.TemporaryDirectory() as raw:
            proc = self._run(
                Path(raw),
                self._good(),
                extra_env={"BRIDGE_OWNER_PIPELINE": "maybe"},
            )
            self.assertNotEqual(proc.returncode, 0, "invalid pipeline switch must fail closed")

    def test_disabled_owner_is_healthy_idle(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            proc = self._run(
                Path(raw),
                {},
                real_db=False,
                extra_env={"BRIDGE_RECONCILER_ENABLED": "0"},
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("disabled via BRIDGE_RECONCILER_ENABLED", proc.stdout)

    def test_rejects_missing_metrics_rows(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            proc = self._run(Path(raw), self._good(), real_db=False)
            self.assertNotEqual(proc.returncode, 0)

    def test_materialize_escape_allows_healthy_idle_queue_bindings(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            status = self._good()
            status["counts"]["lane_queue"] = 0
            status["counts"]["lane_bindings"] = 0
            proc = self._run(Path(raw), status, materialize="0")
            self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_rejects_invalid_materialize_escape(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            proc = self._run(Path(raw), self._good(), materialize="maybe")
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("invalid BRIDGE_OWNER_MATERIALIZE", proc.stderr)


if __name__ == "__main__":
    unittest.main()
