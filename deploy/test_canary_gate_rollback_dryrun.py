#!/usr/bin/env python3
"""CLI acceptance for canary gate + whole-set rollback dry-run.

Runs the real `deploy/deploy_canary_gate.py` CLI (subprocess) against a
hermetic fixture:
  * normal fixture: all four probes pass -> rc 0, verdict pass, no rollback;
  * bad fixture (placeholder spawn): rc 1, verdict fail, one rollback dry-run
    through the real `deploy/sync-acp-remote-from-image.py --rollback --dry-run`
    validating image ID + all acp-remote cache binary backups, without changing
    the cache binaries or the image tag; alarm + DB record are captured.
"""
from __future__ import annotations

import hashlib
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parent
GATE = HERE / "deploy_canary_gate.py"
SYNC = HERE / "sync-acp-remote-from-image.py"
SHA = "b" * 64
BROKER_BASE = "https://code.stickland.top/v1/cred/v1/git/git/github/"

FAKE_DOCKER = r'''#!/usr/bin/env python3
import json, os, shutil, sys
from pathlib import Path

root = Path(os.environ["FAKE_DOCKER_ROOT"])
state_path = root / "state.json"
log_path = root / "docker.log"

def load():
    return json.loads(state_path.read_text())

def save(state):
    state_path.write_text(json.dumps(state))

def resolve(state, ref):
    if ref in state["refs"]:
        return state["refs"][ref]
    if ref in state["images"]:
        return ref
    raise SystemExit("no such image: " + ref)

argv = sys.argv[1:]
with log_path.open("a") as f:
    f.write(" ".join(argv) + "\n")
state = load()
if argv[:2] == ["image", "inspect"]:
    try:
        print(resolve(state, argv[-1]))
    except SystemExit as exc:
        print(str(exc), file=sys.stderr)
        sys.exit(1)
elif argv[:1] == ["create"]:
    image = resolve(state, argv[1])
    cid = "fakecid%d" % (len(state["containers"]) + 1)
    state["containers"][cid] = image
    save(state)
    print(cid)
elif argv[:1] == ["cp"]:
    src, dst = argv[1], argv[2]
    cid, _, inner = src.partition(":")
    image = state["containers"][cid]
    if inner != "/usr/local/bin/acp-remote":
        raise SystemExit("unexpected cp source: " + inner)
    src_file = root / "images" / image.replace(":", "_") / "acp-remote"
    dst_dir = Path(dst)
    dst_file = dst_dir / "acp-remote" if dst_dir.is_dir() else dst_dir
    shutil.copy2(src_file, dst_file)
elif argv[:1] == ["rm"]:
    state["containers"].pop(argv[-1], None)
    save(state)
elif argv[:1] == ["tag"]:
    image = resolve(state, argv[1])
    state["refs"][argv[2]] = image
    save(state)
else:
    print("unsupported fake docker argv: " + " ".join(argv), file=sys.stderr)
    sys.exit(2)
'''


def shell_binary(tag: str) -> bytes:
    return (
        "#!/bin/sh\n"
        "if [ \"$1\" = \"--help\" ]; then echo \"Usage of acp-remote (%s)\"; exit 0; fi\n"
        "echo %s\n" % (tag, tag)
    ).encode()


def write_script(path: Path, body: str) -> Path:
    path.write_text("#!/usr/bin/env python3\n" + textwrap.dedent(body), encoding="utf-8")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    return path


