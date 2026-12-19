MERGE-BRIDGE-CJ-DONE

# Bridge merge lane CJ（6734 根因修复合入 beta；6752 cleanup19 缺冒烟跳过）

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-cj-20261220`
- repo：bridge
- Marker：`MERGE-BRIDGE-CJ-DONE`
- 隔离目录：`/work/bridge-cj-0a78f51e-20261219-1628`（唯一后缀，未用共享 checkout）
- 会话临时目录：`/tmp/bridge-cj-0a78f51e-20261219-1628`
- 目标：核对 6734（`fix/dispatch-probe-failed-rootcause-20261219`）与 6752（`fix/branch-cleanup-batch19-20261220`）后合入 `beta`，仅 push `beta` 一次；不推 `main`

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | `BRIDGE_CRED_LANE=0a78f51e`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`；hostname `8707715dd1d0`（12 位 hex，仅记录，不单独作为沙箱证明） |
| `/work/bridge` | PASS：git 仓，隔离 clone 未共享 checkout |
| remote | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 broker） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 |
| 磁盘 | PASS：overlay 108G，Avail 106G（>=20G） |
| 凭据 | 由 capability broker 提供；未匿名直连 GitHub，未在日志/报告写入真实密钥 |

克隆配方：先查 `/work/bridge` remote 与 `git config --get-regexp insteadOf`，两者均就绪；再通过 broker URL clone 到唯一后缀隔离目录，并仅 fetch 本批所需分支与 `main`/`beta`。未使用 `--unshallow`/`--find-object` 全量比对。

## 1. 合前逐支核对

开工时 `beta` 远端头：`bd1c8276bd2583c4184d2a60bbe299276e305305`。

| 任务/支 | 远端头（ls-remote） | 相对 beta | 独有提交/变更 | merge-tree | 冒烟节 | 结论 |
|---|---|---|---|---|---|---|
| 6734 `fix/dispatch-probe-failed-rootcause-20261219` | `92b3f64146d9b31f3fc632402ea76e489aa4d9b0` | merge-base `d8dbf4c`；领先 2 / 落后 25 | 2 提交：`4b8844f` 修改 `cmd/acp-remote`（artifact breaker + main.go），`92b3f64` 新增根因报告；共 7 文件 +1013/-2 | rc=0，无冲突（tree `5591347`） | PASS：报告 §4 含真二进制 403 换端冒烟命令/结果原文与 rc=0 | **合入** |
| 6752 `fix/branch-cleanup-batch19-20261220` | `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3` | merge-base `d8dbf4c`；领先 2 / 落后 25 | `2b21921` 新增 batch18 报告；`039a4a7` 仅新增 `.pi/mcp.json` | 未合（跳过） | **缺失**：无 cleanup19 结算报告及冒烟节 | **不合入，退回注明** |

6734 祖先/独有核对：`beta` 不是该支祖先，该支也不是 `beta` 祖先；merge-base 为 `d8dbf4c3f18d4af72b8efc6891c56318ec0991ac`；`beta..6734` 独有 2 提交，`git diff --stat beta...6734` 仅改动 `cmd/acp-remote`、验收脚本/fixture 与根因报告。

6752 跳过原因（退回注明）：该支没有提交 cleanup19 的结算报告，也没有任何冒烟节（`reports/branch-cleanup-batch19-20261220.md` 不存在）；仅新增本地运行配置 `.pi/mcp.json`（含本地 MCP token，已脱敏不摘录）并携带父分支的 batch18 报告。按“缺冒烟不合退回注明”不合并、不删除，源支保留待返工。

### 6734 根因结论（复杂语义项）

生产形态 trace 中 resident `unicom` 后端在工件准备阶段下载/校验工件返回 403（`artifact ensure 失败 (exit=3)`）。旧 `runTargets` 对 `artifact_failed` 直接交给 `handleStepError`；当显式 `-backend` 仅有一个目标或无其它候选时，`i == len(targets)-1` 走 fatal，spawn 终止，既不换后端也无短时跳过，表现为 `dispatch_repo_probe_failed` / `artifact_failed` 失败。修复为独立的 120s 工件短熔断（`cmd/acp-remote/artifact_breaker.go`，过期自动清理、文件锁 + 原子写）并在 `artifact_failed` 时过滤熔断后端、从完整候选池重新选择其它可用后端（`resolveArtifactAlternatives` / `remoteTargets`），走原有 `handleStepError`/本地回退语义；不污染后端健康/300s 冷却计数，不改变既有 `TestAdapterStepErrorDoesNotCoolBackend` 语义。

## 2. 合并记录

| 操作 | 命令/提交 | 结果 |
|---|---|---|
| 合入 6734 | `git checkout -B beta origin/beta && git merge --no-ff --no-edit -m "merge(beta): batch CJ 6734 fix/dispatch-probe-failed-rootcause-20261219 (MERGE-BRIDGE-CJ)" origin/dispatch-probe-failed-rootcause-20261219` | `Merge made by the 'ort' strategy.`，无冲突；merge commit `17148e8adae9401371179cb706938e4e5fc28322`（父 `bd1c8276bd2583c4184d2a60bbe299276e305305`、`92b3f64146d9b31f3fc632402ea76e489aa4d9b0`） |
| 跳过 6752 | 未 merge | 缺冒烟节/cleanup19 报告，按规则不合并、不退源支 |

