# bridge 移动端 F1 CSS 修复合入报告（2026-12-06）— 只合入不部署

Status: **DONE**（合入动作见 §8；本报告随 FF 与其后的 docs 提交并入 main）
Lane: merge lane（串行 main 写者，本仓唯一写者；只合入、不部署；F1 先行、MEM D135 后合）
远端（任务显式给定，未从租约文件推断）: `https://github.com/stickland1101/bridge.git`
报告路径: `reports/dash-mobile-f1-merge-20261206.md`
合入对象: `fix/dash-mobile-f1-20261206` @ `0181e398eff34c260815f0f1701b7733fe04e564`（F1 修复本体，conv3717 前置复验 PASS）+ 合入准备 `prep/dash-mobile-f1-mergeprep-20261206` @ `36a00f61ec1e0c376804f9aa6d2e0a39803f0b51` 结论（报告 `reports/dash-mobile-f1-mergeprep-20261206.md`，随本车道一并合入）
实际后端与 hostname: executor / remote（pi-remote 工作面，`PWD=/work/bridge` 为工作面入口、非 git 工作树）；**hostname=`fb4f7d79cbca`**；控制面 `hcss-ecs-47d5`（workspace_info：control `/home/collin/bridge` ↔ executor `/work/bridge`）。全部构建/测试在 executor 租约内执行，未落控制面本地构建。

## 1. Gate0 凭据与远端头（首个实质动作，先行 PASS）

- 命令口径：`mkdir -p ~/.config/git`；`cp /work/credstage/.git-credentials ~/.config/git/credentials`；`chmod 0600 ~/.config/git/credentials`；`git config --global credential.helper store`；再 `git ls-remote https://github.com/stickland1101/bridge.git …`。凭据值未打印、未写入仓库或本报告。
- Gate0 实测（rc=0）：

| ref | 实测头 |
|---|---|
| `refs/heads/main` | `2a109960c59f6e5456ea19dbe7f885e2dfb61d81` |
| `refs/heads/fix/dash-mobile-f1-20261206` | `0181e398eff34c260815f0f1701b7733fe04e564`（与派发一致） |
| `refs/heads/prep/dash-mobile-f1-mergeprep-20261206` | `36a00f61ec1e0c376804f9aa6d2e0a39803f0b51`（与派发一致） |
| `refs/heads/merge/dash-list-ux-20261205` | `0a8d521047b37fa8444c523ba6593644dd9967fd`（已是 main 祖先，实测 `merge-base --is-ancestor` = YES） |
| `refs/heads/feat/dash-list-ux-20261205` | `e1a085bb170a17e30c3b6fb57d99dc9f596e8fd7`（**禁再合**，重复面见 §2） |
| `refs/heads/feat/mem-d135-fix-20261206` | `2adf6cc9bed1b6b51f63a801feea7867f9a51a05`（与 prep 时点一致，未漂移） |
| `refs/heads/fix/sched-why-defaultpath-20261206` | `cac49d702663803fb4dfac95f0956eae80d1673b`（与 prep 时点一致） |
| `refs/heads/merge/dash-mobile-f1-20261206` | Gate0 时不存在；骨架检查点 `a7fcaed76c74f663837d5b829814bd675c8aee54` 先推（main `2a10996` + 本报告骨架），`ls-remote` 回读一致后才动代码 |

- broker 前置满足：`46fc105`（broker FF 点）与 `f24f6a9`（broker 合入报告）实测均为 main 祖先（YES），即「broker 合入 conv3736 已落地后本刀才可写 main」条件成立。
- 取仓：独占目录 `/work/dash-mobile-f1-merge-20261206/repo`。`git clone https://github.com/stickland1101/bridge.git`（显式远端；未从 `/work/bridge` 工作面副本或任何租约文件推断远端，该副本非 git 工作树）后 `git fetch origin --prune`。

## 2. 候选核对：文件面与 prep §5/§8 后合条件

### 2.1 F1 修复面（fix 本体，逐字节）

