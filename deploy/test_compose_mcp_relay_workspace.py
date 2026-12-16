#!/usr/bin/python3
"""Regression test: mcp-relay must use the baked repo aggregator, no stale mount.

Run:  python3 deploy/test_compose_mcp_relay_workspace.py
  or: python3 -m unittest discover -s deploy -p 'test_compose_mcp_relay_workspace.py'

Background (LANE-NOTIFY-MIGRATION-V2-0932): the original
fix/lane-notify-migration-verify-20261216 branch removed a nested single-file
bind of deploy/codeg-mcp-workspace.py from mcp-relay so the container would
read the live repo file through the directory mount.  While that branch was
blocked on merge conflicts, beta independently fixed the same stale-aggregator
root cause in 5c3ba99 (MCP-RELAY-OVERRIDE-PERSIST-20261216) by baking the
aggregator into the control image: Dockerfile COPYs
deploy/codeg-mcp-workspace.py to /usr/local/bin/codeg-mcp-workspace,
compose points CODEG_MCP_BIN at that baked path, and the host wrapper /
single-file checkout / deploy-overrides mounts are dropped.

This test pins the merged/beta model statically (no Docker daemon required):

  1. mcp-relay keeps the repo directory bind-mount /home/collin/bridge at the
     same path read-write (workspace_* paths still resolve);
  2. no bind mount source or target lies *under* /home/collin/bridge (a nested
     single-file bind pins an old inode and shadows live repo updates);
  3. neither the host wrapper ~/.local/bin/codeg-mcp-workspace nor any
     deploy-overrides path is mounted into mcp-relay;
  4. CODEG_MCP_BIN points at the baked image path
     /usr/local/bin/codeg-mcp-workspace, not the host wrapper or repo script.

Mutation tests re-add the old single-file line, re-add the host wrapper mount,
drop the directory mount, and retarget CODEG_MCP_BIN; each must fail.
"""
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_COMPOSE = _HERE / "docker" / "compose.control.yml"

_REPO_DIR = "/home/collin/bridge"
_SCRIPT_UNDER_REPO = _REPO_DIR + "/deploy/codeg-mcp-workspace.py"
_BAKED_BIN = "/usr/local/bin/codeg-mcp-workspace"
_HOST_LAUNCHER = "/home/collin/.local/bin/codeg-mcp-workspace"


def _service_block(text, service):
    """Return the indented lines belonging to a 2-space compose service."""
    lines = text.splitlines()
    start = None
    for idx, line in enumerate(lines):
        if re.match(r"^  %s:\s*$" % re.escape(service), line):
            start = idx
            break
    if start is None:
        return None
    out = []
    for line in lines[start + 1:]:
        if line and not line.startswith(" "):
            break
        if re.match(r"^  [A-Za-z0-9_.-]+:\s*$", line):
            break
        out.append(line)
    return out


def _volume_entries(block):
    """List entries of the service's ``volumes:`` block (unquoted)."""
    entries = []
    in_volumes = False
    for line in block:
        stripped = line.strip()
        if re.match(r"^    volumes:\s*$", line):
            in_volumes = True
            continue
        if not in_volumes:
            continue
        if not stripped or stripped.startswith("#"):
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent <= 4:
            break
        if not stripped.startswith("- "):
            continue
        raw = stripped[2:].strip()
        if len(raw) >= 2 and raw[0] == raw[-1] and raw[0] in ("'", '"'):
            raw = raw[1:-1]
        entries.append(raw)
    return entries


def _split_volume(entry):
    parts = entry.split(":")
    source = parts[0]
    target = parts[1] if len(parts) > 1 else ""
    options = parts[2] if len(parts) > 2 else ""
    return source, target, options


