#!/usr/bin/env python3
"""Bad-spec injection regression + baseline/candidate bilateral reconciliation.

Runs entirely against a fake docker/curl shim; it never touches a real daemon.
No timed waits, no repeated attempts, no omitted cases, no relaxed assertions.
"""

from __future__ import annotations

import json
import os
import shlex
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parent.parent
GUARD = ROOT / "deploy" / "relay-spec-guard.py"
SPEC = ROOT / "deploy" / "watchdog" / "canonical" / "relay-rebuild-spec.json"
RELAY_ENV_FILE = "/home/collin/.config/bridge/relay.env"
POLICY_DIR_ENV = "RELAY_POLICY_DIR=/home/bridge/.config/bridge/executors"

# Keep the exact canonical path in spec validation and Docker argv. Only the
# host-file preflight reads the fixture, never /home/collin on the test host.
TEST_GUARD = """
import runpy, sys
from pathlib import Path
from unittest.mock import patch
script, fixture = sys.argv[1:3]
sys.argv = [script, *sys.argv[3:]]
main = runpy.run_path(script)['main']
check = main.__globals__['check_rebuild_env_file']
def check_fixture(path):
    assert path == Path('/home/collin/.config/bridge/relay.env'), path
    check(Path(fixture))
with patch.dict(main.__globals__, check_rebuild_env_file=check_fixture):
    sys.exit(main())
"""

FAKE_DOCKER = r'''#!/bin/sh
set -eu
TMP="__TMP__"
STATE="$TMP/state.json"
CMD="${1:-}"
case "$CMD" in
  inspect)
    [ "${2:-}" = "bridge-relay" ] || { echo "unexpected inspect target: ${2:-}" >&2; exit 90; }
    /bin/cat "$STATE"
    /bin/cat "$TMP/inspect_rc" 2>/dev/null || true
    ;;
  ps)
    /bin/echo "fake-ps-bridge-relay"
    ;;
  rm)
    [ "${2:-}" = "-f" ] && [ "${3:-}" = "bridge-relay" ] || { echo "unexpected rm" >&2; exit 90; }
    /bin/echo "$*" >> "$TMP/rm-args.txt"
    /bin/echo '{"Config":{},"HostConfig":{},"Image":"","_exists":false,"_inspect_rc":1}' > "$STATE"
    ;;
  run)
    shift
    /bin/echo "$@" >> "$TMP/run-args.txt"
    user=""; home=""; envs=""; network=""; restart=""; init=false; entrypoint=""; image=""; cmd=""; compose=false
    while [ "$#" -gt 0 ]; do
      case "$1" in
        --user) user="$2"; shift 2 ;;
        --env-file)
          [ "$2" = /home/collin/.config/bridge/relay.env ] || exit 91
          [ -r "$TMP/relay.env" ] || exit 92
          shift 2 ;;
        --network) network="$2"; shift 2 ;;
        --restart) restart="$2"; shift 2 ;;
        --init) init=true; shift ;;
        --entrypoint) entrypoint="$2"; shift 2 ;;
        -e) case "$2" in HOME=*) home="${2#HOME=}" ;; esac; envs="$envs${envs:+|}$2"; shift 2 ;;
        -v|--health-cmd|--health-interval|--health-timeout|--health-retries|--health-start-period|--tmpfs|--cap-drop|--security-opt|--pids-limit|--stop-timeout) shift 2 ;;
        -d|--read-only) shift ;;
        --name) shift 2 ;;
        *) if [ -z "$image" ]; then image="$1"; else cmd="$cmd $1"; fi; shift ;;
      esac
    done
    /usr/bin/python3 - "$STATE" "$user" "$home" "$envs" "$network" "$restart" "$init" "$entrypoint" "$image" "$cmd" <<'PY'
import json, sys
p, user, home, envs, network, restart, init, entrypoint, image, cmd = sys.argv[1:]
doc = {
  "Config": {
    "User": user,
    "Env": [e for e in envs.split("|") if e],
    "Entrypoint": [entrypoint],
    "Cmd": cmd.split(),
    "Labels": {},
    "Healthcheck": {"Test": ["CMD", "/usr/local/bin/healthcheck"]},
    "Image": image,
  },
  "HostConfig": {
    "NetworkMode": network,
    "RestartPolicy": {"Name": restart},
    "Init": init == "true",
    "ReadonlyRootfs": True,
    "PidsLimit": 256,
    "StopTimeout": 15,
    "Binds": [
      "/home/collin/.config/bridge:/home/bridge/.config/bridge:ro",
      "/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw",
    ],
    "Tmpfs": ["/tmp"],
    "CapDrop": ["ALL"],
    "SecurityOpt": ["no-new-privileges:true"],
  },
  "Image": image,
  "_exists": True,
  "_inspect_rc": 0,
}
open(p, "w").write(json.dumps(doc))
PY
    ;;
  exec)
    [ "${2:-}" = "bridge-relay" ] || exit 90
    /usr/bin/python3 - "$STATE" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
env = dict(e.split("=", 1) for e in doc["Config"]["Env"] if "=" in e)
if doc["Config"].get("User") != "1000:1000":
    print("UID=" + str(doc["Config"].get("User")) + " want=1000")
    raise SystemExit(2)
if env.get("HOME") != "/home/bridge":
    print("HOME=" + repr(env.get("HOME")) + " want=/home/bridge")
    raise SystemExit(3)
if not doc.get("_token_ok", True):
    print("token_file under /home/bridge/.config/bridge not readable")
    raise SystemExit(4)
print("UID=1000 HOME=/home/bridge token_file=OK")
PY
    ;;
  *) echo "unsupported fake docker cmd: $CMD" >&2; exit 90 ;;
esac
'''

