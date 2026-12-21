# bridge pi-acp retry-settled 合入准备报告（重演续段）

Status: 完成（`PIACP-RETRY-MERGEPREP-DONE`；源修复面 marker 保持 `PIACP-RETRY-DONE`）。
Scope: 分支-only 预演；不写 main、不部署、不动生产 pin。

- Destination remote（显式）: `https://github.com/stickland1101/bridge.git`
- Destination main @ replay: `f0f697a16d4da83d03f7e14d63e65c1c700774bb`（f0f697a；MEM 3530 已落地）
- Prep branch: `merge/piacp-settled-mergeprep-20261206`
- Source remote: `https://github.com/stickland1101/colab-lab.git`
- Source branch: `fix/piacp-retry-settled-20261205`
- Source head @ Gate0: `b8874478f4890b8f64c24a92a54752ec4c0607f7`（b8874478f4）
- Source 段0 skeleton: `aebb115131185e7b2d0517b2e78d14173859571d`（aebb115）
- Source base: `168c5a9ccf3224051d6981b0954d0c4151f4f26a`（168c5a9）
- Source report: `reports/piacp-retry-settled-20261205.md` @ b8874478f4

> 说明：`aebb115` 是 **colab-lab** 的段0骨架，不是 bridge ref；bridge 没有
> `fix/piacp-retry-settled-20261205`。源修复是跨仓库分支，landing path 按源报告
> §结论走 bridge 侧 source-variant 端口，而不是把 colab-lab 分支直接 rebase 到 bridge main
> （两边根树不同：colab-lab main `e9ddb0344b` vs bridge main `f0f697a`，无共同祖先）。

## 0. Gate0 / replay（18e733a -> f0f697a）

- `mkdir -p ~/.config/git`；`cp /work/credstage/.git-credentials ~/.config/git/credentials`；
  `chmod 600`；`credential.helper=store --file ~/.config/git/credentials`。
- `timeout 60 git ls-remote https://github.com/stickland1101/bridge.git HEAD` -> rc=0，
  HEAD=`f0f697a16d4da83d03f7e14d63e65c1c700774bb`（与任务一致）。
- 旧检查点分支基于 18e733a。naive `git rebase f0f697a` 在 **depth=1 shallow clone** 下会把
  18e733a 当成 root commit 一并重放，产生 add/add 冲突（cmd/acp-remote、internal/sched 等）；
  已 abort。改用“只重放本 lane 的检查点提交”：
  `git checkout -B merge/piacp-settled-mergeprep-20261206 f0f697a`
  + `git cherry-pick 5b34349` -> 重放检查点 `f66368a`。
- 锚点复核（bridge `deploy/docker/pi-acp-mcp-patched-dist.js` @ f0f697a，
  blob `f35d2383...`，sha256 `795a8624...`）：

| # | anchor | f0f697a |
|---|---|---|
| 1 | `var SESSION_STATS_TIMEOUT_MS = 1e3;`（:93） | 1/1 OK |
| 2 | `turnError = null;` + current-turn comment + `pendingTurn = null;`（:939-942） | **0/1 DRIFT** |
| 3 | `async settleTurn() {`（:1099） | 1/1 OK |
| 4 | `case "auto_retry_start": {`（:1425） | 1/1 OK |
| 5 | `case "agent_end": {`（:1482） | 1/1 OK |

- 漂移原因与 18e733a 相同：main 在 `turnError = null;` 与 current-turn 注释之间新增
  `turnEmpty = false;`（empty-turn / silent-interrupt 工作）。把这一行加入 anchor #2 后
  5/5 命中；**未复用 18e733a 的 merge-tree 结果**，以下均为 f0f697a 重跑。

## 1. Port 与 merge-tree（f0f697a）

- Source-variant 脚本：colab-lab `tools/piacp_retry_settled_source_variant.py` @ b8874478f4
  （sha256 `18803238...`）；仅改 anchor #2，加入 `turnEmpty = false;` 一行。
- 应用到 bridge f0f697a 的 dist 后：5/5 anchor OK，patch rc=0；
  patched dist sha256 `7e4903c599bd5e3bcd0fd4e65bbae8b2b22da7a546230078cb205ab5adc5f38e`；
  `node --check` rc=0；diff = 1 file，+113/-2。
