#!/usr/bin/env python3
"""Fail-first real-process backtest gate for the unified bridge.db keystore.

Builds the real cred-key + cred-broker binaries and drives them against a
temporary state dir, real SQLite bridge.db, and a loopback fake upstream.
All secrets are generated fake values; neither secrets nor master-key material
are ever printed. Exits 0 only if every invariant passes.
"""
import base64
import http.server
import json
import os
import secrets
import shutil
import signal
import socket
import sqlite3
import stat
import subprocess
import sys
import tempfile
import threading
import traceback
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
T = Path(tempfile.mkdtemp(prefix="credsecrets-gate-", dir=os.environ.get("TMPDIR") or "/tmp"))
BIN = T / "bin"
MASTER = T / "master.key"
SECRETS = []
SECRET_BYTES = []


def fail(msg):
    print("FAIL: " + msg, flush=True)
    cleanup()
    sys.exit(1)


def passf(msg):
    print("PASS: " + msg, flush=True)


def redact(text):
    for s in SECRET_BYTES + ([MASTER.read_bytes().strip()] if MASTER.exists() else []):
        if s:
            text = text.replace(s.decode("utf-8", "ignore"), "<redacted>")
    return text


def cleanup():
    try:
        shutil.rmtree(T, ignore_errors=True)
    except Exception:
        pass


def run(cmd, input_bytes=None, env=None, timeout=180, what="command"):
    cp = subprocess.run(cmd, input=input_bytes, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                        env=env, timeout=timeout)
    if cp.returncode != 0:
        tail = (cp.stdout[-1500:] + b"\n" + cp.stderr[-1500:]).decode("utf-8", "replace")
        fail(f"{what} rc={cp.returncode}: {redact(tail)}")
    return cp


def add_secret(value):
    SECRETS.append(value)
    SECRET_BYTES.append(value.encode())


def new_secret(prefix):
    s = prefix + "_" + secrets.token_hex(12)
    add_secret(s)
    return s


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def wait_until(pred, timeout=12.0, interval=0.05):
    deadline = time.time() + timeout
    while time.time() < deadline:
        if pred():
            return True
        time.sleep(interval)
    return False


class FakeUpstream:
    def __init__(self):
        self.lock = threading.Lock()
        self.expected = ""
        self.hits = self.ok = self.bad = 0
        self.lane_forwarded = False
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path == "/healthz":
                    self.send_response(200); self.end_headers(); self.wfile.write(b"ok"); return
                with outer.lock:
                    outer.hits += 1
                    good = self.headers.get("Authorization", "") == "Bearer " + outer.expected
                    if good:
                        outer.ok += 1
                        outer.lane_forwarded = self.headers.get("X-Bridge-Lane") is not None
                    else:
                        outer.bad += 1
                body = b'{"ok":true,"path":"/v1/check"}' if good else b'{"ok":false,"error":"injected-credential-missing"}'
                self.send_response(200 if good else 401)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, fmt, *args):
                pass

        self.httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.port = self.httpd.server_address[1]
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    def reset(self, expected):
        with self.lock:
            self.expected = expected
            self.hits = self.ok = self.bad = 0
            self.lane_forwarded = False

    def stop(self):
        self.httpd.shutdown()
        self.httpd.server_close()


UP = FakeUpstream()
UP_URL = f"http://127.0.0.1:{UP.port}"


def cred_key_bin():
    return str(BIN / "cred-key")


def import_key(state_dir, name, secret, command="import", upstream=None, hosts=None):
    state_dir.mkdir(parents=True, exist_ok=True)
    cmd = [cred_key_bin(), command, "-store", str(state_dir), "-key-file", str(MASTER),
           "-audit", str(state_dir / "audit.jsonl"), "-name", name, "-kind", "api",
           "-upstream", upstream or UP_URL, "-ops", "GET", "-hosts", hosts or f"127.0.0.1:{UP.port}/v1",
           "-in", "-"]
    cp = run(cmd, input_bytes=(secret + "\n").encode(), what=f"cred-key {command} {name}")
    if secret.encode() in cp.stdout or secret.encode() in cp.stderr:
        fail(f"cred-key {command} leaked secret to output")
    keys = state_dir / "keys.json"
    if not keys.exists() or stat.S_IMODE(keys.stat().st_mode) != 0o600:
        fail(f"keys.json missing or wrong mode after {command}")
    return cp


