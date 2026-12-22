#!/usr/bin/env python3
"""Hermetic fail-first test for cred-direct-canary-final-gate.py.

Fake broker HTTP + unix admin socket, fake lane gitconfig, fake nft snapshot.
Injects a mint failure after the route is verified mounted, then asserts the
gate invokes rollback and verifies the direct route disappears (404).
"""
from __future__ import annotations

import http.server
import json
import os
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
from pathlib import Path

HERE = Path(__file__).resolve().parent
GATE = HERE / "cred-direct-canary-final-gate.py"


class AdminServer(socketserver.UnixStreamServer):
    def __init__(self, path: str, state: dict):
        self.state = state
        super().__init__(path, AdminHandler)


class AdminHandler(socketserver.StreamRequestHandler):
    def handle(self) -> None:
        line = self.rfile.readline().decode()
        headers = {}
        while True:
            h = self.rfile.readline().decode()
            if h in ("\r\n", "\n", ""):
                break
            k, _, v = h.partition(":")
            headers[k.strip().lower()] = v.strip()
        body = self.rfile.read(int(headers.get("content-length", "0") or "0"))
        method, path, _ = line.strip().split(" ", 2)
        if path == "/v1/capability" and method == "POST":
            resp = {"token": self.server.state["scratch"]}
            code = 200
        elif path == "/v1/capability/revoke" and method == "POST":
            self.server.state["revoked"].add(self.server.state["scratch"])
            resp = {"revoked": 1}
            code = 200
        else:
            resp, code = {"error": "not found"}, 404
        raw = json.dumps(resp).encode()
        self.wfile.write(f"HTTP/1.1 {code} OK\r\nContent-Type: application/json\r\nContent-Length: {len(raw)}\r\nConnection: close\r\n\r\n".encode() + raw)


class BrokerHandler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):  # noqa: D401
        return

    def _respond(self, code: int, obj: dict):
        raw = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        st = self.server.state
        if self.path == "/healthz":
            return self._respond(200, {"ok": True})
        if self.path == "/v1/capability/self":
            return self._respond(200, {
                "merge_refs": ["refs/heads/beta"],
                "grants": [{"entry": "git/github", "ops": ["fetch", "push"],
                            "ref_allow": ["refs/heads/fix/*", "refs/heads/beta"],
                            "merge_ref": "refs/heads/beta", "grant_type": "merge"}],
            })
        return self._respond(404, {"code": "not-found"})

    def do_POST(self):
        st = self.server.state
        n = int(self.headers.get("Content-Length", "0") or "0")
        if n:
            self.rfile.read(n)
        if self.path == "/v1/capability/direct-fetch":
            if os.path.exists(st["rollback_marker"]):
                return self._respond(404, {"code": "not-found"})
            auth = self.headers.get("Authorization", "")
            if not auth:
                return self._respond(401, {"code": "token-missing"})
            tok = auth.split(" ", 1)[-1]
            if tok in st["revoked"]:
                return self._respond(401, {"code": "token-revoked"})
            if tok == st["scratch"]:
                return self._respond(502, {"code": "upstream-failure"})
            return self._respond(401, {"code": "token-invalid"})
        return self._respond(404, {"code": "not-found"})


class BrokerServer(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True


def main() -> int:
    tmp = tempfile.mkdtemp(prefix="cred-direct-gate-test-")
    marker = os.path.join(tmp, "rollback.marker")
    scratch = "cbt_test_scratch_token_never_print"
    state = {"scratch": scratch, "revoked": set(), "rollback_marker": marker}
    broker = BrokerServer(("127.0.0.1", 0), BrokerHandler)
    broker.state = state
    port = broker.server_address[1]
    threading.Thread(target=broker.serve_forever, daemon=True).start()
    admin_sock = os.path.join(tmp, "admin.sock")
    admin = AdminServer(admin_sock, state)
    os.chmod(admin_sock, 0o600)
    threading.Thread(target=admin.serve_forever, daemon=True).start()
    audit = os.path.join(tmp, "audit.jsonl")
    with open(audit, "w", encoding="utf-8") as fh:
        fh.write(json.dumps({"event": "preexisting", "ok": True}) + "\n")
    nft = os.path.join(tmp, "nft.rules")
    Path(nft).write_text("table inet bridge {\n chain out { limit rate 10/second; }\n}\n", encoding="utf-8")
    lane_cfg = os.path.join(tmp, "lane.gitconfig")
    prefix = f"http://127.0.0.1:{port}/v1/git/git/github/"
    cnb = f"http://127.0.0.1:{port}/v1/git/git/cnb/"
    Path(lane_cfg).write_text(
        "[credential \"https://github.com\"]\n"
        "\thelper = !cred-git-helper --direct\n"
        "\tuseHttpPath = true\n"
        f"[url \"{prefix}\"]\n"
        "\tpushInsteadOf = https://github.com/\n"
        "\tpushInsteadOf = git@github.com:\n"
        f"[url \"{cnb}\"]\n"
        "\tinsteadOf = https://cnb.cool/\n",
        encoding="utf-8",
    )
    env = os.environ.copy()
    env["BRIDGE_CRED_TOKEN"] = "cbt_test_lane_token_never_print"
    env["PATH"] = tmp + os.pathsep + env.get("PATH", "")
    out = subprocess.run([
        sys.executable, str(GATE),
        "--broker-url", f"http://127.0.0.1:{port}",
        "--token-env", "BRIDGE_CRED_TOKEN",
        "--admin-socket", admin_sock,
        "--audit-jsonl", audit,
        "--lane-gitconfig", lane_cfg,
        "--nft-rules-file", nft,
        "--before-bytes-out", "1000",
        "--after-bytes-out", "50",
        "--rollback-cmd", f"touch {marker}",
        "--rollback-wait-s", "5",
    ], env=env, capture_output=True, text=True, timeout=60)
    text = out.stdout + "\n" + out.stderr
    rows = []
    for line in out.stdout.splitlines():
        try:
            rows.append(json.loads(line))
        except Exception:
            pass
    by_name = {r.get("check"): r for r in rows if r.get("event") == "gate_check"}
    verdict = next((r for r in rows if r.get("event") == "gate_verdict"), {})
    rb = by_name.get("rollback.auto_verify", {})
    ok = (
        out.returncode == 1
        and by_name.get("traffic.drop_90", {}).get("result") == "PASS"
        and by_name.get("nft.rate_limit_active", {}).get("result") == "PASS"
        and by_name.get("token.single_repo_mint", {}).get("result") == "FAIL"
        and by_name.get("token.revoke", {}).get("result") == "PASS"
        and rb.get("result") == "PASS"
        and verdict.get("result") == "FAIL"
        and verdict.get("rollback_invoked") == "true"
        and verdict.get("rollback_verified") == "true"
        and "cbt_" not in text
    )
    if not ok:
        print("TEST_FAIL")
        print(text)
        return 1
    print(f"TEST_PASS hermetic=failure-auto-rollback rollback_invoked={verdict.get('rollback_invoked')} "
          f"rollback_verified={verdict.get('rollback_verified')} token_leak=none rc={out.returncode}")
    admin.shutdown()
    broker.shutdown()
    return 0


if __name__ == "__main__":
    sys.exit(main())
