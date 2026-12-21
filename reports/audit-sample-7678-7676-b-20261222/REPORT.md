# 独立抽核报告 — 样本 7678 / 7676（bridge，B 轮续跑）

- 审计分支：`fix/audit-sample-7678-7676-b-20261222`
- 审计 marker：`AUDIT-SAMPLE-7678-7676-B-DONE`
- 审计对象基线：`main` / `origin/main` = `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`
- 被审两路共同基线：`6e16c990`（两路均为其线性后继；`main` 后续含 PR#53 race-A）
- 上轮：`fix/audit-sample-7678-7676-20261222@20217d0`（7690 部署窗 cancelled，本轮续跑）
- 性质：**纯报告/证据分支**，未改产品代码，未合并 `main`/`beta`，未部署；只推送本审计分支。
- 工具/环境：本机 `hostname`=`9e8255c7ea1b`，非控制面 `hcss-ecs-47d5`；`/work` 存在；隔离 worktree 复跑；凭据值未入日志/报告/提交；未匿名直连 github.com 私仓。

## 0. Gate0（正面核，实际执行）

- `hostname`=`9e8255c7ea1b` ≠ `hcss-ecs-47d5`；`/work` 存在，`/work/bridge` 为 git 仓。
- `origin` 经 `url.*.insteadOf`（github/cnb × https/ssh，共 4 条）指向 `code.stickland.top` 的 capability broker；未直连私仓。
- `df -h /work`：overlay 108G，可用 106G（2%）。
- 仅 12 位 hex 主机名不单独当作沙箱证明；同时以 `/work`、git 仓、broker rewrite、df 为准。
- Gate0 原文见 `evidence/gate0.txt`。

## 1. 逐路一行结论

| 路 | 目标分支 @ 头 | 结论 | 判据摘要 |
|---|---|---|---|
| 7678 | `fix/pool-collapse-colaba-20261222` @ `c4d7ab956b1cdbc0cb10be884351f4f8a1c304d9`（9 unique over `6e16c990`） | **PASS**（代码/测试/报告）；交付未达（未合并/未部署，且远端分支审计时已被删） | 独立复跑：pre-fix 红夹具 rc=1（4 路并发 `suspendCap` 塌到 `10m`）；自造短 TTL 红夹具 rc=1；最终 3 测试绿 rc=0（含 `explicit_short_suspend_ttl`→15m）；验收 5 项 `--expect-pass` rc=0；build/vet/全包/定向包 rc=0；registry shadow 有出口；报告如实标线上 UNKNOWN。 |
| 7676 | `fix/disk-retention-check-20261222` @ `6aae45fdf2bbf5516ebf6440ca7a42d2a1860d6b`（5 unique over `6e16c990`） | **PASS**（代码/测试/报告）；交付未达（未合并/未部署，且远端分支审计时已被删；systemd 激活/双调度守卫为债务） | 独立复跑：pre-fix `44fd6bf1` 红夹具 rc=1（apply 缺 ack 未拒 rc0、alert 参数不识别 rc2）；最终 9 个 retention 测试 + wiring rc=0；install.sh 无目标 `--check` 如实 rc=1、临时 cron/系统系统目录冒烟 rc=0；apply gate 缺 ack rc=2 且 lock/state/tree/index 全部 ABSENT；带 ack rc=0 写告警；报告如实标生产 UNKNOWN。 |

**退回项：无。** 未发现 D 级假绿、伪造测试输出或阻断性代码缺陷。两路均未达到“合并+部署+接线+真行”的完成态（被审报告自身已如实声明 UNKNOWN，未冒充 PASS）；**合并前必须先处理 §4 新问题 #1（远端目标分支已消失）**。新问题/债务均点名修复路径。

## 2. 机器门（ls-remote / unique / marker / overlap / 收据）

