#!/usr/bin/env python3
"""Fail-first final acceptance gate for the cred single-window flow.

Covers the full chain:
  button -> GitHub manifest confirm/prefill -> private key straight into
  encrypted keystore (never disk/log) -> repo selection/install ->
  installation auto-discovery + broker configuration -> canary.

Runs real cred-broker and bridge dash binaries against a loopback mock GitHub
API. Never prints or writes the test private key, capability token, or minted
installation token. Exit 0 only when every chain stage PASSes; exit 1 on any
FAIL (the expected result while the chain is incomplete).
"""
import argparse
import base64
import http.client
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

CONVERSION_CODE = "gate-conv-code-20261223"
MOCK_APP_ID = 1234567
MOCK_INSTALL_ID = 198765432
MOCK_SLUG = "bridge-single-window-gate"
MOCK_APP_NAME = "bridge-single-window-gate"
MOCK_REPO_OWNER = "stickland1101"
MOCK_REPO_NAME = "manifest-gate"
MOCK_REPO_FULL = MOCK_REPO_OWNER + "/" + MOCK_REPO_NAME
MOCK_REPO_ID = 1612345678
FAKE_TOKEN_PREFIX = "ghs_gate_fake_"
FORBIDDEN_MARKERS = (b"PRIVATE KEY", b"BEGIN RSA", b"BEGIN PRIVATE")


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path, timeout=15):
        super().__init__("localhost", timeout=timeout)
        self.socket_path = socket_path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.socket_path)


def request(method, url, headers=None, body=None, timeout=20, unix_socket=None):
    headers = dict(headers or {})
    if body is not None and not isinstance(body, (bytes, bytearray)):
        body = str(body).encode()
    if unix_socket:
        conn = UnixHTTPConnection(unix_socket, timeout=timeout)
        target = urllib.parse.urlsplit(url)
        path = target.path or "/"
        if target.query:
            path += "?" + target.query
    else:
        target = urllib.parse.urlsplit(url)
        conn = http.client.HTTPConnection(target.hostname, target.port or 80, timeout=timeout)
        path = (target.path or "/") + (("?" + target.query) if target.query else "")
    try:
        conn.request(method, path, body=body, headers=headers)
        resp = conn.getresponse()
        raw = resp.read()
        return resp.status, {k.lower(): v for k, v in resp.getheaders()}, raw
    finally:
        conn.close()


def parse_json(raw):
    try:
        return json.loads(raw.decode("utf-8", "replace"))
    except Exception:
        return None


def sanitize(s):
    s = re.sub(r"-----BEGIN [^-]+-----.*?-----END [^-]+-----", "<redacted-pem>", str(s), flags=re.S)
    s = re.sub(r"ghs_gate_fake_[A-Za-z0-9_]+", "<redacted-token>", s)
    return s[:400]


class ManagedProc:
    def __init__(self, argv, env, log_path, cwd=None):
        self.log_path = str(log_path)
        self.log_handle = open(log_path, "wb")
        self.proc = subprocess.Popen(
            argv, cwd=cwd, env=env, stdout=self.log_handle, stderr=subprocess.STDOUT,
            start_new_session=True,
        )

    def alive(self):
        return self.proc.poll() is None

    def stop(self):
        if self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(timeout=5)
        try:
            self.log_handle.close()
        except Exception:
            pass

    def tail(self, n=240):
        try:
            data = Path(self.log_path).read_bytes()[-n:]
            return sanitize(data.decode("utf-8", "replace"))
        except Exception:
            return ""


