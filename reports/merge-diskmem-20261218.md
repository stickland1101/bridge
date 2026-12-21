# Bridge beta 合入 disk-memory-governance（续跑）

- Lane：`fix/merge-diskmem-20261218`
- Marker：`MERGE-DISKMEM-20261218-DONE`
- Trace：`dbd4d8ee`
- 源支：`fix/disk-memory-governance-20261218` @ `a4ce54796637f6ae8da782b64b5652447890f7b6`
- 合入前 `beta`：`873370f6432e4a82419e0d09d75707dc02d92a1e`
- 合并基：`4c29f4071923f937ac4be9c7ca7b4feb0636055c`
- 合入方式：`--no-ff`（merge commit）
- 合入后代码提交：`60e983914537c516e34b11b98fb936730a89eb33`
- 性质：只合入既有源支并解决 `Makefile` 冲突语义；未改功能实现、未 force、不推送 `main`、不删除他人/源分支。

## Gate0、隔离克隆与基线核查

| 项 | 实测 |
|---|---|
| 主机名 | `c9c71212af18`；12 位 hex 不单独作为沙箱证据，已核对 `/work` 存在且隔离 checkout 与 git remote/insteadOf 注入有效；不等于控制面 `hcss-ecs-47d5` |
| `/work` 与磁盘 | `/work` 存在；`df -h /work` 可用约 `106G`（`107G` 总量，`2%` 已用，远大于 `20G` 门槛） |
| Git rewrite | `git config --global --get-regexp url\..*\.insteadof` 命中 GitHub -> `https://code.stickland.top/v1/cred/v1/git/git/github/`（覆盖 `https://github.com/` 与 `git@github.com:`） |
| 隔离 clone | `/work/diskmem2-iso-1797568160`；`origin` 为 broker 前缀，未使用共享 `/work/bridge` checkout，未匿名直连 GitHub |
| 会话临时目录 | `/tmp/lane-diskmem2/` |

远端 `ls-remote` 实测（推送前）：`beta=873370f6432e4a82419e0d09d75707dc02d92a1e`，源支 `fix/disk-memory-governance-20261218=a4ce54796637f6ae8da782b64b5652447890f7b6`。`git merge-base --is-ancestor a4ce547 origin/beta` 返回 `rc=1`，确认尚未合入，不是 no-op。

## 冲突语义处理与合入结果

`git checkout -b fix/merge-diskmem-20261218 origin/beta` 后执行：

```bash
git merge --no-ff --no-edit origin/fix/disk-memory-governance-20261218
```

结果：`Auto-merging Makefile` + `CONFLICT (content): Merge conflict in Makefile`（仅 `.PHONY` 相邻行冲突）。按并集语义保留双方目标，未丢弃任何一侧：

- 保留 `beta` 新增的 `test-session-backups-retention`（`.PHONY` 与目标均在）；
- 保留源支新增的 `test-disk-memory-audit`（`.PHONY` 与目标均在）；
- 保留既有 `test-disk-memory-governance` 等全部目标；
- 提交前 `grep` 无冲突标记、`git diff --check` 通过、`make -n test-disk-memory-audit test-disk-memory-governance test-session-backups-retention` 输出三条正确命令。

合并提交：`60e983914537c516e34b11b98fb936730a89eb33`；`git merge-base --is-ancestor origin/fix/disk-memory-governance-20261218 HEAD` 为 `rc=0`。

## 相关测试

合入后在隔离目录实跑（均 `rc=0`）：

```text
$ make test-disk-memory-audit test-disk-memory-governance test-session-backups-retention
test_disk_memory_audit: Ran 5 tests in 0.047s ... OK
test_disk_memory_governance: Ran 18 tests in 0.036s ... OK
test_session_backups_retention: Ran 12 tests in 0.557s ... OK
make_rc=0

$ python3 deploy/test_provider_status_retention.py
Ran 14 tests in 0.125s ... OK
provider_rc=0

$ python3 deploy/test_transcript_retention.py
Ran 16 tests in 0.108s ... OK
transcript_rc=0

$ python3 deploy/test_container_memory_limits.py
Ran 9 tests in 1.200s ... OK
container_mem_rc=0

$ python3 -m py_compile deploy/disk_memory_audit.py deploy/test_disk_memory_audit.py
py_compile_rc=0

$ go test ./internal/dispatch ./internal/dash
ok  github.com/stickland1101/bridge/internal/dispatch  0.063s
ok  github.com/stickland1101/bridge/internal/dash      12.437s
go_test_rc=0

$ go test ./cmd/bridge
ok  github.com/stickland1101/bridge/cmd/bridge  35.401s
go_bridge_rc=0
```

## 冒烟

模块：`deploy/disk_memory_audit.py`（CLI 真实启动/只读关键路径/JSON 与人类输出接口；Makefile 目标已由上方 `make` 真跑）。

1. fixture 关键路径 JSON 接口真调用
   - 确切命令：
     ```bash
     python3 deploy/disk_memory_audit.py --json --root tests/fixtures --root deploy \
       --docker-ps-fixture tests/fixtures/disk-memory-audit/docker_ps.jsonl \
       --docker-images-fixture tests/fixtures/disk-memory-audit/docker_images.jsonl \
       --meminfo tests/fixtures/disk-memory-audit/meminfo
     ```
   - 结果原文（脱敏摘录）：`audit_json_rc=0`；解析输出 `status= ok level= warn read_only= True images= {'regenerable': 2, 'rollback': 2, 'running': 2, 'unknown': 0} unknowns= []`。

2. 人类可读模式真启动并读取真实 `/` 与 `/proc/meminfo`
   - 确切命令：
     ```bash
     python3 deploy/disk_memory_audit.py --root tests/fixtures/disk-memory-audit --top-n 3 \
       --docker-ps-fixture tests/fixtures/disk-memory-audit/docker_ps.jsonl \
       --docker-images-fixture tests/fixtures/disk-memory-audit/docker_images.jsonl \
       --meminfo tests/fixtures/disk-memory-audit/meminfo
     ```
   - 结果原文（脱敏摘录）：
     ```text
     audit_human_rc=0
     audit host=c9c71212af18 status=ok level=warn read_only=true
     disk path=/ status=ok free_gib=106.15 used_gib=1.55 total_gib=107.715 below_9gib=False level=ok
     mem status=ok available_mib=300.0 total_mib=16000.0 level=warn
     images status=ok running=2 rollback=2 regenerable=2 unknown=0
     suggestions count=2 (manual review only, nothing executed)
     ```
   - 只读验证：未执行删除、未调用 Docker、未写入系统路径；临时/日志均在 `/tmp/lane-diskmem2/`。

## 推送范围

- 仅推送本 lane 分支 `fix/merge-diskmem-20261218` 并将 `beta` 快进到同一合入结果（含 merge commit 与本报告）；不 force、不推 `main`、不删分支。
- 最终远端 `beta` 头以推送后 `ls-remote` 回执为准。

## 新问题

无。
