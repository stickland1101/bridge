#!/usr/bin/python3
"""RED-first fixtures for the production retention apply/enable lane.

Covers the lane deliverables that were not pinned by existing unit tests:
  * session-git growth source: a per-session history byte budget in addition
    to keep_per_session=8 (newest snapshot always kept);
  * production apply wrapper: explicit ack gate, global escape switch with
    zero writes, df before/after evidence, transcript rotation + expired
    archive delete, session-git reclaim, image true-delete via fake docker;
  * enable package: install.sh --enable --apply renders the active apply cron
    line with ack + heartbeat, while default --enable stays dry-run.
"""
import fcntl
import gzip
import hashlib
import json
import os
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
WRAPPER = HERE / "retention-apply-prod.py"
DISK = HERE / "disk-retention.py"
INSTALLER = HERE / "disk-retention-cron" / "install.sh"
POLICY = HERE / "disk-retention-policy.json"
ACK = "keeper-reviewed-dryrun"


def age_path(path, days):
    ts = time.time() - days * 86400
    os.utime(path, (ts, ts))


def write_transcript(path, kind="turn_end"):
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({"v": 1, "sessionId": path.stem}) + "\n")
        for i in range(20):
            fh.write(json.dumps({"kind": "progress", "i": i,
                                 "pad": "x" * 120}) + "\n")
        fh.write(json.dumps({"kind": kind, "n": 20}) + "\n")


def run_git(path, *args):
    env = dict(os.environ)
    env.update({"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
                "GIT_COMMITTER_NAME": "t",
                "GIT_COMMITTER_EMAIL": "t@example.invalid"})
    subprocess.run(["git", "-C", str(path)] + list(args), check=True,
                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env)


def tree_digest(root):
    h = hashlib.sha256()
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        for name in sorted(filenames):
            p = Path(dirpath) / name
            h.update(str(p.relative_to(root)).encode())
            if p.is_symlink():
                h.update(b"L" + os.readlink(p).encode())
            else:
                h.update(b"F" + p.read_bytes())
    return h.hexdigest()


def parse_events(text):
    events = []
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            pass
    return events


def last_event(events, name):
    found = [e for e in events if e.get("event") == name]
    return found[-1] if found else {}


class RetentionApplyProdTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="retention-apply-prod-")
        self.tmp = Path(self._tmp.name)
        self.addCleanup(self._tmp.cleanup)
        self.tree = self.tmp / "tree"
        self.tr = self.tree / "acp-transcripts" / "agent"
        self.backups = self.tree / "session-backups"
        self.gitroot = self.tree / "session-git"
        self.idx = self.tmp / "archive-index.jsonl"
        self.lock = self.tmp / "disk-retention.lock"
        self.state = self.tmp / "disk-retention-state.json"
        self.heartbeat = self.tmp / "disk-retention-heartbeat.json"
        self.lane_inbox = self.tmp / "lane-inbox"
        self.evidence = self.tmp / "evidence.json"
        self.now = time.time()

        # settled old transcript + fresh in-flight transcript
        self.inflight = self.tr / "inflight.jsonl"
        write_transcript(self.inflight)
        self.settled = self.tr / "settled-old.jsonl"
        write_transcript(self.settled)
        age_path(self.settled, 30)
        self.settled_bytes = self.settled.read_bytes()

        # expired archive (critical tier deletes after index/gzip verification)
        self.expired_gz = self.tr / "expired-old.jsonl.gz"
        raw = (b'{"v":1,"sessionId":"expired-old"}\n'
               + b'{"kind":"turn_end"}\n') * 20
        self.expired_gz.write_bytes(gzip.compress(raw))
        age_path(self.expired_gz, 100)
        self.idx.write_text(json.dumps({
            "v": 1, "schema": "bridge-session-archive-index/v1",
            "ts": "2026-09-01T00:00:00Z", "source": "transcripts",
            "root": str(self.tr), "conversation_id": "expired-old",
            "file_id": "expired-old", "action": "archive",
            "original_path": str(self.tr / "expired-old.jsonl"),
            "archive_path": str(self.expired_gz),
            "bytes_in": len(raw),
            "bytes_out": self.expired_gz.stat().st_size,
        }) + "\n", encoding="utf-8")

        # excess backups: 5 dirs, policy max_count=3 -> oldest 2 trimmed
        self.backups.mkdir(parents=True)
        for i in range(5):
            d = self.backups / ("202612%02d-000000" % (10 + i))
            d.mkdir()
            (d / "payload.bin").write_bytes(b"B" * 4096)
            age_h = 0.5 + (4 - i) * 0.5
            age_path(d, age_h / 24.0)
            age_path(d / "payload.bin", age_h / 24.0)
        (self.backups / "SETTLED-SESSIONS-MIGRATED").write_text(
            "settled-sessions-migrated: test\n", encoding="utf-8")

        # git repo: fix/merged is contained in main; fix/unmerged is not.
        self.repo = self.tmp / "repo"
        self.repo.mkdir()
        run_git(self.repo, "init", "-b", "main")
        (self.repo / "f.txt").write_text("base\n", encoding="utf-8")
        run_git(self.repo, "add", "f.txt")
        run_git(self.repo, "commit", "-m", "base")
        run_git(self.repo, "branch", "fix/merged")
        merged_head = subprocess.check_output(
            ["git", "-C", str(self.repo), "rev-parse", "fix/merged"],
            text=True).strip()
        run_git(self.repo, "checkout", "-b", "fix/unmerged")
        (self.repo / "u.txt").write_text("unmerged\n", encoding="utf-8")
        run_git(self.repo, "add", "u.txt")
        run_git(self.repo, "commit", "-m", "unmerged")
        unmerged_head = subprocess.check_output(
            ["git", "-C", str(self.repo), "rev-parse", "HEAD"],
            text=True).strip()
        run_git(self.repo, "checkout", "main")

        self.merged_dir = self.gitroot / "sid-merged"
        self.merged_paths = []
        self.merged_dir.mkdir(parents=True)
        old_at = int(time.time() - 10 * 86400)
        for i in range(10):
            p = self.merged_dir / ("snapshot-%020d.json" % i)
            p.write_text(json.dumps({
                "version": 2, "sid": "sid-merged", "trace": "t-merged",
                "at": old_at + i, "dirty": False,
                "repos": [{"path": str(self.repo), "head": merged_head,
                           "branch": "fix/merged", "dirty": False}],
            }), encoding="utf-8")
            age_path(p, 10 - i * 0.1)
            self.merged_paths.append(p)
        self.unmerged_dir = self.gitroot / "sid-unmerged"
        self.unmerged_dir.mkdir(parents=True)
        self.unmerged_path = self.unmerged_dir / "snapshot-00000000000000000000.json"
        self.unmerged_path.write_text(json.dumps({
            "version": 2, "sid": "sid-unmerged", "trace": "t-unmerged",
            "at": old_at, "dirty": False,
            "repos": [{"path": str(self.repo), "head": unmerged_head,
                       "branch": "fix/unmerged", "dirty": False}],
        }), encoding="utf-8")
        age_path(self.unmerged_path, 10)

        self.base_env = dict(os.environ)
        for key in ("BRIDGE_RETENTION_APPLY_DISABLED",
                    "BRIDGE_DISK_RETENTION_DISABLED",
                    "BRIDGE_IMAGE_RETENTION_DISABLED",
                    "BRIDGE_DISK_RETENTION_APPLY_ACK"):
            self.base_env.pop(key, None)

    def write_policy(self, mutate):
        doc = json.loads(POLICY.read_text(encoding="utf-8"))
        mutate(doc)
        path = self.tmp / "policy.json"
        path.write_text(json.dumps(doc), encoding="utf-8")
        return path

    def run_disk(self, policy, root, *extra):
        cmd = [sys.executable, str(DISK), "--config", str(policy),
               "--root", str(root), "--index", str(self.idx),
               "--lock", str(self.lock), "--state", str(self.state),
               "--lane-inbox-root", str(self.lane_inbox), "--no-alert",
               "--now", str(self.now)] + list(extra)
        proc = subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True,
                              env=self.base_env, check=False)
        return proc, parse_events(proc.stdout)

    def wrapper_cmd(self, *extra):
        return [sys.executable, str(WRAPPER), "--config", str(POLICY),
                "--root", str(self.tree), "--index", str(self.idx),
                "--lock", str(self.lock), "--state", str(self.state),
                "--heartbeat", str(self.heartbeat),
                "--df-path", str(self.tmp),
                "--lane-inbox-root", str(self.lane_inbox),
                "--now", str(self.now)] + list(extra)

    def run_wrapper(self, *extra, env=None, cmd=None):
        e = dict(self.base_env)
        if env:
            e.update(env)
        proc = subprocess.run(cmd or self.wrapper_cmd(*extra),
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True, env=e, check=False)
        return proc, parse_events(proc.stdout)

    def install_fake_docker(self):
        bindir = self.tmp / "bin"
        bindir.mkdir(exist_ok=True)
        log = self.tmp / "docker-rm.log"
        removed = self.tmp / "docker-removed.log"
        fake = bindir / "docker"
        script = """#!/usr/bin/python3
import json, os, sys
log = %r
removed_path = %r
args = sys.argv[1:]
def removed():
    try:
        with open(removed_path) as fh:
            return set(fh.read().splitlines())
    except OSError:
        return set()
if args[:3] == ["image", "ls", "-q"]:
    ids = ["sha256:live", "sha256:r1", "sha256:r2",
           "sha256:old1", "sha256:other"]
    gone = removed()
    print("\\n".join([i for i in ids if i not in gone]))
elif args[:2] == ["image", "inspect"]:
    recs = [
      {"Id":"sha256:live","RepoTags":["bridge-control:latest"],"Created":"2026-12-18T00:00:00Z"},
      {"Id":"sha256:r1","RepoTags":["bridge-control:v18"],"Created":"2026-12-17T00:00:00Z"},
      {"Id":"sha256:r2","RepoTags":["bridge-control:v17"],"Created":"2026-12-16T00:00:00Z"},
      {"Id":"sha256:old1","RepoTags":["bridge-control:v16"],"Created":"2026-12-15T00:00:00Z"},
      {"Id":"sha256:other","RepoTags":["nginx:latest"],"Created":"2026-12-01T00:00:00Z"},
    ]
    gone = removed()
    print(json.dumps([r for r in recs if r["Id"] in args[2:] and r["Id"] not in gone]))
elif args[:2] == ["ps", "-q"]:
    print("container-live")
elif args[:2] == ["inspect", "--format"]:
    print("sha256:live")
elif args[:2] == ["image", "rm"]:
    with open(log, "a") as fh:
        fh.write(args[2] + "\\n")
    with open(removed_path, "a") as fh:
        fh.write(args[2] + "\\n")
else:
    print("unexpected " + repr(args), file=sys.stderr)
    sys.exit(2)
""" % (str(log), str(removed))
        fake.write_text(script, encoding="utf-8")
        os.chmod(fake, os.stat(fake).st_mode | stat.S_IXUSR)
        return bindir, log

    def test_session_git_history_byte_budget_reclaims_old_eligible(self):
        # RED before policy support: all 6 snapshots are within keep=8 so
        # none are reclaimable even though the history exceeds the byte cap.
        byte_tree = self.tmp / "byte-tree"
        hist = byte_tree / "session-git" / "sid-merged"
        hist.mkdir(parents=True)
        head = subprocess.check_output(
            ["git", "-C", str(self.repo), "rev-parse", "fix/merged"],
            text=True).strip()
        old_at = int(time.time() - 10 * 86400)
        paths = []
        for i in range(6):
            p = hist / ("snapshot-%020d.json" % i)
            p.write_text(json.dumps({
                "version": 2, "sid": "sid-merged", "trace": "t-merged",
                "at": old_at + i, "dirty": False, "pad": "x" * 400,
                "repos": [{"path": str(self.repo), "head": head,
                           "branch": "fix/merged", "dirty": False}],
            }), encoding="utf-8")
            age_path(p, 10 - i * 0.1)
            paths.append(p)
        size = paths[0].stat().st_size
        self.assertGreater(size, 400)
        policy = self.write_policy(
            lambda d: d["session_git"].update({"history_max_bytes": size * 2 + 10}))
        proc, ev = self.run_disk(policy, byte_tree, "--disk-free-gib", "8.0")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        s = last_event(ev, "summary")
        self.assertEqual(s.get("mode"), "dry-run")
        items = [e for e in ev if e.get("event") == "item"]
        cand = sorted(e["path"] for e in items
                      if e.get("data_class") == "session-git"
                      and e.get("action") == "reclaim-session-git")
        self.assertEqual(cand, sorted(str(p) for p in paths[:4]),
                         "oldest 4 exceed byte budget and must be reclaimable")
        # newest 2 stay protected by byte budget
        protected = {e["path"] for e in items if e.get("action") == "skip"}
        self.assertIn(str(paths[-1]), protected)
        self.assertIn(str(paths[-2]), protected)

        proc, ev = self.run_disk(policy, byte_tree, "--disk-free-gib", "8.0",
                                 "--apply", "--apply-ack", ACK)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        for p in paths[:4]:
            self.assertFalse(p.exists(), "old over-budget snapshot must be deleted")
        for p in paths[-2:]:
            self.assertTrue(p.exists(), "newest snapshots must be kept")

    def test_wrapper_apply_gate_blocks_missing_and_wrong_ack_zero_writes(self):
        before = tree_digest(self.tree)
        idx_before = self.idx.read_bytes()
        for extra in (["--apply"], ["--apply", "--apply-ack", "wrong-ack"]):
            proc, ev = self.run_wrapper("--evidence", str(self.evidence),
                                        "--disk-free-gib", "8.0", *extra)
            self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
            gate = last_event(ev, "apply_gate")
            self.assertEqual(gate.get("state"), "blocked", proc.stdout)
            s = last_event(ev, "summary")
            self.assertEqual(s.get("mode"), "dry-run")
            self.assertEqual(s.get("reclaimed_bytes"), 0)
            self.assertEqual(tree_digest(self.tree), before)
            self.assertEqual(self.idx.read_bytes(), idx_before)
            for p in (self.evidence, self.lock, self.state, self.heartbeat):
                self.assertFalse(p.exists(), "blocked apply wrote %s" % p)

    def test_wrapper_apply_missing_policy_fails_closed_zero_writes(self):
        before = tree_digest(self.tree)
        idx_before = self.idx.read_bytes()
        cmd = self.wrapper_cmd("--apply", "--apply-ack", ACK,
                               "--evidence", str(self.evidence),
                               "--disk-free-gib", "8.0")
        cmd[cmd.index("--config") + 1] = str(self.tmp / "no-such-policy.json")
        proc, ev = self.run_wrapper(cmd=cmd)
        self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
        gate = last_event(ev, "apply_gate")
        self.assertEqual(gate.get("state"), "blocked")
        self.assertEqual(gate.get("reason"), "config-missing-or-invalid")
        self.assertEqual(tree_digest(self.tree), before)
        self.assertEqual(self.idx.read_bytes(), idx_before)
        for p in (self.evidence, self.lock, self.state, self.heartbeat):
            self.assertFalse(p.exists(), "missing-policy apply wrote %s" % p)

    def test_wrapper_escape_zero_writes_no_children(self):
        before = tree_digest(self.tree)
        idx_before = self.idx.read_bytes()
        bindir, docker_log = self.install_fake_docker()
        env = {"PATH": str(bindir) + os.pathsep + self.base_env.get("PATH", "")}
        for key in ("BRIDGE_RETENTION_APPLY_DISABLED",
                    "BRIDGE_DISK_RETENTION_DISABLED"):
            proc, ev = self.run_wrapper(
                "--apply", "--apply-ack", ACK,
                "--evidence", str(self.evidence), "--disk-free-gib", "8.0",
                env={**env, key: "1"})
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            s = last_event(ev, "summary")
            self.assertEqual(s.get("escape"), "on")
            self.assertTrue(s.get("halted"))
            self.assertEqual(s.get("writes"), 0)
            self.assertEqual(tree_digest(self.tree), before)
            self.assertEqual(self.idx.read_bytes(), idx_before)
            for p in (self.evidence, self.lock, self.state, self.heartbeat):
                self.assertFalse(p.exists(), "escape wrote %s" % p)
            self.assertFalse(docker_log.exists(), "escape must not call docker")

    def test_wrapper_dry_run_apply_df_evidence_and_true_deletes(self):
        bindir, docker_log = self.install_fake_docker()
        env = {"PATH": str(bindir) + os.pathsep + self.base_env.get("PATH", "")}

        # dry-run: plans only, zero tree mutation, evidence has df before/after
        before = tree_digest(self.tree)
        dry_ev = self.tmp / "evidence-dry.json"
        proc, ev = self.run_wrapper("--disk-free-gib", "8.0",
                                    "--evidence", str(dry_ev), env=env)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before)
        self.assertFalse(docker_log.exists())
        doc = json.loads(dry_ev.read_text(encoding="utf-8"))
        self.assertEqual(doc.get("mode"), "dry-run")
        self.assertIn("df", doc)
        self.assertIsInstance(doc["df"]["before"]["free_bytes"], int)
        self.assertIsInstance(doc["df"]["after"]["free_bytes"], int)
        self.assertEqual(doc["disk"]["summary"].get("mode"), "dry-run")
        self.assertGreater(doc["disk"]["summary"].get("reclaimed_bytes"), 0)
        self.assertIn("summary", doc.get("images", {}))
        self.assertIn("mode=dry-run", doc["images"]["summary"])
        self.assertEqual(dry_ev.stat().st_mode & 0o777, 0o600)

        # apply: true transcript rotation + expired archive delete, backups,
        # session-git, and fake-docker image delete; df + rc evidence recorded.
        apply_ev = self.tmp / "evidence-apply.json"
        proc, ev = self.run_wrapper("--apply", "--apply-ack", ACK,
                                    "--disk-free-gib", "8.0",
                                    "--evidence", str(apply_ev), env=env)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertFalse(self.settled.exists())
        gz = Path(str(self.settled) + ".gz")
        self.assertTrue(gz.exists())
        with gzip.open(gz, "rb") as fh:
            self.assertEqual(fh.read(), self.settled_bytes)
        self.assertFalse(self.expired_gz.exists(), "expired archive must be deleted")
        self.assertTrue(self.inflight.exists())
        kept = sorted(p.name for p in self.backups.iterdir()
                      if p.is_dir() and p.name.startswith("202612"))
        self.assertEqual(len(kept), 3, kept)
        self.assertFalse(self.merged_paths[0].exists())
        self.assertFalse(self.merged_paths[1].exists())
        self.assertTrue(self.merged_paths[2].exists())
        self.assertTrue(self.unmerged_path.exists())
        self.assertEqual(docker_log.read_text().splitlines(), ["sha256:old1"])
        doc = json.loads(apply_ev.read_text(encoding="utf-8"))
        self.assertEqual(doc.get("mode"), "apply")
        self.assertEqual(doc["disk"]["summary"].get("mode"), "apply")
        self.assertGreater(doc["disk"]["summary"].get("reclaimed_bytes"), 0)
        self.assertEqual(doc["disk"]["summary"].get("apply_gate"), "passed")
        self.assertIn("deleted=1", doc["images"]["summary"])
        self.assertIn("mode=apply", doc["images"]["summary"])
        self.assertEqual(doc["df"]["before"]["path"], str(self.tmp))
        self.assertIsInstance(doc["df"]["after"]["free_bytes"], int)
        self.assertEqual(
            doc["df"]["delta_free_bytes"],
            doc["df"]["after"]["free_bytes"] - doc["df"]["before"]["free_bytes"])
        self.assertTrue(all(step.get("rc") == 0 for step in doc.get("steps", [])),
                        doc.get("steps"))
        self.assertTrue(self.heartbeat.exists())
        self.assertEqual(apply_ev.stat().st_mode & 0o777, 0o600)

        # second apply is idempotent and does not delete more images
        ev2 = self.tmp / "evidence-apply2.json"
        proc, ev = self.run_wrapper("--apply", "--apply-ack", ACK,
                                    "--disk-free-gib", "8.0",
                                    "--evidence", str(ev2), env=env)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        doc2 = json.loads(ev2.read_text(encoding="utf-8"))
        self.assertEqual(doc2["disk"]["summary"].get("reclaimed_bytes"), 0)
        self.assertIn("deleted=0", doc2["images"]["summary"])
        self.assertEqual(docker_log.read_text().splitlines(), ["sha256:old1"])

    def test_wrapper_enable_package_installs_dryrun_and_apply_cron(self):
        cron_apply = self.tmp / "cron-apply"
        cron_dry = self.tmp / "cron-dry"
        log = self.tmp / "disk-retention.log"

        # default wrapper (no --apply) installs dry-run preview line
        dry_ev = self.tmp / "ev-install-dry.json"
        proc, ev = self.run_wrapper(
            "--install-schedule", "--cron-file", str(cron_dry),
            "--log", str(log), "--skip-images",
            "--evidence", str(dry_ev), "--disk-free-gib", "8.0")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        line = [l for l in cron_dry.read_text(encoding="utf-8").splitlines()
                if l.strip() and not l.strip().startswith("#")
                and "=" not in l.strip().split(None, 1)[0]][-1]
        self.assertNotIn("--apply", line)
        self.assertIn("--heartbeat", line)
        chk = subprocess.run(
            ["bash", str(INSTALLER), "--check", "--cron-file", str(cron_dry),
             "--log", str(log), "--no-smoke"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False)
        self.assertEqual(chk.returncode, 0, chk.stdout + chk.stderr)

        # apply wrapper installs active apply line with ack + heartbeat
        apply_ev = self.tmp / "ev-install-apply.json"
        proc, ev = self.run_wrapper(
            "--apply", "--apply-ack", ACK,
            "--install-schedule", "--cron-file", str(cron_apply),
            "--log", str(log), "--skip-images",
            "--evidence", str(apply_ev), "--disk-free-gib", "8.0")
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        lines = [l for l in cron_apply.read_text(encoding="utf-8").splitlines()
                 if l.strip() and not l.strip().startswith("#")
                 and "=" not in l.strip().split(None, 1)[0]]
        self.assertEqual(len(lines), 1, lines)
        self.assertIn("--apply", lines[0])
        self.assertIn("--apply-ack %s" % ACK, lines[0])
        self.assertIn("--heartbeat", lines[0])
        chk = subprocess.run(
            ["bash", str(INSTALLER), "--check", "--apply", "--apply-ack", ACK,
             "--cron-file", str(cron_apply), "--log", str(log),
             "--no-smoke"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False)
        self.assertEqual(chk.returncode, 0, chk.stdout + chk.stderr)
        doc = json.loads(apply_ev.read_text(encoding="utf-8"))
        self.assertEqual(doc["schedule"]["rc"], 0)
        self.assertEqual(doc["schedule"]["mode"], "apply")
        self.assertEqual(doc["schedule"]["target"], str(cron_apply))
        self.assertTrue(doc["schedule"].get("sha256"))

    def test_wrapper_refuses_apply_with_image_inventory_zero_writes(self):
        inv = self.tmp / "inventory.json"
        inv.write_text(json.dumps({"schema": "bridge-image-inventory/v1",
                                   "running_images": [], "images": []}),
                       encoding="utf-8")
        before = tree_digest(self.tree)
        idx_before = self.idx.read_bytes()
        proc, ev = self.run_wrapper(
            "--apply", "--apply-ack", ACK, "--image-inventory", str(inv),
            "--evidence", str(self.evidence), "--disk-free-gib", "8.0")
        self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
        self.assertEqual(tree_digest(self.tree), before)
        self.assertEqual(self.idx.read_bytes(), idx_before)
        for p in (self.evidence, self.lock, self.state, self.heartbeat):
            self.assertFalse(p.exists(), "refused apply wrote %s" % p)

    def install_apply_cron(self, target, log):
        proc = subprocess.run(
            ["bash", str(INSTALLER), "--enable", "--apply",
             "--apply-ack", ACK, "--cron-file", str(target),
             "--log", str(log), "--no-smoke"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            check=False)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)

    def test_wrapper_rollback_stops_apply_and_preserves_open_watermark_alert(self):
        cron = self.tmp / "cron-apply"
        log = self.tmp / "disk-retention.log"
        self.install_apply_cron(cron, log)
        self.assertIn("--apply", cron.read_text(encoding="utf-8"))

        lane = self.lane_inbox / "disk-watermark-alerts"
        lane.mkdir(parents=True)
        alert = lane / "1-blocked-20261223T000000Z.json"
        alert.write_text(json.dumps({
            "v": 1, "lane_id": "disk-watermark-alerts",
            "external_id": "disk-retention", "seq": 1, "kind": "blocked",
            "marker": "DISK-WATERMARK-CRITICAL-ALERT",
            "ts": "2026-12-23T00:00:00Z", "summary": "critical fixture",
        }) + "\n", encoding="utf-8")
        alert_before = alert.read_bytes()
        tree_before = tree_digest(self.tree)
        idx_before = self.idx.read_bytes()

        proc, ev = self.run_wrapper(
            "--rollback", "--cron-file", str(cron), "--log", str(log),
            "--evidence", str(self.evidence))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertFalse(cron.exists(), "rollback must stop the apply schedule")
        s = last_event(ev, "summary")
        self.assertEqual(s.get("mode"), "rollback")
        self.assertEqual(s.get("writes"), 0)
        self.assertEqual(s.get("reclaimed_bytes"), 0)
        doc = json.loads(self.evidence.read_text(encoding="utf-8"))
        self.assertEqual(doc.get("schema"), "retention-rollback-evidence/v1")
        self.assertEqual(doc["disable"]["rc"], 0)
        self.assertEqual(doc.get("active_apply_lines"), [])
        self.assertTrue(doc.get("quiescent"))
        # Rollback must not close or rewrite the still-open watermark alert.
        self.assertEqual(alert.read_bytes(), alert_before)
        self.assertEqual([p.name for p in lane.iterdir()], [alert.name])
        self.assertEqual(tree_digest(self.tree), tree_before)
        self.assertEqual(self.idx.read_bytes(), idx_before)

        # Idempotent second rollback: nothing installed is still success.
        ev2 = self.tmp / "evidence-rollback-2.json"
        proc, ev = self.run_wrapper(
            "--rollback", "--cron-file", str(cron), "--log", str(log),
            "--evidence", str(ev2))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        doc2 = json.loads(ev2.read_text(encoding="utf-8"))
        self.assertEqual(doc2["disable"]["rc"], 0)
        self.assertTrue(doc2.get("quiescent"))

    def test_wrapper_rollback_to_dry_run_keeps_only_safe_preview(self):
        cron = self.tmp / "cron-apply"
        log = self.tmp / "disk-retention.log"
        self.install_apply_cron(cron, log)

        proc, ev = self.run_wrapper(
            "--rollback", "--rollback-to-dry-run",
            "--cron-file", str(cron), "--log", str(log),
            "--evidence", str(self.evidence))
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertTrue(cron.exists(), "dry-run preview should be restored")
        active = [line for line in cron.read_text(encoding="utf-8").splitlines()
                  if line.strip() and not line.lstrip().startswith("#")
                  and "--apply" in line.split()]
        self.assertEqual(active, [], "rollback-to-dry-run must not leave --apply")
        chk = subprocess.run(
            ["bash", str(INSTALLER), "--check", "--cron-file", str(cron),
             "--log", str(log), "--no-smoke"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            check=False)
        self.assertEqual(chk.returncode, 0, chk.stdout + chk.stderr)
        doc = json.loads(self.evidence.read_text(encoding="utf-8"))
        self.assertEqual(doc.get("active_apply_lines"), [])
        self.assertTrue(doc.get("quiescent"))

    def test_wrapper_rollback_refuses_active_modes_zero_writes(self):
        cron = self.tmp / "cron-apply"
        log = self.tmp / "disk-retention.log"
        self.install_apply_cron(cron, log)
        before = cron.read_bytes()
        for i, extra in enumerate((["--apply", "--apply-ack", ACK],
                                   ["--install-schedule"], ["--converge"])):
            ev = self.tmp / ("evidence-refused-%d.json" % i)
            proc, events = self.run_wrapper(
                "--rollback", *extra, "--cron-file", str(cron),
                "--log", str(log), "--evidence", str(ev))
            self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
            self.assertFalse(ev.exists(), "refused rollback wrote evidence")
            self.assertEqual(cron.read_bytes(), before)
            self.assertEqual(last_event(events, "summary").get("rollback"),
                             "refused")

    def test_wrapper_rollback_reports_nonquiescent_when_apply_lock_held(self):
        cron = self.tmp / "cron-apply"
        log = self.tmp / "disk-retention.log"
        self.install_apply_cron(cron, log)
        fd = os.open(self.lock, os.O_RDWR | os.O_CREAT, 0o600)
        self.addCleanup(os.close, fd)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)

        proc, ev = self.run_wrapper(
            "--rollback", "--cron-file", str(cron), "--log", str(log),
            "--evidence", str(self.evidence))
        self.assertEqual(proc.returncode, 3, proc.stdout + proc.stderr)
        self.assertFalse(cron.exists(), "schedule must still be stopped")
        doc = json.loads(self.evidence.read_text(encoding="utf-8"))
        self.assertTrue(doc["lock"]["held"])
        self.assertFalse(doc.get("quiescent"))

    def test_wrapper_rollback_installer_failure_is_loud_and_evidence_kept(self):
        # A directory at the managed cron path makes install.sh --disable fail.
        target = self.tmp / "cron-is-a-dir"
        target.mkdir()
        proc, ev = self.run_wrapper(
            "--rollback", "--cron-file", str(target),
            "--log", str(self.tmp / "disk-retention.log"),
            "--evidence", str(self.evidence))
        self.assertNotEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        doc = json.loads(self.evidence.read_text(encoding="utf-8"))
        self.assertNotEqual(doc["disable"]["rc"], 0)
        self.assertFalse(doc.get("quiescent"))
        self.assertEqual(last_event(ev, "summary").get("rollback"), "failed")

    def test_wrapper_rollback_systemd_disables_timer_and_removes_units(self):
        bindir = self.tmp / "bin"
        bindir.mkdir()
        calls = self.tmp / "systemctl.log"
        fake = bindir / "systemctl"
        fake.write_text("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %s\nexit 0\n"
                        % calls, encoding="utf-8")
        os.chmod(fake, os.stat(fake).st_mode | stat.S_IXUSR)
        sd = self.tmp / "systemd"
        log = self.tmp / "disk-retention.log"
        inst = subprocess.run(
            ["bash", str(INSTALLER), "--enable", "--apply",
             "--apply-ack", ACK, "--systemd-dir", str(sd),
             "--log", str(log), "--no-smoke"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            check=False)
        self.assertEqual(inst.returncode, 0, inst.stdout + inst.stderr)
        self.assertTrue((sd / "bridge-disk-retention.service").exists())
        env = {"PATH": str(bindir) + os.pathsep + self.base_env.get("PATH", "")}

        proc, ev = self.run_wrapper(
            "--rollback", "--systemd-dir", str(sd), "--log", str(log),
            "--evidence", str(self.evidence), env=env)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertFalse((sd / "bridge-disk-retention.service").exists())
        self.assertFalse((sd / "bridge-disk-retention.timer").exists())
        logged = calls.read_text(encoding="utf-8")
        self.assertIn("--user disable --now bridge-disk-retention.timer", logged)
        self.assertIn("--user daemon-reload", logged)
        doc = json.loads(self.evidence.read_text(encoding="utf-8"))
        self.assertEqual(doc["systemctl"]["disable"]["rc"], 0)
        self.assertTrue(doc.get("quiescent"))

    def test_wrapper_rollback_systemd_disable_failure_is_loud(self):
        bindir = self.tmp / "bin"
        bindir.mkdir()
        fake = bindir / "systemctl"
        fake.write_text("#!/bin/sh\nexit 1\n", encoding="utf-8")
        os.chmod(fake, os.stat(fake).st_mode | stat.S_IXUSR)
        sd = self.tmp / "systemd"
        log = self.tmp / "disk-retention.log"
        inst = subprocess.run(
            ["bash", str(INSTALLER), "--enable", "--apply",
             "--apply-ack", ACK, "--systemd-dir", str(sd),
             "--log", str(log), "--no-smoke"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
            check=False)
        self.assertEqual(inst.returncode, 0, inst.stdout + inst.stderr)
        env = {"PATH": str(bindir) + os.pathsep + self.base_env.get("PATH", "")}

        proc, ev = self.run_wrapper(
            "--rollback", "--systemd-dir", str(sd), "--log", str(log),
            "--evidence", str(self.evidence), env=env)
        self.assertNotEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        doc = json.loads(self.evidence.read_text(encoding="utf-8"))
        self.assertEqual(doc["systemctl"]["disable"]["rc"], 1)
        self.assertEqual(doc["rollback"]["status"], "failed")
        self.assertEqual(last_event(ev, "summary").get("rollback"), "failed")

    def test_wrapper_image_escape_skips_image_delete_only(self):
        bindir, docker_log = self.install_fake_docker()
        env = {"PATH": str(bindir) + os.pathsep + self.base_env.get("PATH", ""),
               "BRIDGE_IMAGE_RETENTION_DISABLED": "1"}
        ev = self.tmp / "ev-image-escape.json"
        proc, events = self.run_wrapper(
            "--apply", "--apply-ack", ACK, "--disk-free-gib", "8.0",
            "--evidence", str(ev), env=env)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertFalse(self.settled.exists(), "disk retention still applies")
        self.assertFalse(docker_log.exists(), "image escape must not call docker")
        doc = json.loads(ev.read_text(encoding="utf-8"))
        self.assertIn("disabled=true", doc["images"]["summary"])
        self.assertIn("deleted=0", doc["images"]["summary"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
