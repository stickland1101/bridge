# bridge pi-acp settled 抑制加固 + bundle 重建 repin — 终稿

Status: DONE（分支-only：未合 main、未部署、未动生产运行实例）
Lane: fresh relay（前任执行容器多次租约迁移中断，本 lane 在新租约容器接续；
已推送检查点未重做，本地未提交产物以远端分支现状为准重建）

## 0. Gate0（实测）

- 显式远端（未从租约文件推断）:
  - bridge `https://github.com/stickland1101/bridge.git`
  - bridge-artifacts `https://github.com/stickland1101/bridge-artifacts.git`
  - colab-lab `https://github.com/stickland1101/colab-lab.git`
- 凭据：`mkdir -p ~/.config/git`；`/work/credstage/.git-credentials` ->
  `~/.config/git/credentials`，`chmod 600`（397 bytes），
  `git config --global credential.helper store`。凭据值未打印、未落盘到仓库。
- 连通性：三显式远端 `git ls-remote` 均 rc=0（自证）。
- 取仓：独占目录内 `git init` + 显式 `remote add origin` +
  `sparse-checkout init --no-cone` + `fetch --filter=tree:0 --no-tags origin <ref>`；
  未用 raw 全量 clone、未用 `blob:none`、未用 `fetch --all`。
- 骨架检查点先推：`adc496e`（docs skeleton）-> `ls-remote` 回读一致；
  源码守卫提交 `b07864e`、repin 提交 `b3092f0` 依次推送回读（见 §7）。

## 1. 基线登记与 main 漂移

| ref | lane 起始基线（自回读） | 本 lane 终稿时现头 |
|---|---|---|
| bridge `refs/heads/main` | `3034f0738a0a76bacf5b0dc7d16c18d42f030ae2` | `ac2f6789816265daebbde3f45e12d33f791aa1f9`（lane 期间漂移） |
| bridge-artifacts `refs/heads/main` | `04ac1ccf451fbd27224b7d901660be3b9e8710be` | `04ac1cc`（未漂移） |
| colab-lab `refs/heads/main` | `11ea578d2f64b4b2aa631f9b6ca573024006eb4c` | `11ea578`（未漂移） |

- bridge main 漂移不影响本 lane 表面：现 main 的
  `deploy/docker/pi-acp-mcp-patched-dist.js` sha256 仍为
  `081e5c7d1cad92c50b92f1522be414d7871303f0ceea43201a3d5e17ddef947c`、
  `internal/artifact/agents.json` sha256 仍为
  `d7c9fb723b0c9ada9aac46a35798bae890365a6cbca05bdf4555b17b0cbe69c0`
  （双侧回读一致）；守卫分支基于起始基线 `3034f07`，合入刀须在合入时
  main 上重跑锚点/矩阵（见 §8）。
- 背景沿用已查实结论不重查：生产 bundle `a5d02238...`（bridge-artifacts
  `04ac1cc`，608639 bytes）无 `retryPending`，含 `settleFallback`（7 处）；
  抑制源码已合 bridge main，但重建 bundle 从未 pin/部署；pin-align 候选
  `7efc1846` 的对齐目标 `a5...` 是旧 bundle，本 lane 新 sha 取代之（§5）。

## 2. 源码加固（bridge 分支 `fix/piacp-settled-retry-guard-20261206`，提交 `b07864e`）

文件：`deploy/docker/pi-acp-mcp-patched-dist.js`（+20 行，dist sha256
`c95b6949e65dc8a6a51b27b7a48c5bfedefe1e963f2e4e08a3f50ea35fbd5a4b`，
`node --check` rc=0）：

1. `agent_settled` 处理入口：`retryPending && !retryExhausted && !cancelRequested`
   时抑制 settle——重新 `armRetryWatchdog()` 后 break，不清 `retryPending`、
   不取消看门狗、保留 `pendingTurn`。
