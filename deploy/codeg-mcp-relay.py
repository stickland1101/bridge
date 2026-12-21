#!/usr/bin/python3
"""Codeg MCP stdio relay (control plane side).

执行端的 claude CLI 需要 codeg 的 host-tools MCP，但 codeg-mcp 必须与 codeg
同机（--parent-pid 是 codeg 的 pid，且 delegation UDS 只在本机）。这里在控制面
本地启动 codeg-mcp，把它的 stdio 通过一条 SSH -R TCP 连接透给执行端。

协议：客户端连上来先发一行 JSON 头，再原样双向搬运 MCP 的 stdio。
  {"secret":"...","args":["--parent-connection-id",...]}
只监听 127.0.0.1，必须带共享密钥；参数按白名单校验，绝不过 shell。
"""
import ast
import hashlib
import hmac
import json
import math
import os
import select
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.parse

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import executor_target  # 配置驱动的执行端目标解析（复用 executor-link 配置面）

LISTEN = os.environ.get("CODEG_MCP_RELAY_LISTEN", "127.0.0.1:18990")
SECRET_FILE = os.environ.get("CODEG_MCP_RELAY_SECRET_FILE",
                             "/home/collin/.local/state/bridge/mcp-relay.secret")
LOG_FILE = os.environ.get("CODEG_MCP_RELAY_LOG",
                          "/home/collin/.local/state/bridge/mcp-relay.log")
# 非 Compose 的默认值仍指向镜像内副本；Compose 显式选择不烘入镜像的
# override 路径，所以该 bind 不见时不会回退。宿主裸跑仍须显式设置 CODEG_MCP_BIN。
MCP_BIN = os.environ.get("CODEG_MCP_BIN", "/usr/local/bin/codeg-mcp-workspace")
MAX_HEADER = 64 * 1024

# 连接上限（MCP-RELAY-CONN-LIMIT-0100）：
#   旧版写死 MAX_CONN=24，但准入按 threading.active_count() > MAX_CONN+2 判。
#   每条连接占 2 个线程（handle + pump），主线程另占 1 个，所以真实上限只是
#   1+2*N > 26 => N<=12（第 13 条即拒），与 18 路 lane 并发带完全错位——
#   2026-12-15 19:09/22:08、12-16 00:49 三次 "too many connections" 爆发同源。
#   改为显式连接槽位计数（见 ConnLimiter），不再以线程总数冒充连接数。
#   默认 0 = 不设自设连接帽（不再用估算并发数预设上限）；
#   可用 CODEG_MCP_RELAY_MAX_CONN（别名 CODEG_MCP_RELAY_MAX_CONNS）显式设正值，非法/非正回落 0。
DEFAULT_MAX_CONN = 0
MAX_CONN_HARD_CAP = 1024


def parse_max_conn(raw, default=DEFAULT_MAX_CONN):
    """解析连接上限配置：空/非法/非正 -> default（默认 0=不设上限）；超过硬顶 -> 硬顶。"""
    if raw is None:
        return default
    try:
        value = int(str(raw).strip())
    except (TypeError, ValueError):
        return default
    if value <= 0:
        return default
    return min(value, MAX_CONN_HARD_CAP)


def _env_max_conn():
    raw = (os.environ.get("CODEG_MCP_RELAY_MAX_CONN") or
           os.environ.get("CODEG_MCP_RELAY_MAX_CONNS") or "")
    return parse_max_conn(raw if str(raw).strip() else None)


MAX_CONN = _env_max_conn()

# MAX_CONN 的语义是“并发连接数”，不是线程数。每条已建立的 MCP 连接固定占
# 2 个 relay 线程（handle + pump），另加 1 个主线程；下面只用于日志口径换算
# 与排查（旧版曾把 active_count() 当连接数，导致有效上限腰斩），绝不参与准入。
THREADS_PER_CONN = 2
RELAY_BASE_THREADS = 1


def relay_thread_budget(limit):
    """连接上限对应的 relay 线程预算（仅口径说明/观测，不作为准入条件）。"""
    return RELAY_BASE_THREADS + THREADS_PER_CONN * int(limit)

# 第二部署容器内存优化（每项 env 可覆盖，独立回滚）：
#   - IO_BUF：每条连接转发缓冲，默认 32768（原 65536），省 ~64KiB/连接。
#   - THREAD_STACK：handle/pump 线程栈，默认 512KiB（原系统默认 8MiB 虚拟），
#     实际 RSS 节省有限但可避免每线程栈预留过大；范围 128KiB..8MiB。
#   - LAZY_SPAWN：默认开。收到并校验元数据后先等客户端首帧再 spawn
#     codeg-mcp 子进程；未初始化的空闲连接不再占一个子进程（预计每连接省
#     数 MiB RSS）。风险：若客户端等待服务端先说话会卡住；MCP 是客户端先发
#     initialize，且可用 CODEG_MCP_RELAY_LAZY_SPAWN=0 回滚旧行为。
DEFAULT_IO_BUF = 32 * 1024
IO_BUF_HARD_CAP = 1024 * 1024
DEFAULT_THREAD_STACK = 512 * 1024
THREAD_STACK_HARD_CAP = 8 * 1024 * 1024


def parse_io_buf(raw, default=DEFAULT_IO_BUF):
    return _parse_bounded_int(raw, default, 4096, IO_BUF_HARD_CAP)


def parse_thread_stack(raw, default=DEFAULT_THREAD_STACK):
    return _parse_bounded_int(raw, default, 128 * 1024, THREAD_STACK_HARD_CAP)


def _parse_bounded_int(raw, default, lo, hi):
    if raw is None:
        return default
    try:
        value = int(str(raw).strip())
    except (TypeError, ValueError):
        return default
    if value <= 0:
        return default
    return max(lo, min(value, hi))


def parse_bool_flag(raw, default):
    if raw is None or str(raw).strip() == "":
        return default
    v = str(raw).strip().lower()
    if v in ("1", "true", "yes", "on"):
        return True
    if v in ("0", "false", "no", "off"):
        return False
    return default


IO_BUF = parse_io_buf(os.environ.get("CODEG_MCP_RELAY_IO_BUF"))
THREAD_STACK = parse_thread_stack(os.environ.get("CODEG_MCP_RELAY_THREAD_STACK"))
LAZY_SPAWN = parse_bool_flag(os.environ.get("CODEG_MCP_RELAY_LAZY_SPAWN"), True)

# 连接生命周期/回收（MCP-RELAY-CONN-LIMIT-1303）：
#   e26bfab 已做显式槽位 + 退出回收，但半开连接、迁移后旧连接、子进程不响应
#   stdin EOF/工具过滤异常仍可永久占槽。这里给每条路径加有界超时与可观测：
#   - HEADER_TIMEOUT：读 JSON 头的累计 deadline（旧版每次 recv 重置 15s）；
#   - FIRST_FRAME_TIMEOUT：懒 spawn 等首帧超时（旧版无超时永久占槽）；
#   - IDLE_TIMEOUT / MAX_AGE：静默/超龄连接主动回收（0 关闭）；
#   - EOF_GRACE：客户端 EOF 后等子进程自然退出，超时强制回收；
#   - SEND_TIMEOUT：对端不读时 send 不得永久阻塞；
#   - STATS_INTERVAL / REJECT_LOG_INTERVAL：周期快照与按原因日志聚合防刷屏。
DEFAULT_HEADER_TIMEOUT = 15.0
DEFAULT_FIRST_FRAME_TIMEOUT = 30.0
DEFAULT_IDLE_TIMEOUT = 1800.0
DEFAULT_MAX_AGE = 12 * 3600.0
DEFAULT_EOF_GRACE = 5.0
DEFAULT_SEND_TIMEOUT = 10.0
DEFAULT_STATS_INTERVAL = 300.0
DEFAULT_REJECT_LOG_INTERVAL = 60.0
TIMEOUT_HARD_CAP = 7 * 24 * 3600.0


