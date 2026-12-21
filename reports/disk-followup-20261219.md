# 控制面磁盘跟进调查（20261219）：core dump 判定、systemd `%h` 消费者、df 构成与 retention

- Lane：`bridge-diskfu-20261219-111445-d943`
- 分支：`fix/bridge-disk-followup-20261219`
- 基线：`main` @ `f26695a`
- 隔离目录：`/work/bridge-diskfu-20261219-111445-d943`
- 会话临时目录：`/tmp/diskfu-20261219-111445-d943`
- 任务：6552 disk-rootcause 结算新问题跟进（PLAN §3）
- 性质：只读调查 + 报告支；**未删除任何文件/镜像，未改任何运行配置**

## 0. Gate0、隔离与证据边界

| 检查 | 结果 | 判定 |
|---|---|---|
| `hostname` | `325ef9a6cfd7`（12 位 hex） | 不能单独证明沙箱 |
| `/work` 存在且目标仓 checkout 存在 | `/work/bridge/.git` 存在，`origin` 指向 bridge，`git log` 可读 | **Gate0 PASS**（正面证据） |
| 磁盘预检 `df -h /work` | `overlay 108G 2.6G 106G 3% /`，可用 106G ≥ 20G | 执行器侧通过 |
| 控制面当前 `df` | 本 lane 无控制面命令执行；任务给定约 `7.6G` 可用 | 记任务给定值，新鲜原始读数 **UNKNOWN** |
| clone 凭据 | 全局 `url.*.insteadOf` 已存在：`https://github.com/` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（另有 `git@github.com:`、cnb 两条） | 无需手工补 rewrite；未匿名克隆，未直连 GitHub 认证重试 |

说明：`workspace_info` 显示控制面主机为 `hcss-ecs-47d5`，本会话 shell 实际在隔离执行器 `325ef9a6cfd7`。12 位 hex 主机名不作为沙箱证明，Gate0 以 `/work/bridge` 目标仓 checkout 的真实存在为准。

证据来源分两层，报告中不混算：

1. **执行器层**（可 `bash`）：隔离 clone、`df`、`find`、`du`、对仓库文件的静态检查。
2. **控制面层**（仅 MCP workspace 只读接口）：可列目录、读文件、grep；**不能执行 `df`/`du`/`systemctl`/`find`**。因此控制面全量构成与 unit 真加载状态只能给出可观测证据与 UNKNOWN，不能伪报精确值。

## 1. 结论摘要

1. **core dump 已不在原路径**：前次报告记录的 `/home/collin/bridge/core`（342,331,392 B，约 326.5 MiB，mtime 2026-12-10 10:46）当前经 MCP 读取为 `FileNotFoundError`；执行器可见的 `/work/bridge/core*` 也不存在，`/work` 下未发现 >1 MiB 的 core/core.* 文件。本 lane 未删除它；何时、被谁移除无审计证据，**不能猜**。本文给出再次出现时的判定清单，仍坚持“只调查、不盲删”。
2. **`%h` 不是安装路径的最终值**：7 个 service 共 16 处 `%h`（其中 13 处为生效的 `ExecStart`/`EnvironmentFile`，3 处在注释）。system unit 的 `%h` 是 `User=` 的家目录（未设 `User=` 时为 root 的 `/root`）；user unit 的 `%h` 是该 user manager 的 `HOME`。必须从**实际运行的那个 manager** 用 `systemctl show` 看展开后的 `ExecStart`，不能只看模板或 `systemd-analyze verify`。
3. **retention 仍是“有代码、无可观测运行痕迹”**：`disk-watermark-governor.json`、session archive index、`lane-inbox/disk-watermark-alerts` 均不存在；`~/.local/share`、`~/.local/state/colab-lab`、`~/.config/systemd/user` 也不存在。在任务给定约 `7.6G`（低于 9.5G 保留线与 8.5G 告警线）的情况下，这强烈说明 governor/timer 没有接线成功或从未运行；但 `/etc/systemd/system` 与宿主 Docker 不可见，system scope 仍为 **UNKNOWN**。
4. **控制面 `df` 的新鲜读数仍拿不到**：本 lane 只能确认执行器 `df` 与 MCP 可见的文件构成；控制面根盘 40G 的剩余空间构成必须以控制面只读命令补齐。

