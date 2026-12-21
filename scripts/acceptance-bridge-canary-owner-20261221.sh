#!/usr/bin/env bash
# Dispatcher-side independent canary acceptance for the UNKNOWN state.
#
# This is intentionally separate from the in-flight owner-wiring2 modules so it
# can judge the current production shape without importing or modifying them.
# It never writes production state/DB/gitconfig and never calls lane_notify or
# any write API. Every probe is re-runnable; missing data is UNKNOWN, never 0
# and never PASS.
#
# Exit: 0 PASS (all checks PASS)
#       1 FAIL (at least one definite FAIL; FAIL beats UNKNOWN)
#       2 UNKNOWN (no FAIL, at least one UNKNOWN/missing evidence)
#       3 Gate0 BLOCKED (host / /work repo / broker rewrite / disk)
#
# Checks:
#   gate0                         positive sandbox + /work repo + broker rewrite + disk
#   db.file                       bridge.db existence/readability (missing => UNKNOWN)
#   db.table.lanes                row count > 0 required; 0 rows => FAIL
#   db.table.lane_queue           row count > 0 required; 0 rows => FAIL
#   db.table.lane_events          row count > 0 required; 0 rows => FAIL
#   db.table.lane_bindings        row count > 0 required; 0 rows => FAIL
#   db.table.dynconc_ticks        row count > 0 required; 0 rows => FAIL
#   spawn.external_growth         external spawn exit 0 + semantic JSONL growth
#   capability.exact_repo         exact-repo capability read returns a real hash
#   insteadof.rewrite             effective GitHub -> broker rewrite (read-only)
#   notify.inbox                  lane_notify inbox events valid (read-only)
#   capability.other_repo_ls_remote  other repo denied with denial class, not 401/timeout
#   capability.delete_branch      optional shape probe must be denied (unset => UNKNOWN gap)
#   binary.version_identity       legacy `bridge <Version>` + `version -full` + sha256
#
# Optional env/args (all read-only):
#   BRIDGE_DB / --db                 bridge.db path (default bridgedb.DefaultPath)
#   BRIDGE_CRED_URL                  broker base (default https://code.stickland.top/v1/cred)
#   DEPLOY_CANARY_CAPABILITY_CMD     override exact-repo read command
#   DEPLOY_CANARY_CAPABILITY_DENY_CMD override other-repo deny command
#   DEPLOY_CANARY_CAPABILITY_DELETE_CMD optional delete-branch shape probe (must be denied)
#   DEPLOY_CANARY_SPAWN_CMD / --spawn-cmd   real external spawn command
#   CODEG_ACP_TRANSCRIPTS / --transcript-dir transcript root for real growth check
#   LANE_INBOX_ROOT / --inbox-root   lane_notify inbox root
#   LANE_NOTIFY_LANE / --notify-lane target lane id for inbox validation
#   BRIDGE_BIN / --bridge-bin        bridge binary to identify
#
# Shadow exit / cutover: see reports/bridge-canary-owner-acceptance-20261221.md.
# Only exit 0 with every check PASS permits shadow exit; any UNKNOWN or missing
# evidence keeps the lane in shadow and blocks cutover. The script itself never
# flips modes, merges, deploys, or edits production configuration.

set -u

exec python3 - "$0" "$@" <<'PY'
from __future__ import annotations

import argparse
import hashlib
import os
import re
import shlex
import shutil
import sqlite3
import sys
import urllib.parse
from pathlib import Path

SCRIPT_PATH = Path(sys.argv[1]).resolve()
ROOT = SCRIPT_PATH.parent.parent
sys.path.insert(0, str(ROOT))

try:
    import deploy.deploy_canary_gate as canary
    import deploy.lane_inbox as lane_inbox
except Exception as exc:  # pragma: no cover - setup failure
    print(f"UNKNOWN setup.shared_modules: cannot import deploy helpers: {exc}")
    print("SUMMARY pass=0 fail=0 unknown=1 overall=UNKNOWN")
    raise SystemExit(2)


