# Deploy canary gate B（补回滚整集与 dry-run 可验）

- Lane：`fix/deploy-canary-gate-20261218b`
- Marker：`DEPLOY-CANARY-GATE-B-DONE`
- 基线：`beta` @ `ad27ed6`（隔离目录 `/tmp/lane-canarygate/repo`）
- 目标：在既有 canary gate A 已合入 beta 的基础上只补缺口：默认回滚整集脚本在 beta 缺失、回滚无 dry-run 可验。

## Gate0 与既有核对

- `hostname=e0a67e90b275`（非 `hcss-ecs-47d5`），`/work` 存在，`df` 可用 107G：Gate0 PASS。
- 隔离：`/work/bridge/.git` 存在；在 `/tmp/lane-canarygate/` 下 `git clone --shared /work/bridge repo`，未改共享 checkout；TMPDIR 固定 `/tmp/lane-canarygate/tmp`。
- 既有核对（拉取远端后）：
  - `fix/integrate-canary-gate-20261217@ec21c42`：`git merge-base --is-ancestor` 确认 **已合入 beta**，未合入 main。
  - `feat/deploy-canary-gate-20261217@a1be662`（`DEPLOY-CANARY-GATE-DONE`）：已随 `ec21c42` 合入 beta，未合入 main。
  - 四项 probe、三态 UNKNOWN stop、FAIL 回滚/报警/DB 记录在 beta 已存在，故**未重复造**。
- 识别缺口：`deploy/sync-acp-remote-from-image.py` 及测试在 beta 缺失（默认回滚整集依赖缺失，仅能靠 `--rollback-cmd`）；且 gate/回滚脚本无 dry-run 预检，无法“坏 fixture 触发回滚 dry-run 且不改现网”。

## 补充内容

1. 引入 `deploy/sync-acp-remote-from-image.py`（来源 `2547eb6` 的 acp-remote 整集同步/回滚脚本，未带入无关部署链改动）与 `deploy/test_acp_remote_sync.py`。
2. 为同步/回滚脚本增加 `--dry-run`：
   - 同步：仍做目标发现、镜像提取、`--help` 校验与 sha256 计算，只打印 `would_update`，不写缓存/备份/manifest。
   - 回滚：完整预检 manifest schema、所有目标备份存在与 sha256/大小、旧镜像 ID 存在；打印 `would_restore` 每个目标和 `would_tag`，**不恢复文件、不打 tag**。预检失败（如备份损坏）非零退出。
3. `deploy/deploy_canary_gate.py` 增加 `--rollback-dry-run`（或 `DEPLOY_CANARY_ROLLBACK_DRY_RUN=1`）：FAIL 时调用默认回滚钩子 `sync-acp-remote-from-image.py --rollback <manifest> --dry-run`，在 result/rollback-request/日志中记录 `dry_run`；UNKNOWN 仍 stop 不回滚、不推进。
4. 新增 `deploy/test_canary_gate_rollback_dryrun.py`：真实子进程跑 gate CLI + 真实回滚脚本 + 假 docker，覆盖正常 fixture 四项全过放行、坏 fixture 被抓并触发整集回滚 dry-run（镜像 + 两个 acp-remote 缓存目标预检、无写入、报警/DB 落盘）。

变更文件：

```
deploy/deploy_canary_gate.py
deploy/sync-acp-remote-from-image.py
deploy/test_acp_remote_sync.py
deploy/test_canary_gate_rollback_dryrun.py
reports/deploy-canary-gate-b-20261218.md
```

## 验收测试

实跑（隔离目录、`TMPDIR=/tmp/lane-canarygate/tmp`）：

```
$ python3 deploy/test_deploy_canary_gate.py
Ran 17 tests in 21.888s
OK
$ python3 deploy/test_acp_remote_sync.py
Ran 9 tests in 5.054s
OK
$ python3 deploy/test_canary_gate_rollback_dryrun.py
Ran 2 tests in 2.310s
OK
$ go test ./internal/bridgedb ./cmd/bridge
ok  github.com/stickland1101/bridge/internal/bridgedb 4.380s
ok  github.com/stickland1101/bridge/cmd/bridge       32.168s
```

## 冒烟（每模块真跑，含 rc 与脱敏原文）

### 1) 回滚脚本关键路径（整集 dry-run，假 docker + 真实 manifest）

命令：

```
cd /tmp/lane-canarygate/repo
FAKE_DOCKER_ROOT=/tmp/lane-canarygate/fixture-smoke/fake-docker \
python3 deploy/sync-acp-remote-from-image.py \
  --rollback /tmp/lane-canarygate/fixture-smoke/manifest.json \
  --docker /tmp/lane-canarygate/fixture-smoke/fake-docker.py --dry-run
```

结果（`RC=0`）：

```
[rollback-acp-remote] dry-run=1 preflight OK (no files/tags changed)
[rollback-acp-remote] would_restore /tmp/lane-canarygate/fixture-smoke/acp-binaries/pi-remote/0.1.28/linux-x86_64/acp-remote sha256=e1c68ed7c76e
[rollback-acp-remote] would_restore /tmp/lane-canarygate/fixture-smoke/acp-binaries/claude-remote/0.1.27/linux-x86_64/acp-remote sha256=e1c68ed7c76e
[rollback-acp-remote] would_tag bridge-control:fixture -> sha256:1111111111111111111111111111111111111111111111111111111111111111
[rollback-acp-remote] dry-run done manifest=/tmp/lane-canarygate/fixture-smoke/manifest.json targets=2 image_tag=would_restore
```

