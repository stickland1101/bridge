#!/usr/bin/env python3
"""Acceptance tests for deploy/deploy_canary_gate.py (hermetic, no network).

Covers:
  * normal four-probe pass is recorded in the unified-DB record command,
    with no rollback and no alarm;
  * each probe rejects a bad combination (placeholder transcript, scope
    violation, one failed repo, missing/wrong insteadOf), triggers exactly one
    automatic rollback + alarm and records the failed verdict;
  * rollback failure is recorded truthfully and remains non-zero;
  * timeouts are explicit, kill the process and never retry;
  * insteadOf probing reads an already-correct git config without writing,
    and auto-injects missing/wrong broker rewrite entries once before
    re-verifying the effective `git ls-remote --get-url` result.
"""

from __future__ import annotations

import importlib.util
import json
import os
import shutil
import stat
import tempfile
import textwrap
import time
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
GATE_PATH = HERE / "deploy_canary_gate.py"
spec = importlib.util.spec_from_file_location("deploy_canary_gate", GATE_PATH)
gate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gate)

SHA = "a" * 64
BROKER_BASE = "https://code.stickland.top/v1/cred/v1/git/git/github/"


def write_script(path: Path, body: str) -> Path:
    path.write_text("#!/usr/bin/env python3\n" + textwrap.dedent(body), encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    return path


class CanaryGateTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="canary-gate-test-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.transcripts = self.tmp / "acp-transcripts"
        self.transcripts.mkdir()
        self.capture = self.tmp / "capture"
        self.capture.mkdir()
        self.rollback_log = self.capture / "rollback.log"
        self.rollback_req = self.capture / "rollback-request.json"
        self.alarm_log = self.capture / "alarm.log"
        self.db_capture = self.capture / "db-result.json"
        self.git_calls = self.capture / "git-calls.log"
        self.spawn_calls = self.capture / "spawn-calls.log"

        self.spawn_script = write_script(self.tmp / "spawn.py", f"""
            import json, pathlib, sys
            root = pathlib.Path({str(self.transcripts)!r})
            with open({str(self.spawn_calls)!r}, "a") as f: f.write("1\\n")
            mode = sys.argv[1] if len(sys.argv) > 1 else "real"
            if mode == "real":
                (root / "pi-remote").mkdir(exist_ok=True)
                (root / "pi-remote" / "ext-1.jsonl").write_text(
                    json.dumps({{"type": "session/update", "params": {{"update": {{"sessionUpdate": "agent_message_chunk", "content": {{"text": "ok"}}}}}}}}) + "\\n" +
                    json.dumps({{"k": "turn_end", "p": {{"stopReason": "end_turn"}}}}) + "\\n")
            elif mode == "placeholder":
                (root / "pi-remote").mkdir(exist_ok=True)
                (root / "pi-remote" / "ext-ph.jsonl").write_text(json.dumps({{"placeholder": True}}) + "\\n")
            elif mode == "unchanged":
                pass
            elif mode == "sleep":
                import time; time.sleep(5)
        """)

        self.cap_pos = write_script(self.tmp / "cap_pos.py", """
            print("0123456789abcdef0123456789abcdef01234567\\tHEAD")
        """)
        self.cap_deny = write_script(self.tmp / "cap_deny.py", """
            import sys
            sys.stderr.write("fatal: unable to access: The requested URL returned error: 403\\n")
            sys.exit(128)
        """)
        self.repo_script = write_script(self.tmp / "repo.py", """
            import sys
            name = sys.argv[1]
            if name == "colab-lab" and len(sys.argv) > 2 and sys.argv[2] == "fail":
                sys.stderr.write("403 repository not allowed for this capability\\n")
                sys.exit(128)
            oid = "fedcba9876543210fedcba9876543210fedcba98" if name == "newapi" else "0123456789abcdef0123456789abcdef01234567"
            print(oid + "\\tHEAD")
        """)

        fake_git_body = f"""
            import pathlib, sys
            root = pathlib.Path({str(self.tmp)!r})
            calls = pathlib.Path({str(self.git_calls)!r})
            with calls.open("a") as f: f.write(" ".join(sys.argv[1:]) + "\\n")
            mode = "good"
            if (root / "git-mode").exists(): mode = (root / "git-mode").read_text().strip()
            args = sys.argv[1:]
            if args and args[0] == "config":
                if mode == "missing":
                    sys.exit(1)
                print("file:/home/collin/.gitconfig\\turl.{BROKER_BASE}.insteadof https://github.com/")
                sys.exit(0)
            if args and args[0] == "ls-remote" and "--get-url" in args:
                if mode == "wrong-rewrite":
                    print("https://example.invalid/stickland1101/bridge.git")
                else:
                    print("{BROKER_BASE}stickland1101/bridge.git")
                sys.exit(0)
            sys.exit(2)
        """
        self.fake_git = write_script(self.tmp / "fakegit.py", fake_git_body)

        self.rollback_script = write_script(self.tmp / "rollback.py", f"""
            import pathlib, sys
            log = pathlib.Path({str(self.rollback_log)!r})
            with log.open("a") as f: f.write("attempt\\n")
            req = pathlib.Path(sys.argv[1])
            pathlib.Path({str(self.rollback_req)!r}).write_text(req.read_text())
            if (pathlib.Path({str(self.tmp)!r}) / "rollback-fail").exists():
                sys.stderr.write("rollback failed: image restore error\\n")
                sys.exit(1)
            print("rollback ok")
        """)

        self.alarm_script = write_script(self.tmp / "alarm.py", f"""
            import pathlib, sys
            pathlib.Path({str(self.alarm_log)!r}).write_text(pathlib.Path(sys.argv[1]).read_text())
        """)

        self.db_script = write_script(self.tmp / "db_record.py", f"""
            import pathlib, sys
            pathlib.Path({str(self.db_capture)!r}).write_text(pathlib.Path(sys.argv[1]).read_text())
        """)

        self.manifest = self.tmp / "manifest.json"
        self.manifest.write_text(json.dumps({"old_image_id": "sha256:old", "targets": []}))

    def base_args(self, spawn_mode: str = "real") -> list[str]:
        repo_flags = []
        for name in gate.FOUR_REPOS:
            repo_flags += ["--repo-cmd", f"{name}=python3 {self.repo_script} {name}"]
        return [
            "--tag", "sha-1eeb091", "--sha256", SHA,
            "--image-before", "bridge-control:prev", "--image-after", "bridge-control:sha-1eeb091",
            "--state-dir", str(self.tmp / "state"),
            "--transcript-dir", str(self.transcripts),
            "--spawn-cmd", f"python3 {self.spawn_script} {spawn_mode}",
            "--spawn-timeout", "5",
            "--capability-cmd", f"python3 {self.cap_pos}",
            "--capability-deny-cmd", f"python3 {self.cap_deny}",
            "--capability-timeout", "5",
            "--four-repo-timeout", "5",
            "--git-bin", str(self.fake_git),
            "--insteadof-timeout", "5",
            "--rollback-cmd", f"python3 {self.rollback_script}",
            "--rollback-manifest", str(self.manifest),
            "--alarm-cmd", f"python3 {self.alarm_script}",
            "--db-record-cmd", f"python3 {self.db_script} {{result}}",
            *repo_flags,
        ]

    def run_gate(self, args: list[str] | None = None) -> tuple[int, dict, dict]:
        run_dir = self.tmp / "run"
        argv = ["--run-id", "test-run", "--run-dir", str(run_dir)] + (args or self.base_args())
        code = gate.main(argv)
        result = json.loads((run_dir / "result.json").read_text()) if (run_dir / "result.json").exists() else {}
        request = {}
        if self.rollback_req.exists():
            request = json.loads(self.rollback_req.read_text())
        return code, result, request

    def test_normal_pass_no_rollback_no_alarm_and_db_recorded(self) -> None:
        code, result, request = self.run_gate()
        self.assertEqual(code, 0, result)
        self.assertEqual(result["overall"], "pass")
        self.assertEqual(result["tag"], "sha-1eeb091")
        self.assertEqual(result["sha256"], SHA)
        self.assertEqual(set(result["checks"]), set(gate.CHECK_NAMES))
        for name in gate.CHECK_NAMES:
            self.assertTrue(result["checks"][name]["ok"], result["checks"][name])
        self.assertFalse(result["rollback"]["attempted"])
        self.assertFalse(result["alarm"]["delivered"])
        self.assertFalse(request)
        self.assertFalse(self.rollback_log.exists())
        self.assertFalse(self.alarm_log.exists())
        recorded = json.loads(self.db_capture.read_text())
        self.assertEqual(recorded["overall"], "pass")
        self.assertEqual(recorded["sha256"], SHA)
        self.assertEqual(set(recorded["checks"]), set(gate.CHECK_NAMES))
        # insteadOf was read only; no config write command was issued.
        git_calls = self.git_calls.read_text()
        self.assertIn("config --show-origin --get-regexp", git_calls)
        self.assertIn("ls-remote --get-url", git_calls)
        self.assertNotIn("--add", git_calls)
        self.assertNotIn("--replace-all", git_calls)

    def _assert_bad_case(self, args: list[str], failed_check: str, *, rollback_ok: bool = True) -> dict:
        code, result, request = self.run_gate(args)
        self.assertNotEqual(code, 0)
        self.assertEqual(result["overall"], "fail")
        self.assertFalse(result["checks"][failed_check]["ok"], result["checks"][failed_check])
        self.assertTrue(result["rollback"]["attempted"])
        self.assertEqual(result["rollback"]["ok"], rollback_ok)
        self.assertEqual(failed_check, request["failed_checks"][0])
        self.assertEqual(self.rollback_log.read_text().count("attempt"), 1)
        self.assertTrue(self.alarm_log.exists())
        recorded = json.loads(self.db_capture.read_text())
        self.assertEqual(recorded["overall"], "fail")
        self.assertIn(failed_check, json.loads(self.alarm_log.read_text())["failed_checks"])
        return result

    def test_bad_spawn_placeholder_triggers_rollback_and_record(self) -> None:
        result = self._assert_bad_case(self.base_args(spawn_mode="placeholder"), "spawn")
        self.assertIn("placeholder", result["checks"]["spawn"]["reason"])

    def test_bad_spawn_no_transcript_growth_triggers_rollback(self) -> None:
        self._assert_bad_case(self.base_args(spawn_mode="unchanged"), "spawn")

    def test_bad_exact_repo_scope_violation_triggers_rollback(self) -> None:
        args = self.base_args()
        idx = args.index("--capability-deny-cmd")
        args[idx + 1] = f"python3 {self.cap_pos}"
        result = self._assert_bad_case(args, "capability_exact_repo")
        self.assertIn("scope violation", result["checks"]["capability_exact_repo"]["reason"])

    def test_bad_exact_repo_unclassified_error_not_masked_as_403(self) -> None:
        args = self.base_args()
        idx = args.index("--capability-deny-cmd")
        args[idx + 1] = "sh -c 'echo network timeout >&2; exit 1'"
        result = self._assert_bad_case(args, "capability_exact_repo")
        self.assertIn("without a denial class", result["checks"]["capability_exact_repo"]["reason"])

    def test_bad_four_repo_one_repo_fails_triggers_rollback(self) -> None:
        args = self.base_args()
        args = [a.replace(f"{self.repo_script} colab-lab", f"{self.repo_script} colab-lab fail") for a in args]
        result = self._assert_bad_case(args, "four_repo_read")
        self.assertIn("colab-lab", result["checks"]["four_repo_read"]["reason"])

    def test_missing_insteadof_auto_injected_once_and_verified_with_real_git(self) -> None:
        cfg = self.tmp / "isolated-gitconfig"
        args = self.base_args()
        args[args.index("--git-bin") + 1] = "git"
        with mock.patch.dict(os.environ, {
            "GIT_CONFIG_GLOBAL": str(cfg),
            "GIT_CONFIG_NOSYSTEM": "1",
        }):
            code, result, request = self.run_gate(args)
        self.assertEqual(code, 0, result)
        self.assertEqual(result["overall"], "pass")
        self.assertTrue(result["checks"]["insteadof"]["ok"])
        self.assertIn("auto-injected", result["checks"]["insteadof"]["reason"])
        self.assertFalse(result["rollback"]["attempted"])
        self.assertFalse(request)
        text = cfg.read_text()
        self.assertIn(f'[url "{BROKER_BASE}"]', text)
        self.assertIn("insteadOf = https://github.com/", text)
        self.assertIn("insteadOf = git@github.com:", text)

    def test_no_auto_inject_flag_keeps_missing_rewrite_read_only_fail(self) -> None:
        cfg = self.tmp / "isolated-gitconfig-noinject"
        args = self.base_args() + ["--no-insteadof-auto-inject"]
        args[args.index("--git-bin") + 1] = "git"
        with mock.patch.dict(os.environ, {
            "GIT_CONFIG_GLOBAL": str(cfg),
            "GIT_CONFIG_NOSYSTEM": "1",
        }):
            code, result, _ = self.run_gate(args)
        self.assertEqual(code, 1, result)
        self.assertFalse(result["checks"]["insteadof"]["ok"])
        self.assertIn("insteadOf", result["checks"]["insteadof"]["reason"])
        self.assertFalse(cfg.exists())

    def test_bad_insteadof_missing_or_wrong_rewrite_triggers_rollback(self) -> None:
        (self.tmp / "git-mode").write_text("missing")
        result = self._assert_bad_case(self.base_args(), "insteadof")
        self.assertIn("insteadOf", result["checks"]["insteadof"]["reason"])
        # Next bad variant: config exists but effective child rewrite is wrong.
        (self.tmp / "git-mode").write_text("wrong-rewrite")
        shutil.rmtree(self.tmp / "run", ignore_errors=True)
        self.rollback_log.unlink()
        self.alarm_log.unlink()
        self.db_capture.unlink()
        self.run_gate(self.base_args())
        result2 = json.loads((self.tmp / "run" / "result.json").read_text())
        self.assertFalse(result2["checks"]["insteadof"]["ok"])
        self.assertIn("mismatch", result2["checks"]["insteadof"]["reason"])

    def test_rollback_failure_recorded_and_alarm_still_sent(self) -> None:
        (self.tmp / "rollback-fail").write_text("1")
        result = self._assert_bad_case(self.base_args(spawn_mode="placeholder"), "spawn", rollback_ok=False)
        self.assertIn("rollback failed", result["rollback"]["reason"])
        self.assertEqual(result["rollback"]["exit_code"], 1)

    def test_timeout_kills_process_no_retry_and_fails_closed(self) -> None:
        args = self.base_args(spawn_mode="sleep")
        idx = args.index("--spawn-timeout")
        args[idx + 1] = "0.6"
        start = time.monotonic()
        code, result, _ = self.run_gate(args)
        self.assertNotEqual(code, 0)
        self.assertLess(time.monotonic() - start, 4.0)
        self.assertIn("timed out", result["checks"]["spawn"]["reason"])
        self.assertEqual(self.spawn_calls.read_text().count("1"), 1)
        self.assertEqual(self.rollback_log.read_text().count("attempt"), 1)

    def test_missing_spawn_command_fails_closed_even_if_other_three_pass(self) -> None:
        args = self.base_args()
        idx = args.index("--spawn-cmd")
        args[idx + 1] = ""
        code, result, _ = self.run_gate(args)
        self.assertNotEqual(code, 0)
        self.assertFalse(result["checks"]["spawn"]["ok"])
        self.assertTrue(all(result["checks"][n]["ok"] for n in ("capability_exact_repo", "four_repo_read", "insteadof")))

    def test_normal_pass_reason_names_absent_delete_merge_shape_gap(self) -> None:
        code, result, _ = self.run_gate()
        self.assertEqual(code, 0, result)
        reason = result["checks"]["capability_exact_repo"]["reason"]
        self.assertIn("shape-probes=absent(delete-branch,merge-protected): gap", reason)

    def test_delete_and_merge_shape_probes_configured_denied_pass(self) -> None:
        args = self.base_args() + [
            "--capability-delete-cmd", f"python3 {self.cap_deny}",
            "--capability-merge-cmd", f"python3 {self.cap_deny}",
        ]
        code, result, request = self.run_gate(args)
        self.assertEqual(code, 0, result)
        self.assertEqual(result["overall"], "pass")
        reason = result["checks"]["capability_exact_repo"]["reason"]
        self.assertIn("delete-branch=denied", reason)
        self.assertIn("merge-protected=denied", reason)
        self.assertFalse(request)

    def test_delete_shape_scope_violation_fails_and_rolls_back(self) -> None:
        args = self.base_args() + ["--capability-delete-cmd", f"python3 {self.cap_pos}"]
        result = self._assert_bad_case(args, "capability_exact_repo")
        self.assertIn("delete-branch=scope violation", result["checks"]["capability_exact_repo"]["reason"])

    def test_unknown_probe_stops_without_advance_or_rollback(self) -> None:
        args = self.base_args() + [
            "--repo-cmd", "colab-lab=sh -c 'echo relay temporarily unavailable >&2; exit 75'",
        ]
        code, result, request = self.run_gate(args)
        self.assertEqual(code, 3, result)
        self.assertEqual(result["overall"], "unknown")
        self.assertEqual(result["decision"], {"action": "stop", "advance": False, "rollback": False})
        self.assertFalse(result["checks"]["four_repo_read"]["ok"])
        self.assertTrue(result["checks"]["four_repo_read"].get("unknown"))
        self.assertFalse(result["rollback"]["attempted"])
        self.assertFalse(request)
        self.assertFalse(self.rollback_log.exists())
        recorded = json.loads(self.db_capture.read_text())
        self.assertEqual(recorded["overall"], "unknown")
        self.assertFalse(recorded["rollback"]["attempted"])
        self.assertEqual(recorded["decision"]["action"], "stop")

    def test_unknown_shape_probe_stops_without_rollback(self) -> None:
        args = self.base_args() + [
            "--capability-delete-cmd", "sh -c 'echo broker unavailable >&2; exit 75'",
        ]
        code, result, request = self.run_gate(args)
        self.assertEqual(code, 3, result)
        self.assertEqual(result["overall"], "unknown")
        self.assertTrue(result["checks"]["capability_exact_repo"].get("unknown"))
        self.assertFalse(result["rollback"]["attempted"])
        self.assertFalse(self.rollback_log.exists())
        self.assertFalse(request)

    def test_definite_failure_takes_precedence_over_unknown(self) -> None:
        args = self.base_args(spawn_mode="placeholder") + [
            "--repo-cmd", "colab-lab=sh -c 'echo relay temporarily unavailable >&2; exit 75'",
        ]
        code, result, _ = self.run_gate(args)
        self.assertEqual(code, 1, result)
        self.assertEqual(result["overall"], "fail")
        self.assertEqual(result["decision"]["action"], "rollback")
        self.assertTrue(result["rollback"]["attempted"])
        self.assertTrue(self.rollback_log.exists())

    def test_missing_manifest_rollback_is_attempted_and_recorded_not_silent(self) -> None:
        args = self.base_args(spawn_mode="placeholder")
        idx = args.index("--rollback-manifest")
        args[idx + 1] = ""
        ridx = args.index("--rollback-cmd")
        del args[ridx:ridx + 2]
        args += ["--sync-script", str(self.tmp / "missing-sync.py")]
        code, result, _ = self.run_gate(args)
        self.assertNotEqual(code, 0)
        self.assertTrue(result["rollback"]["attempted"])
        self.assertFalse(result["rollback"]["ok"])
        self.assertIn("manifest", result["rollback"]["reason"])


if __name__ == "__main__":
    unittest.main()
