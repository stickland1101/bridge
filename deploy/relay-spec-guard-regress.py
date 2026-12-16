#!/usr/bin/env python3
"""Bad-spec injection regression + baseline/candidate bilateral reconciliation.

Runs entirely against a fake docker/curl shim; it never touches a real daemon.
Never contacts Docker. Fixture state keeps separate names for the production,
smoke, and rollback containers so the order of mutations can be asserted.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parent.parent
GUARD = ROOT / "deploy" / "relay-spec-guard.py"
SPEC = ROOT / "deploy" / "watchdog" / "canonical" / "relay-rebuild-spec.json"

CANDIDATE = 'ghcr.io/stickland1101/bridge-relay@sha256:' + 'a' * 64
FAKE_DOCKER = r'''#!__PYTHON__
import hashlib, json, shlex, sys
from pathlib import Path

op, *args = sys.argv[1:]
root = Path(__file__).parent
with (root / 'docker.log').open('a') as log:
    print(shlex.join([op, *args]), file=log)

def path(name):
    if not name.startswith('bridge-relay'):
        for p in root.glob('bridge-relay*.json'):
            if json.loads(p.read_text())['Id'] == name:
                return p
        print('Error: No such container: ' + name, file=sys.stderr)
        raise SystemExit(1)
    return root / (name + '.json')

def load(name):
    if not path(name).exists():
        print('Error: No such container: ' + name, file=sys.stderr)
        raise SystemExit(1)
    return json.loads(path(name).read_text())

def save(name, doc):
    path(name).write_text(json.dumps(doc))

def failed(key):
    return (root / key).exists()

if op == 'container':
    assert args[0] == 'inspect'
    print(json.dumps([load(args[1])]))
elif op == 'ps':
    print('fake-ps-bridge-relay')
elif op == 'rename':
    if path(args[1]).exists() or (args[1] == 'bridge-relay' and failed('restore-rename-fail')):
        raise SystemExit(1)
    path(args[0]).rename(path(args[1]))
elif op in ('stop', 'start'):
    name = args[0]
    doc = load(name)
    doc['State']['Running'] = op == 'start'
    save(name, doc)
elif op == 'rm':
    assert args[0] == '-f'
    path(args[1]).unlink(missing_ok=True)
elif op == 'run':
    with (root / 'run-args.txt').open('a') as log:
        print(shlex.join(args), file=log)
    flags = {'-d', '--pull=never', '--init', '--read-only'}
    opts = {}
    i = 0
    while args[i].startswith('-'):
        if args[i] in flags:
            opts[args[i]] = True
            i += 1
        else:
            opts.setdefault(args[i], []).append(args[i + 1])
            i += 2
    val = lambda k: opts[k][0]
    name = val('--name')
    smoke = name.startswith('bridge-relay-smoke-')
    assert val('--env-file') == '/home/collin/.config/bridge/relay.env'
    assert '--pull=never' in opts
    assert val('--user') == '1000:1000'
    assert int(val('--memory')) == 536870912
    if smoke:
        assert val('--network') == 'none' and val('--restart') == 'no'
        assert len(opts['--mount']) == 1 and opts['--mount'][0].endswith(',readonly')
        assert any('/.local/state/bridge:rw,uid=1000,gid=1000' in p for p in opts['--tmpfs'])
        if failed('smoke-start-fail'):
            raise SystemExit(1)
    elif failed('production-start-fail'):
        raise SystemExit(1)
    mounts = []
    for spec in opts['--mount']:
        _, src, dst, *ro = spec.split(',')
        mounts.append(dict(Type='bind', Source=src[4:], Destination=dst[4:], RW=not ro))
    save(name, {
        'Id': hashlib.sha256(name.encode()).hexdigest(),
        'Config': {'User': val('--user'), 'Env': opts['-e'],
                   'Labels': dict(x.split('=', 1) for x in opts.get('--label', [])),
                   'Entrypoint': opts['--entrypoint'], 'Cmd': args[i + 1:], 'Image': args[i],
                   'StopTimeout': int(val('--stop-timeout')),
                   'Healthcheck': {'Test': ['CMD-SHELL', val('--health-cmd')]}},
        'HostConfig': {'NetworkMode': val('--network'), 'RestartPolicy': {'Name': val('--restart')},
                       'Init': opts['--init'], 'ReadonlyRootfs': opts['--read-only'],
                       'PidsLimit': int(val('--pids-limit')), 'Memory': int(val('--memory')),
                       'Tmpfs': {p: '' for p in opts['--tmpfs']}, 'CapDrop': opts['--cap-drop'],
                       'SecurityOpt': opts['--security-opt']},
        'Mounts': mounts, 'Image': 'sha256:' + 'b' * 64, 'State': {'Running': True},
    })
elif op == 'exec':
    name = args[0]
    doc = load(name)
    assert doc['State']['Running']
    if name.startswith('bridge-relay-smoke-'):
        assert args[1:] == ['/bin/sh', '-ec',
                            'test -s "/home/bridge/.local/state/bridge/relay-status.json" && /usr/local/bin/healthcheck']
    elif args[1] != '/usr/local/bin/healthcheck':
        assert doc['Config']['User'] == '1000:1000' and 'HOME=/home/bridge' in doc['Config']['Env']
        print('UID=1000 HOME=/home/bridge token_file=OK')
else:
    raise AssertionError(op)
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
    spec = json.loads(SPEC.read_text())
    return {
        'Id': 'c' * 64,
        "Config": {
            "User": "1000:1000",
            "Env": [f"{key}={value}" for key, value in spec['env'].items()],
            "StopTimeout": 15,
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
            "Memory": 536870912,
            "Tmpfs": {"/tmp": ""},
            "CapDrop": ["ALL"],
            "SecurityOpt": ["no-new-privileges:true"],
        },
        "Mounts": [dict(Type='bind', Source=m['source'], Destination=m['target'], RW=m['mode'] == 'rw')
                   for m in spec['mounts']],
        "Image": "sha256:" + "c" * 64,
        "State": {"Running": True},
    }


def drift_state() -> dict[str, Any]:
    doc = good_state()
    # Drift in a docker-run instance. Taking over a Compose-owned instance
    # has a separate refusal test below.
    doc["Config"]["User"] = "root"
    doc["Config"]["Env"] = ["RELAY_HEALTH_PORTS=19000,19001"]
    doc["Config"]["Entrypoint"] = ["/usr/local/bin/bridge"]
    doc["Config"]["Cmd"] = ["control"]
    doc["HostConfig"]["NetworkMode"] = "bridge"
    doc["HostConfig"]["RestartPolicy"]["Name"] = "no"
    doc["HostConfig"]["Init"] = False
    doc["Config"]["Image"] = "bridge-relay:local"
    doc["Image"] = "bridge-relay:local"
    return doc


def set_state(tmp: Path, state: dict[str, Any]) -> None:
    for path in tmp.glob('bridge-relay*.json'):
        path.unlink()
    (tmp / 'bridge-relay.json').write_text(json.dumps(state), encoding='utf-8')


def guard_env(tmp: Path, spec_override: Path | None = None) -> dict[str, str]:
    env = os.environ.copy()
    env.pop('BRIDGE_RELAY_IMAGE', None)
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
                  manual: bool = False, image: str | None = None) -> tuple[int, str, str]:
    cmd = [sys.executable, str(GUARD), mode]
    if spec_override is not None:
        cmd += ["--spec", str(spec_override)]
    cmd += ["--evidence-dir", str(tmp / "evidence")]
    cmd += extra or []
    env = guard_env(tmp, spec_override)
    if manual:
        env["RELAY_SPEC_GUARD_MANUAL_BYPASS"] = "1"
    if image:
        env['BRIDGE_RELAY_IMAGE'] = image
    proc = subprocess.run(cmd, text=True, capture_output=True, env=env, check=False, timeout=25)
    return proc.returncode, proc.stdout, proc.stderr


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
    write_text(tmp / 'docker', FAKE_DOCKER.replace('__PYTHON__', sys.executable), 0o755)
    write_text(tmp / "curl", FAKE_CURL.replace("__TMP__", str(tmp)), 0o755)
    (tmp / "curl_mode").write_text("200", encoding="utf-8")
    run_args = tmp / "run-args.txt"
    curl_args = tmp / "curl-args.txt"
    evidence = tmp / "evidence"

    cases = [
        ("missing_HOME", inject_missing_home, "env.HOME"),
        ("user_root", inject_root_user, "runtime.user"),
        ('missing_env_file', lambda d: d.pop('env_file'), 'env_file'),
        ('unbounded_memory', lambda d: d['runtime'].pop('memory_bytes'), 'runtime.memory_bytes'),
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

    print("=== DRIFT SELF-HEAL ===")
    set_state(tmp, drift_state())
    rc, stdout, stderr = capture_guard(tmp, 'guard', image=CANDIDATE)
    snapshots = sorted(evidence.glob('*-bridge-relay-inspect.json')) if evidence.exists() else []
    commands = (tmp / 'docker.log').read_text().splitlines()
    run_count = len(run_args.read_text().splitlines()) if run_args.exists() else 0
    line('drift guard self-heals', rc == 0, f'rc={rc} stderr={stderr.strip()[:160]}')
    line('private old inspect snapshot retained', bool(snapshots) and snapshots[0].stat().st_mode & 0o077 == 0)
    line('one isolated smoke before one production run', run_count == 2
         and next(i for i, c in enumerate(commands) if c.startswith('rm -f bridge-relay-smoke-'))
         < next(i for i, c in enumerate(commands) if c.startswith('rename '))
         < next(i for i, c in enumerate(commands) if c.startswith('run ') and '--network host' in c))
    line('old relay is retained stopped', len(list(tmp.glob('bridge-relay-previous-*.json'))) == 1
         and not json.loads(next(tmp.glob('bridge-relay-previous-*.json')).read_text())['State']['Running'])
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
    legacy['Config']['Env'] = [v if not v.startswith('RELAY_HEALTH_PORTS=') else 'RELAY_HEALTH_PORTS=18881'
                               for v in legacy['Config']['Env']]
    set_state(tmp, legacy)
    rc, stdout, stderr = capture_guard(tmp, 'guard', image=CANDIDATE)
    run_count = len(run_args.read_text(encoding="utf-8").splitlines()) if run_args.exists() else 0
    args = run_args.read_text(encoding="utf-8") if run_args.exists() else ""
    line("18881-only container detected as drift",
         "GUARD-ALERT" in stderr and "Config.Env[RELAY_HEALTH_PORTS]" in stderr,
         f"stderr={stderr.strip()[:160]}")
    line("self-heal rebuilds with three relay groups",
         rc == 0 and run_count == 2 and "RELAY_HEALTH_PORTS=18880,18881,18882" in args,
         f"rc={rc} run_count={run_count} args={args.strip()[:160]}")

    print('=== CANDIDATE/RECOVERY FAIL-CLOSED ===')
    previous = 'bridge-relay-previous-123456abcdef'
    extra = ['--previous', previous]
    old = good_state()
    set_state(tmp, old)
    (tmp / 'docker.log').unlink()
    rc, _, stderr = capture_guard(tmp, 'rebuild', extra=extra)
    line('mutable tag rejected before Docker', rc != 0 and 'IMAGE-REJECT' in stderr
         and not (tmp / 'docker.log').exists())
    rc, _, stderr = capture_guard(tmp, 'rebuild', extra=['--previous', 'other'], image=CANDIDATE)
    line('invalid rollback name rejected', rc != 0 and '--previous requires rebuild' in stderr)
    rc, _, stderr = capture_guard(tmp, 'rebuild', extra=extra + ['--expected-id', 'd' * 64], image=CANDIDATE)
    line('changed incumbent rejected', rc != 0 and 'incumbent missing or changed' in stderr
         and not (tmp / (previous + '.json')).exists())
    compose_owned = good_state()
    compose_owned['Config']['Labels']['com.docker.compose.project'] = 'fixture'
    set_state(tmp, compose_owned)
    rc, _, stderr = capture_guard(tmp, 'rebuild', extra=extra, image=CANDIDATE)
    line('Compose-owned incumbent not taken over', rc != 0 and 'Compose-managed relay' in stderr
         and json.loads((tmp / 'bridge-relay.json').read_text()) == compose_owned)
    set_state(tmp, old)
    (tmp / 'smoke-start-fail').touch()
    rc, _, stderr = capture_guard(tmp, 'rebuild', extra=extra, image=CANDIDATE)
    line('failed smoke never renames/stops old relay', rc != 0 and 'RELAY-SMOKE-FAIL' in stderr
         and all(not c.startswith(('rename ', 'stop ')) for c in (tmp / 'docker.log').read_text().splitlines()))
    (tmp / 'smoke-start-fail').unlink()
    (tmp / 'production-start-fail').touch()
    rc, _, stderr = capture_guard(tmp, 'rebuild', extra=extra, image=CANDIDATE)
    line('failed replacement restores exact old container', rc != 0 and 'rename_rc=0 start_rc=0' in stderr
         and json.loads((tmp / 'bridge-relay.json').read_text()) == old and not (tmp / (previous + '.json')).exists())
    (tmp / 'restore-rename-fail').touch()
    rc, _, stderr = capture_guard(tmp, 'rebuild', extra=extra, image=CANDIDATE)
    line('restore rename failure keeps original running under recorded name',
         rc != 0 and 'rename_rc=1 start_rc=0' in stderr
         and json.loads((tmp / (previous + '.json')).read_text()) == old)
    (tmp / 'restore-rename-fail').unlink()
    (tmp / 'production-start-fail').unlink()
    invalid = good_state()
    invalid['HostConfig']['Memory'] = 0
    set_state(tmp, invalid)
    rc, _, stderr = capture_guard(tmp, 'check')
    line('inspect catches missing memory limit', rc != 0 and 'HostConfig.Memory' in stderr)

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
    old = good_state()
    set_state(tmp, old)
    rc, _, stderr = capture_guard(tmp, 'rebuild', image=CANDIDATE)
    line('failed live probe removes only its replacement and restores old relay',
         rc != 0 and 'rename_rc=0 start_rc=0' in stderr
         and json.loads((tmp / 'bridge-relay.json').read_text()) == old)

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
    line("manual fallback accepted with explicit marker", rc_yes == 0 and "MANUAL-BYPASS-ACK" in err_yes,
         f"rc={rc_yes}")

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