fix 相对其基线 `f0f697a16d4da83d03f7e14d63e65c1c700774bb` 仅 3 文件、+250 行：

| 文件 | 内容 |
|---|---|
| `internal/dash/page.go` | +13 行：尾部 `@media (max-width:640px)` 块内 `.log-tools`/`label`/`:has(> .input)`/`#logs … #logSource`/`.log-tools .input`/`#logSource` 六条收口规则（`min-width:0;max-width:100%` 等），晚于基线 `.log-tools label{…}` 与 `.src-add .input{…}`，级联锚点由新测试钉死 |
| `internal/dash/dash_mobile_f1_test.go` | 新增 50 行：`TestDashPageMobileF1LogSourceContainment`（六条标记 + `.input{min-height:44px…}` + 级联序断言） |
| `reports/dash-mobile-f1fix-20261206.md` | 修复车道报告（187 行，随车道惯例合入） |

blob 身份：合入后 `page.go` blob `54ecc733761472ef517b5bfe5acfeb1dbc4f77bc`、`dash_mobile_f1_test.go` blob `ded3a5dba86378c1a67d509ae400502350a457e4`，与 fix 分支、与 prep 分支 rebase 版、与 `merge-tree(main,fix)` 树三方逐字节相同（`git diff` 代码面为空，见 §3）。

### 2.2 main 漂移处置（prep §8.1 / 任务「不一致先 rebase」）

- prep 时点 main = `7b4adb2`；本刀 Gate0 main = `2a10996`，**已漂移**（migration-fi 合入 `fdd9d2e` 系列 + broker 合入 `46fc105` 系列）。按 §8.1 不沿用 prep 旧树 oid 免检：重跑 merge-tree 双向（§3）、重核交集与级联锚点（本节）、在新 main 上 rebase 候选（§3）、双侧全量重跑（§5）。
- 漂移面：`7b4adb2..2a10996` 共 11 文件（`cmd/acp-remote/{migrate,fatal}.go`、两份 migrate FI 测试、`deploy/codeg-mcp-workspace.py`、`deploy/docker/compose.control.yml`、`deploy/test_codeg_mcp_workspace_socket.py`、migration-fi/broker 两组报告），**未触 `internal/dash/page.go`**；`f0f697a..main` 对 `page.go` 的 log 为空。级联锚点未被漂移改动（§4 RED/PASS 双证）。

### 2.3 prep §5 串行序与 §8 条件逐项

| prep 条款 | 本刀处置 | 结论 |
|---|---|---|
| §5 序0：dash 列表已由 `merge/dash-list-ux-20261205` @`0a8d521` 合入，禁再合 `feat/e1a085b` | 实测 `0a8d521` 为 main 祖先（YES）；本刀未引入 `feat` 任何提交，重复面不入 main | 满足 |
| §5 序1：F1 先行、无条件；合入面 = 以 prep 时 main 为底的 rebase 结果（代码 blob 与候选相同）；正式合入刀须先 `ls-remote` 复核漂移 | 漂移已如 2.2 处置；rebase 到当前 main `2a10996`，代码 blob 与候选相同；F1 先于 MEM 合入 | 满足（漂移后重跑，非免检） |
| §5 序2：MEM D135 后合，rebase 点 = F1 合入后新 main，须重跑 merge-tree/定向 | 本刀只合 F1，未动 MEM；MEM 头 `2adf6cc` 实测未漂移；F1×MEM 文件面交集为空集（实测 `comm` 空）；MEM 后合者以本刀合入后 main 为 rebase 点（§8 交付项） | 本刀不越序 |
| §5 序3：SCHED 分支无代码面、不得独立合入；D5 规格二选一留后续刀 | 本刀未合 SCHED 任一分支；SCHEDwhy 面仅 `reports/sched-why-fix-20261206.md`，与 F1 空交（实测） | 不表态、不越序 |
| §8.1 头复核 / 漂移重跑 | 见 2.2 + §3 双向 merge-tree | 满足 |
| §8.2 合入面核对 | 合入树 `page.go` 含六条规则（blob 同上）、`dash_mobile_f1_test.go` 在场；f1fix 报告 + mergeprep 报告随车道合入，不以报告冒充代码验证（代码验证见 §4/§5） | 满足 |
| §8.3 串行守卫 | MEM/SCHED 无 `page.go` 新面（头实测未变、面实测空交）；未合 `feat/e1a085b` | 满足 |
| §8.4 测试 | 定向 + 全量双侧对称差 0，见 §4/§5 | 满足 |
| §8.5 浏览器 390px/桌面 | 本刀未重跑浏览器（见 §6 明示）；代码 blob 与 prep 已验树逐字节相同且漂移未触 `page.go`，prep §7 结果（390px 日志页溢出 5→0、触控 ≥44px、桌面几何一致）适用为沿用证据，不冒充本刀新测 | 沿用（NOT-TESTED 本刀新跑） |
| §8.6 部署后验证 | 独立授权车道；本刀禁部署、不触发 | 不在本刀范围 |
| §8.7 SCHED 后续 | F1 合入不构成对任一 SCHED 规格表态 | 明示 |