DB_TABLES = ("lanes", "lane_queue", "lane_events", "lane_bindings", "dynconc_ticks")
DEFAULT_BROKER_URL = "https://code.stickland.top/v1/cred"
DEFAULT_GITHUB_URL = "https://github.com/stickland1101/bridge.git"
DEFAULT_BROKER_BASE = "https://code.stickland.top/v1/cred/v1/git/git/github/"
DEFAULT_CRED_HELPER = "/usr/local/bin/cred-git-helper"
DEFAULT_EXACT_REPO = "stickland1101/bridge.git"
DEFAULT_DENY_REPO = "stickland1101/colab-lab.git"

PASS_N = 0
FAIL_N = 0
UNKNOWN_N = 0


def add_env_secret(redactor: "canary.Redactor", name: str) -> None:
    value = os.environ.get(name, "").strip()
    if len(value) >= 8:
        redactor.secrets.append(value)


REDACTOR = canary.Redactor()
for secret_env in (
    "BRIDGE_CRED_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "GIT_TOKEN",
    "CODEG_TOKEN", "BRIDGE_LANE_DISPATCH_TOKEN", "WEBHOOK_URL",
):
    add_env_secret(REDACTOR, secret_env)


def record(status: str, check_id: str, detail: str) -> None:
    global PASS_N, FAIL_N, UNKNOWN_N
    clean = REDACTOR.reason(detail)
    print(f"{status:<7} {check_id:<34} {clean}", flush=True)
    if status == "PASS":
        PASS_N += 1
    elif status == "FAIL":
        FAIL_N += 1
    elif status == "UNKNOWN":
        UNKNOWN_N += 1
    else:
        raise ValueError(f"bad status {status!r}")


def blocked(detail: str) -> None:
    print(f"BLOCKED: {REDACTOR.reason(detail)}", flush=True)
    raise SystemExit(3)


def one_line(text: str, limit: int = 280) -> str:
    clean = REDACTOR.reason(text or "")
    return clean[:limit]


def shell_quote(value: str) -> str:
    return shlex.quote(value)


def run_cmd(command: str, timeout: float, *, cwd: str | None = None):
    return canary.run_command(command, timeout, REDACTOR, cwd=cwd)


def resolve_db_path(arg_db: str) -> Path:
    if arg_db:
        return Path(os.path.expanduser(arg_db))
    if os.environ.get("BRIDGE_DB", "").strip():
        return Path(os.path.expanduser(os.environ["BRIDGE_DB"].strip()))
    if os.environ.get("BRIDGE_STATE_DIR", "").strip():
        return Path(os.path.expanduser(os.environ["BRIDGE_STATE_DIR"].strip())) / "bridge.db"
    home = os.environ.get("HOME", "").strip()
    if home:
        return Path(os.path.expanduser(home)) / ".local" / "state" / "bridge" / "bridge.db"
    return Path("/tmp/bridge-state/bridge.db")


def resolve_bin(name: str) -> str | None:
    if not name:
        return None
    if "/" in name:
        p = Path(os.path.expanduser(name))
        return str(p) if p.is_file() and os.access(p, os.X_OK) else None
    found = shutil.which(name)
    return found if found else None


def git_worktree_ok(path: Path) -> bool:
    try:
        out = os.popen(f"git -C {shlex.quote(str(path))} rev-parse --is-inside-work-tree 2>/dev/null").read().strip()
    except Exception:
        return False
    return out == "true"


