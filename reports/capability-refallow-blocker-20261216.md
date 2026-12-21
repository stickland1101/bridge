# capability ref_allow 阻塞 `investigate/*` 推送 — 现场证据、根因与可执行的 policy 修复面 (20261216)

Lane: `fix/capability-refallow-blocker-20261216`
Marker: `CAPABILITY-REFALLOW-BLOCKER-DONE`
Gate0: PASS。执行端 hostname `9645210ab42f` / `56818bfbbd7e`（迁移前后，均非控制面
`hcss-ecs-47d5`），`/work` 存在，`/` overlay 108G、可用 106G。

## 结论先说

- **真实 `investigate/*` push 在本 lane 仍被 403 `scope-exceeded` 拒绝**，上游 ref 未创建。
  这不是一次性的网络问题，而是 capability 的 `ref_allow` 与线上 keystore entry 天花板
  都不含 `investigate/*`。
- 本 lane 无权修改线上 keystore，也不能从父 lease 派生更宽 grant
  （`LeaseIssuer.Derive` 的 `grantsWithinParent` 只允许收窄），因此
  **无法在本 lane 内把线上 capability 改成可推 `investigate/*`**。
- 代码/模板侧的 policy 修复分支已经在远端存在，并带有回归：
  `fix/broker-investigate-ref-allow-20261216`、`fix/broker-entry-investigate-widen-v2-20261216`、
  `fix/broker-entry-investigate-widen-v3-20261216`。本报告补上**本 lane 的实测拒绝证据**
  和**仍需主会话执行的线上放宽清单**。
- 两份报告：5630（infra-perf）已在远端 `feat/infra-perf-gpt62sol-20261216@670bbd9`；
  5645（dispatch-efficiency）的原始 patch 已丢失，只能从 `lane_inbox` 摘要重建，
  重建件随本分支和 `fix/dispatch-efficiency-gpt62sol-20261216` 推送。
- **请求的两个 `investigate/*` ref 仍不存在**。在线上 policy 放宽并重新派发之前，
  任何 lane 都不可能创建它们。

## 1. capability self：本 lane 实际拿到的授权

`GET $BRIDGE_CRED_URL/v1/capability/self`（Bearer 为本 lane token，未记录值）：

```text
HTTP 200
id: ba29ec8dba04
lane: 87bf7588
lease: lease-cred-prod-20261214
expires_at: 2026-12-16T14:08:50Z
max_expires_at: 2026-12-16T15:45:21Z
grants[0].entry: git/github
grants[0].ops: fetch,push
grants[0].ref_allow: refs/heads/fix/*, refs/heads/feat/*,
                     refs/heads/beta, refs/heads/crawl/*
grants[0].merge_ref: refs/heads/beta
grants[0].allow_integration: true
```

`investigate/*` 不在 `ref_allow`。迁移前同一 lease 的 token 是 `3bad51e7bbcd`，
grant 完全相同；迁移只是续期/换 token，没有加宽 grant。

## 2. 真实 push 结果：403，且 ls-remote 无该 ref

迁移后用一个空 commit 的 probe 分支复测（不写上游）：

```text
PROBE_BRANCH=investigate/probe-caprefallow-131147
PROBE_HEAD=aebc22dfd0007bb9dfaa659829ae3b8827cc50ca
$ git push origin HEAD:refs/heads/investigate/probe-caprefallow-131147
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
PUSH_EXIT=1
$ git ls-remote --heads origin refs/heads/investigate/probe-caprefallow-131147
LSR_EXIT=0 LSR_LINES=0
```

控制面 broker audit 对应行（只含元数据，不含凭据）：

```json
{"ts":"2026-12-16T13:11:49.148082774Z","actor":"lane","event":"deny",
 "entry":"git/github","token_id":"ba29ec8dba04","trace":"87bf7588",
 "op":"push","scope":"refs/heads/investigate/probe-caprefallow-131147",
 "target_ref":"refs/heads/investigate/probe-caprefallow-131147",
 "decision":"deny","code":"scope-exceeded","result":"denied",
 "detail":"method=POST path=/v1/git/git/github/stickland1101/bridge.git/git-receive-pack"}
```

同一 lane 在实际目标分支上的拒绝（迁移前）：

```json
{"ts":"2026-12-16T12:44:02.058671369Z","actor":"lane","event":"deny",
 "entry":"git/github","token_id":"3bad51e7bbcd","trace":"87bf7588",
 "op":"push","scope":"refs/heads/investigate/infra-perf-gpt62sol-20261216",
 "target_ref":"refs/heads/investigate/infra-perf-gpt62sol-20261216",
 "decision":"deny","code":"scope-exceeded","result":"denied"}
```

对照：`fix/*` / `feat/*` push 在同一 lease 上成功（5630 的
`feat/infra-perf-gpt62sol-20261216@670bbd9` 即为实证），说明凭据、仓库和 relay
通路正常，拒绝点就是 ref scope。

## 3. 根因：三层都必须同时放行，缺一层就 403

