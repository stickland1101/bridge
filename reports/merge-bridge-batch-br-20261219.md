# Merge bridge batch BR → beta（MERGE-BRIDGE-BATCH-BR-DONE）

- lane: `fix/merge-bridge-batch-br-20261219`
- repo: bridge
- marker: `MERGE-BRIDGE-BATCH-BR-DONE`
- date: 2026-12-19
- integration target: `beta`（未 push `main`，不部署）
- 合并前 beta 头: `aea6bbfaeecba436593a4c13fc362d2204969925`
- 本次入批: `fix/merge-bridge-batch-bp-20261219@201184f`、`fix/merge-bridge-batch-bq-20261219@ea8041f`
- 6525 集成支 `784c608` 供 PR，未触碰

## Gate0

| 检查 | 结果 |
|---|---|
| hostname | `af5daafb8da4`（12-hex，**不单独作为沙箱证明**；不是 `hcss-ecs-47d5`） |
| /work 落点 | PASS：存在 `/work`；`/work/bridge` 为 git 仓（remote 指向 broker 重写地址） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| insteadOf rewrite | PASS（已注入）：GitHub 两种拼写 -> `code.stickland.top` broker；cnb 同形 |
| 凭据 | broker 能力通路；未匿名 clone 私仓、未读真实密钥 |
| disk | overlay 108G，Avail 106G >= 20G |
| isolation | 会话专属 `/tmp/bridge-merge-br-20261219-073945-29103/` 与隔离 clone `/work/bridge-merge-br-20261219-073945-29103/`（唯一后缀） |

结论：Gate0 PASS。

## 1. 合前逐支核验（ls-remote 自核）

```text
aea6bbfaeecba436593a4c13fc362d2204969925  refs/heads/beta
201184f97fea525464328e726c35f91196b9cf54  refs/heads/fix/merge-bridge-batch-bp-20261219
ea8041fcba69014cdf178983a422f54527b4e9a8  refs/heads/fix/merge-bridge-batch-bq-20261219
ea5115e09b2ee8792a777b5d189e8d25200c766b  refs/heads/main
```

| 候选 | 支头 | 相对 beta | merge-base | merge-tree | 结果 |
|---|---|---|---|---|---|
| BP | `201184f` | 1 独有提交（报告） | `b370037` | rc=0 无冲突 | 合入 `351d3d4` |
| BQ | `ea8041f` | 已是 beta 祖先（0 独有） | `aea6bbf` | n/a | no-op，仅清理源支 |

- 隔离 clone 源自 `/work/bridge` 的浅克隆，合前执行 `git fetch --unshallow` 补全历史后重算祖先关系，避免浅历史误判。
- `git diff --stat beta...bp`：仅新增 `reports/merge-bridge-batch-bp-20261219.md`（+156）。

## 2. 合并

```text
351d3d4 merge(beta): batch BP fix/merge-bridge-batch-bp-20261219 (MERGE-BRIDGE-BATCH-BP)
```

本报告提交在 `fix/merge-bridge-batch-br-20261219` 上，再以 `--no-ff` 合入 beta（见 push 后头）。

## 3. 合后冒烟（结果原文，脱敏）

模块：bridge 全仓构建 + `bridge dash` 真启动 / healthz / 首页。

```text
$ go build ./...
build_all_rc=0
$ go build -o bin/bridge ./cmd/bridge
build_bridge_rc=0
```

dash 真启动（隔离 HOME/TMPDIR，最小 `{"backends":[]}` 配置，回环端口 18765）：

```text
$ env -i PATH HOME=$D/home TMPDIR=$D/tmp ./bin/bridge dash -listen 127.0.0.1:18765
bridge dash 已启动: http://127.0.0.1:18765/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
$ curl -fsS http://127.0.0.1:18765/healthz
{"ok":true}
$ curl -sS -o index.html -w '%{http_code}' http://127.0.0.1:18765/
200
```

判定：**PASS**（进程真启动，healthz JSON 正确，首页 200/247445 bytes）。

## 4. 推送与源支清理（单次）

```text
$ git push origin beta:beta fix/merge-bridge-batch-br-20261219 \
    :fix/merge-bridge-batch-bp-20261219 :fix/merge-bridge-batch-bq-20261219
```

推后 `git ls-remote` 复核 beta/br 头与 bp/bq 是否已删（结果见 lane_notify done 与结算回报）。未直推 `main`。

## 5. 新问题

- 无代码/语义冲突。
- 环境备注：`/work/bridge` 为浅克隆，已在隔离 clone 内 `--unshallow`；不影响结果。

## 状态

已结算待合（本报告提交时尚未 push；done 只在单次 push 与 marker 之后）。
