import importlib.util, json, os, socket, subprocess, sys, tempfile, threading, time
os.environ.pop("CODEG_MCP_RELAY_BLOCKED_TOOLS", None)
spec = importlib.util.spec_from_file_location("relay", os.path.join(os.path.dirname(os.path.abspath(__file__)), "codeg-mcp-relay.py"))
m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
fails = []
def check(name, cond):
    print(("PASS " if cond else "FAIL ") + name)
    if not cond: fails.append(name)

# tools/list 过滤：三件套全部摘除，lane_notify 必须保留
line = (json.dumps({"jsonrpc":"2.0","id":1,"result":{"tools":[
    {"name":"workspace_bash"},{"name":"delegate_to_agent"},
    {"name":"workspace_sync"},{"name":"workspace_control_bash"},
    {"name":"lane_notify"}]}})+"\n").encode()
out = json.loads(m.filter_server_line(line))
names = [t["name"] for t in out["result"]["tools"]]
check("list-filter", names == ["delegate_to_agent", "lane_notify"])
check("default-blocked-trio",
      m.BLOCKED_TOOLS == {"workspace_bash", "workspace_sync",
                          "workspace_control_bash"})
check("lane-notify-not-blocked", "lane_notify" not in m.BLOCKED_TOOLS)
# 无被禁工具时原样
line2 = (json.dumps({"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"get_session_info"}]}})+"\n").encode()
check("list-passthrough", m.filter_server_line(line2) == line2)
# 非 tools/list 响应原样
line3 = (json.dumps({"jsonrpc":"2.0","id":3,"result":{"content":[]}})+"\n").encode()
check("result-passthrough", m.filter_server_line(line3) == line3)
# tools/call 被禁：不转发 + 错误回复带原 id（三件套逐个验）
for blocked in ("workspace_bash", "workspace_sync", "workspace_control_bash"):
    call = (json.dumps({"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":blocked,"arguments":{}}})+"\n").encode()
    fwd, reply = m.filter_client_line(call)
    check("call-blocked-%s" % blocked, fwd is None and reply is not None)
    r = json.loads(reply)
    check("call-reply-id-%s" % blocked,
          r["id"] == 7 and "error" in r and "tool-blocked" in r["error"]["message"])
# tools/call 放行（含 lane_notify：必须能到达聚合器写 inbox）
for allowed in ("delegate_to_agent", "lane_notify"):
    call2 = (json.dumps({"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":allowed,"arguments":{}}})+"\n").encode()
    fwd2, reply2 = m.filter_client_line(call2)
    check("call-passthrough-%s" % allowed, fwd2 == call2 and reply2 is None)
# 非 JSON 原样
check("garbage-passthrough", m.filter_client_line(b"not json\n") == (b"not json\n", None))
check("garbage-server", m.filter_server_line(b"not json\n") == b"not json\n")
# LineFilter 跨 chunk
lf = m.LineFilter(m.filter_client_line)
half = len(call)//2
o1 = lf.feed(call[:half]); o2 = lf.feed(call[half:])
check("chunk-split", o1 == [] and len(o2) == 1 and o2[0][0] is None)
# 多行一包
lf2 = m.LineFilter(lambda l: (m.filter_server_line(l), None))
o = lf2.feed(line + line2)
check("multi-line", len(o) == 2 and b"workspace_bash" not in o[0][0])
# flush 半行
lf3 = m.LineFilter(m.filter_client_line)
lf3.feed(b'{"jsonrpc":"2.0","id":9,"method":"ping"}')
o3 = lf3.flush()
check("flush-tail", len(o3) == 1 and o3[0][1] is None)

# 集成回归：真实 handle + 假 child，覆盖 lazy-spawn 首帧直写路径。
SECRET = "test-secret-first-frame"
VALID_ARGS = ["--parent-connection-id", "conn-1",
              "--socket-path", "/tmp/codeg-delegation-test",
              "--token", "12345678", "--parent-pid", "4242"]


def run_handle_case(payload, followup=None):
    tmp = tempfile.mkdtemp(prefix="relay-firstframe-")
    saved = (m.SECRET_FILE, m.LOG_FILE, m.MCP_BIN, m.resolve_executor,
             m.LAZY_SPAWN, m.log)
    real_popen = subprocess.Popen
    cli = errlog = None
    try:
        secret_path = os.path.join(tmp, "secret")
        with open(secret_path, "w") as f:
            f.write(SECRET + "\n")
        received_path = os.path.join(tmp, "received")
        fake = os.path.join(tmp, "fake-mcp")
        with open(fake, "w") as f:
            f.write("#!/usr/bin/env python3\n"
                    "import sys\n"
                    "with open(%r, 'ab', buffering=0) as out:\n"
                    "    while True:\n"
                    "        line = sys.stdin.buffer.readline()\n"
                    "        if not line:\n"
                    "            break\n"
                    "        out.write(line); out.flush()\n"
                    "        sys.stdout.buffer.write(line)\n"
                    "        sys.stdout.buffer.flush()\n" % received_path)
        os.chmod(fake, 0o755)
        m.SECRET_FILE = secret_path
        m.LOG_FILE = os.path.join(tmp, "relay.log")
        m.MCP_BIN = fake
        m.resolve_executor = lambda: ""
        m.LAZY_SPAWN = True
        m.log = lambda *a, **kw: None

        def popen_no_cwd(*a, **kw):
            kw.pop("cwd", None)
            return real_popen(*a, **kw)

        subprocess.Popen = popen_no_cwd
        errlog = open(os.path.join(tmp, "child.log"), "ab", buffering=0)
        cli, srv = socket.socketpair()
        lim = m.ConnLimiter(1)
        tok = lim.acquire()
        th = threading.Thread(
            target=m.handle,
            args=(srv, ("127.0.0.1", 42000), errlog, lim, tok), daemon=True)
        header = json.dumps({"secret": SECRET, "args": VALID_ARGS}).encode()
        cli.sendall(header + b"\n" + payload)
        th.start()
        if followup is not None:
            time.sleep(0.15)
            cli.sendall(followup)
        cli.settimeout(5)
        reply = b""
        while b"\n" not in reply:
            chunk = cli.recv(4096)
            if not chunk:
                break
            reply += chunk
        cli.close()
        cli = None
        th.join(5)
        alive = th.is_alive()
        snap = lim.snapshot()
        data = b""
        if os.path.exists(received_path):
            with open(received_path, "rb") as f:
                data = f.read()
        return reply, data, alive, snap
    finally:
        if cli is not None:
            cli.close()
        if errlog is not None:
            errlog.close()
        subprocess.Popen = real_popen
        (m.SECRET_FILE, m.LOG_FILE, m.MCP_BIN, m.resolve_executor,
         m.LAZY_SPAWN, m.log) = saved


def call_line(name, mid, args=None):
    return (json.dumps({"jsonrpc": "2.0", "id": mid, "method": "tools/call",
                        "params": {"name": name,
                                   "arguments": args or {}}}) + "\n").encode()


# 1) header 与 blocked tools/call 同包：rest 也必须过滤，不得到达 child。
blocked_line = call_line("workspace_bash", 101, {"command": "id"})
reply, got, alive, snap = run_handle_case(blocked_line)
r = json.loads(reply)
check("rest-blocked-not-forwarded", blocked_line not in got and got == b"")
check("rest-blocked-reply", r.get("id") == 101 and
      "tool-blocked" in r.get("error", {}).get("message", ""))
check("rest-blocked-clean-exit", not alive and snap == (0, 1))

# 2) 半行 rest + 续行：blocked 调用跨包也必须按整行过滤，回复原 id。
half = len(blocked_line) // 2
reply, got, alive, snap = run_handle_case(blocked_line[:half], blocked_line[half:])
r = json.loads(reply)
check("half-rest-blocked-not-forwarded", blocked_line not in got and got == b"")
check("half-rest-blocked-reply", r.get("id") == 101 and
      "tool-blocked" in r.get("error", {}).get("message", ""))
check("half-rest-blocked-clean-exit", not alive and snap == (0, 1))

# 3) 半行 rest + 续行：放行调用必须原样拼回一整行到达 child（行边界保持）。
allowed_line = call_line("lane_notify", 102, {"summary": "hello"})
half = len(allowed_line) // 2
reply, got, alive, snap = run_handle_case(allowed_line[:half], allowed_line[half:])
check("half-rest-allowed-forwarded-intact", got == allowed_line)
check("half-rest-allowed-echo", reply == allowed_line)
check("half-rest-allowed-clean-exit", not alive and snap == (0, 1))

print("FAILS:", fails)
sys.exit(1 if fails else 0)
