# bridge dash · 执行端安装控制层

- lane：`lane-bridge-executor-ui-20261214`
- 分支：`fix/bridge-executor-ui-20261214`
- 基线：`beta` @ `662fe44`（Merge fix/cred-broker-stage2-20261214 into beta）
- 实现提交：`a9368f2e075f70aeb0926cdde6f131d3cccf5c53`
- marker：`BRIDGE-EXECUTOR-UI-DONE`
- 范围：只加 dash 的执行端配置读写、页面与导入 API；未改 colab-lab loader/安装逻辑、未碰凭据 staging、未动 relay `BLOCKED_TOOLS`。未合入、未部署、未重启控制面容器。

## 1. 契约目录

| 项 | 值 |
| --- | --- |
| dash flag | `-executor-config` |
| 环境变量 | `BRIDGE_EXECUTOR_CONFIG_DIR` |
| 默认目录 | `/home/bridge/.config/colab-lab-executor` |
| 运行时配置 | `<dir>/executor.yaml`（JSON 是 YAML 子集；`version: 1`） |
| overlay 根 | `<dir>/manifests/` |
| agent / artifact | `manifests/agents/*.json`、`manifests/artifacts/*.json` |
| MCP | `manifests/mcp/<name>/server.json` |
| Skill | `manifests/skills/<name>/SKILL.md` |

宿主部署目录为 `~/.config/colab-lab/executor/`，容器内对应默认目录。目录不存在或没有 `executor.yaml` 时，页面只读展示镜像默认 profile 快照，并显示「尚未创建运行时配置，保存后生成」；首次保存才创建文件。

镜像默认快照与 colab-lab 4791 的 `executor.yaml` 做了逐字段 JSON 对比，当前完全一致（`default` / `agents` / `mcp` / `skills` / `pi-plus`）。4791 改默认值后需要同步 `internal/dash/executor_install.go` 的 `executorBuiltinDoc`。

## 2. 改动文件

| 文件 | 内容 |
| --- | --- |
| `cmd/bridge/dash.go` | 新增 `-executor-config`（默认取 `BRIDGE_EXECUTOR_CONFIG_DIR`，再缺省契约路径），传入 `dash.Config` |
| `internal/dash/dash.go` | `Config.ExecutorConfigDir` / `ExecutorFetch`；`Viewer.ExecutorOn`；`/api/executor/config`、`/api/executor/import` 分发 |
| `internal/dash/executor_install.go` | 内置快照、catalog、读模型、配置 GET/POST 入口 |
| `internal/dash/executor_install_save.go` | profile 校验、勾选落盘、必需单元锁定、原子写、备份轮转、乐观锁 |
| `internal/dash/executor_install_import.go` | https/SSRF 校验、大小/超时、git clone 只读清单、manifest schema、凭据拒绝、重名拒绝 |
| `internal/dash/executor_install_test.go` | 默认只读视图、保存/备份/原子性/冲突、profile 勾选、导入合法与非法用例 |
| `internal/dash/page.go` | 导航「执行端安装」+ 页面 + 移动端样式 + 前端逻辑 |
| `internal/dash/settings.go` | 抽出 `backupFileKeep(path, keep)`；原 `backupFile` 行为不变 |
| `reports/executor-install-evidence/*` | 移动/桌面截图、导入后的 `executor.yaml` 样例 |

## 3. 页面与 API

### 页面

入口在 dash 左侧导航「设置」之后，仅 `executor_on && is_admin` 可见；沿用现有 Basic Auth、`X-Bridge-Dash` CSRF 头与 `requireAdmin`。

- profile 列表、`default_profile` 选择、新建/复制 profile；名字只允许 `^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`。
- Agents：`pi`、`claude`、`qoder`、`codex` + overlay 新增。`pi` 与 `pi-acp-pkg` 锁定勾选、checkbox disabled，并标「必需 · 锁定」。
- MCP、Skills 独立列表，勾选即启用/停用。
- 勾选后出现「未保存」；保存后显示生效说明（文案为常量 `ExecutorApplyNote`）。
- 导入：类型自动/agent/mcp/skill、https 地址、当前 profile；导入后默认启用并立即回显。
- 深色/浅色沿用 dash token；移动端断点下导入表单改单列，触控目标 ≥40px。

