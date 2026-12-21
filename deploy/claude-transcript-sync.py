#!/usr/bin/python3
"""Claude transcript 双向同步：控制面 ~/.claude/projects ↔ 执行端会话 HOME.

执行端 CLI 的 HOME 由 `bridge serve -child-home` 决定（默认 /tmp，持久盘部署常
指向 /work/.home 之类），transcript 位于 `<child-home>/.claude/projects`。控制面
codeg adapter 的 --resume / load_session 需要同一份文件，所以：
  - 控制面 -home-collin-<x>  ↔  执行端 -work-<x>   （bridge path_map /home/collin -> /work）
  - 其它目录同名同步（-tmp-* 等）

两条访问路径，按 mount namespace 自动选择：
  - 共享挂载（如 /work 从 host bind 进容器）：host 路径与 `/proc/<serve-pid>/root`
    下的 inode 相同，直接用 **host 的 rsync**（增量），host 侧路径为
    `/proc/<pid>/root<容器内绝对路径>`。
  - 容器私有挂载（如 Docker 默认 tmpfs /tmp）：`/proc/<pid>/root` 只保证 host
    的 stat/ls 可读，rsync 会沿 magic link 解析到 host 同名路径而失败；此时用
    `nsenter -t <pid> -m` 进容器跑 BusyBox 的 find/stat/tar，只传输有变化的文件
    （批量 tar，不依赖容器安装 rsync）。push 时用 nsenter `-S/-G` 以会话 owner
    身份落盘，避免 root-owned transcript 让 CLI 无法追加。

serve PID / child-home 不缓存到进程退出：
  - 每 REDISCOVER_SECONDS 秒重新发现一次；
  - 任一轮同步失败立即作废缓存并重新发现。
发现时用锚定 regex + /proc/<pid>/cmdline 校验 argv（argv[0] 必须是 bridge、
argv[1] 必须是 serve），避免 pgrep 误匹配命令文本里含 "bridge serve" 的
ssh/bash；容器重建、serve 重启后都能自动跟到新 PID。

由 offload-keepalive.sh 常驻；每 3s 一轮增量同步。只复制更新的文件，不删除。
"""
import json
import os
import shlex
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import executor_target  # 配置驱动的执行端目标解析（复用 executor-link 配置面）

# 执行端 ssh 目标不再写死：由 executor_target 从 executor-link 配置解析
# （BRIDGE_EXECUTOR_LINK 或 ~/.config/bridge/executor-link.yaml），或用
# BRIDGE_EXECUTOR 显式覆盖。无目标时 _ACTIVE["host"] 为 None，主循环空转。
_ACTIVE = {"host": None, "port": executor_target.DEFAULT_SSH_PORT}
LOCAL_ROOT = os.path.expanduser("~/.claude/projects")
STATE = os.path.expanduser("~/.local/state/bridge")
LOG = os.path.join(STATE, "claude-transcript-sync.log")
SSH_BASE = [
    "ssh", "-o", "StrictHostKeyChecking=accept-new", "-o", "BatchMode=yes",
    "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15",
    "-o", "ControlMaster=auto",
    "-o", "ControlPath=/tmp/claude-transcript-sync-%r@%h:%p",
    "-o", "ControlPersist=60",
]


def ssh_base():
    """当前目标的 ssh 选项；非 22 端口追加 -p（目标来自配置，不写死）。"""
    base = list(SSH_BASE)
    port = _ACTIVE.get("port") or executor_target.DEFAULT_SSH_PORT
    if port != executor_target.DEFAULT_SSH_PORT:
        base += ["-p", str(port)]
    return base


def rsync_base():
    return ["rsync", "-a", "--update", "--timeout=30",
            "-e", " ".join(ssh_base())]

DEFAULT_CHILD_HOME = "/tmp"
REDISCOVER_SECONDS = 60
RETRY_SECONDS = 5
# 反向补缺每 N 轮跑一次（每轮约 3s，20 轮约 60s）。
BACKFILL_EVERY_CYCLES = 20
_cycle_count = 0
LOG_THROTTLE_SECONDS = 60
# 锚定 argv[0] 的完整路径，避免匹配 "ssh host pgrep -f bridge serve" 这类命令文本
PGREP_PATTERN = r"^[^ ]*/bridge[[:space:]]serve([[:space:]]|$)"
# BusyBox find/stat 不支持 -printf；用 | 分隔，transcript 路径不含该字符
TAR_LIST_SCRIPT = ('exec /usr/bin/find "$1" -type f '
                   '-exec /bin/stat -c \'%s|%Y|%n\' {} +')