- Port commit（prep 分支）: `69bf93f7c5bb4008866b58313954dc9e2c677220`（69bf93f）
  `fix(piacp): stop settling turns inside pi auto-retry backoff (source variant, f0f697a)`。
- 代码候选 merge-tree：
  `git merge-tree --write-tree f0f697a 69bf93f` -> rc=0，tree
  `8ae41e6f41e291041dfa4ab146f4243ecd45c119`，**0 conflicts**，2 files
  （dist + 本报告检查点版本）；dist-only 端口树为 `acb8fa4...`，同样 0 conflicts。
- 最终报告提交只改本文档，不再改代码；merge-tree 冲突面不变（0）。

## 2. 双侧测试对账

### 2.1 bridge 侧（Go 1.27.4，`go test ./...`）

| 侧 | 命令 | 结果 |
|---|---|---|
| main f0f697a | `go test ./...`（PATH=/tmp/goroot/bin） | rc=0，**47 ok / 0 FAIL** |
| port 69bf93f | `go test ./...` | rc=0，**47 ok / 0 FAIL** |

- ok 包集合对称差为空，FAIL 集合双侧均为空（47=47）。
- port 只改 `deploy/docker/pi-acp-mcp-patched-dist.js`，Go 侧无新增失败。

### 2.2 colab-lab 侧（`tests/test_piacp_retry_settled.py`，node v22.23.4）

| bundle | 命令/环境 | 结果 |
|---|---|---|
| 修复版 pin 谱系 `a452473b`（colab-lab artifact） | 默认 `pytest -q` | **6 passed, 1 skipped**（58.85s；skip=base 对照） |
| 同上 + 旧 bundle 对照 | `PIACP_BUNDLE_BASE=/work/pi-acp-pkg.cjs` | **7 passed**（61.82s） |
| bridge source-variant `af602d8d`（本 port 重建） | `PIACP_BUNDLE=/tmp/build-src-fixed/pi-acp-pkg.cjs` + base 对照 | **7 passed**（77.24s） |

- 旧 bundle 对照 = 生产 pin `/work/pi-acp-pkg.cjs` sha256
  `a5d0223886245cfc848efdfd2057c275423e028fd4d13c914c00f6e19326630b`（a5d02238）。
- 矩阵覆盖 recover/exhaust（pi 1.5.2 + 1.8.0）、wedged 看门狗、无重试普通回合；
  base 对照证明旧 bundle 确实在退避期 ~2.1s 提前收尾（用例能抓到真 bug）。

## 3. Bundle 重建与 sha 漂移

- 在 port 分支执行 `bash scripts/build-pi-acp-pkg.sh /tmp/build-src-fixed` -> rc=0；
  产物 `/tmp/build-src-fixed/pi-acp-pkg.cjs`：
  **sha256 `af602d8d40a5ebc36b1892d4254643d82cc5b330e79f171c8c91d3c3e96e9c45`**，
  614806 bytes；`node --check` rc=0。
- 工具链：node v22.23.4、npm 10.8.2、esbuild **0.28.2**（脚本未 pin esbuild）、
  pi-acp 0.0.35；构建脚本固定 pi-acp 版本但不固定 esbuild，因此 bundle sha 依赖工具链。
- **源报告里的 source-variant `08c5641a...` 已过时**：它是在 f0f697a 漂移前 /
  不同 esbuild 下构建的；本 lane 以 f0f697a + port 重建结果 `af602d8d...` 为准。
- 三条 bundle 身份：

| bundle | sha256 | 用途 |
|---|---|---|
| 生产 pin（当前） | `a5d02238...` | 现网 / 旧对照 |
| pin 谱系热修（colab-lab artifact） | `a452473b...` | 不换谱系的即时热修 |
| bridge source-variant（本 port） | `af602d8d...` | bridge 合并后的源谱系目标 |

## 4. Pin 切换任务书（本 lane 不执行）

### 4.1 当前 pin 事实（raw 回读，HTTP 200）

