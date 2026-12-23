# cred MAX 核验 1133（2026-12-23）

- Lane: `fix/cred-max-verify-1133-20261223`
- Marker: `CRED-MAX-VERIFY-1133-DONE`
- 状态: **只读核验完成。自动续期在现网 broker 上已证实；`2026-12-23 12:12:01 CST`
  的 MAX 不是 broker 真值，禁止据此做 12:12 应急动作。** 未改代码、未改生产配置、
  未开 direct flag。
- 基线: `origin/beta` @ `0a6e950`（含 8231 = cred-max-next-1003 与 8235）。
- 核验时刻: `2026-12-23T03:49Z` / `11:49 CST`。
- Gate0: 控制面 `hcss-ecs-47d5`，`/work` 存在；`df -h /work` 可用约 107G（>20G），
  未触发磁盘租约拒绝。
- Worktree: `/work/bridge-credmax-1133-0347-2f9c`（唯一后缀 `0347-2f9c`）。
- 会话专属 tmp: `/tmp/cred-max-1133`。
- Clone/rewrite: 未重新 clone，使用控制面既有 checkout 建隔离 worktree。`origin` 已是
  broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  `credential.helper=!cred-git-helper` 与 `url.<broker>/v1/git/git/github/.insteadOf
  https://github.com/` 现网配方均在，未需手动补 rewrite。
- 凭据: 全程只读 `/v1/capability/self`，只打印时间戳/计数器/状态，不回显 token、
  URL userinfo 或响应体。

## 0. 结论（给主会话，按优先级）

1. **`12:12:01 CST`（`04:12:01Z`）不是 cred MAX。** 同一 lease capability 的 broker
   真值是 `MAX=2026-12-23T09:17:54Z`（`17:17:54 CST`），比台账值晚
   **5h05m53s**。该台账值未获 broker、lane.env、进程 env 任一处佐证。
2. **自动续期正在发生，已直接观测到。** `03:44:52Z`→`03:48:45Z` 之间，同一
   capability `renew_count 14→15`，`EXPIRES 04:37:59Z→04:47:59Z`，`MAX` 保持
   `09:17:54Z` 不变。这是滑动续期，不是重新签发（id/lease/lane 不变）。
3. **最近的真实期限是滑动 `EXPIRES`，不是 MAX。** 采样时为 `04:47:59Z`
   （`12:47:59 CST`），约 1 小时；MAX 还有约 5.5 小时。12:12 不需要疏散、不需要
   drain、不需要改生产配置。
4. **唯一需要立即做的是修台账**：把 keeper/ledger 的 MAX 从 `04:12:01Z` 刷新为
   broker 真值 `09:17:54Z`，或明确标 UNKNOWN 并停止用 `04:12:01Z` 做 gate 输入。
5. 8231 已在 beta `0a6e950`，但**未部署**：本机已安装 `bridge` 版本为 `4c29f40`，
   `git merge-base --is-ancestor 0a6e950 4c29f40` 返回 1（beta 不在已安装版本里）。
   部署后 deploy gate 才会默认读 broker MAX。

## 1. MAX 真值来源（只列键名/时间戳）

| 来源 | EXPIRES | MAX_EXPIRES | 观测 | 判定 |
|---|---|---|---|---|
| broker `/v1/capability/self`（用 `lane.env` 的 lease capability，只读） | `2026-12-23T04:47:59Z` | `2026-12-23T09:17:54Z` | `renew_count=15`, `status=active`, `kind=git` @ `03:48:45Z` | **权威真值** |
| 进程 env `BRIDGE_CRED_*`（本会话 dispatch 的子 capability） | `2026-12-23T04:41:06Z` | `2026-12-23T09:17:54Z` | `renew_count=0` @ `03:44:53Z` | 子 capability；`renew_count` 不能当 lease 续期证据 |
| `/tmp/.colab-lab/cred-broker/lane.env`（分发快照） | `2026-12-23T04:27:59Z` | `2026-12-23T09:17:54Z` | mtime `03:35:02Z`，之后未重写 | 快照已过期；MAX 与 broker 一致，EXPIRES 落后 |
| keeper/ledger 声称值 | -- | `2026-12-23T04:12:01Z`（`12:12:01 CST`） | 本机/仓库无该值来源 | **未获任何佐证，判 stale** |
| `bridge.db` / `cred_events` | -- | -- | 本执行端无 `bridge.db`、无 `cred_events` 表文件 | 不适用/UNKNOWN，不按零算 |

