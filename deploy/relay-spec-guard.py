#!/usr/bin/env python3
"""bridge-relay rebuild spec guard.

Single canonical rebuild entry.  Every rebuild decision is derived from the
golden JSON spec in deploy/watchdog/canonical/relay-rebuild-spec.json.

The live probe samples each declared port once. Rebuilds first boot the
locally pulled digest in a private network with no writable production mounts.
"""

from __future__ import annotations

import argparse
import datetime as _dt
import json
import os
import re
import shlex
import subprocess
import sys
import time
import uuid
from pathlib import Path
from typing import Any

REPO_ROOT = Path(__file__).resolve().parent.parent
DEFAULT_SPEC = REPO_ROOT / "deploy" / "watchdog" / "canonical" / "relay-rebuild-spec.json"
DEFAULT_EVIDENCE = REPO_ROOT / "reports" / "relay-spec-guard-20261211-evidence"

DOCKER = os.environ.get("RELAY_SPEC_GUARD_DOCKER", "docker")
CURL = os.environ.get("RELAY_SPEC_GUARD_CURL", "curl")
ENV_FILE = "/home/collin/.config/bridge/relay.env"
REPLACES_LABEL = 'org.stickland.bridge.relay-previous'
STATE_UNKNOWN = 75  # tell the staged deploy not to race a pending Docker mutation
RELAY_REPO = "ghcr.io/stickland1101/bridge-relay"
CONFIG = "/home/bridge/.config/bridge"
STATE = "/home/bridge/.local/state/bridge"
PINNED_ENV = {
    "HOME": "/home/bridge",
    "BRIDGE_BIN": "/usr/local/bin/bridge",
    "RELAY_POLICY_DIR": f"{CONFIG}/executors",
    "RELAY_CONTROL": f"{STATE}/relay-control.json",
    "RELAY_STATUS": f"{STATE}/relay-status.json",
}

# 控制面 bridge-relay 单进程托管的 relay 组端口 → 组名。18880(agent) 与
# 18881(colab) 是常驻组；18882 是 leased 运行时组 B（kaggle/modelscope/
# generic，reports/leased-runtime-20261203.md；2026-12-13 实况三组同时在线）。
# colab 18881 是控制面基线组，任何合法集合都必须含它——丢组即 SPEC-REJECT。
RELAY_GROUP_NAMES: dict[str, str] = {
    "18880": "agent",
    "18881": "colab",
    "18882": "kaggle",
}
REQUIRED_GROUP_PORT = "18881"


def parse_port_set(raw: Any) -> tuple[list[str], str]:
    """解析 env.RELAY_HEALTH_PORTS，返回 (ports, error)。

    只接受 RELAY_GROUP_NAMES 里的已知组端口：逗号分隔、升序、无重复、无空白，
    且必须包含基线 colab 组。未知端口一律拒绝（不接受额外探测端口或通配），
    因此端口集合与组名是一一固定的；health_urls 由这里返回的 ports 逐项派生。
    """
    if not isinstance(raw, str) or raw == "":
        return [], "必须是非空字符串"
    parts = raw.split(",")
    if any(part == "" or part != part.strip() for part in parts):
        return [], "不允许空项或空白"
    unknown = sorted({part for part in parts if part not in RELAY_GROUP_NAMES})
    if unknown:
        return [], f"未知 relay 组端口 {unknown}（已知 {sorted(RELAY_GROUP_NAMES)}）"
    if len(set(parts)) != len(parts):
        return [], "端口重复"
    if parts != sorted(parts, key=int):
        return [], "端口必须升序"
    if REQUIRED_GROUP_PORT not in parts:
        return [], f"缺少基线 colab 组 {REQUIRED_GROUP_PORT}"
    return parts, ""


class GuardError(Exception):
    pass


class DockerStateUnknown(GuardError):
    pass


def now_stamp() -> str:
    return _dt.datetime.now(_dt.timezone(_dt.timedelta(hours=8))).strftime("%Y%m%dT%H%M%S%z")


def out(msg: str = "") -> None:
    print(msg, flush=True)


def err(msg: str = "") -> None:
    print(msg, file=sys.stderr, flush=True)


