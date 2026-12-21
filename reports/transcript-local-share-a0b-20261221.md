# transcript local_share A0 最小载荷结算报告

- 任务：`fix/transcript-local-share-a0b-20261221`（repo=bridge，7505 A0 拆小：只做 transcript local_share A0 最小载荷）
- marker：`TRANSCRIPT-LOCAL-SHARE-A0B-DONE`
- 隔离目录：`/work/bridge-localshare-a0b-1533`
- 会话 tmp：`/tmp/lane-localshare-a0b-1533/`
- 基线：`origin/main` = `f3d96344f2c4161f9efa5454f066d4bbc948657c`
- 分支：`fix/transcript-local-share-a0b-20261221`
- 代码 checkpoint 头：`673d83f7b824854be1a7c82943e938ad025e4e14`（报告入库后的最终头见 lane_notify `done` 的 commit 字段）
- 判定：**A0 最小载荷完成（脚本 + fixture 真跑 + 报告）；未合并 main/beta、未部署、未接生产线**（按任务要求只推本分支）

## Gate0（正面核落点）

| 检查 | 证据原文/结果 | 结论 |
| --- | --- | --- |
| 主机名 | `hostname` = `f691c7ae99b9`；不是控制面 `hcss-ecs-47d5` | PASS（主机名不单独作为沙箱证明） |
| `/work` | `ls -ld /work` → `drwxr-xr-x ... /work` | PASS |
| 目标仓是 git 仓 | `git -C /work/bridge rev-parse --is-inside-work-tree` → `true` | PASS |
| remote 经 insteadOf 指向 broker | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；global `insteadOf` 含 `https://github.com/` 与 `git@github.com:` → 同一 broker 前缀 | PASS |
| 磁盘 | `df -Pk /work`：`overlay ... 110862124 可用（2% used）` | PASS（充足） |
| checkout 缺失处理 | `/work/bridge-localshare-a0b-1533` 初始不存在；insteadOf 已在，执行隔离 clone 成功 `rc=0` | PASS |
| 隔离 clone | `git clone --filter=blob:none --no-checkout https://code.stickland.top/.../bridge.git /work/bridge-localshare-a0b-1533`；随后 `git reset --hard HEAD` + `git checkout -b fix/transcript-local-share-a0b-20261221 origin/main` | PASS |
| 基线远端头（开始时） | `git ls-remote origin refs/heads/main refs/heads/beta`：`main=f3d96344...`，`beta=402346e6...`；未见本任务分支 | PASS |
| 凭据 | 未匿名直连 github.com，未读取/抄写任何凭据值；broker 由 git/http 既有能力链处理 | PASS |

## 落点与实现（A0 最小载荷）

仓内原有 `transcript archive` / `transcript-retention.py` / `session-archive-retention.py`，没有 `local_share` 指标入口。本次不改动既有归档/保留模块，新增独立只读脚本：

- `deploy/transcript-local-share.py`（新增，0755，纯标准库）
  - 复用现有转录根约定：`CODEG_ACP_TRANSCRIPTS` > `~/.local/share/codeg/acp-transcripts`（与 `cmd/bridge/transcript.go`、laneq/dash/keepersnap 一致，不复制归档逻辑）。
  - `--local-root DIR`（默认同现有约定），`--remote-root DIR` 可重复作为对照/远端根。
  - 只读递归扫描普通文件 `.jsonl` / `.jsonl.gz`，跳过 symlink；同一根内同 id 明文优先于 `.gz`，跨根按 id（basename 去后缀）合并，避免重复计数。
  - 统计：`local_share = local_files / 全部唯一转录数`；同时给 `local_bytes_share = local_bytes / (local_bytes + remote_only_bytes)`，并分列 `local_only_files / shared_files / remote_only_files`。
  - 输出稳定 `transcript-local-share key=value` 一行；`--json` 输出 `bridge-transcript-local-share/v1`；`--list` 附带逐转录分类。
  - 错误分类：根缺失/不是目录 → rc=2；所有根合计 0 个转录 → rc=1（UNKNOWN，不报 PASS）；有转录 → rc=0。
- `deploy/test_transcript_local_share.py`（新增，0755，纯标准库 fixture 子进程真跑 CLI）
  - 覆盖本地/共享/远端分类、明文优先、缺根 rc=2、空根 rc=1、env 默认根覆盖。

## 冒烟（模块 + 确切命令 + rc 原文）

模块：`deploy/transcript-local-share.py`（新增脚本真启动/真调用；非 unit/build 代替）。

### Fixture 构造与真跑

在会话专属 tmp 构造 4 个唯一转录（本地 3 个含 1 个 `.gz`，远端 2 个含 1 个共享），另放 1 个 symlink 验证跳过：

