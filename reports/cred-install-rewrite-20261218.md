# cred install/refresh 无 BRIDGE_CRED_URL 仍安装 broker insteadOf rewrite（2026-12-18）

- 分支：`fix/cred-install-rewrite-20261218`
- 基线：`main` @ `0fbf895f38fb312b5a09cb082ab3d2c979f5c72b`
- 代码提交：`2d66905`（`fix(cred): install broker insteadOf rewrite without BRIDGE_CRED_URL`）
- 隔离工作区：`/work/bridge-lane-rewrite2-7fcda404`；会话私有 HOME/产物：`/tmp/lane-rewrite2-7fcda404/`
- 结论标记：`CRED-INSTALL-REWRITE-DONE`

## 1. 根因

`bridge cred install` 与 `bridge cred refresh-lane` 的条件安装都以 `BRIDGE_CRED_URL` 是否非空为开关：

- `internal/credtools/install.go:185` 旧逻辑：`brokerURL` 为空时跳过 `InstallCredentialHelperRewrite` 与 `InstallBrokerRemoteRewrite`。
- `internal/credgate/gate.go:432` 旧 `localBrokerURL` 在无 `BrokerURL`、无 env 文件 URL 时返回 `""`；`refreshLeaseLocked` 的旧逻辑仅在 `brokerURL != ""` 时写 rewrite。

因此 clean HOME（`HOME=/tmp` 形态、无 `BRIDGE_CRED_URL`）下虽然装了 shim 且 `credential.helper` 可能可用，但 `url.<broker>/v1/git/git/github/.insteadOf` 自动注入缺失，GitHub 克隆/推送绕过 broker；这与 canary `0fbf895` bridge 路 `insteadof_auto FAIL` 的实证一致。

## 2. 修复

1. `internal/credtools/githelper.go:74-88`：新增 canonical `DefaultBrokerURL = https://code.stickland.top/v1/cred`（非凭据、共享基础设施地址），新增 `EffectiveBrokerURL(raw)`：仅空值回退默认，显式非法值保持原样以继续 fail-closed。
2. `internal/credtools/install.go:185-210`：`RunInstall` 始终用 effective broker URL 校验，并始终执行 helper 与 `InstallBrokerRemoteRewrite`（不再以 env 为空跳过）。
3. `internal/credgate/gate.go:428-444`：`localBrokerURL` 无配置时回退 canonical 默认；`gate.go:618-623`、`670-700`：`refreshLeaseLocked` 始终解析 effective broker URL、无条件执行 rewrite，并设置 `GitRemoteRewriteOK` 与 `GitRewriteProof`。
4. `internal/credtools/doctor.go:472-500`：`broker-remote` 检查使用同一 effective broker URL，无 env 时按 canonical 默认检查自动注入。
5. 测试契约更新：无 URL 旧“保持 gitconfig 不动/skip rewrite”断言改为断言 canonical 默认 rewrite 安装；新增无 URL install/refresh/doctor 覆盖；`TestRunDoctorExitCodes` 用 `GIT_CONFIG_GLOBAL=/dev/null` 隔离宿主真实 gitconfig，保持 capability-only 空环境失败判定。

## 3. 现网先失败验收（修复前，基线 `0fbf895`）

隔离构建基线二进制 `$SESS/bin/bridge-prefix`（go version -m: `vcs.revision=0fbf895f38fb...`），使用 session-private `HOME`（位于 `/tmp/lane-rewrite2-7fcda404/`）、`env -i` 完全移除 `BRIDGE_CRED_*`，`HOME=/tmp` 同形态、无 `BRIDGE_CRED_URL`。