同一 capability（id `a5c04da56325`，lane `lane-cred-prod`，lease
`lease-cred-prod-20261214`）在 `lane.env` 与 broker 两处一致；差异只在时间戳快照。

## 2. 续期（resign/renewal）实况

在 `/tmp/cred-max-1133` 起只读采样器，每 60s 用 `lane.env` 的 lease capability 调
`/v1/capability/self`，只打印安全字段：

```text
== 2026-12-23T03:44:52Z
kind=git status=active lane=lane-cred-prod lease=lease-cred-prod-20261214
expires_at=2026-12-23T04:37:59Z max_expires_at=2026-12-23T09:17:54Z renew_count=14
== 2026-12-23T03:47:45Z
expires_at=2026-12-23T04:37:59Z max_expires_at=2026-12-23T09:17:54Z renew_count=14
== 2026-12-23T03:48:45Z
expires_at=2026-12-23T04:47:59Z max_expires_at=2026-12-23T09:17:54Z renew_count=15
```

结论：

- **自动续期已开且正在工作**：计数 +1 且 EXPIRES 前移 10 分钟，MAX 不动。
- `max_expires_at` 是硬帽，不随续期前移；续期只在帽下滑动。
- `/tmp/.colab-lab/cred-broker/lane.env` 的 mtime `03:35:02Z` 之后未变，但 broker 已
  续到 `04:47:59Z`：**该文件是分发快照，mtime 不能当 watcher 存活信号**。控制面上
  watcher-owned 文件才应由 `cred-lease watch` 每次续期原子重写。
- 本执行端 `ps` 无 `cred-lease watch` 进程；watcher 属于控制面 `bridge-cred-lease`
  容器，执行端不可见。broker `renew_count` 是当前唯一可得的跨端续期证据。

## 3. 过期后果与逃生

| 场景 | 首先坏什么 | 仍在跑的会话 | 逃生 |
|---|---|---|---|
| lease watcher 停 | 新 dispatch/`/v1/lease/derive`（父 lease 到滑动 EXPIRES） | 子 capability 到自己的 EXPIRES 前仍可 clone/push | 重启 `bridge-cred-lease`；在 EXPIRES 前 drain 新 dispatch；必要时 `docker compose --profile cred-broker --profile cred-lease up -d cred-broker cred-lease` |
| 到 MAX（`09:17:54Z`） | 父 lease 的 renew/derive 全部失败 | 已发出的子 capability 仍受自身期限约束 | MAX 前结束长会话；MAX 后只能重新 bootstrap |
| 子续期（acp-remote heartbeat）停 | 本会话 clone/push 先坏 | 新 dispatch 仍可从存活父 lease 派生 | 重启会话/heartbeat，不碰父 lease |
| deploy gate 读到 stale MAX | 部署可能被提前拒绝或误判 | 不影响已有会话 | 8231 部署后默认读 broker；临时 `BRIDGE_CRED_WINDOW_SOURCE=env` 只回到旧行为，不是修复 |
| 需要暂停自动拉起 | 不改变已运行容器 | -- | `BRIDGE_CRED_LEASE_AUTOSTART=0` 恢复首次启用需显式 opt-in |
| 需要跳过验收 | -- | -- | `BRIDGE_CRED_MAX_ACCEPTANCE=off`（只跳过脚本）；`BRIDGE_DEPLOY_AGENT_ESCAPE_HATCH` 仅在有审计原因时由操作者使用 |

禁止项已遵守：未改生产配置，未开 direct flag。

## 4. 验证命令与原文 rc/状态

