# 控制面 disk retention 部署后真行核查（2026-12-22）

- Lane：`fix/disk-retention-prod-verify-20261222`；marker `DISK-RETENTION-PROD-VERIFY-DONE`
- 仓库：`bridge`；基线 `beta @ 5b00853`（= `5b00853fdad984a7f59050650d58a02a8170c3cb`）
- 只读核查：不删除任何文件，不写生产路径，不合并 main，不部署。
- 状态：CHECKPOINT（进行中，后续提交追加）

## 0. Gate0

- `hostname` = `33407aeafef5`，不是控制面 `hcss-ecs-47d5`；12 位 hex 主机名本身不证明沙箱，
  继续正面核验落点。
- `/work` 存在；`/work/bridge` 是 git 仓；`origin` 经 `url.*.insteadOf` 指向
  `https://code.stickland.top/.../stickland1101/bridge.git` broker 路径。
- `df -h /`：`overlay 108G 2.4G 106G 3% /`，充足。
- 未匿名直连 `github.com`；未读取/输出任何凭据值。

## 1. 待核查项

1. retention 策略/定时/collect cron 在仓内接线形态（含 `--ensure` 7808 待合）。
2. dry-run 真跑：确切命令、rc、候选清单字节数。
3. 判定：retention 是否真在生产跑 / 跑了删什么 / 为何 df 仍降（只读 du 汇总增长源）。
4. 逐项 PASS / FAIL / UNKNOWN；FAIL 给根治建议。
5. 登记面：registry retention 行、env、双写手装 crontab 欠账、冲突面、schema。

## 2. 结论

（核查完成后填写）
