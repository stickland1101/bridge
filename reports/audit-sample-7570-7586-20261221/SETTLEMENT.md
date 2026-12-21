# AUDIT-SAMPLE-7570-7586-DONE — 独立抽样审计（7570/7579/7580/7582/7583/7586）

- **Branch**: `fix/audit-sample-7570-7586-20261221`
- **Marker**: `AUDIT-SAMPLE-7570-7586-DONE`
- **Scope**: read-only audit of 6 sampled lanes in `bridge` / `newapi` / `one-agent` / `okx`
- **Mode**: 只审计、只推本 `fix/audit-sample-7570-7586-20261221` 分支；未合并 `beta`/`main`，未部署（backpressure/canary = UNKNOWN）
- **Baseline**: bridge `main` = `53f7c50853d79db53b334b8c034315c16dfea26e`；bridge `beta` = `402346e627d1f36a06bb71e3b1a52b61c66a3d58`
- **Final self-check**: 本报告所在提交即最终头；推送后以 `ls-remote origin refs/heads/fix/audit-sample-7570-7586-20261221` 实测头 ≠ `53f7c508`，独有提交 ≥ 2（checkpoint `251dfd1` + 本结算提交）

---

## 0. Gate0 正面核对

- hostname = `a2096c0be045`，**不是**控制面 `hcss-ecs-47d5`（12-hex 主机名单独不作为沙箱证明，另核对下列项）
- cwd = `/work/bridge`；`/work` 下存在 `bridge`、`newapi`、`one-agent`、`okx`（另有 `codexacp`、`colab-lab`、`ref`）
- 全局 git `insteadOf` 指向 `https://code.stickland.top/v1/cred/v1/git/git/github/`，`credential.helper = !cred-git-helper`，远端经 capability broker 解析
- `bridge cred doctor -json` → `ok:true, ready:true, mode:full, version 4c29f40`
- `df -h /work` → overlay 108G，107G 可用
- 能力自检 `/v1/capability/self`：`kind:git, repo=stickland1101/bridge.git`，`ops=[fetch,push]`，`ref_allow=[fix/*,feat/*,beta,crawl/*]`，`merge_ref=beta`；本 lane 未执行合并
- 凭据仅经 capability broker 使用，未记录/复制/提交凭据值；未匿名直连 `github.com` 私有仓库

**Gate0 结论：PASS**（未 BLOCKED，未零写入退出）。

---

## 1. 目标映射与总表

证据源：控制面 `lane-inbox` 收据（start/milestone/done）、`session-git` 快照、`cred-broker/audit.jsonl` 推送审计、`bridge` 远端 `ls-remote`/fetch、各仓库本地基线树。

| # | lane（lane-inbox 目录） | 分支 | done 收据 commit | 远端头/独有提交核验 | marker | smoke 节 | shadow 登记 | 结论 |
|---|---|---|---|---|---|---|---|---|
| 7570 | `migration-exhausted-terminal-20261221` | `fix/migration-exhausted-terminal-20261221` | **无 done 收据** | 远端头 `d27117dd…` ≠ `53f7c508`；独有 1；只含 WIP 文档 | **无** | **无** | 无（无实现） | **D / 退回（假 DONE）** |
| 7579 | `newapi-gap85-20261221` | `fix/newapi-gap85-20261221` | `1b05c6a5…`（seq1） | 快照头 `1b05c6a5…`；远端 `ls-remote` 403（rc=128）；独有数未报/未核验 | 收据有 `NEWAPI-GAP85-DONE`；报告正文不可取 | 收据称 wrangler 真启动；本次红→绿复跑通过 | 非 gate 行为，N/A；未见登记 | **PASS**（受限：远端 403） |
| 7580 | `oa-beta-verify45-20261221` | `fix/oa-beta-verify45-20261221` | `75fe712b…`（seq2） | 自核 §12 称独有 3；远端 403 未独立核验 | 报告首尾 `OA-BETA-VERIFY45-DONE` + 收据 | 报告 §8 含确切命令/rc；本次接口复跑通过 | 纯验证无行为变更，N/A | **PASS（纯报告/纯验证，远端核验受限）** |
| 7582 | `okx-complete132-1933` | `fix/okx-complete132-20261221` | `b96e9747…`（seq2） | 收据自称独有 2（对基线 `8a00167`）；远端 403、本地缺对象，未独立核验 | 收据有 `OKX-COMPLETE132-DONE`；报告不可取 | 收据称 25/25 + 10/10 真 PineTS rc=0、pytest 95/5；未复跑 | 未取到报告，未核验 | **B-（证据受限，非假 DONE）** |
| 7583 | `okx-crawl31-20261221` | `fix/okx-crawl31-20261221` | `d8a4b0b`（7-hex，seq1） | 远端 403、本地缺对象，未核验 | 收据有 `OKX-CRAWL31-DONE`；报告不可取 | 收据称 71 rows/60 sources、pytest 37；未复跑 | 未取到报告，未核验 | **B-（证据受限，非假 DONE）** |
| 7586 | `complete133-1948` | `fix/okx-complete133-20261221` | `6340327e…`（seq1） | 线索称「独有2」；远端 403、本地缺对象，未独立核验 | 收据有 `OKX-COMPLETE133-DONE`；报告路径被引用但不可取 | 收据称 20/20 真 PineTS rc=0、pytest 94/5；基线 pytest 复跑 94/5 rc=0 | 未取到报告，未核验 | **B-（证据受限，非假 DONE）** |