- 本地目标对象仍可达：7678=`c4d7ab95...`，7676=`6aae45fd...`；`git rev-list --left-right --count 6e16c990...<head>` 分别 `0 9`、`0 5`；共同基线祖先检查 rc=0。
- 头内 marker：7678 报告第 3/241 行含 `POOL-COLLAPSE-COLABA-DONE`；7676 报告第 3 行含 `DISK-RETENTION-CHECK-DONE`。
- diff 范围：7678 `20 files +1043/-119`，7676 `14 files +1041/-31`；与各自报告一致。相对 `main` 新增文件集合**零重叠**（`comm -12` 均为空），因此 `diff main..target` 中“删除 PR#53 race-A 文件”确属两路共同基线落后，不是被审支篡改。
- `done` 收据（MCP 读取）：7678 `branch/commit/marker` 与 `c4d7ab95`/`POOL-COLLAPSE-COLABA-DONE` 对齐；7676 与 `6aae45fd`/`DISK-RETENTION-CHECK-DONE` 对齐；摘要中的红绿、apply gate rc=2 零写、生产 UNKNOWN 与本审计实测一致。
- **新观察（高优先级，见 §4.1）**：Gate0/早期轮次 `ls-remote` 曾见两条目标远端头；结算时（`2026-12-21T18:18:07Z`）`git ls-remote origin refs/heads/fix/pool-collapse-colaba-20261222` 与 `.../fix/disk-retention-check-20261222` 均 **rc=0、0 行**；仅剩 stale remote-tracking 引用与本地对象/worktree。两提交均**不是** `origin/beta`/`main` 祖先（rc=1），也未在其它远端分支中。原文见 `evidence/machine_gate.txt`。

## 3. 逐路详核

### 3.1 7678 `fix/pool-collapse-colaba-20261222` — PASS（代码/测试/报告）

**真解问题核查**
- 提交链清晰：`6c21045f` 4 路红夹具 → `e7cca154` 修默认 2h suspend/可等待 cooldown/墙钟不重置/池选择轮转 → `f27998cf` 契约与文档 → `61faa814`/`f40f5232` 验收探针 → `37578574` 修残余 `DISPATCH_WAIT`/短 TTL 塌缩 → `c4d7ab95` 报告。
- `migrate.go`：`suspendCap` 只由 `BRIDGE_SESSION_SUSPEND_TTL` 配置（默认 2h）；`0/off` 表示不限；显式关闭 `BRIDGE_SESSION_NOALT_SUSPEND=0/off` 才退回总预算语义；正值 `suspendCap <= total` 时按 `total + suspendCap` 给尝试预算之后真实附加挂起窗口，不再得到 `suspendCap == total`。`migrateSessionRound` 的 suspendDeadline 锚定单一 `start`，终局退避解冻只放行一次选路并 `resetRound`，不按 `now+total` 重置墙钟。
- `internal/sched/colab_pool.go`：轮转选择登记 `LastSelected`，原子 `ColabAdmissionForPoolClaimPinMem` 在同一次 flock/updateJSON 内完成读在途+打分+记预留+记 `LastSelected`（生产入口 `internal/preflight/preflight.go:1207` 使用该原子 claim）；旧非原子入口保留兼容。`LastSelected` 影子行已登记 lifecycle registry，并写明 review 出口日期 2026-12-28。
- `main.go`：已结算会话跳过迁移并抽出 `finishSettledMigrationSkip`；`migrated>0` 时不补写终局 `endTask`，恢复后可继续 resume；迁移关闭但已迁移会话再次掉线时保持可恢复语义。
- 线上事故 traces/tasks 在本机零命中，线上归因/canary/backpressure/deploy 仍为 **UNKNOWN**；报告将“事故账 UNKNOWN”与“代码账红绿夹具”分开，未把推断写成线上事实。

