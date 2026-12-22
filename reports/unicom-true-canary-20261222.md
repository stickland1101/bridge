# unicom true canary 结算 (2026-12-22)

Lane: `lane-unicom-true-canary-20261222` / `fix/unicom-true-canary-20261222`

Marker: `UNICOM-TRUE-CANARY-DONE`

Repo: `stickland1101/bridge` via `https://code.stickland.top/...` broker.

Base: `origin/main` = `5cdc51b0` (`5cdc51b0760569949f5a375f2e514a3a2217725a`).

Checkpoint pushed head: `9cc7ef8a093889db1b70def515417fc158d9a9bd`
(ahead of base by 3 cherry-picked commits; final packaging head is the value
in the `done` notification, self-checked with `ls-remote`).

## 结论

1. **7868@e5a1c65 不在 beta/main。** 命名对齐内容已在本分支准备好，但按约束
   没有合并到 beta/main，也没有部署。
2. **unicom true canary 真机执行 = UNKNOWN，不是 PASS。** 本租约里 unicom
   relay、codeg、canary backends、installed cache、agent spec 都不存在；
   精确阻塞证据见 §3。
3. 执行包 `deploy/canary/unicom-canary/true-canary.mjs`、验收脚本、摘钉/回滚
   runbook 已交付。fixture 验收 5/5 通过，真实 smoke 返回 `rc=2 BLOCKED`。
4. 摘钉步骤与回滚已写死在 `docs/unicom-true-canary-20261222.md`，脚本
   `--print-flip-plan` 也会打印同一份摘要。**没有执行摘钉**。

## 1. 7868 payload 合并前置

本仓库是 shallow/grafted (`git rev-parse --is-shallow-repository` = `true`)，
`fix/unicom-backend-align-20261222` 与 `main` 没有 merge base，直接 merge 得到：

```
fatal: refusing to merge unrelated histories
MERGE_RC=128
```

没有使用 `--unshallow`/`--no-filter`/`--find-object`（禁止项）。改用带来源的
逐个 cherry-pick：

```
git cherry-pick -x 77f9c2f8 c1b63cb2 e5a1c65b
CHERRY_RC=0
=> 82673428, e8823b57, 9cc7ef8a
```

已确认 7868 payload 的 merge `8997958e` 和源提交 `e5a1c65b` 都不在 beta/main：

```
$ git merge-base --is-ancestor e5a1c65b origin/main
rc=1
$ git merge-base --is-ancestor e5a1c65b origin/beta
rc=1
$ git ls-tree -r --name-only origin/main internal/backendname | wc -l
0
$ git ls-tree -r --name-only origin/beta internal/backendname | wc -l
0
```

7868 的 payload diff 为 15 files, `+610/-23`（e5a1c65 对 base）。该 payload 包含
sched 别名归并、preflight 身份别名、dash 展示、生命周期登记行和测试。
过渡 payload 按用户要求进入 beta shift，本 lane 不 push beta/main。

## 2. True canary 执行包

新增/复用：

- `deploy/canary/unicom-canary/true-canary.mjs`：真实调用
  `codeg-cli run -a custom:pi-unicom-probe -w <workdir> -q <prompt>`；不 stub
  dispatch。复用 `gate0.mjs`、`common.mjs` 的 `Scanner`/`healthCheck`。
- `deploy/canary/unicom-canary/common.mjs`：`Scanner`、`readTail`、`readRange`、
  `healthCheck`、`FORBIDDEN_PATTERNS` 提升为共享实现；`task.mjs` 改为复用，
  不再复制同一段扫描器。
- `scripts/acceptance-unicom-true-canary-20261222.sh`：真实子进程 + 真实
  loopback HTTP + 假 codeg CLI + 真实 transcript/serve log；明确标注是
  fixture，不是 unicom PASS。
- `docs/unicom-true-canary-20261222.md`：前置条件、真实 dispatch 命令、PASS
  判据、摘钉/回滚。

PASS 必须同时满足：Gate0；relay health 200 且 `os=windows`；恰好一个
`unicom/unicom-win/agent` backend 且 loopback + resident；codeg CLI、installed
cache、agent spec 可读；真实 dispatch rc 0；transcript 增长 >0 且有结构化
`turn_end`；hostname/node/git/pi 证据 + marker；serve.log 增长 >0 且无
403/path/fallback/colab/token 泄漏。任一失败即 `TRUE-CANARY-BLOCKED`，绝不
把 UNKNOWN 写成 PASS。

## 3. 真机执行证据（本租约）

真实命令（`HOME=/tmp`，未改生产配置）：