> **假 DONE 点名：7570 `migration-exhausted-terminal`。** 该 lane 无 done 收据、远端分支只有 32 行 WIP checkpoint 文档、无 marker/无 smoke/无代码/无测试，却出现在「DS 审 subq 量活」的 DONE 样本中。

---

## 2. 逐 lane 审计

### 2.1 7570 `migration-exhausted-terminal-20261221` — **D / 退回（假 DONE）**

- **远端核验（可独立完成，因能力仅限 bridge）**：
  - `git ls-remote origin refs/heads/fix/migration-exhausted-terminal-20261221` → `d27117ddcb48adc99efb87eea2c0ba9b4c2f47da`（`rc=0`），基线 `main` = `53f7c508`，头 ≠ 基线
  - fetch 后 `git log --oneline 53f7c508..origin/fix/migration-exhausted-terminal-20261221` 仅 1 个提交：`WIP(migration-exhausted-terminal-20261221): checkpoint 20261221T115235Z`
  - 唯一改动：`docs/wip/migration-exhausted-terminal-20261221.md | 32 +++`（32 行 WIP 文档）
  - 该文档 §4 验收清单全部**未勾选**（`- [ ]`）：红灯夹具、三态真实运行 smoke、报告 Gate0/全流程节/新问题节、最终推送自核均未完成；§1 自述「准备写红灯验收测试与修复」
  - `git grep -n 'MIGRATION-EXHAUSTED-TERMINAL-DONE' <branch>` 无命中（marker 缺失；分支中 `SHADOW|冒烟|smoke` 仅有上游既有 Makefile docker-smoke 与无关旧报告）
  - **无三态真实 smoke**、无实现改动、无验收测试
- **lane-inbox**：`migration-exhausted-terminal-20261221/` 仅 `1-start`、`2-milestone`、`.lock`、`.rate.json`；**没有 `*-done` 收据**。milestone 自述「WIP checkpoint d27117d pushed… Exploration done; next red fixture + root fix」。
- **broker 审计交叉核对**：`wip/migration-exhausted-terminal-20261221` push 被 `scope-exceeded` 拒绝（11:52:37Z，trace `c6e7fa75`）；`fix/migration-exhausted-terminal-20261221` push 允许（11:53:00Z），与 WIP checkpoint 时间线一致；无后续完成推送证据。
- **shadow / 单一真源**：无实现、无 gate 行为、无 shadow 登记；WIP 文档还声称可推 `wip/*` 分支，但 broker `ref_allow` 实际不允许 `wip/*`（文档与能力不一致，记入新问题/PLAN）。
- **判定**：**D / 退回**。不是「远端未合并」这种半成品可接受状态，而是**无完成收据却以 DONE 名义出现**，且 WIP 文档自证验收未做 → 明确命名为 **fake/incomplete DONE**。