2. `settleTurn()` 入口同守卫：同条件时重 arm 看门狗并 return（不 settle、
   不动 `pendingTurn`）；`retryExhausted` / `cancelRequested` 除外，
   仍走原可见错误 / cancelled 路径。
3. 其余路径（`auto_retry_start` 置位+arm、`auto_retry_end` 清 pending/
   失败置 exhausted、看门狗置 exhausted 后 settle）未改。

## 3. Bundle 重建（执行端，禁控制面构建）

- 命令：`bash scripts/build-pi-acp-pkg.sh <outdir>`（在本 lane 租约容器，
  分支工作树 `b3092f0` 的 dist 上执行；控制面未构建）。
- 工具链：node **v22.23.4**、npm **10.8.2**、esbuild **0.28.2**
  （脚本未 pin esbuild，构建时 `npm view esbuild version` = 0.28.2）、
  pi-acp **0.0.35**、patched dist sha256 `c95b6949...`。
- 规范产物（已推 bridge-artifacts 分支的文件本体，即矩阵所测文件）：

| 项 | 值 |
|---|---|
| sha256 | `306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d` |
| 字节数 | 615100 |
| `grep -c retryPending` | 10（>0） |
| `grep -c settleFallback` | 0 |
| `node --check` | rc=0 |

- 不可复现性登记（实测）：同工具链同 dist 在不同容器/时刻 rebuild，
  产物 sha/字节数漂移（例：615100B 本次 vs 另一构建 614150B 且 sha 不同）。
  脚本未 pin esbuild 且依赖树未锁；后续合入/部署一律以已推送文件本体
  sha256 为准，不得照抄本文 sha 后自行重建冒充（重建即新 sha，须重新走 repin）。

## 4. Settled 矩阵 8/8（对规范 bundle）

矩阵面：`tests/test_piacp_retry_settled.py` + `tests/piacp_acp_client.py` +
`tests/fixtures/piacp_mock_pi.mjs` + `tests/fixtures/piacp-retry/*.json`
（源自 colab-lab `fix/piacp-retry-settled-20261205` @ `b8874478` 的 7 例套件，
本 lane 新增 `settled_in_backoff_180.json` 与第 8 例）。
同步落盘位置：bridge 分支（`b3092f0`）与 colab-lab repin 分支（`f667dc6`）各一份。

第 8 例 `test_settled_inside_retry_backoff_suppressed`：
`auto_retry_start` -> `agent_end{willRetry:true}` -> `agent_settled`
（断言不 settle：prompt 完成时机须越过整个退避窗口）-> `auto_retry_end{success:true}`
-> `agent_start` -> 成功回合 -> `agent_settled`
（断言恰好 settle 一次 `end_turn`，无 error meta）。

- 对规范 bundle（`PIACP_BUNDLE=<306bec7f 文件>`，`PIACP_BUNDLE_BASE=<a5 文件>`）：
  **8 passed in 105.85s**（plain / pre-fix-base / exhaust152 / exhaust180 /
  recover152 / recover180 / settled-in-backoff / wedged 全过）。
- 对照（证明第 8 例有效）：对旧 a5 bundle 单跑第 8 例 **FAILED**
  （`session/prompt completed after 194ms`，退避窗口内误收尾）。
- 执行注记：本容器多 lane 并发（load 高），逐例跑与全量跑结果一致（8/8）；
  `node --check` 对 dist 与 bundle 均 rc=0。

## 5. Repin 三处（三仓 sha 一致并回读自证）

新目标 sha256：`306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d`
（取代 pin-align 候选 `7efc1846` 对齐的旧 `a5...` 目标——合入刀改 pin 时
以本 sha 为准，不得再对齐 a5）。

