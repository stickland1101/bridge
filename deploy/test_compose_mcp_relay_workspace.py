#!/usr/bin/python3
"""Regression test: mcp-relay must read the live repo aggregator script.

Run:  python3 deploy/test_compose_mcp_relay_workspace.py
  or: python3 -m unittest discover -s deploy -p 'test_compose_mcp_relay_workspace.py'

Background (LANE-NOTIFY-MIGRATION-0633): after the lease migration fixes
landed in beta (eaa0f1c session/load+takeover, 26e3f2d lane feature stamp,
75057b1 tunnel fail-closed), lane_notify still vanished when the upgraded
acp-remote stamped ``lane`` into codeg-mcp's ``--features``.  The relay
container was still running the old aggregator: compose mounted BOTH the
whole repo directory ``/home/collin/bridge`` and a single-file bind of
``deploy/codeg-mcp-workspace.py``.  Docker pins a single-file bind to the
host inode it saw at container creation, and that nested mount shadows the
directory mount.  A beta ``git checkout`` (or ``install``) replaces the file
with a new inode, so the container kept executing the pre-5262 aggregator
without ``_strip_lane_feature``; the old script forwarded the bridge-only
``lane`` token to native codeg-mcp, the child failed, and the tool table
(including lane_notify) disappeared.  The same stale inode also kept the
check_user_feedback delegation-socket recovery out of production.

The whole-directory bind is enough: the host launcher
``~/.local/bin/codeg-mcp-workspace`` is a runpy wrapper that reads
``/home/collin/bridge/deploy/codeg-mcp-workspace.py`` from that directory, so
repo updates are visible without recreating the container.  This test parses
the mcp-relay service block statically (no Docker daemon required), pins:

  1. the repo directory `/home/collin/bridge` is bind-mounted at the same
     path read-write (so workspace_* paths and the runpy target resolve);
  2. no bind mount source or target lies *under* `/home/collin/bridge`
     (a nested single-file bind would pin an old inode and shadow the
     directory mount after git checkout/install);
  3. the runpy launcher at `/home/collin/.local/bin/codeg-mcp-workspace` is
     mounted read-only at its original path;
  4. ``CODEG_MCP_BIN`` points at that launcher, not at the repo script
     (which is not executable and would bypass the stable entrypoint).

Mutation tests re-add the old single-file line, drop the directory mount,
drop the launcher mount, and retarget CODEG_MCP_BIN; each must fail.
"""
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_COMPOSE = _HERE / "docker" / "compose.control.yml"

_REPO_DIR = "/home/collin/bridge"
_SCRIPT_UNDER_REPO = _REPO_DIR + "/deploy/codeg-mcp-workspace.py"
_LAUNCHER = "/home/collin/.local/bin/codeg-mcp-workspace"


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

    launcher_mounts = [v for v in volumes
                       if v[0] == _LAUNCHER and v[1] == _LAUNCHER]
    if len(launcher_mounts) != 1:
        errors.append(
            "mcp-relay must bind-mount the runpy launcher %s at its original "
            "path exactly once (found %d)"
            % (_LAUNCHER, len(launcher_mounts)))

    m = re.search(r"^      CODEG_MCP_BIN:\s*(.+?)\s*$", "\n".join(block),
                  re.MULTILINE)
    if not m:
        errors.append("mcp-relay has no CODEG_MCP_BIN environment entry")
    else:
        value = m.group(1).strip().strip("'\"")
        if value != _LAUNCHER:
            errors.append(
                "mcp-relay CODEG_MCP_BIN is %r, expected the runpy launcher %r"
                % (value, _LAUNCHER))
    return errors


class ComposeMcpRelayWorkspaceTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = _COMPOSE.read_text()

    def test_repo_compose_reads_live_aggregator_script(self):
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

    def test_missing_repo_directory_mount_is_rejected(self):
        line = "      - %s:%s:rw\n" % (_REPO_DIR, _REPO_DIR)
        self.assertEqual(self.text.count(line), 1)
        mutated = self.text.replace(line, "", 1)
        errors = _compose_errors(mutated)
        self.assertTrue(
            any("bind-mount the repo directory" in e for e in errors), errors)

    def test_missing_launcher_mount_is_rejected(self):
        line = "      - %s:%s:ro\n" % (_LAUNCHER, _LAUNCHER)
        self.assertEqual(self.text.count(line), 1)
        mutated = self.text.replace(line, "", 1)
        errors = _compose_errors(mutated)
        self.assertTrue(
            any("runpy launcher" in e for e in errors), errors)

    def test_bin_retargeted_to_repo_script_is_rejected(self):
        old = "      CODEG_MCP_BIN: %s\n" % _LAUNCHER
        self.assertEqual(self.text.count(old), 1)
        mutated = self.text.replace(
            old, "      CODEG_MCP_BIN: %s\n" % _SCRIPT_UNDER_REPO, 1)
        errors = _compose_errors(mutated)
        self.assertTrue(
            any("CODEG_MCP_BIN" in e for e in errors), errors)


if __name__ == "__main__":
    unittest.main(verbosity=2)
