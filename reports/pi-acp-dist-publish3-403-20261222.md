# pi-acp bundle artifacts 发布 403：根因定位与最小修复（2026-12-22）

- Marker：`PI-ACP-DIST-PUBLISH3-DONE`（仅覆盖本支已交付的定位/夹具/最小修复；外部 `bridge-artifacts` 真发布仍为 **BLOCKED**，不是 PASS）
- 任务：7887 cancelled 后换形重派，拆小只定位 7825 的 pi-acp bundle artifacts 发布 403 根因
- 分支：`fix/pi-acp-dist-publish3-20261222`
- 工作树：`/work/pi-acp-dist-publish3-20261222`（隔离 worktree，未触碰共享 `/work/bridge` 的脏树）
- 基线：`origin/main@2909948`（lane 开始时）；代码 checkpoint：`07fc24d3`
- 证据临时目录：`/tmp/lane-piacp-publish3-smoke`

## Gate0

- `hostname` = `ef1f981e39ce`：不是控制面 `hcss-ecs-47d5`；12 位 hex 只记录，不单独作为沙箱判据。
- `/work` 存在；`/work/bridge` 是 git 工作树；本 lane 使用独立 worktree。
- `remote` 经 `insteadOf` 指向 `code.stickland.top` broker：
  `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`
- `df -h /work`：`overlay 108G 2.7G 106G 3% /`，空间充足。
- 未匿名直连 github.com 私仓；凭据值未写入命令输出、报告或提交。

## 1. 根因（实证）

403 不是 `sync_pi_acp_dist.py` 的 URL 拼错，也不是 bundle 内容错误；是**本 lane 的 git capability 被精确绑定到 `stickland1101/bridge.git`，而发布目标是另一个精确仓库 `stickland1101/bridge-artifacts.git`**。broker 在写操作之前就拒绝。

同一台执行端、同一份 broker rewrite、同一时刻的只读探测：

| 目标仓库 | 命令 | 结果 |
|---|---|---|
| `bridge-artifacts` | `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge-artifacts.git` | `fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge-artifacts.git/': The requested URL returned error: 403`；`rc=128` |
| `bridge` | `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main` | `5cdc51b0760569949f5a375f2e514a3a2217725a	refs/heads/main`；`rc=0` |
| `colab-lab` / `one-agent` / `newapi` / `okx` | 同样的 `git ls-remote https://github.com/stickland1101/<repo>.git` | 全部 `403`；`rc=128` |

代码与登记面证据：

- `internal/credbroker/capability.go`：`Capability.Repo` 是单个精确仓库，`Grant` 绑定 `Entry/Ops/RefAllow`；git capability 不能跨仓库兑换。
- `internal/credbroker/exact_repo_binding_test.go`：wildcard repo 被明确拒绝，必须是 `exact single repo`；一个仓库的 token 不能到达另一个仓库。
- `deploy/acp-remote.env.example`：dispatch 把 capability 绑定到真实 workspace 的精确 `owner/repo`；多仓部署要用 `BRIDGE_CRED_LEASE_TOKEN_MAP` 逐仓给 token。
- `deploy/lease-token-map.example.json`：登记的是 `bridge`、`colab-lab`、`one-agent`、`newapi`，**没有 `bridge-artifacts`**。
- 线上 bundle 也因此仍是旧的：`python3 scripts/sync_pi_acp_dist.py check-published` ->
  `FAIL published bundle stale: expected=3a806950... actual=1477fc85...`；`FAIL published bundle missing markers ['turnLength', 'PI_ACP_USAGE_UPDATE_MODE']`；`rc=1`。

结论：403 的根因是**凭据/租约的精确仓库范围不含 `bridge-artifacts`**。这是 lane 外的 capability/ops 事项，不能靠改 URL、重试或匿名访问绕开。

## 2. 最小修复（本支代码）

修改文件：

- `scripts/sync_pi_acp_dist.py`
  - `publish --push` 在**任何 staging/commit 之前**先做只读 `git ls-remote --heads <remote>`。
  - 401/403/认证失败统一分类为 `credential-scope`，错误里给出脱敏 remote、`owner/repo`、rc 和登记面提示；不再退化成泛化的 push 失败。
  - remote 的 URL userinfo/query 在人类可读输出中脱敏；git 输出经 `scrub_credentials` 后再打印；push 失败提示也不再回显原始 remote。
  - 被拒绝时 artifacts checkout 保持 HEAD 不变、无 staged/untracked bundle。
