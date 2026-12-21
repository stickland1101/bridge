#!/usr/bin/python3
"""Lightweight G-path self-check probe (v2, read-only except probe state).

Checks, each in exactly one of PASS / FAIL / UNKNOWN:

  git_rewrite   real gitconfig read via `git config --file ...`; verifies the
                GitHub https://github.com/ insteadOf rewrite resolves to the
                broker git prefix (<BRIDGE_CRED_URL>/v1/git/git/github/).
  cred_helper   credential.helper is configured and its command/binary exists
                (a missing helper is FAIL, never treated as "0 helpers = OK").
  spawn_evidence  dispatch + credential evidence from the external spawn
                ledger (`dispatches.jsonl`) plus the seven `BRIDGE_CRED_*`
                keys (names/lengths/expiry only; never values).
  ls_remote     `git ls-remote --heads <repo>` succeeds and returns refs for
                the four G-path repos by default (bridge, colab-lab,
                one-agent, newapi). Read-only: no fetch/push/update.
                Expected exact-repo scope 401/403 on a secondary repo is
                UNKNOWN, never PASS.
  transcript_growth  observes plain `.jsonl` transcript byte growth across
                runs using a tiny probe-local snapshot file.
  lane_notify   MCP tool availability. Standalone shell cannot inspect the MCP
                tool registry, so unless --lane-notify-cmd /
                PATH_SELFCHECK_LANE_NOTIFY_CMD supplies a probe command the
                result is UNKNOWN with an explicit note (never PASS).
  model         Optional: only when --model-url / PATH_SELFCHECK_MODEL_URL is
                configured, probe with GET. HTTP 503 is classified as
                model_503, distinct from a broken git path.
  On FAIL the probe invokes --p0-notify-cmd / PATH_SELFCHECK_P0_NOTIFY_CMD
  with PATH_SELFCHECK_NOTIFY_KIND=blocked and a redacted JSON payload so a
  lane_notify bridge can record the P0 failure in the ledger.

JSON contains `classification` (ok | path_broken | model_503 |
model_unreachable | probe_failed | unknown), `path_classification`,
`model_503`, and per-item status/detail/evidence.

Exit codes: 0 PASS, 1 FAIL, 2 UNKNOWN. Missing config or an empty ls-remote is
FAIL, not 0/PASS; UNKNOWN is never promoted to PASS.

Suggested cron line (NOT installed by this branch):
  */15 * * * * /usr/bin/python3 /work/bridge/deploy/path-selfcheck.py \\
      --broker-url https://code.stickland.top/v1/cred \\
      --repo https://github.com/stickland1101/bridge.git --timeout 15 \\
      >> "$HOME/.local/state/bridge/path-selfcheck.jsonl" 2>&1
"""
import argparse
import datetime
import json
import os
import re
import shlex
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

GITHUB_URL = "https://github.com/"
GITHUB_SSH = "git@github.com:"
BROKER_GIT_PATH = "/v1/git/git/github/"
DEFAULT_REPO = "https://github.com/stickland1101/bridge.git"
DEFAULT_REPOS = (
    "https://github.com/stickland1101/bridge.git",
    "https://github.com/stickland1101/colab-lab.git",
    "https://github.com/stickland1101/one-agent.git",
    "https://github.com/stickland1101/newapi.git",
)
SCHEMA = "path-selfcheck/v2"
CRED_KEYS = (
    "BRIDGE_CRED_URL", "BRIDGE_CRED_TOKEN", "BRIDGE_CRED_EXPIRES",
    "BRIDGE_CRED_MAX_EXPIRES", "BRIDGE_CRED_ID", "BRIDGE_CRED_LANE",
    "BRIDGE_CRED_LEASE",
)
DISPATCH_MAX_AGE_S = 6 * 3600
PASS, FAIL, UNKNOWN = "PASS", "FAIL", "UNKNOWN"


def redact(text):
    """Remove token-shaped strings and URL userinfo from a diagnostic."""
    out = str(text or "")
    for pat in (r"cbt_[A-Za-z0-9_-]+", r"cbk_[A-Za-z0-9_-]+",
                r"gh[pousr]_[A-Za-z0-9_-]+", r"github_pat_[A-Za-z0-9_-]+"):
        out = re.sub(pat, "<redacted>", out)
    out = re.sub(r"(https?://)[^/@\s]+@", r"\1<redacted>@", out)
    return out


def safe_url(raw):
    """Render a URL/path without userinfo or query for evidence output."""
    if raw is None:
        return ""
    s = str(raw)
    if "://" not in s:
        return redact(s)
    try:
        u = urllib.parse.urlsplit(s)
        host = u.hostname or ""
        if u.port:
            host += ":%d" % u.port
        return urllib.parse.urlunsplit((u.scheme, host, u.path, "", ""))
    except ValueError:
        return redact(s)


