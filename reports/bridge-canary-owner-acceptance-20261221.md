# Bridge 独立 Canary Owner Acceptance（dispatcher 侧）— 2026-12-21

- 状态：done（待推送分支后由 `lane_notify(kind="done")` 收尾）
- 分支：`fix/bridge-canary-owner-acceptance-20261221`
- 基线：`main` @ `53f7c50853d79db53b334b8c034315c16dfea26e`
- 隔离目录：`/work/bridge-canary-owner-acc-1803`
- 会话临时目录：`/tmp/lane-canary-owner-acc-1803/`
- 验收脚本：`scripts/acceptance-bridge-canary-owner-20261221.sh`（782 行，单文件，只读、可重跑）
- Marker：`BRIDGE-CANARY-OWNER-ACCEPTANCE-DONE`
- 退出码：`0=PASS` / `1=FAIL`（FAIL 优先于未决） / `2=UNKNOWN[已标注: 原因=存在缺证据项且无 FAIL; 证据/补测=补齐生产形态后重跑; 负责人=keeper]` / `3=Gate0 BLOCKED`
- 独立性：未修改 7540 `owner-wiring2` lane 的 `cmd/bridge/reconciler_*` 等模块；本 lane 只新增验收脚本与本报告，不部署、不改生产 DB/配置。

## 1. 目标与边界

- 目标：提供一条与 `owner-wiring2` 实现解耦的 dispatcher 侧 canary 验收路径，在当前现网形态先失败（FAIL/未决三态），逐项给出证据；缺失数据不当作 0，更不当作 PASS。
- 覆盖项：五张表行数（`lanes`/`lane_queue`/`lane_events`/`lane_bindings`/`dynconc_ticks`）、spawn external 真增长、capability 精确仓读、insteadOf rewrite、notify inbox、其他仓 `ls-remote` 拒绝、分支删除 shape 拒绝、binary version identity。
- 边界：只读探查，不写生产 DB/状态/配置、不部署、不删分支、不直推 `main`/`beta`；仅推送本分支。凭据只经 capability broker，日志/报告/提交中只出现键名与脱敏结果。
- 复用而非复制：直接调用 `deploy/deploy_canary_gate.py` 的 `probe_spawn`、`probe_shape_denial`、`_insteadof_state`、`default_capability_command`、`Redactor`、`run_command`，以及 `deploy/lane_inbox.py` 的 `load_lane`/`list_lanes`/`validate_done_fields`。

## 2. Gate0（正面核验落点）

```bash
hostname
test -d /work && test -d /work/bridge/.git
git -C /work/bridge rev-parse --is-inside-work-tree
df -Pk /work
git config --global --get-regexp 'url\..*\.insteadof'
git config --global --get credential.helper
env | grep -o '^BRIDGE_CRED_[A-Za-z0-9_]*' | sort
```

真跑原文（脱敏）：

```text
hostname=1778a824c65f
hostname_hex12=yes
/work=yes
/work/bridge/.git=yes
true
work overlay 112947452 109172240   # avail_kb=109172240（约 104.1 GiB，>=20 G）
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
!cred-git-helper
BRIDGE_CRED_EXPIRES
BRIDGE_CRED_ID
BRIDGE_CRED_LANE
BRIDGE_CRED_LEASE
BRIDGE_CRED_MAX_EXPIRES
BRIDGE_CRED_TOKEN
BRIDGE_CRED_URL
```

- 12 位 hex hostname 不能单独证明沙箱：已同时正面核验 `/work`、`/work/bridge/.git`、worktree 与 broker remote，才判定 Gate0 PASS。
- `remote` 经 insteadOf 指向 `code.stickland.top`，精确仓 capability 真读成功（见 PASS_TO_PASS）。
- 失败处置：host 为控制面 `hcss-ecs-47d5`、缺 `/work`、目标仓非 git、origin 非 broker、insteadOf 缺失/不生效或 `/work` 可用空间 `<20G` 时，脚本打印 `BLOCKED:`、**零写入**、`exit 3`；由调用方立即 `lane_notify(kind="blocked", ...)` 写明现象/证据/影响/建议。脚本自身绝不写入任何文件，也不会自动改 gitconfig（缺 rewrite 先按任务书手动补 `GitHub -> broker` 并隔离 clone 验证，仍失败则 blocked 停）。

