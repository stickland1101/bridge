#!/usr/bin/env python3
"""Fail-first final gate for cred-direct fetch canary flag-on.

Read-only except for: (a) issuing and revoking a short-lived scratch capability
via the broker admin socket, (b) running git ls-remote/clone with an isolated
gitconfig, and (c) invoking the caller-provided rollback command when the gate
fails while the direct-fetch route is mounted. Never enables the flag, changes
prod config, removes nft rules, or prints credentials.
"""
from __future__ import annotations

import argparse
import datetime as dt
import http.client
import json
import os
import re
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

GATE = "cred-direct-canary-final-gate"
DIRECT_ENTRY = "git/bridge-cred-direct"
DIRECT_PATH = "/v1/capability/direct-fetch"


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
        s = re.sub(r"\b(?:gh[sruo]_[A-Za-z0-9_]+|github_pat_[A-Za-z0-9_]+|c[bp]t_[A-Za-z0-9_-]+)\b", "<redacted>", s)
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


def admin_json(sock_path: str, method: str, path: str, payload: dict | None = None):
    conn = UnixHTTPConnection(sock_path)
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


def clean_git_env(config_path: str, token: str, broker_url: str, home: str):
    env = os.environ.copy()
    for key in list(env):
        if key.startswith("GIT_CONFIG_") or key in {
            "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_TERMINAL_PROMPT",
            "BRIDGE_CRED_DIRECT_FETCH",
        }:
            env.pop(key, None)
    env.update({
        "HOME": home,
        "GIT_CONFIG_GLOBAL": config_path,
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_TERMINAL_PROMPT": "0",
        "GIT_ASKPASS": "/bin/false",
        "GIT_SSH_COMMAND": "false",
        "BRIDGE_CRED_URL": broker_url,
        "BRIDGE_CRED_TOKEN": token,
    })
    return env


def run_git(args: list[str], env: dict[str, str], cwd: str, timeout: float):
    try:
        proc = subprocess.run(["git", *args], cwd=cwd, env=env,
                              capture_output=True, text=True, timeout=timeout)
        return proc.returncode, proc.stdout, proc.stderr
    except subprocess.TimeoutExpired:
        return 124, "", "timeout"
    except Exception as exc:  # noqa: BLE001
        return 127, "", type(exc).__name__


def read_audit_since(path: str, offset: int):
    try:
        with open(path, "rb") as fh:
            fh.seek(0, os.SEEK_END)
            size = fh.tell()
            start = offset if size >= offset else 0
            if size - start > 8 * 1024 * 1024:
                start = size - 8 * 1024 * 1024
            fh.seek(start)
            raw = fh.read(8 * 1024 * 1024)
    except OSError:
        return None, b""
    rows = []
    for line in raw.splitlines():
        obj = parse_json(line)
        if obj is not None:
            rows.append(obj)
    return rows, raw
def check_self(gate: Gate, args, token: str) -> None:
    if not token:
        gate.check("deploy.refallow_merge_ref", False,
                   f"lane capability token env {args.token_env} is empty")
        return
    status, raw, err = http_json(args.broker_url.rstrip("/") + "/v1/capability/self",
                                  headers={"Authorization": "Bearer " + token})
    if status != 200:
        code = (parse_json(raw) or {}).get("code", "")
        gate.check("deploy.refallow_merge_ref", False,
                   f"GET /v1/capability/self http={status} code={code or err}")
        return
    body = parse_json(raw) or {}
    merge_refs = body.get("merge_refs")
    grants = body.get("grants")
    if not isinstance(merge_refs, list) or not isinstance(grants, list):
        gate.check("deploy.refallow_merge_ref", False,
                   "self response missing merge_refs/grants contract")
        return
    policy_grants = [gr for gr in grants if isinstance(gr, dict)
                     and gr.get("ref_allow") and gr.get("merge_ref") and gr.get("grant_type")]
    merge_ref_match = args.merge_ref in merge_refs
    ok = bool(policy_grants) and merge_ref_match
    detail = (f"http=200 grants={len(grants)} ref_allow_merge_grants={len(policy_grants)} "
              f"merge_refs={merge_refs} merge_ref_match={str(merge_ref_match).lower()} "
              f"grant_types={sorted({str(gr.get('grant_type')) for gr in policy_grants})}")
    gate.check("deploy.refallow_merge_ref", ok, detail)