def item(status, detail, evidence=None):
    return {"status": status, "detail": redact(detail),
            "evidence": evidence or {}}


def run_cmd(argv, env=None, timeout=10):
    """Run argv without a shell; return (rc, out, err, exc_note)."""
    try:
        proc = subprocess.run(
            argv, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, timeout=max(0.1, float(timeout)))
        return proc.returncode, proc.stdout, proc.stderr, None
    except FileNotFoundError:
        return None, "", "", "not-found: %s" % argv[0]
    except subprocess.TimeoutExpired:
        return None, "", "", "timeout after %ss" % timeout
    except OSError as exc:
        return None, "", "", "%s: %s" % (type(exc).__name__, exc)


def git_env(gitconfig):
    env = os.environ.copy()
    if gitconfig:
        env["GIT_CONFIG_GLOBAL"] = gitconfig
    env["GIT_CONFIG_NOSYSTEM"] = "1"
    env["GIT_TERMINAL_PROMPT"] = "0"
    for key in ("GIT_DIR", "GIT_WORK_TREE", "GIT_CONFIG_PARAMETERS",
                "GIT_CONFIG_COUNT"):
        env.pop(key, None)
    return env


def resolve_gitconfig(explicit):
    if explicit:
        return os.path.abspath(os.path.expanduser(explicit))
    env_path = os.environ.get("GIT_CONFIG_GLOBAL")
    if env_path:
        return os.path.abspath(os.path.expanduser(env_path))
    home = os.environ.get("HOME") or os.path.expanduser("~")
    xdg = os.environ.get("XDG_CONFIG_HOME") or os.path.join(home, ".config")
    for p in (os.path.join(home, ".gitconfig"),
              os.path.join(xdg, "git", "config")):
        if os.path.exists(p):
            return p
    return os.path.join(home, ".gitconfig")


def broker_git_prefix(broker_url):
    raw = (broker_url or "").strip()
    if not raw or any(ch.isspace() for ch in raw):
        return None
    try:
        u = urllib.parse.urlsplit(raw)
    except ValueError:
        return None
    if (u.scheme not in ("http", "https") or not u.hostname or u.username
            or u.password or u.query or u.fragment):
        return None
    return raw.rstrip("/") + BROKER_GIT_PATH


def _looks_like_broker_base(base):
    try:
        u = urllib.parse.urlsplit(base)
    except ValueError:
        return False
    if u.scheme not in ("http", "https") or not u.hostname:
        return False
    path = u.path.rstrip("/")
    return path.endswith(BROKER_GIT_PATH.rstrip("/"))


def check_git_rewrite(gitconfig, broker_url):
    if not os.path.exists(gitconfig):
        return item(FAIL, "gitconfig missing: %s (missing != 0/pass)" % gitconfig,
                    {"gitconfig": gitconfig, "exists": False})
    if not os.path.isfile(gitconfig):
        return item(FAIL, "gitconfig is not a regular file: %s" % gitconfig,
                    {"gitconfig": gitconfig})

    argv = ["git", "config", "--file", gitconfig, "--get-regexp",
            r"^url\..*\.insteadof$"]
    rc, out, err, exc = run_cmd(argv, env=git_env(gitconfig), timeout=8)
    if exc:
        if exc.startswith("not-found"):
            return item(UNKNOWN, "git executable not found; cannot read gitconfig",
                        {"gitconfig": gitconfig})
        return item(UNKNOWN, "git config could not be executed: %s" % exc,
                    {"gitconfig": gitconfig})
    if rc not in (0, 1):
        return item(FAIL, "gitconfig unreadable (git config rc=%s): %s" %
                    (rc, redact(err.strip()[:240])),
                    {"gitconfig": gitconfig})

    entries = []
    if rc == 0:
        for line in out.splitlines():
            if not line.strip():
                continue
            parts = line.split(None, 1)
            if len(parts) < 2:
                continue
            key, value = parts[0], parts[1].strip()
            if not key.lower().startswith("url."):
                continue
            if not key.lower().endswith(".insteadof"):
                continue
            base = key[len("url."):-len(".insteadof")]
            entries.append((base, value))

    https_entries = [(b, v) for b, v in entries if v == GITHUB_URL]

    if broker_url:
        expected = broker_git_prefix(broker_url)
        if not expected:
            return item(FAIL, "invalid broker URL (want http(s)://host/... without creds/query)",
                        {"broker_url": safe_url(broker_url)})
        norm = lambda s: s.rstrip("/")
        matched = [b for b, _ in https_entries if norm(b) == norm(expected)]
        conflicting = [b for b, _ in https_entries if norm(b) != norm(expected)]
        evidence = {
            "gitconfig": gitconfig,
            "expected_broker_prefix": safe_url(expected),
            "github_http_rewrites": len(https_entries),
            "rewrite_bases": sorted({safe_url(b) for b, _ in https_entries}),
        }
        if matched and not conflicting:
            return item(PASS,
                        "url.<broker>.insteadOf -> %s present in gitconfig" %
                        GITHUB_URL, evidence)
        if https_entries:
            return item(FAIL,
                        "wrong rewrite target for %s (expected broker prefix %s; found %s)" %
                        (GITHUB_URL, safe_url(expected),
                         ", ".join(sorted({safe_url(b) for b, _ in https_entries}))),
                        evidence)
        return item(FAIL,
                    "github insteadOf rewrite missing (0 entries for %s; missing != 0)" %
                    GITHUB_URL, evidence)

    # No broker URL configured: accept only an unambiguous rewrite whose base
    # itself carries the broker git entry path; never guess an arbitrary host.
    bases = sorted({b.rstrip("/") for b, _ in https_entries})
    candidates = [b for b in bases if _looks_like_broker_base(b)]
    evidence = {
        "gitconfig": gitconfig,
        "github_http_rewrites": len(https_entries),
        "rewrite_bases": [safe_url(b) for b in bases],
    }
    if not https_entries:
        return item(FAIL,
                    "github insteadOf rewrite missing (0 entries for %s; missing != 0)" %
                    GITHUB_URL, evidence)
    if len(bases) == 1 and len(candidates) == 1:
        return item(PASS,
                    "url.<broker>.insteadOf -> %s present in gitconfig (inferred broker prefix %s)" %
                    (GITHUB_URL, safe_url(candidates[0] + "/")), evidence)
    return item(FAIL,
                "rewrite target is not an unambiguous broker git prefix (need ...%s); found %s" %
                (BROKER_GIT_PATH,
                 ", ".join(safe_url(b) for b in bases)), evidence)


