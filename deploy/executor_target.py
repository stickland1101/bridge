#!/usr/bin/python3
"""执行端目标的配置化解析（transcript-sync / codeg-mcp-relay 共用）。

背景：旧执行端地址 8.219.203.228 被写死进 transcript-sync 与 codeg-mcp-relay。
executor-link 泛化已把「目标清单」收敛到一份配置文件
（~/.config/bridge/executor-link.yaml，可用 BRIDGE_EXECUTOR_LINK 覆盖），
Go 侧 internal/executorlink.Load 以 KnownFields(true) 严格解析、fail-closed。

本模块让 Python 面复用同一份配置与同一套语义，避免再写死任何主机：
  - 配置缺失 / targets 为空  -> 返回空列表（调用方据此空转健康，不连任何主机）；
  - 未知字段 / 非法值        -> 抛 ConfigError（fail-closed，调用方据此拒绝启动，
                                绝不静默忽略、绝不回落到写死主机）；
  - 目标 ssh 目的地          -> user@host（port 省略默认 22，user 省略默认 root），
                                与 executorlink.Target.sshDest() 对齐。

注意：本模块只在「配置文件存在且需要解析」时才 import yaml；配置文件缺失时
不依赖 PyYAML，保证「无配置」路径在最小镜像里也能空转。
"""
import os

# 与 internal/executorlink 常量对齐。
SUPPORTED_VERSION = 1
DEFAULT_SSH_PORT = 22
DEFAULT_SSH_USER = "root"

# 顶层 / 各层允许的键（= KnownFields 白名单；出现白名单外的键即 fail-closed）。
_TOP_KEYS = {"version", "targets"}
_TARGET_KEYS = {"name", "host", "port", "user", "forwards", "path_mirrors"}
_FORWARD_KEYS = {"remote_bind", "remote_port", "local_bind", "local_port"}
_PATHMIRROR_KEYS = {"src", "dst", "command"}


class ConfigError(Exception):
    """配置非法（未知字段 / 越界 / 缺必填）。调用方应 fail-closed 拒绝启动。"""


def config_path():
    """默认配置路径，与 cmd/bridge/executorlink.go defaultExecutorLinkConfig 对齐。"""
    p = os.environ.get("BRIDGE_EXECUTOR_LINK")
    if p:
        return p
    home = os.environ.get("HOME") or os.path.expanduser("~")
    return os.path.join(home, ".config", "bridge", "executor-link.yaml")


def _check_keys(obj, allowed, where):
    if not isinstance(obj, dict):
        raise ConfigError("%s 必须是映射（mapping），得到 %s" %
                          (where, type(obj).__name__))
    unknown = set(obj.keys()) - allowed
    if unknown:
        raise ConfigError("%s 含未知字段 %s（fail-closed，允许：%s）" %
                          (where, sorted(unknown), sorted(allowed)))


def _check_port(p, where):
    if not isinstance(p, int) or isinstance(p, bool):
        raise ConfigError("%s 必须是整数，得到 %r" % (where, p))
    if p < 1 or p > 65535:
        raise ConfigError("%s 端口越界 %d（1..65535）" % (where, p))


def parse_config(text):
    """解析并校验配置文本，返回 target 列表（每项 {name,host,port,user,dest}）。

    空文本 / 只有注释 -> 空列表（合法，调用方空转）。
    fail-closed：未知字段或非法值抛 ConfigError。
    """
    try:
        import yaml  # 延迟导入：无配置路径不依赖 PyYAML。
    except Exception as e:  # pragma: no cover - 环境缺 PyYAML 时 fail-closed
        raise ConfigError("无法导入 yaml 解析配置（fail-closed）：%s" % e)

    try:
        doc = yaml.safe_load(text)
    except Exception as e:
        raise ConfigError("YAML 解析失败：%s" % e)

    # 空文档（空文件 / 仅注释）视为无目标配置。
    if doc is None:
        return []

    _check_keys(doc, _TOP_KEYS, "config")

    version = doc.get("version", SUPPORTED_VERSION)
    if version is None:
        version = SUPPORTED_VERSION
    if version != SUPPORTED_VERSION:
        raise ConfigError("不支持的配置版本 %r（当前 %d）" %
                          (version, SUPPORTED_VERSION))

    raw_targets = doc.get("targets") or []
    if not isinstance(raw_targets, list):
        raise ConfigError("targets 必须是列表，得到 %s" % type(raw_targets).__name__)

    targets = []
    seen = set()
    for i, t in enumerate(raw_targets):
        where = "targets[%d]" % i
        _check_keys(t, _TARGET_KEYS, where)
        name = t.get("name")
        if not name:
            raise ConfigError("%s 缺少 name" % where)
        if name in seen:
            raise ConfigError("目标 name 重复 %r" % name)
        seen.add(name)
        host = t.get("host")
        if not isinstance(host, str) or not host.strip():
            raise ConfigError("目标 %r 缺少 host" % name)
        port = t.get("port", DEFAULT_SSH_PORT)
        if port is None:
            port = DEFAULT_SSH_PORT
        _check_port(port, where + ".port")
        user = t.get("user", DEFAULT_SSH_USER)
        if user is None or user == "":
            user = DEFAULT_SSH_USER
        if not isinstance(user, str):
            raise ConfigError("%s.user 必须是字符串" % where)
        # 校验 forwards / path_mirrors 结构（transcript-sync 不使用它们，但同一份
        # 配置要 fail-closed 一致，避免半截配置蒙混过关）。
        for j, f in enumerate(t.get("forwards") or []):
            fw = "%s.forwards[%d]" % (where, j)
            _check_keys(f, _FORWARD_KEYS, fw)
            for k in ("remote_port", "local_port"):
                if k in f:
                    _check_port(f[k], fw + "." + k)
        for j, m in enumerate(t.get("path_mirrors") or []):
            mw = "%s.path_mirrors[%d]" % (where, j)
            _check_keys(m, _PATHMIRROR_KEYS, mw)
            for k in ("src", "dst"):
                v = m.get(k)
                if not isinstance(v, str) or not v.startswith("/"):
                    raise ConfigError("%s.%s 必须绝对路径，得到 %r" % (mw, k, v))
        targets.append({
            "name": name,
            "host": host.strip(),
            "port": port,
            "user": user,
            "dest": "%s@%s" % (user, host.strip()),
        })
    return targets


def load_targets(path=None):
    """从配置文件加载目标列表；文件缺失视为无目标（空列表）。

    文件存在但非法 -> ConfigError（fail-closed）。
    """
    path = path or config_path()
    try:
        with open(path, "r") as f:
            text = f.read()
    except FileNotFoundError:
        return []
    except OSError as e:
        raise ConfigError("读取配置 %s 失败：%s" % (path, e))
    return parse_config(text)


def resolve_targets(env_key="BRIDGE_EXECUTOR", path=None):
    """解析调用方使用的目标列表。

    优先级：显式环境变量（env_key，user@host，端口 22；无写死默认）> 配置文件。
    环境变量为空 / 未设时走配置文件；配置文件缺失或无目标 -> 空列表。
    """
    override = os.environ.get(env_key)
    if override:
        return [{"name": "env", "host": override, "port": DEFAULT_SSH_PORT,
                 "user": "", "dest": override}]
    return load_targets(path)