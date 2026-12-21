# MS starting 租约注册修复报告（S5 overflow 阻塞项）

- 分支：`fix/ms-lease-starting-register-20261209`
- premise main：`30bf976ad5fa5878caed8dd46c0ebbf64e5d83e8`
- 远程仓库（显式给定）：`https://github.com/stickland1101/bridge.git`
- 派发后端：pi-remote；实际落点：`/work/bridge/ms-lease-starting`（executor workspace，pi 会话）。控制面存在 Go 1.27.4（`/home/collin/.local/go/bin/go`），但 workspace sync 经 SSH 超时；本机安装同版本 Go 1.27.4 完成验证。
- 状态：分支修复进行中；不合 main、不部署。

## 1. Gate0（先于一切代码）

1. `mkdir -p ~/.config/git` → `cp /work/credstage/.git-credentials ~/.config/git/credentials` → `chmod 600`。
2. 首次 `git ls-remote https://github.com/stickland1101/bridge.git` **rc=128**：`fatal: could not read Username for 'https://github.com'`（环境未配置 credential.helper，凭据文件未被 git 读取）。未猎取其他凭据；改用任务允许的另一落点 `~/.git-credentials`（同源复制 + `chmod 600`）并配置 `git config --global credential.helper store`。
3. 再次 `git ls-remote ...` **rc=0**；远端 `refs/heads/main` = `30bf976ad5fa5878caed8dd46c0ebbf64e5d83e8`，与 premise 一致。
4. clone → `git checkout -b fix/ms-lease-starting-register-20261209 30bf976...` → skeleton commit `273b05f` → `git push -u origin ...` 成功。远端无同名分支冲突。

## 2. 机制（已实证前提，未重查）

`internal/relay/relay.go:525` 的 `leaseActive` 只接受 `status` 归一化后为 `"" / "active" / "running"` 且 `expires_at` 未过期的租约。魔搭 serve 在平台 deploying 窗口即启动并注册隧道，此时控制器已签发租约但 status 仍为 `starting`（控制器仅在 tick 观测到 `platform=running` 时翻 `active`；wake 循环令 active 窗口与 serve 注册重试错位）。2026-12-09 14:07:42 relay 日志：

```
REGISTER lease reject name=modelscope-cn-stickland lease="stickland/bridge-ms-stickland#g12": lease 标识与活跃租约不符
```

租约文件条目 id 匹配、expires_at 未过期，唯一不满足的是 `status=starting`。后果：19019 恒 503，魔搭代际进入 `wake_exhausted` 循环（g9/g10/g11/g12）。12-03 魔搭注册曾靠 tick 翻 active 后重试偶然通过，属同一竞态。修复仅把 `starting` 纳入可注册活跃态：HMAC token（`auth.Verify`）、精确 lease id、未过期三项绑定语义不变；不放行 `draining/lost/stopped` 或过期条目。

## 3. 复现红证据（premise 代码 + 新增测试）

新增用例（commit `2665dcc`，已 push）：

- `cmd/bridge/relay_lease_4to1_test.go`：`TestRelayGroupLeaseValidationMatrix/MS-starting-正例` 加入矩阵；租约 id `stickland/bridge-ms-stickland#g12`、`status=starting`、`expires_at=now+1h`，以 `modelscope-cn-stickland` 注册，应放行。
- `internal/relay/relay_lease_test.go`：`TestLeaseActiveStatusMatrix` 覆盖 `"" / active / running / starting / "  STARTING "`（归一化）为正，`starting`+过期、`draining / lost / stopped` 为负。

premise 代码执行 `go test ./internal/relay/... ./cmd/bridge/...`：**rc=1**。关键失败原文：

```
--- FAIL: TestLeaseActiveStatusMatrix (0.00s)
    --- FAIL: TestLeaseActiveStatusMatrix/starting (0.00s)
        relay_lease_test.go:88: status="starting" expires=1796800623: leaseActive()=false, want true
    --- FAIL: TestLeaseActiveStatusMatrix/__STARTING_ (0.00s)
        relay_lease_test.go:88: status="  STARTING " expires=1796800623: leaseActive()=false, want true

--- FAIL: TestRelayGroupLeaseValidationMatrix (0.02s)
    --- FAIL: TestRelayGroupLeaseValidationMatrix/MS-starting-正例 (0.00s)
        relay_lease_4to1_test.go:158: 应放行，实际拒绝 reason="lease 标识与活跃租约不符": wait register ack: websocket: close 1006 (abnormal closure): unexpected EOF
```

同次运行日志复现了生产拒绝形态（与 2026-12-09 14:07:42 日志同因）：

```
REGISTER lease reject name=modelscope-cn-stickland lease="stickland/bridge-ms-stickland#g12": lease 标识与活跃租约不符
```

## 4. 修复 diff 摘要（commit `6cc42a9`）

`internal/relay/relay.go` 的 `leaseActive`：

