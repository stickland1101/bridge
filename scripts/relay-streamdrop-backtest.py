#!/usr/bin/env python3
"""Relay STREAM-DROP / 热加载回测工具（RELAY-STREAMDROP-HOTRELOAD-0833）。

两个子命令，都只读、不改 relay 配置：

  streamdrop  数一段 4h 日志里的 RELAY-STREAM-DROP 行，和 727-916 行/4h
              基线比较；可选读 relay-status.json 或 /v1/stats，确认计数
              不是被 remote-rst 的 5 分钟日志抑制“压”下去的。
  hotreload   轮询 relay-status.json 或 /v1/stats，确认 enroll 写入的新
              backend 在 relay PID 不变的前提下出现在 backends 里；可选
              检查 backend_states.listen。

常见用法：
  # 1) 部署后 4h，从 docker 导出日志（在控制面）
  docker logs --since 4h bridge-relay > /tmp/relay-4h.log
  scripts/relay-streamdrop-backtest.py streamdrop \
      --log /tmp/relay-4h.log --stats http://127.0.0.1:18881/v1/stats

  # 2) enroll 前开始观察，再写 backends.json / 策略目录
  scripts/relay-streamdrop-backtest.py hotreload \
      --source /home/collin/.local/state/bridge/relay-status.json \
      --backend windows-dev --timeout 30 --require-new

退出码：0=PASS，2=WARN（在基线区间内），1=FAIL/参数/读取错误。
脚本无第三方依赖，selftest 用内置 fixture 覆盖解析与判定。
"""

from __future__ import annotations

import argparse
import json
import re
import sys
import tempfile
import time
import urllib.request
from collections import Counter
from pathlib import Path

DROP_MARK = "RELAY-STREAM-DROP"
CLASS_RE = re.compile(r"\bclass=([A-Za-z0-9_-]+)")
SUPPRESS_RE = re.compile(r"此前\s*(\d+)\s*次未记录")
BASELINE_MIN = 727
BASELINE_MAX = 916


def read_source(source):
    """读日志/状态源：'-'=stdin，http(s)://=URL，其余按文件路径。"""
    if source == "-":
        return sys.stdin.read()
    if source.startswith("http://") or source.startswith("https://"):
        with urllib.request.urlopen(source, timeout=5) as resp:
            return resp.read().decode("utf-8")
    return Path(source).read_text(encoding="utf-8")


def parse_drop_log(text):
    """返回日志行口径：总行数、class 分项、无 class 的坏行、注释里的抑制数。"""
    total = 0
    classes = Counter()
    malformed = []
    suppressed_note = 0
    for line in text.splitlines():
        if DROP_MARK not in line:
            continue
        total += 1
        m = CLASS_RE.search(line)
        if m:
            classes[m.group(1)] += 1
        else:
            malformed.append(line)
        for n in SUPPRESS_RE.findall(line):
            suppressed_note += int(n)
    return {
        "lines": total,
        "classes": dict(classes),
        "malformed": malformed,
        "suppressed_note": suppressed_note,
    }


def _as_int(v):
    try:
        return int(v)
    except (TypeError, ValueError):
        return 0


def _merge_drop(target, obj):
    target["total"] += _as_int(obj.get("total"))
    target["log_suppressed"] += _as_int(obj.get("log_suppressed"))
    target["last_at"] = max(target["last_at"], _as_int(obj.get("last_at")))
    for cls, n in (obj.get("by_class") or {}).items():
        key = str(cls)
        target["by_class"][key] = target["by_class"].get(key, 0) + _as_int(n)


def _merge_hot(target, obj):
    target["syncs"] += _as_int(obj.get("syncs"))
    target["added"] += _as_int(obj.get("added"))
    target["removed"] += _as_int(obj.get("removed"))
    target["source_unavailable"] += _as_int(obj.get("source_unavailable"))
    target["last_sync_at"] = max(target["last_sync_at"], _as_int(obj.get("last_sync_at")))
    target["last_change_at"] = max(target["last_change_at"], _as_int(obj.get("last_change_at")))
    for key in ("last_added", "last_removed"):
        vals = target[key]
        for name in obj.get(key) or []:
            if name not in vals:
                vals.append(str(name))


