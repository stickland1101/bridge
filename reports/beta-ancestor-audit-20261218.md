# Beta 祖先审计报告（BETA-ANCESTOR-AUDIT-DONE）

- lane_id: `lane-beta-audit-0033`
- 分支: `fix/beta-ancestor-audit-20261218`
- marker: `BETA-ANCESTOR-AUDIT-DONE`
- 性质: **只读调查 + 脚本/测试交付**；未合入 `main`/`beta`，未删分支，未部署/重启/改配置
- 隔离目录: `/work/bridge-beta-audit-0033`（`/work/bridge` 无 `.git`，未复用共享 checkout）
- 会话临时目录: `/tmp/lane-beta-audit-0033/`
- Gate0: hostname `f5d503d1d7cd`（非控制面 `hcss-ecs-47d5`）；`/work` 存在；`df` 可用约 `106G`（>=20G）；git 全局已配置 GitHub→broker `insteadOf` 与 `credential.helper !cred-git-helper`，克隆成功到隔离目录；未匿名直连、未读取真实密钥值

## 基线（`ls-remote` 实测）

命令：`git ls-remote origin refs/heads/main refs/heads/beta`

```text
b08e75954056f0d5abab6d0f83a8d301ac17295e	refs/heads/beta
4c29f4071923f937ac4be9c7ca7b4feb0636055c	refs/heads/main
```

- `beta = b08e75954056f0d5abab6d0f83a8d301ac17295e`（与任务给定 `b08e759` 一致）
- `main = 4c29f4071923f937ac4be9c7ca7b4feb0636055c`（以 `ls-remote` 现头为准）
- 结论所用对象均来自本地已有 git 对象；未使用 `--no-filter`/`--unshallow`/批量 blob 比对

## 结论

1. **`beta` 是 `main` 的祖先：是。**
   `git merge-base --is-ancestor origin/beta origin/main` 退出码 `0`；`merge-base = b08e75954056f0d5abab6d0f83a8d301ac17295e`（即 beta 头）。
2. **`beta` 独有提交清单：空（0 条）。**
   `git rev-list --count origin/main..origin/beta = 0`；脚本判定 `state = "ancestor"`、`beta_only_commits = []`。
3. **`main` 相对 `beta` 超前：45 个提交（first-parent 13 个合并提交）。**
   `git rev-list --count origin/beta..origin/main = 45`。
4. **提升/回退结论：把 `main` 提升到 `beta` 或把 `main` 指向 `beta` 会回退，禁止这样做。**
   因 `beta` 已是 `main` 祖先且 `main` 超前 45 个提交，将 `main` 快进/对齐到 `beta` 会丢掉这 45 个提交（`cred`/broker、relay override、checkout gate、repo-binding、sync-local-source 等修复与文档），属于明确回退风险。若目标是同步两者，正确方向是**经审批后把 `main` 快进/合并到 `beta`**（需按下面 smoke 清单验证），而不是把 `main` 回退到 `beta`；本次严格只读，未执行任何合并/推送 beta/main。

## 假设表（调查结论与 probe 证据）

| # | 假设 | probe 证据 | 结论 |
|---|---|---|---|
| H1 | `beta@b08e759` 是 `main@4c29f40` 的祖先 | `git merge-base --is-ancestor origin/beta origin/main` → `rc=0`；`git merge-base --all origin/main origin/beta` → `b08e75954056...` | **成立 / TRUE** |
| H2 | `beta` 拥有 `main` 没有的独有提交 | `git rev-list --count origin/main..origin/beta` → `0`；`git rev-list origin/main..origin/beta` → 空 | **不成立 / 0 条** |
| H3 | `main` 已超前 `beta` | `git rev-list --count origin/beta..origin/main` → `45`；first-parent → `13` | **成立 / TRUE** |
| H4 | 点名的 dash 信封、CNB cred、broker 400 族已在 `main` 与 `beta` | 逐提交 `git merge-base --is-ancestor <sha> origin/main` 与 `origin/beta` 均 `rc=0`（见下表） | **全部已在 main 且已在 beta** |
| H5 | 将 `beta` 提升覆盖 `main` 会造成回退 | `beta` 祖先 + `main` 独有 45 提交；`main→beta` 方向会丢弃这 45 提交 | **成立（禁止回退方向）** |
| H6 | 仓库内存在可直接引用的 `PLAN §3` 原文 | `find`/`rg` 未在仓库定位独立 `PLAN` 文件或 `PLAN §3` 标题 | **UNKNOWN（非阻塞，按任务书口径执行）** |

