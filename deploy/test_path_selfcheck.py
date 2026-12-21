#!/usr/bin/python3
"""Tests for deploy/path-selfcheck.py (G-path lightweight probe).

Run: python3 deploy/test_path_selfcheck.py

Coverage:
  - healthy fixture: real gitconfig rewrite read, helper binary present,
    read-only ls-remote against a local bare repo, lane_notify probe command;
  - FAIL_TO_PASS fixtures: missing gitconfig, bad/missing rewrite, missing
    helper, unreachable/empty target repo must never be PASS (missing != 0);
  - UNKNOWN is never promoted to PASS (unprobed lane_notify);
  - classification distinguishes model 503 from a broken git path;
  - no credential values are echoed.
"""
import http.server
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "path-selfcheck.py"
BROKER_URL = "https://code.stickland.top/v1/cred"
BROKER_PREFIX = BROKER_URL + "/v1/git/git/github/"
HELPER_NAME = "fake-cred-git-helper"


def _git(args, env=None, cwd=None):
    merged = os.environ.copy()
    merged.update({"GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0"})
    if env:
        merged.update(env)
    return subprocess.run(
        ["git"] + list(args), cwd=cwd, env=merged,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=True)


class Fixture:
    def __init__(self, root):
        self.root = Path(root)
        self.home = self.root / "home"
        self.bin = self.root / "bin"
        self.home.mkdir()
        self.bin.mkdir()
        self.gitconfig = self.home / ".gitconfig"
        self.helper = self.bin / HELPER_NAME
        self.helper.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        self.helper.chmod(0o755)
        self.write_config(
            "[credential]\n"
            "\thelper = !%s\n"
            '[url "%s"]\n'
            "\tinsteadOf = https://github.com/\n"
            '[url "%s"]\n'
            "\tinsteadOf = git@github.com:\n" % (
                HELPER_NAME, BROKER_PREFIX, BROKER_PREFIX))
        self.repo = self._make_bare_repo()
        self.ledger = self.home / ".local" / "state" / "bridge" / "dispatches.jsonl"
        self.ledger.parent.mkdir(parents=True)
        self.ledger.write_text(json.dumps({
            "kind": "started", "trace": "trace-test",
            "ts_ms": int(time.time() * 1000) - 5000,
            "agent": "pi", "external_id": "s-test",
        }) + "\n", encoding="utf-8")
        self.transcript_root = self.root / "acp-transcripts" / "pi-remote"
        self.transcript_root.mkdir(parents=True)
        self.transcript = self.transcript_root / "s-test.jsonl"
        self.transcript.write_text('{"type":"turn_end"}\n' * 20, encoding="utf-8")
        self.transcript_state = self.home / ".local" / "state" / "bridge" / "path-selfcheck-transcript.json"
        self.transcript_state.write_text(json.dumps({
            "v": 1, "root": str(self.transcript_root),
            "latest": str(self.transcript), "size": self.transcript.stat().st_size - 10,
            "mtime_ns": self.transcript.stat().st_mtime_ns,
            "ts": int(time.time()) - 60,
        }), encoding="utf-8")

    def write_config(self, text):
        self.gitconfig.write_text(text, encoding="utf-8")

    def _make_bare_repo(self):
        src = self.root / "src"
        bare = self.root / "target.git"
        _git(["init", "-q", str(src)])
        _git(["-C", str(src), "-c", "user.name=test",
              "-c", "user.email=test@example.com",
              "commit", "--allow-empty", "-m", "init"])
        _git(["clone", "-q", "--bare", str(src), str(bare)])
        return bare

    def env(self):
        env = os.environ.copy()
        env["HOME"] = str(self.home)
        env["PATH"] = str(self.bin) + os.pathsep + env.get("PATH", "")
        env.pop("GIT_CONFIG_GLOBAL", None)
        for key in list(env):
            if key.startswith("BRIDGE_CRED_") or key.startswith("PATH_SELFCHECK_"):
                env.pop(key, None)
        now = int(time.time())
        env.update({
            "BRIDGE_CRED_URL": BROKER_URL,
            "BRIDGE_CRED_TOKEN": "cbt_" + "A" * 44,
            "BRIDGE_CRED_EXPIRES": time.strftime(
                "%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + 3600)),
            "BRIDGE_CRED_MAX_EXPIRES": time.strftime(
                "%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + 7200)),
            "BRIDGE_CRED_ID": "fixture-cred",
            "BRIDGE_CRED_LANE": "fixture-lane",
            "BRIDGE_CRED_LEASE": "fixture-lease",
            "BRIDGE_TRACE_ID": "trace-test",
            "BRIDGE_DISPATCH_LEDGER": str(self.ledger),
            "PATH_SELFCHECK_TRANSCRIPT_ROOT": str(self.transcript_root),
            "PATH_SELFCHECK_TRANSCRIPT_STATE": str(self.transcript_state),
        })
        return env


def run_probe(fx, extra_args=None, env_extra=None):
    cmd = [sys.executable, str(SCRIPT), "--json",
           "--gitconfig", str(fx.gitconfig),
           "--repo", str(fx.repo)]
    if extra_args:
        cmd.extend(extra_args)
    env = fx.env()
    if env_extra:
        env.update(env_extra)
    proc = subprocess.run(cmd, env=env, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True, timeout=30)
    try:
        data = json.loads(proc.stdout)
    except Exception as exc:
        raise AssertionError(
            "probe did not emit JSON (rc=%s): %r stderr=%r" %
            (proc.returncode, proc.stdout, proc.stderr)) from exc
    return proc, data


class Model503Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(503)
        self.end_headers()
        self.wfile.write(b"upstream model overloaded")

    def log_message(self, *args):
        pass


class PathSelfCheckTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="path-selfcheck-test-")
        self.fx = Fixture(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def test_schema_v2_and_transcript_growth(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertEqual(proc.returncode, 0, data)
        self.assertEqual(data["schema"], "path-selfcheck/v2", data)
        self.assertEqual(data["checks"]["spawn_evidence"]["status"], "PASS", data)
        self.assertEqual(data["checks"]["transcript_growth"]["status"], "PASS", data)
        self.assertGreater(data["checks"]["transcript_growth"]["evidence"]["delta_bytes"], 0)
        self.assertNotIn("cbt_", json.dumps(data))

    def test_transcript_no_growth_is_unknown_not_pass(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertEqual(proc.returncode, 0, data)
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertEqual(proc.returncode, 2, data)
        self.assertEqual(data["overall"], "UNKNOWN", data)
        self.assertEqual(data["checks"]["transcript_growth"]["status"], "UNKNOWN", data)

    def test_transcript_missing_is_unknown(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"],
            env_extra={"PATH_SELFCHECK_TRANSCRIPT_ROOT": str(self.fx.root / "nope")})
        self.assertEqual(proc.returncode, 2, data)
        self.assertEqual(data["overall"], "UNKNOWN", data)
        self.assertEqual(data["checks"]["transcript_growth"]["status"], "UNKNOWN", data)

    def test_spawn_evidence_requires_external_ledger(self):
        self.fx.ledger.unlink()
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertEqual(proc.returncode, 2, data)
        self.assertEqual(data["overall"], "UNKNOWN", data)
        self.assertEqual(data["checks"]["spawn_evidence"]["status"], "UNKNOWN", data)
        self.assertEqual(data["checks"]["spawn_evidence"]["evidence"]["dispatch"]
                         ["reason"], "ledger_missing")

    def test_spawn_evidence_expired_is_fail(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"],
            env_extra={"BRIDGE_CRED_EXPIRES": "2020-01-01T00:00:00Z",
                       "BRIDGE_CRED_MAX_EXPIRES": "2020-01-01T01:00:00Z"})
        self.assertEqual(proc.returncode, 1, data)
        self.assertEqual(data["overall"], "FAIL", data)
        self.assertEqual(data["checks"]["spawn_evidence"]["status"], "FAIL", data)
        self.assertEqual(data["classification"], "path_broken", data)

    def test_fail_invokes_p0_lane_notify_bridge(self):
        capture = self.fx.root / "p0.json"
        notify = self.fx.root / "notify.sh"
        notify.write_text(
            "#!/bin/sh\n"
            "printf '%s\\n%s\\n' \"$PATH_SELFCHECK_NOTIFY_KIND\" "
            "\"$PATH_SELFCHECK_NOTIFY_PAYLOAD\" > " + str(capture) + "\n",
            encoding="utf-8")
        notify.chmod(0o755)
        self.fx.helper.unlink()
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true",
                      "--p0-notify-cmd", str(notify)])
        self.assertEqual(proc.returncode, 1, data)
        self.assertEqual(data["p0_notify"]["status"], "PASS", data)
        lines = capture.read_text(encoding="utf-8").splitlines()
        self.assertEqual(lines[0], "blocked")
        payload = json.loads(lines[1])
        self.assertEqual(payload["kind"], "blocked")
        self.assertEqual(payload["priority"], "P0")
        self.assertEqual(payload["marker"], "PATH-SELFCHECK-V2-FAIL-P0")
        self.assertIn("cred_helper", payload["failed_checks"])
        self.assertNotIn("cbt_", capture.read_text(encoding="utf-8"))

    def test_repeated_repo_flags_aggregate_verdicts(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true",
                      "--repo", str(self.fx.repo)])
        self.assertEqual(proc.returncode, 0, data)
        ls = data["checks"]["ls_remote"]
        self.assertEqual(ls["status"], "PASS", ls)
        self.assertEqual(ls["evidence"]["repo_count"], 2, ls)
        self.assertIn("repos:", ls["detail"])
        self.assertEqual(len(ls["evidence"]["repos"]), 2)

    def test_timer_wiring_delivered(self):
        timer = HERE / "systemd" / "bridge-path-selfcheck.timer"
        service = HERE / "systemd" / "bridge-path-selfcheck.service"
        self.assertTrue(timer.is_file(), timer)
        self.assertTrue(service.is_file(), service)
        t = timer.read_text(encoding="utf-8")
        svc = service.read_text(encoding="utf-8")
        self.assertIn("OnUnitActiveSec=4h", t)
        self.assertIn("bridge-path-selfcheck.service", t)
        self.assertIn("deploy/path-selfcheck.py", svc)
        self.assertIn("PATH_SELFCHECK_P0_NOTIFY_CMD", svc)

    def test_timer_installer_and_acceptance_delivered(self):
        installer = HERE / "path-selfcheck-timer.sh"
        accept = HERE / "path-selfcheck-timer-accept.sh"
        self.assertTrue(installer.is_file(), installer)
        self.assertTrue(accept.is_file(), accept)
        self.assertTrue(os.access(installer, os.X_OK), installer)
        self.assertTrue(os.access(accept, os.X_OK), accept)
        for script in (installer, accept):
            proc = subprocess.run(["bash", "-n", str(script)],
                                  stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True,
                                  timeout=15)
            self.assertEqual(proc.returncode, 0, (script, proc.stderr))
            proc = subprocess.run([str(script), "--help"],
                                  stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True,
                                  timeout=15)
            self.assertEqual(proc.returncode, 0, (script, proc.stderr))
        proc = subprocess.run(
            [str(installer), "install", "--dry-run"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            timeout=15)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("DRY-RUN install", proc.stdout)
        self.assertIn("enable --now bridge-path-selfcheck.timer", proc.stdout)

        env = dict(os.environ, SYSTEMD_ANALYZE="/bin/true")
        proc = subprocess.run(
            [str(accept), "--sandbox"], env=env,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            timeout=30)
        self.assertEqual(proc.returncode, 0, (proc.stdout, proc.stderr))
        self.assertIn('"accept_verdict":"PASS"', proc.stdout)
        self.assertIn('"accept":"sandbox-rollback-clean"', proc.stdout)
        self.assertIn('"result":"PASS"', proc.stdout)

    def test_healthy_fixture_all_pass(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertEqual(proc.returncode, 0, data)
        self.assertEqual(data["overall"], "PASS", data)
        self.assertEqual(data["classification"], "ok", data)
        for name in ("git_rewrite", "cred_helper", "ls_remote", "lane_notify"):
            self.assertEqual(data["checks"][name]["status"], "PASS",
                             (name, data["checks"][name]))
        self.assertIn("https://github.com/", data["checks"]["git_rewrite"]["detail"])

    def test_missing_gitconfig_is_fail_not_pass(self):
        self.fx.gitconfig.unlink()
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertNotEqual(data["overall"], "PASS", data)
        self.assertEqual(data["checks"]["git_rewrite"]["status"], "FAIL", data)
        self.assertEqual(data["classification"], "path_broken", data)

    def test_bad_rewrite_target_is_fail_not_pass(self):
        self.fx.write_config(
            "[credential]\n"
            "\thelper = !%s\n"
            '[url "https://wrong.example/"]\n'
            "\tinsteadOf = https://github.com/\n" % HELPER_NAME)
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["overall"], "FAIL", data)
        self.assertEqual(data["checks"]["git_rewrite"]["status"], "FAIL", data)
        self.assertEqual(data["classification"], "path_broken", data)

    def test_missing_rewrite_is_fail_not_zero(self):
        self.fx.write_config(
            "[credential]\n"
            "\thelper = !%s\n" % HELPER_NAME)
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertNotEqual(data["overall"], "PASS", data)
        self.assertEqual(data["checks"]["git_rewrite"]["status"], "FAIL", data)
        self.assertEqual(data["classification"], "path_broken", data)

    def test_gitconfig_fixture_not_masked_by_env(self):
        other = self.fx.root / "other.gitconfig"
        other.write_text(
            "[credential]\n"
            "\thelper = !%s\n"
            '[url "%s"]\n'
            "\tinsteadOf = https://github.com/\n" % (HELPER_NAME, BROKER_PREFIX),
            encoding="utf-8")
        self.fx.gitconfig.unlink()
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"],
            env_extra={"GIT_CONFIG_GLOBAL": str(other)})
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["checks"]["git_rewrite"]["status"], "FAIL", data)

    def test_missing_helper_is_fail_not_pass(self):
        self.fx.helper.unlink()
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/true"])
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["checks"]["cred_helper"]["status"], "FAIL", data)
        self.assertEqual(data["classification"], "path_broken", data)

    def test_ls_remote_failure_is_fail_not_pass(self):
        cmd = [sys.executable, str(SCRIPT), "--json",
               "--gitconfig", str(self.fx.gitconfig),
               "--repo", str(self.fx.root / "does-not-exist.git"),
               "--broker-url", BROKER_URL,
               "--lane-notify-cmd", "/bin/true"]
        proc = subprocess.run(cmd, env=self.fx.env(), stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True, timeout=30)
        data = json.loads(proc.stdout)
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["checks"]["ls_remote"]["status"], "FAIL", data)
        self.assertEqual(data["classification"], "path_broken", data)

    def test_lane_notify_unknown_is_not_pass(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL])
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["overall"], "UNKNOWN", data)
        self.assertEqual(data["checks"]["lane_notify"]["status"], "UNKNOWN", data)
        self.assertIn("lane_notify", data["checks"]["lane_notify"]["detail"])

    def test_lane_notify_failing_probe_is_fail(self):
        proc, data = run_probe(
            self.fx, ["--broker-url", BROKER_URL,
                      "--lane-notify-cmd", "/bin/false"])
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["checks"]["lane_notify"]["status"], "FAIL", data)
        self.assertEqual(data["overall"], "FAIL", data)

    def test_model_503_classified_separately(self):
        srv = http.server.HTTPServer(("127.0.0.1", 0), Model503Handler)
        thread = threading.Thread(target=srv.serve_forever, daemon=True)
        thread.start()
        try:
            url = "http://127.0.0.1:%d/v1/chat/completions" % srv.server_port
            proc, data = run_probe(
                self.fx, ["--broker-url", BROKER_URL,
                          "--lane-notify-cmd", "/bin/true",
                          "--model-url", url])
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["checks"]["model"]["status"], "FAIL", data)
        self.assertTrue(data["model_503"], data)
        self.assertEqual(data["classification"], "model_503", data)
        for name in ("git_rewrite", "cred_helper", "ls_remote"):
            self.assertEqual(data["checks"][name]["status"], "PASS", data)

    def test_path_broken_precedes_model_503(self):
        self.fx.write_config(
            "[credential]\n"
            "\thelper = !%s\n"
            '[url "https://wrong.example/"]\n'
            "\tinsteadOf = https://github.com/\n" % HELPER_NAME)
        srv = http.server.HTTPServer(("127.0.0.1", 0), Model503Handler)
        thread = threading.Thread(target=srv.serve_forever, daemon=True)
        thread.start()
        try:
            url = "http://127.0.0.1:%d/v1/chat/completions" % srv.server_port
            proc, data = run_probe(
                self.fx, ["--broker-url", BROKER_URL,
                          "--lane-notify-cmd", "/bin/true",
                          "--model-url", url])
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertNotEqual(proc.returncode, 0, data)
        self.assertEqual(data["checks"]["model"]["status"], "FAIL", data)
        self.assertTrue(data["model_503"], data)
        self.assertEqual(data["classification"], "path_broken", data)


if __name__ == "__main__":
    unittest.main(verbosity=2)
