# Merge bridge batch BT → beta（BLOCKED：beta push 403）

- lane: `fix/merge-bridge-batch-bt-20261219`
- repo: bridge
- date: 2026-12-19
- integration target: `beta`（未 push `main`，不部署）
- 合前 beta 头: `e2e808c8badb0ab56d7e6fa2767ea824d221df8c`
- 合前 main 头: `b4596fcd935e416636e3f4930126cec51765e151`
- 本次入批: 6543 `fix/merge-bridge-batch-bs-20261219`（远端已不存在，已祖先）、6547 `fix/branch-cleanup-batch10-20261219@e1127cb`
- 6542 `fix/bridge-beta-promote-integrate5-20261219@8ab81f4` 供 PR 保护，未触碰

## Gate0

| 检查 | 结果 |
|---|---|
| hostname | `dca96ee289c7`（12-hex，**不单独作为沙箱证明**；不是 `hcss-ecs-47d5`） |
| /work 落点 | PASS：`/work` 存在；`/work/bridge` 为 git 仓（`git rev-parse --show-toplevel` -> `/work/bridge`） |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker） |
| insteadOf rewrite | PASS：GitHub 两种拼写 -> `code.stickland.top` broker；cnb 同形 |
| 凭据 | `credential.helper=!cred-git-helper`（broker 能力通路；未匿名 clone 私仓，未读真实密钥） |
| disk | overlay 108G，Avail 104G >= 20G |
| isolation | 会话专属 `/tmp/pi-sess-merge-bt-20261219-083005-23172/`，隔离 clone `.../repo`（唯一后缀） |

结论：Gate0 PASS。

## 1. 合前逐支核验（ls-remote 自核）

```text
e2e808c8badb0ab56d7e6fa2767ea824d221df8c  refs/heads/beta
b4596fcd935e416636e3f4930126cec51765e151  refs/heads/main
e1127cb9370de450f7632e6247771361c67c5ded  refs/heads/fix/branch-cleanup-batch10-20261219
8ab81f4d563899ded3d6798a25dee61bc095719b  refs/heads/fix/bridge-beta-promote-integrate5-20261219
（refs/heads/fix/merge-bridge-batch-bs-20261219 无输出 = 远端已不存在）
```

| 候选 | 支头 | 相对 beta | merge-base | merge-tree | 结果 |
|---|---|---|---|---|---|
| BS 6543 | 本地 `e2e808c` = beta 头 | 已是 beta 祖先（0 独有） | `e2e808c` | n/a | no-op，远端源支已不存在 |
| B10 6547 | `e1127cb` | 4 独有提交（含报告支基线） | `aea6bbf` | rc=0 无冲突 | 合入 `cce9ad1` |

- `git diff --stat beta...b10`：仅新增 `reports/branch-cleanup-batch10-20261219.md`（+231）与 `...tsv`（+115），共 +346。
- 隔离 clone 为 `--single-branch beta` 全历史（非 shallow 截断后的祖先判断）。

## 2. 合并

```text
cce9ad1 merge(beta): batch BT fix/merge-bridge-batch-bs-20261219 + fix/branch-cleanup-batch10-20261219 (MERGE-BRIDGE-BATCH-BT)
```

第一父 `e2e808c`（合前 beta 头），第二父 `e1127cb`。

## 3. 合后冒烟（结果原文，脱敏）

模块：bridge 全仓构建 + `bridge dash` 真启动 / healthz / 首页。

```text
$ go version
go version go1.27.5 linux/amd64
$ go build ./...
build_all_rc=0
$ go build -o bridge ./cmd/bridge
build_rc=0
```

dash 真启动（隔离 HOME，最小 `{"backends":[]}` 配置，回环端口 18765）：

```text
$ HOME=$BASE/home ./bridge dash -listen 127.0.0.1:18765 -interval 10 -state "" -queue-state ""
bridge dash 已启动: http://127.0.0.1:18765/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）
$ curl -sS -i http://127.0.0.1:18765/healthz
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8

{"ok":true}
$ curl -sS -o /dev/null -w '%{http_code} %{size_download}\n' http://127.0.0.1:18765/
200 247445
```

判定：**PASS**（进程真启动，healthz JSON 正确，首页 200/247445 bytes）。

## 4. 推送（单次尝试，失败）

```text
$ git push origin HEAD:beta
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
push_rc=1
```

推后 `git ls-remote` 复核：`beta=e2e808c`、`main=b4596fc`，远端无变化。仅尝试一次，未重试、未 force、未直推 `main`。

源支删除：未执行。`beta` 未被更新，`e1127cb` 尚非远端 beta 祖先，删除会被 ancestry 拒绝；BS 源支远端本已不存在。6542 integrate5 未动。

## 5. 新问题

- **beta push 被 403 拒绝**：本 lane 的 broker capability 未允许 `refs/heads/beta` 更新（或 ref_deny/merge grant 未覆盖；客户端只收到 HTTP 403，无 JSON 码）。影响：合并提交 `cce9ad1` 已就绪且冒烟 PASS，但无法落到远端 beta；源支也不能清理。建议：控制面核对该 merge lane 的 `merge_ref=refs/heads/beta` grant 后重试，或由控制面以合并身份快进 beta 到 `cce9ad1`。
- 无代码/语义冲突；6543 源支在合前已是 beta 祖先且远端已删（no-op）。

## 状态

**BLOCKED（已结算待合）**：合并与冒烟完成，beta push 403。未写 DONE marker，不自称完成。
