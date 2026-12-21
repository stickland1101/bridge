# PLAN — audit-sample-7678-7676-b

- [x] Gate0 正面核（hostname、/work、git 仓、insteadOf broker、df）
- [x] 核 main=2fc3e39、目标头/基线差异、隔离 worktree
- [x] 深核 7678（pool-collapse-colaba @ c4d7ab9）并独立复跑红/绿/验收/冒烟：red rc=1（含自造短TTL red rc=1）→ green rc=0；acceptance rc=0；build/vet/pkg/acp rc=0；registry rc=0
- [x] 深核 7676（disk-retention-check @ 6aae45f）并独立复跑测试/入口冒烟/apply gate/告警：red@44fd6bf1 rc=1 → 9 测试+wiring rc=0；installer 全模式 rc=0（无目标 check rc=1）；gate blocked rc=2 零写，passed rc=0 告警落盘
- [x] 核两路报告章节、marker、单真相源、shadow 出口、部署形态、数据自造：两路 PASS（代码/审计，线上/生产 UNKNOWN）
- [x] 终判 PASS/PASS（无退回项）、新问题修复路径点名、evidence、最终报告与 marker 已写
- [ ] 推支后 ls-remote 自核 head != 基线且 unique > 0，再 lane_notify done

## 性质
纯报告/证据分支，不改产品代码；被审分支测试在隔离 worktree 复跑。

## 欠账
- [高] 恢复 7678/7676 已消失的远端分支头（用本地 c4d7ab95/6aae45fd，合并前）；否则不得按已推结算。
- 7678/7676 基于 6e16c990 落后 main 2fc3e39（零文件重叠）；恢复分支后按 merge owner 流程 rebase/merge 并跑整树门。
- 7676：systemd `--enable` 仅落 unit 文件不执行 systemctl（报告摘录漏“下一步”行）；`install.sh` 无 cron+systemd 跨目标双跑检查；补文档/测试或控制面 preflight。
- 7678 报告红夹具节仅展示 2 子例（审计自造短 TTL pre-fix 红补齐证据）；后续报告统一补齐。
- 7676 报告 marker 仅第 3 行元数据（无文末 standalone 行）；头内 marker 有效，后续报告统一。
- 两路线上事故 traces/tasks、生产 `/etc/cron.d`/旧调度/生产 dry-run/`--apply`/canary/backpressure/deploy 均为 UNKNOWN，需控制面现场核验；两路均未合并未部署。
- 两路被审报告无仓内 PLAN 真相源，待 keeper 同步；本审计不代改被审分支。
- 审计测试副作用：Go/Python 测试在 `/tmp/.local/state/...` 生成沙箱临时 sessions/dispatch/disk-retention/colab-lab 文件，已清理，不当作生产证据。
