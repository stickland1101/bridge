# disk/memory 治理分支 Makefile 冲突解开重推（DISK-MEMORY-GOVERNANCE-V2-0925）

- 分支：`fix/disk-memory-governance-v2-20261216`
- Marker：`DISK-MEMORY-GOVERNANCE-V2-0925-DONE`
- lane_id：`lane-diskmem0925`
- 源分支 / 提交：`fix/disk-memory-governance-20261216` @ `04be93433b2736703f77b2c0b22f14a1aff48c1a`
- 基线：`beta` = `f8607c239a766ecbda765b0547366aa4c2efb828`
  （任务开始时远端 beta 为 `86a7669`；会话迁移后复检已前移到 `f8607c2`，按“最新 beta”重建）
- 隔离目录：`/tmp/lane-diskmem0925/repo`；临时文件仅写 `/tmp/lane-diskmem0925/`
- Gate0：主机 `39c866e48cb9`（12 位 hex，非控制面 `hcss-ecs-47d5`），正面确认 `/work` 存在、
  capability 凭据 `ls-remote` 目标仓可达、`/tmp` 可用 105 GiB（>20 GiB）。

## 冲突解法

只有 `Makefile` 一个冲突文件，冲突位于 `.PHONY` 续行（双方各加测试目标名）：

```make
.PHONY: ... \
	test-mcp-relay-override test-provider-status-retention test-disk-memory-governance \
	windows-dist
```

- 保留 beta 现有 `test-mcp-relay-override` 及其 target/注释块；
- 保留治理新增 `test-provider-status-retention`、`test-disk-memory-governance` 及 target/注释块；
- 无冲突标记残留；`git diff origin/beta -- Makefile` 仅见治理新增，
  `git diff 04be934 -- Makefile` 仅见 beta 原有 `test-mcp-relay-override` 项，未丢任一侧功能。

## 原分支文件清单逐项对照（10 项）

| 文件 | 原提交 04be934 | 新分支 | 核对结果 |
|---|---|---|---|
| `Makefile` | M | M（并集） | 仅双方新增项的并集，见上 |
| `deploy/cron/bridge-disk-memory-governance.cron` | A | A | 内容一致 |
| `deploy/disk-memory-governance.py` | A | A | 内容一致 |
| `deploy/provider-status-retention.py` | A | A | 内容一致 |
| `deploy/systemd/bridge-disk-memory-governance.service` | A | A | 内容一致 |
| `deploy/systemd/bridge-disk-memory-governance.timer` | A | A | 内容一致 |
| `deploy/test_disk_memory_governance.py` | A | A | 内容一致 |
| `deploy/test_provider_status_retention.py` | A | A | 内容一致 |
| `docs/disk-memory-governance.md` | A | A | 内容一致 |
| `reports/disk-memory-governance-20261216.md` | A | A | 内容一致 |

核对命令：逐文件 `git diff --quiet 04be934 HEAD -- <file>` 均为 SAME；
仅原提交 10 个路径的 `git diff --name-status` 只有 `M Makefile`。

## 验收回测

```text
$ python3 -m py_compile deploy/provider-status-retention.py \
    deploy/disk-memory-governance.py deploy/test_provider_status_retention.py \
    deploy/test_disk_memory_governance.py
OK

$ make test-provider-status-retention
Ran 12 tests ... OK

$ make test-disk-memory-governance
Ran 18 tests ... OK

$ make test-transcript-retention
Ran 16 tests ... OK
# 原 46 测试 = 12 + 18 + 16，全部 PASS

$ go build ./...
BUILD_RC=0

$ go vet ./...
VET_RC=0

$ go test ./internal/dispatch/ ./internal/dash/ ./cmd/acp-remote/ ./cmd/bridge/
ok  github.com/stickland1101/bridge/internal/dispatch   0.210s
ok  github.com/stickland1101/bridge/internal/dash       11.164s
ok  github.com/stickland1101/bridge/cmd/acp-remote      90.546s
ok  github.com/stickland1101/bridge/cmd/bridge          27.009s
GO_TEST_RC=0
```

## 推送与合并建议

- 仅推送 `fix/disk-memory-governance-v2-20261216`，不合并 `beta`、不推 `main`；
  未部署、未重启、未改生产配置。
- 推送后以 `git ls-remote` 核对该分支头与本地 `HEAD` 一致。
- **可直接进下一 merge 批**：已基于最新 `beta` (`f8607c2`) 解开 Makefile 冲突，
  原分支 9 个新增文件逐项无遗漏且内容一致，46 测试 + Go build/vet + 相关包测试全 PASS。

## 新问题

1. **beta 在任务期间前移**：开工时 `86a7669`，会话迁移后复检为 `f8607c2`
   （MERGE-BRIDGE-BETA4-0900-DONE）。已按最新 `f8607c2` 重建并验证；合入前若
   beta 再次前移，只需确认 `Makefile` 无新增冲突。
2. **会话迁移清空隔离目录**：上一会话因网关错误迁移后 `/tmp/lane-diskmem0925/repo`
   丢失，已从最新 beta 重新克隆、重放并重跑全部验收；无遗留半成品。
3. **残留风险（沿用原分支说明）**：provider-status 清理无备份且与发布方无锁，
   `--apply` 上线前建议备份目标目录；内存压力只告警不清理；`~/.local/.codeg`
   等未授权占用不在自动清理范围。

---

DISK-MEMORY-GOVERNANCE-V2-0925-DONE
