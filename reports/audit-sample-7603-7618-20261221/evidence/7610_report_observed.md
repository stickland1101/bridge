# AUDIT-SAMPLE-7594-7599-DONE — 独立抽样审计（7594 / 7596 / 7599）

- **Branch**: `fix/audit-sample-7594-7599-20261221`
- **Marker**: `AUDIT-SAMPLE-7594-7599-DONE`
- **Scope**: 只读抽样审计 3 条已交付 lane（newapi ×2 + okx ×1）；独立复跑 marker / smoke / 整树基线红灯核验
- **Mode**: 只审计；只推本 `fix/audit-sample-7594-7599-20261221` 分支；**未合并 `beta`/`main`，未部署**
- **Backpressure / canary**: **UNKNOWN**（只读审计范围，不声称生产状态）
- **Audit isolation**: `/tmp/lane-audit2118/`（独立克隆/解包/临时 D1；未改动 `/work/bridge`、`/work/newapi`、`/work/okx`）
- **Sampled lanes**:
  - 7594 `newapi-gap87` @ `e58893a83f866cde04e53b41f9d2793672645fbe`（newapi，分支 `fix/newapi-gap87-20261221`）
  - 7596 `okx-validate-ch` @ `39303cf3a8ce0f5602af8da3b9e20a16687282cb`（okx，分支 `fix/okx-validate-ch-20261221`）
  - 7599 `newapi-gap88` @ `00f5e0847197e040a36eac978c1bf39a12283c9a`（newapi，分支 `fix/newapi-gap88-20261221`）

---

## 0. Gate0 正面核对

