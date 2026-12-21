#!/usr/bin/python3
"""Regression test: the *control* image must ship ``git`` (cred-broker push).

Run:  python3 deploy/test_dockerfile_control_git.py
  or: python3 -m unittest discover -s deploy -p 'test_dockerfile_control_git.py'

Background (CRED-CONTROL-IMAGE-1838, 2026-12-15): the running cred-broker was
a transitional hand-built image ``bridge-control-git:sha-37f345c-git`` (git
installed by hand on top of the 37f345c ancestry2 build) because the *formal*
control image published from ``main`` had no git in its control stage, while
the broker's push path (ancestry/promisor verification + push forwarding)
needs a real ``git`` binary at runtime.  Beta gained the fix in 0adf5ce
(``fix(cnb): control image installs git; publish control first``: the control
stage apk line carries the ``git`` package token and ends its build-time
smoke chain with ``git --version``), but nothing asserted it:

  - ``test_dockerfile_control_cred_image.py`` pins cred-*/acp-remote in the
    control stage; deleting the ``git`` package token and the ``git
    --version`` smoke from the control stage leaves all 8 of its tests green
    (verified by mutation when this test was added);
  - a whole-file ``git`` grep is a false positive: the ``build`` stage
    (``apk add git``, build-time only) and the ``executor`` stage (agent
    toolset) both carry git without the *control* runtime having it.  Main
    (6e3c366) was exactly that shape: git in build+executor, none in control.

So this test is stage-scoped by construction:

  1. the ``control`` stage's ``apk add`` package list contains the exact
     token ``git``;
  2. the ``control`` stage smoke-runs ``git --version`` at build time, so a
     missing/broken git fails ``docker build --target control`` instead of
     failing at broker-push time in production;
  3. both publishers of the formal GHCR image build that same Dockerfile
     ``control`` target and push it: GitHub Actions
     (``.github/workflows/docker.yml`` matrix includes ``control``, triggers
     on ``main`` push / ``v*`` tags) and CNB (``.cnb.yml`` loops
     ``control relay`` -- control first; executor is only a Dockerfile stage
     used by control COPY acp-bun, not a pushed image -- on ``main`` push with
     ``ifModify``, ``v*`` tag_push pushes, PR build-only).  Neither triggers
     on ``beta``: publishing happens only when beta is promoted to main,
     which is a deployment action, not a build action;
  4. ``compose.control.yml``'s shared ``x-control-image`` builds the same
     Dockerfile ``control`` target, so every control-plane service
     (including the profile-gated ``cred-broker``) runs an image whose
     definition contains git once the formal image is built from this tree.

Static checks only (no Docker daemon, safe in CI).  The runtime counterpart
is step 10 (``git --version``) in ``deploy/docker/smoke-test-control-cred.sh``.
Mutations in ``test_mutations_are_detected`` /
``test_pipeline_mutations_are_detected`` prove the checks are not vacuous.
"""
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_REPO = _HERE.parent
_DOCKERFILE = _HERE / "docker" / "Dockerfile"
_COMPOSE = _HERE / "docker" / "compose.control.yml"
_GHA_DOCKER = _REPO / ".github" / "workflows" / "docker.yml"
_CNB = _REPO / ".cnb.yml"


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
    """Return ordered ``[name, instructions]`` records for every FROM."""
    stages = []
    current = None
    for line in _logical_lines(text):
        if line.upper().startswith("FROM "):
            m = re.search(r"\bAS\s+([\w.-]+)\s*$", line, re.IGNORECASE)
            name = m.group(1).lower() if m else None
            current = [name, [line]]
            stages.append(current)
            continue
        if current is not None:
            current[1].append(line)
    return stages


def _stage_lines(text, name):
    for stage_name, lines in _stages(text):
        if stage_name == name:
            return lines
    return []


