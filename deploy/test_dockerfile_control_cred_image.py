#!/usr/bin/python3
"""Regression test: the control image ships cred-key + cred-broker + acp-remote,
and never cred-git-helper; everything stays default-off.

Run:  python3 deploy/test_dockerfile_control_cred_image.py
  or: python3 -m unittest discover -s deploy -p 'test_dockerfile_control_cred_image.py'

Background: after the 2026-12-14 control-image deploy, the control stage only
built/copied ``bridge`` and ``a2a-server``.  There was no ``cred-key``, no
``cred-broker``, no master key path and no broker process on the control plane,
so the staged-credential migration and the capability-only enablement chain had
no production entry point.  This is the control-plane counterpart of
``test_dockerfile_lane_image.py`` (which put cred-lease/cred-git-helper in the
lane image).

ACP-REMOTE-CONTROL-IMAGE (2026-12-14): the control image also ships
``acp-remote``.  The deployed 0.1.28 binary (built 2026-12-07, distributed as a
tarball under /data/acp-binaries) predates the Stage4 dispatch wiring and has no
``BRIDGE_CRED_DISPATCH`` string, so the seven ``BRIDGE_CRED_*`` values never
reached the lane (canary lane 4934).  None of the deployed relay/executor/
control images contained acp-remote, so there was no way to ship a new one from
the image set.  The control stage now builds/copies it so it can be extracted
with ``docker create`` + ``docker cp``; relay/executor/lane keep their existing
binary set (lanes get acp-remote from codeg's acp-binaries cache, not the image).

Static checks only (no Docker daemon, safe in CI):

  1. the ``build`` stage compiles ``./cmd/cred-key``, ``./cmd/cred-broker``,
     ``./cmd/cred-lease`` and ``./cmd/acp-remote`` to ``/out/*`` with ``-s -w``
     only (none has a ``main.Version`` symbol);
  2. the ``control`` stage COPYs all four into ``/usr/local/bin`` mode 0755 and
     runs ``--help`` at build time, so a missing/broken binary fails the build;
  3. the lane-only ``cred-git-helper`` stays out of the control stage
     (control-plane admin tooling, not lane runtime); ``cred-lease`` is the
     control-side lease bootstrap client, because the admin socket must never be
     handed to a lease;
  3b. ``acp-remote`` stays out of the relay/executor/lane/a2a-server stages, so
     their binary sets are unchanged by this change;
  4. no stage bakes a credential switch, git config, key file or credentials
     file: the image must remain inert when the deployment switches are unset;
  5. ``compose.control.yml`` has a ``cred-broker`` service in the
     ``cred-broker`` profile (not started by the default ``up -d``), with the
     0600 config/state paths, loopback healthcheck and no ``BRIDGE_CRED_*``
     environment (enablement is configuration, never an image/service default).

The runtime check is deploy/docker/smoke-test-control-cred.sh.  Mutations in
the test's own ``test_mutations_are_detected`` / ``test_compose_mutations_*``
prove the static checks are not vacuous.
"""
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_REPO = _HERE.parent
_DOCKERFILE = _HERE / "docker" / "Dockerfile"
_COMPOSE = _HERE / "docker" / "compose.control.yml"
_INSTALL_DIR = "/usr/local/bin"
_BINARIES = {
    # name -> go package the build stage must compile it from
    "cred-key": "./cmd/cred-key",
    "cred-broker": "./cmd/cred-broker",
    "cred-lease": "./cmd/cred-lease",
    # ACP-REMOTE-CONTROL-IMAGE: the dispatch wiring (BRIDGE_CRED_DISPATCH + the
    # seven lane values) only exists in binaries built from cmd/acp-remote.
    "acp-remote": "./cmd/acp-remote",
}
_LANE_ONLY = ("cred-git-helper",)
# Binaries that belong to the control image only.
_CONTROL_ONLY = ("acp-remote",)
# Stages whose binary set must not change: acp-remote is control-only.
_NON_CONTROL_STAGES = ("relay", "executor", "lane", "a2a-server")
_FORBIDDEN_ENV = (
    "BRIDGE_CRED_DISPATCH",
    "BRIDGE_CRED_LEASE_BOOTSTRAP",
    "BRIDGE_CRED_CAPABILITY_ONLY",
    "BRIDGE_CRED_TOKEN",
    "BRIDGE_CRED_ADMIN_SOCKET",
    "BRIDGE_CRED_URL",
    "BRIDGE_CRED_DECLARATION",
    "credential.helper",
)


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