def parse_seconds(raw, default, allow_zero=False, lo=0.05, hi=TIMEOUT_HARD_CAP):
    """解析秒级配置：空/非法/负数/NaN/inf -> default；0 仅在 allow_zero 时有效。"""
    if raw is None:
        return default
    s = str(raw).strip()
    if not s:
        return default
    try:
        value = float(s)
    except (TypeError, ValueError):
        return default
    if not math.isfinite(value) or value < 0:
        return default
    if value == 0:
        return 0.0 if allow_zero else default
    return max(lo, min(value, hi))


HEADER_TIMEOUT = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_HEADER_TIMEOUT"), DEFAULT_HEADER_TIMEOUT)
FIRST_FRAME_TIMEOUT = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_FIRST_FRAME_TIMEOUT"),
    DEFAULT_FIRST_FRAME_TIMEOUT)
IDLE_TIMEOUT = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_IDLE_TIMEOUT"), DEFAULT_IDLE_TIMEOUT,
    allow_zero=True)
MAX_AGE = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_MAX_AGE"), DEFAULT_MAX_AGE, allow_zero=True)
EOF_GRACE = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_EOF_GRACE"), DEFAULT_EOF_GRACE,
    allow_zero=True)
SEND_TIMEOUT = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_SEND_TIMEOUT"), DEFAULT_SEND_TIMEOUT)
STATS_INTERVAL = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_STATS_INTERVAL"), DEFAULT_STATS_INTERVAL,
    allow_zero=True, lo=0.1)
REJECT_LOG_INTERVAL = parse_seconds(
    os.environ.get("CODEG_MCP_RELAY_REJECT_LOG_INTERVAL"),
    DEFAULT_REJECT_LOG_INTERVAL, allow_zero=True, lo=0.1)


class ConnLimiter:
    """显式连接槽位：acquire 返回 token，release(token) 幂等回收。

    以前用 active_count() 冒充连接数有两宗罪：一是每连接 2 线程导致有效上限
    腰斩（见上）；二是 pump 线程在 handle 退出后滞留（conn.close() 唤不醒
    阻塞在 recv 的 pump）会永久虚占名额。现在槽位只随连接生灭，handle 的
    finally 里 shutdown(RDWR) 唤醒 pump 并有界 join 后回收槽位，杜绝泄漏。
    token 机制保证重复 release 不会误放别人的槽位。
    MCP-RELAY-CONN-LIMIT-1303 追加：peak/acquired/released/denied 计数供峰值
    口径与拒绝归因（stats 快照），不改变锁与 token 语义。
    """

    def __init__(self, limit):
        self._limit = max(0, int(limit))
        self._active = 0
        self._peak = 0
        self._acquired_total = 0
        self._released_total = 0
        self._denied_total = 0
        self._held = set()
        self._lock = threading.Lock()

    @property
    def limit(self):
        return self._limit

    def acquire(self):
        """占一个槽位并返回 token；已满返回 None（不阻塞）。"""
        token = object()
        with self._lock:
            if self._limit > 0 and self._active >= self._limit:
                self._denied_total += 1
                return None
            self._held.add(token)
            self._active += 1
            if self._active > self._peak:
                self._peak = self._active
            self._acquired_total += 1
            return token

    def release(self, token):
        """回收 token 占的槽位。重复回收/未知 token/None 都是 no-op，返回 False。"""
        if token is None:
            return False
        with self._lock:
            if token not in self._held:
                return False
            self._held.discard(token)
            self._active -= 1
            self._released_total += 1
            return True

    def snapshot(self):
        with self._lock:
            return (self._active, self._limit)

    def stats(self):
        with self._lock:
            return {"active": self._active, "limit": self._limit,
                    "peak": self._peak,
                    "acquired_total": self._acquired_total,
                    "released_total": self._released_total,
                    "denied_total": self._denied_total}


class RelayMetrics:
    """按原因计数 + 时间窗日志聚合：拒绝/回收日志每条原因每窗口只详打一行。

    原始 per-connection reject/reclaim 日志在大量异常/旧连接迁移时会刷屏并
    淹没原因归因。这里：总数与按原因总数精确累加；每原因窗口内首条详打，
    其余只累加 suppressed；窗口结束（下一条事件或周期 flush_due）补一行
    "<kind>-summary reason=... count=... suppressed=... last=..."。
    """

    def __init__(self):
        self._lock = threading.Lock()
        self.window = 60.0
        self._reset_locked()

    def _reset_locked(self):
        self.accepted_total = 0
        self.rejected_total = 0
        self.reclaimed_total = 0
        self.log_suppressed_total = 0
        self.rejects_by_reason = {}
        self.reclaims_by_reason = {}
        self._reject_state = {}
        self._reclaim_state = {}

    def reset(self, window=None):
        with self._lock:
            if window is not None:
                self.window = float(window)
            self._reset_locked()

    def record_accept(self):
        with self._lock:
            self.accepted_total += 1

    def _record(self, kind, reason, msg, now, out):
        if kind == "reject":
            self.rejected_total += 1
            totals = self.rejects_by_reason
            states = self._reject_state
        else:
            self.reclaimed_total += 1
            totals = self.reclaims_by_reason
            states = self._reclaim_state
        totals[reason] = totals.get(reason, 0) + 1
        if now is None:
            now = time.time()
        st = states.get(reason)
        if st is not None and now - st["start"] >= self.window:
            if st["suppressed"] > 0:
                out.append(self._summary_line(kind, reason, st))
            st = None
        if st is None:
            states[reason] = {"start": now, "last": now, "count": 1,
                              "suppressed": 0, "last_msg": msg}
            out.append(msg)
        else:
            st["count"] += 1
            st["suppressed"] += 1
            st["last"] = now
            st["last_msg"] = msg
            self.log_suppressed_total += 1

    def record_reject(self, reason, msg, now=None):
        out = []
        with self._lock:
            self._record("reject", reason, msg, now, out)
        for line in out:
            log(line)

    def record_reclaim(self, reason, msg, now=None):
        out = []
        with self._lock:
            self._record("reclaim", reason, msg, now, out)
        for line in out:
            log(line)

    def _summary_line(self, kind, reason, st):
        fmt = "%Y-%m-%dT%H:%M:%S"
        return ("%s-summary reason=%s count=%d suppressed=%d window=%.1fs "
                "first=%s last=%s last_msg=%s" % (
                    kind, reason, st["count"], st["suppressed"],
                    self.window,
                    time.strftime(fmt, time.localtime(st["start"])),
                    time.strftime(fmt, time.localtime(st["last"])),
                    st["last_msg"]))

    def flush_due(self, now=None):
        if now is None:
            now = time.time()
        out = []
        with self._lock:
            for kind, states in (("reject", self._reject_state),
                                 ("reclaim", self._reclaim_state)):
                for reason in list(states):
                    st = states[reason]
                    if now - st["start"] < self.window:
                        continue
                    if st["suppressed"] > 0:
                        out.append(self._summary_line(kind, reason, st))
                    del states[reason]
        for line in out:
            log(line)
        return len(out)

    def snapshot(self):
        with self._lock:
            return {
                "accepted_total": self.accepted_total,
                "rejected_total": self.rejected_total,
                "reclaimed_total": self.reclaimed_total,
                "rejects_by_reason": dict(self.rejects_by_reason),
                "reclaims_by_reason": dict(self.reclaims_by_reason),
                "log_suppressed_total": self.log_suppressed_total,
            }