FAKE_CURL = r'''#!/bin/sh
set -eu
TMP="__TMP__"
/bin/echo "$*" >> "$TMP/curl-args.txt"
code=$(/bin/cat "$TMP/curl_mode" 2>/dev/null || /bin/echo 200)
/bin/echo "$code"
[ "$code" = "200" ]
'''


def write_text(path: Path, text: str, mode: int = 0o644) -> None:
    path.write_text(text, encoding="utf-8")
    path.chmod(mode)


def good_state() -> dict[str, Any]:
    return {
        "Config": {
            "User": "1000:1000",
            "Env": ["HOME=/home/bridge", "RELAY_HEALTH_PORTS=18880,18881,18882", POLICY_DIR_ENV],
            "Entrypoint": ["/usr/local/bin/entrypoint"],
            "Cmd": ["relay"],
            "Labels": {},
            "Healthcheck": {"Test": ["CMD", "/usr/local/bin/healthcheck"]},
            "Image": "ghcr.io/stickland1101/bridge-relay:latest",
        },
        "HostConfig": {
            "NetworkMode": "host",
            "RestartPolicy": {"Name": "unless-stopped"},
            "Init": True,
            "ReadonlyRootfs": True,
            "PidsLimit": 256,
            "StopTimeout": 15,
            "Binds": [
                "/home/collin/.config/bridge:/home/bridge/.config/bridge:ro",
                "/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw",
            ],
            "Tmpfs": ["/tmp"],
            "CapDrop": ["ALL"],
            "SecurityOpt": ["no-new-privileges:true"],
        },
        "Image": "ghcr.io/stickland1101/bridge-relay:latest",
        "_exists": True,
        "_inspect_rc": 0,
        "_token_ok": True,
    }


def drift_state() -> dict[str, Any]:
    doc = good_state()
    # Reproduces the known bad rebuild shape: root, no HOME, compose-managed labels.
    doc["Config"]["User"] = "root"
    doc["Config"]["Env"] = ["RELAY_HEALTH_PORTS=19000,19001", "TEST_SECRET=fixture-secret-only"]
    doc["Config"]["Labels"] = {
        "com.docker.compose.project": "bridge",
        "com.docker.compose.service": "relay",
    }
    doc["Config"]["Entrypoint"] = ["/usr/local/bin/bridge"]
    doc["Config"]["Cmd"] = ["control"]
    doc["HostConfig"]["NetworkMode"] = "bridge"
    doc["HostConfig"]["RestartPolicy"]["Name"] = "no"
    doc["HostConfig"]["Init"] = False
    doc["Config"]["Image"] = "bridge-relay:local"
    doc["Image"] = "bridge-relay:local"
    return doc