## 2. core dump（约 326 MiB）判定清单

### 2.1 当前事实与证据

| 时间/来源 | 证据 | 结论 |
|---|---|---|
| 前次报告 `reports/disk-rootcause-20261219b.md:46` | `/home/collin/bridge/core`，mtime 2026-12-10 10:46，342,331,392 B（约 326.5 MiB） | 历史存在，非明确可再生，当时明确“不盲删” |
| 本轮 MCP `workspace_read /home/collin/bridge/core` | `FileNotFoundError: ... '/home/collin/bridge/core'` | 原路径当前不存在 |
| 本轮执行器 `ls /work/bridge/core*` | `No such file or directory` | 执行器可见副本也不存在 |
| 本轮 `find /work -xdev -maxdepth 6 -type f \( -name core -o -name 'core.*' -o -name '*.core' \) -size +1M` | 无输出 | 未发现改名/搬移后的大 core |
| 本轮 `/work` >100 MiB 文件 | `315109048 codex`、`172033439 npm cache sha512 blob` | 均为已知工具/缓存，不是 core |

**判定：ABSENT（当前不存在）。** 这不等于“已安全清理”：没有 hash、没有删除记录、没有 trash/备份证据。不得据此宣称 326 MiB 已回收，也不得从备份中盲目恢复。

### 2.2 再次出现时的只读判定清单（按顺序）

```bash
# 0) 定位：只列，不删；先限定根盘，避免扫挂载
find / -xdev -type f \( -name core -o -name 'core.[0-9]*' -o -name '*.core' \) \
  -size +10M -printf '%s %TY-%Tm-%Td %TH:%TM:%TS %m %u %p\n' 2>/dev/null

# 1) 元数据与指纹（记录到报告，不记录 core 内容）
stat -c 'path=%n size=%s mtime=%y mode=%a owner=%U' /path/to/core
sha256sum /path/to/core
file /path/to/core

# 2) 内核/limit 策略：判断以后还会不会再生成
cat /proc/sys/kernel/core_pattern
cat /proc/sys/kernel/core_uses_pid
ulimit -c
coredumpctl list --no-pager 2>/dev/null | tail -20

# 3) ELF note：生产者、信号、映射的可执行文件/build-id
readelf -n /path/to/core | sed -n '1,160p'
# 关注 NT_PRPSINFO（进程名/参数）、NT_SIGINFO（信号）、NT_FILE（映射路径）、build-id

# 4) 栈：有对应可执行文件时
gdb -q -batch -c /path/to/core -ex 'info threads' \
  -ex 'thread apply all bt' /path/to/exe 2>&1 | sed -n '1,200p'
# 或：eu-stack --core /path/to/core --exe /path/to/exe

# 5) 归属与价值：与已知事故/回执对照
#    - 进程名、可执行文件、build-id、崩溃时间
#    - 是否对应未结算 lane / 未修复 panic / 生产服务
#    - 是否已被更新的 core 或已修复版本取代

# 6) 敏感性：core 可能含 token/PAT/环境变量
#    只统计形态命中数，不打印值：
strings -a /path/to/core | grep -Eco '(ghp|github_pat|glpat|xox[baprs])_[A-Za-z0-9_]{20,}' || true
#    命中>0 时：chmod 600，禁止上传/粘贴/入 git；报告只写“疑似 PAT 形态 N 处（不记录值）”
```

### 2.3 处置决策（本 lane 不执行删除）

- **KEEP**：仍能复现的崩溃、生产服务、未知来源但含敏感数据；先 `chmod 600`，压缩或移到受控备份。
- **ARCHIVE**：已定位且不再复现，保留一个可分析的压缩副本 + hash + 元数据。
- **DELETE（仅人工确认后）**：明确可再生、已有分析结论、无敏感数据、无审计需求。删除必须用**明确路径**，禁止 `find -delete`/通配符；删除前记录 `sha256 + size + mtime`，优先 `coredumpctl purge` 或移动而不是 `rm`。
- **永不**因“大”而删；永不把 core 内容贴进报告。

## 3. systemd unit `%h` 路径消费者与“真加载”核实

### 3.1 仓库内消费者清单（`deploy/systemd/`）

