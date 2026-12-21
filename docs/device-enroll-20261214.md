# 设备 UI 管理与一次性注册码（2026-12-14）

分支 `fix/bridge-device-ui-enroll-20261214`（基线 beta `c7bb34d`）。

## 交付范围

1. **一次性注册码 enrollment**：管理员在 dash 生成短 TTL（默认 15 分钟）注册码，绑定设备名、provider、profile、agents、并发数；注册码落盘只存 SHA-256、文件 0600，明文只在生成响应出现一次。设备执行生成的命令，兑换后控制面完成与 CLI onboard 等价的策略/token/backends 落盘，设备侧写 token/env（0600）、安装 systemd/docker/kernel-blocking 启动方式并启动 `bridge serve`（roots/并发按注册码绑定值传给 serve）。Docker tab 用 `BRIDGE_ENROLL_IN_CONTAINER=1` 让容器内的 enroll 直接 `exec bridge serve`，不会在容器里再调用宿主 docker/systemd。
2. **删除设备**：resident 服务器卡片提供管理员删除；异步状态机 `draining -> needs_force -> deleting -> deleted/failed`，排空停新会话、等会话归零，超时需强制删除二次确认。租约设备拒绝删除。
3. **隐藏设备**：管理员可隐藏/取消隐藏，状态持久化到独立状态文件；默认列表隐藏，工具栏「显示已隐藏」可找回。只影响显示，不停调度、不注销。
4. **权限与安全**：生成/删除/隐藏均走 `requireAdmin` + 审计；viewer 写接口 403；注册码/token 不进日志、审计和列表回显；兑换限速，错误文案不区分设备是否存在。
5. **UI**：沿用现有 dash 风格，新增设备工具栏、注册码对话框、四平台（Linux/WSL2/Docker/Windows PowerShell）命令面板、卡片隐藏/删除操作与状态 badge；移动端单列。profile 下拉含 `windows`；profile=windows 时 Windows tab 默认选中（后续 lane `fix/dash-enroll-windows-command-20261214` 补齐，见 `docs/windows-serve.md` §4/§10）。

## 关键设计

### 1. relay 按注册名取 token（不共享密钥）

每个设备有自己的 token 文件。relay 新增 `Config.TokenSourceFor(name)`；策略目录模式下 `-token-policy` 在每次注册时按设备名从对应策略的 `token_file` 取密钥。未知名字返回空串直接拒绝，不回落共享 token，避免一把误配置钥匙放行所有设备。

兼容性：

- 组内所有策略仍使用同一个 `token_file` 时，继续走旧的 `-token-file`/共享 `TokenSource` 路径，命令行、日志、行为不变。
- 只有组内 token 不一致且存在 `-policy-dir` 时才改用 `-token-policy`；静态 `-backend` 列表（没有策略目录可查）仍要求共享 token，启动时明确报错。
- colab/kaggle 等既有组只要保持原共享 token 配置即零变化；混合 token 的组从原来的“启动报错”变为可按名验签，属于能力扩展。

### 2. 通用 `register-<provider>` 入口（消除逐台改 nginx）

relay 的注册 handler 除显式 `RegisterPaths` 外，增加 `/v1/tunnel/` 前缀兜底，再用 `validRegisterPath` 严格限制只接受 `/v1/tunnel/register[-<provider>]`（小写字母/数字/-/_）。因此运行中新增 provider 不需要重启 relay；名字白名单和 token 验签仍在 `handleRegister` 内完成。

nginx canonical 增加：

```nginx
location ~ ^/v1/tunnel/register-[a-z0-9][a-z0-9_-]*$ {
    proxy_pass http://127.0.0.1:18880;
    ...
}
```

精确 `location = /v1/tunnel/register-prized`（→18883）优先于正则，因此 prized 租约组不受影响；其余 provider 走 18880。`provider=prized` 在注册码校验阶段被拒绝，避免把常驻设备命令生成到 18883。80 与 1443 两个 server 块都加同样的入口；`config-guard.sh` 增加该正则的漂移校验。

`POST /api/device/enroll` 是唯一对外开放的 dash 写接口（注册码本身即凭据），站点级单独 location 直连 8765，设备命令不依赖面板是否挂在 `/dash/`。

### 3. 删除不 disable relay group

18880 通常由多台常驻设备共用，停组会连坐。删除只移除本设备策略/token/backends/executors 记录，relay 热加载自动摘掉本后端。删除顺序为：排空 → 等归零 → 注销后端 → 吊销 token → 删策略（策略最后删，作为失败重试的锚点）。删除完成卡片短暂显示「已删除」后从 UI 消失；刷新后不再出现。

### 4. 重跑与重新注册

- 同一个码重跑：兑换返回 `already_enrolled`，`bridge enroll` 读取本机 meta/token；若同名 serve 已在跑，直接提示“未做任何改动”，不重建容器、不重启 systemd、不顶掉会话。
- 控制面删除设备后同名重新注册：策略/token/backends 已清空，新码可正常兑换。生成的 Linux/WSL2 命令带 `-force`，允许覆盖设备上遗留的旧 token（先备份 `.bak`）；若旧 serve 仍在跑，会重启/重建以加载新 token；没有 `-force` 时明确报“已在运行，确认要替换请加 -force”。
- Docker tab 容器已存在时不会自动删除；命令提示先确认再 `docker rm -f`，避免误杀正在跑的会话。