### 2) canary CLI 对坏 fixture（含占位转录）触发整集回滚 dry-run

命令：`python3 deploy/deploy_canary_gate.py --run-id smoke-bad --run-dir ... --spawn-cmd 'python3 .../spawn.py bad' ... --rollback-manifest .../manifest.json --sync-script deploy/sync-acp-remote-from-image.py --docker .../fake-docker.py --rollback-dry-run ...`（完整参数见同目录 `/tmp/lane-canarygate/fixture-smoke`，未读/打印 token）。

结果（`RC=1`）：

```
[deploy-canary] spawn ok=False placeholder: placeholder_or_non_event growth (semantic=0 generic=0)
[deploy-canary] capability_exact_repo ok=True exact repo read ok; other repo denied (exit=128, class=denied); shape-probes=absent(delete-branch,merge-protected): gap
[deploy-canary] four_repo_read ok=True four repos read with per-folder capabilities (bridge capability not reused): bridge=ok(15ms); colab-lab=ok(15ms); one-agent=ok(15ms); newapi=ok(15ms)
[deploy-canary] insteadof ok=True read from gitconfig (file:/home/collin/.gitconfig); effective rewrite verified
[deploy-canary] ROLLBACK attempted=True ok=True dry_run=True rollback dry-run ok
[deploy-canary] ALARM delivered=True channel=command
[deploy-canary] DB db record ok
[deploy-canary] verdict=fail failed=spawn unknown=- rollback_ok=True run_dir=/tmp/lane-canarygate/fixture-smoke/run-bad
```

判定：`overall=fail`，`decision={"action":"rollback","advance":false,"rollback":true}`；dry-run 后两个缓存目标仍为 new sha256、`bridge-control:fixture` 仍指 new image ID；alarm 文件存在、DB 记录 `overall=fail`、rollback-request `dry_run=true`。

### 3) canary CLI 对正常 fixture 四项全过放行

同一 fixture 改 `spawn.py good`，命令同上 `--run-id smoke-good`。

结果（`RC=0`）：

```
[deploy-canary] spawn ok=True external spawn exit=0; transcripts=1 grew_bytes=169 real=1
[deploy-canary] capability_exact_repo ok=True exact repo read ok; other repo denied (exit=128, class=denied); shape-probes=absent(delete-branch,merge-protected): gap
[deploy-canary] four_repo_read ok=True four repos read with per-folder capabilities (bridge capability not reused): bridge=ok(35ms); colab-lab=ok(69ms); one-agent=ok(66ms); newapi=ok(68ms)
[deploy-canary] insteadof ok=True read from gitconfig (file:/home/collin/.gitconfig); effective rewrite verified
[deploy-canary] DB db record ok
[deploy-canary] verdict=pass failed=- unknown=- rollback_ok=False run_dir=/tmp/lane-canarygate/fixture-smoke/run-good
```

判定：`overall=pass`、`decision=advance`、`rollback_attempted=False`。

### 4) canary CLI 对现网只读形态（真实 gitconfig + 真实 broker exact-repo + 真实 /work 四仓）

命令要点：默认真实 `git` 读取 `/tmp/.gitconfig` insteadOf；默认真实 `cred-git-helper` 走 broker 对 bridge 正读/colab-lab 拒绝；四仓用只读 `git -C /work/<repo> rev-parse HEAD`；spawn 仅写隔离 `/tmp/lane-canarygate/live-transcripts`，未写 `/work`、未写 gitconfig。

结果（`RC=0`）：

```
[deploy-canary] spawn ok=True external spawn exit=0; transcripts=1 grew_bytes=181 real=1
[deploy-canary] capability_exact_repo ok=True exact repo read ok; other repo denied (exit=128, class=denied); shape-probes=absent(delete-branch,merge-protected): gap
[deploy-canary] four_repo_read ok=True four repos read with per-folder capabilities (bridge capability not reused): bridge=ok(3ms); colab-lab=ok(3ms); one-agent=ok(3ms); newapi=ok(4ms)
[deploy-canary] insteadof ok=True read from gitconfig (file:/tmp/.gitconfig); effective rewrite verified
[deploy-canary] DB db record ok
[deploy-canary] verdict=pass failed=- unknown=- rollback_ok=False run_dir=/tmp/lane-canarygate/run-live-readonly
GITCONFIG_UNCHANGED（前后 diff 为空）
```

判定：`overall=pass`、`decision=advance`、无回滚/无报警。

## 新问题

- 既有 canary gate 已在 `beta`，仍未合入 `main`；需按流程经批准后再合 main。
- `fix/deploy-acpbin-sync-20261217@2547eb6` 的其余部署链改动（Dockerfile/run-control-compose/版本 banner）不在本任务范围；控制面部署包装仍需在部署前调用同步脚本产出 manifest 并在 gate 传 `--rollback-manifest`（否则回滚记录真实失败，不静默）。
- 当前沙箱环境凭据仅 bridge 作用域：真实 broker 对 colab-lab 等返回 403 属预期；现网只读冒烟的四仓读用本机只读 checkout HEAD 验证，生产上仍需为四仓配置各自 per-repo 命令（gate 不会复用 bridge 能力）。
- 可选 delete-branch/merge-protected shape probes 仍为接口缺口（未配时原因中显式点名 gap），G 定时探针 / C manifest 生成器仍为后续设计。