### API

| 方法与路径 | 行为 |
| --- | --- |
| `GET /api/executor/config` | 返回 `configured/config_path/version/default_profile/profiles/catalog/apply_note/errors` |
| `POST /api/executor/config` | `{op:"save", expected, default_profile, profiles:{...}}`；原子写 + 备份 + 文件锁 + 版本冲突 409 |
| `POST /api/executor/import` | `{kind, url, profile}`；拉取 → 校验 → 写 overlay → 加入 profile；失败逐条给原因 |

保存流程与现有 settings 一致：

1. `withConfigWrite` 同类实现：`syncMu` + `path.lock` 的 `flock`；
2. 读盘 ETag 校验 `expected`，冲突返回 409；
3. 写前 `executor.yaml.bak-<时间戳>`，只保留最近 5 份；
4. 同目录临时文件 + `fsync` + `rename`（复用 `atomicWriteFile`）。

导入重名策略明确为**拒绝、不覆盖**：overlay 目标文件已存在，或当前 profile 已引用同一路径，返回 400 并提示先手工删除旧文件。

### 导入校验

- 仅 `https`；禁 userinfo；禁回环/私网/链路本地/组播/保留段/CGNAT（`isPublicImportIP`）。
- 生产拉取禁代理，DNS 解析后只连公网 IP；重定向逐跳复验，最多 3 跳。
- 单文件上限 1 MiB，HTTP 15s、git 30s；`Content-Length` 之外仍用 `LimitReader` 兜底。
- schema：
  - MCP `server.json`：`name`（反向域名/名字）、`version`、至少一个 `packages` 或 `remotes`；package 必须有 `identifier`，transport 若存在必须有 `type`。
  - `SKILL.md`：必须有 `---` frontmatter、`name`、`description`；name 小写字母数字连字符。
  - agent manifest：`name`、`kind=agent`、`version`、`installer`、`source` 或 `artifact`。
- 凭据拒绝：递归拒绝 `token/password/passwd/secret/api_key/access_key/client_secret/credential/authorization/private_key` 字段（空值和 bool 除外），拒绝 URL 内联密码；与 4791 `assert_no_credentials` 同规则，另加 `access_key/client_secret`。
- git 仓库：`git clone --depth 1 --single-branch --no-tags`，关闭 hooks/submodule/重定向；只读根目录或一层子目录里的固定文件名，不执行仓库代码。仓库里有多个候选文件时要求改用单文件直链。

## 4. 验证

环境：`/tmp/lane-cred-stage2-merge/go/bin/go`（go1.27.5），`GOCACHE=/tmp/lane-bridge-executor-ui/gocache`，`GOPATH=/tmp/lane-bridge-executor-ui/gopath`。

| 验证 | 命令 | 结果 |
| --- | --- | --- |
| beta 基线 | `go test ./... -count=1` | exit 0，全部包 ok |
| 改动后全仓 | `go test ./... -count=1 -p 1` | exit 0，全部包 ok，新增失败 0 |
| 并行全仓复核 | `go test ./... -count=1` | 两次命中既有 flaky（`sessionclient/TestPumpSurvivesRepeatedDisconnects`、`server/TestOrphanScanSkipsFrozenSession`）；单测重跑 3 次通过，与 dash 改动无关 |
| 定向 | `go test ./internal/dash -run 'TestExecutor|TestPageHasExecutor' -count=1` | ok |
| flaky 复核 | `go test ./internal/sessionclient -run TestPumpSurvivesRepeatedDisconnects -count=3` | ok |
| 静态检查 | `go vet ./internal/dash ./cmd/bridge` | exit 0 |
| 页面 JS | `node --check`（提取两段 `<script>`） | 两段均通过 |

Playwright（Chromium，390×844，Basic Auth）本地起 dash 实测：

- 初始 `configured=false`，未创建 `executor.yaml`；
- 勾选 `claude` → 保存 → 文件由不存在变为存在，`agents/claude.json` 为 `enabled:true`；
- 通过真实公网地址导入 `https://raw.githubusercontent.com/anthropics/skills/main/skills/pdf/SKILL.md` → 写入 `manifests/skills/pdf/SKILL.md` 并加入 `default`；
- 取消勾选 `claude` → 保存 → 文件里 `agents/claude.json` 为 `enabled:false`；
- 390 宽度下 `document.scrollWidth=390`，执行端区块无横向溢出；`pi` / `pi-acp-pkg` 为锁定项。