def set_state(tmp: Path, state: dict[str, Any]) -> None:
    (tmp / "state.json").write_text(json.dumps(state), encoding="utf-8")
    rc_file = tmp / "inspect_rc"
    if rc_file.exists():
        rc_file.unlink()


def guard_env(tmp: Path, spec_override: Path | None = None) -> dict[str, str]:
    env = os.environ.copy()
    env.update({
        "RELAY_SPEC_GUARD_DOCKER": str(tmp / "docker"),
        "RELAY_SPEC_GUARD_CURL": str(tmp / "curl"),
        "RELAY_SPEC_GUARD_TEST_MODE": "1",
    })
    if spec_override is not None:
        env["RELAY_SPEC_GUARD_SPEC_OVERRIDE"] = str(spec_override)
    else:
        env.pop("RELAY_SPEC_GUARD_SPEC_OVERRIDE", None)
    return env


def invoke_guard(tmp: Path, mode: str, spec_override: Path | None = None,
                 extra: list[str] | None = None) -> tuple[int, str, str]:
    cmd = [sys.executable, str(GUARD), mode]
    if spec_override is not None:
        cmd += ["--spec", str(spec_override)]
    cmd += ["--evidence-dir", str(tmp / "evidence")]
    cmd += extra or []
    return subprocess.run(cmd, text=True, capture_output=True, env=guard_env(tmp, spec_override), check=False).returncode, "", ""


def capture_guard(tmp: Path, mode: str, spec_override: Path | None = None,
                  extra: list[str] | None = None,
                  manual: bool = False) -> tuple[int, str, str]:
    cmd = [sys.executable, "-c", TEST_GUARD, str(GUARD), str(tmp / "relay.env"), mode]
    if spec_override is not None:
        cmd += ["--spec", str(spec_override)]
    cmd += ["--evidence-dir", str(tmp / "evidence")]
    cmd += extra or []
    env = guard_env(tmp, spec_override)
    if manual:
        env["RELAY_SPEC_GUARD_MANUAL_BYPASS"] = "1"
    proc = subprocess.run(cmd, text=True, capture_output=True, env=env, check=False)
    return proc.returncode, proc.stdout, proc.stderr


def pinned_run_args(args: list[str]) -> bool:
    def exactly_one_pair(flag: str, want: str) -> bool:
        return args.count(flag) == 1 and args[args.index(flag) + 1:args.index(flag) + 2] == [want]

    return (exactly_one_pair("--user", "1000:1000")
            and exactly_one_pair("--env-file", RELAY_ENV_FILE)
            and POLICY_DIR_ENV in args)


def mutated_spec(tmp: Path, name: str, mutate, prefix: str = "bad") -> Path:
    data = json.loads(SPEC.read_text(encoding="utf-8"))
    mutate(data)
    path = tmp / f"{prefix}-{name}.json"
    path.write_text(json.dumps(data, ensure_ascii=False), encoding="utf-8")
    return path


def inject_missing_home(d: dict[str, Any]) -> None:
    d["env"].pop("HOME", None)


def inject_root_user(d: dict[str, Any]) -> None:
    d["runtime"]["user"] = "0:0"


def inject_compose_path(d: dict[str, Any]) -> None:
    d["build_source"] = "compose"
    d["compose_file"] = "compose.relay.yml"


def _set_ports(d: dict[str, Any], ports: str) -> None:
    d["env"]["RELAY_HEALTH_PORTS"] = ports
    d["probes"]["health_urls"] = [f"http://127.0.0.1:{p}/v1/health" for p in ports.split(",")]


def inject_url_missing_port(d: dict[str, Any]) -> None:
    """端口声明 18882，但 health_urls 少探这一组（端口/组名错配）。"""
    d["probes"]["health_urls"] = [u for u in d["probes"]["health_urls"] if "18882" not in u]


def inject_url_extra_unknown(d: dict[str, Any]) -> None:
    """端口只声明三组，却多探一个未知的 18883（未声明的组/后端）。"""
    d["probes"]["health_urls"].append("http://127.0.0.1:18883/v1/health")


def inject_url_swap_18880_18881(d: dict[str, Any]) -> None:
    """组端口集合合法，但两组 health_urls 顺序错位（组名/后端错配）。"""
    urls = d["probes"]["health_urls"]
    urls[0], urls[1] = urls[1], urls[0]


