# 磁盘保留核验报告（DISK-RETENTION-VERIFY-20261219）

- Lane：`fix/disk-retention-verify-20261219`
- Repo：`bridge`（只推本 fix 分支，目标 `beta`）
- 基线：`origin/main` = `ea5115e09b2ee8792a777b5d189e8d25200c766b`
  （`git ls-remote` 现场值；本 lane 起点）
- 隔离 worktree：`/work/bridge-disk-retention-verify-20261219-827dd531`
- 会话临时目录：`/work/.tmp-disk-retention-verify-827dd531`
- Marker：`DISK-RETENTION-VERIFY-DONE`
- 性质：**纯报告**。未删任何控制面文件、未改控制面配置、未装/停 cron 或 systemd、未部署、未重启。
  本报告**无冒烟**（原因见「冒烟」节）。

## 0. 结论摘要

1. 四类保留机制（session-backups 6 份/24h、旧转录归档压缩、9.5/8.5 GiB 水位自动归档、部署删旧镜像留线上+2 回滚）的代码、单测、文档、systemd/cron 文件**都已合入 main**，且与原始/ rebase 分支内容等价。
2. 但 main 只是**交付文件**，仓库不会自动安装这些 cron/timer。控制面实际装了哪些、门是否打开，本容器无控制面 SSH，**UNKNOWN**。
3. 控制面 8.0 GiB 余量下，仓库内最可能“每半小时 `--apply` 在跑”的是 `bridge-session-backups-retention.cron`（`7,37 * * * *`）。该脚本在 `SETTLED-SESSIONS-MIGRATED` 门未开时**零删除并 rc=3**：cron 看起来在跑，实际上不回收空间。
4. 即使门打开，现有链路在 8.0 GiB 时也主要是 **gzip 归档 + 告警**，不是真正删除；`.pi` 归档没有删除期，镜像保留没有周期触发，codeg DB 只有手工 prune 命令、无定时维护。
5. 因此 8.0 GiB 的缺口不是“补丁没合 main”，而是：**门/接线/删除策略/容量治理**四类。可派 lane 与先失败验收见第 5、6 节。

## 1. Gate0 与限制

| 项 | 实测 |
|---|---|
| hostname | `7dc80b524015`（非控制面 `hcss-ecs-47d5`；12 位 hex 不作为沙箱证明） |
| `/work` 正面核验 | 存在，`drwxr-xr-x root root`，`test -w /work` 通过 |
| 租约侧磁盘预检 | `df -h /work /tmp`：overlay 108G，Avail 约 103G（>=20G，未拒绝取仓） |
| 控制面磁盘 | 任务书给定约 8.0 GiB；本容器**不能**直连控制面测量，未伪造 `df` |
| 控制面 SSH | 无。未读控制面 `/home/collin`、cron、systemd、docker、DB |
| 隔离与取仓 | 从已 provision 的 `/work/bridge`（已有 broker insteadOf）取 main；因 broker fetch 502，改用 `/work/bridge-merge-bn-...` 已取的 `origin/main`（`ea5115e`）建 worktree；未匿名克隆私仓、未记录凭据值 |
| 读取纪律 | 只 `rg` 定位 + 小段读取；未整仓/整报告全量读；未触碰内容不明目录 |

## 2. main 等价补丁态核验

### 2.1 等价证据（均在本 lane worktree 实跑）

```text
$ git diff --stat origin/beta HEAD -- \
    deploy/session-backups-retention.py deploy/session-archive-retention.py \
    deploy/disk-watermark-governor.py deploy/image-retention.py
（空：main 与 beta 的四个模块 blob 相同）

$ git diff --stat ff19657 HEAD -- \
    deploy/session-archive-retention.py deploy/disk-watermark-governor.py deploy/image-retention.py \
    deploy/test_session_archive_retention.py deploy/test_disk_watermark_governor.py \
    deploy/test_image_retention.py docs/session-archive-retention.md \
    deploy/systemd/bridge-session-archive-retention.service \
    deploy/systemd/bridge-session-archive-retention.timer \
    deploy/systemd/bridge-disk-watermark-governor.service \
    deploy/systemd/bridge-disk-watermark-governor.timer \
    deploy/cron/bridge-session-archive-retention.cron \
    deploy/cron/bridge-disk-watermark-governor.cron \
    Makefile deploy/docker/run-control-compose.sh deploy/docker/run-control-docker.sh
（空）

$ git -C /work/bridge-merge-bn-... show ca810f2:deploy/session-archive-retention.py > "$TMP/ca810f2-session-archive-retention.py"
$ diff -u "$TMP/ca810f2-session-archive-retention.py" deploy/session-archive-retention.py
（无输出；disk-watermark-governor.py、image-retention.py 及三个测试/文档同样无差异）

$ for c in ff19657 69e51f4 6ed6b74 ec86c9a; do git merge-base --is-ancestor $c HEAD && echo "ANCESTOR $c"; done
（全部 ANCESTOR）
```