## 3. merge-tree 预演与 rebase 到当前 main

| 干跑（`git merge-tree --write-tree --name-only A B`） | 入选树 | rc | 冲突 |
|---|---|---|---|
| `main(2a10996) ← fix(0181e39)` | `8135a9f79717e19ca819d564abcd2b0493facf2b` | 0 | 无 |
| `fix(0181e39) ← main`（反向） | `8135a9f7…`（同树） | 0 | 无 |
| `main ← prep(36a00f6)` | `6326f07bc96ef7aae5a6c650e232dc1c047f597b` | 0 | 无 |
| `prep ← main`（反向） | `6326f07b…`（同树） | 0 | 无 |

rebase（在 merge 分支上 cherry-pick，等价于 rebase 到当前 main，仅新 merge 分支，原 fix 分支未改写、不 force-push）：

| fix 原提交 | rebased（本分支） | 面 |
|---|---|---|
| `9c43936` seg0 骨架 | `d4d1a4a` | `reports/dash-mobile-f1fix-20261206.md` |
| `4e00ef1` F1 修复 | `ecefb38` | `page.go` + `dash_mobile_f1_test.go` |
| `559c113` seg2 验证 | `ba1289a` | f1fix 报告 |
| `0181e39` seg3 closure | `0a193ae` | f1fix 报告 |

- 每步 rc=0、无冲突标记、无手工改写。另以 `39f7c51` 并入 prep 报告文件 `reports/dash-mobile-f1-mergeprep-20261206.md`（内容取自 prep 头 `36a00f6`）。
- 回读：本分支对 main 的代码 diff 与 `f0f697a..fix` 的代码 diff 逐字节相同（`diff` 空）；候选树（`39f7c51`，树 `cd0b6e62034a52994166022c2c98693ff43743b1`）与 merge-tree 树 `8135a9f7…` 的唯一差异是两份报告文件（本报告骨架面 + mergeprep 报告），代码 blob 同名同 hash（见 2.1）。
- 候选检查点纪律：骨架 `a7fcaed` 先推、rebase 后 `39f7c51` 再推 `refs/heads/merge/dash-mobile-f1-20261206`（`ls-remote` 回读一致）才跑双侧对账，原 fix 分支 `0181e39` 全程未改写。

## 4. 定向测试（dash 移动端）

配置：`go1.27.4`（`/tmp/gosdk/bin/go`）、`GOTOOLCHAIN=local`、`-count=1`，executor hostname `fb4f7d79cbca`。

