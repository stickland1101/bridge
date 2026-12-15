#!/usr/bin/python3
"""Control-plane disk / memory governance trigger.

Thresholds (inclusive, defaults):
  disk free <= 12 GiB warn, <= 8 GiB critical
  MemAvailable <= 512 MiB warn, <= 256 MiB critical

When disk is at warn or critical, --apply runs only two low-risk retention
actions: transcript gzip (never --apply-delete) and provider-status history
pruning. Memory pressure alone only alerts; it never starts gzip/CPU work.
No arbitrary files, ~/.local/.codeg, or rollback images are touched.
"""
import argparse
import json
import os
import subprocess
import sys
import time

GIB = 1 << 30
MIB = 1 << 20
DEFAULT_DISK_WARN_GIB = 12.0
DEFAULT_DISK_CRITICAL_GIB = 8.0
DEFAULT_MEM_WARN_MIB = 512
DEFAULT_MEM_CRITICAL_MIB = 256
ENV_DISK_WARN = "BRIDGE_GOVERNANCE_DISK_WARN_GIB"
ENV_DISK_CRITICAL = "BRIDGE_GOVERNANCE_DISK_CRITICAL_GIB"
ENV_MEM_WARN = "BRIDGE_GOVERNANCE_MEM_WARN_MIB"
ENV_MEM_CRITICAL = "BRIDGE_GOVERNANCE_MEM_CRITICAL_MIB"


def _parse_float(raw):
    if isinstance(raw, bool):
        return None
    try:
        return float(str(raw).strip())
    except (TypeError, ValueError):
        return None


def _parse_int(raw):
    if isinstance(raw, bool):
        return None
    try:
        return int(str(raw).strip())
    except (TypeError, ValueError):
        return None


def resolve_config(disk_warn_raw=None, disk_critical_raw=None,
                   mem_warn_raw=None, mem_critical_raw=None, env=None):
    env = os.environ if env is None else env
    warnings = []

    def pick(raw, env_key, parser, default, lo, hi, label):
        if raw is None:
            raw = env.get(env_key)
        value = parser(raw)
        if value is None:
            if raw not in (None, ""):
                warnings.append(f"invalid {env_key}={raw!r}; using {default}")
            return default
        if value < lo or value > hi:
            warnings.append(f"out-of-range {label} {value}; using {default}")
            return default
        return value

    disk_warn = pick(disk_warn_raw, ENV_DISK_WARN, _parse_float,
                     DEFAULT_DISK_WARN_GIB, 0.1, 1024.0, "disk warn GiB")
    disk_critical = pick(disk_critical_raw, ENV_DISK_CRITICAL, _parse_float,
                         DEFAULT_DISK_CRITICAL_GIB, 0.1, 1024.0, "disk critical GiB")
    if disk_critical >= disk_warn:
        warnings.append("disk critical must be below warn; using defaults")
        disk_warn = DEFAULT_DISK_WARN_GIB
        disk_critical = DEFAULT_DISK_CRITICAL_GIB

    mem_warn = pick(mem_warn_raw, ENV_MEM_WARN, _parse_int,
                    DEFAULT_MEM_WARN_MIB, 16, 1048576, "memory warn MiB")
    mem_critical = pick(mem_critical_raw, ENV_MEM_CRITICAL, _parse_int,
                        DEFAULT_MEM_CRITICAL_MIB, 16, 1048576, "memory critical MiB")
    if mem_critical >= mem_warn:
        warnings.append("memory critical must be below warn; using defaults")
        mem_warn = DEFAULT_MEM_WARN_MIB
        mem_critical = DEFAULT_MEM_CRITICAL_MIB
    return {
        "disk_warn_gib": disk_warn,
        "disk_critical_gib": disk_critical,
        "mem_warn_mib": mem_warn,
        "mem_critical_mib": mem_critical,
        "warnings": warnings,
    }


def read_disk_free(path):
    st = os.statvfs(path)
    return st.f_bavail * st.f_frsize, st.f_blocks * st.f_frsize