def _stage_base(from_line):
    """Base reference of a FROM line: ``FROM executor AS lane`` -> ``executor``."""
    parts = from_line.split()
    refs = [p for p in parts[1:] if not p.startswith("--") and p.upper() != "AS"]
    return refs[0].lower() if refs else ""


def _stages(text):
    """Return ordered ``[name, instructions, base]`` records for every FROM."""
    stages = []
    current = None
    for line in _logical_lines(text):
        if line.upper().startswith("FROM "):
            m = re.search(r"\bAS\s+([\w.-]+)\s*$", line, re.IGNORECASE)
            name = m.group(1).lower() if m else None
            current = [name, [line], _stage_base(line)]
            stages.append(current)
            continue
        if current is not None:
            current[1].append(line)
    return stages


def _stage_text(text, name):
    for stage in _stages(text):
        if stage[0] == name:
            return "\n".join(stage[1])
    return ""


def _dockerfile_errors(text):
    errors = []
    build = _stage_text(text, "build")
    control = _stage_text(text, "control")
    if not build:
        errors.append("no 'AS build' stage")
    if not control:
        errors.append("no 'AS control' stage")

    for name, pkg in _BINARIES.items():
        out = "/out/" + name
        pattern = r"go build[\s\S]*?-o\s+%s\s+%s\b" % (
            re.escape(out), re.escape(pkg))
        if not re.search(pattern, build):
            errors.append("build stage does not compile %s (%s) to %s"
                          % (name, pkg, out))
            continue
        before = build.split("-o " + out, 1)[0].rsplit("RUN", 1)[-1]
        if re.search(r"-X\s+main\.Version", before):
            errors.append("%s has no main.Version symbol; -X main.Version "
                          "would fail the build" % name)

        if "COPY --from=build /out/%s %s/%s" % (name, _INSTALL_DIR, name) \
                not in control:
            errors.append("control stage does not COPY %s into %s"
                          % (name, _INSTALL_DIR))
        chmod_targets = " ".join(re.findall(r"chmod\s+0755([^\n&]*)", control))
        if "%s/%s" % (_INSTALL_DIR, name) not in chmod_targets:
            errors.append("control stage does not chmod 0755 %s/%s"
                          % (_INSTALL_DIR, name))
        if "test -x %s/%s" % (_INSTALL_DIR, name) not in control:
            errors.append("control stage does not assert %s/%s is executable"
                          % (_INSTALL_DIR, name))
        if "%s/%s --help" % (_INSTALL_DIR, name) not in control:
            errors.append("control stage does not smoke-run %s/%s --help"
                          % (_INSTALL_DIR, name))

    for name in _LANE_ONLY:
        if "%s/%s" % (_INSTALL_DIR, name) in control:
            errors.append("control stage must not install lane-only %s "
                          "(it lives in the executor/lane image)" % name)

    for stage_name in _NON_CONTROL_STAGES:
        stage = _stage_text(text, stage_name)
        if not stage:
            continue
        for name in _CONTROL_ONLY:
            if "%s/%s" % (_INSTALL_DIR, name) in stage:
                errors.append("%s stage must not gain %s; it is control-only "
                              "(lanes get it from codeg acp-binaries)"
                              % (stage_name, name))

    for stage in _stages(text):
        for line in stage[1]:
            upper = line.upper()
            if upper.startswith("ENV ") and any(k in line for k in _FORBIDDEN_ENV):
                errors.append("stage %r bakes credential env %r; enablement is "
                              "deployment config, not an image default"
                              % (stage[0], line))
            if "git config" in line.lower():
                errors.append("stage %r writes git config (%r); wiring is a "
                              "deployment step" % (stage[0], line))
    for needle in (".git-credentials", "master.key", "cred-broker.json"):
        if needle in text:
            errors.append("image must not bake %s" % needle)
    return errors