**独立实际复跑（均在隔离 worktree）**
- 红夹具（`/tmp/audit-7678-red @ 6c21045`）：`go test ./cmd/acp-remote -run '^TestColabaFourWayExhaustionDoesNotCollapseSuspendCap$' -count=1 -v -timeout 60s` → **RED_RC=1**；`legacy_budget_only` 与 `legacy_budget_and_dispatch_wait_equal` 各 4 个并发会话失败，`suspendCap=10m0s collapsed to ... total=10m0s`。
- 审计方自造红夹具（同 pre-fix 提交临时加入后删除；`TTL=5m`、`MIGRATE_BUDGET=10m`、`DISPATCH_WAIT=10m` 断言 `suspendCap>total`）→ **SELFRED_RC=1**（`suspendCap=10m0s`）。补齐了被审报告 §5.1 只展示 2 个子例、而最终夹具新增第 3 子例的红先证据；被审报告未虚假陈述（§5.2 明确 3 子例）。
- 绿测试（`/tmp/audit-7678-wt @ c4d7ab9`）：三个目标测试（含 `explicit_short_suspend_ttl`，`budget=10m,Ttl=5m → want 15m`）→ **GREEN_RC=0**。
- 验收脚本：`./scripts/acceptance/pool-collapse-colabh-20261221/acceptance.sh --expect-pass` → **ACC_RC=0**；F2P-1/2/3 与 PROBE-1/2 全部 pass，输出“全部符合期望（mode=expect-pass）”。
- 整树门：`go build ./...` **BUILD_RC=0**；`go vet ./...` **VET_RC=0**（0 行）；`go test ./internal/sched ./internal/preflight` **PKGS_RC=0**（6.626s / 24.327s）；`go test ./cmd/acp-remote` **ACP_RC=0**（148.879s）。
- 生命周期 registry 校验：**REG_RC=0**，`rows=88 cap=39 dead-code=7 dual-write=10 kill-switch=12 shadow=12 workaround=8`。
- 原文见 `evidence/redgreen_7678.txt`。

**报告与规则核查**
- 报告章节含 Gate0、事故边界 UNKNOWN、terminal4 覆盖分析、最小修复、红/绿/验收证据、模块冒烟、新问题、完整流程（资源/缺失/PLAN 债务）、结算声明与 marker；未改产品代码外的东西。
- 单真相源/0=不限/错误分类/复用现成（terminal4、既有验收、registry）均自洽；shadow 有 review 出口；未合并未部署如实声明。结论 **PASS**（代码/审计），线上与交付完成度保持 UNKNOWN。

### 3.2 7676 `fix/disk-retention-check-20261222` — PASS（代码/测试/报告；含非阻断债务）

**真解问题核查**
- 提交链：`44fd6bf1` 只加 53 行 red-first 测试 → `4f86f1c5` 接线 policy/alert/apply gate/systemd owner/installer→`9c080d76` 文档+wiring 测试+make targets→`8a609499` 修 wiring 测试 `%h/bridge` 路径假设→`6aae45fd` 报告/文档。共 14 文件 `+1041/-31`。
- 复用现成模块：告警复用 `disk-watermark-governor.py:write_lane_alert`，未造第二套 lane-inbox 格式；policy JSON 为 apply gate（`ack=keeper-reviewed-dryrun`、env `BRIDGE_DISK_RETENTION_APPLY_ACK`、`escape_env`）、水位（9.5/8.5 GiB）、告警冷却/ lane/root 的单一真相源。
- apply gate 在创建锁/状态/树之前检查；缺 ack 返回 rc=2 且 `mode=dry-run/halted=true/reclaimed_bytes=0`；带 ack 才 `mode=apply`，告警写入 `disk-watermark-alerts/1-blocked-*.json`。
- 部署入口：`run-control-docker.sh` 137-139 与 `run-control-compose.sh` 116-118 在基线 `6e16c990` 与 `6aae45f` **逐字相同**（本支未改部署脚本）；compose `--check` 失败只 WARN 不阻断；docker 脚本只 `--enable` 不跑 `--check`。cron 源为单条 dry-run 调度，无隐式 `--apply`。
- 线上生产状态（`/etc/cron.d/bridge-disk-retention` 是否存在、旧调度停否、实际 dry-run 清单、`--apply` 是否启用、镜像/DB 维护）本机不可见，报告如实标 **UNKNOWN** 且未合并未部署。

