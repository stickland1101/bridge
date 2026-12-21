#!/usr/bin/python3
"""Workspace MCP aggregator (control plane).

控制面 relay 不再直接拉起 codeg-mcp，而是拉起本进程：
  - 代理真正的 codeg-mcp 的 MCP stdio（tools/list 合并）；
  - 额外暴露 workspace_* 工具：
      workspace_info / workspace_resolve
      workspace_read / workspace_write / workspace_list / workspace_grep
      workspace_control_bash 在**控制面**跑命令（执行端路径自动翻译）
    （原 workspace_bash / workspace_sync 已退役：执行端已下线，见下）
  - 路径按 bridge path_map 翻译（/home/collin/<x> <-> /work/<x>）；
  - 已退役（2026-12-06）：workspace_bash / workspace_sync 及执行端 rsync/bridge
    同步推送。workspace_write 只写控制面本地文件，不再推送到执行端；
    在执行端跑命令改用原生 terminal 工具，控制面命令用 workspace_control_bash。
  - codeg-mcp 的 --token 原样传递，host tools 语义不变；--parent-pid 在拉起
    codeg-mcp 前去掉：relay 容器与宿主共享 PID 命名空间（PidMode=host），
    codeg 的 pid 在宿主上通常不存在，codeg-mcp 会误判父进程已死而立即退出
    （"parent process exited, shutting down"），导致 MCP 请求 60 秒超时。
  - --socket-path 在拉起 codeg-mcp 前改写（见 _rewrite_socket_path）：codeg
    已容器化，delegation UDS 在 codeg 容器的私有 /tmp 里，宿主 /tmp 无此文件。

环境（由 codeg-mcp-relay.py 注入）：
  CODEG_REMOTE_CWD   执行端 CLI 的 cwd，例如 /work/bridge
  CODEG_REMOTE_HOME  执行端 CLI 的 HOME，例如 /tmp
  CODEG_BRIDGE_CONFIG /home/collin/.config/bridge/backends.json
  CODEG_PROC_ROOT    扫描 codeg-server 宿主 pid 的 proc 根目录（默认 /proc；
                     单测可指向伪造 proc 树）
  WORKSPACE_ALLOW_CONTROL_BASH=1 才暴露 workspace_control_bash
"""
import errno
import fcntl
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time

MCP_BIN = os.environ.get("CODEG_MCP_BIN", "/usr/local/bin/codeg-mcp")
CONFIG = os.environ.get("CODEG_BRIDGE_CONFIG",
                        "/home/collin/.config/bridge/backends.json")
STATE = os.path.expanduser("~/.local/state/bridge")
LOG = os.path.join(STATE, "workspace-mcp.log")
LOCAL_HOME = os.path.expanduser("~") or "/home/collin"
REMOTE_CWD = os.environ.get("CODEG_REMOTE_CWD", "")
REMOTE_HOME = os.environ.get("CODEG_REMOTE_HOME", "") or "/tmp"
MAX_TOOL_BYTES = 1024 * 1024
MAX_CMD_BYTES = 8 * 1024 * 1024
CONTROL_BASH = os.environ.get("WORKSPACE_ALLOW_CONTROL_BASH", "1") == "1"
RELOAD_MARK = os.path.join(STATE, "workspace-mcp.reload")

EXCLUDES = [
    ".git", "node_modules", "target", "dist", "build", ".venv", "venv",
    "__pycache__", "*.pyc", ".offload-test", ".pytest_cache", ".mypy_cache",
    ".cache", "*.tmp", "*.swp", ".DS_Store", "/bridge",
]


def log(msg):
    try:
        os.makedirs(STATE, exist_ok=True)
        if os.path.exists(LOG) and os.path.getsize(LOG) > 2 * 1024 * 1024:
            os.replace(LOG, LOG + ".1")
        with open(LOG, "a") as f:
            f.write("%s %s\n" % (time.strftime("%Y-%m-%dT%H:%M:%S"), msg))
    except Exception:
        pass


def load_path_map():
    try:
        with open(CONFIG) as f:
            pm = (json.load(f) or {}).get("path_map") or {}
    except Exception:
        pm = {}
    if not pm:
        pm = {LOCAL_HOME: "/work"}
    return pm


PATH_MAP = load_path_map()


def _pairs():
    """(local, remote) pairs, longest local prefix first."""
    out = []
    for local, remote in PATH_MAP.items():
        if not isinstance(local, str) or not isinstance(remote, str):
            continue
        out.append((local.rstrip("/"), remote.rstrip("/")))
    out.sort(key=lambda x: len(x[0]), reverse=True)
    return out


def apply_map(p, src_idx):
    """Translate an absolute path using PATH_MAP; src_idx 0=local->remote."""
    if not p:
        return p
    for local, remote in _pairs():
        src, dst = (local, remote) if src_idx == 0 else (remote, local)
        if p == src or p.startswith(src + "/"):
            return dst + p[len(src):]
    return p


def remote_to_local(p):
    return apply_map(os.path.expanduser(p), 1)


def local_to_remote(p):
    return apply_map(os.path.expanduser(p), 0)


def to_local(p):
    """Accept either spelling; return the control-plane path."""
    p = os.path.expanduser(p)
    # If it already resolves on the control plane, keep it.
    if os.path.exists(p):
        return p
    q = remote_to_local(p)
    return q


def to_remote(p):
    p = os.path.expanduser(p)
    return local_to_remote(p)


def translate_command(cmd):
    """Translate control-plane paths in a shell command to executor paths."""
    for local, remote in _pairs():
        if local == remote:
            continue
        # 只替换完整路径前缀：/home/collin/bridge 或 /home/collin$
        cmd = re.sub(re.escape(local) + r"(?=/|$|\s|['\"]|;|&|\||\)|,)",
                     lambda m, r=remote: r, cmd)
    return cmd


def translate_output(s):
    if not s:
        return ""
    for local, remote in _pairs():
        if local == remote:
            continue
        # 只替换完整路径前缀，避免把 /workspace 之类误改。
        s = re.sub(re.escape(remote) + r"(?=/|$|\s|['\"]|;|&|\||\)|,)",
                   lambda m, l=local: l, s)
    return s


REMOTE_ROOT = REMOTE_CWD.rstrip("/") if REMOTE_CWD else ""
LOCAL_ROOT = remote_to_local(REMOTE_ROOT) if REMOTE_ROOT else LOCAL_HOME
LOCAL_PREFIX = max(PATH_MAP, key=lambda x: len(x)).rstrip("/") if PATH_MAP else LOCAL_HOME
REMOTE_PREFIX = PATH_MAP.get(LOCAL_PREFIX, "/work").rstrip("/")


INSTRUCTIONS = (
    "This session runs the Claude CLI on the executor, but the workspace lives on "
    "the control plane. **Use the workspace_* tools for ALL file and shell work.**\n"
    "\n"
    "Path spellings: the same file has two names — control plane `{lp}/...` and "
    "executor `{rp}/...`. Both are accepted by the workspace_* tools. The executor "
    "normally installs a path mirror ({lp} -> {rp}, deploy/exec-path-mirror.sh), so "
    "native Read/Write/Edit/Bash accept both spellings too; if a native path fails, "
    "fall back to workspace_read.\n"
    "- workspace_read / workspace_write / workspace_list / workspace_grep operate on "
    "the control-plane workspace (absolute paths as shown in the conversation). "
    "workspace_write writes control-plane files only (no executor push).\n"
    "- workspace_bash and workspace_sync are retired (the executor is offline): "
    "use the native terminal tool to run shell commands, or "
    "workspace_control_bash for commands on the control plane.\n"
    "- workspace_control_bash runs on the control plane (local fs, local tools, "
    "git/go/python there). Executor paths are translated.\n"
    "- workspace_resolve shows how a path maps between the two hosts.\n"
    "Prefer workspace_control_bash over native Bash when the command "
    "uses absolute paths or must touch the control-plane workspace."
)


def _limit(text, limit=MAX_CMD_BYTES):
    if text is None:
        return ""
    if len(text) > limit:
        return text[:limit] + "\n...[truncated %d bytes]" % (len(text) - limit)
    return text