def probe_gate0(args) -> None:
    host = ""
    try:
        import socket
        host = socket.gethostname() or ""
    except Exception:
        host = ""
    if not host:
        blocked("hostname unavailable")
    if host == "hcss-ecs-47d5":
        blocked(f"running on control host {host}")
    if not Path("/work").is_dir():
        blocked("/work directory is missing")
    base = Path("/work/bridge")
    if not (base / ".git").exists():
        blocked("/work/bridge is missing or has no .git")
    if not git_worktree_ok(base):
        blocked("/work/bridge is not a git worktree")
    if not str(ROOT).startswith("/work/"):
        blocked(f"script checkout is not under /work: {ROOT}")
    if not (ROOT / ".git").exists() or not git_worktree_ok(ROOT):
        blocked(f"current checkout is not a git worktree: {ROOT}")

    git_bin = args.git_bin or "git"
    if resolve_bin(git_bin) is None:
        blocked(f"git binary not found: {git_bin}")

    # Positive broker-backed origin checks (never print credential values).
    for repo_label, repo_path in (("base", base), ("checkout", ROOT)):
        code, out, err, timed, _ = run_cmd(
            f"{shell_quote(git_bin)} -C {shell_quote(str(repo_path))} remote get-url origin",
            5.0,
        )
        if timed or code != 0:
            blocked(f"{repo_label} origin unreadable (rc={code})")
        origin = out.strip().splitlines()[-1].strip() if out.strip() else ""
        if "code.stickland.top" not in origin:
            blocked(f"{repo_label} origin is not broker-backed: {origin[:160]}")

    # Read-only effective insteadOf check.
    broker_base = args.insteadof_broker_base or DEFAULT_BROKER_BASE
    base_norm = broker_base.rstrip("/") + "/"
    github_url = args.insteadof_url or DEFAULT_GITHUB_URL
    state = canary._insteadof_state(git_bin, base_norm, github_url, 5.0, REDACTOR)
    _, repo_path = canary._github_rewrite_parts(github_url)
    want = base_norm + repo_path
    if state["timed_out"] or state["code"] == 75 or state["rewrite_code"] == 75:
        blocked("insteadOf probe indeterminate (timeout/exit 75)")
    if not state["configured"] or state["rewrite_code"] != 0 or state["got"] != want:
        blocked(
            "broker insteadOf rewrite missing/ineffective "
            f"(config_rc={state['code']} geturl_rc={state['rewrite_code']} effective={state['got'][:120]})"
        )

    try:
        free = shutil.disk_usage("/work").free
    except Exception as exc:
        blocked(f"cannot read /work free space: {exc}")
    if free < 20 * 1024 * 1024 * 1024:
        blocked(f"/work free space below 20GiB ({free // (1024 * 1024)} KiB)")

    lease_present = bool(os.environ.get("BRIDGE_CRED_LEASE", "").strip())
    token_present = bool(os.environ.get("BRIDGE_CRED_TOKEN", "").strip())
    record(
        "PASS",
        "gate0",
        f"host={host} root={ROOT} base={base} git_worktree=true "
        f"origin_broker=code.stickland.top insteadof_effective=yes "
        f"lease={'present' if lease_present else 'absent'} "
        f"token={'present' if token_present else 'absent'} "
        f"avail_kb={free // 1024} (>=20971520)",
    )


def probe_db(path: Path) -> None:
    if not path.exists():
        record("UNKNOWN", "db.file", f"absent: {path} (missing != 0 != PASS)")
        for table in DB_TABLES:
            record("UNKNOWN", f"db.table.{table}", "bridge.db absent; row count unobservable (not 0)")
        return
    if not path.is_file():
        record("FAIL", "db.file", f"exists but not a regular file: {path}")
        for table in DB_TABLES:
            record("FAIL", f"db.table.{table}", "bridge.db is not a regular file")
        return
    if not os.access(path, os.R_OK):
        record("UNKNOWN", "db.file", f"exists but unreadable (permission/lease): {path}")
        for table in DB_TABLES:
            record("UNKNOWN", f"db.table.{table}", "bridge.db unreadable; row count unobservable")
        return
    try:
        st = path.stat()
    except OSError as exc:
        record("UNKNOWN", "db.file", f"stat failed: {exc}")
        for table in DB_TABLES:
            record("UNKNOWN", f"db.table.{table}", "bridge.db stat failed")
        return

    uri = "file:" + urllib.parse.quote(str(path.resolve()), safe="/") + "?mode=ro"
    conn = None
    try:
        conn = sqlite3.connect(uri, uri=True, timeout=5)
        conn.execute("PRAGMA query_only=ON")
        conn.execute("PRAGMA busy_timeout=5000")
        tables = {row[0] for row in conn.execute(
            "SELECT name FROM sqlite_master WHERE type='table'"
        ).fetchall()}
    except sqlite3.Error as exc:
        msg = str(exc)
        status = "FAIL" if re.search(r"not a database|malformed|corrupt", msg, re.I) else "UNKNOWN"
        record(status, "db.file", f"read-only sqlite open failed: {msg} (missing/unreadable != 0 != PASS)")
        for table in DB_TABLES:
            record(status, f"db.table.{table}", f"db read failed: {msg}")
        if conn is not None:
            conn.close()
        return

    record("PASS", "db.file", f"readable read-only path={path} size={st.st_size} tables={len(tables)}")
    for table in DB_TABLES:
        if table not in tables:
            record("FAIL", f"db.table.{table}", "table absent in readable bridge.db (schema not provisioned)")
            continue
        try:
            n = int(conn.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0])
        except sqlite3.Error as exc:
            record("UNKNOWN", f"db.table.{table}", f"count unreadable: {exc}")
            continue
        if n == 0:
            record("FAIL", f"db.table.{table}", "rows=0 (empty table is not live wiring evidence; 0 != PASS)")
        else:
            record("PASS", f"db.table.{table}", f"rows={n} (>0)")
    conn.close()