## 点名提交逐项判定（`beta` 独有清单为空，以下均非 beta 独有）

| 主题 | 提交 | 判定 | 证据摘要 |
|---|---|---|---|
| dash 信封 | `abf85bfbd23b` | **已在 main / 已在 beta** | `docs: record DASH-DATA-ENVELOPE-1033 report`；双向祖先检查 `rc=0` |
| dash 信封 | `79296badd5c8` | **已在 main / 已在 beta** | `dash: add per-source data envelopes and UUID dedupe`；`rc=0` |
| dash 信封 | `bbffeaa7997a` | **已在 main / 已在 beta** | `merge: fix/dash-data-envelope-20261216 into beta (...)`；`rc=0` |
| CNB cred | `60e14000f8f8` | **已在 main / 已在 beta** | `fix(cred): redact audit argv, add CNB broker entry, complete cnb ifModify`；`rc=0` |
| CNB cred | `b51e866e2a47` | **已在 main / 已在 beta** | `Merge remote-tracking branch '.../fix/cnb-cred-broker-20261216' into beta`；`rc=0` |
| broker 400 族 | `b1a91f142476` | **已在 main / 已在 beta** | `credbroker: gunzip batch promisor upload-pack bodies before forwarding`；`rc=0` |
| broker 400 族 | `4ea47bc2cb0c` | **已在 main / 已在 beta** | `fix(credbroker): decode comma-list and headerless gzip bodies`；`rc=0` |
| broker 400 族 | `85a185aef0a3` | **已在 main / 已在 beta** | `credbroker: deepen fetch regression proving gzip decode fix (...)`；`rc=0` |
| broker 400 族 | `61c5f47e9722` | **已在 main / 已在 beta** | `test(credbroker): pin multi-refspec fetch-all with stripped gzip ingress (...)`；`rc=0` |
| broker 400 族 | `ae562fcb56c4` | **已在 main / 已在 beta** | `test(credbroker): cover production-edge deepen and promisor batch gzip fetch`；`rc=0` |
| broker 400 族 | `124189431a60` | **已在 main / 已在 beta** | `Merge fix/broker-promisor-400-20261216 into beta (...)`；`rc=0` |

## 交付物

- `deploy/beta_ancestor_audit.py`
  - 只读 helper：仅调用 `git rev-parse` / `merge-base` / `log` / `rev-list`，不 fetch、不写文件/refs、不检出文件、不比对 blob。
  - 输出 JSON 三态：`ancestor` / `not_ancestor` / `missing`；缺失 ref/对象或无法判定时 `beta_is_ancestor_of_main=null`、`state=missing` 并带 `reason`。
  - 字段含 `main`/`beta` 解析结果、`merge_base`、`beta_only_commits`、`beta_only_count`、`main_only_count`。
  - 本次实测（`--main origin/main --beta origin/beta`）输出：

```json
{
  "beta": {
    "commit": "b08e75954056f0d5abab6d0f83a8d301ac17295e",
    "exists": true,
    "ref": "origin/beta"
  },
  "beta_is_ancestor_of_main": true,
  "beta_only_commits": [],
  "beta_only_count": 0,
  "main": {
    "commit": "4c29f4071923f937ac4be9c7ca7b4feb0636055c",
    "exists": true,
    "ref": "origin/main"
  },
  "main_only_count": 45,
  "merge_base": "b08e75954056f0d5abab6d0f83a8d301ac17295e",
  "reason": null,
  "repo": ".",
  "schema": 1,
  "state": "ancestor"
}
```

- `deploy/test_beta_ancestor_audit.py`
  - 临时 git fixture 覆盖三态：祖先（main 超前）、非祖先（beta 独有提交，列出 `beta_only_commits`）、缺失（beta ref 不存在及缺失仓库）。
  - 另含 CLI 子进程 JSON 输出验证。