METRICS = RelayMetrics()


def log_reject(reason, msg, now=None):
    METRICS.record_reject(reason, msg, now=now)


def log_reclaim(reason, msg, now=None):
    METRICS.record_reclaim(reason, msg, now=now)


def format_metrics(limiter):
    st = limiter.stats()
    snap = METRICS.snapshot()
    return ("stats active=%d limit=%d peak=%d acquired=%d released=%d "
            "denied=%d accepted=%d rejected=%d reclaimed=%d suppressed=%d "
            "threads=%d thread_budget=%d rejects=%s reclaims=%s" % (
                st["active"], st["limit"], st["peak"], st["acquired_total"],
                st["released_total"], st["denied_total"],
                snap["accepted_total"], snap["rejected_total"],
                snap["reclaimed_total"], snap["log_suppressed_total"],
                threading.active_count(), relay_thread_budget(st["limit"]),
                json.dumps(snap["rejects_by_reason"], sort_keys=True),
                json.dumps(snap["reclaims_by_reason"], sort_keys=True)))


def admit_connection(limiter, addr, conn):
    """准入一条连接：占槽成功返回 token；满则带并发/上限打日志并关连接，返回 None。"""
    token = limiter.acquire()
    if token is not None:
        METRICS.record_accept()
        return token
    st = limiter.stats()
    # threads/thread_budget 仅作口径对照：拒绝由连接槽位决定，与线程数无关。
    log_reject("too-many-connections",
               "reject %s: too many connections active=%d peak=%d limit=%d "
               "threads=%d thread_budget=%d"
               % (addr, st["active"], st["peak"], st["limit"],
                  threading.active_count(), relay_thread_budget(st["limit"])))
    try:
        conn.close()
    except Exception:
        pass
    return None

# 工具过滤（2026-12-09 工具路由修复）：codeg-mcp 的 workspace_bash/workspace_sync
# 在 codeg 沙箱文件系统执行（无 /work、非租约 host），pi-remote 会话误选后
# Gate0 假死。租约侧已有 Pi 原生 terminal 执行面，这两个工具对远端会话
# 只产生错误落点，故在 relay 层从 tools/list 摘除并拒绝 tools/call。
# 2026-12-13（LANE-NOTIFY-TOOLSET）：workspace_control_bash 也列入默认封禁。
# 聚合器默认仍会暴露它（WORKSPACE_ALLOW_CONTROL_BASH 默认开），但 lane 工具集
# 要求控制面 bash 保持封禁；两处是叠加关系，relay 在后，以 relay 名单为准。
# lane_notify 不在名单里（只写固定 inbox，必须对 lane 放行）。
# CODEG_MCP_RELAY_BLOCKED_TOOLS 逗号分隔覆盖名单；置空字符串关闭过滤。
BLOCKED_TOOLS = frozenset(
    t.strip() for t in os.environ.get(
        "CODEG_MCP_RELAY_BLOCKED_TOOLS",
        "workspace_bash,workspace_sync,workspace_control_bash"
    ).split(",") if t.strip()
)
MAX_LINE = 16 * 1024 * 1024

# 监听前校验挂载的 aggregator；缺文件或工具表残缺时退出，不让 TCP 健康检查误报。
# check_user_feedback 由原生 codeg-mcp 提供，aggregator 需把它列入 BROKER_TOOLS
# 以便 socket 缺失时明确报错。跳过自检仅供本地调试；生产 Compose 禁止设置。
SKIP_AGGREGATOR_CHECK_ENV = "CODEG_MCP_RELAY_SKIP_AGGREGATOR_CHECK"
REQUIRED_TOOLS = ("lane_notify", "check_user_feedback")


def aggregator_problems(mcp_bin=None, blocked=None):
    """Return startup-blocking problems with MCP_BIN/BLOCKED_TOOLS ([] = OK).

    Inspect Python definitions without importing/executing the aggregator.
    Comments and docstrings mentioning lane_notify do not count.
    """
    path = MCP_BIN if mcp_bin is None else mcp_bin
    blocked_set = BLOCKED_TOOLS if blocked is None else frozenset(blocked)
    problems = []
    for tool in REQUIRED_TOOLS:
        if tool in blocked_set:
            problems.append(
                "BLOCKED_TOOLS blocks required tool %s "
                "(CODEG_MCP_RELAY_BLOCKED_TOOLS=%s)"
                % (tool, ",".join(sorted(blocked_set))))
    if not path or not os.path.isfile(path):
        problems.append(
            "CODEG_MCP_BIN=%r does not exist or is not a regular file; "
            "check the Compose bind of deploy/codeg-mcp-workspace.py" % path)
        return problems
    if not os.access(path, os.X_OK):
        problems.append("CODEG_MCP_BIN=%r is not executable" % path)
    source_limit = 4 * 1024 * 1024
    try:
        with open(path, "rb") as fh:
            source = fh.read(source_limit + 1)
    except OSError as exc:
        problems.append("cannot read CODEG_MCP_BIN=%r: %s" % (path, exc))
        return problems
    if len(source) > source_limit:
        problems.append("aggregator %s exceeds the %d-byte startup check limit"
                        % (path, source_limit))
        return problems
    try:
        module = ast.parse(source, filename=str(path))
    except (SyntaxError, ValueError, RecursionError) as exc:
        problems.append("cannot parse aggregator %s: %s" % (path, exc))
        return problems

    def assignment(name):
        return next((node.value for node in module.body if isinstance(node, ast.Assign)
                     and any(isinstance(t, ast.Name) and t.id == name
                             for t in node.targets)), None)

    def is_string(node, value):
        return isinstance(node, ast.Constant) and node.value == value

    tools = assignment("WORKSPACE_TOOLS")
    if not isinstance(tools, (ast.List, ast.Tuple)) or not any(
            isinstance(entry, ast.Dict) and any(
                is_string(k, "name") and is_string(v, "lane_notify")
                for k, v in zip(entry.keys, entry.values)) for entry in tools.elts):
        problems.append("aggregator %s lacks lane_notify tool definition in WORKSPACE_TOOLS"
                        % path)
    functions = {node.name: node for node in module.body if isinstance(node, ast.FunctionDef)}
    if "lane_notify" not in functions:
        problems.append("aggregator %s lacks lane_notify handler (def lane_notify)" % path)
    dispatch = functions.get("handle_workspace_tool")
    if dispatch is None or not any(
            isinstance(node, ast.Compare) and isinstance(node.left, ast.Name)
            and node.left.id == "name" and len(node.ops) == 1
            and isinstance(node.ops[0], ast.Eq) and is_string(node.comparators[0], "lane_notify")
            for node in ast.walk(dispatch)):
        problems.append("aggregator %s lacks lane_notify dispatch (name == \"lane_notify\")" % path)
    broker = assignment("BROKER_TOOLS")
    if (isinstance(broker, ast.Call) and isinstance(broker.func, ast.Name)
            and broker.func.id == "frozenset" and len(broker.args) == 1):
        broker = broker.args[0]
    if not isinstance(broker, (ast.Set, ast.List, ast.Tuple)) or not any(
            is_string(entry, "check_user_feedback") for entry in broker.elts):
        problems.append(
            "aggregator %s BROKER_TOOLS lacks check_user_feedback "
            "(broker-tool gate definition)" % path)
    return problems

