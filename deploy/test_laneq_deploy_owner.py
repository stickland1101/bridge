#!/usr/bin/env python3
"""Regression checks for stable laneq deploy-owner wiring.

Run: python3 deploy/test_laneq_deploy_owner.py
Background: laneq had CLI serve/sink smoke coverage but no resident control-plane
wiring. This test pins the fail-closed deploy contract:
  - compose profile `laneq` runs a resident `laneq-owner` service, default shadow;
  - the owner entrypoint loads the 0600 env file without shell-executing it,
    refuses real dispatch unless BRIDGE_LANE_ALLOW_REAL=1, and never puts the
    dispatch token in argv;
  - health endpoints and dispatch URL stay loopback-only;
  - systemd sink/owner units mirror the same shadow/loopback defaults.

These are static/process-level checks; execute real serve/sink/pause smoke with
scripts/laneq-deploy-owner-smoke.sh.
"""

from __future__ import annotations

import json
import os
import signal
import stat
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent
ENTRYPOINT = ROOT / "deploy/docker/entrypoint-laneq-owner.sh"
HEALTHCHECK = ROOT / "deploy/docker/healthcheck-laneq.sh"
COMPOSE = ROOT / "deploy/docker/compose.control.yml"
DOCKERFILE = ROOT / "deploy/docker/Dockerfile"
SYSTEMD_SINK = ROOT / "deploy/systemd/bridge-laneq-sink.service"
SYSTEMD_OWNER = ROOT / "deploy/systemd/bridge-laneq-owner.service"
DOCKER_ENV_EXAMPLE = ROOT / "deploy/docker/laneq.env.example"
SYSTEMD_ENV_EXAMPLE = ROOT / "deploy/systemd/laneq.env.example"
COMPOSE_README = ROOT / "deploy/docker/README.control-compose.md"
SYNTHETIC_TOKEN = "synthetic-laneq-owner-token-NOT-REAL"


def _load_compose() -> dict:
    with COMPOSE.open(encoding="utf-8") as f:
        return yaml.safe_load(f)


class ComposeWiringTest(unittest.TestCase):
    def test_laneq_owner_is_profile_gated_resident_shadow_service(self) -> None:
        compose = _load_compose()
        svc = compose["services"].get("laneq-owner")
        self.assertIsNotNone(svc, "compose.control.yml must define laneq-owner")
        self.assertEqual(svc.get("profiles"), ["laneq"])
        self.assertEqual(svc.get("restart"), "unless-stopped")
        self.assertEqual(svc.get("network_mode"), "host")
        self.assertEqual(svc.get("user"), "1000:1000")
        self.assertTrue(svc.get("read_only"))
        self.assertIn("ALL", svc.get("cap_drop", []))
        self.assertEqual(svc.get("mem_limit"), "${BRIDGE_LANE_OWNER_MEM_LIMIT:-0}")
        self.assertEqual(svc.get("entrypoint"), ["/usr/local/bin/entrypoint-laneq-owner.sh"])

        env = svc.get("environment") or {}
        self.assertEqual(env.get("BRIDGE_LANE_SINK_MODE"), "${BRIDGE_LANE_SINK_MODE:-shadow}")
        self.assertEqual(env.get("BRIDGE_LANE_SINK_LISTEN"), "${BRIDGE_LANE_SINK_LISTEN:-127.0.0.1:8791}")
        self.assertEqual(env.get("BRIDGE_LANE_HEALTH_LISTEN"), "${BRIDGE_LANE_HEALTH_LISTEN:-127.0.0.1:8790}")
        self.assertNotIn("BRIDGE_LANE_DISPATCH_TOKEN", env, "token must come from 0600 mounted env file")

        volumes = svc.get("volumes") or []
        joined = "\n".join(str(v) for v in volumes)
        self.assertIn("/home/collin/.config/bridge:/home/bridge/.config/bridge:ro", joined)
        self.assertIn("/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw", joined)
        self.assertIn("/tmp:/tmp", joined)
        self.assertNotIn("env_file", svc, "laneq env file is loaded by the fail-closed entrypoint")

        hc = svc.get("healthcheck") or {}
        self.assertEqual(hc.get("test"), ["CMD", "/usr/local/bin/healthcheck-laneq"])
        self.assertGreaterEqual(int(str(hc.get("start_period", "0s"))[:-1]), 5)

    def test_dockerfile_installs_laneq_scripts(self) -> None:
        text = DOCKERFILE.read_text(encoding="utf-8")
        self.assertIn("COPY deploy/docker/entrypoint-laneq-owner.sh /usr/local/bin/entrypoint-laneq-owner.sh", text)
        self.assertIn("COPY deploy/docker/healthcheck-laneq.sh /usr/local/bin/healthcheck-laneq", text)
        self.assertIn("/usr/local/bin/entrypoint-laneq-owner.sh", text)
        self.assertIn("/usr/local/bin/healthcheck-laneq", text)

    def test_systemd_units_are_shadow_and_loopback(self) -> None:
        sink = SYSTEMD_SINK.read_text(encoding="utf-8")
        owner = SYSTEMD_OWNER.read_text(encoding="utf-8")
        self.assertIn("ExecStart=/usr/local/bin/bridge laneq sink", sink)
        self.assertIn("-sink-mode shadow", sink)
        self.assertIn("-sink-listen 127.0.0.1:8791", sink)
        self.assertIn("Restart=always", sink)
        self.assertIn("EnvironmentFile=/etc/bridge/laneq.env", sink)

        self.assertIn("ExecStart=/usr/local/bin/bridge laneq serve", owner)
        self.assertIn("-dispatch-url http://127.0.0.1:8791/dispatch", owner)
        self.assertIn("-health-listen 127.0.0.1:8790", owner)
        self.assertIn("Restart=always", owner)
        self.assertIn("EnvironmentFile=/etc/bridge/laneq.env", owner)

    def test_env_examples_document_shadow_isolation(self) -> None:
        # G1 guard: shadow serve/sink refuse implicit production state, so the
        # shipped canary docs must tell the operator to set all three paths.
        required = ("BRIDGE_LANE_QUEUE", "BRIDGE_DISPATCH_LEDGER", "BRIDGE_LANE_SINK_LEDGER")
        for path in (DOCKER_ENV_EXAMPLE, SYSTEMD_ENV_EXAMPLE, COMPOSE_README):
            text = path.read_text(encoding="utf-8")
            for key in required:
                self.assertIn(key, text, f"{path} must document {key} for shadow isolation")


