# 控制面磁盘根因调查与可再生项自动清理（20261219b）

- Lane：`dsp-20261219-da17bc7bf326-95b2962e5afc0896`
- 分支：`fix/disk-rootcause-20261219b`（基于 `main b4596fc`，PR #42）
- Marker：`DISK-ROOTCAUSE-20261219B-DONE`
- 隔离 clone：`/work/disk-rootcause-20261219b-95b2962e`（唯一后缀）
- 结算状态：代码与报告已落地，等待 PR/merge；未合并、未推送 main、未部署、未改生产配置。

## 1. Gate0 与证据边界

Gate0 PASS：

- 执行器 hostname `a5635c5a4aa5`，不是控制面 `hcss-ecs-47d5`；`/work` 存在，`/work/bridge` 是 git work tree。
- 隔离 `df -h /work`：overlay 总 `108G`、已用约 `5.5G`、可用 `103G` >= 20G。
- broker credential helper / `insteadOf` rewrite 已注入；克隆与推送走 broker，未读取或记录任何真实密钥。

证据边界（UNKNOWN 不冒充实测）：

- 本租约在隔离执行器内执行，无法在控制面运行 `df` 或 `du`；MCP workspace 只读接口没有 `statvfs`/执行能力。
- 控制面暴露的 `/proc/meminfo` 可读，但 `/proc` 不是文件系统容量接口；不能替代 `df`。
- MCP 容器只暴露控制面若干 bind mount（如实时 `~/.local/state/bridge`、`/home/collin/bridge`、`/tmp` 清单）；**未暴露路径的 `FileNotFoundError` 不能证明宿主控制面不存在**，一律按 UNKNOWN 处理。
- Docker 命令只存在于历史部署日志；本执行器无控制面 Docker 访问能力，未执行任何容器/镜像删除。

## 2. 初始失败验收：控制面 `df < 9.5G`

当前控制面原始 `df` 输出在本执行器内无法直接取得，以下分层记录而不混算：

| 来源 | 时间 | 原文/数值 | 说明 |
|---|---|---|---|
| 任务书控制面 keeper 读数 | 2026-12-19 16:18 | 约 `5G` 可用，`< 9.5G` | 本次失败验收的任务给定现状 |
| `/tmp/deploy-colab-f4a77cb.log` 历史原文 | 2026-12-18 | `/dev/vda1 40G 31G 6.7G 83% /` | 历史控制面真实 `df`，已低于 9.5G |
| `/tmp/deploy-bridge-4ec3e6c.log` 历史原文 | 2026-12-18 | `/dev/vda1 40G 31G 7.4G 81% /` | 历史控制面真实 `df` |
| `/tmp/dispatch-blocker2.log` 历史原文 | 2026-12-18 | `/dev/vda1 40G 31G 7.5G 81% /` | 历史控制面真实 `df` |
| 本执行器 `df -h /work` | 本轮 | `overlay 108G 5.5G 103G 6% /` | **不是控制面磁盘，不用于验收** |

结论：失败验收按“任务给定当前约 5G + 历史控制面 6.7–7.5G 原文”接受，`<9.5G` 成立；但它不是本轮从控制面新鲜取出的原始 `df`，该原始读数仍为 UNKNOWN，需要控制面侧补一次 `df -h /`。

## 3. 控制面构成表（脱敏数字）

