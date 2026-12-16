#!/usr/bin/python3
"""Verify mcp-relay carries repo-owned aggregator + BLOCKED_TOOLS.

MCP-RELAY-OVERRIDE-PERSIST-20261216: lane_notify lives in
deploy/codeg-mcp-workspace.py.  Rebuilding mcp-relay from repo docs must bake
that file into the control image and point CODEG_MCP_BIN at it, with the
relay's BLOCKED_TOOLS pinned in compose. The base compose still rejects old
host wrappers/overrides. Second-deploy may use exactly one explicit read-only
bind of the same repo file (see --override); both modes check content.

Usage:
  python3 deploy/check_mcp_relay_override.py          # static repo checks
  python3 deploy/check_mcp_relay_override.py --live   # + running container check
  python3 deploy/check_mcp_relay_override.py --live --container bridge-mcp-relay

Static checks (CI-safe, no Docker daemon):
  - Dockerfile control stage COPYs deploy/codeg-mcp-workspace.py to
    /usr/local/bin/codeg-mcp-workspace, marks it executable, and grep-asserts
    the lane_notify definition/handler + check_user_feedback broker gate
    are in the baked file (build fails loud if they are gone);
  - compose.control.yml mcp-relay sets CODEG_MCP_BIN to that baked path and
    pins CODEG_MCP_RELAY_BLOCKED_TOOLS to the relay default trio;
  - relay.py defaults CODEG_MCP_BIN to the baked path (not the host wrapper)
    and its main() fail-loud startup gate (aggregator_problems) is present;
    compose never sets CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK;
  - mcp-relay has no old host wrapper / single-file checkout / deploy-overrides
    mount, but keeps /tmp, /usr/local/bin/codeg-mcp and the workspace mount;
  - repo aggregator's WORKSPACE_NAMES contains lane_notify with a callable
    handler, BROKER_TOOLS contains check_user_feedback, neither required
    tool is retired, and relay default BLOCKED_TOOLS excludes both;
  - run-control-compose.sh runs this static check before its destructive
    steps and the --live check (fatal on failure) at the end;
  - deploy/docker/README.control-compose.md documents the rebuild + check
    commands.

--live additionally inspects the running container via docker:
  - env CODEG_MCP_BIN / CODEG_MCP_RELAY_BLOCKED_TOOLS, and the aggregator
    startup check is not skipped;
  - no host aggregator mount by default, or exactly one matching read-only
    deploy-overrides/codeg-mcp-workspace.py bind at the aggregator path;
  - container's /usr/local/bin/codeg-mcp-workspace SHA256 equals repo file and
    its WORKSPACE_NAMES contains lane_notify with a callable handler;
  - container aggregator BROKER_TOOLS contains check_user_feedback;
  - container's relay BLOCKED_TOOLS equals expected trio and excludes both
    lane_notify and check_user_feedback.
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path, PurePosixPath

EXPECTED_BLOCKED = ("workspace_bash", "workspace_sync", "workspace_control_bash")
REQUIRED_TOOLS = ("lane_notify", "check_user_feedback")
REQUIRED_BROKER_TOOLS = ("check_user_feedback",)
BAKED_PATH = "/usr/local/bin/codeg-mcp-workspace"
EXPECTED_COPY_SRC = "deploy/codeg-mcp-workspace.py"
README_REBUILD = "up -d --force-recreate mcp-relay"
README_CHECK = "deploy/check_mcp_relay_override.py --live"


def _repo_root():
    return Path(__file__).resolve().parent.parent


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


def _stage_text(text, name):
    """Return the logical lines of Dockerfile stage *name* joined by newlines."""
    out = []
    in_stage = False
    for line in _logical_lines(text):
        if line.upper().startswith("FROM "):
            in_stage = re.search(r"\bAS\s+%s\b" % re.escape(name), line,
                                 re.IGNORECASE) is not None
            continue
        if in_stage:
            out.append(line)
    return "\n".join(out)


def _service_block(text, name):
    m = re.search(r"(?ms)^  %s:\n(.*?)(?=^  \S|\Z)" % re.escape(name), text)
    return m.group(0) if m else ""


def _env_value(block, key):
    m = re.search(r"(?m)^\s+%s:\s*(.*?)\s*$" % re.escape(key), block)
    if not m:
        return None
    value = m.group(1).strip()
    if len(value) >= 2 and value[0] == value[-1] and value[0] in ("'", '"'):
        value = value[1:-1]
    return value


def _aggregator_facts(path):
    """Load an aggregator in an isolated HOME; return its tool-contract facts.

    Keys: workspace_names, broker_tools, retired_tools (all sorted lists)
    and lane_notify_callable (bool). Loading the module (not just grepping)
    proves the definitions are real Python objects, not comments.
    """
    code = r"""