# 测试目录不同步，避免把日志/临时会话到处复制
SKIP_PREFIXES = ("-tmp-claude-offload-test", "-tmp-claude-offload-final")

_last_log = {}


def log(msg, key=None, throttle=LOG_THROTTLE_SECONDS):
    """写日志；相同 key 的相同消息在 throttle 秒内只写一次，避免 3s 刷屏。"""
    msg = msg.replace("\r", " ").replace("\n", " | ")
    now = time.time()
    k = key if key is not None else msg
    prev = _last_log.get(k)
    if prev is not None and prev[0] == msg and now - prev[1] < throttle:
        return
    _last_log[k] = (msg, now)
    try:
        if os.path.exists(LOG) and os.path.getsize(LOG) > 2 * 1024 * 1024:
            os.replace(LOG, LOG + ".1")
        with open(LOG, "a") as f:
            f.write("%s %s\n" % (time.strftime("%Y-%m-%dT%H:%M:%S"), msg))
    except Exception:
        pass


def ssh(args, timeout=20):
    host = _ACTIVE["host"]
    if host is None:
        return 1, "", "no executor target configured"
    try:
        r = subprocess.run(ssh_base() + [host] + args, capture_output=True,
                           text=True, timeout=timeout, stdin=subprocess.DEVNULL)
        return r.returncode, r.stdout, r.stderr
    except Exception as e:
        return 1, "", str(e)


def proc_root(pid, path):
    """host 侧访问容器内路径：/proc/<pid>/root + 容器内绝对路径。"""
    return "/proc/%d/root%s" % (pid, path)


def nsenter_cmd(pid, script, *args, **kwargs):
    """构造在目标 mount namespace 里执行的 shell 命令（host 上由 ssh 执行）。"""
    uid = kwargs.get("uid")
    gid = kwargs.get("gid")
    parts = ["/usr/bin/nsenter", "-t", str(pid), "-m"]
    if uid is not None and gid is not None:
        parts += ["-S", str(uid), "-G", str(gid)]
    parts += ["/bin/sh", "-c", shlex.quote(script), "sh"]
    parts += [shlex.quote(arg) for arg in args]
    return " ".join(parts)


def reset_ssh_master():
    """容器重建后旧 ControlMaster 可能挂死；重连前显式退出一次。"""
    host = _ACTIVE["host"]
    if host is None:
        return
    try:
        subprocess.run(ssh_base() + ["-O", "exit", host], capture_output=True,
                       text=True, timeout=10, stdin=subprocess.DEVNULL)
    except Exception:
        pass


def read_argv(pid):
    """精确读取 argv，不解析 pgrep/ps 的输出。"""
    rc, out, _ = ssh(["tr '\\0' '\\n' < /proc/%d/cmdline" % pid], timeout=10)
    if rc != 0:
        return None
    return [line for line in out.splitlines() if line]


def is_serve_argv(argv):
    return (bool(argv) and len(argv) >= 2
            and os.path.basename(argv[0]) == "bridge" and argv[1] == "serve")


def flag_value(argv, flag):
    for i, arg in enumerate(argv):
        if arg == flag and i + 1 < len(argv):
            return argv[i + 1]
        if arg.startswith(flag + "="):
            return arg[len(flag) + 1:]
    return None


def roots_for(child_home):
    home = (child_home or DEFAULT_CHILD_HOME).rstrip("/") or "/"
    primary = (home + "/.claude/projects") if home != "/" else "/.claude/projects"
    roots = [primary]
    legacy = DEFAULT_CHILD_HOME + "/.claude/projects"
    if primary != legacy:
        roots.append(legacy)  # 兼容切换 child-home 之前写下的旧会话
    return roots


def env_roots():
    raw = os.environ.get("BRIDGE_REMOTE_PROJECTS", "")
    return [item for item in (x.strip() for x in raw.split(",")) if item]