def write_config(path, state_dir, admin_sock, dp_port):
    cfg = {
        "data_addr": f"127.0.0.1:{dp_port}",
        "admin_socket": str(admin_sock),
        "state_dir": str(state_dir),
        "keystore": True,
        "key_file": str(MASTER),
        "entries": [{
            "name": "api/smoke", "kind": "api", "upstream": UP_URL,
            "headers": [{"name": "Authorization", "format": "Bearer {secret}", "key_ref": "api/smokekey"}],
        }],
    }
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(cfg, indent=2) + "\n")
    path.chmod(0o600)


class Broker:
    def __init__(self, phase, state_dir, config_path, db_path, spool_path, extra_args, expect_log):
        self.name = phase
        self.state_dir = state_dir
        self.config = config_path
        self.admin_sock = state_dir / "admin.sock"
        self.log_path = state_dir / f"broker-{phase}.log"
        self.dp_port = free_port()
        write_config(config_path, state_dir, self.admin_sock, self.dp_port)
        env = os.environ.copy()
        env["BRIDGE_DB"] = str(db_path)
        env["BRIDGE_CRED_EVENTS_SPOOL"] = str(spool_path)
        env.pop("BRIDGE_CRED_SECRETS_SOURCE", None)
        env.pop("BRIDGE_CRED_SECRETS_DUALWRITE", None)
        self.log_fh = open(self.log_path, "wb")
        cmd = [str(BIN / "cred-broker"), "-config", str(config_path)] + extra_args
        self.proc = subprocess.Popen(cmd, cwd=str(ROOT), env=env, stdout=self.log_fh, stderr=subprocess.STDOUT)

        def ready():
            if self.proc.poll() is not None:
                fail(f"broker {phase} exited early rc={self.proc.returncode}: {redact(self.read_log()[-1200:])}")
            if not self.admin_sock.exists():
                return False
            s = socket.socket()
            s.settimeout(0.2)
            try:
                s.connect(("127.0.0.1", self.dp_port))
                return True
            except OSError:
                return False
            finally:
                s.close()

        if not wait_until(ready, timeout=12):
            fail(f"broker {phase} did not become ready: {redact(self.read_log()[-1200:])}")
        if expect_log and not wait_until(lambda: expect_log in self.read_log(), timeout=5):
            fail(f"broker {phase} missing expected log {expect_log!r}: {redact(self.read_log()[-1200:])}")
        log = self.read_log()
        for s in SECRET_BYTES:
            if s.decode() in log:
                fail(f"broker {phase} log leaked plaintext secret")
        if MASTER.exists():
            mb = MASTER.read_text().strip()
            if mb in log:
                fail(f"broker {phase} log leaked master key")

    def read_log(self):
        if not self.log_fh.closed:
            self.log_fh.flush()
        return self.log_path.read_text(errors="replace")

    def stop(self):
        if self.proc.poll() is None:
            self.proc.send_signal(signal.SIGTERM)
            try:
                self.proc.wait(timeout=6)
            except subprocess.TimeoutExpired:
                self.proc.kill(); self.proc.wait(timeout=3)
        self.log_fh.close()
        if self.proc.returncode not in (0, -15, 143):
            fail(f"broker {self.name} unexpected exit rc={self.proc.returncode}")

    def issue_token(self):
        payload = json.dumps({
            "lane": "lane-smoke", "ttl_s": 120,
            "grants": [{"entry": "api/smoke", "ops": ["GET"],
                        "hosts": [f"127.0.0.1:{UP.port}/v1"]}],
        }).encode()
        cp = subprocess.run([
            "curl", "-sS", "--unix-socket", str(self.admin_sock), "-X", "POST",
            "http://localhost/v1/capability", "-H", "Content-Type: application/json",
            "--data-binary", "@-", "-w", "\n%{http_code}",
        ], input=payload, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=15)
        if cp.returncode != 0:
            fail(f"broker {self.name} capability curl failed")
        try:
            body, code = cp.stdout.decode().rsplit("\n", 1)
            if code.strip() != "200":
                fail(f"broker {self.name} capability issue http={code.strip()}")
            tok = json.loads(body).get("token", "")
        except Exception:
            fail(f"broker {self.name} capability issue response unparseable")
        if not tok:
            fail(f"broker {self.name} capability issue returned empty token")
        return tok

    def call_api_ok(self, label):
        tok = self.issue_token()
        url = f"http://127.0.0.1:{self.dp_port}/v1/api/api%2Fsmoke/v1/check"
        req = urllib.request.Request(url, headers={
            "Authorization": "Bearer " + tok, "X-Bridge-Lane": "lane-smoke",
        })
        try:
            with urllib.request.urlopen(req, timeout=15) as resp:
                code = resp.status
                body = resp.read()
        except urllib.error.HTTPError as e:
            code = e.code
            body = e.read()
        if code != 200 or b'"ok":true' not in body:
            fail(f"broker {self.name} API call {label} http={code} body={body[:200]!r}")
        for s in SECRET_BYTES:
            if s in body:
                fail(f"broker {self.name} response leaked plaintext secret")
        if UP.lane_forwarded:
            fail(f"broker {self.name} forwarded lane header upstream")