| Unit | 生效的 `%h` 路径 | 风险点 |
|---|---|---|
| `bridge-dash.service` | `EnvironmentFile=-%h/.config/bridge/dash.env`；`ExecStart=%h/.local/bin/bridge`；`-state %h/.local/state/bridge/dash-history.jsonl`；`-queue-state %h/memmon/queue_state.json`；`-events-file %h/.local/state/bridge/sessions.jsonl` | 控制面 `~/.local/bin` 当前只有 `codeg-mcp-workspace`，**没有 `bridge`**；`~/.local/share` 也不存在 |
| `bridge-disk-memory-governance.service` | `ExecStart=/usr/bin/python3 %h/bridge/deploy/disk-memory-governance.py` | unit 默认 dry-run（无 `--apply`） |
| `bridge-disk-watermark-governor.service` | `ExecStart=/usr/bin/python3 %h/bridge/deploy/disk-watermark-governor.py --tmp-artifacts-root /tmp` | 默认 apply；`PrivateTmp=no` 是必须的 |
| `bridge-path-selfcheck.service` | `ExecStart=/usr/bin/python3 %h/bridge/deploy/path-selfcheck.py ...` | 安装脚本会把 `%h/bridge` 渲染成实际 checkout 路径并先 `systemd-analyze verify` |
| `bridge-session-archive-retention.service` | `ExecStart=/usr/bin/python3 %h/bridge/deploy/session-archive-retention.py --apply` | 依赖 index 默认在 `~/.local/state/bridge/` |
| `bridge-session-backups-retention.service` | `ExecStart=... %h/bridge/deploy/session-backups-retention.py --root %h/.local/state/colab-lab/session-backups --apply` | 控制面该 root 不存在 |
| `bridge-transcript-retention.service` | `ExecStart=... %h/bridge/deploy/transcript-retention.py --root %h/.local/share/codeg/acp-transcripts` | 控制面 `~/.local/share` 不存在；且无 `--apply`，即使运行也只是 dry-run |

计数：`grep -rho '%h' deploy/systemd | wc -l` = **16**；扣除 3 处注释后为 **13 处生效引用**，分布在 **7 个 service**。

### 3.2 为什么不能只看模板

`%h` 是 systemd specifier，在不同 manager 中解析不同：

- **system manager**（`/etc/systemd/system`，`systemctl`）：`%h` = `User=` 指定用户的家目录；**未设 `User=` 时是 root 的 `/root`**，不是 `/home/collin`。
- **user manager**（`~/.config/systemd/user`，`systemctl --user`）：`%h` = 该 user manager 的 `HOME`。以 root 执行 `systemctl --user` 时连到的是 root 的 manager（`HOME=/root`），不是 collin 的。
- drop-in 可以覆盖 `ExecStart`/`EnvironmentFile`；`systemctl cat` 必须包含 drop-in。
- `systemd-analyze verify` 只按**调用者环境**展开并做静态检查，不能证明运行时 manager 的 `%h`。

### 3.3 只读核实方法（从静态到真加载）

```bash
# 1) 静态盘点：哪些已安装 unit 真的含 %h（含 drop-in）
grep -RIn --include='*.service' --include='*.timer' '%h' \
  /etc/systemd/system /usr/lib/systemd/system ~/.config/systemd/user 2>/dev/null

# 2) 从实际 manager 看展开后的值（关键步骤）
# system scope：
systemctl show <unit> -p FragmentPath -p DropInPaths -p User -p ExecStart \
  -p EnvironmentFiles -p WorkingDirectory
# user scope：必须以目标用户身份进入其 user manager
sudo -u collin env XDG_RUNTIME_DIR=/run/user/$(id -u collin) \
  systemctl --user show <unit> -p FragmentPath -p DropInPaths -p ExecStart \
  -p EnvironmentFiles -p WorkingDirectory
# 同时确认 manager 的 HOME：
sudo -u collin env XDG_RUNTIME_DIR=/run/user/$(id -u collin) \
  systemctl --user show-environment | grep '^HOME='

# 3) 静态一致性
systemctl cat <unit>
systemd-analyze verify /path/to/<unit>
# 对 show 出来的 ExecStart argv 中每个绝对路径做：
test -x /expanded/path && echo OK || echo MISSING

# 4) 真加载/真触发证据（不是“文件存在”）
systemctl is-enabled <unit>.timer; systemctl is-active <unit>.timer
systemctl list-timers --all | grep -E 'bridge-(disk|session|transcript|path)'
systemctl show <unit>.timer -p LastTriggerUSec -p NextElapseUSecRealtime -p Result
systemctl show <unit>.service -p Result -p ExecMainStatus \
  -p ExecMainStartTimestamp -p ExecMainExitTimestamp

# 5) 进程级证据（oneshot 运行窗口内）
systemctl status <unit>.service --no-pager
pid=$(systemctl show <unit>.service -p MainPID --value)
tr '\0' ' ' </proc/$pid/cmdline; echo

# 6) 日志证据
journalctl -u <unit>.service --no-pager -n 100
# path-selfcheck 另有安装清单：
cat ~/.local/state/bridge/path-selfcheck-timer/install.manifest 2>/dev/null
```

