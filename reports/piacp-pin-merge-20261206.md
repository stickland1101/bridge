# bridge pi-acp pin 对齐合入报告（20261206，串行 main 写者，只合入不部署）

- 显式远端（唯一认，未从租约文件推断）：`https://github.com/stickland1101/bridge.git`
- 候选：`fix/piacp-pin-align-20261206` @ `7efc1846c517b93468c9c67ffbb4529cc9293ffc`（3696 DONE `PIACP-PIN-ALIGN-DONE`）
- 第6步复验：`verify/piacp-pin-align-step6-20261206` @ `124e3c73ad98a9f6bc5457ffcbe4f48c5dd792c3`
  （3731 `PIACP-PIN-ALIGN-STEP6-PASS`；三处 `a5d02238` 对齐、47 包 1824 pass/0 fail
  对称差 0、对旧 main merge-tree 0 冲突）
- 前提 main：`287abdf3a43b0182abc88051c1b50ae6a19d3cbc`（3812 runtime 合入已落地，本刀串行承接；
  序 runtime→pin→ui→flake）。执行中 main 曾漂移，见 §2 停手重对账（落点基线改为漂移后 main，逐项登记、不预设）。
- 检查点/骨架分支：`merge/piacp-pin-align-20261206`（骨架时点不存在，本刀先建先推防双写）
- 本刀纪律：本仓（bridge）串行 main 唯一写者；只合入不部署；未部署、未重启容器、未本地打包 Docker；
  禁 force-push（全部推送为新建分支或 FF，见 §6）；禁 `blob:none`、禁全量 clone（取仓见 Gate0）；
  此前复验法（3731 PASS）与 gated 等待法（3812 在飞时改排其后）之后，本刀改合入法。

## Gate0（PASS）

- `mkdir -p ~/.config/git` rc=0；从 `/work/credstage/.git-credentials` 复制凭据文件到
  `~/.config/git/credentials` 并 `chmod 600`（凭据值永不回显、未落盘入报告）；
  `git config --global credential.helper store` rc=0。
- `timeout 60 git ls-remote https://github.com/stickland1101/bridge.git HEAD` rc=0，
  回读 `HEAD` = `287abdf3a43b0182abc88051c1b50ae6a19d3cbc`，自证通过后才开工。
- 四头回读（同式 ls-remote rc=0）：main=`287abdf3a43b0182abc88051c1b50ae6a19d3cbc`、
  candidate=`7efc1846c517b93468c9c67ffbb4529cc9293ffc`、
  verify=`124e3c73ad98a9f6bc5457ffcbe4f48c5dd792c3`、
  `merge/piacp-pin-align-20261206` 不存在 —— 与任务书前提逐字一致，无漂移。
- 独占克隆：`/work/bridge-piacp-pin-merge-20261206`（路径含本任务名、开工前不存在、未复用他人目录），
  `git clone --filter=tree:0 --no-checkout --sparse <显式 URL>`；骨架阶段 sparse 仅
  `reports`/`internal/artifact`/`.github/workflows`，rebase 与测试前 `sparse-checkout disable`
  按需取 blob。工作端 hostname `6057fc005b13`。

## 1 骨架先行与初次 rebase（对前提 main `287abdf`，后被 §2 漂移取代）

- 自 `287abdf` 建 `merge/piacp-pin-align-20261206` 并加入本报告骨架，首推
  `0b3dfeb9eab624dcb1a1d8b471acdc2cdf274a2a`，显式远端 ls-remote 回读一致后再干活（防双写）。
- merge-base（候选↔main）=`7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`。
  候选增量仅 3 文件：`.github/workflows/piacp-pin-align-gate.yml`（A）、
  `internal/artifact/agents.json`（M，pin 一行）、`reports/piacp-pin-align-20261206.md`（A）；
  `7b4adb2..287abdf` 的 main 侧 52 文件与候选 3 文件交集为空（`comm -12` 实测为空）。
- `git merge-tree --write-tree --name-only <287abdf> <7efc1846>` rc=0、树
  `dc9e2e042c61e951d96c77c2a7830fccfa40cafd`、0 冲突；
  `git merge-tree ... <骨架头> <7efc1846>` rc=0、树
  `93f209d5b8505084aec4c2c7db6dc49ba35f0940`、0 冲突。