- `scripts/test_pi_acp_dist_sync.py`
  - 新增场景 11：本地 git HTTP 服务对所有请求返回 403；remote 带假 userinfo。
  - 断言：非零退出、输出含 `credential-scope`、假凭据不出现、HEAD 不变、`git status --porcelain` 为空、bundle 没被 staging。

“先失败夹具”实测（临时回退代码、保留新测试）：

```text
--- PRE-FIX RUN
PUSH: git -C .../publish-deny-work push http://user:***@127.0.0.1:35823/bridge-artifacts.git HEAD:main  # 修复前会回显 userinfo
fatal: unable to access 'http://127.0.0.1:35823/bridge-artifacts.git/': The requested URL returned error: 403
ERROR: publish push failed rc=128; rerun after credentials: ...
pre_rc=1
--- POST-FIX RUN
PASS test_pi_acp_dist_sync (11 scenarios)
post_rc=0
```

修复前既提交了 bundle，又在输出里回显了假凭据；修复后两者都不再发生。

## 3. 冒烟（真发布 / 真下载 / sha 校验）

真实 bundle 由 canonical dist 构建，不是手写夹具：

```text
$ bash scripts/build-pi-acp-pkg.sh /tmp/lane-piacp-publish3-smoke/bundle
    bundle sha256: 3a8069500dafd01fe4cdb20291a92967adbe2052f116901b206ea5a0f75f239d
==> done
rc=0
```

真 git 发布（local bare remote，走同一条 `publish --push` 代码）：

```text
$ python3 scripts/sync_pi_acp_dist.py publish --artifacts-root /tmp/lane-piacp-publish3-smoke/artifacts-work --bundle /tmp/lane-piacp-publish3-smoke/bundle/pi-acp-pkg.cjs --push --remote origin --branch main
PUBLISH-STAGE artifacts_root=/tmp/lane-piacp-publish3-smoke/artifacts-work changed=2 bundle=3a806950...
[main 8b7b8f1] publish pi-acp-pkg 3a8069500daf
PUSH: git -C /tmp/lane-piacp-publish3-smoke/artifacts-work push origin HEAD:main
PASS remote published: branch=main sha256=3a806950...
publish_rc=0
```

真下载（HTTP，从已发布 bare remote 取出的字节）：

```text
$ python3 scripts/sync_pi_acp_dist.py check-published --url http://127.0.0.1:18765/pi-acp-pkg.cjs --sidecar-url http://127.0.0.1:18765/pi-acp-pkg.cjs.sha256
PASS published: sha256=3a806950... sidecar=3a806950... source=http://127.0.0.1:18765/pi-acp-pkg.cjs
check_published_rc=0

$ curl -fsSL http://127.0.0.1:18765/pi-acp-pkg.cjs | sha256sum
3a8069500dafd01fe4cdb20291a92967adbe2052f116901b206ea5a0f75f239d  -
curl_rc=0
```

外部真实目标仍失败，如实记录、未伪装成 PASS：

```text
$ GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge-artifacts.git
fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge-artifacts.git/': The requested URL returned error: 403
rc=128
```

## 4. 整树门

| 命令 | 结果 |
|---|---|
| `go build ./...` | `build_rc=0` |
| `go vet ./...` | `vet_rc=0` |
| `go test ./internal/artifact/... -count=1` | `ok github.com/stickland1101/bridge/internal/artifact`；`rc=0` |
| `python3 scripts/test_pi_acp_dist_sync.py` | `PASS test_pi_acp_dist_sync (11 scenarios)`；`rc=0` |
| `python3 scripts/sync_pi_acp_dist.py check` | `PASS source: dist_sha256=40ca1cef... max_tokens=4 five_pins=5`；`rc=0` |

## 5. 登记面清单