| 类别 | 路径/模式 | 本轮证据与大小 | 是否可再生/处置 |
|---|---|---:|---|
| `/tmp` 直接文件总量 | `/tmp` 一层普通文件 | 784 文件，307,044,853 B（约 292.8 MiB） | 仅统计，不盲删 |
| `/tmp` 可再生部署二进制 | `acp-remote-<hash>` 17 个 | 234,072,736 B（约 223.2 MiB） | 可再生；新模块按最新 2 份/族、24h 最小龄、deploy-state/proc 保护后清理 |
| `/tmp` 可再生部署二进制 | `bridge-<hash>` / `bridge-bin.bak-<hash>` 4 个 | 67,838,592 B（约 64.7 MiB） | 同上；合计 21 个、301,911,328 B（约 287.9 MiB，占 `/tmp` 直接文件字节 98.3%） |
| `/tmp` 其他直接文件与目录 | 其余文件、68 个解析目录 | 其余文件约 5.1 MiB；目录内容大小未测 | 名称不明/不可判定，未触碰 |
| 控制仓库 core dump | `/home/collin/bridge/core`，mtime 2026-12-10 10:46 | 342,331,392 B（约 326.5 MiB） | 非明确可再生；不盲删，列入新问题待人工复核 |
| Bridge 主库与 WAL | `~/.local/state/bridge/bridge.db` + `bridge.db-wal` | 99,041,280 + 4,420,792 B（约 98.6 MiB） | 控制状态库，非可再生；保护不删 |
| cred-broker 审计 | `~/.local/state/bridge/cred-broker/audit.jsonl` | 105,876,989 B（约 101.0 MiB） | 审计/凭据状态，非可再生；保护不删 |
| cred-broker capabilities | `~/.local/state/bridge/cred-broker/capabilities.json` | 4,869,775 B（约 4.6 MiB） | 凭据状态；保护不删 |
| ACP / `.pi` 转录 | 控制面默认 `~/.local/share/codeg/acp-transcripts`、`.pi/agent/sessions` | 当前字节 UNKNOWN（未暴露给 MCP） | 已有 `session-archive-retention`/`transcript-retention`，本轮未改；历史报告仅作参考：Dec 15 12h 增 185 文件/359MB；样本 gzip 后 `.pi` 26.62%、合成 ACP 2.98% |
| Session backups | `~/.local/state/colab-lab/session-backups`（脚本默认） | 当前大小/份数 UNKNOWN（未暴露） | 已有 `session-backups-retention`（keep 6/24h/1GiB + migration gate），本轮未改 |
| Docker 镜像/容器 | 控制面 Docker 数据 | 当前总大小 UNKNOWN；历史 `colab-lab:f4a77cb` 镜像 533,626,804 B（约 509 MiB）；10 个 bridge 运行容器名称见 `/tmp/bridge-containers.txt` | 运行镜像/容器不删；已有 `image-retention.py`，本轮未改 |
| 控制面内存（旁证） | MCP 可见 `/proc/meminfo` | `MemTotal 1,849,916 kB`，`MemAvailable 278,200 kB`（约 271.7 MiB），`SwapFree 903,012 kB` | 低于 512 MiB warn、接近 256 MiB critical；单独列为新问题 |

说明：表中类别包含非直接相加项（控制状态库/审计、core、`/tmp` 等）；UNKNOWN 项未计入合计，避免伪精确。

## 4. 根因分析

1. **保留机制已写好但未形成有效控制面运行证据**：`deploy/disk-watermark-governor.py`、`session-archive-retention.py`、`session-backups-retention.py`、`image-retention.py` 及 cron/systemd 交付文件均在仓库；但控制面实时 bind 的 `~/.local/state/bridge` 中未见 `disk-watermark-governor.json`、`session-archive-index.jsonl`、`lane-inbox/disk-watermark-alerts`（本轮新增本 lane 事件前亦无告警目录）。这与 governor/归档从未成功跑过或未安装接线一致。宿主 cron/systemd 安装状态未暴露，不能直接断言，但不写状态意味着 `<9.5G` 自动归档与 `<8.5G` 告警没有产生实际运行记录。
2. **可再生部署二进制无覆盖**：`/tmp` 中 `acp-remote-*` 与 `bridge-*` 部署二进制约 288 MiB，占直接文件字节 98.3%；既有 retention 模块只覆盖转录、session-backups、镜像、provider-status 等，未覆盖 `/tmp` 哈希二进制。282–288 MiB 级别虽不足以独自解释 40G 根盘全部占用，但在仅余约 5G 时是明确可回收项。
3. **systemd 接线隐患**：原 `bridge-disk-watermark-governor.service` 使用 `PrivateTmp=yes`，即使启动也看不到宿主 `/tmp`；本轮改为 `PrivateTmp=no` 并在 cron/systemd 命令显式传 `--tmp-artifacts-root /tmp`。
4. **非可再生/未识别占用仍需人工核查**：342 MB core dump、约 200 MB 控制状态/审计库、Docker/转录/session-backups（当前 UNKNOWN）不能盲删；需控制面先运行只读审计和安全保留工具。

## 5. 代码改动（仅本分支）