### 2.2 7579 `newapi-gap85-20261221` — **PASS（失败复现与修复复跑均通过；远端 403 限制）**

- **收据**：`newapi-gap85-20261221/1-done-20261221T121105Z.json`：branch `fix/newapi-gap85-20261221`，commit `1b05c6a5e0781a4413792d9a9cf225b6af59a8d1`，marker `NEWAPI-GAP85-DONE`，seq 1；摘要称 G6 admin channel CRUD e2e + blank key PUT 不再清空 key pool/multi-key state，真 wrangler 启动 smoke 通过（create/blank-update/rotate/status/delete）。
- **快照证据**：`session-git` 快照 `01a2986a-70ab…` 展示 branch head `1b05c6a5…`、root `/tmp/lane-gap85-1933/newapi`、diffstat `package.json | 2 +-`、`src/index.js | 6 ++++--`；已提取测试文件 `tests/test_g6_admin_channel_crud_e2e.mjs`（10125 B）与 `gap85.diff`（20028 B）。
- **缺陷真实存在**：基线 `/work/newapi/src/index.js:3631-3645`（本地 `main` `c0b357a`）对空 key 的注释是 keep existing，但代码仅 `if (value.key === '' && body.key === undefined) delete value.key;`，当 `body.key === ''` 时会走后续分支清空 `key`，并且未清除 `multi_key_polling_index`/状态；与测试期望冲突。
- **真实复跑（隔离副本，红→绿）**：见 §3 冒烟节。红 `rc=1`（`5 passed, 1 failed`，`blank key must not wipe the pool`），应用快照 diff 的修复 hunk 后绿 `rc=0`（`6 passed, 0 failed`）。
- **shadow**：直接 bugfix，未引入新 gate/shadow 模式，N/A。**单一真源**：修复合并进既有 `normalizeChannel`/`updateChannel` 空 key 分支，无第二套通道更新逻辑；测试挂入既有 `package.json` test 脚本链；快照 diff 仅 2 文件。
- **限制**：`ls-remote https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git` 返回 **HTTP 403，rc=128**（capability 绑定 bridge 单一仓库），无法独立确认远端头与独有提交数；完整结算报告正文未进入本地快照（全流程节原文不可逐字核验），但 done 收据 + 快照 diff/test + 红绿复跑互相印证。
- **判定**：**PASS**（审计侧受限已在 B- 说明中保留；非假 DONE）。若组织要求所有 PASS 必须完成远端 `ls-remote`，则该 lane 应标为「内容 PASS、远端待补核」。

### 2.3 7580 `oa-beta-verify45-20261221` — **PASS（纯验证/纯报告 lane）**

- **收据**：`oa-beta-verify45-20261221/2-done-20261221T121637Z.json`，marker `OA-BETA-VERIFY45-DONE`，commit `75fe712b4a3c5ba721aced8f42d2138da5fa7991`，seq 2（seq1 start Gate0 PASS）；摘要称 beta `b808388` 纯验证、未改产品代码；真 Chromium+真 Worker 67 项 65 PASS/2 KNOWN/0 FAIL；typecheck rc=0；全量 696 tests/695 pass/0 fail/1 skip；自核头 `75fe712` ≠ 基线 `b808388`，独有提交 3；beta/main 未动。
- **报告正文已完整取得并核验**（来自控制面快照，10998 B）：
  - 首行 `# OA-BETA-VERIFY45-DONE`，末行 `**OA-BETA-VERIFY45-DONE**`；明确为纯验证形态，**未修改模块**，无产品代码改动（快照仅报告/证据/PLAN 未跟踪文件）
  - 报告 §8「冒烟节（纯验证形态，未修改模块）」给出真启动命令与 rc：`npm ci --no-audit --no-fund --cache …` ✓、`wrangler d1 execute one-agent-logs --local --persist-to … --file schema.sql -y` ✓、`wrangler dev --local --ip 127.0.0.1 --port 8845` Ready、`GET /` 200、`GET /api/logs/health` 200、Playwright 1.66.1 + Chrome Headless Shell 161.0.8219.4、`verify45-rc=0`；静态资源/日志台真接口均有记录
  - §9「新问题节」存在（记录 2 次 `POST /api/logs/ingest` `net::ERR_ABORTED` INFO，D1 仍有 `ingest_src=client` 事件；已知 VERIFY41 focus / VERIFY42 未命名行复现）
  - §11「全流程节（碰过的资源 / 缺失处理 / 欠账入 PLAN）」存在，列出 `/tmp/lane-oa45-1933/`、报告/证据、PLAN 欠账
  - 证据 JSON 一致性：`verify45-browser-results.json` 67 条 = 65 PASS + 2 KNOWN + 0 FAIL，base `http://127.0.0.1:8845`；套件摘要 `# tests 696 / # pass 695 / # fail 0 / # skipped 1` 与收据一致