def _service_block(text, name):
    m = re.search(r"(?ms)^  %s:\n(.*?)(?=^  \S|\Z)" % re.escape(name), text)
    return m.group(0) if m else ""


def _compose_errors(text):
    errors = []
    block = _service_block(text, "cred-broker")
    if not block:
        return ["compose.control.yml has no cred-broker service"]
    required = (
        ('profiles: ["cred-broker"]', "cred-broker must be behind its own profile"),
        ('entrypoint: ["/usr/local/bin/cred-broker"]',
         "cred-broker service must run the packaged binary"),
        ('-config", "/home/bridge/.config/bridge/cred-broker.json',
         "cred-broker config path must be explicit"),
        ("http://127.0.0.1:18996/healthz", "healthcheck must use the loopback data plane"),
        ("test -S /home/bridge/.local/state/bridge/cred-broker/admin.sock",
         "broker healthcheck must cover the admin unix socket cred-lease uses"),
        ("/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw",
         "state dir must be a writable host bind mount"),
        ("/home/collin/.config/bridge:/home/bridge/.config/bridge:ro",
         "config dir must be a read-only host bind mount"),
    )
    for needle, why in required:
        if needle not in block:
            errors.append("%s: missing %r" % (why, needle))
    for key in _FORBIDDEN_ENV:
        if key in block:
            errors.append("cred-broker service must not set %s (default off is "
                          "a config decision, not a compose env)" % key)
    # Only the two credential services and the opt-in laneq owner are
    # profiled, so every other service keeps its existing default `up -d`
    # behaviour byte-for-byte.
    for name in re.findall(r"(?m)^  ([a-z][a-z0-9-]+):\s*$", text):
        if name in ("cred-broker", "cred-lease", "laneq-owner"):
            continue
        if "profiles:" in _service_block(text, name):
            errors.append("existing service %r gained a profile" % name)
    return errors


def _cred_lease_errors(text):
    errors = []
    block = _service_block(text, "cred-lease")
    if not block:
        return ["compose.control.yml has no cred-lease service"]
    required = (
        ('profiles: ["cred-lease"]', "cred-lease must be behind its own profile"),
        ("entrypoint: [\"/usr/local/bin/cred-lease\"]",
         "cred-lease service must run the packaged binary"),
        ("command: [\"watch\"]", "cred-lease must watch, not one-shot bootstrap"),
        ("BRIDGE_CRED_LEASE_BOOTSTRAP: \"on\"",
         "the helper is inert without its bootstrap switch"),
        ("BRIDGE_CRED_CAPABILITY_ONLY: \"on\"",
         "the lease service must fail closed if bootstrap is off"),
        ("BRIDGE_CRED_LEASE_TOKEN_FILE:", "token file path must be explicit"),
        ("/home/bridge/.local/state/bridge/cred-broker/lease.token",
         "token must land in the broker state volume"),
        ("BRIDGE_CRED_ADMIN_SOCKET:", "admin socket path must be explicit"),
        ("http://127.0.0.1:18996", "data plane must stay loopback"),
        ("stop_grace_period: 20s", "SIGTERM needs time to call /v1/lease/end"),
        ("condition: service_healthy",
         "cred-lease must wait for the broker admin plane, not just container start"),
        ("BRIDGE_CRED_LEASE_READY_TIMEOUT:",
         "the startup wait needs its escape-hatch/timeout knob"),
    )
    for needle, why in required:
        if needle not in block:
            errors.append("%s: missing %r" % (why, needle))
    if re.search(r"(?i)BRIDGE_CRED_TOKEN|--token|lease\.token.*=.*cbt_", block):
        errors.append("cred-lease service must not put a token in argv/env")
    return errors