def _apk_package_tokens(control_lines):
    """Package tokens of every ``apk add`` in the stage (flags excluded)."""
    tokens = set()
    for line in control_lines:
        if not re.match(r"RUN\b", line, re.IGNORECASE):
            continue
        m = re.search(r"\bapk\s+add\b([^&|;]*)", line)
        if not m:
            continue
        for tok in re.split(r"[\s\\]+", m.group(1)):
            if tok and not tok.startswith("-"):
                tokens.add(tok)
    return tokens


def _dockerfile_errors(text):
    errors = []
    control = _stage_lines(text, "control")
    if not control:
        return ["no 'AS control' stage in Dockerfile"]
    # 1. git is an apk *package token* of the control stage itself — the
    #    build/executor stages having git must not satisfy this.
    if "git" not in _apk_package_tokens(control):
        errors.append(
            "control stage does not apk-install the 'git' package "
            "(cred-broker push needs git at runtime; build/executor stages "
            "having git does not count)")
    # 2. build-time smoke in the control stage.
    smoke = any(
        re.match(r"RUN\b", line, re.IGNORECASE)
        and re.search(r"(?:^|&&|\|\||;)\s*git\s+--version\b", line)
        for line in control)
    if not smoke:
        errors.append(
            "control stage does not smoke-run 'git --version' at build time "
            "(a missing/broken git must fail the image build, not the "
            "deployed broker)")
    return errors


def _gha_errors(text):
    # (needle, min_count, why): counts matter — several needles legitimately
    # repeat (push + PR triggers), so presence alone would miss a mutation
    # that removes one of the pipelines.
    errors = []
    required = (
        ("branches: [main]", 2,
         "GHA docker workflow must trigger on main (push + PR to main)"),
        ('tags: ["v*"]', 1, "GHA docker workflow must trigger on v* tags"),
        ("target: [relay, executor, lane, control]", 1,
         "GHA docker matrix must include the control target"),
        ("file: deploy/docker/Dockerfile", 1,
         "GHA docker builds must use deploy/docker/Dockerfile"),
        ("target: ${{ matrix.target }}", 1,
         "GHA docker builds must build each matrix target (incl. control)"),
        ("ghcr.io/stickland1101/bridge-${{ matrix.target }}", 1,
         "GHA docker must publish ghcr.io/stickland1101/bridge-<target>"),
        ("type=raw,value=latest", 1,
         "GHA docker must publish the :latest tag"),
        ("type=sha,prefix=,format=short", 1,
         "GHA docker must publish the sha-<short> tag"),
    )
    for needle, min_count, why in required:
        if text.count(needle) < min_count:
            errors.append("%s: need >=%d of %r, found %d"
                          % (why, min_count, needle, text.count(needle)))
    return errors


def _cnb_errors(text):
    # (needle, min_count, why): main-push, PR and tag pipelines each repeat
    # the loop/tags, so counts (>=2 push pipelines, 3 loops) are asserted.
    errors = []
    required = (
        # control first: the broker-critical image lands even if a later
        # target fails (0adf5ce); each target is attempted independently.
        ("for target in control relay", 3,
         "CNB docker loop must publish control first (main/PR/tag)"),
        ("--file deploy/docker/Dockerfile", 3,
         "CNB docker builds must use deploy/docker/Dockerfile"),
        ('--target "$target"', 3,
         "CNB docker builds must build each loop target (incl. control)"),
        ("ghcr.io/stickland1101/bridge-${target}", 3,
         "CNB docker must publish ghcr.io/stickland1101/bridge-<target>"),
        ('"${IMAGE}:latest"', 3, "CNB docker must publish the :latest tag"),
        ('"${IMAGE}:sha-${SHORT7}"', 3,
         "CNB docker must publish the sha-<7-char> tag"),
        ("--push", 2,
         "CNB main/tag docker pipelines must --push the images"),
    )
    for needle, min_count, why in required:
        if text.count(needle) < min_count:
            errors.append("%s: need >=%d of %r, found %d"
                          % (why, min_count, needle, text.count(needle)))
    return errors


