# G 通路自检定时轻探针 v2（path-selfcheck/v2）

- 分支：`fix/path-selfcheck-probe-v2-20261218`
- 基线：`beta@b726996451434e8a772c2defd4bcbaa8b1db556e`（命名与基线见本次隔离 clone）
- 结算 marker：`PATH-SELFCHECK-PROBE-V2-DONE`
- 状态：文件已在本分支交付并冒烟；**未安装/未启用 timer**，只推本分支，合入 `beta` 待批。

> 会话迁移说明：上一 turn 因网关错误中断后，实测旧隔离目录 `/work/bridge-lane--v2-20261218-probev2`
> 与旧会话临时目录 `/tmp/lane--v2-20261218` 均不存在（未提交工作未跨主机保留，分支当时也未推送）。
> 本报告与改动均在迁移后重新核对 Gate0 并重建；关键结论重新以磁盘与现跑输出为准。

## Gate0 与隔离

- 当前 hostname：`285ef896a879`（非 `hcss-ecs-47d5`）；`/work` 存在。
- `df -h /work`：108G 总，可用 >100G（远高于 20G 拒绝线）。
- `/work/bridge` 为 git 仓（HEAD `b4ce142`）；全局 `insteadOf` 已把
  `https://github.com/` 与 `git@github.com:` 指向
  `https://code.stickland.top/v1/cred/v1/git/git/github/`（broker rewrite 正面核过）。
- 新隔离 clone：`/work/bridge-lane--v2-20261218`（`--branch beta --single-branch`，经 broker
  rewrite 的 `https://code.stickland.top/...` origin），随后建
  `fix/path-selfcheck-probe-v2-20261218`。未触碰共享 `/work/bridge` 或其他 lane 目录。
- 会话临时目录：`/tmp/lane--v2-20261218/`。

## 骨架核对（先复用，不重造）

既有 v1 已在 `beta@b726996`：`deploy/path-selfcheck.py`（`path-selfcheck/v1`）与
`deploy/test_path_selfcheck.py`（11 测试），同日另有旧支 `fix/path-selfcheck-probe-20261218@be7e962`
与 G 支 `fix/path-selfcheck-g-20261218@9db12e98`（`scripts/path-selfcheck-g*.sh`，未进 beta）。
本次只在 v1 文件上补缺口，未重建脚本/调度框架：

| 缺口 | v2 增量 |
|---|---|
| 四仓读取 | `DEFAULT_REPOS` 四仓（bridge/colab-lab/one-agent/newapi），`--repo` 可重复；逐仓只读 `git ls-remote --heads`，聚合判定。 |
| 精确 repo scope | 多仓模式下非主仓 HTTP 401/403（git rc=128）记 `UNKNOWN`（scope_not_granted），**不是 PASS 也不误报 path FAIL**；空 refs 仍 FAIL。 |
| spawn 证据外部化 | 新增 `spawn_evidence`：7 个 `BRIDGE_CRED_*` 仅输出名称/长度/到期元数据；必须命中外部 `dispatches.jsonl` 的 `started` 条目且足够新（`DISPATCH_MAX_AGE_S=6h`），仅 env 不算证据；缺 ledger/过期记 `UNKNOWN`，key 缺失/过期/超 max_expiry 记 `FAIL`。 |
| 转录增长 | 新增 `transcript_growth`：扫 plain `.jsonl`，用探针自有 snapshot 小文件跨轮比较字节增长；无增长/缺根目录/首次只建基线均 `UNKNOWN`，不伪 PASS。 |
| 失败 P0 入账 | FAIL 时 `notify_failure` 调 `--p0-notify-cmd` / `PATH_SELFCHECK_P0_NOTIFY_CMD`，传 `blocked` + `P0` + marker `PATH-SELFCHECK-V2-FAIL-P0` 及脱敏 payload（含 failed_checks）；未配置记 `p0_notify=UNKNOWN`。 |
| 定时接线 | 只交付文件：`deploy/systemd/bridge-path-selfcheck.service`（oneshot，Nice=10，NoNewPrivileges，PrivateTmp，`EnvironmentFile=-/etc/bridge/path-selfcheck.env`）与 `bridge-path-selfcheck.timer`（`OnBootSec=5min`, `OnUnitActiveSec=4h`, `Persistent=true`, `RandomizedDelaySec=2min`）。未安装未启用。 |
| 三态 | 汇总规则：任一 `FAIL` → FAIL(exit 1)；否则任一 `UNKNOWN` → UNKNOWN(exit 2)；只有全 PASS → PASS(exit 0)。`UNKNOWN` 永不推进为 PASS。 |

