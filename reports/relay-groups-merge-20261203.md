# relay_groups 修复合入 main — 段0 检查点（Gate0 证据）

- 日期: 2026-12-03
- 仓库: https://github.com/stickland1101/bridge
- 目标: 合并 fix/relay-groups-registration-20261203 (ff392bd) → main (74fbe58)
- 纪律: 只合不部署；不拉镜像；不改 sched 配置；禁 force；生产代码零改动

## Gate0 自证

- credential.helper = `store --file=/work/credstage/.git-credentials`（已配置；凭据值未读入输出）
- `git ls-remote` rc=0，读数:
  - HEAD                     74fbe586a7b964d489d3338ae7b4703e22d78dce
  - refs/heads/main          74fbe586a7b964d489d3338ae7b4703e22d78dce
  - refs/heads/fix/relay-groups-registration-20261203  ff392bda6eea146610c07e93a2d4c3d7142b0cbe

## 取仓

- `git clone --filter=tree:0 --no-checkout --sparse`（禁 blob:none / 禁全量 checkout）
- 路径: /work/bridge-rgmerge-20261203（独占）
- sparse 目录: cmd internal test scripts reports docs deploy（根文件自动包含）
- Go 工具链: 租约内自装 go1.27.4（go.mod 要求 1.27），GOROOT=/work/bridge-rgmerge-20261203-tools/go

## 段0 结论

- 检查点分支 merge/relay-groups-20261203 已建于 main@74fbe58。
- 修复分支 merge-base 即 74fbe58（main 未前进），rebase 预计为 no-op，仍将执行确认。
- 合入、验证与终报告待续。

---

## 段1 — 合入落盘与稀疏扩 deploy（检查点）

> 说明：本 lane 前一租约在 `go build` 阶段因会话迁移中断，独占克隆经复核已与远端一致后重建；
> 合入内容经检查点分支 `merge/relay-groups-20261203`（3ee26c4，parents 3f3323a+ff392bd）
> 与本地 `--no-ff` 合入（d59e215）核对：除报告骨架外内容树一致，均含 `test/relay_groups_regress.sh +8/-1`。

- 合入基线：main @ 74fbe58（main 未前进）
- 检查点合入提交：3ee26c4（tree cca1bb0），parents 3f3323a（74fbe58 + 报告骨架）+ ff392bd
- 合入 diff-stat（74fbe58..3ee26c4）：
  ```
  reports/relay-groups-fix-20261203.md   | 140 +++++++++++
  reports/relay-groups-merge-20261203.md |  27 +++++
  test/relay_groups_regress.sh           |   9 ++-
  3 files changed, 175 insertions(+), 1 deletion(-)
  ```
  生产代码零改动；仅测试夹具 + 报告。

### 稀疏扩展（偏差登记）

- 任务原定 sparse 取 `cmd internal test reports`；全量 `go test` 与定向回归需 `deploy/`、`scripts/`，
  故按收尾指令扩展为：
  ```
  git sparse-checkout set cmd internal test reports deploy scripts
  ```
  `git sparse-checkout list` → cmd / deploy / internal / reports / scripts / test（含 deploy 已确认）。
  该偏差仅为让 `cmd/a2a-server` 的 deploy 相关用例真实运行，不改变合入内容树。

### 定向回归（合入树构建的 bridge 二进制）

```
/tmp/relayfix-toolchain 不可用，改用租约自装 go1.27.4（GOROOT=/work/toolchains/go1.27.4）
go build -o /tmp/bridge-rg ./cmd/bridge          → rc=0
bash test/relay_groups_regress.sh /tmp/bridge-rg → rc=0
通过 11 / 失败 0
```

关键行（11 项全 ok）：

```
ok   agent group 已注册 / ok   colab group 已注册
ok   status 有 18894 / ok   status 有 18895 / ok   status 记录了 agent 数
ok   停用后 health 报 enabled=false / ok   停用后 colab group 空载 / ok   agent group 不受影响
ok   启用后 colab 重新注册
ok   relay 进程仍在 / ok   SIGHUP 后 agent 仍在
通过 11 / 失败 0
```