- **本次真实接口复跑（补充，非原浏览器路径）**：因本机离线（`npm view wrangler@4` rc=124）、无 `wrangler`/Chromium，未能重放原 wrangler+Chromium 冒烟；改为在 `/tmp/lane-audit2018/oa-smoke` 用 Node 22 type-stripping 直接加载 `/work/one-agent`（本地 `main` `3a8c244`，**非** beta `b808388`/目标分支）真实 Worker `fetch`，配合 in-memory sqlite D1 + KV，调用 `GET /api/logs/health` → `POST /api/logs/ingest` → 再 health → `GET /api/logs/query`（带 `x-log-key`），全部 200，`written=1`、`rows=1`、`total=1`，`rc=0`（日志见 §3）。
- **shadow / 单一真源**：纯验证 lane 无行为变更，shadow N/A；未改产品源码，报告与证据集中在 `reports/oa-beta-verify45-20261221/`，无复制产品逻辑。
- **限制**：远端 `ls-remote` 仍受 broker 403 限制；报告自核「独有提交 3」无法独立验证（如上游线索为「独有2」，需以远端实测为准，不在本报告擅自改判）。
- **判定**：**PASS（纯报告/纯验证）**。

### 2.4 7582 `okx-complete132-1933` — **B-（证据受限，非假 DONE）**

- **收据**：`okx-complete132-1933/2-done-20261221T121549Z.json`，marker `OKX-COMPLETE132-DONE`，branch `fix/okx-complete132-20261221`，commit `b96e97476b4f706ec94d050168a5f7ceb0e429b2`，seq 2；摘要称 25 条策略补全（逐条 manifest + 真 PineTS 冒烟 25/25 rc=0）、complete123 占位重做（10/10 covering smoke rc=0，cost-default 落 `validate/costs.py` 并有验收测试）、pytest 95 passed/5 skipped rc=0；自称仅推本分支、相对基线 `8a00167` 有 2 个独有提交，未合 beta/main、未部署。
- **独立可证部分**：broker 审计有该分支两次 push allow（11:57:35Z trace `6fcc6e49`、12:15:36Z），未见 beta/main push；start 收据显示隔离 `/work/.okx-lanes/okx-comp132-1933`、checkpoint `59d4ee4` vs 基线 `8a00167`。
- **不可证/受限**：`ls-remote` 对 `okx` 403（rc=128）；本地 `/work/okx`、`/work/ref/okx.git` 均缺 `b96e974`；无 okx 的 `session-git` 快照；报告正文（冒烟节/全流程节/shadow/单一真源）不可取；npm 离线且无 `node_modules`/`pinets`，无法复跑 PineTS 25/25 或 10/10。基线 `pytest` 复跑为 94 passed/5 skipped rc=0（与目标分支声称的 95/5 不同，不能替代目标分支验证）。
- **shadow / 单一真源**：未见 gate 行为，shadow 预期 N/A，但报告不可取无法确认；逐条 manifest 与 `validate/costs.py` 修改无法在本地目标 commit 上核验。
- **判定**：**B-**（有真实 done 收据与 broker push allow、自报内容自洽，但独立复跑/远端/报告三缺二，未达 PASS 证据门槛；不判假 DONE）。

### 2.5 7583 `okx-crawl31-20261221` — **B-（证据受限，非假 DONE）**