def check_direct_route(gate: Gate, args):
    url = args.broker_url.rstrip("/") + DIRECT_PATH
    status, raw, err = http_json(url, method="POST", payload={"repo": args.repo})
    body = parse_json(raw) or {}
    code = body.get("code", "")
    present = status != 404
    route_ok = present and status == 401 and code == "token-missing"
    if route_ok:
        gate.check("broker.direct_route_mounted", True,
                   "unauthenticated POST direct-fetch http=401 code=token-missing")
    elif status == 404:
        gate.check("broker.direct_route_mounted", False,
                   "POST /v1/capability/direct-fetch http=404 route absent; direct_fetch flag off or broker not upgraded")
    else:
        gate.check("broker.direct_route_mounted", False,
                   f"unauthenticated POST direct-fetch http={status} code={code or err}; want 401 token-missing")
    return present, route_ok


def check_lane_gitconfig(gate: Gate, args, prefix: str, cnb_prefix: str) -> Path:
    path = Path(args.lane_gitconfig or os.environ.get("GIT_CONFIG_GLOBAL") or "~/.gitconfig").expanduser()
    if not path.is_file():
        gate.check("lane.git_rewrite_contract", False, f"lane gitconfig missing at {path}")
        return path
    p = str(path)
    problems: list[str] = []
    instead = git_values(p, f"url.{prefix}.insteadOf")
    push = git_values(p, f"url.{prefix}.pushInsteadOf")
    helper = git_values(p, "credential.https://github.com.helper")
    use_path = git_values(p, "credential.https://github.com.useHttpPath")
    cnb = git_values(p, f"url.{cnb_prefix}.insteadOf")
    if instead is None or push is None or helper is None or use_path is None or cnb is None:
        gate.check("lane.git_rewrite_contract", False, "git config query failed on lane gitconfig")
        return path
    if "https://github.com/" in instead or "git@github.com:" in instead:
        problems.append("GitHub fetch still broker-rewritten (insteadOf present)")
    for want in ("https://github.com/", "git@github.com:"):
        if want not in push:
            problems.append(f"pushInsteadOf missing {want}")
    want_helper = "!" + args.helper + " --direct"
    if helper != [want_helper]:
        problems.append(f"GitHub credential helper is not {want_helper}")
    if not any(v.lower() == "true" for v in use_path):
        problems.append("credential.https://github.com.useHttpPath != true")
    if "https://cnb.cool/" not in cnb:
        problems.append("CNB broker rewrite was not preserved")
    home = tempfile.mkdtemp(prefix="cred-direct-urlcheck-")
    try:
        env = clean_git_env(p, "placeholder-not-used", args.broker_url, home)
        url = f"https://github.com/{args.repo}.git"
        rc, out, err = run_git(["ls-remote", "--get-url", url], env, home, 15)
        if rc != 0 or out.strip() != url:
            problems.append(f"GitHub URL expansion rc={rc} got={out.strip() or err.splitlines()[-1:]}")
    finally:
        shutil.rmtree(home, ignore_errors=True)
    if problems:
        gate.check("lane.git_rewrite_contract", False, "; ".join(problems))
    else:
        gate.check("lane.git_rewrite_contract", True,
                   "github_fetch=direct pushInsteadOf=broker helper=--direct useHttpPath=true cnb_rewrite=kept url_expansion=github")
    return path