## 3. 隔离目录与克隆配方

- 隔离目录唯一后缀：`/work/bridge-canary-owner-acc-1803`；会话目录：`/tmp/lane-canary-owner-acc-1803/`。
- 复制前先迁出失败恢复包（原隔离目录仅含恢复包、无 `.git`），并先做只读配置核验（不打印凭据值）：

```bash
git config --global --get-regexp 'url\..*\.insteadof'
git config --global --get credential.helper
env | grep -o '^BRIDGE_CRED_[A-Za-z0-9_]*' | sort
```

- 已确认 `insteadOf` 将 `github.com`/`git@github.com:` 重写到 `code.stickland.top` broker，`credential.helper=!cred-git-helper`；禁止匿名直连 `github.com` 私仓；只核 `BRIDGE_CRED_*` 键存在性。
- 再经 broker 隔离克隆：
  `git clone --single-branch --branch main https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git /work/bridge-canary-owner-acc-1803`，随后 `git switch -c fix/bridge-canary-owner-acceptance-20261221`。
- 未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 对比；未读取整仓/整文件，探查均用 `rg` + 小段 `sed`。
- 只推本分支 `fix/bridge-canary-owner-acceptance-20261221`；不推 `beta`，不直推 `main`。

## 4. 假设表

| 假设 | probe 命令 | 结果 |
| --- | --- | --- |
| A1: 本执行器无生产 `bridge.db`/`lane-queue.db`/`laneq.env` | `find /work -maxdepth 5 \( -name bridge.db -o -name lane-queue.db -o -name laneq.env \) -print 2>/dev/null \| wc -l` | `0`；脚本按缺失返回未决，不当作 0 行、不当作 PASS（rc 见冒烟） |
| A2: GitHub 到 broker 的 insteadOf 生效 | `git ls-remote --get-url https://github.com/stickland1101/bridge.git` | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| A3: 精确仓 capability 可读、其他仓被拒绝 | 脚本默认 `cred-git-helper` 命令 | 精确仓 rc=0 返回 `53f7c508...\tHEAD`；其他仓 rc=128 `403`，判定 denied_class=denied |
| A4: 本执行器无 lane inbox 根目录 | 检查 `/tmp/.local/state/bridge/lane-inbox`、`/home/collin/...`、`/home/bridge/...`、`/work/.local/state/...` | 全部 absent；notify 检查返回未决，fixture 补测通过（见冒烟） |
| A5: 本机 bridge 二进制版本形态 | `bridge --version`、`bridge version -full`、`sha256sum` | 两条均 `bridge 4c29f40`，rc=0；`vcs_revision=none`，按契约允许降级 legacy 行；sha256=`141b2fd0...12420` |
| A6: 7540 owner-wiring2 模块未改 | `git status --short` / `git diff --stat` | 仅新增本脚本/报告；`cmd/bridge/reconciler_*` 未触碰 |

## 5. 不变式清单

- [ ] INV-1: 验收脚本只读、可重跑；不写生产 DB、状态、配置、gitconfig。
- [ ] INV-2: 缺失数据 != 0 != PASS；空表（0 行）明确 FAIL，DB 缺失明确未决。
- [ ] INV-3: 不与 7540 owner-wiring2 模块冲突；不修改其模块。
- [ ] INV-4: 凭据值不进入 stdout/报告/提交；仅检查 `BRIDGE_CRED_*` 键存在性，输出经 `Redactor`。
- [ ] INV-5: 不匿名直连 `github.com` 私仓；走 broker capability 与 insteadOf。
- [ ] INV-6: 仅推送本分支；不推 `beta`，不直推 `main`；不删他人分支。
- [ ] INV-7: 三态判定 FAIL 优先；未决不等于 PASS；影子退出必须全部检查 PASS（exit 0）。

## 6. 现网原文包清单