| # | 命令 | 关键输出（脱敏） | rc |
|---|---|---|---|
| 1 | `python3 /tmp/cred-max-1133/probe.py /tmp/.colab-lab/cred-broker/lane.env` | `max_expires_at=2026-12-23T09:17:54Z expires_at=2026-12-23T04:47:59Z renew_count=15` | 0 |
| 2 | `python3 /tmp/cred-max-1133/cred-max-acceptance.py --expected-max 2026-12-23T04:12:01Z --compare-env-file /tmp/.colab-lab/cred-broker/lane.env` | `BROKER-MAX max_expires=2026-12-23T09:17:54Z expires=2026-12-23T04:41:06Z renew_count=0` / `ENV-SNAPSHOT max_expires=2026-12-23T09:17:54Z expires=2026-12-23T04:27:59Z` / `EXPECTED-MAX max_expires=2026-12-23T04:12:01Z` / `CRED-MAX-ACCEPTANCE FAIL max_mismatch` | 1 |
| 3 | `bridge cred doctor -json` | `"ok": true`, `"ready": true`, `"mode": "full"`, `"version": "4c29f40"`, `env 7/7 keys`, `helpers helper+lease present`, `broker healthz HTTP 200` | 0 |
| 4 | `git -C /work/bridge log --oneline -1 origin/beta` | `0a6e950 settle(merge-bridge-next-1103): merge 8231+8235 into beta; skip 8228 conflict (MERGE-BRIDGE-NEXT-1103-DONE)` | 0 |
| 5 | `git merge-base --is-ancestor 0a6e950 4c29f40`（已安装 bridge 版本） | 无输出（不是祖先） | 1 |
| 6 | `stat -c '%y %n' /tmp/.colab-lab/cred-broker/lane.env` | `2026-12-23 03:35:02.855162044 +0000` | 0 |
| 7 | `df -h /work` | `108G ... 107G ... 2%` | 0 |

第 2 条的 `FAIL max_mismatch` 是预期证据：它证明 `04:12:01Z` 与 broker 不符，不是
cred 故障。第 1 条采样在 `03:48:45Z` 已从 `renew_count=14` 变为 `15`。

## 5. 登记面清单

| 面 | 结果 | 理由 |
|---|---|---|
| registry/env 登记 | **无** | 本支只新增调查文档，不新增环境变量、不改变默认值。 |
| 双写面 | **无** | 无状态写入；broker self 为只读 GET，报告为静态文档。 |
| 冲突面 | **无** | 已核对：`origin/beta` `0a6e950`（含 8231/8235）；在飞 `origin/fix/cred-flag-next-1048-20261223`（cred direct 采样器）；同号并发 worktree `fix/merge-bridge-next-1133-20261223`、`fix/tempkey-conflict-1133-20261223`。本支只新增 `docs/investigations/20261223/cred-max-verify-1133-20261223.md`，与上述分支无文件重叠。 |
| schema/表登记 | **无** | 未改 DB 表、JSON spec 或 wire 字段；只读取 `/v1/capability/self` 既有字段。 |

## 6. 全流程（资源清单与生命周期）

| 资源 | 生命周期/证据 | 结果 |
|---|---|---|
| lease 父 capability | bootstrap → 周期 renew 滑动 → MAX 硬停 → end | 活跃；`renew_count=15`，MAX `09:17:54Z` |
| dispatch 子 capability | 每次 dispatch derive，独立 TTL，heartbeat 续 | 活跃；MAX 继承父帽，`renew_count=0` 属正常新子 |
| `lane.env` 七键 | watcher 原子重写（控制面）；执行端为分发快照 | 执行端快照 stale；不可用 mtime 判活 |
| broker | 控制面数据面/管理面，`/healthz` + `/v1/capability/self` | 可达且返回真值 |
| `bridge-cred-lease` watcher | 控制面容器，持有 lease 并续期 | 执行端不可见；broker 计数证明其在续 |
| deploy MAX gate | 8231 后 auto 优先 broker；`env` 为逃生 | 已合 beta，未部署；现网仍可能读 env/台账 |
| keeper/ledger MAX | 外部决策输入 | `04:12:01Z` 与 broker 冲突，判 stale |
| `cred_events` / `bridge.db` | 审计投影 | 本执行端无库文件，UNKNOWN；不按零算 |
| git clone/read/write | broker URL + insteadOf + cred helper | 本支 worktree/push 路径本身已验证 |