# 沙箱声明（GUGU-ASK-SANDBOX）：lane 可调工具/可访域名以声明为准。
# CODEG_MCP_RELAY_LANE_DECLARATION 指向一份 JSON：
#   {"tools": ["read_file", "delegate_to_agent"], "domains": ["example.com", "*.allowed.test"]}
# 配置后严格模式开启：Tools/Domains 是允许全集，未声明的一律拒绝并指名
# declaration source + field（tools[]/domains[]）。声明文件读不到/解析失败
# 也拒绝，不静默回落成“全放行”。
DECLARATION_ENV = "CODEG_MCP_RELAY_LANE_DECLARATION"
TOOL_STATES_ENV = "CODEG_MCP_RELAY_TOOL_STATES"
GITCRED_FP_ENV = "CODEG_MCP_RELAY_GITCRED_FINGERPRINT"
GITCRED_SRC_ENV = "CODEG_MCP_RELAY_GITCRED_SOURCE"
# 生产接线（LANE-GITCRED-HYGIENE-20261214 / Step1）：控制面投送 staged 凭据后写
# 一份 0600 声明文件（deploy/gitcred_guard.py 的 `issue`），relay 读同一份做
# 指纹 + 来源 + 作用域 + 到期对账。留空 = 只用上面两个 legacy 环境变量（兼容）。
# 声明文件不存在时不开启门禁（多数 lane 本来不用凭据，不能因此全线拒工具）；
# 一旦读到过一次合法声明，之后文件消失按“声明被撤”拒绝（sticky，防蒙混）。
GITCRED_DECL_ENV = "CODEG_MCP_RELAY_GITCRED_DECL"
GITCRED_AUDIT_ENV = "CODEG_MCP_RELAY_GITCRED_AUDIT"
# 可选：控制面签名密钥文件（0600）。配了就要求声明带 sig，否则拒绝——这样
# "换掉 staged 凭据 + 重写一份自洽声明"也过不了门禁（lane 侧无签名密钥）。
GITCRED_HMAC_ENV = "CODEG_MCP_RELAY_GITCRED_HMAC_KEY"
GITCRED_DECL_VERSION = 1
GITCRED_STATE = {"decl": None, "source": None, "audit_warned": False}


def _gitcred_audit(kind, **fields):
    """审计行：只有指纹/路径/判定，不含凭据值。写失败不阻塞转发。"""
    rec = {"ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
           "kind": kind, "component": "codeg-mcp-relay"}
    rec.update({k: v for k, v in fields.items() if v is not None})
    line = json.dumps(rec, ensure_ascii=False, sort_keys=True)
    log("gitcred %s %s" % (kind, line))
    path = os.environ.get(GITCRED_AUDIT_ENV, "").strip()
    if not path:
        return rec
    try:
        os.makedirs(os.path.dirname(path) or ".", mode=0o700, exist_ok=True)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        try:
            os.write(fd, (line + "\n").encode())
        finally:
            os.close(fd)
    except Exception as exc:
        if not GITCRED_STATE["audit_warned"]:
            GITCRED_STATE["audit_warned"] = True
            log("gitcred audit disabled: cannot write %s: %s" % (path, exc))
    return rec


def _gitcred_decl_load(path):
    """读声明；形态问题返回 (None, [(code, value, detail)])，不猜。"""
    try:
        with open(path, "r", encoding="utf-8") as fh:
            decl = json.load(fh)
    except FileNotFoundError:
        return None, [("credential-declaration-missing", path,
                       "declaration file does not exist")]
    except Exception as exc:
        return None, [("credential-declaration-unreadable", path,
                       "cannot parse declaration: %s" % exc)]
    if not isinstance(decl, dict):
        return None, [("credential-declaration-invalid", path,
                       "declaration is not a JSON object")]
    out = []
    if decl.get("version") != GITCRED_DECL_VERSION:
        out.append(("credential-declaration-version", path,
                    "unsupported version %r" % (decl.get("version"),)))
    for field in ("source", "sha256"):
        if not str(decl.get(field) or "").strip():
            out.append(("credential-declaration-invalid", path,
                        "missing required field %s" % field))
    return decl, out


def _gitcred_decl_message(decl):
    return "|".join([
        "gitcred-decl-v1",
        os.path.abspath(str(decl.get("source") or "")),
        str(decl.get("sha256") or "").strip().lower(),
        str(decl.get("repo") or "").strip(),
        str(decl.get("branch") or "*").strip(),
        str(decl.get("expires_at") or "").strip(),
    ])


def _gitcred_signature_check(decl):
    """配了密钥就强制验签；密钥文件读不到也拒（不静默放行）。"""
    key_path = os.environ.get(GITCRED_HMAC_ENV, "").strip()
    if not key_path:
        return None
    try:
        with open(os.path.abspath(key_path), "rb") as fh:
            key = fh.read().strip()
        if not key:
            raise ValueError("empty key file")
    except Exception as exc:
        return ("credential-signature-unavailable", key_path,
                "cannot read control plane signing key: %s" % exc)
    got = str(decl.get("sig") or "").strip().lower()
    if not got:
        return ("credential-signature-missing", "",
                "declaration has no signature but the control plane key is configured")
    want = hmac.new(key, _gitcred_decl_message(decl).encode(),
                    hashlib.sha256).hexdigest()
    if not hmac.compare_digest(got, want):
        return ("credential-signature-invalid", got,
                "signature does not cover this source/sha256/scope/expiry")
    return None


def _gitcred_decl_verify(path, decl, now=None):
    """指纹 + 来源 + 单仓作用域 + 到期 + 权限；只比哈希，不读值。"""
    import re as _re
    now = time.time() if now is None else now
    staged = os.path.abspath(str(decl.get("source") or ""))
    want_sha = str(decl.get("sha256") or "").strip().lower()
    out = []
    if not _re.fullmatch(r"[0-9a-f]{64}", want_sha):
        out.append(("credential-declaration-invalid", path,
                    "sha256 is not 64 hex chars"))
    if not _re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+",
                         str(decl.get("repo") or "")):
        out.append(("credential-scope-missing", decl.get("repo") or "",
                    "declaration must name exactly one repo (owner/name)"))
    try:
        expires = str(decl.get("expires_at") or "")
        if not expires:
            raise ValueError("empty")
        raw = expires[:-1] + "+00:00" if expires.endswith("Z") else expires
        import calendar
        import datetime as _dt
        exp = _dt.datetime.fromisoformat(raw)
        if exp.tzinfo is None:
            exp = exp.replace(tzinfo=_dt.timezone.utc)
        if now >= calendar.timegm(exp.utctimetuple()):
            out.append(("credential-expired", expires,
                        "declaration expired at %s" % expires))
    except Exception as exc:
        out.append(("credential-expiry-invalid", decl.get("expires_at") or "",
                    "cannot parse expires_at: %s" % exc))
    sig = _gitcred_signature_check(decl)
    if sig:
        out.append(sig)
    if out:
        return out
    try:
        actual = credential_fingerprint(staged)
        st = os.stat(staged)
    except FileNotFoundError:
        return [("credential-missing", staged, "staged credential does not exist")]
    except Exception as exc:
        return [("credential-unreadable", staged,
                 "cannot read staged credential: %s" % exc)]
    if actual["sha256"] != want_sha:
        out.append(("credential-fingerprint-mismatch", actual["sha256"],
                    "staged credential changed since approval (declared %s, actual %s)"
                    % (want_sha, actual["sha256"])))
    if st.st_mode & 0o077:
        out.append(("credential-mode-too-open", "%04o" % (st.st_mode & 0o777),
                    "staged credential must not be group/other readable"))
    return out