- 候选 4 提交 rebase 到 `287abdf`（tmp 头 `f879b254548a188079fdf73ecc22a6df7fe0b271`）rc=0 零冲突，
  结果树与上行 merge-tree 预测 `dc9e2e04…` 逐字一致；再叠骨架提交于 merge 分支得检查点段头
  `103efc120cf569b6e9e06d5df178f5a1fdd02bc8`（树 `93f209d5…`，与骨架口径 merge-tree 一致），
  已 FF 推 merge 分支并 ls-remote 回读一致（分段推送，见 §6）。
- 对 `287abdf` 基线的双侧全量（方法同 §3）首跑：基线与检查点段头均 rc=0、47 ok / 0 FAIL /
  4 `[no test files]`，失败集对称差 0。该对账在 §2 漂移发现后**作废为落点依据**，仅登记备查；
  落地以 §2/§3 对漂移后 main 的重对账为准，不以过期基线冒充现行结论。

## 2 漂移停手与重对账（落点基线 `287abdf` → `ac2f678`）

- 漂移发现时点：§1 检查点段头推 merge 分支后、拟推 main 前复核 ls-remote 时，
  main 已由外部串行写者从 `287abdf3a43b0182abc88051c1b50ae6a19d3cbc` 前进至
  `ac2f6789816265daebbde3f45e12d33f791aa1f9`（server-flake 合入：`a9758d1` fix +
  `94a0ba3` skeleton + `4a8b31b` merge + `ac2f678` final report，共 4 提交）。
  按任务书「漂移则停手重对账」在该时点停手：未对过期基线推 main、未预设新头可直合。
- 漂移面：`287abdf..ac2f678` 共 4 文件——`internal/server/lifecycle_test.go`、
  `internal/server/server.go`、`reports/server-flake-fix-20261206.md`、
  `reports/server-flake-merge-20261206.md`；与候选增量 3 文件交集为空（`comm -12` 实测为空）。
- 重对账 merge-tree（只读复核）：`ac2f678` vs 候选 `7efc1846` rc=0、树
  `f449a4fd85bf003c3d3ce6ae42c5e4886711480d`、0 冲突；
  `ac2f678` vs 检查点段头 `103efc1` rc=0、树
  `cfe9ad8302805095aacf83e220025d4dcb247d85`、0 冲突。
- 重对账 rebase 复演：自 `ac2f678` 先叠骨架提交、再按序重放候选原 4 提交
  （`8a8cdf2`/`2ffa8e1`/`6f6361b`/`7efc1846`），得 tmp 头
  `4ca008161f1b54e55f0bbbfc7cea38e6f64b59b5`，树 `cfe9ad83…` 与上行 merge-tree 预测逐字一致、零冲突。
- 落地头承接：为保持已推检查点段的 FF 链且不 force-push，在 merge 分支上以
  `--no-ff` 合入漂移后 main `ac2f678`（ort rc=0、零手工解冲突、未改一行代码），
  得落点合并头 `fcf1f89403f947fbe776a431823fb2c6827c2ae5`，双亲为 `103efc1` + `ac2f678`，
  结果树 `cfe9ad83…` 与 rebase 复演树逐字一致。
  即：候选补丁集对现行 main 的 rebase 结果与落地头树等价，落地提交图额外保留
  骨架/检查点段与漂移合入的完整审计链。
- 落点 diff 面：`ac2f678..fcf1f89` 共 4 文件、271+/1- = 候选 3 文件
  （workflow +105、agents.json pin 一行、pin-align 报告 +121）+ 本合入报告骨架 1 文件（+44）。
  `sched.json`/启用门、`internal/server/**`（flake 面）、dist 文件均不在本刀 diff 内。

## 3 双侧全量对账（落点口径：`go test -count=1 ./...`，基线 `ac2f678` vs 合并头 `fcf1f89`）

- 执行面：仅租约执行端 `6057fc005b13`；控制面未编译/未测试。
  工具链 `/tmp/goroot/bin/go`（go1.27.4 linux/amd64），`GOTOOLCHAIN=local`、`GOMAXPROCS=2`，
  独占缓存 `GOCACHE=/tmp/piacp-pin-merge-gocache`、
  `GOMODCACHE=/tmp/piacp-pin-merge-gomodcache`、`GOPATH=/tmp/piacp-pin-merge-gopath`
  （`-count=1` 仍全量执行每测）。顺序：先基线后合并头，跑前 ls-remote 复核
  main=`ac2f678`、候选/verify 未变、merge 检查点=`103efc1`。