- hostname = `69d09d257a95`，**不是**控制面 `hcss-ecs-47d5`（12-hex 主机名单独不作为沙箱证明，另核对下列项）
- `/work` 存在，且 `bridge`、`newapi`、`okx`、`one-agent`、`colab-lab`、`colab-lab-supply2118` 等目录在；`/work/bridge` 为 git 仓库（初始 `main` = `53f7c508`）
- 远端经 `insteadOf` 重写指向 capability broker：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/<repo>.git`，`credential.helper = !cred-git-helper`
- `df -h /work /tmp`：overlay 108G，当时 1.7G used / 107G avail（2%）；结算前 4.2G used / 104G avail
- 无匿名直连 `github.com` 私有仓库；凭据只经 capability broker 使用，**未记录/复制/提交任何凭据值**
- `bridge ls-remote` 可用；**newapi / okx 的 `ls-remote` 经 broker 返回 HTTP 403（rc=128）**，按 `UNKNOWN != PASS` 如实保留，未伪造远端头
- 未执行禁止的 git 操作（无 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 对比）

**Gate0 结论：PASS**（未触发 BLOCKED / 零写入退出）。

---

## 1. 基线

| repo | ref | commit |
|---|---|---|
| bridge | `origin/main` | `53f7c50853d79db53b334b8c034315c16dfea26e` |
| bridge | `origin/beta` | `402346e627d1f36a06bb71e3b1a52b61c66a3d58` |
| newapi | `origin/beta` | `1df61657466f9ffc40f4c0c767005a9aacba5b01` |
| newapi | `origin/main` | `c0b357adda8d753c804e88b477c53ddf0a729356` |
| okx | local `main` | `8a001674b4ea83a467041ecf115772507ded1592`（shallow checkout） |

newapi 本地 `origin/fix/newapi-gap87-20261221` / `origin/fix/newapi-gap88-20261221` 的对象均可在本地解析（`git cat-file -t` = `commit`），但新 api 远端实时 `ls-remote` 仍为 403，因此远端当前头本身记为 **UNKNOWN**；本地 remote-tracking ref 作为可复核的替代证据，并在表中显式标注。

---

## 2. 总表与逐 lane 结论

| # | lane（lane-inbox 目录） | 仓库 / 分支 | sampled head | 基线 | 相对基线独有提交 | 远端 `ls-remote` | marker | 独立 smoke 复跑 | 整树基线红灯 | 结论 |
|---|---|---|---|---|---|---|---|---|---|---|
| 7594 | `lane-gap87-20261221` / `newapi-gap87-20261221` | newapi `fix/newapi-gap87-20261221` | `e58893a83f866cde04e53b41f9d2793672645fbe` | `origin/beta` `1df6165` | **3**（本地对象核验；`0 3`，非 beta 祖先；相对 main `0 1179`） | **UNKNOWN（403）**；本地 remote-tracking ref 命中 sampled head | 报告第 3 + 第 120 行独立行 `NEWAPI-GAP87-DONE`；done 收据一致 | **PASS**：e2e 8/8 rc=0；真 wrangler HTTP 3 路径 rc=0 | 227 段：222 pass / 5 baseline red（与 beta 完全同一组） | **PASS**（远端实时头受限；缺 start/milestone 收据，记入问题） |
| 7596 | `okx-validate-ch-20261221` | okx `fix/okx-validate-ch-20261221` | `39303cf3a8ce0f5602af8da3b9e20a16687282cb` | 声称 `8ee053b` | **UNKNOWN**（本地 shallow 无该对象；报告/收据自称 24） | **UNKNOWN（403）** | 快照报告首部有 `OKX-VALIDATE-CH-DONE`；start/milestone/done 收据齐全 | **UNKNOWN**：本地无目标对象/工作树，无法重跑 py_compile/list/verify/summary/pytest/online Zeal | **UNKNOWN**（不能取得目标树；未声称通过） | **B-**（证据受限，非假 DONE；待授权环境复核） |
| 7599 | `newapi-gap88-2033` | newapi `fix/newapi-gap88-20261221` | `00f5e0847197e040a36eac978c1bf39a12283c9a` | `origin/beta` `1df6165` | **2**（本地对象核验；`0 2`，非 beta 祖先；相对 main `0 1178`） | **UNKNOWN（403）**；本地 remote-tracking ref 命中 sampled head | 仅报告第 3 行元数据 `NEWAPI-GAP88-DONE`（无独立末行）；start/done 收据一致 | **PASS**：服务测试 15/15 rc=0；真 wrangler HTTP e2e 10/10 rc=0 | 226 段：221 pass / 5 baseline red（与 beta 完全同一组）；但**报告把基线红灯错写成单一 `test_gap005_registry`** | **B-**（交付物/e2e 通过；结算报告基线红灯陈述不实 + 远端 403；非假 DONE） |

> **退回(D) 点名：无（0 支）。** 本次未发现假 DONE/空分支/无 marker/未推远端却宣称完成的情形；7596 为证据受限 B-，7599 为报告准确性 B-，7594 内容核验 PASS（远端实时 403 受限已如实标注）。
>
> 与既往审计口径一致：远端 403 时可将本地对象/快照作为受限证据；但远端头本身绝不写成 PASS/已核验，故统一标 **UNKNOWN**（7594 的 PASS 仅指内容/交付物与独立复跑通过，不等于远端 403 已解除）。

### 2.1 7594 `newapi-gap87` — **PASS（内容/复跑通过；远端 403 受限；过程收据缺 start/milestone）**

- **分支与提交（本地对象复核）**：
  - `git -C /work/newapi rev-parse origin/fix/newapi-gap87-20261221` → `e58893a83f866cde04e53b41f9d2793672645fbe`
  - `git cat-file -t` → `commit`
  - `git rev-list --left-right --count origin/beta...origin/fix/newapi-gap87-20261221` → `0 3`；`merge-base --is-ancestor ... origin/beta` rc=1
  - 3 个独有提交：`e089569` docs checkpoint、`8f5401b` fix(redemption) + e2e、`e58893a` docs settlement
  - `git diff --stat origin/beta..HEAD`：`package.json 2 +-`、`src/index.js 6 +-`、`tests/test_g6_admin_redemption_crud_e2e.mjs 272 +`、`reports/newapi-gap87-20261221.md 120 +`（4 files, +397/-3）
- **真实缺陷修复核验**：
  - `src/index.js:2296` 新增 `redemptionNameOk(name)`，基于 `String(name ?? '').trim()` 的 rune 数校验 1-20；创建/更新入口均调用（2334、2363 行），与“持久化 `name.trim()`，否则纯空白通过长度校验变成空行”一致
  - `tests/test_g6_admin_redemption_crud_e2e.mjs` 使用 in-process `worker.fetch` + D1 覆盖 8 组：admin gate/401/403、非法名/数量/quota/过期、create→list→search→detail trim、status-only、全量编辑审计 target id、用户兑换一次+重放拒绝、invalid purge 保留 live、batch+单条删除+missing id
- **真跑复现（隔离解包 `/tmp/lane-audit2118/gap87`）**：
  - `node tests/test_g6_admin_redemption_crud_e2e.mjs` → **rc=0，8 passed / 0 failed**（`evidence/gap87_e2e.log`）
  - 真 wrangler：`npm ci` rc=0；`wrangler d1 execute newapi-db --local --persist-to /tmp/lane-audit2118/d1-87 --file schema.sql -y` rc=0；`scripts/seed.py` 生成并导入 seed rc=0；`wrangler dev --local --port 18890 --ip 127.0.0.1 --persist-to ... --var JWT_SECRET:local-fake-audit87` 就绪
  - 真 HTTP：admin login `{"success":true,...}`；`POST /api/redemption/ {"name":"   ","count":1,"quota":500}` → **拒绝** `{"success":false,"message":"兑换码名称长度需为 1-20 个字符"}`；`{"name":"  smoke  ","count":2,"quota":500}` → success，list 显示名称已 trim 为 `smoke`（总计 4 条含 seed）；原始输出见 `evidence/gap87_wrangler_http_smoke.txt`
- **整树基线红灯**：
  - 将 `package.json` 的 `test:unit` 链拆为 227 段逐段真跑：`total=227 ok=222 fail=5`（5 个 red 与 pristine beta 完全一致；详见 §3）
  - 审计环境最初用 `git archive` 解包无 `.git` 导致 `test_credential_scan_guard.mjs` 额外 rc=1（`tools/scan-credentials.mjs:41 git rev-parse --show-toplevel`）；在临时快照 `git init/add/commit` 后该段 **rc=0（54 断言全过）**，确认是审计解包方式 artefact，不是 lane 回归（`evidence/gap87_credguard_after_git.log`）
- **marker**：`reports/newapi-gap87-20261221.md` 第 3 行元数据 + 第 120 行独立 `NEWAPI-GAP87-DONE`；lane-inbox done 收据 marker 一致
- **问题/限制**：
  - lane-inbox 仅 `1-done-20261221T130705Z.json`，**缺 start/milestone** 收据，生命周期检查链不完整（记入新问题/PLAN）
  - newapi `ls-remote` 403，远端实时头未独立确认；PASS 依据为本地 commit 对象 + remote-tracking ref + 独立复跑

### 2.2 7596 `okx-validate-ch` — **B-（证据受限，非假 DONE；远端/独有数/smoke 均 UNKNOWN）**

- **可用证据**：
  - lane-inbox 目录 `okx-validate-ch-20261221/` 有 `.lock`、`.rate.json`、`1-start-20261221T123558Z.json`、`2-milestone-20261221T124726Z.json`、`3-done-20261221T131501Z.json`
  - done 收据：branch `fix/okx-validate-ch-20261221`，commit `39303cf3a8ce0f5602af8da3b9e20a16687282cb`，marker `OKX-VALIDATE-CH-DONE`，self-check 声称 head `39303cf` ≠ base `8ee053b`、unique 24、真实 Zeal 在线运行 rc=0 `kS3FZMb7`/347 trades，pytest 30 passed，10 cards/20 online records
  - 控制面 `session-git` 快照 `01797858890646550652.json`（session `01a298ae-1a28-75c6-bd0f-126dc00937e0`，trace `17d98952`）：head `39303cf...`、branch `fix/okx-validate-ch-20261221`、root `/tmp/lane-validatech/repo`、工作树干净；前一快照 `01797858686832237377` 为 head `5a2b803` dirty + 报告未跟踪，时间线 13:11→13:14 UTC 与报告生成/提交吻合
  - okx 报告快照正文可读（7794 B）：`reports/okx-online-validate-20261221ch.md`，首部含 `OKX-VALIDATE-CH-DONE`，含 10 cards、BTCUSDT 4h、proxy B+0/B-1/C9、smoke 命令/rc、全流程/新问题节；声称 v7 escaped-quote span bug 修复、独有 24
- **无法独立复核的硬缺口（UNKNOWN）**：
  - `git -C /work/okx ls-remote origin` → **HTTP 403，rc=128**
  - `/work/okx` 是 **shallow** checkout（`.git/shallow` 仅 `8a001674...`），`origin/fix/okx-validate-ch-20261221` 不存在；`git cat-file -t` 对 `39303cf...`、`8ee053b`、`5a2b803`、`b714ec7` 均 `fatal ... Not a valid object name`（rc=128）；`/work/okx/.git/worktrees` 无；`/tmp/lane-validatech*`、`/tmp/lane-comp136/okx` 均无目标对象
  - 按禁令未用 `--unshallow` 强行补历史
  - 因此无法核验 `head != base`、unique 24、diff 内容，也无法重跑 `py_compile/list/verify/summary/pytest/online Zeal`；`okx_online_validate_batchCH.py` 与报告在本地均不可取
- **证据异常（新问题）**：done 收据 trace 为 `19e1d67d`，但控制面 `session-git/19e1d67d.json` 指向 `/work/colab-lab` `main` `9af86124` + `/tmp/lane-gap89-2048`（gap89 的未跟踪 `tests/probe89.mjs`），并非 okx lane；okx 快照反而落在 `01a298ae...` 的 gap89 trace `17d98952` 会话中。trace/session 归属交叉污染，需控制面修正（记入新问题/PLAN）。
- **判定**：**B-**。非假 DONE（有 start/milestone/done 收据、快照时间线、报告正文与 marker），但独立复跑/远端核验全部缺失；按 `UNKNOWN != PASS` 不得判 PASS。待 okx 只读 lease/对象存档补齐后复核。

### 2.3 7599 `newapi-gap88` — **B-（e2e/修复通过；结算报告基线红灯陈述不实；远端 403）**

- **分支与提交（本地对象复核）**：
  - `origin/fix/newapi-gap88-20261221` = `00f5e0847197e040a36eac978c1bf39a12283c9a`，`cat-file -t` = `commit`
  - 相对 `origin/beta`：`0 2`（2 个独有提交：`c24d7fc` docs checkpoint、`00f5e08` fix(models) + e2e）；相对 main `0 1178`；不是 beta 祖先（rc=1）
  - `git diff --stat origin/beta..HEAD`：`package.json 1 +`、`src/model_admin_route.js 13 +`、`src/model_meta.js 24 +-`、`tests/test_g6_admin_model_crud_e2e.mjs 160 +`、`reports/newapi-gap88-20261221.md 177 +`（5 files, +371/-4）
- **修复逻辑核验**：
  - `src/model_admin_route.js` 在 `/api/models/:id` PUT 分支以 path id 覆盖 `body.id`，保留 legacy `POST/PUT /api/models/` body.id 路径，并在返回中刷新 enriched model
  - `src/model_meta.js` `normalizeModelStatus` 接受 console `1`/`2`，`2` 存为 `0`（禁用），`0` 保持 `0`，非法值返回 `null` 拒绝；`status_only` 与全量更新共用
  - e2e 使用真实 HTTP + 真本地 D1（`gateOrExit` 在 BASE 不可达时会 skip rc=0，因此必须真起 wrangler 才有意义）
- **真跑复现**：
  - 服务层：`node tests/test_gap036_model_admin.mjs` → **rc=0，15 passed**（`evidence/gap88_gap036.log`）
  - 真 wrangler：`npm ci` rc=0；schema/seed 导入 fresh `/tmp/lane-audit2118/d1-after` rc=0；`wrangler dev --local --port 18889 --ip 127.0.0.1 ... --var JWT_SECRET:local-fake-audit88` 就绪
  - `BASE=http://127.0.0.1:18889 ADMIN_PASSWORD='AdminPass123!' node tests/test_g6_admin_model_crud_e2e.mjs` → **rc=0，10 passed / 0 failed**：admin login、匿名拒绝、create read by id、list/search、legacy PUT body.id、PUT path `/api/models/:id`、status_only 接受 console `2`→存储 disabled、全量更新接受 `2`、非法 status 拒绝、delete（`evidence/gap88_http_e2e.log`）
