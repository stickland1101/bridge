#!/usr/bin/env python3
"""Tests for deploy/sync-acp-remote-from-image.py (no Docker daemon needed).

Uses an isolated fake docker CLI that serves a synthetic acp-remote binary from
a temp "image" directory. Verifies:
  * extraction + --help validation + temp/container cleanup;
  * discovery/sync of all remote agent paths (including pi-remote);
  * dated backups with sha256/size, atomic replacement, unique manifest;
  * failed --help validation leaves cache untouched;
  * idempotent no-op when sha matches;
  * --rollback restores cached binaries AND the image tag together;
  * rollback preflight refuses corrupted backups without partial writes.
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_REPO = _HERE.parent
_SCRIPT = _HERE / "sync-acp-remote-from-image.py"

_FAKE_DOCKER = r'''#!/usr/bin/env python3
import json, os, shutil, sys
from pathlib import Path

root = Path(os.environ["FAKE_DOCKER_ROOT"])
state_path = root / "state.json"
log_path = root / "docker.log"

def load():
    return json.loads(state_path.read_text())

def save(state):
    state_path.write_text(json.dumps(state))

def log(argv):
    with log_path.open("a") as f:
        f.write(" ".join(argv) + "\n")

def resolve(state, ref):
    if ref in state["refs"]:
        return state["refs"][ref]
    if ref in state["images"]:
        return ref
    raise SystemExit("no such image: " + ref)

argv = sys.argv[1:]
log(argv)
state = load()
if argv[:2] == ["image", "inspect"]:
    ref = argv[-1]
    try:
        print(resolve(state, ref))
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
    if dst_dir.is_dir():
        dst_file = dst_dir / "acp-remote"
    else:
        dst_file = dst_dir
    shutil.copy2(src_file, dst_file)
elif argv[:1] == ["rm"]:
    cid = argv[-1]
    state["containers"].pop(cid, None)
    save(state)
elif argv[:1] == ["tag"]:
    src, dst = argv[1], argv[2]
    image = resolve(state, src)
    state["refs"][dst] = image
    save(state)
else:
    print("unsupported fake docker argv: " + " ".join(argv), file=sys.stderr)
    sys.exit(2)
'''


def shell_binary(tag: str, fail_help: bool = False) -> bytes:
    if fail_help:
        return b"#!/bin/sh\necho broken >&2\nexit 2\n"
    return (
        "#!/bin/sh\n"
        "if [ \"$1\" = \"--help\" ]; then echo \"Usage of acp-remote (%s)\"; exit 0; fi\n"
        "echo %s\n" % (tag, tag)
    ).encode()


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class AcpRemoteSyncTest(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="acp-sync-test-"))
        self.fake_root = self.tmp / "fake-docker"
        (self.fake_root / "images").mkdir(parents=True)
        self.fake = self.tmp / "fake-docker.py"
        self.fake.write_text(_FAKE_DOCKER)
        self.fake.chmod(0o755)
        self.cache_root = self.tmp / "acp-binaries"
        self.backup_root = self.tmp / "backups"
        self.tmpdir = self.tmp / "tmp"
        self.tmpdir.mkdir()
        self.image_ref = "bridge-control:test"
        self.old_id = "sha256:oldimage"
        self.new_id = "sha256:newimage"
        self.old_bin = shell_binary("old")
        self.new_bin = shell_binary("new")
        self._write_image(self.old_id, self.old_bin)
        self._write_image(self.new_id, self.new_bin)
        self._write_state({
            "refs": {self.image_ref: self.new_id},
            "images": {self.old_id: 1, self.new_id: 2},
            "containers": {},
        })
        self.pi_rel = Path("pi-remote/0.1.28/linux-x86_64/acp-remote")
        self.claude_rel = Path("claude-remote/0.1.27/linux-x86_64/acp-remote")
        self.old_pi = shell_binary("old-pi")
        self.old_claude = shell_binary("old-claude")
        self._write_cache(self.pi_rel, self.old_pi)
        self._write_cache(self.claude_rel, self.old_claude)

    def tearDown(self):
        import shutil
        shutil.rmtree(self.tmp, ignore_errors=True)

    def _write_image(self, image_id: str, data: bytes):
        d = self.fake_root / "images" / image_id.replace(":", "_")
        d.mkdir(parents=True, exist_ok=True)
        p = d / "acp-remote"
        p.write_bytes(data)
        p.chmod(0o755)

    def _write_state(self, state: dict):
        (self.fake_root / "state.json").write_text(json.dumps(state))

    def _state(self) -> dict:
        return json.loads((self.fake_root / "state.json").read_text())

    def _write_cache(self, rel: Path, data: bytes):
        p = self.cache_root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_bytes(data)
        p.chmod(0o755)

    def _env(self) -> dict:
        env = os.environ.copy()
        env["FAKE_DOCKER_ROOT"] = str(self.fake_root)
        env["TMPDIR"] = str(self.tmpdir)
        return env

    def _run(self, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run(
            [sys.executable, str(_SCRIPT), *args],
            capture_output=True, text=True, env=self._env(),
        )

    def _sync_args(self, manifest: Path, *extra: str) -> list[str]:
        return [
            "--image", self.image_ref,
            "--cache-root", str(self.cache_root),
            "--backup-root", str(self.backup_root),
            "--docker", str(self.fake),
            "--manifest-out", str(manifest),
            "--previous-image-id", self.old_id,
            *extra,
        ]

    def test_sync_discovers_pi_remote_and_other_agents_with_backups(self):
        manifest_path = self.tmp / "sync-manifest.json"
        proc = self._run(*self._sync_args(manifest_path))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)

        for rel, old in ((self.pi_rel, self.old_pi), (self.claude_rel, self.old_claude)):
            target = self.cache_root / rel
            self.assertEqual(target.read_bytes(), self.new_bin, rel)
            self.assertEqual(target.stat().st_mode & 0o777, 0o755)
            self.assertNotEqual(target.read_bytes(), old)

        manifest = json.loads(manifest_path.read_text())
        self.assertEqual(manifest["schema"], 1)
        self.assertEqual(manifest["image"]["ref"], self.image_ref)
        self.assertEqual(manifest["image"]["new_id"], self.new_id)
        self.assertEqual(manifest["image"]["previous_id"], self.old_id)
        self.assertEqual(manifest["binary_sha256"], sha(self.new_bin))
        self.assertEqual(manifest["binary_size"], len(self.new_bin))
        self.assertEqual(len(manifest["targets"]), 2)
        agents = {t["agent"]: t for t in manifest["targets"]}
        self.assertEqual(set(agents), {"pi-remote", "claude-remote"})
        for agent, old in (("pi-remote", self.old_pi), ("claude-remote", self.old_claude)):
            rec = agents[agent]
            self.assertEqual(rec["action"], "updated")
            self.assertEqual(rec["old_sha256"], sha(old))
            self.assertEqual(rec["old_size"], len(old))
            self.assertEqual(rec["new_sha256"], sha(self.new_bin))
            self.assertEqual(rec["new_size"], len(self.new_bin))
            self.assertEqual(rec["backup_sha256"], sha(old))
            self.assertEqual(rec["backup_size"], len(old))
            self.assertTrue(re.search(r"^\d{8}-\d{6}-", Path(rec["backup"]).relative_to(self.backup_root).parts[0]))
            backup = Path(rec["backup"])
            self.assertTrue(backup.is_file())
            self.assertEqual(backup.read_bytes(), old)
            self.assertTrue(rec["backup_at"].endswith("Z"))

        log = (self.fake_root / "docker.log").read_text()
        self.assertIn("create " + self.image_ref, log)
        self.assertIn("cp ", log)
        self.assertIn("rm -f fakecid", log)
        self.assertEqual(self._state()["containers"], {})
        self.assertEqual(list(self.tmpdir.glob("acp-remote-sync-*")), [])

    def test_failed_help_validation_leaves_cache_untouched(self):
        bad_id = "sha256:badimage"
        self._write_image(bad_id, shell_binary("bad", fail_help=True))
        state = self._state()
        state["refs"][self.image_ref] = bad_id
        state["images"][bad_id] = 3
        self._write_state(state)
        manifest_path = self.tmp / "bad-manifest.json"
        proc = self._run(*self._sync_args(manifest_path, "--agent", "pi-remote"))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("--help", proc.stderr)
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.old_pi)
        self.assertEqual((self.cache_root / self.claude_rel).read_bytes(), self.old_claude)
        self.assertFalse(manifest_path.exists())
        self.assertFalse(self.backup_root.exists())
        self.assertEqual(self._state()["containers"], {})
        self.assertEqual(list(self.tmpdir.glob("acp-remote-sync-*")), [])

    def test_idempotent_when_sha_matches_and_manifest_must_be_unique(self):
        manifest1 = self.tmp / "m1.json"
        proc = self._run(*self._sync_args(manifest1))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        manifest2 = self.tmp / "m2.json"
        proc = self._run(*self._sync_args(manifest2))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        m = json.loads(manifest2.read_text())
        self.assertTrue(all(t["action"] == "unchanged" for t in m["targets"]))
        self.assertTrue(all(t["backup"] is None for t in m["targets"]))
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.new_bin)
        proc = self._run(*self._sync_args(manifest2))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("已存在", proc.stderr)

    def test_rollback_restores_binaries_and_image_tag_together(self):
        manifest_path = self.tmp / "manifest.json"
        proc = self._run(*self._sync_args(manifest_path))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        self.assertEqual(self._state()["refs"][self.image_ref], self.new_id)

        proc = self._run("--rollback", str(manifest_path), "--docker", str(self.fake))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.old_pi)
        self.assertEqual((self.cache_root / self.claude_rel).read_bytes(), self.old_claude)
        self.assertEqual(self._state()["refs"][self.image_ref], self.old_id)
        log = (self.fake_root / "docker.log").read_text()
        self.assertIn("tag %s %s" % (self.old_id, self.image_ref), log)

    def test_rollback_preflight_refuses_corrupt_backup_without_partial_write(self):
        manifest_path = self.tmp / "manifest.json"
        proc = self._run(*self._sync_args(manifest_path))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        manifest = json.loads(manifest_path.read_text())
        corrupt = Path(manifest["targets"][1]["backup"])
        corrupt.write_bytes(b"corrupted")
        proc = self._run("--rollback", str(manifest_path), "--docker", str(self.fake))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("备份校验失败", proc.stderr)
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.new_bin)
        self.assertEqual((self.cache_root / self.claude_rel).read_bytes(), self.new_bin)
        self.assertEqual(self._state()["refs"][self.image_ref], self.new_id)

    def test_explicit_missing_agent_fails_closed(self):
        manifest_path = self.tmp / "missing.json"
        proc = self._run(*self._sync_args(manifest_path, "--agent", "no-such-remote"))
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("no-such-remote", proc.stderr)
        self.assertFalse(manifest_path.exists())
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.old_pi)

    def test_sync_dry_run_plans_without_writing_cache_or_manifest(self):
        manifest_path = self.tmp / "dry-sync.json"
        proc = self._run(*self._sync_args(manifest_path, "--dry-run"))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        self.assertIn("dry-run plan", proc.stdout)
        self.assertIn("would_update", proc.stdout)
        self.assertFalse(manifest_path.exists())
        self.assertFalse(self.backup_root.exists())
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.old_pi)
        self.assertEqual((self.cache_root / self.claude_rel).read_bytes(), self.old_claude)

    def test_rollback_dry_run_preflights_both_targets_and_image_without_changes(self):
        manifest_path = self.tmp / "manifest.json"
        proc = self._run(*self._sync_args(manifest_path))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        before_log = (self.fake_root / "docker.log").read_text()

        proc = self._run("--rollback", str(manifest_path), "--docker", str(self.fake), "--dry-run")
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        self.assertIn("dry-run=1 preflight OK", proc.stdout)
        self.assertIn("would_restore", proc.stdout)
        self.assertIn("would_tag", proc.stdout)
        self.assertEqual(proc.stdout.count("[rollback-acp-remote] would_restore "), 2)
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.new_bin)
        self.assertEqual((self.cache_root / self.claude_rel).read_bytes(), self.new_bin)
        self.assertEqual(self._state()["refs"][self.image_ref], self.new_id)
        after_log = (self.fake_root / "docker.log").read_text()[len(before_log):]
        self.assertNotIn("tag ", after_log)

    def test_rollback_dry_run_refuses_corrupt_backup(self):
        manifest_path = self.tmp / "manifest.json"
        proc = self._run(*self._sync_args(manifest_path))
        self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
        manifest = json.loads(manifest_path.read_text())
        Path(manifest["targets"][0]["backup"]).write_bytes(b"corrupted")
        proc = self._run("--rollback", str(manifest_path), "--docker", str(self.fake), "--dry-run")
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("备份校验失败", proc.stderr)
        self.assertEqual((self.cache_root / self.pi_rel).read_bytes(), self.new_bin)
        self.assertEqual((self.cache_root / self.claude_rel).read_bytes(), self.new_bin)
        self.assertEqual(self._state()["refs"][self.image_ref], self.new_id)


if __name__ == "__main__":
    unittest.main()
