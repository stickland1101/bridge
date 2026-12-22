#!/usr/bin/env python3
"""Fail-first tests for the cred MAX resign-window probe.

Every bad fixture must return rc=1 with the expected failure class; the good
fixture must return rc=0. All inputs are synthetic; no real credential is read
or printed.
"""
from __future__ import annotations

import http.server
import importlib.util
import io
import json
import os
import socket
import tempfile
import threading
import unittest
from pathlib import Path

PROBE_PATH = Path(__file__).with_name("cred-resign-window-probe-20261223.py")
spec = importlib.util.spec_from_file_location("cred_resign_window_probe", PROBE_PATH)
probe = importlib.util.module_from_spec(spec)
assert spec.loader is not None
spec.loader.exec_module(probe)

NOW = "2026-12-22T23:30:00Z"
EXPIRES = "2026-12-23T00:11:34Z"
MAX_EXPIRES = "2026-12-23T04:12:01Z"
TASK_MAX = "2026-12-23T02:05:52Z"


def token(seed: str = "0") -> str:
    body = "fixture" + seed * 36
    value = "cbt_" + body
    assert len(value) == 47
    return value


class ProbeTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory(prefix="cred-resign-probe-test-")
        self.tmp = Path(self._tmp.name)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def base_values(self) -> dict[str, str]:
        return {
            "BRIDGE_CRED_URL": "https://cred.example.invalid/v1/cred",
            "BRIDGE_CRED_TOKEN": token("0"),
            "BRIDGE_CRED_EXPIRES": EXPIRES,
            "BRIDGE_CRED_MAX_EXPIRES": MAX_EXPIRES,
            "BRIDGE_CRED_ID": "fixture-id",
            "BRIDGE_CRED_LANE": "fixture-lane",
            "BRIDGE_CRED_LEASE": "fixture-lease",
        }

    def write_env(self, values: dict[str, str], mode: int = 0o600, name: str = "lane.env") -> Path:
        path = self.tmp / name
        lines = [f"{k}={v}" for k, v in values.items()]
        path.write_text("\n".join(lines) + "\n", encoding="utf-8")
        os.chmod(path, mode)
        return path

    def run_probe(self, args: list[str], env: dict[str, str] | None = None) -> tuple[int, str, str, dict]:
        out = io.StringIO()
        err = io.StringIO()
        rc = probe.run(args, environ=env or {}, stdout=out, stderr=err)
        raw = out.getvalue()
        payload = {}
        if "--json" in args:
            payload = json.loads(raw)
        return rc, raw, err.getvalue(), payload

    def classes(self, payload: dict) -> list[str]:
        return [c["class"] for c in payload["checks"] if c["status"] == "FAIL"]

    def test_good_file_passes_without_fail(self) -> None:
        env_file = self.write_env(self.base_values())
        rc, raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 0, raw)
        self.assertEqual(payload["summary"]["result"], "WARN")  # local renew warnings only
        self.assertEqual(payload["summary"]["fail"], 0)
        self.assertNotIn(token("0"), raw)

    def test_process_only_good_passes(self) -> None:
        rc, raw, _err, payload = self.run_probe(
            ["--process-only", "--now", NOW, "--json"], env=self.base_values()
        )
        self.assertEqual(rc, 0, raw)
        self.assertEqual(payload["summary"]["fail"], 0)
        self.assertNotIn(token("0"), raw)

    def test_expired_fails(self) -> None:
        values = self.base_values()
        values["BRIDGE_CRED_EXPIRES"] = "2026-12-22T22:00:00Z"
        values["BRIDGE_CRED_MAX_EXPIRES"] = "2026-12-23T04:12:01Z"
        env_file = self.write_env(values)
        rc, raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("expired", self.classes(payload))
        self.assertEqual(payload["summary"]["disposition"], "HOLD")

    def test_expires_within_lead_fails(self) -> None:
        values = self.base_values()
        values["BRIDGE_CRED_EXPIRES"] = "2026-12-22T23:32:00Z"
        env_file = self.write_env(values)
        rc, _raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("expires_within_lead", self.classes(payload))

    def test_max_within_lead_fails(self) -> None:
        values = self.base_values()
        values["BRIDGE_CRED_EXPIRES"] = "2026-12-23T00:11:34Z"
        values["BRIDGE_CRED_MAX_EXPIRES"] = "2026-12-22T23:40:00Z"
        env_file = self.write_env(values)
        rc, _raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("max_within_lead", self.classes(payload))

    def test_expires_after_max_fails(self) -> None:
        values = self.base_values()
        values["BRIDGE_CRED_EXPIRES"] = "2026-12-23T05:00:00Z"
        values["BRIDGE_CRED_MAX_EXPIRES"] = "2026-12-23T04:00:00Z"
        env_file = self.write_env(values)
        rc, _raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("expiry_order", self.classes(payload))

    def test_missing_key_fails(self) -> None:
        values = self.base_values()
        del values["BRIDGE_CRED_LANE"]
        env_file = self.write_env(values)
        rc, _raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("env_keys", self.classes(payload))
        # The failed fixture falls back to no complete primary; it must not crash.
        self.assertIn("no_complete_source", self.classes(payload))

    def test_duplicate_key_fails(self) -> None:
        values = self.base_values()
        env_file = self.write_env(values)
        with env_file.open("a", encoding="utf-8") as fh:
            fh.write(f"BRIDGE_CRED_LEASE={values['BRIDGE_CRED_LEASE']}\n")
        rc, _raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("duplicate_key", self.classes(payload))

    def test_bad_token_shape_fails_and_redacts(self) -> None:
        values = self.base_values()
        bad = "not-a-token-secret-value"
        values["BRIDGE_CRED_TOKEN"] = bad
        env_file = self.write_env(values)
        rc, raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("token_shape", self.classes(payload))
        self.assertNotIn(bad, raw)

    def test_file_mode_too_open_fails(self) -> None:
        env_file = self.write_env(self.base_values(), mode=0o644)
        rc, _raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("env_mode", self.classes(payload))

    def test_missing_explicit_env_file_fails(self) -> None:
        rc, _raw, _err, payload = self.run_probe(
            ["--env-file", str(self.tmp / "missing.env"), "--now", NOW, "--ignore-process-env", "--json"]
        )
        self.assertEqual(rc, 1)
        self.assertIn("env_file_missing", self.classes(payload))

    def test_identity_mismatch_fails_without_values(self) -> None:
        env_file = self.write_env(self.base_values())
        process_env = self.base_values()
        process_env["BRIDGE_CRED_TOKEN"] = token("1")
        process_env["BRIDGE_CRED_ID"] = "other-id"
        rc, raw, _err, payload = self.run_probe(
            ["--env-file", str(env_file), "--now", NOW, "--json"], env=process_env
        )
        self.assertEqual(rc, 1)
        self.assertIn("identity_mismatch", self.classes(payload))
        self.assertIn("TOKEN", raw)
        self.assertIn("ID", raw)
        self.assertNotIn(token("0"), raw)
        self.assertNotIn(token("1"), raw)

    def test_expected_max_conflict_fails(self) -> None:
        env_file = self.write_env(self.base_values())
        rc, _raw, _err, payload = self.run_probe(
            [
                "--env-file",
                str(env_file),
                "--now",
                NOW,
                "--ignore-process-env",
                "--expected-max",
                TASK_MAX,
                "--json",
            ]
        )
        self.assertEqual(rc, 1)
        self.assertIn("time_source_conflict", self.classes(payload))
        detail = next(c["detail"] for c in payload["checks"] if c["class"] == "time_source_conflict")
        self.assertIn("expected_max=2026-12-23T02:05:52Z", detail)
        self.assertIn("live_max=2026-12-23T04:12:01Z", detail)

    def test_require_local_renew_gate_off_fails(self) -> None:
        env_file = self.write_env(self.base_values())
        rc, _raw, _err, payload = self.run_probe(
            [
                "--env-file",
                str(env_file),
                "--now",
                NOW,
                "--ignore-process-env",
                "--require-local-renew",
                "--json",
            ]
        )
        self.assertEqual(rc, 1)
        self.assertIn("bootstrap_gate_off", self.classes(payload))
        self.assertIn("admin_socket_missing", self.classes(payload))
        self.assertIn("spec_missing", self.classes(payload))

    def _make_unix_socket(self, mode: int) -> Path:
        path = self.tmp / "admin.sock"
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.bind(str(path))
        os.chmod(path, mode)
        sock.close()
        return path

    def test_require_local_renew_valid_prereqs_passes(self) -> None:
        env_file = self.write_env(self.base_values())
        sock = self._make_unix_socket(0o600)
        spec_file = self.tmp / "lease-spec.json"
        spec_file.write_text('{"fixture":true}\n', encoding="utf-8")
        os.chmod(spec_file, 0o600)
        token_file = self.tmp / "lease.token"
        token_file.write_text("fixture-only\n", encoding="utf-8")
        os.chmod(token_file, 0o600)
        env = {
            "BRIDGE_CRED_LEASE_BOOTSTRAP": "on",
            "BRIDGE_CRED_ADMIN_SOCKET": str(sock),
            "BRIDGE_CRED_LEASE_SPEC": str(spec_file),
            "BRIDGE_CRED_LEASE_TOKEN_FILE": str(token_file),
        }
        rc, raw, _err, payload = self.run_probe(
            [
                "--env-file",
                str(env_file),
                "--now",
                NOW,
                "--ignore-process-env",
                "--require-local-renew",
                "--json",
            ],
            env=env,
        )
        self.assertEqual(rc, 0, raw)
        self.assertEqual(payload["summary"]["result"], "PASS")
        self.assertEqual(payload["summary"]["fail"], 0)
        self.assertNotIn(token("0"), raw)

    def test_insecure_socket_and_token_file_fail(self) -> None:
        env_file = self.write_env(self.base_values())
        sock = self._make_unix_socket(0o666)
        spec_file = self.tmp / "lease-spec.json"
        spec_file.write_text("{}\n", encoding="utf-8")
        token_file = self.tmp / "lease.token"
        token_file.write_text("fixture-only\n", encoding="utf-8")
        os.chmod(token_file, 0o644)
        env = {
            "BRIDGE_CRED_LEASE_BOOTSTRAP": "on",
            "BRIDGE_CRED_ADMIN_SOCKET": str(sock),
            "BRIDGE_CRED_LEASE_SPEC": str(spec_file),
            "BRIDGE_CRED_LEASE_TOKEN_FILE": str(token_file),
        }
        rc, _raw, _err, payload = self.run_probe(
            [
                "--env-file",
                str(env_file),
                "--now",
                NOW,
                "--ignore-process-env",
                "--require-local-renew",
                "--json",
            ],
            env=env,
        )
        self.assertEqual(rc, 1)
        self.assertIn("admin_socket_insecure", self.classes(payload))
        self.assertIn("token_file_insecure", self.classes(payload))

    def test_broker_health_pass_and_fail(self) -> None:
        status_holder = {"code": 200, "body": b'{"ok":true}'}

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self) -> None:  # noqa: N802
                if self.path != "/v1/cred/healthz":
                    self.send_response(404)
                    self.end_headers()
                    return
                self.send_response(status_holder["code"])
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(status_holder["body"])

            def log_message(self, *_args) -> None:
                return

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            values = self.base_values()
            values["BRIDGE_CRED_URL"] = f"http://127.0.0.1:{server.server_port}/v1/cred"
            env_file = self.write_env(values)
            args = [
                "--env-file",
                str(env_file),
                "--now",
                NOW,
                "--ignore-process-env",
                "--check-broker",
                "--json",
            ]
            rc, _raw, _err, payload = self.run_probe(args)
            self.assertEqual(rc, 0)
            self.assertIn("PASS", [c["status"] for c in payload["checks"] if c["name"] == "broker.health"])

            status_holder["code"] = 503
            status_holder["body"] = b'{"ok":false}'
            rc, _raw, _err, payload = self.run_probe(args)
            self.assertEqual(rc, 1)
            self.assertIn("broker_unhealthy", self.classes(payload))
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=2)


if __name__ == "__main__":
    unittest.main(verbosity=2)