def sqlite_rows(db_path, query):
    con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    try:
        return con.execute(query).fetchall()
    finally:
        con.close()


def db_bytes(db_path):
    out = b""
    for p in sorted(db_path.parent.glob(db_path.name + "*")):
        if p.is_file():
            out += p.read_bytes()
    return out


def scan_no_sensitive(root, needles):
    for p in root.rglob("*"):
        if not p.is_file():
            continue
        if p == MASTER or p.name == "master.key" or "bin" in p.parts:
            continue
        data = p.read_bytes()
        for label, needle in needles:
            if needle and needle in data:
                fail(f"{label} found in {p.relative_to(root)}")


def main():
    print(f"gate tmp={T}", flush=True)
    BIN.mkdir(parents=True, exist_ok=True)
    run(["go", "build", "-o", str(BIN / "cred-key"), "./cmd/cred-key"], what="go build cred-key")
    run(["go", "build", "-o", str(BIN / "cred-broker"), "./cmd/cred-broker"], what="go build cred-broker")
    passf("built real cred-key and cred-broker binaries")

    run([cred_key_bin(), "init-key", "-key-file", str(MASTER)], what="init-key")
    master_hex = MASTER.read_text().strip()
    try:
        master_raw = bytes.fromhex(master_hex)
    except ValueError:
        fail("master.key is not valid hex")
    if len(master_raw) != 32 or stat.S_IMODE(MASTER.stat().st_mode) != 0o600:
        fail("master.key shape/mode invalid")
    passf("init-key mode=0600 decoded_bytes=32")

    db_secret = new_secret("smoke_fake_db")
    legacy_new_secret = new_secret("smoke_fake_legacy_new")
    extra_secret = new_secret("smoke_fake_extra")
    fallback_secret = new_secret("smoke_fake_fallback")
    escape_secret = new_secret("smoke_fake_escape")

    # ---- Phase A: main DB path, import counts, DB wins, DB-only cold start ----
    phaseA = T / "phaseA"
    stateA = phaseA / "state"
    dbA = phaseA / "bridge.db"
    spoolA = phaseA / "spool.jsonl"
    import_key(stateA, "api/smokekey", db_secret)
    UP.reset(db_secret)
    b1 = Broker("A1", stateA, phaseA / "config1.json", dbA, spoolA,
                ["-keystore-source", "db", "-keystore-dualwrite", "off"],
                "legacy keys.json import entries=1 existing=0 imported=1")
    b1.call_api_ok("A1-import")
    if UP.ok != 1 or UP.bad != 0:
        fail(f"A1 upstream check ok={UP.ok} bad={UP.bad}")
    b1.stop()
    passf("real broker startup + admin issue + API injection via DB-imported entry (import counts 1/0/1)")

    # keys.json gets a sibling entry and a differing value for the existing name.
    import_key(stateA, "api/extra", extra_secret)
    import_key(stateA, "api/smokekey", legacy_new_secret, command="update")
    UP.reset(db_secret)
    b2 = Broker("A2", stateA, phaseA / "config2.json", dbA, spoolA,
                ["-keystore-source", "db", "-keystore-dualwrite", "off"],
                "legacy keys.json import entries=2 existing=1 imported=1 names=[api/extra]")
    b2.call_api_ok("A2-db-wins")
    if UP.ok != 1 or UP.bad != 0:
        fail(f"A2 upstream check ok={UP.ok} bad={UP.bad}")
    b2.stop()
    passf("dual-read DB wins over stale keys.json value; import reconciliation total=2 existing=1 imported=1 names=[api/extra]")

    # Preserve legacy file for scanning, then prove DB-only cold start without it.
    backup_keys = phaseA / "keys.legacy.backup.json"
    shutil.copy2(stateA / "keys.json", backup_keys)
    (stateA / "keys.json").unlink()
    UP.reset(db_secret)
    b3 = Broker("A3", stateA, phaseA / "config3.json", dbA, spoolA,
                ["-keystore-source", "db", "-keystore-dualwrite", "off"],
                "legacy keys.json import entries=0 existing=0 imported=0")
    b3.call_api_ok("A3-db-only")
    if UP.ok != 1 or UP.bad != 0:
        fail(f"A3 upstream check ok={UP.ok} bad={UP.bad}")
    b3.stop()
    passf("DB-only cold start (keys.json removed) decrypts/injects from bridge.db ciphertext")

    rows = sqlite_rows(dbA, "SELECT name, cipher, enc_version, nonce, ciphertext FROM cred_secrets ORDER BY name")
    names = [r[0] for r in rows]
    if names != ["api/extra", "api/smokekey"]:
        fail(f"cred_secrets names={names}")
    for name, cipher, enc, nonce, ct in rows:
        if cipher != "aes-256-gcm" or enc != 1:
            fail(f"{name} cipher/encVersion unexpected cipher={cipher} enc={enc}")
        def raw_b64(s):
            return base64.b64decode(s + "=" * (-len(s) % 4))
        if len(raw_b64(nonce)) != 12 or len(raw_b64(ct)) < 16:
            fail(f"{name} nonce/ciphertext length invalid")
        for s in SECRETS:
            if s.encode() in ct.encode() or s.encode() in raw_b64(ct):
                fail(f"{name} ciphertext contains plaintext")
    imp = sqlite_rows(dbA, "SELECT COUNT(*) FROM cred_events WHERE event='key.import.legacy'")[0][0]
    if imp != 2:
        fail(f"legacy import event rows={imp}, want 2")
    passf("cred_secrets rows=2 cipher=aes-256-gcm enc_version=1 nonce=12B atomic import events=2, no plaintext")

    # ---- Phase C: dual-read fallback when bridge.db is unavailable at cold start ----
    phaseC = T / "phaseC"
    stateC = phaseC / "state"
    import_key(stateC, "api/smokekey", fallback_secret)
    blocker = phaseC / "blocker"
    blocker.write_text("not a directory\n")
    UP.reset(fallback_secret)
    bC = Broker("C", stateC, phaseC / "config.json", blocker / "bridge.db",
                phaseC / "spool.jsonl", ["-keystore-source", "db", "-keystore-dualwrite", "off"],
                "database unavailable at open; serving keys.json fallback (entries=1)")
    bC.call_api_ok("C-fallback")
    if UP.ok != 1 or UP.bad != 0:
        fail(f"C upstream check ok={UP.ok} bad={UP.bad}")
    bC.stop()
    if "legacy keys.json import deferred" not in bC.read_log():
        fail("fallback broker did not report deferred legacy import")
    passf("cold-start DB outage falls back to keys.json; real API injection succeeds; no DB writes")

    # ---- Phase D: escape switch keys_json ignores DB and does not mutate cred_secrets ----
    phaseD = T / "phaseD"
    stateD = phaseD / "state"
    import_key(stateD, "api/smokekey", escape_secret)
    snapshot_before = sqlite_rows(dbA, "SELECT name, cipher, enc_version, nonce, ciphertext FROM cred_secrets ORDER BY name")
    UP.reset(escape_secret)
    bD = Broker("D", stateD, phaseD / "config.json", dbA, phaseD / "spool.jsonl",
                ["-keystore-source", "keys_json", "-keystore-dualwrite", "off"],
                "encrypted keystore enabled (source=keys_json, keys_json_mirror=false")
    bD.call_api_ok("D-escape")
    if UP.ok != 1 or UP.bad != 0:
        fail(f"D upstream check ok={UP.ok} bad={UP.bad}")
    bD.stop()
    snapshot_after = sqlite_rows(dbA, "SELECT name, cipher, enc_version, nonce, ciphertext FROM cred_secrets ORDER BY name")
    if snapshot_after != snapshot_before:
        fail("escape switch mutated cred_secrets rows")
    passf("escape switch -keystore-source keys_json serves keys.json and leaves DB cred_secrets unchanged")

    # ---- Leak scans: DB family, keys.json (including stale backup), logs/audit/config ----
    needles = [(f"secret[{i}]", s.encode()) for i, s in enumerate(SECRETS)]
    needles += [("master_raw", master_raw), ("master_hex", master_hex.encode())]
    if any(n and n in db_bytes(dbA) for _, n in needles):
        fail("forbidden plaintext/master material found in bridge.db family")
    scan_no_sensitive(T, needles)
    passf("plaintext secrets and raw/hex master key absent from bridge.db family, keys.json, audit, logs, config")

    UP.stop()
    print("GATE PASS rc=0", flush=True)
    cleanup()


if __name__ == "__main__":
    try:
        main()
    except SystemExit:
        raise
    except Exception as e:
        print(redact(traceback.format_exc()), flush=True)
        fail(f"unexpected error: {type(e).__name__}: {redact(str(e))}")