def run(cmd: list[str], *, timeout: float = 60) -> tuple[int, str, str]:
    try:
        proc = subprocess.run(cmd, text=True, capture_output=True, check=False, timeout=timeout)
        return proc.returncode, proc.stdout, proc.stderr
    except subprocess.TimeoutExpired:
        if cmd[0] == DOCKER and cmd[1] in {'run', 'rename', 'stop', 'start', 'rm'}:
            raise DockerStateUnknown(f'docker {cmd[1]} timed out; inspect before retrying') from None
        return 1, '', f'{cmd[0]} timed out'
    except OSError as exc:
        return 1, '', f'{cmd[0]} unavailable: {type(exc).__name__}'


def load_spec(path: Path) -> dict[str, Any]:
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except Exception as exc:
        raise GuardError(f"SPEC-READ-FAIL {path}: {exc}") from exc
    if not isinstance(data, dict):
        raise GuardError(f"SPEC-SHAPE-FAIL {path}: top level is not an object")
    return data


def expected_field_diffs(spec: dict[str, Any]) -> list[str]:
    """Validate the golden spec itself against the pinned invariants."""
    diffs: list[str] = []

    def check(cond: bool, field: str, want: Any, got: Any) -> None:
        if not cond:
            diffs.append(f"{field}: want={want!r} got={got!r}")

    check(spec.get("schema") == "bridge-relay-rebuild-spec/v1",
          "schema", "bridge-relay-rebuild-spec/v1", spec.get("schema"))
    check(spec.get("container") == "bridge-relay",
          "container", "bridge-relay", spec.get("container"))
    check(spec.get("env_file") == ENV_FILE, "env_file", ENV_FILE, spec.get("env_file"))

    image = spec.get("image") if isinstance(spec.get("image"), dict) else {}
    check(image.get("source") == "ghcr", "image.source", "ghcr", image.get("source"))
    check(image.get("forbid_local_build") is True, "image.forbid_local_build", True,
          image.get("forbid_local_build"))
    check(image.get("env_override") == "BRIDGE_RELAY_IMAGE",
          "image.env_override", "BRIDGE_RELAY_IMAGE", image.get("env_override"))
    check(image.get("required_prefix") == "ghcr.io/stickland1101/",
          "image.required_prefix", "ghcr.io/stickland1101/", image.get("required_prefix"))
    check(isinstance(image.get("reference"), str)
          and image["reference"].startswith((RELAY_REPO + ":", RELAY_REPO + "@")),
          "image.reference", RELAY_REPO + ":<tag> or @<digest>", image.get("reference"))

    runtime = spec.get("runtime") if isinstance(spec.get("runtime"), dict) else {}
    check(runtime.get("network") == "host", "runtime.network", "host", runtime.get("network"))
    check(runtime.get("user") == "1000:1000", "runtime.user", "1000:1000", runtime.get("user"))
    check(runtime.get("restart") == "unless-stopped", "runtime.restart",
          "unless-stopped", runtime.get("restart"))
    check(runtime.get("init") is True, "runtime.init", True, runtime.get("init"))
    check(runtime.get("read_only") is True, "runtime.read_only", True, runtime.get("read_only"))
    check(runtime.get("tmpfs") == ["/tmp"], "runtime.tmpfs", ["/tmp"], runtime.get("tmpfs"))
    check(runtime.get("cap_drop") == ["ALL"], "runtime.cap_drop", ["ALL"], runtime.get("cap_drop"))
    check(runtime.get("security_opt") == ["no-new-privileges:true"],
          "runtime.security_opt", ["no-new-privileges:true"], runtime.get("security_opt"))
    check(runtime.get("pids_limit") == 256, "runtime.pids_limit", 256, runtime.get("pids_limit"))
    check(runtime.get("memory_bytes") == 536870912, "runtime.memory_bytes", 536870912,
          runtime.get("memory_bytes"))
    check(runtime.get("stop_timeout") == 15, "runtime.stop_timeout", 15, runtime.get("stop_timeout"))
    health = runtime.get("healthcheck") if isinstance(runtime.get("healthcheck"), dict) else {}
    check(health.get("cmd") == "/usr/local/bin/healthcheck",
          "runtime.healthcheck.cmd", "/usr/local/bin/healthcheck", health.get("cmd"))
    check(health.get("interval") == "15s", "runtime.healthcheck.interval", "15s", health.get("interval"))
    check(health.get("timeout") == "3s", "runtime.healthcheck.timeout", "3s", health.get("timeout"))
    check(health.get("retries") == 3, "runtime.healthcheck.retries", 3, health.get("retries"))
    check(health.get("start_period") == "5s", "runtime.healthcheck.start_period", "5s",
          health.get("start_period"))

    env = spec.get("env") if isinstance(spec.get("env"), dict) else {}
    for key, want in PINNED_ENV.items():
        check(env.get(key) == want, f"env.{key}", want, env.get(key))
    check(set(env) == set(PINNED_ENV) | {"RELAY_HEALTH_PORTS"},
          "env.keys", sorted(set(PINNED_ENV) | {"RELAY_HEALTH_PORTS"}), sorted(env))
    check(env.get("HOME") == runtime.get("home"),
          "env.HOME vs runtime.home", runtime.get("home"), env.get("HOME"))
    raw_ports = env.get("RELAY_HEALTH_PORTS")
    ports, ports_err = parse_port_set(raw_ports)
    check(not ports_err, "env.RELAY_HEALTH_PORTS",
          f"升序子集 of {sorted(RELAY_GROUP_NAMES)} 且必须含 {REQUIRED_GROUP_PORT}",
          f"{raw_ports!r} ({ports_err})" if ports_err else raw_ports)
    want_urls = [f"http://127.0.0.1:{p}/v1/health" for p in ports]

    check(spec.get("build_source", "docker-run") == "docker-run",
          "build_source", "docker-run", spec.get("build_source", "docker-run"))
    check("compose_file" not in spec, "compose_file", "<absent>", spec.get("compose_file", "<absent>"))
    forbidden = spec.get("forbidden_rebuild_paths") or []
    check("compose.relay.yml" in forbidden,
          "forbidden_rebuild_paths contains compose.relay.yml", True,
          "compose.relay.yml" in forbidden)
    check("local-docker-build" in forbidden,
          "forbidden_rebuild_paths contains local-docker-build", True,
          "local-docker-build" in forbidden)

    check(spec.get("entrypoint") == "/usr/local/bin/entrypoint",
          "entrypoint", "/usr/local/bin/entrypoint", spec.get("entrypoint"))
    check(spec.get("cmd") == ["relay"], "cmd", ["relay"], spec.get("cmd"))

    mounts = spec.get("mounts") or []
    want_mounts = {
        "/home/collin/.config/bridge:/home/bridge/.config/bridge:ro",
        "/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw",
    }
    got_mounts = {
        f"{m.get('source')}:{m.get('target')}:{m.get('mode')}"
        for m in mounts if isinstance(m, dict)
    }
    check(len(mounts) == 2 and got_mounts == want_mounts,
          "mounts", sorted(want_mounts), sorted(got_mounts))

    probes = spec.get("probes") if isinstance(spec.get("probes"), dict) else {}
    check(probes.get("uid") == "1000", "probes.uid", "1000", probes.get("uid"))
    check(probes.get("home") == "/home/bridge", "probes.home", "/home/bridge", probes.get("home"))
    check(probes.get("expected_http") == 200, "probes.expected_http", 200,
          probes.get("expected_http"))
    urls = probes.get("health_urls") or []
    check(not ports_err and urls == want_urls, "probes.health_urls",
          want_urls or "<needs a valid RELAY_HEALTH_PORTS set>", urls)
    return diffs


