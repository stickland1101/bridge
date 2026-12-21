# PATH-SELFCHECK-PROBE-DONE — 轻量 G 通路自检 probe

- 分支：`fix/path-selfcheck-probe-20261218`（仅推本分支，未推 main/beta，未部署/重启/改配置）
- 基线：`main@4c29f40`（隔离目录 `/work/bridge-selfcheck-0033`，未动共享 checkout）
- Gate0：`hostname=f5d503d1d7cd`（非 `hcss-ecs-47d5`），`/work` 存在，评分盘可用 107G（>20G）；
  `git clone https://github.com/stickland1101/bridge.git` 经既有 broker rewrite 成功
  （`insteadOf` GitHub→`https://code.stickland.top/v1/cred/v1/git/git/github/`，
  `credential.helper=!cred-git-helper`）。会话专属目录 `/tmp/lane-selfcheck-0033/`。
- 交付：`deploy/path-selfcheck.py` + `deploy/test_path_selfcheck.py` + 本报告。
  不装定时器；文末仅给建议 cron 行。

## 单机制与三态语义

只读轻 probe，输出固定 JSON（`schema=path-selfcheck/v1`），分项三态 `PASS/FAIL/UNKNOWN`：

| 分项 | 检查方式 | FAIL / UNKNOWN 口径 |
|---|---|---|
| `git_rewrite` | 用 `git config --file <gitconfig> --get-regexp '^url\..*\.insteadof$'` 真读隔离 gitconfig；验证 `https://github.com/` rewrite 指到 `<BRIDGE_CRED_URL>/v1/git/git/github/`（未给 broker URL 时只接受唯一且自带该路径前缀的 base，不猜 host） | 缺 gitconfig / 0 条 rewrite / target 错 → `FAIL`（缺失≠0）；git 不可执行 → `UNKNOWN` |
| `cred_helper` | 真读 `credential.helper`，解析 `!cmd` 或路径并验证命令/可执行文件存在 | 缺配置 / 0 helper / helper 不存在 / `store` → `FAIL`；git 不可执行 → `UNKNOWN` |
| `ls_remote` | `git ls-remote --heads <repo>`（只读；代码中无 push/update 路径） | 非 0 退出 / 超时 / 返回 0 refs → `FAIL`；缺 git → `UNKNOWN` |
| `lane_notify` | 独立 shell 无法读取会话级 MCP tool registry，默认 `UNKNOWN` 并注明；支持 `--lane-notify-cmd`/`PATH_SELFCHECK_LANE_NOTIFY_CMD` 外部探测 | 探测命令 rc=0 → `PASS`，rc≠0 → `FAIL`，未配置探测 → `UNKNOWN` |
| `model`（可选） | 配置 `--model-url`/`PATH_SELFCHECK_MODEL_URL` 时 GET 探测 | HTTP 503 → `FAIL` 且 `model_503=true` |

总体：任一 `FAIL` → `FAIL`；否则任一 `UNKNOWN` → `UNKNOWN`；全 `PASS` 才 `PASS`
（`UNKNOWN` 绝不当 `PASS`）。退出码：`PASS=0`、`FAIL=1`、`UNKNOWN=2`。

分型字段（JSON 顶层）：

- `classification`: `ok | path_broken | model_503 | model_unreachable | probe_failed | unknown`
- `path_classification`: `ok | path_broken | unknown`（只看 git rewrite/helper/ls-remote）
- `model_503`: bool
- 优先级：git 通路 FAIL → `path_broken`；通路正常但 model 503 → `model_503`；
  通路与 model 均正常但其它项未定/Fail → `unknown` / `probe_failed`。

## FAIL_TO_PASS（先失败后转绿）

先新增 `deploy/test_path_selfcheck.py`，在未实现脚本时运行，原始失败输出（脱敏，无凭据）：

```
$ cd /work/bridge-selfcheck-0033 && python3 deploy/test_path_selfcheck.py
rc=1
test_bad_rewrite_target_is_fail_not_pass ... FAIL
test_gitconfig_fixture_not_masked_by_env ... FAIL
test_healthy_fixture_all_pass ... FAIL
test_lane_notify_failing_probe_is_fail ... FAIL
test_lane_notify_unknown_is_not_pass ... FAIL
test_ls_remote_failure_is_fail_not_pass ... ERROR
test_missing_gitconfig_is_fail_not_pass ... FAIL
test_missing_helper_is_fail_not_pass ... FAIL
test_missing_rewrite_is_fail_not_zero ... FAIL
test_model_503_classified_separately ... FAIL
test_path_broken_precedes_model_503 ... FAIL
...
AssertionError: probe did not emit JSON (rc=2): '' stderr="/usr/bin/python3:
can't open file '/work/bridge-selfcheck-0033/deploy/path-selfcheck.py':
[Errno 2] No such file or directory\n"
```

实现脚本后同一测试转绿：

```
$ cd /work/bridge-selfcheck-0033 && python3 deploy/test_path_selfcheck.py
rc=0
test_bad_rewrite_target_is_fail_not_pass ... ok
test_gitconfig_fixture_not_masked_by_env ... ok
test_healthy_fixture_all_pass ... ok
test_lane_notify_failing_probe_is_fail ... ok
test_lane_notify_unknown_is_not_pass ... ok
test_ls_remote_failure_is_fail_not_pass ... ok
test_missing_gitconfig_is_fail_not_pass ... ok
test_missing_helper_is_fail_not_pass ... ok
test_missing_rewrite_is_fail_not_zero ... ok
test_model_503_classified_separately ... ok
test_path_broken_precedes_model_503 ... ok
----------------------------------------------------------------------
Ran 11 tests in 6.434s
OK
```