## 7. 修改模块冒烟

**纯文档，不适用。** 本支未修改任何模块、脚本或配置，因此没有“修改模块”的冒烟命令；
unit/build 也没有被当作冒烟。只读核验证据见第 4 节（`probe` rc 0、`bridge cred
doctor -json` rc 0、`renew_count 14→15` 实测）。若后续要把续期观测做成代码检查，
应另开支并带假 broker 冒烟，不应与本次只读核验混在一起。

## 8. 新问题

1. **Keeper-ledger MAX 错 5h05m53s**：`04:12:01Z` vs broker `09:17:54Z`。按前者
   做 P0 动作会提前约 5 小时，也可能提前卡住部署。
2. **执行端 `lane.env` 快照可 stale 10 分钟以上**：EXPIRES 落后 broker，mtime 静态；
   在执行端用“文件新鲜度”判 watcher 会误报死亡。
3. **8231 未部署**：beta `0a6e950` 不在已安装 `bridge 4c29f40` 中，deploy gate 仍可能
   读旧 env 快照。
4. **生产 watcher 不能从执行端直接观测**：目前只能由 broker `renew_count`/滑动
   EXPIRES 间接证明；容器健康需控制面操作者确认。
5. **本执行端无 `bridge.db`/`cred_events`**：客户端审计行 UNKNOWN，不应解释为“没有
   续期”。

## 9. 主会话确切动作清单与时刻

| 时刻（UTC / CST） | 动作 |
|---|---|
| 现在 `03:49Z` / `11:49` | 不要因 `12:12:01` 做疏散、drain 或改配置；先宣布台账 MAX stale。 |
| 不晚于 `04:00Z` / `12:00` | 把 keeper/ledger MAX 刷新为 broker 真值 `09:17:54Z`；不能刷新就标 UNKNOWN 并停止把 `04:12:01Z` 作为 gate 输入。 |
| `04:12:01Z` / `12:12:01` | 若台账仍未修：**不做破坏性动作**。再跑一次只读 probe；记录 broker MAX 与滑动 EXPIRES。只有 EXPIRES 临近（见下）才 drain。 |
| 每 30 分钟至 MAX | 用 `lane.env` 的 lease capability 跑 `/v1/capability/self`：期望 `renew_count` 增长、EXPIRES 前移、MAX 不变。若 `renew_count` 超过一个 renew interval + 2 分钟仍不动，或 EXPIRES 只剩 10 分钟，视为 watcher 异常。 |
| watcher 异常时 | 控制面重启 `bridge-cred-lease`，暂停新 dispatch；长会话在子 EXPIRES 前收尾。不要用 MAX 当缓冲。 |
| `09:17:54Z` / `17:17:54` | 硬 MAX：renew/derive 全部停止；在此之前结束长会话并重新 bootstrap。 |
| 部署窗口 | 部署 beta `0a6e950`（8231+8235）后确认 `bridge-cred-lease` 容器存在且健康、`lane.env`/`lease.token` 非空且控制面文件 mtime 新鲜，再保持 `BRIDGE_CRED_WINDOW_SOURCE=auto`。 |
| 任何时刻 | 不启用 direct flag；不把 `BRIDGE_CRED_WINDOW_SOURCE=env` 当修复，只当显式逃生。 |

## 10. 结算

- Marker: `CRED-MAX-VERIFY-1133-DONE`
- Branch: `fix/cred-max-verify-1133-20261223`（只推本支；未推 main/beta，未删源支）
- Base: `origin/beta` @ `0a6e950`
- 本报告提交即结算提交；推支后用 `git ls-remote` 自核远端头，head 记录在
  `lane_notify done` 的 commit 字段。
- 续期结论: **PASS（观测到 renew_count 14→15 且 EXPIRES 滑动，MAX 不变）**
- MAX 真值: **broker `09:17:54Z`；台账 `04:12:01Z` stale**
- 已安装版本是否含 8231: **否**（`0a6e950` 不是 `4c29f40` 的祖先）
- 新问题: 见第 8 节