def validate_spec(spec: dict[str, Any]) -> int:
    diffs = expected_field_diffs(spec)
    if diffs:
        err("SPEC-REJECT: canonical spec invariants violated")
        for d in diffs:
            err(f"  DIFF {d}")
        return 1
    ports, _ = parse_port_set(spec.get("env", {}).get("RELAY_HEALTH_PORTS"))
    groups = ", ".join(f"{p}({RELAY_GROUP_NAMES[p]})" for p in ports)
    out(f"SPEC-OK: all pinned fields present and consistent；期待 relay 组 {groups}")
    return 0


def resolved_image(spec: dict[str, Any]) -> str:
    image = spec["image"]
    env_name = image.get("env_override")
    value = os.environ.get(env_name) if env_name else None
    image_ref = value or image["reference"]
    if not image_ref.startswith((RELAY_REPO + ":", RELAY_REPO + "@")):
        raise GuardError(f"IMAGE-REJECT: expected the {RELAY_REPO} repository")
    for bad in image.get("forbidden_substrings", []):
        if bad in image_ref:
            raise GuardError(f"IMAGE-REJECT {image_ref!r} contains forbidden substring {bad!r}")
    return image_ref


def docker_run_args(spec: dict[str, Any], *, smoke_name: str | None = None) -> list[str]:
    rt = spec["runtime"]
    env = spec["env"]
    hc = rt["healthcheck"]
    args = [
        "run", "-d", "--pull=never", "--name", smoke_name or spec["container"],
        "--network", "none" if smoke_name else rt["network"],
        "--user", rt["user"],
        "--env-file", spec["env_file"],
        "--restart", "no" if smoke_name else rt["restart"],
        "--memory", str(rt["memory_bytes"]),
    ]
    if rt["init"]:
        args.append("--init")
    if rt["read_only"]:
        args.append("--read-only")
    for key in sorted(env):
        args += ["-e", f"{key}={env[key]}"]
    for p in rt["tmpfs"]:
        args += ["--tmpfs", p]
    for cap in rt["cap_drop"]:
        args += ["--cap-drop", cap]
    for sec in rt["security_opt"]:
        args += ["--security-opt", sec]
    args += ["--pids-limit", str(rt["pids_limit"])]
    args += ["--stop-timeout", str(rt["stop_timeout"])]
    args += ["--health-cmd", hc["cmd"]]
    args += ["--health-interval", hc["interval"]]
    args += ["--health-timeout", hc["timeout"]]
    args += ["--health-retries", str(hc["retries"])]
    args += ["--health-start-period", hc["start_period"]]
    for m in spec["mounts"]:
        if not smoke_name or m["mode"] == "ro":
            mode = ",readonly" if m["mode"] == "ro" else ""
            args += ["--mount", f"type=bind,src={m['source']},dst={m['target']}{mode}"]
    if smoke_name:
        args += ["--tmpfs", f"{STATE}:rw,uid=1000,gid=1000,mode=0700,size=16m"]
    args += ["--entrypoint", spec["entrypoint"]]
    args.append(resolved_image(spec))
    args += list(spec["cmd"])
    return args