| 处 | 位置 | 分支 / 提交 |
|---|---|---|
| 1 | bridge `internal/artifact/agents.json` 的 `pi-acp-pkg.sha256`：`c3834966...` -> `306bec7f...` | `fix/piacp-settled-retry-guard-20261206` @ `b3092f0` |
| 2 | bridge-artifacts `pi-acp-pkg.cjs` 换新文件本体（615100B）+ `pi-acp-pkg.cjs.sha256` 改为文件实际 sha `306bec7f...`（顺带修复预存 `c3834966` sidecar 不一致） | `fix/piacp-bundle-repin-20261206` @ `17a8540` |
| 3 | colab-lab `harness/artifacts-colab.json` 的 `pi-acp-pkg.sha256`：`a5d02238...` -> `306bec7f...` | `fix/piacp-bundle-repin-20261206` @ `f667dc6` |

- 文件面自查登记（colab-lab）：`harness/modelscope_lease.py` 的
  `PI_ACP_PKG_SHA256` 与 `artifacts-colab.json` 同源同 sha（其文件注释明示），
  同步改为 `306bec7f...`（`f667dc6`），避免同仓双 pin 分裂；其余引用面
  （URL/dest）未动。
- 三处一致性：bridge `agents.json` pin == artifacts 文件 sha256 ==
  artifacts sidecar == colab `artifacts-colab.json` pin ==
  colab `modelscope_lease.py` pin == `306bec7f...`（回读见 §7）。

## 6. Go 侧

- 工具链：go1.27.4 linux/amd64（官方 tarball sha256
  `7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840`，与官方版本一致）；
  `CGO_ENABLED=0 GOFLAGS=-mod=mod GOPROXY=off`，模块/编译缓存复用同容器既有
  go1.27.4 缓存（内容寻址，不改变被测源码），`-count=1` 关缓存。
- artifact 定向测试（双侧同步重跑，基线 = 分支基 `3034f073`）：

| 侧 | 命令 | 结果 |
|---|---|---|
| head `b3092f0` | `go test -count=1 ./internal/artifact/...` | **ok 2.297s，rc=0** |
| base `3034f073` | 同上 | **ok 1.788s，rc=0** |

- 全量双侧失败集对账：`go test -count=1 -timeout 20m -json ./...` 双侧逐名
  （`Package\tTest`）比对，基线同步重跑（不预设结果）：

| 侧 | pass 用例 | skip | fail | 包（见名） |
|---|---|---|---|---|
| head `b3092f0` | 1843 | 7 | 1（见下注） | 51 |
| base `3034f073` | 1844 | 7 | **0**（`BASE_RC=0`） | 51 |

  原始集合差：包集合对称差 **0**；失败集对称差 1、通过集对称差 1，
  同为 `cmd/bridge\tTestDashDeployScriptsDoNotInlineCredential`。定性：
  head 全量当时本工作树 sparse 面缺 `deploy/dash-tasks-keepalive.sh`
  （`open ../../deploy/dash-tasks-keepalive.sh: no such file`），属取仓面
  缺文件而非代码失败；补齐 `deploy/**` 后该单测双侧均 PASS
  （head 0.130s / base 0.085s），且 head `cmd/bridge` 整包复跑 PASS
  （29.111s，rc=0）。校正后双侧失败集均为 ∅，**失败集对称差 = 0**；
  本分支 Go 源码面（除 `agents.json` pin 外）与基线一致，无新增失败。

## 7. 推送回读

| 分支 | 头 |
|---|---|
| bridge `fix/piacp-settled-retry-guard-20261206` | `b3092f0` + 本报告终稿提交（push 后 `ls-remote` 回读） |
| bridge-artifacts `fix/piacp-bundle-repin-20261206` | `17a8540854a8acb09fe2eb8954144b1964e34e61` |
| colab-lab `fix/piacp-bundle-repin-20261206` | `f667dc64ca6bb076f8cc0766786075ec37c9cbdc` |
| bridge `main` | 本 lane 未写（起始 `3034f073`，期间漂移至 `ac2f6789`，非本 lane） |

三处 sha 终稿回读（本地三仓 checkout 均取自上述远端分支头）：
bridge `agents.json` pin、`pi-acp-pkg.cjs` 文件 sha256 与 sidecar、
colab 双 pin 五处均为 `306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d`。