def control_exec(command, cwd=None, timeout=120):
    """Run a shell command on the control plane (local fs, git, go, python...)."""
    local_cwd = to_local(cwd or LOCAL_ROOT)
    if not os.path.isdir(local_cwd):
        local_cwd = LOCAL_ROOT if os.path.isdir(LOCAL_ROOT) else "/home/collin"
    cmd = command.replace("{{cwd}}", local_cwd)
    env = dict(os.environ)
    env["HOME"] = LOCAL_HOME
    env["PATH"] = ":".join(filter(None, [
        os.path.join(LOCAL_HOME, ".local/bin"),
        "/usr/local/bin", "/usr/local/go/bin", "/usr/bin", "/bin",
        env.get("PATH", ""),
    ]))
    try:
        r = subprocess.run(["/bin/bash", "-c", cmd], cwd=local_cwd, env=env,
                           capture_output=True, text=True, timeout=timeout)
        return r.returncode, _limit(r.stdout), _limit(r.stderr)
    except subprocess.TimeoutExpired:
        return 124, "", "workspace_control_bash timeout after %ss" % timeout
    except Exception as e:
        return 1, "", "%s: %s" % (type(e).__name__, e)


def text_result(text, is_error=False):
    if len(text) > MAX_TOOL_BYTES:
        text = text[:MAX_TOOL_BYTES] + "\n...[truncated]"
    return {"content": [{"type": "text", "text": text}], "isError": is_error}


def _excluded(name):
    for e in EXCLUDES:
        if e.startswith("/"):
            continue
        if e.startswith("*"):
            if name.endswith(e[1:]):
                return True
        elif name == e:
            return True
    return False


def _atomic_write(path, content):
    d = os.path.dirname(path) or "."
    os.makedirs(d, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".ws-", dir=d)
    try:
        with os.fdopen(fd, "w") as f:
            f.write(content)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            try:
                os.unlink(tmp)
            except OSError:
                pass


# —— lane_notify：lane → 控制面的最小收件箱（LANE-NOTIFY-INBOX）——————
#
# 落点固定：~/.local/state/bridge/lane-inbox/<lane_id>/<seq>-<kind>-<ts>.json
# 只接受约定参数，不接受任意路径；seq 由工具分配（也可以显式传，用于重试），
# 同一 (lane_id, external_id, seq) 重发覆盖同一文件（幂等），重复不会产生
# 第二个事件文件。inbox 只作线索：事件里的摘要/分支/commit 都要由读者再用
# git ls-remote / 收据 / tasks.jsonl 交叉验证。
LANE_INBOX_ROOT = os.path.join(STATE, "lane-inbox")
LANE_KINDS = ("start", "milestone", "done", "blocked")
LANE_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
LANE_EXT_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._:-]{0,191}$")
LANE_EVENT_RE = re.compile(r"^(\d+)-([a-z]+)-(\d{8}T\d{6}Z)\.json$")
# done 门（LANE-NOTIFY-DONE-GATE）：commit 只做格式校验（形似已推 head 的
# 7-40 位 hex sha），不做网络 ls-remote —— 读者/keeper 仍以 ls-remote 为准。
LANE_COMMIT_RE = re.compile(r"^[0-9a-f]{7,40}$")
LANE_MAX_SUMMARY = 4000
LANE_MAX_MARKER = 200
LANE_MAX_REF = 256


def _env_int(name, default):
    try:
        value = int(os.environ.get(name, ""))
        return value if value > 0 else default
    except (TypeError, ValueError):
        return default


LANE_RATE_PER_MIN = _env_int("LANE_NOTIFY_RATE_PER_MIN", 30)
LANE_RATE_WINDOW = _env_int("LANE_NOTIFY_RATE_WINDOW", 60)


def validate_done_fields(branch, commit, marker):
    """Problems with a kind=done event's branch/commit/marker ([] == ok).

    Format-only gate: branch/marker must be non-empty (branch without
    whitespace/control chars) and commit must look like a pushed head
    (7-40 hex chars). No network access; keeper still verifies with
    git ls-remote. Shared wording with deploy/lane_inbox.py.
    """
    problems = []
    branch = "" if branch is None else str(branch).strip()
    if not branch:
        problems.append("branch is required (non-empty)")
    elif re.search(r"[\s\x00-\x1f\x7f]", branch) or branch.startswith("-"):
        problems.append("branch %r is not a plausible ref name" % branch)
    marker = "" if marker is None else str(marker).strip()
    if not marker:
        problems.append("marker is required (non-empty)")
    commit_s = "" if commit is None else str(commit).strip().lower()
    if not commit_s:
        problems.append("commit is required (non-empty)")
    elif not LANE_COMMIT_RE.match(commit_s):
        problems.append(
            "commit %r must look like a pushed head sha (7-40 hex chars)"
            % (str(commit).strip(),))
    return problems


DONE_GATE_ENV = "LANE_NOTIFY_DONE_GATE"
DONE_GATE_MODES = ("enforce", "shadow")
DONE_GIT_DIR_ENV = "LANE_NOTIFY_GIT_DIR"
DONE_GATE_TIMEOUT_ENV = "LANE_NOTIFY_DONE_TIMEOUT"


def _done_gate_mode():
    mode = str(os.environ.get(DONE_GATE_ENV) or "enforce").strip().lower()
    return mode if mode in DONE_GATE_MODES else "enforce"


def _lane_bool(v):
    if isinstance(v, bool):
        return v
    return str(v or "").strip().lower() in ("1", "true", "yes", "on")


def _find_done_repo():
    """Locate a git worktree whose origin can answer ls-remote."""
    override = os.environ.get(DONE_GIT_DIR_ENV)
    if override is not None:
        base = override.strip()
        if not base or base.lower() in ("none", "off", "0"):
            return ""
        base = to_local(base)
    else:
        base = to_local(REMOTE_CWD or os.getcwd())
    if not base or not os.path.isdir(base):
        return ""
    cur = os.path.abspath(base)
    while True:
        dotgit = os.path.join(cur, ".git")
        if os.path.isdir(dotgit) or os.path.isfile(dotgit):
            return cur
        parent = os.path.dirname(cur)
        if parent == cur:
            return ""
        cur = parent


def verify_done_remote(branch, commit):
    """Check the task branch head on origin (ok, detail, remote_head)."""
    branch = "" if branch is None else str(branch).strip()
    commit = "" if commit is None else str(commit).strip().lower()
    ref = branch if branch.startswith("refs/") else "refs/heads/" + branch
    if not ref.startswith("refs/heads/"):
        return False, "done branch must be a heads ref, got %r" % branch, ""
    if ref.endswith("-wip") or ref.startswith("refs/heads/wip/") or "/wip/" in ref:
        return False, ("done must name the task branch, not a WIP checkpoint (%s)"
                       % ref), ""
    repo = _find_done_repo()
    if not repo:
        return False, ("no git repository found to verify origin; run in the "
                       "task workspace or set %s" % DONE_GIT_DIR_ENV), ""
    try:
        timeout = int(os.environ.get(DONE_GATE_TIMEOUT_ENV) or "20")
    except ValueError:
        timeout = 20
    env = dict(os.environ)
    env["GIT_TERMINAL_PROMPT"] = "0"
    try:
        proc = subprocess.run(
            ["git", "-C", repo, "ls-remote", "--heads", "origin", ref],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout,
            env=env, universal_newlines=True)
    except subprocess.TimeoutExpired:
        return False, "git ls-remote timed out after %ds" % timeout, ""
    except OSError as exc:
        return False, "git ls-remote could not run: %s" % exc, ""
    if proc.returncode != 0:
        err = (proc.stderr or proc.stdout or "").strip().splitlines()
        return False, ("git ls-remote failed: %s"
                       % (err[-1] if err else "exit %d" % proc.returncode)), ""
    heads = {}
    for line in (proc.stdout or "").splitlines():
        fields = line.split()
        if len(fields) >= 2 and fields[1].startswith("refs/heads/"):
            heads[fields[1]] = fields[0].lower()
    head = heads.get(ref, "")
    if not head:
        return False, ("remote branch %s does not exist on origin; push it first"
                       % ref), ""
    if not head.startswith(commit):
        return False, ("remote %s head is %s, not %s; push the reported head "
                       "or report the real one" % (ref, head, commit)), head
    return True, "origin %s @ %s" % (ref, head), head