### 故意坏输出 1：缺失 gitconfig（fixture，脱敏 JSON 摘要）

```
rc=1
overall=FAIL  classification=path_broken  path_classification=path_broken
git_rewrite=FAIL  detail="gitconfig missing: .../missing.gitconfig (missing != 0/pass)"
cred_helper=FAIL  detail="gitconfig missing: .../missing.gitconfig (missing != 0/pass)"
ls_remote=PASS   detail="git ls-remote --heads read 1 refs (read-only)"
lane_notify=PASS detail="lane_notify probe command passed"
model_503=false
```

### 故意坏输出 2：坏 rewrite（`https://github.com/` → `https://wrong.example/`，脱敏 JSON 摘要）

```
rc=1
overall=FAIL  classification=path_broken  path_classification=path_broken
git_rewrite=FAIL
  detail="wrong rewrite target for https://github.com/ (expected broker prefix
  https://code.stickland.top/v1/cred/v1/git/git/github/; found https://wrong.example/)"
cred_helper=PASS detail="credential.helper configured and executable: !fake-cred-git-helper"
ls_remote=PASS  detail="git ls-remote --heads read 1 refs (read-only)"
lane_notify=PASS
model_503=false
```

模型 503 分型测试用本地 HTTP 503 fixture：`checks.model.status=FAIL`、
`checks.model_503=true`、`classification=model_503`，同时 `git_rewrite/cred_helper/ls_remote`
均 `PASS`；坏 rewrite + 503 同时存在时 `classification=path_broken`（通路坏优先）。

## PASS_TO_PASS 相关测试

| 命令 | 结果 |
|---|---|
| `python3 deploy/test_path_selfcheck.py` | rc=0，11 tests OK |
| `python3 deploy/test_lane_notify_inbox.py` | rc=0，14 tests OK |
| `python3 deploy/test_gitcred_guard.py` | rc=0，`OK: gitcred guard probes passed` |
| `python3 deploy/test_cred_ingress_config.py` | rc=0，6 tests OK |
| `python3 deploy/test_dockerfile_control_git.py` | rc=0，8 tests OK |
| `python3 -m py_compile deploy/path-selfcheck.py deploy/test_path_selfcheck.py` | rc=0 |

## 本机实跑一次（JSON 摘要）

命令：

```
python3 deploy/path-selfcheck.py --broker-url "$BRIDGE_CRED_URL" \
  --repo https://github.com/stickland1101/bridge.git --timeout 20
```

退出码 `2`（`overall=UNKNOWN`：git 通路三项全 PASS，仅 `lane_notify` 独立 shell 无法查
MCP 注册表而如实 `UNKNOWN`，未伪装 PASS）。完整 JSON：

```json
{
  "schema": "path-selfcheck/v1",
  "timestamp": "2026-12-17T16:47:07Z",
  "host": "f5d503d1d7cd",
  "gitconfig": "/tmp/.gitconfig",
  "repo": "https://github.com/stickland1101/bridge.git",
  "overall": "UNKNOWN",
  "classification": "unknown",
  "classification_detail": "unknown checks: lane_notify",
  "path_classification": "ok",
  "model_503": false,
  "checks": {
    "git_rewrite": {
      "status": "PASS",
      "detail": "url.<broker>.insteadOf -> https://github.com/ present in gitconfig",
      "evidence": {
        "expected_broker_prefix": "https://code.stickland.top/v1/cred/v1/git/git/github/",
        "github_http_rewrites": 1,
        "rewrite_bases": ["https://code.stickland.top/v1/cred/v1/git/git/github/"]
      }
    },
    "cred_helper": {
      "status": "PASS",
      "detail": "credential.helper configured and executable: !cred-git-helper",
      "evidence": {
        "configured_helpers": 1,
        "resolved": ["/usr/local/bin/cred-git-helper"]
      }
    },
    "ls_remote": {
      "status": "PASS",
      "detail": "git ls-remote --heads read 178 refs (read-only)",
      "evidence": {"ref_count": 178, "sample_ref": "refs/heads/beta"}
    },
    "lane_notify": {
      "status": "UNKNOWN",
      "detail": "lane_notify availability not inspectable by standalone shell probe (MCP tool registry is session-scoped); pass --lane-notify-cmd or PATH_SELFCHECK_LANE_NOTIFY_CMD to check. UNKNOWN != PASS",
      "evidence": {"probe_configured": false}
    }
  }
}
```

说明：本会话内的 `lane_notify` MCP 工具实际可调用（已用于本 lane 的 start/milestone/done），
但独立 Python probe 无法枚举会话级 MCP 工具表，因此脚本按设计输出 `UNKNOWN` 并注明；
若上层调度器能提供探测命令，可通过 `--lane-notify-cmd` 注入为 `PASS/FAIL`。

## 建议 cron 行（未安装，定时接线另路）

```cron
*/15 * * * * /usr/bin/python3 /work/bridge/deploy/path-selfcheck.py \
  --broker-url https://code.stickland.top/v1/cred \
  --repo https://github.com/stickland1101/bridge.git --timeout 15 \
  >> "$HOME/.local/state/bridge/path-selfcheck.jsonl" 2>&1
```

## 新问题

无。（既有现象：独立 shell 无法读取 MCP tool registry，故 `lane_notify` 默认 `UNKNOWN`；
这是三态如实上报而非新增故障。）
