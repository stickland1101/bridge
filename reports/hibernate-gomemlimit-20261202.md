# HIB-GOMEMLIMIT：acp-remote spec 注入 GOMEMLIMIT=64MiB（平台期压缩起步档）

- 分支：`feat/hibernate-gomemlimit-20261202`，头 `9e627f5`
- 派发基线：`34fec3e`（派发时 `ls-remote` 核实一致）
- 作业期间 main 前进到 `44ae92a`（`dash: 租约画像端口回退到 relay backend_states`）；与本分支改动的三个文件无交集，合入时按 L5R4 合并列车 rebase 即可
- 改动量：3 files changed, 169 insertions(+), 7 deletions(-)
- 结论：9 个 agent 的 spec 渲染面与分发面均已带上 `GOMEMLIMIT=64MiB` 兜底；显式设置（模板 env / 驱动 Env / spec 文件）一律优先，不被覆盖。`go test ./...` 47 包 ok / 0 FAIL，与基线一致。

## 1. 取值依据（P1 探针，未在本分支重测）

`reports/hibernate-p1-20261202.md`（bridge 分支 `probe/hibernate-p1-20261202 @4129f69`）A/B：

| GOMEMLIMIT | 平台期 RSS | 到位耗时 | HWM | GC 次数 | 回合延迟 |
|---|---|---|---|---|---|
| 未设 | 93.7MiB | 252s | — | — | 基线 |
| 64MiB | 64.2MiB | 46s | 70.8MiB | 50 | 无恶化 |
| 48MiB | 47MiB | 32s | — | — | 激进档，大 workspace 预同步有 GC 背靠背风险 |

本分支只上 64MiB 起步档；48MiB 需先补 `-sync-max-mb` 上限再另议。

## 2. 注入点与覆盖面

### 2.1 spec 渲染面：`internal/agents/spec.go`

- `const acpRemoteGOMEMLimit = "64MiB"`（带取值依据注释，防止后人调参丢失上下文）。
- `applyAcpRemoteGOMEMLimit(env map[string]string) map[string]string`：nil 安全；只在 `env["GOMEMLIMIT"]` 缺失时写入。
- 挂载点 A：`mergeEnv()` 末尾 `return applyAcpRemoteGOMEMLimit(out)`。`mergeEnv` 是 `RenderSpec()` 的 env 唯一出口，覆盖所有走模板渲染的驱动。
- 挂载点 B：`RenderAntigravitySpec()` 的内联 `Env:` 字面量改为 `Env: applyAcpRemoteGOMEMLimit(map[string]string{...})`。antigravity 走独立渲染路径、不经过 `RenderSpec`，必须单独挂，否则 9 个里漏 1 个。

### 2.2 spec 分发面：`scripts/update-remote-specs.py`

渲染面管的是 bridge 现渲染；磁盘上那 9 个 spec JSON 由重分发脚本写，也要同源：

- `GOMEMLIMIT = "64MiB"` + `ensure_gomemlimit(platform, sid, failures, check)`。
- 主循环：sha 未变但 env 有缺口时也补写（action 记 `env`）；sha 变了照旧 bump patch 版本。
- 写盘条件 `not check and (env_changed or old_sha != sha)`。首版只在 `env_changed` 时写盘，fixture 抓到「sha 前进 + GOMEMLIMIT 已存在」的 spec 漏写（写后复核报 `FAIL verify qoder-cn-remote: sha=000...`），已修正。
- `--check`：缺 GOMEMLIMIT 记 failure 并以 rc=4 退出，不写盘；写后复核循环同步加 env 断言；汇总行加 `gomemlimit=64MiB`。

### 2.3 覆盖矩阵（9 agents）

| agent | 渲染路径 | 兜底来源 |
|---|---|---|
| antigravity-remote | `RenderAntigravitySpec`（独立路径） | 挂载点 B |
| claude-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |
| codebuddy-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |
| codex-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |
| command-code-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |
| opencode-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |
| pi-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |
| qoder-cn-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |
| qoder-remote | `RenderSpec` → `mergeEnv` | 挂载点 A |

分发面对应 `SPEC_IDS` 里同名 9 项，`ensure_gomemlimit` 逐项补；fixture 实测 9/9 全部落地。

## 3. 可覆盖语义

`mergeEnv` 的合并顺序是：模板 env → 驱动 `d.Env` → 认证键（`Auth.EnvKey` / `ExtraKeyEnvs` / `BaseURLEnv`）→ 模型 env → 兜底。兜底放最后且只填空缺，所以：

- 模板 spec 里显式写 `GOMEMLIMIT` → 保持原值（单机灰度、激进档都靠这条）。
- 驱动 `Env` 显式写 → 保持原值（优先级高于模板）。
- 重分发脚本遇到 spec 里已有 `GOMEMLIMIT` → 不动、不记失败（视为有意覆盖）。
- 想彻底关掉：显式写 `GOMEMLIMIT=off`（Go 运行时认），兜底不会覆盖。

值只进 env，不进 argv：`-set` 参数面不出现 `GOMEMLIMIT`，避免和密钥参数混淆（单测有断言）。

## 4. 测试

新增 5 个 Go 单测（`internal/agents/spec_test.go`）：