- `ca810f2` / `d0a178d` 不是 main 祖先，是 rebase 前的重复补丁；`git cherry`/内容对照证明其 patch 已在 main。
  既有 `reports/retention-delete-rebase-20261219.md` 也记录：4 个提交全部 drop，rebase 后树与 main 完全相同（0 文件差异）。
- 结论：**没有发现“main 少了某段保留补丁”**。main 上四个模块与 `beta` 一致。

### 2.2 main 现有机制与默认值

| 机制 | main 代码默认值 | 单测（main 实跑） | 定时/接线文件 | 判定 |
|---|---|---|---|---|
| `deploy/session-backups-retention.py` | `MAX_COUNT=6`、`MAX_AGE_HOURS=24`、`MAX_TOTAL_BYTES=1 GiB`；最新永不删；`--apply` 需非空普通 marker `SETTLED-SESSIONS-MIGRATED`（或 `--migration-gate` / env） | `Ran 12 tests ... OK` | `deploy/cron/bridge-session-backups-retention.cron`（`7,37`，`--apply`）、`deploy/systemd/bridge-session-backups-retention.{service,timer}` | 代码已落地；**控制面门状态 UNKNOWN** |
| `deploy/session-archive-retention.py` | ACP + `.pi`；`archive-after=14d`、最近 7 天硬保护、默认 archive（原子 gzip + 解压校验 + 索引）、默认 dry-run、`--apply` 才写 | `Ran 5 tests ... OK` | `deploy/cron/bridge-session-archive-retention.cron`（每日 `4:41`，`--apply`）、对应 systemd timer | 代码已落地；安装了没有 UNKNOWN |
| `deploy/disk-watermark-governor.py` | `<9.5 GiB` 触发一轮 archive（冷却 3600s）；`<8.5 GiB` 写 lane-inbox `blocked` 告警（冷却 3600s）；永不删除 | `Ran 6 tests ... OK` | `deploy/cron/bridge-disk-watermark-governor.cron`（`*/15`）、对应 systemd timer | 代码已落地；**是否安装 UNKNOWN** |
| `deploy/image-retention.py` | 受管前缀 `bridge-`；保留线上/运行中 + 最新 2 个回滚（最低 2）；默认 dry-run；`--inventory` 只读 | `Ran 5 tests ... OK` | **只有** `deploy/docker/run-control-compose.sh`、`run-control-docker.sh` 末尾第 6 步 `--apply`（非致命）；**无 timer/cron** | **部分落地**：无周期触发 |
| `deploy/transcript-retention.py`（旧） | ACP 转录 `7d` 压缩 / `30d` 删除；默认 dry-run；删除需 `--apply-delete` | 既有 16 例（本次未跑） | `deploy/cron/bridge-transcript-retention.cron` 交付的命令**没有 `--apply`**（按文件原样安装即 dry-run） | 代码已有；删除与索引不联动 |
| `deploy/disk-memory-governance.py`（旧） | 磁盘 `12 GiB warn / 8 GiB critical`；到线只调用 `transcript-retention --apply` 与 `provider-status-retention --apply`，**绝不传 `--apply-delete`** | 既有 18 例（本次未跑） | `deploy/cron/bridge-disk-memory-governance.cron`（`*/15`，交付为 dry-run） | 代码已有；与 9.5/8.5 governor 并存 |
| `bridge db prune-events` | 有 CLI（`--dry-run/--json`、30d/90d/1e6 默认），`internal/bridgedb/retention.go` 有事务实现 | Go 测试既有 | **无 cron/timer** | 只有手工入口 |

## 3. 8.0 GiB 下现有链路的真实行为

按“每半小时 `--apply` in repo”的唯一匹配项 `session-backups`（`7,37`）推演：

