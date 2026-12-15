# bridge beta 9cb3104 提升就绪核查（BRIDGE-BETA-READY-1146-DONE）

- lane: `bridge-beta-ready-1146`
- 分支: `investigate/bridge-beta-ready-9cb3104-20261215`（从 `beta=9cb3104` 开出，只写本报告）
- 标记: `BRIDGE-BETA-READY-1146-DONE`
- 目标: 为 supervisor 将 `beta -> main` 提升做只读就绪核查（`cred-broker` 优先）
- 结论: **READY**（`main=49b66bb` 是 `beta=9cb3104` 的祖先，可快进提升；canary gate、cred 三包测试、`go build ./...` 全通过）
- 边界: 未合 `beta/main`、未部署、未删分支、未读取/回显任何凭据值；仅推本报告分支。

## 0. Gate0 证据（全部通过后才写入隔离目录）

| 条件 | 实测 |
|---|---|
| 租约主机（非 `hcss-ecs-47d5`）且 `/work` 存在 | `hostname=55a79afdfda1`（非 `hcss-ecs-47d5`）；`/work` 存在且可写。未仅凭 12 位 hex 主机名判定：同时核验 `/work`、隔离目录可建、staged 凭据可读写远端 ref |
| staged 凭据 `git ls-remote` 可读 bridge `beta`/`main` | 成功，未输出凭据值；`refs/heads/beta=9cb310473c41b60102b9423924cde16ff4ac36e3`、`refs/heads/main=49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640` |
| 隔离目录可建 | `/work/bridge-beta-ready-1146`（独立 `git init` + 显式 refspec fetch，未复用其他 lane 仓库） |
| 临时文件只写 `/tmp/lane-bridge-beta-ready-1146/` | 是：fetch/测试日志、`HOME`、`TMPDIR`、`GOCACHE`、`GOMODCACHE`、`GOPATH`、`GOTMPDIR` 全部位于该目录 |
| `df` 余量 >= 20G | `/`（overlay，承载 `/work`）可用 **98G** |

取仓方式：`git init` 后显式 refspec fetch `refs/heads/beta:refs/remotes/origin/beta` 与
`refs/heads/main:refs/remotes/origin/main`（`--filter=tree:0 --no-tags`；未使用 `--no-filter` / `--unshallow`，
未做懒取回全量文件比对；祖先/清单仅查提交图）。检出 `origin/beta` 后再开本报告分支。

### 核查窗口内远端 ref 复核

- 核查开始：`beta=9cb310473c41b60102b9423924cde16ff4ac36e3`、`main=49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`
- 报告推送前再次 `git ls-remote`：`beta` 与 `main` **均未前进**，实际核查头即 `beta=9cb310473c41b60102b9423924cde16ff4ac36e3`、`main=49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`。

## 1. 祖先判定

- 命令：`git merge-base --is-ancestor origin/main origin/beta` → 退出码 `0`，**YES：`main` 是 `beta` 的祖先**。
- `git merge-base origin/main origin/beta` = `49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`（等于当前 `main`）。
- `9cb3104` 是双亲合并提交，第一父为 `49b66bb`（`main`），第二父为 `3e8f6bd`（`fix/credtools-selfinstall-test-20261215`）。
- 因此 supervisor 将 `main` 快进到 `beta=9cb3104` 无分叉阻塞。

## 2. `main..beta` 提交清单

`git log --oneline --decorate origin/main..origin/beta`（共 **2** 个提交）：

```text
9cb3104 Merge branch 'fix/credtools-selfinstall-test-20261215' into beta (CREDTOOLS-MERGE-1126-DONE)
3e8f6bd test(cred): make self-install shim assertion symlink-safe
```

- `9cb3104`：`Merge: 49b66bb 3e8f6bd`，合入 5100 的 `fix/credtools-selfinstall-test-20261215@3e8f6bd`。
- `3e8f6bd`：修复 `internal/credtools/credtools_test.go` 符号链接断言并补充执行转发覆盖；同时带 `reports/credtools-selfinstall-test-20261215.md`。

## 3. `scripts/cred-canary-gate.sh` 结果

- 环境：Go `go1.27.5 linux/amd64`，`GOCACHE`/`GOMODCACHE`/`TMPDIR` 全在 `/tmp/lane-bridge-beta-ready-1146/`；工作树等于 `beta=9cb3104`。
- 退出码：**0**（`CANARY_RC=0`），verdict **PASS**，`checks=3, failed=0`，`commit=9cb3104`。

```json
{"event":"canary_check","gate":"cred-canary-gate","check":"capability_on_helper_missing","package":"./internal/credgate","test_regex":"^TestCredCanaryGateCapabilityOnHelperMissing$","result":"PASS","duration_ms":74855}
{"event":"canary_check","gate":"cred-canary-gate","check":"capability_off_staged_release","package":"./internal/credgate","test_regex":"^TestCredCanaryGateCapabilityOffAllowsStaged$","result":"PASS","duration_ms":1068}
{"event":"canary_check","gate":"cred-canary-gate","check":"empty_grants_no_silent_fallback","package":"./cmd/acp-remote","test_regex":"^TestCredCanaryGateEmptyGrants$","result":"PASS","duration_ms":21498}
{"event":"canary_verdict","gate":"cred-canary-gate","result":"PASS","checks":3,"failed":0,"branch":"investigate/bridge-beta-ready-9cb3104-20261215","commit":"9cb3104"}
```

## 4. credtools / credbroker / credgate 测试

命令：

```bash
TMPDIR=/tmp/lane-bridge-beta-ready-1146 GOCACHE=/tmp/lane-bridge-beta-ready-1146/gocache \
GOMODCACHE=/tmp/lane-bridge-beta-ready-1146/gomodcache GOPATH=/tmp/lane-bridge-beta-ready-1146/gopath \
GOTMPDIR=/tmp/lane-bridge-beta-ready-1146/gotmp \
go test ./internal/credtools ./internal/credbroker ./internal/credgate -count=1 -v
```

结果：**EXIT=0，3 包全 `ok`，139 个 `--- PASS`，0 个 `--- FAIL`**：

```text
ok  	github.com/stickland1101/bridge/internal/credtools	0.055s
ok  	github.com/stickland1101/bridge/internal/credbroker	12.949s
ok  	github.com/stickland1101/bridge/internal/credgate	0.015s
```

其中本次合入相关的自安装测试通过：
`TestSelfInstallGatingAndFallback`、`TestSelfInstallResolvesSymlinkedBridgeAndShimExecs`。

## 5. `go build ./...`

- 命令：`go build ./...`（同一 lane 临时 Go caches/TMPDIR）。
- 结果：**EXIT=0**，无编译错误；构建日志仅有干净模块缓存首次下载依赖的 `go: downloading ...` 行。

## 6. 验收与边界确认

- 结论：**READY**（可读作 `main` 快进至 `beta=9cb3104` 的就绪证据）。
- 祖先判定：**YES**，`main=49b66bb` 是 `beta=9cb3104` 祖先。
- `main..beta` 提交清单：2 个提交（`9cb3104`、`3e8f6bd`）。
- `scripts/cred-canary-gate.sh`：**PASS 3/3**；cred 三包测试：**ok 3/3（139 PASS / 0 FAIL）**；`go build ./...`：**EXIT=0**。
- 未合 `main`/`beta`、未部署、未删分支；未读取/回显凭据值（仅通过 staged credential helper 读远端 ref）；只推本报告分支。

BRIDGE-BETA-READY-1146-DONE