- 基线（@`ac2f678`）：**rc=0，47 ok，0 FAIL 包，0 个 `--- FAIL:`，4 个 `[no test files]`**
  （`internal/artifact ok 0.201s`、`internal/relay ok 0.245s`、`internal/server ok 30.329s`）。
- 合并头（@`fcf1f89`）：**rc=0，47 ok，0 FAIL 包，0 个 `--- FAIL:`，4 个 `[no test files]`**
  （`internal/artifact ok 0.186s`、`internal/relay ok 0.425s`、`internal/server ok 29.837s`）。
- 程序化对称差：失败集（FAIL 包名 ∪ `--- FAIL:` 测试名）双侧均为 ∅，
  **对称差 0**；ok 包集双侧各 47 且集合对称差 0；包条目集合（含 4 个无测试文件包）双侧相同。
- flake 登记：落点双侧首跑均无失败，未触发隔离复跑，未改任何测试。
  既有登记在案的时序 flake（候选 lane run1 与第6步对照中出现过的
  `internal/relay.TestRelayDisconnectLogsLiveStreams`，见候选 §3/第6步 §2）
  在本刀 §1 与 §3 共四次全量运行中均未复现（relay 包四次均 ok），
  仅按既有登记引用、不冒充本刀实测、亦不越界修复（该面属后续 flake lane）。

## 4 三处 pin 断言（逐处 grep 回读，钉死值 `a5d02238…630b`）

全值：`a5d0223886245cfc848efdfd2057c275423e028fd4d13c914c00f6e19326630b`（608639 bytes 谱系）。

| 面 | 来源（本刀回读） | 值 | 判定 |
|---|---|---|---|
| agents.json（bridge，合并面） | 落点头 `fcf1f89` / 远端 main 同头 `internal/artifact/agents.json:28` `pi-acp-pkg.sha256`（`grep` 命中、url/dest 与 main 同、仅 sha 一行差） | `a5d02238…630b` | = 钉死值 ✅ |
| sidecar（bridge-artifacts fix 面） | `bridge-artifacts` fix 分支 `bbfd87e887a94bdadcf2b57d97c0d08feda27482` 的 `pi-acp-pkg.cjs.sha256`（raw 回读 + `sha256sum -c` 对实际文件 rc=0 `OK`） | `a5d02238…630b  pi-acp-pkg.cjs` | = 钉死值 ✅ |
| 实际 bundle 文件 | `/work/pi-acp-pkg.cjs` 现场复算 + bridge-artifacts main raw 文件复算，`cmp` rc=0 | `a5d02238…630b`，608639 bytes | = 钉死值 ✅ |

- 分栏登记（不混同）：bridge-artifacts **main** 头 `04ac1ccf451fbd27224b7d901660be3b9e8710be`
  的 sidecar 仍为旧登记 `c3834966…`（stale 预期态，artifacts main 非本刀写面：
  本刀只写 bridge main，artifacts 仓仅只读核验、未推任何 ref）；
  上表 sidecar 行按实施/复验 lane 同口径取 artifacts fix 分支面（`bbfd87e`）。
  bridge 侧 agents.json 合入 main 后即与实际分发文件一致，消除 bridge 登记面的功能性不符
  （第6步 §3 已静态判定合入前 main spec 必然 `sha256 mismatch`，本刀未触发 ensure/下载、未部署）。

## 5 同步面分栏登记（只核对，不写他仓 main）

### 5.1 colab-lab 侧（main 写者 3829 在飞，本刀不写）

- 只读回读（tree:0 探针克隆 `/tmp/piacp-pin-merge-colab-probe-20261206` + 显式 ls-remote）：
  colab-lab main 探针时点与终稿前复核均为 `11ea578d2f64b4b2aa631f9b6ca573024006eb4c`（期间未变）。
- pin 面（main `11ea578d`）：`harness/artifacts-colab.json:30` pi-acp-pkg sha256 =
  `a5d02238…630b`；`harness/modelscope_lease.py:635` `PI_ACP_PKG_SHA256` = `a5d02238…630b`。
  两处本已对齐旧 bundle 钉死值，本刀未动其任何文件、未推其任何 ref。

### 5.2 3822 新 bundle repin 面 vs 本刀旧 bundle 对齐面（分栏，不混同）

