# Bridge beta 批合报告（MERGE-BRIDGE-BETA4-0900-DONE）

- lane_id: lane-mergebridge40900
- 目标分支: beta
- marker: MERGE-BRIDGE-BETA4-0900-DONE
- 基线 beta: 86a7669d985dc0d249612ce12863545ff44f8296
- 隔离目录: /tmp/lane-mergebridge40900/repo-lane-mergebridge40900
- 临时目录: /tmp/lane-mergebridge40900

## Gate0

- hostname: b0db41505d11（12 位 hex，未单独作为沙箱证明）
- 正面核验: `/work` 存在；目标仓 `stickland1101/bridge` 通过 capability 凭据 URL `ls-remote` 可达
- 磁盘预检: `df -h /work /tmp` 可用约 106G（>=20G）
- 使用 capability 凭据（credential helper）clone 到隔离目录，未匿名克隆私仓

## 分支核查与合并

1. `fix/capability-grant-self-20261215` @ `9afd6b36df8aa6d05066dba693a940ce884402c2`
   - 合并前 `git merge-base --is-ancestor` = ALREADY_MERGED（已在 beta 祖先中，跳过）
2. `fix/cred-lease-renew-too-soon-20261215` @ `5293b68622136219b7bcf7eea564d4a31507b7cc`
   - 合并前 `git merge-base --is-ancestor` = ALREADY_MERGED（已在 beta 祖先中，跳过）
3. `fix/lane-notify-migration-verify-20261216` @ `20ebd0621eaebb92210dc078fa3d477afa615a95`（与指定 @20ebd06 一致）
   - 合并前 NOT_MERGED
   - 合并时三文件冲突：`deploy/docker/README.control-compose.md`、`deploy/docker/compose.control.yml`、`docs/lane-notify-inbox.md`
   - 按“冲突支跳过报告不强解”策略执行 `git merge --abort`，未合入、未修改冲突文件、分支新增测试/报告未合入
4. `fix/bridge-long-tmpdir-20261216` @ `e15376f2bd5d6bd9bf7c5499bb79e878e023513c`
   - 合并前 `git merge-base --is-ancestor` = ALREADY_MERGED（已在 beta 祖先中，跳过）

## 验收与回测

环境：go1.27.5 linux/amd64；GOCACHE/GOMODCACHE/GOPATH/GOTMPDIR/HOME/TMPDIR 均在 `/tmp/lane-mergebridge40900` 内。

### go build / vet

```bash
go build ./...
go vet ./...
```

结果：

```text
BUILD_EXIT=0
VET_EXIT=0
```

### Go 全量包测试

```bash
go test -count=1 -timeout=600s ./...
```

结果（`GO_TEST_EXIT=0`，全部包 PASS，无 FAIL/panic）：

```text
ok  	github.com/stickland1101/bridge/cmd/a2a-server	0.297s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	88.621s
ok  	github.com/stickland1101/bridge/cmd/bridge	26.060s
ok  	github.com/stickland1101/bridge/cmd/cred-key	16.697s
ok  	github.com/stickland1101/bridge/cmd/cred-lease	0.137s
ok  	github.com/stickland1101/bridge/cmd/wscheck	0.086s
ok  	github.com/stickland1101/bridge/internal/credbroker	117.115s
ok  	github.com/stickland1101/bridge/internal/dash	11.565s
ok  	github.com/stickland1101/bridge/internal/server	34.176s
ok  	github.com/stickland1101/bridge/test/a2a	16.481s
（其余全部包同样 ok；无测试文件的 cmd 标记为 [no test files]）
```

### Python 相关测试

```bash
python3 deploy/test_lane_notify_inbox.py
python3 deploy/test_mcp_relay_override_persist.py
python3 deploy/test_codeg_mcp_workspace_socket.py
python3 deploy/test_codeg_mcp_relay_filter.py
python3 deploy/test_codeg_mcp_relay_conn_limit.py
```

结果（均 `PY_EXIT=0`）：

```text
test_lane_notify_inbox.py: Ran 14 tests ... OK
test_mcp_relay_override_persist.py: Ran 17 tests ... OK
test_codeg_mcp_workspace_socket.py: Ran 22 tests ... OK
test_codeg_mcp_relay_filter.py: PASS ... FAILS: []
test_codeg_mcp_relay_conn_limit.py: Ran 15 tests ... OK
```

## 推送与源分支清理

- 报告生成前复核 `ls-remote origin refs/heads/beta`：仍为 `86a7669d985dc0d249612ce12863545ff44f8296`（未移动）
- push 前再次 `ls-remote` 复核 beta 头；未移动时只向 beta 执行一次 push（未推 main，未部署、未重启、未改生产配置）
- push 后 `ls-remote` 核验 beta 新头（见结算消息）
- push 后尝试删除已合源分支（403 记录不阻塞；仅已祖先/已合入分支，冲突未合入分支不删，main/beta 不删除）：
  - `fix/capability-grant-self-20261215`
  - `fix/cred-lease-renew-too-soon-20261215`
  - `fix/bridge-long-tmpdir-20261216`
  - `fix/lane-notify-migration-verify-20261216` 未合入，不删除

## 新问题

- `fix/lane-notify-migration-verify-20261216` @ `20ebd0621eaebb92210dc078fa3d477afa615a95` 与 beta `86a7669d` 在 `deploy/docker/README.control-compose.md`、`deploy/docker/compose.control.yml`、`docs/lane-notify-inbox.md` 三个文件冲突，已按策略 `git merge --abort` 跳过（未强解、未合入），需该分支 rebase 最新 beta 后单独重提。
- 其余无。