- **marker**：`reports/newapi-gap88-20261221.md` **仅第 3 行元数据** `- 标记：\`NEWAPI-GAP88-DONE\``，无独立末行 marker；lane-inbox done 收据 marker 一致（作为轻微格式问题记录，未据此判 D）
- **整树基线红灯（关键不符）**：
  - gap88 的 `package.json` `test:unit` 共 226 段，逐段真跑结果 `total=226 ok=221 fail=5`；5 个 red 与 pristine beta 及 gap87 完全相同（`test_channel_cohere`、`test_gap005_module_bedrock`、`test_gap005_registry`、`test_gap005_loader_hook`、`test_gap005_production_wiring`）
  - **但 gap88 lane 收据/报告写“same single baseline red as pristine beta (`test_gap005_registry`)”**：实测 pristine beta 直接跑 `npm run test:unit` 首个红灯是 `test_channel_cohere`（`NOT OK`，6 passed/1 failed，rc=1），并非 `test_gap005_registry`；且 baseline 共有 5 段红灯而非单一红灯。该陈述不可复现，属结算报告事实错误 → 判 **B-**（不是代码回归：分支相对 beta 未新增红灯）
  - 另：第一次按 gap87 的 227 段脚本列表跑 gap88 时，第 227 段 `test_g6_admin_redemption_crud_e2e.mjs` 因 gap88 树中不存在该 gap87 新文件而 rc=1；核对 gap88 `package.json` 只有 226 段且与 gap87 前 226 段完全一致，已剔除该审计脚本误带项（`evidence/gap88_segments_summary.txt`）