def check_admin_socket(gate: Gate, path: str) -> tuple[bool, str]:
    if not path:
        gate.check("broker.admin_socket", False, "admin socket path not configured")
        return False, ""
    try:
        st = os.stat(path)
    except OSError as exc:
        gate.check("broker.admin_socket", False, f"admin socket missing/unreadable: {type(exc).__name__}")
        return False, path
    if not stat.S_ISSOCK(st.st_mode):
        gate.check("broker.admin_socket", False, "admin path exists but is not a unix socket")
        return False, path
    mode = stat.S_IMODE(st.st_mode)
    if mode != 0o600:
        gate.check("broker.admin_socket", False, f"admin socket mode={oct(mode)} want=0o600")
        return False, path
    gate.check("broker.admin_socket", True, "unix socket present mode=0o600")
    return True, path


def check_rollback_config(gate: Gate, cmd: str) -> bool:
    if cmd.strip():
        gate.check("rollback.auto_flag", True,
                   "rollback command armed; gate invokes it on any failure while direct route is mounted and verifies route returns 404")
        return True
    gate.check("rollback.auto_flag", False,
               "no rollback command configured (--rollback-cmd / CRED_DIRECT_ROLLBACK_CMD)")
    return False


def check_traffic(gate: Gate, before: int | None, after: int | None) -> bool:
    if before is None or after is None:
        gate.check("traffic.drop_90", False,
                   "missing traffic evidence (--before-bytes-out and --after-bytes-out); nft rate limit must stay")
        return False
    if before <= 0 or after < 0:
        gate.check("traffic.drop_90", False,
                   f"invalid traffic evidence before={before} after={after}; nft rate limit must stay")
        return False
    drop = 1.0 - (after / before)
    ok = drop >= 0.90
    gate.check("traffic.drop_90", ok,
               f"before_bytes_out={before} after_bytes_out={after} drop_pct={drop * 100:.2f} target=>=90.00% nft_action={'ELIGIBLE_ONLY_AFTER_HUMAN_REVIEW' if ok else 'KEEP'}")
    return ok


def check_nft_rules(gate: Gate, path_arg: str) -> None:
    if not path_arg:
        gate.check("nft.rate_limit_active", False,
                   "missing nft rules snapshot (--nft-rules-file); keep nft rate limit active until traffic target verified")
        return
    try:
        raw = Path(path_arg).read_bytes()
    except OSError as exc:
        gate.check("nft.rate_limit_active", False, f"nft rules snapshot unreadable: {type(exc).__name__}")
        return
    if not raw or len(raw) > 1024 * 1024:
        gate.check("nft.rate_limit_active", False, "nft rules snapshot empty or too large")
        return
    text = raw.decode("utf-8", "replace")
    ok = re.search(r"(?i)\b(limit\s+rate|limit\s+over|quota|meter|hashlimit)\b", text) is not None
    gate.check("nft.rate_limit_active", ok,
               "rate-limit construct present in snapshot" if ok else "no removable-rate-limit construct found in snapshot")
