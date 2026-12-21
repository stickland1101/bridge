MERGE-BRIDGE-BATCH-AO-DONE

# Bridge beta 合批 AO(3 支)

- Lane 分支:`fix/merge-bridge-batch-ao-20261219`
- Trace:`ac883b2e`
- 目标:3 支 fix 分支逐支核头/冒烟/祖先,合入 `beta`;已祖先则 no-op;仅推 `beta`,不碰 `main`,不部署不重启。
- 结论:**3 支全部已是 beta 祖先(ahead=0)→ 全部 no-op**,无 merge commit、无冲突、无代码变更;beta 未移动。

## Gate0 与隔离环境

- `hostname=553cc7e3d152`(12 位 hex 本身不作沙箱证明);非控制面主机 `hcss-ecs-47d5`。
- 正面核:`/work` 存在且可写;`/work/bridge` 为 bridge 有效 git 仓;`git config --get-regexp 'url\..*\.insteadOf'` 有 GitHub/CNB → `https://code.stickland.top/...` broker rewrite;`credential.helper=!cred-git-helper` 已注入(未读取/未回显凭据值)。
- `df -h /work` :overlay 108G,可用约 107G(≥20G)。Gate0 PASS。
- 隔离环境:`/work/bridge-merge-ao-ac883b2e`(经 broker 的独立 full clone,不改共享 `/work/bridge`);会话临时目录 `/tmp/lane-merge-ao-ac883b2e/`。仓库本地提交身份 `bridge-lane <bridge-lane@localhost>`。

## 合前远端复核(ls-remote 为准)

| # | 源支 | 清单头 | ls-remote 实际头 | 判定 |
|---|---|---|---|---|
| 1 | `fix/pi-acp-initialize-smoke-20261218` | `5afbbb5` | **分支不存在**(远端已删) | 以提交对象判定:`5afbbb5` 是 beta 祖先 |
| 2 | `fix/cred-install-rewrite-rebase2-20261218` | `6141fcf` | `6141fcfe9ceecf8d6e52dd627101a47bc05319e2` | 一致 |
| 3 | `fix/cred-renew-retry-after-20261218` | `6fe230f` | `6fe230f97bf88ab2dc91b1fd1f1ddb48134e3bd0` | 一致 |

- beta 合前头:`7c64fdefa6ae1afa10019d1ece7f78cf813e7be8`。

## 冒烟节查收(逐支)

- `fix/pi-acp-initialize-smoke-20261218`:`reports/pi-acp-initialize-smoke-20261218.md` 有冒烟节:真实 ACP `initialize` 调用 `fixed_rc=0`、`ADAPTER_RC=killed_after_response`;另有 `go test ./internal/agents ./cmd/acp-remote` rc=0 等。
- `fix/cred-install-rewrite-rebase2-20261218`:`reports/cred-install-rewrite-rebase2-20261218.md` §4 冒烟节:`BUILD_RC=0`、`INSTALL_RC=0`、`cred doctor` rc=0、`cred refresh-lane` rc=0。
- `fix/cred-renew-retry-after-20261218`:`reports/cred-renew-retry-after-20261218.md` **无独立冒烟节**,仅有测试节(定向/全量 `go test` PASS 与 `go build ./...` 通过);如实注明。该支已为 beta 祖先,本就 no-op,不涉及合入。

## 与在飞 6295/6296 重叠预判

- 三支均为 beta 祖先:`git merge-base origin/beta <sha> = <sha>`,`git diff --stat` 文件集为空 → 与 6295(laneq-integrate)/6296(channel-health)无文件重叠,无冲突风险。无需合入。

## 祖先核与处理

| 源支 | `merge-base --is-ancestor` | `beta..src` | 处理 |
|---|---|---|---|
| `fix/pi-acp-initialize-smoke-20261218` | 是 | 0 | no-op 跳过,不算 merge 成果 |
| `fix/cred-install-rewrite-rebase2-20261218` | 是 | 0 | no-op 跳过 |
| `fix/cred-renew-retry-after-20261218` | 是 | 0 | no-op 跳过 |

- 无独有提交 → 未执行 `git merge`,无冲突、无 `merge --abort`,beta 未移动。

## 合并后冒烟(在 `beta=7c64fde` 树上真跑)

```text
$ go build ./...
BUILD_RC=0

$ go test ./internal/credbroker ./internal/credtools ./cmd/cred-lease ./internal/agents ./cmd/acp-remote -count=1 -timeout 600s
ok  github.com/stickland1101/bridge/internal/credbroker  64.241s
ok  github.com/stickland1101/bridge/internal/credtools   4.345s
ok  github.com/stickland1101/bridge/cmd/cred-lease       1.171s
ok  github.com/stickland1101/bridge/internal/agents      0.066s
ok  github.com/stickland1101/bridge/cmd/acp-remote       84.958s
TEST_RC=0
```

- 判定:**PASS**(真构建 + 受影响包真测试,非仅 vet/typecheck)。

## beta push 与复核

- 无合入、无本地新头;`git push origin beta` → `Everything up-to-date`(rc=0),未强推。
- push 后 `git ls-remote origin beta` → `7c64fdefa6ae1afa10019d1ece7f78cf813e7be8`,与本地一致。
- 本结算报告提交在任务分支 `fix/merge-bridge-batch-ao-20261219`(基于 `origin/beta`),未推 `main`。

## 源支删除尝试(逐支一次,不重试)

| 源支 | 结果 |
|---|---|
| `fix/pi-acp-initialize-smoke-20261218` | 远端本已不存在;删除尝试 HTTP 522,rc=128,不重试 |
| `fix/cred-install-rewrite-rebase2-20261218` | `[deleted]`,rc=0 |
| `fix/cred-renew-retry-after-20261218` | `[deleted]`,rc=0 |

- 保护名单 `main`/`beta` 未触碰。

## 新问题

- `fix/pi-acp-initialize-smoke-20261218` 远端分支已不存在(其 `5afbbb5` 已在 beta 历史中);删除尝试遇 broker 522,因分支本就不存在,未重试。
- 无其他新问题。