| 文件 | 改动 |
|---|---|
| `deploy/tmp-build-artifact-retention.py` | 新增：只扫描扁平根目录的一层普通文件，严格匹配 `acp-remote-<7..40 hex>`、`bridge-<7..40 hex>`、`bridge-bin.bak-<7..40 hex>`；拒绝 symlink/目录/硬链接；默认 dry-run；默认每族保留最新 2 份、最小龄 24h；自动保护 `/tmp/bridge-deploy-state.json` 引用路径、`/proc` 当前进程引用路径及 `--protect`；`--apply` 用 dir_fd + 二次 stat 校验后 unlink；汇总打印一行，失败 rc=3，参数/根目录不安全 rc=2 |
| `deploy/disk-watermark-governor.py` | 增加可选 `--tmp-artifacts-root`（或 env `BRIDGE_TMP_ARTIFACTS_ROOT`）：`<9.5GiB` 且不在冷却期时，除归档外调用新模块 `--apply`；dry-run 不执行；状态 JSON、告警事件和输出记录 tmp 字段；任一子模块非 0 返回 rc=3；未配置时默认关闭，避免测试/误运行扫描宿主 `/tmp` |
| `deploy/cron/bridge-disk-watermark-governor.cron` | 接线显式 `--tmp-artifacts-root /tmp` |
| `deploy/systemd/bridge-disk-watermark-governor.service` | 接线显式 `--tmp-artifacts-root /tmp`，并设 `PrivateTmp=no` 使宿主 `/tmp` 可见 |
| `deploy/test_tmp_build_artifact_retention.py` | 新增单测：dry-run/apply、每族保留、min-age、deploy-state 保护、`--protect`、硬链接跳过、symlink 根拒绝、未知名字/目录/symlink 忽略 |
| `deploy/test_disk_watermark_governor.py` | 增加 governor 低水位触发 tmp 清理、保护路径、冷却跳过、失败 rc=3 测试，并隔离新增 env |

旧 `transcript-retention.py`、`session-backups-retention.py`、`image-retention.py`、`disk-memory-governance.py` 未改；未删除任何控制面数据；未安装 cron/systemd（交付文件，不自动部署）。

## 6. 验证与真实冒烟

### 6.1 单测与语法

实际命令：

```bash
python3 -m py_compile deploy/disk-watermark-governor.py deploy/tmp-build-artifact-retention.py
python3 -m unittest deploy/test_tmp_build_artifact_retention.py deploy/test_disk_watermark_governor.py -v
```

结果：语法 rc=0；11 tests，`Ran 11 tests in 5.896s`，`OK`。

### 6.2 真实冒烟（修改模块真调用，合成 fixture）

模块：`disk-watermark-governor.py` + 子模块 `tmp-build-artifact-retention.py` + 既有 `session-archive-retention.py` 归档/告警接口。加载器多个模块在同一个临时树中真启动并返回真实 rc；所有数据为会话专属 `/tmp/disk-rootcause-95b2962e.FfW3nb` 下合成样本，不触碰控制面真实数据。

命令（节选，脱敏；真实 rc 保存如下）：

```bash
python3 deploy/disk-watermark-governor.py \
  --disk-free-gib 5.0 \
  --cooldown-seconds 3600 --alert-cooldown-seconds 3600 \
  --state "$SMOKE/state/gov.json" \
  --lane-inbox-root "$SMOKE/lane" \
  --transcripts-root "$SMOKE/tr" --pi-root "$SMOKE/pi" \
  --archive-index "$SMOKE/state/archive.jsonl" --archive-settle-seconds 0 \
  --tmp-artifacts-root "$SMOKE/tmp" \
  --tmp-artifacts-min-age-hours 24 --tmp-artifacts-keep 2 \
  --tmp-artifacts-deploy-state "$SMOKE/deploy-state.json"
# rc=0

python3 deploy/tmp-build-artifact-retention.py \
  --root /tmp --deploy-state "$SMOKE/no-state.json"
# rc=0（执行器 /tmp dry-run：scanned=59 matched=0，不删）
```

关键输出原文（无凭据）：

