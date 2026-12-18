# 僵尸会话收口 rebase 分支核验（ZOMBIE-CLOSE-VERIFY-DONE）

- 任务：`6211`，lane：`fix/zombie-close-verify-20261218`
- 核验目标：`fix/zombie-session-close-rebase-20261218@4ff07443251779cd561ce89831d97f484fc9bb41`
- 当前 `main`：`b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`
- 性质：只读核验 + 真实二进制夹具冒烟 + 本报告分支；**未合并 `main`、未推目标分支、未执行生产 5699 收口、未直接改 DB、未触碰线上 5663/5699**
- Marker：`ZOMBIE-CLOSE-VERIFY-DONE`

## Gate0 与隔离环境

- `hostname = d753b7a0ac2f`（12 位 hex 不单独视作沙箱证明；正面核对通过：非控制面 `hcss-ecs-47d5`、`/work` 存在、可写空间约 `104G`，≥20G）。
- `/work/bridge` 为有效 git 仓库；`git config -l` 实测存在 broker rewrite：
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf=https://github.com/`（及 `git@github.com:` / CNB 规则）。
- 凭据走 capability broker（仅核对 `BRIDGE_CRED_*` 变量名存在，token 值未读取、未记录）；clone/fetch/push 均经 broker，无匿名直连 GitHub 私仓。
- 唯一隔离 clone：`/work/bridge-zombie-session-close-rebase-keeper2333`；会话临时目录：`/tmp/zombie-close-verify-YZlsut`（含 `main-baseline`、`branch-verify` detached worktree）。未修改共享 `/work/bridge` checkout。
- 本分支：`fix/zombie-close-verify-20261218`（基于目标 `4ff0744`，仅新增本报告）。

## 远端基线与 rebase 核验

```text
$ git ls-remote origin refs/heads/main refs/heads/fix/zombie-session-close-rebase-20261218
4ff07443251779cd561ce89831d97f484fc9bb41	refs/heads/fix/zombie-session-close-rebase-20261218
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/main
```

```text
$ git merge-base --is-ancestor origin/main HEAD; echo $?
0
$ git rev-list --count origin/main..HEAD
5
$ git rev-list --count HEAD..origin/main
0
```

- 目标分支直接基于当前 `main@b4ce142`，无落后提交、无 rebase 冲突；差异仅 9 个相关文件：
  `cmd/bridge/sched.go`、`cmd/bridge/sched_zombieclose.go`、`cmd/bridge/sched_zombieclose_accept_test.go`、
  `docs/zombie-session-closeout.md`、`internal/sched/codegapi.go`、`internal/sched/codegapi_zombie_test.go`、
  `internal/sched/zombieclose.go`、`internal/sched/zombieclose_test.go`、`reports/zombie-session-close-20261218b.md`。

## FAIL_TO_PASS 先失败证据（真实二进制 + 同一夹具）

夹具：`/tmp/zombie-close-verify-YZlsut/fixture_smoke.py`（Python 标准库 fake codeg HTTP server，仅替身 API，dummy token，未接触生产 DB/codeg）。会话 5663 停长 36h + 转录不增长；5699 停长 38h，在首次 `acp_list_connections` 后 0.45s 向转录追加一行触发增长；无活连接。

main 基线真实二进制 `bridge-main` 先失败：

```text
$ python3 /tmp/zombie-close-verify-YZlsut/fixture_smoke.py baseline /tmp/zombie-close-verify-YZlsut/bridge-main
FIXTURE=baseline BIN=/tmp/zombie-close-verify-YZlsut/bridge-main
CMD=/tmp/zombie-close-verify-YZlsut/bridge-main sched close-zombies -apply -sample-window 1s
RC=2 ELAPSED=0.07s
STDOUT=''
STDERR='flag provided but not defined: -apply\nUsage of sched close-zombies:\n  -agent string\n ...'
FAKE_UPDATES=[]
FAKE_STATE={"5663":"in_progress","5699":"in_progress"}
FAKE_GROWTH=[]
AUDIT_RECORDS=0
ASSERT_BASELINE=PASS
```

目标分支 `4ff0744` 真实二进制 `bridge-branch` 转绿：

```text
$ python3 /tmp/zombie-close-verify-YZlsut/fixture_smoke.py branch /tmp/zombie-close-verify-YZlsut/bridge-branch
FIXTURE=branch BIN=/tmp/zombie-close-verify-YZlsut/bridge-branch
CMD=/tmp/zombie-close-verify-YZlsut/bridge-branch sched close-zombies -apply -sample-window 1s
RC=0 ELAPSED=2.13s
STDOUT='zombie-close: candidates=2 closed=1 would_close=0 verified=1 dry_run=false skipped_live=0 skipped_growing=1 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0\n  skipped_growing conversation=5699 status=in_progress-> age=152535s agent=custom:pi-remote branch=fix/growing-5699 transcript_bytes=30 reason=transcript grew between two snapshots\n  cancelled conversation=5663 status=in_progress->cancelled age=145335s agent=custom:pi-remote branch=fix/zombie-5663 transcript_bytes=15 reason=zombie: stalled + transcript non-growing + no live connection\n'
STDERR=''
FAKE_UPDATES=[{"conversationId":5663,"status":"cancelled"}]
FAKE_STATE={"5663":"cancelled","5699":"in_progress"}
FAKE_GROWTH=[{"size":30,"at":1797609602.3559413}]
AUDIT_RECORDS=1
AUDIT_BRIEF={"dry_run":false,"candidates":2,"closed":1,"verified":1,"skipped_growing":1,"actions":[...]}
ASSERT_BRANCH=PASS
```