def _lane_text(value, limit):
    s = "" if value is None else str(value)
    s = s.replace("\x00", "").strip()
    truncated = len(s) > limit
    if truncated:
        s = s[:limit]
    return s, truncated


def _lane_dir_contained(lane_id):
    """Return the lane dir only if it is a real dir directly under the inbox root.

    lane_id 的正则已经挡掉 ../ 和绝对路径；这里再挡符号链接逃逸：预先存在的
    <root>/<lane_id> 指向 root 外（或指向 root 内别的 lane）时返回 None。
    """
    lane_dir = os.path.join(LANE_INBOX_ROOT, lane_id)
    try:
        if os.path.islink(lane_dir) or not os.path.isdir(lane_dir):
            return None
        root_real = os.path.realpath(LANE_INBOX_ROOT)
        if os.path.realpath(lane_dir) != os.path.join(root_real, lane_id):
            return None
    except OSError:
        return None
    return lane_dir


def _lane_events(lane_dir):
    """[(seq, kind, ts_compact, path)] for regular event files (no symlinks)."""
    out = []
    try:
        names = os.listdir(lane_dir)
        lane_real = os.path.realpath(lane_dir)
    except OSError:
        return out
    for name in names:
        m = LANE_EVENT_RE.match(name)
        if not m:
            continue
        path = os.path.join(lane_dir, name)
        # 符号链接/非常规文件都不算事件：避免读取 root 外的文件。
        try:
            if os.path.islink(path) or not os.path.isfile(path):
                continue
            if os.path.dirname(os.path.realpath(path)) != lane_real:
                continue
        except OSError:
            continue
        out.append((int(m.group(1)), m.group(2), m.group(3), path))
    out.sort(key=lambda row: (row[0], row[3]))
    return out


def _lane_read_json(path):
    try:
        with open(path, "r", encoding="utf-8") as f:
            doc = json.load(f)
        return doc if isinstance(doc, dict) else {}
    except Exception:
        return {}


def lane_notify(args):
    """Validate, de-duplicate and persist one lane lifecycle event."""
    kind = str(args.get("kind") or "").strip().lower()
    if kind not in LANE_KINDS:
        return text_result("lane_notify: kind must be one of %s" %
                           ", ".join(LANE_KINDS), True)
    lane_id = str(args.get("lane_id") or os.environ.get("CODEG_LANE_ID") or "").strip()
    if not LANE_ID_RE.match(lane_id):
        return text_result(
            "lane_notify: invalid lane_id %r (must match %s)" %
            (lane_id, LANE_ID_RE.pattern), True)
    explicit_ext = str(args.get("external_id") or "").strip()
    external_id = explicit_ext or str(
        os.environ.get("CODEG_SESSION_ID") or "").strip()
    if not LANE_EXT_ID_RE.match(external_id):
        env_ext = str(os.environ.get("BRIDGE_TRACE_ID") or "").strip()
        external_id = env_ext if LANE_EXT_ID_RE.match(env_ext) else lane_id
    if explicit_ext and not LANE_EXT_ID_RE.match(explicit_ext):
        return text_result("lane_notify: invalid external_id %r" % explicit_ext, True)
    marker, _ = _lane_text(args.get("marker"), LANE_MAX_MARKER)
    summary, summary_truncated = _lane_text(args.get("summary"), LANE_MAX_SUMMARY)
    trace, _ = _lane_text(args.get("trace"), LANE_MAX_REF)
    branch, _ = _lane_text(args.get("branch"), LANE_MAX_REF)
    commit, _ = _lane_text(args.get("commit"), LANE_MAX_REF)
    done_gate = ""
    done_gate_detail = ""
    report_only = False
    if kind == "done":
        report_only = _lane_bool(args.get("report_only"))
        # 写盘前拒写：缺字段的 done 一字不落（连 lane 目录都不建）。
        # report-only 是显式豁免：仍要 marker，但不要求分支/commit。
        if report_only:
            problems = [] if marker else ["marker is required (non-empty)"]
        else:
            problems = validate_done_fields(branch, commit, marker)
        if problems:
            return text_result(
                "lane_notify: done requires branch+commit+marker "
                "(commit must look like a pushed head: 7-40 hex chars): "
                + "; ".join(problems)
                + ". Push the branch first, then retry, or backfill with "
                  "lane_notify(kind='done', lane_id=%s, branch=<pushed branch>, "
                  "commit=<pushed head sha>, marker=<marker>); same lane+commit "
                  "resend is deduped. Refused, nothing written." % lane_id,
                True)
        commit = commit.lower()
        if report_only:
            done_gate = "report-exempt"
            done_gate_detail = "explicit report_only=true; remote head not checked"
        else:
            ok, detail, _head = verify_done_remote(branch, commit)
            done_gate_detail = detail
            if ok:
                done_gate = "verified"
            elif _done_gate_mode() == "shadow":
                # shadow 出口：不假装 PASS，落盘但标注未核实，读侧可见。
                done_gate = "shadow-unverified"
            else:
                return text_result(
                    "lane_notify: done refused: %s. Push the task branch "
                    "(or its head) to origin, then retry; for a report-only "
                    "lane pass report_only=true (explicit exemption). "
                    "Refused, nothing written." % detail, True)
    raw_seq = args.get("seq")
    seq = None
    if raw_seq not in (None, ""):
        try:
            seq = int(raw_seq)
        except (TypeError, ValueError):
            return text_result("lane_notify: seq must be an integer >= 1", True)
        if seq < 1:
            return text_result("lane_notify: seq must be an integer >= 1", True)

    lane_dir = os.path.join(LANE_INBOX_ROOT, lane_id)
    try:
        os.makedirs(lane_dir, mode=0o700, exist_ok=True)
        if _lane_dir_contained(lane_id) is None:
            return text_result(
                "lane_notify: lane dir escapes inbox root (symlink/not a dir): %s"
                % lane_id, True)
        lock_path = os.path.join(lane_dir, ".lock")
        # O_NOFOLLOW：预置的 .lock 符号链接不能把我们带出 lane 目录。
        try:
            lock_fd = os.open(lock_path,
                              os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
        except OSError as e:
            return text_result("lane_notify: unsafe lock file for %s: %s"
                               % (lane_id, e), True)
        with os.fdopen(lock_fd, "a+") as lockf:
            fcntl.flock(lockf.fileno(), fcntl.LOCK_EX)
            try:
                # 拿锁后再核一次：防止 makedirs 与 open 之间被换成符号链接。
                if _lane_dir_contained(lane_id) is None:
                    return text_result(
                        "lane_notify: lane dir escapes inbox root (symlink): %s"
                        % lane_id, True)
                existing = _lane_events(lane_dir)
                by_seq = {row[0]: row for row in existing}
                dedup = False
                if seq is not None and seq in by_seq:
                    old = _lane_read_json(by_seq[seq][3])
                    if str(old.get("external_id") or "") == external_id:
                        # 同一 (lane_id, external_id, seq) 重发：原地覆盖，不加文件。
                        dedup = True
                    else:
                        # 同一序号被另一个 external_id 占用：换新号，绝不覆盖别人。
                        seq = (max(by_seq) if by_seq else 0) + 1
                commit_dedup = False
                if kind == "done" and not dedup:
                    # 幂等补写：同 lane 已有同 commit 的 done（结算侧 turn_end
                    # 补写/重试、external_id 或 seq 已不可知时）直接复用那一
                    # 份，不新增文件、不占限流配额。
                    for row in existing:
                        if row[1] != "done":
                            continue
                        old = _lane_read_json(row[3])
                        if str(old.get("commit") or "").strip().lower() == commit:
                            seq = row[0]
                            dedup = True
                            commit_dedup = True
                            break
                if seq is None:
                    seq = (max(by_seq) if by_seq else 0) + 1

                now = time.time()
                rate_path = os.path.join(lane_dir, ".rate.json")
                if os.path.islink(rate_path):
                    return text_result(
                        "lane_notify: unsafe rate file for %s (symlink)" % lane_id,
                        True)
                stamps = []
                try:
                    raw = _lane_read_json(rate_path).get("ts") or []
                    stamps = [t for t in raw
                              if isinstance(t, (int, float)) and now - t < LANE_RATE_WINDOW]
                except Exception:
                    stamps = []
                if not dedup and len(stamps) >= LANE_RATE_PER_MIN:
                    retry = max(1, int(LANE_RATE_WINDOW - (now - stamps[0])))
                    return text_result(
                        "lane_notify: rate limited (%d events/%ds for lane %s); retry in %ds"
                        % (LANE_RATE_PER_MIN, LANE_RATE_WINDOW, lane_id, retry), True)

                if dedup:
                    ts_compact = by_seq[seq][2]
                    path = os.path.join(lane_dir, "%d-%s-%s.json" %
                                        (seq, kind, ts_compact))
                else:
                    ts_compact = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(now))
                    path = os.path.join(lane_dir, "%d-%s-%s.json" %
                                        (seq, kind, ts_compact))
                # 同 seq 换了 kind：删掉旧文件，保证一个 seq 只有一份。
                for row in existing:
                    if row[0] == seq and row[3] != path:
                        try:
                            os.unlink(row[3])
                        except OSError:
                            pass

                payload = {
                    "v": 1,
                    "lane_id": lane_id,
                    "external_id": external_id,
                    "seq": seq,
                    "kind": kind,
                    "marker": marker,
                    "summary": summary,
                    "summary_truncated": summary_truncated,
                    "trace": trace,
                    "branch": branch,
                    "commit": commit,
                    "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
                    "ts_compact": ts_compact,
                    "host": os.uname().nodename,
                    "report_only": report_only,
                    "done_gate": done_gate,
                }
                if done_gate_detail:
                    payload["done_gate_detail"] = done_gate_detail[:500]
                _atomic_write(path, json.dumps(payload, ensure_ascii=False,
                                               sort_keys=True) + "\n")
                if not dedup:
                    stamps.append(now)
                    _atomic_write(rate_path, json.dumps({"ts": stamps}) + "\n")
                log("lane_notify lane=%s seq=%d kind=%s dedup=%s" %
                    (lane_id, seq, kind, dedup))
                result = {
                    "ok": True,
                    "lane_id": lane_id,
                    "external_id": external_id,
                    "seq": seq,
                    "kind": kind,
                    "path": path,
                    "dedup": dedup,
                }
                if kind == "done":
                    result["done_gate"] = done_gate
                    if done_gate == "shadow-unverified":
                        result["warning"] = (
                            "done recorded but remote head was NOT verified: "
                            + done_gate_detail)
                if commit_dedup:
                    result["dedup_reason"] = (
                        "same lane+commit done already recorded")
                return text_result(json.dumps(result, ensure_ascii=False))
            finally:
                fcntl.flock(lockf.fileno(), fcntl.LOCK_UN)
    except Exception as e:
        log("lane_notify error: %s: %s" % (type(e).__name__, e))
        return text_result("lane_notify: %s: %s" % (type(e).__name__, e), True)