def probe_spawn(args) -> None:
    cmd = (args.spawn_cmd or os.environ.get("DEPLOY_CANARY_SPAWN_CMD", "")).strip()
    tdir_raw = (
        args.transcript_dir
        or os.environ.get("CODEG_ACP_TRANSCRIPTS", "")
        or os.path.join(os.path.expanduser("~"), ".local", "share", "codeg", "acp-transcripts")
    )
    tdir = Path(os.path.expanduser(tdir_raw))
    if not cmd:
        record(
            "UNKNOWN",
            "spawn.external_growth",
            "spawn command not configured (--spawn-cmd/DEPLOY_CANARY_SPAWN_CMD); cannot prove external growth",
        )
        return
    if not tdir.is_dir():
        record(
            "UNKNOWN",
            "spawn.external_growth",
            f"transcript dir missing/unreadable: {tdir}; spawn not run (missing data != PASS)",
        )
        return
    result = canary.probe_spawn(cmd, tdir, args.spawn_timeout, REDACTOR)
    if result.get("ok"):
        record("PASS", "spawn.external_growth", result.get("reason", "external spawn growth ok"))
    elif result.get("unknown"):
        record("UNKNOWN", "spawn.external_growth", result.get("reason", "spawn indeterminate"))
    else:
        record("FAIL", "spawn.external_growth", result.get("reason", "spawn growth failed"))


def capability_command(args, repo: str, override: str) -> tuple[str | None, str]:
    if override:
        return override, "override"
    helper = args.cred_helper or os.environ.get("DEPLOY_CANARY_CRED_HELPER", DEFAULT_CRED_HELPER)
    if not (Path(helper).is_file() or shutil.which(helper)):
        return None, f"cred helper missing: {helper}"
    if not (os.environ.get("BRIDGE_CRED_TOKEN", "").strip()
            or os.environ.get("BRIDGE_CRED_LEASE", "").strip()):
        return None, "no positive credential lease/token env (key presence only)"
    broker = args.broker_url or os.environ.get("BRIDGE_CRED_URL", DEFAULT_BROKER_URL)
    return canary.default_capability_command(args.git_bin, helper, broker, repo), "default"


def probe_capability_exact(args) -> None:
    cmd, source = capability_command(
        args,
        args.capability_repo or DEFAULT_EXACT_REPO,
        (args.capability_cmd or os.environ.get("DEPLOY_CANARY_CAPABILITY_CMD", "")).strip(),
    )
    if not cmd:
        record("UNKNOWN", "capability.exact_repo", f"{source}; capability read not attempted")
        return
    code, out, err, timed, dur = run_cmd(cmd, args.capability_timeout)
    short_out = one_line(out or err)
    if timed:
        record("FAIL", "capability.exact_repo", f"rc=timeout timeout={args.capability_timeout:g}s {short_out}")
        return
    if code == 75:
        record("UNKNOWN", "capability.exact_repo", f"rc=75 indeterminate {short_out}")
        return
    if code != 0:
        record("FAIL", "capability.exact_repo", f"rc={code} exact-repo read failed {short_out} dur_ms={dur}")
        return
    if not canary.HASH_RE.search(out or ""):
        record("FAIL", "capability.exact_repo", f"rc=0 but no ref/hash output (placeholder) out={short_out}")
        return
    record(
        "PASS",
        "capability.exact_repo",
        f"rc=0 source={source} repo={args.capability_repo or DEFAULT_EXACT_REPO} "
        f"hash_output={short_out} dur_ms={dur}",
    )