def run_canary(gate: Gate, args, admin_sock: str, prefix: str, cnb_prefix: str,
               audit_path: str) -> None:
    scratch_lane = f"credcanary-{os.getpid()}-{int(time.time()) % 100000}"
    scratch_cap = ""
    mint_token = ""
    mint_ok = False
    mint_body: dict = {}
    audit_offset = 0
    try:
        audit_offset = os.path.getsize(audit_path)
    except OSError:
        audit_offset = 0

    def finish_blocked(reason: str) -> None:
        gate.check("token.single_repo_mint", False, reason)
        gate.check("token.revoke", False, f"blocked: {reason}")
        gate.check("direct.ls_remote", False, f"blocked: {reason}")
        gate.check("direct.depth1_clone", False, f"blocked: {reason}")
        gate.check("audit.events", False, f"blocked: {reason}")

    issue_payload = {
        "kind": "git", "trace": scratch_lane, "session": "cred-direct-canary-gate",
        "lane": scratch_lane, "repo": args.repo, "ttl_s": 300, "max_ttl_s": 600,
        "grants": [{"entry": DIRECT_ENTRY, "ops": ["fetch"], "repos": [args.repo]}],
    }
    if os.environ.get("BRIDGE_CRED_LEASE"):
        issue_payload["lease"] = os.environ["BRIDGE_CRED_LEASE"]
    st, raw, err = admin_json(admin_sock, "POST", "/v1/capability", issue_payload)
    issued = parse_json(raw) or {}
    if st != 200 or not isinstance(issued.get("token"), str):
        finish_blocked(f"scratch capability issue http={st} err={err}; not minting")
        return
    scratch_cap = issued["token"]
    gate.add_secret(scratch_cap)

    try:
        st, raw, err = http_json(args.broker_url.rstrip("/") + DIRECT_PATH, method="POST",
                                 payload={"repo": args.repo},
                                 headers={"Authorization": "Bearer " + scratch_cap})
        mint_body = parse_json(raw) or {}
        raw_token = mint_body.get("token") if isinstance(mint_body.get("token"), str) else ""
        if raw_token:
            mint_token = raw_token
            gate.add_secret(mint_token)
        expires_ok = False
        if isinstance(mint_body.get("expires_at"), str):
            try:
                exp = dt.datetime.fromisoformat(mint_body["expires_at"].replace("Z", "+00:00"))
                expires_ok = exp > dt.datetime.now(dt.timezone.utc)
            except ValueError:
                expires_ok = False
        mint_problems: list[str] = []
        if st != 200:
            mint_problems.append(f"mint http={st} code={mint_body.get('code', err)}")
        if mint_body.get("username") != "x-access-token":
            mint_problems.append("username!=x-access-token")
        if not raw_token or raw_token == scratch_cap:
            mint_problems.append("response token missing or not distinct from capability")
        if not expires_ok:
            mint_problems.append("expires_at missing/not future")
        cross_status = cross_code = None
        if not mint_problems:
            cst, craw, cerr = http_json(args.broker_url.rstrip("/") + DIRECT_PATH, method="POST",
                                        payload={"repo": args.other_repo},
                                        headers={"Authorization": "Bearer " + scratch_cap})
            cbody = parse_json(craw) or {}
            cross_status, cross_code = cst, cbody.get("code", cerr or "")
            if cst != 403 or cross_code != "repo-not-allowed":
                mint_problems.append(f"cross-repo http={cst} code={cross_code}")
        mint_ok = not mint_problems
        if mint_ok:
            gate.check("token.single_repo_mint", True,
                       f"scratch_grant=1 repo={args.repo} mint_http=200 username=x-access-token expiry=future cross_repo_http=403 cross_repo_code=repo-not-allowed token_redacted=true")
        else:
            gate.check("token.single_repo_mint", False,
                       f"repo={args.repo} problems={'/'.join(mint_problems)} cross_repo_http={cross_status} cross_repo_code={cross_code}")

        if mint_ok:
            run_direct_git_checks(gate, args, scratch_cap, prefix, cnb_prefix)
        else:
            gate.check("direct.ls_remote", False, "blocked: mint check failed")
            gate.check("direct.depth1_clone", False, "blocked: mint check failed")
    finally:
        # Always revoke the scratch capability and prove it is unusable.
        if scratch_cap:
            st_r, raw_r, err_r = admin_json(admin_sock, "POST", "/v1/capability/revoke",
                                            {"token": scratch_cap, "reason": "cred-direct-canary-gate",
                                             "trace": scratch_lane})
            rb = parse_json(raw_r) or {}
            revoked_ok = st_r == 200 and rb.get("revoked") == 1
            pst, praw, perr = http_json(args.broker_url.rstrip("/") + DIRECT_PATH, method="POST",
                                        payload={"repo": args.repo},
                                        headers={"Authorization": "Bearer " + scratch_cap})
            pb = parse_json(praw) or {}
            post_code = pb.get("code", perr or "")
            if revoked_ok and pst == 401 and post_code == "token-revoked":
                gate.check("token.revoke", True,
                           "admin revoke http=200 revoked=1 post_revoke_http=401 post_revoke_code=token-revoked")
            else:
                gate.check("token.revoke", False,
                           f"admin revoke http={st_r} revoked={rb.get('revoked')} err={err_r} post_revoke_http={pst} post_revoke_code={post_code}")
            check_audit(gate, audit_path, audit_offset, scratch_lane, args, mint_body)