def _resolve_helper(value, env):
    raw = value.strip()
    if not raw:
        return False, "empty helper"
    if raw in ("store",):
        return False, "static store helper is not a capability helper"
    if raw.startswith("!"):
        try:
            tokens = shlex.split(raw[1:])
        except ValueError as exc:
            return False, "invalid shell helper: %s" % exc
        if not tokens:
            return False, "empty shell helper"
        idx = 0
        while idx < len(tokens) and re.match(r"^[A-Za-z_][A-Za-z0-9_]*=", tokens[idx]):
            idx += 1
        if idx >= len(tokens):
            return False, "shell helper has no command"
        prog = tokens[idx]
        if prog in ("exec", "command") and idx + 1 < len(tokens):
            prog = tokens[idx + 1]
        if "/" in prog or prog.startswith("~"):
            path = os.path.expanduser(prog)
            if os.path.isfile(path) and os.access(path, os.X_OK):
                return True, path
            return False, "helper executable missing or not executable: %s" % prog
        found = shutil.which(prog, path=env.get("PATH"))
        if found:
            return True, found
        return False, "helper command not found on PATH: %s" % prog
    if "/" in raw or raw.startswith("~"):
        path = os.path.expanduser(raw)
        if os.path.isfile(path) and os.access(path, os.X_OK):
            return True, path
        return False, "helper executable missing or not executable: %s" % raw
    for name in ("git-credential-" + raw, raw):
        found = shutil.which(name, path=env.get("PATH"))
        if found:
            return True, found
    return False, "helper executable not found: git-credential-%s" % raw


def check_cred_helper(gitconfig):
    if not os.path.exists(gitconfig):
        return item(FAIL, "gitconfig missing: %s (missing != 0/pass)" % gitconfig,
                    {"gitconfig": gitconfig, "exists": False})
    argv = ["git", "config", "--file", gitconfig, "--get-all",
            "credential.helper"]
    env = git_env(gitconfig)
    rc, out, err, exc = run_cmd(argv, env=env, timeout=8)
    if exc:
        if exc.startswith("not-found"):
            return item(UNKNOWN, "git executable not found; cannot read credential.helper")
        return item(UNKNOWN, "git config could not be executed: %s" % exc)
    if rc not in (0, 1):
        return item(FAIL, "credential.helper unreadable (git config rc=%s): %s" %
                    (rc, redact(err.strip()[:240])),
                    {"gitconfig": gitconfig})

    helpers = []
    if rc == 0:
        for line in out.splitlines():
            value = line.strip()
            if value == "":
                helpers = []
            else:
                helpers.append(value)
    if not helpers:
        return item(FAIL,
                    "credential.helper missing (0 configured helpers; missing != 0)",
                    {"gitconfig": gitconfig, "configured_helpers": 0})

    resolved = []
    for helper in helpers:
        ok, detail = _resolve_helper(helper, env)
        if not ok:
            return item(FAIL, "credential.helper not usable: %s (%s)" %
                        (redact(helper), redact(detail)),
                        {"gitconfig": gitconfig,
                         "configured_helpers": len(helpers)})
        resolved.append(detail)
    return item(PASS, "credential.helper configured and executable: %s" %
                ", ".join(redact(h) for h in helpers),
                {"gitconfig": gitconfig, "configured_helpers": len(helpers),
                 "resolved": [redact(p) for p in resolved]})


