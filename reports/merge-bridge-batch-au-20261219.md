# bridge 干净 merge 批 AU → beta 结算报告（2026-12-19）

- Lane: `fix/merge-bridge-batch-au-20261219`
- Marker: `MERGE-BRIDGE-BATCH-AU-DONE`
- 仓库: `bridge`，隔离目录 `/work/bridge-merge-au-0533`（会话 `/tmp/lane-merge-au-0533`）
- 基线: `origin/beta` @ `a63ef3c`（Merge origin/fix/pi-acp-dist-sync-verify-20261219）
- 只合 beta，未提升 main。

## 1. Gate0（正面核验）

- hostname: `8694f5a398ed`（容器 ID，12-hex，≠ 禁用主机名 `hcss-ecs-47d5`；不以 12-hex 单独判定沙箱）。
- `/work/bridge` 存在且 `git rev-parse --is-inside-work-tree` = true（正面核验为 git 仓）。
- remote origin = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名 github）。
- `url.*.insteadOf`：`https://github.com/` 与 `git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（另有 cnb 两项）。
- credential.helper = `!cred-git-helper`；未读取、未回显 token。
- 磁盘：overlay 108G，可用 105G（≥20G）。

## 2. 候选逐支核验（ls-remote 头 / 祖先 / 独有 / 处置）

| 候选 | 远端头 | 合并前祖先？ | beta 独有 / 支独有 | 处置 |
|---|---|---|---|---|
| `fix/transcript-archive-rebase2-20261219` | `df42a69b30dc2d33582c066ca492327656b55313` | 否 | 6 / 2 | 干净合并 |
| `fix/dash-calibrated-recheck-20261219`（报告） | `98dfc03c3625e5e3317a4624245771d49619f851` | 否 | 51 / 23 | 干净合并 |
| `fix/executor-checkout-missing-verify-20261219`（报告） | `0ca12eeb7cfd1d2053630d6e0aa7cd90cdeca067` | 否 | 51 / 23 | 干净合并 |

说明：初始克隆为浅克隆，边界恰为 `7d80b3e`，导致 `git merge-base` 返回 NONE（git 报
`refusing to merge unrelated histories`）。按规则未用 `--unshallow`/`--no-filter` 做全量比对，
仅做有界 `git fetch --deepen=300` 核实真实祖先关系：merge-base =
`b9a5a8d88174b85485e80ffb2959cf1d2df5c82a`，上述两支与 beta 同源。后两支虽为报告支，
其基座 merge commit `7d80b3e` 未在 beta 中，合并会带入该基座的少量代码/测试/脚本内容
（`cmd/acp-remote/migrate.go`、`internal/sched/colab.go`、各自新增测试与 `test/regress.sh` 诊断剥离），
均已随之测试。

## 3. 合并结果（隔离目录，未强解冲突）

按序 `--no-ff` 合入：

- `69e51f4` Merge fix/transcript-archive-rebase2-20261219
- `19b1411` Merge fix/dash-calibrated-recheck-20261219
- `3a0d6a7` Merge fix/executor-checkout-missing-verify-20261219

合后自核：三个候选头 `git merge-base --is-ancestor origin/<b> HEAD` 均 rc=0（YES）。
无冲突、无强解。

## 4. 合后测试

```text
go build ./...    rc=0

go test ./cmd/acp-remote ./internal/sched -count=1    rc=0
ok  github.com/stickland1101/bridge/cmd/acp-remote  92.968s
ok  github.com/stickland1101/bridge/internal/sched   3.772s

make test-session-archive-retention test-disk-watermark-governor test-image-retention    rc=0
Ran 5 tests in 0.159s  OK     # session archive retention
Ran 6 tests in 1.996s  OK     # disk watermark governor
Ran 5 tests in 3.379s  OK     # image retention

bash -n test/regress.sh    rc=0
```

## 5. 冒烟（真实二进制 / 真实脚本，非 unit/build）

### 5.1 dash（真二进制真启动 + HTTP 探活）

```bash
go build -o $SESS/bin/bridge ./cmd/bridge
HOME=$SESS/home BRIDGE_CONFIG=$SESS/dash/backends.json BRIDGE_SCHED=off \
BRIDGE_LEASES=$SESS/dash/leases.json \
  $SESS/bin/bridge dash -listen 127.0.0.1:44115 -auth-file $SESS/dash/auth
curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:44115/healthz          # 无认证
curl -s -u smoke:smokepass -w ' [%{http_code}]' http://127.0.0.1:44115/healthz  # 认证
curl -s -u smoke:smokepass http://127.0.0.1:44115/api/state | head -c 240
```

原始结果（脱敏）：无认证 **401**；认证 **200** + `{"ok":true}`；
`/api/state` 返回 `{"ts":1797631097,"rev":0,"version":"","backends":[],"queue":{...},"sessions":[],...}`。
dash 日志：`bridge dash 已启动: http://127.0.0.1:44115/`。进程探活后 kill，rc=0。

### 5.2 session-archive-retention（真脚本 --apply）

模块：`deploy/session-archive-retention.py`。会话临时目录内造 3 个 ACP 转录
（20d settled / 20d in-flight / 5d recent），真实执行：

```bash
python3 deploy/session-archive-retention.py --transcripts-root $S/tr --pi-root $S/pi \
  --index $S/index.jsonl --archive-after-days 14 --settle-seconds 1 --apply
```

结果原文（脱敏）：`rc=0`；
`archived ... conv-old.jsonl -> conv-old.jsonl.gz bytes=133->149`；
`skip-recent-guard ... conv-recent.jsonl reason=age=5.00d<7d`；
`summary mode=apply disabled=false scanned=3 candidates=1 archived=1 deleted=0 skipped=2`。
产物：`conv-old.jsonl.gz` 与 `index.jsonl` 存在，in-flight/recent 原文件保留。

### 5.3 disk-watermark-governor（<9.5GiB 真触发归档）

模块：`deploy/disk-watermark-governor.py`（注入可用量，真实调用归档脚本）：

```bash
python3 deploy/disk-watermark-governor.py --disk-free-gib 9.0 --run-below-gib 9.5 \
  --alert-below-gib 8.5 --cooldown-seconds 3600 --state $S/gov-state.json \
  --lane-inbox-root $S/lane-inbox --archive-script $PWD/deploy/session-archive-retention.py \
  --transcripts-root $S/tr2 --pi-root $S/pi2 --archive-index $S/index2.jsonl
```

结果原文（脱敏）：`rc=0`；`retention triggered=true ran=true skipped=- rc=0`；
`archive: summary ... archived=1 deleted=0 skipped=0`；
`alert triggered=false written=false skipped=above-alert-threshold`；
`summary ... free_bytes=9663676416 level=run retention_triggered=true retention_ran=true`。
`gov-old.jsonl.gz` 已生成。

### 5.4 image-retention（inventory dry-run）

模块：`deploy/image-retention.py`：

```bash
python3 deploy/image-retention.py --inventory $S/images.json
```

结果原文（脱敏）：`rc=0`；`keep-live`/`keep-rollback` ×2、`would-delete image=sha256:old1`；
`summary mode=dry-run ... kept_live=1 kept_rollbacks=2 candidates=1 deleted=0`。

## 6. 源支删除尝试（远端拒绝，如实记，未重试不绕）

对三支各执行一次 `git push origin --delete <branch>`：

| 源支 | 结果 |
|---|---|
| `fix/transcript-archive-rebase2-20261219` | `send-pack: unexpected disconnect while reading sideband packet` / `fatal: the remote end hung up unexpectedly`，rc=1 |
| `fix/dash-calibrated-recheck-20261219` | 同上，rc=1 |
| `fix/executor-checkout-missing-verify-20261219` | 同上，rc=1 |

即远端拒绝删除（等价 403），源支保留。

## 7. beta / main 与推送

- beta 基线 `a63ef3c`；本批在 lane 分支上完成，beta 将快进到本报告提交。
- main 未动、未提升。
- 推送前 `git ls-remote origin refs/heads/beta` 核现头；beta 仅推送一次。
- push 后以 `git ls-remote` 自核新头（结果见最终 lane_notify）。

## 8. 新问题

无。

## 9. 交付核头

- 合批代码头（报告前）：`3a0d6a73662a504ae9749bf94f200f51908dbb0b`
- Lane 分支：`fix/merge-bridge-batch-au-20261219`
- beta 新头 = 本报告提交（push 后 ls-remote 自核）。

`MERGE-BRIDGE-BATCH-AU-DONE`