def _load_declaration():
    path = os.environ.get(DECLARATION_ENV, "").strip()
    if not path:
        return None
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
        if not isinstance(doc, dict):
            raise ValueError("declaration must be a JSON object")
        tools = frozenset(str(t).strip().lower()
                          for t in (doc.get("tools") or []) if str(t).strip())
        domains = frozenset(str(d).strip().lower()
                            for d in (doc.get("domains") or []) if str(d).strip())
        return {"source": path, "tools": tools, "domains": domains, "error": None}
    except Exception as exc:
        return {"source": path, "tools": frozenset(), "domains": frozenset(),
                "error": str(exc)}


def _load_tool_states():
    path = os.environ.get(TOOL_STATES_ENV, "").strip()
    if not path:
        return {}, None
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
        if not isinstance(doc, dict):
            raise ValueError("tool states must be a JSON object")
        return {str(k).strip().lower(): v for k, v in doc.items()}, None
    except Exception as exc:
        return {}, "%s=%s: %s" % (TOOL_STATES_ENV, path, exc)


DECLARATION = _load_declaration()
TOOL_STATES, TOOL_STATES_ERROR = _load_tool_states()


def _norm(name):
    return str(name or "").strip().lower()


def denial_reply(msg, code, field, value, reason, source=""):
    """统一的显式拒绝回复；field/value/source 可定位到缺失的声明。"""
    text = ("sandbox-denied code=%s field=%s value=%s declaration=%s reason=%s"
            % (code, field, value, source, reason))
    reply = {
        "jsonrpc": "2.0",
        "id": msg.get("id") if isinstance(msg, dict) else None,
        "error": {"code": -32602, "message": text},
    }
    return (json.dumps(reply) + "\n").encode()


def tool_policy(name):
    """返回 (allowed, error_reply)；单项开关只影响对应工具。"""
    key = _norm(name)
    if TOOL_STATES_ERROR:
        return False, ("tool-state-unreadable", "tools[]", key,
                       TOOL_STATES_ERROR)
    state = TOOL_STATES.get(key)
    if state and not state.get("enabled", True):
        return False, ("tool-revoked", "tools[]", key,
                       state.get("reason") or "tool permission withdrawn")
    if DECLARATION is not None:
        if DECLARATION["error"]:
            return False, ("declaration-unreadable", "declaration.source", key,
                           DECLARATION["error"])
        if key not in DECLARATION["tools"]:
            return False, ("tool-not-declared", "tools[]", key,
                           "tool %s is not declared in tools[]" % key,
                           DECLARATION["source"])
    if key in BLOCKED_TOOLS:
        return False, ("tool-blocked", "tools[]", key,
                       "tool %s executes in the codeg sandbox filesystem, not on "
                       "the lease; use the native terminal/bash tool instead" % key)
    return True, None


def _walk_urls(value):
    if isinstance(value, str):
        if "://" in value:
            yield value
    elif isinstance(value, dict):
        for item in value.values():
            for url in _walk_urls(item):
                yield url
    elif isinstance(value, (list, tuple)):
        for item in value:
            for url in _walk_urls(item):
                yield url


def domain_policy(arguments):
    """严格模式下逐个 URL 核对 domains[]；未声明则显式报错。"""
    if DECLARATION is None:
        return None
    if DECLARATION["error"]:
        return ("declaration-unreadable", "declaration.source", "",
                DECLARATION["error"])
    for raw in _walk_urls(arguments):
        parsed = urllib.parse.urlsplit(raw)
        host = _norm(parsed.hostname)
        if not host:
            return ("domain-not-declared", "domains[]", raw, "URL has no host",
                    DECLARATION["source"])
        for want in DECLARATION["domains"]:
            if want.startswith("*."):
                suffix = want[2:]
                if host == suffix or host.endswith("." + suffix):
                    break
            elif host == want:
                break
        else:
            return ("domain-not-declared", "domains[]", host,
                    "host %s is not declared in domains[]" % host,
                    DECLARATION["source"])
    return None


def credential_fingerprint(path):
    """staged 凭据的指纹快照（只记录 sha256 + 来源，不记录明文）。"""
    with open(path, "rb") as fh:
        raw = fh.read()
    return {"source": os.path.abspath(path),
            "sha256": hashlib.sha256(raw).hexdigest()}


def verify_staged_credential(path, declared):
    """同意的指纹 vs 装进去的指纹对账；不一致返回错误，调用方必须拒用。"""
    want_source = os.path.abspath(str(declared.get("source") or ""))
    want_hash = str(declared.get("sha256") or "").strip().lower()
    if not want_source or not want_hash:
        return ("credential-decl-missing", "credential.source", str(path),
                "declared credential source/fingerprint is empty")
    try:
        actual = credential_fingerprint(path)
    except Exception as exc:
        return ("credential-unreadable", "credential.source", str(path),
                "cannot read staged credential: %s" % exc)
    if actual["source"] != want_source or actual["sha256"] != want_hash:
        return ("credential-fingerprint-mismatch", "credential.sha256",
                actual["sha256"],
                "staged credential changed since approval (declared %s, actual %s)"
                % (want_hash, actual["sha256"]))
    return None


def credential_decl_policy():
    """生产路径：读控制面写的指纹声明文件（签名/校验时都记审计）。"""
    path = os.environ.get(GITCRED_DECL_ENV, "").strip()
    if not path:
        return None
    path = os.path.abspath(path)
    decl, errors = _gitcred_decl_load(path)
    if decl is None:
        if GITCRED_STATE["decl"] is not None:
            _gitcred_audit("verify", decl=path, ok=False,
                           reason="declaration-disappeared",
                           source=GITCRED_STATE["source"],
                           sha256=GITCRED_STATE["decl"].get("sha256"))
            return ("credential-declaration-disappeared", "credential.source", path,
                    "declaration vanished after a valid approval; refusing", path)
        if errors and errors[0][0] != "credential-declaration-missing":
            _gitcred_audit("verify", decl=path, ok=False, reason=errors[0][0])
            return (errors[0][0], "credential.source", errors[0][1],
                    errors[0][2], path)
        # 还没签发过声明：该 lane 不用 staged 凭据，门禁保持惰性（fail-open,
        # 与改动前的行为一致），但记一行便于对账“为什么没开”。
        _gitcred_audit("verify", decl=path, ok=None, reason="declaration-absent")
        return None
    violations = errors + _gitcred_decl_verify(path, decl)
    if violations:
        code, value, detail = violations[0]
        _gitcred_audit("verify", decl=path, ok=False, reason=code,
                       source=decl.get("source"), sha256=decl.get("sha256"),
                       repo=decl.get("repo"), branch=decl.get("branch"),
                       actual=value if code.endswith("mismatch") else None)
        return (code, "credential.sha256" if "sha256" in code else "credential.source",
                value, detail, path)
    GITCRED_STATE["decl"] = dict(decl)
    GITCRED_STATE["source"] = os.path.abspath(str(decl.get("source") or ""))
    _gitcred_audit("verify", decl=path, ok=True, source=decl.get("source"),
                   sha256=decl.get("sha256"), repo=decl.get("repo"),
                   branch=decl.get("branch"), expires_at=decl.get("expires_at"))
    return None


def credential_policy():
    """仅当声明了期望指纹时启用；换包/换源一律拒绝工具调用。"""
    file_check = credential_decl_policy()
    if file_check:
        return file_check
    want_hash = os.environ.get(GITCRED_FP_ENV, "").strip()
    source = os.environ.get(GITCRED_SRC_ENV, "").strip()
    if not want_hash and not source:
        return None
    return verify_staged_credential(
        source or "/work/gitcred-stage/.git-credentials",
        {"source": source, "sha256": want_hash})