def inject_unknown_port(d: dict[str, Any]) -> None:
    """多出一个未注册的端口 18890。"""
    _set_ports(d, "18881,18882,18890")


def inject_missing_colab(d: dict[str, Any]) -> None:
    """丢掉基线 colab 组 18881（agent+kaggle 不能代替它）。"""
    _set_ports(d, "18880,18882")


def inject_duplicate_port(d: dict[str, Any]) -> None:
    _set_ports(d, "18880,18881,18881,18882")


def inject_unsorted_ports(d: dict[str, Any]) -> None:
    _set_ports(d, "18881,18880,18882")


def inject_agent_only_port(d: dict[str, Any]) -> None:
    """18880 单端口：不是合法子集（缺基线 colab 组）。"""
    _set_ports(d, "18880")


def enable_agent_group(d: dict[str, Any]) -> None:
    """既有合法子集：agent + colab（不含 kaggle）。"""
    _set_ports(d, "18880,18881")


def colab_only_group(d: dict[str, Any]) -> None:
    """既有合法子集：只跑 colab 组。"""
    _set_ports(d, "18881")


def colab_kaggle_groups(d: dict[str, Any]) -> None:
    """合法子集：colab + kaggle（无 agent 组）。"""
    _set_ports(d, "18881,18882")


def _set_ports_three(d: dict[str, Any]) -> None:
    """canonical 默认三组（agent + colab + kaggle）。"""
    _set_ports(d, "18880,18881,18882")


def legacy_accepts(_spec: dict[str, Any]) -> bool:
    """Baseline behavior: pre-guard ad-hoc path never rejected a spec."""
    return True


def line(label: str, ok: bool, detail: str = "") -> None:
    print(f"[{'PASS' if ok else 'FAIL'}] {label}{(' :: ' + detail) if detail else ''}")
    if not ok:
        raise AssertionError(label)