def remote_exists(pid, path):
    rc, _, _ = ssh(["/bin/test -d %s" % shlex.quote(proc_root(pid, path))],
                   timeout=10)
    return rc == 0


def same_inode(pid, path):
    """host 同名路径与 /proc/<pid>/root 下路径是否同一 inode。

    相同说明是 bind mount（host rsync 可安全读写）；不同或 host 不可见时
    只能走 nsenter + tar，否则 rsync 会解析 magic link 落到 host 的另一个目录。
    """
    rc1, host_id, _ = ssh(["stat -c '%%d:%%i' %s" % shlex.quote(path)],
                          timeout=10)
    rc2, proc_id, _ = ssh(["stat -c '%%d:%%i' %s" %
                           shlex.quote(proc_root(pid, path))], timeout=10)
    return rc1 == 0 and rc2 == 0 and host_id.strip() == proc_id.strip()


def stat_owner(path):
    rc, out, _ = ssh(["stat -c '%%u:%%g' %s" % shlex.quote(path)], timeout=10)
    if rc != 0:
        return None
    try:
        uid, gid = out.strip().split(":")[:2]
        return int(uid), int(gid)
    except ValueError:
        return None


def remote_owner(pid, path):
    return stat_owner(proc_root(pid, path))


def serve_pids():
    rc, out, _ = ssh(["/usr/bin/pgrep -f %s" % shlex.quote(PGREP_PATTERN)],
                     timeout=10)
    if rc != 0:
        return []
    return [int(x) for x in out.split() if x.isdigit()]


def docker_pid(name):
    fmt = "{{.State.Pid}}"
    rc, out, _ = ssh(["docker inspect -f %s %s" %
                      (shlex.quote(fmt), shlex.quote(name))], timeout=10)
    if rc != 0:
        return None
    value = out.strip()
    return int(value) if value.isdigit() else None


def docker_serve_candidates():
    """pgrep 失效时的兜底：从 docker 容器配置里找 bridge serve 及其 child-home。"""
    rc, out, _ = ssh(["docker ps -q"], timeout=10)
    if rc != 0:
        return []
    fmt = "{{.State.Pid}}|{{json .Config.Entrypoint}}|{{json .Config.Cmd}}"
    candidates = []
    for cid in out.split():
        rc, line, _ = ssh(["docker inspect -f %s %s" %
                           (shlex.quote(fmt), shlex.quote(cid))], timeout=10)
        if rc != 0:
            continue
        try:
            pid_s, entry_s, cmd_s = line.strip().split("|", 2)
            pid = int(pid_s)
            argv = (json.loads(entry_s) or []) + (json.loads(cmd_s) or [])
        except (ValueError, json.JSONDecodeError):
            continue
        if not is_serve_argv(argv):
            continue
        candidates.append((pid, flag_value(argv, "-child-home")))
    return candidates


def discover_target():
    """返回 {pid, child_home, roots[{path,mode}], uid, gid}；找不到返回 None。"""
    roots_override = env_roots()
    home_override = os.environ.get("BRIDGE_CHILD_HOME") or None
    pid_override = os.environ.get("BRIDGE_SERVE_PID") or None
    container = os.environ.get("BRIDGE_EXECUTOR_CONTAINER") or None

    candidates = []  # (pid, child_home_hint, trusted)
    if pid_override:
        try:
            candidates.append((int(pid_override), home_override, True))
        except ValueError:
            log("bad BRIDGE_SERVE_PID=%r" % pid_override, key="discover-env")
    if container:
        pid = docker_pid(container)
        if pid is not None:
            candidates.append((pid, home_override, True))
    if not candidates:
        candidates = [(pid, None, False) for pid in serve_pids()]
    if not candidates:
        candidates = [(pid, home, True) for pid, home in docker_serve_candidates()]

    if not candidates:
        log("no bridge serve process found on %s" % _ACTIVE["host"], key="discover-missing")
        return None

    for pid, home_hint, trusted in candidates:
        argv = read_argv(pid)
        home = home_hint
        if argv and is_serve_argv(argv):
            home = flag_value(argv, "-child-home") or home
            trusted = True
        if not trusted:
            log("pid %d is not a bridge serve process" % pid, key="discover-argv")
            continue
        roots = roots_override or roots_for(home)
        existing = []
        for root in roots:
            if not remote_exists(pid, root):
                continue
            mode = "rsync" if same_inode(pid, root) else "tar"
            existing.append({"path": root, "mode": mode})
        if not existing:
            log("pid %d child_home=%s: transcript root missing (%s)" %
                (pid, home or DEFAULT_CHILD_HOME, ", ".join(roots)),
                key="discover-root")
            continue
        owner = (remote_owner(pid, existing[0]["path"])
                 or stat_owner("/proc/%d" % pid) or (0, 0))
        return {
            "pid": pid,
            "child_home": home or DEFAULT_CHILD_HOME,
            "roots": existing,
            "uid": owner[0],
            "gid": owner[1],
        }
    return None


