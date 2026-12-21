# 转录归档接线（bridge transcript archive）

- Lane: `fix/transcript-archive-wiring-20261220`
- Marker: `TRANSCRIPT-ARCHIVE-WIRING-DONE`
- 状态: **已结算待合并**（不是“已完成”，合并后才算完成）
- 隔离目录: `/work/bridge-arch-20261219T231833Z-106549`
- 会话专属 tmp: `/tmp/bridge-arch-20261219T231833Z-106549`
- 基线: `main` @ `b2ae06c`（隔离 clone，depth 1）
- 代码 checkpoint: `cf506b5` `feat(bridge): add transcript archive subcommand`
- 只推自己的 fix 分支；未推 `main`/`beta`。

## Gate0

| 检查 | 证据 | 结果 |
| --- | --- | --- |
| 租约宿主 | 本会话在隔离执行宿主运行；`hostname`=`1e488991306d` | PASS（主机名本身不作为沙箱证明） |
| 沙箱隔离 | 唯一后缀 `/work/bridge-arch-20261219T231833Z-106549` + 独立 `/tmp/bridge-arch-20261219T231833Z-106549`，未用共享 checkout | PASS |
| `/work/bridge` 是 git 仓 | `git -C /work/bridge rev-parse --show-toplevel` → `/work/bridge` | PASS |
| remote 经 insteadOf 指向 broker | `origin`=`https://code.stickland.top/.../stickland1101/bridge.git`；`insteadOf` 含 `https://github.com/`、`git@github.com:` | PASS |
| 磁盘 | `df -BG /work`：可用 90–97G（随构建缓存变化），远大于 20G | PASS |
| broker 瞬时错误 | 本次 push 一次成功 rc=0；未触发 522/5xx 重试路径 | PASS |

## 先失败证据与代码入口搜索

- 修改前 `main` 的 Go 入口里没有 transcript archive 子命令；`rg -i 'archive' cmd internal` 只命中
  workspace tar/manifest、artifact/spec 归档等无关路径。`bridge help` 的运维入口只有
  `artifacts list|ensure|gc` 一类，没有 `transcript archive`（与任务 07:14 实核一致）。
- 仓库里已有两个运维脚本入口：`deploy/transcript-retention.py`（ACP gzip，7/30d）
  与 `deploy/session-archive-retention.py`（ACP+`.pi`，14d，JSONL 索引）。
  它们不是 `bridge` 二进制子命令；线上 `b2ae06c` 没有对应 CLI。
- `ff196573`：在隔离 clone 执行 `git fetch --depth 1 origin ff196573` 返回
  `fatal: couldn't find remote ref ff196573`，`git cat-file -t` 为 `Not a valid object name`。
  因此该 commit **UNKNOWN/不可核**，不能据此报“已在线”；本次按“没有可核入口”实现。
- 磁盘先失败条件：本执行宿主 `df` 远大于 9.5G；控制面转录目录
  `/home/collin/.local/share/codeg/acp-transcripts`（映射到 `/work` 下）在本宿主不可见，
  控制面实际剩余空间与“最近跑”状态均为 **UNKNOWN**，不报 PASS。低磁盘前提来自 lane
  任务描述（控制面 3.7G/1880 文件），未在本宿主复核。

## 实现

新增 `cmd/bridge/transcript.go`，`main.go` 接线：

```
bridge transcript archive [-root DIR] [-index PATH] [-status PATH] \
  [-archive-after 72h] [-settle 1s] [-limit N] [-apply|-dry-run] [-json]
```

- 默认 dry-run；`-apply` 显式开启；同时显式 `-dry-run` 与 `-apply` 退出 2。
- 默认根 `CODEG_ACP_TRANSCRIPTS` 或 `~/.local/share/codeg/acp-transcripts`；
  默认窗口 72h（3 天）。
- 只选普通 `.jsonl`（symlink 跳过）、mtime 严格过窗、无 `.jsonl.gz` 兄弟、
  且尾窗 128KiB 最后一条可解析记录为 `turn_end`。尾行半截/不可解析/非 `turn_end`
  视为在飞，绝不碰。
- 按 mtime UTC 日期分组排序；索引为 JSONL（`day` 字段），状态为 JSON。
- apply：settle 双判 → 同目录临时 gzip → 解压回读校验 size+sha256 →
  `link` 到 `<id>.jsonl.gz`（不覆盖）→ 回填 mtime → 索引 fsync →
  最后 unlink 明文。任何失败都保留明文。
- 归档仍是同目录 `<id>.jsonl.gz`，保持 `internal/dispatch` 透明读取与
  keeper “归档=已结算、永不判活”契约。
- 最近运行状态默认 `$BRIDGE_STATE_DIR/transcript-archive-status.json`；
  索引默认同目录 `transcript-archive-index.jsonl`。

同时交付 `deploy/cron/bridge-transcript-archive.cron` 与
`docs/transcript-archive.md`。