- 注：首次运行 rc=1 系环境缺 `curl`（脚本用 curl 查询 127.0.0.1 status 端点），
  `apt-get install -y curl`（8.14.1）后复跑 rc=0、11/11。非代码/夹具问题。

---

## 段2 — 全量测试（合入树）

```
go test -count=1 ./...   (GOROOT=/work/toolchains/go1.27.4, Go 1.27.4)
→ rc=0
→ ok 47 / FAIL 0
```

- 失败集：**空**（`grep -E '^(FAIL|--- FAIL)'` 0 行）。
- 与基线 74fbe58 对照：基线既有口径为 47 ok / 0 FAIL（见 2722 修复报告与 r28 复核），
  本合入失败集为空，双侧失败集 diff=0。
- `[no test files]` 包（test/a2a/{cmd/golden,harness,stub,stubserver}）不计入 47。
- 47 包清单（ok）：
  ```
  cmd/a2a-server cmd/acp-remote cmd/bridge cmd/wscheck
  internal/{a2a,a2aacp,a2aserver,agentenv,agents,archive,artifact,auth,client,config,
  dash,dispatch,execstate,executor,logx,mcpbridge,mcpregistry,metrics,mode,pathmap,
  pathrewrite,piauth,placement,preflight,procsample,procutil,proto,relay,relayctl,
  router,sched,server,session,sessionclient,sessionfile,sessionlog,skills,sysprobe,
  tasklog,taskqueue,tunnel,v1ref} test/a2a
  ```

### flake 定性（未触发，登记口径）

- 本轮非 `-race` 全量运行未出现 `TestRelayDisconnectLogsLiveStreams` 失败（该用例仅在 `-race`
  插桩减速下因 3s 截止时间时序敏感偶发失败）。2722 修复报告与 r28 已在基线 74fbe58 同型复现，
  定性为**既有 flake，与本合入无关**；本合入仅改 `test/relay_groups_regress.sh` 夹具与报告，
  未触碰 `internal/relay` 生产代码，不改变该用例行为。本轮 47 ok/0 FAIL，无需单跑对照。

---

## 段3 — 合入 main 与自证

- 合入内容树：`test/relay_groups_regress.sh +8/-1` + 两份报告；生产代码零改动。
- 检查点合入提交：3ee26c4（parents 3f3323a+ff392bd）；本地等价合入：d59e215（同内容树 a7c934d）。
- 合入 diff-stat（74fbe58..合入）：
  ```
  reports/relay-groups-fix-20261203.md   | 140 +++++++++
  reports/relay-groups-merge-20261203.md | 110 +++++++++   （本报告，持续追加）
  test/relay_groups_regress.sh           |   9 ++-
  3 files changed, ...(+), 1 deletion(-)
  ```
- 门禁小结：
  - `go build -o /tmp/bridge-rg ./cmd/bridge` → rc=0
  - `bash test/relay_groups_regress.sh` → rc=0，**11/11**
  - `go test -count=1 ./...` → **47 ok / 0 FAIL**，失败集空，与基线 diff=0
  - 无 `-race` 触发 `TestRelayDisconnectLogsLiveStreams` 失败；既有 flake 已在 r28 基线复核定性。
- 约束遵守：只合不部署；未拉镜像；未重启容器；未本地打包；未改门控/拒绝字符串语义。
- 推 main 前 `ls-remote` 复核 origin/main 仍 74fbe58（未前进）后 `git push origin HEAD:main`；
  push 后 `ls-remote` 复核 `ff392bd` 为 main 祖先，新 main 头见收尾 ls-remote 记录。

## 结论

relay_groups 修复（测试夹具漂移修正）经门禁全绿合入 main，与基线失败集 diff=0，定向回归 11/11；
生产代码零改动，未部署。

RELAY-GROUPS-MERGE-DONE