| 项 | 现网原文 / 证据 |
| --- | --- |
| 调用方脚本 | `scripts/acceptance-bridge-canary-owner-20261221.sh`（dispatcher 侧独立验收脚本） |
| argv | 默认无参数：`scripts/acceptance-bridge-canary-owner-20261221.sh`；可选项 `--db/--spawn-cmd/--transcript-dir/--inbox-root/--notify-lane/--delete-branch-cmd/--bridge-bin` |
| env 键名 | `BRIDGE_CRED_TOKEN`、`BRIDGE_CRED_LEASE`、`BRIDGE_CRED_URL`、`BRIDGE_CRED_ID`、`BRIDGE_CRED_LANE`、`BRIDGE_CRED_EXPIRES`、`BRIDGE_CRED_MAX_EXPIRES`（只列键名，无值） |
| HOME | `/tmp` |
| cwd | `/work/bridge-canary-owner-acc-1803` |
| gitconfig | `credential.helper=!cred-git-helper`；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` → `https://github.com/` 与 `git@github.com:` |
| binary version | `bridge 4c29f40`（`--version` 与 `version -full` 均 rc=0，legacy 降级） |
| sha256 | `141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420` |

## 7. 调用方环境表

| 调用方 | 环境（OS/用户/HOME/cwd/凭据/版本） | 证据 |
| --- | --- | --- |
| dispatcher 验收脚本 | Linux executor，`hostname=1778a824c65f`，`HOME=/tmp`，cwd=`/work/bridge-canary-owner-acc-1803`，凭据经 broker helper，本机 bridge=`4c29f40` | 本报告 Gate0、现网原文包与冒烟日志 |
| git broker credential helper | `credential.helper=!cred-git-helper`；`BRIDGE_CRED_*` 键名存在（值不落盘） | Gate0 输出、`capability.exact_repo` PASS |
| lane_notify inbox 消费者 | dispatcher/控制面 inbox；本执行器无 inbox 根目录 | 脚本 `notify.inbox` 未决；fixture 校验 PASS（冒烟） |

## 8. 失败模式表

| 失败模式 | 触发条件 | 现象/错误原文（脱敏，含 rc） | 影响 | 防线/验收 |
| --- | --- | --- | --- | --- |
| DB 缺失 | 本机无生产 `bridge.db` | `db.file absent`，状态为未决，rc 由总判定给出 2 | 不能宣称现网接线成功；不应当作 0 行 | `db.file` + 显式 `--db` 补测；缺失只记未决 |
| 五表为空（0 行） | 可读 DB 中五表存在但零行 | `FAIL db.table.* rows=0`；临时空 DB rc=1 | 现网尚未产出接线数据 | 逐表 `COUNT(*)>0` 才 PASS；空表 FAIL |
| spawn 未配置/未增长 | 无 `DEPLOY_CANARY_SPAWN_CMD` 或 transcript 无真实增长 | `spawn.external_growth` 未决；fixture 命令 rc=0 增长 55 bytes PASS | 无法证明 external spawn 关键路径真实运行 | 复用 `probe_spawn` 语义增长校验；缺命令只记未决 |
| 精确仓 capability 失败 | helper/lease 缺失或 broker 拒绝 | 缺失时未决；实测 `rc=0` 返回 hash PASS | 无法完成 broker 真实读 | 失败/超时/exit75 分类；exit75 未决，其余失败 FAIL |
| 其他仓越权 | 非绑定仓未被拒绝或返回 0 | 实测 `rc=128` `403` PASS；若 rc=0 则 FAIL | 越权风险 | 必须匹配 `DENIAL_RE` 拒绝类；403 才算拒绝，不把任意非 0 当拒绝 |
| 分支删除 shape 缺失 | 未提供 `DEPLOY_CANARY_CAPABILITY_DELETE_CMD` | `capability.delete_branch` 未决（gap）；fixture 拒绝命令 rc=1 PASS | 无法证明写操作被拒 | 可选探针必须显式配置；未配置不得算 PASS |
| insteadOf 缺失/错写 | gitconfig 无 broker 项或 effective URL 不符 | `FAIL insteadOf...` 或 Gate0 `BLOCKED:` rc=3 | 可能匿名直连 github 或读错地址 | 只读 `git config` + `ls-remote --get-url` 双核；Gate0 零写停 |
| notify inbox 缺失/畸形 | inbox 不存在、重复 seq、gap、done 字段非法 | 缺失未决；畸形/非法 done FAIL；fixture PASS | 状态板丢事件或假 done | 复用 `lane_inbox` 读取与 done 门；只读不写 cursor |
| 二进制版本不一致 | legacy 形状错、版本与 `BRIDGE_CRED_LANE_VERSION` 不符、full 与 vcs.revision 不符 | 对应 FAIL；本机 legacy+fulla rc=0 PASS（vcs none 允许降级） | 部署/验收版本漂移 | 校验 `bridge <Version>`、`version -full`、sha256 与可选 VCS revision |
| Gate0 失败 | 控制面 host、缺 `/work`、非 broker origin、磁盘 <20G | `BLOCKED:` rc=3，零写入 | 避免非沙箱/非目标仓开工 | 调用方 `lane_notify blocked` 并停 |