```text
$ env -i HOME=$SESS/home-install PATH=$SESS/bin:/usr/local/bin:/usr/bin:/bin \
    $SESS/bin/bridge-prefix cred install -dir $SESS/bin-install
rc=0 stdout=installed .../cred-git-helper|installed .../cred-lease|CRED-INSTALL-OK ...
git config --global --get-all url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof
rc=1 values=[]
credential.helper values=[]
git ls-remote --get-url https://github.com/stickland1101/bridge.git
rc=0 url=https://github.com/stickland1101/bridge.git   # 未重写

$ env -i HOME=$SESS/home-refresh PATH=... \
    $SESS/bin/bridge-prefix cred refresh-lane -json -bridge-path ... -install-dir ... -staged-dir ...
rc=0
audit={"event":"","lease":"local","kind":"refresh","action":"refresh_lane","result":"ok",..., "gitconfig_scrubbed":1,"gitconfig_ok":true,..., "update_mode":"atomic_replace_no_restart",...}
# audit 无 git_remote_rewrite / git_remote_rewrite_ok / git_rewrite_proof
git config --global --get-all url...github/.insteadof -> rc=1 values=[]
git ls-remote --get-url ... -> https://github.com/stickland1101/bridge.git   # 未重写
```

先失败结论：`cred install` 与 `cred refresh-lane` 均 rc=0 但 `insteadOf` 缺失、helper 路径未被 Git global 配置记录、GitHub 远程未重写到 broker，复现 P0 缺陷。

## 4. 修复后验收（同形态无 `BRIDGE_CRED_URL` + `/tmp` 私有 HOME）

```text
$ env -i HOME=$SESS/home-install-post PATH=... $SESS/bin/bridge-fixed cred install -dir $SESS/bin-install-post
rc=0 stdout=installed .../cred-git-helper|installed .../cred-lease|CRED-INSTALL-OK ...
git config --global --get-all credential.helper -> rc=0 values=[!cred-git-helper]
git config --global --get-all url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof
rc=0 values=[https://github.com/, git@github.com:]
git ls-remote --get-url https://github.com/stickland1101/bridge.git
rc=0 url=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git  (match=YES)

$ env -i HOME=$SESS/home-install-post PATH=... $SESS/bin/bridge-fixed cred doctor -capability-only -no-broker
rc=0 stdout=... mode=bootstrap (ready=true)
  [ok] helpers     helper+lease present
  [ok] gitconfig   credential.helper = capability helper (required)
  [ok] broker-remote url.<broker>/v1/git/git/github/insteadOf -> https://github.com/ present (required)
  [ok] staged-pat / static-token-env / version

$ env -i HOME=$SESS/home-refresh-post PATH=... $SESS/bin/bridge-fixed cred refresh-lane -json ...
rc=0 audit={"event":"","lease":"local","kind":"refresh","action":"refresh_lane","result":"ok",..., "gitconfig_scrubbed":1,"gitconfig_ok":true,"git_remote_rewrite":1,"git_remote_rewrite_ok":true,"git_rewrite_proof":"sha256:b28cec2d4393cd9e686b32252dc7f9c55f1cec9b783caee9c02144f95e269ddd",...}
git config --global --get-all url...github/.insteadof -> rc=0 values=[https://github.com/, git@github.com:]
git ls-remote --get-url ... -> https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (match=YES)
```

## 5. 结算证明：调用方确实满足条件（文件:行）