| 侧 | 命令 | 结果 |
|---|---|---|
| 候选 `39f7c51` | `go test ./internal/dash/ -run 'TestDashPageMobileF1\|TestDashPage' -v` | **PASS**：`TestDashPageListUXMarkers` / `TestDashPageCollapsedCardsSkipBody` / `TestDashPageMobileF1LogSourceContainment` 全 PASS，rc=0 |
| 候选 `39f7c51` | `go test ./internal/dash/ -count=1`（整包） | **PASS**（7.065s），rc=0 |
| 基线 main `2a10996` | `go test ./internal/dash/ -count=1 -v`（整包） | **PASS**（6.710s；新测试在基线不存在），rc=0 |
| 基线 RED 对照 | 将 `dash_mobile_f1_test.go` 临时拷入基线 worktree 后定向跑 | **FAIL rc=1（预期）**：六条收口标记缺失 + 级联锚点缺失（`containment=-1`）；拷入后即删除，基线 worktree `git status` 无残留 |

## 5. 双侧全量对账（main 基线 vs 合入后，失败集对称差）

- 方法：同配置（`go1.27.4`、`GOTOOLCHAIN=local`、`go test ./... -count=1`）双侧各以独立 detached worktree 运行：基线 `wt-main` @`2a10996`、候选 `wt-cand` @`39f7c51`（候选与最终 FF 点差仅报告 docs 提交，Go 代码树相同）。包表 `go list ./...` 双侧逐行一致（51 包）。
- 结果（首轮即双侧 rc=0，无 flake 触发；运行期 loadavg ~0.9，未见 prep/broker 记载的高负载时序窗口）：

| 集合 | main 基线 `2a10996` | 候选 `39f7c51` | 对称差 |
|---|---|---|---|
| ok 包 | 47 | 47 | **∅（0）** |
| FAIL 包 | 0 | 0 | **∅（0）** |
| [no test files] | 4 | 4 | **∅（0）** |
| `go test` rc | 0 | 0 | — |

- 逐名复算：剥离耗时后双侧包结果集逐行一致（排序后 sha256 同为 `82c5c30695585ce7305e9ade1864130f10c2a819fbf3e77d5364f4f9d7421e80`）；ok 集合、no-test 集合分别 `diff` 均为空；FAIL 行双侧均为零 → **失败集对称差 = 0**，满足合入纪律。
- flake 披露：本轮首轮双侧即全绿，无失败可供定性，故无隔离复跑；prep §6 记载的既往 `TestV1ReferenceReallyStorms` 计时 flake 本轮双侧均 PASS（`internal/v1ref` ok），不改写结论。证据日志（本地留存、未入 git）：`/work/dash-mobile-f1-merge-20261206/evidence/full-main.log`（sha256 `45a78925…`）、`full-cand.log`（sha256 `034c3fc1…`）、`full-*.rc` 均为 0。

## 6. 浏览器复核（沿用 prep 证据，本刀未新跑 — 明示 NOT-TESTED）

- 本刀**未**新跑 agent-browser 390px/桌面复核。依据：合入代码 blob（`page.go` `54ecc733…`、`dash_mobile_f1_test.go` `ded3a5db…`）与 prep 已验树逐字节相同，且 main 自 prep 时点至 `2a10996` 未触 `page.go`；prep §7 的实测结论（390px：基线 `#logs` 内溢出 5、`#logSource` 右界 564 → 候选溢出 0、右界 221，触控目标全 ≥44px；1280px 桌面双侧几何逐项一致；`.qrow` 裁切为双侧既有项、不计入 F1 口径）因此适用为沿用证据。
- 部署后线上复核（prep §8.6）由独立授权车道执行，须确认线上 dash 页含 `#logSource` 收口规则且 390px 日志页无元素级溢出；本刀不部署、不冒充已线上验证。

## 7. 未执行（硬约束遵守）

- **只合入、不部署**：未拉镜像、未本地构建 Docker 镜像、未重建/重启任何容器、未动 codeg 容器、未改 sched/启用门与供给池。推 main 连带触发仓库既有构建 workflow 属构建而非部署，本 lane 未使用其产物。
- 仅写 bridge 仓；报告与提交不含任何密钥值（凭据仅 Gate0 按 0600 落位经手）。
- 禁合面守卫：未合 `feat/dash-list-ux-20261205` @`e1a085b`；未合 MEM/SCHED 任一分支；原 `fix/dash-mobile-f1-20261206` @`0181e39` 未改写、未 force-push。
- 遗留（不在本刀范围）：`.qrow`/failures 页裁切为双侧既有问题，建议另立修复（prep §7/§8.5）；MEM D135 后合、SCHED 的 D5 规格二选一，均待后续刀（以本刀合入后 main 为 rebase 点）。