class ControlCredImageTest(unittest.TestCase):
    def setUp(self):
        self.text = _DOCKERFILE.read_text(encoding="utf-8")

    def test_sources_exist(self):
        for pkg in _BINARIES.values():
            self.assertTrue((_REPO / pkg.strip("./") / "main.go").is_file(),
                            "%s/main.go is missing" % pkg)

    def test_acp_remote_dispatch_symbol_in_source(self):
        """The shipped acp-remote must come from a tree that wires dispatch.

        The deployed 0.1.28 binary had no BRIDGE_CRED_DISPATCH string; shipping
        a build from this tree is only useful if the switch is still there.
        """
        src = (_REPO / "cmd" / "acp-remote" / "cred_dispatch.go").read_text(
            encoding="utf-8")
        self.assertIn('envCredDispatch          = "BRIDGE_CRED_DISPATCH"', src)
        lane_env = (_REPO / "internal" / "credbroker" / "dispatch.go").read_text(
            encoding="utf-8")
        self.assertRegex(lane_env, r"EnvCredLease\s*=\s*LeaseEnvLease",
                         "BRIDGE_CRED_LEASE must stay the lease builder's wire key")
        seen = set(re.findall(r'=\s*"(BRIDGE_CRED_[A-Z_]+)"', lane_env))
        seen |= set(re.findall(
            r'=\s*"(BRIDGE_CRED_[A-Z_]+)"',
            (_REPO / "internal" / "credbroker" / "leasebootstrap.go").read_text(
                encoding="utf-8")))
        for key in ("BRIDGE_CRED_URL", "BRIDGE_CRED_TOKEN", "BRIDGE_CRED_EXPIRES",
                    "BRIDGE_CRED_MAX_EXPIRES", "BRIDGE_CRED_ID",
                    "BRIDGE_CRED_LANE", "BRIDGE_CRED_LEASE"):
            self.assertIn(key, seen,
                          "lane-facing value %s left DispatchEnv" % key)

    def test_acp_remote_is_control_only(self):
        for stage_name in ("relay", "executor", "lane", "a2a-server"):
            stage = _stage_text(self.text, stage_name)
            self.assertTrue(stage, "no 'AS %s' stage" % stage_name)
            self.assertNotIn("/usr/local/bin/acp-remote", stage,
                             "%s stage must not ship acp-remote" % stage_name)

    def test_control_image_contract(self):
        self.assertEqual([], _dockerfile_errors(self.text))

    def test_mutations_are_detected(self):
        mutations = {
            "missing cred-key COPY": (
                "COPY --from=build /out/cred-key /usr/local/bin/cred-key\n", ""),
            "missing cred-broker chmod": (
                "/usr/local/bin/cred-key /usr/local/bin/cred-broker",
                "/usr/local/bin/cred-key"),
            "main.Version on cred-key": (
                '-o /out/cred-key ./cmd/cred-key',
                '-ldflags "-X main.Version=x" -o /out/cred-key ./cmd/cred-key'),
            "missing broker smoke": (
                "    && /usr/local/bin/cred-broker --help >/dev/null 2>&1 \\\n", ""),
            "credential env baked": (
                "WORKDIR /home/bridge\n",
                "WORKDIR /home/bridge\nENV BRIDGE_CRED_CAPABILITY_ONLY=on\n"),
            "missing cred-lease COPY": (
                "COPY --from=build /out/cred-broker /usr/local/bin/cred-broker\n"
                "COPY --from=build /out/cred-lease /usr/local/bin/cred-lease\n",
                "COPY --from=build /out/cred-broker /usr/local/bin/cred-broker\n"),
            "lane binary in control": (
                "COPY --from=build /out/cred-broker /usr/local/bin/cred-broker\n"
                "COPY --from=build /out/cred-lease /usr/local/bin/cred-lease\n",
                "COPY --from=build /out/cred-broker /usr/local/bin/cred-broker\n"
                "COPY --from=build /out/cred-lease /usr/local/bin/cred-lease\n"
                "COPY --from=build /out/cred-git-helper /usr/local/bin/cred-git-helper\n"),
            "git config baked": (
                "WORKDIR /home/bridge\n",
                "WORKDIR /home/bridge\nRUN git config --global credential.helper store\n"),
            "master key baked": (
                "WORKDIR /home/bridge\n",
                "WORKDIR /home/bridge\nCOPY master.key /home/bridge/master.key\n"),
            "missing acp-remote COPY": (
                "COPY --from=build /out/acp-remote /usr/local/bin/acp-remote\n", ""),
            "acp-remote in executor/lane": (
                "COPY --from=build /out/cred-lease /usr/local/bin/cred-lease\n"
                "COPY --from=build /out/cred-git-helper /usr/local/bin/cred-git-helper\n",
                "COPY --from=build /out/cred-lease /usr/local/bin/cred-lease\n"
                "COPY --from=build /out/acp-remote /usr/local/bin/acp-remote\n"
                "COPY --from=build /out/cred-git-helper /usr/local/bin/cred-git-helper\n"),
        }
        for label, (old, new) in mutations.items():
            with self.subTest(mutation=label):
                self.assertIn(old, self.text)
                mutated = self.text.replace(old, new, 1)
                self.assertNotEqual(self.text, mutated)
                self.assertNotEqual([], _dockerfile_errors(mutated),
                                    "static check missed mutation: %s" % label)