| 路径 | 8.0 GiB 时会发生什么 | 是否真正释放空间 |
|---|---|---|
| `session-backups-retention --apply` | 门关闭：打印 `gate=blocked gate_reason=gate-missing ... deleted=0`，stderr 拒绝，rc=3；门打开：仅按 6 份/24h/1GiB 删快照 | 门关闭时 **0**；门打开时取决于备份目录大小（UNKNOWN） |
| `session-archive-retention --apply` | >14d 且已结算的 ACP/`.pi` `.jsonl` 变 `.jsonl.gz`，写索引；7 天内不碰 | 压缩有收益，但不删归档 |
| `disk-watermark-governor` | <9.5 调 archive；<8.5 写告警；冷却内跳过 | **0 删除**；告警不释放空间 |
| `disk-memory-governance --apply` | 到 8 GiB critical 也只 gzip 转录 + provider-status；不删归档 | 少量压缩收益 |
| `image-retention --apply` | 只有运行部署脚本时才执行；无周期任务 | 部署时才可能回收 |
| `bridge db prune-events` | 无定时，不会自动跑 | 0 |

因此：**“retention cron 在跑”与“空间在回收”不是同一件事**。在无控制面取证的情况下，最直接的判定顺序是：
先确认半小时 cron 是哪一个、门是否 open、候选回收字节是多少，再决定是否派删除类 lane。

## 4. PLAN §磁盘根治项：已落地 vs 缺口

`PLAN` 原文不在本仓库（`rg`/`find` 未定位到独立 PLAN 文档；与既有报告 `beta-ancestor-audit-20261218.md` 的结论一致）。下表按任务书列出的磁盘根治项核对，**不逐字引用 PLAN**：

| # | 根治项 | main 代码 | 控制面生效 | 缺口 |
|---|---|---|---|---|
| P1 | session-backups 限 6 份 / 24h（+1 GiB） | 已落地 + 12 例 | UNKNOWN | 迁移门 marker 是否存在；门关闭时定时器空转；无自动“已结算会话已归档”证据链 |
| P2 | 旧转录归档压缩 | 已落地（旧 7d gzip；新 14d archive + 索引，ACP+`.pi`） | UNKNOWN | 旧 cron 交付为 dry-run；`.pi` 归档无删除期；旧 30d 删除可删掉新索引引用的 `.gz`；索引只写不读、不轮转 |
| P3 | 水位自动 retention（9.5/8.5） | 已落地 + 6 例 | UNKNOWN | 是否安装；到线只 archive/告警不删除；与旧 12/8 governance 双阈值并存，无单一 owner |
| P4 | 部署删旧镜像，留线上 +2 回滚 | 已落地 + 5 例 + 两处部署 hook | 仅部署时 | 无周期 timer/cron；hook 非致命；不覆盖其它部署入口；无控制面镜像清单取证 |
| P5 | （隐含）迁移门 | 已落地 | UNKNOWN | 门证据与开门流程未自动化；盲写 marker 有删除未归档会话的风险 |
| P6 | （隐含）归档索引 | 已落地 | UNKNOWN | 无读取/校验/轮转；无 dangling 检测 |
| P7 | codeg DB 只增不减 | 只有手工 `prune-events` | 否 | 无定时 checkpoint/prune；无 WAL 体积监控；VACUUM 在 8G 余量下不可在线做 |
| P8 | 磁盘保留区 / 写停 | 仅审计脚本识别 `.disk-reserve` 保护路径 | 否 | 无 reserve 强制、无低水位写停/背压 |

## 5. 可派 lane 缺口清单

> 每项都给出目标、证据、交付与“先失败”验收。控制面动作类 lane 需要控制面权限；纯代码 lane 可在租约侧完成并合 `beta`。

### L0 `disk-measure-control`（前置取证，只读，控制面权限）

- 目标：在控制面只读拿到真实构成，禁止盲删。
- 依据：`deploy/disk_memory_audit.py` 已存在但无定时/无控制面运行证据。
- 交付：一份只读 JSON + top-N 目录/镜像/DB/WAL 清单；明确“不执行删除”。
- 先失败验收：无法在控制面读到 `audit host=... status=... free_gib=...` 即失败；当前无任何控制面 audit 产物。

### L1 `session-backups-gate-proof`（控制面只读 + 人工迁移证据）

