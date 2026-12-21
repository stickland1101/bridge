# Dockerfile 漏装 executor_target 模块修复（branch-only）

- 分支：`fix/dockerfile-executor-target-20261207`
- 前提 main：`5e91eb96e9d6ff52971bf32c2ba2972a199423a5`
- 远端（显式）：https://github.com/stickland1101/bridge.git
- 状态：完成（branch-only，未合入 main、未部署）

## Gate0 v3

1. 凭据：`mkdir -p ~/.config/git`；`/work/credstage/.git-credentials` 复制到 `~/.config/git/credentials` 与 `~/.git-credentials`，`stat` 均为 `600`，未打印内容；`git config --global credential.helper store` → `store`。
2. `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/fix/dockerfile-executor-target-20261207` → rc=0：
   - `5e91eb96e9d6ff52971bf32c2ba2972a199423a5  refs/heads/main`（== 前提，通过）
   - `2fbcc7538588d6416716f19312fc86fcb390821e  refs/heads/fix/dockerfile-executor-target-20261207`（骨架 `c49201b` 的后代，通过）
3. 显式远端克隆到 `/work/bridge/fix-dockerfile-executor-target-20261207`，checkout 修复分支；Go 缺失，在租约内 `/work/bridge/toolchain/go`（go1.27.4 linux/amd64）安装，未做控制面构建。

## 缺陷复现（修复前 FAIL，前提树 `5e91eb9`）

在前提 main 的 worktree 中放入新测试后运行 `python3 deploy/test_dockerfile_install.py`，原始输出摘要：

```
test_control_stage_installs_expected_scripts ... ok
test_imported_local_modules_are_installed ... FAIL
AssertionError: {} != {'executor_target': ['claude-transcript-sync', 'codeg-mcp-relay']}
  : control image installs scripts ['claude-transcript-sync', 'codeg-mcp-relay']
  but not their local modules {'executor_target': ['claude-transcript-sync', 'codeg-mcp-relay']};
  add COPY deploy/<module>.py /usr/local/bin/<module>.py next to the scripts
Ran 2 tests in 0.542s
FAILED (failures=1)   rc=1
```

即：control 阶段装了 `codeg-mcp-relay`、`claude-transcript-sync` 两个脚本，但两脚本 `import executor_target` 所需的 `deploy/executor_target.py` 没有 COPY 到 `/usr/local/bin/`。

## 修复

`deploy/docker/Dockerfile` control 阶段（两个脚本 COPY 旁）新增，仅此一处安装面：

```dockerfile
# 上述两个脚本都 `import executor_target`（配置驱动的执行端目标解析）；脚本以
# /usr/local/bin/<script> 运行时 sys.path 含脚本目录，模块必须安装在同一目录，
# 否则镜像启动即 ModuleNotFoundError（2026-12-07 部署车实测）。
COPY deploy/executor_target.py /usr/local/bin/executor_target.py
```

未改脚本语义、未改 apk 行（PyYAML 已在镜像内）、未改其他阶段。

修复后同一测试：`Ran 2 tests ... OK  rc=0`。

## 安装布局真跑（模拟镜像内 `/usr/local/bin`，非 docker build）

临时 bin 目录按镜像布局放置 `claude-transcript-sync`、`codeg-mcp-relay`、`executor_target.py`；`env -u BRIDGE_EXECUTOR -u BRIDGE_EXECUTOR_LINK`、临时 HOME、无 executor-link 配置：

| 场景 | 结果 |
|---|---|
| `python3 <bin>/claude-transcript-sync --check` | rc=1，stdout `null`，stderr 空，无 ModuleNotFoundError |
| 前台 daemon `timeout 5`（rc=124 被杀） | 日志 `start pid=... targets=0`、`no executor target configured; idle (not connecting)` |
| `python3 <bin>/codeg-mcp-relay`（`timeout 3`，rc=124） | `listening 127.0.0.1:0 (mcp=...)`，无 ModuleNotFoundError |
| 对照：删除 `<bin>/executor_target.py` 后 `--check` | rc=1，stderr 末尾 `ModuleNotFoundError: No module named 'executor_target'`（复现缺陷面） |

## 双侧对账

- Go（前提 main vs 修复分支，`go vet ./...` + `go test ./...`，go1.27.4，长测试 nohup 脱离轮询）：
  - `go vet ./...`：前提侧 rc=0，修复侧 rc=0。
  - `go test ./...`：前提侧 rc=0，修复侧 rc=0；两侧失败集均为空，对称差 0。
  - 说明：首轮双侧并行跑时前提侧 `cmd/acp-remote` 的 `TestMigrationLoadPhaseStaysWithinBudget`（30s 预算）与 `cmd/bridge` 的 `TestNewRelayGroupRefreshLoop`（`127.0.0.1:18992 bind: address already in use`，两侧并行抢占端口）失败；改为前提侧单独重跑后 rc=0（修复侧首轮即 rc=0），最终失败集为空、对称差 0。
- Python（`python3 -m unittest discover -s deploy -p 'test_*.py' -v`）：两侧均 `Ran 30 tests`；前提侧 `FAILED (failures=1)`（29 ok + 新增 `test_imported_local_modules_are_installed` FAIL，预期内），修复侧 `OK`（30 ok）。该差异为新增回归测试的预期红→绿，不计入 Go 对称差。

## 改动文件清单

- `deploy/docker/Dockerfile`：control 阶段新增 `COPY deploy/executor_target.py /usr/local/bin/executor_target.py`（含注释）。
- `deploy/test_dockerfile_install.py`：新增回归测试（unittest，静态解析 control 阶段 COPY 与脚本本地 import）。
- `reports/dockerfile-executor-target-fix-20261207.md`：本报告。

DOCKERFILE-EXECUTOR-TARGET-FIX-DONE