- `internal/credtools/githelper.go:78`：canonical 默认 broker base 定义；`githelper.go:83-88`：空值才回退默认，显式非法值仍保留供 fail-closed 校验。
- `internal/credtools/install.go:185-210`：`RunInstall` 在入口处取 effective URL；非法才退出；之后必定调用 `InstallCredentialHelperRewrite` 与 `InstallBrokerRemoteRewrite`，不存在 `brokerURL != ""` 条件分支。
- `internal/credgate/gate.go:432-444`：`localBrokerURL` 在 `cfg.BrokerURL` 与 lane env file 均无 URL 时返回 `credtools.DefaultBrokerURL`（line 443）。
- `internal/credgate/gate.go:1018-1019`：`RefreshLocal` 调用 `localBrokerURL()` 并把结果传给 `refreshLeaseLocked`；因此 refresh 调用方始终传入非空有效 broker URL。
- `internal/credgate/gate.go:619`：`refreshLeaseLocked` 再次 `EffectiveBrokerURL(brokerURL)` 归一；`gate.go:675-688` 不再有 env 条件，直接对每个 git config path 调 `InstallBrokerRemoteRewrite` 并置 `GitRemoteRewriteOK`；`gate.go:697-699` 设置 `GitRewriteProof`。
- `internal/credgate/cli.go:14,45`：`RunRefreshLane` 调用 `g.RefreshLocal(ctx)`，是 `bridge cred refresh-lane` 的真实入口。
- `cmd/acp-remote/cred_refresh.go:161-164`：分发刷新 shell wrapper 在 broker 变量存在时导出 `BRIDGE_CRED_URL`，否则不导出，交由上述 canonical 默认路径；`cred_refresh.go:258-260`：证明校验要求 `GitConfigOK && GitRemoteRewriteOK && GitRemoteRewrite>0 && GitRewriteProof==proof`，否则 `gitremote_rewrite_unverified`。
- `internal/credtools/doctor.go:475-480`：doctor `broker-remote` 与安装/刷新使用同一个 effective URL，检查同一 `url.<broker>/v1/git/git/github/.insteadOf` key。

## 6. PASS_TO_PASS（四仓读/merge 形态）

定向命令与结果：

```text
go test ./internal/credbroker -run 'TestExactRepoFourRepoLeaseReadWriteE2E|TestDispatchMergeGrantIssueAndAuthorize|TestE2EDispatchMergeGrant|TestLeaseDerive' -count=1 -v
ok github.com/stickland1101/bridge/internal/credbroker 6.665s

  PASS TestDispatchMergeGrantIssueAndAuthorize 0.05s
  PASS TestE2EDispatchMergeGrant 2.27s          # beta 合并推送允许，main/force/删除拒绝
  PASS TestExactRepoFourRepoLeaseReadWriteE2E 3.72s  # bridge/colab-lab/one-agent/newapi 四仓 lease、child、读写、跨仓拒绝
  PASS TestLeaseDerive* (全部子项，含 MergeRepoBindingMustBeExactAndCovered)

go test ./cmd/acp-remote -run 'TestIssueDispatchFourReposBindTheirOwnLease|TestRepoFromRemoteURL|TestLeaseTokenFileForRepo|TestParseFolderRepoMap|TestIssueDispatchCrossRepoLeaseRejected' -count=1 -v
ok github.com/stickland1101/bridge/cmd/acp-remote 0.284s
  PASS TestIssueDispatchFourReposBindTheirOwnLease
  PASS TestIssueDispatchCrossRepoLeaseRejected
  PASS TestRepoFromRemoteURL / TestLeaseTokenFileForRepo / TestParseFolderRepoMap

./scripts/cred-canary-gate.sh
rc=0，3/3 PASS，verdict PASS：
  capability_on_helper_missing PASS (4045ms)
  capability_off_staged_release PASS (4390ms)
  empty_grants_no_silent_fallback PASS (7729ms)

## 7. 测试结果

```text
go test ./internal/credtools ./internal/credgate -count=1
ok github.com/stickland1101/bridge/internal/credtools 24.828s
ok github.com/stickland1101/bridge/internal/credgate   3.943s

go test ./cmd/acp-remote -count=1
ok github.com/stickland1101/bridge/cmd/acp-remote 91.577s