class MockGitHub:
    def __init__(self, pem_text):
        self.pem_text = pem_text
        self.lock = threading.Lock()
        self.issued_tokens = []
        self.meta = {
            "conversions": 0,
            "conversion_auth_header": False,
            "conversion_code_seen": False,
            "installation_lookups": [],
            "mints": 0,
            "mint_auth_bearer": False,
            "mint_auth_jwt_shape": False,
            "mint_install_id_ok": False,
            "mint_bodies": [],
            "deletes": 0,
            "delete_auth_bearer": False,
        }
        self.server = None

    def snapshot(self):
        with self.lock:
            return json.loads(json.dumps(self.meta))

    def start(self):
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def send_json(self, status, obj=None):
                raw = b"" if obj is None else json.dumps(obj).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.send_header("Cache-Control", "no-store")
                self.end_headers()
                if raw:
                    self.wfile.write(raw)

            def auth_bearer(self):
                auth = self.headers.get("Authorization", "")
                tok = auth[7:].strip() if auth.startswith("Bearer ") else ""
                return bool(tok), bool(tok and tok.count(".") == 2 and tok.startswith("ey"))

            def do_GET(self):
                path = urllib.parse.urlsplit(self.path).path
                has_bearer, jwt_shape = self.auth_bearer()
                if path == "/healthz":
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b"ok")
                    return
                if path in ("/app",) or path.startswith("/app/installations") or path.startswith("/repos/") or path.startswith("/user/installations") or path == "/installation/repositories":
                    with owner.lock:
                        owner.meta["installation_lookups"].append({
                            "kind": path if len(path) < 80 else path[:80],
                            "auth_bearer": has_bearer,
                            "auth_jwt_shape": jwt_shape,
                        })
                    if not has_bearer:
                        self.send_json(401, {"message": "bad credentials"})
                        return
                    app = {"id": MOCK_APP_ID, "slug": MOCK_SLUG, "name": MOCK_APP_NAME,
                           "html_url": "https://github.com/apps/" + MOCK_SLUG}
                    inst = {"id": MOCK_INSTALL_ID, "app_id": MOCK_APP_ID,
                            "repository_selection": "selected",
                            "account": {"login": MOCK_REPO_OWNER}}
                    repo_obj = {"id": MOCK_REPO_ID, "name": MOCK_REPO_NAME,
                                "full_name": MOCK_REPO_FULL,
                                "owner": {"login": MOCK_REPO_OWNER}}
                    if path == "/app":
                        self.send_json(200, app)
                    elif path == "/app/installations":
                        self.send_json(200, [inst])
                    elif path == "/app/installations/%d" % MOCK_INSTALL_ID:
                        self.send_json(200, inst)
                    elif path.startswith("/repos/") and path.endswith("/installation"):
                        self.send_json(200, inst)
                    elif path.startswith("/repos/") and path.count("/") == 3:
                        self.send_json(200, repo_obj)
                    elif path == "/user/installations":
                        self.send_json(200, {"total_count": 1, "installations": [inst]})
                    elif path in ("/installation/repositories", "/user/installations/%d/repositories" % MOCK_INSTALL_ID):
                        self.send_json(200, {"total_count": 1, "repositories": [repo_obj]})
                    else:
                        self.send_json(404, {"message": "not found"})
                    return
                self.send_json(404, {"message": "not found"})

            def do_POST(self):
                path = urllib.parse.urlsplit(self.path).path
                length = int(self.headers.get("Content-Length", "0") or "0")
                body = self.rfile.read(length) if length else b""
                if path.startswith("/app-manifests/") and path.endswith("/conversions"):
                    code = path[len("/app-manifests/"):-len("/conversions")]
                    with owner.lock:
                        owner.meta["conversions"] += 1
                        owner.meta["conversion_auth_header"] = bool(self.headers.get("Authorization"))
                        owner.meta["conversion_code_seen"] = (code == CONVERSION_CODE)
                    self.send_json(200, {
                        "id": MOCK_APP_ID, "slug": MOCK_SLUG, "name": MOCK_APP_NAME,
                        "pem": owner.pem_text,
                        "html_url": "https://github.com/apps/" + MOCK_SLUG,
                    })
                    return
                if path.startswith("/app/installations/") and path.endswith("/access_tokens"):
                    mid = path[len("/app/installations/"):-len("/access_tokens")]
                    has_bearer, jwt_shape = self.auth_bearer()
                    try:
                        parsed = json.loads(body.decode("utf-8", "replace"))
                    except Exception:
                        parsed = {}
                    safe_body = {k: parsed.get(k) for k in ("repository_ids", "repositories", "permissions") if k in parsed}
                    with owner.lock:
                        owner.meta["mints"] += 1
                        owner.meta["mint_auth_bearer"] = owner.meta["mint_auth_bearer"] or has_bearer
                        owner.meta["mint_auth_jwt_shape"] = owner.meta["mint_auth_jwt_shape"] or jwt_shape
                        owner.meta["mint_install_id_ok"] = (mid == str(MOCK_INSTALL_ID))
                        owner.meta["mint_bodies"].append({"install_id": mid, "body": safe_body})
                    if mid != str(MOCK_INSTALL_ID):
                        self.send_json(404, {"message": "installation not found"})
                        return
                    if not has_bearer:
                        self.send_json(401, {"message": "bad credentials"})
                        return
                    with owner.lock:
                        tok = FAKE_TOKEN_PREFIX + str(len(owner.issued_tokens) + 1)
                        owner.issued_tokens.append(tok)
                    exp = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 600))
                    self.send_json(201, {"token": tok, "expires_at": exp})
                    return
                self.send_json(404, {"message": "not found"})

            def do_DELETE(self):
                path = urllib.parse.urlsplit(self.path).path
                if path == "/installation/token":
                    has_bearer, _ = self.auth_bearer()
                    with owner.lock:
                        owner.meta["deletes"] += 1
                        owner.meta["delete_auth_bearer"] = owner.meta["delete_auth_bearer"] or has_bearer
                    self.send_response(204)
                    self.end_headers()
                    return
                self.send_json(404, {"message": "not found"})

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        port = self.server.server_address[1]
        t = threading.Thread(target=self.server.serve_forever, daemon=True)
        t.start()
        return port

    def stop(self):
        if self.server:
            self.server.shutdown()
            self.server.server_close()


def run_cmd(argv, cwd, log_path, env=None, timeout=300):
    with open(log_path, "wb") as f:
        try:
            cp = subprocess.run(argv, cwd=str(cwd), env=env, stdout=f, stderr=subprocess.STDOUT,
                                timeout=timeout, check=False)
            return cp.returncode
        except subprocess.TimeoutExpired:
            return 124


def find_entries(obj, out=None):
    if out is None:
        out = []
    if isinstance(obj, dict):
        if isinstance(obj.get("name"), str) and ("kind" in obj or "app_id" in obj):
            out.append(obj)
        for v in obj.values():
            find_entries(v, out)
    elif isinstance(obj, list):
        for v in obj:
            find_entries(v, out)
    return out