判定口径：

- **PASS**：`systemctl show` 的展开路径存在且可执行 + timer `is-enabled/is-active` + 有 `LastTriggerUSec` + service `Result=success` + journal 有本次运行。
- **FAIL**：展开路径不存在/不可执行，或 timer 未启用，或 service `Result` 非 success。
- **UNKNOWN**：无权限/无该 manager/无法取得运行时输出；不能把“模板看起来对”记为 PASS。

### 3.4 本轮可观测证据

| 检查 | 结果 | 判定 |
|---|---|---|
| `~/.config/systemd/user` | MCP `FileNotFoundError` | user scope 未安装任何 unit（至少不在该路径） |
| `~/.local/state/bridge/path-selfcheck-timer` | 不存在（state 目录列表无此项） | path-selfcheck 未安装 |
| `~/.local/bin/bridge` | 不存在；该目录只有 `codeg-mcp-workspace` | `bridge-dash.service` 若按模板启动会失败 |
| `/etc/systemd/system` | 控制面 workspace 不可见 | system scope **UNKNOWN** |

## 4. df 构成与 retention 现状

### 4.1 df 读数分层（不混算）

| 来源 | 读数 | 用途 |
|---|---|---|
| 任务给定（本轮） | 控制面可用约 `7.6G`，低于 `9.5G` 触发线 | 当前现状假设；**非本轮新鲜原始输出** |
| 前次报告历史原文 | 控制面 `/dev/vda1 40G 31G 6.7–7.5G 81–83% /` | 历史真实读数，仅参考 |
| 前次报告任务给定 | 控制面 keeper 约 `5G` 可用 | 历史任务给定，仅参考 |
| 本执行器 `df -h /work` | `overlay 108G 2.6G 106G 3% /` | **不是控制面磁盘，不用于验收** |

结论：控制面当前新鲜 `df -h /` 仍为 **UNKNOWN**；`<9.5G` 的依据是任务给定约 7.6G 加历史原文。需要在控制面补一次只读 `df -h /`、`df -i /` 并归档原文。

### 4.2 可测构成（控制面 MCP + 执行器可见部分）

以下为可观测到的**下界**，不是控制面 40G 根盘的全量分解；UNKNOWN 项未计入合计。

| 类别 | 证据 | 大小 |
|---|---|---|
| Bridge 状态库 | `~/.local/state/bridge/bridge.db` + `-wal` + `-shm`（mtime 2026-12-19 11:15–11:16） | 104,038,400 + 4,420,792 + 32,768 B ≈ **103.4 MiB** |
| 状态日志/JSONL（可测主项） | `sessions.jsonl` 7.34 MB；`tasks.jsonl`+`.1` 12.71 MB；`turn-retry.log` 7.52 MB；`mcp-relay.log*` 8.55 MB；`reaper.log*` 8.51 MB；`dispatches.jsonl`+decision 3.60 MB；`claude-transcript-sync.log*` 4.08 MB；`dash-history.jsonl` 3.84 MB；`workspace-mcp.log*` 2.23 MB | 合计约 **56 MiB**（58 MB 十进制） |
| `bridge-dash` 配置备份/审计 | `~/.config/bridge/audit.jsonl` 656,942 B；大量 `backends.json.bak-*`、`acp-remote.env.bak-*`、`sched.json.bak-*` | 至少约 **1 MiB**，数量多 |
| bridge 仓库 | 执行器主 checkout：`reports/` 8.1M，全仓 46M | 约 **46 MiB**（控制面 checkout 可能不同） |
| lane-inbox | `~/.local/state/bridge/lane-inbox/` 一级列表 1,595 项（大量 lane 目录） | **UNKNOWN**（无 du 接口） |
| 前次 core | 原路径现不存在 | 历史 **326.5 MiB**，当前 0 |
| `/tmp` 部署二进制 | 前次报告约 288 MiB | 当前 **UNKNOWN** |
| Docker 镜像/容器 | 前次报告 `colab-lab:f4a77cb` 约 509 MiB；10 个 bridge 容器 | 当前 **UNKNOWN** |
| session backups | `~/.local/state/colab-lab` 不存在 | 0 / 不适用 |
| ACP 转录 | `~/.local/share` 不存在 | 0 / 路径漂移 |
| 其他（系统、Docker 数据、旧镜像、日志、备份） | 宿主侧不可见 | **UNKNOWN（根盘大头仍未分解）** |

