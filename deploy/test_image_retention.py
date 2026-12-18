#!/usr/bin/python3
"""Unit tests for deploy/image-retention.py (stdlib unittest)."""
import importlib.util
import json
import os
import shutil
import stat
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = importlib.util.spec_from_file_location(
    "image_retention", os.path.join(HERE, "image-retention.py"))
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


def iso(day):
    return "2026-12-%02dT00:00:00Z" % day


class ImageRetentionTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="image-retention-test-")
        self.old_env = {k: os.environ.get(k) for k in (
            MOD.ENV_DISABLED, MOD.ENV_PREFIX, MOD.ENV_KEEP, "PATH")}
        for k in (MOD.ENV_DISABLED, MOD.ENV_PREFIX, MOD.ENV_KEEP):
            os.environ.pop(k, None)

    def tearDown(self):
        for k, v in self.old_env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        shutil.rmtree(self.tmp, ignore_errors=True)

    def write_inventory(self, doc):
        path = os.path.join(self.tmp, "inventory.json")
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(doc, fh)
        return path

    def run_main(self, *extra):
        lines = []
        rc = MOD.main(list(extra), out=lines.append)
        return rc, "\n".join(lines)

    def test_inventory_dry_run_keeps_live_and_two_rollbacks(self):
        doc = {
            "schema": "bridge-image-inventory/v1",
            "running_images": ["sha256:live"],
            "images": [
                {"id": "sha256:live", "repo": "bridge-control",
                 "tags": ["bridge-control:latest"], "created_at": iso(18)},
                {"id": "sha256:r1", "repo": "bridge-control",
                 "tags": ["bridge-control:v18"], "created_at": iso(17)},
                {"id": "sha256:r2", "repo": "bridge-control",
                 "tags": ["bridge-control:v17"], "created_at": iso(16)},
                {"id": "sha256:old1", "repo": "bridge-control",
                 "tags": ["bridge-control:v16"], "created_at": iso(15)},
                {"id": "sha256:old2", "repo": "bridge-control",
                 "tags": ["bridge-control:v15"], "created_at": iso(14)},
                {"id": "sha256:other", "repo": "nginx",
                 "tags": ["nginx:latest"], "created_at": iso(1)},
            ],
        }
        inv = self.write_inventory(doc)
        rc, text = self.run_main("--inventory", inv)
        self.assertEqual(rc, 0, text)
        self.assertIn("keep-live image=sha256:live repo=bridge-control", text)
        self.assertIn("keep-rollback image=sha256:r1", text)
        self.assertIn("keep-rollback image=sha256:r2", text)
        self.assertIn("would-delete image=sha256:old1", text)
        self.assertIn("would-delete image=sha256:old2", text)
        self.assertIn("keep-unmanaged image=sha256:other repo=nginx", text)
        self.assertNotIn("would-delete image=sha256:r1", text)
        self.assertNotIn("would-delete image=sha256:live", text)
        self.assertIn("summary mode=dry-run disabled=false managed_groups=1 "
                      "kept_live=1 kept_rollbacks=2 kept_tied=0 candidates=2 "
                      "deleted=0 skipped_groups=0 unmanaged=1 keep_rollbacks=2",
                      text)
        # inventory mode never writes anything
        self.assertEqual(sorted(os.listdir(self.tmp)), ["inventory.json"])

    def test_ties_and_ambiguous_groups_are_kept_fail_safe(self):
        doc = {
            "schema": "bridge-image-inventory/v1",
            "running_images": ["sha256:live-a", "sha256:live-b"],
            "images": [
                {"id": "sha256:live-a", "repo": "bridge-a",
                 "created_at": iso(1)},
                # tied at boundary: r2 == old1 => keep old1 too
                {"id": "sha256:r1", "repo": "bridge-a",
                 "created_at": iso(10)},
                {"id": "sha256:r2", "repo": "bridge-a",
                 "created_at": iso(9)},
                {"id": "sha256:tie", "repo": "bridge-a",
                 "created_at": iso(9)},
                {"id": "sha256:older", "repo": "bridge-a",
                 "created_at": iso(8)},
                # no live image => whole group skipped
                {"id": "sha256:b1", "repo": "bridge-b",
                 "created_at": iso(10)},
                {"id": "sha256:b2", "repo": "bridge-b",
                 "created_at": iso(9)},
                {"id": "sha256:b3", "repo": "bridge-b",
                 "created_at": iso(8)},
                # bad timestamp => whole group skipped
                {"id": "sha256:live-b", "repo": "bridge-c",
                 "created_at": iso(20)},
                {"id": "sha256:c-old", "repo": "bridge-c",
                 "created_at": "not-a-date"},
            ],
        }
        inv = self.write_inventory(doc)
        rc, text = self.run_main("--inventory", inv)
        self.assertEqual(rc, 0, text)
        self.assertIn("keep-tied image=sha256:tie repo=bridge-a", text)
        self.assertIn("would-delete image=sha256:older repo=bridge-a", text)
        self.assertIn("skip-group image=sha256:b1 repo=bridge-b "
                      "reason=unknown-live-image", text)
        self.assertIn("skip-group image=sha256:live-b repo=bridge-c "
                      "reason=unknown-created-time", text)
        self.assertIn("candidates=1", text)
        self.assertIn("skipped_groups=5", text)

    def test_apply_refused_with_inventory_and_escape_switch(self):
        inv = self.write_inventory({"running_images": [], "images": []})
        rc, _ = self.run_main("--inventory", inv, "--apply")
        self.assertEqual(rc, 2)
        old = os.environ.get(MOD.ENV_DISABLED)
        os.environ[MOD.ENV_DISABLED] = "1"
        rc, text = self.run_main("--inventory", inv, "--apply")
        self.assertEqual(rc, 0)
        self.assertIn("disabled=true", text)
        os.environ.pop(MOD.ENV_DISABLED)
        rc, _ = self.run_main("--inventory", inv, "--apply")
        self.assertEqual(rc, 2)
        if old is not None:
            os.environ[MOD.ENV_DISABLED] = old

    def test_live_docker_mode_apply_with_fake_docker(self):
        bindir = os.path.join(self.tmp, "bin")
        os.makedirs(bindir)
        log = os.path.join(self.tmp, "docker-rm.log")
        fake = os.path.join(bindir, "docker")
        script = """#!/usr/bin/python3
import json, sys
log = %r
args = sys.argv[1:]
if args[:3] == ["image", "ls", "-q"]:
    print("\\n".join(["sha256:live", "sha256:r1", "sha256:r2",
                      "sha256:old1", "sha256:other"]))
elif args[:2] == ["image", "inspect"]:
    recs = [
      {"Id":"sha256:live","RepoTags":["bridge-control:latest"],"Created":%r},
      {"Id":"sha256:r1","RepoTags":["bridge-control:v18"],"Created":%r},
      {"Id":"sha256:r2","RepoTags":["bridge-control:v17"],"Created":%r},
      {"Id":"sha256:old1","RepoTags":["bridge-control:v16"],"Created":%r},
      {"Id":"sha256:other","RepoTags":["nginx:latest"],"Created":%r},
    ]
    print(json.dumps([r for r in recs if r["Id"] in args[2:]]))
elif args[:2] == ["ps", "-q"]:
    print("container-live")
elif args[:2] == ["inspect", "--format"]:
    print("sha256:live")
elif args[:2] == ["image", "rm"]:
    with open(log, "a") as fh:
        fh.write(args[2] + "\\n")
else:
    print("unexpected " + repr(args), file=sys.stderr)
    sys.exit(2)
""" % (log, iso(18), iso(17), iso(16), iso(15), iso(1))
        with open(fake, "w", encoding="utf-8") as fh:
            fh.write(script)
        os.chmod(fake, os.stat(fake).st_mode | stat.S_IXUSR)
        os.environ["PATH"] = bindir + os.pathsep + os.environ.get("PATH", "")
        rc, text = self.run_main("--apply")
        self.assertEqual(rc, 0, text)
        self.assertIn("deleted image=sha256:old1", text)
        self.assertNotIn("deleted image=sha256:live", text)
        self.assertNotIn("deleted image=sha256:r1", text)
        self.assertNotIn("deleted image=sha256:r2", text)
        self.assertIn("summary mode=apply disabled=false managed_groups=1 "
                      "kept_live=1 kept_rollbacks=2", text)
        with open(log, "r", encoding="utf-8") as fh:
            self.assertEqual(fh.read().splitlines(), ["sha256:old1"])

    def test_missing_docker_is_fail_safe(self):
        os.environ["PATH"] = os.path.join(self.tmp, "empty-bin")
        os.makedirs(os.environ["PATH"])
        rc, text = self.run_main("--apply")
        self.assertEqual(rc, 0, text)
        self.assertIn("skip-all source=docker", text)
        self.assertIn("deleted=0", text)


if __name__ == "__main__":
    unittest.main(verbosity=2)