class ControlComposeTest(unittest.TestCase):
    def setUp(self):
        self.text = _COMPOSE.read_text(encoding="utf-8")

    def test_cred_broker_service_contract(self):
        self.assertEqual([], _compose_errors(self.text))

    def test_dash_uses_cred_broker_socket_without_legacy_key_flags(self):
        block = _service_block(self.text, "dash")
        self.assertTrue(block, "compose.control.yml has no dash service")
        self.assertIn("-creds-broker-socket /home/bridge/.local/state/bridge/cred-broker/admin.sock", block)
        self.assertNotIn("-creds-store", block)
        self.assertNotIn("-creds-key-file", block)

    def test_cred_broker_unified_db_env_defaults(self):
        block = _service_block(self.text, "cred-broker")
        self.assertIn('BRIDGE_CRED_SECRETS_SOURCE: "${BRIDGE_CRED_SECRETS_SOURCE:-db}"', block)
        self.assertIn('BRIDGE_CRED_SECRETS_DUALWRITE: "${BRIDGE_CRED_SECRETS_DUALWRITE:-on}"', block)

    def test_cred_lease_service_contract(self):
        self.assertEqual([], _cred_lease_errors(self.text))

    def test_compose_mutations_are_detected(self):
        mutations = {
            "no profile": ('    profiles: ["cred-broker"]\n', ""),
            "wrong config path": (
                '-config", "/home/bridge/.config/bridge/cred-broker.json"',
                '-config", "/etc/cred-broker.json"'),
            "missing healthcheck port": (
                "http://127.0.0.1:18996/healthz",
                "http://127.0.0.1:18995/healthz"),
            "dispatch env": (
                "    profiles: [\"cred-broker\"]\n",
                "    profiles: [\"cred-broker\"]\n"
                "    environment:\n      BRIDGE_CRED_DISPATCH: \"on\"\n"),
            "existing service profile": (
                "  relay:\n    <<: *control-image\n",
                "  relay:\n    <<: *control-image\n    profiles: [\"x\"]\n"),
            "lease service unprofiled": (
                '    profiles: ["cred-lease"]\n', ""),
            "lease service token argv": (
                '    command: ["watch"]\n',
                '    command: ["watch", "-token-out", "cbt_secret"]\n'),
            "lease starts before broker healthy": (
                "    depends_on:\n"
                "      cred-broker:\n"
                "        # service_started was the race: the lease container came up while the\n"
                "        # broker was still binding admin.sock. Wait for the broker healthcheck,\n"
                "        # which now covers the admin socket too.\n"
                "        condition: service_healthy\n",
                "    depends_on:\n      - cred-broker\n"),
            "broker healthcheck misses admin socket": (
                " && test -S /home/bridge/.local/state/bridge/cred-broker/admin.sock",
                ""),
        }
        for label, (old, new) in mutations.items():
            with self.subTest(mutation=label):
                self.assertIn(old, self.text)
                mutated = self.text.replace(old, new, 1)
                self.assertNotEqual(
                    [], _compose_errors(mutated) + _cred_lease_errors(mutated),
                    "static check missed compose mutation: %s" % label)


if __name__ == "__main__":
    unittest.main(verbosity=2)