已知可测的 `~/.local/state/bridge` 主项约 `0.16 GiB`，Bridge 仓库约 `0.05 GiB`；与前次 core `0.32 GiB` 相加仍远小于 40G 根盘，说明根盘占用的大头在宿主/Docker/系统层，不能只盯 Bridge 目录。

### 4.3 retention 现状

| 项目 | 期望产物 | 实际观测 | 判定 |
|---|---|---|---|
| disk watermark governor | `~/.local/state/bridge/disk-watermark-governor.json` | 不存在 | 未运行或状态路径不同；在 7.6G 下本应已触发保留 |
| 水位告警 | `~/.local/state/bridge/lane-inbox/disk-watermark-alerts/` | 不存在 | 在 7.6G < 8.5G 下本应告警，未观测到 |
| session archive | `~/.local/state/bridge/session-archive-index.jsonl` | 不存在 | 归档保留从未写入 index |
| session backups | `~/.local/state/colab-lab/session-backups` | 父目录不存在 | 备份保留不适用或失败 |
| transcript | `~/.local/share/codeg/acp-transcripts` | `~/.local/share` 不存在 | unit 即使启动也无有效 root；且无 `--apply` |
| user systemd units | `~/.config/systemd/user/*.timer` | 目录不存在 | user scope 未安装 |
| path-selfcheck | install manifest | 不存在 | 未安装 |
| cron | 当前 `crontab -l` | 不可见；仅见 `crontab.bak-2026-11-23`，其中**没有** retention 任务 | 当前 **UNKNOWN** |
| Docker 镜像保留 | `image-retention.py` 运行痕迹 | 宿主不可见 | **UNKNOWN** |

结论：**在可观测范围内，retention 是“已交付代码、未形成控制面运行证据”。** 两个 unit 即使安装也仍是 dry-run（`disk-memory-governance.service`、`transcript-retention.service` 均无 `--apply`）；`session-archive`/`session-backups` 带 `--apply`，但缺少状态/index 证据。system scope 与 Docker 因缺少可见性只能记 UNKNOWN，不能断言“绝未安装”。

## 5. 代码改动

无。本分支只新增本报告文件 `reports/disk-followup-20261219.md`；未改脚本、unit、配置，未删除任何文件或镜像。

## 6. 冒烟

**纯报告，无冒烟。** 本轮没有修改任何模块，因此不存在“启动/关键路径/接口真调用”的冒烟对象；只做了只读文件检查、`df`、`find`、`du` 与 MCP 读取。合并前可用 `git diff --check` 校验报告无空白错误（本 lane 已做）。

## 7. 新问题

