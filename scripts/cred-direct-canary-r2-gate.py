#!/usr/bin/env python3
"""Disposable fail-first gate for the cred-direct flag enable slice (R2).

Starts the real cred-broker/cred-key/cred-git-helper CLIs and the real
credtools.RunInstall path in an isolated temp tree, with loopback fake GitHub
API and a local git-http-backend upstream. It verifies, fail-first:

  * single-repository, <=1h installation-token mint (and over-1h denial)
  * direct fetch gitconfig + real git credential exchange (flag on)
  * push through the broker relay with ref_allow allow/deny (flag on)
  * rollback switch: flag-off reinstall, revocation settle, direct route 404

It never touches production flag/config/keystores and never prints capability,
installation token, or private key material. Production canary traffic remains
UNKNOWN; this gate only proves the disposable contract and fail-first wiring.
"""
from __future__ import annotations

import argparse
import base64
import datetime as dt
import importlib.util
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
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
REPO = "stickland1101/bridge"
REPO_ID = 1463997650
DIRECT_ENTRY = "git/bridge-cred-direct"
GIT_ENTRY = "git/github"
INSTALL_ID = 196115378
TOKEN_MAX_SECONDS = 3600 + 300  # 1h contract plus transport/clock skew
UPSTREAM_SECRET = "r2-upstream-secret-not-printed"
FAKE_GH_TOKEN_PREFIX = "ghs_r2_fake_"
SECRET_VALUES: list[str] = []