import importlib.machinery, importlib.util, json, sys
path = sys.argv[1]
loader = importlib.machinery.SourceFileLoader("ws_override_check", path)
spec = importlib.util.spec_from_loader("ws_override_check", loader)
mod = importlib.util.module_from_spec(spec)
loader.exec_module(mod)
print(json.dumps({
    "workspace_names": sorted(mod.WORKSPACE_NAMES),
    "broker_tools": sorted(getattr(mod, "BROKER_TOOLS", [])),
    "retired_tools": sorted(getattr(mod, "RETIRED_WORKSPACE_TOOLS", [])),
    "lane_notify_callable": callable(getattr(mod, "lane_notify", None)),
}))
"""
    with tempfile.TemporaryDirectory(prefix="mcp-relay-check-home-") as home:
        env = dict(os.environ)
        env["HOME"] = home
        env["PYTHONDONTWRITEBYTECODE"] = "1"
        env["CODEG_BRIDGE_CONFIG"] = os.path.join(home, "backends.json")
        res = subprocess.run([sys.executable, "-c", code, str(path)],
                             env=env, capture_output=True, text=True, timeout=30)
    if res.returncode != 0:
        raise RuntimeError((res.stderr or res.stdout or "loader failed").strip())
    lines = [line for line in res.stdout.splitlines() if line.strip()]
    return json.loads(lines[-1])


def _workspace_names(path):
    """Load an aggregator script in an isolated HOME and return WORKSPACE_NAMES."""
    return set(_aggregator_facts(path)["workspace_names"])


def _relay_default_blocked(path):
    """Load relay.py with CODEG_MCP_RELAY_BLOCKED_TOOLS unset; return default set."""
    code = r"""
