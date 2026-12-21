#!/usr/bin/python3
"""Regression test: the lane (lease-host) image ships cred-lease + cred-git-helper.

Run:  python3 deploy/test_dockerfile_lane_image.py
  or: python3 -m unittest discover -s deploy -p 'test_dockerfile_lane_image.py'

Background: the 4864 relay-tokenfile settlement found that the lane image
(Kaggle/Colab lease host) does not contain the two credential-plane binaries
`cred-lease` and `cred-git-helper`.  Until they are in the image, item
migration can only be a host build and cannot use the production image.

This test statically checks deploy/docker/Dockerfile:

  1. the ``build`` stage compiles both ``./cmd/cred-*`` binaries;
  2. both are COPYed out of the build stage into ``/usr/local/bin`` of the
     executor stage (the lease-host image) with mode 0755;
  3. the ``lane`` target exists and is layered on the executor stage, so it
     inherits both binaries (no duplicated binary list to drift);
  4. the credential plane stays inert by default: no stage sets
     BRIDGE_CRED_LEASE_BOOTSTRAP / BRIDGE_CRED_TOKEN / credential.helper, and
     no stage runs ``git config`` — the image change must be zero-regression.

The test is static on purpose: it runs in CI without a Docker daemon.  The
runtime check lives in deploy/docker/smoke-test-lane.sh.
"""
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_REPO = _HERE.parent
_DOCKERFILE = _HERE / "docker" / "Dockerfile"
_INSTALL_DIR = "/usr/local/bin"
_BINARIES = {
    # name -> go package the build stage must compile it from
    "cred-lease": "./cmd/cred-lease",
    "cred-git-helper": "./cmd/cred-git-helper",
}


def _logical_lines(text):
    """Yield Dockerfile instructions with backslash continuations joined."""
    buf = ""
    for raw in text.splitlines():
        line = raw.rstrip()
        if line.lstrip().startswith("#"):
            continue
        if line.endswith("\\"):
            buf += line[:-1] + " "
            continue
        buf += line
        if buf.strip():
            yield buf.strip()
        buf = ""
    if buf.strip():
        yield buf.strip()


def _stages(text):
    """Return ordered [(stage_name, [instructions...])] including the FROM line.

    A ``FROM x AS y`` line closes the previous stage and opens ``y``.  Stage
    names are lower-cased; ``FROM executor AS lane`` keeps the reference
    (``executor``) available via ``_stage_base``.
    """
    stages = []
    current = None
    for line in _logical_lines(text):
        if line.upper().startswith("FROM "):
            m = re.search(r"\bAS\s+(\w+)\s*$", line, re.IGNORECASE)
            name = m.group(1).lower() if m else None
            current = [name, [line], _stage_base(line)]
            stages.append(current)
            continue
        if current is not None:
            current[1].append(line)
    return stages


def _stage_base(from_line):
    """Base reference of a FROM line: ``FROM executor AS lane`` -> ``executor``."""
    parts = from_line.split()
    # FROM [--platform=...] <base> [AS <name>]
    refs = [p for p in parts[1:] if not p.startswith("--") and p.upper() != "AS"]
    return refs[0].lower() if refs else ""


def _stage(stages, name):
    for stage in stages:
        if stage[0] == name:
            return stage
    return None


class LaneImageTest(unittest.TestCase):
    def setUp(self):
        self.text = _DOCKERFILE.read_text(encoding="utf-8")
        self.stages = _stages(self.text)
        self.by_name = {s[0]: s for s in self.stages if s[0]}

    def test_sources_exist(self):
        # Guard against a vacuous pass if the packages move.
        for pkg in _BINARIES.values():
            self.assertTrue((_REPO / pkg.strip("./") / "main.go").is_file(),
                            "%s/main.go is missing" % pkg)

    def test_build_stage_compiles_both_binaries(self):
        build = _stage(self.stages, "build")
        self.assertIsNotNone(build, "no 'AS build' stage in Dockerfile")
        text = "\n".join(build[1])
        for name, pkg in _BINARIES.items():
            out = "/out/" + name
            self.assertRegex(
                text,
                r"go build[\s\S]*?-o\s+%s\s+%s\b" % (re.escape(out), re.escape(pkg)),
                "build stage must compile %s (%s) to %s" % (name, pkg, out))
            self.assertNotRegex(
                text.split("-o " + out, 1)[0].rsplit("RUN", 1)[-1],
                r"-X\s+main\.Version",
                "%s has no main.Version symbol; -X main.Version would fail the "
                "build" % name)

    def _install_text(self, stage_name):
        stage = _stage(self.stages, stage_name)
        self.assertIsNotNone(stage, "no stage named %r" % stage_name)
        return "\n".join(stage[1])

    def test_executor_stage_copies_and_chmods_binaries(self):
        text = self._install_text("executor")
        for name in _BINARIES:
            self.assertIn("COPY --from=build /out/%s %s/%s"
                          % (name, _INSTALL_DIR, name), text,
                          "executor stage must COPY %s from the build stage" % name)
            self.assertRegex(text, r"chmod\s+0755[^\n]*%s/%s"
                             % (re.escape(_INSTALL_DIR), re.escape(name)),
                             "executor stage must chmod 0755 %s/%s"
                             % (_INSTALL_DIR, name))

    def test_lane_target_is_layered_on_executor(self):
        lane = _stage(self.stages, "lane")
        self.assertIsNotNone(lane, "the lane image target (FROM executor AS lane) "
                                   "is missing")
        self.assertEqual("executor", lane[2],
                         "lane must be layered on executor so it inherits the "
                         "credential binaries without a second list")
        text = "\n".join(lane[1])
        for name in _BINARIES:
            self.assertIn("%s/%s" % (_INSTALL_DIR, name), text,
                          "lane stage must assert %s/%s is present" % (_INSTALL_DIR, name))

    def test_credential_plane_is_inert_by_default(self):
        forbidden_env = ("BRIDGE_CRED_LEASE_BOOTSTRAP", "BRIDGE_CRED_TOKEN",
                         "BRIDGE_CRED_ADMIN_SOCKET", "credential.helper")
        for stage in self.stages:
            for line in stage[1]:
                upper = line.upper()
                self.assertFalse(
                    upper.startswith("ENV ") and any(k in line for k in forbidden_env),
                    "stage %r sets a credential env var (%r); the image change "
                    "must stay inert by default" % (stage[0], line))
                self.assertFalse(
                    "GIT CONFIG" in upper or "git config" in line,
                    "stage %r writes git config (%r); wiring is a deployment "
                    "step, not an image step" % (stage[0], line))

    def test_lane_stage_does_not_bake_a_credential_file(self):
        text = self._install_text("lane") + "\n" + self._install_text("executor")
        self.assertNotRegex(text, r"(?i)git-credentials",
                            "no image stage may bake a .git-credentials file")
        self.assertNotRegex(text, r"(?i)BRIDGE_CRED_TOKEN\s*=(?!=)\s*\S",
                            "no image stage may bake a token value")


if __name__ == "__main__":
    unittest.main(verbosity=2)