| 面 | 逐项核对 |
|---|---|
| registry | `deploy/pi-acp-dist-sync.json`：未改；publish 目标仍是 `https://github.com/stickland1101/bridge-artifacts.git@main`。`deploy/lease-token-map.example.json`：未改，仍只有 bridge/colab-lab/one-agent/newapi，无 bridge-artifacts（这就是 403 的登记缺口）。`internal/artifact/agents.json`：未改。DB registry/schema：未改。 |
| env | 未新增 lane env。只在 preflight 子进程设置 `GIT_TERMINAL_PROMPT=0`，不注入/打印任何凭据。既有 `BRIDGE_CRED_*` 未改。 |
| shadow | 无。未做 shadow 部署，未改生产路径。 |
| 冲突面 | 见下节。 |

## 6. 冲突面 / merge 批 1603

- 当前 `origin/main@5cdc51b`：`git merge-tree --write-tree --name-only HEAD origin/main` -> `merge_tree_rc=0`（无冲突）。注意 main 在 lane 期间前进了；本支基线仍是 `2909948`。
- “merge 批 1603”：本 clone 可见的 refs/task 文本里没有名为 1603 的 merge 批映射；`reports/frozen11-head-audit-20261221.md` 里的 1603 只是隔离目录/任务后缀，不是该批的权威 ID。**UNKNOWN，不当作 PASS**。
- 同域 peer 支 `fix/pi-acp-dist-sync-20261222@c8f2d4e`：两边都改 `scripts/sync_pi_acp_dist.py` 与 `scripts/test_pi_acp_dist_sync.py`，是明确冲突面。该 clone 是浅历史，`git merge-tree` 报 `refusing to merge unrelated histories`；按任务规则不 `--unshallow`，所以自动合并结论 **UNKNOWN**，合入时需手工 rebase/核对。

## 7. 全流程

- **碰过的资源**：隔离 worktree `/work/pi-acp-dist-publish3-20261222`；远端本支 `fix/pi-acp-dist-publish3-20261222`；`/tmp/lane-piacp-publish3-smoke`（bundle、bare remote、HTTP served 文件）；对 broker 的只读 `ls-remote` 探测（bridge 及 5 个非授权仓）；`/tmp/piacp-*` 临时输出。未写共享 `/work/bridge`，未写 `bridge-artifacts`/`colab-lab`/`beta`/`main`，未部署。
- **不存在时怎么办**：桥仓 checkout 存在，不需要补 clone。`bridge-artifacts` 的写授权不存在，且 broker 403 是明确拒绝；没有伪造 checkout、没有匿名直连私仓，按 BLOCKED 记录。若后续需要，必须由具备该精确仓库 capability 的发布 lane/owner 执行。
- **欠账入 PLAN**：
  1. 为 `bridge-artifacts` 增加精确仓库 lease/token 登记，或指定一个具备该 capability 的发布 lane；否则外部发布永远 403。
  2. 给出 “merge 批 1603” 的权威 ID→branch/head 映射，才能做逐项冲突核。
  3. 线上 `bridge-artifacts/main` 仍是旧 `1477fc85...`；新 bundle `3a806950...` 尚未发布，五个 consumer pin 不能在不存在的发布证明上迁移。
  4. 执行端 `pi-acp-pkg` 当前证据 sha 是 `a353fd72...`，与 manifest `3a806950...` 不同，需要 artifacts/部署 owner 对齐。
  5. peer 支 `c8f2d4e` 已扩展 runtime consumer 同步；与本支同文件，合入时需统一，避免两套 publish 逻辑。

## 8. 新问题

- 外部 `bridge-artifacts` 发布仍 **BLOCKED**：本 lane capability 精确绑定 `bridge.git`，代码修复只能正确拒绝并保护本地 checkout，不能授予跨仓权限。
- “merge 批 1603” 无权威映射，冲突结论 UNKNOWN。
- 浅历史下无法对 peer 支做自动 merge 判定；未使用 `--unshallow`。

## 9. 自核

- 基线：`2909948`；代码 checkpoint：`07fc24d3`（已推）。
- `git ls-remote origin refs/heads/fix/pi-acp-dist-publish3-20261222` 在报告写入时为 `07fc24d3...`；报告提交后最终 head 见 lane 结算回复。
- 本支 head ≠ 基线，独有提交 > 0。未合 `beta`/`main`，未部署。