## 8. 合入动作与交付回读

- 合入前回读：`git ls-remote <显式远端> refs/heads/main` = `2a109960c59f6e5456ea19dbe7f885e2dfb61d81`（与 Gate0 一致，无漂移）；`git merge-base --is-ancestor 2a10996 HEAD` = YES（FF 可行）。
- 合入方式（本节）：候选 `39f7c51` + 本报告 v1 提交（即本节所在提交）以纯快进（FF）推 `refs/heads/main`，无 merge commit、未 force-push；原 fix 分支保留 `0181e39`。
- FF 落地回读：`git push origin HEAD:refs/heads/main` → `2a10996..ed9de47 HEAD -> main`，rc=0，纯快进；推后 `ls-remote refs/heads/main` = `ed9de47555d47ac682dd1e2ac77ce2cad35eb673`（rc=0），`merge/dash-mobile-f1-20261206` 同为 `ed9de47`，源分支 `fix/…` 仍 `0181e39`。
- 本节所在提交为 FF 点（`ed9de47`），其后的 seg3/收尾为 docs-only 提交（文件内不自引用其自身 SHA）；最终 main 头以收尾节推送后 `ls-remote` 回读为准，链见下表。

| 项 | 值 |
|---|---|
| 合入前 main 头 | `2a109960c59f6e5456ea19dbe7f885e2dfb61d81` |
| fix 头（合入源，未改写） | `0181e398eff34c260815f0f1701b7733fe04e564` |
| prep 头（结论源） | `36a00f61ec1e0c376804f9aa6d2e0a39803f0b51` |
| 候选（rebased 代码）头 | `39f7c5182a00c083eab68a25d6cd894393e22d4f`（树 `cd0b6e62034a52994166022c2c98693ff43743b1`） |
| 骨架检查点 | `a7fcaed76c74f663837d5b829814bd675c8aee54`（先推 `merge/dash-mobile-f1-20261206`） |
| 合入方式 | FF `2a10996..ed9de47`（候选 `39f7c51` + 本报告 v1 提交 `ed9de47` 推 `refs/heads/main`），无 merge commit、未 force-push |
| 合入后 main 头（FF 点回读） | `ed9de47555d47ac682dd1e2ac77ce2cad35eb673`（`ls-remote` rc=0；其代码树与候选树 `cd0b6e62…` 的差仅本报告文件 docs，代码一致） |
| 双侧对账结论 | 51 包：47 ok / 0 FAIL / 4 无测，双侧 rc=0，失败集对称差 **0**（§5） |
| 定向结论 | `TestDashPageMobileF1LogSourceContainment` 等定向全 PASS；基线拷贝 RED 已证（§4） |
| 冲突处理 | 无冲突（merge-tree 双向 rc=0 同树，cherry-pick 4/4 干净，无手工改写） |
| 实际后端与 hostname | executor/remote（pi-remote），hostname=`fb4f7d79cbca` |
| 报告提交链 | FF 点 `ed9de47`（报告 v1 入 main）→ seg3 正文 `33b09c4`（docs-only，推 main 后回读一致）→ 本收尾节所在提交紧随其后的 docs-only 提交（其 SHA 以推送后 `ls-remote` 回读为准，文件内不自引用） |
| 最终 main 头 | 以本收尾节推送后的 `ls-remote` 回读为准（FF 点 `ed9de47555d47ac682dd1e2ac77ce2cad35eb673`、正文点 `33b09c4b94526b424d563fa9d1fba0bc490e33ce` 见上；部署状态仍为未部署） |

DASH-MOBILE-F1-MERGE-DONE