1. **dispatch declaration（数据）**：线上两份声明都没有 `investigate/*`：
   - `/home/collin/.config/bridge/cred-lease.json`
   - `/home/collin/.config/bridge/lease-dispatch.json`

   ```json
   "entry": "git/github",
   "ref_allow": ["refs/heads/fix/*", "refs/heads/feat/*",
                 "refs/heads/beta", "refs/heads/crawl/*"]
   ```

   `cmd/acp-remote/cred_dispatch.go` 原样透传声明的 grants，不会从 keystore 或
   `DefaultLaneRefAllow()` 派生。父 lease 已签成这个集合，`Derive` 又只允许子集，
   所以本 lane 无法自行加上 `investigate/*`。

2. **keystore entry 天花板（数据）**：entry `git/github` 的显式 policy refs 仍是
   `fix/*, feat/*, beta, main, crawl/*`（见既有报告
   `reports/broker-investigate-ref-allow-20261216.md`；本 lane 未读取
   `keys.json`/`master.key`）。签发层
   `LeaseIssuer.checkKeyGrants` / `Server.checkKeyGrant` → `KeyStore.CheckGrant`
   → `patternCovered` 会在 `investigate/*` 超出 entry 时返回 `scope-exceeded`，
   不签发 token。

3. **推送层（已签发 capability）**：即使 entry 放宽，旧 lease 的 grant 快照仍不含
   `investigate/*`；`capability.Authorize` 会以 `scope-exceeded`
   （"ref is outside ref_allow"）拒绝。**必须重新签发 lease / 重新派发 lane，
   旧 token 不会因 renew 自动加宽。**

补充：线上运行的 broker 仍是过渡镜像（`37f345c` 系列，见
`docs/cred-broker-control-image-20261214.md`），beta 上的
`DefaultLaneRefAllow` / `ValidateLaneRefSync` 启动前置检查尚未部署，所以线上
不会在启动时因 entry 天花板缺 `investigate/*` 而 fail loud，只会在 lane push
时以 403 表现。

## 4. exact-repo 单仓绑定对多仓 push 的影响

本 lane 的所有 cred URL 都带精确仓库
`stickland1101/bridge.git`。用一个本 lane token 访问另一个仓库路径（只读
ls-remote，不写入）：

```text
$ git ls-remote https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/colab-lab.git
fatal: unable to access '.../colab-lab.git/': The requested URL returned error: 403
XREPO_EXIT=128
```

影响：

- 一个 capability 只绑定一个精确 repo；**不能用同一个 token 在一个 push 批次里
  同时推 bridge 和另一个仓**。跨仓会在 ref scope 之前被 repo 绑定拒绝
  （回归 `refallow_investigate_mint_test.go` 钉的是 `repo-not-allowed` 403）。
- 多仓任务需要**每仓一份 lease/declaration/token 文件**，或用 lease token map
  为每个 repo 选择对应 token；不能靠通配 repo 绕过。
- 这不会让 `investigate/*` 在 bridge 上变得可推；它只是解释为什么"给另一个仓也推
  同一分支"必然 403。

## 5. 已有的 policy 修复分支（远端已核实）

`git ls-remote --heads origin`（2026-12-16）：

```text
de19c8f034e751af843f2fd0b0b7fbcf5ddfcd9c refs/heads/fix/broker-investigate-ref-allow-20261216
f69df4708f53bc093d85ee2da3d7940f03cfbcd1 refs/heads/fix/broker-entry-investigate-widen-v2-20261216
9f1acf52dc0e9e8dea2a851bb9345dd980007db5 refs/heads/fix/broker-entry-investigate-widen-v3-20261216
```

- `de19c8f`：新增 `refallow_investigate_mint_test.go` + 报告，钉死"live 形状 entry
  在 mint 层 403；entry 追加 `investigate/*` 后可 mint；main/protected、跨仓、
  通配 repo 仍拒"。
- `d9e12ac`（v3 内，等价于 v2 的 `f69df47`）：同步仓内模板/提示/静态校验副本到
  `fix/*, feat/*, investigate/*`，并记录线上 entry 放宽清单。
- 这些分支都**没有**修改线上 `keys.json`，也没有修改两份 live declaration；
  它们不能代替第 3 节的线上操作。

## 6. 本分支的回测

在 beta 基底上跑本 lane 相关的策略/签发层回归（隔离 GOCACHE/GOTMPDIR）：

```text
$ go test ./internal/credbroker/ \
    -run 'TestInvestigate|TestDefaultRefAllowSyncIncludesInvestigate|TestDefaultGrantsAuthorizeInvestigateAndDenials|TestCheckGrantInvestigateAgainstEntryPolicies|TestLaneRefAllowSingleSource|TestBridgeLeaseRefAllowIsLanePlusIntegrationOnly|TestValidateLaneRefSync' \
    -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  0.166s
```

这些测试证明代码层在 **entry 放宽后** 能正确放行 `investigate/*`，同时 main、
force/delete、跨仓、通配 repo 仍被拒；它们**不能**证明线上 entry 已放宽。