- **限制**：newapi `ls-remote` 403，远端实时头未独立确认；依据本地对象 + ref + 真 HTTP 复跑。

---

## 3. 整树基线红灯独立复核

在隔离解包快照上逐段执行 `node` / `node --test`（避免长链在 120s 工具超时；`npm run test:unit` 直接长链在 baseline 与 gap88 均曾触发 120s 超时，首个红灯 baseline 在 `test_channel_cohere` 处即出现 rc=1）：

| 测试段（baseline `origin/beta` `1df6165`） | rc | 失败摘要 | gap87 同段 rc | gap88 同段 rc |
|---|---|---|---|---|
| `node tests/test_channel_cohere.mjs` | 1 | 6 passed / 1 failed；“only Cohere can serve rerank”，actual `[+33, 34]` | 1 | 1 |
| `node tests/test_gap005_module_bedrock.mjs` | 1 | 38 passed / 1 failed；adapter unified contract | 1 | 1 |
| `node tests/test_gap005_registry.mjs` | 1 | 14 passed / 1 failed；rerank only Cohere，actual `[+33, 34]` | 1 | 1 |
| `node --test tests/test_gap005_loader_hook.mjs` | 1 | fail 1 | 1 | 1 |
| `node tests/test_gap005_production_wiring.mjs` | 1 | 8 passed / 1 failed；production channelSelectPlan registered tiers | 1 | 1 |