def as_list(value: Any) -> list[str]:
    if value is None:
        return []
    if isinstance(value, list):
        return [str(v) for v in value]
    return [str(value)]


def inspect_container(container: str) -> tuple[int, str, str]:
    return run([DOCKER, 'container', 'inspect', container])


def container_or_missing(name: str) -> dict[str, Any] | None:
    rc, raw, stderr = inspect_container(name)
    if rc and 'no such container' in stderr.lower():
        return None
    if not rc:
        try:
            doc = json.loads(raw)[0]
            if re.fullmatch(r'[a-f0-9]{64}', doc['Id']):
                return doc
        except (KeyError, IndexError, TypeError, ValueError):
            pass
    raise DockerStateUnknown(f'cannot establish Docker container state for {name}')


def inspect_diffs(spec: dict[str, Any], raw: str) -> list[str]:
    try:
        doc = json.loads(raw)
    except Exception as exc:  # pragma: no cover - defensive
        return [f"inspect-json: unparseable ({exc})"]
    if isinstance(doc, list):
        doc = doc[0] if doc else {}
    cfg = doc.get("Config") or {}
    host = doc.get("HostConfig") or {}
    labels = cfg.get("Labels") or {}
    env = {e.split("=", 1)[0]: e.split("=", 1)[1] for e in as_list(cfg.get("Env")) if "=" in e}
    rt = spec["runtime"]
    diffs: list[str] = []

    def cmp(field: str, want: Any, got: Any) -> None:
        if want != got:
            diffs.append(f"{field}: want={want!r} got={got!r}")

    cmp("Config.User", rt["user"], cfg.get("User") or "")
    cmp("HostConfig.NetworkMode", rt["network"], host.get("NetworkMode"))
    cmp("HostConfig.RestartPolicy.Name", rt["restart"],
        (host.get("RestartPolicy") or {}).get("Name"))
    cmp("HostConfig.Init", True, bool(host.get("Init")))
    cmp("HostConfig.ReadonlyRootfs", True, bool(host.get("ReadonlyRootfs")))
    cmp("HostConfig.PidsLimit", rt["pids_limit"], host.get("PidsLimit"))
    cmp("HostConfig.Memory", rt["memory_bytes"], host.get("Memory"))
    cmp("Config.StopTimeout", rt["stop_timeout"], cfg.get("StopTimeout"))
    cmp("Config.Entrypoint", as_list(spec["entrypoint"]), as_list(cfg.get("Entrypoint")))
    cmp("Config.Cmd", as_list(spec["cmd"]), as_list(cfg.get("Cmd")))
    for key, want in spec["env"].items():
        cmp(f"Config.Env[{key}]", want, env.get(key))
    # .Image is a local config ID; .Config.Image records the requested reference.
    image = cfg.get("Image") or ""
    selected = os.environ.get(spec["image"]["env_override"])
    if selected:
        cmp("Config.Image", resolved_image(spec), image)
    else:
        cmp("Config.Image repository", True, image.startswith((RELAY_REPO + ":", RELAY_REPO + "@")))
    want_binds = sorted(f"{m['source']}:{m['target']}:{m['mode']}" for m in spec["mounts"])
    got_binds = sorted(f"{m['Source']}:{m['Destination']}:{'rw' if m['RW'] else 'ro'}"
                       for m in doc.get("Mounts", []) if m.get("Type") == "bind")
    cmp("Mounts(bind)", want_binds, got_binds)
    cmp("HostConfig.Tmpfs", sorted(rt["tmpfs"]), sorted(host.get("Tmpfs") or {}))
    cmp("HostConfig.CapDrop", sorted(rt["cap_drop"]), sorted(as_list(host.get("CapDrop"))))
    cmp("HostConfig.SecurityOpt", sorted(rt["security_opt"]), sorted(as_list(host.get("SecurityOpt"))))
    compose_labels = [k for k in labels if str(k).startswith("com.docker.compose.")]
    if compose_labels:
        diffs.append(f"compose-managed: forbidden labels present {sorted(compose_labels)}")
    hc = (cfg.get("Healthcheck") or {}).get("Test") or []
    if as_list(hc) != ["CMD-SHELL", spec["runtime"]["healthcheck"]["cmd"]] and \
       as_list(hc) != ["CMD", spec["runtime"]["healthcheck"]["cmd"]]:
        diffs.append(
            f"Config.Healthcheck.Test: want CMD[/usr/local/bin/healthcheck] got={as_list(hc)}"
        )
    return diffs