def rmap(name):  # 控制面项目目录名 -> 执行端
    if name.startswith("-home-collin"):
        return "-work" + name[len("-home-collin"):]
    return name


def lmap(name):  # 执行端项目目录名 -> 控制面
    if name.startswith("-work"):
        return "-home-collin" + name[len("-work"):]
    return name


def remote_dirs(pid, root):
    cmd = nsenter_cmd(pid, 'exec /bin/ls -1 "$1"', root)
    rc, out, err = ssh([cmd], timeout=20)
    if rc != 0:
        log("list %s failed: %s" % (root, err.strip()[:200]), key="list")
        return None
    return [x for x in out.splitlines() if x and not x.startswith(".")]


def remote_recent_dirs(pid, root, minutes=30):
    script = ('exec /usr/bin/find "$1" -mindepth 1 -maxdepth 1 -type d '
              '-mmin -%d -print' % minutes)
    rc, out, err = ssh([nsenter_cmd(pid, script, root)], timeout=20)
    if rc != 0:
        log("find recent %s failed: %s" % (root, (err or out).strip()[:200]),
            key="find")
        return None
    return {os.path.basename(x.rstrip("/")) for x in out.splitlines() if x.strip()}


def safe_rel(rel):
    return bool(rel) and not rel.startswith("/") and ".." not in rel.split("/")


def run_pipeline(producer, consumer, stdin_path=None, timeout=180):
    """producer stdout -> consumer stdin；stderr 落临时文件，避免管道死锁。"""
    err1 = tempfile.TemporaryFile()
    err2 = tempfile.TemporaryFile()
    fin = open(stdin_path, "rb") if stdin_path else subprocess.DEVNULL
    try:
        p1 = subprocess.Popen(producer, stdin=fin, stdout=subprocess.PIPE,
                              stderr=err1)
        p2 = subprocess.Popen(consumer, stdin=p1.stdout,
                              stdout=subprocess.DEVNULL, stderr=err2)
        p1.stdout.close()
        try:
            rc2 = p2.wait(timeout=timeout)
            rc1 = p1.wait(timeout=10)
        except subprocess.TimeoutExpired:
            p1.kill()
            p2.kill()
            p1.wait()
            p2.wait()
            return False, "timeout"
    finally:
        if stdin_path:
            fin.close()
        err1.seek(0)
        err2.seek(0)
        err = (err1.read() + err2.read()).decode("utf-8", "replace").strip()
        err1.close()
        err2.close()
    if rc1 != 0 or rc2 != 0:
        return False, ("producer=%s consumer=%s %s" % (rc1, rc2, err))[:400]
    return True, ""


def tar_remote_files(pid, base, missing_ok=False):
    """返回 {相对路径: (size, mtime_seconds)}；失败返回 None。"""
    rc, out, err = ssh([nsenter_cmd(pid, TAR_LIST_SCRIPT, base)], timeout=30)
    if rc != 0:
        if missing_ok and "No such file" in err:
            return {}
        log("tar list %s failed: %s" % (base, (err or out).strip()[:200]),
            key="tar-list")
        return None
    prefix = base.rstrip("/") + "/"
    files = {}
    for line in out.splitlines():
        parts = line.split("|", 2)
        if len(parts) != 3:
            continue
        size_s, mtime_s, path = parts
        try:
            size, mtime = int(size_s), int(mtime_s)
        except ValueError:
            continue
        if not path.startswith(prefix):
            continue
        rel = path[len(prefix):]
        if safe_rel(rel):
            files[rel] = (size, mtime)
    return files


