# WIP 早推 / 403 提示 / done 远端硬门 / push 失败入 outcome

- Lane: `fix/wip-early-push-broker-hint-20261221`
- Marker: `WIP-EARLY-PUSH-BROKER-HINT-DONE`
- Branch: `fix/wip-early-push-broker-hint-20261221`
- Base: `main` @ `f3d9634`
- Merge target: 只推本分支；不合并 `beta`/`main`
- 结论：四项系统级改造完成并有失败夹具；Go 全树、Python inbox 测试与临时仓冒烟均通过。

## Gate0 与隔离

- `/work` 存在（overlay，可用约 107G）；`/work/bridge` 是 git 仓，
  `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- `insteadOf` 已把 `github.com`、`cnb.cool` 指到 `code.stickland.top`。
- hostname 为 12 位 hex，不单独作为沙箱证据；未匿名直连 github.com。
- 未使用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；未整读大文件。
- 全程未接触凭据值；凭据不入 WIP、日志、报告或提交。

## 背景

报告支不存在或未推却被当成 done（7469/7359）；push 失败被吞（7369/7449）；
迁移丢载荷（7409）；早推靠 agent 自觉不可靠；6108 只做迁移时点 diff 快照；
7512 结算核任务支是 shadow。目标是把这些变成 runner/broker/bridge 的系统行为。

## 改造

| 文件 | 改动 |
| --- | --- |
| `cmd/acp-remote/session_wip_push.go`（新） | runner 旁路 WIP 早推：默认 10min（`BRIDGE_WIP_PUSH_INTERVAL`/`BRIDGE_WIP_CHECKPOINT_INTERVAL`）；任务支归一到 `fix/*` 或 `feat/*`，WIP 为同名 `-wip`，永在 `ref_allow` 内；用临时 `GIT_INDEX_FILE` + `commit-tree`，不改工作树/index/本地分支；复用 6108 `snapshotRepo.Skipped` 转 `:(exclude,literal)`，排除凭据/大文件/生成物；push 后 `ls-remote` 自核；任务支远端头与 HEAD 且 WIP 树等于 HEAD 树时才回收；失败只记账。 |
| `cmd/acp-remote/session_sync.go` | `sessionSyncer` 增加 WIP 节流/失败计数；`gitSnapshot` 增加 `wip` 结果字段（push 失败信号入 outcome）；远端快照后以独立超时调用 WIP，失败不影响同步，节流窗口从本轮结束重算。 |
| `internal/credbroker/capability.go` | 403 scope 拒绝的 Hint 改为 `pushScopeHint`：只列真正可用的 `ref_allow` 前缀和任务支建议（含 `-wip`），绝不列 `report/`，也不放宽 `ref_allow`。 |
| `deploy/codeg-mcp-workspace.py` | `lane_notify` done 写时硬门：格式门后用 `git ls-remote --heads origin` 核任务支远端头必须存在且匹配；缺失/不符/网络错误拒写并返回可读错误；`report_only=true` 显式豁免；`LANE_NOTIFY_DONE_GATE=shadow` 落盘但标 `shadow-unverified` 并返回 warning；WIP ref 永不作 done 证据。 |
| `deploy/lane_inbox.py` | 同一 done 门的读侧/补写实现：`write_done` 默认核远端头，shadow 记 `shadow-unverified`，`--done-report-only` 显式豁免；`classify` 认可显式 report-only；payload 增加 `report_only/done_gate/done_gate_detail`。 |
| `docs/lane-notify-inbox.md` | 更新 done 写时门、shadow、report-only 与补写说明。 |
| `cmd/acp-remote/session_wip_push_test.go`（新） | WIP 周期、ref 策略、凭据/大文件/生成物排除、失败记账、租约暴死窗口、verified 后回收、脏工作树保留。 |
| `internal/credbroker/push_scope_hint_test.go`（新） | 403 提示含允许前缀+任务支、不含 report/；默认 `ref_allow` 不含 report。 |
| `deploy/test_lane_notify_inbox.py` | done 远端门夹具：未推拒写、头不符拒写、WIP 分支拒写、report-only 豁免、shadow 出口、补写门。 |

## 失败夹具与验收

| 夹具 | 结果 |
| --- | --- |
| 7469 型：`report/` 裸名 push 403 | `TestPushScopeDenialNamesAllowedPrefixesAndTaskBranch` PASS：提示含 `refs/heads/fix/*`、`refs/heads/feat/*`、任务支及 `-wip`，不含 `report/` |
| 未推 done | 冒烟 rc=2，错误明确要求先 push；测试断言零写入 |
| done 头不符 | 拒写，提示 remote head 与 reported commit |
| done 用 WIP 分支 | 拒写（WIP 不是结算证据） |
| 报告型 done | `report_only=true` / `--done-report-only` 落盘，`done_gate=report-exempt` |
| shadow 出口 | `LANE_NOTIFY_DONE_GATE=shadow` 落盘，`done_gate=shadow-unverified` + warning，不假装 PASS |
| 租约死丢 <=10min | `TestWIPThrottleCapsLeaseLossAtInterval` PASS：默认 10m；9m59s 不重复推；到点即使租约已死也重推 |
| 正常推 PASS | WIP 推到 `fix/<task>-wip` 并 ls-remote 自核；任务支头可见后 WIP 回收 |

夹具口径（非生产统计）：未推 done 接受率 `0/3 = 0%`；任务支 verified 且树相等的
WIP 回收率 `1/1 = 100%`；脏工作树保留 `1/1`。生产 unpushed/WIP 回收率可从
`session-git` 快照的 `wip` 字段与 done_gate 结果汇总。

## 冒烟（临时仓 + 真组件，rc 原文）

临时 bare origin + work 仓，真跑 `deploy/lane_inbox.py`：

```text
== unpushed branch ==
{"ok": false, "error": "done refused: remote branch refs/heads/fix/not-pushed does not exist on origin; push it first. Nothing written; push the task branch (or its head), then retry, or use --done-report-only for a report-only lane."}
rc=2
== pushed branch ==
{"ok": true, "lane_id": "lane-smoke", ..., "kind": "done", ...}
rc=0
== report-only exemption ==
{"ok": true, "lane_id": "lane-smoke", ..., "kind": "done", ...}
rc=0
== shadow exit ==
{"ok": true, "lane_id": "lane-shadow", ..., "kind": "done", ...}
rc=0
```

## 测试（确切命令与结果）

```text
go build ./...
rc=0

env -u BRIDGE_SESSION_TMP go test ./... -count=1
rc=0

env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -count=1
ok  github.com/stickland1101/bridge/cmd/acp-remote  127.822s

go test ./cmd/acp-remote -run 'TestWIP' -count=1
ok  github.com/stickland1101/bridge/cmd/acp-remote

go test ./internal/credbroker -run 'TestPushScope|TestDefaultLaneRefAllow' -count=1
ok  github.com/stickland1101/bridge/internal/credbroker

python3 deploy/test_lane_notify_inbox.py
Ran 23 tests
OK
```

## 全流程

- 碰的资源：任务仓/分支/`origin`、`git`、`python3`、`go`、6108 快照分类结果、
  lane inbox 目录、session-git 快照文件。未改部署配置、未重启服务、未动控制面。
- 资源不存在时：origin 不可达 ⇒ done 拒写、WIP 记 failed，不伪造 PASS；
  无 git 仓 ⇒ done 拒写（报告型可显式豁免）；无 6108 快照 ⇒ 不推 WIP；
  `BRIDGE_SESSION_TMP` 外部注入会让一个无关用例失败，未设置时通过。
- 欠账（进 PLAN）：
  1. WIP 只在 WIP 树等于已推 HEAD 树时回收；被排除文件后来进入 HEAD 时可能保守保留。
  2. 无 HEAD 的空仓 WIP 脚本退出 4，尚未支持空树提交。
  3. done 门依赖 origin 可达；离线时只能 shadow/report-only，或先恢复网络。
  4. 生产 unpushed/WIP 回收率还需要观察面汇总脚本。

## 新问题

- 本任务期间发生一次网关错误/会话迁移，未提交的工作树改动一度丢失；由于没有已推分支，
  只能按会话内记录重建。这正是 WIP 早推要解决的问题（部署后最多丢 10min）。
- `cmd/acp-remote` 的 `TestEnvPairsForSessionTmpFallback` 依赖外部 `BRIDGE_SESSION_TMP`
  未设置；本环境设置了它时会失败，`env -u BRIDGE_SESSION_TMP` 后全树通过。未改该无关用例。

## 推送与远端核对

- 只推 `fix/wip-early-push-broker-hint-20261221`；不推 `main`/`beta`。
- 推送后以 `git ls-remote --heads origin refs/heads/fix/wip-early-push-broker-hint-20261221`
  自核头，再发 marker/done。
