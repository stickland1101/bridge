# BROKER-DELETE-PROBE-V4-1803-DONE

- 日期: 2026-12-16 (UTC)
- lane: `lane-brokerdel1803`, trace/session: `a447bb5a`
- 分支: `fix/broker-delete-branch-probe-v4-20261216`
- probe head (远端最终): `868dc7c9245a6aefd19b1c44f3f094cd7e6bdf5f`
- 远端 beta (探测时): `19771539d91ed0f0230130392190224c29e10d71`
- marker: `BROKER-DELETE-PROBE-V4-1803-DONE`
- 未记录任何 token/凭据值；所有命令输出已脱敏。

## Gate0 / 环境

- hostname: `4e3879ba3489`（12 位 hex，仅此不能证明沙箱；已正面核实 /work）
- `/work` 存在且可写，`/work/bridge` 存在（无 `.git`）
- 磁盘: overlay 108G，可用 107G，远大于 20G 下限
- `/work/bridge` 无 `.git`，按 fallback 在会话隔离目录
  `/tmp/lane-brokerdel1803/` 内经 `cred-git-helper` 克隆 bridge beta；
  clone 与 `TMPDIR` 均在该目录下，未改动共享 `/work` checkout
- remote: `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （capability 绑定的 bridge.git；colab-lab 未尝试）

## 实测步骤与原文（脱敏）

基线 beta `651ddf4`，probe 空提交首推 `07f91cb`。

### 1. 新建 probe 分支 push：成功

```
$ git push origin fix/broker-delete-branch-probe-v4-20261216
remote:
remote: Create a pull request for 'fix/broker-delete-branch-probe-v4-20261216' on GitHub by visiting:
remote:      https://github.com/stickland1101/bridge/pull/new/fix/broker-delete-branch-probe-v4-20261216
remote:
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 * [new branch]      fix/broker-delete-branch-probe-v4-20261216 -> fix/broker-delete-branch-probe-v4-20261216
exit=0
```

### 2. 删除 probe 分支 push：HTTP 403

```
$ git push origin --delete fix/broker-delete-branch-probe-v4-20261216
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
exit=1
```

为取得 HTTP 响应体，用同一 capability 手工构造纯删除 receive-pack 请求
（old=`868dc7c...`，new=全零，ref=probe 分支；命令与响应见下）：

```
HTTP 403
{"code":"delete-denied","entry":"git/github","hint":"ref deletion requires a delete grant on a non-protected ref","op":"push","scope":"refs/heads/fix/broker-delete-branch-probe-v4-20261216"}
```

### 3. 二次 push 更新（fast-forward）：成功

```
$ git push origin fix/broker-delete-branch-probe-v4-20261216
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   07f91cb..868dc7c  fix/broker-delete-branch-probe-v4-20261216 -> fix/broker-delete-branch-probe-v4-20261216
exit=0
```

### 4. 非 fast-forward（force）更新：HTTP 403

```
$ git push --force origin fix/broker-delete-branch-probe-v4-20261216
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
exit=1
```

### 5. ls-remote 最终核实

```
$ git ls-remote origin refs/heads/fix/broker-delete-branch-probe-v4-20261216 refs/heads/beta HEAD
ad49480697706b20f1150f2c763bb04e6232259e	HEAD
19771539d91ed0f0230130392190224c29e10d71	refs/heads/beta
868dc7c9245a6aefd19b1c44f3f094cd7e6bdf5f	refs/heads/fix/broker-delete-branch-probe-v4-20261216
exit=0
```

结论：probe 分支仍存在，head 为 `868dc7c`；删除未生效，FF 更新已生效。

## 根因（broker policy 代码路径）

删除的 403 不是 ancestry walk 的误判，而是**线上 broker 构建早于 beta 的
78710bc**：

1. 线上响应 hint 是
   `ref deletion requires a delete grant on a non-protected ref`。
   该 hint 来自 78710bc 之前的
   `internal/credbroker/gitrelay.go` `checkPushCommand`：
   `gr := cap.grant(rt.entryName); if protectedPush(cmd.Ref) || gr == nil || !gr.Delete { ... }`
   （见历史提交 91516c1；`git log -S` 可定位）。
2. 本 lane capability 来自 dispatch，`DefaultGrants` 为 `Delete: false`，
   且 dispatch 明确拒绝 delete grant（`internal/credbroker/dispatch.go`）。
   因此在旧 broker 上删除必然 403，与分支是否 merged 无关。
3. 当前 beta 的 78710bc 已把该逻辑改为：
   `checkPushCommand` 只做静态门禁（`protectedDelete` / `deletableSourceRef`），
   再由 `checkAncestry` 证明被删 tip 是线上 beta tip 的祖先
   （`internal/credbroker/gitrelay.go`、`internal/credbroker/capability.go`
   的 `deletableSourcePrefixes`）。在 beta 构建上，本 probe 分支因未合入 beta
   仍会被 ancestry 拒绝（预期保护），但已合入的 fix/feat/investigate 源分支
   无需 Delete grant 即可删除。
4. 非 fast-forward 更新 403 是 `checkAncestry` 的 fast-forward 证明失败
   （`CodeNonFastForward`），属于预期策略；FF 更新成功说明 update 能力正常，
   即“只许新建 ref”的前提与实际不符。

因此本路不需要在 beta 源码上新增修复：删除 403 的最小修复是**部署包含
78710bc 的 broker**（或由管理员签发带 `Delete` 且 entry policy
`AllowDelete` 的 capability，但 dispatch 不允许 delete grant）。

## 相关 go test

```
$ go test ./internal/credbroker \
    -run 'TestCheckPushCommandCreateUpdateMatrix|TestE2EDeletePolicy|TestE2EMergedSourceBranchDeleteAuthorization|TestE2EStrictUpstreamCreateFFDelete|TestE2EPushOptionsFFUpdateAndNonFFDenied' \
    -count=1 -v
--- PASS: TestE2EPushOptionsFFUpdateAndNonFFDenied (0.50s)
--- PASS: TestE2EStrictUpstreamCreateFFDelete (0.70s)
--- PASS: TestE2EMergedSourceBranchDeleteAuthorization (4.14s)
--- PASS: TestCheckPushCommandCreateUpdateMatrix (0.00s)
--- PASS: TestE2EDeletePolicy (1.83s)
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	7.196s
```

覆盖：创建/FF 更新矩阵、非 FF 拒绝、未合入源分支 delete-denied、
已合入源分支删除成功、严格 upstream（拒绝 OID want / filter）下的
create→FF→merge→delete。

## 新问题

1. **broker 部署滞后（新，影响分支清理）**：线上 broker 仍是 78710bc 之前的
   构建，响应体 hint 已直接证明。影响：即使源分支已合入 beta，merge 批次删除
   源分支仍会 403（与“已结算未推分支”现象一致）。建议：部署当前 beta broker
   后，用已合入的源分支做一次删除复测；不要通过放宽 ancestry 保护来绕过。
2. **客户端诊断信息不足（新，非阻塞）**：删除被拒时 git 只显示
   `send-pack: unexpected disconnect while reading sideband packet`，
   真实 `delete-denied` 原因只在 HTTP 响应体里。影响：排障容易误判为网络/
   send-pack 问题。建议：在运维文档中记录用 HTTP 响应体定位 deny code 的
   方法（本次已实测），暂不改协议行为。
3. **probe 分支残留（预期，非缺陷）**：未合入的 probe 分支在旧、新两种策略下
   都不可删除，因此“删除 probe 成功”在结构上无法达成；只能由管理员/后续
   cleanup 处理。本次未删除任何非 probe 分支。