def rsync_pull(pid, root, remote_name, local_name):
    src = "%s:%s/%s/" % (_ACTIVE["host"], proc_root(pid, root), remote_name)
    dst = os.path.join(LOCAL_ROOT, local_name) + "/"
    os.makedirs(dst, exist_ok=True)
    cmd = rsync_base() + ["--chown=collin:collin", src, dst]
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=120,
                           stdin=subprocess.DEVNULL)
        if r.returncode != 0:
            log("pull %s/%s -> %s failed: %s" %
                (root, remote_name, local_name,
                 (r.stderr or r.stdout).strip()[:200]), key="pull")
            return False
    except Exception as e:
        log("pull %s/%s -> %s exc: %s" % (root, remote_name, local_name, e),
            key="pull-exc")
        return False
    return True


def tar_pull(pid, root, remote_name, local_name):
    base = root.rstrip("/") + "/" + remote_name
    local_dir = os.path.join(LOCAL_ROOT, local_name)
    os.makedirs(local_dir, exist_ok=True)
    remote_files = tar_remote_files(pid, base)
    if remote_files is None:
        return False
    changed = []
    for rel, (size, mtime) in remote_files.items():
        try:
            st = os.stat(os.path.join(local_dir, rel))
        except OSError:
            changed.append(rel)
            continue
        if st.st_size != size or int(st.st_mtime) != mtime:
            changed.append(rel)
    if not changed:
        return True
    changed.sort()
    listfile = tempfile.NamedTemporaryFile("w", delete=False)
    try:
        listfile.write("\n".join(changed) + "\n")
        listfile.close()
        producer = ssh_base() + [_ACTIVE["host"], nsenter_cmd(
            pid, 'exec /bin/tar -C "$1" -cf - -T -', base)]
        consumer = ["/bin/tar", "-x", "-o", "-C", local_dir]
        ok, err = run_pipeline(producer, consumer, stdin_path=listfile.name)
    finally:
        try:
            listfile.close()
        except Exception:
            pass
        try:
            os.unlink(listfile.name)
        except OSError:
            pass
    if not ok:
        log("tar pull %s -> %s failed: %s" % (base, local_name, err),
            key="tar-pull")
        return False
    return True


def pull(pid, root, mode, remote_name, local_name):
    if mode == "tar":
        return tar_pull(pid, root, remote_name, local_name)
    return rsync_pull(pid, root, remote_name, local_name)


def ensure_remote_dir(pid, root, remote_dir, uid, gid):
    path = proc_root(pid, root).rstrip("/") + "/" + remote_dir.strip("/")
    rc, _, err = ssh(["mkdir -p %s" % shlex.quote(path)], timeout=10)
    if rc != 0:
        log("mkdir %s failed: %s" % (path, err.strip()[:200]), key="mkdir")
        return False
    rc, _, err = ssh(["chown %d:%d %s" % (uid, gid, shlex.quote(path))],
                     timeout=10)
    if rc != 0:
        log("chown %s failed: %s" % (path, err.strip()[:200]), key="chown")
        return False
    return True


def rsync_push(pid, root, remote_dir, local_path, uid, gid, contents=False,
               only_missing=False):
    if not ensure_remote_dir(pid, root, remote_dir, uid, gid):
        return False
    src = local_path + "/" if contents else local_path
    dst = "%s:%s/%s/" % (_ACTIVE["host"], proc_root(pid, root), remote_dir)
    extra = []
    if only_missing:
        # 反向补缺的安全关键：只创建远端缺失的文件，绝不覆盖远端已有文件。
        extra.append("--ignore-existing")
    cmd = rsync_base() + extra + ["--chown=%d:%d" % (uid, gid), src, dst]
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=180,
                           stdin=subprocess.DEVNULL)
        if r.returncode != 0:
            log("push %s -> %s/%s failed: %s" %
                (local_path, root, remote_dir,
                 (r.stderr or r.stdout).strip()[:200]), key="push")
            return False
    except Exception as e:
        log("push %s -> %s/%s exc: %s" % (local_path, root, remote_dir, e),
            key="push-exc")
        return False
    return True


