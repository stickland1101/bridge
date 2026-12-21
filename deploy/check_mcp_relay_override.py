#!/usr/bin/python3
"""Verify the repo-owned mcp-relay override bind and BLOCKED_TOOLS.

  python3 deploy/check_mcp_relay_override.py          # static (PyYAML; no Docker)
  python3 deploy/check_mcp_relay_override.py --live   # + running container check
  python3 deploy/check_mcp_relay_override.py --live --container bridge-mcp-relay

Static checks cover the Compose bind and env, the executable repo payload and
its tool contract, the standalone image fallback, and deployment preflight
and docs. --live checks the exact read-only bind from this checkout, payload
hash and tools, and effective relay env/filters via docker inspect/exec.
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

EXPECTED_BLOCKED = ("workspace_bash", "workspace_sync", "workspace_control_bash")
REQUIRED_TOOLS = ("lane_notify", "check_user_feedback")
REQUIRED_BROKER_TOOLS = ("check_user_feedback",)
BAKED_PATH = "/usr/local/bin/codeg-mcp-workspace"
OVERRIDE_PATH = "/usr/local/bin/codeg-mcp-workspace-override"
PAYLOAD = "deploy/codeg-mcp-workspace.py"
COMPOSE_OVERRIDE_BIND = {
    "type": "bind",
    "source": "../codeg-mcp-workspace.py",
    "target": OVERRIDE_PATH,
    "read_only": True,
    "bind": {"create_host_path": False},
}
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


def _old_aggregator_mount(source, target):
    return ("deploy-overrides" in source.split("/")
            or Path(source).name in {"codeg-mcp-workspace", "codeg-mcp-workspace.py"}
            or Path(target).name in {"codeg-mcp-workspace", "codeg-mcp-workspace.py"})


def _compose_errors(path):
    try:
        import yaml
    except ImportError:
        return ["PyYAML is required to check compose.control.yml (install python3-yaml)"]
    try:
        relay = yaml.safe_load(path.read_text(encoding="utf-8"))["services"]["mcp-relay"]
        env = relay["environment"]
        volumes = relay["volumes"]
        if not isinstance(env, dict) or not isinstance(volumes, list):
            raise ValueError("mcp-relay environment must be a mapping and volumes a list")
    except (OSError, yaml.YAMLError, KeyError, TypeError, ValueError) as exc:
        return ["cannot read mcp-relay service in %s: %s" % (path, exc)]

    errors = []
    if env.get("CODEG_MCP_BIN") != OVERRIDE_PATH:
        errors.append("mcp-relay CODEG_MCP_BIN=%r; expected bind target %r"
                      % (env.get("CODEG_MCP_BIN"), OVERRIDE_PATH))
    raw_blocked = env.get("CODEG_MCP_RELAY_BLOCKED_TOOLS")
    if not isinstance(raw_blocked, str) or {
            t.strip() for t in raw_blocked.split(",") if t.strip()} != set(EXPECTED_BLOCKED):
        errors.append("mcp-relay CODEG_MCP_RELAY_BLOCKED_TOOLS=%r; must pin %r"
                      % (raw_blocked, ",".join(EXPECTED_BLOCKED)))
    if "CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK" in env:
        errors.append("mcp-relay must not set CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK")
    if relay.get("entrypoint") != ["python3", "/usr/local/bin/codeg-mcp-relay"]:
        errors.append("mcp-relay entrypoint must run codeg-mcp-relay (including its startup gate)")

    override_mounts = []
    for vol in volumes:
        if isinstance(vol, str):
            source, sep, rest = vol.partition(":")
            target = rest.split(":", 1)[0] if sep else source
        elif isinstance(vol, dict):
            source, target = str(vol.get("source", "")), str(vol.get("target", ""))
        else:
            errors.append("mcp-relay has invalid volume: %r" % (vol,))
            continue
        if target == OVERRIDE_PATH:
            override_mounts.append(vol)
        elif _old_aggregator_mount(source, target):
            errors.append("mcp-relay still mounts host override/old aggregator: %s" % vol)
    if override_mounts != [COMPOSE_OVERRIDE_BIND]:
        errors.append("mcp-relay requires exactly one read-only repo override bind "
                      "%s -> %s with create_host_path: false; got %r"
                      % (COMPOSE_OVERRIDE_BIND["source"], OVERRIDE_PATH, override_mounts))
    for required in (
            "/tmp:/tmp",
            "/usr/local/bin/codeg-mcp:/usr/local/bin/codeg-mcp:ro",
            "/home/collin/bridge:/home/collin/bridge:rw"):
        if required not in volumes:
            errors.append("mcp-relay lost required mount: %s" % required)
    return errors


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
    ws_path = root / PAYLOAD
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

    if not os.access(ws_path, os.X_OK):
        errors.append("repo override bind source is not executable: %s" % ws_path)
    dockerfile = dockerfile_path.read_text(encoding="utf-8")
    control = _stage_text(dockerfile, "control")
    if not control:
        errors.append("Dockerfile has no 'AS control' stage")
    else:
        if OVERRIDE_PATH in control:
            errors.append("control stage must not populate bind-only path %s" % OVERRIDE_PATH)
        copy_ok = False
        for line in control.splitlines():
            if not line.upper().startswith("COPY "):
                continue
            args = [p for p in line.split()[1:] if not p.startswith("--")]
            if len(args) >= 2 and args[-2] == PAYLOAD \
                    and args[-1] == BAKED_PATH:
                copy_ok = True
                break
        if not copy_ok:
            errors.append(
                "control stage does not COPY %s to %s"
                % (PAYLOAD, BAKED_PATH))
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

    errors.extend(_compose_errors(compose_path))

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


def live_errors(container, repo_root=None):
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
    if env.get("CODEG_MCP_BIN") != OVERRIDE_PATH:
        errors.append("container CODEG_MCP_BIN=%r; expected %r"
                      % (env.get("CODEG_MCP_BIN"), OVERRIDE_PATH))
    if "CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK" in env:
        errors.append("container sets CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK; "
                      "the fail-loud startup gate must stay on")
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

    repo_path = (root / PAYLOAD).resolve()
    overrides = []
    for mount in doc.get("Mounts") or []:
        src = str(mount.get("Source") or "")
        target = str(mount.get("Destination") or "")
        if target == OVERRIDE_PATH:
            overrides.append(mount)
        elif _old_aggregator_mount(src, target):
            errors.append("container still mounts host override/old aggregator: %s" % src)
    if (len(overrides) != 1 or overrides[0].get("Type") != "bind"
            or overrides[0].get("Source") != str(repo_path)
            or overrides[0].get("RW") is not False):
        errors.append("container requires a read-only repo override bind %s -> %s; got %r"
                      % (repo_path, OVERRIDE_PATH, overrides))
        return errors
    if env.get("CODEG_MCP_BIN") != OVERRIDE_PATH:
        return errors
    try:
        repo_sha = hashlib.sha256(repo_path.read_bytes()).hexdigest()
    except OSError as exc:
        return errors + ["cannot read repo override source %s: %s" % (repo_path, exc)]

    inner = r"""
import hashlib, importlib.machinery, importlib.util, json, sys
sys.path.insert(0, "/usr/local/bin")
def load(name, path):
    loader = importlib.machinery.SourceFileLoader(name, path)
    spec = importlib.util.spec_from_loader(name, loader)
    mod = importlib.util.module_from_spec(spec)
    loader.exec_module(mod)
    return mod
ws_path = sys.argv[1]
relay = load("relay_live_check", "/usr/local/bin/codeg-mcp-relay")
problems = relay.aggregator_problems(ws_path)
if problems:
    sys.exit("; ".join(problems))
ws = load("ws_live_check", ws_path)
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
                  container, "python3", "-c", inner, OVERRIDE_PATH], timeout=90)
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
    args = parser.parse_args(argv)
    errors = static_errors()
    if not errors:
        print("PASS static: Dockerfile/compose/aggregator/relay/docs")
    if args.live:
        live = live_errors(args.container)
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