def _load_traffic_evidence_module():
    path = Path(__file__).resolve().parent / "cred-direct-traffic-evidence.py"
    spec = importlib.util.spec_from_file_location("cred_traffic_evidence", path)
    if spec is None or spec.loader is None:
        raise RuntimeError("cannot load cred-direct-traffic-evidence.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


TRAFFIC = _load_traffic_evidence_module()


def sanitize(text: object) -> str:
    s = str(text)
    for v in SECRET_VALUES:
        if v and len(v) >= 6:
            s = s.replace(v, "<redacted>")
    s = re.sub(r"ghs_[A-Za-z0-9_]+", "<redacted-token>", s)
    s = re.sub(r"(?:cbt|cbk)_[A-Za-z0-9_-]+", "<redacted-cap>", s)
    s = re.sub(r"-----BEGIN [A-Z ]+-----.*?-----END [A-Z ]+-----", "<redacted-key>", s, flags=re.S)
    return s


class Gate:
    def __init__(self) -> None:
        self.checks: list[tuple[str, str, str]] = []
        self.observations: list[tuple[str, str]] = []

    def check(self, name: str, ok: bool, detail: str = "") -> bool:
        status = "PASS" if ok else "FAIL"
        detail = sanitize(detail)
        self.checks.append((name, status, detail))
        print(f"R2CHECK {status} {name} :: {detail}", flush=True)
        return bool(ok)

    def check_status(self, name: str, status: str, detail: str = "") -> bool:
        if status not in {"PASS", "FAIL", "UNKNOWN"}:
            raise ValueError(f"invalid gate status {status!r}")
        detail = sanitize(detail)
        self.checks.append((name, status, detail))
        print(f"R2CHECK {status} {name} :: {detail}", flush=True)
        return status == "PASS"

    def note(self, name: str, detail: str) -> None:
        detail = sanitize(detail)
        line = f"{name} :: {detail}"
        self.observations.append((name, detail))
        print(f"R2NOTE {line}", flush=True)

    def finish(self) -> int:
        statuses = [st for _, st, _ in self.checks]
        total = len(self.checks)
        if "FAIL" in statuses:
            result, rc = "FAIL", 1
        elif "UNKNOWN" in statuses:
            result, rc = "UNKNOWN", 2
        elif total == 0:
            result, rc = "FAIL", 1
        else:
            result, rc = "PASS", 0
        failed = sum(1 for st in statuses if st != "PASS")
        self.note("production.fetch_traffic", "UNKNOWN unless a real production canary eth0 log was supplied; synthetic gate evidence is never production PASS")
        print(f"R2_VERDICT result={result} checks={total} failed={failed} "
              f"production_flag_enabled=false production_config_changed=false", flush=True)
        return rc


def free_port() -> int:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def evaluate_traffic_log(path: str | None, baseline: str, min_drop_pct: float) -> tuple[str, str]:
    """Judge the >=90% git-downlink contract from a captured eth0 sample log.

    Missing, short, malformed or counter-reset evidence is UNKNOWN, never PASS.
    """
    if not path:
        return "UNKNOWN", "no eth0 traffic evidence log provided; >=90% downlink drop not claimed"
    try:
        text = Path(path).read_text(encoding="utf-8", errors="replace")
    except OSError as exc:
        return "UNKNOWN", f"cannot read traffic evidence: {type(exc).__name__}"
    samples, warnings = TRAFFIC.parse_samples(text)
    status, rows, reason, rx = TRAFFIC.evaluate(samples, baseline, 10, 8, min_drop_pct)
    detail = f"baseline={baseline} min_drop={min_drop_pct:g}% samples={len(rows)} reason={reason}"
    if rx:
        ordered = sorted(rx)
        mid = len(ordered) // 2
        median = ordered[mid] if len(ordered) % 2 else (ordered[mid - 1] + ordered[mid]) / 2.0
        detail += f" mean_rx={sum(rx) / len(rx):.4f} median_rx={median:.4f}"
    if warnings:
        detail += f" warnings={len(warnings)}"
    return status, detail


def clean_env(tmp: Path, extra: dict[str, str] | None = None) -> dict[str, str]:
    env: dict[str, str] = {}
    for k, v in os.environ.items():
        if k.startswith("BRIDGE_CRED") or k in {
            "BRIDGE_STATE_DIR", "BRIDGE_CRED_EVENTS_SPOOL", "GIT_CONFIG_GLOBAL",
            "GIT_CONFIG_SYSTEM", "GIT_CONFIG", "GIT_DIR", "GIT_WORK_TREE",
        }:
            continue
        env[k] = v
    env.update({
        "HOME": str(tmp / "home"),
        "TMPDIR": str(tmp / "tmp"),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_TERMINAL_PROMPT": "0",
        "GIT_AUTHOR_NAME": "r2-gate",
        "GIT_AUTHOR_EMAIL": "r2-gate@localhost",
        "GIT_COMMITTER_NAME": "r2-gate",
        "GIT_COMMITTER_EMAIL": "r2-gate@localhost",
        "PATH": str(tmp / "bin") + os.pathsep + os.environ.get("PATH", ""),
        "BRIDGE_STATE_DIR": str(tmp / "state-home"),
        "BRIDGE_CRED_EVENTS_SPOOL": str(tmp / "spool"),
    })
    if extra:
        env.update(extra)
    return env


def run_cmd(args: list[str], env: dict[str, str], cwd: Path | None = None,
            input_text: str | None = None, timeout: int = 180) -> subprocess.CompletedProcess:
    return subprocess.run(
        args, cwd=str(cwd or ROOT), env=env, input=input_text,
        text=True, capture_output=True, timeout=timeout,
    )


def http_json(method: str, url: str, body: dict | None = None,
              token: str | None = None, timeout: int = 15):
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if body is not None else {}
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode(errors="replace")
            try:
                return resp.status, json.loads(raw)
            except Exception:
                return resp.status, raw
    except urllib.error.HTTPError as e:
        raw = e.read().decode(errors="replace")
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, raw


def admin_post(sock: Path, path: str, payload: dict, timeout: int = 15) -> tuple[int, dict | str]:
    cmd = [
        "curl", "-sS", "--unix-socket", str(sock), "-X", "POST",
        "http://localhost" + path, "-H", "Content-Type: application/json",
        "-d", json.dumps(payload), "-w", "\n%{http_code}",
    ]
    cp = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    if cp.returncode != 0:
        raise RuntimeError("admin curl failed rc=%d %s" % (cp.returncode, sanitize(cp.stderr.strip())))
    lines = cp.stdout.rstrip("\n").split("\n")
    code = int(lines[-1])
    raw = "\n".join(lines[:-1])
    try:
        return code, json.loads(raw)
    except Exception:
        return code, raw


def mint_body_narrowed(body: dict, repo_id: int = REPO_ID) -> bool:
    return (
        isinstance(body, dict)
        and body.get("repository_ids") == [repo_id]
        and body.get("permissions") == {"contents": "read", "metadata": "read"}
        and set(body.keys()) == {"repository_ids", "permissions"}
    )


def ttl_within_limit(expires_at: str, now: dt.datetime | None = None,
                     max_seconds: int = TOKEN_MAX_SECONDS) -> bool:
    try:
        exp = dt.datetime.fromisoformat(expires_at.replace("Z", "+00:00"))
    except Exception:
        return False
    now = now or dt.datetime.now(dt.timezone.utc)
    delta = (exp - now).total_seconds()
    return 0 < delta <= max_seconds


def ref_matches(ref: str, patterns: list[str]) -> bool:
    import fnmatch
    return any(fnmatch.fnmatch(ref, p) for p in patterns)


class FakeGitHubState:
    def __init__(self) -> None:
        self.lock = threading.Lock()
        self.mode = "ok"
        self.mints = 0
        self.deletes = 0
        self.requests: list[dict] = []
        self.delete_auths: list[bool] = []


class FakeGitHubHandler(BaseHTTPRequestHandler):
    server: "FakeGitHubServer"

    def log_message(self, *args) -> None:
        return

    def _json(self, code: int, obj: dict) -> None:
        raw = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self) -> None:
        if self.path == "/healthz":
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b"ok")
        else:
            self.send_response(404)
            self.end_headers()

    def do_POST(self) -> None:
        st = self.server.state
        n = int(self.headers.get("Content-Length", "0"))
        raw = self.rfile.read(n).decode(errors="replace")
        if self.path == f"/app/installations/{INSTALL_ID}/access_tokens":
            body = json.loads(raw or "{}")
            auth = self.headers.get("Authorization", "")
            jwt_ok = auth.startswith("Bearer ") and auth[7:].count(".") == 2
            with st.lock:
                st.mints += 1
                num = st.mints
                st.requests.append({"body": body, "auth_jwt": jwt_ok})
                exp_seconds = 3600 if st.mode == "ok" else 4200
            token = f"{FAKE_GH_TOKEN_PREFIX}{num}"
            SECRET_VALUES.append(token)
            expires = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + exp_seconds))
            self._json(201, {"token": token, "expires_at": expires})
        else:
            self.send_response(404)
            self.end_headers()

    def do_DELETE(self) -> None:
        st = self.server.state
        if self.path == "/installation/token":
            auth = self.headers.get("Authorization", "")
            ok = auth.startswith("Bearer " + FAKE_GH_TOKEN_PREFIX)
            with st.lock:
                st.deletes += 1
                st.delete_auths.append(ok)
            self.send_response(204)
            self.end_headers()
        else:
            self.send_response(404)
            self.end_headers()


class FakeGitHubServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, addr, handler, state: FakeGitHubState):
        super().__init__(addr, handler)
        self.state = state


class GitHTTPHandler(BaseHTTPRequestHandler):
    server: "GitHTTPServer"

    def log_message(self, *args) -> None:
        return

    def _handle(self) -> None:
        parsed = urllib.parse.urlsplit(self.path)
        length = int(self.headers.get("Content-Length", "0") or "0")
        body = self.rfile.read(length) if length else b""
        env = clean_env(self.server.tmp)
        env.update({
            "GIT_PROJECT_ROOT": str(self.server.git_root),
            "GIT_HTTP_EXPORT_ALL": "1",
            "REQUEST_METHOD": self.command,
            "PATH_INFO": urllib.parse.unquote(parsed.path),
            "QUERY_STRING": parsed.query,
            "CONTENT_TYPE": self.headers.get("Content-Type", ""),
            "CONTENT_LENGTH": str(len(body)),
            "REMOTE_ADDR": "127.0.0.1",
            "REMOTE_USER": "x-access-token",
        })
        if self.headers.get("Content-Encoding"):
            env["HTTP_CONTENT_ENCODING"] = self.headers["Content-Encoding"]
        if self.headers.get("Git-Protocol"):
            env["HTTP_GIT_PROTOCOL"] = self.headers["Git-Protocol"]
        if self.headers.get("Authorization"):
            env["HTTP_AUTHORIZATION"] = self.headers["Authorization"]
        try:
            cp = subprocess.run(
                ["git", "http-backend"], input=body, capture_output=True,
                env=env, timeout=60, cwd=str(self.server.tmp),
            )
        except Exception as exc:
            msg = ("git http-backend failed: " + sanitize(exc)).encode()
            self.send_response(500)
            self.send_header("Content-Length", str(len(msg)))
            self.end_headers()
            self.wfile.write(msg)
            return
        out = cp.stdout
        sep = out.find(b"\r\n\r\n")
        sep_len = 4
        if sep < 0:
            sep = out.find(b"\n\n")
            sep_len = 2
        if sep < 0:
            head, payload = b"", out
        else:
            head, payload = out[:sep], out[sep + sep_len:]
        status = 200
        headers: list[tuple[str, str]] = []
        for line in head.replace(b"\r\n", b"\n").split(b"\n"):
            if not line or b":" not in line:
                continue
            k, v = line.split(b":", 1)
            key, val = k.decode().strip(), v.decode().strip()
            if key.lower() == "status":
                try:
                    status = int(val.split()[0])
                except Exception:
                    status = 500
            else:
                headers.append((key, val))
        self.send_response(status)
        for k, v in headers:
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    do_GET = _handle
    do_POST = _handle


class GitHTTPServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, addr, handler, tmp: Path, git_root: Path):
        super().__init__(addr, handler)
        self.tmp = tmp
        self.git_root = git_root


def start_fake_github(tmp: Path) -> tuple[FakeGitHubServer, FakeGitHubState, int]:
    state = FakeGitHubState()
    srv = FakeGitHubServer(("127.0.0.1", 0), FakeGitHubHandler, state)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, state, srv.server_address[1]


def start_git_http(tmp: Path, git_root: Path) -> tuple[GitHTTPServer, int]:
    srv = GitHTTPServer(("127.0.0.1", 0), GitHTTPHandler, tmp, git_root)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, srv.server_address[1]


def seed_upstream(tmp: Path) -> Path:
    env = clean_env(tmp)
    git_root = tmp / "upstream"
    bare = git_root / (REPO + ".git")
    bare.parent.mkdir(parents=True, exist_ok=True)
    cp = run_cmd(["git", "init", "--bare", "-q", str(bare)], env)
    if cp.returncode != 0:
        raise RuntimeError("git init bare failed: " + sanitize(cp.stderr))
    for k, v in [
        ("http.receivepack", "true"), ("uploadpack.allowFilter", "true"),
        ("uploadpack.allowAnySHA1InWant", "true"), ("gc.auto", "0"),
    ]:
        cp = run_cmd(["git", "--git-dir", str(bare), "config", k, v], env)
        if cp.returncode != 0:
            raise RuntimeError("git config bare failed: " + sanitize(cp.stderr))
    seed = tmp / "seed"
    cp = run_cmd(["git", "clone", "-q", str(bare), str(seed)], env)
    if cp.returncode != 0:
        raise RuntimeError("seed clone failed: " + sanitize(cp.stderr))
    (seed / "README.md").write_text("r2 seed\n")
    for args in (
        ["git", "add", "README.md"],
        ["git", "commit", "-q", "-m", "seed"],
        ["git", "push", "-q", "origin", "HEAD:refs/heads/main"],
        ["git", "--git-dir", str(bare), "symbolic-ref", "HEAD", "refs/heads/main"],
    ):
        cp = run_cmd(args, env, cwd=seed)
        if cp.returncode != 0:
            raise RuntimeError("seed git failed: " + sanitize(cp.stderr))
    return git_root


