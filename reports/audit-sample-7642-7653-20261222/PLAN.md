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
