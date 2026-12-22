#!/usr/bin/env python3
"""Fail-first gate for the cred direct-fetch flag rollback drill.

Asserts the three states of the direct-fetch flag against real, freshly built
repo binaries in an isolated temp directory (loopback broker + loopback fake
GitHub API, ephemeral key, isolated gitconfig):

  1. OFF:   direct route absent (404), legacy broker insteadOf rewrite present,
            and the credential helper yields the capability on the broker
            relay path (broker fallback/兜底).
  2. ON:    direct route mounted (401 token-missing unauthenticated), direct
            gitconfig rewrite separates fetch (github.com) from push (broker),
            and the helper mints a repo-scoped installation token through
            POST /v1/capability/direct-fetch.
  3. ROLLBACK on failure: an injected direct-path upstream failure fails closed
            (exit 1, no output); the auto-rollback path flips the lane flag off,
            restores the legacy gitconfig rewrite, restarts the broker with
            direct_fetch=false, proves the direct route is 404 again, and
            proves broker fallback credentials still work.

Never enables the production flag, touches production config, or prints any
capability / installation token / private key material.
"""
from __future__ import annotations

import argparse
import base64
import http.client
import http.server
import json
import os
import re
import shutil
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

GATE = "cred-direct-flag-rollback-drill-20261223"
DIRECT_ENTRY = "git/bridge-cred-direct"
DIRECT_PATH = "/v1/capability/direct-fetch"
REPO_ID = 1463997650


class Gate:
    def __init__(self) -> None:
        self.secrets: list[str] = []
        self.checks: list[dict] = []

    def add_secret(self, value: str) -> None:
        if value and len(value) >= 6 and value not in self.secrets:
            self.secrets.append(value)

    def redact(self, text: object) -> str:
        s = str(text)
        for secret in sorted(self.secrets, key=len, reverse=True):
            s = s.replace(secret, "<redacted>")
        s = re.sub(r"https?://[^/\s@]+@", "https://<redacted>@", s)
        s = re.sub(r"\b(?:gh[sruo]_[A-Za-z0-9_]+|github_pat_[A-Za-z0-9_]+|c[bp]t_[A-Za-z0-9_-]+)\b",
                   "<redacted>", s)
        return s.replace("PRIVATE KEY", "<redacted-key>")

    def check(self, name: str, ok: bool, detail: str) -> None:
        row = {"event": "gate_check", "gate": GATE, "check": name,
               "result": "PASS" if ok else "FAIL", "detail": self.redact(detail)}
        self.checks.append(row)
        print(json.dumps(row, ensure_ascii=False, sort_keys=True), flush=True)

    def event(self, kind: str, **fields: object) -> None:
        row = {"event": kind, "gate": GATE}
        row.update(fields)
        print(self.redact(json.dumps(row, ensure_ascii=False, sort_keys=True)), flush=True)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def http_json(url: str, method: str = "GET", payload: object | None = None,
              headers: dict[str, str] | None = None, timeout: float = 15.0):
    data = None if payload is None else json.dumps(payload).encode()
    hdrs = {"Accept": "application/json"}
    if data is not None:
        hdrs["Content-Type"] = "application/json"
    if headers:
        hdrs.update(headers)
    req = urllib.request.Request(url, data=data, method=method, headers=hdrs)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    try:
        with opener.open(req, timeout=timeout) as resp:
            return resp.status, resp.read(1024 * 1024), ""
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read(1024 * 1024), ""
    except Exception as exc:  # noqa: BLE001
        return None, b"", type(exc).__name__


def parse_json(raw: bytes):
    try:
        val = json.loads(raw.decode())
        return val if isinstance(val, dict) else None
    except Exception:  # noqa: BLE001
        return None


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, socket_path: str, timeout: float = 15.0):
        super().__init__("localhost", timeout=timeout)
        self.socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self.socket_path)
        self.sock = sock


def admin_json(sock_path: str, method: str, path: str, payload: dict | None = None,
               timeout: float = 15.0):
    conn = UnixHTTPConnection(sock_path, timeout=timeout)
    try:
        body = None if payload is None else json.dumps(payload).encode()
        headers = {"Accept": "application/json"}
        if body is not None:
            headers["Content-Type"] = "application/json"
        conn.request(method, path, body=body, headers=headers)
        resp = conn.getresponse()
        return resp.status, resp.read(1024 * 1024), ""
    except Exception as exc:  # noqa: BLE001
        return None, b"", type(exc).__name__
    finally:
        conn.close()