def _compose_errors(text):
    errors = []
    block = _service_block(text, "mcp-relay")
    if block is None:
        return ["compose.control.yml has no mcp-relay service"]
    volumes = [_split_volume(e) for e in _volume_entries(block)]

    repo_mounts = [v for v in volumes
                   if v[0] == _REPO_DIR and v[1] == _REPO_DIR]
    if len(repo_mounts) != 1:
        errors.append(
            "mcp-relay must bind-mount the repo directory %s at the same "
            "path exactly once (found %d)" % (_REPO_DIR, len(repo_mounts)))
    else:
        opts = repo_mounts[0][2].split(",")
        if "rw" not in opts:
            errors.append(
                "mcp-relay repo directory mount %s must be read-write (:rw)"
                % _REPO_DIR)

    for source, target, _opts in volumes:
        if source.startswith(_REPO_DIR + "/"):
            errors.append(
                "mcp-relay has a nested single-file bind from %s under the "
                "repo directory mount; a single-file bind pins the old inode "
                "and shadows live repo updates (aggregator script stale after "
                "git checkout/install)" % source)
        if target.startswith(_REPO_DIR + "/"):
            errors.append(
                "mcp-relay mounts over %s inside the repo directory; a "
                "nested mount shadows live repo files" % target)
        if source == _HOST_LAUNCHER or target == _HOST_LAUNCHER:
            errors.append(
                "mcp-relay still mounts host wrapper %s; the aggregator is "
                "baked at %s" % (_HOST_LAUNCHER, _BAKED_BIN))
        if "deploy-overrides" in source or "deploy-overrides" in target:
            errors.append(
                "mcp-relay still mounts a deploy-overrides path: %s:%s"
                % (source, target))

    m = re.search(r"^      CODEG_MCP_BIN:\s*(.+?)\s*$", "\n".join(block),
                  re.MULTILINE)
    if not m:
        errors.append("mcp-relay has no CODEG_MCP_BIN environment entry")
    else:
        value = m.group(1).strip().strip("'\"")
        if value != _BAKED_BIN:
            errors.append(
                "mcp-relay CODEG_MCP_BIN is %r, expected baked path %r"
                % (value, _BAKED_BIN))
    return errors


class ComposeMcpRelayWorkspaceTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = _COMPOSE.read_text()

    def test_repo_compose_uses_baked_aggregator_without_stale_mount(self):
        self.assertEqual(_compose_errors(self.text), [])

    def test_old_single_file_script_mount_is_rejected(self):
        needle = "      - %s:%s:rw\n" % (_REPO_DIR, _REPO_DIR)
        self.assertEqual(self.text.count(needle), 1)
        override = "      - %s:%s:ro\n" % (_SCRIPT_UNDER_REPO,
                                           _SCRIPT_UNDER_REPO)
        mutated = self.text.replace(needle, needle + override, 1)
        errors = _compose_errors(mutated)
        self.assertTrue(
            any("pins the old inode" in e and _SCRIPT_UNDER_REPO in e
                for e in errors), errors)

    def test_host_wrapper_mount_is_rejected(self):
        needle = "      - /tmp:/tmp\n"
        self.assertEqual(self.text.count(needle), 1)
        override = "      - %s:%s:ro\n" % (_HOST_LAUNCHER, _HOST_LAUNCHER)
        mutated = self.text.replace(needle, needle + override, 1)
        errors = _compose_errors(mutated)
        self.assertTrue(
            any("host wrapper" in e and _HOST_LAUNCHER in e
                for e in errors), errors)

    def test_missing_repo_directory_mount_is_rejected(self):
        line = "      - %s:%s:rw\n" % (_REPO_DIR, _REPO_DIR)
        self.assertEqual(self.text.count(line), 1)
        mutated = self.text.replace(line, "", 1)
        errors = _compose_errors(mutated)
        self.assertTrue(
            any("bind-mount the repo directory" in e for e in errors), errors)

    def test_bin_retargeted_to_host_launcher_is_rejected(self):
        old = "      CODEG_MCP_BIN: %s\n" % _BAKED_BIN
        self.assertEqual(self.text.count(old), 1)
        mutated = self.text.replace(
            old, "      CODEG_MCP_BIN: %s\n" % _HOST_LAUNCHER, 1)
        errors = _compose_errors(mutated)
        self.assertTrue(
            any("CODEG_MCP_BIN" in e for e in errors), errors)


if __name__ == "__main__":
    unittest.main(verbosity=2)