1. **core 已消失但无审计链（现象）**：前次 342,331,392 B 的 `/home/collin/bridge/core` 现在不存在，没有 hash/删除记录/trash 证据（证据：MCP `FileNotFoundError`、执行器 find 无结果）。影响：无法判断是人工清理、备份迁移还是误删；也不能据此确认 326 MiB 已回收。建议：控制面只读 `find` + 检查备份/回收站/审计；若从备份恢复，先按 §2 判定，不要盲目恢复或再次删除。
2. **system unit 的 `%h` 可能指向 `/root`（现象）**：7 个 service 使用 `%h`；system manager 未设 `User=` 时 `%h=/root`（证据：unit 模板 + systemd specifier 语义）。影响：timer 可能“启用成功但每次执行失败”，且 `systemd-analyze verify` 在错误的 HOME 下也可能误判。建议：安装时显式 `User=collin`，或像 `path-selfcheck` 一样把 `%h/bridge` 渲染成绝对路径；验收必须用实际 manager 的 `systemctl show -p ExecStart` + `test -x`。
3. **`bridge-dash.service` 的 `ExecStart=%h/.local/bin/bridge` 指向不存在的文件（现象）**：控制面 `~/.local/bin` 只有 `codeg-mcp-workspace`（证据：MCP 目录列表）。影响：unit 启动即失败。建议：确认 bridge 二进制实际安装位置后修正 unit 或安装路径。
4. **transcript retention 的 root 漂移（现象）**：unit 指向 `%h/.local/share/codeg/acp-transcripts`，但 `~/.local/share` 不存在（证据：MCP `FileNotFoundError`）。影响：unit 无有效输入，且无 `--apply`，不会回收。建议：先确认转录真实根（可能是 `.pi/agent/sessions` 或其它路径），统一 unit 与脚本默认值。
5. **session backups root 不存在（现象）**：`~/.local/state/colab-lab` 缺失。影响：`bridge-session-backups-retention.service --apply` 无对象或失败。建议：确认备份是否已停用/迁移；若停用，移除对应 timer，避免噪声。
6. **水位 governor 无任何运行产物（现象）**：state、index、alert 目录均不存在，而任务给定 df 已低于 9.5/8.5 两条线。影响：磁盘压力下没有自动保留/告警。建议：在控制面按 §3.3 核实 timer 真加载；先 dry-run 一轮，再启用 `--apply`。
7. **两个保留 unit 是 dry-run（现象）**：`bridge-disk-memory-governance.service` 与 `bridge-transcript-retention.service` 的 `ExecStart` 均无 `--apply`。影响：即使 timer 成功也不会回收空间，容易被误认为“已治理”。建议：审过 dry-run 输出后再显式加 `--apply`，并在报告中记录改动。
8. **配置/状态备份 sprawl（现象）**：`~/.config/bridge` 有大量 `.bak-*`，`~/.local/state/bridge` 有大量 `colab-health.json.bak-*` 与仅 `.1` 轮转的日志；`bridge.db` 已约 103 MiB。影响：持续增长、占用不可忽视，但单项都不大。建议：单独做“备份保留 N 份/按龄”的只读审计与工具，不在本 lane 删除。
9. **控制面新鲜 `df` 仍缺（现象）**：本 lane 只能拿到任务给定的约 7.6G 与历史 6.7–7.5G。影响：无法确认当前触发线。建议：控制面执行 `df -h /; df -i /` 并归档原始输出。
10. **lane-inbox 无保留证据（现象）**：一级项 1,595 个，大小 UNKNOWN。影响：可能是未计入的构成项。建议：控制面 `du -sh ~/.local/state/bridge/lane-inbox` 并评估按 lane 生命周期归档。

## 8. 需要在控制面补的只读命令（本 lane 无法执行）

```bash
df -h /; df -i /
du -xhd1 /home/collin 2>/dev/null | sort -h
du -xhd1 /home/collin/.local/state/bridge 2>/dev/null | sort -h
du -sh /home/collin/.local/state/bridge/lane-inbox /home/collin/bridge/reports 2>/dev/null
systemctl list-timers --all | grep -E 'bridge-(disk|session|transcript|path)'
systemctl --user list-timers --all 2>/dev/null | grep -E 'bridge-(disk|session|transcript|path)'
crontab -l 2>/dev/null | grep -Ei 'retention|watermark|archive|backup'
docker system df 2>/dev/null
find /home/collin -xdev -type f \( -name core -o -name 'core.[0-9]*' \) -size +10M -printf '%s %TY-%Tm-%Td %p\n' 2>/dev/null
```

## 9. 分支/合并状态

- 只推本分支 `fix/bridge-disk-followup-20261219`；**未**直推 `main`，本 lane 未执行向 `beta` 的合并。
- 报告支的目标合并分支为 `beta`（按任务口径）；合并前应复核：远端头、与 `beta` 的祖先关系、独有 commit、冲突预判，并复跑本报告的只读检查。
- 基线 `main` @ `f26695a`；`beta` 远端头在 clone 时为 `dec6bab`（`git ls-remote`）。