def read_mem_available(meminfo_path="/proc/meminfo"):
    with open(meminfo_path, "r", encoding="utf-8") as fh:
        for line in fh:
            if line.startswith("MemAvailable:"):
                parts = line.split()
                if len(parts) >= 2:
                    return int(parts[1]) * 1024
    return None


def level_for(value, warn, critical):
    if value is None:
        return "unknown"
    if value <= critical:
        return "critical"
    if value <= warn:
        return "warn"
    return "ok"


_LEVEL_RANK = {"ok": 0, "unknown": 1, "warn": 2, "critical": 3}


def evaluate(disk_free, disk_total, mem_available, cfg):
    disk_gib = None if disk_free is None else disk_free / GIB
    total_gib = None if disk_total is None else disk_total / GIB
    mem_mib = None if mem_available is None else mem_available / MIB
    disk_level = level_for(disk_gib, cfg["disk_warn_gib"], cfg["disk_critical_gib"])
    mem_level = level_for(mem_mib, cfg["mem_warn_mib"], cfg["mem_critical_mib"])
    overall = max((disk_level, mem_level), key=lambda level: _LEVEL_RANK[level])
    triggers = []
    if disk_level == "critical":
        triggers.append(f"disk_free<={cfg['disk_critical_gib']}GiB")
    elif disk_level == "warn":
        triggers.append(f"disk_free<={cfg['disk_warn_gib']}GiB")
    if mem_level == "critical":
        triggers.append(f"mem_available<={cfg['mem_critical_mib']}MiB")
    elif mem_level == "warn":
        triggers.append(f"mem_available<={cfg['mem_warn_mib']}MiB")
    cleanup_triggered = disk_level in ("warn", "critical")
    return {
        "disk": {
            "free_bytes": disk_free,
            "total_bytes": disk_total,
            "free_gib": disk_gib,
            "total_gib": total_gib,
            "warn_gib": cfg["disk_warn_gib"],
            "critical_gib": cfg["disk_critical_gib"],
            "level": disk_level,
        },
        "mem": {
            "available_bytes": mem_available,
            "available_mib": mem_mib,
            "warn_mib": cfg["mem_warn_mib"],
            "critical_mib": cfg["mem_critical_mib"],
            "level": mem_level,
        },
        "level": overall,
        "triggers": triggers,
        "cleanup_triggered": cleanup_triggered,
    }


def default_scripts():
    here = os.path.dirname(os.path.abspath(__file__))
    return [
        ("transcript-retention", os.path.join(here, "transcript-retention.py"),
         ["--apply"]),
        ("provider-status-retention", os.path.join(here, "provider-status-retention.py"),
         ["--apply"]),
    ]


def run_actions(scripts, runner=None, out=None):
    runner = runner or (lambda cmd: subprocess.run(
        cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False))
    out = out or (lambda line: print(line))
    results = []
    for name, script, extra in scripts:
        if not os.path.isfile(script):
            result = {"name": name, "script": script, "rc": 127, "error": "script missing"}
            results.append(result)
            out(f"action {name} script={script} rc=127 error=script-missing")
            continue
        cmd = [sys.executable, script] + list(extra)
        started = time.time()
        try:
            proc = runner(cmd)
            rc = proc.returncode
            stdout = proc.stdout or ""
            stderr = proc.stderr or ""
            error = ""
        except Exception as exc:  # runner failure must be reported, not crash probe
            rc = 126
            stdout = ""
            stderr = ""
            error = str(exc)
        elapsed_ms = int((time.time() - started) * 1000)
        result = {
            "name": name, "script": script, "cmd": cmd, "rc": rc,
            "elapsed_ms": elapsed_ms, "error": error,
            "stdout_tail": stdout[-4000:], "stderr_tail": stderr[-4000:],
        }
        results.append(result)
        out(f"action {name} rc={rc} elapsed_ms={elapsed_ms}"
            + (f" error={error}" if error else ""))
    return results


def build_summary(assessment, cfg, disk_path, meminfo_path, applied=False, results=None):
    return {
        "disk_path": disk_path,
        "meminfo_path": meminfo_path,
        "thresholds": {
            "disk_warn_gib": cfg["disk_warn_gib"],
            "disk_critical_gib": cfg["disk_critical_gib"],
            "mem_warn_mib": cfg["mem_warn_mib"],
            "mem_critical_mib": cfg["mem_critical_mib"],
        },
        "disk": assessment["disk"],
        "mem": assessment["mem"],
        "level": assessment["level"],
        "triggers": assessment["triggers"],
        "cleanup_triggered": assessment["cleanup_triggered"],
        "applied": applied,
        "action_results": results or [],
    }