# Retired 2026-12-06: the executor backend (bridge exec / rsync to the
# executor host) is offline. These names are no longer exposed in
# WORKSPACE_TOOLS; handle_workspace_tool answers them with a retired error
# (pointing at the native terminal tool) and Proxy routes calls for them
# here instead of forwarding them to codeg-mcp.
RETIRED_WORKSPACE_TOOLS = {"workspace_bash", "workspace_sync"}


def handle_workspace_tool(name, a):
    try:
        if name in RETIRED_WORKSPACE_TOOLS:
            return text_result(
                "%s is retired: the executor backend is offline; "
                "use the native terminal tool to run shell commands "
                "(or workspace_control_bash for control-plane commands; "
                "workspace_write now writes control-plane files only)." % name, True)
        if name == "workspace_info":
            return text_result(json.dumps({
                "control_host": os.uname().nodename,
                "local_root": LOCAL_ROOT,
                "remote_root": REMOTE_ROOT,
                "remote_cwd": REMOTE_CWD,
                "remote_home": REMOTE_HOME,
                "path_map": PATH_MAP,
                "control_bash": CONTROL_BASH,
                "spellings": {
                    "control": LOCAL_ROOT,
                    "executor": REMOTE_ROOT,
                },
            }, indent=2))
        if name == "workspace_resolve":
            p = a.get("path") or ""
            return text_result(json.dumps({
                "input": p,
                "control": to_local(p),
                "executor": to_remote(p),
            }, indent=2))
        if name == "workspace_read":
            p = to_local(a["path"])
            off = max(0, int(a.get("offset") or 0))
            lim = min(MAX_TOOL_BYTES, int(a.get("limit") or 256 * 1024))
            with open(p, "rb") as f:
                f.seek(off)
                data = f.read(lim)
            if b"\x00" in data[:8192]:
                return text_result("binary file: %s (%d bytes read)" % (p, len(data)), True)
            return text_result(data.decode("utf-8", "replace"))
        if name == "workspace_write":
            p = to_local(a["path"])
            content = a.get("content", "")
            _atomic_write(p, content)
            return text_result("wrote %s" % p)
        if name == "workspace_list":
            p = to_local(a.get("path") or LOCAL_ROOT)
            rows = []
            for n in sorted(os.listdir(p)):
                fp = os.path.join(p, n)
                if os.path.isdir(fp):
                    rows.append(n + "/")
                elif a.get("long"):
                    try:
                        st = os.stat(fp)
                        rows.append("%10d %s %s" % (st.st_size,
                                    time.strftime("%Y-%m-%d %H:%M", time.localtime(st.st_mtime)), n))
                    except OSError:
                        rows.append(n)
                else:
                    rows.append(n)
            return text_result("\n".join(rows))
        if name == "workspace_grep":
            p = to_local(a.get("path") or LOCAL_ROOT)
            pattern = a["pattern"]
            glob = a.get("glob")
            rg = shutil.which("rg")
            if rg:
                cmd = [rg, "-n", "--no-heading", "-m", "200", pattern]
                for e in EXCLUDES:
                    if not e.startswith("/"):
                        cmd += ["-g", "!" + e]
                if glob:
                    cmd += ["-g", glob]
                cmd.append(p)
                r = subprocess.run(cmd, capture_output=True, text=True, timeout=60)
                return text_result(r.stdout[:MAX_TOOL_BYTES])
            rx = re.compile(pattern)
            out = []
            for dp, dns, fns in os.walk(p):
                dns[:] = [d for d in dns if not _excluded(d) and d != ".git"]
                for fn in fns:
                    if glob and not fn.endswith(glob.replace("*", "")):
                        continue
                    if _excluded(fn):
                        continue
                    fp = os.path.join(dp, fn)
                    try:
                        with open(fp, errors="ignore") as f:
                            for i, line in enumerate(f, 1):
                                if rx.search(line):
                                    out.append("%s:%d:%s" % (fp, i, line.rstrip()))
                                    if len(out) >= 200:
                                        return text_result("\n".join(out))
                    except Exception:
                        pass
            return text_result("\n".join(out))
        if name == "lane_notify":
            return lane_notify(a)
        if name == "workspace_control_bash":
            if not CONTROL_BASH:
                return text_result("workspace_control_bash disabled", True)
            command = a["command"]
            # executor spelling -> control spelling
            for local, remote in _pairs():
                if local != remote:
                    command = re.sub(re.escape(remote) + r"(?=/|$|\s|['\"]|;|&|\||\)|,)",
                                     lambda m, l=local: l, command)
            cwd = a.get("cwd") or LOCAL_ROOT
            timeout = int(a.get("timeout_s") or 120)
            # a.get("sync") is accepted for old clients and ignored: the
            # executor sync it used to trigger is retired (see above).
            rc, out, err = control_exec(command, cwd, timeout)
            body = "exit=%d\n" % rc
            if out:
                body += "--- stdout ---\n" + out
            if err:
                body += "--- stderr ---\n" + err
            return text_result(body, rc != 0)
        return text_result("unknown workspace tool: %s" % name, True)
    except Exception as e:
        log("tool %s error: %s: %s" % (name, type(e).__name__, e))
        return text_result("%s: %s" % (type(e).__name__, e), True)