def _compose_errors(text):
    errors = []
    if "dockerfile: deploy/docker/Dockerfile" not in text:
        errors.append("compose x-control-image must build deploy/docker/Dockerfile")
    m = re.search(r"(?m)^\s+target:\s*(\S+)\s*$", text)
    if not m or m.group(1) != "control":
        errors.append("compose x-control-image must build the control target "
                      "(the target this test pins git into)")
    return errors


class ControlGitImageTest(unittest.TestCase):
    def setUp(self):
        self.text = _DOCKERFILE.read_text(encoding="utf-8")

    def test_control_stage_installs_git_package(self):
        tokens = _apk_package_tokens(_stage_lines(self.text, "control"))
        self.assertIn("git", tokens,
                      "control stage apk packages %s lack 'git'" % sorted(tokens))

    def test_control_stage_smokes_git_at_build_time(self):
        self.assertEqual([], _dockerfile_errors(self.text))

    def test_git_in_other_stages_does_not_count(self):
        """The build/executor git tokens must not mask a control-stage gap."""
        mutated = self.text.replace("bash git python3", "bash python3", 1)
        self.assertNotEqual(self.text, mutated)
        # build (line ~26) and executor still apk-install git after mutation.
        self.assertIn("apk add --no-cache git ca-certificates", mutated)
        self.assertIn("bash git openssh-client", mutated)
        self.assertNotEqual([], _dockerfile_errors(mutated))

    def test_mutations_are_detected(self):
        mutations = {
            "git package token removed from control apk": (
                "bash git python3", "bash python3"),
            "git --version smoke removed": (
                "    && git --version >/dev/null 2>&1 \\\n"
                if "    && git --version >/dev/null 2>&1 \\\n" in self.text
                else "    && git --version >/dev/null 2>&1\n", ""),
            "control stage renamed away": (
                "FROM alpine:3.22 AS control", "FROM alpine:3.22 AS glue"),
        }
        for label, (old, new) in mutations.items():
            with self.subTest(mutation=label):
                self.assertIn(old, self.text)
                mutated = self.text.replace(old, new, 1)
                self.assertNotEqual(self.text, mutated)
                self.assertNotEqual([], _dockerfile_errors(mutated),
                                    "static check missed mutation: %s" % label)


class ControlGitPipelineTest(unittest.TestCase):
    def test_gha_publishes_control_to_ghcr(self):
        self.assertEqual([], _gha_errors(_GHA_DOCKER.read_text(encoding="utf-8")))

    def test_cnb_publishes_control_to_ghcr(self):
        self.assertEqual([], _cnb_errors(_CNB.read_text(encoding="utf-8")))

    def test_compose_builds_control_target(self):
        self.assertEqual([], _compose_errors(_COMPOSE.read_text(encoding="utf-8")))

    def test_pipeline_mutations_are_detected(self):
        gha = _GHA_DOCKER.read_text(encoding="utf-8")
        cnb = _CNB.read_text(encoding="utf-8")
        cases = [
            ("GHA matrix loses control",
             (gha, _gha_errors),
             ("target: [relay, executor, lane, control]",
              "target: [relay, executor, lane]")),
            ("GHA loses main trigger",
             (gha, _gha_errors),
             ("branches: [main]", "branches: [beta]")),
            ("CNB loop loses control-first",
             (cnb, _cnb_errors),
             ("for target in control relay",
              "for target in relay")),
            ("CNB loses sha tag",
             (cnb, _cnb_errors),
             ('"${IMAGE}:sha-${SHORT7}"', '"${IMAGE}:latest"')),
        ]
        for label, (text, fn), (old, new) in cases:
            with self.subTest(mutation=label):
                self.assertIn(old, text)
                mutated = text.replace(old, new, 1)
                self.assertNotEqual(text, mutated)
                self.assertNotEqual([], fn(mutated),
                                    "static check missed mutation: %s" % label)


if __name__ == "__main__":
    unittest.main(verbosity=2)