## 测试

```
go test ./cmd/bridge -run 'TestTranscript|TestLiveFromTranscriptsIgnoresGzipArchive' -count=1 -v
```

结果：PASS（`ok github.com/stickland1101/bridge/cmd/bridge 0.636s`），包含：

- `TestTranscriptTailKindSettled`：`turn_end`/`kind` 字段、在飞、半截尾、空文件。
- `TestTranscriptArchiveDryRunThenApply`：dry-run 零归档/零索引；apply 后明文删除、
  解压内容与 sha256 一致、在飞与新鲜文件不动、索引/状态字段正确。
- `TestTranscriptArchiveSkipsExistingSibling`、`TestTranscriptArchiveLimit`。
- 既有 `TestLiveFromTranscriptsIgnoresGzipArchive` 回归 PASS。

`go vet ./cmd/bridge`：无输出，rc=0。

## 冒烟（真 CLI，非 unit/build）

模块/命令：`bridge transcript archive`（`go build -o /tmp/.../bin/bridge ./cmd/bridge` 后真启动）。

Fixture（独立临时 root/state，不碰真实 codeg 目录）：4 个 ACP `.jsonl`，各 37,908/37,909
bytes；`settled-a`（4d，尾 `turn_end`）、`settled-b`（10d，尾 `turn_end`）、
`inflight`（4d，尾 `tool_call`）、`fresh`（1h，尾 `turn_end`）。

```
$BIN transcript archive -root $SM/acp-transcripts -index $SM/state/index.jsonl -status $SM/state/status.json -settle 0
# rc=0
# would-archive settled-b (day 2026-12-09) + settled-a (day 2026-12-15)
# summary mode=dry-run scanned=4 candidates=2 archived=0 errors=0

$BIN transcript archive -root $SM/acp-transcripts -index $SM/state/index.jsonl -status $SM/state/status.json -settle 0 -apply
# rc=0
# archived settled-b bytes_in=37908 bytes_out=1176 ratio=0.0310 sha256=8a452f...
# archived settled-a bytes_in=37908 bytes_out=1176 ratio=0.0310 sha256=8a452f...
# summary mode=apply scanned=4 candidates=2 archived=2 bytes_in=75816 bytes_out=2352 saved=73464 ratio=0.0310 errors=0
```

校验结果：

- `gzip -dc <archive> | sha256sum` 对两个归档均等于索引 sha256
  `8a452f04ba4248098d879291761bfd93aa8225f5b478f6cab6d34108bc27e722`。
- `inflight.jsonl` 与 `fresh.jsonl` 仍在，sha256 与运行前一致（未被碰）。
- 索引 2 行；合计 bytes_in=75816，bytes_out=2352，压缩后约 **3.10%**（省 73464 bytes）。
- 状态 JSON：`mode=apply archived=2 candidates=2 errors=0 exit_code=0`，含 `last_run`。
- 汇总：`dry_rc=0 apply_rc=0 SMOKE PASS`。

## 控制面 cron 行

`deploy/cron/bridge-transcript-archive.cron`（只交付，不自动安装）：

```
23 4 * * * collin /usr/local/bin/bridge transcript archive -root /home/collin/.local/share/codeg/acp-transcripts -apply >> /home/collin/.local/state/bridge/transcript-archive.log 2>&1
```

首次启用前先手工 dry-run 审 `would-archive`；运行用户须与写转录的 codeg 用户一致。

## 小批验证 codeg 旧会话（UNKNOWN 不报 PASS）

1. 基线：`df -h /`；读 `~/.local/state/bridge/transcript-archive-status.json`
   （缺失记 UNKNOWN）。
2. 小批 dry-run：`bridge transcript archive -limit 5`。核对 5 行
   `would-archive` 的 `last_kind=turn_end` 与状态 `mode=dry-run candidates=5`；
   候选不足 5 记 UNKNOWN，不报 PASS。
3. 小批真跑：`bridge transcript archive -limit 5 -apply`。要求 rc=0 且 5 行
   `archived ... ratio=... sha256=...`。
4. 校验：`tail -n 5 ~/.local/state/bridge/transcript-archive-index.jsonl`，对每行
   `gzip -dc <archive_path> | sha256sum` 与索引 `sha256` 比较：相等 PASS；
   不等 FAIL；归档不存在/无法解压 UNKNOWN。
5. 复跑 dry-run 确认这 5 个不再出现；记录 `df -h /` 回收量。

## 新问题

无。

## UNKNOWN（不报 PASS）

- `ff196573` 在远端不可解析；无法确认该归档代码是否存在。
- 控制面实际 `df`、真实转录 3.7G/1880 文件、线上 `b2ae06c` 的 `bridge help`、
  以及是否有已安装定时任务：本执行宿主不可见，均为 UNKNOWN；需在控制面按上面的
  小批步骤复核。
