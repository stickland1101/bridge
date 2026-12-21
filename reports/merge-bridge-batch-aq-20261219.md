MERGE-BRIDGE-BATCH-AQ-DONE

# Bridge beta 合批 AQ(3 支)

- Lane 分支:`fix/merge-bridge-batch-aq-20261219`
- 隔离目录:`/work/bridge-merge-aq-1797624797`;会话临时目录 `/tmp/lane-merge-bridge-batch-aq-20261219/`
- 目标:逐支核对 `6188`/`6072`/`6243` 的远端头、祖先与冒烟证据,把可合支合入 `beta`;冲突支按规则跳过不强解;只推本任务分支,不推 `main`/`beta`。
- 结论:**本批 0 支新增合入**。`6188` 已是 beta 祖先(no-op);`6072` 内容已被 beta 吸收(no-op,列入已合未删);`6243` 合并冲突,跳过并报告。beta 代码面未因本批改变。

## Gate0 与隔离环境

- `hostname=553cc7e3d152`。12 位 hex 本身不作为沙箱证明。
- 正面核:`/work` 存在且可写;`git -C /work/bridge rev-parse --is-inside-work-tree` → `true`;`df -h /work` → `overlay 108G 2.7G 106G 3% /`(≥20G)。Gate0 PASS。
- `git config --global` 已含 GitHub/CNB → `https://code.stickland.top/...` 的 `insteadOf` rewrite,以及 `credential.helper=!cred-git-helper`;未读取、未回显任何凭据值。
- 隔离 clone 从本机完整对象库建立,origin 指向 broker URL;只按名取回 `beta` 与三支源分支,未做全量远端比对。

## 合前远端复核(ls-remote 为准)

| # | 源支 | 清单头 | ls-remote 实际头 | 一致 |
|---|---|---|---|---|
| 1 | `fix/migration-worktree-preserve-20261218`(6188) | `b7b7aae` | `b7b7aae59b4690b533a44ee411126a180470780c` | 是 |
| 2 | `fix/dispatch-capability-repo-binding-20261218`(6072) | `228772b` | `228772b51dfd9d992f956a7329b47daad0569854` | 是 |
| 3 | `fix/transcript-archive-disk-20261219`(6243) | `bf9845c` | `bf9845ca35aea9016d206a9f020245302864bb5f` | 是 |

- beta 合前头:`10e13dc45aada5a1ec64e3e854b7bfae65d623bb`。
- 任务期间 `beta` 被并发推进到:`e9097eda1836376325a7268ca07b00fd39875928`(DASH-UNIFIED 集成)。本 lane 已 fetch 新头、把任务分支重置到新 beta 后重做祖先判定、冲突尝试与冒烟;最终以 `e9097ed` 为准。

## 逐支祖先与冒烟查收

| 源支 | 对最新 beta 祖先 | 源支报告冒烟证据 | 处理 |
|---|---|---|---|
| 6188 `b7b7aae` | 是(`merge-base` 即源支头,`beta..src=0`) | `reports/migration-worktree-preserve-20261218.md` §冒烟:真实 server/client 迁移保留测试 PASS,`go build ./...` 通过 | no-op;源支已删 |
| 6072 `228772b` | 否(merge-base `ade3cff`) | `reports/dispatch-capability-repo-binding-20261218.md` §Smoke:真实 `cred-broker` 二进制 + 真实探测输出,`TestSmokeRealBrokerRepoProbe` PASS,`go build ./...` exit 0 | 内容已吸收,no-op;不删 |
| 6243 `bf9845c` | 否(merge-base `9e5fba8`) | `reports/transcript-archive-disk-retention-20261219.md` §5:临时目录 + 注入假水位/假镜像清单真跑脚本,`ALL_CLEAN_SMOKE_ASSERTIONS_PASSED`;真实控制面/真实 docker 为 UNKNOWN | 冲突跳过;不删 |

## 6072 吸收判定(未强解)

- 合入尝试仅 `cmd/acp-remote/cred_repo_probe.go` add/add 冲突;beta 版 455 行,源支头 399 行。
- beta 已有 `86f07df merge: fix/dispatch-capability-repo-binding-20261218 into beta`;源支报告 blob 在 beta 中完全相同(`3dff46862bc2840481b8227855b9e02eb474c6a4`),`cred_dispatch.go` 与两组 probe 测试也无差异。
- 455 行版相对 399 行版的差异只为:局部 helper(`clipRunes`/lane/Ext 正则/`noteRepoProbeBlocked`)迁移或重复定义在 beta 其他文件;`surfaceFatalExhausted(code,backend,msg,false)` 改为等价封装 `surfaceFatalBlocked(code,backend,msg)`;`noteMigrationBlocked` 在 beta 的 `cmd/acp-remote/migrate_inbox.go` 已存在。
- 判定:**源支独有语义已被 beta 吸收**。按任务规则 no-op,列入“已合未删”,未手工解冲突、未 `-X ours`、未 cherry-pick。

## 6243 冲突跳过

- 在最新 `beta=e9097ed` 上执行 `git merge --no-ff --no-edit origin/fix/transcript-archive-disk-20261219` → `MERGE_RC=1`。
- 实际冲突文件:**`Makefile`**(`CONFLICT (content)`);`cmd/acp-remote/migrate` 本次自动合并,未冲突。
- `Makefile` 冲突为测试目标列表与测试目标块:beta 有 `test-session-backups-retention` 等,源支加 `test-session-archive-retention`/`test-disk-watermark-governor`/`test-image-retention`。按「冲突跳过报告、不强解」直接 `git merge --abort`,未合并、未删除源支。

## 合并后冒烟(最新 beta `e9097ed` 树上真跑)

```text
$ go build ./...
BUILD_RC=0

$ go test ./cmd/acp-remote ./internal/server ./internal/archive ./internal/credbroker ./internal/credtools -count=1 -timeout 600s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	90.034s
ok  	github.com/stickland1101/bridge/internal/server	29.121s
ok  	github.com/stickland1101/bridge/internal/archive	0.034s
ok  	github.com/stickland1101/bridge/internal/credbroker	50.312s
ok  	github.com/stickland1101/bridge/internal/credtools	3.501s
TEST_RC=0
```

- 判定:**PASS**(真构建 + 关键包真测试)。本批无新增代码合入,冒烟树即最新 beta。

## 源支删除尝试

| 源支 | 结果 |
|---|---|
| `fix/migration-worktree-preserve-20261218`(6188) | `git push origin --delete` → `- [deleted]`,rc=0;随后 ls-remote 无该 ref |
| `fix/dispatch-capability-repo-binding-20261218`(6072) | 未尝试删除:按任务归入“已合未删” |
| `fix/transcript-archive-disk-20261219`(6243) | 未尝试删除:冲突跳过、未合入 |

- 403 清单:**无**。
- 保护名单 `main`/`beta` 未触碰。

## beta 头与推送

- 最终 `git ls-remote origin beta`:`e9097eda1836376325a7268ca07b00fd39875928`。
- 本任务只推 `fix/merge-bridge-batch-aq-20261219`(策略支只推支),不推 `beta`、不推 `main`;未 force。

## 新问题

- `beta` 在任务期间从 `10e13dc` 并发推进到 `e9097ed`;已按新头重做判定与冒烟,无阻塞。
- `6243` 在最新 beta 仍与 `Makefile` 冲突,需源支 owner rebase 后重走验收;本批未强解。
- `6072` 源支头不是 beta 祖先,但内容已吸收;留在远端未删,避免丢失其 docs 提交。