- 目标：确认半小时 cron 的 root、门状态、候选字节；只有证明已结算会话已迁移/归档后才允许开门。
- 依据：`--apply` 在门关闭时 rc=3 零删除（代码与 12 例单测）。
- 交付：dry-run 原文、候选路径/字节、迁移去向证据、开门检查单；不得盲写 marker。
- 先失败验收：
  ```bash
  ROOT=$HOME/.local/state/colab-lab/session-backups
  out=$(python3 deploy/session-backups-retention.py --root "$ROOT")
  printf '%s\n' "$out" | grep -q 'gate=open'   # 门缺失/空/ symlink 时必须失败
  ```
  当前若 marker 不存在即失败（`gate=blocked gate_reason=gate-missing`）；开门且有迁移证据后才转绿。

### L2 `watermark-governor-install`（控制面接线）

- 目标：把已合入的 9.5/8.5 governor 真正装到控制面并核对日志。
- 依据：`deploy/systemd/bridge-disk-watermark-governor.{service,timer}` 与 cron 只交付文件；timer `*:0/15`。
- 交付：安装/启用记录、首次运行的 `level=run|critical` 原文、冷却行为、lane-inbox 告警路径。
- 先失败验收：
  ```bash
  systemctl --user list-timers --all | grep -q bridge-disk-watermark-governor.timer
  journalctl --user -u bridge-disk-watermark-governor.service -n 20 | grep -q 'level='
  ```
  当前未安装即失败；安装并产生日志后通过。

### L3 `image-retention-periodic`（代码 lane，合 beta）

- 目标：镜像保留不再只依赖部署 hook。
- 依据：`rg image-retention` 仅命中两个部署脚本；`ls deploy/systemd deploy/cron | grep -i image` 为空。
- 交付：新增 `deploy/systemd/bridge-image-retention.{service,timer}` 或 cron（dry-run 先跑，显式 `--apply` 才删）、Makefile/docs/测试；保持线上+2 回滚语义。
- 先失败验收：
  ```bash
  test -f deploy/systemd/bridge-image-retention.timer   # 当前失败
  make test-image-retention                            # 当前已通过，作为回归
  ```
  加 timer 后通过；再用 `--inventory` 假清单断言 live+r1/r2 保留、old 删除。

### L4 `archive-index-delete-safety`（代码 lane，合 beta）

- 目标：消除旧 `transcript-retention --apply-delete` 删除新归档索引所引用 `.gz` 的悬空引用。
- 依据：`deploy/transcript-retention.py` 无 `index`/`session-archive` 引用；索引只有 writer。
- 交付：旧删除路径识别索引并跳过，或明确在启用新模块时禁用旧 `--apply-delete`（配置/文档/测试）。
- 先失败验收（临时目录）：
  ```bash
  # 1) 造一个 20 天前已结算 ACP 样本，跑 session-archive-retention --apply，得到 index 一行
  # 2) 把旧 transcript-retention 的 delete-after 设为 0，跑 --apply --apply-delete
  # 3) 断言 index 里的 archive_path 仍然存在
  test -f "$(python3 -c 'import json,sys;print(json.loads(open(sys.argv[1]).readline())["archive_path"])' "$IDX")"
  ```
  当前预期失败（被旧模块删除）；修复后通过。

### L5 `codeg-db-maintenance`（代码 + 控制面，先 dry-run）

- 目标：把 WAL checkpoint 与 `bridge db prune-events --dry-run` 变成可审计的维护任务。
- 依据：`cmd/bridge/db.go` 有 `prune-events`，但 `deploy/systemd|deploy/cron` 无 DB 维护 unit。
- 交付：dry-run 默认的维护 unit + 体积监控/门限；经人工窗口后再 `--apply`；不在线 VACUUM。
- 先失败验收：
  ```bash
  test -f deploy/systemd/bridge-codeg-db-maintenance.timer   # 当前失败
  bridge db prune-events --dry-run --json                    # 需有输出且不写库
  ```
  当前无 unit 即失败；加 unit 并通过 dry-run 后转绿。

### L6 `retention-single-owner`（代码/文档 lane，合 beta）