def check_ls_remote(gitconfig, repo, timeout, allow_scope_unknown=False):
    argv = ["git", "ls-remote", "--heads", repo]
    rc, out, err, exc = run_cmd(argv, env=git_env(gitconfig), timeout=timeout)
    evidence = {"repo": safe_url(repo)}
    if exc:
        if exc.startswith("not-found"):
            return item(UNKNOWN, "git executable not found; cannot run ls-remote",
                        evidence)
        return item(FAIL, "git ls-remote failed: %s" % exc, evidence)
    if rc != 0:
        raw = err.strip() or out.strip() or "no output"
        detail = redact(raw[:280])
        # The live capability plane is exact single-repo bound. A sibling repo
        # returning HTTP 401/403 means this probe's credential is not granted
        # that repo (expected until four exact leases are distributed); it is
        # UNKNOWN, not PASS and not a broken primary path.
        if allow_scope_unknown and rc == 128 and (
                "returned error: 403" in raw or "returned error: 401" in raw):
            evidence.update({"rc": rc, "http_status": 403 if "403" in raw else 401,
                             "scope_not_granted": True})
            return item(UNKNOWN,
                        "git ls-remote rc=%s: HTTP %s (repo scope not granted to this capability)" %
                        (rc, evidence["http_status"]), evidence)
        evidence["rc"] = rc
        return item(FAIL, "git ls-remote rc=%s: %s" % (rc, detail), evidence)
    refs = [ln for ln in out.splitlines() if ln.strip()]
    if not refs:
        return item(FAIL,
                    "git ls-remote succeeded but returned 0 refs (empty != 0/pass)",
                    evidence)
    names = []
    for line in refs:
        parts = line.split("\t", 1)
        if len(parts) == 2:
            names.append(parts[1])
    evidence.update({"ref_count": len(refs), "rc": 0,
                     "sample_ref": names[0] if names else redact(refs[0][:120])})
    return item(PASS, "git ls-remote --heads read %d refs (read-only)" % len(refs),
                evidence)


def check_ls_remote_repos(gitconfig, repos, timeout):
    """Read every repo; aggregate with any FAIL -> FAIL, else any UNKNOWN."""
    per_repo = []
    for idx, repo in enumerate(repos):
        one = check_ls_remote(
            gitconfig, repo, timeout,
            allow_scope_unknown=(len(repos) > 1 and idx > 0))
        ev = dict(one.get("evidence") or {})
        ev.update({"repo": safe_url(repo), "status": one["status"],
                   "detail": one["detail"]})
        per_repo.append(ev)
    statuses = [r["status"] for r in per_repo]
    evidence = {
        "repos": per_repo,
        "repo_count": len(per_repo),
        "pass_count": statuses.count(PASS),
        "unknown_count": statuses.count(UNKNOWN),
        "fail_count": statuses.count(FAIL),
    }
    verdicts = []
    for r in per_repo:
        short = re.sub(r"^https?://github\.com/stickland1101/", "", r["repo"])
        short = short[:-4] if short.endswith(".git") else short
        if r["status"] == PASS:
            tag = "%s refs=%s" % (r["status"], r.get("ref_count", "?"))
        elif r["status"] == UNKNOWN:
            tag = "%s scope/http=%s" % (
                r["status"], r.get("http_status", "not_granted"))
        else:
            tag = "%s rc=%s" % (r["status"], r.get("rc", "?"))
        verdicts.append("%s=%s" % (short, tag))
    detail = "%d repos: %s" % (len(per_repo), "; ".join(verdicts))
    if FAIL in statuses:
        return item(FAIL, detail, evidence)
    if UNKNOWN in statuses:
        return item(UNKNOWN, detail, evidence)
    return item(PASS, detail, evidence)


def _parse_utc(raw):
    text = (raw or "").strip()
    if not text:
        return None
    try:
        if text.endswith("Z"):
            text = text[:-1] + "+00:00"
        dt = datetime.datetime.fromisoformat(text)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=datetime.timezone.utc)
        return dt.timestamp()
    except (ValueError, OverflowError):
        return None