证据：

- `reports/executor-install-evidence/mobile-01-default-readonly.png`
- `reports/executor-install-evidence/mobile-02-after-save.png`
- `reports/executor-install-evidence/mobile-04-after-import-skill.png`
- `reports/executor-install-evidence/mobile-05-claude-off.png`
- `reports/executor-install-evidence/desktop-03-after-save.png`
- `reports/executor-install-evidence/executor.yaml.after.json`

## 5. 部署挂载命令

宿主先建目录（属主与容器 `--user 1000:1000` 一致）：

```bash
install -d -m 700 -o 1000 -g 1000 /home/collin/.config/colab-lab/executor
```

按现有 `deploy/docker/run-control-docker.sh` 的拼法，bridge-dash 重建时新增两处：

```bash
-v /home/collin/.config/colab-lab/executor:/home/bridge/.config/colab-lab-executor:rw \
-e BRIDGE_EXECUTOR_CONFIG_DIR=/home/bridge/.config/colab-lab-executor \
```

完整命令（沿用现有日志挂载、`--pid=host`、只读根文件系统等参数）：

```bash
sudo docker run -d --name bridge-dash \
  --restart unless-stopped --init --network host \
  --pid=host --cgroupns=host \
  --user 1000:1000 -e HOME=/home/bridge \
  -e BRIDGE_OS_RELEASE=/host-os-release \
  -e BRIDGE_EXECUTOR_CONFIG_DIR=/home/bridge/.config/colab-lab-executor \
  -v /etc/os-release:/host-os-release:ro \
  -v /sys/fs/cgroup:/sys/fs/cgroup:ro \
  -v /home/collin/.local/state/bridge:/home/bridge/.local/state/bridge \
  -v /home/collin/.config/bridge:/home/bridge/.config/bridge:rw \
  -v /home/collin/.config/colab-lab/executor:/home/bridge/.config/colab-lab-executor:rw \
  -v /home/collin/.unified-agent:/home/bridge/.unified-agent:ro \
  -v /home/collin/bridge-deploy:/home/bridge/bridge-deploy:ro \
  -v /home/collin/.local/state/bridge-dash-live:/home/bridge/.local/state/bridge-dash-live:ro \
  --read-only --tmpfs /tmp \
  --cap-drop ALL --security-opt no-new-privileges:true \
  --pids-limit 256 --stop-timeout 15 \
  --entrypoint /usr/local/bin/bridge bridge-control:2.1.0-relay-groups \
  dash -listen 127.0.0.1:8765 -interval 5 -history 90 -procs 12 \
    -state /home/bridge/.local/state/bridge/dash-history.jsonl \
    -queue-state= \
    -events-file /home/bridge/.local/state/bridge/sessions.jsonl \
    -logs-file /home/bridge/.config/bridge/logsources.json \
    -placement /home/bridge/.config/bridge/placement.json \
    -sched /home/bridge/.config/bridge/sched.json \
    -relay-control /home/bridge/.local/state/bridge/relay-control.json \
    -relay-status /home/bridge/.local/state/bridge/relay-status.json \
    -executor-config /home/bridge/.config/colab-lab-executor \
    -trust-proxy-auth
```

`-executor-config` 与 `BRIDGE_EXECUTOR_CONFIG_DIR` 同时给出时 flag 优先；只给 env 也可。不要挂单文件，否则 `rename` 换 inode 后容器看不到新文件。

## 6. 与 4791 的待对齐点

