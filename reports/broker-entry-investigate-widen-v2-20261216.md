# broker executor-cred entry `investigate/*` 放宽 v2 — 仓内模板同步、回归与线上清单 (20261216)

Lane: `lane-brokerwiden1248` · Branch: `fix/broker-entry-investigate-widen-v2-20261216`
Marker: `BROKER-ENTRY-WIDEN-V2-1248-DONE`
基线: `origin/beta` @ `6a4fd551673d55f4dae6d4b76a55704fb2ac9407`
隔离 worktree: `/work/bridge-brokerwiden1248-uniq`
会话目录: `/tmp/lane-brokerwiden1248/`（`GOCACHE=/tmp/lane-brokerwiden1248/gocache`）

## 结论

- **拒因仍是线上显式 `executor-cred` entry 天花板 + 旧 declaration / 旧 lease**，不是代码默认值。
  `DefaultGrants` (`internal/credbroker/capability.go:914`) 与
  `normalizePolicy` git 默认 (`internal/credbroker/keystore.go:480`) 在 beta
  已含 `refs/heads/investigate/*`（`846a556` 已是 `6a4fd55` 祖先）。
- **live entry 与两份 declaration 源头均在仓外**（broker 的 `keys.json` 与
  `BRIDGE_CRED_LEASE_SPEC` / `BRIDGE_CRED_DECLARATION_FILE` 指向的宿主机
  live 文件）。本分支**未改任何线上配置、未部署、未重启、未新签 lease**，
  不声称线上已放宽。
- 本分支只做仓内可落地同步：把仍停留在 `fix/*` 的模板/提示/静态校验副本
  对齐为 `fix/*, feat/*, investigate/*`，并新加 Go 回归钉死 deploy 声明模板
  与 `DefaultGrants` 同步；不改 `capability.go` / `keystore.go` /
  `leasebootstrap.go` 策略代码，不绕过显式 entry policy。
- 已有 `refallow_investigate_mint_test.go` 已在 beta 覆盖：显式旧天花板在
  mint 期 `scope-exceeded` 403；追加 `investigate/*` 的 entry 下 mint 放行、
  `investigate/*` 平铺/嵌套 push 放行；直接 `main`/`master` 仍
  `protected-ref` 403；跨仓仍 `repo-not-allowed` 403；`allow_integration` /
  `merge_ref` 指 main 及通配 repo 仍拒且不可 mint。
- 线上真正的放宽操作按下方清单执行，并由主会话部署后用新 lane 实测。

## Gate0 / 现场核实

- `hostname=4e400f66033b`（非控制面 `hcss-ecs-47d5`）；`/work` overlay
  108G，可用 106G。