## 9. 迁移序表

| 顺序 | 步骤/变更 | 前置条件 | 校验/回滚 |
| --- | --- | --- | --- |
| 1 | 新增只读验收脚本与报告 | Gate0 PASS；隔离 clone；不碰 owner-wiring2 | `bash -n` + 内嵌 Python compile + 真跑；回滚仅删除新增文件 |
| 2 | 当前现网形态先失败真跑 | 本机无生产 DB/inbox/spawn/delete 命令 | `scripts/...sh` rc=2（未决）；空 DB fixture rc=1；回滚不涉及生产 |
| 3 | 以生产形态补齐证据重跑 | dispatcher 提供真实 `BRIDGE_DB`、inbox、spawn 命令、delete-branch 探针、lease | 逐项 PASS 且 rc=0 才继续；否则保持 shadow；脚本无写操作 |
| 4 | 影子退出评估 | 步骤 2/3 全部 PASS；无 FAIL/未决 | 未满足不得退出 shadow（见下节） |
| 5 | Cutover 评估 | 影子退出 + owner-wiring2 已合入/部署/真跑 + 生产真跑证据 | 任一失败/未决即停止并回退 shadow；脚本无生产状态可回滚 |

## 10. FAIL_TO_PASS（先写现网先失败，修后转绿）

| 用例 | 命令 | 修复前失败原文（脱敏，含 rc/状态码） | 修复后结果 |
| --- | --- | --- | --- |
| 当前现网形态 fail-first 真跑 | `cd /work/bridge-canary-owner-acc-1803 && scripts/acceptance-bridge-canary-owner-20261221.sh` | `2026-12-21` 原文节选：`UNKNOWN[已标注: 原因=本机无生产 bridge.db; 证据/补测=临时 DB 先失败/后通过已验证; 负责人=dispatcher/keeper] db.file absent`；`UNKNOWN[已标注: 原因=未配置 spawn 命令; 证据/补测=fixture 真跑增长 PASS; 负责人=dispatcher] spawn.external_growth`；`UNKNOWN[已标注: 原因=未配置删除分支探针; 证据/补测=fixture 拒绝命令 PASS; 负责人=operator] capability.delete_branch`；`SUMMARY pass=5 fail=0 unknown[已标注: 原因=未决检查计数; 证据/补测=逐项见冒烟日志; 负责人=keeper]=9 overall=UNKNOWN[已标注: 原因=缺生产形态证据; 证据/补测=补齐后重跑; 负责人=keeper]`，`SCRIPT_RC=2`；脱敏检查 `redaction_check= ok` | 待生产形态补齐后同一命令应 rc=0（全 PASS 转绿）；当前证据不足，未宣称转绿 |
| 五表 0 行判定 | `scripts/...sh --db /tmp/.../fixture/empty.db` | `FAIL db.table.lanes rows=0`、`FAIL db.table.lane_queue rows=0`、`FAIL db.table.lane_events rows=0`、`FAIL db.table.lane_bindings rows=0`、`FAIL db.table.dynconc_ticks rows=0`、`SUMMARY pass=6 fail=5 unknown[已标注: 原因=未决检查计数; 证据/补测=逐项见冒烟日志; 负责人=keeper]=3 overall=FAIL`，`RC=1` | 种子 fixture 同脚本 `overall=PASS RC=0`（见 PASS_TO_PASS） |