```bash
SM=/tmp/lane-localshare-a0b-1533/fixture
rm -rf "$SM"; mkdir -p "$SM/local/pi-remote" "$SM/local/codex-remote" "$SM/remote/pi-remote"
printf '{"k":"turn_start"}\n{"k":"agent_message_chunk","p":{"content":{"text":"LOCAL-ONLY"}}}\n{"k":"turn_end","p":{"stopReason":"end_turn"}}\n' > "$SM/local/pi-remote/local-only.jsonl"
printf '{"k":"turn_start"}\n{"k":"turn_end","p":{"stopReason":"end_turn"}}\n' > "$SM/local/pi-remote/shared.jsonl"
printf '{"k":"turn_start"}\n{"k":"turn_end","p":{"stopReason":"end_turn"}}\n' > "$SM/local/codex-remote/archived.jsonl"
gzip -c "$SM/local/codex-remote/archived.jsonl" > "$SM/local/codex-remote/archived.jsonl.gz"
rm "$SM/local/codex-remote/archived.jsonl"
printf '{"k":"turn_start"}\n{"k":"turn_end","p":{"stopReason":"end_turn"}}\n' > "$SM/remote/pi-remote/shared.jsonl"
printf '{"k":"turn_start"}\n{"k":"agent_message_chunk","p":{"content":{"text":"REMOTE-ONLY"}}}\n{"k":"turn_end","p":{"stopReason":"end_turn"}}\n' > "$SM/remote/pi-remote/remote-only.jsonl"
ln -s /etc/hostname "$SM/local/pi-remote/symlink.jsonl"

cd /work/bridge-localshare-a0b-1533
python3 deploy/transcript-local-share.py --local-root "$SM/local" --remote-root "$SM/remote" --list
rc=$?
echo "RC=$rc"
```

fixture 文件实际字节（`find "$SM" -maxdepth 3 -type f -printf '%s %p\n' | sort`）：

```text
132 /tmp/lane-localshare-a0b-1533/fixture/local/pi-remote/local-only.jsonl
133 /tmp/lane-localshare-a0b-1533/fixture/remote/pi-remote/remote-only.jsonl
66 /tmp/lane-localshare-a0b-1533/fixture/local/pi-remote/shared.jsonl
66 /tmp/lane-localshare-a0b-1533/fixture/remote/pi-remote/shared.jsonl
88 /tmp/lane-localshare-a0b-1533/fixture/local/codex-remote/archived.jsonl.gz
```

真跑输出原文：

```text
transcript-local-share schema=bridge-transcript-local-share/v1 local_root=/tmp/lane-localshare-a0b-1533/fixture/local remote_roots=1 total_files=4 local_files=3 local_only_files=2 shared_files=1 remote_only_files=1 local_bytes=286 remote_only_bytes=133 total_bytes=419 local_share=0.750000 local_bytes_share=0.682578
file class=local_only bytes=88 id=archived path=/tmp/lane-localshare-a0b-1533/fixture/local/codex-remote/archived.jsonl.gz
file class=local_only bytes=132 id=local-only path=/tmp/lane-localshare-a0b-1533/fixture/local/pi-remote/local-only.jsonl
file class=remote_only bytes=133 id=remote-only path=/tmp/lane-localshare-a0b-1533/fixture/remote/pi-remote/remote-only.jsonl
file class=shared bytes=66 id=shared path=/tmp/lane-localshare-a0b-1533/fixture/local/pi-remote/shared.jsonl
RC=0
```

（symlink `symlink.jsonl` 未计入，`total_files=4`；共享的 `shared.jsonl` 只计 1 次；本地 `.gz` 计入本地 88 bytes。）

### JSON 输出真跑

```bash
python3 deploy/transcript-local-share.py --local-root "$SM/local" --remote-root "$SM/remote" --json
echo "JSON_RC=$?"
```

输出原文：

```text
{"local_bytes": 286, "local_bytes_share": 0.6825775656324582, "local_files": 3, "local_only_files": 2, "local_root": "/tmp/lane-localshare-a0b-1533/fixture/local", "local_share": 0.75, "remote_only_bytes": 133, "remote_only_files": 1, "remote_roots": ["/tmp/lane-localshare-a0b-1533/fixture/remote"], "schema": "bridge-transcript-local-share/v1", "shared_files": 1, "total_bytes": 419, "total_files": 4, "v": 1}
JSON_RC=0
```

### 错误路径真跑（缺根 / 空根）

```bash
python3 deploy/transcript-local-share.py --local-root "$SM/missing" 2>&1
echo "MISSING_RC=$?"
mkdir -p "$SM/empty"
python3 deploy/transcript-local-share.py --local-root "$SM/empty" 2>&1
echo "EMPTY_RC=$?"
```