WORKSPACE_TOOLS = [
    {
        "name": "workspace_info",
        "description": "Show the control/executor workspace roots and path mapping.",
        "inputSchema": {"type": "object", "properties": {}},
    },
    {
        "name": "workspace_resolve",
        "description": "Show the control-plane and executor spelling of a path.",
        "inputSchema": {
            "type": "object",
            "properties": {"path": {"type": "string"}},
            "required": ["path"],
        },
    },
    {
        "name": "workspace_read",
        "description": "Read a text file from the control-plane workspace. Either path "
                       "spelling is accepted (e.g. /home/collin/bridge/... or /work/bridge/...).",
        "inputSchema": {
            "type": "object",
            "properties": {
                "path": {"type": "string"},
                "offset": {"type": "integer", "description": "byte offset"},
                "limit": {"type": "integer", "description": "max bytes (default 256KB)"},
            },
            "required": ["path"],
        },
    },
    {
        "name": "workspace_write",
        "description": "Write a text file in the control-plane workspace (atomic, "
                       "control plane only; no executor push).",
        "inputSchema": {
            "type": "object",
            "properties": {"path": {"type": "string"}, "content": {"type": "string"}},
            "required": ["path", "content"],
        },
    },
    {
        "name": "workspace_list",
        "description": "List a directory in the control-plane workspace. Set long=true for "
                       "size/mtime.",
        "inputSchema": {
            "type": "object",
            "properties": {"path": {"type": "string"}, "long": {"type": "boolean"}},
            "required": ["path"],
        },
    },
    {
        "name": "workspace_grep",
        "description": "Search text files in the control-plane workspace (ripgrep if "
                       "available, else Python). Returns matching lines.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "pattern": {"type": "string"},
                "path": {"type": "string"},
                "glob": {"type": "string"},
            },
            "required": ["pattern"],
        },
    },
    {
        "name": "lane_notify",
        "description": "Append a lane lifecycle event to the control-plane inbox at "
                       "~/.local/state/bridge/lane-inbox/<lane_id>/<seq>-<kind>-<ts>.json. "
                       "The path is fixed (no arbitrary writes), seq is allocated by the "
                       "tool and a resend with the same (lane_id, external_id, seq) is "
                       "idempotent; a done resend with the same lane_id+commit is also "
                       "deduped (settlement backfill path). kind=done requires non-empty "
                       "branch+marker and a commit that looks like a pushed head "
                       "(7-40 hex chars) and the task branch head exists on origin; it is "
                       "refused otherwise (report_only=true is the explicit "
                       "report-lane exemption). "
                       "kind must be start|milestone|done|blocked. The inbox "
                       "is a hint only: readers must still verify branch/commit/receipts.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "lane_id": {"type": "string",
                            "description": "lane identity, e.g. lane-notify-inbox-20261212"},
                "kind": {"type": "string", "enum": list(LANE_KINDS)},
                "summary": {"type": "string",
                            "description": "short human summary (<=400 chars recommended)"},
                "marker": {"type": "string",
                           "description": "milestone marker line, e.g. LANE-...-DONE; "
                                          "required (non-empty) for kind=done"},
                "external_id": {"type": "string",
                                "description": "session/attempt id; defaults to env or lane_id"},
                "seq": {"type": "integer", "minimum": 1,
                        "description": "explicit seq for retries; omit to allocate the next one"},
                "trace": {"type": "string", "description": "BRIDGE_TRACE_ID (for tasks.jsonl cross-check)"},
                "branch": {"type": "string",
                           "description": "pushed branch; required (non-empty) for kind=done"},
                "commit": {"type": "string",
                           "description": "pushed head sha, 7-40 hex chars; "
                                          "required for kind=done unless report_only"},
                "report_only": {"type": "boolean",
                                "description": "explicit exemption for report-only lanes: "
                                               "skip the remote branch-head check (marker still "
                                               "required)"},
            },
            "required": ["lane_id", "kind"],
        },
    },
    {
        "name": "workspace_control_bash",
        "description": "Run a shell command on the CONTROL PLANE (local fs, git, go, "
                       "python, installed binaries). Executor paths are translated to "
                       "control-plane paths. Use this for build/test/commit work.",
        "inputSchema": {
            "type": "object",
            "properties": {
                "command": {"type": "string"},
                "cwd": {"type": "string", "description": "either path spelling"},
                "timeout_s": {"type": "integer", "description": "default 120"},
            },
            "required": ["command"],
        },
    },
]
if not CONTROL_BASH:
    WORKSPACE_TOOLS = [t for t in WORKSPACE_TOOLS if t["name"] != "workspace_control_bash"]
WORKSPACE_NAMES = {t["name"] for t in WORKSPACE_TOOLS}


def _strip_parent_pid(argv):
    """Drop --parent-pid (and its value) before spawning codeg-mcp.

    The relay passes --parent-pid=<codeg pid> through, but the relay
    container shares the host PID namespace (PidMode=host), so the pid
    codeg-mcp sees is a host pid that usually does not exist; codeg-mcp
    then concludes its parent died and exits immediately
    ("parent process exited, shutting down"), which makes every MCP
    request time out after 60s. The relay already kills this proxy when
    the connection ends, so codeg-mcp needs no parent watch here.
    Handles both "--parent-pid 9" and "--parent-pid=9".
    """
    out = []
    skip_next = False
    for a in argv:
        if skip_next:
            skip_next = False
            continue
        if a == "--parent-pid":
            skip_next = True
            continue
        if a.startswith("--parent-pid="):
            continue
        out.append(a)
    return out


def _strip_lane_feature(argv):
    """Drop the bridge-only ``lane`` token from --features before
    spawning the native codeg-mcp child (5262).

    acp-remote now stamps ``lane`` into the spawned session's
    --features (that stamp is how a new pi session's config records
    that lane tools must be exposed). ``lane`` is not a native
    codeg-mcp feature: forwarding it could make the child refuse to
    start, which would take down every codeg tool *and* this
    aggregator's lane_notify merge. So the token is consumed here:
    removed from the --features value handed to the child (the flag
    is dropped entirely if ``lane`` was its only value), both argv
    forms handled, repeats processed. lane_notify itself is merged
    into tools/list below unconditionally -- this override is the
    provider and stays untouched."""
    out = []
    i = 0
    while i < len(argv):
        a = argv[i]
        if a == "--features" and i + 1 < len(argv):
            kept = [p for p in argv[i + 1].split(",") if p.strip() and p.strip() != "lane"]
            if kept:
                out.append(a)
                out.append(",".join(kept))
            i += 2
            continue
        if a.startswith("--features="):
            kept = [p for p in a[len("--features="):].split(",")
                    if p.strip() and p.strip() != "lane"]
            if kept:
                out.append("--features=" + ",".join(kept))
            i += 1
            continue
        out.append(a)
        i += 1
    return out


CODEG_SERVER_BIN = "/usr/local/bin/codeg-server"


def _proc_root():
    """Proc root used to find the host codeg-server pid (env-overridable)."""
    return os.environ.get("CODEG_PROC_ROOT") or "/proc"


def _all_pids(proc_root):
    """All numeric pids under proc_root, ascending; [] if unreadable."""
    try:
        names = os.listdir(proc_root)
    except OSError:
        return []
    return sorted(int(n) for n in names if n.isdigit())