## 失败验收：现网/基线无定时自检（先取证）

在交付前对 `origin/beta` 与宿主机检查（脱敏原文）：

```text
$ git ls-tree -r --name-only origin/beta | rg 'path-selfcheck|pathselfcheck|pathcheck'
deploy/path-selfcheck.py
reports/path-selfcheck-probe-20261218.md
（无 deploy/systemd/bridge-path-selfcheck.*，无 cron）

$ git ls-tree -r --name-only origin/beta deploy/systemd deploy/cron | rg 'timer|cron'
deploy/cron/bridge-agent-reconcile.cron
deploy/cron/bridge-disk-memory-governance.cron
deploy/cron/bridge-session-backups-retention.cron
deploy/cron/bridge-transcript-retention.cron
deploy/systemd/bridge-disk-memory-governance.timer
deploy/systemd/bridge-session-backups-retention.timer
deploy/systemd/bridge-transcript-retention.timer
（以上均无 path-selfcheck）

$ command -v crontab
crontab: not found

$ systemctl list-timers
System has not been booted with systemd as init system (PID 1). Can't operate.

$ find /etc/systemd /etc/cron.d /var/spool/cron -iname '*pathselfcheck*'
installed_pathselfcheck_files=0
```

结论：基线 beta 只有手动 v1 脚本、没有任何 path-selfcheck 的 timer/cron/安装文件；本容器无
systemd/crontab，无法在本机激活定时器，因此以“基线树 + 宿主安装面均无常驻接线”的失败证据留档，
timer 仅以文件交付，需执行器侧安装启用后才会真实定时跑。

## 冒烟

### 1) probe 真跑一轮（默认四仓只读 + 元数据证据；脱敏）

模块：`deploy/path-selfcheck.py`（完整 CLI 真实运行，实际执行 `git ls-remote`、gitconfig
读取与状态写入）。

```text
$ cd /work/bridge-lane--v2-20261218
$ python3 deploy/path-selfcheck.py \
    --repo https://github.com/stickland1101/bridge.git \
    --repo https://github.com/stickland1101/colab-lab.git \
    --repo https://github.com/stickland1101/one-agent.git \
    --repo https://github.com/stickland1101/newapi.git --timeout 20
probe_rc=2   (stderr=0 bytes)
schema= path-selfcheck/v2 overall= UNKNOWN classification= unknown
repos= ['https://github.com/stickland1101/bridge.git', 'https://github.com/stickland1101/colab-lab.git', 'https://github.com/stickland1101/one-agent.git', 'https://github.com/stickland1101/newapi.git']
ls_remote.status= UNKNOWN
ls_remote.detail= 4 repos: bridge=PASS refs=259; colab-lab=UNKNOWN scope/http=403; one-agent=UNKNOWN scope/http=403; newapi=UNKNOWN scope/http=403
  repo= https://github.com/stickland1101/bridge.git status= PASS rc= 0 refs= 259 http= None
  repo= https://github.com/stickland1101/colab-lab.git status= UNKNOWN rc= 128 refs= None http= 403
  repo= https://github.com/stickland1101/one-agent.git status= UNKNOWN rc= 128 refs= None http= 403
  repo= https://github.com/stickland1101/newapi.git status= UNKNOWN rc= 128 refs= None http= 403
git_rewrite PASS | url.<broker>.insteadOf -> https://github.com/ present in gitconfig
cred_helper PASS | credential.helper configured and executable: !cred-git-helper
spawn_evidence UNKNOWN | external dispatch ledger missing (/tmp/.local/state/bridge/dispatches.jsonl); env alone is not spawn evidence
transcript_growth UNKNOWN | transcript root absent (/tmp/.local/share/codeg/acp-transcripts); growth not observable
lane_notify UNKNOWN | lane_notify availability not inspectable by standalone shell probe (MCP tool registry is session-scoped); pass --lane-notify-cmd or PATH_SELFCHECK_LANE_NOTIFY_CMD to check. UNKNOWN != PASS
p0_notify= None
bytes= 4428
```

- 结果核对：四仓都真实发起读取；bridge 读到 259 refs=PASS，其余三仓 broker 返回 403 →
  `UNKNOWN`（scope 未授），`UNKNOWN` 未推进成 PASS，exit 2。
- 迁移后本会话 `HOME=/tmp` 无 dispatch ledger/transcript 根，probe 正确给 `UNKNOWN` 而非 0/PASS。
- 输出已做凭据前缀扫描无泄漏；无原始 stderr（0 字节）。

### 2) FAIL 路径 + P0 lane_notify 桥（真实触发，脱敏）