- 根因同一：Bedrock(33) 已进入 rerank tier，旧用例期望仅 Cohere(34)，属已知 baseline rerank 期望漂移（gap69/gap82 遗留），**不是 7594/7599 引入的回归**。
- 其他段：gap87 227 段中 222 通过（含临时 git 初始化后的 `test_credential_scan_guard.mjs` rc=0）；gap88 226 段中 221 通过。
- 原始失败日志见 `evidence/baseline_*.log` 与 `evidence/gap87_segments_results.txt`、`evidence/gap88_segments_summary.txt`。

---

## 4. 独立复现：命令 + 原始 rc 摘要

| 项目 | 命令（摘要） | 原始 rc / 结果 |
|---|---|---|
| bridge 审计分支推送自检 | `git -C /work/bridge ls-remote origin refs/heads/fix/audit-sample-7594-7599-20261221` | rc=0；checkpoint `c12acdd9...`（结算提交推送后再次自检，见 §7） |
| newapi ls-remote | `git -C /work/newapi ls-remote origin` | **rc=128**；HTTP 403 |
| okx ls-remote | `git -C /work/okx ls-remote origin` | **rc=128**；HTTP 403 |
| newapi 独有提交（本地对象） | `git rev-list --left-right --count origin/beta...<ref>`（gap87/gap88） | gap87 `0 3`；gap88 `0 2`；`merge-base --is-ancestor` 均 rc=1 |
| gap87 e2e | `cd /tmp/lane-audit2118/gap87 && node tests/test_g6_admin_redemption_crud_e2e.mjs` | **rc=0**；8 passed / 0 failed |
| gap87 真 HTTP | `wrangler d1 execute ... --file schema.sql -y`；`wrangler dev --local --port 18890 ...`；curl create/list | schema rc=0、seed rc=0、dev ready、空白名 create **拒绝**、正常名 create success + trim、list rc=0 |
| gap87 凭据守卫 | `node tests/test_credential_scan_guard.mjs`（临时 git 元数据恢复后） | **rc=0**；54 断言全通过 |
| gap88 服务测试 | `cd /tmp/lane-audit2118/gap88 && node tests/test_gap036_model_admin.mjs` | **rc=0**；15 passed |
| gap88 e2e（真 HTTP） | `BASE=http://127.0.0.1:18889 ADMIN_PASSWORD='AdminPass123!' node tests/test_g6_admin_model_crud_e2e.mjs` | **rc=0**；10 passed / 0 failed |
| 整树分段 baseline | 逐段 `timeout 60 bash -c "<segment>"` | baseline 5 red；gap87 227 段 222/5；gap88 226 段 221/5 |