def _dispatch_ledger_evidence(path, trace, now):
    evidence = {"ledger": safe_url(path), "ledger_exists": os.path.exists(path)}
    if not os.path.isfile(path):
        evidence["reason"] = "ledger_missing"
        return UNKNOWN, "external dispatch ledger missing (%s); env alone is not spawn evidence" % safe_url(path), evidence
    try:
        size = os.path.getsize(path)
        if size > (8 << 20):
            evidence["reason"] = "ledger_too_large"
            return UNKNOWN, "dispatch ledger too large to inspect safely (%d bytes)" % size, evidence
        with open(path, "rb") as fh:
            data = fh.read()
    except OSError as exc:
        evidence["reason"] = "ledger_unreadable"
        return UNKNOWN, "dispatch ledger unreadable: %s" % type(exc).__name__, evidence
    entries = 0
    latest = None
    latest_trace_match = None
    for line in data.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            row = json.loads(line.decode("utf-8", "replace"))
        except (ValueError, UnicodeDecodeError):
            continue
        if not isinstance(row, dict) or row.get("kind") != "started":
            continue
        ts_ms = row.get("ts_ms")
        if not isinstance(ts_ms, (int, float)):
            continue
        entries += 1
        ts_s = ts_ms / 1000.0
        age_s = max(0.0, now - ts_s)
        if latest is None or ts_s > latest[1]:
            latest = (row, ts_s, age_s)
        if trace and row.get("trace") == trace and (
                latest_trace_match is None or ts_s > latest_trace_match[1]):
            latest_trace_match = (row, ts_s, age_s)
    evidence["started_entries"] = entries
    if latest is None:
        evidence["reason"] = "no_started_entry"
        return UNKNOWN, "dispatch ledger has no parseable started entry", evidence
    chosen = latest_trace_match or latest
    row, _ts_s, age_s = chosen
    evidence.update({
        "trace_match": bool(latest_trace_match),
        "dispatch_age_s": int(age_s),
        "dispatch_agent": redact(str(row.get("agent") or ""))[:32],
        "dispatch_external_id_len": len(str(row.get("external_id") or "")),
    })
    if age_s > DISPATCH_MAX_AGE_S:
        evidence["reason"] = "dispatch_stale"
        return UNKNOWN, "latest external dispatch started %ds ago (>%ds); spawn not fresh" % (
            int(age_s), DISPATCH_MAX_AGE_S), evidence
    return PASS, "external dispatch ledger started entry fresh (%ds ago, trace_match=%s)" % (
        int(age_s), "yes" if latest_trace_match else "no"), evidence


def check_spawn_evidence(now=None):
    now = time.time() if now is None else now
    present = []
    missing = []
    lengths = {}
    for k in CRED_KEYS:
        val = os.environ.get(k, "")
        if val:
            present.append(k)
            lengths[k] = len(val)
        else:
            missing.append(k)
    evidence = {
        "keys_present": len(present),
        "keys_required": len(CRED_KEYS),
        "missing_names": missing,
        "lengths": lengths,
    }
    if missing:
        return item(FAIL,
                    "seven-key credential env incomplete (%d/%d; missing=%s)" %
                    (len(present), len(CRED_KEYS), ",".join(missing)),
                    evidence)
    token = os.environ.get("BRIDGE_CRED_TOKEN", "")
    evidence["token_len"] = len(token)
    if not token.startswith("cbt_") or len(token) < 16:
        return item(FAIL,
                    "BRIDGE_CRED_TOKEN is not a cbt_ capability (len=%d)" % len(token),
                    evidence)
    exp = _parse_utc(os.environ.get("BRIDGE_CRED_EXPIRES"))
    max_exp = _parse_utc(os.environ.get("BRIDGE_CRED_MAX_EXPIRES"))
    if exp is None:
        return item(FAIL, "BRIDGE_CRED_EXPIRES is not parseable UTC/RFC3339",
                    evidence)
    if max_exp is None:
        return item(FAIL, "BRIDGE_CRED_MAX_EXPIRES is not parseable UTC/RFC3339",
                    evidence)
    remaining = int(exp - now)
    max_remaining = int(max_exp - now)
    evidence.update({"remaining_s": remaining, "max_remaining_s": max_remaining})
    if remaining <= 0:
        return item(FAIL, "capability expired (remaining_s=%d)" % remaining,
                    evidence)
    if max_remaining <= 0 or exp > max_exp + 1:
        return item(FAIL,
                    "capability expiry exceeds max expiry (remaining_s=%d, max_remaining_s=%d)" %
                    (remaining, max_remaining), evidence)
    ledger = (os.environ.get("BRIDGE_DISPATCH_LEDGER") or
              os.path.join(os.environ.get("HOME") or os.path.expanduser("~"),
                           ".local", "state", "bridge", "dispatches.jsonl"))
    trace = os.environ.get("BRIDGE_TRACE_ID", "")
    status, detail, ext_ev = _dispatch_ledger_evidence(ledger, trace, now)
    evidence["dispatch"] = ext_ev
    if status != PASS:
        return item(status, detail, evidence)
    return item(PASS,
                "7/7 credential keys valid (token shape ok, len=%d, remaining_s=%d); %s" %
                (len(token), remaining, detail), evidence)


