#!/usr/bin/env python3
# bridge-ws-mcp-client: codeg-mcp stdio → WebSocket → control-plane mcp-bridge.
#
# codeg spawns this in place of codeg-mcp on the executor. It sends the original
# args as a metadata frame, then proxies MCP bytes both ways.
#
# Transport is pure stdlib (socket/ssl/struct/base64): agent-backend sessions
# have python3 but neither the websocket-client package nor pip, so the wrapper
# cannot depend on third-party modules.
#
# Environment:
#   CODEG_MCP_WS_URL          wss://host/v1/mcp (or .bridge-mcp.url)
#   CODEG_MCP_WS_SECRET_FILE  .bridge-mcp.secret (0600)
import base64
import hashlib
import json
import os
import socket
import ssl
import struct
import sys
import threading
import time
import urllib.parse

DEFAULT_URL = "wss://colab.uglycat.cc/v1/mcp"
def _state_file(name):
    # Windows resident lanes have no /tmp. The wrapper is installed next to
    # its state files, so use the script directory there; Linux keeps /tmp.
    if os.name == "nt":
        return os.path.join(os.path.dirname(os.path.abspath(__file__)), name)
    return "/tmp/" + name


URL_FILE = os.environ.get("CODEG_MCP_WS_URL_FILE", _state_file(".bridge-mcp.url"))
SECRET_FILE = os.environ.get("CODEG_MCP_WS_SECRET_FILE", _state_file(".bridge-mcp.secret"))
WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

OP_CONT = 0x0
OP_TEXT = 0x1
OP_BINARY = 0x2
OP_CLOSE = 0x8
OP_PING = 0x9
OP_PONG = 0xA


def read_url():
    v = os.environ.get("CODEG_MCP_WS_URL", "").strip()
    if v:
        return v
    try:
        with open(URL_FILE) as f:
            v = f.read().strip()
            if v:
                return v
    except OSError:
        pass
    return DEFAULT_URL


def read_secret():
    try:
        with open(SECRET_FILE) as f:
            v = f.read().strip()
    except OSError as exc:
        sys.stderr.write("codeg-mcp-ws: read secret %s: %s\n" % (SECRET_FILE, exc))
        sys.exit(2)
    if len(v) < 16:
        sys.stderr.write("codeg-mcp-ws: secret too short\n")
        sys.exit(2)
    return v