完整关键输出已入 `reports/audit-sample-7594-7599-20261221/evidence/`（remote_and_objects.txt、gap87/gap88 e2e 与 wrangler smoke 日志、baseline 红灯日志等）。

---

## 5. 新问题节（本次审计新发现）

1. **7599 gap88 结算报告整树基线红灯不实**：done 收据与报告称“same single baseline red as pristine beta (`test_gap005_registry`)”；实测 pristine beta `npm run test:unit` 首个红灯为 `tests/test_channel_cohere.mjs`（rc=1，6 passed/1 failed），且 baseline 共 5 段红灯（cohere、gap005_module_bedrock、gap005_registry、gap005_loader_hook、gap005_production_wiring）。需修正报告/收据表述（分支本身未新增红灯）。
2. **7594 gap87 lane-inbox 缺 start/milestone**：`lane-gap87-20261221/` 只有 `.lock`、`.rate.json`、`1-done-20261221T130705Z.json`；无 start/milestone 收据，无法核对开工 Gate0 与中途 checkpoint 时间线。要求后续 lane 至少保留 start/milestone。
3. **7596 okx trace/session 归属碰撞**：lane-inbox done trace `19e1d67d` 在 session-git 中对应 `/work/colab-lab` + `/tmp/lane-gap89-2048`（gap89），而 okx 报告快照实际位于 session `01a298ae...`/trace `17d98952`（gap89 会话）；需修正 trace 绑定，否则审计证据链交叉污染。
4. **跨仓只读能力仍受限（旧欠账复现）**：newapi 与 okx 经当前 broker 做 `ls-remote` 均返回 HTTP 403（rc=128）；同时 `/work/okx` 为 shallow checkout，缺 `39303cf`/`8ee053b`/`5a2b803`/`b714ec7` 对象，导致 7596 的远端头、独有提交数、marker/diff/smoke 均无法独立复跑，只能 B-。需为审计上下文提供 newapi/okx 只读 ls-remote/fetch 或对象存档。
5. **整树测试长链 120s 超时与解包无 `.git` 伪红**：`npm run test:unit` 长链在本机超过 120s 命令上限（baseline/gap88 日志均截断于超时）；`git archive` 解包树缺 `.git` 会让 `test_credential_scan_guard.mjs` 以 `tools/scan-credentials.mjs:41 git rev-parse --show-toplevel` 报伪红 rc=1，临时 `git init` 后恢复 rc=0。建议审计/评审工具支持分段执行或自动补 `.git` 元数据。
6. **7599 marker 仅内联元数据行**：gap88 报告仅第 3 行含 ``NEWAPI-GAP88-DONE``，无独立末行 marker；7594 有第 120 行独立行。建议统一 marker 末行格式以便机器校验。
7. **7596 报告与收据证据完整但不可重放**：报告快照正文完整、marker 存在、start/milestone/done 齐全且最后快照 head 39303cf 干净；但离线 Zeal/在线接口与 pytest 结果仅来自 lane 记录，不能作为独立复跑结果（按 `UNKNOWN != PASS` 保留 B-）。