class LaneRegistry:
    """relay 内的一张 lane 表：收权时原地降级，会话记录不删。"""

    def __init__(self):
        self._lanes = {}

    def open(self, lane_id, session_id, tool):
        if not lane_id or not session_id:
            return
        old = self._lanes.get(lane_id)
        if old and old["status"] == "BLOCKED":
            return
        self._lanes[lane_id] = {
            "lane_id": lane_id, "session_id": session_id, "tool": _norm(tool),
            "status": "ACTIVE", "reason": "", "record_preserved": True,
        }

    def get(self, lane_id):
        state = self._lanes.get(lane_id)
        return dict(state) if state else None

    def downgrade_using(self, tool, reason):
        key = _norm(tool)
        out = []
        for state in self._lanes.values():
            if state["status"] == "BLOCKED" or state["tool"] != key:
                continue
            state["status"] = "BLOCKED"
            state["reason"] = "tool %s revoked: %s" % (key, reason)
            state["record_preserved"] = True
            out.append(dict(state))
        return out


LANES = LaneRegistry()


def revoke_tool(name, reason):
    """按工具单项收回权限，并把在飞 lane 原地降级（报 BLOCKED + 原因）。"""
    key = _norm(name)
    TOOL_STATES[key] = {"enabled": False, "reason": reason}
    return LANES.downgrade_using(key, reason)


def restore_tool(name):
    """只恢复单项工具；其他工具始终不受影响。"""
    key = _norm(name)
    state = dict(TOOL_STATES.get(key) or {})
    state["enabled"] = True
    state.pop("reason", None)
    TOOL_STATES[key] = state


def _register_lane(msg, params, name):
    meta = params.get("_meta") if isinstance(params, dict) else None
    meta = meta if isinstance(meta, dict) else {}
    lane_id = meta.get("laneId") or (params.get("laneId") if isinstance(params, dict) else None)
    session_id = (meta.get("sessionId") or
                  (params.get("sessionId") if isinstance(params, dict) else None))
    if lane_id and session_id:
        LANES.open(str(lane_id), str(session_id), name)


def filter_client_line(line):
    """客户端->服务端一行。返回 (转发字节或 None, 回复字节或 None)。"""
    strict = DECLARATION is not None or bool(TOOL_STATES_ERROR)
    try:
        msg = json.loads(line)
    except Exception:
        if strict:
            return None, denial_reply(None, "request-not-json", "request", "",
                                      "cannot inspect JSON under declared sandbox")
        return line, None
    if not isinstance(msg, dict) or msg.get("method") != "tools/call":
        return line, None
    params = msg.get("params") or {}
    name = params.get("name") if isinstance(params, dict) else None
    allowed, denial = tool_policy(name)
    if not allowed:
        reply = denial_reply(msg, denial[0], denial[1], denial[2], denial[3],
                             denial[4] if len(denial) > 4 else "")
        return None, reply
    # 严格模式：域名与 staged 凭据都按声明核对，失败即拒用。
    for check in (domain_policy(params.get("arguments") if isinstance(params, dict) else None),
                  credential_policy()):
        if check:
            reply = denial_reply(msg, check[0], check[1], check[2], check[3],
                                 check[4] if len(check) > 4 else "")
            return None, reply
    _register_lane(msg, params, name)
    return line, None


def filter_server_line(line):
    """服务端->客户端一行：从 tools/list 结果摘除被禁/未声明工具。"""
    if (not BLOCKED_TOOLS and DECLARATION is None and not TOOL_STATES
            and not TOOL_STATES_ERROR):
        return line
    try:
        msg = json.loads(line)
    except Exception:
        return line
    if not isinstance(msg, dict):
        return line
    result = msg.get("result")
    if not isinstance(result, dict):
        return line
    tools = result.get("tools")
    if not isinstance(tools, list):
        return line
    kept = [t for t in tools
            if not (isinstance(t, dict) and
                    (t.get("name") in BLOCKED_TOOLS or
                     not tool_policy(t.get("name"))[0]))]
    if len(kept) == len(tools):
        return line
    result["tools"] = kept
    return (json.dumps(msg) + "\n").encode()


class LineFilter:
    """按行缓冲的过滤泵：跨 chunk 的半行留待下一块；超长行原样透传。"""

    def __init__(self, fn):
        self.fn = fn
        self.buf = b""

    def feed(self, chunk):
        """返回 [(转发字节或 None, 回复字节或 None), ...]。"""
        out = []
        self.buf += chunk
        while True:
            idx = self.buf.find(b"\n")
            if idx < 0:
                if len(self.buf) > MAX_LINE:
                    out.append((self.buf, None))
                    self.buf = b""
                break
            line, self.buf = self.buf[:idx + 1], self.buf[idx + 1:]
            out.append(self.fn(line))
        return out

    def flush(self):
        if not self.buf:
            return []
        tail, self.buf = self.buf, b""
        return [self.fn(tail)]


ALLOWED_FLAGS = {
    "--parent-connection-id", "--socket-path", "--token", "--parent-pid",
    "--features", "--custom-agents", "--disabled-agents",
}
REQUIRED_FLAGS = {"--parent-connection-id", "--socket-path", "--token", "--parent-pid"}


def resolve_executor():
    """codeg-mcp 子进程的 BRIDGE_EXECUTOR：不写死旧执行端。

    codeg-mcp 是单执行端语义（一个 codeg 对应一台执行端）。目标来源优先级：
      1. 环境变量 BRIDGE_EXECUTOR（显式覆盖，无写死默认）；
      2. executor-link 配置：恰好一个 target 时用其 ssh 目的地；
         无 target -> 空串（不设置，绝不回落到写死主机）；
         多个 target -> 用第一个并告警（单执行端语义下的歧义）。
    配置非法时 fail-closed：返回 None，调用方拒绝 spawn。
    """
    try:
        targets = executor_target.resolve_targets()
    except executor_target.ConfigError as e:
        log("executor config invalid (fail-closed): %s" % e)
        return None
    if not targets:
        return ""
    if len(targets) > 1:
        log("multiple executor targets configured (%d); relay is single-executor, "
            "using first %s" % (len(targets), targets[0]["dest"]))
    return targets[0]["dest"]


def log(msg):
    line = "%s %s\n" % (time.strftime("%Y-%m-%dT%H:%M:%S"), msg)
    try:
        if os.path.exists(LOG_FILE) and os.path.getsize(LOG_FILE) > 5 * 1024 * 1024:
            os.replace(LOG_FILE, LOG_FILE + ".1")
        with open(LOG_FILE, "a") as f:
            f.write(line)
    except Exception:
        pass
    try:
        sys.stderr.write(line)
        sys.stderr.flush()
    except Exception:
        pass


def enable_keepalive(conn):
    """尽力开启 TCP keepalive：探测半开/迁移后失联对端（仅支持的系统生效）。"""
    try:
        conn.setsockopt(socket.SOL_SOCKET, socket.SO_KEEPALIVE, 1)
    except Exception:
        pass
    for name, value in (("TCP_KEEPIDLE", 60), ("TCP_KEEPINTVL", 15),
                        ("TCP_KEEPCNT", 4)):
        opt = getattr(socket, name, None)
        if opt is None:
            continue
        try:
            conn.setsockopt(socket.IPPROTO_TCP, opt, value)
        except Exception:
            pass