def main() -> int:
    tmp = Path(tempfile.mkdtemp(prefix="relay-spec-guard-regress-"))
    write_text(tmp / "docker", FAKE_DOCKER.replace("__TMP__", str(tmp)), 0o755)
    write_text(tmp / "curl", FAKE_CURL.replace("__TMP__", str(tmp)), 0o755)
    (tmp / "curl_mode").write_text("200", encoding="utf-8")
    run_args = tmp / "run-args.txt"
    curl_args = tmp / "curl-args.txt"
    evidence = tmp / "evidence"

    cases = [
        ("missing_HOME", inject_missing_home, "env.HOME"),
        ("user_root", inject_root_user, "runtime.user"),
        ("missing_env_file", lambda d: d.pop("env_file"), "env_file"),
        ("wrong_env_file", lambda d: d.update(env_file="/etc/bridge/relay.env"), "env_file"),
        ("missing_policy_dir", lambda d: d["env"].pop("RELAY_POLICY_DIR"), "env.RELAY_POLICY_DIR"),
        ("compose_path", inject_compose_path, "compose"),
        ("url_missing_port", inject_url_missing_port, "probes.health_urls"),
        ("url_extra_unknown", inject_url_extra_unknown, "probes.health_urls"),
        ("url_swap_18880_18881", inject_url_swap_18880_18881, "probes.health_urls"),
        ("unknown_port", inject_unknown_port, "未知 relay 组端口"),
        ("missing_colab_18881", inject_missing_colab, "缺少基线 colab 组 18881"),
        ("duplicate_port", inject_duplicate_port, "端口重复"),
        ("unsorted_ports", inject_unsorted_ports, "端口必须升序"),
        ("agent_only_port", inject_agent_only_port, "缺少基线 colab 组 18881"),
    ]

    bilateral_baseline_fail: set[str] = set()
    bilateral_candidate_fail: set[str] = set()

    print("=== BAD-SPEC INJECTION ===")
    for name, mutate, needle in cases:
        spec_path = mutated_spec(tmp, name, mutate)
        baseline_accepts = legacy_accepts(json.loads(spec_path.read_text(encoding="utf-8")))
        baseline_ok = not baseline_accepts
        rc, stdout, stderr = capture_guard(tmp, "plan", spec_override=spec_path)
        candidate_ok = rc != 0
        combined = stdout + stderr
        line(f"candidate rejects {name}", candidate_ok and needle in combined,
             f"baseline_rc={0 if baseline_ok else 1} candidate_rc={rc}")
        print(f"BILATERAL case={name} baseline_rc={0 if baseline_ok else 1} candidate_rc={rc}")
        if not baseline_ok:
            bilateral_baseline_fail.add(name)
        if not candidate_ok:
            bilateral_candidate_fail.add(name)

    print("=== REBUILD PREFLIGHT ===")
    set_state(tmp, drift_state())
    for mode in ("rebuild", "guard"):
        rc, stdout, stderr = capture_guard(tmp, mode)
        line(f"{mode} refuses missing env-file before removing the old container",
             rc == 2 and "ENV-FILE-FAIL" in stderr and str(tmp / "relay.env") in stderr
             and not (tmp / "rm-args.txt").exists() and not run_args.exists(),
             f"rc={rc} stderr={stderr.strip()[:200]}")
    rc, stdout, stderr = capture_guard(tmp, "plan")
    plan = next((s for s in stdout.splitlines() if s.startswith("DOCKER-RUN ")), "")
    line("offline plan pins user, env-file and policy directory",
         rc == 0 and pinned_run_args(shlex.split(plan)))
    write_text(tmp / "relay.env", "TEST_SECRET=fixture-secret-only\n", 0o600)
    rc, stdout, stderr = capture_guard(tmp, "rebuild")
    line("explicit rebuild passes pinned argv without logging env values",
         rc == 0 and pinned_run_args(shlex.split(run_args.read_text(encoding="utf-8")))
         and "fixture-secret-only" not in stdout + stderr)
    run_args.unlink()

    print("=== DRIFT SELF-HEAL ===")
    set_state(tmp, drift_state())
    rc, stdout, stderr = capture_guard(tmp, "guard")
    snapshots = sorted(evidence.glob("*-bridge-relay-inspect.json")) if evidence.exists() else []
    run_count = len(run_args.read_text(encoding="utf-8").splitlines()) if run_args.exists() else 0
    line("drift guard self-heals", rc == 0, f"rc={rc} stderr={stderr.strip()[:160]}")
    line("old inspect snapshot retained", bool(snapshots), f"snapshots={[p.name for p in snapshots]}")
    line("canonical docker run issued once", run_count == 1, f"run_count={run_count}")
    line("self-heal uses pinned user, env-file and policy directory",
         pinned_run_args(shlex.split(run_args.read_text(encoding="utf-8"))))
    line("snapshot does not retain environment values", all(
        "\"Env\"" not in p.read_text(encoding="utf-8")
        and "fixture-secret-only" not in p.read_text(encoding="utf-8") for p in snapshots))
    line("compose path absent from run args",
         run_args.exists() and "compose.relay.yml" not in run_args.read_text(encoding="utf-8"))

    print("=== NO-DRIFT PATH ===")
    if run_args.exists():
        run_args.unlink()
    set_state(tmp, good_state())
    rc, stdout, stderr = capture_guard(tmp, "guard")
    run_count = len(run_args.read_text(encoding="utf-8").splitlines()) if run_args.exists() else 0
    line("good container passes guard", rc == 0, f"rc={rc}")
    line("good container not rebuilt", run_count == 0, f"run_count={run_count}")

    print("=== PORT-SET DRIFT (18881-only container vs canonical three groups) ===")
    if run_args.exists():
        run_args.unlink()
    legacy = good_state()
    legacy["Config"]["Env"] = ["HOME=/home/bridge", "RELAY_HEALTH_PORTS=18881", POLICY_DIR_ENV]
    set_state(tmp, legacy)
    rc, stdout, stderr = capture_guard(tmp, "guard")
    run_count = len(run_args.read_text(encoding="utf-8").splitlines()) if run_args.exists() else 0
    args = run_args.read_text(encoding="utf-8") if run_args.exists() else ""
    line("18881-only container detected as drift",
         "GUARD-ALERT" in stderr and "Config.Env[RELAY_HEALTH_PORTS]" in stderr,
         f"stderr={stderr.strip()[:160]}")
    line("self-heal rebuilds with three relay groups",
         rc == 0 and run_count == 1 and "RELAY_HEALTH_PORTS=18880,18881,18882" in args,
         f"rc={rc} run_count={run_count} args={args.strip()[:160]}")

    print("=== PROBE FAILURE (EACH PORT PROBED ONCE) ===")
    if curl_args.exists():
        curl_args.unlink()
    (tmp / "curl_mode").write_text("500", encoding="utf-8")
    set_state(tmp, good_state())
    rc, stdout, stderr = capture_guard(tmp, "guard")
    curl_count = len(curl_args.read_text(encoding="utf-8").splitlines()) if curl_args.exists() else 0
    line("probe failure is fatal", rc != 0, f"rc={rc}")
    curls = curl_args.read_text(encoding="utf-8") if curl_args.exists() else ""
    line("default three-group health set probed once each", curl_count == 3,
         f"curl_calls={curl_count}")
    line("default spec probes agent/colab/kaggle in order",
         all(p in curls for p in ("18880", "18881", "18882"))
         and curls.index("18880") < curls.index("18881") < curls.index("18882"),
         f"curls={curls.strip()!r}")

    print("=== LEGIT SUBSET ACCEPTANCE (18880 agent / 18881 colab / 18882 kaggle) ===")
    subset_cases = [
        ("colab_only", colab_only_group, "18881"),
        ("agent_colab", enable_agent_group, "18880,18881"),
        ("colab_kaggle", colab_kaggle_groups, "18881,18882"),
        ("all_three", _set_ports_three, "18880,18881,18882"),
    ]
    for name, mutate, want_ports in subset_cases:
        subset_spec = mutated_spec(tmp, name, mutate, prefix="spec")
        rc, stdout, stderr = capture_guard(tmp, "plan", spec_override=subset_spec)
        line(f"legit subset {name} accepted",
             rc == 0 and f"RELAY_HEALTH_PORTS={want_ports}" in stdout, f"rc={rc}")
        (tmp / "curl_mode").write_text("200", encoding="utf-8")
        set_state(tmp, good_state())
        if curl_args.exists():
            curl_args.unlink()
        rc, stdout, stderr = capture_guard(tmp, "probe", spec_override=subset_spec)
        curls = curl_args.read_text(encoding="utf-8") if curl_args.exists() else ""
        want_count = len(want_ports.split(","))
        line(f"legit subset {name} probes exactly its ports",
             rc == 0 and len(curls.splitlines()) == want_count
             and all(f":{p}/" in curls for p in want_ports.split(",")),
             f"rc={rc} curls={curls.strip()!r}")

    print("=== MANUAL BYPASS MARKER ===")
    rc_no, _, err_no = capture_guard(tmp, "manual-plan")
    rc_yes, out_yes, err_yes = capture_guard(
        tmp, "manual-plan", extra=["--manual-bypass", "OPS-20261211-TEST"], manual=True
    )
    line("manual fallback rejected without marker", rc_no != 0 and "MANUAL-BYPASS-REJECT" in err_no,
         f"rc={rc_no}")
    manual_plan = next((s for s in out_yes.splitlines() if s.startswith("DOCKER-RUN ")), "")
    line("manual fallback accepted with explicit marker and pinned argv",
         rc_yes == 0 and "MANUAL-BYPASS-ACK" in err_yes
         and pinned_run_args(shlex.split(manual_plan)), f"rc={rc_yes}")

    baseline_rc = 1 if bilateral_baseline_fail else 0
    candidate_rc = 1 if bilateral_candidate_fail else 0
    baseline_only = sorted(bilateral_baseline_fail - bilateral_candidate_fail)
    candidate_only = sorted(bilateral_candidate_fail - bilateral_baseline_fail)
    print("=== BILATERAL RECONCILIATION ===")
    print(f"BILATERAL baseline_rc={baseline_rc} candidate_rc={candidate_rc}")
    print(f"BILATERAL baseline_failures={sorted(bilateral_baseline_fail)}")
    print(f"BILATERAL candidate_failures={sorted(bilateral_candidate_fail)}")
    print(f"SYMMETRIC_DIFF baseline_only={baseline_only} candidate_only={candidate_only}")
    line("bilateral diff is baseline-only", baseline_rc != 0 and candidate_rc == 0
         and baseline_only == sorted(c[0] for c in cases) and candidate_only == [])

    print(f"REGRESSION-ARTIFACTS tmp={tmp}")
    print("REGRESSION-OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