def extract_view(data):
    """把 /v1/stats 或 relay-status.json 归一成同一套回测视图。"""
    groups = data.get("groups") if isinstance(data.get("groups"), list) else []
    drops = {"available": False, "total": 0, "by_class": {}, "log_suppressed": 0, "last_at": 0}
    hot = {
        "available": False,
        "syncs": 0,
        "added": 0,
        "removed": 0,
        "source_unavailable": 0,
        "last_sync_at": 0,
        "last_change_at": 0,
        "last_added": [],
        "last_removed": [],
    }
    backends = set()
    states = []
    pids = set()
    updated = _as_int(data.get("updated"))

    if _as_int(data.get("pid")):
        pids.add(_as_int(data.get("pid")))
    if isinstance(data.get("stream_drops"), dict):
        drops["available"] = True
        _merge_drop(drops, data["stream_drops"])
    if isinstance(data.get("hot_reload"), dict):
        hot["available"] = True
        _merge_hot(hot, data["hot_reload"])
    for name in data.get("backends") or []:
        backends.add(str(name))
    for st in data.get("backend_states") or []:
        if isinstance(st, dict):
            states.append(st)

    for group in groups:
        if not isinstance(group, dict):
            continue
        if isinstance(group.get("stream_drops"), dict):
            drops["available"] = True
            _merge_drop(drops, group["stream_drops"])
        if isinstance(group.get("hot_reload"), dict):
            hot["available"] = True
            _merge_hot(hot, group["hot_reload"])
        for name in group.get("backends") or []:
            backends.add(str(name))
        for st in group.get("backend_states") or []:
            if isinstance(st, dict):
                states.append(st)
        updated = max(updated, _as_int(group.get("updated")))
        if _as_int(group.get("pid")):
            pids.add(_as_int(group.get("pid")))

    return {
        "drops": drops,
        "hot": hot,
        "backends": sorted(backends),
        "backend_states": states,
        "pids": sorted(pids),
        "updated": updated,
    }


def load_view(source):
    return extract_view(json.loads(read_source(source)))


def find_listen(view, name):
    """返回 backend_states 里该名字的 listen；没有状态条目时返回 None。"""
    found = None
    for st in view["backend_states"]:
        if str(st.get("name", "")) == name:
            found = bool(st.get("listen"))
    return found


def evaluate_streamdrop(log_stats, stats, baseline_min, baseline_max, require_stats):
    failures = []
    warnings = []
    lines = log_stats["lines"]

    if log_stats["malformed"]:
        failures.append("%d 条 STREAM-DROP 行缺少 class= 分类（旧二进制或回归）" % len(log_stats["malformed"]))
    for cls in ("remote-close", "local-close"):
        if log_stats["classes"].get(cls, 0) > 0:
            failures.append("正常结束类别 %s 不应出现在日志里（handleConn 应静默跳过）" % cls)

    if lines < baseline_min:
        verdict = "PASS"
        reason = "%d 行/4h < 基线下限 %d" % (lines, baseline_min)
    elif lines <= baseline_max:
        verdict = "WARN"
        reason = "%d 行/4h 仍在基线区间 %d-%d，未证明改善" % (lines, baseline_min, baseline_max)
    else:
        verdict = "FAIL"
        reason = "%d 行/4h > 基线上限 %d" % (lines, baseline_max)

    if require_stats and not stats["drops"]["available"]:
        failures.append("要求 --require-stats，但状态/统计源里没有 stream_drops")
    if stats["drops"]["available"]:
        total = stats["drops"]["total"]
        classified = sum(stats["drops"]["by_class"].values())
        if classified != total:
            failures.append("stream_drops.total=%d 与 by_class 合计 %d 不一致" % (total, classified))
        for cls in ("remote-close", "local-close"):
            if stats["drops"]["by_class"].get(cls, 0) > 0:
                failures.append("正常结束类别 %s 被计数 %d 次（handleConn 应静默跳过）" % (
                    cls, stats["drops"]["by_class"][cls]))
        if total < lines:
            warnings.append(
                "stream_drops.total=%d 小于日志行数 %d：统计源可能在 4h 窗口内重启过，或统计文件是另一个进程"
                % (total, lines)
            )
        if log_stats["suppressed_note"] > stats["drops"]["log_suppressed"]:
            warnings.append(
                "日志注释累计抑制 %d 次，大于状态里的 log_suppressed=%d（日志跨多个进程/状态被截断）"
                % (log_stats["suppressed_note"], stats["drops"]["log_suppressed"])
            )

    if failures:
        verdict = "FAIL"
        reason = "；".join(failures)
    return {
        "verdict": verdict,
        "reason": reason,
        "failures": failures,
        "warnings": warnings,
    }


def print_streamdrop(args, log_stats, stats, result):
    print("RELAY-STREAM-DROP 回测")
    print("  log:            %s" % args.log)
    print("  lines_4h:       %d" % log_stats["lines"])
    print("  baseline:       %d..%d 行/4h" % (args.baseline_min, args.baseline_max))
    print("  classes:        %s" % (dict(sorted(log_stats["classes"].items())) or "{}"))
    print("  malformed:      %d" % len(log_stats["malformed"]))
    if stats["drops"]["available"]:
        print("  counter_total:  %d" % stats["drops"]["total"])
        print("  counter_class:  %s" % (dict(sorted(stats["drops"]["by_class"].items())) or "{}"))
        print("  log_suppressed: %d" % stats["drops"]["log_suppressed"])
        print("  last_drop_at:   %s" % (stats["drops"]["last_at"] or "0"))
    else:
        print("  counter:        （未提供/源里没有 stream_drops）")
    if stats["hot"]["available"]:
        print(
            "  hot_reload:     syncs=%d added=%d removed=%d unavailable=%d"
            % (
                stats["hot"]["syncs"],
                stats["hot"]["added"],
                stats["hot"]["removed"],
                stats["hot"]["source_unavailable"],
            )
        )
    print("  verdict:        %s (%s)" % (result["verdict"], result["reason"]))
    for w in result["warnings"]:
        print("  warning:        %s" % w)