def git_values(path: str, key: str):
    proc = subprocess.run(["git", "config", "--file", path, "--get-all", key],
                          capture_output=True, text=True, timeout=10)
    if proc.returncode == 1:
        return []
    if proc.returncode != 0:
        return None
    return [line for line in proc.stdout.splitlines() if line != ""]


def run_cmd(cmd: list[str], env: dict[str, str], cwd: str, timeout: float,
            input_text: str | None = None):
    try:
        proc = subprocess.run(cmd, cwd=cwd, env=env, input=input_text,
                              capture_output=True, text=True, timeout=timeout)
        return proc.returncode, proc.stdout, proc.stderr
    except subprocess.TimeoutExpired:
        return 124, "", "timeout"
    except Exception as exc:  # noqa: BLE001
        return 127, "", type(exc).__name__


def run_git(args: list[str], env: dict[str, str], cwd: str, timeout: float):
    return run_cmd(["git", *args], env, cwd, timeout)


def clean_env(base: dict[str, str], home: str, gitconfig: str | None = None,
              broker_url: str | None = None, token: str | None = None,
              direct_flag: str | None = None) -> dict[str, str]:
    env = base.copy()
    for key in list(env):
        if key.startswith(("BRIDGE_CRED_", "GIT_CONFIG_")) or key in {
            "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_TERMINAL_PROMPT",
        }:
            env.pop(key, None)
    env.update({
        "HOME": home,
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_TERMINAL_PROMPT": "0",
        "GIT_ASKPASS": "/bin/false",
        "GIT_SSH_COMMAND": "false",
    })
    if gitconfig is not None:
        env["GIT_CONFIG_GLOBAL"] = gitconfig
    if broker_url is not None:
        env["BRIDGE_CRED_URL"] = broker_url
    if token is not None:
        env["BRIDGE_CRED_TOKEN"] = token
    if direct_flag is not None:
        env["BRIDGE_CRED_DIRECT_FETCH"] = direct_flag
    return env


def inspect_off_gitconfig(path: str, prefix: str) -> list[str]:
    """Pure contract check shared with the fail-first test."""
    problems: list[str] = []
    instead = git_values(path, f"url.{prefix}.insteadOf")
    push = git_values(path, f"url.{prefix}.pushInsteadOf")
    helper = git_values(path, "credential.https://github.com.helper")
    use_path = git_values(path, "credential.https://github.com.useHttpPath")
    if instead is None:
        return ["git config query failed"]
    for want in ("https://github.com/", "git@github.com:"):
        if want not in instead:
            problems.append(f"legacy insteadOf missing {want}")
    if push:
        problems.append("direct pushInsteadOf leaked into flag-off config")
    if helper:
        problems.append("direct host-scoped helper leaked into flag-off config")
    if use_path:
        problems.append("direct useHttpPath leaked into flag-off config")
    return problems


def inspect_on_gitconfig(path: str, prefix: str, cnb_prefix: str) -> list[str]:
    problems: list[str] = []
    instead = git_values(path, f"url.{prefix}.insteadOf")
    push = git_values(path, f"url.{prefix}.pushInsteadOf")
    helper = git_values(path, "credential.https://github.com.helper")
    use_path = git_values(path, "credential.https://github.com.useHttpPath")
    cnb = git_values(path, f"url.{cnb_prefix}.insteadOf")
    if instead is None or push is None or helper is None or use_path is None or cnb is None:
        return ["git config query failed"]
    if any(v in ("https://github.com/", "git@github.com:") for v in instead):
        problems.append("GitHub fetch still broker-rewritten (insteadOf present)")
    for want in ("https://github.com/", "git@github.com:"):
        if want not in push:
            problems.append(f"pushInsteadOf missing {want}")
    if helper != ["!cred-git-helper --direct"]:
        problems.append("GitHub host helper is not !cred-git-helper --direct")
    if not any(v.lower() == "true" for v in use_path):
        problems.append("credential.https://github.com.useHttpPath != true")
    if "https://cnb.cool/" not in cnb:
        problems.append("CNB broker rewrite was not preserved")
    return problems