- 目标：明确 12/8 governance 与 9.5/8.5 governor 的主次，避免重复 archive、冲突阈值。
- 依据：两个模块默认阈值不同且都可独立启用；`docs/disk-memory-governance.md` 与 `docs/session-archive-retention.md` 各自描述。
- 交付：单一 owner 约定 + 配置校验（例如同时启用时拒绝或只保留一个）+ 测试/文档。
- 先失败验收：
  ```bash
  # 配置校验器在两者同时启用时应报错/降级；当前无该校验
  python3 deploy/disk-watermark-governor.py --dry-run --disk-free-gib 8.0
  python3 deploy/disk-memory-governance.py --json
  # 断言只允许一个 archive owner（当前两者均可跑，等于失败）
  ```

### L7 `archive-index-rotate`（代码 lane，合 beta）

- 目标：归档索引按大小/年份轮转，避免长期无限增长。
- 依据：索引每归档一行追加 + fsync，无轮转/读取方。
- 交付：轮转策略 + 测试；不破坏现有字段。
- 先失败验收：
  ```bash
  test -f deploy/systemd/bridge-session-archive-index-rotate.timer   # 当前失败
  # 或单测断言超过 N 字节后生成 .1 且新索引仍可追加
  ```

## 6. 先失败验收草稿（汇总）

> 均为**草稿**，本报告 lane 只实跑了静态存在性检查和既有单测；未在控制面执行，未做删除类冒烟。
> 原则：先只读/临时目录，再 dry-run，最后才 `--apply`；控制面删除必须另派有权限且带证据的 lane。

```bash
# 通用前置：隔离临时目录，不碰控制面
export TMPDIR=/work/.tmp-disk-retention-verify-827dd531
mkdir -p "$TMPDIR"

# A. 门状态（只读）
python3 deploy/session-backups-retention.py --root "$HOME/.local/state/colab-lab/session-backups" \
  | tee "$TMPDIR/session-backups-dryrun.txt"
grep -q 'gate=open' "$TMPDIR/session-backups-dryrun.txt"

# B. 水位 governor 已接线
systemctl --user list-timers --all | grep -q bridge-disk-watermark-governor.timer

# C. 镜像周期保留存在
test -f deploy/systemd/bridge-image-retention.timer

# D. 索引不被旧删除路径破坏（临时 fixture，见 L4）
# E. DB 维护 dry-run 入口
bridge db prune-events --dry-run --json
test -f deploy/systemd/bridge-codeg-db-maintenance.timer

# F. 双 owner 校验
python3 deploy/disk-watermark-governor.py --dry-run --disk-free-gib 8.0
# 断言只允许一个 archive owner（当前无校验，预期失败）
```

## 7. 新问题

1. **半小时 `--apply` 可能是空转**：门关闭时 rc=3、零删除；cron 仍会每半小时“成功调度”。这会让“定时器在跑”的观测误导容量判断。
2. **只有告警/归档，没有低水位删除闭环**：8.0 GiB 已低于 8.5 告警线，governor 最多写 lane-inbox；8 GiB critical 的旧 governance 也不传 `--apply-delete`。
3. **镜像保留无周期触发**：只有两个部署脚本尾部 hook；不部署就不回收，且 hook 失败仅 WARN。
4. **归档索引是悬空风险**：旧 `transcript-retention --apply-delete` 不读索引；`.pi` 归档则没有删除路径。
5. **双阈值双 owner**：12/8 与 9.5/8.5 同时存在，无互斥/优先级校验。
6. **DB 只增不减没有定时维护**：有 `prune-events` 但没有 unit；40G 盘余 8G 时也不适合在线 VACUUM。
7. **控制面取证缺失**：没有控制面 audit 产物，无法判断 8.0 GiB 主要构成，任何删除都可能误伤。

## 8. 冒烟

**纯报告，无冒烟。** 未部署、未安装/重载 cron/systemd、未运行控制面保留脚本、未执行删除、未访问控制面。

仅有的执行证据是隔离 worktree 中的既有单测（非冒烟）：

```text
make test-session-backups-retention   -> Ran 12 tests ... OK
make test-session-archive-retention   -> Ran 5 tests ... OK
make test-disk-watermark-governor     -> Ran 6 tests ... OK
make test-image-retention            -> Ran 5 tests ... OK
```

## 9. 回滚与风险

- 本分支只新增本报告，回滚即不采用或 `git revert`。
- 报告中的命令均为草稿；未对控制面产生任何写操作。
- 若后续 lane 开门或删镜像，必须先有控制面只读取证与可回滚保留策略；不得盲删内容不明目录。

---

DISK-RETENTION-VERIFY-DONE