- **收据**：`okx-crawl31-20261221/1-done-20261221T121309Z.json`，marker `OKX-CRAWL31-DONE`，branch `fix/okx-crawl31-20261221`，commit `d8a4b0b`（7-hex），seq 1；摘要称 crawl31 COMPLETE：71 rows、62 new、60 sources saved（sha 60/60、ast 45/45）、9 dup、0 errors；GitHub 6 新 query surfaces（200）+ GitLab 2 queries（reset 后 200）；基线含未合并 crawl23/24/27/28/29 manifests；source_rows 仅计已落地 source；pytest 37 passed。
- **独立可证部分**：broker 审计有该分支两次 push allow（12:03:15Z、12:12:52Z trace），未见 beta/main push。
- **不可证/受限**：`okx` 远端 403；`d8a4b0b` 在本地任何仓库/镜像均无法解析（缺对象）；无 okx 快照；报告不可取；无 node_modules/网络，无法复跑 crawl/pytest 37。仓库当前 `source_rows`/manifests 无法对应到该 commit。
- **shadow / 单一真源**：报告不可取，未核验；从收据描述属数据 crawl，不是 gate shadow 行为。
- **判定**：**B-**（收据与推送审计自洽，但独立证据不足）。

### 2.6 7586 `complete133-1948` — **B-（证据受限；「独有2」未证实）**

- **收据**：`complete133-1948/1-done-20261221T121557Z.json`，marker `OKX-COMPLETE133-DONE`，branch `fix/okx-complete133-20261221`，commit `6340327ee568711b700abbb52cd6d7d9ee058d3e`，seq 1；摘要称 20 条策略补全，逐条 manifest + 真实 PineTS 冒烟 20/20 rc=0；pytest 94 passed/5 skipped；只推本分支、未合 beta/main、未部署；结算 `reports/okx-complete133-20261221/SETTLEMENT.md`。
- **独立可证部分**：broker 审计有该分支两次 push allow（12:10:58Z、12:15:37Z trace），未见 beta/main push；本地 `/work/okx`（基线 `8a00167`）实跑 `python3 -m pytest -q` → `94 passed, 5 skipped in 10.45s`、`rc=0`，与收据计数一致（但**不等于**目标分支 20 条补全/冒烟已验证）。
- **不可证/受限**：远端 403；本地缺 `6340327`；无 okx 快照；报告不能取；`node_modules`/`pinets` 缺失且 npm 离线，20/20 PineTS 冒烟无法复跑；任务线索的「独有2」没有远端 `ls-remote`/本地 `rev-list` 可证实。
- **shadow / 单一真源**：报告不可取，未核验；从描述属策略/数据补全，未见 gate shadow。
- **判定**：**B-**（非假 DONE；因远端与报告不可取、目标 commit 缺对象，暂不能升级 PASS）。

---

## 3. 冒烟节（本 lane 为纯报告审计；另做 2 条目标 lane 的真实接口复跑 + 1 条基线补充）

本 lane 自身**无产品模块改动**，属纯报告审计。以下为按「抽 2 条 lane 真实冒烟复现」执行的记录（均在 `/tmp/lane-audit2018/` 隔离，不改 `/work` 检出；唯一例外见 §5 的全流程说明）：

### 3.1 7579 gap85 — G6 admin channel CRUD（真实 Worker.fetch + 进程内 D1，红→绿）

- **模块**：`newapi` `src/index.js` admin channel update 空 key 分支 + `tests/test_g6_admin_channel_crud_e2e.mjs`
- **环境**：复制 `/work/newapi`（本地 `main` `c0b357add…`）到 `/tmp/lane-audit2018/newapi-smoke`；测试使用仓库既有 `tests/fake_d1_node_sqlite.mjs`（`node:sqlite` 进程内 D1）驱动真实 `worker.fetch`
- **红灯（基线，未打补丁）**：
  - 命令：`cd /tmp/lane-audit2018/newapi-smoke && node tests/test_g6_admin_channel_crud_e2e.mjs`
  - 原文 rc：**1**
  - 原文摘要：`FAIL empty key on update keeps the stored key and multi-key state` / `AssertionError [ERR_ASSERTION]: blank key must not wipe the pool` / `+ ''` vs `- 'sk-first\nsk-second'` / `== RESULT: 5 passed, 1 failed ==`（完整日志见 `evidence/gap85-red.log`）
