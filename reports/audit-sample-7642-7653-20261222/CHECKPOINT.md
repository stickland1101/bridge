# 独立抽核 checkpoint — 样本 7642 / 7651 / 7653 / 7655

- 分支：`fix/audit-sample-7642-7653-20261222`
- 基线：`main` / `origin/main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- 目标 marker：`AUDIT-SAMPLE-7642-7653-DONE`
- 状态：IN_PROGRESS（只推本支；未合并 beta/main；未部署）
- 最终报告：`reports/audit-sample-7642-7653-20261222.md`
- 证据目录：`reports/audit-sample-7642-7653-20261222/evidence/`

## Gate0 已通过

- 主机名 `0e5a3c68a44e` ≠ 控制面 `hcss-ecs-47d5`；12 位 hex 不单独当沙箱证明。
- `/work` 存在且目标仓均为 git 仓库；bridge 由 `/work/bridge` 工作树以独立 worktree 基于 main 创建。
- bridge origin 经 `insteadOf` 走 broker `code.stickland.top`；`credential.helper=!cred-git-helper`。
- `df`：108G 总量，约 105G 可用。
- okx/newapi 四副仓默认 `ls-remote` 403；只在子 shell 中间接加载 staged per-repo env 做只读 verifier，未输出/复制任何凭据值。

## 已核事实（待最终整理）

- 7642 okx @ `f5ba7d3`：vs `f82198d` = 0/4；marker 在；pytest 131 passed/5 skipped rc=0 复现；真实工具冒烟抓取 rc=0；`verify.log` 自核计数 stale（记 6aeb12e/unique=2，实际该头=3、终头=4；done 收据写 unique=3）。
- 7651 newapi @ `be666b5`：vs beta `1df6165` = 0/5；marker 在；e2e 4/4 rc=0 复现；但 `scripts/migrate.py:389` 多一个逗号 → `SyntaxError`，`py_compile` rc=1，判退回。
- 7653 bridge @ `2fdad7a`：vs main = 0/1；纯报告 1 file/224 ins；marker 在；关键门禁/根因可核；PASS。
- 7655 bridge @ `51731fe`：vs main = 0/2（checkpoint+final；提示元数据写 1）；纯报告 7 files/235 ins；marker 在；coldstart rc=0、五表验收 rc=1 `pass=9 fail=2 unknown=3 overall=FAIL`（lane_queue/lane_bindings 0 行 FAIL）逐字复现；PASS。

## 交付

- 仅 push `fix/audit-sample-7642-7653-20261222`；最终报告含 marker、逐路一行结论、新问题节、全流程节；push 后 `ls-remote` 自核并发送 done 收据。