**独立实际复跑（均在隔离 worktree）**
- 红先（`/tmp/audit-7676-red @ 44fd6bf1`）：`python3 deploy/test_disk_retention.py` → **RED_RET_RC=1**，2 失败：`test_apply_without_ack_gate_is_refused_with_zero_writes` 期待 rc=2 实得 rc=0（旧代码直接执行 apply）；`test_watermark_alert_written_then_cooldown_and_normal_silent` 实得 rc=2 `unrecognized arguments: --lane-inbox-root ... --alert-cooldown-seconds`。同提交 cron 测试 8 项 rc=0（systemd/新参数测试是在修复提交 `4f86f1c5` 才新增，故该处不作为红先失败项，也不虚假声明）。
- 最终（`/tmp/audit-7676-wt @ 6aae45fd`）：9 个 retention 测试逐个独立运行全部 **rc=0**：`test_disk_retention.py` 12 OK、`test_disk_retention_cron_install.py` 10 OK、`test_disk_retention_wiring.py` 2 OK、`test_session_backups_retention.py` 12 OK、`test_session_archive_retention.py` 5 OK、`test_disk_watermark_governor.py` 8 OK、`test_transcript_retention.py` 16 OK、`test_image_retention.py` 5 OK、`test_provider_status_retention.py` 15 OK；`make test-disk-retention-wiring` **WIRING_RC=0**。测试内含 `test_protected_codeg_data_is_never_actioned`（伪造 HOME 下 codeg 路径保护，reclaim=0、protected_paths=1）、过期 archive 删除需索引+解压校验。
- 安装器冒烟：`bash deploy/disk-retention-cron/install.sh --check`（无生产目标）**rc=1**，如实 `not installed: /etc/cron.d/bridge-disk-retention`；把仓库 cron 复制到临时 target 后 `--check --cron-file ...` **rc=0**，含 dry-run smoke `ok (mode=dry-run tier=critical missing-root rc=0 zero-write alert=written)`；隔离 `--systemd-dir` 的 `--dry-run/--enable/--check/--status/--disable` 全部 rc=0，`--check` smoke 同样写告警；`--enable` 实得第三行“下一步（user unit）：systemctl --user daemon-reload && systemctl --user enable --now bridge-disk-retention.timer”。
- apply gate 独立冒烟：无 ack `--apply` → **rc=2**，事件 `apply_gate blocked missing-ack`，且 `/tmp/ret-ev-gate/{lock,state.json,missing-tree,index.json}` 四项均 **ABSENT**（零写入）；显式 `--apply-ack keeper-reviewed-dryrun --lane-inbox-root /tmp/...` → **rc=0**，`apply_gate=passed`、`alert_written=true`、告警文件落盘，只有 state/lock 建、missing-tree/index 未建。
- 生命周期 registry 校验：**REG_RC=0**，`rows=89 cap=40 dead-code=7 dual-write=10 kill-switch=12 shadow=12 workaround=8`。
- 原文见 `evidence/tests_7676.txt`、`evidence/smoke_7676.txt`。

**报告与规则核查**
- 报告含 Gate0、现状/载荷映射/补齐接线、可安全清理构成、模块冒烟（命令+rc 原文）、生产 UNKNOWN、新问题、全流程节（资源/缺失/PLAN 欠账）；marker 在头内（第 3 行）。单真相源 policy、2 处结论均为 dry-run（`--apply` 需 ack）、复用 watermark writer、shadow 出口/登记齐全。结论 **PASS**（代码/审计），生产与交付保持 UNKNOWN。

## 4. 新问题与债务（均点名修复路径）