- **绿灯（应用快照修复 hunk）**：在 `src/index.js` 将空 key/相同 key 归并进清理分支（`if (value.key === '' || value.key === String(ch.key || '')) { delete value.key; delete value.multi_key_polling_index; }`）
  - 命令：`cd /tmp/lane-audit2018/newapi-smoke && node tests/test_g6_admin_channel_crud_e2e.mjs`
  - 原文 rc：**0**
  - 原文摘要：6 项全 `PASS`，`== RESULT: 6 passed, 0 failed ==`（完整日志见 `evidence/gap85-green.log`）
- **边界**：复跑的是快照捕获的测试+修复逻辑，基线取自本地 `c0b357a`；未复跑收据所称 `wrangler` 真启动（本机无 wrangler/npm 网络，且目标 commit 对象在本地不可达）。

### 3.2 7580 oa-verify45 — logs health/ingest/query（真实 Worker.fetch 接口调用，Node 22 离线）

- **模块**：`one-agent` `src/index.js` + `src/log-api.js` 的 logs API 路由（verify45 报告 §5/§8 验证对象）
- **环境**：`/tmp/lane-audit2018/oa-smoke` 复制 `src/{index,logger,log-api}.js` 与 `worker/src/*.ts`，加 `{"type":"module"}`；Node 22 `--experimental-strip-types` 直接 import（无 wrangler、无 npm 依赖）；fake D1 用 `node:sqlite` + `schema.sql` 的 `logs` 表，fake KV 用内存 Map
- **命令**：`cd /tmp/lane-audit2018/oa-smoke && node --experimental-strip-types smoke_logs_api.mjs`
- **原文 rc**：**0**
- **原文关键输出**：
  - `health 200 {"ok":true,"service":"one-agent-logs","schema":1,...,"d1":true,"kv":true,"query_key_required":true,...,"rows":0,...}`
  - `ingest 200 {"ok":true,"written":1,"rejected":0,...,"trace_id":"874482b7…"}`
  - `health2 200 ... "rows":1 ...`
  - `query 200 {"ok":true,...,"total":1,"events":[... "msg":"audit smoke event" ...]}`
  - 完整日志见 `evidence/oa-smoke.log`
- **边界**：本地树为 `/work/one-agent` `main` `3a8c24422…`，**不是** verify45 的 beta `b808388` 或目标分支 `75fe712`；未重放 wrangler dev + Chromium 浏览器路径（本机离线且无 wrangler/Chromium，`npm view wrangler@4` 原文 rc=124）。因此这是同路由的真实接口复跑，不是原验证报告逐项重放。

### 3.3 7586 complete133 — 基线 pytest 计数补充（非目标分支冒烟）

- **模块**：`okx` 本地基线 `main` `8a00167`
- **命令**：`cd /work/okx && python3 -m pytest -q`（见 §5：会在 `/work/okx` 生成 `.pytest_cache`，已清理，后续应复制到 `/tmp` 再跑）
- **原文 rc**：**0**；输出：`94 passed, 5 skipped in 10.45s`（完整日志见 `evidence/okx-baseline-pytest.log`）
- **边界**：仅证明本地基线计数与 complete133 收据的 `94 passed/5 skipped` 一致；**未**验证目标分支 `6340327` 的 20 条策略 manifest/真 PineTS 20/20（commit 缺对象、`ls-remote` 403、`node_modules`/`pinets` 缺失、npm 离线）。此项不冒充 PineTS 冒烟复现。

---

## 4. 规则项核对汇总（shadow / 单一真源 / 全流程）

- **单源真源（single source of truth）**：
  - 7579：通过——修复落在既有 `src/index.js` 单通道更新逻辑，测试挂既有脚本链；快照 diff 仅 `package.json` + `src/index.js`。
  - 7580：通过——纯验证，无产品代码重复；报告/证据/PLAN 集中于 `reports/oa-beta-verify45-20261221/`。
  - 7570：不通过（无实现）——只有 WIP 文档，且文档自述尚待实现。
  - 7582/7583/7586：**未核验**（报告不可取、目标 commit 缺对象；不能凭收据自述判通过）。
