# PLAN — 独立抽核 7642 / 7651 / 7653 / 7655

## 范围与硬约束

- 只读抽核四条已结算 lane：okx crawl35 (`f5ba7d3`)、newapi merge-next2 (`be666b5`)、bridge audit-7626-rebuild (`2fdad7a`)、bridge audit-7638-7641 (`51731fe`)。
- 逐路核：远端头≠基线且 unique>0、marker 在头内、冒烟节、diff 真解、测试真跑复现；跨仓 403 诚实 UNKNOWN，绝不 PASS；UNKNOWN≠PASS。
- 只推 `fix/audit-sample-7642-7653-20261222`；不合 beta/main、不部署；凭据只走 broker/staged env，不落日志/报告/提交。

## 核查与复现步骤

1. Gate0：hostname、`/work` 五 git 仓、origin/insteadOf/helper、df。
2. 机器门：okx/newapi 用 per-repo staged env 在子 shell 做只读 `ls-remote`/`fetch`/`rev-list`；bridge 用默认 process env；核四路 head、unique、marker、diffstat。
3. 测试真跑：
   - 7642：`python3 -m pytest -q tests` rc=0（131 passed, 5 skipped）；`tools/okx_crawl_20261221_35.py` 真实抓取冒烟 rc=0；manifest 11 源文件 sha/bounds/去重计数校验。
   - 7651：`node tests/test_gap090_log_username_e2e.mjs` rc=0；`node tests/test_gap031_log_fields.mjs` rc=0；`python3 -m py_compile scripts/migrate.py` rc=1 复现语法错误。
   - 7653：`bridge cred doctor -no-broker` rc=0；env 指针缺失与 helper/gate 代码路径核读；报告关键事实对照。
   - 7655：构建分支 HEAD 二进制后真跑 `scripts/reconciler-owner-coldstart-smoke.sh` rc=0 与 `scripts/acceptance-bridge-canary-owner-20261221.sh --db ...` rc=1 逐字复现。
4. 读 inbox done 收据（workspace MCP 元数据）对齐分支/commit/marker；写报告/PLAN/evidence，commit/push，再 `ls-remote` 自核并发 done。

## 新问题 / 债务

1. **7651 退回**：`scripts/migrate.py:389` 有两个结尾逗号 `..., ,`，整文件 `SyntaxError`；`python3 scripts/migrate.py --help` rc=1、`py_compile` rc=1；beta 基线 `py_compile` rc=0。GAP-90 e2e 与 schema.sql 可用，但 SQLite 生产迁移入口被破坏；`test_gap031` 只用正则读文本没编译脚本，整树门未覆盖。需修复后重跑并补 Python 语法/执行检查。
2. **7642 自核计数不实（B-）**：`verify.log` 记录 `head=6aeb12e`、`unique_commits_vs_baseline=2`，但独立 `rev-list --count f82198d..6aeb12e`=3，终头 `f5ba7d3`=4；done 收据摘要写 unique=3（实际 4）。仍满足 head≠基线且 unique>0，但结算自核数字需纠正/写清算法。
3. **7655 提示元数据 unique=1 与实测 2 不符**（多了 checkpoint 提交 `6618447`）；分支仍满足 >0，报告/收据未夸大为 1，建议样本元数据按实际 `rev-list` 生成。
4. **凭据可见性**：默认 lane shell 只绑定 bridge，okx/newapi/one-agent/colab-lab 直接 `ls-remote` 403；须在子 shell 加载 staged per-repo env 才能只读核头。建议控制面把 per-repo 能力路径/选择逻辑统一，避免审计绕过式 sourcing。
5. **inbox 仅在控制面 MCP 可读**：执行器 `/work/.local/state/bridge/lane-inbox` 不存在；done 收据需通过 workspace MCP 读取，建议做只读镜像/挂载。
6. **共享脏工作树**：`/work/bridge` 有他路未跟踪 `.pi/mcp.json`；本审计使用独立 worktree `/work/audit-7642-7653`，不提交他路脏文件。
7. **资源迁移残留**：`/tmp` Go module cache 被会话迁移清过，coldstart 首次构建超时；已重建缓存并构建 `51731fe` 二进制复现，后续 sample 建议缓存放持久目录或记录预构建二进制路径。
8. **7651 远端 beta 状态漂移（新发现）**：done 收据（16:00Z）称 beta/main 未推；审计时 16:20Z broker `ls-remote` 显示 `refs/heads/beta` == `be666b5`（与 lane 头相同），`main` 仍 `c0b357a`。浅克隆/远端 ref 无操作者与时间戳，无法确认是 lane 事后推的还是控制面/其他流程合并，标 actor/time UNKNOWN；若 beta 真前移，`scripts/migrate.py` 语法错误已在 beta 上。机器门只能按结算合前基线 `1df6165` 计 unique=5；对当前远端 beta unique=0。控制面需记录 beta 推进者/时间并核查合并门。
9. **7651 整树 226 段汇总缺逐段日志**：分支只提交合并报告/结论，未提交 226 段逐条日志；审计未全量复跑整树门（仅复跑 GAP-090 e2e rc=0、GAP-031 rc=0），故 221 绿/5 既有红/0 新红汇总标 UNKNOWN 未独立复现；`gap89b@1939846` 在浅克隆/本地 `cat-file` 不可取，也只能 UNKNOWN。
10. **测试/口径细节债务**：7642 manifest `source_len` 为 UTF-8 字符数而非字节数（例 jamking `source_len=8297` vs 文件 10491 B；总内容 103482 B，`du -sk` 124 KiB 与实际磁盘相符），结算须写清口径；7653 报告 `ls-remote` 195 refs 到审计时漂移为 199（PASS 事实不变），`provision complete=true all 5` 未在审计内重跑；全局 `/usr/local/bin/bridge` 仍为旧版 `4c29f40`（不支持 `reconciler-owner`），复现须从分支头构建；验收脚本 `notify.inbox` 因执行器无 inbox 根仍 UNKNOWN。