| 面 | bundle sha256 | 本刀动作 |
|---|---|---|
| 本刀：旧 bundle 对齐面（3696/3731 谱系） | `a5d0223886245cfc848efdfd2057c275423e028fd4d13c914c00f6e19326630b`（608639 bytes） | bridge agents.json 合入 main 至此值并全量对账（§3/§4）；不提前改 pin 到任何新 bundle |
| 3822：新 bundle repin 面（任务书前提） | `b42489eb…`（前缀值，独立 lane 面） | 不在本刀合并头内：落点头 agents.json `grep b42489eb` 无命中，本刀未登记、未合入、未改 pin 至该值 |
| repin 分支可读面（只读登记，与上行分开） | bridge-artifacts `fix/piacp-bundle-repin-20261206` @ `17a8540854a8acb09fe2eb8954144b1964e34e61` sidecar 与 bundle 实测同为 `306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d`（615100 bytes）；colab-lab `fix/piacp-bundle-repin-20261206` @ `f667dc64ca6bb076f8cc0766786075ec37c9cbdc` 两 pin 文件同为 `306bec7f…` | 仅登记分支头与现读值，未合入本刀、未写其 main；与任务书 `b42489eb` 前缀面不冒充同值、不混同谱系 |

## 6 推送回读（分段、全 FF、无 force）

| 段 | 动作 | 回读 |
|---|---|---|
| 骨架 | `0b3dfeb9…` 推 `merge/piacp-pin-align-20261206`（新建分支） | ls-remote = `0b3dfeb9…`，main 仍 `287abdf` |
| 检查点段 | `103efc120cf569b6e9e06d5df178f5a1fdd02bc8` FF 推 merge 分支（`0b3dfeb..103efc1`） | ls-remote 一致；main 此时已漂移至 `ac2f678`（§2，未推 main） |
| 重对账段 | `fcf1f89403f947fbe776a431823fb2c6827c2ae5` FF 推 merge 分支（`103efc1..fcf1f89`） | ls-remote：merge=`fcf1f89…`、main 仍 `ac2f678…` |
| 合入 | 一次 FF 推 main（`ac2f678..fcf1f89`，`HEAD:refs/heads/main`，禁 force 未触发） | ls-remote：`HEAD`=main=`fcf1f89403f947fbe776a431823fb2c6827c2ae5`、merge 同头、候选 `7efc1846…` 未变、verify `124e3c73…` 未变 |
| 本报告 | 本 docs 提交随后 FF 推 merge 分支与 main | 以该次推送后 ls-remote 回读为最终 main 头（文件内不自引用，见 lane 收尾回执） |

- 范围纪律：只合入不部署；未重启任何容器/进程；未本地打包 Docker；未改启用门；
  候选分支 `7efc1846` 本身未改写；verify 分支未动；bridge-artifacts 与 colab-lab 两仓
  本刀未写任何 ref（探针克隆只读）；构建/测试只在执行端租约环境，未用控制面构建。

## 7 结论

| 项 | 裁决 | 一句话证据 |
| --- | --- | --- |
| Gate0 | PASS | 凭据复制 chmod 600（值未回显）、helper store、ls-remote rc=0；四头与前提一致、骨架 `0b3dfeb` 先推回读一致 |
| 合入 | PASS（附漂移重对账） | 对 `287abdf` rebase rc=0（树 `dc9e2e04…`）；漂移至 `ac2f678` 后停手重对账：merge-tree rc=0（树 `cfe9ad83…`）、rebase 复演树逐字一致、落点头 `fcf1f89` 树同为 `cfe9ad83…`，与漂移面文件交集为空 |
| 双侧全量 | PASS | 落点口径基线 `ac2f678`/合并头 `fcf1f89` 同命令 `go test -count=1 ./...` 双侧首跑均 rc=0（47 ok / 0 fail / 4 无测试文件），失败集对称差 0、ok 包集对称差 0；无 flake 未改测试（§1 对旧基线结果已登记但不作落点依据） |
| pin 三处 | PASS | agents.json（合并 main）=`a5d02238…`、sidecar（artifacts fix `bbfd87e`，`sha256sum -c` OK）=`a5d02238…`、实际 bundle 文件（本地/raw `cmp` 一致）=`a5d02238…`，逐处 grep 回读；artifacts main sidecar 与 colab/3822 面按 §4/§5 分栏登记 |
| 推送 | PASS | merge 分支三段 FF + main 一次 FF（`ac2f678..fcf1f89`）rc=0，ls-remote 回读 main=`fcf1f89…`（本报告 docs 提交随后 FF） |

**总体：pin 对齐已合入 bridge main，只合入不部署。**

PIACP-PIN-MERGE-DONE