输出原文：

```text
transcript-local-share: root not found: /tmp/lane-localshare-a0b-1533/fixture/missing
MISSING_RC=2
transcript-local-share: no .jsonl/.jsonl.gz transcripts under roots local=/tmp/lane-localshare-a0b-1533/fixture/empty remote=0
EMPTY_RC=1
```

### 单测（fixture 子进程真跑）

```bash
cd /work/bridge-localshare-a0b-1533 && python3 deploy/test_transcript_local_share.py -v
```

输出原文：

```text
test_default_root_env_override (__main__.TranscriptLocalShareTest.test_default_root_env_override) ... ok
test_empty_roots_unknown_rc1 (__main__.TranscriptLocalShareTest.test_empty_roots_unknown_rc1) ... ok
test_local_share_with_fixture (__main__.TranscriptLocalShareTest.test_local_share_with_fixture) ... ok
test_missing_root_rc2 (__main__.TranscriptLocalShareTest.test_missing_root_rc2) ... ok
test_plain_preferred_over_gzip_sibling (__main__.TranscriptLocalShareTest.test_plain_preferred_over_gzip_sibling) ... ok

----------------------------------------------------------------------
Ran 5 tests in 0.286s

OK
UNIT_RC=0
```

## 全流程节（碰的资源、不存在怎么办、欠账入 PLAN）

### 触碰/新增资源

| 资源 | 动作 | 说明/不存在怎么办 |
| --- | --- | --- |
| `/work/bridge-localshare-a0b-1533` | 新建隔离 clone + 分支 | 初始不存在；先核 insteadOf 已指向 broker，再经 broker URL clone，成功后才继续；若 clone 失败按任务要求应 blocked + 零写停 |
| `/tmp/lane-localshare-a0b-1533/` | 新建会话 tmp 与 fixture | 作为本 lane 临时样本；不碰真实 `/home/collin` / codeg 转录根 |
| `deploy/transcript-local-share.py` | 新增 | 只读扫描脚本；根不存在 rc=2、空转录 rc=1（UNKNOWN 不报 PASS） |
| `deploy/test_transcript_local_share.py` | 新增 | fixture 子进程真跑；临时目录自建自删 |
| `reports/transcript-local-share-a0b-20261221.md` | 新增 | 本报告 |
| 共享 `/work/bridge` | 仅 Gate0 只读核验与 rg 定位；未修改、未提交 | 不改共享 checkout |
| 真实控制面转录根 / 远端执行端转录根 | 未接触（本容器不可见） | 生产 local_share 记 UNKNOWN，不用 fixture 冒充生产 PASS |
| `main` / `beta` | 未推送、未合并、未部署 | 任务要求只推本分支；欠账见下 |

### 欠账（入 PLAN）

1. **生产接线未做**：脚本尚未接入 dash/keeper/cron，也未产出线上 `local_share` 真实数值；当前只有 fixture 真跑 PASS。后续 lane 需在控制面给定 `--local-root` 与真实 `--remote-root`（或明确任务只需要单根时按单根语义）后跑一次并留档。
2. **远端根/对照根未定**：`--remote-root` 只是通用入口；生产上远端执行端转录根是哪个、是挂载目录还是导出清单，目前 UNKNOWN，需控制面/执行端维护方确认后再接线。
3. **未合 main/beta、未部署**：按任务约束本分支只推送待合并；合并/部署/整树门由后续合并 lane 完成。
4. **未定位到 7505/PLAN 原文**：仓内未找到名为 PLAN/7505 的对应文档，本 A0 仅按任务正文落地最小脚本+fixture+报告；若 PLAN 对 `local_share` 有更精确口径（例如按 receipt/ledger 而非远端目录），需在下一路对齐。
5. **未加 Makefile 测试入口**：为避免与并行分支争共享文件，本轮未改 `Makefile`；后续可补 `test-transcript-local-share` 目标（当前直接命令和 fixture 已可复跑）。

## 新问题

- 仓内原本没有 `local_share` 现成模块或文档，且未定位到 7505/PLAN 原文；为避免自造过重语义，本轮用“本地根/可选其它根、按 id 去重统计文件与字节占比”的最小可复核定义实现，并把生产口径与接线列为 PLAN 欠账（不报生产 PASS）。
- 无阻塞性新问题；未触发 blocked。

## UNKNOWN（不报 PASS）

- 真实控制面/执行端转录根在本容器不可见，真实生产 `local_share` 数值与远端根形态为 UNKNOWN。
- 本分支未合并、未部署、未接线，任务通用规则中的“完成=合并+部署+接线+真行”在本路按任务约束只做到代码+fixture+报告；合并部署由后续流程闭环。