class CanaryRollbackDryRunFixture(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="canary-rollback-fixture-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.transcripts = self.tmp / "transcripts"
        self.transcripts.mkdir()
        self.capture = self.tmp / "capture"
        self.capture.mkdir()
        self.old_bin = shell_binary("old")
        self.new_bin = shell_binary("new")
        self.image_ref = "bridge-control:fixture"
        self.old_id = "sha256:" + "1" * 64
        self.new_id = "sha256:" + "2" * 64
        self.fake_root = self.tmp / "fake-docker"
        for image_id, data in ((self.old_id, self.old_bin), (self.new_id, self.new_bin)):
            d = self.fake_root / "images" / image_id.replace(":", "_")
            d.mkdir(parents=True, exist_ok=True)
            p = d / "acp-remote"
            p.write_bytes(data)
            p.chmod(0o755)
        (self.fake_root / "state.json").write_text(json.dumps({
            "refs": {self.image_ref: self.new_id},
            "images": {self.old_id: 1, self.new_id: 2},
            "containers": {},
        }))
        self.fake_docker = write_script(self.tmp / "fake-docker.py", FAKE_DOCKER)
        self.cache_root = self.tmp / "acp-binaries"
        self.targets = [
            Path("pi-remote/0.1.28/linux-x86_64/acp-remote"),
            Path("claude-remote/0.1.27/linux-x86_64/acp-remote"),
        ]
        for rel in self.targets:
            p = self.cache_root / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(self.old_bin)
            p.chmod(0o755)
        self.manifest = self.tmp / "sync-manifest.json"
        self.manifest.unlink(missing_ok=True)
        self._run_sync()
        self.spawn = write_script(self.tmp / "spawn.py", f"""
            import json, pathlib, sys
            mode = sys.argv[1]
            root = pathlib.Path({str(self.transcripts)!r})
            (root / "ext").mkdir(exist_ok=True)
            if mode == "bad":
                (root / "ext" / "ph.jsonl").write_text(json.dumps({{"placeholder": True}}) + "\\n")
            else:
                (root / "ext" / "real.jsonl").write_text(
                    json.dumps({{"type": "session/update", "params": {{"update": {{"sessionUpdate": "agent_message_chunk", "content": {{"text": "ok"}}}}}}}}) + "\\n" +
                    json.dumps({{"k": "turn_end", "p": {{"stopReason": "end_turn"}}}}) + "\\n")
        """)
        self.cap_pos = write_script(self.tmp / "cap_pos.py", """
            print("0123456789abcdef0123456789abcdef01234567\\tHEAD")
        """)
        self.cap_deny = write_script(self.tmp / "cap_deny.py", """
            import sys
            sys.stderr.write("fatal: The requested URL returned error: 403 forbidden\\n")
            sys.exit(128)
        """)
        self.repo = write_script(self.tmp / "repo.py", """
            print("fedcba9876543210fedcba9876543210fedcba98\\tHEAD")
        """)
        self.fake_git = write_script(self.tmp / "fakegit.py", f"""
            import sys
            args = sys.argv[1:]
            if args and args[0] == "config":
                print("file:/home/collin/.gitconfig\\turl.{BROKER_BASE}.insteadof https://github.com/")
                sys.exit(0)
            if args and args[0] == "ls-remote" and "--get-url" in args:
                print("{BROKER_BASE}stickland1101/bridge.git")
                sys.exit(0)
            sys.exit(2)
        """)
        self.alarm_log = self.capture / "alarm.log"
        self.alarm = write_script(self.tmp / "alarm.py", f"""
            import pathlib, sys
            pathlib.Path({str(self.alarm_log)!r}).write_text(pathlib.Path(sys.argv[1]).read_text())
        """)
        self.db_capture = self.capture / "db.json"
        self.db = write_script(self.tmp / "db.py", f"""
            import pathlib, sys
            pathlib.Path({str(self.db_capture)!r}).write_text(pathlib.Path(sys.argv[1]).read_text())
        """)

    def _run_sync(self) -> None:
        env = os.environ.copy()
        env["FAKE_DOCKER_ROOT"] = str(self.fake_root)
        env["TMPDIR"] = str(self.tmp)
        proc = subprocess.run([
            sys.executable, str(SYNC),
            "--image", self.image_ref,
            "--cache-root", str(self.cache_root),
            "--backup-root", str(self.tmp / "backups"),
            "--docker", str(self.fake_docker),
            "--manifest-out", str(self.manifest),
            "--previous-image-id", self.old_id,
        ], capture_output=True, text=True, env=env, timeout=30)
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        for rel in self.targets:
            self.assertEqual((self.cache_root / rel).read_bytes(), self.new_bin)

    def _cli_args(self, mode: str) -> list[str]:
        repo_flags = []
        for name in ("bridge", "colab-lab", "one-agent", "newapi"):
            repo_flags += ["--repo-cmd", f"{name}=python3 {self.repo} {name}"]
        return [
            "--run-id", f"fixture-{mode}",
            "--run-dir", str(self.tmp / f"run-{mode}"),
            "--tag", "sha-fixture", "--sha256", SHA,
            "--image-before", self.old_id, "--image-after", self.new_id,
            "--state-dir", str(self.tmp / "state"),
            "--transcript-dir", str(self.transcripts),
            "--spawn-cmd", f"python3 {self.spawn} {mode}",
            "--spawn-timeout", "5",
            "--capability-cmd", f"python3 {self.cap_pos}",
            "--capability-deny-cmd", f"python3 {self.cap_deny}",
            "--capability-timeout", "5",
            "--four-repo-timeout", "5",
            "--git-bin", str(self.fake_git),
            "--insteadof-timeout", "5",
            "--rollback-manifest", str(self.manifest),
            "--sync-script", str(SYNC),
            "--docker", str(self.fake_docker),
            "--rollback-dry-run",
            "--rollback-timeout", "20",
            "--alarm-cmd", f"python3 {self.alarm}",
            "--db-record-cmd", f"python3 {self.db} {{result}}",
            *repo_flags,
        ]

    def _run_cli(self, mode: str) -> tuple[subprocess.CompletedProcess, dict]:
        env = os.environ.copy()
        env["FAKE_DOCKER_ROOT"] = str(self.fake_root)
        env["TMPDIR"] = str(self.tmp)
        proc = subprocess.run(
            [sys.executable, str(GATE), *self._cli_args(mode)],
            capture_output=True, text=True, env=env, cwd=str(REPO), timeout=60,
        )
        result = json.loads((self.tmp / f"run-{mode}" / "result.json").read_text())
        return proc, result

    def test_normal_fixture_passes_all_four_probes(self) -> None:
        proc, result = self._run_cli("good")
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        self.assertEqual(result["overall"], "pass")
        self.assertEqual(result["decision"], {"action": "advance", "advance": True, "rollback": False})
        for name in ("spawn", "capability_exact_repo", "four_repo_read", "insteadof"):
            self.assertTrue(result["checks"][name]["ok"], result["checks"][name])
        self.assertFalse(result["rollback"]["attempted"])
        self.assertFalse(self.alarm_log.exists())
        self.assertEqual(json.loads(self.db_capture.read_text())["overall"], "pass")

    def test_bad_fixture_triggers_full_set_rollback_dry_run(self) -> None:
        before_log = (self.fake_root / "docker.log").read_text()
        proc, result = self._run_cli("bad")
        self.assertEqual(proc.returncode, 1, proc.stderr + proc.stdout)
        self.assertEqual(result["overall"], "fail")
        self.assertFalse(result["checks"]["spawn"]["ok"])
        self.assertEqual(result["decision"], {"action": "rollback", "advance": False, "rollback": True})
        rollback = result["rollback"]
        self.assertTrue(rollback["attempted"])
        self.assertTrue(rollback["ok"])
        self.assertTrue(rollback["dry_run"])
        self.assertIn("dry-run", rollback["reason"])
        self.assertEqual(rollback["manifest"], str(self.manifest))
        # dry-run must not modify cache binaries or image tag; preflight inspected both.
        for rel in self.targets:
            self.assertEqual((self.cache_root / rel).read_bytes(), self.new_bin, rel)
        state = json.loads((self.fake_root / "state.json").read_text())
        self.assertEqual(state["refs"][self.image_ref], self.new_id)
        after_log = (self.fake_root / "docker.log").read_text()[len(before_log):]
        self.assertNotIn("tag ", after_log)
        self.assertIn("image inspect", after_log)
        # alarm + DB record captured, request marks dry_run.
        self.assertTrue(self.alarm_log.exists())
        self.assertIn("spawn", json.loads(self.alarm_log.read_text())["failed_checks"])
        db = json.loads(self.db_capture.read_text())
        self.assertEqual(db["overall"], "fail")
        self.assertTrue(db["rollback"]["dry_run"])
        req = json.loads((self.tmp / "run-bad" / "rollback-request.json").read_text())
        self.assertTrue(req["dry_run"])
        self.assertIn("ROLLBACK attempted=True ok=True dry_run=True rollback dry-run ok", proc.stderr)


if __name__ == "__main__":
    unittest.main()