合后 `beta` 头：`17148e8adae9401371179cb706938e4e5fc28322`。

## 3. 合后目标头冒烟（目标 `17148e8`，真构建/真调用/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...`；`go build -o $TMP/bin/acp-remote ./cmd/acp-remote`；`go build -o $TMP/bin/bridge ./cmd/bridge` | `BUILD_RC=0`；`BUILD_ACP_RC=0`；`BUILD_BRIDGE_RC=0` | PASS |
| 关键包测试（含修改模块） | `env -u BRIDGE_SESSION_TMP go test -count=1 ./cmd/acp-remote ./internal/artifact ./internal/preflight ./internal/sched ./internal/router` | `ok .../cmd/acp-remote 91.427s`；`ok .../internal/artifact 0.285s`；`ok .../internal/preflight 22.734s`；`ok .../internal/sched 3.351s`；`ok .../internal/router 7.631s`；`TEST_PKGS_RC=0` | PASS |
| 6734 验收脚本（真 403 fixture） | `env -u BRIDGE_SESSION_TMP bash scripts/acceptance-dispatch-probe-failed-rootcause-20261219.sh "$PWD"` | `f2p_artifact403_switch PASS`；`f2p_artifact403_20_rounds PASS`；`p2p_adapter_step PASS`；`p2p_handle_step PASS`；`p2p_artifact_breaker_unit PASS`；`=== SUMMARY pass=5 fail=0 ===`；`ACCEPTANCE_RC=0` | PASS |
| 修改模块真二进制冒烟 | `env -u BRIDGE_SESSION_TMP SMOKE_ACP_BIN=$TMP/bin/acp-remote go test ./cmd/acp-remote -run '^TestSmokeRealBinaryArtifact403Switch$' -count=1 -v` | `SMOKE-BINARY-OK artifact403_hits=1 switched=unicorn->fallback session=sid-smoke-binary cancelled=0 exit=0`；`--- PASS: TestSmokeRealBinaryArtifact403Switch (1.27s)`；`ok .../cmd/acp-remote 1.280s`；`SMOKE_BINARY_RC=0` | PASS |
| dash 真启动/healthz | `HOME=$TMP/dash/home $TMP/bin/bridge dash -listen 127.0.0.1:18789 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file "" -config $TMP/dash/cfg/backends.json -audit-file $TMP/dash/audit.jsonl` + `curl -sS -m 2 http://127.0.0.1:18789/healthz` | `HEALTHZ_HTTP=200 HEALTHZ_BODY={"ok":true}`；启动日志 `bridge dash 已启动: http://127.0.0.1:18789/`；`DASH_STOP_RC=0`；`DASH_ALIVE=no` | PASS |

冒烟综合判定：**PASS**。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
bd1c8276bd2583c4184d2a60bbe299276e305305	refs/heads/beta
$ git push origin HEAD:beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   bd1c827..17148e8  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
17148e8adae9401371179cb706938e4e5fc28322	refs/heads/beta
```

只推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与 403 清单

| branch | 删除命令 | rc | 远端复核 |
|---|---|---|---|
| `fix/dispatch-probe-failed-rootcause-20261219` | `git push origin --delete fix/dispatch-probe-failed-rootcause-20261219` | 0（`- [deleted]`） | `git ls-remote origin refs/heads/fix/dispatch-probe-failed-rootcause-20261219` 输出 0 行 |
| `fix/branch-cleanup-batch19-20261220` | 未删除（未合入，缺冒烟退回） | n/a | 保留；ls-remote 复核仍为 `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3` |

403 清单：无（已合入源支删除 rc=0，未遭遇 403；未对跳过支执行删除）。

## 6. 新问题

- **6752 分支缺 cleanup19 结算报告/冒烟节且提交了本地配置**：`fix/branch-cleanup-batch19-20261220@039a4a7` 仅新增 `.pi/mcp.json` 并携带 batch18 报告，没有 cleanup19 结算与冒烟；`.pi/mcp.json` 含本地 MCP token（已脱敏未摘录，不应入库）。影响：若误合会把本地凭据配置带入 beta，且任务 6752 无法按冒烟门禁验收。建议：执行端返工该支，移除 `.pi/mcp.json`、补 cleanup19 结算报告与真实冒烟节后重提；本 lane 未合入未删除。
- 观察：本次 `ls-remote` 查询 6752 时遇到一次 broker 瞬时 522，重试后恢复；未影响 beta 推送或已完成的删除复核。

## 7. 结论

- 目标头：`17148e8adae9401371179cb706938e4e5fc28322`（`beta`，已 push 一次并 ls-remote 自核）
- 6734：已合入并删除源支；根因结论见 §1；合后冒烟 PASS
- 6752：缺冒烟/结算报告，未合入、源支保留并退回注明
- 本 lane 报告支：`fix/merge-bridge-batch-cj-20261220`

`MERGE-BRIDGE-CJ-DONE`