```text
GOVERNOR_RC=0
disk-watermark free_gib=5.000 run_below_gib=9.5 alert_below_gib=8.5 level=critical
retention triggered=true ran=true skipped=- rc=0
summary mode=apply disabled=false free_bytes=5368709120 level=critical retention_triggered=true retention_ran=true retention_skipped=- alert_written=true alert_fallback=false state=/tmp/disk-rootcause-95b2962e.FfW3nb/state/gov.json tmp_retention_ran=true tmp_retention_rc=0
tmp-artifacts triggered=true ran=true skipped=- rc=0
tmp-artifact-retention mode=apply root=/tmp/disk-rootcause-95b2962e.FfW3nb/tmp scanned=12 matched=8 families=acp-remote:4,bridge-bin:3,bridge-bin-bak:1 protected=7 candidates=2 reclaimable_bytes=6 deleted=2 deleted_bytes=6 errors=0
alert triggered=true written=true skipped=- channel=lane-inbox path=/tmp/disk-rootcause-95b2962e.FfW3nb/lane/disk-watermark-alerts/1-blocked-20261219T084549Z.json
DIRECT_DRYRUN_RC=0
tmp-artifact-retention mode=dry-run root=/tmp scanned=59 matched=0 families=- protected=8 candidates=0 reclaimable_bytes=0 deleted=0 deleted_bytes=0 errors=0
```

断言结果：`candidate_exists=False`；deploy-state 保护的最老文件仍存在；symlink/未知名字/目录保留；归档 `.gz` 生成；lane-inbox `1-blocked-*.json` 生成；state JSON 中 `level=critical`、`retention_ran=true`、`tmp_retention_ran=true`、`tmp_retention_rc=0`。这是合成 fixture 冒烟，不等同于控制面执行；控制面真实清理仍需接线后由运维执行。

## 7. 新问题（不阻塞本分支结算）

1. **控制面当前原始 `df` 未取得**：隔离执行器/MCP 无 `statvfs` 或控制面命令执行；当前 `<9.5G` 依据任务给定约 5G 与历史 6.7–7.5G。需控制面补跑 `df -h /` 并归档原始输出。
2. **保留任务未观察到运行状态**：实时 `~/.local/state/bridge` 中 governor 状态、归档索引、告警目录均未出现；本轮只交付代码/cron/systemd，未安装到控制面。需要运维按现有交付方式安装并验证一次真实运行；否则新清理不会自动发生。
3. **控制面内存水位偏低**：本轮 MCP 实时 `/proc/meminfo` 显示 `MemAvailable=278,200 kB`（约 271.7 MiB），低于既有 512 MiB warn，距 256 MiB critical 很近；且未看到 governor 状态告警。需单独处理内存压力/确认内存治理是否运行。
4. **342 MB core dump 未自动删**：`/home/collin/bridge/core`（2026-12-10，342,331,392 B）非明确可再生，按约束未盲删；建议人工确认来源后移走/清理，并考虑增加 core 文件告警（本轮只做可再生二进制清理）。
5. **当前 Docker / session-backups / 转录构成 UNKNOWN**：MCP 未暴露 `~/.local/share/codeg`、`~/.local/state/colab-lab` 与宿主 Docker；需控制面只读核查真实大小与 cron 接线。历史仅能确认 `colab-lab:f4a77cb` 镜像约 509 MiB 与已有 retention 代码。
6. **systemd 安装口径需核对**：交付 unit 使用 `%h/bridge/...`；若作为系统级 unit 且不指定 `User=collin`，`%h` 可能解析到 root 家目录。应按既有约定安装为用户 unit 或在部署窗口确认路径；本轮未改部署语义、未安装。
7. **疑似临时凭据暴露**：调查早期只读 `/tmp` 时曾遇到一个 live-looking GitHub PAT 形态字符串（不在此报告重复、不使用）；应按已暴露处理并建议轮换，不凭此继续访问。

## 8. 待合并检查

- 分支：`fix/disk-rootcause-20261219b`；基线 `main b4596fc...`
- 仅推本 fix 分支，供 PR/merge；不推 `main`、不部署。
- 合并前须复核：分支包含本轮 commit、基于当前 `main` 为祖先、远端分支唯一且无同名冲突；合并后由合并方按需复跑 `deploy/test_tmp_build_artifact_retention.py` 与 `deploy/test_disk_watermark_governor.py`。