def _transcript_latest(root):
    latest = None
    scanned = 0
    for dirpath, dirnames, filenames in os.walk(root):
        depth = os.path.relpath(dirpath, root).count(os.sep)
        if depth > 2:
            dirnames[:] = []
            continue
        dirnames[:] = [d for d in dirnames if not os.path.islink(os.path.join(dirpath, d))]
        for name in filenames:
            if not name.endswith(".jsonl"):
                continue
            path = os.path.join(dirpath, name)
            try:
                st = os.stat(path)
            except OSError:
                continue
            if not os.path.isfile(path) or os.path.islink(path):
                continue
            scanned += 1
            cand = (st.st_mtime_ns, st.st_size, path)
            if latest is None or cand[0] > latest[0]:
                latest = cand
    return latest, scanned


def check_transcript_growth(root, state_path, now=None):
    now = time.time() if now is None else now
    root = os.path.abspath(os.path.expanduser(root or ""))
    evidence = {"root": safe_url(root), "state": safe_url(state_path)}
    if not root or not os.path.isdir(root):
        return item(UNKNOWN,
                    "transcript root absent (%s); growth not observable" % safe_url(root),
                    evidence)
    latest, scanned = _transcript_latest(root)
    evidence["scanned_files"] = scanned
    if latest is None:
        return item(UNKNOWN, "no plain .jsonl transcript found under root", evidence)
    mtime_ns, size, path = latest
    age_s = max(0.0, now - mtime_ns / 1e9)
    evidence.update({
        "latest": os.path.basename(path),
        "size": size,
        "age_s": int(age_s),
    })
    prev = None
    if state_path and os.path.isfile(state_path):
        try:
            with open(state_path, "r", encoding="utf-8") as fh:
                prev = json.load(fh)
        except (OSError, ValueError):
            prev = None
    if state_path:
        snap = {"v": 1, "root": root, "latest": path, "size": size,
                "mtime_ns": mtime_ns, "ts": int(now)}
        try:
            parent = os.path.dirname(os.path.abspath(state_path))
            os.makedirs(parent, mode=0o700, exist_ok=True)
            fd, tmp = tempfile.mkstemp(prefix=".pathselfcheck-", dir=parent)
            with os.fdopen(fd, "w", encoding="utf-8") as fh:
                json.dump(snap, fh, sort_keys=True)
            os.replace(tmp, state_path)
        except OSError as exc:
            evidence["state_write_error"] = type(exc).__name__
    prev_size = prev.get("size") if isinstance(prev, dict) else None
    prev_latest = prev.get("latest") if isinstance(prev, dict) else None
    if not isinstance(prev_size, int) or not isinstance(prev_latest, str):
        return item(UNKNOWN,
                    "transcript baseline recorded (%d bytes); growth needs another run" % size,
                    evidence)
    if prev_latest == path and size > prev_size:
        delta = size - prev_size
        evidence["delta_bytes"] = delta
        return item(PASS,
                    "transcript grew +%d bytes since previous probe (%d -> %d)" %
                    (delta, prev_size, size), evidence)
    if prev_latest != path and size > 0:
        evidence["previous"] = os.path.basename(prev_latest)
        return item(UNKNOWN,
                    "new transcript file observed (%s); growth baseline reset" %
                    os.path.basename(path), evidence)
    evidence["delta_bytes"] = size - prev_size
    return item(UNKNOWN,
                "no transcript byte growth since previous probe (%d -> %d)" %
                (prev_size, size), evidence)