class Gate:
    def __init__(self, args):
        self.args = args
        self.root = Path(args.repo_root).resolve()
        temp_parent = args.temp_dir or os.environ.get("TMPDIR") or "/tmp"
        Path(temp_parent).mkdir(parents=True, exist_ok=True)
        self.temp = Path(tempfile.mkdtemp(prefix="cred-single-window-gate-", dir=temp_parent))
        self.bin_dir = self.temp / "bin"
        self.runtime = self.temp / "runtime"
        self.bin_dir.mkdir()
        self.runtime.mkdir()
        self.master_key = self.runtime / "master.key"
        self.broker_dir = self.runtime / "broker"
        self.dash_dir = self.runtime / "dash"
        self.broker_dir.mkdir()
        self.dash_dir.mkdir()
        self.procs = []
        self.mock = None
        self.mock_port = 0
        self.broker_port = 0
        self.dash_port = 0
        self.key_probe = b""
        self.context = {}
        self.stages = []

    def cleanup(self):
        for p in self.procs:
            try:
                p.stop()
            except Exception:
                pass
        if self.mock:
            try:
                self.mock.stop()
            except Exception:
                pass
        if self.args.keep_temp:
            print("GATE_TEMP_KEPT %s" % self.temp)
        else:
            shutil.rmtree(self.temp, ignore_errors=True)

    def record(self, name, passed, evidence):
        self.stages.append({"stage": name, "result": "PASS" if passed else "FAIL",
                            "evidence": evidence})
        line = json.dumps({"stage": name, "result": "PASS" if passed else "FAIL",
                           "evidence": evidence}, ensure_ascii=False, sort_keys=True)
        print("GATE_CHECK " + line, flush=True)

    def scan_runtime(self):
        markers = [("private_key_header", m) for m in FORBIDDEN_MARKERS]
        markers += [
            ("conversion_code", CONVERSION_CODE.encode()),
            ("fake_token", FAKE_TOKEN_PREFIX.encode()),
        ]
        if self.key_probe:
            markers.append(("private_key_body", self.key_probe))
        found = []
        scanned = 0
        for path in sorted(self.runtime.rglob("*")):
            if not path.is_file() or path.is_socket():
                continue
            if path == self.master_key:
                continue
            try:
                data = path.read_bytes()
            except Exception:
                continue
            scanned += 1
            for label, marker in markers:
                if marker and marker in data:
                    rel = str(path.relative_to(self.runtime))
                    found.append({"file": rel, "kind": label})
        return {"files_scanned": scanned, "matches": found}

    def has_secret_bytes(self, raw):
        if not isinstance(raw, (bytes, bytearray)):
            raw = str(raw).encode()
        for m in FORBIDDEN_MARKERS:
            if m in raw:
                return True
        if CONVERSION_CODE.encode() in raw or FAKE_TOKEN_PREFIX.encode() in raw:
            return True
        if self.key_probe and self.key_probe in raw:
            return True
        return False

    def url_summary(self, value):
        if not isinstance(value, str) or not value:
            return ""
        u = urllib.parse.urlsplit(value)
        return (u.scheme + "://" + (u.hostname or "") + u.path) if u.scheme else u.path

    def stage_gate0(self):
        ev = {}
        checks = []
        try:
            host = socket.gethostname()
        except Exception:
            host = "unknown"
        ev["hostname"] = host
        ev["repo_root"] = str(self.root)
        ev["lease_env_present"] = bool(os.environ.get("BRIDGE_CRED_LEASE"))
        checks.append(ev["lease_env_present"])
        is_git = subprocess.run(["git", "-C", str(self.root), "rev-parse", "--is-inside-work-tree"],
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        ev["is_git_repo"] = is_git.returncode == 0 and is_git.stdout.strip() == "true"
        checks.append(ev["is_git_repo"])
        origin = subprocess.run(["git", "-C", str(self.root), "config", "--get", "remote.origin.url"],
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        origin_url = origin.stdout.strip()
        origin_host = urllib.parse.urlsplit(origin_url).hostname or ""
        ev["origin_host"] = origin_host
        ev["origin_is_broker"] = origin_host == "code.stickland.top"
        checks.append(ev["origin_is_broker"])
        rewrites = subprocess.run(["git", "config", "--get-regexp", r"^url\..*\.insteadof$"],
                                  stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        rewrite_text = rewrites.stdout
        ev["insteadof_entries"] = len([ln for ln in rewrite_text.splitlines() if ln.strip()])
        ev["github_rewrite_present"] = ("https://github.com/" in rewrite_text and
                                        "code.stickland.top" in rewrite_text)
        checks.append(ev["insteadof_entries"] > 0 and ev["github_rewrite_present"])
        free = shutil.disk_usage(str(self.temp)).free
        ev["free_gib"] = round(free / (1024 ** 3), 2)
        ev["df_at_least_20g"] = free >= 20 * (1024 ** 3)
        checks.append(ev["df_at_least_20g"])
        return all(checks), ev

    def stage_build(self):
        ev = {"root": str(self.root)}
        if not shutil.which("go") or not shutil.which("openssl"):
            ev["toolchain"] = "missing go or openssl"
            return False, ev
        log = self.runtime / "build.log"
        rcs = {}
        for name, pkg in (("cred-broker", "./cmd/cred-broker"),
                          ("cred-key", "./cmd/cred-key"),
                          ("bridge", "./cmd/bridge")):
            rcs[name] = run_cmd(["go", "build", "-o", str(self.bin_dir / name), pkg],
                                self.root, log, timeout=300)
        ev["build_rc"] = rcs
        if any(rc != 0 for rc in rcs.values()):
            ev["build_log_tail"] = sanitize(log.read_bytes()[-400:].decode("utf-8", "replace"))
            return False, ev
        p = subprocess.run([str(self.bin_dir / "cred-key"), "init-key", "-key-file", str(self.master_key)],
                           cwd=str(self.root), stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        ev["init_key_rc"] = p.returncode
        if p.returncode != 0 or not self.master_key.exists():
            ev["init_key_error"] = sanitize(p.stdout.decode("utf-8", "replace"))
            return False, ev
        os.chmod(self.master_key, 0o600)
        ev["master_key_mode"] = oct(self.master_key.stat().st_mode & 0o777)
        pem = subprocess.check_output(["openssl", "genrsa", "2048"], stderr=subprocess.DEVNULL)
        self.pem_text = pem.decode("ascii")
        lines = [ln.strip() for ln in self.pem_text.splitlines() if ln.strip()]
        body = next((ln for ln in lines if not ln.startswith("-----")), "")
        if len(body) < 32:
            ev["mock_key"] = "unexpected openssl output shape"
            return False, ev
        self.key_probe = body[:24].encode("ascii")
        self.mock = MockGitHub(self.pem_text)
        self.mock_port = self.mock.start()
        ev["mock_upstream"] = "loopback"
        ev["mock_health_http"] = request("GET", "http://127.0.0.1:%d/healthz" % self.mock_port)[0]
        return ev["mock_health_http"] == 200, ev

    def _start_proc(self, argv, env, log_path):
        p = ManagedProc(argv, env, log_path, cwd=str(self.root))
        self.procs.append(p)
        return p

    def _write_broker_config(self, path, state_dir, sock, port, extra=None):
        cfg = {
            "data_addr": "127.0.0.1:%d" % port,
            "admin_socket": str(sock),
            "state_dir": str(state_dir),
            "entries": [],
            "keystore": True,
            "key_file": str(self.master_key),
            "manifest_window": True,
            "github_api_base": "http://127.0.0.1:%d" % self.mock_port,
        }
        if extra:
            cfg.update(extra)
        path.write_text(json.dumps(cfg, indent=2) + "\n")
        os.chmod(path, 0o600)

    def _wait_broker(self, sock, port, proc):
        deadline = time.time() + 12
        last = None
        while time.time() < deadline:
            if not proc.alive():
                return None, "broker exited rc=%s tail=%s" % (proc.proc.returncode, proc.tail())
            try:
                st, _, raw = request("GET", "http://localhost/v1/keystore/list", unix_socket=sock, timeout=3)
                if st == 200:
                    return parse_json(raw) or {}, None
                last = "http=%s" % st
            except Exception as exc:
                last = sanitize(exc)
            time.sleep(0.1)
        return None, "admin socket not ready: %s" % last

    def stage_runtime_start(self):
        ev = {}
        self.broker_port = free_port()
        self.dash_port = free_port()
        bdir = self.broker_dir
        (bdir / "state").mkdir(parents=True, exist_ok=True)
        (self.runtime / "home").mkdir(parents=True, exist_ok=True)
        sock = bdir / "admin.sock"
        cfg = bdir / "config.json"
        self._write_broker_config(cfg, bdir / "state", sock, self.broker_port)
        benv = os.environ.copy()
        benv.update({
            "HOME": str(self.runtime / "home"),
            "BRIDGE_DB": str(bdir / "bridge.db"),
            "BRIDGE_CRED_EVENTS_SPOOL": str(bdir / "spool.jsonl"),
        })
        broker_log = self.runtime / "broker.log"
        broker = self._start_proc([str(self.bin_dir / "cred-broker"), "-config", str(cfg)], benv, broker_log)
        self.context["broker_a"] = {"proc": broker, "sock": str(sock), "dir": bdir, "port": self.broker_port}
        status, err = self._wait_broker(str(sock), self.broker_port, broker)
        ev["broker_started"] = status is not None
        if status is not None:
            ev["broker_list_http"] = 200
            ev["manifest_window_enabled"] = bool(status.get("manifest_window"))
            ev["direct_fetch_enabled"] = bool(status.get("direct_fetch"))
            self.context["broker_status"] = status
        else:
            ev["broker_error"] = sanitize(err)
        ddir = self.dash_dir
        (ddir / "backends.json").write_text('{"backends":[]}\n')
        denv = os.environ.copy()
        denv.update({"HOME": str(self.runtime / "home"), "BRIDGE_DB": str(ddir / "bridge.db")})
        dash_log = self.runtime / "dash.log"
        dash_argv = [
            str(self.bin_dir / "bridge"), "dash",
            "-listen", "127.0.0.1:%d" % self.dash_port,
            "-trust-proxy-auth",
            "-creds-broker-socket", str(sock),
            "-creds-db", str(ddir / "bridge.db"),
            "-config", str(ddir / "backends.json"),
            "-state", "", "-admin-file", "", "-audit-file", str(ddir / "audit.log"),
            "-logs-file", "", "-events-file", "", "-placement", "", "-sched", "",
            "-leases", "", "-colab-lease", "", "-kaggle-lease", "", "-modelscope-lease", "",
            "-tasks", "", "-exec-queue", "", "-lane-queue", "", "-bridge-db", "",
            "-executor-telemetry-db", "", "-lane-ledger-db", "", "-relay-control", "",
            "-relay-status", "", "-executors", "", "-executor-dead", "", "-proxy-status", "",
            "-enroll-store", "", "-device-state", "",
        ]
        dash = self._start_proc(dash_argv, denv, dash_log)
        self.context["dash"] = {"proc": dash, "dir": ddir, "port": self.dash_port}
        health = None
        deadline = time.time() + 12
        while time.time() < deadline:
            if not dash.alive():
                break
            try:
                st, _, _ = request("GET", "http://127.0.0.1:%d/healthz" % self.dash_port,
                                   headers={"X-Forwarded-User": "admin"}, timeout=3)
                if st == 200:
                    health = st
                    break
            except Exception:
                pass
            time.sleep(0.1)
        ev["dash_health_http"] = health
        if health != 200:
            ev["dash_log_tail"] = dash.tail()
        ok = status is not None and health == 200
        return ok, ev

    def stage_step1(self):
        ev = {}
        if "dash" not in self.context or "broker_a" not in self.context:
            return False, {"error": "runtime not started"}
        base = "http://127.0.0.1:%d" % self.dash_port
        admin = {"X-Forwarded-User": "admin"}
        try:
            pst, _, page_raw = request("GET", base + "/", headers=admin)
        except Exception as exc:
            return False, {"page_error": sanitize(exc)}
        page = page_raw.decode("utf-8", "replace")
        self.context["page_html"] = page
        signup = page_raw
        start_headers = dict(admin)
        start_headers.update({"X-Bridge-Dash": "1", "Content-Type": "application/json"})
        try:
            sst, _, start_raw = request("POST", base + "/api/creds/manifest/start",
                                        headers=start_headers, body=b"{}")
        except Exception as exc:
            sst, start_raw = None, b""
            ev["start_error"] = sanitize(exc)
        start_json = parse_json(start_raw) if start_raw else None
        self.context["start_json"] = start_json if isinstance(start_json, dict) else None
        manifest = start_json.get("manifest") if isinstance(start_json, dict) else None
        state = start_json.get("state") if isinstance(start_json, dict) else None
        action = start_json.get("action") if isinstance(start_json, dict) else None
        if isinstance(state, str) and state:
            self.context["start_state"] = state
        if isinstance(action, str):
            self.context["start_action"] = action
        ev["page_http"] = pst
        ev["has_manifest_button"] = 'id="credManifestBtn"' in page
        ev["page_has_start_endpoint"] = ("api/creds/manifest/start" in page)
        ev["page_has_manifest_input"] = ("name='manifest'" in page or 'name="manifest"' in page)
        ev["page_submits_same_window"] = ("f.submit()" in page)
        ev["start_http"] = sst
        ev["start_ok"] = bool(isinstance(start_json, dict) and start_json.get("ok") is True)
        ev["state_len"] = len(state) if isinstance(state, str) else 0
        action_parts = urllib.parse.urlsplit(action) if isinstance(action, str) else None
        action_q = urllib.parse.parse_qs(action_parts.query) if action_parts else {}
        ev["action_is_github_new_app"] = bool(
            action_parts and action_parts.hostname in ("github.com", "www.github.com") and
            action_parts.path == "/settings/apps/new"
        )
        ev["action_state_matches"] = bool(
            action_parts and isinstance(state, str) and state and
            action_q.get("state", [""])[0] == state
        )
        m = manifest if isinstance(manifest, dict) else {}
        ev["manifest_name_present"] = bool(isinstance(m.get("name"), str) and m.get("name").strip())
        ev["manifest_url_present"] = bool(isinstance(m.get("url"), str) and m.get("url").startswith("http"))
        redirect = m.get("redirect_url") if isinstance(m.get("redirect_url"), str) else ""
        ev["manifest_redirect_is_callback"] = urllib.parse.urlsplit(redirect).path.endswith("/api/creds/manifest/callback")
        ev["manifest_public_false"] = m.get("public") is False
        perms = m.get("default_permissions") if isinstance(m.get("default_permissions"), dict) else {}
        ev["manifest_permissions_prefilled"] = ("contents" in perms and "metadata" in perms)
        ev["manifest_has_setup_url"] = bool(isinstance(m.get("setup_url"), str) and m.get("setup_url").strip())
        ev["manifest_has_install_url"] = bool(isinstance(m.get("install_url"), str) and m.get("install_url").strip())
        ev["start_has_install_url"] = bool(isinstance(start_json, dict) and isinstance(start_json.get("install_url"), str) and start_json.get("install_url").strip())
        required = [
            pst == 200, ev["has_manifest_button"], ev["page_has_start_endpoint"],
            ev["page_has_manifest_input"], ev["page_submits_same_window"],
            sst == 200, ev["start_ok"], ev["state_len"] > 0,
            ev["action_is_github_new_app"], ev["action_state_matches"],
            ev["manifest_name_present"], ev["manifest_url_present"],
            ev["manifest_redirect_is_callback"], ev["manifest_public_false"],
            ev["manifest_permissions_prefilled"],
        ]
        ev["secret_marker_in_page_or_start"] = self.has_secret_bytes(signup) or self.has_secret_bytes(start_raw)
        ok = all(required) and not ev["secret_marker_in_page_or_start"]
        if not ok:
            missing = []
            names = [
                "page_http", "has_manifest_button", "page_has_start_endpoint",
                "page_has_manifest_input", "page_submits_same_window", "start_http",
                "start_ok", "state_len>0", "action_is_github_new_app",
                "action_state_matches", "manifest_name_present", "manifest_url_present",
                "manifest_redirect_is_callback", "manifest_public_false",
                "manifest_permissions_prefilled",
            ]
            for name, good in zip(names, required):
                if not good:
                    missing.append(name)
            ev["missing"] = missing
        return ok, ev

    def stage_step2(self):
        ev = {}
        state = self.context.get("start_state")
        if not state:
            return False, {"error": "blocked: no manifest state from step1"}
        base = "http://127.0.0.1:%d" % self.dash_port
        admin = {"X-Forwarded-User": "admin"}
        q = urllib.parse.urlencode({"code": CONVERSION_CODE, "state": state})
        try:
            cst, cheaders, cbody = request("GET", base + "/api/creds/manifest/callback?" + q, headers=admin)
        except Exception as exc:
            return False, {"callback_error": sanitize(exc)}
        loc = cheaders.get("location", "")
        ev["callback_http"] = cst
        ev["callback_location_ok"] = ("creds_manifest=ok" in loc)
        ev["callback_has_secret_marker"] = self.has_secret_bytes(cbody)
        try:
            lst, _, list_raw = request("GET", "http://localhost/v1/keystore/list",
                                       unix_socket=self.context["broker_a"]["sock"])
            list_json = parse_json(list_raw) if list_raw else None
        except Exception as exc:
            lst, list_raw, list_json = None, b"", None
            ev["broker_list_error"] = sanitize(exc)
        try:
            dst, _, creds_raw = request("GET", base + "/api/creds", headers=admin)
            creds_json = parse_json(creds_raw) if creds_raw else None
        except Exception as exc:
            dst, creds_raw, creds_json = None, b"", None
            ev["dash_creds_error"] = sanitize(exc)
        entries_b = find_entries(list_json) if list_json is not None else []
        entries_d = find_entries(creds_json) if creds_json is not None else []
        def is_manifest_entry(e):
            kind = e.get("kind")
            app_id = e.get("app_id")
            try:
                app_id_ok = int(app_id) == MOCK_APP_ID
            except Exception:
                app_id_ok = False
            name = e.get("name")
            return kind == "git_app" and app_id_ok and isinstance(name, str) and name.startswith("git_app/")
        ev["broker_git_app_entry"] = any(is_manifest_entry(e) for e in entries_b)
        ev["dash_git_app_entry"] = any(is_manifest_entry(e) for e in entries_d)
        snap = self.mock.snapshot()
        ev["mock_conversion_hits"] = snap["conversions"]
        ev["mock_conversion_code_seen"] = snap["conversion_code_seen"]
        ev["broker_list_has_secret"] = self.has_secret_bytes(list_raw)
        ev["dash_creds_has_secret"] = self.has_secret_bytes(creds_raw)
        scan = self.scan_runtime()
        ev["runtime_plaintext_matches"] = len(scan["matches"])
        ev["runtime_scan_files"] = scan["files_scanned"]
        if scan["matches"]:
            ev["runtime_match_kinds"] = sorted(set(m["kind"] for m in scan["matches"]))
            ev["runtime_match_files"] = [m["file"] for m in scan["matches"]][:8]
        ok = (
            cst == 303 and ev["callback_location_ok"] and
            snap["conversions"] == 1 and snap["conversion_code_seen"] and
            ev["broker_git_app_entry"] and ev["dash_git_app_entry"] and
            not ev["callback_has_secret_marker"] and
            not ev["broker_list_has_secret"] and not ev["dash_creds_has_secret"] and
            not scan["matches"]
        )
        return ok, ev

    def stage_step3(self):
        start_json = self.context.get("start_json") or {}
        manifest = start_json.get("manifest") if isinstance(start_json.get("manifest"), dict) else {}
        page = self.context.get("page_html") or ""
        setup_url = manifest.get("setup_url") if isinstance(manifest.get("setup_url"), str) else ""
        install_url = manifest.get("install_url") if isinstance(manifest.get("install_url"), str) else ""
        if not install_url and isinstance(start_json.get("install_url"), str):
            install_url = start_json.get("install_url")
        page_terms = {
            "installations_new": "installations/new" in page,
            "cred_manifest_install": ("credManifestInstall" in page or "manifestInstall" in page),
            "manifest_setup_path": "/api/creds/manifest/setup" in page,
        }
        ev = {
            "has_setup_url": bool(setup_url.strip()),
            "has_install_url": bool(install_url.strip()),
            "setup_url_path": self.url_summary(setup_url),
            "install_url_path": self.url_summary(install_url),
            "page_install_signals": page_terms,
            "manifest_keys": sorted(manifest.keys()),
        }
        ok = ev["has_setup_url"] or ev["has_install_url"] or any(page_terms.values())
        if not ok:
            ev["missing"] = "no setup_url/install_url and no repo-install transition surface"
        if setup_url:
            self.context["setup_url"] = setup_url
        if install_url:
            self.context["install_url"] = install_url
        return ok, ev

    def _fresh_manifest_state(self):
        base = "http://127.0.0.1:%d" % self.dash_port
        headers = {"X-Forwarded-User": "admin", "X-Bridge-Dash": "1",
                   "Content-Type": "application/json"}
        try:
            st, _, raw = request("POST", base + "/api/creds/manifest/start",
                                 headers=headers, body=b"{}")
        except Exception:
            return ""
        if st != 200:
            return ""
        obj = parse_json(raw)
        state = obj.get("state") if isinstance(obj, dict) else ""
        return state if isinstance(state, str) else ""

    def stage_step4(self):
        ev = {}
        if "dash" not in self.context or "broker_a" not in self.context:
            return False, {"error": "runtime not started"}
        base = "http://127.0.0.1:%d" % self.dash_port
        setup_url = self.context.get("setup_url") or ""
        install_url = self.context.get("install_url") or ""
        candidate = ""
        used_setup_url = False
        fallback = False
        if setup_url:
            parts = urllib.parse.urlsplit(setup_url)
            if parts.path.startswith("/"):
                q = urllib.parse.parse_qsl(parts.query, keep_blank_values=True)
                q = [(k, v) for k, v in q if k not in ("installation_id", "setup_action")]
                q += [("installation_id", str(MOCK_INSTALL_ID)), ("setup_action", "install")]
                candidate = base + parts.path + "?" + urllib.parse.urlencode(q)
                used_setup_url = True
        if not candidate:
            state = self._fresh_manifest_state()
            if state:
                q = urllib.parse.urlencode({"installation_id": str(MOCK_INSTALL_ID),
                                            "setup_action": "install", "state": state})
                candidate = base + "/api/creds/manifest/callback?" + q
                fallback = True
                ev["fallback_route"] = "/api/creds/manifest/callback"
        ev["setup_url_present"] = bool(setup_url)
        ev["install_url_present"] = bool(install_url)
        ev["used_setup_url"] = used_setup_url
        ev["used_fallback_callback"] = fallback
        if not candidate:
            ev["error"] = "no local setup/discovery callback target; manifest has no setup_url/install workflow"
            ev["mock_installation_lookups"] = self.mock.snapshot()["installation_lookups"]
            return False, ev
        headers = {"X-Forwarded-User": "admin", "X-Bridge-Dash": "1"}
        try:
            st, _, body = request("GET", candidate, headers=headers)
        except Exception as exc:
            return False, dict(ev, callback_error=sanitize(exc))
        ev["setup_callback_http"] = st
        ev["setup_callback_accepted"] = 200 <= st < 400
        ev["setup_callback_has_secret"] = self.has_secret_bytes(body)
        time.sleep(0.1)
        snap = self.mock.snapshot()
        lookups = snap["installation_lookups"]
        ev["mock_installation_lookup_count"] = len(lookups)
        ev["mock_lookup_paths"] = sorted(set(x["kind"] for x in lookups))[:8]
        ev["mock_lookup_with_bearer"] = any(x["auth_bearer"] for x in lookups)
        ev["mock_lookup_with_jwt_shape"] = any(x["auth_jwt_shape"] for x in lookups)
        try:
            _, _, list_raw = request("GET", "http://localhost/v1/keystore/list",
                                      unix_socket=self.context["broker_a"]["sock"])
            lst = parse_json(list_raw) if list_raw else None
        except Exception:
            list_raw, lst = b"", None
        try:
            _, _, creds_raw = request("GET", base + "/api/creds",
                                       headers={"X-Forwarded-User": "admin"})
            creds = parse_json(creds_raw) if creds_raw else None
        except Exception:
            creds_raw, creds = b"", None
        needle = str(MOCK_INSTALL_ID).encode()
        ev["broker_surface_has_install_id"] = bool(list_raw and needle in list_raw)
        ev["dash_surface_has_install_id"] = bool(creds_raw and needle in creds_raw)
        bstat = self.context.get("broker_status") or {}
        ev["broker_direct_fetch_status"] = bool(bstat.get("direct_fetch"))
        runtime_has_id = False
        for p in self.runtime.rglob("*"):
            if p.is_file() and p.resolve() != self.master_key.resolve():
                try:
                    if needle in p.read_bytes():
                        runtime_has_id = True
                        break
                except Exception:
                    pass
        ev["runtime_state_has_install_id"] = runtime_has_id
        self.context["broker_list_after_setup"] = lst
        self.context["dash_creds_after_setup"] = creds
        ok = (ev["setup_callback_accepted"] and
              not ev["setup_callback_has_secret"] and
              len(lookups) > 0 and ev["mock_lookup_with_bearer"])
        if not ok:
            missing = []
            if not ev["setup_callback_accepted"]:
                missing.append("setup_callback_accepted")
            if len(lookups) == 0:
                missing.append("github_installation_lookup")
            elif not ev["mock_lookup_with_bearer"]:
                missing.append("lookup_bearer_jwt")
            ev["missing"] = missing
        return ok, ev

    def _start_canary_broker(self):
        bdir = self.context["broker_a"]["dir"]
        old = self.context["broker_a"]["proc"]
        old.stop()
        old_sock = Path(self.context["broker_a"]["sock"])
        try:
            old_sock.unlink()
        except FileNotFoundError:
            pass
        cdir = self.runtime / "broker_canary"
        cdir.mkdir(exist_ok=True)
        port = free_port()
        sock = cdir / "admin.sock"
        cfg_path = cdir / "config.json"
        try:
            base_cfg = json.loads((bdir / "config.json").read_text())
            if not isinstance(base_cfg, dict):
                base_cfg = {}
        except Exception:
            base_cfg = {}
        cfg = dict(base_cfg)
        cfg.update({
            "data_addr": "127.0.0.1:%d" % port,
            "admin_socket": str(sock),
            "state_dir": str(bdir / "state"),
            "entries": base_cfg.get("entries", []),
            "keystore": True,
            "key_file": str(self.master_key),
            "direct_fetch": True,
            "direct_fetch_api_base": "http://127.0.0.1:%d" % self.mock_port,
        })
        cfg_path.write_text(json.dumps(cfg, indent=2) + "\n")
        os.chmod(cfg_path, 0o600)
        env = os.environ.copy()
        env.update({
            "HOME": str(self.runtime / "home"),
            "BRIDGE_DB": str(cdir / "bridge.db"),
            "BRIDGE_CRED_EVENTS_SPOOL": str(cdir / "spool.jsonl"),
        })
        log = self.runtime / "broker_canary.log"
        proc = self._start_proc([str(self.bin_dir / "cred-broker"), "-config", str(cfg_path)], env, log)
        status, err = self._wait_broker(str(sock), port, proc)
        info = {"proc": proc, "sock": str(sock), "port": port, "started": status is not None}
        if status is None:
            info["error"] = sanitize(err)
        else:
            info["status"] = status
        return info

    def _issue_cap_and_fetch(self, sock, port, entry_name):
        admin_body = json.dumps({
            "lane": "lane-single-window-gate",
            "repo": MOCK_REPO_FULL,
            "ttl_s": 120,
            "grants": [{"entry": entry_name, "ops": ["fetch"], "repos": [MOCK_REPO_FULL]}],
        }).encode()
        ist, _, iraw = request("POST", "http://localhost/v1/capability",
                               headers={"Content-Type": "application/json"},
                               body=admin_body, unix_socket=sock)
        iobj = parse_json(iraw) if iraw else None
        cap_tok = iobj.get("token") if isinstance(iobj, dict) else None
        if ist != 200 or not isinstance(cap_tok, str) or not cap_tok:
            return {"issue_http": ist, "issue_ok": False,
                    "issue_error": sanitize((iraw or b"")[:160].decode("utf-8", "replace"))}
        ev = {"issue_http": ist, "issue_ok": True, "cap_token_len": len(cap_tok)}
        fbody = json.dumps({"repo": MOCK_REPO_FULL}).encode()
        fst, _, fraw = request(
            "POST", "http://127.0.0.1:%d/v1/capability/direct-fetch" % port,
            headers={"Authorization": "Bearer " + cap_tok,
                     "Content-Type": "application/json"}, body=fbody)
        fobj = parse_json(fraw) if fraw else None
        ev["fetch_http"] = fst
        ev["fetch_ok"] = fst == 200 and isinstance(fobj, dict) and bool(fobj.get("token"))
        ev["fetch_username_ok"] = isinstance(fobj, dict) and fobj.get("username") == "x-access-token"
        rbody = json.dumps({"token": cap_tok}).encode()
        try:
            rst, _, _ = request("POST", "http://localhost/v1/capability/revoke",
                                headers={"Content-Type": "application/json"},
                                body=rbody, unix_socket=sock)
        except Exception:
            rst = None
        ev["revoke_http"] = rst
        return ev

    def stage_step5(self):
        ev = {}
        if not self.passed_by_name.get("step4_discover_config_broker"):
            return False, {"error": "blocked: step4 installation discovery/config did not PASS"}
        info = self._start_canary_broker()
        ev["canary_broker_started"] = info.get("started", False)
        if not info.get("started"):
            ev["canary_broker_error"] = info.get("error", "start failed")
            return False, ev
        sock, port = info["sock"], info["port"]
        entry = "git/bridge-cred-direct"
        ev["capability_entry"] = entry
        try:
            fev = self._issue_cap_and_fetch(sock, port, entry)
        except Exception as exc:
            return False, dict(ev, error=sanitize(exc))
        ev.update(fev)
        snap = self.mock.snapshot()
        ev["mock_mints"] = snap["mints"]
        ev["mock_mint_install_id_ok"] = snap["mint_install_id_ok"]
        ev["mock_mint_auth_bearer"] = snap["mint_auth_bearer"]
        ev["mock_mint_jwt_shape"] = snap["mint_auth_jwt_shape"]
        ev["mock_deletes"] = snap["deletes"]
        selected_repo_ok = False
        permissions_ok = False
        for item in snap["mint_bodies"]:
            if item.get("install_id") != str(MOCK_INSTALL_ID):
                continue
            b = item.get("body") or {}
            ids = b.get("repository_ids")
            names = b.get("repositories")
            if ids == [MOCK_REPO_ID] or (isinstance(names, list) and
                                          (MOCK_REPO_NAME in names or MOCK_REPO_FULL in names)):
                selected_repo_ok = True
            perms = b.get("permissions") or {}
            if isinstance(perms, dict) and perms.get("contents") == "read" and perms.get("metadata") == "read":
                permissions_ok = True
        ev["mint_selected_repo_ok"] = selected_repo_ok
        ev["mint_permissions_read_ok"] = permissions_ok
        audit_mint = False
        for p in self.runtime.rglob("*"):
            if p.is_file() and p.resolve() != self.master_key.resolve():
                try:
                    if b"direct-fetch.mint" in p.read_bytes():
                        audit_mint = True
                        break
                except Exception:
                    pass
        scan = self.scan_runtime()
        ev["audit_has_direct_fetch_mint"] = audit_mint
        ev["runtime_plaintext_matches"] = len(scan["matches"])
        ev["runtime_scan_files"] = scan["files_scanned"]
        if scan["matches"]:
            ev["runtime_match_kinds"] = sorted(set(m["kind"] for m in scan["matches"]))
            ev["runtime_match_files"] = [m["file"] for m in scan["matches"]][:8]
        ok = (
            bool(ev.get("issue_ok")) and bool(ev.get("fetch_ok")) and
            bool(ev.get("fetch_username_ok")) and
            snap["mints"] >= 1 and snap["mint_install_id_ok"] and
            snap["mint_auth_bearer"] and snap["mint_auth_jwt_shape"] and
            selected_repo_ok and permissions_ok and audit_mint and
            not scan["matches"]
        )
        return ok, ev

    def write_summary(self, rc):
        if not self.args.summary_out:
            return
        data = {
            "hostname": socket.gethostname(),
            "repo_root": str(self.root),
            "result": "PASS" if rc == 0 else "FAIL",
            "rc": rc,
            "stages": self.stages,
        }
        Path(self.args.summary_out).write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n")


def main():
    ap = argparse.ArgumentParser(description="Fail-first single-window cred e2e gate")
    ap.add_argument("--repo-root", default=str(Path(__file__).resolve().parent.parent))
    ap.add_argument("--temp-dir", default="")
    ap.add_argument("--keep-temp", action="store_true")
    ap.add_argument("--summary-out", default="")
    args = ap.parse_args()
    g = Gate(args)
    g.passed_by_name = {}
    stages = [
        ("gate0_env", g.stage_gate0),
        ("build_bins", g.stage_build),
        ("broker_dash_start", g.stage_runtime_start),
        ("step1_button_github_confirm", g.stage_step1),
        ("step2_privkey_keystore_memory", g.stage_step2),
        ("step3_repo_select_install", g.stage_step3),
        ("step4_discover_config_broker", g.stage_step4),
        ("step5_canary", g.stage_step5),
    ]
    try:
        for name, fn in stages:
            try:
                ok, ev = fn()
            except Exception as exc:
                ok, ev = False, {"error": sanitize(exc)}
            g.passed_by_name[name] = bool(ok)
            g.record(name, ok, ev)
        failed = [s["stage"] for s in g.stages if s["result"] != "PASS"]
        rc = 0 if not failed else 1
        g.write_summary(rc)
        print("GATE_FAILED " + (",".join(failed) if failed else "none"))
        print("GATE_RESULT " + ("PASS" if rc == 0 else "FAIL"))
        print("GATE_RC=%d" % rc)
        return rc
    finally:
        g.cleanup()


if __name__ == "__main__":
    sys.exit(main())