def check_container(spec: dict[str, Any]) -> tuple[int, list[str]]:
    rc, raw, stderr = inspect_container(spec["container"])
    if rc != 0:
        return 1, [f"container.exists: inspect rc={rc} stderr={stderr.strip()[:200]}"]
    diffs = inspect_diffs(spec, raw)
    return (1 if diffs else 0), diffs


def print_diffs(title: str, diffs: list[str]) -> None:
    err(title)
    for d in diffs:
        err(f"  DIFF {d}")


def make_snapshot(spec: dict[str, Any], evidence_dir: Path) -> list[Path]:
    evidence_dir.mkdir(parents=True, exist_ok=True)
    stamp = now_stamp() + "-" + uuid.uuid4().hex[:8]
    base = evidence_dir / f"{stamp}-{spec['container']}"
    paths: list[Path] = []
    rc, raw, stderr = inspect_container(spec["container"])
    p = base.with_name(base.name + "-inspect.json")
    p.write_text(raw if rc == 0 else json.dumps({"inspect_rc": rc, "stderr": stderr}, ensure_ascii=False),
                 encoding="utf-8")
    paths.append(p)
    rc2, ps_out, ps_err = run([DOCKER, "ps", "-a", "--filter",
                              f"name={spec['container']}", "--format",
                              "{{.ID}}\t{{.Names}}\t{{.Image}}\t{{.Status}}"])
    p2 = base.with_name(base.name + "-ps.txt")
    p2.write_text(f"ps_rc={rc2}\n{ps_out}{ps_err}", encoding="utf-8")
    paths.append(p2)
    for p3 in paths:
        out(f"SNAPSHOT {p3}")
    return paths