def notify_failure(cmd_str, report):
    """Invoke a lane_notify bridge on FAIL with a redacted P0 payload."""
    if not cmd_str:
        return {"status": UNKNOWN, "detail":
                "P0 notify command not configured (--p0-notify-cmd / "
                "PATH_SELFCHECK_P0_NOTIFY_CMD); failure not written to ledger"}
    try:
        argv = shlex.split(cmd_str)
    except ValueError as exc:
        return {"status": FAIL, "detail": "invalid p0 notify command: %s" % exc}
    if not argv:
        return {"status": FAIL, "detail": "empty p0 notify command"}
    payload = {
        "v": 1, "kind": "blocked", "priority": "P0",
        "marker": "PATH-SELFCHECK-V2-FAIL-P0",
        "overall": report.get("overall"),
        "classification": report.get("classification"),
        "classification_detail": report.get("classification_detail"),
        "run_host": report.get("host"),
        "timestamp": report.get("timestamp"),
        "trace": os.environ.get("BRIDGE_TRACE_ID", ""),
        "failed_checks": sorted(
            n for n, c in (report.get("checks") or {}).items()
            if c.get("status") == FAIL),
    }
    env = os.environ.copy()
    env["PATH_SELFCHECK_NOTIFY_KIND"] = "blocked"
    env["PATH_SELFCHECK_NOTIFY_PAYLOAD"] = json.dumps(
        payload, ensure_ascii=False, sort_keys=True)
    rc, out, err, exc = run_cmd(argv, env=env, timeout=10)
    if exc:
        return {"status": UNKNOWN, "detail": "p0 notify command could not run: %s" % exc}
    if rc == 0:
        return {"status": PASS, "rc": 0, "detail":
                "P0 blocked lane_notify bridge invoked (marker PATH-SELFCHECK-V2-FAIL-P0)"}
    return {"status": FAIL, "rc": rc,
            "detail": "P0 notify command rc=%s: %s" %
            (rc, redact((err.strip() or out.strip())[:200]))}


def check_lane_notify(cmd_str):
    if not cmd_str:
        return item(
            UNKNOWN,
            "lane_notify availability not inspectable by standalone shell probe "
            "(MCP tool registry is session-scoped); pass --lane-notify-cmd or "
            "PATH_SELFCHECK_LANE_NOTIFY_CMD to check. UNKNOWN != PASS",
            {"probe_configured": False})
    try:
        argv = shlex.split(cmd_str)
    except ValueError as exc:
        return item(FAIL, "invalid lane_notify probe command: %s" % exc,
                    {"probe_configured": True})
    if not argv:
        return item(FAIL, "empty lane_notify probe command",
                    {"probe_configured": True})
    rc, out, err, exc = run_cmd(argv, env=os.environ.copy(), timeout=5)
    evidence = {"probe_configured": True, "probe_command": redact(cmd_str)}
    if exc:
        return item(UNKNOWN, "lane_notify probe could not run: %s" % exc,
                    evidence)
    if rc == 0:
        return item(PASS, "lane_notify probe command passed", evidence)
    return item(FAIL, "lane_notify probe command rc=%s: %s" %
                (rc, redact((err.strip() or out.strip())[:200])), evidence)


def probe_model(url, timeout):
    req = urllib.request.Request(
        url, method="GET", headers={"User-Agent": "bridge-path-selfcheck/1"})
    evidence = {"url": safe_url(url)}
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            code = getattr(resp, "status", None) or resp.getcode()
            evidence["http_status"] = code
            if 200 <= int(code) < 400:
                return item(PASS, "model endpoint HTTP %s" % code, evidence), False
            return item(FAIL, "model endpoint HTTP %s" % code, evidence), False
    except urllib.error.HTTPError as exc:
        code = exc.code
        evidence["http_status"] = code
        evidence["failure_kind"] = "http_%s" % code
        if code == 503:
            evidence["model_503"] = True
            return item(
                FAIL,
                "model endpoint returned HTTP 503 (upstream model overload; "
                "not a broken git path)", evidence), True
        return item(FAIL, "model endpoint returned HTTP %s" % code,
                    evidence), False
    except Exception as exc:
        evidence["failure_kind"] = "unreachable"
        return item(FAIL, "model endpoint unreachable: %s: %s" %
                    (type(exc).__name__, redact(str(exc))), evidence), False


def classify(checks, model_503):
    path_names = ("git_rewrite", "cred_helper", "spawn_evidence", "ls_remote")
    path_failed = [n for n in path_names if checks[n]["status"] == FAIL]
    path_unknown = [n for n in path_names if checks[n]["status"] == UNKNOWN]
    if path_failed:
        path_cls = "path_broken"
        detail = "git path failure: " + ",".join(path_failed)
    elif path_unknown:
        path_cls = "unknown"
        detail = "git path unknown: " + ",".join(path_unknown)
    else:
        path_cls = "ok"
        detail = "git rewrite/helper/spawn-evidence/ls-remote all PASS"

    if path_failed:
        return "path_broken", path_cls, detail
    model = checks.get("model")
    if model and model["status"] == FAIL:
        if model_503 or model["evidence"].get("http_status") == 503:
            return "model_503", path_cls, "git path ok; model upstream HTTP 503"
        return "model_unreachable", path_cls, "git path ok; model endpoint failure"
    other_failed = [n for n, c in checks.items()
                    if c["status"] == FAIL and n not in path_names + ("model",)]
    if other_failed:
        return "probe_failed", path_cls, "non-git probe failure: " + ",".join(other_failed)
    unknown = [n for n, c in checks.items() if c["status"] == UNKNOWN]
    if path_unknown:
        return "unknown", path_cls, detail
    if unknown:
        return "unknown", path_cls, "unknown checks: " + ",".join(unknown)
    return "ok", path_cls, detail