import importlib.machinery, importlib.util, json, os, sys
path = sys.argv[1]
sys.path.insert(0, os.path.dirname(path))
loader = importlib.machinery.SourceFileLoader("relay_override_check", path)
spec = importlib.util.spec_from_loader("relay_override_check", loader)
mod = importlib.util.module_from_spec(spec)
loader.exec_module(mod)
print(json.dumps(sorted(mod.BLOCKED_TOOLS)))
"""
    with tempfile.TemporaryDirectory(prefix="mcp-relay-check-home-") as home:
        env = dict(os.environ)
        env.pop("CODEG_MCP_RELAY_BLOCKED_TOOLS", None)
        env["HOME"] = home
        env["PYTHONDONTWRITEBYTECODE"] = "1"
        res = subprocess.run([sys.executable, "-c", code, str(path)],
                             env=env, capture_output=True, text=True, timeout=30)
    if res.returncode != 0:
        raise RuntimeError((res.stderr or res.stdout or "loader failed").strip())
    lines = [line for line in res.stdout.splitlines() if line.strip()]
    return set(json.loads(lines[-1]))


def static_errors(repo_root=None):
    """Return a list of human-readable static deployment errors ([] = PASS)."""
    root = Path(repo_root) if repo_root else _repo_root()
    dockerfile_path = root / "deploy" / "docker" / "Dockerfile"
    compose_path = root / "deploy" / "docker" / "compose.control.yml"
    ws_path = root / "deploy" / "codeg-mcp-workspace.py"
    relay_path = root / "deploy" / "codeg-mcp-relay.py"
    readme_path = root / "deploy" / "docker" / "README.control-compose.md"
    run_script_path = root / "deploy" / "docker" / "run-control-compose.sh"
    errors = []
    for path in (dockerfile_path, compose_path, ws_path, relay_path,
                 readme_path, run_script_path):
        if not path.is_file():
            errors.append("missing file: %s" % path)
    if errors:
        return errors

    dockerfile = dockerfile_path.read_text(encoding="utf-8")
    control = _stage_text(dockerfile, "control")
    if not control:
        errors.append("Dockerfile has no 'AS control' stage")
    else:
        copy_ok = False
        for line in control.splitlines():
            if not line.upper().startswith("COPY "):
                continue
            args = [p for p in line.split()[1:] if not p.startswith("--")]
            if len(args) >= 2 and args[-2] == EXPECTED_COPY_SRC \
                    and args[-1] == BAKED_PATH:
                copy_ok = True
                break
        if not copy_ok:
            errors.append(
                "control stage does not COPY %s to %s"
                % (EXPECTED_COPY_SRC, BAKED_PATH))
        chmod_targets = " ".join(re.findall(r"chmod\s+0755([^\n&|;]*)", control))
        if BAKED_PATH not in chmod_targets:
            errors.append(
                "control stage does not chmod 0755 %s" % BAKED_PATH)
        if "test -x %s" % BAKED_PATH not in control:
            errors.append(
                "control stage does not assert %s is executable" % BAKED_PATH)
        # Build-time grep smoke (V2): a baked aggregator that lost the
        # lane_notify definition/handler or the check_user_feedback broker
        # gate must fail `docker build`, not ship and degrade silently.
        for needle in ('"name": "lane_notify"', "def lane_notify(",
                       "check_user_feedback", "BROKER_TOOLS"):
            if needle not in control:
                errors.append(
                    "control stage lacks build-time grep assert for %r "
                    "in baked aggregator" % needle)

    compose = compose_path.read_text(encoding="utf-8")
    block = _service_block(compose, "mcp-relay")
    if not block:
        errors.append("compose.control.yml has no mcp-relay service")
    else:
        mcp_bin = _env_value(block, "CODEG_MCP_BIN")
        if mcp_bin != BAKED_PATH:
            errors.append(
                "mcp-relay CODEG_MCP_BIN=%r; expected baked image path %r"
                % (mcp_bin, BAKED_PATH))
        raw_blocked = _env_value(block, "CODEG_MCP_RELAY_BLOCKED_TOOLS")
        if raw_blocked is None:
            errors.append(
                "mcp-relay does not pin CODEG_MCP_RELAY_BLOCKED_TOOLS in compose")
        else:
            blocked = {t.strip() for t in raw_blocked.split(",") if t.strip()}
            if blocked != set(EXPECTED_BLOCKED):
                errors.append(
                    "mcp-relay CODEG_MCP_RELAY_BLOCKED_TOOLS=%r; expected %r"
                    % (raw_blocked, ",".join(EXPECTED_BLOCKED)))
            if "lane_notify" in blocked:
                errors.append("mcp-relay CODEG_MCP_RELAY_BLOCKED_TOOLS blocks lane_notify")

        volumes = []
        for line in block.splitlines():
            stripped = line.strip()
            if stripped.startswith("- "):
                volumes.append(stripped[2:].strip())
        for vol in volumes:
            if "codeg-mcp-workspace" in vol or "deploy-overrides" in vol:
                errors.append(
                    "mcp-relay still mounts host override/old aggregator: %s" % vol)
        if "CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK" in block:
            errors.append(
                "mcp-relay sets CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK; "
                "the fail-loud startup gate must stay on in production")
        for required in (
                "/tmp:/tmp",
                "/usr/local/bin/codeg-mcp:/usr/local/bin/codeg-mcp:ro",
                "/home/collin/bridge:/home/collin/bridge:rw"):
            if not any(required in vol for vol in volumes):
                errors.append("mcp-relay lost required mount: %s" % required)

    relay_text = relay_path.read_text(encoding="utf-8")
    mcp_bin_default = re.search(
        r'MCP_BIN\s*=\s*os\.environ\.get\(\s*"CODEG_MCP_BIN"\s*,\s*"([^"]+)"',
        relay_text)
    if not mcp_bin_default or mcp_bin_default.group(1) != BAKED_PATH:
        errors.append(
            "relay.py CODEG_MCP_BIN default=%r; expected baked image path %r "
            "(host wrapper fallback silently depends on the old checkout)"
            % (mcp_bin_default.group(1) if mcp_bin_default else None,
               BAKED_PATH))
    if not re.search(r"def\s+aggregator_problems\s*\(", relay_text):
        errors.append("relay.py lacks aggregator_problems startup gate")
    if "CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK" not in relay_text:
        errors.append(
            "relay.py startup gate lacks explicit skip env handling")

    ws_text = ws_path.read_text(encoding="utf-8")
    if not re.search(r'def\s+lane_notify\s*\(', ws_text):
        errors.append("repo aggregator lacks lane_notify handler definition")
    if not re.search(r'name\s*==\s*[\'"]lane_notify[\'"]', ws_text):
        errors.append(
            "repo aggregator lacks lane_notify dispatch "
            "(name == \"lane_notify\")")

    try:
        facts = _aggregator_facts(ws_path)
        names = set(facts["workspace_names"])
        if "lane_notify" not in names:
            errors.append(
                "repo aggregator WORKSPACE_NAMES lacks lane_notify: %s"
                % sorted(names))
        if not facts.get("lane_notify_callable"):
            errors.append(
                "repo aggregator lane_notify handler is missing/not callable")
        broker = set(facts.get("broker_tools") or [])
        for tool in REQUIRED_BROKER_TOOLS:
            if tool not in broker:
                errors.append(
                    "repo aggregator BROKER_TOOLS lacks %s: %s"
                    % (tool, sorted(broker)))
        retired = set(facts.get("retired_tools") or [])
        for tool in REQUIRED_TOOLS:
            if tool in retired:
                errors.append(
                    "repo aggregator RETIRED_WORKSPACE_TOOLS contains %s" % tool)
    except Exception as exc:
        errors.append("cannot load repo aggregator %s: %s" % (ws_path, exc))

    try:
        default_blocked = _relay_default_blocked(relay_path)
        if default_blocked != set(EXPECTED_BLOCKED):
            errors.append(
                "relay.py default BLOCKED_TOOLS=%s; expected %s"
                % (sorted(default_blocked), sorted(EXPECTED_BLOCKED)))
        if "lane_notify" in default_blocked:
            errors.append("relay.py default BLOCKED_TOOLS blocks lane_notify")
        if "check_user_feedback" in default_blocked:
            errors.append(
                "relay.py default BLOCKED_TOOLS blocks check_user_feedback")
    except Exception as exc:
        errors.append("cannot load relay default BLOCKED_TOOLS %s: %s"
                      % (relay_path, exc))

    run_script = run_script_path.read_text(encoding="utf-8")
    if "set -euo pipefail" not in run_script:
        errors.append("run-control-compose.sh lacks 'set -euo pipefail'")
    preflight = re.search(
        r"(?m)^python3 deploy/check_mcp_relay_override\.py\s*$", run_script)
    destructive = run_script.find('=== 1.')
    if not preflight:
        errors.append(
            "run-control-compose.sh lacks preflight static check "
            "'python3 deploy/check_mcp_relay_override.py'")
    elif destructive != -1 and preflight.start() > destructive:
        errors.append(
            "run-control-compose.sh static check runs only after "
            "destructive steps; move it before '=== 1.'")
    if "deploy/check_mcp_relay_override.py --live" not in run_script:
        errors.append("run-control-compose.sh lacks final --live check")

    readme = readme_path.read_text(encoding="utf-8")
    if README_REBUILD not in readme:
        errors.append("README.control-compose.md lacks rebuild command %r"
                      % README_REBUILD)
    if README_CHECK not in readme:
        errors.append("README.control-compose.md lacks check command %r"
                      % README_CHECK)
    return errors


def _run(cmd, timeout=60):
    try:
        return subprocess.run(cmd, capture_output=True, text=True,
                              timeout=timeout)
    except FileNotFoundError as exc:
        return subprocess.CompletedProcess(cmd, 127, "", str(exc))
    except subprocess.TimeoutExpired as exc:
        return subprocess.CompletedProcess(cmd, 124, "", "timeout: %s" % exc)


def override_file_errors(override, repo_root=None):
    root = Path(repo_root) if repo_root else _repo_root()
    path = Path(override)
    if (not path.is_absolute() or path.resolve() != path
            or path.parts[-2:] != ('deploy-overrides', 'codeg-mcp-workspace.py')):
        return ['override must be an absolute, non-symlink deploy-overrides/codeg-mcp-workspace.py']
    if not path.is_file() or not os.access(path, os.R_OK | os.X_OK):
        return ['override must be a readable executable file']
    if path.read_bytes() != (root / EXPECTED_COPY_SRC).read_bytes():
        return ['override file does not match repo aggregator']
    return []


def live_errors(container, repo_root=None, *, override=None):
    """Inspect the running mcp-relay container; [] = PASS."""
    root = Path(repo_root) if repo_root else _repo_root()
    errors = []
    inspect = _run(["docker", "inspect", container])
    if inspect.returncode != 0:
        detail = (inspect.stderr or inspect.stdout or "").strip()
        return ["docker inspect %s failed: %s" % (container, detail)]
    try:
        doc = json.loads(inspect.stdout)[0]
    except Exception as exc:
        return ["cannot parse docker inspect %s: %s" % (container, exc)]

    env = {}
    for item in (doc.get("Config", {}).get("Env") or []):
        if isinstance(item, str) and "=" in item:
            key, value = item.split("=", 1)
            env[key] = value
    if env.get("CODEG_MCP_BIN") != BAKED_PATH:
        errors.append("container CODEG_MCP_BIN=%r; expected %r"
                      % (env.get("CODEG_MCP_BIN"), BAKED_PATH))
    if env.get("CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK", "").strip() == "1":
        errors.append(
            "container CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK=1; "
            "fail-loud startup gate is disabled")
    raw_blocked = env.get("CODEG_MCP_RELAY_BLOCKED_TOOLS")
    if raw_blocked is None:
        errors.append("container has no CODEG_MCP_RELAY_BLOCKED_TOOLS env")
    else:
        blocked = {t.strip() for t in raw_blocked.split(",") if t.strip()}
        if blocked != set(EXPECTED_BLOCKED):
            errors.append("container CODEG_MCP_RELAY_BLOCKED_TOOLS=%r; expected %r"
                          % (raw_blocked, ",".join(EXPECTED_BLOCKED)))
        if "lane_notify" in blocked:
            errors.append("container CODEG_MCP_RELAY_BLOCKED_TOOLS blocks lane_notify")

    if override is not None:
        errors.extend(override_file_errors(override, root))
    trusted_mounts = 0
    for mount in (doc.get("Mounts") or []):
        src = str(mount.get("Source") or "")
        dest = mount.get("Destination")
        if (override is not None and src == str(override) and dest == BAKED_PATH
                and mount.get("Type") == "bind" and mount.get("RW") is False):
            trusted_mounts += 1
            continue
        if (dest and (dest == BAKED_PATH or PurePosixPath(dest) in PurePosixPath(BAKED_PATH).parents)
                or "deploy-overrides" in src
                or src.endswith("/deploy/codeg-mcp-workspace.py")
                or src.endswith("/.local/bin/codeg-mcp-workspace")):
            errors.append("container still mounts host override/old aggregator: %s"
                          % src)
    if override is not None and trusted_mounts != 1:
        errors.append("container needs exactly one verified read-only aggregator bind")
    if errors:
        return errors  # Do not import a possibly shadowed aggregator or relay.

    inner = r"""
