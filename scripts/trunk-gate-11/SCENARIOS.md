# trunk-gate-11 三演练场景表（冻结）
then: bad-image 坏 pin 健康红→回滚 pin 健康绿 rollback_verified
then: bad-combination 冲突组合被踢红 conflict_kicked_red 不落盘
then: revert 提交后 revert 内容恢复 content_restored
then: run_all 三演练 rc 二值汇总，任一红 overall rc=1
then: 生产窗模式 --prod 只打印命令清单不执行（本包禁 SSH，successor 跑）