def tar_push(pid, root, remote_dir, local_path, uid, gid, contents=False,
             only_missing=False):
    remote_base = root.rstrip("/") + "/" + remote_dir.strip("/")
    if contents:
        local_base = local_path
        rels = []
        for dirpath, _dirnames, filenames in os.walk(local_base):
            for fn in filenames:
                rels.append(os.path.relpath(os.path.join(dirpath, fn), local_base))
    else:
        local_base = os.path.dirname(local_path)
        rels = [os.path.basename(local_path)]
    rels = [rel for rel in rels if safe_rel(rel)]
    if not rels:
        return True
    remote_files = tar_remote_files(pid, remote_base, missing_ok=True) or {}
    changed = []
    for rel in rels:
        try:
            st = os.stat(os.path.join(local_base, rel))
        except OSError:
            continue
        known = remote_files.get(rel)
        if only_missing:
            # 反向补缺：只推远端缺失的文件，绝不覆盖已有文件。
            if known is None:
                changed.append(rel)
            continue
        # 与 rsync --update 一致：只推比远端新的文件，避免覆盖执行端正在
        # 追加的新 transcript（resume 前控制面可能比执行端慢一拍）。
        if known is None or int(st.st_mtime) > known[1]:
            changed.append(rel)
    if not changed:
        return True
    changed.sort()
    mk = nsenter_cmd(pid, '/bin/mkdir -p "$1"', remote_base, uid=uid, gid=gid)
    rc, _, err = ssh([mk], timeout=10)
    if rc != 0:
        log("tar mkdir %s failed: %s" % (remote_base, err.strip()[:200]),
            key="tar-mkdir")
        return False
    listfile = tempfile.NamedTemporaryFile("w", delete=False)
    try:
        listfile.write("\n".join(changed) + "\n")
        listfile.close()
        producer = ["/bin/tar", "-C", local_base, "-cf", "-", "-T", listfile.name]
        consumer = ssh_base() + [_ACTIVE["host"], nsenter_cmd(
            pid, 'exec /bin/tar -C "$1" -x -o -f -', remote_base,
            uid=uid, gid=gid)]
        ok, err = run_pipeline(producer, consumer)
    finally:
        try:
            listfile.close()
        except Exception:
            pass
        try:
            os.unlink(listfile.name)
        except OSError:
            pass
    if not ok:
        log("tar push %s -> %s failed: %s" % (local_path, remote_base, err),
            key="tar-push")
        return False
    return True


def push(pid, root, mode, remote_dir, local_path, uid, gid, contents=False,
         only_missing=False):
    if mode == "tar":
        return tar_push(pid, root, remote_dir, local_path, uid, gid, contents,
                        only_missing)
    return rsync_push(pid, root, remote_dir, local_path, uid, gid, contents,
                      only_missing)


def encode_cwd(cwd):
    return cwd.rstrip("/").replace("/", "-")


def remote_cwd_for(cwd):
    """按 bridge path_map 把控制面 cwd 映射到执行端 cwd。"""
    try:
        with open(os.path.expanduser("~/.config/bridge/backends.json")) as f:
            pm = (json.load(f) or {}).get("path_map") or {}
    except Exception:
        pm = {}
    best = None
    for local, remote in pm.items():
        local = local.rstrip("/")
        if cwd == local or cwd.startswith(local + "/"):
            if best is None or len(local) > len(best[0]):
                best = (local, remote.rstrip("/"))
    if best:
        return best[1] + cwd[len(best[0]):]
    return cwd


def find_session_file(sid):
    """返回 (project_dir_name, path)；优先精确当前 cwd 的 project 由调用方指定。"""
    if not os.path.isdir(LOCAL_ROOT):
        return None
    for name in os.listdir(LOCAL_ROOT):
        p = os.path.join(LOCAL_ROOT, name, sid + ".jsonl")
        if os.path.isfile(p):
            return name, p
    return None