## 验收记录

### FAIL_TO_PASS（先失败后转绿）

实现脚本前运行 `python3 deploy/test_beta_ancestor_audit.py` 失败原文（脱敏：仅本地路径，无密钥/token）：

```text
Traceback (most recent call last):
  File "/work/bridge-beta-audit-0033/deploy/test_beta_ancestor_audit.py", line 30, in <module>
    audit_mod = _load("beta_ancestor_audit", "beta_ancestor_audit.py")
  File "/work/bridge-beta-audit-0033/deploy/test_beta_ancestor_audit.py", line 26, in _load
    spec.loader.exec_module(mod)
  File "<frozen importlib._bootstrap_external>", line 1023, in exec_module
  File "<frozen importlib._bootstrap_external>", line 1160, in get_code
  File "<frozen importlib._bootstrap_external>", line 1218, in get_data
FileNotFoundError: [Errno 2] No such file or directory: '/work/bridge-beta-audit-0033/deploy/beta_ancestor_audit.py'
```

实现 `deploy/beta_ancestor_audit.py` 后转绿：

```text
.....
----------------------------------------------------------------------
Ran 5 tests in 1.000s

OK
EXIT=0
```

### PASS_TO_PASS 相关测试

以下均在最终工作树运行，退出码全部 `0`：

| 测试 | 结果 |
|---|---|
| `python3 deploy/test_beta_ancestor_audit.py` | 5 tests OK |
| `python3 deploy/test_gitcred_guard.py` | `OK: gitcred guard probes passed` |
| `python3 deploy/test_cred_ingress_config.py` | 6 tests OK |
| `python3 deploy/test_lane_notify_inbox.py` | 14 tests OK |
| `python3 deploy/test_mcp_relay_override_persist.py` | 43 tests OK |

### 候选 smoke 清单（后续获批把 `main` 提升到 `beta` 时执行）

1. `git ls-remote origin refs/heads/main refs/heads/beta` 复核头，先确认 `beta` 仍是 `main` 祖先或按计划合并。
2. `python3 deploy/beta_ancestor_audit.py --repo . --main origin/main --beta origin/beta` 输出 `state=ancestor` 且 `beta_only_count=0`（或按新基线预期）。
3. Python 相关：`python3 deploy/test_gitcred_guard.py`、`test_cred_ingress_config.py`、`test_mcp_relay_override_persist.py`、`test_codeg_mcp_relay_filter.py`、`test_codeg_mcp_relay_lifecycle.py`、`test_dockerfile_control_cred_image.py`。
4. Go 相关（覆盖 main 超前的 cred/broker/relay/acp 变更面）：`go test ./internal/credbroker ./internal/credtools ./internal/credgate ./internal/credevents ./internal/relay ./internal/dispatch ./cmd/acp-remote ./cmd/bridge`。
5. 启动/健康冒烟：控制面与 lane 镜像不重启生产；仅在获批的测试窗口验证 `mcp-relay` override、cred-broker admin/dispatch 路径与 checkout gate（不打印密钥值）。

## UNKNOWN（逐条标注）

1. **`PLAN §3` 原文未在仓库中定位**：`find`/`rg` 未找到独立 `PLAN` 文档或 `PLAN §3` 标题。影响：无法逐字核对 `PLAN §3` 是否还列了额外审计条目；不改变本次 git 祖先/独有提交结论（按任务书口径完成）。状态：**UNKNOWN**。
2. **点名主题之外的未列条目范围**：任务通过关键词给出 dash 信封、CNB cred、broker 400 族代表提交，已逐项核验；因 `beta` 独有提交总数为 `0`，即使存在未点名的 beta 历史提交也必然已在 `main`，但若 `PLAN §3` 另指仓库外/未命名提交，其逐条语义归类仍为 **UNKNOWN**。

## 新问题

无。审计确认的 `beta` 落后 `main` 45 提交及“反向提升会回退”属任务预期结论；`PLAN §3` 原文未定位已列 UNKNOWN，非阻塞。