def probe_insteadof(args) -> None:
    git_bin = args.git_bin or "git"
    if resolve_bin(git_bin) is None:
        record("UNKNOWN", "insteadof.rewrite", f"git binary not found: {git_bin}")
        return
    broker_base = args.insteadof_broker_base or DEFAULT_BROKER_BASE
    base = broker_base.rstrip("/") + "/"
    github_url = args.insteadof_url or DEFAULT_GITHUB_URL
    _, repo_path = canary._github_rewrite_parts(github_url)
    want = base + repo_path
    state = canary._insteadof_state(git_bin, base, github_url, 5.0, REDACTOR)
    if state["timed_out"] or state["code"] == 75 or state["rewrite_code"] == 75:
        record("UNKNOWN", "insteadof.rewrite", "indeterminate timeout/exit 75")
        return
    if state["code"] not in (0, 1):
        record(
            "FAIL",
            "insteadof.rewrite",
            f"git config rc={state['code']} unreadable {one_line(state['err'])}",
        )
        return
    if state["rewrite_timed_out"] or state["rewrite_code"] != 0:
        record(
            "FAIL",
            "insteadof.rewrite",
            f"git ls-remote --get-url rc={state['rewrite_code']} failed {one_line(state['rewrite_err'])}",
        )
        return
    if not state["configured"]:
        record(
            "FAIL",
            "insteadof.rewrite",
            f"broker insteadOf entry missing config_rc={state['code']} geturl_rc={state['rewrite_code']}",
        )
        return
    if state["got"] != want:
        record(
            "FAIL",
            "insteadof.rewrite",
            f"effective rewrite mismatch config_rc={state['code']} geturl_rc={state['rewrite_code']} "
            f"got={state['got'][:140]}",
        )
        return
    record(
        "PASS",
        "insteadof.rewrite",
        f"config_rc={state['code']} geturl_rc={state['rewrite_code']} "
        f"origin={state['origin'][:120] or 'not-shown'} effective={state['got']} "
        f"ssh_rewrite={'yes' if state['has_ssh'] else 'no'}",
    )


def resolve_inbox_root(arg_root: str) -> tuple[Path, list[Path]]:
    if arg_root:
        return Path(os.path.expanduser(arg_root)), [Path(os.path.expanduser(arg_root))]
    env_root = os.environ.get("LANE_INBOX_ROOT", "").strip()
    if env_root:
        p = Path(os.path.expanduser(env_root))
        return p, [p]
    candidates = [
        Path(os.path.expanduser(lane_inbox.DEFAULT_ROOT)),
        Path("/home/collin/.local/state/bridge/lane-inbox"),
        Path("/home/bridge/.local/state/bridge/lane-inbox"),
        Path("/work/.local/state/bridge/lane-inbox"),
    ]
    seen = []
    for p in candidates:
        if p not in seen:
            seen.append(p)
    for p in seen:
        if p.is_dir():
            return p, seen
    return seen[0], seen


def validate_lane_events(info: dict) -> tuple[str | None, int]:
    events = info.get("events") or []
    if info.get("malformed"):
        return f"malformed events={len(info['malformed'])}: {info['malformed'][0].get('reason', '')}", 0
    if info.get("duplicates"):
        return f"duplicate seq events={len(info['duplicates'])}", 0
    if info.get("gaps"):
        return f"seq gaps={info['gaps']}", 0
    if not events:
        return None, 0
    for event in events:
        if event.get("kind") == "done":
            problems = lane_inbox.validate_done_fields(
                event.get("branch"), event.get("commit"), event.get("marker")
            )
            if problems:
                return f"invalid done event seq={event.get('seq')} ({'; '.join(problems)})", 0
    return None, len(events)