class WSClient:
    """Minimal RFC 6455 client: handshake, masked client frames, fragmented
    server messages, ping→pong. Raises on connect/handshake/protocol errors."""

    def __init__(self, url, headers, timeout=20):
        parts = urllib.parse.urlparse(url)
        if parts.scheme not in ("ws", "wss"):
            raise ValueError("unsupported scheme %r" % parts.scheme)
        host = parts.hostname
        port = parts.port or (443 if parts.scheme == "wss" else 80)
        path = parts.path or "/"
        if parts.query:
            path += "?" + parts.query
        sock = socket.create_connection((host, port), timeout=timeout)
        if parts.scheme == "wss":
            sock = ssl.create_default_context().wrap_socket(
                sock, server_hostname=host)
        self.sock = sock
        self.buf = bytearray()
        key = base64.b64encode(os.urandom(16)).decode()
        lines = [
            "GET %s HTTP/1.1" % path,
            "Host: %s" % host,
            "Upgrade: websocket",
            "Connection: Upgrade",
            "Sec-WebSocket-Key: %s" % key,
            "Sec-WebSocket-Version: 13",
        ]
        for k, v in headers:
            lines.append("%s: %s" % (k, v))
        lines.append("")
        lines.append("")
        sock.sendall("\r\n".join(lines).encode())
        head = self._read_until(b"\r\n\r\n", timeout)
        text = head.decode("latin-1")
        if " 101 " not in text.split("\r\n", 1)[0]:
            raise ValueError("handshake failed: %s" % text.split("\r\n", 1)[0])
        expect = base64.b64encode(
            hashlib.sha1((key + WS_GUID).encode()).digest()).decode()
        if ("sec-websocket-accept: %s" % expect.lower()) not in text.lower():
            raise ValueError("handshake accept mismatch")
        self.sock.settimeout(None)

    def _read_until(self, sep, timeout):
        self.sock.settimeout(timeout)
        while sep not in self.buf:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise ConnectionError("eof during handshake")
            self.buf += chunk
        idx = self.buf.index(sep) + len(sep)
        out = bytes(self.buf[:idx])
        del self.buf[:idx]
        return out

    def _read_exact(self, n):
        while len(self.buf) < n:
            chunk = self.sock.recv(65536)
            if not chunk:
                raise ConnectionError("eof reading frame")
            self.buf += chunk
        out = bytes(self.buf[:n])
        del self.buf[:n]
        return out

    def _send_frame(self, opcode, data, fin=True):
        header = bytearray()
        header.append((0x80 if fin else 0x00) | opcode)
        n = len(data)
        if n < 126:
            header.append(0x80 | n)
        elif n < 65536:
            header.append(0x80 | 126)
            header += struct.pack(">H", n)
        else:
            header.append(0x80 | 127)
            header += struct.pack(">Q", n)
        mask = os.urandom(4)
        header += mask
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
        self.sock.sendall(bytes(header) + masked)

    def send_text(self, text):
        self._send_frame(OP_TEXT, text.encode())

    def send_binary(self, data):
        self._send_frame(OP_BINARY, data)

    def _recv_frame(self):
        b0, b1 = self._read_exact(2)
        fin = bool(b0 & 0x80)
        opcode = b0 & 0x0F
        masked = bool(b1 & 0x80)
        n = b1 & 0x7F
        if n == 126:
            n = struct.unpack(">H", self._read_exact(2))[0]
        elif n == 127:
            n = struct.unpack(">Q", self._read_exact(8))[0]
        mask = self._read_exact(4) if masked else None
        data = self._read_exact(n)
        if mask:
            data = bytes(b ^ mask[i % 4] for i, b in enumerate(data))
        return fin, opcode, data

    def recv_data(self):
        """Return (opcode, payload) for one complete message. Ping is
        answered internally; close is returned so the caller can stop."""
        parts = []
        opcode = None
        while True:
            fin, op, data = self._recv_frame()
            if op == OP_PING:
                self._send_frame(OP_PONG, data)
                continue
            if op == OP_PONG:
                continue
            if op == OP_CLOSE:
                return OP_CLOSE, data
            if op in (OP_TEXT, OP_BINARY):
                opcode = op
                parts.append(data)
            elif op == OP_CONT:
                parts.append(data)
            else:
                raise ValueError("unexpected opcode %d" % op)
            if fin:
                return opcode, b"".join(parts)

    def close(self):
        try:
            self._send_frame(OP_CLOSE, b"")
        except Exception:
            pass
        try:
            self.sock.close()
        except Exception:
            pass


def main():
    url = read_url()
    secret = read_secret()
    meta = {
        "args": sys.argv[1:],
        "cwd": os.getcwd(),
        "home": os.environ.get("HOME", "/tmp"),
    }
    headers = [("X-Bridge-Mcp-Secret", secret)]
    backoff = 0.5
    while True:
        try:
            ws = WSClient(url, headers, timeout=20)
            ws.send_text(json.dumps(meta))
            break
        except Exception as exc:
            sys.stderr.write("codeg-mcp-ws: connect %s: %s\n" % (url, exc))
            time.sleep(backoff)
            backoff = min(backoff * 2, 10.0)

    stop = threading.Event()

    def stdin_reader():
        try:
            while not stop.is_set():
                try:
                    chunk = os.read(0, 32768)
                except OSError:
                    break
                if not chunk:
                    break
                try:
                    ws.send_binary(chunk)
                except Exception:
                    break
        finally:
            # No TCP half-close through the bridge; close once stdin is done.
            time.sleep(0.2)
            stop.set()
            try:
                ws.close()
            except Exception:
                pass

    threading.Thread(target=stdin_reader, daemon=True).start()
    try:
        while not stop.is_set():
            op, data = ws.recv_data()
            if op == OP_CLOSE:
                break
            if data:
                os.write(1, data)
    except Exception as exc:
        if not stop.is_set():
            sys.stderr.write("codeg-mcp-ws: recv: %s\n" % exc)
    stop.set()


if __name__ == "__main__":
    main()
