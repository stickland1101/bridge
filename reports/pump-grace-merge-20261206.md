# bridge pump settle 宽限层 合入报告（merge 刀）

- 合入分支：`merge/pump-grace-20261206`（骨架检查点 `addbfcb`，已推远端并 ls-remote 回读一致）
- 候选：`fix/acp-pump-settle-grace-20261206 @0717ab88b23b5182c66cb6723f0de54e529ad058`（实施 conv 3835 DONE）
- 合入结果：main 代码合入头 `deaf416`（merge commit，`merge(pump-grace): land pump settle grace layer ... onto main 20261206`），本报告随合入以 `d1f870e` 上 main；推远端后 ls-remote 回读 main 头 == `d1f870e`（代码树与 deaf416 完全一致，仅追加本报告文件）
- 本刀范围：只合入不部署。不部署、不拉镜像、不动 spec/pin/registry，不改生产配置，不删分支。

## 前提复核（Gate0 复核）

- 显式远端（唯一合法，未从租约文件推断）：`https://github.com/stickland1101/bridge.git`
- 派发前提 main=`09fe57787143914972ace3f5087a92c5a038dcbd`；ls-remote 回读 main 仍为 `09fe577...`，**未越过**，无需改用新前提，按原前提合入。
- 凭据：`mkdir -p ~/.config/git` 后双路径凭据源可达（`~/.config/git/credentials` 存在、0600、helper=store），`git ls-remote <显式远端>` rc=0 自证。凭据值不打印、不写入本报告。
- 骨架：`merge/pump-grace-20261206` 建于 origin/main + 空提交 `addbfcb47915143044435fba4660703f88f6f7ba`，推送后 ls-remote 回读分支头一致，随后才动代码。

## Rebase 与冲突裁决

- 候选 rebase 到当前 main（09fe577）：`d744cbf`、`ea2d570` 已在 main 历史中（skipped previously applied），其余 3 提交（骨架 `1d38a36`、实现 `b9fc2bb`、报告 `0717ab8`）重放 onto 09fe577，**全程无冲突**（rc=0）。
- 冲突裁决：无冲突，无逐文件裁决发生。rebased 头与原候选相对其基线的净 diff 经核对 = 仅 3 文件：`internal/sessionclient/turnretry.go`、`internal/sessionclient/settlegrace_test.go`、`reports/pump-settle-grace-20261206.md`；相对 main 的 diff 同为该 3 文件（1095 插入 / 8 删除），与候选报告所述一致。
- 宽限层语义以候选报告 `reports/pump-settle-grace-20261206.md` 为准（TurnRetrier 扩展、单一定时器、可注入时钟、静默窗 180s/上限 30min env、迁移共存不重复放行），未改动。

## 验证（本租约同一环境跑，禁止控制面构建）

- 方法：git worktree 双树，基线=`09fe577`（合入前 main），候选=`deaf416`（合入后 main 代码头，与最终 main `d1f870e` 仅差本报告 md 文件，不影响编译/测试），各自 `sparse-checkout disable` 后全量 `go test ./...`。
- 基线：`/tmp/pumpgrace-merge-base.log`，BASE_RC=0；候选：`/tmp/pumpgrace-merge-cand.log`，CAND_RC=0。
- 双侧包数：ok=47、无测包=4，合计 51，与双侧 `go list ./... | wc -l`=51 一致。
- 失败集原文（`grep '^--- FAIL' | sed 's/ (.*//' | sort -u`）：双侧均为空（0 行）；`comm -3` 对称差原文为空，对称差行数 = 0。无 flake，无需隔离复跑。
- sessionclient：基线 ok 16.174s，候选 ok 17.098s（含新增宽限用例）。
- 定向：`go test ./internal/sessionclient/ -race -count=1` 于合入后 main（deaf416）= **PASS**（ok 19.170s，RACE_RC=0）。

## 0.1.26 发布车后续

- 本刀不部署、不拉镜像、不动 spec/pin/registry；0.1.26 合并车待 termdisplay 合入后复验 PASS 后由监督统一发。termdisplay 已合入（main 含 `0675356`），本层为发布车 FI → termdisplay → 宽限层 顺序的第三层，已随本刀合入 main。

PUMP-GRACE-MERGE-DONE