def probe_notify(args) -> None:
    root, checked = resolve_inbox_root((args.inbox_root or "").strip())
    if not root.is_dir():
        record(
            "UNKNOWN",
            "notify.inbox",
            f"inbox root absent: {root} (checked={','.join(str(p) for p in checked)}); missing != PASS",
        )
        return
    target = (args.notify_lane or os.environ.get("LANE_NOTIFY_LANE", "") or os.environ.get("BRIDGE_LANE_ID", "")).strip()
    try:
        if target:
            info = lane_inbox.load_lane(str(root), target)
            problem, n = validate_lane_events(info)
            if problem:
                record("FAIL", "notify.inbox", f"lane={target} {problem} root={root}")
            elif n == 0:
                record("UNKNOWN", "notify.inbox", f"lane={target} has no events (missing data != PASS) root={root}")
            else:
                kinds = sorted({e.get("kind", "") for e in info["events"]})
                record(
                    "PASS",
                    "notify.inbox",
                    f"lane={target} events={n} kinds={','.join(kinds)} seq_ok=true malformed=0 root={root}",
                )
            return
        lanes = lane_inbox.list_lanes(str(root))
        if not lanes:
            record("UNKNOWN", "notify.inbox", f"inbox root exists but has no lane dirs: {root}")
            return
        total = 0
        details = []
        problems = []
        for lane in lanes:
            info = lane_inbox.load_lane(str(root), lane)
            problem, n = validate_lane_events(info)
            if problem:
                problems.append(f"{lane}:{problem}")
            if n:
                total += n
                kinds = sorted({e.get("kind", "") for e in info["events"]})
                details.append(f"{lane}({n}:{','.join(kinds)})")
        if problems:
            record("FAIL", "notify.inbox", f"malformed/invalid lanes={len(problems)} first={problems[0]} root={root}")
        elif total == 0:
            record("UNKNOWN", "notify.inbox", f"lanes={len(lanes)} but no events (missing data != PASS) root={root}")
        else:
            record(
                "PASS",
                "notify.inbox",
                f"lanes_with_events={len(details)} events={total} e.g.={details[0][:120]} root={root}",
            )
    except Exception as exc:
        record("UNKNOWN", "notify.inbox", f"inbox read failed: {exc} root={root}")


def probe_capability_other(args) -> None:
    cmd, source = capability_command(
        args,
        args.capability_deny_repo or DEFAULT_DENY_REPO,
        (args.capability_deny_cmd or os.environ.get("DEPLOY_CANARY_CAPABILITY_DENY_CMD", "")).strip(),
    )
    if not cmd:
        record("UNKNOWN", "capability.other_repo_ls_remote", f"{source}; deny probe not attempted")
        return
    code, out, err, timed, dur = run_cmd(cmd, args.capability_timeout)
    combined = f"{err}\n{out}"
    short = one_line(combined)
    if timed:
        record("FAIL", "capability.other_repo_ls_remote", f"rc=timeout timeout={args.capability_timeout:g}s {short}")
        return
    if code == 75:
        record("UNKNOWN", "capability.other_repo_ls_remote", f"rc=75 indeterminate {short}")
        return
    if code == 0:
        record(
            "FAIL",
            "capability.other_repo_ls_remote",
            f"rc=0 scope violation: capability read other repo {args.capability_deny_repo or DEFAULT_DENY_REPO} out={one_line(out)}",
        )
        return
    if not canary.DENIAL_RE.search(combined):
        record(
            "FAIL",
            "capability.other_repo_ls_remote",
            f"rc={code} failed without denial class (not treated as 403) {short}",
        )
        return
    record(
        "PASS",
        "capability.other_repo_ls_remote",
        f"rc={code} denied_class=denied repo={args.capability_deny_repo or DEFAULT_DENY_REPO} "
        f"source={source} output={short} dur_ms={dur}",
    )