def probe_container(spec: dict[str, Any]) -> int:
    container = spec["container"]
    probes = spec["probes"]
    failed = False
    rc, stdout, stderr = run([
        DOCKER, "exec", container, "/bin/sh", "-c",
        "set -eu; "
        "uid=$(id -u); "
        f'[ "$uid" = "{probes["uid"]}" ] || {{ echo "UID=$uid want={probes["uid"]}"; exit 2; }}; '
        f'[ "${{HOME:-}}" = "{probes["home"]}" ] || '
        f'{{ echo "HOME=${{HOME:-<unset>}} want={probes["home"]}"; exit 3; }}; '
        'set -- "$HOME"/.config/bridge/*.token; '
        '[ "$#" -gt 0 ] && [ -r "$1" ] || '
        '{ echo "token_file under $HOME/.config/bridge not readable"; exit 4; }; '
        'echo "UID=$uid HOME=$HOME token_file=OK"',
    ])
    if rc != 0:
        err(f"PROBE-FAIL in-container rc={rc} stdout={stdout.strip()!r} stderr={stderr.strip()[:200]!r}")
        failed = True
    else:
        out(f"PROBE-OK in-container {stdout.strip()}")

    # Probe every declared health port once; no repeated attempt or early exit
    # that would hide a later port's state (agent/colab/kaggle 三组逐项验).
    for url in probes["health_urls"]:
        rc, stdout, stderr = run([CURL, "--max-time", "5", "-sS", "-o", os.devnull, "-w", "%{http_code}", url])
        code = stdout.strip()
        if rc != 0 or code != str(probes["expected_http"]):
            err(f"PROBE-FAIL http url={url} rc={rc} code={code!r} stderr={stderr.strip()[:200]!r}")
            failed = True
        else:
            out(f"PROBE-OK http url={url} code={code}")
    return 1 if failed else 0


def smoke_container(spec: dict[str, Any]) -> None:
    """Start the real entrypoint as 1000:1000, with isolated ports/state."""
    if not re.fullmatch(re.escape(RELAY_REPO) + r"@sha256:[a-f0-9]{64}", resolved_image(spec)):
        raise GuardError("IMAGE-REJECT: smoke/rebuild requires BRIDGE_RELAY_IMAGE=<GHCR digest>")
    name = 'bridge-relay-smoke-' + uuid.uuid4().hex[:12]
    try:
        rc, _, _ = run([DOCKER, *docker_run_args(spec, smoke_name=name)])
    except DockerStateUnknown:
        raise DockerStateUnknown(f'{name} may still be starting; inspect before cleanup') from None
    try:
        if rc:
            raise GuardError("RELAY-SMOKE-FAIL: check local digest, relay.env and policy mount")
        for _ in range(15):
            rc, _, _ = run([DOCKER, "exec", name, "/bin/sh", "-ec",
                            f'test -s "{spec["env"]["RELAY_STATUS"]}" && /usr/local/bin/healthcheck'], timeout=8)
            if rc == 0:
                break
            time.sleep(1)
        else:
            raise GuardError('RELAY-SMOKE-FAIL: isolated relay did not serve every declared port')
    finally:
        rc, _, stderr = run([DOCKER, 'rm', '-f', name])
        if rc and 'no such container' not in stderr.lower():
            raise DockerStateUnknown(f'could not clean up isolated smoke container {name}')
    out('RELAY-SMOKE-OK: isolated listener set, uid=1000:1000')


def cmd_smoke(spec: dict[str, Any], args: argparse.Namespace) -> int:
    rc = validate_spec(spec)
    if not rc:
        smoke_container(spec)
    return rc


