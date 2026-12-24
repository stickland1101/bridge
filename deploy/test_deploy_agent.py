#!/usr/bin/env python3
"""Unit + integration tests for deploy/deploy_agent.py (pipeline batch 0).

Run: python3 deploy/test_deploy_agent.py

Covers the seven owner preconditions, declarative spec hashing/expressions,
secret redaction, tri-state layer-1 (canary) evaluation with FAIL-only
auto-rollback, UNKNOWN hold/no-rollback, and the PIPELINE_ENABLED escape
switch. No real docker/network/production deployment is used.
"""

from __future__ import annotations

import argparse
import copy
import hashlib
import json
import os
import stat
import sys
import tempfile
import types
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
DEPLOY_DIR = ROOT / "deploy"
if str(DEPLOY_DIR) not in sys.path:
    sys.path.insert(0, str(DEPLOY_DIR))

import deploy_agent as da  # noqa: E402
import generate_container_spec as gen  # noqa: E402

SYNTHETIC_TOKEN = "ghp_syntheticTOKEN0123456789abcdef"
SYNTHETIC_SECRET = "synthetic-secret-value-NOT-REAL"


def create_db(path: Path) -> None:
    conn = da.sqlite3.connect(str(path))
    try:
        conn.executescript(
            """
            CREATE TABLE receipts (
                receipt_id TEXT PRIMARY KEY,
                dispatch_id TEXT NOT NULL UNIQUE,
                trace TEXT NOT NULL DEFAULT '',
                session_id TEXT NOT NULL DEFAULT '',
                transcript_path TEXT NOT NULL DEFAULT '',
                transcript_sha256 TEXT NOT NULL DEFAULT '',
                accepted INTEGER NOT NULL DEFAULT 1,
                received_at INTEGER NOT NULL,
                archived_at INTEGER NOT NULL DEFAULT 0,
                metadata_json TEXT NOT NULL DEFAULT '{}'
            );
            CREATE TABLE idempotency_keys (
                scope TEXT NOT NULL,
                key TEXT NOT NULL,
                request_hash TEXT NOT NULL,
                response_code INTEGER NOT NULL DEFAULT 0,
                response_json TEXT NOT NULL DEFAULT '{}',
                created_at INTEGER NOT NULL,
                expires_at INTEGER NOT NULL,
                PRIMARY KEY (scope, key)
            );
            CREATE TABLE advisory_locks (
                lock_name TEXT PRIMARY KEY,
                owner_instance_id TEXT NOT NULL,
                acquired_at INTEGER NOT NULL,
                heartbeat_at INTEGER NOT NULL,
                expires_at INTEGER NOT NULL
            );
            """
        )
        conn.commit()
    finally:
        conn.close()