模块：`deploy/path-selfcheck.py` 的 FAIL 汇总与 P0 hook（用不存在 gitconfig 触发 FAIL，
`--p0-notify-cmd /bin/true` 作为桥调用占位）。真实 MCP lane_notify 入账见文末结算事件。

```text
$ python3 deploy/path-selfcheck.py --gitconfig /tmp/lane--v2-20261218/missing.gitconfig \
    --repo /tmp/lane--v2-20261218/missing.git \
    --p0-notify-cmd /bin/true --lane-notify-cmd /bin/true --timeout 5
fail_probe_rc=1   (stderr=0 bytes)
schema= path-selfcheck/v2 overall= FAIL classification= path_broken
p0_notify= {'detail': 'P0 blocked lane_notify bridge invoked (marker PATH-SELFCHECK-V2-FAIL-P0)', 'rc': 0, 'status': 'PASS'}
failed_checks= ['cred_helper', 'git_rewrite', 'ls_remote']
```

### 3) 单测/编译（辅助，不单独当冒烟）

```text
$ python3 -m py_compile deploy/path-selfcheck.py deploy/test_path_selfcheck.py
py_compile_rc=0
$ python3 deploy/test_path_selfcheck.py
Ran 19 tests in 4.735s
OK
```

覆盖：v2 schema/增长、转录无增长/缺失为 UNKNOWN、外部 ledger 缺失为 UNKNOWN、凭据过期 FAIL、
FAIL 触发 P0 blocked payload（无 token 泄漏）、重复 `--repo` 聚合、systemd timer/service 文件交付、
原有 v1 11 项回归。

### 4) timer 文件（交付未启用，无法本机启动）

- `deploy/systemd/bridge-path-selfcheck.timer` / `.service` 已落盘，单测核对关键字段；本容器
  PID1 非 systemd 且无 crontab，未执行 `systemctl enable/start` 或生产配置更改。

## 新问题

1. **非主仓精确 repo scope 未授予（四仓自检无法全 PASS）**
   - 现象：同一次 probe 中 `bridge` 读成功（259 refs），`colab-lab`/`one-agent`/`newapi` 经
     broker rewrite 均返回 HTTP 403（git rc=128），整体按规则为 `UNKNOWN`。
   - 证据：上方冒烟原文 `colab-lab=UNKNOWN scope/http=403; one-agent=UNKNOWN scope/http=403; newapi=UNKNOWN scope/http=403`；
     这是既有精确单仓 capability 绑定（仓库已有 `reports/cred-multirepo-v3-0433` 等背景），
     本分支将其正确分类为 UNKNOWN，不伪 FAIL/PASS。
   - 影响：定时 probe 在四仓 scope 全授前会持续 `UNKNOWN`（exit 2，不推进），bridge 主路仍可验证。
   - 建议 executor：控制面为该 G 探针派发绑定四仓精确 repo lease（或明确四仓对应 lease 配置），
     重跑 probe 期望四仓全 PASS；无需放宽本探针判定。
2. **迁移后会话侧 `/tmp` 无私钥账本/转录根导致 spawn/transcript 为 UNKNOWN**
   - 现象：`HOME=/tmp` 下无 `/tmp/.local/state/bridge/dispatches.jsonl` 与
     `/tmp/.local/share/codeg/acp-transcripts`，故 `spawn_evidence` 与 `transcript_growth` 均
     `UNKNOWN`；这符合“env 不算 spawn 证据 / 缺根不伪 PASS”。
   - 证据：上方冒烟原文 `external dispatch ledger missing`、`transcript root absent`。
   - 影响：本会话只能验证探针判定与四仓读取，无法在本机观测真实定时增长；不是通路断裂。
   - 建议 executor：在正式启用 timer 的执行器主机上，把 `HOME`、`BRIDGE_DISPATCH_LEDGER`
     （或 `PATH_SELFCHECK_TRANSCRIPT_ROOT/STATE`）指向实际派发账本与转录根，并在
     `/etc/bridge/path-selfcheck.env` 配好 `PATH_SELFCHECK_P0_NOTIFY_CMD` / 可选
     `PATH_SELFCHECK_LANE_NOTIFY_CMD` 后观察至少连续两轮（首轮建基线，次轮才是增长 PASS）。

其余无新问题。

## 边界与后续

- 改动仅本分支文件（2 modified + 2 new unit files + 本报告）；未改共享 `/work/bridge`，未安装/
  启用/重启任何服务，未改生产配置，未把凭据值写入任何输出/报告。
- 未推送 `main`、未自动合入 `beta`；等待批准后再走合并流程。