def run_direct_git_checks(gate: Gate, args, scratch_cap: str,
                          prefix: str, cnb_prefix: str) -> None:
    tmp = tempfile.mkdtemp(prefix="cred-direct-gate-")
    try:
        cfg = os.path.join(tmp, "gitconfig")
        home = os.path.join(tmp, "home")
        os.makedirs(home, exist_ok=True)
        cfg_text = (
            "[credential \"https://github.com\"]\n"
            f"\thelper = !{args.helper} --direct\n"
            "\tuseHttpPath = true\n"
            f"[url \"{prefix}\"]\n"
            "\tpushInsteadOf = https://github.com/\n"
            "\tpushInsteadOf = git@github.com:\n"
            f"[url \"{cnb_prefix}\"]\n"
            "\tinsteadOf = https://cnb.cool/\n"
        )
        Path(cfg).write_text(cfg_text, encoding="utf-8")
        env = clean_git_env(cfg, scratch_cap, args.broker_url, home)
        git_url = f"https://github.com/{args.repo}.git"
        rc_u, out_u, _ = run_git(["ls-remote", "--get-url", git_url], env, tmp, 15)
        expansion_ok = rc_u == 0 and out_u.strip() == git_url
        rc_l, out_l, err_l = run_git(["ls-remote", git_url, args.ref], env, tmp, args.git_timeout_s)
        ref_ok = any(re.match(r"^[0-9a-f]{40}\s+" + re.escape(args.ref) + r"$", line.strip())
                     for line in out_l.splitlines())
        ls_ok = expansion_ok and rc_l == 0 and ref_ok
        if ls_ok:
            gate.check("direct.ls_remote", True,
                       f"url_expansion=github rc=0 ref={args.ref} sha_present=true broker_rewrite=absent")
        else:
            tail = (err_l.strip().splitlines()[-1][:160] if err_l.strip() else "")
            gate.check("direct.ls_remote", False,
                       f"url_expansion_ok={expansion_ok} rc={rc_l} ref_present={ref_ok} stderr_tail={tail}")
        if not ls_ok:
            gate.check("direct.depth1_clone", False, "blocked: ls-remote failed")
            return
        clone_dir = os.path.join(tmp, "clone")
        clone_args = ["clone", "--depth", "1", "--no-tags"]
        if args.ref.startswith("refs/heads/"):
            clone_args += ["--branch", args.ref[len("refs/heads/"):]]
        clone_args += [git_url, clone_dir]
        rc_c, _, err_c = run_git(clone_args, env, tmp, args.git_timeout_s)
        shallow_ok = head_ok = origin_ok = False
        head = ""
        if rc_c == 0:
            rc_s, out_s, _ = run_git(["-C", clone_dir, "rev-parse", "--is-shallow-repository"], env, tmp, 15)
            shallow_ok = rc_s == 0 and out_s.strip() == "true"
            rc_h, out_h, _ = run_git(["-C", clone_dir, "rev-parse", "HEAD"], env, tmp, 15)
            head = out_h.strip()
            head_ok = rc_h == 0 and re.fullmatch(r"[0-9a-f]{40}", head) is not None
            rc_o, out_o, _ = run_git(["-C", clone_dir, "remote", "get-url", "origin"], env, tmp, 15)
            origin_ok = rc_o == 0 and out_o.strip() == git_url
        clone_ok = rc_c == 0 and shallow_ok and head_ok and origin_ok
        if clone_ok:
            gate.check("direct.depth1_clone", True,
                       f"rc=0 shallow=true head={head[:12]} origin=github depth=1")
        else:
            tail = (err_c.strip().splitlines()[-1][:160] if err_c.strip() else "")
            gate.check("direct.depth1_clone", False,
                       f"rc={rc_c} shallow={shallow_ok} head_ok={head_ok} origin_github={origin_ok} stderr_tail={tail}")
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