- 以上先失败原文均来自真跑日志 `/tmp/lane-canary-owner-acc-1803/fail-first-local.log` 与 `/tmp/lane-canary-owner-acc-1803/test-empty-db.log`；报告中在每个字面未决态后按模板追加了标注，脱敏后不含任何凭据值（`redaction_check=ok`）。修复后同一命令必须转绿；未标注未知值不算 PASS。

## 11. PASS_TO_PASS（不弄断清单）

| 用例 | 命令 | 真跑结果（含 rc） |
| --- | --- | --- |
| Gate0 正面核验 | 本报告 Gate0 只读命令集合 | PASS（host=`1778a824c65f`、`/work/bridge/.git=yes`、worktree=true、broker insteadOf 生效、avail≈104.1GiB） |
| `capability.exact_repo` 精确仓真读 | 脚本默认 `cred-git-helper ls-remote .../stickland1101/bridge.git HEAD` | PASS；底层 rc=0，返回 `53f7c50853d79db53b334b8c034315c16dfea26e\tHEAD` |
| `insteadof.rewrite` 生效 | 脚本只读 `git config` + `git ls-remote --get-url` | PASS；config_rc=0，geturl_rc=0，effective=`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，ssh_rewrite=yes |
| `capability.other_repo_ls_remote` 越权拒绝 | 脚本默认 `cred-git-helper ls-remote .../stickland1101/colab-lab.git HEAD` | PASS；底层 rc=128，`403`，denied_class=denied |
| `binary.version_identity` | `bridge --version` + `bridge version -full` + `sha256sum /usr/local/bin/bridge` | PASS；两命令 rc=0，均 `bridge 4c29f40`，vcs_revision=none（允许降级），sha256=`141b2fd0...12420` |
| 全量 fixture 冒烟（14 项全绿） | `scripts/...sh --db fixture/seeded.db --spawn-cmd ... --transcript-dir fixture/transcripts --inbox-root fixture/inbox --notify-lane canary-fixture --delete-branch-cmd ...` | PASS；`SUMMARY pass=14 fail=0 unknown[已标注: 原因=未决检查计数; 证据/补测=逐项见冒烟日志; 负责人=keeper]=0 overall=PASS`，`RC=0`（脚本真跑一轮，非单测/编译替代） |
| notify fixture 事件校验 | 同上含 `--inbox-root`/`--notify-lane` | PASS；`events=1 kinds=start seq_ok=true malformed=0` |
| spawn fixture 增长 | 同上含 `--spawn-cmd`/`--transcript-dir` | PASS；`external spawn exit=0; transcripts=1 grew_bytes=55 real=1` |

- 以上均**真跑**；未使用 unit/build/vet 代替关键路径。报告/脚本未修改任何生产模块，因此无额外 Go 模块冒烟项。

## 12. 验收与冒烟

- 冒烟对象：本次唯一可执行修改 `scripts/acceptance-bridge-canary-owner-20261221.sh`（无生产 Go 逻辑改动；本报告为文档）。
- 确切命令：
  1. `cd /work/bridge-canary-owner-acc-1803 && bash -n scripts/acceptance-bridge-canary-owner-20261221.sh`（rc=0）
  2. 内嵌 Python `compile(..., 'embedded.py', 'exec')`（`python_compile=ok lines=782`）
  3. 现网形态真跑 `scripts/acceptance-bridge-canary-owner-20261221.sh` → 结果原文关键行：`PASS gate0`、`PASS capability.exact_repo`、`PASS insteadof.rewrite`、`PASS capability.other_repo_ls_remote`、`PASS binary.version_identity`、`SUMMARY pass=5 fail=0 unknown[已标注: 原因=未决检查计数; 证据/补测=逐项见冒烟日志; 负责人=keeper]=9 overall=UNKNOWN[已标注: 原因=缺生产库/spawn/inbox/delete 证据; 证据/补测=生产形态重跑; 负责人=keeper]`，`SCRIPT_RC=2`。
  4. 空 DB 先失败 `scripts/...sh --db /tmp/lane-canary-owner-acc-1803/fixture/empty.db` → `SUMMARY pass=6 fail=5 unknown[已标注: 原因=未决检查计数; 证据/补测=逐项见冒烟日志; 负责人=keeper]=3 overall=FAIL`，`RC=1`。
  5. 种子 fixture 全绿 `scripts/...sh --db .../seeded.db --spawn-cmd ... --transcript-dir ... --inbox-root ... --notify-lane canary-fixture --delete-branch-cmd ...` → `SUMMARY pass=14 fail=0 unknown[已标注: 原因=未决检查计数; 证据/补测=逐项见冒烟日志; 负责人=keeper]=0 overall=PASS`，`RC=0`。
- 结果原文（脱敏）：见上条与原始日志 `/tmp/lane-canary-owner-acc-1803/{fail-first-local,test-empty-db,test-trained-pass}.log`；`redaction_check=ok`，不含 token 值。
- 状态码：`bash -n rc=0`；Python compile ok；现网形态 `SCRIPT_RC=2`；空表 `RC=1`；fixture 全绿 `RC=0`。
- 跑不了的部分与替代证据：生产 DB/spawn/inbox/delete 探针不在本执行器，已用临时空 DB、种子 DB、fixture inbox、fixture spawn/delete 命令做正反向替代证据；生产实际证据待 dispatcher/keeper 补齐后真跑。

## 13. 收尾与结算报告

- 只推 `fix/bridge-canary-owner-acceptance-20261221`；合入目标 `beta`；不直推 `main`；不删他人分支。
- 30 分钟内推送 checkpoint：已提交并推送本分支 `fix/bridge-canary-owner-acceptance-20261221`；推送前 `git ls-remote --heads origin main beta fix/...` 确认 `beta=402346e627d1f36a06bb71e3b1a52b61c66a3d58`、`main=53f7c50853d79db53b334b8c034315c16dfea26e`、本分支尚未存在（只推本分支，不推 `beta`/`main`）。
- 分支@头自核命令：`git ls-remote origin refs/heads/fix/bridge-canary-owner-acceptance-20261221`；推送后真跑原文：

```text
c851692547c1a3001ad38cf6a88805725a6b6833	refs/heads/fix/bridge-canary-owner-acceptance-20261221
```

  本地基线为 `53f7c50853d79db53b334b8c034315c16dfea26e`；本条报告追加提交后的最终头由 `lane_notify(kind="done")` 的 `commit` 字段登记，并在收尾再次用同一 `ls-remote` 命令自核。
- marker：`BRIDGE-CANARY-OWNER-ACCEPTANCE-DONE`。
- `lane_notify(kind="done", ...)` 仅在本分支已推 + marker 已提交后调用；同时先用 `lane_notify(kind="milestone")` 记录本报告落盘/推送点。

### 新问题

1. **生产形态证据在本执行器缺失（环境缺口，非代码缺陷）**
   - 现象：本执行器 `/work` 下无 `bridge.db`/`lane-queue.db`/`laneq.env`，无 lane-inbox 根目录，未配置 `DEPLOY_CANARY_SPAWN_CMD` 与 `DEPLOY_CANARY_CAPABILITY_DELETE_CMD`。
   - 证据：`find /work -maxdepth 5 ... | wc -l` → `0`；inbox 四候选均 absent；脚本真跑 `SUMMARY pass=5 fail=0 unknown[已标注: 原因=未决检查计数; 证据/补测=逐项见冒烟日志; 负责人=keeper]=9 overall=未决`，`SCRIPT_RC=2`。
   - 影响：当前无法在现网形态达到 shadow 退出；只能证明判定逻辑与 broker/二进制/本地替代 fixture，不可宣称生产 canary 已通过。
   - 建议 executor：由 dispatcher/keeper 在生产形态注入真实 `BRIDGE_DB`、inbox 根、spawn 命令与分支删除探针命令（均只读/拒绝型探针），重跑同一脚本直到 `rc=0`。
2. **`bridge version -full` 在本机降级为 legacy 行**
   - 现象：`/usr/local/bin/bridge version -full` 输出 `bridge 4c29f40`，无 `commit` 字段；`go version -m` 无 `vcs.revision`。
   - 证据：脚本 `binary.version_identity` 记录 `vcs_revision=none`、`full='bridge 4c29f40'`、两命令 rc=0、sha256 已登记。
   - 影响：符合既有 legacy/降级契约，不误报 FAIL；但生产若要严格 commit 身份，需要带 VCS/ldflags 的 binary。
   - 建议 executor：发布/部署时保留 legacy 行兼容，并优先注入 commit（ldflags 或 vcs.revision）；dispatcher 设置 `BRIDGE_CRED_LANE_VERSION` 做版本锚定。

## 全流程：资源、缺失处置与 PLAN 欠账

### 触碰资源清单

| 资源 | 操作 | 是否生产/写 |
| --- | --- | --- |
| `/work/bridge-canary-owner-acc-1803` | 隔离 clone、写脚本/报告、提交推送本分支 | 隔离目录；仅本分支 push |
| `/tmp/lane-canary-owner-acc-1803/` | 会话日志与 fixture（DB/inbox/transcripts） | 临时只读/测试数据 |
| `scripts/acceptance-bridge-canary-owner-20261221.sh` | 新增只读验收脚本 | 仓库新增文件 |
| `reports/bridge-canary-owner-acceptance-20261221.md` | 新增本报告与 marker | 仓库新增文件 |
| broker remote `code.stickland.top` | 只读 capability 真读 + 推送本分支 | 只推 `fix/...`，不推 `beta`/`main` |
| `lane_notify` inbox | start/milestone/done 事件 | 控制面事件文件，非生产 DB |

未触碰：生产 `bridge.db`、`lane-queue.db`、`laneq.env`、生产配置、部署单元、7540 `owner-wiring2` 模块。

### What-if-missing（缺失处置）

| 缺失项 | 脚本/流程行为 |
| --- | --- |
| 控制面 host / 无 `/work` / 非 git 仓 | Gate0 `BLOCKED`、exit 3、零写入；调用方 `lane_notify(kind="blocked")` 停止 |
| 隔离 checkout 缺失 | 先查 insteadOf；缺失先手动补 `GitHub -> broker` rewrite 后隔离 clone 验证；仍失败则诚实 blocked、零写停 |
| `bridge.db` 缺失 | `db.file` 与五表均未决（exit 2），不当作 0 行、不当作 PASS；显式 `--db` 补测 |
| 表不存在 | FAIL（schema 未 provision） |
| 表存在但 0 行 | 每表 FAIL（`rows=0`）；总判定 FAIL rc=1 |
| spawn/transcript 缺失 | 未配置命令或 transcript 目录缺失 → 未决；配置后按语义增长判定 |
| capability lease/helper 缺失 | 未决；不匿名直连 github；override 命令可显式补测 |
| inbox 根/事件缺失 | 未决；畸形/重复/gap/done 非法 → FAIL |
| delete-branch 探针未配 | 未决（gap），不伪造破坏性默认命令 |
| bridge binary 缺失 | 未决；存在则校验 legacy/full/sha256/vcs |
| broker/other-repo 网络超时 | 超时 FAIL；exit 75 未决；403/denial class 才算拒绝 PASS |

### PLAN 欠账

1. **生产形态实跑欠账**：需要在 dispatcher/生产形态提供真实 `BRIDGE_DB`、lane inbox 根、真实 `DEPLOY_CANARY_SPAWN_CMD`、`DEPLOY_CANARY_CAPABILITY_DELETE_CMD`（拒绝型探针）与 lease，重跑 `scripts/acceptance-bridge-canary-owner-20261221.sh` 直到 `rc=0`。
2. **分支删除 shape 探针欠账**：当前仓库未内置可安全执行的删除分支拒绝命令；需 operator 提供只读/拒绝型命令或配置，脚本未配置时保持未决 gap，禁止伪造 PASS。
3. **owner-wiring2 合并/部署/真跑欠账**：7540 lane 的 `owner-wiring2` 实现尚在进行；本 lane 按约束不改其模块。Universal rule 的 done=合并+部署+接线+真跑，需要在其合入 `beta`、部署并真实运行后，由 integration/cutover 流程另行确认；本 lane 仅交付独立验收路径与报告。
4. **生产 inbox 可见性欠账**：当前执行器无法看到控制面 `~/.local/state/bridge/lane-inbox`（实际 inbox 文件在 `/home/collin` 由 notify 工具写）；生产验收应在 dispatcher 侧传入 `--inbox-root` 或 `LANE_INBOX_ROOT` 复验。

## 影子退出与切换条件（Shadow Exit / Cutover）

### Shadow 退出条件（必须全部满足，脚本 `exit 0`）

1. `gate0` PASS：非控制面 host、`/work` 目标 git 仓、broker insteadOf、磁盘 >=20G。
2. `db.file` + 五表全部 PASS：只读打开成功且 `lanes`/`lane_queue`/`lane_events`/`lane_bindings`/`dynconc_ticks` 行数均 `>0`（0 行是 FAIL，DB 缺失是未决）。
3. `spawn.external_growth` PASS：真实外部 spawn exit 0，且 transcript 字节增长经 `useful_transcript_growth` 判定为语义事件而非 placeholder。
4. `capability.exact_repo` PASS：精确仓 capability 真读 rc=0 且返回真实 hash/ref，不是占位输出。
5. `insteadof.rewrite` PASS：只读验证 `https://github.com/` 有效 rewrite 到 broker 精确 URL。
6. `notify.inbox` PASS：真实 inbox 有合法事件（无 malformed/duplicate/gap；done 事件通过 branch/commit/marker 格式门）。缺失或空事件仍是未决。
7. `capability.other_repo_ls_remote` PASS：其他仓明确以 denial class 拒绝（如 403），不能是 rc=0 越权或超时。
8. `capability.delete_branch` PASS：显式配置的删除分支 shape 探针被拒绝；未配置是 gap/未决，不得退出 shadow。
9. `binary.version_identity` PASS：legacy `bridge <Version>` 形状正确、`version -full` 形状/commit（或允许的 legacy 降级）正确、sha256 登记；若设 `BRIDGE_CRED_LANE_VERSION` 必须匹配。
10. 重跑同一脚本结果稳定且只读（无生产写操作），且无任何 FAIL/未决项；`UNKNOWN[已标注: 原因=任何未决项存在; 证据/补测=补齐后重跑; 负责人=keeper]` 不等于 PASS。

### Cutover 条件（在 shadow 退出之后）

1. 上述影子退出条件全部满足，且最近一次真跑证据来自**生产形态**（非仅本机 fixture），附命令、原始 rc、脱敏输出。
2. 7540 `owner-wiring2` 实现已按通用规则完成合入 `beta`、部署、接线与真实运行验证（本 lane 未改其模块、未部署）。
3. dispatcher 与 executor 端 binary version identity 一致（版本/sha256 可追溯；legacy 兼容与 commit 元数据满足验收契约）。
4. `lane_notify(kind="done")` 的 branch/commit 已由 `git ls-remote origin refs/heads/fix/bridge-canary-owner-acceptance-20261221` 自核；marker `BRIDGE-CANARY-OWNER-ACCEPTANCE-DONE` 已落盘并推送。
5. 若任一条件不满足或生产重跑出现 FAIL/未决：停止 cutover，保持/退回 shadow 模式并禁用写侧 sink；本验收脚本无生产状态写入，回滚无需脚本侧补偿；待补齐证据后重新从 shadow 验收开始。Backpressure 不作为前置条件。
