# 独立抽核 checkpoint — 样本 7639 / 7640 / 7643 / 7644 / 7647 / 7649 / 7654 / 7655 / 7657

- 分支：`fix/audit-sample-7639-7657-20261222`
- 基线：`main` / `origin/main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- 目标 marker：`AUDIT-SAMPLE-7639-7657-DONE`
- 状态：IN_PROGRESS（只推本支；未合并 beta/main；未部署；背压/canary UNKNOWN）
- 时间：2026-12-21 16:25–16:30 UTC（checkpoint 1 早推）

## Gate0（已实际执行）

- 主机名 `0e5a3c68a44e` ≠ 控制面 `hcss-ecs-47d5`；12 位 hex 不单独当沙箱证明。
- `/work` 存在；`bridge`/`colab-lab`/`newapi`/`one-agent`/`okx` 均为 git 仓。
- bridge origin 经 `insteadOf` 指向 broker `code.stickland.top`；GitHub→broker 与 CNB→broker rewrite 存在；credential.helper=`!cred-git-helper`。
- `df -h /tmp`：108G 总量，约 105G 可用。
- okx/newapi 默认 shell capability 只绑 bridge；跨仓只读验证在子 shell 中加载 `/tmp/.colab-lab/cred-broker/lane-<repo>.env`（不输出/不复制值）。

## 抽核范围（9 路新结算）

| # | lane | 类型 | 远端分支 / 收据 head | 基线 |
|---|---|---|---|---|
| 7639 | validate-ck | subq | `fix/okx-validate-ck-20261221` @ `dfa7faa` | okx `8a00167` |
| 7640 | audit-7621-7632 | DS | `fix/audit-sample-7621-7632-20261221` @ `35aa0c0` | bridge `6e16c99` |
| 7643 | complete139 | subq | `fix/okx-complete139-20261221` @ `7c162d4` | okx `8a00167` |
| 7644 | gap92 | subq | `fix/newapi-gap92-20261221` @ `a1c4a49` | newapi 待钉 |
| 7647 | audit-7613-7637 | DS | `fix/audit-sample-7613-7637-20261221` @ `69936f3` | bridge `6e16c99` |
| 7649 | complete140 | subq | `fix/okx-complete140-20261221` @ `524dd30` | okx `8a00167` |
| 7654 | crawl36 | DS | `fix/okx-crawl36-20261221` @ `6326558` | okx `8a00167` |
| 7655 | audit-7638-7641 | subq | `fix/audit-sample-7638-7641-20261221` @ `51731fe` | bridge `6e16c99` |
| 7657 | merge-newapi-next3 | DS | `fix/merge-newapi-next3-20261222` @ `55afc23` | newapi `1df6165`（beta FF 至 `be666b5`） |

## 核查步骤

1. 逐路 `ls-remote` 核远端头与收据/提示一致（跨仓 403 如实 UNKNOWN，不记 PASS）。
2. `rev-list --left-right --count <baseline>...<head>` 与 `merge-base --is-ancestor` 核头≠基线且独有>0。
3. `git grep` 核 marker 在头内；`git diff --shortstat` / `--stat` 核 diff 真解；核冒烟节与测试命令。
4. 真跑可复现测试/冒烟：okx pytest + 真实冒烟/校验；newapi node e2e + wrangler HTTP smoke；bridge 纯报告核对与可复现门。
5. 写最终报告（逐路一行 PASS/B-/退回/D、新问题节、全流程节），commit/push 后 `ls-remote` 自核并发 done。

## 新问题 / 债务（滚动更新）

- 待最终整理；若发现新问题立即 lane_notify。

## 交付

- 仅 push `fix/audit-sample-7639-7657-20261222`；最终报告含 marker `AUDIT-SAMPLE-7639-7657-DONE`、逐路一行结论、新问题节、全流程节。