def push_session(sid, cwd):
    """把控制面某会话的 transcript 推到执行端对应 project dir（resume 前调用）。"""
    if not sid or not cwd:
        return 1
    ctrl_dir = encode_cwd(cwd)
    path = os.path.join(LOCAL_ROOT, ctrl_dir, sid + ".jsonl")
    if not os.path.isfile(path):
        found = find_session_file(sid)
        if not found:
            log("push-session %s: no local transcript" % sid, key="push-session")
            return 1
        ctrl_dir, path = found
    target = discover_target()
    if target is None:
        log("push-session %s: serve target not found" % sid, key="push-session")
        return 1
    pid = target["pid"]
    entry = target["roots"][0]
    remote_dir = encode_cwd(remote_cwd_for(cwd))
    if not push(pid, entry["path"], entry["mode"], remote_dir, path,
                target["uid"], target["gid"]):
        return 1
    sub = os.path.join(LOCAL_ROOT, ctrl_dir, sid)
    if os.path.isdir(sub):
        push(pid, entry["path"], entry["mode"], remote_dir + "/" + sid, sub,
             target["uid"], target["gid"], contents=True)
    log("push-session %s -> %s ok (mode=%s)" %
        (sid, remote_dir, entry["mode"]), key="push-session")
    return 0


def backfill_missing(target):
    """控制面 -> 执行端反向补缺：把控制面 -work-* 目录里远端缺失的文件补回去。

    只创建远端缺失的文件（rsync --ignore-existing / tar 缺失才推），绝不
    覆盖远端已有文件——活跃 transcript 不受影响。用于执行端容器重建/清理后，
    控制面的 transcript 副本自动补回远端，resume 不再因远端无文件而失败。
    返回成功补缺的目录数（best-effort：单个目录失败只记日志，不抛错）。
    """
    if not os.path.isdir(LOCAL_ROOT):
        return 0
    pid = target["pid"]
    uid, gid = target["uid"], target["gid"]
    done = 0
    for entry in target["roots"]:
        root, mode = entry["path"], entry["mode"]
        for name in sorted(os.listdir(LOCAL_ROOT)):
            if not name.startswith("-work") or name.startswith(SKIP_PREFIXES):
                continue
            local_path = os.path.join(LOCAL_ROOT, name)
            if not os.path.isdir(local_path):
                continue
            if push(pid, root, mode, name, local_path, uid, gid,
                    contents=True, only_missing=True):
                done += 1
            else:
                log("backfill %s -> %s failed" % (name, root), key="backfill")
    return done


def cycle(target):
    global _cycle_count
    _cycle_count += 1
    if not os.path.isdir(LOCAL_ROOT):
        return True
    pid = target["pid"]
    ok = True
    recent = set()
    for entry in target["roots"]:
        found = remote_recent_dirs(pid, entry["path"])
        if found is None:
            ok = False
        else:
            recent |= found
    seen = set()
    for entry in target["roots"]:
        root, mode = entry["path"], entry["mode"]
        names = remote_dirs(pid, root)
        if names is None:
            ok = False
            continue
        for name in names:
            if name in (".", "..") or "/" in name:
                continue
            if name.startswith(SKIP_PREFIXES) or name in seen:
                continue
            # 执行端 -> 控制面：-work-* 永远同步（resume 的关键），-tmp-* 只同步最近活跃的
            if not (name.startswith("-work") or name in recent):
                continue
            seen.add(name)
            primary = lmap(name)
            if not pull(pid, root, mode, name, primary):
                ok = False
            if primary != name:
                # codeg adapter 的 bg-watch 使用远端 cwd 编码（-work-*），本地也留一份
                if not pull(pid, root, mode, name, name):
                    ok = False
    # 控制面 -> 执行端不再批量推：resume 前由 wrapper 调 `push-session <sid> <cwd>`。
    # 例外：反向补缺——执行端重建/清理后远端缺失的文件，由控制面副本补回。
    # 只建缺失文件（--ignore-existing），不覆盖远端已有文件；每 20 轮跑一次。
    if _cycle_count % BACKFILL_EVERY_CYCLES == 0:
        try:
            n = backfill_missing(target)
            log("backfill cycle=%d dirs=%d" % (_cycle_count, n), key="backfill")
        except Exception as e:
            log("backfill error: %s: %s" % (type(e).__name__, e),
                key="backfill-exc")
            ok = False
    return ok


