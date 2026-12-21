# Bridge beta 批合报告（MERGE-BRIDGE-BETA2-0848-DONE）

- lane_id: lane-mergebridge20848
- 目标分支: beta
- marker: MERGE-BRIDGE-BETA2-0848-DONE
- 基线 beta: 3b6d51cde1eab1f1cc9f6db207b4742c554cdcca
- 隔离目录: /work/bridge/lane-mergebridge20848
- 临时目录: /tmp/lane-mergebridge20848

## Gate0

- hostname: 50b59640e6f6（12 位 hex，未单独作为沙箱证明）
- 正面核验: `/work` 存在；目标仓 `stickland1101/bridge` 通过 capability 凭据 URL `ls-remote` 可达
- 磁盘预检: `df -h /work /tmp` 可用约 104G（>=20G）
- 使用 capability 凭据 clone 到隔离目录，未匿名克隆私仓

## 分支核查与合并

1. `fix/keeper-snapshot-integration-20261216` @ `2bdbe46742b6943505876688a219358b0a8ff9f7`
   - 合并前 `git merge-base --is-ancestor` = NOT_MERGED
   - 合并成功: merge commit `c001acb`（无冲突）
2. `fix/bridge-lane-queue-mvp-20261216` @ `2e8a0afeb2181d974b66945756ebe3d320d19f86`
   - 合并前 `git merge-base --is-ancestor` = ALREADY_MERGED（已在 beta 祖先中，跳过）
3. `fix/disk-memory-governance-20261216` @ `04be93433b2736703f77b2c0b22f14a1aff48c1a`
   - 合并前 NOT_MERGED
   - 合并时 `Makefile` 冲突（HEAD 的 `test-mcp-relay-override` 与分支的 `test-provider-status-retention test-disk-memory-governance`）
   - 按“冲突支跳过不强解”策略执行 `git merge --abort`，未合入、未修改冲突文件
4. `fix/container-memory-impl-20261216` @ `149ed6d2e4631b73b3775fc3a0385f4bf7c64e25`
   - 合并前 NOT_MERGED
   - 合并成功: merge commit `42cb0b2`（无冲突）

## 验收与回测

环境：go1.27.5 linux/amd64；GOROOT 复用只读工具链，GOCACHE/GOMODCACHE/GOTMPDIR/HOME/TMPDIR 均在 `/tmp/lane-mergebridge20848` 内。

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

### Go 相关包测试

```bash
go test -count=1 -timeout=300s \
  ./internal/keepersnap ./internal/memtune ./internal/relay ./internal/dash \
  ./cmd/bridge ./cmd/acp-remote ./cmd/a2a-server ./cmd/cred-broker
```

结果（`TEST_EXIT=0`，全部 PASS）：

```text
ok  	github.com/stickland1101/bridge/internal/keepersnap	0.008s
ok  	github.com/stickland1101/bridge/internal/memtune	0.003s
ok  	github.com/stickland1101/bridge/internal/relay	1.855s
ok  	github.com/stickland1101/bridge/internal/dash	9.322s
ok  	github.com/stickland1101/bridge/cmd/bridge	25.063s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	81.679s
ok  	github.com/stickland1101/bridge/cmd/a2a-server	0.066s
?   	github.com/stickland1101/bridge/cmd/cred-broker	[no test files]
```

### Python 与脚本语法测试

```bash
python3 deploy/test_codeg_mcp_relay_memtune.py
python3 deploy/test_codeg_mcp_relay_conn_limit.py
for f in deploy/dash-keepalive.sh deploy/dash-tasks-keepalive.sh \
         deploy/docker/entrypoint-dash-tasks.sh deploy/docker/run-control-docker.sh; do bash -n "$f"; done
```

结果：

```text
test_codeg_mcp_relay_memtune.py: Ran 4 tests ... OK (PY_MEMTUNE_EXIT=0)
test_codeg_mcp_relay_conn_limit.py: Ran 15 tests ... OK (PY_CONNLIMIT_EXIT=0)
bash -n: 全部通过 (SYNTAX_DONE)
```

## 推送与源分支清理

- push 前复核 `ls-remote origin refs/heads/beta`：仍为 `3b6d51cde1eab1f1cc9f6db207b4742c554cdcca`（未移动）
- 只向 beta 执行一次 push（未推 main，未部署、未重启、未改生产配置）
- push 后 `ls-remote` 核验 beta 新头（见结算消息）
- 已合源分支删除尝试与结果（403 不阻塞）：
  - `fix/keeper-snapshot-integration-20261216`
  - `fix/bridge-lane-queue-mvp-20261216`
  - `fix/container-memory-impl-20261216`
  - `fix/disk-memory-governance-20261216` 未合入，不删除
  - main/beta 不删除

## 新问题

- `fix/disk-memory-governance-20261216` 与 beta 在 `Makefile` 冲突，已按策略跳过（未强解、未合入），需后续 rebase/更新该分支后单独重提。
- 其余无。