## 7. 线上放宽清单（仓外 live 数据；本 lane 未执行）

前置：以下路径/entry 名以 live broker 配置和 `cred-key show` 为准。不得把凭据值放进
argv、shell history、日志或报告。详细命令模板见
`reports/broker-entry-investigate-widen-v2-20261216.md`。

1. **只读确认**：`cred-key show -name git/github`（当前 broker 配置的 entry/key_ref），
   确认 `policy.refs` 缺 `refs/heads/investigate/*`，且 `allow_force/allow_delete=false`。
2. **放宽 entry**：用 `cred-key update` 在保留原 `ops/repos/refs` 的前提下追加
   `refs/heads/investigate/*`；不得加入 `main`/`master` 到 allow 或 merge 目标。
3. **同步两份 declaration**：`cred-lease.json` 与 `lease-dispatch.json` 的
   `git/github` grant `ref_allow` 显式加 `refs/heads/investigate/*`；
   `allow_integration` 仍只绑 beta/crawl。
4. **重新签发/派发**：重启读取新声明的 cred-lease/acp-remote，派发**新 lane**；
   旧 lease token 不算。
5. **probe**：新 lane 内 create + fast-forward update `investigate/*`，独立
   `ls-remote` 核头；再测 main 直推、release/*、跨仓路径仍 403。
6. **回滚**：从 entry 和两份 declaration 移除该前缀，重新签发；已签发的旧 lease
   走 `/v1/lease/end` 或等过期。

## 8. 两个 bundle 的导入状态

### 5630 infra-perf

- 本地提交 `670bbd9ba0f1ab6174eb07d3d73c581497a6665a`
  （"docs: rank Bridge infrastructure performance bottlenecks"）。
- 远端已核：`feat/infra-perf-gpt62sol-20261216` → `670bbd9`。
- 文档：`docs/infra-perf-gpt62sol-20261216.md`。
- 请求的 `investigate/infra-perf-gpt62sol-20261216` 不存在，push 被第 2 节的
  `scope-exceeded` 拒绝。

### 5645 dispatch-efficiency

原始 bundle/patch 路径（来自控制面 lane inbox）：

```text
/tmp/dispatch-efficiency-gpt62sol-20261216.uBNQvB/dispatch-efficiency-gpt62sol-20261216.patch
```

该目录在迁移后的执行端不存在；控制面 workspace 也读不到它。5645 的 codeg 会话
转录同样取不到：`get_session_info(5645)` 返回
`broker round-trip failed: No such file or directory (os error 2)`
（这是本环境长期存在的 broker 通道问题，不是本任务引入的）。

目前可确认的原始摘要（lane inbox，blocked seq 1/2）：

- 报告已完成，覆盖 10 个开源方案；
- 后续修订加入 hook 防抖/中转、PLAN 归属、路由设置竞态、capability 放置、
  第二次部署背压；
- 单文件 patch 已过 `git apply --check`；
- 未推分支，因当时 lane 凭据被 GitHub/broker 拒绝。

重建件见 `docs/dispatch-efficiency-gpt62sol-20261216.reconstructed.md`。它保留可确认
的结论与明确的缺口，不伪造 10 个方案的细节。

## 9. 验收对照

| 验收项 | 状态 |
|---|---|
| 真实 `investigate/*` push 成功并由 ls-remote 核头 | **未达成**：403 `scope-exceeded`，ref 不存在 |
| 或 policy 修复分支 + 回测证据 | **达成**：远端 `fix/broker-*investigate*` 分支 + 本文第 6 节回归 + 第 2 节实测 |
| 两报告分支远端存在 | **部分**：`feat/infra-perf...@670bbd9` 远端存在；5645 重建件推到 `fix/dispatch-efficiency-gpt62sol-20261216`；请求的 `investigate/*` 名称仍不存在 |
| marker | `CAPABILITY-REFALLOW-BLOCKER-DONE`（按第二验收路径；不声称线上 `investigate/*` 已放行） |

## 10. 新问题

1. **codeg broker 通道缺失**：`get_session_info` / `check_user_feedback` 持续返回
   `broker round-trip failed: No such file or directory (os error 2)`，导致 5645
   转录不可读、无法完整重建报告。需控制面恢复 broker socket/挂载后重读。
2. **部署滞后**：beta 已有 entry 同步检查与默认值，但线上 broker 仍是旧镜像、
   entry 与 declaration 仍是旧数据；不改线上数据就永远 403。
3. **旧 lease 快照**：任何"改 declaration 后 renew 一下"的做法都不会生效；
   必须重新签发并重新派发。
4. **entry 名称漂移**：既有清单写 `executor-cred`，当前 `cred-broker.json` 的
   entry/key_ref 是 `git/github`；操作前以 live `cred-key list/show` 为准。
5. **迁移丢 /tmp**：本 lane 的隔离目录在会话迁移后丢失，已重新克隆；5645 的
   patch 属于同类丢失，无法从本机找回。