def _load_targets_or_die():
    """加载目标；配置非法时 fail-closed（返回 None 表示应退出）。"""
    try:
        return executor_target.resolve_targets()
    except executor_target.ConfigError as e:
        log("executor config invalid (fail-closed): %s" % e, key="config-invalid")
        sys.stderr.write("claude-transcript-sync: 执行端配置非法（fail-closed）：%s\n" % e)
        return None


def _activate(t):
    _ACTIVE["host"] = t["dest"]
    _ACTIVE["port"] = t.get("port") or executor_target.DEFAULT_SSH_PORT


def _sync_step(state, t):
    """对单个目标跑一轮 rediscover+cycle；不抛错（失败隔离）。返回是否就绪。"""
    now = time.time()
    tgt = state["target"]
    if tgt is None or now - state["discovered_at"] >= REDISCOVER_SECONDS:
        new_target = discover_target()
        state["discovered_at"] = now
        if new_target is None:
            state["target"] = None
            state["failures"] += 1
            if state["failures"] >= 2:
                # 连续失败常见于容器重建后旧 mux/旧 PID 挂死；断开重连
                log("resetting stale ssh control master", key="mux-reset:" + t["name"])
                reset_ssh_master()
                state["failures"] = 0
            log("serve target not available on %s; retry in %ds" %
                (_ACTIVE["host"], RETRY_SECONDS),
                key="target-missing:" + t["name"])
            return False
        state["failures"] = 0
        if new_target != tgt:
            log("target name=%s pid=%d child_home=%s roots=%s uid=%d gid=%d" %
                (t["name"], new_target["pid"], new_target["child_home"],
                 ",".join("%s(%s)" % (r["path"], r["mode"])
                          for r in new_target["roots"]),
                 new_target["uid"], new_target["gid"]),
                key="target:" + t["name"])
        state["target"] = new_target
        tgt = new_target
    try:
        ok = cycle(tgt)
    except Exception as e:
        log("cycle error name=%s: %s: %s" %
            (t["name"], type(e).__name__, e), key="cycle-exc:" + t["name"])
        ok = False
    if not ok:
        # PID/容器可能已变：下一轮立即重新发现，而不是继续撞旧 PID
        log("cycle incomplete name=%s; rediscovering" % t["name"],
            key="cycle-incomplete:" + t["name"])
        state["target"] = None
    return ok


def main():
    os.makedirs(STATE, exist_ok=True)
    args = sys.argv[1:]
    if args and args[0] == "push-session":
        if len(args) < 3:
            sys.stderr.write(
                "usage: claude-transcript-sync push-session <session-id> <cwd>\n")
            return 2
        return push_session(args[1], args[2])

    targets = _load_targets_or_die()
    if targets is None:
        return 1  # fail-closed：配置非法，拒绝启动

    if args and args[0] in ("--discover", "--check", "--once"):
        # 单发路径用第一个目标（无目标时 _ACTIVE["host"] 保持 None -> discover 返回 None）。
        if targets:
            _activate(targets[0])
        target = discover_target()
        print(json.dumps(target, ensure_ascii=False))
        if target is None:
            return 1
        if args[0] == "--discover":
            return 0
        return 0 if cycle(target) else 1

    log("start pid=%d targets=%d" % (os.getpid(), len(targets)))
    if not targets:
        # 无目标配置：空转健康——不连任何主机、不刷错日志、进程保活。
        log("no executor target configured; idle (not connecting)",
            key="idle-no-target")
        while True:
            time.sleep(REDISCOVER_SECONDS)

    # 逐目标隔离：每轮遍历所有目标，各目标独立 rediscover/cycle 状态与退避，
    # 单目标失败只影响它自己（异常在 _sync_step / 此处被隔离），不拖垮其他目标或进程。
    states = {t["name"]: {"target": None, "discovered_at": 0.0, "failures": 0}
              for t in targets}
    while True:
        for t in targets:
            _activate(t)
            try:
                _sync_step(states[t["name"]], t)
            except Exception as e:
                log("target loop error name=%s: %s: %s" %
                    (t["name"], type(e).__name__, e),
                    key="target-loop-exc:" + t["name"])
        time.sleep(3)


if __name__ == "__main__":
    sys.exit(main())
