# bridge pi-acp settled 抑制 bundle 合入 — 报告（本轮主线合入刀，只合入不部署）

Status: DONE（bridge + bridge-artifacts 双仓合入 main 并推远端；不部署、不发版、不重播种缓存）
Lane: 串行 main 写者（本轮 bridge 仓唯一写者；合 bridge + bridge-artifacts，不合 colab-lab）
Hosts / 落点自证:
- 中断前（Gate0–Gate3 合并态首跑）：pi-remote executor `bfc9cc765b0e`（`PI_MODEL=stealth/tinsel-alpha`，`PI_PROVIDER=gptload`）。
- 网关错误（会话迁移：旧租约传输中断）发生在基线 0675356 重跑途中（2026-12-06T07:17Z 启动后中断）；旧落点克隆与 evidence 目录随落点丢失，远端骨架提交不受影响。
- 续办落点：会话迁移至 executor `f5c2db855c17`（无 `/work/credstage`、无旧克隆、无 GitHub 凭据），
  续办执行改走控制面 `hcss-ecs-47d5`（user `collin`，经 workspace control bash 通道）；
  凭据文件由控制面 `/tmp/credstage/.config/git/credentials` 拷至
  `HOME=/tmp/settled-merge-home-20261206/.config/git/credentials`（chmod 600，值从未打印）；
  独占克隆改置控制面 `/tmp/bridge-settled-merge-20261206`、`/tmp/bridge-artifacts-settled-merge-20261206`
  （任务原定 `/work/...` 目录在丢失落点上，本续办登记此偏差）。证据目录 `/tmp/settled-merge-evidence-20261206`（控制面）。
Remotes（任务显式给定，未从租约文件推断）:
- bridge `https://github.com/stickland1101/bridge.git`
- bridge-artifacts `https://github.com/stickland1101/bridge-artifacts.git`
- colab-lab（只读核对，不写）`https://github.com/stickland1101/colab-lab.git`

## 历史说明

- 同名分支 `merge/piacp-settled-merge-20261206` 既有头 `99d6f24` 是上一轮 settled 合入 lane 的检查点 0，
  其终稿已随 `2997360`/`de38791` 进 main（main 上本文件旧版）。本轮在该分支上续写骨架 `3e05dff`
  （中断前已推远端，见 §0；其内容为 Gate0+漂移+计划骨架版），终稿即本文件（提交推 main，git 历史保留旧版与骨架链）。
- 中断前本地合并提交 `9360edf136d917547f47c65a978acb2dd6e955cc` 只存在于丢失落点、未推远端；
  续办以相同双亲、相同决议确定性重建，tree 与之一致（见 §1），新合并提交 `2522651`。

## 0. Gate0（中断前落点实测 + 续办回读）

- 中断前：`mkdir -p ~/.config/git`；`cp /work/credstage/.git-credentials ~/.config/git/credentials`；
  `chmod 600`；`git config --global credential.helper store`（rc=0；凭据值未打印）；三显式远端 `git ls-remote` 均 rc=0：
  - bridge `main=067535629177905b5d0bd825dbadff720d260dc2`，`fix/piacp-settled-retry-guard-20261206=c14bbcde416bbab571b320909d9b3e031d7ab786`，
    `merge/piacp-settled-merge-20261206=99d6f24f3be622f31c0d2900c86d053db9626c43`，`fix/acp-pump-settle-grace-20261206=1d38a361cbc84a6f2fd8d69ee3c810613bd9564e`（本刀不动）。
  - bridge-artifacts `main=04ac1ccf451fbd27224b7d901660be3b9e8710be`，`fix/piacp-bundle-repin-20261206=17a8540854a8acb09fe2eb8954144b1964e34e61`。
  - colab-lab `main=11ea578d2f64b4b2aa631f9b6ca573024006eb4c`，`fix/piacp-bundle-repin-20261206=f667dc64ca6bb076f8cc0766786075ec37c9cbdc`（只读）。
- 骨架提交先推：`3e05dff2fa82f4233d15085d04dbfc1b003263fd`（续 `99d6f24`，父即 `99d6f24`），中断后回读远端同值。
- 续办回读（2026-12-06T07:32Z，控制面）：三远端 ls-remote 均 rc=0，bridge `main` 仍 `0675356`、候选仍 `c14bbcd`、
  merge 分支 `3e05dff`、artifacts `main=04ac1cc` / 候选 `17a8540`、colab `main=11ea578` / 候选 `f667dc6` 均未漂移；
  仅 pump 分支由其自身 lane 推进 `1d38a36 → b9fc2bb8fd9df2f805ee6b12b6936c64dbd7a938`（本刀未触碰，登记备查）。

## 1. 漂移与合并面