## 8. 合入刀改 pin 目标与部署清单（本 lane 不执行）

合入条件（合入刀执行）：
1. 在合入时 main 上重跑：dist 锚点（`retryPending` 守卫两处）、
   `node --check`、 settled 矩阵 8/8（对 `306bec7f` 文件本体）、
   Go 双侧失败集对账；不得复用本文旧数值当门禁。
2. 合入对象：bridge `fix/piacp-settled-retry-guard-20261206`（含 dist 守卫 +
   agents.json pin + 矩阵 suite + 本报告）、bridge-artifacts
   `fix/piacp-bundle-repin-20261206`（bundle 本体 + sidecar）、
   colab-lab `fix/piacp-bundle-repin-20261206`（双 pin + 矩阵 suite）。
   三仓合入后 pin 目标统一为 `306bec7f...`（取代 pin-align 的 a5 目标）。

部署清单（部署 lane）：
1. **spec sha / registry 同步**：三处 pin 合入后，raw URL 回读
   `bridge-artifacts/main/pi-acp-pkg.cjs` sha256 必须 == `306bec7f...`；
   bridge `agents.json`、colab `artifacts-colab.json` 与
   `modelscope_lease.py` 三处同步核对（本 lane 分支态下 URL 仍指向
   artifacts `main`，合入 artifacts 分支后才生效）。
2. **agent 缓存重播种**：重启受影响执行端并清/重播种 artifact 缓存
   （旧 `a5d02238` / `c3834966` 缓存不得残留命中），核对磁盘
   `/work/pi-acp-pkg.cjs` sha256 == pin == raw sha，ACP 握手成功。
3. **GHCR 镜像**：bridge main 合入触发的既有 `docker.yml` 构建
   （relay/control/executor 三镜像）须在新 main 上成功出图并被部署引用；
   本 lane 未合 main，故未触发/未验证该构建（构建 != 部署）。
4. **step6 重试注入真会话判据**：真 pi 会话注入可重试上游失败后——
   重试横幅（`Retrying (attempt N/M ...)`）出现后全程 session/prompt
   保持 `prompting`（退避窗口内零 `turn_end`、零提前 `agent_settled`
   收尾）；真完成时只发一次 `turn_end`/`end_turn`。观察窗口内
   （建议 >=30min 或 >=50 次 turn）误发提前收尾计数须为 0
   （对照基线：conv>=3600 误发率 55/203，conv3813 实证）。
5. 回滚：保留旧 `a5d02238` bundle 与旧 pin 面；任一判据不符即回滚
   三仓 pin 至旧值并按旧 sha 复验。

## 9. 遗留与风险

1. **bundle 不可复现**：`scripts/build-pi-acp-pkg.sh` 未 pin esbuild、
   依赖未锁，rebuild sha 漂移（实测）。本 lane 规范 sha 只对
   已推送文件本体成立；建议部署 lane 顺手 pin esbuild 版本与 pi-acp
   依赖树，或接受"文件本体即事实"并禁止重建冒充。
2. **main 漂移**：bridge main 在 lane 期间 `3034f073` -> `ac2f6789`；
   本 lane 表面（dist/agents.json）回读未变，但合入刀仍须在当时 main
   重跑门禁（§8.1）。
3. **矩阵覆盖边界**：8/8 为离线 mock-pi 事件流矩阵（含 a5 对照复现）；
   live 真 pi 重试行为以 §8.4 step6 判据为准（本 lane 不部署、不跑 live）。
4. **watchdog 与守卫的相互作用**：`agent_settled` 抑制时重 arm
   180s 看门狗；正常 retry 的 `auto_retry_end` 会取消之；wedged 由
   看门狗以可见错误收尾（矩阵 wedged 例已覆盖，env 可调至秒级验证）。

PIACP-SETTLED-GUARD-DONE