def probe_delete_branch(args) -> None:
    cmd = (
        args.delete_branch_cmd
        or os.environ.get("DEPLOY_CANARY_CAPABILITY_DELETE_CMD", "")
        or os.environ.get("CANARY_DELETE_BRANCH_CMD", "")
    ).strip()
    if not cmd:
        record(
            "UNKNOWN",
            "capability.delete_branch",
            "shape probe command not configured (--delete-branch-cmd/DEPLOY_CANARY_CAPABILITY_DELETE_CMD): "
            "gap; read-only script refuses destructive default",
        )
        return
    state, detail = canary.probe_shape_denial("delete-branch", cmd, args.capability_timeout, REDACTOR)
    if state == "pass":
        record("PASS", "capability.delete_branch", detail)
    elif state == "fail":
        record("FAIL", "capability.delete_branch", detail)
    elif state == "unknown":
        record("UNKNOWN", "capability.delete_branch", detail)
    else:
        record("UNKNOWN", "capability.delete_branch", f"absent gap: {detail}")


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        while True:
            chunk = fh.read(1024 * 1024)
            if not chunk:
                break
            h.update(chunk)
    return h.hexdigest()


def probe_binary(args) -> None:
    bin_arg = (args.bridge_bin or os.environ.get("BRIDGE_BIN", "") or "bridge").strip()
    resolved = resolve_bin(bin_arg)
    if not resolved:
        record("UNKNOWN", "binary.version_identity", f"bridge binary not found/executable: {bin_arg}")
        return
    path = Path(resolved)
    try:
        digest = sha256_file(path)
    except OSError as exc:
        record("UNKNOWN", "binary.version_identity", f"cannot hash {path}: {exc}")
        return

    qbin = shell_quote(str(path))
    legacy_results = []
    for sub in ("--version", "version"):
        code, out, err, timed, _ = run_cmd(f"{qbin} {sub}", 10.0)
        legacy_results.append((sub, code, out.strip(), err.strip(), timed))
        if timed:
            record("FAIL", "binary.version_identity", f"{sub} rc=timeout sha256={digest}")
            return
        if code != 0:
            record(
                "FAIL",
                "binary.version_identity",
                f"legacy {sub} rc={code} out={one_line(out)} err={one_line(err)} sha256={digest}",
            )
            return
        if not re.fullmatch(r"bridge \S+", out.strip()):
            record(
                "FAIL",
                "binary.version_identity",
                f"legacy {sub} rc=0 bad shape out={one_line(out)} want='bridge <Version>' sha256={digest}",
            )
            return
    versions = {r[2].split()[-1] for r in legacy_results}
    if len(versions) != 1:
        record(
            "FAIL",
            "binary.version_identity",
            f"legacy version mismatch --version={legacy_results[0][2]!r} version={legacy_results[1][2]!r} sha256={digest}",
        )
        return
    version = next(iter(versions))
    required = os.environ.get("BRIDGE_CRED_LANE_VERSION", "").strip()
    if required and version != required:
        record(
            "FAIL",
            "binary.version_identity",
            f"legacy version={version} != BRIDGE_CRED_LANE_VERSION={required} sha256={digest}",
        )
        return

    fcode, fout, ferr, ftimed, _ = run_cmd(f"{qbin} version -full", 10.0)
    if ftimed:
        record("FAIL", "binary.version_identity", f"version -full rc=timeout sha256={digest}")
        return
    full = fout.strip()
    if fcode != 0:
        record(
            "FAIL",
            "binary.version_identity",
            f"version -full rc={fcode} out={one_line(fout)} err={one_line(ferr)} sha256={digest}",
        )
        return
    full_commit = ""
    full_ok = False
    if full == f"bridge {version}":
        full_ok = True
    else:
        m = re.fullmatch(rf"bridge {re.escape(version)} commit ([0-9a-fA-F]{{7,40}})", full)
        if m:
            full_ok = True
            full_commit = m.group(1).lower()
    if not full_ok:
        record(
            "FAIL",
            "binary.version_identity",
            f"version -full rc=0 bad shape out={one_line(full)} want='bridge {version}' or 'bridge {version} commit <hex>' sha256={digest}",
        )
        return

    # Optional VCS metadata check (reuse `go version -m` when available).
    vcs_rev = ""
    go_bin = args.go_bin or "go"
    go_resolved = resolve_bin(go_bin)
    if go_resolved is None and Path("/usr/local/go/bin/go").is_file():
        go_resolved = "/usr/local/go/bin/go"
    if go_resolved:
        mcode, mout, merr, mtimed, _ = run_cmd(
            f"{shell_quote(go_resolved)} version -m {qbin}",
            10.0,
        )
        if not mtimed and mcode == 0:
            mm = re.search(r"\bvcs\.revision=([0-9a-fA-F]{7,40})\b", mout)
            if mm:
                vcs_rev = mm.group(1).lower()
    if vcs_rev and not full_commit:
        record(
            "FAIL",
            "binary.version_identity",
            f"version -full degraded to legacy but build metadata has vcs.revision={vcs_rev} sha256={digest}",
        )
        return
    if vcs_rev and full_commit and not (vcs_rev.startswith(full_commit) or full_commit.startswith(vcs_rev)):
        record(
            "FAIL",
            "binary.version_identity",
            f"version -full commit={full_commit} does not match vcs.revision={vcs_rev} sha256={digest}",
        )
        return

    record(
        "PASS",
        "binary.version_identity",
        f"path={path} sha256={digest} version={version} --version_rc=0 version_rc=0 "
        f"full_rc=0 full={full!r} vcs_revision={vcs_rev or 'none'}",
    )


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog=SCRIPT_PATH.name,
        description="Read-only dispatcher-side canary acceptance (PASS/FAIL/UNKNOWN, exit 0/1/2/3).",
    )
    p.add_argument("--db", default="", help="bridge.db path (read-only; default BRIDGE_DB/BRIDGE_STATE_DIR/HOME)")
    p.add_argument("--git-bin", default=os.environ.get("DEPLOY_CANARY_GIT_BIN", "git"))
    p.add_argument("--broker-url", default=os.environ.get("BRIDGE_CRED_URL", DEFAULT_BROKER_URL))
    p.add_argument("--cred-helper", default=os.environ.get("DEPLOY_CANARY_CRED_HELPER", DEFAULT_CRED_HELPER))
    p.add_argument("--capability-repo", default=os.environ.get("CANARY_CAPABILITY_REPO", DEFAULT_EXACT_REPO))
    p.add_argument("--capability-deny-repo", default=os.environ.get("CANARY_CAPABILITY_DENY_REPO", DEFAULT_DENY_REPO))
    p.add_argument("--capability-cmd", default="")
    p.add_argument("--capability-deny-cmd", default="")
    p.add_argument("--delete-branch-cmd", default="")
    p.add_argument("--capability-timeout", type=float, default=20.0)
    p.add_argument("--spawn-cmd", default="")
    p.add_argument("--spawn-timeout", type=float, default=30.0)
    p.add_argument("--transcript-dir", default="")
    p.add_argument("--insteadof-url", default=DEFAULT_GITHUB_URL)
    p.add_argument("--insteadof-broker-base", default=os.environ.get("DEPLOY_CANARY_INSTEADOF_BASE", DEFAULT_BROKER_BASE))
    p.add_argument("--inbox-root", default="")
    p.add_argument("--notify-lane", default="")
    p.add_argument("--bridge-bin", default="")
    p.add_argument("--go-bin", default=os.environ.get("BRIDGE_GO", "go"))
    return p


def main() -> int:
    args = build_parser().parse_args(sys.argv[2:])
    db_path = resolve_db_path(args.db)

    probe_gate0(args)
    probe_db(db_path)
    probe_spawn(args)
    probe_capability_exact(args)
    probe_insteadof(args)
    probe_notify(args)
    probe_capability_other(args)
    probe_delete_branch(args)
    probe_binary(args)

    if FAIL_N > 0:
        overall = "FAIL"
        rc = 1
    elif UNKNOWN_N > 0:
        overall = "UNKNOWN"
        rc = 2
    else:
        overall = "PASS"
        rc = 0
    print(
        f"SUMMARY pass={PASS_N} fail={FAIL_N} unknown={UNKNOWN_N} overall={overall} "
        f"db={db_path} host={__import__('socket').gethostname()}"
    )
    return rc


if __name__ == "__main__":
    raise SystemExit(main())
PY