| 项 | 值 |
|---|---|
| 派发时 bridge main | `0675356` |
| 开工/续办 bridge main | `067535629177905b5d0bd825dbadff720d260dc2`（**无漂移**，无需输家 rebase；续办推送前再次回读仍为 `0675356`） |
| bridge 候选 | `fix/piacp-settled-retry-guard-20261206 @ c14bbcde416bbab571b320909d9b3e031d7ab786`（含 `b07864e` dist 守卫、`b3092f0` repin、终稿报告 `reports/piacp-settled-retry-guard-20261206.md`） |
| merge-base(candidate, main) | `3034f0738a0a76bacf5b0dc7d16c18d42f030ae2` |
| candidate diff 面（vs base） | 13 files, +898/-1（dist +20、agents.json pin、矩阵 suite/fixtures、实施报告） |
| 与 main 变更文件重叠 | 仅 `internal/artifact/agents.json`（main `a5d02238...` vs candidate `306bec7f...`，决议取 candidate pin）；merge-tree 预演仅该文件冲突 |
| bridge 合并提交（续办重建） | `2522651bb94dfce40dadfedaac3265a887d96d1b`，parents=`0675356`+`c14bbcd`，tree=`3c449c7423c4642adc8b4209a7e729462f67bdc8`；与 main diff = 上述 13 files +898/-1 |
| artifacts 候选 | `fix/piacp-bundle-repin-20261206 @ 17a8540`，基 `04ac1cc` = 合入时 artifacts main（bundle 本体+sidecar，目标 sha256 `306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d`） |
| artifacts 合并提交 | `403521bb4ff1461d822bace7cd09360c24779262`，parents=`04ac1cc`+`17a8540`，tree=`d846f585191455a00f58be3c198ce59bf5afe2ba`（= 候选 tree） |
| colab 候选（不合） | `fix/piacp-bundle-repin-20261206 @ f667dc64ca6bb076f8cc0766786075ec37c9cbdc` 双 pin；串行排队项见 §4 |

## 2. 合入门禁（在合入时 main / 合并树上重跑，不得复用实施报告旧数值）

### Gate1 — dist 锚点 retryPending 守卫两处在位；node --check（两落点同结果）

- `deploy/docker/pi-acp-mcp-patched-dist.js:1153`（`settleTurn()` 入口，函数在 :1147）与 `:1611`（`case "agent_settled"`，case 在 :1603）：
  均为 `if (this.retryPending && !this.retryExhausted && !this.cancelRequested)`。
- `node --check` rc=0；dist blob 合并树=`8017ec38a6a09c3fa264339e431b203251f45bdc` == 候选 `c14bbcd` blob（main 旧 blob `05c823a0...`）。
- bundle 本体（artifacts 候选提取）`node --check` rc=0，`retryPending` 出现 10 处。

### Gate2 — settled 矩阵 8/8 对 306bec7f 文件本体；旧 a5 对照例仍复现误收尾

- bundle 本体：artifacts 候选 `pi-acp-pkg.cjs` 提取件 sha256=`306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d`，615100 bytes，sidecar 同值。
- 旧 a5 本体：artifacts main（`04ac1cc`）`pi-acp-pkg.cjs` sha256=`a5d0223886245cfc848efdfd2057c275423e028fd4d13c914c00f6e19326630b`，608639 bytes，`retryPending` 0 处。
- 中断前落点（bfc9cc765b0e，如转录记录）：306 矩阵 **8 passed in 146.90s**（rc=0）；a5 单跑第 8 例 FAILED（182ms，<2800ms 下限，退避内误收尾复现）。
- 续办落点（hcss-ecs-47d5，python 3.12.16 / pytest 9.2.0，合并树 `2522651` 上复跑）：306 矩阵 **8 passed in 40.94s**（`PIACP_BUNDLE=...306bec7f.cjs PIACP_BUNDLE_BASE=...a5...cjs`，MATRIX_RC=0）；
  a5 单跑第 8 例 FAILED（116ms，`AssertionError: 116 not greater than or equal to 2800`，A5_CASE8_RC=1）。两落点结论一致：新 bundle 抑制退避内伪 settled，旧 a5 仍复现。

### Gate3 — Go 双侧全量失败集对账（基线=合入时 main 0675356，候选=合并后树，逐名对称差）

- 中断前落点：合并态全量 rc=0（51 pkgs，pass 1884 / fail 0 / skip 7）；基线首跑 cwd 误落 `/work/bridge`（eaab576）已作废（该跑在中断前即被识别，未用），正式基线跑在中断时未完成、evidence 随落点丢失。
- 续办落点（hcss-ecs-47d5，go1.27.4，`GOPROXY=https://proxy.golang.org,direct`，双侧均显式 `cd` 并回读 HEAD 后跑）：
  - 合并树 `2522651`：51 pkgs / 1891 tests，pass 1884 / **fail 3** / skip 4。
  - 基线 `0675356`（独立 worktree，HEAD 回读无误）：51 pkgs / 1891 tests，pass 1884 / **fail 3** / skip 4，rc=1。
  - **逐名对称差 = 0**：pass 集合差 0、fail 集合差 0、skip 集合差 0、pkgs 差 0、无 classification 迁移、无单侧独有测试。
  - 共同 3 例失败（双侧完全相同，均为控制面共享主机环境类，非本刀引入）：`cmd/bridge TestNewRelayGroupErrors`（`listen 127.0.0.1:18993: bind: address already in use`，控制面该端口被占）、`internal/server TestOrphanScanSkipsShared8787`（进程树未长全的时序类失败）、`internal/server TestRunRecordsTombstoneOnExit`（会话子进程未长出的时序类失败）。中断前落点同合并树为 0 失败，差异来源是落点环境而非树内容；双侧对账口径下失败集与基线一致，Gate3 通过。
  - 无「仓面缺文件类伪差」：双侧包面与测试面完全一致，未触发补齐重跑条款。