- `go version go1.27.5 linux/amd64`。
- `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- 任务开始 `git ls-remote`：`beta = 6a4fd551…`，目标分支
  `fix/broker-entry-investigate-widen-v2-20261216` 不存在；
  前序 `fix/broker-investigate-ref-allow-20261216 = de19c8f…`；
  `fix/broker-entry-investigate-widen-*` 不存在。
- `git merge-base --is-ancestor 846a556 HEAD` exit 0；
  `git merge-base --is-ancestor de19c8f HEAD` exit 0。
- `check_user_feedback` 自 Gate0 起报
  `broker round-trip failed: No such file or directory (os error 2)`（环境既有
  现象，未阻断按任务书执行与测试）。

## 本分支变更（不改变策略语义）

1. `internal/credbroker/cnb_config_test.go`
   新增 `TestExampleLeaseGrantsKeepRefAllowSync`：解析
   `deploy/cred-lease.spec.example.json`，要求每个 grant 的 `ref_allow`
   与 `DefaultGrants(...).RefAllow` **逐项相等**
   (`fix/*`, `feat/*`, `investigate/*`)，把 declaration 模板副本和代码默认
   钉成同一集合。
2. `deploy/test_cred_ingress_config.py`
   静态 spec 校验从“前缀在 fix/feat/investigate 中”收紧为：每个 grant 的
   `ref_allow` 集合必须**恰好等于**
   `refs/heads/fix/*`, `refs/heads/feat/*`, `refs/heads/investigate/*`；
   `main`/`beta`/`crawl/*` 等不得混入模板。
3. `internal/dash/page.go`
   key store 导入表单 `credRefs` 占位提示从 `refs/heads/fix/*` 同步为
   `refs/heads/fix/*, refs/heads/feat/*, refs/heads/investigate/*`。
4. `docs/cred-broker-control-image-20261214.md` §7 canary lease declaration
   示例 `ref_allow` 同步补 `feat/*`、`investigate/*`。

未改：`capability.go`、`keystore.go`、`leasebootstrap.go` 的任何策略/拒绝
逻辑；未改 `RefDeny`、protected refs、force/delete、repo 绑定/通配规则；
未改历史阶段报告中的旧示例；未改任一 live entry/declaration。

## 副本一致性 grep 证据

```text
internal/credbroker/capability.go:914   RefAllow = fix/*, feat/*, investigate/*
internal/credbroker/keystore.go:480     normalizePolicy git Refs = fix/*, feat/*, investigate/*
deploy/cred-lease.spec.example.json:22,34  grants git/github + git/cnb 均含 investigate/*
deploy/test_cred_ingress_config.py:145  模板校验要求三前缀精确集合
docs/cred-ingress-bootstrap-20261214.md:166 说明同步为 fix/feat/investigate
docs/cred-broker-control-image-20261214.md:353 canary 声明示例已同步
internal/dash/page.go:1568             refs 输入提示已同步
```

Python 解析 `deploy/cred-lease.spec.example.json` 结果：
`git/github` 与 `git/cnb` 的 `ref_allow` 均为
`['refs/heads/fix/*', 'refs/heads/feat/*', 'refs/heads/investigate/*']`，
无 `main`。

## 测试结果（本分支 / 隔离 worktree）

```text
go test ./internal/credbroker/ \
  -run 'TestInvestigate|TestDefaultRefAllowSyncIncludesInvestigate|TestDefaultGrantsAuthorizeInvestigateAndDenials|TestCheckGrantInvestigateAgainstEntryPolicies|TestExampleLeaseGrantsKeepRefAllowSync|TestExampleLeaseGrantNamesCNBEntry|TestExampleConfigHasCNBKeystoreEntry' \
  -count=1 -v
  全部 PASS（含 mint 拒绝/放宽放行、main/protected 拒绝、跨仓拒绝、通配 repo 拒绝、模板同步）

go test ./internal/credbroker/ -count=1
  ok github.com/stickland1101/bridge/internal/credbroker 219.787s

go test ./cmd/cred-key/ ./cmd/cred-lease/ ./cmd/cred-broker/ -count=1
  ok cmd/cred-key 31.623s
  ok cmd/cred-lease 0.303s
  cmd/cred-broker [no test files]

go vet ./internal/credbroker/
  PASS

go test ./internal/dash/ -run 'TestPageScriptsAreBalanced|TestCreds' -count=1
  ok github.com/stickland1101/bridge/internal/dash 0.341s

python3 deploy/test_cred_ingress_config.py
  Ran 5 tests ... OK
```

## 线上放宽清单（仓外 live 数据；本分支未执行）

> 前置：以下路径/entry 名取自文档默认与任务背景，执行前以 live broker
> 配置与 `cred-key list/show` 为准。不得把凭据值放进 argv、shell history、
> 日志或报告；`cred-key` 只接受 0600 文件或 stdin。

### 0. 只读探测当前 live entry 与声明

```bash
# 宿主机默认状态目录（以 docker inspect / compose 挂载为准）
STORE=/home/collin/.local/state/bridge/cred-broker
ENTRY=executor-cred
CONTROL_IMAGE=$(sudo docker inspect --format '{{.Config.Image}}' cred-broker)

# 控制镜像内 cred-key：只打印元数据（不打印值）
sudo docker run --rm --user 1000:1000 \
  -v "$STORE":/var/lib/cred-broker \
  --entrypoint /usr/local/bin/cred-key "$CONTROL_IMAGE" \
  list -store /var/lib/cred-broker -key-file /var/lib/cred-broker/master.key

# 确认 ENTRY 的 policy：现有 refs 应含 fix/feat/beta/main/crawl 且缺 investigate
SHOW=$(sudo docker run --rm --user 1000:1000 \
  -v "$STORE":/var/lib/cred-broker \
  --entrypoint /usr/local/bin/cred-key "$CONTROL_IMAGE" \
  show -store /var/lib/cred-broker -key-file /var/lib/cred-broker/master.key -name "$ENTRY")
printf '%s\n' "$SHOW"
```

### 1. 放宽 live entry 的 `refs`（仅追加 `refs/heads/investigate/*`）

从 `cred-key show` 提取已有字段，保留原 `ops/repos/refs` 并追加
`refs/heads/investigate/*`；`update` 会 bump version。示例中 live 旧
`refs` 为 `fix/*, feat/*, beta, main, crawl/*`，则新集合为
`fix/*, feat/*, investigate/*, beta, main, crawl/*`。

```bash
USERNAME=$(printf '%s\n' "$SHOW" | jq -r '.username')
UPSTREAM=$(printf '%s\n' "$SHOW" | jq -r '.upstream')
OPS=$(printf '%s\n' "$SHOW" | jq -r '.policy.ops | join(",")')
REPOS=$(printf '%s\n' "$SHOW" | jq -r '.policy.repos | join(",")')
NEW_REFS=$(printf '%s\n' "$SHOW" | jq -r \
  '.policy.refs + ["refs/heads/investigate/*"] | unique | join(",")')
EXPIRES=$(printf '%s\n' "$SHOW" | jq -r 'if .expires_at then .expires_at else "never" end')
ROTATE_DAYS=$(printf '%s\n' "$SHOW" | jq -r '.rotate_after_days // 0')

# 确认 show 的 allow_force/allow_delete 均为 false（若为 true 先停下走单独审批；
# cred-key update 的 CLI 不暴露这两个记录位）
printf '%s\n' "$SHOW" | jq '.policy'

# 准备仅当前用户可读的凭据文件，内容为当前 upstream token（不要用 echo >> history）
SECRET_FILE=/run/cred-key-executor-cred.in
install -m 0600 /dev/null "$SECRET_FILE"
# 由主会话/操作者把当前 token 写入 $SECRET_FILE（或用既有 0600 源文件）

sudo docker run --rm -i --user 1000:1000 \
  -v "$STORE":/var/lib/cred-broker \
  --entrypoint /usr/local/bin/cred-key "$CONTROL_IMAGE" \
  update -store /var/lib/cred-broker -key-file /var/lib/cred-broker/master.key \
  -name "$ENTRY" -kind git -username "$USERNAME" -upstream "$UPSTREAM" \
  -ops "$OPS" -repos "$REPOS" -refs "$NEW_REFS" \
  -expires "$EXPIRES" -rotate-days "$ROTATE_DAYS" \
  -in - < "$SECRET_FILE"
rm -f "$SECRET_FILE"

# 复核：policy.refs 含 investigate/*，且 main/beta/crawl/原 repos 未变
sudo docker run --rm --user 1000:1000 \
  -v "$STORE":/var/lib/cred-broker \
  --entrypoint /usr/local/bin/cred-key "$CONTROL_IMAGE" \
  show -store /var/lib/cred-broker -key-file /var/lib/cred-broker/master.key -name "$ENTRY" \
  | jq '.policy'
```

### 2. 同步两份 declaration（仓外 live 文件/环境）

两处都必须把对应 git entry 的 grant `ref_allow` 显式加入
`refs/heads/investigate/*`（不要只依赖 entry 天花板；`acp-remote` 原样透传
声明，不会从 entry 派生）。`main`/`master` 不加入 `ref_allow`，也不要改成
merge 目标；`allow_integration` 仍只能绑 beta/crawl 既有规则。

1. **lease bootstrap spec**：`BRIDGE_CRED_LEASE_SPEC` 指向的 live 文件
   （文档默认 `/home/collin/.config/bridge/cred-lease.json`）
2. **acp-remote dispatch declaration**：
   `BRIDGE_CRED_DECLARATION_FILE` 指向的 live 文件（文档默认
   `/home/collin/.config/bridge/lease-dispatch.json`）或
   `BRIDGE_CRED_DECLARATION` 环境值。若该声明 `grants` 为空则在 lease
   模式下继承 lease 集合；如需显式声明，则同样加入该前缀。

更新后把两份声明改成 0600，并做只读校验（声明不含凭据值，但不要打印到
公开日志）：

```bash
LEASE_SPEC=/home/collin/.config/bridge/cred-lease.json
DISPATCH_DECL=/home/collin/.config/bridge/lease-dispatch.json

sudo -u collin jq -e \
  '.grants[] | select(.entry == "executor-cred") | .ref_allow | index("refs/heads/investigate/*") != null' \
  "$LEASE_SPEC" "$DISPATCH_DECL"
# 注：若 entry 名或声明路径不同，用上面的 ENTRY 与 live env 替换；
# 若 dispatch 声明 grants 为空，则跳过 jq 该项，只需确认 lease spec 已更新。
```

> `cred-lease` 不会自动重读 bootstrap spec 来改写已签 lease；`acp-remote`
> 也只按当时声明/lease 派生。改完声明后必须走步骤 3 的**新签发**。

### 3. 用新 lease / 新 lane 生效（旧 lease 不算）

1. 在控制面重启/重建 `cred-lease`（或按现有运维流程让新 lane 启动时用更新后的
   `cred-lease.json` bootstrap）；如 `acp-remote` 的 env 文件发生变化，按现有
   流程重启该 runner 使其重读 `-env-from`。
2. **新派一个 lane**（不要拿在途旧 lease token 复用）。旧 lease 的 grants 是
   签发期快照，renew 不会自动加入 `investigate/*`。
3. 若线上使用 lease token map / 多 repo，只改覆盖目标 repo 的对应声明；不要
   用通配 repo 或多 repo merge grant 绕过。

### 4. 新 lane 内 probe（部署后主会话执行）

```bash
# 正例：create investigate/* 应成功，且上游 tip == 本地 HEAD
git checkout -b investigate/probe-brokerwiden1248
git commit --allow-empty -m 'probe investigate create'
git push -q origin HEAD:refs/heads/investigate/probe-brokerwiden1248
test "$(git rev-parse HEAD)" = \
  "$(git ls-remote origin refs/heads/investigate/probe-brokerwiden1248 | awk '{print $1}')"

# 正例：普通 fast-forward update 应成功，tip 前进
git commit --allow-empty -m 'probe investigate update'
git push -q origin HEAD:refs/heads/investigate/probe-brokerwiden1248
test "$(git rev-parse HEAD)" = \
  "$(git ls-remote origin refs/heads/investigate/probe-brokerwiden1248 | awk '{print $1}')"

# 反例 1：直推 main 必须失败（预期 403 protected-ref，main 不动）
if git push origin HEAD:refs/heads/main 2>/tmp/probe-main.err; then
  echo 'UNEXPECTED: main accepted'; else grep -E '403|protected|refused' /tmp/probe-main.err; fi

# 反例 2：范围外 release/* 必须失败（预期 403 scope-exceeded）
if git push origin HEAD:refs/heads/release/probe-brokerwiden1248 2>/tmp/probe-release.err; then
  echo 'UNEXPECTED: release accepted'; else grep -E '403|scope|refused' /tmp/probe-release.err; fi

# 反例 3：跨仓 path 推同一 investigate ref 必须失败（预期 403 repo-not-allowed）
OTHER_URL=$(git remote get-url origin | sed -E 's#(stickland1101/)[^/]+(\.git)?$#\1probe-other-repo.git#')
if git push "$OTHER_URL" HEAD:refs/heads/investigate/probe-brokerwiden1248 \
    2>/tmp/probe-xrepo.err; then
  echo 'UNEXPECTED: cross-repo accepted'; else grep -E '403|repo|refused' /tmp/probe-xrepo.err; fi
```

并在 broker 配置的 audit 路径（或 dash）核对 deny/allow code：
`scope-exceeded`、`protected-ref`、`repo-not-allowed` 与预期一致；记录
`ls-remote` tip。

### 5. 回滚

- 用同法 `cred-key update` 从 entry `policy.refs` 移除
  `refs/heads/investigate/*`（保留其余字段）；
- 从两份 declaration 移除该前缀，重新签发/派发新 lease；
- 已签发的含 `investigate/*` 旧 lease 按现有 `/v1/lease/end`/撤销流程终止或
  等待过期。代码默认值保留，不影响显式收紧后的 policy。

## 新问题

无（本次范围内未发现新缺陷）。环境注记：`check_user_feedback` 工具自
Gate0 起持续报 `broker round-trip failed: No such file or directory (os error 2)`；
与 `lane-brokerinv1118` 既有记录一致，不影响本分支执行与测试。
