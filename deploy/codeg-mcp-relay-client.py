#!/usr/bin/python3
"""Codeg MCP stdio relay client (executor side), reconnecting.

claude CLI 在执行端把本脚本当作 codeg-mcp 启动。脚本把参数作为一行 JSON 头
发给控制面的 relay（经 SSH -R 的 127.0.0.1:18991），然后原样搬运 stdio。
真正的 codeg-mcp 在控制面本地运行，所以 --parent-pid / delegation UDS 语义
与本地会话完全一致。

隧道/relay 短暂重启时：
  - 不读取 stdin（管道反压 CLI），避免丢消息；
  - 重连后重放 initialize / initialized，让新的 codeg-mcp 完成握手；
  - 期间积压的 stdin 在重连后继续发送；
  - 连续失败超过上限才退出（codeg 重启导致 token 失效时不会无限拉起进程）。
"""
import json
import os
import select
import signal
import socket
import sys
import time

ADDR = os.environ.get("CODEG_MCP_RELAY_ADDR", "127.0.0.1:18991")
SECRET_FILE = os.environ.get("CODEG_MCP_RELAY_SECRET_FILE",
                             "/opt/bridge/bin/codeg-mcp-relay.secret")
LOG_FILE = os.environ.get("CODEG_MCP_RELAY_CLIENT_LOG",
                          "/tmp/codeg-mcp-relay-client.log")
CONNECT_TIMEOUT = 10.0
RETRY_MIN = 0.5
RETRY_MAX = 10.0
MAX_ATTEMPTS = 60
INIT_MAX = 64 * 1024
PENDING_MAX = 1024 * 1024
LINE_MAX = 1024 * 1024


def log(msg):
    try:
        if os.path.exists(LOG_FILE) and os.path.getsize(LOG_FILE) > 1_000_000:
            os.replace(LOG_FILE, LOG_FILE + ".1")
        with open(LOG_FILE, "a") as f:
            f.write("%s %s\n" % (time.strftime("%Y-%m-%dT%H:%M:%S"), msg))
    except Exception:
        pass


def write_all(fd, data):
    view = memoryview(data)
    while view:
        n = os.write(fd, view)
        if n <= 0:
            raise OSError("short write")
        view = view[n:]


def read_secret():
    with open(SECRET_FILE, "r") as f:
        return f.read().strip()


def classify_init(data, line_buf):
    """Return (init_lines, new_line_buf): keep initialize/initialized lines."""
    line_buf += data
    out = bytearray()
    while b"\n" in line_buf:
        line, line_buf = line_buf.split(b"\n", 1)
        try:
            msg = json.loads(line)
        except Exception:
            continue
        if isinstance(msg, dict) and msg.get("method") in (
                "initialize", "notifications/initialized"):
            out += line + b"\n"
    if len(line_buf) > LINE_MAX:
        line_buf = b""
    return bytes(out), line_buf


def strip_init(data):
    """Drop initialize/initialized lines from a pending chunk."""
    out = bytearray()
    parts = data.split(b"\n")
    for i, line in enumerate(parts):
        if i == len(parts) - 1:
            out += line
            break
        try:
            msg = json.loads(line)
        except Exception:
            out += line + b"\n"
            continue
        if isinstance(msg, dict) and msg.get("method") in (
                "initialize", "notifications/initialized"):
            continue
        out += line + b"\n"
    return bytes(out)


def connect(header, init_buf):
    host, port = ADDR.rsplit(":", 1)
    s = socket.create_connection((host, int(port)), timeout=CONNECT_TIMEOUT)
    s.settimeout(None)
    try:
        s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    except Exception:
        pass
    s.sendall(header + init_buf)
    return s


def main():
    try:
        secret = read_secret()
    except Exception as e:
        sys.stderr.write("codeg-mcp-relay: cannot read secret: %s\n" % e)
        return 1
    header = json.dumps({"secret": secret, "args": sys.argv[1:],
                         "cwd": os.getcwd(), "home": os.path.expanduser("~")},
                        separators=(",", ":"), ensure_ascii=False).encode() + b"\n"
    conn = None
    init_buf = b""
    line_buf = b""
    pending = b""
    stdin_open = True
    attempts = 0
    backoff = RETRY_MIN
    log("start pid=%d addr=%s" % (os.getpid(), ADDR))
    while True:
        if conn is None:
            try:
                conn = connect(header, init_buf)
                log("connected")
                if pending:
                    data = strip_init(pending)
                    if data:
                        conn.sendall(data)
                    pending = b""
            except Exception as e:
                attempts += 1
                log("connect failed (%d): %s: %s" % (attempts, type(e).__name__, e))
                if attempts >= MAX_ATTEMPTS:
                    log("giving up")
                    return 1
                time.sleep(backoff)
                backoff = min(backoff * 2, RETRY_MAX)
                continue
        fds = [conn]
        if stdin_open:
            fds.append(0)
        try:
            ready, _, _ = select.select(fds, [], [], 1.0)
        except Exception:
            ready = []
        if 0 in ready:
            try:
                b = os.read(0, 65536)
            except Exception:
                b = b""
            if not b:
                stdin_open = False
                try:
                    conn.shutdown(socket.SHUT_WR)
                except Exception:
                    pass
            else:
                init, line_buf = classify_init(b, line_buf)
                if init:
                    init_buf = (init_buf + init)[-INIT_MAX:]
                pending = (pending + b)[-PENDING_MAX:]
                try:
                    conn.sendall(b)
                    pending = b""
                except Exception:
                    log("send failed")
                    try:
                        conn.close()
                    except Exception:
                        pass
                    conn = None
                    continue
        if conn is not None and conn in ready:
            try:
                b = conn.recv(65536)
            except Exception:
                b = b""
            if not b:
                try:
                    conn.close()
                except Exception:
                    pass
                conn = None
                log("disconnected")
                if not stdin_open:
                    return 0
                attempts += 1
                if attempts >= MAX_ATTEMPTS:
                    log("giving up after disconnect")
                    return 1
                time.sleep(backoff)
                backoff = min(backoff * 2, RETRY_MAX)
                continue
            attempts = 0
            backoff = RETRY_MIN
            try:
                write_all(1, b)
            except Exception:
                return 0
    return 0


if __name__ == "__main__":
    signal.signal(signal.SIGPIPE, signal.SIG_IGN)
    sys.exit(main())