def check_audit(gate: Gate, path: str, offset: int, lane: str, args, mint_body: dict) -> None:
    rows, raw = read_audit_since(path, offset)
    if rows is None:
        gate.check("audit.events", False, "audit.jsonl unreadable; cannot verify mint/revoke/no-relay/no-secret")
        return
    lane_rows = [r for r in rows if isinstance(r, dict) and r.get("lane") == lane]
    mints = [r for r in lane_rows if r.get("event") == "direct-fetch.mint"
             and r.get("decision") == "allow" and r.get("result") == "ok"]
    revokes = [r for r in lane_rows if r.get("event") == "direct-fetch.revoke"
               and r.get("decision") == "allow" and r.get("result") == "ok"
               and r.get("code") == "installation-token-revoked"]
    relay = [r for r in lane_rows if r.get("event") in ("use.git", "traffic.git")]
    leaks = []
    for secret in gate.secrets:
        if secret.encode() in raw:
            leaks.append("credential-token-in-audit")
            break
    if b"PRIVATE KEY" in raw:
        leaks.append("private-key-marker-in-audit")
    problems: list[str] = []
    if not mints:
        problems.append("missing direct-fetch.mint allow row")
    else:
        m = mints[-1]
        if m.get("repo") != args.repo:
            problems.append("mint row repo mismatch")
        if not m.get("expires_at") or not m.get("fingerprint"):
            problems.append("mint row missing expiry/fingerprint")
    if not revokes:
        problems.append("missing direct-fetch.revoke allow row installation-token-revoked")
    if relay:
        problems.append(f"broker git relay rows for scratch lane={len(relay)}")
    if leaks:
        problems.append("/".join(leaks))
    detail = (f"new_rows={len(rows)} scratch_lane_rows={len(lane_rows)} mint_rows={len(mints)} "
              f"revoke_rows={len(revokes)} broker_git_rows={len(relay)} secret_leaks={len(leaks)}")
    if problems:
        detail += " problems=" + "; ".join(problems)
    gate.check("audit.events", not problems, detail)


