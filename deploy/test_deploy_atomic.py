#!/usr/bin/env python3
"""Acceptance tests for deploy/deploy-atomic.py.

Every test invokes the real CLI in a subprocess, with hermetic observe/apply/
canary/rollback fixtures.  Covers the tri-state contract:
  PASS -> advance (known-good pointer written atomically)
  FAIL -> rollback once (or reuse the canary gate's own rollback result)
  UNKNOWN -> park: no apply advance, no rollback, no known-good update.
"""
from __future__ import annotations

import importlib.util
import json
import os
import shlex
import shutil
import sqlite3
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
ATOMIC = HERE / "deploy-atomic.py"


def load_dm():
    spec = importlib.util.spec_from_file_location("dm_test", HERE / "deploy-manifest.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


DM = load_dm()
COMPONENTS = ["bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"]


def write_exec(path: Path, body: str) -> Path:
    path.write_text("#!/usr/bin/env python3\n" + body, encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    return path


class AtomicDeployCLI(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="deploy-atomic-test-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.env = os.environ.copy()
        self.env["BRIDGE_MODE"] = "prod"
        self.old_obs = self.tmp / "observe_old"
        self.new_obs = self.tmp / "observe_new"
        self._make_obs(self.old_obs, "old")
        self._make_obs(self.new_obs, "new")
        self.live_obs = self.tmp / "observe_live"
        shutil.copytree(self.old_obs, self.live_obs)
        self.baseline = self.tmp / "baseline.json"
        self.target = self.tmp / "target.json"
        self._build_manifest(self.old_obs, "rel-old", self.baseline)
        self._build_manifest(self.new_obs, "rel-new", self.target, known_good="rel-old")
        self.state = self.tmp / "state.json"
        self.pointer = self.tmp / "known-good.json"
        self.apply_counter = self.tmp / "apply.count"
        self.rollback_counter = self.tmp / "rollback.count"
        self.canary_counter = self.tmp / "canary.count"
        self.apply = write_exec(self.tmp / "apply.py", f"""
import pathlib, shutil
p = pathlib.Path({str(self.apply_counter)!r})
p.write_text(str(int(p.read_text()) + 1) if p.exists() else "1")
shutil.rmtree({str(self.live_obs)!r})
shutil.copytree({str(self.new_obs)!r}, {str(self.live_obs)!r})
""")
        self.rollback = write_exec(self.tmp / "rollback.py", f"""
import json, pathlib, sys
c = pathlib.Path({str(self.rollback_counter)!r})
c.write_text(str(int(c.read_text()) + 1) if c.exists() else "1")
payload = {{"argv": sys.argv[1:], "request": None}}
if len(sys.argv) > 1 and pathlib.Path(sys.argv[1]).is_file():
    payload["request"] = json.loads(pathlib.Path(sys.argv[1]).read_text())
out = pathlib.Path({str(self.tmp)!r}) / "rollback-result.json"
out.write_text(json.dumps(payload))
print("ROLLBACK_OK", flush=True)
""")

    def _make_obs(self, root: Path, tag: str) -> None:
        root.mkdir()
        for name in COMPONENTS:
            (root / name).write_text(f"{name}-{tag}-bytes", encoding="utf-8")
            (root / f"{name}.version").write_text(f"{name}-{tag}\n", encoding="utf-8")
        (root / "config-keys.json").write_text(json.dumps([
            {"name": "BRIDGE_MODE", "source": "env:BRIDGE_MODE"},
        ]), encoding="utf-8")

    def _build_manifest(self, obs: Path, release: str, out: Path,
                        known_good: str | None = None) -> None:
        manifest = DM.build_manifest(
            release, known_good=known_good, observe_dir=str(obs),
            env={"BRIDGE_MODE": "prod"}, which=lambda _n: None)
        out.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n",
                       encoding="utf-8")

    def _canary_script(self, name: str, body: str) -> Path:
        return write_exec(self.tmp / name, body)

    def _counter(self, path: Path) -> int:
        return int(path.read_text()) if path.exists() else 0

    def _run(self, *args: str, env: dict | None = None) -> tuple[int, dict, str, str]:
        proc = subprocess.run(
            [sys.executable, str(ATOMIC), *args],
            capture_output=True, text=True, env=env or self.env, timeout=30)
        data = {}
        try:
            data = json.loads(proc.stdout)
        except json.JSONDecodeError:
            pass
        return proc.returncode, data, proc.stdout, proc.stderr

    def _run_atomic(self, canary: Path | None = None, *,
                    extra: list[str] | None = None,
                    apply_cmd: str | None = None,
                    target: Path | None = None,
                    env: dict | None = None,
                    rollback_dry_run: bool = True):
        args = [
            "run",
            "--manifest", str(target or self.target),
            "--observe-dir", str(self.live_obs),
            "--state", str(self.state),
            "--baseline", str(self.baseline),
            "--previous-manifest", str(self.baseline),
            "--apply-cmd", apply_cmd or f"{shlex.quote(sys.executable)} {shlex.quote(str(self.apply))}",
            "--canary-cmd", f"{shlex.quote(sys.executable)} {shlex.quote(str(canary or self._canary_script('ok.py', 'import sys\nsys.exit(0)\n')))}",
            "--rollback-cmd", f"{shlex.quote(sys.executable)} {shlex.quote(str(self.rollback))}",
            "--known-good-pointer", str(self.pointer),
            "--canary-timeout", "10",
        ]
        if rollback_dry_run:
            args.append("--rollback-dry-run")
        if extra:
            args.extend(extra)
        return self._run(*args, env=env)

    def _make_readback_bad_apply(self) -> Path:
        bad = self.tmp / "apply_bad_readback.py"
        return write_exec(bad, f"""
import pathlib
root = pathlib.Path({str(self.live_obs)!r})
(root / "local_bin").write_text("corrupted")
""")

    def _make_unknown_readback_apply(self) -> Path:
        bad = self.tmp / "apply_unknown_readback.py"
        return write_exec(bad, f"""
import pathlib, shutil
root = pathlib.Path({str(self.live_obs)!r})
shutil.rmtree(root)
shutil.copytree({str(self.new_obs)!r}, root)
(root / "local_bin").unlink()
(root / "local_bin.version").unlink()
""")

    def test_preflight_four_fixtures(self):
        fixtures = Path("/tmp/lane-manifest-atomic/pre/fixtures")
        if not fixtures.is_dir():
            self.skipTest("pre fixtures from lane baseline not present")
        obs = fixtures / "observe"
        expected = {"full": (0, "PASS"), "drift": (1, "FAIL"),
                    "missing": (2, "UNKNOWN"), "unknown": (2, "UNKNOWN")}
        for name, (rc_exp, st_exp) in expected.items():
            proc = subprocess.run(
                [sys.executable, str(ATOMIC), "preflight",
                 "--manifest", str(fixtures / f"{name}.json"),
                 "--observe-dir", str(obs), "--json"],
                capture_output=True, text=True, env=self.env, timeout=30)
            self.assertEqual(proc.returncode, rc_exp, proc.stdout + proc.stderr)
            data = json.loads(proc.stdout)
            self.assertEqual(data["status"], st_exp, name)

    def test_pass_advances_and_writes_known_good_pointer(self):
        rc, data, out, err = self._run_atomic()
        self.assertEqual(rc, 0, out + err)
        self.assertEqual(data["status"], "PASS")
        self.assertEqual(data["phase"], "done")
        self.assertEqual(data["readback"]["status"], "PASS")
        self.assertEqual(self._counter(self.apply_counter), 1)
        self.assertEqual(self._counter(self.rollback_counter), 0)
        ptr = json.loads(self.pointer.read_text())
        self.assertEqual(ptr["release_id"], "rel-new")
        state = json.loads(self.state.read_text())
        self.assertEqual(state["phase"], "done")
        self.assertEqual(state["rollback_point"]["status"], "OK")
        self.assertEqual(state["rollback_point"]["previous_release_id"], "rel-old")
        rc2, data2, _, _ = self._run_atomic()
        self.assertEqual(rc2, 0)
        self.assertIn("no-op", " ".join(data2["steps"]))
        self.assertEqual(self._counter(self.apply_counter), 1)

    def test_unknown_manifest_parks_no_apply_no_rollback(self):
        bad = self.tmp / "missing.json"
        m = json.loads(self.target.read_text())
        m["components"]["colab_harness"] = {"tag": "UNKNOWN", "sha256": "UNKNOWN"}
        bad.write_text(json.dumps(m))
        rc, data, out, err = self._run_atomic(target=bad)
        self.assertEqual(rc, 2, out + err)
        self.assertEqual(data["status"], "UNKNOWN")
        self.assertEqual(data["phase"], "stopped_unknown")
        self.assertEqual(self._counter(self.apply_counter), 0)
        self.assertEqual(self._counter(self.rollback_counter), 0)
        self.assertEqual(self._counter(self.canary_counter), 0)
        self.assertFalse(self.pointer.exists())

    def test_no_db_snapshot_escape_hatch_skips_db_and_records_warning(self):
        canary = self._canary_script("canary_fail.py", "import sys\nsys.exit(1)\n")
        missing_db = self.tmp / "there-is-no-bridge.db"
        code, data, stdout, stderr = self._run_atomic(
            canary,
            extra=["--db-path", str(missing_db), "--no-db-snapshot"],
        )
        self.assertEqual(code, 1, stdout + stderr)
        self.assertEqual(data["phase"], "rolled_back")
        self.assertIn("db_snapshot=skipped(escape_hatch)", data["steps"])
        self.assertNotIn("db_snapshot", data["rollback_point"])
        self.assertEqual(self._counter(self.apply_counter), 1)
        self.assertEqual(self._counter(self.rollback_counter), 1)

    def test_drift_before_apply_fails_stops_before_apply(self):
        (self.live_obs / "local_bin").write_text("drifted")
        rc, data, out, err = self._run_atomic()
        self.assertEqual(rc, 1, out + err)
        self.assertEqual(data["status"], "FAIL")
        self.assertEqual(data["phase"], "precheck_failed")
        self.assertEqual(self._counter(self.apply_counter), 0)
        self.assertEqual(self._counter(self.rollback_counter), 0)
        self.assertIn("drift", data["reason"])

    def test_apply_failure_rolls_back_once(self):
        rc, data, out, err = self._run_atomic(
            apply_cmd="python3 -c 'import sys; sys.exit(9)'")
        self.assertEqual(rc, 1, out + err)
        self.assertEqual(data["status"], "FAIL")
        self.assertEqual(data["phase"], "rolled_back")
        self.assertEqual(self._counter(self.rollback_counter), 1)
        self.assertFalse(self.pointer.exists())
        self.assertTrue(data["rollback"]["dry_run"])

    def test_readback_fail_rolls_back_and_skips_canary(self):
        bad = self._make_readback_bad_apply()
        rc, data, out, err = self._run_atomic(
            apply_cmd=f"{shlex.quote(sys.executable)} {shlex.quote(str(bad))}")
        self.assertEqual(rc, 1, out + err)
        self.assertEqual(data["readback"]["status"], "FAIL")
        self.assertEqual(data["phase"], "rolled_back")
        self.assertEqual(self._counter(self.rollback_counter), 1)
        self.assertEqual(self._counter(self.canary_counter), 0)
        self.assertFalse(self.pointer.exists())

    def test_readback_unknown_parks_no_rollback(self):
        bad = self._make_unknown_readback_apply()
        rc, data, out, err = self._run_atomic(
            apply_cmd=f"{shlex.quote(sys.executable)} {shlex.quote(str(bad))}")
        self.assertEqual(rc, 2, out + err)
        self.assertEqual(data["readback"]["status"], "UNKNOWN")
        self.assertEqual(data["phase"], "stopped_unknown")
        self.assertEqual(self._counter(self.rollback_counter), 0)
        self.assertEqual(self._counter(self.canary_counter), 0)
        self.assertFalse(self.pointer.exists())

    def test_canary_unknown_parks_no_advance_no_rollback(self):
        canary = self._canary_script(
            "canary_unknown.py",
            "import pathlib, sys\n"
            f"p=pathlib.Path({str(self.canary_counter)!r})\n"
            "p.write_text('1')\n"
            "sys.exit(3)\n")
        rc, data, out, err = self._run_atomic(canary=canary)
        self.assertEqual(rc, 2, out + err)
        self.assertEqual(data["canary"]["status"], "UNKNOWN")
        self.assertEqual(data["phase"], "stopped_unknown")
        self.assertEqual(self._counter(self.rollback_counter), 0)
        self.assertFalse(self.pointer.exists())

    def test_canary_fail_rolls_back_once(self):
        canary = self._canary_script(
            "canary_fail.py",
            "import pathlib, sys\n"
            f"p=pathlib.Path({str(self.canary_counter)!r})\n"
            "p.write_text('1')\n"
            "sys.exit(1)\n")
        rc, data, out, err = self._run_atomic(canary=canary)
        self.assertEqual(rc, 1, out + err)
        self.assertEqual(data["canary"]["status"], "FAIL")
        self.assertEqual(data["phase"], "rolled_back")
        self.assertEqual(self._counter(self.rollback_counter), 1)
        self.assertFalse(self.pointer.exists())

    def test_canary_gate_rollback_result_reused_not_duplicated(self):
        run_dir = self.tmp / "canary-run"
        canary = self._canary_script(
            "canary_fail_with_gate_rollback.py",
            f"""
import json, pathlib, sys
rd = pathlib.Path({str(run_dir)!r})
rd.mkdir(parents=True, exist_ok=True)
(rd / "result.json").write_text(json.dumps({{
    "overall": "fail",
    "decision": {{"action": "rollback", "advance": False, "rollback": True}},
    "rollback": {{"attempted": True, "ok": True, "dry_run": True,
                  "command": "sync-acp-remote-rollback", "exit_code": 0,
                  "reason": "rollback dry-run ok"}}
}}))
sys.exit(1)
""")
        rc, data, out, err = self._run_atomic(
            canary=canary, extra=["--canary-run-dir", str(run_dir)])
        self.assertEqual(rc, 1, out + err)
        self.assertEqual(data["phase"], "rolled_back")
        self.assertEqual(self._counter(self.rollback_counter), 0)
        self.assertIn("gate_result", " ".join(data["steps"]))
        self.assertEqual(data["rollback"]["command"], "sync-acp-remote-rollback")

    def test_dry_run_writes_no_state(self):
        rc, data, out, err = self._run(
            "run", "--manifest", str(self.target), "--observe-dir", str(self.live_obs),
            "--state", str(self.state), "--dry-run", "--dry-run")
        self.assertEqual(rc, 0, out + err)
        self.assertEqual(data["status"], "DRY_RUN")
        self.assertFalse(self.state.exists())
        self.assertEqual(self._counter(self.apply_counter), 0)

    def test_rollback_subcommand_dry_run_cli(self):
        proc = subprocess.run([
            sys.executable, str(ATOMIC), "rollback", "--rollback-cmd",
            f"{shlex.quote(sys.executable)} {shlex.quote(str(self.rollback))}",
            "--dry-run", "--release-id", "rel-test", "--json",
        ], capture_output=True, text=True, env=self.env, timeout=30)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        out = json.loads(proc.stdout)
        self.assertEqual(out["status"], "PASS")
        self.assertTrue(out["rollback"]["dry_run"])
        payload = json.loads((self.tmp / "rollback-result.json").read_text())
        self.assertTrue(payload["request"]["dry_run"])

    def test_real_canary_gate_integration_pass_and_fail_reuse_gate_rollback(self):
        """Wire atomic run to the real deploy_canary_gate.py CLI fixture."""
        spec = importlib.util.spec_from_file_location(
            "gate_fixture", HERE / "test_canary_gate_rollback_dryrun.py")
        gate_mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(gate_mod)
        fixture = gate_mod.CanaryRollbackDryRunFixture(
            "test_normal_fixture_passes_all_four_probes")
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        obs = fixture.tmp / "atomic-obs"
        self._make_obs(obs, "gate")
        manifest = fixture.tmp / "atomic-manifest.json"
        self._build_manifest(obs, "rel-gate", manifest)
        env = os.environ.copy()
        env["FAKE_DOCKER_ROOT"] = str(fixture.fake_root)
        env["BRIDGE_MODE"] = "prod"
        env["TMPDIR"] = str(fixture.tmp)

        def run_gate(mode: str, state: Path, pointer: Path):
            args = [
                "run", "--manifest", str(manifest), "--observe-dir", str(obs),
                "--state", str(state), "--baseline", str(manifest),
                "--apply-cmd", "true", "--canary-script", str(HERE / "deploy_canary_gate.py"),
                "--rollback-manifest", str(fixture.manifest), "--rollback-dry-run",
                "--known-good-pointer", str(pointer), "--canary-timeout", "60",
            ]
            for arg in fixture._cli_args(mode):
                args.append("--canary-arg=" + arg)
            return self._run(*args, env=env)

        rc, data, out, err = run_gate("good", fixture.tmp / "atomic-good-state.json",
                                      fixture.tmp / "atomic-good-pointer.json")
        self.assertEqual(rc, 0, out + err)
        self.assertEqual(data["phase"], "done")
        self.assertEqual(data["canary"]["status"], "PASS")
        self.assertEqual(data["canary"]["gate_overall"], "pass")
        self.assertFalse(data["canary"]["gate_rollback"]["attempted"])

        rc, data, out, err = run_gate("bad", fixture.tmp / "atomic-bad-state.json",
                                      fixture.tmp / "atomic-bad-pointer.json")
        self.assertEqual(rc, 1, out + err)
        self.assertEqual(data["phase"], "rolled_back")
        self.assertEqual(data["canary"]["status"], "FAIL")
        self.assertEqual(data["canary"]["gate_overall"], "fail")
        self.assertTrue(data["rollback"]["attempted"])
        self.assertTrue(data["rollback"]["dry_run"])
        self.assertEqual(data["rollback"]["command"], "sync-acp-remote-rollback")
        self.assertIn("gate_result", " ".join(data["steps"]))
        self.assertFalse((fixture.tmp / "atomic-bad-pointer.json").exists())

    def test_db_snapshot_restores_before_rollback_hook(self):
        db = self.tmp / "bridge.db"
        conn = sqlite3.connect(db)
        conn.execute("PRAGMA journal_mode=WAL")
        conn.execute("PRAGMA wal_autocheckpoint=0")
        conn.execute(
            "CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY, name TEXT, "
            "checksum TEXT, applied_at INTEGER, applied_by TEXT)"
        )
        conn.execute("INSERT INTO schema_migrations VALUES(8, 'v8', 'sum8', 1, 'fixture')")
        conn.execute("CREATE TABLE fixture_marker(value TEXT)")
        conn.execute("INSERT INTO fixture_marker VALUES('old-v8')")
        conn.commit()
        conn.close()
        snap = self.tmp / "bridge.db.snapshot"
        rollback_saw = self.tmp / "rollback-saw-db.txt"
        rollback_db = write_exec(self.tmp / "rollback_db.py", f"""
import pathlib, sqlite3, sys
c = sqlite3.connect({str(db)!r})
v = c.execute("SELECT MAX(version) FROM schema_migrations").fetchone()[0]
tables = [r[0] for r in c.execute("SELECT name FROM sqlite_master WHERE type='table'")]
c.close()
if v != 8 or "v10_only" in tables:
    print(f"DB_NOT_RESTORED version={{v}}", file=sys.stderr)
    sys.exit(9)
pathlib.Path({str(rollback_saw)!r}).write_text(str(v))
print("ROLLBACK_OK")
""")
        apply_v10 = write_exec(self.tmp / "apply_v10.py", f"""
import sqlite3, sys
c = sqlite3.connect({str(db)!r})
c.execute("INSERT INTO schema_migrations VALUES(10, 'v10', 'sum10', 2, 'beta')")
c.execute("CREATE TABLE v10_only(x TEXT)")
c.commit()
c.close()
print("migrated v10 then failed", file=sys.stderr)
sys.exit(1)
""")
        rc, data, out, err = self._run_atomic(
            extra=[
                "--db-path", str(db), "--db-snapshot", str(snap),
                "--rollback-cmd", f"{shlex.quote(sys.executable)} {shlex.quote(str(rollback_db))}",
            ],
            apply_cmd=f"{shlex.quote(sys.executable)} {shlex.quote(str(apply_v10))}",
            rollback_dry_run=False,
        )
        self.assertEqual(rc, 1, out + err)
        self.assertEqual(data["phase"], "rolled_back")
        self.assertTrue(data["rollback"]["ok"], out + err)
        self.assertEqual(data["rollback"]["db_restore"]["restored_schema_version"], 8)
        self.assertEqual(rollback_saw.read_text(), "8")
        point = data["rollback_point"]
        ctx = point["db_snapshot"]["manifest_context"]
        self.assertEqual(set(ctx["components"]), set(COMPONENTS))
        self.assertEqual(ctx["known_good"], "rel-old")
        self.assertEqual(point["db_snapshot"]["schema_version"], 8)
        self.assertTrue(snap.exists())
        self.assertFalse(self.pointer.exists())
        conn = sqlite3.connect(db)
        try:
            self.assertEqual(conn.execute("SELECT MAX(version) FROM schema_migrations").fetchone()[0], 8)
            self.assertEqual(conn.execute("SELECT value FROM fixture_marker").fetchall(), [("old-v8",)])
            self.assertIsNone(
                conn.execute("SELECT name FROM sqlite_master WHERE name='v10_only'").fetchone()
            )
        finally:
            conn.close()

    def test_validate_target_schema_optional_pins(self):
        spec = importlib.util.spec_from_file_location("deploy_atomic_schema", ATOMIC)
        atomic = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(atomic)
        obs = self.tmp / "pins-obs"
        self._make_obs(obs, "pins")
        base = DM.build_manifest(
            "rel-schema-pins", observe_dir=str(obs), env={"BRIDGE_MODE": "prod"},
            which=lambda _n: None)
        state, reasons = atomic.validate_target_schema(base)
        self.assertEqual(state, atomic.PASS, reasons)
        pinned = dict(base)
        pinned["pins"] = {
            name: {"probe": "file", "source": str(obs / name)}
            for name in COMPONENTS
        }
        state, reasons = atomic.validate_target_schema(pinned)
        self.assertEqual(state, atomic.PASS, reasons)
        bad = dict(pinned)
        bad["pins"] = {"local_bin": {"probe": "docker-image", "source": "x"}}
        state, reasons = atomic.validate_target_schema(bad)
        self.assertEqual(state, atomic.FAIL)
        self.assertTrue(any("docker-image" in r for r in reasons))
        extra = dict(pinned)
        extra["pins"] = {"local_bin": {"probe": "file", "source": "/x", "value": "ghp_FAKE_SECRET_SCHEMA_123456"}}
        state, _ = atomic.validate_target_schema(extra)
        self.assertEqual(state, atomic.FAIL)


if __name__ == "__main__":
    unittest.main(verbosity=2)