### 5. 隐藏状态与策略分离

隐藏集合写入 `devices.json`（版本号 + name→时间戳，0600，原子 rename），不改策略文件。重启 dash 后仍保留；删除设备时一并 forget。

## 与 cred-broker capability 的边界

注册码是**设备 enrollment 凭据**：一次性、短 TTL、只用于换取该设备长期 token 并完成挂载。lane 的临时凭据仍由 cred-broker 按 lane 发放，两者不共用格式、不互相兑换；注册码不会进入 lane 凭据链，也不会被 dash 用作调用执行端的凭据。

## 部署同步清单（本次不执行）

1. **仓库模板**：`deploy/watchdog/canonical/code.stickland.top`、`deploy/watchdog/config-guard.sh`、`deploy/nginx/dash.conf`（已改）。
2. **宿主黄金副本**：把 canonical 同步到 `/opt/canonical/code.stickland.top`；先更新黄金副本，再更新 `/etc/nginx/sites-available|enabled/...`。顺序反了会被 config-guard 按旧黄金副本回滚。
3. **nginx**：`nginx -t` 后 reload；确认 80/1443 均有通用 register 正则和 `/api/device/enroll`，且没有 `listen 443 ssl`。
4. **relay**：更新 bridge-relay 镜像/容器后重建，确保 relay 二进制包含 `TokenSourceFor` 与动态注册前缀。容器重建会短暂断开现有隧道；执行端会自动重连。
5. **dash**：重启 dash，新增默认参数已内置（`-enroll-store`、`-enroll-token-dir`、`-device-state`、`-executor-policy-dir` 等）；如自定义路径，确认 dash 与 relay 的 token/策略目录一致。token 目录必须 0700、文件 0600。
6. **数据**：确保 `~/.config/bridge`（或 `BRIDGE_CONFIG_DIR`）与策略目录对 dash 可写；relay 对策略目录只读即可。`devices.json` 在首次隐藏/删除时创建（0600）；已有宽权限会被收紧。
7. **网络/防火墙**：设备只需访问站点 80/443；不要直接暴露 18880/8765。
8. **回滚**：恢复旧 relay 镜像后，设备 token 仍有效但新 provider 的 relay 别名可能 404；删除新设备并重新 onboard 即可。UI/注册码不影响旧 CLI onboard。

## 回测记录（本分支）

- 基线 worktree：`/work/bridge-baseline-enroll-20261214`（beta `c7bb34d`）。
- 全量（基线与本分支同一口径，串行化消除时序竞争）：`go test -p 1 -parallel 1 -count=1 ./...` **PASS**；`go vet` 相关包无输出。
- 测试函数计数（`go test -json`，含子测试）：基线 `c7bb34d` 2323 → 本分支 2331（+8），新增失败 0。
  - 新增：`internal/enroll` 3 个（哈希/单次/拒绝、参数注入、限速）、`internal/dash` 3 个（生成→兑换→策略/token/回填→模拟 serve 注册→隐藏持久化→删除→审计、拒绝矩阵/同名冲突、兑换绕过 admin 鉴权边界）、`internal/relay` 2 个（按名 token、动态 provider 别名）。
  - 注：不限制包内并行（`-parallel` 默认）时，既有 `internal/server` 的 `TestRunRecordsTombstoneOnExit`/`TestOrphanScanSkipsFrozenSession`/`TestOrphanScanMaxKillsTruncates` 和 `internal/relay` 的 `TestFenceRejectLogConcurrentNoLostCount` 会在机器负载下偶发时序失败；对应包单独跑及上面的 `-parallel 1` 全量均通过，与本次改动无关。
- `test/watchdog_regress.sh`：11/11 PASS。
- `test/sec_hardening_regress.sh`：23/23 PASS。
- 前端：提取 `internal/dash/page.go` 两个 `<script>` 块做 `node --check`，均通过。
- 手工验证：当前二进制启动临时 dash，`GET /` 200；生成注册码返回 3 个平台命令（Docker 命令含 `BRIDGE_ENROLL_IN_CONTAINER=1`）→ 兑换返回 token/策略 → 策略与 token 文件权限 0600 → 二次兑换 409 `already_enrolled` → 用落盘 token 起按名 relay 模拟 serve 注册成功 → 隐藏写入 `devices.json` → 删除后策略/token/backends 清理、卡片状态 `deleted`、隐藏记录清除；自动化里还覆盖了删除后同名新码重新兑换。

## 未做/边界

- 不合并 beta/main，不部署生产，不修改真实 token 或生产 nginx。
- 静态 `-backend` 列表仍必须共享 token；这是“无法按名查策略”时的明确限制。
- `provider=prized` 保留给 18883 租约组，注册码界面会拒绝。