fail-closed 夹具（连接快照读取返回 HTTP 500）：

```text
$ python3 /tmp/zombie-close-verify-YZlsut/fixture_smoke.py failclosed /tmp/zombie-close-verify-YZlsut/bridge-branch
FIXTURE=failclosed BIN=/tmp/zombie-close-verify-YZlsut/bridge-branch
CMD=/tmp/zombie-close-verify-YZlsut/bridge-branch sched close-zombies -apply -sample-window 1s
RC=1 ELAPSED=0.05s
STDOUT='zombie-close: candidates=2 closed=0 would_close=0 verified=0 dry_run=false skipped_live=0 skipped_growing=0 skipped_recent=0 skipped_missing_transcript=0 skipped_limit=0\n'
STDERR='sched close-zombies: zombie close: snapshot connection conn-fail: get session snapshot conn-fail: codeg api acp_get_session_snapshot: HTTP 500: {"code": "boom", "message": "snapshot read failed"}\n  warning: zombie close: snapshot connection conn-fail: get session snapshot conn-fail: codeg api acp_get_session_snapshot: HTTP 500: {"code": "boom", "message": "snapshot read failed"}\n'
FAKE_UPDATES=[]
FAKE_STATE={"5663":"in_progress","5699":"in_progress"}
FAKE_GROWTH=[]
AUDIT_RECORDS=1
AUDIT_BRIEF={"dry_run":false,"candidates":2,"closed":0,"verified":0,"skipped_growing":0,"actions":null}
ASSERT_FAILCLOSED=PASS
```

## 冒烟节（真实二进制启动/关键路径/真实调用）

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| `cmd/bridge`（real `bridge-main` baseline，`sched close-zombies` CLI 真调用） | `python3 /tmp/zombie-close-verify-YZlsut/fixture_smoke.py baseline /tmp/zombie-close-verify-YZlsut/bridge-main` | `RC=2 ELAPSED=0.07s`；`STDERR='flag provided but not defined: -apply...'`；`FAKE_UPDATES=[]`；`ASSERT_BASELINE=PASS` |
| `internal/sched` + `cmd/bridge`（real `bridge-branch` 关键路径：官方 HTTP API 收口 5663、拒绝增长 5699） | `python3 /tmp/zombie-close-verify-YZlsut/fixture_smoke.py branch /tmp/zombie-close-verify-YZlsut/bridge-branch` | `RC=0 ELAPSED=2.13s`；`candidates=2 closed=1 verified=1 skipped_growing=1`；`FAKE_UPDATES=[{"conversationId":5663,"status":"cancelled"}]`；`FAKE_STATE={"5663":"cancelled","5699":"in_progress"}`；`ASSERT_BRANCH=PASS` |
| `internal/sched` + `cmd/bridge`（real `bridge-branch` fail-closed 路径） | `python3 /tmp/zombie-close-verify-YZlsut/fixture_smoke.py failclosed /tmp/zombie-close-verify-YZlsut/bridge-branch` | `RC=1 ELAPSED=0.05s`；`closed=0`；`HTTP 500 ... snapshot read failed`；`FAKE_UPDATES=[]`；`FAKE_STATE={"5663":"in_progress","5699":"in_progress"}`；`ASSERT_FAILCLOSED=PASS` |

辅助门禁（不作为冒烟的替代）：

```text
$ go test ./internal/sched ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/internal/sched	6.735s
ok  	github.com/stickland1101/bridge/cmd/bridge	34.943s
TESTS_RC=0

$ go test ./cmd/bridge -run TestZombieSessionClosedViaOfficialAPI -count=1 -v
--- PASS: TestZombieSessionClosedViaOfficialAPI (7.58s)
ok  	github.com/stickland1101/bridge/cmd/bridge	7.606s

$ go vet ./internal/sched ./cmd/bridge
VET_RC=0
```

## 新问题

无。

## 边界说明

- 未执行生产 5699 收口，未直接改 DB，未合并或推送 `main`，未推送/改写目标分支；本次仅提交并推送本核验分支 `fix/zombie-close-verify-20261218` 与报告。
- 夹具中的 codeg server 为内存假服务，仅验证真实二进制 CLI/HTTP 调用链与 fail-closed 行为，不代表线上 5663/5699 已处理。