### Gate4 — 三处 pin 回读（均为 306bec7f）

- bridge（合并树 `2522651` / 远端 main）：`internal/artifact/agents.json` 中 `pi-acp-pkg` 条目 url=`https://raw.githubusercontent.com/stickland1101/bridge-artifacts/main/pi-acp-pkg.cjs`，sha256=`306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d`，dest=`/work/pi-acp-pkg.cjs`，mode=`0644`，required=false。
- artifacts：候选分支 `17a8540` bundle 本体 sha256=`306bec7f...`（615100 bytes），sidecar `306bec7f...  pi-acp-pkg.cjs`。
- colab-lab（只读，候选 `f667dc6`，未写）：`harness/artifacts-colab.json:30` sha256=`306bec7f...`；`harness/modelscope_lease.py:634-635` `PI_ACP_PKG_SHA256 = "306bec7f..."`（URL 同指 artifacts main raw）。双 pin 齐。

### Gate5 — artifacts 合入 main 后回读（ls-remote + 文件本体 sha256 双证）

- artifacts main 合并提交 `403521bb4ff1461d822bace7cd09360c24779262` 推送后 `git ls-remote` 回读 `main=403521b...`。
- 全新克隆回读：HEAD=`403521b`，`pi-acp-pkg.cjs` sha256=`306bec7f0942f065026ec678d5ab4a8fe6cb0c6bdc294afe57f8145ff7feea8d`（615100 bytes），sidecar 同值，`node --check` rc=0。
- 附带观察：合入前 artifacts main 的 sidecar（`c3834966...`）与其实体（`a5d02238...`）不一致，为既存漂移；候选 repin 同时更新本体+sidecar，合入后两者一致（本刀不另改）。

## 3. 合入与推送回读

- bridge：`0675356..2522651  main -> main` 推送 rc=0；推送后 ls-remote `main=2522651bb94dfce40dadfedaac3265a887d96d1b`，
  远端 main tree=`3c449c7423c4642adc8b4209a7e729462f67bdc8`，agents.json pin 与 dist 两锚点（:1153/:1611）在远端 main blob 上回读在位。
- bridge-artifacts：`04ac1cc..403521b  main -> main` 推送 rc=0（见 Gate5 双证）。
- 本报告：终稿提交后推 main（提交号见 git log；推送后 ls-remote 回读 main 以远端为准，报告 §2 数值以本文件为准）。
- `merge/piacp-settled-merge-20261206` 分支停在骨架 `3e05dff`（已推远端），本刀不另推该分支。

## 4. colab 排队项（本刀不合 colab-lab）

- colab-lab 候选 `fix/piacp-bundle-repin-20261206 @ f667dc64ca6bb076f8cc0766786075ec37c9cbdc` 双 pin 已核（Gate4），本刀只读、未写 colab 任何分支。
- 串行队列：colab 双 pin 合入在 **plug-admin 合入**与 **nonce 合入**之后，由监督另派；本刀不代行、不预合。

## 5. 部署清单指针（本刀不做）

- 本刀只合入、不部署、不发版、不重播种缓存。后续部署面由监督执行，清单指针：实施报告
  `reports/piacp-settled-retry-guard-20261206.md` §8（合入条件与部署清单，含 GHCR 车 + 缓存重播种 + step6 重试注入判据）——逐项执行与否归后续部署刀，本报告不复述其数值。

## 6. 硬纪律自证

- 只走 pi-remote / 控制面通道落点自证（hostname/后端见文首），未在本地打包；未打印任何密钥/token 明文（凭据仅文件拷贝 + chmod 600）。
- 未改 sched / 启用门；未动 pump 宽限分支 `fix/acp-pump-settle-grace-20261206`（其在中断期间的推进由其自身 lane 完成，见 §0）。
- 未写 colab-lab；未部署、未发版、未重播种缓存。
- passed 门禁均来自本刀在合并树上的实测重跑（Gate1/Gate2 双落点、Gate3 双侧、Gate4/Gate5 回读），未复用实施报告旧数值；中断前已完成项的数值已在 §2 注明落点与出处。

PIACP-SETTLED-MERGE-DONE
