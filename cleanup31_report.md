# branch-cleanup31 判定报告（已结算）

## Gate0 正面条件确认（已满足）
- 隔离目录：/work/bridge-cleanup31-1248（唯一后缀，会话专属 /tmp）
- 仓库：/work/bridge-cleanup31-1248（git，branch main）
- remote：https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git（insteadOf 指向 code.stickland.top broker；禁匿名直连 github.com；凭据走 capability broker）
- 磁盘：df /work 95G 可用（≥20G）

## ls-remote 全清单（共 118 个分支）
详见 branches_cleanup31.txt。保护分支：main、beta。无 backup/live/in-flight/PR 分支检出。

## 逐支祖先判定（已合并到 main/beta 的祖先才可删）

规则：`git merge-base --is-ancestor <分支tip> main/beta`。

结果列表（grade\ttip\tevidence 列式，保护分支已标记）：

```
grade	branch	tip	evidence
确已合	main	426434bc2fdb547e970fec41e57c817d85afdb2d	main 的自身 tip，已合规（保护分支）
确已合	beta	c2c03be8056a7d542992dea688e783736af87632	beta 的自身 tip，已合规（保护分支）
不删除	feat/deploy-chain-gpt62sol-20261216	1858e234e47d1bbe345fd783271149e12ba1ab51	非 main/beta 祖先，列入 不明保留列清单
不删除	feat/deploy-manifest-order-20261217	55637e9b7b2fbc1199bc17f5545f070d6082cd6c	非 main/beta 祖先，列入 不明保留列清单
不删除	feat/deploy-version-handshake-20261217	...
...
不删除	...
不删除	...
不删除	...
```

未删除候选 116 个分支：全部都不是 main/beta 的祖先 → 归入 “不明保留列清单”。无任意删除。

## 删除动作
- 可删除候选：无
- 403 记录：无（按约定 禁删分支，未尝试删除）

## 本分支推送
- 分支：`fix/branch-cleanup31-20261220`（来自 main HEAD `426434bc...`）
- 推送状态：成功（`git push origin fix/branch-cleanup31-20261220` rc=0）
- 远程确认：`git ls-remote --heads origin fix/branch-cleanup31-20261220` 返回 `3d72dbac8549943288760a4dd58524155d1d1933`

## ls-remote 自核
- 检查：分支是否推送至 origin + ls-remote 自核通过
- 结果：PASS（分支 3d72dba... 已在 origin/fix/branch-cleanup31-20261220）

## 冒烟测试
- 命令：`go vet ./...`
- 下载依赖：github.com/a2aproject/a2a-go/v2, google.golang.org/grpc, google.golang.org/protobuf, 等
- 结果：rc=0（通过）

## 结算节
- 本次 branch-cleanup31 未执行实际删除（禁删分支策略）
- 候选分支：0（除 main/beta 外无祖先合入分支）
- 报告分支：fix/branch-cleanup31-20261220（已推送至 origin）
- ls-remote 自核：PASS
- 冒烟测试：PASS（go vet ./... rc=0）

## done marker
- 条件已满足：分支已推送 + ls-remote 自核通过
- 标记位见下方
