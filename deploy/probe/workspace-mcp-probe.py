#!/usr/bin/python3
"""Probe the workspace MCP aggregator through the real relay tunnel.

Run on the EXECUTOR (the relay client listens on 127.0.0.1:18991 there):

    python3 -I deploy/probe/workspace-mcp-probe.py

It initializes a fresh MCP connection, lists tools, and exercises
workspace_info/resolve/read/write/grep/bash/control_bash/sync. Probe files are
written under the repo root and removed on both sides at the end.
"""
import json
import os
import select
import socket
import sys
import time

ADDR = (os.environ.get("CODEG_RELAY_HOST", "127.0.0.1"),
        int(os.environ.get("CODEG_RELAY_PORT", "18991")))
SECRET_FILE = os.environ.get("CODEG_RELAY_SECRET",
                             "/opt/bridge/bin/codeg-mcp-relay.secret")
CWD = os.environ.get("CODEG_PROBE_CWD", "/work/bridge")
ARGS = [
    "--parent-connection-id", "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
    "--socket-path", "/tmp/codeg-delegation-419316.sock",
    "--token", "0123456789abcdef0123456789abcdef",
    "--parent-pid", "419316",
    # Mirrors the config acp-remote stamps into a new pi session
    # (5262): lane is the bridge-side marker the workspace aggregator
    # consumes to expose lane_notify; it is stripped before the
    # native codeg-mcp child is spawned, so it must never reach it.
    "--features", "feedback,sessions,automations,taskboard,lane",
]
EXEC_PROBE = CWD.rstrip("/") + "/wsprobe-exec.txt"
CTL_PROBE = CWD.rstrip("/") + "/wsprobe-control.txt"


def main():
    try:
        secret = open(SECRET_FILE).read().strip()
    except OSError as e:
        print("secret: %s" % e)
        return 2
    try:
        s = socket.create_connection(ADDR, timeout=10)
    except OSError as e:
        print("connect %s: %s" % (ADDR, e))
        return 2
    s.settimeout(90)
    hdr = json.dumps({"secret": secret, "args": ARGS,
                      "cwd": CWD, "home": "/tmp"}).encode() + b"\n"
    s.sendall(hdr)
    buf = b""
    nid = [0]

    def send(obj):
        s.sendall(json.dumps(obj).encode() + b"\n")

    def recv_id(want, timeout=90):
        nonlocal buf
        end = time.time() + timeout
        while time.time() < end:
            sel = select.select([s], [], [], max(0, end - time.time()))[0]
            if not sel:
                break
            chunk = s.recv(65536)
            if not chunk:
                return None
            buf += chunk
            while b"\n" in buf:
                line, buf = buf.split(b"\n", 1)
                try:
                    msg = json.loads(line)
                except Exception:
                    continue
                if msg.get("id") == want:
                    return msg
                if "method" in msg:
                    print("NOTIFY", msg.get("method"), file=sys.stderr)
        return None

    def call(method, params=None, timeout=90):
        nid[0] += 1
        mid = nid[0]
        msg = {"jsonrpc": "2.0", "id": mid, "method": method}
        if params is not None:
            msg["params"] = params
        send(msg)
        return recv_id(mid, timeout)

    r = call("initialize", {"protocolVersion": "2024-11-05", "capabilities": {},
                            "clientInfo": {"name": "ws-probe", "version": "1"}})
    print("INIT", "OK" if r and "result" in r else (r or "NO-RESPONSE"))
    if not r or "result" not in r:
        return 1
    print("INSTRUCTIONS",
          (r["result"].get("instructions") or "")[:220].replace("\n", " | "))
    send({"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}})

    r = call("tools/list", {})
    tools = (r or {}).get("result", {}).get("tools", [])
    names = sorted(t["name"] for t in tools)
    print("TOOLS", len(names), names)
    if "workspace_bash" not in names or "lane_notify" not in names:
        print("FAIL: aggregator tools missing (lane_notify must be exposed to new sessions)")
        return 1

    failed = []

    def tool(name, args, timeout=90):
        mid = call("tools/call", {"name": name, "arguments": args}, timeout)
        if not mid or "result" not in mid:
            print("TOOL", name, "FAIL", mid)
            failed.append(name)
            return None
        res = mid["result"]
        txt = "\n".join(c.get("text", "") for c in res.get("content", []))
        print("== %s isError=%s ==" % (name, res.get("isError")))
        print(txt[:2000])
        if res.get("isError"):
            failed.append(name)
        return txt

    # 清理上次探针残留（两端）
    tool("workspace_bash", {"command": "rm -f %s %s" % (EXEC_PROBE, CTL_PROBE),
                            "sync": False})
    tool("workspace_control_bash", {"command": "rm -f %s %s" % (EXEC_PROBE, CTL_PROBE)})

    tool("workspace_info", {})
    tool("workspace_resolve", {"path": CTL_PROBE})
    tool("workspace_read", {"path": CWD.rstrip("/") + "/README.md", "limit": 120})
    tool("workspace_control_bash", {
        "command": "hostname; id; pwd; python3 --version; command -v go || true"})
    tool("workspace_bash", {
        "command": "hostname; pwd; test -r /home/collin/bridge/README.md && "
                   "echo MIRROR-OK; printf EXEC-OK > /home/collin/bridge/wsprobe-exec.txt; "
                   "cat /home/collin/bridge/wsprobe-exec.txt"})
    tool("workspace_control_bash", {
        "command": "ls -l /home/collin/bridge/wsprobe-exec.txt && "
                   "cat /home/collin/bridge/wsprobe-exec.txt"})
    tool("workspace_write", {"path": CTL_PROBE, "content": "CTRL-OK"})
    tool("workspace_bash", {"command": "cat /home/collin/bridge/wsprobe-control.txt",
                            "sync": False})
    tool("workspace_grep", {"pattern": "workspace_control_bash",
                            "path": "/home/collin/bridge/deploy", "glob": "*.py"})
    tool("workspace_sync", {"direction": "both"})
    tool("workspace_bash", {"command": "rm -f %s %s" % (EXEC_PROBE, CTL_PROBE),
                            "sync": False})
    tool("workspace_control_bash", {
        "command": "rm -f /home/collin/bridge/wsprobe-exec.txt "
                   "/home/collin/bridge/wsprobe-control.txt"})
    s.close()
    if failed:
        print("FAILED:", failed)
        return 1
    print("PROBE-OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