```
node deploy/canary/unicom-canary/true-canary.mjs --check-only \
  --run-dir /tmp/unicom-true-canary-smoke \
  --lane-id lane-unicom-true-canary-20261222 \
  --marker UNICOM-TRUE-CANARY-DONE \
  --relay-health-url http://127.0.0.1:19024/v1/health \
  --config /tmp/unicom-true-canary-smoke/backends-canary.json \
  --serve-log /tmp/unicom-true-canary-smoke/unicom-serve.log \
  --target-repo /work/bridge-unicom-true-canary
```

Gate0 通过：

```
GATE0-CHECK host=33ee565762f4 source=syscall forbidden=hcss-ecs-47d5
GATE0-CHECK work_root=/work exists=yes
GATE0-CHECK disk=/work avail=100.5GiB need>=20GiB
GATE0-CHECK repo=/work/bridge-unicom-true-canary real_git=yes
GATE0-CHECK insteadOf github_https=yes github_ssh=yes
GATE0-OK host=33ee565762f4 work=yes git=yes df_avail=100.5GiB rewrite_added=no cloned=no
```

真实阻塞（原始输出，未删改）：

```
TRUE-CANARY-CHECK relay-health=FAIL detail=health_error=fetch failed
TRUE-CANARY-CHECK backends-config=FAIL detail=/tmp/unicom-true-canary-smoke/backends-canary.json: ENOENT
TRUE-CANARY-CHECK codeg-cli=FAIL detail=rc=null error=ENOENT
TRUE-CANARY-CHECK installed-cache=FAIL detail=/tmp/.local/share/codeg/acp-binaries
TRUE-CANARY-CHECK agent-spec=FAIL detail=/tmp/.local/state/bridge/custom-agent-pi-unicom-probe.json
TRUE-CANARY-CHECK serve-log-baseline=FAIL detail=ENOENT: ... unicom-serve.log
TRUE-CANARY-BLOCKED lane=lane-unicom-true-canary-20261222 marker=UNICOM-TRUE-CANARY-DONE
SMOKE_RC=2
```

独立复核（原文）：

```
$ command -v codeg
rc=1

$ ss -ltn | grep -E ':(19024|8780|3080)\b'
rc=1                      # 无监听

$ curl -sS --max-time 3 -o /tmp/unicom-health.out -w 'http=%{http_code}\n' \
    http://127.0.0.1:19024/v1/health
curl: (7) Failed to connect to 127.0.0.1 port 19024 after 0 ms: Couldn't connect to server
http=000
curl_rc=7

$ ls -ld ~/.config/bridge ~/.local/share/codeg/acp-binaries \
    ~/.local/state/bridge/custom-agent-pi-unicom-probe.json
ls: cannot access '/tmp/.config/bridge': No such file or directory
ls: cannot access '/tmp/.local/share/codeg/acp-binaries': No such file or directory
ls: cannot access '/tmp/.local/state/bridge/custom-agent-pi-unicom-probe.json': No such file or directory
ls_rc=2

$ ls -ld /home/collin/.config/bridge /home/collin/.local/share/codeg/acp-binaries
ls: cannot access ...: No such file or directory
ls_collin_rc=2
```

**Backend selection**：本租约无法读取 codeg 的 backend 选择（codeg 不存在）。
仓库文档记录的线上 pin 是 `-backend colab`，属于外部状态；本 lane 没有改它。
因此不能声称 unicom 被选中，也不能声称已摘钉。

## 4. Smoke / 测试（模块 + 确切命令 + 原始 rc）

| 模块 | 命令 | 结果 |
| --- | --- | --- |
| true-canary 语法 | `node --check deploy/canary/unicom-canary/true-canary.mjs` | `rc=0` |
| true-canary 真实 smoke | 见 §3 命令 | `SMOKE_RC=2`（BLOCKED，不是 PASS） |
| true-canary fixture 验收 | `bash scripts/acceptance-unicom-true-canary-20261222.sh` | `ACCEPT_RC=0`，`通过 5 / 失败 0` |
| 既有 targeted canary 回归 | `bash scripts/acceptance-unicom-canary-prep-20261221.sh` | `ACCEPTANCE_RC=0`，`pass=62 fail=0` |
| backendname/router | `go test ./internal/backendname ./internal/router -count=1` | `ok` 两个包，`rc=0` |
| sched/preflight | `go test ./internal/sched ./internal/preflight -count=1` | `ok` 两个包，`rc=0` |
| dash targeted | `go test ./internal/dash -run 'TestIdentityVerdictAcceptsBackendAliases|TestServerGroupKeyCountsAliasesOnce' -count=1` | `ok`，`rc=0` |
| build | `go build -o /tmp/bridge-unicom-true-canary ./cmd/bridge` | `BUILD_RC=0` |
| lifecycle registry | `python3 scripts/validate-lifecycle-registry.py` | `GREEN registry=docs/lifecycle-registry.md rows=106 ...`，`rc=0` |