- `TestRenderSpecInjectsGOMEMLimit`：遍历 `All()` 全驱动 × 全平台，断言 env 命中 64MiB、模板既有 env 未被破坏、且没被塞进 `-set` argv。
- `TestRenderSpecKeepsExplicitGOMEMLimit`：模板预置 48MiB 时保持 48MiB。
- `TestRenderSpecDriverEnvOverridesGOMEMLimit`：驱动 `Env` 预置 96MiB 时保持 96MiB。
- `TestRenderAntigravitySpecInjectsGOMEMLimit`：独立渲染路径输出 JSON 解回验 env。
- `TestApplyAcpRemoteGOMEMLimitNil`：nil map 不 panic。

结果：

- `go test ./...` → **47 包 ok / 0 FAIL**；基线 `34fec3e` 同样 47 / 0，失败面完全对齐。
- `go build ./...` 干净；`gofmt -l internal/agents` 空；`go vet ./internal/agents` 干净。
- 脚本 fixture（9 个 spec 快照，其中 `qoder-cn-remote` 预置显式 48MiB）：
  - RUN1 写盘：9/9 带 GOMEMLIMIT，显式 48MiB 保持，汇总行含 `gomemlimit=64MiB`；
  - RUN2 幂等：`changed=0`；
  - RUN3 `--check`：rc=0；
  - RUN4 手动删掉一个 spec 的 GOMEMLIMIT 后 `--check`：rc=4，报 `env 缺少 GOMEMLIMIT=64MiB`；
  - RUN5 再写盘：只补那一个，`changed=1`。

## 5. 部署步骤（本次未执行）

按 acp-remote 重分发纪律走，顺序不能跳：

1. `make dist` → `dist/acp-remote.tar.gz`（确定性打包 + sha256）。
2. `make specs`（= `scripts/update-remote-specs.py`）→ 9 个 spec 写盘，版本号 patch bump，env 补 `GOMEMLIMIT=64MiB`。
3. `:18766` 上架新 tarball。
4. 手动装进 9 个 agent 缓存。
5. 同步系统 PATH 上的 acp-remote 二进制。
6. 部署后验证：
   - `bridge spec` 渲染出的 env 里有 `GOMEMLIMIT=64MiB`；
   - 起一个生产适配器，HWM 应从 97–101MiB 降到 ~70MiB，平台期 ~64MiB；
   - GC 频率与平台到位时间对齐 P1（64MiB 档：50 次 GC / 46s 到位），回合延迟无恶化。
7. 观察窗口内若出现「大 workspace 预同步 + GC 背靠背」，优先抬到 96MiB 或显式 `off`，不要下探 48MiB。

## 6. 回滚

- 代码面：`git revert 9e627f5 2cba6eb`（或 `git revert --no-commit 34fec3e..HEAD`），重跑 `make specs`。
- 分发面：`:18766` 换回上一版 tarball + sha，重装 9 个 agent 缓存。
- 注意：spec 版本号是 patch bump，回滚后必须重新 bump 再分发，否则客户端会判定「已最新」而不重下。
- 单机灰度回退：给具体后端 spec/env 显式写 `GOMEMLIMIT=off`，兜底不覆盖显式值，无需全量回滚。

## 7. sched 记账参数联动（HIB-SCHED-ACCT，本分支只写方法，不动逻辑）

现状：`internal/sched/policy.go:313`

```
AdapterCostMB: map[string]int64{"claude": 120, "pi": 60, "default": 100},
```

经 `adapterCostMB()`（policy.go:687）取 `default=100`，被 `decide.go:127` 的 `HeadroomMB < AdapterCostMB+64` 用来判 `AdapterFits`。100MiB 这个数是按「GOMEMLIMIT 未设时 acp-remote 平台期 93.7MiB」定的。

上线后适配器平台期降到 ~64MiB（HWM ~70.8MiB），记账参数应同步下调：

- `default` 100 → **64**（与新的平台期一致；`decide.go` 里的 `+64` headroom 系数不动，那是判定逻辑，不在本任务面内）。
- `claude: 120` / `pi: 60` 是按同一套旧平台期估的，需在部署后按各自实测平台期重估，不要一次性全改。
- 改法：只改 `policy.go:313` 默认 map 的数值；若 `backends.json` 里已经 pin 了 `adapter_cost_mb`，策略合并（policy.go:645-647）只填缺失键、pin 值优先，所以还要同步改 `backends.json` 的覆盖项。
- 验收：改完跑 sched 记账相关单测，再跑一次 dry-run 决策，确认 `AdapterFits` 边界移动符合预期后，才与 HIB-SCHED-ACCT 一起落地。

## 8. 未触碰的禁区

- `PushDirBuffered`（流式化走另一条路径）——未改。
- sched 记账逻辑——只写参数联动方法，代码未改（`policy.go` / `decide.go` 零改动）。
- `pump.go` 队列——未改。

## 9. 自证

```
$ git ls-remote origin refs/heads/feat/hibernate-gomemlimit-20261202 refs/heads/main
a09c2816e5e22b05347519ce57f15421165dc0e4	refs/heads/feat/hibernate-gomemlimit-20261202
44ae92af0c318430fee5b970dd117f6a5c498bdf	refs/heads/main
```

分支上三个提交：

| 提交 | 内容 |
|---|---|
| `2cba6eb` | spec.go + spec_test.go + update-remote-specs.py 主改动 |
| `9e627f5` | 修正重分发写盘条件（sha 前进 + env 存量的漏写） |
| `a09c281` | 本报告 |

`ls-remote` 上面的输出取自 `a09c281` 推上去之后；若之后还有纯文档收尾提交（本节的自证补写），头会再前进一次，最终头以会话末行给出。

只推了分支，main 未动。

HIB-GOMEMLIMIT-DONE
