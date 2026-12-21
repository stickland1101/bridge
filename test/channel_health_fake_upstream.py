#!/usr/bin/env python3
"""Local fake OpenAI-compatible upstream for channel-health smoke tests.

No real network/upstream is contacted. Control endpoint:
  GET /__control?key=ds&mode=ok|auth|rate|down|slow
Modes can be changed per channel key.
"""
import json
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

MODES = {"stable": "ok", "subq": "ok", "temp": "ok", "openrouter": "ok", "gemini": "ok", "hy": "ok", "claude": "ok", "minimax": "ok"}
LOCK = threading.Lock()


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        return

    def _send(self, code, payload):
        if isinstance(payload, (dict, list)):
            payload = json.dumps(payload, separators=(",", ":")).encode()
        elif isinstance(payload, str):
            payload = payload.encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        try:
            self.wfile.write(payload)
        except BrokenPipeError:
            pass

    def do_GET(self):
        u = urlparse(self.path)
        if u.path == "/__control":
            q = parse_qs(u.query)
            key = (q.get("key") or [""])[0]
            mode = (q.get("mode") or [""])[0]
            if key not in MODES or mode not in {"ok", "auth", "payment", "rate", "down", "slow"}:
                self._send(400, {"error": {"code": "BAD_CONTROL"}})
                return
            with LOCK:
                MODES[key] = mode
            self._send(200, {"ok": True, "key": key, "mode": mode})
            return
        self._send(404, {"error": {"code": "NOT_FOUND"}})

    def do_POST(self):
        u = urlparse(self.path)
        parts = [p for p in u.path.split("/") if p]
        if len(parts) != 3 or parts[1:] != ["chat", "completions"] or parts[0] not in MODES:
            self._send(404, {"error": {"code": "BAD_PATH"}})
            return
        key = parts[0]
        with LOCK:
            mode = MODES.get(key, "ok")
        length = int(self.headers.get("Content-Length") or "0")
        raw = self.rfile.read(length)
        try:
            req = json.loads(raw)
        except Exception:
            self._send(400, {"error": {"code": "BAD_JSON"}})
            return
        if self.headers.get("User-Agent") != "pi/1.0":
            self._send(400, {"error": {"code": "BAD_USER_AGENT"}})
            return
        if not (self.headers.get("x-opencode-session") or "").strip():
            self._send(400, {"error": {"code": "MISSING_SESSION"}})
            return
        auth = self.headers.get("Authorization") or ""
        if not auth.startswith("Bearer ") or len(auth) <= len("Bearer "):
            self._send(400, {"error": {"code": "MISSING_BEARER"}})
            return
        if not isinstance(req.get("model"), str) or not req["model"]:
            self._send(400, {"error": {"code": "MISSING_MODEL"}})
            return
        tools = req.get("tools")
        is_tool = isinstance(tools, list) and len(tools) > 0
        if is_tool:
            if not isinstance(req.get("tool_choice"), dict):
                self._send(400, {"error": {"code": "MISSING_TOOL_CHOICE"}})
                return
            fn = tools[0].get("function", {}) if isinstance(tools[0], dict) else {}
            if fn.get("name") != "bridge_health_probe" or not isinstance(fn.get("parameters"), dict):
                self._send(400, {"error": {"code": "BAD_TOOL_DEFINITION"}})
                return
        if mode == "slow":
            time.sleep(0.5)
            mode = "ok"
        if mode == "auth":
            # Echo the bearer token and a raw marker in the response body to
            # prove probe/state/events/report never persist response bodies.
            self._send(401, {"error": {"code": "API_KEY_DISABLED", "message": "RAW_BODY_LEAK_MARKER " + auth}})
            return
        if mode == "payment":
            # 402 is a one-confirmation auth/payment failure like 401.
            self._send(402, {"error": {"code": "PAYMENT_REQUIRED", "message": "RAW_BODY_LEAK_MARKER " + auth}})
            return
        if mode == "rate":
            self._send(429, {"error": {"code": "RATE_LIMITED", "message": "RAW_BODY_LEAK_MARKER"}})
            return
        if mode == "down":
            self._send(503, {"error": {"code": "UPSTREAM_UNAVAILABLE", "message": "RAW_BODY_LEAK_MARKER"}})
            return
        if is_tool:
            self._send(200, {
                "choices": [{
                    "finish_reason": "tool_calls",
                    "message": {
                        "role": "assistant",
                        "content": None,
                        "tool_calls": [{
                            "id": "call_smoke_1",
                            "type": "function",
                            "function": {
                                "name": "bridge_health_probe",
                                "arguments": "{\"ping\":\"ok\"}",
                            },
                        }],
                    },
                }]
            })
        else:
            self._send(200, {"choices": [{"finish_reason": "stop", "message": {"role": "assistant", "content": "OK"}}]})


def main():
    port_file = sys.argv[1]
    srv = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    port = srv.server_address[1]
    with open(port_file, "w", encoding="utf-8") as f:
        f.write(str(port))
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