| 位置 | 当前值 | 备注 |
|---|---|---|
| `bridge-artifacts` `pi-acp-pkg.cjs` | 实际 `a5d02238...` | 608639 bytes |
| `bridge-artifacts` `pi-acp-pkg.cjs.sha256` | `c3834966...` | **与文件实际 sha 不一致（预存遗留）** |
| bridge `internal/artifact/agents.json` `pi-acp-pkg.sha256` | `c3834966...` | 同上，切换时必须一起修 |
| colab-lab `harness/artifacts-colab.json` `pi-acp-pkg.sha256` | `a5d02238...` | |
| colab-lab `harness/modelscope_lease.py` `PI_ACP_PKG_SHA256` | `a5d02238...` | |

### 4.2 目标与步骤（建议 source 谱系 `af602d8d...`）

1. 先在独立 merge lane 把本 prep 分支合入 bridge main（本 lane 不做）。
2. 从合并后的 main 重跑 `scripts/build-pi-acp-pkg.sh`，确认产物 sha；若 main 再漂移，
   重新记录并以新 sha 为准（不要照抄 `af602d8d`/`08c5641a`）。建议同时 pin esbuild 版本，
   或在任务书中记录构建时 esbuild 精确版本，避免 sha 不可复现。
3. 把 `pi-acp-pkg.cjs` 上传 `bridge-artifacts`，把 `pi-acp-pkg.cjs.sha256` 改成**文件实际 sha**；
   raw URL 回读 `sha256sum` 必须与 pin 一致（同时修掉 `c3834966` 预存不一致）。
4. 更新 bridge `internal/artifact/agents.json` 的 `pi-acp-pkg.sha256` 为新 sha（与上一步同值）。
5. 更新 colab-lab `harness/artifacts-colab.json` 的 `pi-acp-pkg.sha256` 和
   `harness/modelscope_lease.py` 的 `PI_ACP_PKG_SHA256` 为新 sha；URL/dest 不变。
6. 部署/重启受影响执行端；核对 `/work/pi-acp-pkg.cjs` 磁盘 sha == pin == artifacts raw sha；
   ACP 握手成功。
7. 验证：用部署后的 bundle 跑本报告 2.2 的 7 用例矩阵（含 base 对照），再做真实 pi
   1.5.2/1.8.0 重试探针（recover 必须越过退避期、exhaust 必须可见错误，不提前 turn_end）；
   观察一个窗口后收尾。

### 4.3 回滚

- 保留现网 `a5d02238...` bundle 与旧 pin 文件；任一步失败即回滚 pin 三处
  （bridge-artifacts sidecar、bridge agents.json、colab-lab 两文件），重启后按旧 sha 验证。

## 5. 结论与遗留

- 结论：bridge f0f697a 上 source-variant 端口可 5/5 命中，merge-tree 0 冲突；
  bridge 全量 47 ok/0 FAIL 双侧一致；colab-lab 7 用例矩阵在 pin 谱系热修与
  bridge source-variant 两条 bundle 上均全绿。具备进入独立 merge lane 的条件。
- 预存遗留（必须在 pin 切换时一并修）：`bridge-artifacts` sidecar 与
  bridge `agents.json` 写的是 `c3834966...`，而实际文件是 `a5d02238...`。
- 工具链风险：`scripts/build-pi-acp-pkg.sh` 未 pin esbuild；bundle sha 会随工具链变化。
- 语义关注：`turnEmpty` 是 bridge main 相对 colab-lab base 的新增状态，端口已保留；
  live 验证时补 empty-turn/silent-interrupt 回归。
- 未做（按分支-only 约束）：未合 main、未部署、未上传 bridge-artifacts、未改任何 pin。

## 6. 推送回读

- 检查点提交：`f66368a`（18e733a 旧检查点 `5b34349` 重放到 f0f697a）。
- Port 提交：`69bf93f`（仅 dist，+113/-2）。
- 本报告提交：见远端分支头（docs-only）。
- 远端分支：`merge/piacp-settled-mergeprep-20261206`；`git ls-remote` 回读见 closeout。
- bridge main 保持 `f0f697a16d4da83d03f7e14d63e65c1c700774bb`，本 lane 未写 main。

PIACP-RETRY-MERGEPREP-DONE
