#!/usr/bin/python3
"""Regression test: control image must install every local module its scripts import.

Run:  python3 deploy/test_dockerfile_install.py
  or: python3 -m unittest discover -s deploy -p 'test_dockerfile_install.py'

Background (2026-12-07): the control stage of deploy/docker/Dockerfile copied
deploy/codeg-mcp-relay.py and deploy/claude-transcript-sync.py to
/usr/local/bin/ but not deploy/executor_target.py.  Both scripts do
``import executor_target``; when run as /usr/local/bin/<script> Python puts the
script directory on sys.path, so the module must be installed in the same
directory.  The GHCR image therefore crash-looped with
``ModuleNotFoundError: No module named 'executor_target'``.

This test statically parses the control-stage COPY rules and the imports of the
installed scripts, and fails if any imported local module (a deploy/*.py
module) is not itself copied next to the scripts in /usr/local/bin/.
"""
import ast
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_DOCKERFILE = _HERE / "docker" / "Dockerfile"
_INSTALL_DIR = "/usr/local/bin"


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


def _control_stage_copy_rules(text):
    """Return [(src, dest)] COPY rules inside the ``AS control`` stage."""
    rules = []
    in_control = False
    for line in _logical_lines(text):
        upper = line.upper()
        if upper.startswith("FROM "):
            in_control = re.search(r"\bAS\s+control\b", line,
                                   re.IGNORECASE) is not None
            continue
        if not in_control or not upper.startswith("COPY "):
            continue
        parts = line.split()
        if any(p.startswith("--from=") for p in parts[1:]):
            continue  # build-context copy, not an install of repo files
        args = [p for p in parts[1:] if not p.startswith("--")]
        if len(args) < 2:
            continue
        dest = args[-1]
        for src in args[:-1]:
            rules.append((src, dest))
    return rules


def _installed_scripts(rules):
    """Map installed basename -> source path for deploy/*.py copied to bin dir."""
    installed = {}
    for src, dest in rules:
        if not src.startswith("deploy/") or not src.endswith(".py"):
            continue
        if dest.endswith("/"):
            target = dest + src.rsplit("/", 1)[-1]
        else:
            target = dest
        if target.rsplit("/", 1)[0] != _INSTALL_DIR:
            continue
        name = target.rsplit("/", 1)[-1]
        if name.endswith(".py"):
            continue  # module installed under its import name is handled below
        installed[name] = src
    return installed


def _local_imports(script_path):
    """Local module names imported by *script_path* (deploy/<name>.py exists)."""
    tree = ast.parse(script_path.read_text(encoding="utf-8"),
                     filename=str(script_path))
    names = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                names.add(alias.name.split(".")[0])
        elif isinstance(node, ast.ImportFrom):
            if node.level == 0 and node.module:
                names.add(node.module.split(".")[0])
    return {n for n in names if (_HERE / (n + ".py")).is_file()}


class DockerfileInstallTest(unittest.TestCase):
    def setUp(self):
        self.rules = _control_stage_copy_rules(
            _DOCKERFILE.read_text(encoding="utf-8"))
        self.installed = _installed_scripts(self.rules)

    def test_control_stage_installs_expected_scripts(self):
        # Guard against a vacuous pass if COPY parsing breaks.
        self.assertIn("codeg-mcp-relay", self.installed)
        self.assertIn("claude-transcript-sync", self.installed)

    def test_imported_local_modules_are_installed(self):
        missing = {}
        for name, src in sorted(self.installed.items()):
            script = _HERE.parent / src
            for module in sorted(_local_imports(script)):
                dest = "%s/%s.py" % (_INSTALL_DIR, module)
                if ("deploy/%s.py" % module, dest) not in self.rules:
                    missing.setdefault(module, []).append(name)
        self.assertEqual(
            {}, missing,
            "control image installs scripts %s but not their local modules %s; "
            "add COPY deploy/<module>.py %s/<module>.py next to the scripts"
            % (sorted(self.installed), missing, _INSTALL_DIR))


if __name__ == "__main__":
    unittest.main(verbosity=2)