def _is_codeg_server_pid(pid_dir):
    """True iff this proc entry looks like codeg-server.

    Matches (a) cmdline first token exactly CODEG_SERVER_BIN, (b) its
    basename == "codeg-server" (container may launch it from another
    path, e.g. /opt/codeg/codeg-server or a relative argv[0]), or
    (c) the /proc/<pid>/exe basename == "codeg-server" (argv[0] may be
    a launcher/shell). "codeg-server-evil"/"codeg-server2" never match
    (basename equality, not prefix).
    """
    try:
        with open(os.path.join(pid_dir, "cmdline"), "rb") as f:
            data = f.read()
    except OSError:
        data = b""
    if data:
        first = data.split(b"\x00", 1)[0].decode("utf-8", "replace")
        if first == CODEG_SERVER_BIN or os.path.basename(first) == "codeg-server":
            return True
    try:
        exe = os.readlink(os.path.join(pid_dir, "exe"))
    except OSError:
        return False
    return os.path.basename(exe.split(" ")[0]) == "codeg-server"


def _find_codeg_server_pids(proc_root=None):
    """Pids under proc_root that look like codeg-server (see above).

    Production evidence (2026-12-15): the strict first-token==
    /usr/local/bin/codeg-server scan returned pids=[] on every spawn
    ("socket-path not found via /proc (codeg-server pids=[]); keeping
    /tmp/codeg-delegation-8.sock" in workspace-mcp.log), so the real
    codeg-mcp was handed a socket path that only exists inside the
    codeg container and every broker round-trip (check_user_feedback)
    failed with ENOENT / os error 2. A containerised codeg-server may
    be launched under a different argv[0]/path, hence the basename+exe
    widening here; callers still try these pids first.
    """
    root = proc_root or _proc_root()
    return [pid for pid in _all_pids(root)
            if _is_codeg_server_pid(os.path.join(root, str(pid)))]


def _find_socket_via_proc(orig, proc_root):
    """Locate the delegation socket for orig under proc_root.

    Returns (path_or_None, diagnostic). Three phases, in order:
      1. exact orig path under <proc>/<codeg-server pid>/root;
      2. exact orig path under any pid's root (only the codeg
         container's rootfs actually contains that socket file, so
         this rescues the case where the codeg-server pid is visible
         but does not look like codeg-server by cmdline/exe);
      3. name drift: codeg restarted inside its container gets a new
         in-container pid and socket name (e.g. delegation-587.sock)
         while an older session still carries delegation-8.sock.
         If a codeg-server root's directory for orig contains exactly
         one codeg-delegation-*.sock, use it (never guess among many).
    """
    server_pids = _find_codeg_server_pids(proc_root)
    rel = orig if orig.startswith("/") else "/" + orig

    def under(pid):
        return os.path.join(proc_root, str(pid), "root") + rel

    for pid in server_pids:
        cand = under(pid)
        if os.path.exists(cand):
            return cand, "codeg-server pid=%d" % pid
    all_pids = _all_pids(proc_root)
    for pid in all_pids:
        cand = under(pid)
        if os.path.exists(cand):
            return cand, "any pid=%d (cmdline not codeg-server)" % pid
    sock_dir = os.path.dirname(rel)
    base_pat = re.compile(r"^codeg-delegation-[^.]+\.sock$")
    for pid in server_pids:
        cand_dir = os.path.join(proc_root, str(pid), "root") + sock_dir
        try:
            names = [n for n in os.listdir(cand_dir) if base_pat.match(n)]
        except OSError:
            continue
        if len(names) == 1:
            cand = os.path.join(cand_dir, names[0])
            if os.path.exists(cand):
                return cand, ("socket name drift: %s -> %s (sole "
                              "delegation socket in pid=%d root)"
                              % (orig, cand, pid))
    # Phase 4: no codeg-server-looking pid (or its rootfs path was not
    # visible). Scan every pid root's socket directory, accepting a sole
    # unique delegation socket across roots. Ambiguous candidates are
    # never guessed.
    candidates = []
    seen = set()
    for pid in all_pids:
        cand_dir = os.path.join(proc_root, str(pid), "root") + sock_dir
        try:
            names = [n for n in os.listdir(cand_dir) if base_pat.match(n)]
        except OSError:
            continue
        for name in names:
            cand = os.path.join(cand_dir, name)
            if os.path.exists(cand) and cand not in seen:
                seen.add(cand)
                candidates.append(cand)
    if len(candidates) == 1:
        return candidates[0], ("socket name drift fallback: %s -> %s "
                               "(sole delegation socket across %d pid roots)"
                               % (orig, candidates[0], len(all_pids)))
    diag = ("orig=%s proc_root=%s codeg-server_pids=%s searched_pids=%d "
            "no candidate socket found" % (orig, proc_root, server_pids,
                                           len(all_pids)))
    if len(candidates) > 1:
        diag += " (ambiguous %d delegation sockets: %s)" % (
            len(candidates), ", ".join(candidates))
    return None, diag


def _rewrite_socket_path(argv):
    """Rewrite --socket-path via /proc/<codeg-server host pid>/root if needed.

    codeg is now containerized: its delegation broker UDS lives in the
    codeg container's private /tmp (e.g. /tmp/codeg-delegation-8.sock),
    while the mcp-relay container mounts only the host /tmp, so the
    direct path does not exist there and every broker round-trip fails
    with ENOENT. Verified workaround: connect via
    /proc/<host-pid>/root/tmp/codeg-delegation-8.sock (the codeg-server
    host pid, readable because mcp-relay runs with pid: host).

    For each --socket-path value (both "--socket-path <v>" and
    "--socket-path=<v>"): keep it unchanged if it exists; otherwise
    try <proc_root>/<pid>/root + <value> for each codeg-server pid and
    use the first that exists (logging one line); if none exists, keep
    the original value (logging one line). Proc root comes from
    CODEG_PROC_ROOT (default /proc) so tests can inject a fake tree.
    With no --socket-path (or no value) argv is returned unchanged.
    Long term, giving codeg's /tmp a shared volume at rebuild time
    makes this rewrite a no-op (the direct path then exists).
    """
    new_argv, _diag = _rewrite_socket_path_with_diagnostic(argv)
    return new_argv


def _rewrite_socket_path_with_diagnostic(argv):
    """As _rewrite_socket_path, also returning diagnostic strings.

    Diagnostics explain, per --socket-path value, where a candidate
    was found or (on failure) what was searched, so Proxy can answer
    broker tools with a clear error instead of forwarding them to
    codeg-mcp to die with an opaque "os error 2".
    """
    argv = list(argv)
    diagnostics = []
    # Fast path: no usable --socket-path value -> unchanged, no proc scan.
    has_value = False
    for i, a in enumerate(argv):
        if a == "--socket-path" and i + 1 < len(argv) and argv[i + 1]:
            has_value = True
            break
        if a.startswith("--socket-path=") and a[len("--socket-path="):]:
            has_value = True
            break
    if not has_value:
        return argv, diagnostics
    proc_root = _proc_root()

    def rewritten(orig):
        if not orig or os.path.exists(orig):
            diagnostics.append("orig=%s exists directly" % orig)
            return orig
        cand, diag = _find_socket_via_proc(orig, proc_root)
        if cand is not None:
            log("socket-path rewrite: %s -> %s (%s; codeg "
                "containerized, UDS in container /tmp)" % (orig, cand, diag))
            diagnostics.append(diag)
            return cand
        log("MCP-SOCKET-MISSING socket-path not found via %s (%s); keeping "
            "%s: broker tools (check_user_feedback, get_session_info) will "
            "fail with os error 2 until the delegation socket is reachable "
            "from here; lane_notify/workspace_* are unaffected"
            % (proc_root, diag, orig))
        diagnostics.append(diag)
        return orig

    out = []
    i = 0
    while i < len(argv):
        a = argv[i]
        if a == "--socket-path" and i + 1 < len(argv):
            out.append(a)
            out.append(rewritten(argv[i + 1]))
            i += 2
            continue
        if a.startswith("--socket-path="):
            orig = a[len("--socket-path="):]
            out.append("--socket-path=" + (rewritten(orig) if orig else orig))
            i += 1
            continue
        out.append(a)
        i += 1
    return out, diagnostics