class EntrypointTest(unittest.TestCase):
    def _setup(self, tmp: Path, env_content: str, env_mode: int = 0o600):
        bin_dir = tmp / "bin"
        bin_dir.mkdir()
        log = tmp / "fake.log"
        fake_bridge = bin_dir / "bridge"
        fake_bridge.write_text(
            "#!/bin/bash\n"
            'printf "ARGS:%s\\n" "$*" >> "$FAKE_LOG"\n'
            'if [ -n "${BRIDGE_LANE_DISPATCH_TOKEN:-}" ]; then\n'
            '  printf "TOKEN_ENV_PRESENT\\n" >> "$FAKE_LOG"\n'
            "else\n"
            '  printf "TOKEN_ENV_MISSING\\n" >> "$FAKE_LOG"\n'
            "fi\n"
            "trap 'exit 0' TERM INT\n"
            "while :; do sleep 0.2; done\n",
            encoding="utf-8",
        )
        fake_bridge.chmod(0o755)
        # The fake curl makes the entrypoint's sink health gate succeed instantly;
        # the smoke script later exercises real /healthz on both listeners.
        fake_curl = bin_dir / "curl"
        fake_curl.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        fake_curl.chmod(0o755)
        env_file = tmp / "laneq.env"
        env_file.write_text(env_content, encoding="utf-8")
        env_file.chmod(env_mode)
        state = tmp / "state"
        config = tmp / "backends.json"
        config.write_text("{}\n", encoding="utf-8")
        env = os.environ.copy()
        env.update(
            {
                "PATH": f"{bin_dir}:{env.get('PATH', '/usr/bin:/bin')}",
                "FAKE_LOG": str(log),
                "HOME": str(tmp / "home"),
                "BRIDGE_BIN": str(fake_bridge),
                "LANEQ_ENV_FILE": str(env_file),
                "BRIDGE_CONFIG": str(config),
                "BRIDGE_STATE_DIR": str(state),
                "BRIDGE_LANE_INTERVAL": "1s",
                "BRIDGE_LANE_QUEUE": str(tmp / "isolated" / "queue.db"),
                "BRIDGE_DISPATCH_LEDGER": str(tmp / "isolated" / "dispatch.jsonl"),
                "BRIDGE_LANE_SINK_LEDGER": str(tmp / "isolated" / "sink-ledger.jsonl"),
            }
        )
        (tmp / "home").mkdir()
        return env, log

    def _run_reject(self, env: dict, want: str):
        env = dict(env)
        env.setdefault("BRIDGE_LANE_SINK_MODE", "shadow")
        env.setdefault("BRIDGE_LANE_HEALTH_LISTEN", "127.0.0.1:8790")
        env.setdefault("BRIDGE_LANE_SINK_LISTEN", "127.0.0.1:8791")
        env.setdefault("BRIDGE_LANE_DISPATCH_URL", "http://127.0.0.1:8791/dispatch")
        proc = subprocess.run(
            [str(ENTRYPOINT)], env=env, text=True, capture_output=True, timeout=5
        )
        self.assertEqual(proc.returncode, 2, f"stdout={proc.stdout!r} stderr={proc.stderr!r}")
        self.assertIn(want, proc.stderr)
        return proc

    def test_defaults_shadow_and_token_not_in_argv(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            pwn = tmp / "pwned"
            token_line = f"synthetic-$(touch {pwn})"
            env, log = self._setup(
                tmp,
                "# synthetic env file\n"
                f"export BRIDGE_LANE_DISPATCH_TOKEN={token_line}\n"
                "BRIDGE_LANE_SINK_MODE=shadow\n",
            )
            proc = subprocess.Popen(
                [str(ENTRYPOINT)],
                env=env,
                text=True,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
            )
            try:
                deadline = time.time() + 5
                lines: list[str] = []
                while time.time() < deadline:
                    if log.exists():
                        lines = log.read_text(encoding="utf-8").splitlines()
                        if sum(1 for x in lines if x.startswith("ARGS:")) >= 2:
                            break
                    time.sleep(0.05)
                self.assertGreaterEqual(
                    sum(1 for x in lines if x.startswith("ARGS:")), 2, f"fake bridge log={lines}"
                )
                joined = "\n".join(lines)
                self.assertIn("ARGS:laneq sink", joined)
                self.assertIn("-sink-mode shadow", joined)
                self.assertIn("-sink-listen 127.0.0.1:8791", joined)
                self.assertIn("ARGS:laneq serve", joined)
                self.assertIn("-dispatch-url http://127.0.0.1:8791/dispatch", joined)
                self.assertIn("-health-listen 127.0.0.1:8790", joined)
                self.assertIn("-dispatch-token-env BRIDGE_LANE_DISPATCH_TOKEN", joined)
                self.assertEqual(lines.count("TOKEN_ENV_PRESENT"), 2)
                self.assertNotIn("TOKEN_ENV_MISSING", lines)
                self.assertNotIn("synthetic-", joined, "token value must never enter argv")
                self.assertFalse(pwn.exists(), "env file must be parsed, never shell-executed")
            finally:
                proc.send_signal(signal.SIGTERM)
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            stderr = proc.stderr.read() if proc.stderr else ""
            stdout = proc.stdout.read() if proc.stdout else ""
            if proc.stdout:
                proc.stdout.close()
            if proc.stderr:
                proc.stderr.close()
            self.assertEqual(proc.returncode, 0, f"stdout={stdout!r} stderr={stderr!r}")

    def test_rejects_real_mode_without_explicit_allow(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, log = self._setup(
                tmp, f"BRIDGE_LANE_DISPATCH_TOKEN={SYNTHETIC_TOKEN}\n"
            )
            env["BRIDGE_LANE_SINK_MODE"] = "real"
            self._run_reject(env, "BRIDGE_LANE_ALLOW_REAL=1")
            self.assertFalse(log.exists(), "guard must fail before spawning either process")

    def test_rejects_shadow_without_explicit_isolated_state(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, _ = self._setup(
                tmp, f"BRIDGE_LANE_DISPATCH_TOKEN={SYNTHETIC_TOKEN}\n"
            )
            del env["BRIDGE_LANE_QUEUE"]
            self._run_reject(env, "shadow mode requires explicit isolated BRIDGE_LANE_QUEUE")

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, _ = self._setup(
                tmp, f"BRIDGE_LANE_DISPATCH_TOKEN={SYNTHETIC_TOKEN}\n"
            )
            env["BRIDGE_DISPATCH_LEDGER"] = "/home/collin/.local/state/bridge/dispatches.jsonl"
            self._run_reject(env, "shadow mode refuses production/shared path in BRIDGE_DISPATCH_LEDGER")

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, _ = self._setup(
                tmp, f"BRIDGE_LANE_DISPATCH_TOKEN={SYNTHETIC_TOKEN}\n"
            )
            env["BRIDGE_DB_ENABLE"] = "lane_queue"
            env["BRIDGE_DB_DUAL_WRITE"] = "1"
            env.pop("BRIDGE_DB", None)
            self._run_reject(env, "shadow mode requires isolated BRIDGE_DB")

    def test_rejects_unsafe_env_file_missing_token_and_nonloopback_url(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, _ = self._setup(
                tmp, f"BRIDGE_LANE_DISPATCH_TOKEN={SYNTHETIC_TOKEN}\n", env_mode=0o644
            )
            self._run_reject(env, "0600")

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, _ = self._setup(tmp, "BRIDGE_LANE_SINK_MODE=shadow\n")
            self._run_reject(env, "BRIDGE_LANE_DISPATCH_TOKEN")

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, _ = self._setup(
                tmp, f"BRIDGE_LANE_DISPATCH_TOKEN={SYNTHETIC_TOKEN}\n"
            )
            env["BRIDGE_LANE_DISPATCH_URL"] = "http://192.0.2.10:8791/dispatch"
            self._run_reject(env, "loopback")

        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            env, _ = self._setup(
                tmp, f"BRIDGE_LANE_DISPATCH_TOKEN={SYNTHETIC_TOKEN}\n"
            )
            env["BRIDGE_LANE_HEALTH_LISTEN"] = "0.0.0.0:8790"
            self._run_reject(env, "loopback")


class HealthcheckGuardTest(unittest.TestCase):
    def _run(self, serve: dict, sink: dict):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            bindir = tmp / "bin"
            bindir.mkdir()
            serve_path = tmp / "serve.json"
            sink_path = tmp / "sink.json"
            serve_path.write_text(json.dumps(serve) + "\n", encoding="utf-8")
            sink_path.write_text(json.dumps(sink) + "\n", encoding="utf-8")
            fake_curl = bindir / "curl"
            fake_curl.write_text(
                "#!/bin/sh\n"
                'case "$*" in\n'
                "  *18790/healthz) cat \"$FAKE_SERVE\" ;;\n"
                "  *18791/healthz) cat \"$FAKE_SINK\" ;;\n"
                "  *) exit 7 ;;\n"
                "esac\n",
                encoding="utf-8",
            )
            fake_curl.chmod(0o755)
            env = os.environ.copy()
            env.update(
                {
                    "PATH": f"{bindir}:{env.get('PATH', '/usr/bin:/bin')}",
                    "BRIDGE_LANE_HEALTH_LISTEN": "127.0.0.1:18790",
                    "BRIDGE_LANE_SINK_LISTEN": "127.0.0.1:18791",
                    "FAKE_SERVE": str(serve_path),
                    "FAKE_SINK": str(sink_path),
                }
            )
            return subprocess.run(
                ["/bin/sh", str(HEALTHCHECK)],
                env=env,
                text=True,
                capture_output=True,
                timeout=5,
            )

    def _serve(self, **overrides) -> dict:
        data = {
            "ok": True,
            "role": "laneq-serve",
            "paused": False,
            "loop_started": True,
            "degraded": False,
            "consecutive_errors": 0,
        }
        data.update(overrides)
        return data

    def _sink(self, **overrides) -> dict:
        data = {"detail": "ok mode=shadow", "mode": "shadow", "paused": False}
        data.update(overrides)
        return data

    def test_accepts_unpaused_shadow_contract(self) -> None:
        proc = self._run(self._serve(), self._sink())
        self.assertEqual(proc.returncode, 0, f"stderr={proc.stderr!r}")

    def test_rejects_real_mode_sink(self) -> None:
        proc = self._run(self._serve(), self._sink(detail="ok mode=real", mode="real"))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("sink mode='real'", proc.stderr)

    def test_rejects_paused_or_degraded_services(self) -> None:
        proc = self._run(self._serve(), self._sink(paused=True))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("sink paused!=false", proc.stderr)

        proc = self._run(self._serve(paused=True), self._sink())
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("serve paused!=false", proc.stderr)

        proc = self._run(self._serve(degraded=True, consecutive_errors=1), self._sink())
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("serve degraded/errors", proc.stderr)


if __name__ == "__main__":
    unittest.main()
