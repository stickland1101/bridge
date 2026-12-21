# cred / relay 语义 rebase² 到 beta fresh 头 — 结算报告（2026-12-18）

- 任务分支：`fix/cred-install-rewrite-rebase2-20261218`
- 目标标记：`CRED-INSTALL-REWRITE-REBASE2-DONE`
- 最终基线：`origin/beta = e18040dab1a4a2aa05db187cc0e81aec37daa3cd`
  - 执行期间 beta 由 `7402c55` 前进到 `e18040d`（新增 `5afbbb5 fix(pi-acp): add real initialize smoke + lane declaration injection gate`），已再次 rebase 到最新头后验收。
- 源分支（均只读，不改写远端原头；均未直推 beta/main）：
  - `fix/cred-install-rewrite-20261218-rebased-beta @ 63ce06c1d0ad9c8840d0f237233ed4bbaea205a5`
  - `fix/relay-entrypoint-perm-test-20261218-rebased-beta @ 5287380ac7f8b1e2c51e4110edbe1f84b3b7c993`

## 1. Gate0 / 隔离与环境

- hostname `c9234d81c051`（未命中禁止主机名 `hcss-ecs-47d5`）；`/work` 存在。
- 正面核对 `/work/bridge` 为 git checkout（`git rev-parse --is-inside-work-tree = true`），且全局 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 覆盖 `https://github.com/` 与 `git@github.com:`，克隆经 capability broker（`code.stickland.top`），未匿名克隆私仓。
- `df -h /work`：可用 107G（> 20G）。
- 隔离目录：`/work/bridge-lane-se2-20261218`；会话临时目录：`/tmp/lane-se2-20261218`；未改动共享 `/work/bridge`。

## 2. 逐支 beta 祖先 / 吸收核验

两支源分支均**不是** `origin/beta` 祖先（merge-base 均为旧 beta `ac03908`），但其中公共提交已被 beta 以等价实现吸收：

| 源提交 | 判定 | beta 证据 | 处理 |
|---|---|---|---|
| cred `2bf877c` / relay `52c7304` `fix(sched): expire stale checkout quarantine with read-only reprobe` | 已吸收 | `2484081`（同主题，15m TTL + 只读复探/续期；beta 后续还有 `13388fc` 保护 no-alt reason） | no-op，不回放旧实现 |
| cred `ab529c4` / relay `bb7221e` `fix(acp-remote): wait for no-alt migration and surface structured blocked` | 已吸收 | `683b616`（同主题）+ `13388fc`（preserve no-alt reason across migration deadline） | no-op，不回放旧实现 |
| cred `e5d7c4b` `fix(cred): install broker insteadOf rewrite without BRIDGE_CRED_URL` | 未吸收 | beta 相关 cred 文件自 `ac03908` 后无对应修改 | rebase 重放为 `d8821b5`（零冲突） |
| cred `63ce06c` `docs(cred): settlement report for install rewrite fallback 20261218` | 未吸收 | beta 无该报告 | rebase 重放为 `dde0665`（保留原始结算记录） |
| relay `5287380` `test(relay): make foreign-uid permission checks independent of TMPDIR` | 已吸收 | beta `f72d802`（batch X `a20efa7` 合入）已实现 TMPDIR 不可遍历时回退可用临时根目录，并用真实降 uid 子进程探测 | no-op，保留 beta 当前实现 |

### 冲突与语义裁决（保 beta 现逻辑 + 原意图）

本次 clear rebase/重放**没有文本冲突**，逐处语义裁决如下：

1. **sched checkout quarantine TTL 复探（公共两提交）**：beta 当前已用 `CheckoutUntil` / `CheckoutQuarantineExpiredFor` 等更新字段与 15m TTL 实现，并保留只读复探后清除或续期、保留 reason/since 且不碰 cooldown 的语义；旧分支的 `CheckoutExpiresAt` 变体不再重放，避免覆盖 beta 新逻辑。
2. **acp-remote no-alt 迁移与结构化 blocked（公共两提交）**：beta 当前 `fatal.go` / `migrate.go` / `migrate_inbox.go` 已包含 wait-for-no-alt、结构化 blocked 与 `13388fc` 的 deadline 后保留具体 no-alt reason；旧分支的早期实现不再重放，保留 beta 当前入口语义与 `surfaceFatalBlocked` 等后续接线。
3. **relay 入口权限测试**：beta `f72d802` 用真实 uid 10001 子进程探测可遍历性并回退 `/tmp`，比源分支基于 mode bit 的保守探测更准确，且已满足“TMPDIR 不可遍历时不因脚本不可读而误失败”的原意图；因此按“保 beta 现逻辑”不重放源变体。
4. **cred install rewrite fallback（唯一需保留的新增逻辑）**：`e5d7c4b` 在无 `BRIDGE_CRED_URL` 时走 canonical broker 默认值安装 `credential.helper` 与 GitHub→broker `insteadOf` rewrite；在 fresh beta 上干净重放，未改写任何 beta 既有逻辑。

## 3. 验收：ls-remote 头与真实测试

推送前核对远端原头（均未改写）：