def do_rebuild(spec: dict[str, Any], evidence_dir: Path, reason: str | None,
               previous: str | None = None, expected_id: str | None = None) -> int:
    if reason:
        err(f"MANUAL-BYPASS reason={reason!r} (explicit fallback marker recorded)")
    name = spec['container']
    saved = previous or name + '-previous-' + uuid.uuid4().hex[:12]
    args = [DOCKER, 'run', '--label', f'{REPLACES_LABEL}={saved}', *docker_run_args(spec)[1:]]
    smoke_container(spec)
    make_snapshot(spec, evidence_dir)
    # Keep the old container, not just its tag. Use its ID so name reuse by
    # another launcher cannot cause us to stop or remove the wrong relay.
    original = container_or_missing(name)
    if original is None or (expected_id and
                            (original['Id'] != expected_id or not original['State']['Running'])):
        raise GuardError('REBUILD-FAIL: incumbent missing or changed; no replacement started')
    if any(k.startswith('com.docker.compose.') for k in (original['Config'].get('Labels') or {})):
        raise GuardError('REBUILD-FAIL: refusing to replace a Compose-managed relay')
    original_id = original['Id']
    rc, _, _ = run([DOCKER, 'rename', original_id, saved])
    if rc:
        raise GuardError('REBUILD-FAIL: cannot reserve existing relay; no replacement started')
    rc, _, _ = run([DOCKER, 'stop', original_id])
    if rc:
        run([DOCKER, 'rename', original_id, name])
        raise GuardError(f'REBUILD-FAIL: cannot stop old relay; original ID={original_id}')
    out(f"REBUILD docker-run {shlex.join(args)}")
    rc, _, _ = run(args)
    if not rc:
        for _ in range(15):
            rc, _, _ = run([DOCKER, "exec", name, "/usr/local/bin/healthcheck"], timeout=8)
            if not rc:
                break
            time.sleep(1)
    if not rc and check_container(spec)[0] == 0 and probe_container(spec) == 0:
        out(f"REBUILD-OK container={name} image={resolved_image(spec)} previous={saved}")
        return 0
    # A separate launcher might have taken the name after our rename. Never
    # remove or start an unowned container when recovering a failed run.
    replacement = container_or_missing(name)
    if replacement is not None:
        labels = replacement['Config'].get('Labels') or {}
        if labels.get(REPLACES_LABEL) != saved:
            raise GuardError(f'REBUILD-FAIL: unexpected container at {name}; original retained as {saved}')
        rm_rc, _, _ = run([DOCKER, 'rm', '-f', replacement['Id']])
        if rm_rc:
            raise GuardError(f'REBUILD-FAIL: cannot remove replacement; original retained as {saved}')
    rename_rc, _, _ = run([DOCKER, 'rename', original_id, name])
    if rename_rc and container_or_missing(name) is not None:
        raise GuardError(f'REBUILD-FAIL: {name} still exists; original retained as {saved}')
    start_rc, _, _ = run([DOCKER, 'start', original_id])
    err(f"REBUILD-FAIL: relay restore rename_rc={rename_rc} start_rc={start_rc}; saved={saved}")
    return 2


def cmd_plan(spec: dict[str, Any], args: argparse.Namespace) -> int:
    rc = validate_spec(spec)
    if rc:
        return rc
    out("SPEC-TABLE")
    out(f"  container   = {spec['container']}")
    out(f"  image       = {resolved_image(spec)} (source={spec['image']['source']}, no local build)")
    for k, v in spec["runtime"].items():
        out(f"  runtime.{k} = {v}")
    for k, v in spec["env"].items():
        out(f"  env.{k} = {v}")
    out(f"  entrypoint  = {spec['entrypoint']}")
    out(f"  cmd         = {spec['cmd']}")
    for m in spec["mounts"]:
        out(f"  mount       = {m['source']}:{m['target']}:{m['mode']}")
    out(f"DOCKER-RUN {shlex.join([DOCKER] + docker_run_args(spec))}")
    return 0


def cmd_manual_plan(spec: dict[str, Any], args: argparse.Namespace) -> int:
    if not args.manual_bypass:
        err("MANUAL-BYPASS-REJECT: fallback requires --manual-bypass '<ticket/reason>'")
        return 2
    if os.environ.get("RELAY_SPEC_GUARD_MANUAL_BYPASS") != "1":
        err("MANUAL-BYPASS-REJECT: set RELAY_SPEC_GUARD_MANUAL_BYPASS=1 to acknowledge fallback")
        return 2
    err(f"MANUAL-BYPASS-ACK reason={args.manual_bypass!r}")
    return cmd_plan(spec, args)