1. **[高·运维阻塞] 两目标远端分支在审计结算时已消失**：`ls-remote` 对两 refs 均 rc=0/0 行；两 commit 不在 `main`/`beta`/其它远端分支；仅剩 stale remote-tracking refs 与本地对象/worktree；早先轮次曾见远端头且 done 收据已入账。**修复路径**：`keeper/merge owner` 在任何 GC/清理前从本地对象 `c4d7ab95...`、`6aae45fd...` 恢复/重推原分支或创建整合分支并重新记录收据；在恢复前不得按“已推可合并”结算；本审计分支按约束不代推目标分支、不合并、不部署。
2. **[基线维护] 7678/7676 均基于 `6e16c990`，落后当前 `main 2fc3e39`**：与 main 新增文件零重叠，`diff main..target` 显示的 race-A 删除属基线落后。**修复路径**：恢复远端分支后由 merge owner 以 rebase 或 merge 方式接入当前 main/beta，保留 PR#53 文件，跑整树门后再合并。
3. **[中·7676 文档/报告口径] systemd owner `--enable` 只原子安装 unit 文件，不实际执行 `systemctl enable --now`**：实际输出有“下一步（user unit）…”，被审报告 §3.3 摘录未包含该行；生产 timer 是否激活仍 UNKNOWN。**修复路径**：在 7676 报告/`docs/disk-retention.md` 明确写出“安装≠激活，需手动 daemon-reload+enable”，或给 installer 增加显式 `--activate` 并在控制面实测；同步 PLAN 债务。
4. **[中·7676 防双跑] installer 仅在单次调用内管理单一目标，未检测 cron 目标与 systemd units 同时存在**：文档要求二选一，但误操作可同时装两套 dry-run/未来 apply 调度。**修复路径**：在 `install.sh` 增加跨目标存在性检查/告警（或部署 preflight 检查），并补对应测试；控制面停旧调度后现场复核。
5. **[低·7678 证据表述] 被审报告 §5.1 红夹具只列出 2 个子例，最终夹具新增 `explicit_short_suspend_ttl`**：本审计已自造该子例在 pre-fix `6c21045` 复现红 rc=1、最终绿 rc=0，实质红先成立。**修复路径**：后续同类报告可在红夹具节补齐全部子例说明，避免读者误以为第 3 子例无红先证据。
6. **[低·7676 报告格式] marker 仅出现在报告第 3 行元数据，未在文末单独再写一行**（7678 文末有）；头内 marker 与收据一致，不构成阻断。**修复路径**：后续报告统一保留文末 marker 行。
7. **[环境债务] 生产数据/旧调度/说明**：两路都无法在本机验证线上事故 traces/tasks、`/etc/cron.d`、生产 dry-run 清单、apply 启用、canary/backpressure/deploy；全部保持 UNKNOWN，已写入本审计 `PLAN.md` 与本报告全流程节。

## 5. 全流程节（资源 / 缺失处理 / 欠账入 PLAN）

| 资源 | 碰法 | 缺失/异常时处理 |
|---|---|---|
| `/work/bridge` 目标仓 | 只读 git 对象/分支/日志；`git worktree add` 建隔离 worktree；未改未跟踪 `.pi/mcp.json` | 缺失则按 Gate0 停；分支远端缺失记为新问题，不从 stale tracking ref 冒充远端 |
| 隔离 worktree：`/tmp/audit-7678-wt`、`/tmp/audit-7678-red`、`/tmp/audit-7676-wt`、`/tmp/audit-7676-red`、`/tmp/audit-b-wt` | 红/绿/整树门/冒烟均在隔离 worktree；未在产品代码留改动 | 若提交对象不可达则无法复跑，需标 UNKNOWN/阻塞；本机对象均在 |
| `/tmp/ret-*`、`/tmp/ret-audit2`、`/tmp/ret-ev-*`、`/tmp/ret-gate` | 自造缺失树、cron临时目标、systemd临时目录、apply-gate 隔离锁/状态/告警目录 | 缺失 root 计 `missing_roots` rc=0；缺 ack rc=2 零写；缺目标 check 如实 rc=1；不伪造 `/etc/cron.d` |
| 本机测试副作用 `/tmp/.local/state/...` | 独立 Go/Python 测试运行产生临时 sessions/dispatch/disk-retention/colab-lab 文件（18:05 后时间戳）；非产品仓改动 | 测试结束清理该临时目录；不把这些当生产事故证据；原报告“本机无 `~/.local/state/bridge`”是审计前状态，测试副作用已在审计证据注明 |
| MCP lane-inbox 收据 | 只读 7678/7676 的 milestone/done 收据；本审计向 `audit-sample-7678-7676-b-20261222` 发 milestone（发现远端分支缺失时即时通知）与最终 done | 收据仅作提示，均以 git/实测核对；缺失或与远端不一致则记 UNKNOWN |
| 远端引用 | 只推 `fix/audit-sample-7678-7676-b-20261222`；未推/未删目标分支，未合并 main/beta，未部署 | 目标远端头缺失 = 新问题 #1；本支推后以 `ls-remote` 自核 head≠基线且 unique>0 |
| 凭据/网络 | 走既有 broker rewrite；未打印凭据值；未匿名访问 github.com 私仓 | broker/clone 不通即 BLOCKED；本次 Gate0 通过 |

