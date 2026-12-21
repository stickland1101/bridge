# 独立抽核续跑 checkpoint — 样本 7678 / 7676（bridge）

- 分支: `fix/audit-sample-7678-7676-b-20261222`
- marker: `AUDIT-SAMPLE-7678-7676-B-DONE`
- 基线: `main` / `origin/main` = `2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`
- 上轮 checkpoint: `fix/audit-sample-7678-7676-20261222@20217d0`（7690 部署窗 cancelled，续跑）
- 状态: REPORT_READY（只推本支；未合并 main/beta；未部署）

## Gate0（实际执行）
- hostname `9e8255c7ea1b` != 控制面 `hcss-ecs-47d5`；12 位 hex 不单独证明沙箱。
- `/work` 存在；`/work/bridge` 为 git 仓；`/tmp/audit-b-wt` 为隔离 worktree。
- `origin` 经 `url.*.insteadOf` 指向 `https://code.stickland.top/v1/cred/.../bridge.git` broker（github/cnb https+ssh 共 4 条 rewrite）。
- `df -h /work`: overlay 108G，可用 106G（2%）。
- 未匿名直连 github.com 私仓；凭据值未入日志/报告/提交。

## 审计目标（当前远端头）
- 7678 `fix/pool-collapse-colaba-20261222` @ `c4d7ab956b1cdbc0cb10be884351f4f8a1c304d9`
- 7676 `fix/disk-retention-check-20261222` @ `6aae45fdf2bbf5516ebf6440ca7a42d2a1860d6b`
- 注意: 两目标支基于 `6e16c990`，当前 main `2fc3e39c` 含 PR#53 race-A；`diff main..target` 会显示删除 race-A 文件，属基线落后而非本支改动。

## 结论（详见 REPORT.md）
- [x] 7678 深核 + 隔离复跑：红 rc=1（含自造短TTL红 rc=1）→ 绿 rc=0；验收 5 项 pass；build/vet/全包/定向包 rc=0；registry shadow 有出口。结论 PASS（代码/审计），线上 UNKNOWN。
- [x] 7676 深核 + 隔离复跑：44fd6bf1 红 rc=1（2 失败）→ 最终 9 测试+wiring rc=0；install.sh 各模式 rc=0/无目标 rc=1；apply gate 缺 ack rc=2 零写入、带 ack rc=0 告警落盘。结论 PASS（代码/审计），生产 UNKNOWN。
- [x] 逐路结论、新问题节、全流程节、PLAN 欠账、evidence、最终报告与 marker 已写。
- [ ] 提交并推送本支；ls-remote 自核 head≠基线且 unique>0；lane_notify done（含新问题节）。

## 新问题（结算必须含）
- [高] 两目标远端分支在审计结算时已被删（ls-remote 0 行；非 main/beta 祖先）；本地对象/收据仍在，合并前须 keeper 恢复/重推。
- 7676 systemd --enable 仅落 unit 文件不实际 systemctl；报告摘录漏“下一步”行；installer 无 cron+systemd 跨目标双跑守卫。
- 7678 报告红夹具节仅列 2 子例（第 3 子例由本审计自造 pre-fix 红补齐）。
- 两路未合并/未部署，线上/生产/canary 均 UNKNOWN。