def send_all(conn, data, timeout=None):
    """有界发送：对端不读时不能永久卡在 sendall（socket 可阻塞或非阻塞）。"""
    if timeout is None:
        timeout = SEND_TIMEOUT
    view = memoryview(data)
    sent = 0
    deadline = (time.monotonic() + timeout) if timeout and timeout > 0 else None
    while sent < len(view):
        if deadline is not None:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError("send timeout")
            try:
                _r, writable, _e = select.select([], [conn], [], remaining)
            except Exception as exc:
                raise ConnectionError("send select failed: %s" % exc)
            if not writable:
                raise TimeoutError("send timeout")
        try:
            n = conn.send(view[sent:])
        except (BlockingIOError, InterruptedError):
            time.sleep(0.01)
            continue
        if n <= 0:
            raise ConnectionError("connection closed during send")
        sent += n


def read_header(conn, timeout=None):
    """读一行 JSON 头。timeout 是整头累计 deadline，防止慢速分块重置超时。"""
    if timeout is None:
        timeout = HEADER_TIMEOUT
    deadline = (time.monotonic() + timeout) if timeout and timeout > 0 else None
    buf = b""
    while b"\n" not in buf:
        if deadline is not None:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError("header timeout")
            conn.settimeout(remaining)
        chunk = conn.recv(4096)
        if not chunk:
            raise EOFError("eof before header")
        buf += chunk
        if len(buf) > MAX_HEADER:
            raise ValueError("header too large")
    line, rest = buf.split(b"\n", 1)
    try:
        return json.loads(line.decode("utf-8")), rest
    except Exception as exc:
        raise ValueError("bad header: %s" % exc)


def validate_args(args):
    if not isinstance(args, list) or len(args) < 8 or len(args) > 32 or len(args) % 2:
        return None
    seen = {}
    i = 0
    while i < len(args):
        flag, value = args[i], args[i + 1]
        if flag not in ALLOWED_FLAGS or not isinstance(value, str):
            return None
        if not value or "\n" in value or "\r" in value or len(value) > 4096:
            return None
        seen[flag] = value
        i += 2
    if not REQUIRED_FLAGS.issubset(seen):
        return None
    if not seen["--parent-pid"].isdigit() or int(seen["--parent-pid"]) <= 0:
        return None
    if not seen["--socket-path"].startswith("/tmp/codeg-delegation-"):
        return None
    if not (8 <= len(seen["--token"]) <= 256):
        return None
    return seen


def redact(args):
    out = []
    i = 0
    while i < len(args):
        out.append(args[i])
        if i + 1 < len(args):
            out.append("<redacted>" if args[i] == "--token" else args[i + 1])
        i += 2
    return " ".join(out)


def read_secret():
    with open(SECRET_FILE, "r") as f:
        return f.read().strip()


def pump(conn, child, send_lock, state=None, lf=None):
    if lf is None:
        lf = LineFilter(filter_client_line)
    try:
        while True:
            try:
                readable, _w, _e = select.select([conn], [], [], 0.25)
            except Exception:
                break
            if not readable:
                continue
            try:
                b = conn.recv(IO_BUF)
            except (BlockingIOError, InterruptedError):
                continue
            except Exception as exc:
                if state is not None:
                    state["pump_error"] = "%s: %s" % (type(exc).__name__, exc)
                break
            if not b:
                break
            if state is not None:
                state["last_activity"] = time.monotonic()
            for fwd, reply in lf.feed(b):
                if fwd:
                    child.stdin.write(fwd)
                    child.stdin.flush()
                if reply:
                    with send_lock:
                        send_all(conn, reply)
        for fwd, reply in lf.flush():
            if fwd:
                child.stdin.write(fwd)
                child.stdin.flush()
            if reply:
                with send_lock:
                    send_all(conn, reply)
    except Exception as exc:
        if state is not None:
            state["pump_error"] = "%s: %s" % (type(exc).__name__, exc)
    finally:
        if state is not None:
            state["client_done_at"] = time.monotonic()
            state["client_done"].set()
        try:
            child.stdin.close()
        except Exception:
            pass