- **shadow 登记**：抽查 6 条均未见新增 shadow gate 登记。7570 无实现；7579 直接修复不涉 shadow；7580 纯验证；okx 三条按收据描述为策略/数据/crawl，不是 gate 行为，但报告不可取，登记状态不能独立核验（不把「未取到」写成「确认没有」）。
- **统一错误分类 / 0=不限 / 验收优先**：7570 的 WIP 文档声称目标含「预算按实测供给自适应（0=不限）+ 统一 transient 分类」，但无代码无测试，未验收；7579 验收测试真实红灯后转绿；7580 验证报告有真命令/原文 rc 与全量套件；okx 三条未能独立复核。
- **whole-tree / immutable history**：未执行任何 `--no-filter`/`--unshallow`/`--find-object`、未改写历史、"未合并 beta/main、未部署。

---

## 5. 全流程节（碰过的资源 / 缺失时行为 / 欠账入 PLAN）

### 5.1 触及的资源

| 资源 | 用法 | 缺失/受限时行为 |
|---|---|---|
| `/tmp/lane-audit2018/bridge` | 隔离 clone 的 audit 分支，写报告/证据，commit + push 本 `fix/audit-sample-7570-7586-20261221` | 缺 checkout 时先按 `insteadOf` 解析；仍失败则 `lane_notify blocked` + 零写入 |
| `/work/bridge`、`/work/newapi`、`/work/one-agent`、`/work/okx` | 只读基线检查；newapi/one-agent 仅复制到 `/tmp` 后运行 | 缺仓库/对象时不用匿名 github，不伪造 PASS；记 B- / 退回 |
| `/work/ref/okx.git`、`/work/ref/okx-lane-registry.json`、`/work/.okx-lanes/okx-valcg-1933` | 只读排查 okx 镜像与邻接 lane，确认仍缺目标 commits | 镜像缺 commit 对象 → 不把镜像存在当目标分支可证 |
| 控制面 `.local/state/bridge/lane-inbox` | 读 6 条 lane 的 start/milestone/done 收据（executor 上无 `/work/.local/state` 路径，经 workspace MCP 读取） | 无 done 收据 → 7570 判 D；收据不全 → 结合 session-git/审计 |
| 控制面 `.local/state/bridge/cred-broker/audit.jsonl` | 交叉验证 push allow/deny 与目标分支、确认无 beta/main push | 不可读时以收据 + 远端 `ls-remote` 为准并降级证据等级 |
| 控制面 `.local/state/bridge/session-git` 快照 | 提取 gap85 diff/test、verify45 报告/证据；确认 okx 无快照 | 无快照 → okx lane 只能 B-，不升级 PASS |
| 远端 broker `origin` | `ls-remote`/fetch/push 仅限 `stickland1101/bridge.git` | 其它三仓 `ls-remote` 403（rc=128）→ 标记未核验，不匿名绕过 |
| `/work/okx` | 基线 pytest 误在检出内运行，生成 `.pytest_cache`；**已删除并确认 `git status --short` 为空** | 后续复跑先复制到 `/tmp`；资源异常时记录欠账 |
| 临时目录 `/tmp/lane-audit2018/{newapi-smoke,oa-smoke,evidence}` | 红绿复跑、Worker.fetch 冒烟、原文日志留档并复制进报告 `evidence/` | 临时目录可清理；报告证据随分支提交 |

### 5.2 缺失/受限时的处理

- 跨仓 `ls-remote` 403：没有改用匿名 github，也没有把不可核验写成 PASS；gap85/verify45 判 PASS 时明确标注远端受限，okx 三条降为 B-。
- npm 无网络（`npm view wrangler@4` rc=124）、`wrangler`/`pinets`/`node_modules` 缺失：未伪造 wrangler/Chromium/PineTS 复跑；对 7579 用进程内 D1 + 真实 worker.fetch 红绿复跑；对 7580 用真实 Worker.fetch + fake D1/KV 复跑同路由；对 7586 仅记录基线 pytest 计数并声明不等于目标分支冒烟。
- 本地缺目标 commit 对象：`6340327`、`b96e974`、`d8a4b0b`、`75fe712`、`1b05c6a5`（在 `/work/newapi`、`/work/one-agent`、`/work/okx`、`/work/ref/okx.git`、`/work/bridge` 均不可解析）；未用 `--unshallow`/`--find-object` 或大对象扫描强行获取。
- 7570：无法复跑三态 smoke，因为分支根本没有实现/夹具；按事实判退回并记录，而不是替其补造证据。