def cmd_streamdrop(args):
    text = read_source(args.log)
    log_stats = parse_drop_log(text)
    if args.stats:
        try:
            stats = load_view(args.stats)
        except Exception as exc:  # noqa: BLE001 - 回测工具把读取错误如实报出
            if args.require_stats:
                print("读取统计源失败：%s" % exc, file=sys.stderr)
                return 1
            stats = extract_view({})
            print("warning: 读取统计源失败（继续用日志口径）：%s" % exc, file=sys.stderr)
    else:
        stats = extract_view({})

    result = evaluate_streamdrop(
        log_stats, stats, args.baseline_min, args.baseline_max, args.require_stats
    )
    if args.json:
        out = {
            "ok": result["verdict"] != "FAIL",
            "verdict": result["verdict"],
            "reason": result["reason"],
            "baseline": [args.baseline_min, args.baseline_max],
            "log": log_stats,
            "stats": stats,
            "failures": result["failures"],
            "warnings": result["warnings"],
        }
        print(json.dumps(out, ensure_ascii=False, sort_keys=True))
    else:
        print_streamdrop(args, log_stats, stats, result)
    if result["verdict"] == "FAIL":
        return 1
    if result["verdict"] == "WARN":
        return 2
    return 0


def backend_ready(view, name):
    present = name in view["backends"]
    listen = find_listen(view, name)
    return present and listen is not False


def cmd_hotreload(args):
    started = time.monotonic()
    initial = load_view(args.source)
    initial_present = args.backend in initial["backends"]
    initial_pids = initial["pids"]
    expected_pid = args.pid if args.pid else (initial_pids[0] if len(initial_pids) == 1 else None)

    if args.require_new and initial_present:
        print(
            "FAIL: backend %r 在观察开始前已存在；无法证明这次是热加载认出的。"
            "请在 enroll 写入前启动本命令，或加 --allow-existing 只做事后核验。" % args.backend,
            file=sys.stderr,
        )
        return 1

    last = initial
    while True:
        try:
            last = load_view(args.source)
        except Exception as exc:  # noqa: BLE001
            if args.timeout and time.monotonic() - started >= args.timeout:
                print("FAIL: 读取 %s 超时/失败：%s" % (args.source, exc), file=sys.stderr)
                return 1
            time.sleep(args.interval)
            continue

        pids = last["pids"]
        if expected_pid is not None and pids and expected_pid not in pids:
            print(
                "FAIL: relay PID 变化 %s -> %s：观察到的是重启，不是热加载" % (expected_pid, pids),
                file=sys.stderr,
            )
            return 1
        if backend_ready(last, args.backend):
            break
        if args.timeout and time.monotonic() - started >= args.timeout:
            listen = find_listen(last, args.backend)
            print(
                "FAIL: %.1fs 内未识别 backend %r（present=%s listen=%s）"
                % (
                    time.monotonic() - started,
                    args.backend,
                    args.backend in last["backends"],
                    listen,
                ),
                file=sys.stderr,
            )
            return 1
        time.sleep(args.interval)

    elapsed = time.monotonic() - started
    listen = find_listen(last, args.backend)
    warnings = []
    if expected_pid is None:
        warnings.append("状态源没有唯一 PID：无法从证据上排除 relay 重启")
    if last["hot"]["available"] and args.backend not in last["hot"]["last_added"]:
        warnings.append("hot_reload.last_added 未包含该 backend（可能是策略目录源或已被后续变更覆盖）")
    out = {
        "ok": True,
        "verdict": "PASS",
        "backend": args.backend,
        "elapsed_s": round(elapsed, 3),
        "initial_present": initial_present,
        "expected_pid": expected_pid,
        "final_pids": last["pids"],
        "listen": listen,
        "hot_reload": last["hot"],
        "warnings": warnings,
    }
    if args.json:
        print(json.dumps(out, ensure_ascii=False, sort_keys=True))
    else:
        print("Relay 热加载回测")
        print("  backend:        %s" % args.backend)
        print("  initial_present:%s" % initial_present)
        print("  elapsed:        %.3fs" % elapsed)
        print("  relay_pid:      %s -> %s" % (expected_pid, last["pids"]))
        print("  listen:         %s" % ("unknown" if listen is None else listen))
        print("  source:         %s" % args.source)
        if last["hot"]["available"]:
            print(
                "  hot_reload:     syncs=%d added=%d removed=%d last_added=%s"
                % (
                    last["hot"]["syncs"],
                    last["hot"]["added"],
                    last["hot"]["removed"],
                    ",".join(last["hot"]["last_added"]) or "-",
                )
            )
        print("  verdict:        PASS（状态中出现 backend，且 PID 未变）")
        for w in warnings:
            print("  warning:        %s" % w)
    return 0