def inspect_rollback_gitconfig(path: str, prefix: str) -> list[str]:
    problems: list[str] = []
    instead = git_values(path, f"url.{prefix}.insteadOf")
    if instead is None:
        return ["git config query failed"]
    for want in ("https://github.com/", "git@github.com:"):
        if want not in instead:
            problems.append(f"legacy rollback insteadOf missing {want}")
    return problems


def helper_request(protocol: str, host: str, path: str) -> str:
    return f"protocol={protocol}\nhost={host}\npath={path}\n\n"


def parse_helper_output(out: str) -> dict[str, str]:
    parsed: dict[str, str] = {}
    for line in out.splitlines():
        if "=" in line:
            k, v = line.split("=", 1)
            parsed[k.strip()] = v.strip()
    return parsed


class FakeGitHub:
    """Loopback GitHub App API with injectable mint failure."""

    def __init__(self, gate: Gate):
        self.gate = gate
        self.lock = threading.Lock()
        self.mode = "ok"
        self.mints = 0
        self.deletes = 0
        self.requests: list[dict] = []
        self.delete_auths: list[bool] = []
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):  # noqa: D401
                return

            def _respond(self, code: int, obj: dict | None = None):
                raw = b"" if obj is None else json.dumps(obj).encode()
                self.send_response(code)
                if obj is not None:
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                if raw:
                    self.wfile.write(raw)

            def do_GET(self):
                if self.path == "/healthz":
                    return self._respond(200, {"ok": True})
                return self._respond(404, {"message": "not found"})

            def do_POST(self):
                n = int(self.headers.get("Content-Length", "0") or "0")
                body = self.rfile.read(n) if n else b""
                if self.path != "/app/installations/196115378/access_tokens":
                    return self._respond(404, {"message": "not found"})
                with owner.lock:
                    if owner.mode != "ok":
                        return self._respond(502, {"message": "injected upstream failure"})
                    owner.mints += 1
                    token = f"ghs_drill_fake_{owner.mints}_{os.getpid()}"
                    owner.gate.add_secret(token)
                    auth = self.headers.get("Authorization", "")
                    try:
                        parsed_body = json.loads(body.decode() or "{}")
                    except Exception:  # noqa: BLE001
                        parsed_body = {}
                    owner.requests.append({"body": parsed_body,
                                           "auth_is_bearer_jwt": auth.startswith("Bearer ey")})
                    expires = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 600))
                return self._respond(201, {"token": token, "expires_at": expires})

            def do_DELETE(self):
                if self.path != "/installation/token":
                    return self._respond(404, {"message": "not found"})
                with owner.lock:
                    owner.deletes += 1
                    owner.delete_auths.append(
                        self.headers.get("Authorization", "").startswith("Bearer ghs_"))
                return self._respond(204)

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def stop(self) -> None:
        self.server.shutdown()
        self.server.server_close()


class Broker:
    def __init__(self, binary: str, tmp: str, state_dir: str, key_file: str,
                 fake_port: int, direct: bool):
        self.binary = binary
        self.tmp = tmp
        self.state_dir = state_dir
        self.key_file = key_file
        self.fake_port = fake_port
        self.direct = direct
        self.port = 0
        self.sock = os.path.join(tmp, "admin.sock")
        self.config = os.path.join(tmp, "broker-config.json")
        self.proc: subprocess.Popen | None = None

    def start(self, port: int | None = None, timeout: float = 20.0) -> tuple[bool, str]:
        self.port = port or free_port()
        if os.path.exists(self.sock):
            try:
                os.unlink(self.sock)
            except OSError:
                pass
        cfg = {
            "data_addr": f"127.0.0.1:{self.port}",
            "admin_socket": self.sock,
            "state_dir": self.state_dir,
            "entries": [],
            "keystore": True,
            "key_file": self.key_file,
            "direct_fetch": self.direct,
            "direct_fetch_api_base": f"http://127.0.0.1:{self.fake_port}",
        }
        Path(self.config).write_text(json.dumps(cfg, indent=2) + "\n", encoding="utf-8")
        os.chmod(self.config, 0o600)
        log = open(os.path.join(self.tmp, f"broker-{'on' if self.direct else 'off'}.log"), "wb")
        self.proc = subprocess.Popen(
            [self.binary, "-config", self.config, "-keystore-source", "keys_json",
             "-keystore-dualwrite", "off"],
            stdout=log, stderr=subprocess.STDOUT)
        deadline = time.time() + timeout
        while time.time() < deadline:
            if self.proc.poll() is not None:
                return False, f"broker exited rc={self.proc.returncode}"
            st, _, _ = admin_json(self.sock, "GET", "/healthz", timeout=1.0)
            if st == 200:
                return True, ""
            time.sleep(0.1)
        return False, "broker readiness timeout"

    def stop(self) -> None:
        if self.proc is not None and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(timeout=5)
        self.proc = None

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self.port}/v1/cred"

    @property
    def git_prefix(self) -> str:
        return self.url + "/v1/git/git/github/"

    @property
    def cnb_prefix(self) -> str:
        return self.url + "/v1/git/git/cnb/"