import hashlib, importlib.machinery, importlib.util, json, sys
sys.path.insert(0, "/usr/local/bin")
def load(name, path):
    loader = importlib.machinery.SourceFileLoader(name, path)
    spec = importlib.util.spec_from_loader(name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod
ws_path = "/usr/local/bin/codeg-mcp-workspace"
ws = load("ws_live_check", ws_path)
relay = load("relay_live_check", "/usr/local/bin/codeg-mcp-relay")
with open(ws_path, "rb") as fh:
    digest = hashlib.sha256(fh.read()).hexdigest()
print(json.dumps({
    "sha256": digest,
    "workspace_tools": sorted(ws.WORKSPACE_NAMES),
    "broker_tools": sorted(getattr(ws, "BROKER_TOOLS", [])),
    "lane_notify_callable": callable(getattr(ws, "lane_notify", None)),
    "blocked_tools": sorted(relay.BLOCKED_TOOLS),
}))
"""
    probe = _run(["docker", "exec", "-e", "PYTHONDONTWRITEBYTECODE=1",
                  container, "python3", "-c", inner], timeout=90)
    if probe.returncode != 0:
        detail = (probe.stderr or probe.stdout or "").strip()
        errors.append("docker exec probe failed: %s" % detail)
    else:
        lines = [line for line in probe.stdout.splitlines()
                 if line.strip().startswith("{")]
        try:
            data = json.loads(lines[-1])
        except Exception as exc:
            errors.append("cannot parse container probe output: %s (%r)"
                          % (exc, probe.stdout[-500:]))
        else:
            repo_path = root / "deploy" / "codeg-mcp-workspace.py"
            repo_sha = hashlib.sha256(repo_path.read_bytes()).hexdigest()
            if data.get("sha256") != repo_sha:
                errors.append(
                    "container aggregator sha256=%s != repo %s"
                    % (data.get("sha256"), repo_sha))
            tools = set(data.get("workspace_tools") or [])
            if "lane_notify" not in tools:
                errors.append(
                    "container aggregator WORKSPACE_NAMES lacks lane_notify: %s"
                    % sorted(tools))
            if not data.get("lane_notify_callable"):
                errors.append(
                    "container aggregator lane_notify handler missing/not callable")
            broker = set(data.get("broker_tools") or [])
            for tool in REQUIRED_BROKER_TOOLS:
                if tool not in broker:
                    errors.append(
                        "container aggregator BROKER_TOOLS lacks %s: %s"
                        % (tool, sorted(broker)))
            blocked = set(data.get("blocked_tools") or [])
            if blocked != set(EXPECTED_BLOCKED):
                errors.append(
                    "container relay BLOCKED_TOOLS=%s; expected %s"
                    % (sorted(blocked), sorted(EXPECTED_BLOCKED)))
            if "lane_notify" in blocked:
                errors.append("container relay BLOCKED_TOOLS blocks lane_notify")
            if "check_user_feedback" in blocked:
                errors.append(
                    "container relay BLOCKED_TOOLS blocks check_user_feedback")
    return errors


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--live", action="store_true",
                        help="also inspect the running mcp-relay container")
    parser.add_argument("--container", default=os.environ.get(
        "MCP_RELAY_CONTAINER", "bridge-mcp-relay"),
        help="container name for --live (default: bridge-mcp-relay)")
    parser.add_argument('--override', type=Path,
                        help='expected read-only second-deploy aggregator file for --live')
    args = parser.parse_args(argv)
    if args.override is not None and not args.live:
        parser.error('--override requires --live')
    errors = static_errors()
    if not errors:
        print("PASS static: Dockerfile/compose/aggregator/relay/docs")
    if args.live:
        live = live_errors(args.container, override=args.override)
        if not live:
            print("PASS live: container %s hash+tools+env+mounts" % args.container)
        errors.extend(live)
    for err in errors:
        print("FAIL: %s" % err, file=sys.stderr)
    if not errors:
        print("MCP-RELAY-OVERRIDE-CHECK-OK")
        return 0
    return 1


if __name__ == "__main__":
    sys.exit(main())