```
e18040dab1a4a2aa05db187cc0e81aec37daa3cd	refs/heads/beta
63ce06c1d0ad9c8840d0f237233ed4bbaea205a5	refs/heads/fix/cred-install-rewrite-20261218-rebased-beta
5287380ac7f8b1e2c51e4110edbe1f84b3b7c993	refs/heads/fix/relay-entrypoint-perm-test-20261218-rebased-beta
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/main
```

最终分支满足 `git merge-base --is-ancestor origin/beta HEAD`（`BETA_IS_ANCESTOR=YES`），且仅新增源支中未吸收的 cred 提交与报告。

相关包在最终基线 `e18040d` 上真跑（`rc=0`）：

```
cd /work/bridge-lane-se2-20261218 && go test \
  ./internal/sched ./internal/credgate ./internal/credtools ./cmd/bridge ./cmd/acp-remote -count=1
ok  github.com/stickland1101/bridge/internal/sched       5.443s
ok  github.com/stickland1101/bridge/internal/credgate    0.720s
ok  github.com/stickland1101/bridge/internal/credtools  24.698s
ok  github.com/stickland1101/bridge/cmd/bridge          39.441s
ok  github.com/stickland1101/bridge/cmd/acp-remote      82.870s
```

relay 定向测试在最终基线真跑（`rc=0`）：

```
cd /work/bridge-lane-se2-20261218 && \
  go test ./cmd/bridge -count=1 -v -run 'Relay|Foreign|Perm'
ok  github.com/stickland1101/bridge/cmd/bridge  0.403s
```

## 4. 冒烟节（真实命令 / 关键路径；输出已脱敏）

本次实际修改模块为 `internal/credtools`、`internal/credgate`、`cmd/bridge`（cred install/doctor/refresh-lane 路径）。在最终分支重新构建二进制并执行：

1. **构建 + `bridge cred install`（无 `BRIDGE_CRED_URL`，干净 HOME）**

```
cd /work/bridge-lane-se2-20261218
go build -o /tmp/lane-se2-20261218/smoke-final/bridge ./cmd/bridge
env -i HOME=/tmp/lane-se2-20261218/smoke-final/home PATH=/usr/bin:/bin \
  /tmp/lane-se2-20261218/smoke-final/bridge cred install \
  -dir /tmp/lane-se2-20261218/smoke-final/bin-install
```

- 结果原文（脱敏）：`BUILD_RC=0`；`INSTALL_RC=0`
  `installed .../bin-install/cred-git-helper`、`installed .../bin-install/cred-lease`、
  `CRED-INSTALL-OK dir=/tmp/lane-se2-20261218/smoke-final/bin-install bridge=/tmp/lane-se2-20261218/smoke-final/bridge`
- 写入 gitconfig 真值检查（`rc=0`）：
  - `credential.helper = !cred-git-helper`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 包含 `https://github.com/` 与 `git@github.com:`
  - `git ls-remote --get-url https://github.com/stickland1101/bridge.git` 展开为
    `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`

2. **`bridge cred doctor -capability-only -no-broker`**

```
env -i HOME=/tmp/lane-se2-20261218/smoke-final/home \
  PATH=/tmp/lane-se2-20261218/smoke-final/bin-install:/usr/bin:/bin \
  /tmp/lane-se2-20261218/smoke-final/bridge cred doctor -capability-only -no-broker
```

- 结果原文节选（`DOCTOR_RC=0`）：
  `bridge dev credential plane mode=bootstrap (ready=true)`
  `[ok] helpers`、`[ok] gitconfig`、`[ok] broker-remote`、`[ok] staged-pat`、`[ok] static-token-env`。

3. **`bridge cred refresh-lane -json`（接口真调用）**

```
env -i HOME=/tmp/lane-se2-20261218/smoke-final/home \
  PATH=/tmp/lane-se2-20261218/smoke-final/bin-install:/usr/bin:/bin \
  /tmp/lane-se2-20261218/smoke-final/bridge cred refresh-lane -json \
  -bridge-path /tmp/lane-se2-20261218/smoke-final/bridge \
  -install-dir /tmp/lane-se2-20261218/smoke-final/bin-install \
  -staged-dir /tmp/lane-se2-20261218/smoke-final/staged
```

- 结果原文节选（`REFRESH_RC=0`）：
  `"result":"ok"`、`"shims_ok":true`、`"staged_scrubbed":1`、`"staged_clean":true`、
  `"gitconfig_scrubbed":1`、`"gitconfig_ok":true`、`"git_remote_rewrite":1`、
  `"git_remote_rewrite_ok":true`、`"git_rewrite_proof":"sha256:b28cec2d4393cd9e686b32252dc7f9c55f1cec9b783caee9c02144f95e269ddd"`。
- 刷新后再次 `git ls-remote --get-url ...` 仍展开为 broker URL（`rc=0`）。

relay/sched/acp-remote 在本分支相对 `origin/beta` 无新增代码（均为已吸收 no-op），仍保留上面相关包测试结果；未部署，不声明已部署。

## 5. 新问题节

无。

## 6. 标记

`CRED-INSTALL-REWRITE-REBASE2-DONE`