def _extract_socket_path(argv):
    """Last --socket-path value in argv ("" if none/unusable)."""
    value = ""
    i = 0
    while i < len(argv):
        a = argv[i]
        if a == "--socket-path" and i + 1 < len(argv):
            value = argv[i + 1]
            i += 2
            continue
        if a.startswith("--socket-path="):
            value = a[len("--socket-path="):]
        i += 1
    return value


# Tools served by the real codeg-mcp that round-trip to the codeg
# delegation broker over --socket-path. When that socket is missing
# they would otherwise surface only "broker round-trip failed: ...
# (os error 2)" (check_user_feedback, 2026-12-15; get_session_info,
# 2026-12-16) with no hint which path was searched. Proxy answers these
# locally with a clear error (see broker_unavailable) instead of
# forwarding them.
BROKER_TOOLS = frozenset({"check_user_feedback", "get_session_info"})


def _broker_socket_state(socket_path):
    """Classify a broker socket path without collapsing error causes.

    Returns (state, detail):
      "present" -- path resolves; the call may proceed.
      "missing" -- ENOENT/ENOTDIR; fail soft with a clear unavailable
                   status instead of letting os error 2 bubble.
      "denied"  -- EACCES/EPERM; preserve it as a real permission error
                   (never disguise it as a missing socket).
      "error"   -- any other OSError; preserve the original detail.
    """
    try:
        os.stat(socket_path)
    except OSError as e:
        if isinstance(e, PermissionError) or e.errno in (
                errno.EACCES, errno.EPERM):
            return "denied", str(e)
        if e.errno in (errno.ENOENT, errno.ENOTDIR):
            return "missing", str(e)
        return "error", str(e)
    return "present", ""


def broker_unavailable(name, socket_path, diagnostic=""):
    """Clear local error for a broker tool whose socket is missing.

    Returns None when the call may proceed (tool is not a broker tool,
    no socket was configured, or the socket path exists at call time
    -- so a broker that comes back later recovers automatically).

    Missing file/directory (ENOENT/ENOTDIR) degrades to an explicit
    unavailable result rather than forwarding and bubbling os error 2.
    Permission errors (EACCES/EPERM) stay permission errors: they are
    surfaced with the original detail and never reported as "does not
    exist".
    """
    if name not in BROKER_TOOLS or not socket_path:
        return None
    state, stat_detail = _broker_socket_state(socket_path)
    if state == "present":
        return None
    if state == "denied":
        return text_result(
            "%s unavailable: cannot check broker socket %s: permission "
            "denied (%s). Not treated as a missing socket; fix ownership/"
            "permissions for the delegation socket so mcp-relay can "
            "stat/connect, then retry."
            % (name, socket_path, stat_detail), True)
    if state == "error":
        return text_result(
            "%s unavailable: cannot check broker socket %s: %s. "
            "Original filesystem error preserved; fix it, then retry."
            % (name, socket_path, stat_detail), True)
    detail = (": %s" % diagnostic) if diagnostic else ""
    return text_result(
        "%s unavailable: broker socket unavailable: %s does not exist "
        "(broker round-trip would fail with os error 2). Searched via "
        "proc roots for the codeg-server delegation socket%s. Fix: "
        "make the codeg delegation broker socket reachable from "
        "mcp-relay (pid: host so /proc/<codeg-server pid>/root is "
        "visible, or a shared /tmp volume between the codeg and "
        "mcp-relay containers), then retry; workspace/lane tools are "
        "unaffected." % (name, socket_path, detail), True)


# Alias: the argv-level operation, parallel to _strip_parent_pid.
_rewrite_socket_argv = _rewrite_socket_path


def mcp_unavailable_error(mid, reason):
    """JSON-RPC error for a non-tool request that needs codeg-mcp."""
    return {"jsonrpc": "2.0", "id": mid,
            "error": {"code": -32603,
                      "message": "codeg-mcp unavailable: %s" % reason}}


