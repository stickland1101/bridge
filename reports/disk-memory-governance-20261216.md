# 控制面磁盘/内存贴线治理（DISK-MEMORY-GOVERNANCE-0148）

- 分支：`fix/disk-memory-governance-20261216`
- Marker：`DISK-MEMORY-GOVERNANCE-0148-DONE`
- 基线：`beta` = `0f7dccff0126202927d0adb1564f60d7c2db88d6`
- 隔离 worktree：`/work/bridge-diskmem0148-191ac6`
- 会话临时目录：`/tmp/lane-diskmem0148-191ac6`
- 主机：`191ac63dda3b`（非控制面 `hcss-ecs-47d5`）

## Gate0 / 续跑核查

| 项 | 实测 |
|---|---|
| 租约 / 执行器 | `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`、`BRIDGE_CRED_LANE=25f76040`；`/work` 存在 |
| 隔离目录 | `/work/bridge-diskmem0148-191ac6`；会话临时目录 `/tmp/lane-diskmem0148-191ac6` |
| 远端目标分支 | 开工 `ls-remote` 无 `refs/heads/fix/disk-memory-governance-20261216`；本分支无既有远端进度可续 |
| 远端 beta | 开工 `ls-remote`：`0f7dccff…`；收尾前复查已由其他 lane 推进到 `70bc52a52db16cbc66a6aabc76d7096dc1ace39a` |
| 取仓 | `--single-branch --branch beta` 隔离克隆，创建本地目标分支；未做无 refspec 全量 fetch/比对 |
| 基线已有能力 | `deploy/transcript-retention.py` 已存在（活跃不碰/双判稳定/过期 gzip/`--apply-delete` 独立开关），本分支不改写，仅接入触发线与回归 |

## 交付内容

### 1. 磁盘 / 内存触发线

`deploy/disk-memory-governance.py`（纯标准库，默认 dry-run）：

| 指标 | warn | critical | 动作 |
|---|---|---|---|
| 磁盘可用空间 | `<= 12 GiB` | `<= 8 GiB` | 磁盘到 warn/critical 才进入低风险清理候选；显式 `--apply` 才执行 |
| `MemAvailable` | `<= 512 MiB` | `<= 256 MiB` | 只告警；不启动 gzip/CPU 工作 |
| 探针失败 | `unknown` | `unknown` | 不触发动作，退出码 0，stderr warning |

- 阈值含等号；总体 level 取磁盘/内存更严重者（`critical > warn > unknown > ok`）。
- 环境变量/CLI 可覆盖；非法、越界、`critical >= warn` 回退默认并告警。
- `--apply` 且磁盘到线时，固定按顺序运行：
  1. `transcript-retention.py --apply`（仅 gzip；**不传 `--apply-delete`**）；
  2. `provider-status-retention.py --apply`。
- 不执行 `rm` / `find -delete`，不碰 `~/.local/.codeg`、回滚镜像、配置或二进制。
- `--json` 输出机器可读快照；动作失败返回退出码 3。

### 2. provider-status 历史条目保留期清理

`deploy/provider-status-retention.py`（纯标准库，默认 dry-run）：

- 默认 root 发现与 `internal/dash/provider_status.go` 对齐：
  `BRIDGE_PROVIDER_STATUS_DIR` / `COLAB_LAB_PROVIDER_STATUS_DIR` >
  `~/.config/bridge/provider-status` >
  `$COLAB_LAB_STATE/provider-status` 或 `~/.local/state/colab-lab/provider-status` >
  `~/.config/bridge/provider-status.d`。
- `events`：删除 `ts` 早于保留期（默认 14 天）的条目；保留上限默认 500 条
  （`--max-events 0` 表示只按时间）。缺 `ts` / 非法 `ts` 保守保留。
- `backends`：同名（trim + 小写）重复行合并，按既有 dash 评分保留最佳行，
  保持首次出现顺序；空 name 不去重。`--no-dedupe-backends` 可关闭。
- 保留 `provider/kind/updated_at` 等全部其它字段；当前 backends/state 不丢失。
- 只处理 root 下直接普通 `*.json`；拒绝 `/`、symlink root、跳过 symlink/非法 JSON。
- 写前 `(inode,size,mtime_ns)` 快照 + settle 后复检，变化即跳过；
  同目录临时文件 + fsync + `os.replace` 原子写，保留权限位；不缩小则跳过。
- 配置非法不退出，回退默认并 stderr warning；`--json` 只输出 summary。