定向测试：internal/credtools 安装/doctor/broker-rewrite 全部 PASS；internal/credgate refresh/spawn 全部 PASS；
cmd/acp-remote 与凭证分发/刷新/仓库绑定相关测试全部 PASS。
```

## 8. 冒烟（真实二进制，非 unit/build/vet）

修改模块：`cmd/bridge`（CLI 入口）、`internal/credtools`（install/doctor/broker rewrite）、`internal/credgate`（refresh-lane 关键路径）。在隔离构建 `$SESS/bin/bridge-fixed` 后，以 `env -i`、无 `BRIDGE_CRED_URL`、私有 `HOME` 真跑三条关键命令：

1. `cmd/bridge` + `internal/credtools` 安装路径
   - 命令：`env -i HOME=$SESS/home-install-post PATH=$SESS/bin:/usr/local/bin:/usr/bin:/bin $SESS/bin/bridge-fixed cred install -dir $SESS/bin-install-post`
   - 原始结果（脱敏）：`rc=0`，stdout 含 `installed .../cred-git-helper`、`installed .../cred-lease`、`CRED-INSTALL-OK dir=... bridge=...`，stderr 为空；随后 `git config --global --get-all credential.helper` rc=0 值 `!cred-git-helper`，github `insteadOf` rc=0 值两项；`git ls-remote --get-url` 输出 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
2. `internal/credtools` doctor 路径
   - 命令：`env -i HOME=$SESS/home-install-post PATH=$SESS/bin-install-post:/usr/local/bin:/usr/bin:/bin $SESS/bin/bridge-fixed cred doctor -capability-only -no-broker`
   - 原始结果（脱敏）：`rc=0`，`mode=bootstrap (ready=true)`，`helpers`/`gitconfig`/`broker-remote`/`staged-pat`/`static-token-env`/`version` 均 `[ok]`。
3. `internal/credgate` refresh-lane 路径
   - 命令：`env -i HOME=$SESS/home-refresh-post PATH=$SESS/bin:/usr/local/bin:/usr/bin:/bin $SESS/bin/bridge-fixed cred refresh-lane -json -bridge-path $SESS/bin/bridge-fixed -install-dir $SESS/bin-refresh-post -staged-dir $SESS/staged-post`
   - 原始结果（脱敏）：`rc=0`，audit JSON 含 `"result":"ok"`、`"gitconfig_ok":true`、`"git_remote_rewrite":1`、`"git_remote_rewrite_ok":true`、`"git_rewrite_proof":"sha256:b28cec2d4393cd9e686b32252dc7f9c55f1cec9b783caee9c02144f95e269ddd"`；随后新 Git 进程展开 GitHub URL 命中 broker 前缀。

## 9. 新问题

1. **会话迁移丢失旧隔离工作区**（已立即 `lane_notify milestone`）：主机切换导致 `/work/bridge-lane-rewrite-5bec305c`、`/tmp/lane-rewrite-5bec305c` 不存在；迁移时旧分支无任何源码改动。影响：需重建隔离目录与构建，未重做已完成改动。建议：后续每步把工作区路径与进展落盘/推 checkpoint；本刀已在新主机 Gate0 正面核验（hostname `8ab61c2f3730`、`/work` checkout 有效、磁盘约 106G 余量）后完成。
2. **非本刀范围测试观察**（已 `lane_notify milestone`）：全包 `go test ./cmd/bridge` 中 `TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable`（dir-permission/default-file/default-parent 三子项）失败，报 `sh: cannot open .../entrypoint-relay.sh: Permission denied`；该失败位于 relay 权限夹具，与本次仅改 cred 路径无关，且真实 `bridge cred install/doctor/refresh-lane` 冒烟均 rc=0。建议由 relay/环境测试单独排查权限夹具。
3. 全量 `go test ./internal/credbroker -count=1` 在 2 核多 lane 竞争下 300s 工具超时未完成；本刀已跑完四仓 exact E2E、merge grant、lease derive 等定向 PASS_TO_PASS 全部通过。未部署，未做部署后回测。

## 10. 交付核头

- 工作分支：`fix/cred-install-rewrite-20261218`（未 push main/beta，未合并、未部署）
- 报告提交前代码头：`2d66905eb604c0838a6b3c9b6fd0a437e60ccbf0`
- 最终推送后以 `git ls-remote origin refs/heads/fix/cred-install-rewrite-20261218` 核头（见结算消息）

CRED-INSTALL-REWRITE-DONE