def handle(conn, addr, errlog, limiter=None, slot=None):
    child = None
    pump_thread = None
    pump_started = False
    label = "%s:%s" % addr[:2]
    state = None
    reclaim_reason = None
    try:
        enable_keepalive(conn)
        conn.settimeout(HEADER_TIMEOUT)
        try:
            header, rest = read_header(conn, HEADER_TIMEOUT)
        except TimeoutError:
            log_reject("header-timeout", "reject %s: header timeout" % label)
            return
        except EOFError:
            log_reject("header-eof", "reject %s: eof before header" % label)
            return
        except ValueError as exc:
            reason = "header-too-large" if "too large" in str(exc) else "bad-header"
            log_reject(reason, "reject %s: %s" % (label, exc))
            return
        conn.settimeout(None)
        secret = header.get("secret") if isinstance(header, dict) else None
        if not isinstance(secret, str) or not hmac.compare_digest(secret, read_secret()):
            log_reject("bad-secret", "reject %s: bad secret" % label)
            return
        args = header.get("args")
        if not validate_args(args):
            log_reject("bad-args", "reject %s: bad args" % label)
            return
        cwd = header.get("cwd", "") if isinstance(header, dict) else ""
        home = header.get("home", "") if isinstance(header, dict) else ""
        if not isinstance(cwd, str) or (cwd and (not cwd.startswith("/") or len(cwd) > 4096 or "\n" in cwd)):
            log_reject("bad-cwd", "reject %s: bad cwd" % label)
            return
        if not isinstance(home, str) or (home and (not home.startswith("/") or len(home) > 4096 or "\n" in home)):
            log_reject("bad-home", "reject %s: bad home" % label)
            return
        if LAZY_SPAWN and not rest:
            # 懒 spawn（第二部署内存优化）：MCP 由客户端先发 initialize，
            # 收到首帧（或 EOF）前不占子进程。首帧必须受 FIRST_FRAME_TIMEOUT
            # 约束：此前 settimeout(None) 会让半开客户端永久占槽。
            try:
                conn.settimeout(FIRST_FRAME_TIMEOUT)
                rest = conn.recv(IO_BUF)
            except socket.timeout:
                log_reject("first-frame-timeout",
                           "reject %s: first frame timeout" % label)
                return
            except Exception as exc:
                log_reject("first-frame-error",
                           "reject %s: first frame error: %s: %s"
                           % (label, type(exc).__name__, exc))
                return
            finally:
                try:
                    conn.settimeout(None)
                except Exception:
                    pass
            if not rest:
                log_reject("first-frame-eof",
                           "skip %s: client closed before first frame (lazy spawn)"
                           % label)
                return
        log("spawn %s cwd=%s %s" % (label, cwd or "-", redact(args)))
        executor = resolve_executor()
        if executor is None:
            # fail-closed：配置非法，拒绝 spawn（不带着半截配置继续）。
            log_reject("executor-config-invalid",
                       "reject %s: executor config invalid" % label)
            return
        env = {"HOME": "/home/collin", "PATH": "/usr/local/bin:/usr/bin:/bin",
               "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
               "CODEG_MCP_BIN": "/usr/local/bin/codeg-mcp",
               "CODEG_BRIDGE_CONFIG": "/home/collin/.config/bridge/backends.json",
               "CODEG_REMOTE_CWD": cwd, "CODEG_REMOTE_HOME": home}
        if executor:
            # 目标来自配置/显式 env；无目标时不设置（不写死旧执行端）。
            env["BRIDGE_EXECUTOR"] = executor
        child = subprocess.Popen(
            [MCP_BIN] + args,
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=errlog,
            bufsize=0, close_fds=True, cwd="/home/collin",
            env=env,
        )
        # 头部同包携带的 rest 也必须过 LineFilter：直接写 child.stdin 会绕过
        # tools/call 过滤；且半行 rest 若绕过缓冲，续行会被当独立行检查，破坏
        # 行边界。这里的 lf 继续交给 pump 复用，半行缓冲跨 rest/后续 chunk。
        send_lock = threading.Lock()
        client_lf = LineFilter(filter_client_line)
        if rest:
            for fwd, reply in client_lf.feed(rest):
                if fwd:
                    child.stdin.write(fwd)
                    child.stdin.flush()
                if reply:
                    with send_lock:
                        send_all(conn, reply)
        # 之后 socket 用非阻塞 recv/send：select 循环里可随时检查 idle/max-age/
        # client EOF 宽限，写死对端也不会在 sendall 上永久卡住。
        try:
            conn.setblocking(False)
        except Exception:
            pass
        now = time.monotonic()
        state = {"last_activity": now, "spawn_started": now,
                 "client_done": threading.Event(), "client_done_at": None}
        pump_thread = threading.Thread(
            target=pump, args=(conn, child, send_lock, state, client_lf), daemon=True)
        pump_thread.start()
        pump_started = True
        lf = LineFilter(lambda line: (filter_server_line(line), None))
        while True:
            now = time.monotonic()
            if IDLE_TIMEOUT > 0 and now - state["last_activity"] >= IDLE_TIMEOUT:
                reclaim_reason = "idle-timeout"
                break
            if MAX_AGE > 0 and now - state["spawn_started"] >= MAX_AGE:
                reclaim_reason = "max-age"
                break
            done_at = state.get("client_done_at")
            if done_at is not None and now - done_at >= EOF_GRACE:
                reclaim_reason = ("pump-error" if state.get("pump_error")
                                  else "client-eof-grace")
                break
            try:
                readable, _w, _e = select.select([child.stdout], [], [], 0.25)
            except Exception:
                reclaim_reason = "stdout-select-error"
                break
            if not readable:
                continue
            b = child.stdout.read(IO_BUF)
            if not b:
                break
            state["last_activity"] = time.monotonic()
            items = lf.feed(b) + lf.flush()
            for fwd, _reply in items:
                if not fwd:
                    continue
                try:
                    with send_lock:
                        send_all(conn, fwd)
                except Exception:
                    reclaim_reason = "client-send-failed"
                    break
            if reclaim_reason:
                break
        if reclaim_reason:
            log_reclaim(reclaim_reason,
                        "reclaim %s: reason=%s" % (label, reclaim_reason))
    except Exception as e:
        if reclaim_reason is None:
            reclaim_reason = "handler-error"
        log_reclaim(reclaim_reason,
                    "reclaim %s: reason=%s detail=%s: %s"
                    % (label, reclaim_reason, type(e).__name__, e))
        log("error %s: %s: %s" % (label, type(e).__name__, e))
    finally:
        # 回收顺序（防泄漏，MCP-RELAY-CONN-LIMIT-0100/1303）：关 child stdin、
        # 需回收时 terminate child、shutdown(RDWR) 唤醒 select/recv 中的 pump、
        # 关 child stdout、有界 join pump、有界 wait child（超时 kill）、关连接，
        # 最后幂等释放槽位。早退/异常路径同样走这里，槽位必还。
        try:
            if child is not None:
                try:
                    child.stdin.close()
                except Exception:
                    pass
                if reclaim_reason:
                    try:
                        child.terminate()
                    except Exception:
                        pass
            try:
                conn.shutdown(socket.SHUT_RDWR)
            except Exception:
                pass
            if child is not None:
                try:
                    child.stdout.close()
                except Exception:
                    pass
            # 线程启动失败时 pump_thread 未启动，join 会抛 RuntimeError；
            # 只有真正启动过才 join，且 join 异常不得阻断槽位回收。
            if pump_thread is not None and pump_started:
                try:
                    pump_thread.join(timeout=2)
                except Exception:
                    pass
            if child is not None:
                try:
                    child.wait(timeout=1 if reclaim_reason else 5)
                except Exception:
                    try:
                        child.kill()
                        child.wait(timeout=2)
                    except Exception:
                        pass
                log("exit %s code=%s" % (label, child.returncode))
            try:
                conn.close()
            except Exception:
                pass
        finally:
            if limiter is not None:
                limiter.release(slot)


def main():
    # Fail-loud startup gate (see aggregator_problems): never listen with a
    # missing/stale aggregator or BLOCKED_TOOLS that strips lane_notify /
    # check_user_feedback -- that failure mode was silent tool loss behind a
    # green TCP healthcheck.
    if os.environ.get(SKIP_AGGREGATOR_CHECK_ENV, "").strip() == "1":
        log("WARNING: %s=1 set; aggregator startup check SKIPPED "
            "(explicit opt-out for tests/debug only)" % SKIP_AGGREGATOR_CHECK_ENV)
    else:
        problems = aggregator_problems()
        if problems:
            for problem in problems:
                log("ERROR: mcp-relay aggregator check failed: %s" % problem)
            log("refusing to listen with an incomplete aggregator; "
                "verify the repo override bind and recreate mcp-relay "
                "(see deploy/docker/README.control-compose.md)")
            return 1
    try:
        threading.stack_size(THREAD_STACK)
    except (ValueError, RuntimeError):
        pass
    host, port = LISTEN.rsplit(":", 1)
    srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind((host, int(port)))
    srv.listen(max(128, MAX_CONN))
    srv.settimeout(1.0)
    signal.signal(signal.SIGPIPE, signal.SIG_IGN)
    dump_flag = threading.Event()

    def _on_usr1(_signum, _frame):
        dump_flag.set()

    try:
        signal.signal(signal.SIGUSR1, _on_usr1)
    except Exception:
        pass
    limiter = ConnLimiter(MAX_CONN)
    log("listening %s (mcp=%s) max_conn=%d (connections, not threads; "
        "thread_budget=%d = %d base + %d per conn) header_timeout=%.1f "
        "first_frame_timeout=%.1f idle_timeout=%.1f max_age=%.1f "
        "eof_grace=%.1f send_timeout=%.1f stats_interval=%.1f "
        "reject_log_interval=%.1f" % (
            LISTEN, MCP_BIN, MAX_CONN, relay_thread_budget(MAX_CONN),
            RELAY_BASE_THREADS, THREADS_PER_CONN, HEADER_TIMEOUT,
            FIRST_FRAME_TIMEOUT, IDLE_TIMEOUT, MAX_AGE, EOF_GRACE,
            SEND_TIMEOUT, STATS_INTERVAL, REJECT_LOG_INTERVAL))
    errlog = open(LOG_FILE + ".child", "ab", buffering=0)
    last_stats = time.monotonic()
    while True:
        now_mono = time.monotonic()
        if dump_flag.is_set():
            dump_flag.clear()
            log("signal SIGUSR1 %s" % format_metrics(limiter))
        if STATS_INTERVAL > 0 and now_mono - last_stats >= STATS_INTERVAL:
            last_stats = now_mono
            if limiter.snapshot()[0] > 0:
                log(format_metrics(limiter))
        METRICS.flush_due(now=time.time())
        try:
            conn, addr = srv.accept()
        except (socket.timeout, InterruptedError):
            continue
        except Exception as e:
            log("accept error: %s: %s" % (type(e).__name__, e))
            time.sleep(0.1)
            continue
        slot = admit_connection(limiter, addr, conn)
        if slot is None:
            continue
        try:
            threading.Thread(target=handle, args=(conn, addr, errlog, limiter, slot),
                             daemon=True).start()
        except Exception as e:
            limiter.release(slot)
            log_reject("cannot-start-handler",
                       "reject %s: cannot start handler: %s" % (addr, e))
            try:
                conn.close()
            except Exception:
                pass


if __name__ == "__main__":
    sys.exit(main())