### 3. 接线示例（仓库文件，未安装、未改线上）

- `deploy/systemd/bridge-disk-memory-governance.{service,timer}`：每 15 分钟，
  默认不带 `--apply`（dry-run）。
- `deploy/cron/bridge-disk-memory-governance.cron`：每 15 分钟 dry-run 日志示例。
- `docs/disk-memory-governance.md`：阈值、动作、安全边界、接线、回测、回滚。
- `Makefile`：新增 `test-provider-status-retention` /
  `test-disk-memory-governance`。

## 回测结果（本轮实跑）

```text
$ python3 -m py_compile deploy/provider-status-retention.py \
    deploy/disk-memory-governance.py \
    deploy/test_provider_status_retention.py \
    deploy/test_disk_memory_governance.py
OK

$ make test-provider-status-retention
Ran 12 tests ... OK

$ make test-disk-memory-governance
Ran 18 tests ... OK

$ make test-transcript-retention
Ran 16 tests ... OK
```

临时目录端到端冒烟（不碰真实状态）：

```text
$ BRIDGE_PROVIDER_STATUS_DIR=$rt/provider \
  CODEG_ACP_TRANSCRIPTS=$rt/transcripts \
  python3 deploy/disk-memory-governance.py \
    --disk-warn-gib 1024 --disk-critical-gib 512 --apply
governance level=critical cleanup_triggered=true
action transcript-retention rc=0 elapsed_ms=286
action provider-status-retention rc=0 elapsed_ms=338
summary mode=apply files=1 candidates=1 rewritten=1
        events_pruned=1 backends_pruned=1 bytes_saved=122
rc=0
# 校验结果：backends=1（保留 healthy 行）、events=['fresh']、updated_at 不变；
# 实际命令只含 --apply，未出现 --apply-delete。
```

真实只读探测（默认阈值）：

```text
$ python3 deploy/disk-memory-governance.py --json
disk free_gib=105.63 total_gib=107.72 warn_gib=12.0 critical_gib=8.0 level=ok
mem available_mib=9595.4 warn_mib=512 critical_mib=256 level=ok
cleanup_triggered=false triggers=[]
```

未运行 Go 测试：本执行器无 `go` 可执行文件（`go: command not found`）；
本分支未修改任何 Go 文件。合入前建议在控制面/有 Go 环境处补跑
`go test ./internal/dispatch/ ./cmd/acp-remote/ ./cmd/bridge/`。

## 回滚

- 本分支只推送分支，**未合并 `beta`、未部署、未安装 cron/systemd、未重启服务**；
  不采用该分支或 `git revert` 即可。
- provider-status 清理不可逆且无备份：上线前可先复制目标目录到临时位置；
  清理只删旧 `events` 与重复 `backends`，保留其它字段/当前状态。
- 转录只做 gzip 可逆（`gzip -dk <id>.jsonl.gz`）；本触发器不会删除归档，
  `--apply-delete` 仍须人工单独开启。

## 新问题

1. **远端 beta 已前移**：开工基线与远端 beta 均为 `0f7dccff…`，收尾前远端
   `beta` 已变为 `70bc52a5…`。本分支未 rebase/合并（按交付约束只推分支），
   合入前需由控制面按最新 beta 做集成检查；`Makefile` 可能与同期分支有文本冲突。
2. **Go 兼容测试本机无法执行**：执行器缺 Go 工具链；虽本分支无 Go 改动，但
   `transcript-retention` 与 `internal/dispatch` 的压缩转录兼容回归尚未在本轮
   实跑，需在控制面补跑。
3. **provider-status 发布方无锁/版本**：本工具用写前快照+settle 跳过降低竞态，
   但不能完全消除与 publisher 的并发写入；若 publisher 随后重写旧形状，旧
   events/重复 backends 可能重新出现。根治需 publisher 侧原子 rename +
   保留期裁剪。
4. **内存压力只告警不清理**：为避免在低内存时启动 gzip 反而加剧压力，内存到线
   不触发动作；且 `MemAvailable` 是主机口径，不能替代 dispatch/cgroup 的储备
   判定，502/256 MiB 阈值需结合线上派发门观测调参。
5. **未治理的占用仍在**：按“不盲删”约束，`~/.local/.codeg`、回滚镜像不在触发器
   范围；30 天归档删除仍需人工审清单后运行 `transcript-retention.py
   --apply-delete`。

---

DISK-MEMORY-GOVERNANCE-0148-DONE