### 5.3 欠账入 PLAN

见同目录 `PLAN.md`：159 待补远端只读核验能力；okx 三条缺报告/快照/依赖；7570 需从 WIP 恢复真正实现；文档中 `wip/*` 指引与 broker `ref_allow` 不一致；审计复跑不应直接写在 `/work` 检出内。

---

## 6. 新问题节

1. **7570 fake/incomplete DONE**：`migration-exhausted-terminal-20261221` 无 done 收据、remote 分支 `d27117dd` 只有 32 行 WIP 文档、无 marker/无 smoke/无代码；DS 抽样却以 DONE 出现。建议立即退回并从 WIP `d27117d` 续做红灯夹具+修复+三态 smoke+正式结算，不得保留 DONE 状态。
2. **跨仓能力绑定过窄**：当前 `capability/self` 仅 `stickland1101/bridge.git`，对 `newapi`/`one-agent`/`okx` 的 `ls-remote` 全部 `HTTP 403`（rc=128），审计无法独立完成 7579/7580/7582/7583/7586 的远端头与独有提交核验；需给只读审计临时多仓 `ls-remote` 能力，或把审计放到可读该仓 lease 的上下文。
3. **目标 commit 在本地不可达**：`1b05c6a5`、`75fe712b`、`b96e9747`、`d8a4b0b`、`6340327e` 均缺失于本地基线/镜像；`/work/ref/okx.git` 仅覆盖 `main` 与 `valcg-1933` 邻接分支，不含这些结果分支。审计依赖控制面快照/收据，证据链有断层。
4. **okx 三条无 `session-git` 快照**：78 份快照中 0 份指向 okx/complete/crawl/migration lane；无法从快照提取报告/测试/diff，是 7582/7583/7586 降 B- 的直接原因。
5. **WIP 指引与 broker 策略冲突**：7570 WIP 文档要求推 `wip/migration-exhausted-terminal-20261221`，但 broker 审计显示该 ref `scope-exceeded` 拒绝（11:52:37Z），仅 `fix/*` allow；文档需改为只对 `fix/*` checkpoint 或扩展策略，避免后续 lane 误操作。
6. **离线环境阻断精确冒烟重放**：`npm view wrangler@4` rc=124，且 `/work/okx/node/node_modules`、`wrangler`、`pinets`、Chromium 不可用；verify45 的 wrangler+Chromium 原路径与 okx PineTS 冒烟无法在本审计上下文重放，只能做同路由/基线替代复跑并明确边界。
7. **verify45 独有提交数口径**：其报告 §12 自核「独有提交 3」；因远端 403 无法验证，若上游 DONE 线索记作「独有2」，需以远端 `rev-list` 复核后统一，不在缺少远端证据时直接改判。
8. **审计操作注意**：直接在某仓库 `/work/okx` 跑 pytest 会写入 `.pytest_cache`（本次已清理，`git status` 为空）；后续审计/冒烟应统一先复制到 `/tmp/lane-audit2018/...`，并用 `PYTHONDONTWRITEBYTECODE=1`/`-p no:cacheprovider`。

---

## 7. 分支自核与限制声明

- 仅推送 `fix/audit-sample-7570-7586-20261221`；未合并 `beta`/`main`；未部署、未重启、未改控制面配置。
- 基线 `main` `53f7c508…`；checkpoint `251dfd1` 已推送；本报告提交推送后 `ls-remote` 头 ≠ 基线，相对基线独有提交 ≥ 2。
- 限制：本审计 7579/7580/7582/7583/7586 的远端头与独有提交因 broker 403 不可独立确认；okx 三条未独立复跑目标分支 PineTS 冒烟；本报告已把「可证实 / 受限 / 退回」分开标注，不以收据自述替代独立验证。

**AUDIT-SAMPLE-7570-7586-DONE**
