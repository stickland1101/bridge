# 独立抽核报告 — 样本 7639 / 7640 / 7643 / 7647 / 7649 / 7654 / 7655 / 7657

- **Marker**: `AUDIT-SAMPLE-7639-7657B-DONE`
- **分支**: `fix/audit-sample-7639-7657b-20261222`
- **基线**: bridge `main` / `origin/main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- **状态**: DONE（只推本审计支；未合并 beta、未合并 main、未部署；背压/canary UNKNOWN）
- **性质**: 纯审计报告/证据分支，无产品模块代码改动；修改模块冒烟不适用。已对可复现目标做独立定向复跑并附原始 rc。
- **口径**: `PASS` = 头/unique/marker/diff/冒烟/全流程与独立复跑均一致；`B-` = 事实核过但有文档/PLAN/复现欠账；`退回` = 违反 marker/自核要求；UNKNOWN 永不写成 PASS。

## 0. Gate0（正面核落点，实测）

- hostname `ba6b8d04279a` ≠ 控制面 `hcss-ecs-47d5`；12 位 hex 不单独证明沙箱，继续核验其它条件。
- `/work` 存在；`/work/bridge` `rev-parse --is-inside-work-tree` = `true`；`/work/okx`、`/work/newapi` 均为 git 仓。
- bridge `origin` 经 `insteadOf` 指向 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker）；GitHub HTTPS/SSH 与 CNB HTTPS/SSH 共 4 条 rewrite 存在。
- `df -h /work`：overlay 108G，可用 106G（3%），充足。
- 跨仓访问：默认 shell 对 okx/newapi 为 HTTP 403；在独立子 shell 加载 `/tmp/.colab-lab/cred-broker/lane-<repo>.env`（只加载，不打印/不抄写任何凭据值）后 `ls-remote`/`fetch` 成功；未匿名直连 github.com 私仓。
- **Gate0 结论：PASS**，未触发 BLOCKED / 零写停。

## 1. 机器门（ls-remote / 头≠基线 / 独有>0 / marker / diff）

| # | lane / 仓 | 远端分支 | ls-remote 实测头 | 基线 | 独有提交 | 头≠基线 | marker | diff 真解 |
|---|---|---|---|---|---|---|---|---|
| 7639 | validate-ck / okx | `fix/okx-validate-ck-20261221` | `dfa7faa4cfbd5d322959e987ce69bd7391d543bf` | main `8a001674` | 26 | 是 | 根 `OKX-VALIDATE-CK-DONE` + 报告文本 | 45 files / +4731，含 19 个非 reports（tools/poolCK/TODO）真实改动 |
| 7640 | audit-7621-7632 / bridge | `fix/audit-sample-7621-7632-20261221` | `35aa0c0423af3317e5448dc20193f56d9d3f60a0` | main `6e16c99` | 3 | 是 | 报告内 `AUDIT-SAMPLE-7621-7632-DONE`（第4/182行） | 13 files 全在 `reports/audit-sample-7621-7632-20261221*`（含 PLAN/evidence） |
| 7643 | complete139 / okx | `fix/okx-complete139-20261221` | `7c162d4b97a7db0dbc589a1c8ba105f2ecbcebc5` | main `8a001674` | 3 | 是 | `reports/okx-complete139-20261221/OKX-COMPLETE139-DONE` + SETTLEMENT | 47 files 全在 reports（纯报告 lane） |
| 7647 | audit-7613-7637 / bridge | `fix/audit-sample-7613-7637-20261221` | `69936f3a243b5bc71e63a95e9038da5acfc7f451` | main `6e16c99` | 2 | 是 | 报告头/尾 `AUDIT-SAMPLE-7613-7637-DONE`（第1/4/191行） | 10 files 全在 `reports/audit-sample-7613-7637-20261221*`（含 PLAN/evidence） |
| 7649 | complete140 / okx | `fix/okx-complete140-20261221` | `524dd30bd611ed37dd94942ca1f50fddca986293` | main `8a001674` | 2 | 是 | `reports/okx-complete140-20261221/OKX-COMPLETE140-DONE` + SETTLEMENT | 63 files 全在 reports（纯报告 lane） |
| 7654 | crawl36 / okx | `fix/okx-crawl36-20261221` | `6326558d081b8067a5270eef41fef03ae6ed0684` | main `8a001674`；crawl35 `6aeb12e` | vs main 22；vs crawl35 5 | 是 | **整树无独立 marker 文件**；仅文本见 PLAN/SETTLEMENT | 真实代码+测试+8 条落盘源码（非 reports 15+ 文件） |
| 7655 | audit-7638-7641 / bridge | `fix/audit-sample-7638-7641-20261221` | `51731fe8e5a8cd938e1cf4349ec219367f73fbc9` | main `6e16c99` | 2 | 是 | 报告内 `AUDIT-SAMPLE-7638-7641-DONE`（第5/113行） | 7 files 全在 `reports/audit-sample-7638-7641-20261221*`（含 PLAN/evidence） |
| 7657 | merge-newapi-next3 / newapi | `fix/merge-newapi-next3-20261222` | `55afc2330b2fa4f37cbafb05decc0d48f3d1a6ae` | `1df6165`（beta FF `be666b5`） | vs `1df6165` 6；vs live beta `be666b5` 1（报告） | 是 | 报告内 `MERGE-NEWAPI-NEXT3-DONE`（第3行） | vs 基线 7 非 reports 为 gap90 真代码改动 + 3 报告；vs beta 仅 1 报告 |

补充：bridge 三路 `merge-base --is-ancestor 6e16c99 <head>` 均 rc=0，`rev-list --left-right --count` 均 `0 N`（N=3/2/2>0）。okx 四路对象均在本地 shallow 仓 fetch 后核验，未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对。

## 2. 逐路结论（一行/路）

- **7639 validate-ck @ dfa7faa → B-**：头/unique=26/marker/diff 真解；冒烟节含模块+确切命令+rc 原文（`smoke.txt`）；独立复跑 `py_compile` rc=0、`batchCK list` rc=0、`verify` 10/10 rc=0、`pytest tests/test_validate.py` 30 passed rc=0。**欠账**：无独立 `PLAN.md`，欠账只写进 `TODO.md` CK 节；2h/1d UNKNOWN 等已诚实登记。
- **7640 audit-7621-7632 @ 35aa0c0 → PASS**：纯报告审计支；头/unique=3/marker/diff 全在 reports+PLAN/evidence；报告含 Gate0、机器门、逐路结论、独立复跑、新问题节、全流程节、PLAN 欠账、推支后自核；未改产品代码（纯报告注明）。
- **7643 complete139 @ 7c162d4 → B-**：头/unique=3/marker/diff 真解（纯报告 lane）；独立复跑整树 `pytest -q` = `94 passed, 5 skipped` rc=0 与结算一致；新问题节/全流程节/PLAN 齐。**欠账**：验收命令写 `smoke.py orig bldXp6gY ykzrcWQf ... HERuuRt5` 含 `...` 省略，且临时 `smoke.py` 未入仓，复现命令非确切。
- **7647 audit-7613-7637 @ 69936f3 → PASS**：纯报告审计支；头/unique=2/marker/diff 全在 reports+PLAN/evidence；报告含 Gate0/远端 pin/逐路一行/真跑原文 rc/新问题节/全流程节/最终自核；跨仓 403 如实 B-/UNKNOWN（未洗 PASS）；无产品代码改动（纯报告注明）。
- **7649 complete140 @ 524dd30 → PASS**：头/unique=2/marker/diff 真解（纯报告 lane）；独立复跑整树 `pytest -q` = `94 passed, 5 skipped` rc=0 与结算一致；冒烟节含模块 `validate/pine_run.py`→`node/run_pine.mjs`、确切完整命令与 `orig_rc=1`/`done_rc=0` 原文；新问题（真实行情 UNKNOWN 等）/全流程/PLAN 齐备。
- **7654 crawl36 @ 6326558 → 退回**：头/unique=5(vs crawl35)/diff 真（代码+测试+8 条源码）；独立复跑整树 `pytest -q` = `139 passed, 5 skipped` rc=0 与结算一致，smoke.log 有真实公共 API/落盘证据。**退回项**：①整树无独立 `OKX-CRAWL36-DONE` marker 文件（仅 PLAN/SETTLEMENT 文本出现；相邻 crawl32/33 有独立文件，沿用 crawl34 退回口径）；②`reports/okx-crawl36-20261221/verify.log` 自核头仍为旧 `beee1e3088eef2f7aa1094a77c32248a1d90c9e6` / `unique_commits_vs_base=4`（ls-remote 段亦为旧头），最终远端头为 `6326558...` / unique=5，自核落后于末笔文档提交。
- **7655 audit-7638-7641 @ 51731fe → PASS**：纯报告审计支；头/unique=2/marker/diff 全在 reports+PLAN/evidence；报告含 Gate0/逐路结论/五表 0 行 FAIL 独立复现（验收脚本真跑 rc=1）/冒烟门禁复跑/新问题节/全流程节/PLAN/自核；无产品代码改动（纯报告注明）。
- **7657 merge-newapi-next3 @ 55afc23 → B-**：头=远端、vs 基线 `1df6165` unique=6；`beta` live=`be666b5`（`1df6165..be666b5` FF，gap90 `21e18ba` 为 beta 祖先 rc=0；`main` 仍 `c0b357a`；gap90 源支远端已删=ls-remote 空）；marker 在报告第3行；独立复跑 `node tests/test_gap090_log_username_e2e.mjs` = 4 passed/0 failed rc=0、`test_gap031_log_fields.mjs` = 12 passed/0 failed rc=0；冒烟节含模块+确切 wrangler/HTTP 命令与 rc 原文；新问题节/全流程节齐。**欠账**：树内无独立 `PLAN`/`TODO`/`BACKLOG` 文件，报告自报并在 §6/§7 记欠账（PLAN 欠账）。

## 3. 独立复跑（确切命令 + rc 原文摘要；完整日志见 evidence/）

隔离 worktree 均只读检出目标头，未改被审仓工作树：

- 7639：`python3 tools/okx_online_validate_batchCK.py list` → `list_rc=0`；`... verify` → `pool_sha_verified 10 / 10` `verify_rc=0`；`python3 -m pytest -q tests/test_validate.py` → `30 passed in 3.72s` `pytest_rc=0`（`evidence/smoke_repro_7639.log`）。
- 7643：`python3 -m pytest -q` → `94 passed, 5 skipped in 8.98s` `pytest_rc=0`（`evidence/smoke_repro_7643.log`）。
- 7649：`python3 -m pytest -q` → `94 passed, 5 skipped in 6.17s` `pytest_rc=0`（`evidence/smoke_repro_7649.log`）。
- 7654：`python3 -m pytest -q` → `139 passed, 5 skipped in 10.22s` `pytest_rc=0`（`evidence/smoke_repro_7654.log`）。
- 7657：`node tests/test_gap090_log_username_e2e.mjs` → `GAP-90 e2e: 4 passed, 0 failed` `gap90_e2e_rc=0`；`node tests/test_gap031_log_fields.mjs` → `GAP-031 unit: 12 passed, 0 failed` `gap031_rc=0`（`evidence/smoke_repro_7657.log`）。
- 本审计支为**纯报告分支**，无被修改产品模块，故“修改模块冒烟”不适用；以上为对可复现目标的独立定向复跑，不冒充被审 lane 的完整在线/wrangler HTTP 冒烟。

## 4. 新问题节

1. **7654 缺独立 marker 文件**：`git ls-tree -r 6326558 | grep OKX-CRAWL36-DONE` 为空；marker 仅在 `SETTLEMENT.md:3` 与 `PLAN.md` 文本。列为退回项。
2. **7654 `verify.log` 自核陈旧**：记录 local/remote head `beee1e3...`、unique=4、ls-remote 列表含旧 crawl36 头；最终远端为 `6326558...`、unique=5（末笔文档提交后未刷新自核）。列为退回项。
3. **7639 欠账未入 PLAN**：整树无 `PLAN.md`，欠账只写进 `TODO.md` 的 CK 批欠账节；按“欠账入 PLAN”口径记文档欠账。
4. **7643 复现命令不确切**：SETTLEMENT 的 smoke 命令含 `...` 省略，且 `smoke.py` 为临时文件未入仓；仅 `smoke.jsonl`/manifest 入仓，按“确切命令”口径记复现欠账。
5. **7657 缺独立 PLAN 文件**：树根无 `PLAN`/`TODO`/`BACKLOG`，报告 §6 第8条自报并把欠账写在 §6/§7；按“欠账入 PLAN”口径记欠账。
6. **跨仓 403 边界**：默认 shell 对 okx/newapi 403；本审计通过既有 capability lane env 子 shell 成功 ls-remote/fetch，未把 403 当 PASS，也未打印/抄写凭据值。无新增 UNKNOWN 洗白。

## 5. 全流程节（资源 / 不存在怎么办 / 欠账）

- **碰过的资源**：
  - `/work/bridge`（创建本审计支，仅新增 `reports/audit-sample-7639-7657b-20261222/`）。
  - `/work/okx`、`/work/newapi`（只读 fetch 目标分支对象；不修改受跟踪工作树）。
  - `/tmp/audit-wt-okx-7639|7643|7649|7654`、`/tmp/audit-wt-newapi-7657`（隔离 `git worktree` 只读检出，用于独立复跑）。
  - `/tmp/.colab-lab/cred-broker/lane-{okx,newapi}.env`（子 shell 加载，凭据值不入日志/报告/提交）。
  - `/work/bridge/reports/audit-sample-7639-7657b-20261222/{PLAN.md,CHECKPOINT.md,AUDIT-REPORT.md,evidence/*}`。
  - 远端仅 `origin/fix/audit-sample-7639-7657b-20261222`（只推本支）。
- **资源不存在/失败时怎么办**：
  - `/work` 或目标仓缺失 → Gate0 BLOCKED + `lane_notify(blocked)` + 零写停。
  - checkout 缺失 → 先查 `insteadOf`；缺失则手动补 GitHub→broker rewrite 后隔离 clone 验证；仍不通则 blocked 零写停。
  - 跨仓 403 → 先查 capability lane env；不可用则如实记 UNKNOWN，不匿名直连、不洗 PASS。
  - worktree/临时目录缺失 → 从已 fetch 对象重建 worktree；验证失败保留原始 rc，不改写成 PASS。
  - 凭据缺失/过期 → 不抄值、不落 argv/日志；需要时经 capability broker 重新签发，仍不可用则 blocked。
- **欠账**：本审计支自身无未完成核验；被审发现项已登记到本支 `PLAN.md`「登记欠账（不代改被审分支）」与新问题节，不代改被审分支、不合 beta/main、不部署。
- **通用规则对照**：单真相源=head+ls-remote+分支内证据；不加限制；未把 build/unit 冒充真冒烟；整树 pytest 真实复跑；未改写不可变历史；shadow/背压/canary 不推断 PASS；错误分类按 PASS/B-/退回/UNKNOWN 统一；复用现成 git/pytest/node 工具，无复制粘贴模块。

## 6. 最终自核

- 远端分支 `fix/audit-sample-7639-7657b-20261222` 头 ≠ 基线 `6e16c990f561f366b89eff60513c6ed94fa47a55`，且 `origin/main..HEAD` 独有提交数 >0。
- 头内 marker `AUDIT-SAMPLE-7639-7657B-DONE` 存在于本报告。
- 推支后实测记录见 `evidence/final_selfcheck.log`。

AUDIT-SAMPLE-7639-7657B-DONE
