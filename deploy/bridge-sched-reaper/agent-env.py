#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""调整 codeg 每个 agent 的启动环境（用于限制 ACP adapter 的 Node 堆内存）。

原理：
  codeg 的 agent_setting.env_json 会作为 adapter 的启动环境；
  POST /api/acp_update_agent_env 可在不重启 codeg 的情况下更新它。
  新启动的 adapter 会继承 NODE_OPTIONS；已在运行的 adapter 不受影响。

用法：
  ./agent-env.py show
  ./agent-env.py apply --flags "--max-old-space-size=128 --max-semi-space-size=8"
  ./agent-env.py apply --flags "..." --agents claude_code
  ./agent-env.py restore --backup ~/.local/state/bridge/agent-env-backup-YYYYmmdd-HHMMSS.json
  ./agent-env.py show --agents claude_code,pi

安全：
  - 备份文件含 agent 环境里的密钥，权限 0600，不要提交到仓库。
  - show/apply 输出会对 TOKEN/KEY/SECRET/PASSWORD/AUTH 类变量脱敏。
  - 只读 DB；更新走 codeg 自己的 HTTP API，不直接写 SQLite。
"""

import argparse
import json
import os
import re
import sqlite3
import sys
import time
import urllib.error
import urllib.request

DEFAULT_AGENTS = ("claude_code", "pi")
SECRET_HINTS = ("TOKEN", "KEY", "SECRET", "PASSWORD", "AUTH")


def redact_env(env):
    out = {}
    for k, v in env.items():
        if any(s in k.upper() for s in SECRET_HINTS):
            out[k] = "<redacted>"
        else:
            out[k] = v
    return out


def read_token(args):
    if args.token:
        return args.token
    if os.environ.get("CODEG_TOKEN"):
        return os.environ["CODEG_TOKEN"]
    try:
        for line in open(args.unit, encoding="utf-8"):
            m = re.match(r"^Environment=CODEG_TOKEN=(.*)$", line.strip())
            if m:
                return m.group(1)
    except OSError:
        pass
    raise SystemExit("找不到 CODEG_TOKEN：请设置环境变量或检查 %s" % args.unit)


def db_rows(args):
    con = sqlite3.connect("file:%s?mode=ro" % args.db, uri=True)
    con.execute("PRAGMA query_only=1")
    rows = {}
    for at, enabled, mp, envs in con.execute(
        "select agent_type,enabled,model_provider_id,env_json from agent_setting"
    ):
        rows[at] = {"enabled": bool(enabled), "model_provider_id": mp, "env_json": envs or "{}"}
    return rows


def find_row(rows, agent):
    for key in ('"%s"' % agent, agent):
        if key in rows:
            return rows[key]
    raise SystemExit("DB 中找不到 agent_type=%s" % agent)


def parse_env(row):
    try:
        v = json.loads(row.get("env_json") or "{}")
        return v if isinstance(v, dict) else {}
    except Exception as e:
        raise SystemExit("env_json 解析失败: %s" % e)


def api_update(args, token, agent, enabled, mp, env):
    body = json.dumps({
        "agentType": agent,
        "enabled": bool(enabled),
        "env": env,
        "modelProviderId": mp,
    }).encode("utf-8")
    req = urllib.request.Request(
        args.api,
        data=body,
        method="POST",
        headers={
            "Authorization": "Bearer " + token,
            "Content-Type": "application/json",
            "Accept": "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=15) as r:
            return r.status, r.read(2000)
    except urllib.error.HTTPError as e:
        return e.code, e.read(2000)
    except Exception as e:
        raise SystemExit("API 请求失败: %s" % e)


def backup(rows, agents, path):
    data = {k: rows[k] for k in rows if any(k in ('"%s"' % a, a) for a in agents)}
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(data, f, ensure_ascii=False, indent=2)
    return path


def cmd_show(args):
    rows = db_rows(args)
    for agent in args.agents:
        row = find_row(rows, agent)
        env = parse_env(row)
        print("== %s enabled=%s model_provider_id=%s keys=%d" % (
            agent, row["enabled"], row["model_provider_id"], len(env)))
        print("   NODE_OPTIONS=%s" % env.get("NODE_OPTIONS", "<none>"))
        for k, v in redact_env(env).items():
            if k == "NODE_OPTIONS":
                continue
            print("   %s=%s" % (k, v))


def cmd_apply(args):
    token = read_token(args)
    rows = db_rows(args)
    backup_path = os.path.join(
        os.path.expanduser("~/.local/state/bridge"),
        "agent-env-backup-" + time.strftime("%Y%m%d-%H%M%S") + ".json",
    )
    os.makedirs(os.path.dirname(backup_path), exist_ok=True)
    backup(rows, args.agents, backup_path)
    print("backup=%s (0600)" % backup_path)
    for agent in args.agents:
        row = find_row(rows, agent)
        env = parse_env(row)
        before = env.get("NODE_OPTIONS", "<none>")
        env["NODE_OPTIONS"] = args.flags
        for item in args.set:
            if "=" not in item:
                raise SystemExit("--set 需要 KEY=VALUE，收到 %r" % item)
            k, v = item.split("=", 1)
            env[k] = v
        print("== %s" % agent)
        print("   before NODE_OPTIONS=%s" % before)
        print("   after  NODE_OPTIONS=%s" % args.flags)
        for item in args.set:
            print("   set    %s" % item)
        if args.dry_run:
            continue
        status, raw = api_update(args, token, agent, row["enabled"], row["model_provider_id"], env)
        print("   http=%s resp=%s" % (status, "ok" if 200 <= status < 300 else raw[:160]))
        if not (200 <= status < 300):
            raise SystemExit(1)
    if not args.dry_run:
        print("完成。新启动的 adapter 才会继承；已有 adapter 等会话回收后生效。")


def cmd_restore(args):
    token = read_token(args)
    data = json.load(open(args.backup, encoding="utf-8"))
    for key, row in data.items():
        agent = key.strip('"')
        env = parse_env(row)
        status, raw = api_update(args, token, agent, row.get("enabled", True), row.get("model_provider_id"), env)
        print("== %s http=%s resp=%s" % (agent, status, "ok" if 200 <= status < 300 else raw[:160]))
        if not (200 <= status < 300):
            raise SystemExit(1)
    print("已从 %s 恢复。新启动的 adapter 才会继承。" % args.backup)


def main():
    ap = argparse.ArgumentParser(description="查看/调整 codeg agent 启动环境")
    ap.add_argument("--db", default=os.path.expanduser("~/.local/share/codeg/codeg.db"))
    ap.add_argument("--unit", default="/etc/systemd/system/codeg.service")
    ap.add_argument("--api", default="http://127.0.0.1:3080/api/acp_update_agent_env")
    ap.add_argument("--token", default="", help="默认从 CODEG_TOKEN 或 unit 文件读取")
    sub = ap.add_subparsers(dest="cmd", required=True)

    def add_agents(p):
        p.add_argument("--agents", default=",".join(DEFAULT_AGENTS),
                       help="逗号分隔，默认 claude_code,pi")

    p = sub.add_parser("show")
    add_agents(p)
    p.set_defaults(func=cmd_show)

    p = sub.add_parser("apply")
    add_agents(p)
    p.add_argument("--flags", required=True, help="写入 NODE_OPTIONS 的值")
    p.add_argument("--set", action="append", default=[], metavar="KEY=VALUE",
                   help="额外设置环境变量，可重复")
    p.add_argument("--dry-run", action="store_true")
    p.set_defaults(func=cmd_apply)

    p = sub.add_parser("restore")
    p.add_argument("--backup", required=True)
    p.set_defaults(func=cmd_restore)

    args = ap.parse_args()
    if hasattr(args, "agents") and isinstance(args.agents, str):
        args.agents = [a.strip() for a in args.agents.split(",") if a.strip()]
    args.func(args)


if __name__ == "__main__":
    main()