**PLAN 欠账**：本审计 `PLAN.md` 同步记录：① 恢复两目标远端头（#1）；② 基线重放/零重叠合并复核（#2）；③ 7676 systemd 激活与跨目标双跑守卫（#3/#4）；④ 生产 dry-run/旧调度/apply/canary/deploy 审计权与证据（#7）；⑤ 两目标报告仍无仓内 PLAN 真相源，待 keeper 同步。两路被审报告自身的 PLAN/全流程节已核，不代改被审支。

## 6. 模块冒烟与验证口径

- **本审计分支是纯报告/证据分支**：不包含产品代码修改，因此本支自身不做产品进程冒烟；被审两路的产品模块冒烟已在各自隔离 worktree 由审计方独立真跑（见 §3、`evidence/`），不是引用原结算原文：
  - 7678 模块：`cmd/acp-remote`（真实 Go 测试进程并发 4 会话调用 `migrationConfigFromEnv`、迁移挂起/恢复/终止路径、真实本地会话进程/接口）、`internal/sched`、`internal/preflight`、验收脚本 5 项探针；命令+rc+原文在 `evidence/redgreen_7678.txt`。
  - 7676 模块：`deploy/disk-retention.py`（真实 CLI，隔离树，apply gate blocked/passed、告警落盘）、`deploy/disk-retention-cron/install.sh`（真实 bash 进程，cron/systemd 各模式、smoke 触发真实工具）、9 个 Python 测试与 `make test-disk-retention-wiring`；命令+rc+原文在 `evidence/tests_7676.txt`、`evidence/smoke_7676.txt`。
- 未把 unit/build 当作唯一冒烟；未见测试伪造；临时数据均由审计方构造。

## 7. 自核与证据索引

- `evidence/gate0.txt`：Gate0 实际执行。
- `evidence/machine_gate.txt`：main/target 对象、unique、marker、overlap、结算时 `ls-remote` 0 行、stale tracking、非 beta/main 祖先。
- `evidence/receipts.txt`：7678/7676 milestone+done 收据字段（MCP 只读）。
- `evidence/redgreen_7678.txt`：7678 红/自造红/绿/验收/整树门/registry 原文。
- `evidence/tests_7676.txt`：7676 红先失败原文 + 最终 9 测试+wiring rc 原文 + registry。
- `evidence/smoke_7676.txt`：cron/systemd installer 全模式 + apply gate blocked/passed 原始 rc 与零写/告警产物。
- `evidence/post_push_selfcheck.txt`：本审计分支推后 `ls-remote` 自核记录（最终 head 以 done 收据和该文件说明为准）。
- 结算前自核要求：本支已推、head ≠ `2fc3e39`、unique > 0、marker `AUDIT-SAMPLE-7678-7676-B-DONE` 在头内；满足后才发 `lane_notify done`。未合并 `main`/`beta`，未部署。

`AUDIT-SAMPLE-7678-7676-B-DONE`