def selftest():
    good = "\n".join(
        [
            "2026/12/16 00:00:00 relay[18881] RELAY-STREAM-DROP backend=a remote=x class=remote-rst err=<nil>",
            "2026/12/16 00:01:00 relay[18881] RELAY-STREAM-DROP backend=a remote=x class=remote-rst err=<nil>（此前 9 次未记录）",
            "2026/12/16 00:02:00 relay[18881] RELAY-STREAM-DROP backend=b remote=x class=tunnel-closed err=boom",
        ]
    )
    parsed = parse_drop_log(good)
    assert parsed["lines"] == 3, parsed
    assert parsed["classes"] == {"remote-rst": 2, "tunnel-closed": 1}, parsed
    assert parsed["suppressed_note"] == 9, parsed

    bad = parse_drop_log("RELAY-STREAM-DROP backend=a err=<nil>")
    assert len(bad["malformed"]) == 1, bad

    empty = extract_view({})
    r = evaluate_streamdrop(parsed, empty, 2, 4, False)
    assert r["verdict"] == "WARN", r
    r = evaluate_streamdrop(parsed, empty, 5, 20, False)
    assert r["verdict"] == "PASS", r
    r = evaluate_streamdrop(parsed, empty, 1, 2, False)
    assert r["verdict"] == "FAIL", r

    fixture = {
        "pid": 123,
        "updated": 1700000000,
        "groups": [
            {
                "id": "18881",
                "backends": ["agent", "windows-dev"],
                "backend_states": [{"name": "windows-dev", "listen": True}],
                "stream_drops": {
                    "total": 3,
                    "by_class": {"remote-rst": 2, "tunnel-closed": 1},
                    "log_suppressed": 7,
                    "last_at": 1700000001,
                },
                "hot_reload": {"syncs": 9, "added": 1, "last_added": ["windows-dev"]},
            }
        ],
    }
    view = extract_view(fixture)
    assert view["pids"] == [123], view
    assert view["drops"]["total"] == 3 and view["drops"]["by_class"]["remote-rst"] == 2, view
    assert backend_ready(view, "windows-dev"), view
    assert not backend_ready(view, "missing"), view
    assert find_listen(view, "windows-dev") is True, view

    with tempfile.TemporaryDirectory() as td:
        path = Path(td) / "relay-status.json"
        path.write_text(json.dumps(fixture), encoding="utf-8")
        assert load_view(str(path))["backends"] == ["agent", "windows-dev"]

    print("SELFTEST=PASS")
    return 0


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("streamdrop", help="数 4h STREAM-DROP 日志并对比基线")
    p.add_argument("--log", required=True, help="日志文件、'-'(stdin) 或 http(s) URL")
    p.add_argument("--stats", help="relay-status.json 或 /v1/stats（文件或 URL）")
    p.add_argument("--baseline-min", type=int, default=BASELINE_MIN)
    p.add_argument("--baseline-max", type=int, default=BASELINE_MAX)
    p.add_argument("--require-stats", action="store_true", help="没有 stream_drops 计数时判 FAIL")
    p.add_argument("--json", action="store_true")
    p.set_defaults(func=cmd_streamdrop)

    p = sub.add_parser("hotreload", help="观察新 backend 免重启出现")
    p.add_argument("--source", required=True, help="relay-status.json 或 /v1/stats（文件或 URL）")
    p.add_argument("--backend", required=True)
    p.add_argument("--timeout", type=float, default=30.0)
    p.add_argument("--interval", type=float, default=1.0)
    p.add_argument("--pid", type=int, help="期望的 relay PID（缺省取初始快照）")
    p.add_argument(
        "--require-new",
        action="store_true",
        help="初始快照里必须没有该 backend，否则 FAIL（证明这次是新认出）",
    )
    p.add_argument("--allow-existing", dest="require_new", action="store_false")
    p.set_defaults(require_new=False)
    p.add_argument("--json", action="store_true")
    p.set_defaults(func=cmd_hotreload)

    p = sub.add_parser("selftest", help="跑内置 fixture 自检")
    p.set_defaults(func=lambda _args: selftest())

    args = ap.parse_args()
    try:
        return args.func(args)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print("ERROR: %s" % exc, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