def build_report(args):
    gitconfig = resolve_gitconfig(args.gitconfig)
    broker_url = args.broker_url or os.environ.get("BRIDGE_CRED_URL") or ""
    lane_notify_cmd = (args.lane_notify_cmd
                       or os.environ.get("PATH_SELFCHECK_LANE_NOTIFY_CMD") or "")
    p0_notify_cmd = (getattr(args, "p0_notify_cmd", "")
                     or os.environ.get("PATH_SELFCHECK_P0_NOTIFY_CMD") or "")
    model_url = args.model_url or os.environ.get("PATH_SELFCHECK_MODEL_URL") or ""
    timeout = args.timeout
    raw_repos = getattr(args, "repo", None)
    if not raw_repos:
        repos = list(DEFAULT_REPOS)
    elif isinstance(raw_repos, str):
        repos = [raw_repos]
    else:
        repos = list(raw_repos)
    home = os.environ.get("HOME") or os.path.expanduser("~")
    transcript_root = (getattr(args, "transcript_root", "")
                       or os.environ.get("PATH_SELFCHECK_TRANSCRIPT_ROOT")
                       or os.path.join(home, ".local", "share", "codeg",
                                       "acp-transcripts"))
    transcript_state = (getattr(args, "transcript_state", "")
                        or os.environ.get("PATH_SELFCHECK_TRANSCRIPT_STATE")
                        or os.path.join(home, ".local", "state", "bridge",
                                        "path-selfcheck-transcript.json"))

    checks = {
        "git_rewrite": check_git_rewrite(gitconfig, broker_url),
        "cred_helper": check_cred_helper(gitconfig),
        "spawn_evidence": check_spawn_evidence(),
        "ls_remote": check_ls_remote_repos(gitconfig, repos, timeout),
        "transcript_growth": check_transcript_growth(transcript_root,
                                                     transcript_state),
        "lane_notify": check_lane_notify(lane_notify_cmd),
    }
    model_503 = False
    if model_url:
        checks["model"], model_503 = probe_model(model_url, timeout)

    statuses = [c["status"] for c in checks.values()]
    if FAIL in statuses:
        overall = FAIL
    elif UNKNOWN in statuses:
        overall = UNKNOWN
    else:
        overall = PASS
    classification, path_cls, cls_detail = classify(checks, model_503)
    report = {
        "schema": SCHEMA,
        "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "host": socket.gethostname(),
        "overall": overall,
        "classification": classification,
        "classification_detail": cls_detail,
        "path_classification": path_cls,
        "model_503": bool(model_503),
        "gitconfig": gitconfig,
        "repo": safe_url(repos[0]) if len(repos) == 1 else "%d repos" % len(repos),
        "repos": [safe_url(r) for r in repos],
        "checks": checks,
    }
    if overall == FAIL:
        report["p0_notify"] = notify_failure(p0_notify_cmd, report)
    return report


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Lightweight read-only G-path self-check probe")
    parser.add_argument("--json", action="store_true",
                        help="accepted for compatibility (output is always JSON)")
    parser.add_argument("--gitconfig", default="",
                        help="gitconfig file to read (default: global gitconfig)")
    parser.add_argument("--broker-url", default="",
                        help="expected broker base URL (default: $BRIDGE_CRED_URL)")
    parser.add_argument("--repo", action="append", default=None,
                        help="target repo URL for read-only ls-remote (repeatable; "
                             "default: four G-path repos)")
    parser.add_argument("--timeout", type=float, default=15.0,
                        help="ls-remote/model timeout seconds")
    parser.add_argument("--lane-notify-cmd", default="",
                        help="optional command that exits 0 iff lane_notify is usable")
    parser.add_argument("--p0-notify-cmd", default="",
                        help="lane_notify bridge invoked with blocked/P0 payload on FAIL")
    parser.add_argument("--transcript-root", default="",
                        help="transcript root (default: $HOME/.local/share/codeg/acp-transcripts)")
    parser.add_argument("--transcript-state", default="",
                        help="probe-local growth snapshot JSON path")
    parser.add_argument("--model-url", default="",
                        help="optional model endpoint URL to distinguish 503 from path break")
    args = parser.parse_args(argv)
    report = build_report(args)
    print(json.dumps(report, ensure_ascii=False, indent=2, sort_keys=True))
    return {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}[report["overall"]]


if __name__ == "__main__":
    sys.exit(main())