def build_binary(tmp: Path, out_name: str, pkg: str, env: dict[str, str]) -> Path:
    out = tmp / "bin" / out_name
    out.parent.mkdir(parents=True, exist_ok=True)
    cp = run_cmd(["go", "build", "-o", str(out), pkg], env, timeout=600)
    if cp.returncode != 0:
        raise RuntimeError(f"go build {pkg} failed: " + sanitize((cp.stderr or cp.stdout)[-1500:]))
    return out


def start_broker(tmp: Path, cfg_path: Path, proc_holder: dict, log_name: str,
                 env: dict[str, str]) -> subprocess.Popen:
    log_path = tmp / log_name
    logf = open(log_path, "ab")
    proc = subprocess.Popen(
        [str(tmp / "bin" / "cred-broker"), "-config", str(cfg_path),
         "-keystore-source", "keys_json", "-keystore-dualwrite", "off"],
        cwd=str(ROOT), env=env, stdout=logf, stderr=subprocess.STDOUT,
    )
    proc_holder["proc"] = proc
    proc_holder["log"] = log_path
    proc_holder["logf"] = logf
    admin_sock = Path(json.loads(cfg_path.read_text())["admin_socket"])
    data_addr = json.loads(cfg_path.read_text())["data_addr"]
    deadline = time.time() + 15
    while time.time() < deadline:
        if proc.poll() is not None:
            raise RuntimeError("cred-broker exited early rc=%s log=%s" % (
                proc.returncode, sanitize(log_path.read_text(errors="replace")[-1200:])))
        if admin_sock.exists():
            try:
                code, _ = http_json("GET", f"http://{data_addr}/healthz", timeout=2)
                if code == 200:
                    return proc
            except Exception:
                pass
        time.sleep(0.1)
    raise RuntimeError("cred-broker did not become ready: " + sanitize(log_path.read_text(errors="replace")[-1200:]))


def stop_broker(proc_holder: dict) -> None:
    proc = proc_holder.get("proc")
    if proc and proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=8)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)
    logf = proc_holder.get("logf")
    if logf:
        try:
            logf.close()
        except Exception:
            pass


def git_ok(args: list[str], env: dict[str, str], cwd: Path | None = None,
           input_text: str | None = None) -> subprocess.CompletedProcess:
    return run_cmd(["git"] + args, env, cwd=cwd, input_text=input_text, timeout=60)


def config_vals(gitconfig: Path, key: str, env: dict[str, str]) -> list[str]:
    cp = git_ok(["config", "--file", str(gitconfig), "--get-all", key], env)
    if cp.returncode != 0:
        return []
    return [line for line in cp.stdout.splitlines() if line]