fixture 原始摘要：

```
ok   fixture PASS path rc=0
ok   blocked: no turn_end rc=2
ok   blocked: forbidden serve log rc=2
ok   blocked: relay os=linux rc=2
ok   blocked: codeg missing rc=2
===== true-unicom-canary fixture: 通过 5 / 失败 0 =====
```

## 5. 登记面清单（registry / env / schema / 双写 / 冲突）

| 面 | 本 lane 情况 |
| --- | --- |
| registry | 沿用 7868 的 lifecycle 行（backend-name unicom 别名）；validator GREEN，rows=106。true-canary 没有新增注册项。 |
| env | 无新增环境变量。true-canary 只读现有路径参数/`HOME`；不读 token。7868 未新增 env。 |
| schema | 无 DB migration。7868 未改 `relay_agents` 列；true-canary 不写 DB。 |
| 双写 | 沿用 7868 的过渡双写窗口（截止 2026-01-04）：旧名与 unicom 别名同时可解析，后续删除旧名。true-canary 不新增双写。 |
| 冲突面 | 沿用 7868 `BACKEND-NAME-CONFLICT` 分类（未知 backend 仍保持未知，不默认 fallback）。true-canary 额外把 serve log 中的 `decision=fallback`、`backend=colab|kaggle` 作为 forbidden evidence，而不是新的身份分类。 |

## 6. 全流程：资源、缺失行为、PLAN 债务

| 资源 | 本 lane 使用 | 不存在时 |
| --- | --- | --- |
| worktree/branch | 新建 `/work/bridge-unicom-true-canary` + `fix/unicom-true-canary-20261222` | 无法隔离，停止（已避免污染 `/work/bridge`） |
| unicom relay `127.0.0.1:19024` | 不存在 | `relay-health=FAIL`，BLOCKED，不 dispatch |
| canary backends config | 不存在 | `backends-config=FAIL`，BLOCKED |
| codeg CLI | 不存在 | `codeg-cli=FAIL rc=null ENOENT`，BLOCKED |
| installed cache `acp-binaries` | 不存在 | `installed-cache=FAIL`，BLOCKED；不猜有缓存 |
| agent spec | 不存在 | `agent-spec=FAIL`，BLOCKED |
| serve.log slice | 不存在 | `serve-log-baseline=FAIL`，BLOCKED（不伪造日志） |
| transcript | 不存在 | dispatch 后 `transcript-growth=0`、`turn-end=no`，BLOCKED |
| lane inbox | 已用（start seq 1, blocked seq 2） | 无法通知即报告失败，不伪造 done |

**PLAN 债务**：本分支没有 `PLAN.md`（`ls PLAN.md` = No such file），因此无法
追加到 PLAN 文件；债务记录于本节并在结算中显式列出：

1. 在具备 unicom relay + codeg 的 control plane 上真实执行一次
   `true-canary.mjs --dispatch`，拿到第一个真机 PASS。
2. PASS 后再按 `docs/unicom-true-canary-20261222.md` §3 摘钉，并 shadow/单 lane
   验证；在拿到 PASS 前保持 `-backend colab`。
3. 把 7868 payload 从本分支合入 beta shift（本 lane 不碰 beta/main）。
4. 用真实 codeg transcript/serve.log 校准 `--expect` 默认正则；fixture 只证明
   管线，不证明真实输出格式。
5. shallow/grafted 仓库的合并流程需要单独方案（禁止 `--unshallow`）；本次用
   `cherry-pick -x` 绕开，长期需要可审计的 merge 路径。

## 7. 新问题

- 本租约没有 unicom relay、codeg binary、installed cache、agent spec、canary
  backends 和 serve log；true canary 无法真实执行，结论只能是 UNKNOWN。
- 仓库是 shallow/grafted，beta/main 与 7868 分支无 merge base；直接 merge
  失败。没有使用被禁止的 `--unshallow`。
- codeg `-backend colab` pin 仍在，unicom 从未被证明真实跑过；摘钉开关在外部
  codeg spec，不在 bridge 代码里。
- fixture 验收通过不等于真机 PASS；报告明确分开。
- `/work/bridge-unicom-true-canary/.bridge-preserve/` 是工作区中已存在的
  untracked 目录，本 lane 未读取/未修改/未提交。