class Proxy:
    def __init__(self):
        self.out_lock = threading.Lock()
        self.child_lock = threading.Lock()
        self.pending = {}
        self.pending_lock = threading.Lock()
        self.init_ids = set()
        # The native codeg-mcp child is optional: workspace_* and
        # lane_notify are implemented here.  A dead child (missing
        # delegation socket, binary crash, ...) must degrade only the
        # codeg-backed tools, never take this whole MCP server down.
        self.child = None
        self.child_dead = threading.Event()
        self.child_dead_reason = ""
        self.dead_lock = threading.Lock()
        os.makedirs(STATE, exist_ok=True)
        self.started = time.time()
        err = open(os.path.join(STATE, "codeg-mcp-workspace-child.log"), "ab", buffering=0)
        env = dict(os.environ)
        env["HOME"] = LOCAL_HOME
        env.setdefault("WORKSPACE_ALLOW_CONTROL_BASH", "1" if CONTROL_BASH else "0")
        child_argv = _strip_parent_pid(sys.argv[1:])
        if len(child_argv) != len(sys.argv[1:]):
            log("stripped --parent-pid from codeg-mcp argv (host PID namespace)")
        child_argv = _strip_lane_feature(child_argv)
        # Logs itself when it rewrites (or fails to find) a socket path.
        child_argv, _sock_diags = _rewrite_socket_path_with_diagnostic(child_argv)
        # Broker gate for broker-backed tools (check_user_feedback,
        # get_session_info): remember the (possibly rewritten) socket
        # path + why, checked again at call time.
        self.broker_socket = _extract_socket_path(child_argv)
        self.broker_diag = "; ".join(_sock_diags)
        spawn_error = None
        if self.broker_socket:
            # A socket that is already missing/denied cannot serve the
            # codeg-backed tools.  Do not spawn a child that is doomed to
            # exit (and used to take the aggregator with it); keep the
            # lane/workspace surface alive and fail loud per tool call.
            state, detail = _broker_socket_state(self.broker_socket)
            if state != "present":
                spawn_error = ("delegation socket unavailable: %s (%s%s)"
                               % (self.broker_socket, state,
                                  (": " + detail) if detail else ""))
                log("MCP-SOCKET-MISSING socket=%s state=%s diag=%s; "
                    "not spawning codeg-mcp (lane_notify/workspace_* "
                    "stay available)" %
                    (self.broker_socket, state, self.broker_diag))
        if spawn_error is None:
            try:
                self.child = subprocess.Popen(
                    [MCP_BIN] + child_argv,
                    stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=err,
                    bufsize=0, close_fds=True, cwd=LOCAL_HOME, env=env,
                )
            except Exception as e:
                spawn_error = "spawn failed: %s: %s" % (type(e).__name__, e)
        if spawn_error is not None:
            self._mark_child_dead(spawn_error)
        else:
            threading.Thread(target=self.reader, daemon=True).start()
            threading.Thread(target=self.watch_child, daemon=True).start()
        threading.Thread(target=self.watch_reload, daemon=True).start()
        log("start pid=%d child=%s remote_cwd=%s local_root=%s control_bash=%s" %
            (os.getpid(), self.child.pid if self.child is not None else "-",
             REMOTE_CWD, LOCAL_ROOT, CONTROL_BASH))

    def _mark_child_dead(self, reason):
        """Record child loss; never exit this process."""
        with self.dead_lock:
            first = not self.child_dead.is_set()
            if first:
                self.child_dead_reason = reason
                self.child_dead.set()
        if first:
            log("MCP-DEGRADED codeg-mcp unavailable: %s; lane_notify and "
                "workspace_* remain available, codeg-backed tools fail with "
                "a clear error" % reason)
        # Always run: a concurrent caller may have set the event first but
        # not drained pending yet; _fail_pending is idempotent (it clears
        # the map under the lock) so in-flight requests are answered once.
        self._fail_pending(reason)

    def _fail_pending(self, reason):
        """Answer every in-flight child request instead of leaving the
        client hanging until its MCP timeout."""
        with self.pending_lock:
            items = list(self.pending.items())
            self.pending.clear()
            self.init_ids.clear()
        for mid, holder in items:
            if holder["event"].is_set():
                continue
            if holder["tool_call"]:
                holder["resp"] = {
                    "jsonrpc": "2.0", "id": mid,
                    "result": text_result(
                        "codeg-mcp unavailable: %s; lane_notify/workspace_* "
                        "are still available" % reason, True)}
            else:
                holder["resp"] = mcp_unavailable_error(mid, reason)
            if holder["auto_emit"]:
                self.emit(holder["resp"])
            holder["event"].set()

    def child_alive(self):
        if self.child_dead.is_set():
            return False
        if self.child is None:
            self._mark_child_dead("codeg-mcp child not started")
            return False
        rc = self.child.poll()
        if rc is not None:
            self._mark_child_dead("child exited code=%s" % rc)
            return False
        return True

    def watch_child(self):
        try:
            self.child.wait()
        except Exception:
            pass
        self._mark_child_dead("child exited code=%s" %
                              getattr(self.child, "returncode", "?"))

    def watch_reload(self):
        while True:
            time.sleep(2)
            try:
                mark = os.stat(RELOAD_MARK).st_mtime
            except OSError:
                continue
            if mark <= self.started:
                continue
            log("reload marker seen; ending old aggregator")
            try:
                sys.stdout.flush()
            except Exception:
                pass
            os._exit(0)

    def emit(self, obj):
        line = json.dumps(obj, separators=(",", ":"), ensure_ascii=False) + "\n"
        with self.out_lock:
            try:
                sys.stdout.write(line)
                sys.stdout.flush()
            except Exception:
                os._exit(0)

    def to_child(self, obj):
        """Forward one message; False (never exit) when the child is gone."""
        if not self.child_alive():
            return False
        line = json.dumps(obj, separators=(",", ":"), ensure_ascii=False) + "\n"
        with self.child_lock:
            if not self.child_alive():
                return False
            try:
                self.child.stdin.write(line.encode())
                self.child.stdin.flush()
            except Exception as e:
                self._mark_child_dead("child write failed: %s" % e)
                return False
        return True

    def reader(self):
        for raw in self.child.stdout:
            try:
                msg = json.loads(raw)
            except Exception:
                continue
            mid = msg.get("id")
            with self.pending_lock:
                swallow = mid is not None and mid in self.init_ids
                if swallow:
                    self.init_ids.discard(mid)
                holder = None if swallow else self.pending.pop(mid, None)
            if swallow:
                # initialize is answered by this aggregator (see run),
                # so the child's copy must not be sent twice.
                continue
            if holder is not None:
                holder["resp"] = msg
                if holder["auto_emit"]:
                    self.emit(msg)
                holder["event"].set()
                continue
            self.emit(msg)
        self._mark_child_dead("child stdout closed")

    def call_child(self, msg, timeout=30):
        if not self.child_alive():
            return None
        holder = {"event": threading.Event(), "resp": None,
                  "auto_emit": False, "tool_call": False}
        with self.pending_lock:
            self.pending[msg.get("id")] = holder
        if not self.to_child(msg):
            with self.pending_lock:
                self.pending.pop(msg.get("id"), None)
            return None
        if not holder["event"].wait(timeout):
            with self.pending_lock:
                self.pending.pop(msg.get("id"), None)
            return None
        return holder["resp"]

    def forward(self, msg):
        """Forward a request, tracking it so child death answers it."""
        mid = msg.get("id")
        if mid is None:
            self.to_child(msg)
            return
        if not self.child_alive():
            self.emit({"jsonrpc": "2.0", "id": mid,
                       "result": text_result(
                           "codeg-mcp unavailable: %s; lane_notify/"
                           "workspace_* are still available"
                           % self.child_dead_reason, True)})
            return
        holder = {"event": threading.Event(), "resp": None,
                  "auto_emit": True,
                  "tool_call": msg.get("method") == "tools/call"}
        with self.pending_lock:
            self.pending[mid] = holder
        if not self.to_child(msg):
            with self.pending_lock:
                still = self.pending.pop(mid, None)
            if still is not None:
                self.emit({"jsonrpc": "2.0", "id": mid,
                           "result": text_result(
                               "codeg-mcp unavailable: %s; lane_notify/"
                               "workspace_* are still available"
                               % self.child_dead_reason, True)})

    def handle_tool(self, mid, name, args):
        res = handle_workspace_tool(name, args)
        self.emit({"jsonrpc": "2.0", "id": mid, "result": res})

    def submit_tool_call(self, mid, name, args):
        # 每次调用独立非 daemon 线程：不设自设并发帽，stdio 结束时等待已接
        # 工具调用回复（SIGTERM 仍由退出路径 os._exit 立即回收）。
        threading.Thread(target=self.handle_tool,
                         args=(mid, name, args), daemon=False).start()

    def initialize_response(self, mid, msg):
        """Answer initialize locally so the MCP server is usable even
        when the native child is gone; the child still gets the same
        initialize (best effort) for its own state."""
        params = msg.get("params") or {}
        version = params.get("protocolVersion") or "2024-11-05"
        instructions = INSTRUCTIONS.format(lp=LOCAL_PREFIX, rp=REMOTE_PREFIX)
        if not self.child_alive():
            instructions += (
                "\n\nDEGRADED: codeg-mcp is unavailable (%s). lane_notify and "
                "workspace_* still work; codeg-backed tool calls return an "
                "explicit error. See workspace-mcp.log."
                % (self.child_dead_reason or "unknown"))
        return {"jsonrpc": "2.0", "id": mid,
                "result": {"protocolVersion": version,
                           "capabilities": {"tools": {"listChanged": False}},
                           "serverInfo": {"name": "codeg-mcp-workspace",
                                          "version": "1"},
                           "instructions": instructions}}

    def run(self):
        for raw in sys.stdin.buffer:
            try:
                msg = json.loads(raw)
            except Exception:
                continue
            method = msg.get("method")
            mid = msg.get("id")
            if method == "initialize" and mid is not None:
                with self.pending_lock:
                    self.init_ids.add(mid)
                self.to_child(msg)
                self.emit(self.initialize_response(mid, msg))
                continue
            if method == "tools/list" and mid is not None:
                resp = self.call_child(msg)
                tools = []
                if resp is not None and isinstance(resp.get("result"), dict):
                    tools = (resp.get("result") or {}).get("tools") or []
                else:
                    log("MCP-DEGRADED tools/list fallback to workspace "
                        "tools: %s" % (self.child_dead_reason or
                                       "codeg-mcp did not answer"))
                names = {t.get("name") for t in tools}
                merged = list(tools)
                for t in WORKSPACE_TOOLS:
                    if t["name"] not in names:
                        merged.append(t)
                self.emit({"jsonrpc": "2.0", "id": mid,
                           "result": {"tools": merged}})
                continue
            if method == "tools/call":
                params = msg.get("params") or {}
                name = params.get("name")
                if name in WORKSPACE_NAMES or name in RETIRED_WORKSPACE_TOOLS:
                    # Retired names are answered locally with a retired
                    # error instead of being forwarded to codeg-mcp.
                    # 独立线程：慢命令不阻塞 MCP 心跳/其他 read。
                    self.submit_tool_call(mid, name,
                                          params.get("arguments") or {})
                    continue
                gate = broker_unavailable(
                    name, getattr(self, "broker_socket", ""),
                    getattr(self, "broker_diag", ""))
                if gate is not None:
                    # Broker socket missing: clear local error instead
                    # of forwarding to codeg-mcp for an os error 2.
                    log("broker gate: %s not forwarded (%s)" %
                        (name, getattr(self, "broker_socket", "")))
                    self.emit({"jsonrpc": "2.0", "id": mid, "result": gate})
                    continue
            self.forward(msg)
        if self.child is not None:
            try:
                self.child.stdin.close()
            except Exception:
                pass


def _sig(_signo, _frame):
    # 慢命令的线程可能还阻塞在 subprocess；直接退出，由 relay/client 重连。
    try:
        sys.stdout.flush()
    except Exception:
        pass
    os._exit(0)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, _sig)
    signal.signal(signal.SIGINT, _sig)
    try:
        Proxy().run()
    except (SystemExit, KeyboardInterrupt):
        pass