def git_commit(work: Path, env: dict[str, str], filename: str, content: str, msg: str) -> str:
    (work / filename).write_text(content)
    for args in (["add", filename], ["commit", "-q", "-m", msg]):
        cp = git_ok(args, env, cwd=work)
        if cp.returncode != 0:
            raise RuntimeError("git commit step failed: " + sanitize(cp.stderr))
    cp = git_ok(["rev-parse", "HEAD"], env, cwd=work)
    return cp.stdout.strip()


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--tmp-root", default="", help="session-specific disposable temp directory")
    ap.add_argument("--keep", action="store_true", help="keep temp directory for debugging")
    ap.add_argument("--traffic-evidence", default="", help="eth0 60 s rx/tx sample log; required for a PASS verdict")
    ap.add_argument("--traffic-baseline", choices=sorted(TRAFFIC.BASELINES), default="rate-limited")
    ap.add_argument("--traffic-min-drop-pct", type=float, default=TRAFFIC.DEFAULT_MIN_DROP_PCT)
    args = ap.parse_args()

    base_tmp = Path(args.tmp_root) if args.tmp_root else Path(tempfile.mkdtemp(prefix="cred-direct-r2-", dir=os.environ.get("TMPDIR", "/tmp")))
    if base_tmp.exists():
        shutil.rmtree(base_tmp)
    base_tmp.mkdir(parents=True, mode=0o700)
    tmp = base_tmp
    gate = Gate()
    traffic_status, traffic_detail = evaluate_traffic_log(
        args.traffic_evidence, args.traffic_baseline, args.traffic_min_drop_pct)
    gate.check_status("traffic.downlink_90", traffic_status, traffic_detail)
    bg: dict = {"servers": [], "broker": {}, "tmp": tmp}

    try:
        (tmp / "home").mkdir(mode=0o700)
        (tmp / "tmp").mkdir(mode=0o700)
        (tmp / "bin").mkdir(mode=0o700)
        (tmp / "shims").mkdir(mode=0o700)
        (tmp / "spool").mkdir(mode=0o700)
        (tmp / "state-home").mkdir(mode=0o700)
        env = clean_env(tmp)

        # Build the real CLIs plus the thin installer wrapper around RunInstall.
        for name, pkg in [
            ("cred-broker", "./cmd/cred-broker"),
            ("cred-key", "./cmd/cred-key"),
            ("cred-git-helper", "./cmd/cred-git-helper"),
        ]:
            build_binary(tmp, name, pkg, env)
        build_binary(tmp, "cred-install", "./scripts/acceptance/cred-direct-canary-r2-20261223/installer", env)

        # Keystore entry for direct fetch: ephemeral fake RSA key, never production.
        master = tmp / "master.key"
        state_dir = tmp / "broker-state"
        state_dir.mkdir(mode=0o700)
        cp = run_cmd([str(tmp / "bin" / "cred-key"), "init-key", "-key-file", str(master)], env)
        if cp.returncode != 0:
            raise RuntimeError("cred-key init failed: " + sanitize(cp.stderr))
        rsa = subprocess.run(["openssl", "genrsa", "-traditional", "2048"], capture_output=True, timeout=30)
        if rsa.returncode != 0:
            raise RuntimeError("openssl genrsa failed: " + sanitize(rsa.stderr.decode(errors="replace")))
        key_b64 = base64.b64encode(rsa.stdout).decode()
        SECRET_VALUES.append(key_b64)
        cp = run_cmd([
            str(tmp / "bin" / "cred-key"), "import", "-store", str(state_dir),
            "-key-file", str(master), "-name", DIRECT_ENTRY, "-kind", "git",
            "-username", f"app:6345853/installation:{INSTALL_ID}",
            "-upstream", "https://github.com", "-ops", "fetch",
            "-repos", REPO, "-in", "-",
        ], env, input_text=key_b64, timeout=60)
        if cp.returncode != 0:
            raise RuntimeError("cred-key import failed: " + sanitize(cp.stderr))

        git_root = seed_upstream(tmp)
        git_srv, git_port = start_git_http(tmp, git_root)
        fake_srv, fake_state, fake_port = start_fake_github(tmp)
        bg["servers"].extend([git_srv, fake_srv])

        data_port = free_port()
        admin_sock = tmp / "admin.sock"
        cfg_path = tmp / "broker.json"
        broker_base = f"http://127.0.0.1:{data_port}"

        def write_cfg(direct_fetch: bool) -> None:
            cfg = {
                "data_addr": f"127.0.0.1:{data_port}",
                "admin_socket": str(admin_sock),
                "state_dir": str(state_dir),
                "entries": [{
                    "name": GIT_ENTRY, "kind": "git",
                    "upstream": f"http://127.0.0.1:{git_port}",
                    "username": "x-access-token", "token_env": "R2_UPSTREAM_TOKEN",
                }],
                "keystore": True,
                "key_file": str(master),
                "direct_fetch": direct_fetch,
                "direct_fetch_api_base": f"http://127.0.0.1:{fake_port}",
            }
            cfg_path.write_text(json.dumps(cfg, indent=2))
            cfg_path.chmod(0o600)

        broker_env = clean_env(tmp, {"R2_UPSTREAM_TOKEN": UPSTREAM_SECRET})
        SECRET_VALUES.append(UPSTREAM_SECRET)
        write_cfg(True)
        if admin_sock.exists():
            admin_sock.unlink()
        start_broker(tmp, cfg_path, bg["broker"], "broker-1.log", broker_env)

        gitconfig = tmp / "home" / ".gitconfig"
        install_env_on = clean_env(tmp, {
            "BRIDGE_CRED_URL": broker_base,
            "BRIDGE_CRED_DIRECT_FETCH": "1",
            "GIT_CONFIG_GLOBAL": str(gitconfig),
        })

        def issue(lane: str, grants: list[dict]) -> dict:
            code, resp = admin_post(admin_sock, "/v1/capability", {
                "lane": lane, "repo": REPO, "ttl_s": 300, "grants": grants,
            })
            if code != 200 or not isinstance(resp, dict) or not resp.get("token"):
                raise RuntimeError(f"capability issue failed http={code} resp={sanitize(resp)}")
            SECRET_VALUES.append(str(resp["token"]))
            return resp

        def install(flag: str | None) -> subprocess.CompletedProcess:
            e = clean_env(tmp, {
                "BRIDGE_CRED_URL": broker_base,
                "GIT_CONFIG_GLOBAL": str(gitconfig),
            })
            if flag is not None:
                e["BRIDGE_CRED_DIRECT_FETCH"] = flag
            return run_cmd([
                str(tmp / "bin" / "cred-install"), "-dir", str(tmp / "shims"),
                "-bridge", str(tmp / "bin" / "cred-install"), "-force",
            ], e, timeout=60)

        broker_prefix = broker_base + "/v1/git/git/github/"

        # 0) Flag default off: unset env installs only the legacy broker rewrite.
        cp = install(None)
        instead_default = config_vals(gitconfig, f"url.{broker_prefix}.insteadOf", env)
        push_default = config_vals(gitconfig, f"url.{broker_prefix}.pushInsteadOf", env)
        helpers_default = config_vals(gitconfig, "credential.https://github.com.helper", env)
        use_default = config_vals(gitconfig, "credential.https://github.com.useHttpPath", env)
        gate.check("flag.default_off_install",
                   cp.returncode == 0
                   and {"https://github.com/", "git@github.com:"} <= set(instead_default)
                   and not push_default
                   and "!cred-git-helper --direct" not in helpers_default
                   and "true" not in [v.lower() for v in use_default],
                   f"install_rc={cp.returncode} legacy_instead={len(instead_default)} "
                   f"direct_push={len(push_default)} "
                   f"direct_helper={'!cred-git-helper --direct' in helpers_default}")

        # 1) Direct fetch flag-on install + contract.
        cp = install("1")
        gate.check("fetch.install_direct_ok", cp.returncode == 0 and "CRED-INSTALL-OK" in cp.stdout,
                   f"rc={cp.returncode} out={cp.stdout.strip()[-120:]} err={cp.stderr.strip()[-120:]}")
        instead = config_vals(gitconfig, f"url.{broker_prefix}.insteadOf", env)
        push_vals = config_vals(gitconfig, f"url.{broker_prefix}.pushInsteadOf", env)
        helpers = config_vals(gitconfig, "credential.https://github.com.helper", env)
        use_http = config_vals(gitconfig, "credential.https://github.com.useHttpPath", env)
        gate.check("fetch.direct_rewrite_http",
                   "https://github.com/" not in instead and "git@github.com:" not in instead
                   and set(push_vals) == {"https://github.com/", "git@github.com:"}
                   and helpers == ["!cred-git-helper --direct"]
                   and [v.lower() for v in use_http] == ["true"],
                   f"github_instead={('https://github.com/' in instead)} push_count={len(push_vals)} "
                   f"helper={helpers[:1]} useHttpPath={use_http[:1]}")

        git_env = clean_env(tmp, {
            "GIT_CONFIG_GLOBAL": str(gitconfig),
            "BRIDGE_CRED_URL": broker_base,
            "BRIDGE_CRED_TOKEN": "",
        })
        git_env.pop("BRIDGE_CRED_TOKEN", None)
        cp = git_ok(["ls-remote", "--get-url", f"https://github.com/{REPO}.git"], git_env)
        url_out = cp.stdout.strip()
        gate.check("fetch.github_url_stays_direct",
                   cp.returncode == 0 and url_out == f"https://github.com/{REPO}.git",
                   f"rc={cp.returncode} url={url_out}")
        work_probe = tmp / "url-probe"
        run_cmd(["git", "init", "-q", str(work_probe)], git_env)
        run_cmd(["git", "remote", "add", "origin", f"https://github.com/{REPO}.git"], git_env, cwd=work_probe)
        cp = git_ok(["remote", "get-url", "--push", "origin"], git_env, cwd=work_probe)
        push_url = cp.stdout.strip()
        gate.check("push.url_resolves_to_broker",
                   cp.returncode == 0 and push_url == broker_prefix + f"{REPO}.git",
                   f"rc={cp.returncode} push_url_is_broker={push_url == broker_prefix + REPO + '.git'}")

        # 2) Mint single-repo <=1h token via real broker + fake GitHub.
        direct_grant = [{"entry": DIRECT_ENTRY, "ops": ["fetch"], "repos": [REPO]}]
        cap1 = issue("lane-r2-direct-1", direct_grant)
        cap1_tok = cap1["token"]

        st_before = fake_state.mints
        code, resp = http_json("POST", f"{broker_base}/v1/capability/direct-fetch", {"repo": "other/bridge"}, cap1_tok)
        denial_code = resp.get("code") if isinstance(resp, dict) else ""
        gate.check("mint.cross_repo_denied",
                   code == 403 and denial_code == "repo-not-allowed" and fake_state.mints == st_before,
                   f"http={code} code={denial_code} extra_mints={fake_state.mints - st_before}")

        code, resp = http_json("POST", f"{broker_base}/v1/capability/direct-fetch", {"repo": REPO}, cap1_tok)
        ok_resp = isinstance(resp, dict) and resp.get("username") == "x-access-token" and str(resp.get("token", "")).startswith(FAKE_GH_TOKEN_PREFIX)
        if isinstance(resp, dict) and resp.get("token"):
            SECRET_VALUES.append(str(resp["token"]))
        ttl_ok = isinstance(resp, dict) and ttl_within_limit(str(resp.get("expires_at", "")))
        req0 = fake_state.requests[0] if fake_state.requests else {}
        body_ok = mint_body_narrowed(req0.get("body", {}), REPO_ID)
        gate.check("mint.single_repo_ttl",
                   code == 200 and ok_resp and ttl_ok and bool(req0.get("auth_jwt"))
                   and body_ok and fake_state.mints == 1,
                   f"http={code} ttl_within_1h={ttl_ok} narrowed_single_repo={body_ok} "
                   f"jwt_bearer={req0.get('auth_jwt')} mints={fake_state.mints}")

        # Real git credential-fill path invokes cred-git-helper --direct and broker cache.
        cred_env = clean_env(tmp, {
            "GIT_CONFIG_GLOBAL": str(gitconfig),
            "BRIDGE_CRED_URL": broker_base,
            "BRIDGE_CRED_TOKEN": cap1_tok,
        })
        cp = git_ok(["credential", "fill"], cred_env,
                    input_text=f"protocol=https\nhost=github.com\npath={REPO}.git\n\n")
        cred_out = {}
        for line in cp.stdout.splitlines():
            if "=" in line:
                k, v = line.split("=", 1)
                cred_out[k] = v
        cred_pw = cred_out.get("password", "")
        if cred_pw:
            SECRET_VALUES.append(cred_pw)
        gate.check("fetch.git_credential_direct_exchange",
                   cp.returncode == 0 and cred_out.get("username") == "x-access-token"
                   and cred_pw.startswith(FAKE_GH_TOKEN_PREFIX) and cred_pw != cap1_tok
                   and cap1_tok not in cp.stdout and cap1_tok not in cp.stderr
                   and fake_state.mints == 1,
                   f"rc={cp.returncode} token_from_upstream={cred_pw.startswith(FAKE_GH_TOKEN_PREFIX)} "
                   f"cache_reused={fake_state.mints == 1} cap_leaked={cap1_tok in cp.stdout + cp.stderr}")

        # Fail-first: upstream over-1h expiry must be rejected (no token leak).
        fake_state.mode = "overlong"
        cap2 = issue("lane-r2-direct-2", direct_grant)
        cap2_tok = cap2["token"]
        mints_before = fake_state.mints
        code, resp = http_json("POST", f"{broker_base}/v1/capability/direct-fetch", {"repo": REPO}, cap2_tok)
        resp_raw = json.dumps(resp) if isinstance(resp, dict) else str(resp)
        denied_code = resp.get("code") if isinstance(resp, dict) else ""
        no_token = not (isinstance(resp, dict) and "token" in resp) and FAKE_GH_TOKEN_PREFIX not in resp_raw
        gate.check("mint.over_1h_rejected",
                   code == 502 and denied_code == "upstream-error" and no_token
                   and fake_state.mints == mints_before + 1,
                   f"http={code} code={denied_code} token_absent={no_token} "
                   f"upstream_attempted={fake_state.mints - mints_before}")
        fake_state.mode = "ok"

        # 3) Push via real broker relay with ref_allow; real git clone/push.
        push_grant = [{
            "entry": GIT_ENTRY, "ops": ["fetch", "push"],
            "repos": [REPO], "ref_allow": ["refs/heads/fix/*"],
        }]
        cap_push = issue("lane-r2-push", push_grant)
        push_tok = cap_push["token"]
        relay_url = f"{broker_base}/v1/git/{GIT_ENTRY}/{REPO}.git"
        auth_cfg = ["-c", f"http.extraHeader=Authorization: Bearer {push_tok}"]
        work = tmp / "push-work"
        cp = git_ok(auth_cfg + ["clone", "-q", relay_url, str(work)], env)
        if cp.returncode != 0:
            gate.check("push.broker_clone", False, f"rc={cp.returncode} err={cp.stderr.strip()[-200:]}")
        else:
            gate.check("push.broker_clone", True, "rc=0")
        allow_ref = "refs/heads/fix/cred-canary-r2-ok"
        try:
            git_ok(["checkout", "-q", "-b", "fix/cred-canary-r2-ok"], env, cwd=work)
            allow_sha = git_commit(work, env, "R2.md", "r2\n", "r2 probe")
            cp = git_ok(auth_cfg + ["push", "-q", "origin", f"HEAD:{allow_ref}"], env, cwd=work)
            bare = git_root / (REPO + ".git")
            rev = run_cmd(["git", "--git-dir", str(bare), "rev-parse", "--verify", "--quiet", allow_ref], env)
            gate.check("push.ref_allow_allows_fix",
                       cp.returncode == 0 and rev.returncode == 0 and rev.stdout.strip() == allow_sha,
                       f"rc={cp.returncode} upstream_ref_matches={rev.stdout.strip() == allow_sha}")
        except Exception as exc:
            gate.check("push.ref_allow_allows_fix", False, f"exception={exc}")

        deny_ref = "refs/heads/release/outside"
        try:
            git_ok(["checkout", "-q", "-B", "release/outside"], env, cwd=work)
            git_commit(work, env, "R2-DENY.md", "deny\n", "r2 deny probe")
            cp = git_ok(auth_cfg + ["push", "-q", "origin", f"HEAD:{deny_ref}"], env, cwd=work)
            bare = git_root / (REPO + ".git")
            rev = run_cmd(["git", "--git-dir", str(bare), "rev-parse", "--verify", "--quiet", deny_ref], env)
            gate.check("push.ref_allow_denies_outside",
                       cp.returncode != 0 and rev.returncode != 0,
                       f"push_rc={cp.returncode} upstream_ref_created={rev.returncode == 0}")
        except Exception as exc:
            gate.check("push.ref_allow_denies_outside", False, f"exception={exc}")

        # 4) Rollback switch: lane flag off + reinstall, revoke settles token,
        # broker direct_fetch=false restart makes direct route 404 and helper fail closed.
        cp = install("0")
        instead_off = config_vals(gitconfig, f"url.{broker_prefix}.insteadOf", env)
        push_off = config_vals(gitconfig, f"url.{broker_prefix}.pushInsteadOf", env)
        helpers_off = config_vals(gitconfig, "credential.https://github.com.helper", env)
        use_off = config_vals(gitconfig, "credential.https://github.com.useHttpPath", env)
        git_env_off = clean_env(tmp, {"GIT_CONFIG_GLOBAL": str(gitconfig)})
        cp_url = git_ok(["ls-remote", "--get-url", f"https://github.com/{REPO}.git"], git_env_off)
        gate.check("rollback.flag_off_reinstall",
                   cp.returncode == 0
                   and set(instead_off) >= {"https://github.com/", "git@github.com:"}
                   and "https://github.com/" not in push_off and "git@github.com:" not in push_off
                   and "!cred-git-helper --direct" not in helpers_off
                   and "true" not in [v.lower() for v in use_off]
                   and cp_url.returncode == 0 and cp_url.stdout.strip() == broker_prefix + f"{REPO}.git",
                   f"install_rc={cp.returncode} legacy_instead={len(instead_off)} "
                   f"direct_push_removed={'https://github.com/' not in push_off} "
                   f"direct_helper_removed={'!cred-git-helper --direct' not in helpers_off} "
                   f"fetch_url_broker={cp_url.stdout.strip() == broker_prefix + REPO + '.git'}")

        # A second capability mints a cached token before restart; used below to
        # observe whether post-restart revocation can still settle upstream.
        cap_post = issue("lane-r2-post-restart", direct_grant)
        code, resp = http_json("POST", f"{broker_base}/v1/capability/direct-fetch", {"repo": REPO}, cap_post["token"])
        if isinstance(resp, dict) and resp.get("token"):
            SECRET_VALUES.append(str(resp["token"]))
        deletes_before_revoke = fake_state.deletes
        code_rev, _ = admin_post(admin_sock, "/v1/capability/revoke", {"token": cap1_tok})
        gate.check("rollback.revoke_settles_token",
                   code_rev == 200 and fake_state.deletes == deletes_before_revoke + 1
                   and fake_state.delete_auths and fake_state.delete_auths[-1] is True,
                   f"revoke_http={code_rev} upstream_deletes_delta={fake_state.deletes - deletes_before_revoke}")
        code_revoked, resp_revoked = http_json(
            "POST", f"{broker_base}/v1/capability/direct-fetch", {"repo": REPO}, cap1_tok)
        gate.check("rollback.revoked_token_401",
                   code_revoked == 401 and isinstance(resp_revoked, dict)
                   and resp_revoked.get("code") == "token-revoked",
                   f"http={code_revoked} code={resp_revoked.get('code') if isinstance(resp_revoked, dict) else ''}")

        stop_broker(bg["broker"])
        if admin_sock.exists():
            admin_sock.unlink()
        write_cfg(False)
        start_broker(tmp, cfg_path, bg["broker"], "broker-2.log", broker_env)
        code_route, _ = http_json("POST", f"{broker_base}/v1/capability/direct-fetch", {"repo": REPO})
        gate.check("rollback.direct_route_absent",
                   code_route == 404,
                   f"http={code_route} (route absent with direct_fetch=false)")

        helper_env = clean_env(tmp, {
            "BRIDGE_CRED_URL": broker_base,
            "BRIDGE_CRED_TOKEN": cap_post["token"],
        })
        cp = run_cmd([str(tmp / "bin" / "cred-git-helper"), "--direct", "get"], helper_env,
                     input_text=f"protocol=https\nhost=github.com\npath={REPO}.git\n\n")
        gate.check("rollback.direct_helper_fail_closed",
                   cp.returncode != 0 and cp.stdout == "" and cp.stderr == "",
                   f"rc={cp.returncode} stdout_empty={cp.stdout == ''} stderr_empty={cp.stderr == ''}")

        # Diagnostic: following the doc's literal restart-then-revoke order
        # loses the in-memory cache, so a cached token is not settled upstream.
        deletes_before_post = fake_state.deletes
        code_rev_post, _ = admin_post(admin_sock, "/v1/capability/revoke", {"token": cap_post["token"]})
        gate.note("rollback.post_restart_revoke_observation",
                  f"revoke_http={code_rev_post} upstream_deletes_delta={fake_state.deletes - deletes_before_post} "
                  f"(cached token was minted before restart; revoke-after-restart cannot settle it)")

        # Audit hygiene + expected rows.
        audit_path = state_dir / "audit.jsonl"
        audit_raw = audit_path.read_text(errors="replace") if audit_path.exists() else ""
        rows = []
        for line in audit_raw.splitlines():
            if not line.strip():
                continue
            try:
                rows.append(json.loads(line))
            except Exception:
                pass
        mint_allows = [r for r in rows if r.get("event") == "direct-fetch.mint" and r.get("decision") == "allow"]
        revoke_allows = [r for r in rows if r.get("event") == "direct-fetch.revoke" and r.get("decision") == "allow"]
        push_denies = [r for r in rows if r.get("event") == "deny" and r.get("code") == "scope-exceeded"]
        secret_hits = 0
        scan_blob = audit_raw
        for log in (tmp / "broker-1.log", tmp / "broker-2.log"):
            if log.exists():
                scan_blob += log.read_text(errors="replace")
        for s in SECRET_VALUES:
            if s and len(s) >= 6 and s in scan_blob:
                secret_hits += 1
        if "PRIVATE KEY" in scan_blob or FAKE_GH_TOKEN_PREFIX in scan_blob:
            secret_hits += 1
        gate.check("audit.rows_and_no_secrets",
                   len(mint_allows) >= 1
                   and any(r.get("lane") == "lane-r2-direct-1" and r.get("repo") == REPO for r in mint_allows)
                   and len(revoke_allows) >= 1 and len(push_denies) >= 1
                   and secret_hits == 0,
                   f"mint_allow={len(mint_allows)} revoke_allow={len(revoke_allows)} "
                   f"push_scope_deny={len(push_denies)} secret_value_hits={secret_hits}")

        # Over-1h attempt must not be an allowed mint for lane-r2-direct-2.
        overlong_allows = [r for r in mint_allows if r.get("lane") == "lane-r2-direct-2"]
        gate.check("audit.over_1h_not_allowed", len(overlong_allows) == 0,
                   f"overlong_allow_rows={len(overlong_allows)}")

        return gate.finish()
    except Exception as exc:
        gate.check("gate.runtime", False, f"exception={sanitize(exc)}")
        return gate.finish()
    finally:
        stop_broker(bg["broker"])
        for srv in bg.get("servers", []):
            try:
                srv.shutdown()
                srv.server_close()
            except Exception:
                pass
        if not args.keep:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