---

## 6. 全流程节（碰过的资源 / 缺失处理 / 欠账入 PLAN）

- **碰过的资源（全部只读或隔离写）**：
  - `/work/bridge`：只读查看 refs/ledger；实际审计写入在隔离克隆 `/tmp/lane-audit2118/bridge`（分支 `fix/audit-sample-7594-7599-20261221`，报告与 evidence 仅提交到该分支）
  - `/work/newapi`：只读 `rev-parse` / `cat-file` / `rev-list` / `show` / `ls-remote`；用 `git archive` 导出 gap87/gap88/baseline 到 `/tmp/lane-audit2118/`
  - `/work/okx`：只读 `ls-remote` / `cat-file` / shallow 检查；未 fetch、未 unshallow、未写工作树
  - 控制面 `~/.local/state/bridge/lane-inbox/` 与 `session-git/`：仅通过 MCP `workspace_list/read/grep` 只读；通过 `lane_notify` 写本 lane 的 milestone/done 收据
  - `/tmp/lane-audit2118/`：隔离解包、`npm ci`、临时 git 元数据、wrangler `--local --persist-to` D1、日志/evidence；未把临时依赖或日志误提交到产品代码
- **缺失时的处理/兜底**：
  - newapi/okx `ls-remote` 403 → 不伪造远端头；newapi 用本地可解析 remote-tracking ref 精确命中 sampled head 并标 UNKNOWN 限制；okx 无对象则保持 UNKNOWN/B-
  - 目标 lane 工作树 `/tmp/lane-gap87*`、`/tmp/lane-gap88-2033*`、`/tmp/lane-validatech*` 在本主机不存在 → 用本地 git 对象 `git archive` 重建隔离树；okx 无对象无法重建，如实记录
  - 原 `npm run test:unit` 120s 超时 → 改用逐段执行完成整树核验；无 `.git` 伪红 → 仅在临时快照补本地 git 元数据后复跑确认
  - 缺 `node_modules`/wrangler → 在隔离目录 `npm ci` 安装并用本地 `node_modules/.bin/wrangler` 真启动本地 D1 服务做 HTTP 冒烟（未安装全局工具）
- **欠账（已写入 `reports/audit-sample-7594-7599-20261221/PLAN.md`）**：
  - 7599 报告基线红灯表述修正 + 独立末行 marker 规范
  - 7596 okx 只读能力/对象存档补齐后复核独有 24、diff、marker、smoke，并修 trace 19e1d67d/17d98952 归属
  - 7594/7596/7599 的 lane-inbox 生命周期收据规范（start/milestone 不得缺失）
  - 跨仓 403 只读能力、整树分段执行/临时 git 元数据审计工具化
  - 生产合并/部署/接线/canary/backpressure 不在本次只读审计范围，保持 **UNKNOWN**

---

## 7. 最终自核

- 本报告与 evidence 提交于 `fix/audit-sample-7594-7599-20261221`，**只推该分支**；未合并 beta/main，未部署
- 推送后以 `git -C /work/bridge ls-remote origin refs/heads/fix/audit-sample-7594-7599-20261221` 自核：head ≠ bridge main `53f7c508`，相对 main 独有提交 = 2（WIP checkpoint `c12acdd` + 本结算提交；> 0）
- 无凭据值写入报告/日志/提交；控制面路径仅经 MCP 读取

AUDIT-SAMPLE-7594-7599-DONE