```diff
-// leaseActive 报告一条租约是否处于可注册的活跃态：status 为 active（或旧文件
-// 未写 status 时按活跃处理），且未过 expires_at。
+// leaseActive 报告一条租约是否处于可注册的活跃态：status 为 active/running，
+// 或控制器已签发但平台 deploying 窗口尚未翻 active 的 starting（旧文件未写
+// status 时亦按活跃处理），且未过 expires_at。starting 只是注册时可接受的
+// 活跃态：注册仍需 HMAC token 校验、精确 lease id 与未过期三项绑定，
+// draining/lost/stopped 与过期条目仍拒绝。
 ...
- case "", "active", "running":
+ case "", "active", "running", "starting":
```

沿用既有 `strings.ToLower(strings.TrimSpace(l.Status))` 归一化；未改 token 校验、未改 ID 精确匹配与作用域（按 name 绑定文件 / 旧语义 backend+id）、未改过期判断、未碰控制器状态机。改动面：仅 `internal/relay/relay.go`（6 insertions / 3 deletions）。

## 5. 定向回归（修复后）

`go test ./internal/relay/... ./cmd/bridge/...`（Go 1.27.4，commit `6cc42a9`）：**rc=0**：

```
ok  	github.com/stickland1101/bridge/internal/relay	0.494s
ok  	github.com/stickland1101/bridge/cmd/bridge	24.895s
TARGETED_RC=0
```

拒绝用例保持绿：错误 ID（`K-WRONG` → `无活跃租约`）、过期（`expires_at=1` → `lease 标识与活跃租约不符`）、跨文件 ID（`M1` 在 kaggle 文件 → `无活跃租约`）、空 lease（`缺少 lease 标识`）；`TestLeaseActiveStatusMatrix` 同时确认 `draining/lost/stopped` 与 `starting`+过期仍判不活跃。未使用 sleep/retry/Skip，未放宽断言以修 flaky。

## 6. 双边全量 `go test ./...`（premise vs 分支）

两侧均 detached 后台跑并轮询日志；同版本 Go 1.27.4 / 同一 module cache。

- premise blob `30bf976ad5fa5878caed8dd46c0ebbf64e5d83e8`，分支 blob `ad8ec6fac12f4ee53395fdddbec21c7cfe68f7b4`。
- 第 1 轮：premise **rc=0**（日志无 `FAIL`）；分支 **rc=1**（含 1 个 package 失败）。失败集对称差原文（branch-only）：

```
--- FAIL: TestDestroyEscapedSkipsLiveSession
FAIL	github.com/stickland1101/bridge/internal/server	28.333s
```

- 第 2 轮（显式 rc 捕获）：premise **rc=0**，分支 **rc=0**；两侧失败集均为空，对称差为空。

### 红项分类与 flake 证伪

- 分类：`TestDestroyEscapedSkipsLiveSession` 是 **test-failure**（断言 `destroy_test.go:238: 应恰有 1 个逃逸进程，实际 []`），**不是 script-error**（无编译/依赖/命令缺失/脚本错误），位于 `internal/server`，与 relay 租约改动无代码路径重叠。
- Flake 证伪（同 blob 重跑，未改任何代码/断言）：

```
blob=ad8ec6fac12f4ee53395fdddbec21c7cfe68f7b4   # 分支
branch rerun 1 rc=0 ok
branch rerun 2 rc=0 ok
branch rerun 3 rc=0 ok
branch rerun 4（首次抽样）rc=1 --- FAIL: TestDestroyEscapedSkipsLiveSession
    destroy_test.go:238: 应恰有 1 个逃逸进程，实际 []
branch rerun 5 rc=0 ok

blob=30bf976ad5fa5878caed8dd46c0ebbf64e5d83e8   # premise
premise rerun 1 rc=1 --- FAIL: TestDestroyEscapedSkipsLiveSession
premise rerun 2 rc=0 ok
premise rerun 3 rc=0 ok
```

同一 blob 上同测试 pass/fail 交替，且 premise 亦可复现失败，证明第 1 轮 branch-only 失败为既有 flake，不是本次修复引入。未对该测试做 sleep/retry/Skip 或放宽断言。

## 7. 残余风险与未做事项

- `starting` 被纳入注册活跃态后，魔搭 serving 在控制器仍未观测到 `platform=running` 时即可注册；这是本修复的目标语义，但依赖控制器最终签发并按时刷新/过期租约。若控制器长期停在 `starting` 且不再续期，`expires_at` 仍会在到期后关闭注册窗口。
- 本次只放宽注册时的 `leaseActive`；调度/健康探针若另行读取 `status`，其行为未改，需由控制器状态机演进保证一致性。
- HMAC token（`auth.Verify`）、精确 lease id、按 name 绑定文件/旧语义 backend+id 与过期判断均未改；`draining/lost/stopped` 仍拒绝。
- Gate0 首次 `ls-remote` rc=128 的处置：仅使用任务给定凭据源与允许的 `~/.git-credentials` 落点 + store helper，未猎取其他凭据；最终 rc=0 后才 clone。
- 派发后端标注为 pi-remote；实际落点为 `/work/bridge/ms-lease-starting`（pi 执行器）。控制面 Go 存在但 workspace sync SSH 超时，故本机安装 Go 1.27.4 做验证；两侧结果均以该版本取得。
- 未合 main、未部署；分支所有检查点已 push，远端分支 `fix/ms-lease-starting-register-20261209`。

MS-LEASE-STARTING-REGISTER-DONE