def cmd_check(spec: dict[str, Any], args: argparse.Namespace) -> int:
    rc = validate_spec(spec)
    if rc:
        return rc
    rc, diffs = check_container(spec)
    if rc:
        print_diffs("DRIFT-DETECTED", diffs)
        return 1
    out("CHECK-OK: live container matches canonical spec")
    return 0


def cmd_snapshot(spec: dict[str, Any], args: argparse.Namespace) -> int:
    rc = validate_spec(spec)
    if rc:
        return rc
    make_snapshot(spec, args.evidence_dir)
    return 0


def cmd_probe(spec: dict[str, Any], args: argparse.Namespace) -> int:
    rc = validate_spec(spec)
    if rc:
        return rc
    return probe_container(spec)


def cmd_rebuild(spec: dict[str, Any], args: argparse.Namespace) -> int:
    rc = validate_spec(spec)
    if rc:
        return rc
    return do_rebuild(spec, args.evidence_dir, args.manual_bypass, args.previous, args.expected_id)


def cmd_guard(spec: dict[str, Any], args: argparse.Namespace) -> int:
    rc = validate_spec(spec)
    if rc:
        return rc
    rc, diffs = check_container(spec)
    if rc == 0:
        out("GUARD-CHECK-OK: no drift")
        return probe_container(spec)
    err("GUARD-ALERT: relay spec drift detected; self-healing from canonical spec")
    print_diffs("GUARD-DRIFT", diffs)
    rc = do_rebuild(spec, args.evidence_dir, None)
    if rc != 0:
        err(f"GUARD-SELF-HEAL-FAIL rc={rc}; snapshot retained in {args.evidence_dir}")
        return rc
    out("GUARD-SELF-HEAL-OK: rebuilt and probed against canonical spec")
    return 0


def parse_args(argv: list[str]) -> argparse.Namespace:
    p = argparse.ArgumentParser(prog="relay-spec-guard.py")
    p.add_argument("mode", choices=["plan", "manual-plan", "check", "snapshot", "probe",
                                    "smoke", "rebuild", "guard"])
    p.add_argument("--spec", type=Path, help="test-only spec override")
    p.add_argument("--evidence-dir", type=Path, default=DEFAULT_EVIDENCE)
    p.add_argument("--manual-bypass", help="explicit reason for emergency manual fallback")
    p.add_argument("--previous", help="reserve the stopped relay under bridge-relay-previous-<12 hex>")
    p.add_argument('--expected-id', help='rebuild only if the incumbent container ID matches')
    args = p.parse_args(argv)
    if args.previous and (args.mode != 'rebuild' or not re.fullmatch(
            r'bridge-relay-previous-[a-f0-9]{12}', args.previous)):
        p.error('--previous requires rebuild and bridge-relay-previous-<12 hex>')
    if args.expected_id and (args.mode != 'rebuild' or not re.fullmatch(r'[a-f0-9]{64}', args.expected_id)):
        p.error('--expected-id requires rebuild and a full container ID')
    if args.spec and os.environ.get("RELAY_SPEC_GUARD_TEST_MODE") != "1":
        p.error("--spec is test-only; set RELAY_SPEC_GUARD_TEST_MODE=1")
    return args


def main(argv: list[str] | None = None) -> int:
    # Inspect snapshots may contain env-file values. Never make them world-readable.
    os.umask(0o077)
    args = parse_args(sys.argv[1:] if argv is None else argv)
    spec_path = args.spec or DEFAULT_SPEC
    try:
        spec = load_spec(spec_path)
    except GuardError as exc:
        err(str(exc))
        return 2
    handlers = {
        "plan": cmd_plan,
        "manual-plan": cmd_manual_plan,
        "check": cmd_check,
        "snapshot": cmd_snapshot,
        "probe": cmd_probe,
        "smoke": cmd_smoke,
        "rebuild": cmd_rebuild,
        "guard": cmd_guard,
    }
    try:
        return handlers[args.mode](spec, args)
    except DockerStateUnknown as exc:
        err(f'RELAY-STATE-UNKNOWN: {exc}')
        return STATE_UNKNOWN
    except GuardError as exc:
        err(str(exc))
        return 2


if __name__ == "__main__":
    sys.exit(main())