def _fmt_gib(value):
    return "unknown" if value is None else f"{value:.2f}"


def _fmt_mib(value):
    return "unknown" if value is None else f"{value:.1f}"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--disk-path", default=os.environ.get("BRIDGE_GOVERNANCE_DISK_PATH", "/"))
    parser.add_argument("--meminfo", default="/proc/meminfo")
    parser.add_argument("--disk-warn-gib", default=None)
    parser.add_argument("--disk-critical-gib", default=None)
    parser.add_argument("--mem-warn-mib", default=None)
    parser.add_argument("--mem-critical-mib", default=None)
    parser.add_argument("--apply", action="store_true",
                        help="run low-risk retention actions when disk is warn/critical")
    parser.add_argument("--no-actions", action="store_true",
                        help="only evaluate, never run actions")
    parser.add_argument("--json", action="store_true")
    parser.add_argument("--transcript-script", default=None)
    parser.add_argument("--provider-status-script", default=None)
    args = parser.parse_args(argv)

    cfg = resolve_config(args.disk_warn_gib, args.disk_critical_gib,
                         args.mem_warn_mib, args.mem_critical_mib)
    for warning in cfg["warnings"]:
        print(f"warning: {warning}", file=sys.stderr)

    try:
        disk_free, disk_total = read_disk_free(args.disk_path)
    except OSError as exc:
        print(f"warning: disk probe failed: {exc}", file=sys.stderr)
        disk_free = disk_total = None
    try:
        mem_available = read_mem_available(args.meminfo)
    except OSError as exc:
        print(f"warning: memory probe failed: {exc}", file=sys.stderr)
        mem_available = None

    assessment = evaluate(disk_free, disk_total, mem_available, cfg)
    lines = []
    disk = assessment["disk"]
    mem = assessment["mem"]
    lines.append(
        f"disk path={args.disk_path} free_gib={_fmt_gib(disk['free_gib'])} "
        f"total_gib={_fmt_gib(disk['total_gib'])} warn_gib={cfg['disk_warn_gib']} "
        f"critical_gib={cfg['disk_critical_gib']} level={disk['level']}"
    )
    lines.append(
        f"mem available_mib={_fmt_mib(mem['available_mib'])} "
        f"warn_mib={cfg['mem_warn_mib']} critical_mib={cfg['mem_critical_mib']} "
        f"level={mem['level']}"
    )
    lines.append(
        f"governance level={assessment['level']} "
        f"cleanup_triggered={'true' if assessment['cleanup_triggered'] else 'false'} "
        f"triggers={','.join(assessment['triggers']) or 'none'}"
    )

    scripts = default_scripts()
    if args.transcript_script:
        scripts[0] = (scripts[0][0], args.transcript_script, scripts[0][2])
    if args.provider_status_script:
        scripts[1] = (scripts[1][0], args.provider_status_script, scripts[1][2])

    results = []
    applied = False
    if args.apply and not args.no_actions and assessment["cleanup_triggered"]:
        applied = True
        results = run_actions(scripts, out=lines.append)
        if not args.json:
            for line in lines:
                print(line)
        # Child summaries are useful in the log; keep them concise in text mode.
        if not args.json:
            for result in results:
                for stream in ("stdout_tail", "stderr_tail"):
                    text = (result.get(stream) or "").strip()
                    if text:
                        for line in text.splitlines()[-4:]:
                            print(f"  {result['name']}: {line}")
    summary = build_summary(assessment, cfg, args.disk_path, args.meminfo,
                            applied=applied, results=results)
    if args.json:
        print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
    elif not applied:
        for line in lines:
            print(line)
        if args.apply and not args.no_actions and not assessment["cleanup_triggered"]:
            print("actions=skipped (no disk cleanup trigger)")
    if any(r.get("rc", 0) != 0 for r in results):
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