def parse_args(argv: list[str]):
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--broker-url", default=os.environ.get("BRIDGE_CRED_URL") or "https://code.stickland.top/v1/cred")
    p.add_argument("--token-env", default="BRIDGE_CRED_TOKEN")
    p.add_argument("--admin-socket", default=os.environ.get("BRIDGE_CRED_ADMIN_SOCKET", "") or "/home/collin/.local/state/bridge/cred-broker/admin.sock")
    p.add_argument("--audit-jsonl", default=os.environ.get("CRED_DIRECT_AUDIT_JSONL", ""))
    p.add_argument("--lane-gitconfig", default="")
    p.add_argument("--repo", default="stickland1101/bridge")
    p.add_argument("--other-repo", default="stickland1101/colab-lab")
    p.add_argument("--ref", default="refs/heads/main")
    p.add_argument("--merge-ref", default="refs/heads/beta")
    p.add_argument("--helper", default="cred-git-helper")
    p.add_argument("--before-bytes-out", type=int, default=None)
    p.add_argument("--after-bytes-out", type=int, default=None)
    p.add_argument("--nft-rules-file", default="")
    p.add_argument("--rollback-cmd", default=os.environ.get("CRED_DIRECT_ROLLBACK_CMD", ""))
    p.add_argument("--rollback-wait-s", type=float, default=30.0)
    p.add_argument("--git-timeout-s", type=float, default=120.0)
    return p.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(sys.argv[1:] if argv is None else argv)
    args.broker_url = args.broker_url.rstrip("/")
    gate = Gate()
    token = os.environ.get(args.token_env, "")
    gate.add_secret(token)
    route_present, route_ok = check_direct_route(gate, args)
    check_self(gate, args, token)
    prefix = args.broker_url + "/v1/git/git/github/"
    cnb_prefix = args.broker_url + "/v1/git/git/cnb/"
    check_lane_gitconfig(gate, args, prefix, cnb_prefix)
    admin_ok, _ = check_admin_socket(gate, args.admin_socket)
    rollback_ok = check_rollback_config(gate, args.rollback_cmd)
    check_traffic(gate, args.before_bytes_out, args.after_bytes_out)
    check_nft_rules(gate, args.nft_rules_file)
    audit_path = args.audit_jsonl
    if not audit_path and args.admin_socket:
        audit_path = os.path.join(os.path.dirname(args.admin_socket), "audit.jsonl")
    audit_ok = bool(audit_path) and os.path.isfile(audit_path) and os.access(audit_path, os.R_OK)
    gate.check("audit.file_readable", audit_ok,
               f"audit_jsonl_readable={str(audit_ok).lower()} path={audit_path or 'unset'}")
    can_attempt = route_ok and admin_ok and rollback_ok and audit_ok
    if can_attempt:
        try:
            run_canary(gate, args, args.admin_socket, prefix, cnb_prefix, audit_path)
        except Exception as exc:  # noqa: BLE001
            gate.check("canary.unexpected_error", False, f"exception={type(exc).__name__}")
    else:
        reasons = []
        if not route_ok:
            reasons.append("direct-fetch route not healthy/mounted")
        if not admin_ok:
            reasons.append("broker admin socket unavailable")
        if not rollback_ok:
            reasons.append("rollback hook not configured")
        if not audit_ok:
            reasons.append("audit.jsonl unreadable")
        reason = "blocked: " + "; ".join(reasons)
        for name in ("token.single_repo_mint", "token.revoke", "direct.ls_remote",
                     "direct.depth1_clone", "audit.events"):
            gate.check(name, False, reason)
    failed = any(c["result"] == "FAIL" for c in gate.checks)
    rollback_invoked = False
    rollback_verified = False
    if failed and route_present and args.rollback_cmd.strip():
        rollback_invoked = True
        gate.event("gate_rollback", phase="start", reason="gate failed while direct route mounted")
        rc_rb = None
        err_rb = ""
        try:
            proc = subprocess.run(["/bin/sh", "-c", args.rollback_cmd], capture_output=True,
                                  text=True, timeout=120)
            rc_rb = proc.returncode
        except subprocess.TimeoutExpired:
            err_rb = "timeout"
        except Exception as exc:  # noqa: BLE001
            err_rb = type(exc).__name__
        deadline = time.time() + max(0.0, args.rollback_wait_s)
        last_status = None
        url = args.broker_url + DIRECT_PATH
        while True:
            last_status, _, _ = http_json(url, method="POST", payload={"repo": args.repo}, timeout=5)
            if last_status == 404 or time.time() >= deadline:
                break
            time.sleep(1.0)
        rollback_verified = rc_rb == 0 and last_status == 404
        gate.check("rollback.auto_verify", rollback_verified,
                   f"rollback_rc={rc_rb} err={err_rb} post_rollback_direct_route_http={last_status} want=404")
        failed = True
    elif failed and route_present:
        gate.event("gate_rollback", phase="skipped", reason="fail-closed: rollback command missing while direct route mounted")
    verdict = "FAIL" if failed else "PASS"
    gate.event("gate_verdict", result=verdict, checks=len(gate.checks),
               failed=sum(1 for c in gate.checks if c["result"] == "FAIL"),
               route_present=str(route_present).lower(), rollback_invoked=str(rollback_invoked).lower(),
               rollback_verified=str(rollback_verified).lower(),
               flag_enabled_by_gate="false", prod_config_changed="false", nft_removed="false")
    return 0 if not failed else 1


if __name__ == "__main__":
    sys.exit(main())