1. **配置路径**：4791 的 `default_executor_config()` 指向仓库根 `executor.yaml`，读取优先级是 `COLAB_LEASE_EXECUTOR_CONFIG` > 该路径；本 lane 写的是 `<config-dir>/executor.yaml`。部署时执行端必须设置 `COLAB_LEASE_EXECUTOR_CONFIG=/home/bridge/.config/colab-lab-executor/executor.yaml`，或将 4791 默认路径改到挂载目录。
2. **manifest overlay 根**：4791 当前 `default_executor_manifest_root()` 指向镜像内 `harness/executor/manifests`；本 lane 把导入单元写到 `<config-dir>/manifests/`。需要 4791 增加「overlay 优先、镜像兜底」的 manifest 根解析，否则导入的 agent/mcp/skill 不会被租约看到。这是上线前必须闭合的契约点。
3. **生效口径**：页面常量 `ExecutorApplyNote` 当前写「保存后对新租约生效；已在运行的租约需重启或换租约后生效」，待 4791 给出明确结论后只改这一处常量。
4. **profile 条目语义**：本 lane 写 `{"manifest": "...", "enabled": true|false}`；skills 写 `{"dir": "...", "enabled": ...}`。4791 的 `explicit_optin` 取自条目 `enabled`，agent manifest 内 `enabled:false` + `enabled_when:"explicit"` 不变。
5. **默认快照**：当前内置快照与 4791 `executor.yaml` 完全一致；4791 后续改默认 profile 时需要同步 `executorBuiltinDoc`。
6. **凭据规则**：两边都递归拒绝凭据字段与 URL 内联密码；本 lane 额外覆盖 `access_key` / `client_secret`，比 4791 更严格，不会放宽。

## 7. 部署后回测清单

1. 宿主建目录并确认容器 uid 可写：

   ```bash
   install -d -m 700 -o 1000 -g 1000 /home/collin/.config/colab-lab/executor
   sudo docker exec bridge-dash sh -c 'id; test -w /home/bridge/.config/colab-lab-executor && echo writable'
   ```

2. 重建/重启 dash 后打开「执行端安装」：
   - 首次应显示「尚未创建运行时配置，保存后生成」；
   - 默认 profile 列表只读可见，`pi` / `pi-acp-pkg` 锁定。

3. UI 勾选 `claude`，导入一个 skill（如 `https://raw.githubusercontent.com/anthropics/skills/main/skills/pdf/SKILL.md`），保存；宿主检查：

   ```bash
   grep -n 'agents/claude.json\|skills/pdf' ~/.config/colab-lab/executor/executor.yaml
   test -f ~/.config/colab-lab/executor/manifests/skills/pdf/SKILL.md && echo skill-ok
   ls ~/.config/colab-lab/executor/executor.yaml.bak-* | tail -5
   ```

4. 新租约带 `COLAB_LEASE_EXECUTOR_CONFIG=/home/bridge/.config/colab-lab-executor/executor.yaml` 启动，确认日志/回执的 `__EXECUTOR_UNITS__` 含 `claude` 与 `pdf` skill。
5. UI 取消勾选 `claude`，保存；新租约确认 `__EXECUTOR_UNITS__` 不再含 `claude`，文件里该条目为 `enabled:false`。
6. 将 `default_profile` 切回 `default`，保存；新租约确认回到默认单 pi。
7. 鉴权回归：
   - 未认证 `GET /api/executor/config` → 401；
   - viewer 登录 `POST /api/executor/config` → 403；
   - admin 但缺 `X-Bridge-Dash: 1` → 403；
   - 过期 `expected` → 409。
8. 凭据检查：

   ```bash
   grep -REi '(token|password|passwd|secret|api[_-]?key|credential|authorization|private[_-]?key)' \
     ~/.config/colab-lab/executor/executor.yaml ~/.config/colab-lab/executor/manifests || echo no-credentials
   ```

9. 原子性/备份：保存期间目录只应出现 `.settings-*` 临时文件且很快消失；`executor.yaml.bak-*` 不超过 5 份。

## 8. 已知边界

- 导入只拉取清单文件本身，不下载 npm/tar 包；实际安装仍由 4791/executor loader 消费 manifest 完成。
- git 导入只接受仓库根或一层子目录的 `SKILL.md` / `server.json` / `agent.json` / `manifest.json`；多候选要求单文件直链。
- DNS 在解析与 git 实际连接之间仍可能变化；https 直链在每次 dial 时复验，git 只能在 clone 前做全地址公网校验。
- 本 lane 未修改 `deploy/docker/run-control-docker.sh` 和 compose；挂载命令已在上文给出，待部署 lane 落地。