def free_port() -> int:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def probe_direct(broker_url: str, repo: str):
    return http_json(broker_url.rstrip("/") + DIRECT_PATH, method="POST",
                     payload={"repo": repo}, timeout=10)


def issue_capability(gate: Gate, sock: str, lane: str, repo: str) -> tuple[str, str]:
    payload = {
        "kind": "git", "trace": lane, "session": GATE,
        "lane": lane, "repo": repo, "ttl_s": 300, "max_ttl_s": 600,
        "grants": [{"entry": DIRECT_ENTRY, "ops": ["fetch"], "repos": [repo]}],
    }
    st, raw, err = admin_json(sock, "POST", "/v1/capability", payload)
    body = parse_json(raw) or {}
    tok = body.get("token") if isinstance(body.get("token"), str) else ""
    if st != 200 or not tok:
        return "", f"issue http={st} err={err} code={body.get('code', '')}"
    gate.add_secret(tok)
    return tok, ""


def run_installer(binary: str, env: dict[str, str], tmp: str, gitconfig: str,
                  shim_dir: str, timeout: float = 20.0):
    cmd = [binary, "-dir", shim_dir, "-bridge", binary]
    return run_cmd(cmd, env, tmp, timeout)


def start_drill(args) -> tuple[bool, dict]:
    """Build binaries and run all three states. Returns (ok, summary)."""
    gate = Gate()
    tmp = tempfile.mkdtemp(prefix="cred-direct-rollback-drill-", dir=args.tmp_root or None)
    ctx: dict = {"tmp": tmp, "gate": gate}
    broker: Broker | None = None
    fake: FakeGitHub | None = None
    try:
        root = Path(args.repo_root).resolve()
        bin_dir = os.path.join(tmp, "bin")
        os.makedirs(bin_dir, exist_ok=True)
        build_env = os.environ.copy()
        rc, out, err = run_cmd(
            ["go", "build", "-o", bin_dir + os.sep, "./cmd/cred-broker",
             "./cmd/cred-key", "./cmd/cred-git-helper",
             "./scripts/cred-direct-flag-rollback-drill-20261223/installer"],
            build_env, str(root), 180)
        gate.check("build.real_binaries", rc == 0,
                   f"go build rc={rc} broker={'yes' if os.path.exists(bin_dir + '/cred-broker') else 'no'} "
                   f"key={'yes' if os.path.exists(bin_dir + '/cred-key') else 'no'} "
                   f"helper={'yes' if os.path.exists(bin_dir + '/cred-git-helper') else 'no'} "
                   f"installer={'yes' if os.path.exists(bin_dir + '/installer') else 'no'}")
        broker_bin = os.path.join(bin_dir, "cred-broker")
        key_bin = os.path.join(bin_dir, "cred-key")
        helper_bin = os.path.join(bin_dir, "cred-git-helper")
        install_bin = os.path.join(bin_dir, "installer")
        if rc != 0 or not all(os.path.exists(p) for p in (broker_bin, key_bin, helper_bin, install_bin)):
            tail = (err.strip().splitlines()[-1][:200] if err.strip() else "")
            gate.check("drill.blocked", False, f"build failed: {gate.redact(tail)}")
            return finish(gate, tmp)

        state_dir = os.path.join(tmp, "state")
        os.makedirs(state_dir, exist_ok=True)
        key_file = os.path.join(tmp, "master.key")
        rc, _, err = run_cmd([key_bin, "init-key", "-key-file", key_file], clean_env(os.environ, tmp),
                             tmp, 15)
        gate.check("key.ephemeral", rc == 0, f"cred-key init-key rc={rc}")
        if rc != 0:
            return finish(gate, tmp)
        # Ephemeral fake App key; never the production key entry, never printed.
        pem = subprocess.run(["openssl", "genrsa", "-traditional", "2048"],
                             capture_output=True, timeout=30)
        if pem.returncode != 0 or not pem.stdout:
            gate.check("key.ephemeral", False, "openssl genrsa failed")
            return finish(gate, tmp)
        enc = base64.b64encode(pem.stdout)
        imp = subprocess.run(
            [key_bin, "import", "-store", state_dir, "-key-file", key_file,
             "-name", DIRECT_ENTRY, "-kind", "git",
             "-username", "app:6345853/installation:196115378",
             "-upstream", "https://github.com", "-ops", "fetch",
             "-repos", args.repo, "-in", "-"],
            input=enc, capture_output=True, timeout=20)
        gate.check("key.import_ephemeral", imp.returncode == 0,
                   f"cred-key import ephemeral fake app key rc={imp.returncode}")

        fake = FakeGitHub(gate)
        lane = f"cred-rollback-drill-{os.getpid()}"
        home = os.path.join(tmp, "home")
        os.makedirs(home, exist_ok=True)

        # ---------------- state 1: OFF ----------------
        broker = Broker(broker_bin, tmp, state_dir, key_file, fake.port, direct=False)
        started, detail = broker.start()
        gate.check("flag.off.broker_started", started, detail or "real cred-broker started direct_fetch=false")
        if not started:
            return finish(gate, tmp)
        gate.check("flag.off.admin_socket_0600",
                   os.path.exists(broker.sock) and (os.stat(broker.sock).st_mode & 0o777) == 0o600,
                   f"admin socket mode={oct(os.stat(broker.sock).st_mode & 0o777) if os.path.exists(broker.sock) else 'missing'}")

        st, raw, err = probe_direct(broker.url, args.repo)
        gate.check("flag.off.direct_route_absent", st == 404,
                   f"unauthenticated POST direct-fetch http={st} want=404")

        cfg_off = os.path.join(tmp, "gitconfig.off")
        shim_off = os.path.join(tmp, "shim-off")
        env_off = clean_env(os.environ, home, cfg_off, broker.url, direct_flag="0")
        rc, out, err = run_installer(install_bin, env_off, tmp, cfg_off, shim_off)
        gate.check("flag.off.install_rc", rc == 0,
                   f"real credtools.RunInstall flag-off rc={rc}" + (f" err={gate.redact(err.strip()[-160:])}" if rc else ""))
        problems = inspect_off_gitconfig(cfg_off, broker.git_prefix) if rc == 0 else ["install failed"]
        git_url = f"https://github.com/{args.repo}.git"
        env_git_off = clean_env(os.environ, home, cfg_off, broker.url, direct_flag="0")
        rc_u, out_u, err_u = run_git(["ls-remote", "--get-url", git_url], env_git_off, tmp, 15)
        want_broker_git = broker.git_prefix + args.repo + ".git"
        expansion_ok = rc_u == 0 and out_u.strip() == want_broker_git
        if not expansion_ok:
            problems.append(f"git ls-remote --get-url rc={rc_u} resolved_broker={out_u.strip() == want_broker_git}")
        gate.check("flag.off.legacy_rewrite", not problems,
                   "legacy insteadOf preserved; fetch resolves to broker" if not problems
                   else "; ".join(problems))

        cap_off, issue_err = issue_capability(gate, broker.sock, lane, args.repo)
        fallback_ok = False
        if cap_off:
            host_port = f"127.0.0.1:{broker.port}"
            helper_path = broker.url.removeprefix("http://") + f"/v1/git/git/github/{args.repo}.git"
            helper_path = "/" + helper_path.split("/", 1)[1]
            env_h = clean_env(os.environ, home, cfg_off, broker.url, token=cap_off, direct_flag="0")
            rc_h, out_h, err_h = run_cmd([helper_bin, "get"],
                                         env_h, tmp, 15,
                                         helper_request("http", host_port, helper_path))
            parsed = parse_helper_output(out_h)
            fallback_ok = (rc_h == 0 and parsed.get("username") == "x-access-token"
                           and parsed.get("password") == cap_off)
            gate.check("flag.off.broker_fallback", fallback_ok,
                       "helper returned capability for broker host path; no direct mint attempted")
        else:
            gate.check("flag.off.broker_fallback", False, f"blocked: {issue_err}")
        with fake.lock:
            mints_after_off = fake.mints
        gate.check("flag.off.no_direct_mint", mints_after_off == 0,
                   f"fake_upstream mints={mints_after_off} want=0")

        # ---------------- state 2: ON ----------------
        keep_port = broker.port
        broker.stop()
        broker = Broker(broker_bin, tmp, state_dir, key_file, fake.port, direct=True)
        started, detail = broker.start(port=keep_port)
        gate.check("flag.on.broker_started", started, detail or "real cred-broker started direct_fetch=true")
        if not started:
            return finish(gate, tmp)
        st, raw, err = probe_direct(broker.url, args.repo)
        body = parse_json(raw) or {}
        route_ok = st == 401 and body.get("code") == "token-missing"
        gate.check("flag.on.direct_route_mounted", route_ok,
                   f"unauthenticated POST direct-fetch http={st} code={body.get('code', err)} want=401 token-missing")

        cfg_on = os.path.join(tmp, "gitconfig.on")
        shim_on = os.path.join(tmp, "shim-on")
        env_on = clean_env(os.environ, home, cfg_on, broker.url, direct_flag="1")
        rc, out, err = run_installer(install_bin, env_on, tmp, cfg_on, shim_on)
        gate.check("flag.on.install_rc", rc == 0,
                   f"real credtools.RunInstall flag-on rc={rc}" + (f" err={gate.redact(err.strip()[-160:])}" if rc else ""))
        problems = inspect_on_gitconfig(cfg_on, broker.git_prefix, broker.cnb_prefix) if rc == 0 else ["install failed"]
        env_git_on = clean_env(os.environ, home, cfg_on, broker.url, direct_flag="1")
        rc_u, out_u, err_u = run_git(["ls-remote", "--get-url", git_url], env_git_on, tmp, 15)
        if rc_u != 0 or out_u.strip() != git_url:
            problems.append("GitHub fetch URL did not stay direct")
        # Proves push still resolves to the broker while fetch stays GitHub.
        repo_dir = os.path.join(tmp, "probe-repo")
        os.makedirs(repo_dir, exist_ok=True)
        run_git(["init", "-q"], env_git_on, repo_dir, 15)
        run_git(["remote", "add", "origin", git_url], env_git_on, repo_dir, 15)
        rc_push, out_push, _ = run_git(["remote", "get-url", "--push", "origin"],
                                       env_git_on, repo_dir, 15)
        if rc_push != 0 or out_push.strip() != want_broker_git:
            problems.append("push URL did not resolve to broker")
        gate.check("flag.on.direct_rewrite", not problems,
                   "github_fetch=direct pushInsteadOf=broker host_helper=--direct useHttpPath=true cnb=kept"
                   if not problems else "; ".join(problems))

        cap_on, issue_err = issue_capability(gate, broker.sock, f"{lane}-on", args.repo)
        mint_ok = False
        if cap_on:
            env_direct = clean_env(os.environ, home, cfg_on, broker.url, token=cap_on)
            rc_d, out_d, err_d = run_cmd(
                [helper_bin, "--direct", "get"], env_direct, tmp, 20,
                helper_request("https", "github.com", f"{args.repo}.git"))
            parsed = parse_helper_output(out_d)
            minted = parsed.get("password", "")
            with fake.lock:
                req_count = len(fake.requests)
                mints_now = fake.mints
                req = fake.requests[-1] if fake.requests else {}
            gate.add_secret(minted)
            token_ok = (rc_d == 0 and parsed.get("username") == "x-access-token"
                        and minted.startswith("ghs_drill_fake_") and minted != cap_on)
            body_ok = (req.get("body") == {"repository_ids": [REPO_ID],
                                           "permissions": {"contents": "read", "metadata": "read"}}
                       and req.get("auth_is_bearer_jwt") is True)
            mint_ok = token_ok and body_ok and mints_now >= 1 and req_count >= 1
            gate.check("flag.on.direct_mint", mint_ok,
                       f"helper_rc={rc_d} username=x-access-token distinct_token={token_ok} "
                       f"upstream_mints={mints_now} narrowed_repo_id={body_ok} jwt_bearer={req.get('auth_is_bearer_jwt')}")
            # Audit must carry coordinates/fingerprint, never token/key material.
            audit_path = os.path.join(state_dir, "audit.jsonl")
            try:
                audit_raw = Path(audit_path).read_bytes()
                rows = [json.loads(line) for line in audit_raw.splitlines() if line.strip()]
            except Exception as exc:  # noqa: BLE001
                rows, audit_raw = [], b""
                gate.check("flag.on.audit_no_secret", False, f"audit unreadable: {type(exc).__name__}")
            else:
                mints = [r for r in rows if r.get("event") == "direct-fetch.mint"
                         and r.get("lane") == f"{lane}-on" and r.get("decision") == "allow"]
                leaks = [s for s in gate.secrets if s.encode() in audit_raw]
                leak_ok = not leaks and b"PRIVATE KEY" not in audit_raw
                m = mints[-1] if mints else {}
                audit_ok = bool(mints) and m.get("repo") == args.repo and bool(m.get("expires_at")) and bool(m.get("fingerprint")) and leak_ok
                gate.check("flag.on.audit_no_secret", audit_ok,
                           f"direct_fetch_mint_rows={len(mints)} repo_ok={m.get('repo') == args.repo} "
                           f"expires_present={bool(m.get('expires_at'))} fingerprint_present={bool(m.get('fingerprint'))} "
                           f"secret_leaks={len(leaks)} key_marker_absent={b'PRIVATE KEY' not in audit_raw}")
        else:
            gate.check("flag.on.direct_mint", False, f"blocked: {issue_err}")
            gate.check("flag.on.audit_no_secret", False, f"blocked: {issue_err}")

        # ---------------- state 3: failure -> auto rollback + fallback ----------------
        with fake.lock:
            fake.mode = "fail"
        cap_fail, issue_err = issue_capability(gate, broker.sock, f"{lane}-fail", args.repo)
        fail_closed = False
        if cap_fail:
            env_fail = clean_env(os.environ, home, cfg_on, broker.url, token=cap_fail)
            rc_f, out_f, err_f = run_cmd(
                [helper_bin, "--direct", "get"], env_fail, tmp, 20,
                helper_request("https", "github.com", f"{args.repo}.git"))
            fail_closed = rc_f == 1 and out_f == ""
            gate.check("flag.rollback.direct_failure_fail_closed", fail_closed,
                       f"injected upstream mint 502; helper rc={rc_f} stdout_empty={out_f == ''} "
                       f"stderr_empty={err_f == ''}")
        else:
            gate.check("flag.rollback.direct_failure_fail_closed", False, f"blocked: {issue_err}")

        # Auto-rollback triggered by the direct failure: lane flag off + real
        # installer rewrite, broker direct_fetch=false + restart, then prove
        # direct route 404 and broker fallback credentials work.
        rollback_steps: list[str] = []
        env_rb = clean_env(os.environ, home, cfg_on, broker.url, direct_flag="0")
        rc_rb, out_rb, err_rb = run_installer(install_bin, env_rb, tmp, cfg_on, shim_on)
        if rc_rb == 0:
            rollback_steps.append("lane_flag_off")
        else:
            rollback_steps.append(f"lane_install_failed_rc={rc_rb}")
        keep_port = broker.port
        broker.stop()
        broker = Broker(broker_bin, tmp, state_dir, key_file, fake.port, direct=False)
        started_rb, detail_rb = broker.start(port=keep_port)
        if started_rb:
            rollback_steps.append("broker_direct_fetch_false")
        else:
            rollback_steps.append(f"broker_restart_failed:{detail_rb}")

        st_r, raw_r, err_r = probe_direct(broker.url, args.repo) if started_rb else (None, b"", "broker down")
        rb_route_ok = st_r == 404
        gate.check("flag.rollback.direct_route_absent", rb_route_ok,
                   f"post-rollback POST direct-fetch http={st_r} want=404 steps={','.join(rollback_steps)}")

        rb_problems = inspect_rollback_gitconfig(cfg_on, broker.git_prefix) if rc_rb == 0 else ["install failed"]
        env_git_rb = clean_env(os.environ, home, cfg_on, broker.url, direct_flag="0")
        rc_ru, out_ru, _ = run_git(["ls-remote", "--get-url", git_url], env_git_rb, tmp, 15)
        if rc_ru != 0 or out_ru.strip() != want_broker_git:
            rb_problems.append("rollback fetch URL did not resolve to broker")
        gate.check("flag.rollback.legacy_rewrite_restored", not rb_problems,
                   "legacy insteadOf restored; fetch resolves to broker again"
                   if not rb_problems else "; ".join(rb_problems))

        rb_fallback_ok = False
        if started_rb:
            cap_rb, issue_rb = issue_capability(gate, broker.sock, f"{lane}-rb", args.repo)
            if cap_rb:
                host_port = f"127.0.0.1:{broker.port}"
                helper_path = f"/v1/cred/v1/git/git/github/{args.repo}.git"
                env_rh = clean_env(os.environ, home, cfg_on, broker.url, token=cap_rb, direct_flag="0")
                rc_rh, out_rh, _ = run_cmd([helper_bin, "get"], env_rh, tmp, 15,
                                           helper_request("http", host_port, helper_path))
                parsed = parse_helper_output(out_rh)
                rb_fallback_ok = (rc_rh == 0 and parsed.get("username") == "x-access-token"
                                  and parsed.get("password") == cap_rb)
                with fake.lock:
                    mints_rb = fake.mints
                gate.check("flag.rollback.broker_fallback", rb_fallback_ok,
                           f"broker fallback helper rc={rc_rh} capability_returned={parsed.get('password') == cap_rb} "
                           f"upstream_mints_unchanged={mints_rb == 1}")
            else:
                gate.check("flag.rollback.broker_fallback", False, f"blocked: {issue_rb}")
        else:
            gate.check("flag.rollback.broker_fallback", False, "blocked: broker restart failed")

        gate.event("rollback_auto",
                   trigger="injected direct-fetch upstream 502",
                   fail_closed=str(fail_closed).lower(),
                   steps=",".join(rollback_steps),
                   direct_route_http=st_r,
                   broker_fallback=str(rb_fallback_ok).lower(),
                   production_flag_enabled="false",
                   production_config_changed="false")
        return finish(gate, tmp,
                      summary={"flag_off": bool(cap_off and fallback_ok and mints_after_off == 0),
                               "flag_on": bool(mint_ok),
                               "auto_rollback": bool(fail_closed and started_rb and rb_route_ok
                                                     and not rb_problems and rb_fallback_ok)})
    finally:
        if broker is not None:
            broker.stop()
        if fake is not None:
            fake.stop()
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)


def finish(gate: Gate, tmp: str, summary: dict | None = None):
    failed = sum(1 for c in gate.checks if c["result"] == "FAIL")
    verdict = "PASS" if failed == 0 and gate.checks else "FAIL"
    fields = {
        "result": verdict,
        "checks": len(gate.checks),
        "failed": failed,
        "flag_off": str(bool((summary or {}).get("flag_off"))).lower(),
        "flag_on": str(bool((summary or {}).get("flag_on"))).lower(),
        "auto_rollback": str(bool((summary or {}).get("auto_rollback"))).lower(),
        "production_flag_enabled": "false",
        "production_config_changed": "false",
    }
    gate.event("gate_verdict", **fields)
    return verdict == "PASS", {"checks": len(gate.checks), "failed": failed, "verdict": verdict}


def parse_args(argv: list[str]):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--repo-root", default=str(Path(__file__).resolve().parent.parent))
    p.add_argument("--repo", default="stickland1101/bridge")
    p.add_argument("--tmp-root", default="")
    p.add_argument("--keep", action="store_true")
    return p.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(sys.argv[1:] if argv is None else argv)
    ok, _ = start_drill(args)
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