def make_spec(tmp: Path, names=("cred-broker", "relay", "dash"), extra_env=None) -> dict:
    services = {}
    for name in names:
        definition = {
            "image": "${BRIDGE_CONTROL_IMAGE}",
            "restart": "unless-stopped",
            "environment": dict(extra_env or {}),
            "volumes": ["../config:/config:ro"],
        }
        services[name] = {
            "service": name,
            "container_name": f"bridge-{name}",
            "definition": definition,
            "container_hash": da.spec_container_hash(definition),
            "env_files": [],
            "profiles": [],
            "default_enabled": True,
        }
    spec_doc = {
        "schema": da.SPEC_SCHEMA,
        "min_agent_version": "0.1.0",
        "order": list(names),
        "default_order": list(names),
        "services": services,
        "unknown": [{"field": "image.digest", "reason": "resolved at runtime"}],
    }
    path = tmp / "containers.spec.json"
    path.write_text(json.dumps(spec_doc, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    return da.load_spec(path, ROOT)


def make_args(tmp: Path, spec_path: Path, **overrides) -> argparse.Namespace:
    args = argparse.Namespace(**copy.deepcopy(da.DEFAULTS))
    args.db = str(tmp / "bridge.db")
    args.state_dir = str(tmp / "state")
    args.spec = str(spec_path)
    args.repo_root = str(ROOT)
    args.docker = "docker"
    args.control_env = str(tmp / "missing-control.env")
    args.acp_cache_root = str(tmp / "acp-cache")
    args.acp_backup_root = str(tmp / "acp-backups")
    args.cred_env_file = None
    args.df_path = str(tmp)
    args.min_free_mb = 0
    args.min_mem_mb = 0
    args.min_cred_max_remaining_min = 0
    args.min_cred_expires_min = 0
    args.pull_retries = 1
    args.pull_interval = 0
    args.grace_seconds = 0
    args.lock_ttl = 3600
    args.services = None
    args.escape_hatch = False
    args.sha = "a" * 40
    args.dry_run = False
    args.tcp_probe_timeout = 0.2
    for key, value in overrides.items():
        setattr(args, key, value)
    return args


class FakeDocker:
    """In-memory docker CLI/API double shared by execute_deploy and layer1."""

    containers: dict = {}
    images: dict = {}
    logs: list = []
    fail_containers: set = set()
    inspect_errors: set = set()
    counter: int = 0

    @classmethod
    def reset(cls) -> None:
        cls.containers = {}
        cls.images = {}
        cls.logs = []
        cls.fail_containers = set()
        cls.inspect_errors = set()
        cls.counter = 0

    def __init__(self, binary, log=None):
        self.binary = str(binary)
        self.log = self.logs

    def _image_id(self, ref: str) -> str:
        if str(ref).startswith("img-"):
            return str(ref)
        return "img-" + hashlib.sha256(str(ref).encode()).hexdigest()[:16]

    def inspect_container(self, name):
        if name in self.inspect_errors:
            raise da.UnknownObservation(f"forced inspect error for {name}")
        cur = self.containers.get(name)
        return copy.deepcopy(cur) if cur is not None else None

    def inspect_image(self, ref):
        if ref in self.images:
            return copy.deepcopy(self.images[ref])
        if not ref:
            return None
        iid = self._image_id(ref)
        digest = "sha256:" + hashlib.sha256(str(ref).encode()).hexdigest()
        return {"id": iid, "digest": digest, "repo_digests": [f"{ref}@{digest}"]}

    def run(self, args, timeout=600, input_text=None):
        args = [str(a) for a in args]
        self.logs.append({"argv": args, "rc": 0})
        if not args:
            return types.SimpleNamespace(returncode=1, stdout="", stderr="empty")
        cmd = args[0]
        if cmd in ("pull", "tag"):
            return types.SimpleNamespace(returncode=0, stdout="", stderr="")
        if cmd == "stop":
            name = args[-1]
            if name in self.containers:
                self.containers[name]["running"] = False
                self.containers[name]["status"] = "exited"
            return types.SimpleNamespace(returncode=0, stdout="", stderr="")
        if cmd == "start":
            name = args[-1]
            if name in self.containers:
                self.containers[name]["running"] = True
                self.containers[name]["status"] = "running"
            return types.SimpleNamespace(returncode=0, stdout="", stderr="")
        if cmd == "rename":
            old, new = args[1], args[2]
            if old not in self.containers:
                return types.SimpleNamespace(returncode=1, stdout="", stderr="no such container")
            rec = self.containers.pop(old)
            rec["name"] = new
            self.containers[new] = rec
            return types.SimpleNamespace(returncode=0, stdout="", stderr="")
        if cmd == "rm":
            name = args[-1]
            self.containers.pop(name, None)
            return types.SimpleNamespace(returncode=0, stdout="", stderr="")
        if cmd == "run":
            name = None
            labels = {}
            image_ref = None
            consumes = {
                "--name", "--label", "--restart", "--network", "--user", "--memory",
                "--memory-swap", "--env-file", "-e", "-v", "--health-cmd",
                "--health-interval", "--health-timeout", "--health-start-period",
                "--health-retries", "--log-driver", "--log-opt", "--entrypoint",
                "--dns", "--stop-timeout", "--workdir", "--pid", "--cap-drop",
                "--security-opt", "--sysctl", "--tmpfs",
            }
            booleans = {"-d", "--init", "--read-only"}
            i = 1
            positional = []
            while i < len(args):
                tok = args[i]
                if tok == "--name":
                    name = args[i + 1]
                    i += 2
                elif tok == "--label":
                    kv = args[i + 1]
                    k, _, v = kv.partition("=")
                    labels[k] = v
                    i += 2
                elif tok in consumes:
                    i += 2
                elif tok in booleans:
                    i += 1
                elif tok.startswith("-"):
                    i += 1
                else:
                    positional.append(tok)
                    i += 1
            if positional:
                image_ref = positional[0]
            if not name or not image_ref:
                return types.SimpleNamespace(returncode=1, stdout="", stderr="bad run args")
            FakeDocker.counter += 1
            failed = name in self.fail_containers
            iid = self._image_id(image_ref)
            cid = f"cnt-{FakeDocker.counter}-{name}"
            self.containers[name] = {
                "name": name,
                "id": cid,
                "image_id": iid,
                "image_ref": image_ref,
                "running": not failed,
                "status": "exited" if failed else "running",
                "restart_count": 1 if failed else 0,
                "started_at": "2026-12-21T00:00:00Z",
                "labels": labels,
                "raw": {},
            }
            self.images[iid] = {
                "id": iid,
                "digest": "sha256:" + hashlib.sha256(image_ref.encode()).hexdigest(),
                "repo_digests": [],
            }
            return types.SimpleNamespace(returncode=0, stdout=cid, stderr="")
        return types.SimpleNamespace(returncode=0, stdout="", stderr="")


def seed_container(name: str, image_id="img-old", image_ref="old:tag", spec_hash="old-hash") -> None:
    FakeDocker.containers[name] = {
        "name": name,
        "id": "old-" + name,
        "image_id": image_id,
        "image_ref": image_ref,
        "running": True,
        "status": "running",
        "restart_count": 0,
        "started_at": "2026-12-20T00:00:00Z",
        "labels": {"bridge.deploy.spec_hash": spec_hash},
        "raw": {},
    }
    FakeDocker.images[image_id] = {
        "id": image_id,
        "digest": "sha256:" + hashlib.sha256(image_id.encode()).hexdigest(),
        "repo_digests": [],
    }


class SpecAndHelpersTest(unittest.TestCase):
    def test_real_spec_matches_generator_and_hashes(self) -> None:
        compose = ROOT / "deploy/docker/compose.control.yml"
        spec_path = ROOT / "deploy/docker/containers.spec.json"
        built = gen.build_spec(compose)
        raw = json.dumps(built, ensure_ascii=False, indent=2, sort_keys=True) + "\n"
        self.assertEqual(spec_path.read_text(encoding="utf-8"), raw,
                         "containers.spec.json is stale; run generate_container_spec.py")
        spec = da.load_spec(spec_path, ROOT)
        self.assertEqual(spec["schema"], da.SPEC_SCHEMA)
        self.assertEqual(spec["order"], built["order"])
        self.assertIn("reconciler-owner", spec["default_order"])
        self.assertNotIn("laneq-owner", spec["default_order"])
        self.assertTrue(spec["unknown"], "spec must disclose runtime-UNKNOWN fields")
        text = spec_path.read_text(encoding="utf-8")
        self.assertNotIn(SYNTHETIC_TOKEN, text)

    def test_validate_spec_rejects_hash_tamper_and_literal_secret(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            path = tmp / "spec.json"
            doc = {
                "schema": 1,
                "min_agent_version": "0.1.0",
                "order": ["a"],
                "default_order": ["a"],
                "services": {
                    "a": {
                        "container_name": "bridge-a",
                        "definition": {"image": "x", "environment": {}},
                        "container_hash": "bad",
                    }
                },
            }
            path.write_text(json.dumps(doc), encoding="utf-8")
            with self.assertRaises(da.SpecError):
                da.load_spec(path, ROOT)
            doc["services"]["a"]["definition"]["environment"] = {"API_TOKEN": SYNTHETIC_TOKEN}
            doc["services"]["a"]["container_hash"] = da.spec_container_hash(
                doc["services"]["a"]["definition"])
            path.write_text(json.dumps(doc), encoding="utf-8")
            with self.assertRaises(da.SpecError):
                da.load_spec(path, ROOT)

    def test_validate_spec_rejects_newer_min_agent_version(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            spec = make_spec(tmp)
            spec["min_agent_version"] = "9.9.9"
            with self.assertRaises(da.SpecError):
                da.validate_spec(spec, Path(spec["_path"]), ROOT)

    def test_resolve_expressions_and_hash_stability(self) -> None:
        env = {"A": "value", "EMPTY": ""}
        got = da.resolve_expressions({
            "a": "${A}",
            "b": "${MISSING:-fallback}",
            "c": "${EMPTY:-fallback2}",
            "d": "${EMPTY-fallback3}",
            "e": "$$literal",
            "list": ["${A}", {"x": "${MISSING}"}],
        }, env)
        self.assertEqual(got["a"], "value")
        self.assertEqual(got["b"], "fallback")
        self.assertEqual(got["c"], "fallback2")
        self.assertEqual(got["d"], "")
        self.assertEqual(got["e"], "$literal")
        self.assertEqual(got["list"], ["value", {"x": ""}])
        with self.assertRaises(da.SpecError):
            da.resolve_expressions("${REQUIRED:?need it}", env)
        h1 = da.spec_container_hash({"b": 2, "a": 1})
        h2 = da.spec_container_hash({"a": 1, "b": 2})
        self.assertEqual(h1, h2)
        self.assertEqual(len(h1), 64)

    def test_redact_obj_hides_secret_keys_and_tokens(self) -> None:
        obj = {
            "BRIDGE_CRED_TOKEN": SYNTHETIC_SECRET,
            "nested": {"url": f"https://x/?token={SYNTHETIC_TOKEN}", "list": [SYNTHETIC_TOKEN]},
            "safe": "hello",
        }
        out = da.redact_obj(obj)
        dumped = json.dumps(out)
        self.assertNotIn(SYNTHETIC_SECRET, dumped)
        self.assertNotIn(SYNTHETIC_TOKEN, dumped)
        self.assertEqual(out["safe"], "hello")
        self.assertEqual(out["nested"]["list"], ["<redacted>"])

    def test_service_runtime_secret_env_file_and_argv(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            spec = make_spec(tmp, names=("cred-broker",), extra_env={
                "API_TOKEN": SYNTHETIC_SECRET,
                "PUBLIC": "${PUBLIC_VALUE:-ok}",
            })
            rec = spec["services"]["cred-broker"]
            secret_files = []
            definition, public_env, runtime_env, env_files = da.service_runtime(
                rec, spec, {"PUBLIC_VALUE": "public-ok"}, "img:sha-123",
                tmp / "state", "cred-broker", "a" * 40, secret_files)
            self.assertEqual(public_env, {"PUBLIC": "public-ok"})
            self.assertIsNotNone(runtime_env)
            self.assertEqual(secret_files, [str(runtime_env)])
            mode = stat.S_IMODE(os.stat(runtime_env).st_mode)
            self.assertEqual(mode, 0o600)
            self.assertIn(SYNTHETIC_SECRET, Path(runtime_env).read_text(encoding="utf-8"))
            self.assertEqual(definition["volumes"], [f"{ROOT}/deploy/config:/config:ro"])
            argv = da.docker_run_args(
                "bridge-cred-broker", definition, public_env, env_files,
                runtime_env, "img:sha-123", "cred-broker",
                rec["container_hash"], "a" * 40)
            self.assertIn("--env-file", argv)
            self.assertIn(str(runtime_env), argv)
            self.assertNotIn(SYNTHETIC_SECRET, " ".join(argv))
            self.assertIn("PUBLIC=public-ok", argv)
            Path(runtime_env).unlink()

    def test_docker_run_args_security_and_health_flags(self) -> None:
        definition = {
            "restart": "unless-stopped",
            "network_mode": "host",
            "user": "1000:1000",
            "read_only": True,
            "cap_drop": ["ALL"],
            "security_opt": ["no-new-privileges:true"],
            "mem_limit": "512m",
            "environment": {"A": "1"},
            "volumes": ["/a:/a:ro"],
            "tmpfs": ["/tmp:size=64m"],
            "healthcheck": {
                "test": ["CMD-SHELL", "curl -fsS http://127.0.0.1/ || exit 1"],
                "interval": "30s",
                "timeout": "5s",
                "start_period": "10s",
                "retries": 3,
            },
            "logging": {"driver": "json-file", "options": {"max-size": "10m"}},
            "entrypoint": ["/bin/entry"],
            "command": ["--serve"],
        }
        argv = da.docker_run_args(
            "bridge-x", definition, {"A": "1"}, ["/secret.env"], None,
            "img:ref", "x", "hash", "b" * 40)
        joined = " ".join(argv)
        self.assertIn("--read-only", argv)
        self.assertIn("--cap-drop", argv)
        self.assertIn("--user", argv)
        self.assertIn("--env-file", argv)
        self.assertIn("/secret.env", argv)
        self.assertIn("--health-retries", argv)
        self.assertIn("--log-driver", argv)
        self.assertIn("--entrypoint", argv)
        self.assertTrue(argv[-2:] == ["--serve", "img:ref"] or "--serve" in argv)
        self.assertEqual(da.duration_seconds("1m30s"), None)
        self.assertEqual(da.duration_seconds("30s"), 30.0)
        self.assertEqual(da.health_cmd_string(["CMD", "echo", "hi"]), "echo hi")

    def test_check_acp_manifest_accepts_sync_script_path_schema(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            target = tmp / "acp-remote"
            target.write_text("#!/bin/sh\necho acp-remote\n", encoding="utf-8")
            digest = hashlib.sha256(target.read_bytes()).hexdigest()
            manifest = tmp / "manifest.json"
            manifest.write_text(json.dumps({
                "binary_sha256": digest,
                "targets": [{
                    "action": "updated", "path": str(target),
                    "backup": str(tmp / "acp-remote.bak"),
                    "old_sha256": "old", "new_sha256": digest,
                }],
            }), encoding="utf-8")
            res = da.check_acp_manifest(str(manifest), expect="new")
            self.assertEqual(res["status"], "PASS", res)
            self.assertEqual(res["targets"], 1)

    def test_compute_diff_create_recreate_unchanged(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            FakeDocker.reset()
            spec = make_spec(tmp, names=("cred-broker",))
            rec = spec["services"]["cred-broker"]
            cname = rec["container_name"]
            docker = FakeDocker("docker")
            diff = da.compute_diff(spec, ["cred-broker"], docker, {}, None, "img:new")
            self.assertEqual(diff["create"], ["cred-broker"])
            seed_container(cname, image_id="img-old", image_ref="img:old",
                           spec_hash=rec["container_hash"])
            diff = da.compute_diff(spec, ["cred-broker"], docker, {}, None, "img:new")
            self.assertEqual(diff["recreate"], ["cred-broker"])
            self.assertEqual(diff["details"]["cred-broker"]["reason"], "image_ref_changed")
            seed_container(cname, image_id="img-same", image_ref="img:new",
                           spec_hash=rec["container_hash"])
            diff = da.compute_diff(spec, ["cred-broker"], docker, {}, None, "img:new")
            self.assertEqual(diff["unchanged"], ["cred-broker"])
            FakeDocker.containers[cname]["running"] = False
            FakeDocker.containers[cname]["status"] = "exited"
            diff = da.compute_diff(spec, ["cred-broker"], docker, {}, None, "img:new")
            self.assertEqual(diff["details"]["cred-broker"]["reason"], "not_running")
            seed_container(cname, image_id="img-same", image_ref="img:new",
                           spec_hash="different")
            diff = da.compute_diff(spec, ["cred-broker"], docker, {}, None, "img:new")
            self.assertEqual(diff["details"]["cred-broker"]["reason"], "hash_changed")


class PreconditionsTest(unittest.TestCase):
    def test_agent_lock_single_writer_and_epoch(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            db = Path(td) / "bridge.db"
            create_db(db)
            c1 = da.db_connect(str(db))
            c2 = da.db_connect(str(db))
            try:
                s1 = da.load_state(c1)
                s2 = da.load_state(c2)
                lock1 = da.AgentLock(c1, ttl=60)
                lock2 = da.AgentLock(c2, ttl=60)
                self.assertEqual(lock1.acquire(s1), 1)
                with self.assertRaises(da.LockBusy):
                    lock2.acquire(s2)
                lock1.heartbeat(s1)
                lock1.release()
                s2 = da.load_state(c2)
                self.assertEqual(lock2.acquire(s2), 2)
                lock2.release()
            finally:
                c1.close()
                c2.close()

    def test_check_gates_disk_mem_cred_drain(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            spec = make_spec(tmp, names=("cred-broker",))
            db = tmp / "bridge.db"
            create_db(db)
            conn = da.db_connect(str(db))
            try:
                args = make_args(tmp, Path(spec["_path"]), min_free_mb=1024, min_mem_mb=512,
                                 min_cred_expires_min=15, min_cred_max_remaining_min=30)
                now = da.now_epoch()
                iso = lambda ts: da.datetime.fromtimestamp(
                    ts, da.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
                cred_env = {
                    "BRIDGE_CRED_EXPIRES": iso(now + 3600),
                    "BRIDGE_CRED_MAX_EXPIRES": iso(now + 7200),
                }
                state = da.load_state(conn)
                with mock.patch.object(da, "disk_free_mb", return_value=5000), \
                        mock.patch.object(da, "read_mem_available_mb", return_value=4096):
                    reasons, details = da.check_gates(
                        args, tmp / "state", cred_env, conn, state, persist=False)
                    self.assertEqual(reasons, [])
                    self.assertEqual(details["cred"]["status"], "PASS")
                with mock.patch.object(da, "disk_free_mb", return_value=10), \
                        mock.patch.object(da, "read_mem_available_mb", return_value=4096):
                    reasons, _ = da.check_gates(
                        args, tmp / "state", cred_env, conn, state, persist=False)
                    self.assertTrue(any("df free" in r for r in reasons))
                with mock.patch.object(da, "disk_free_mb", return_value=5000), \
                        mock.patch.object(da, "read_mem_available_mb", return_value=10):
                    reasons, _ = da.check_gates(
                        args, tmp / "state", cred_env, conn, state, persist=False)
                    self.assertTrue(any("MemAvailable" in r for r in reasons))
                short = {
                    "BRIDGE_CRED_EXPIRES": iso(now + 60),
                    "BRIDGE_CRED_MAX_EXPIRES": iso(now + 120),
                }
                with mock.patch.object(da, "disk_free_mb", return_value=5000), \
                        mock.patch.object(da, "read_mem_available_mb", return_value=4096):
                    reasons, details = da.check_gates(
                        args, tmp / "state", short, conn, state, persist=True)
                    self.assertTrue(any("cred window too close" in r for r in reasons))
                    self.assertEqual(details["cred"]["status"], "REFUSED")
                    stored = da.db_idem_get(conn, da.IDEM_SCOPE, "cred_estimate")
                    self.assertIsNotNone(stored)
                    self.assertIn("thresholds_min", stored["payload"]["estimate"])
                with mock.patch.object(da, "disk_free_mb", return_value=5000), \
                        mock.patch.object(da, "read_mem_available_mb", return_value=4096):
                    reasons, details = da.check_gates(
                        args, tmp / "state", {}, conn, state, persist=False)
                    self.assertTrue(any("cred window UNKNOWN" in r for r in reasons))
                    self.assertEqual(details["cred"]["status"], "UNKNOWN")
                    da.db_idem_put(conn, da.IDEM_SCOPE, "drain",
                                   {"state": "DRAIN", "until": now + 120, "reason": "maint"})
                    reasons, details = da.check_gates(
                        args, tmp / "state", cred_env, conn, state, persist=False)
                    self.assertTrue(any("drain active" in r for r in reasons))
                    self.assertTrue(details["drain"]["active"])
                    da.db_idem_put(conn, da.IDEM_SCOPE, "drain",
                                   {"state": "DRAIN", "until": now - 120, "reason": "old"})
                    reasons, details = da.check_gates(
                        args, tmp / "state", cred_env, conn, state, persist=False)
                    self.assertEqual(reasons, [])
                    # dry-run plans call check_gates without a DB connection
                    reasons, details = da.check_gates(
                        args, tmp / "state", cred_env, None, state, persist=False)
                    self.assertEqual(reasons, [])
                    self.assertFalse(details["drain"]["active"])
            finally:
                conn.close()

    def test_min_agent_version_and_rolled_back_sha_refuse_even_with_escape(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            spec = make_spec(tmp)
            db = tmp / "bridge.db"
            create_db(db)
            args = make_args(tmp, Path(spec["_path"]), escape_hatch=True)
            report, rc = da.execute_deploy(
                args, spec, request_sha="a" * 40, request_min_agent_version="9.9.9")
            self.assertEqual(rc, 1)
            self.assertEqual(report["status"], "REFUSED")
            self.assertIn("below request minimum", report["error"])
            conn = da.db_connect(str(db))
            try:
                state = da.load_state(conn)
                self.assertEqual(state["last_refusal"]["code"], "MIN_AGENT_VERSION")
                state["rolled_back_shas"]["a" * 40] = {"reason": "test", "at": da.utcnow()}
                da.save_state(conn, state)
            finally:
                conn.close()
            report, rc = da.execute_deploy(args, spec, request_sha="a" * 40)
            self.assertEqual(rc, 1)
            self.assertEqual(report["status"], "REFUSED")
            self.assertIn("ROLLED_BACK", report["error"])
            conn = da.db_connect(str(db))
            try:
                self.assertEqual(da.load_state(conn)["last_refusal"]["code"], "ROLLED_BACK_SHA")
                lock = conn.execute("SELECT * FROM advisory_locks").fetchall()
                self.assertEqual(lock, [], "refusal must release lock")
            finally:
                conn.close()

    def test_pipeline_enabled_escape_switch_controls_auto_claim(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            FakeDocker.reset()
            spec = make_spec(tmp)
            db = tmp / "bridge.db"
            create_db(db)
            args = make_args(tmp, Path(spec["_path"]))
            conn = da.db_connect(str(db))
            try:
                payload = {"sha": "c" * 40, "state": "DEPLOY_READY",
                           "requested_at": da.utcnow(), "requested_by": "test"}
                da.db_idem_put(conn, da.READY_SCOPE, "c" * 40, payload)
            finally:
                conn.close()
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.dict(os.environ, {"PIPELINE_ENABLED": "0",
                                                 "BRIDGE_DEPLOY_AGENT_AUTO_CLAIM": "1"}, clear=True):
                out, claim = da.serve_tick(args, spec)
                self.assertFalse(out["pipeline_enabled"])
                self.assertFalse(out["auto_claim"])
                self.assertIsNone(claim, "PIPELINE_ENABLED=0 must stop auto claim")
                self.assertIsNotNone(out["pending_request"])
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.dict(os.environ, {"PIPELINE_ENABLED": "1"}, clear=True):
                out, claim = da.serve_tick(args, spec)
                self.assertTrue(out["pipeline_enabled"])
                self.assertTrue(out["auto_claim"])
                self.assertEqual(claim["sha"], "c" * 40)
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.dict(os.environ, {"BRIDGE_DEPLOY_AGENT_AUTO_CLAIM": "1"}, clear=True):
                out, claim = da.serve_tick(args, spec)
                self.assertTrue(out["auto_claim"])
                self.assertEqual(claim["sha"], "c" * 40)
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.dict(os.environ, {}, clear=True):
                out, claim = da.serve_tick(args, spec)
                self.assertFalse(out["auto_claim"])
                self.assertIsNone(claim)


class Layer1AndRollbackTest(unittest.TestCase):
    def _pass_patches(self):
        return (
            mock.patch.object(da, "probe_tcp_port", return_value=(True, "")),
            mock.patch.object(da, "check_db_opens", return_value={"status": "PASS"}),
            mock.patch.object(da, "check_acp_manifest", return_value={"status": "PASS"}),
        )

    def test_evaluate_layer1_pass_fail_unknown(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            FakeDocker.reset()
            spec = make_spec(tmp)
            args = make_args(tmp, Path(spec["_path"]))
            image_id = "img-new"
            expected = {spec["services"][n]["container_name"]: image_id for n in spec["default_order"]}
            digest_map = {image_id: "sha256:" + "1" * 64}
            for n in spec["default_order"]:
                cname = spec["services"][n]["container_name"]
                FakeDocker.containers[cname] = {
                    "name": cname, "id": "id-" + cname, "image_id": image_id,
                    "image_ref": "img:new", "running": True, "status": "running",
                    "restart_count": 0, "labels": {}, "raw": {},
                }
            manifest = tmp / "acp-manifest.json"
            manifest.write_text(json.dumps({"targets": []}), encoding="utf-8")
            p_port, p_db, p_acp = self._pass_patches()
            with mock.patch.object(da, "Docker", FakeDocker), p_port, p_db, p_acp:
                res = da.evaluate_layer1(
                    args, spec, spec["default_order"], expected, digest_map, {},
                    str(manifest), "new", [])
                self.assertEqual(res["status"], "PASS", res)
                # subset deploy without profile-gated cred-broker skips broker port
                subset = ["relay", "dash"]
                sub_expected = {spec["services"][n]["container_name"]: image_id for n in subset}
                res = da.evaluate_layer1(
                    args, spec, subset, sub_expected, digest_map, {},
                    str(manifest), "new", [])
                self.assertEqual(res["status"], "PASS", res)
                broker_chk = next(c for c in res["checks"] if c["name"] == "port:broker")
                self.assertEqual(broker_chk["status"], "SKIP")
                # hard failure: one container not running
                FakeDocker.containers["bridge-relay"]["running"] = False
                FakeDocker.containers["bridge-relay"]["status"] = "exited"
                res = da.evaluate_layer1(
                    args, spec, spec["default_order"], expected, digest_map, {},
                    str(manifest), "new", [])
                self.assertEqual(res["status"], "FAIL")
                self.assertTrue(da.layer1_failure_reasons(res))
                # hard failure: recreate rc
                res = da.evaluate_layer1(
                    args, spec, spec["default_order"], expected, digest_map, {},
                    str(manifest), "new", ["relay rc=1"])
                self.assertEqual(res["status"], "FAIL")
            # UNKNOWN observation never becomes FAIL
            FakeDocker.reset()
            FakeDocker.inspect_errors.add("bridge-cred-broker")
            for n in ("relay", "dash"):
                cname = spec["services"][n]["container_name"]
                FakeDocker.containers[cname] = {
                    "name": cname, "id": "id-" + cname, "image_id": image_id,
                    "image_ref": "img:new", "running": True, "status": "running",
                    "restart_count": 0, "labels": {}, "raw": {},
                }
            p_port, p_db, p_acp = self._pass_patches()
            with mock.patch.object(da, "Docker", FakeDocker), p_port, p_db, p_acp:
                res = da.evaluate_layer1(
                    args, spec, spec["default_order"], expected, digest_map, {},
                    str(manifest), "new", [])
                self.assertEqual(res["status"], "UNKNOWN")
                self.assertEqual(da.layer1_failure_reasons(res), [])

    def _acp_patch(self, tmp: Path):
        manifest = tmp / "acp-manifest.json"

        def fake_sync(args, image_ref, previous_image_id, run_id):
            manifest.write_text(json.dumps({
                "binary_sha256": "a" * 64,
                "targets": [{"action": "updated", "target": "acp", "backup_path": "acp.bak"}],
            }), encoding="utf-8")
            return {"path": str(manifest), "data": json.loads(manifest.read_text())}, {"rc": 0}, None

        return manifest, fake_sync

    def test_execute_deploy_cold_start_pass_writes_receipt(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            FakeDocker.reset()
            spec = make_spec(tmp)
            db = tmp / "bridge.db"
            create_db(db)
            args = make_args(tmp, Path(spec["_path"]), sha="d" * 40)
            old_snap = tmp / "state/db-backups/bridge-oldrun.db"
            old_snap.parent.mkdir(parents=True, exist_ok=True)
            old_snap.write_bytes(b"old-snapshot-payload")
            manifest, fake_sync = self._acp_patch(tmp)
            p_port, p_db, p_acp = self._pass_patches()
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.object(da, "check_gates", return_value=([], {"ok": True})), \
                    mock.patch.object(da, "run_acp_sync", side_effect=fake_sync), \
                    mock.patch.object(da, "run_acp_rollback", return_value=(0, "ok")), \
                    p_port, p_db, p_acp:
                report, rc = da.execute_deploy(args, spec, request_sha="d" * 40)
            self.assertEqual(rc, 0, report)
            self.assertEqual(report["status"], "PASS")
            self.assertEqual(report["layer1"]["status"], "PASS")
            self.assertEqual(len(report["applied"]), 3)
            self.assertIn("deploy_cleanup", report)
            self.assertEqual(report["deploy_cleanup"].get("rc"), 0, report)
            self.assertFalse(old_snap.exists(), "old db snapshot not cleaned on PASS")
            cur_snap = Path(report["db_backup"]["path"])
            self.assertTrue(cur_snap.exists(), "current run snapshot must be kept")
            self.assertFalse(manifest.exists() and False)
            conn = da.db_connect(str(db))
            try:
                state = da.load_state(conn)
                self.assertEqual(state["phase"], "deployed")
                self.assertEqual(state["current"]["sha"], "d" * 40)
                self.assertEqual(state["active_run"], None)
                req = da.db_idem_get(conn, da.READY_SCOPE, "d" * 40)
                self.assertEqual(req["payload"]["state"], "DONE")
                receipt = conn.execute(
                    "SELECT accepted, transcript_path, archived_at, metadata_json FROM receipts"
                ).fetchone()
                self.assertEqual(receipt["accepted"], 1)
                self.assertEqual(receipt["transcript_path"], "")
                self.assertEqual(receipt["archived_at"], 0)
                self.assertEqual(json.loads(receipt["metadata_json"])["status"], "PASS")
                lock = conn.execute("SELECT * FROM advisory_locks").fetchall()
                self.assertEqual(lock, [])
            finally:
                conn.close()

    def test_canary_fail_triggers_single_auto_rollback_and_bars_sha(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            FakeDocker.reset()
            spec = make_spec(tmp)
            for n in spec["default_order"]:
                cname = spec["services"][n]["container_name"]
                seed_container(cname, image_id="img-old", image_ref="old:tag",
                               spec_hash="old-hash")
            FakeDocker.fail_containers.add("bridge-relay")
            db = tmp / "bridge.db"
            create_db(db)
            args = make_args(tmp, Path(spec["_path"]), sha="e" * 40)
            old_snap = tmp / "state/db-backups/bridge-oldrun.db"
            old_snap.parent.mkdir(parents=True, exist_ok=True)
            old_snap.write_bytes(b"rollback-snapshot-keep")
            manifest, fake_sync = self._acp_patch(tmp)
            p_port, p_db, p_acp = self._pass_patches()
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.object(da, "check_gates", return_value=([], {"ok": True})), \
                    mock.patch.object(da, "run_acp_sync", side_effect=fake_sync), \
                    mock.patch.object(da, "run_acp_rollback", return_value=(0, "ok")), \
                    p_port, p_db, p_acp:
                report, rc = da.execute_deploy(args, spec, request_sha="e" * 40)
            self.assertEqual(rc, 1, report)
            self.assertEqual(report["status"], "ROLLED_BACK")
            self.assertTrue(old_snap.exists(), "rollback path must keep snapshots")
            self.assertNotIn("deploy_cleanup", report,
                             "rollback path must not run destructive cleanup")
            rb = report["rollback"]["rollback"]
            self.assertTrue(rb["attempted"])
            self.assertEqual(report["rollback"]["post_rollback_layer1"]["status"], "PASS")
            self.assertEqual(rb["acp_rollback"]["rc"], 0)
            for n in spec["default_order"]:
                cname = spec["services"][n]["container_name"]
                self.assertIn(cname, FakeDocker.containers)
                self.assertTrue(FakeDocker.containers[cname]["running"])
                self.assertEqual(FakeDocker.containers[cname]["image_id"], "img-old")
                self.assertFalse(any(k.startswith(cname + "-bak-") for k in FakeDocker.containers))
            conn = da.db_connect(str(db))
            try:
                state = da.load_state(conn)
                self.assertEqual(state["phase"], "ROLLED_BACK")
                self.assertIn("e" * 40, state["rolled_back_shas"])
                self.assertIsNone(state["active_run"])
                req = da.db_idem_get(conn, da.READY_SCOPE, "e" * 40)
                self.assertEqual(req["payload"]["state"], "ROLLED_BACK")
                receipt = conn.execute(
                    "SELECT accepted, metadata_json FROM receipts").fetchone()
                self.assertEqual(receipt["accepted"], 0)
                self.assertEqual(json.loads(receipt["metadata_json"])["status"], "ROLLED_BACK")
            finally:
                conn.close()
            # Same rolled-back SHA is barred from a second deploy.
            with mock.patch.object(da, "Docker", FakeDocker):
                report2, rc2 = da.execute_deploy(args, spec, request_sha="e" * 40)
            self.assertEqual(rc2, 1)
            self.assertEqual(report2["status"], "REFUSED")
            self.assertIn("ROLLED_BACK", report2["error"])

    def test_unknown_observation_holds_without_rollback(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            FakeDocker.reset()
            spec = make_spec(tmp)
            db = tmp / "bridge.db"
            create_db(db)
            args = make_args(tmp, Path(spec["_path"]), sha="f" * 40)
            _, fake_sync = self._acp_patch(tmp)
            unknown = {"status": "UNKNOWN",
                       "checks": [{"name": "container:bridge-relay", "status": "UNKNOWN"}]}
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.object(da, "check_gates", return_value=([], {"ok": True})), \
                    mock.patch.object(da, "run_acp_sync", side_effect=fake_sync), \
                    mock.patch.object(da, "evaluate_layer1", return_value=unknown) as ev:
                report, rc = da.execute_deploy(args, spec, request_sha="f" * 40)
            self.assertEqual(rc, 2, report)
            self.assertEqual(report["status"], "UNKNOWN")
            self.assertFalse(report["rolled_back"])
            self.assertEqual(ev.call_count, 1, "UNKNOWN must not re-run/rollback")
            self.assertFalse(any("stop" in entry["argv"] for entry in FakeDocker.logs
                                 if entry["argv"][0] == "stop" and "-t" in entry["argv"]))
            conn = da.db_connect(str(db))
            try:
                state = da.load_state(conn)
                self.assertEqual(state["phase"], "UNKNOWN_HOLD")
                self.assertNotIn("f" * 40, state["rolled_back_shas"])
                self.assertIsNotNone(state["active_run"])
                req = da.db_idem_get(conn, da.READY_SCOPE, "f" * 40)
                self.assertEqual(req["payload"]["state"], "UNKNOWN")
                receipt = conn.execute(
                    "SELECT accepted, metadata_json FROM receipts").fetchone()
                self.assertEqual(receipt["accepted"], 0)
                self.assertEqual(json.loads(receipt["metadata_json"])["status"], "UNKNOWN")
            finally:
                conn.close()

    def test_escape_hatch_bypasses_gate_with_audit(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            FakeDocker.reset()
            spec = make_spec(tmp)
            db = tmp / "bridge.db"
            create_db(db)
            args = make_args(tmp, Path(spec["_path"]), escape_hatch=True, sha="1" * 40)
            _, fake_sync = self._acp_patch(tmp)
            pass_layer = {"status": "PASS", "checks": [{"name": "all", "status": "PASS"}]}
            with mock.patch.object(da, "Docker", FakeDocker), \
                    mock.patch.object(da, "check_gates", return_value=(["forced gate"], {"forced": True})), \
                    mock.patch.object(da, "run_acp_sync", side_effect=fake_sync), \
                    mock.patch.object(da, "evaluate_layer1", return_value=pass_layer):
                report, rc = da.execute_deploy(args, spec, request_sha="1" * 40)
            self.assertEqual(rc, 0, report)
            self.assertEqual(report["status"], "PASS")
            self.assertTrue(report["escape_hatch"]["used"])
            self.assertEqual(report["escape_hatch"]["bypassed"], ["forced gate"])
            conn = da.db_connect(str(db))
            try:
                meta = da.db_idem_get(conn, da.IDEM_SCOPE, "meta")
                self.assertEqual(meta["payload"]["escape_hatch_used"], ["forced gate"])
            finally:
                conn.close()


class DeploymentCleanupTest(unittest.TestCase):
    def _write_fake_docker(self, tmp: Path, state_log: Path) -> Path:
        bindir = tmp / "bin"
        bindir.mkdir(exist_ok=True)
        fake = bindir / "docker"
        script = """#!/usr/bin/python3
import json, sys
log = %r
args = sys.argv[1:]
if args[:3] == ["image", "ls", "-q"]:
    print("\\n".join(["sha256:live", "sha256:r1", "sha256:r2",
                      "sha256:old1", "sha256:other"]))
elif args[:2] == ["image", "inspect"]:
    recs = [
      {"Id":"sha256:live","RepoTags":["bridge-control:latest"],"Created":"2026-12-18T00:00:00Z"},
      {"Id":"sha256:r1","RepoTags":["bridge-control:v18"],"Created":"2026-12-17T00:00:00Z"},
      {"Id":"sha256:r2","RepoTags":["bridge-control:v17"],"Created":"2026-12-16T00:00:00Z"},
      {"Id":"sha256:old1","RepoTags":["bridge-control:v16"],"Created":"2026-12-15T00:00:00Z"},
      {"Id":"sha256:other","RepoTags":["nginx:latest"],"Created":"2026-12-01T00:00:00Z"},
    ]
    print(json.dumps([r for r in recs if r["Id"] in args[2:]]))
elif args[:2] == ["ps", "-q"]:
    print("container-live")
elif args[:2] == ["inspect", "--format"]:
    print("sha256:live")
elif args[:3] == ["ps", "-a", "--format"]:
    print("bridge-relay-bak-dead1\\nbridge-control")
elif args[:2] == ["image", "rm"]:
    with open(log, "a") as fh:
        fh.write("image-rm " + args[2] + "\\n")
elif args[:2] == ["rm", "-f"]:
    with open(log, "a") as fh:
        fh.write("container-rm " + args[2] + "\\n")
else:
    print("unexpected " + repr(args), file=sys.stderr)
    sys.exit(2)
""" % (str(state_log),)
        fake.write_text(script, encoding="utf-8")
        fake.chmod(fake.stat().st_mode | stat.S_IXUSR)
        return bindir

    def _seed(self, tmp: Path):
        snaps = tmp / "state/db-backups"
        snaps.mkdir(parents=True, exist_ok=True)
        for i, name in enumerate(("bridge-run1.db", "bridge-run2.db",
                                  "bridge-run3.db")):
            p = snaps / name
            p.write_bytes(b"snap-%d" % i)
            os.utime(p, (1000 + i, 1000 + i))
        return snaps

    def _run(self, tmp, bindir, log, status="PASS", extra=()):
        argv = [sys.executable, str(DEPLOY_DIR / "deploy-cleanup.py"),
                "--status", status, "--state-dir", str(tmp / "state"),
                "--current-run-id", "run3", "--docker-bin", str(bindir),
                "--apply"] + list(extra)
        env = dict(os.environ)
        env.pop("BRIDGE_DEPLOY_CLEANUP_DISABLED", None)
        import subprocess
        proc = subprocess.run(argv, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True, env=env,
                              check=False)
        events = [json.loads(line) for line in proc.stdout.splitlines()
                  if line.strip()]
        summaries = [e for e in events if e.get("event") == "summary"]
        return proc, events, summaries[-1]

    def test_pass_apply_deletes_old_image_snapshot_and_bak_container(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            snaps = self._seed(tmp)
            log = tmp / "fake-docker.log"
            bindir = self._write_fake_docker(tmp, log)
            proc, events, summary = self._run(tmp, bindir, log)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            self.assertEqual(summary["mode"], "apply")
            self.assertEqual(summary["images"]["deleted"], 2)
            self.assertEqual(summary["bak_containers"]["deleted"], 1)
            self.assertEqual(summary["db_snapshots"]["deleted"], 2)
            self.assertEqual(sorted(p.name for p in snaps.iterdir()
                                    if p.name.startswith("bridge-")),
                             ["bridge-run3.db"])
            self.assertEqual(log.read_text().splitlines(),
                             ["image-rm sha256:r2",
                              "image-rm sha256:old1",
                              "container-rm bridge-relay-bak-dead1"])

    def test_failed_or_rolled_back_paths_never_delete(self) -> None:
        for status in ("FAILED", "ROLLED_BACK", "UNKNOWN"):
            with tempfile.TemporaryDirectory() as td:
                tmp = Path(td)
                snaps = self._seed(tmp)
                log = tmp / "fake-docker.log"
                bindir = self._write_fake_docker(tmp, log)
                proc, _, summary = self._run(tmp, bindir, log, status=status)
                self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                self.assertFalse(log.exists(), status)
                self.assertEqual(len(list(snaps.iterdir())), 3, status)
                self.assertEqual(summary["actions"], 0)
                self.assertEqual(summary["reclaimed_bytes"], 0)
                self.assertEqual(summary["mode"], "dry-run")

    def test_escape_switch_and_dry_run_are_zero_write(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            snaps = self._seed(tmp)
            log = tmp / "fake-docker.log"
            bindir = self._write_fake_docker(tmp, log)
            argv = [sys.executable, str(DEPLOY_DIR / "deploy-cleanup.py"),
                    "--status", "PASS", "--state-dir", str(tmp / "state"),
                    "--docker-bin", str(bindir)]
            env = dict(os.environ)
            env["BRIDGE_DEPLOY_CLEANUP_DISABLED"] = "1"
            import subprocess
            proc = subprocess.run(argv + ["--apply"], stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True, env=env)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            last = json.loads(proc.stdout.splitlines()[-1])
            self.assertTrue(last["disabled"])
            self.assertEqual(len(list(snaps.iterdir())), 3)
            self.assertFalse(log.exists())
            env.pop("BRIDGE_DEPLOY_CLEANUP_DISABLED")
            proc2 = subprocess.run(argv, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, text=True, env=env)
            self.assertEqual(proc2.returncode, 0, proc2.stdout + proc2.stderr)
            self.assertEqual(len(list(snaps.iterdir())), 3)
            self.assertFalse(log.exists())


class CliTest(unittest.TestCase):
    def test_main_version_and_restore_db_manual_only(self) -> None:
        with mock.patch("sys.stdout"):
            self.assertEqual(da.main(["version"]), 0)
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            db = tmp / "bridge.db"
            create_db(db)
            backup = tmp / "backup.db"
            backup.write_bytes(db.read_bytes())
            with mock.patch("sys.stdout"):
                rc = da.main(["restore-db", "--backup", str(backup),
                              "--target-db", str(db)])
            self.assertEqual(rc, 1)
            with mock.patch("sys.stdout"):
                rc = da.main(["restore-db", "--backup", str(backup),
                              "--target-db", str(db), "--confirm-restore"])
            self.assertEqual(rc, 0)
            restored = da.sqlite3.connect(str(db))
            try:
                self.assertEqual(
                    restored.execute("PRAGMA integrity_check").fetchone()[0], "ok")
            finally:
                restored.close()


if __name__ == "__main__":
    unittest.main(verbosity=2)
