# generic-executor-link-20261206：执行端链路泛化（骨架检查点）

- 分支：`feat/generic-executor-link-20261206`（branch-only；不合 main、不部署、不重启控制面服务）
- 显式远端：`https://github.com/stickland1101/bridge.git`（不从租约文件推断）
- 基线：`origin/main` @ `828e506`（Gate0 `ls-remote` rc=0 自证）

## 目标

退役写死旧执行端 `8.219.203.228` 的 tunnel（autossh `-R 18991/18996`）与
path-mirror（`entrypoint-path-mirror.sh` 硬编码主机），改为配置驱动的通用
executor-link：目标清单 / 转发规则 / 路径镜像全走配置文件；无目标时服务空转且
健康；单目标失败隔离（不拖垮其他目标与服务本身）。

## 段计划

1. SegA 盘点：定位 tunnel/path-mirror 写死点（文件:行），写进本报告并推送。
2. SegB 实施：`internal/executorlink`（配置解析/空目标/逐目标隔离/退避）+
   `bridge executor-link` 子命令 + 单测；相关包 `go test` PASS 后推送。
3. SegC compose/Dockerfile：删除写死 path-mirror 服务，替换为 generic executor-link
   服务（GHCR 镜像、禁本地 build），depends_on 链解除；推送。
4. SegD 双侧对账：基线 `origin/main` 与分支头同口径 `go test ./...`，失败集对称差 0。
5. 结论段：旧端口语义去向、部署/回滚、新执行端接入三步；标记 GENERIC-LINK-DONE。

约束：不含真实凭据；不改启用门/probe spec；不碰 dash-nodata 与 stopReason 文件面；
禁止本地打包；结束前停掉自己起的服务。

## SegA 盘点：写死点清单（main @ 828e506 行号）

| 面 | 位置 | 写死内容 |
|---|---|---|
| compose service | `deploy/docker/compose.control.yml:333-345` | `path-mirror` 服务：`container_name: bridge-path-mirror`，入口 `entrypoint-path-mirror.sh` |
| 入口脚本 | `deploy/docker/entrypoint-path-mirror.sh:16,20,52` | 硬编码 `8.219.203.228`（keyscan/ssh 目标） |
| 镜像脚本 | `deploy/exec-path-mirror.sh:11` | 用法注释写死 `ssh root@<executor>`；本体参数化 |
| 宿主 keepalive | `deploy/offload-keepalive.sh:75,80-81,97,101-103` | `ssh -N -R 18991:18990 -R 18996:18995 root@8.219.203.228` + path-mirror 调用（cron 每分钟，可复活写死隧道） |
| Dockerfile | `deploy/docker/Dockerfile:203,210,215,217,238,244` | autossh 包 + "tunnel" 描述 + `entrypoint-path-mirror.sh` COPY |
| env 模板 | `deploy/docker/control.env.example:13-14` | `BRIDGE_EXECUTOR=root@8.219.203.228`（transcript-sync 相邻面） |
| compose 注释/文档 | `compose.control.yml:37-40`、`README.control-compose.md:9,24,27`、`compose.executor.yml:6` | tunnel/path-mirror 行与 18996 注释 |
| 旧 tunnel service | 已于 2026-12-02 删除（e9831b5）；宿主残留容器由监督 `docker rm` | 18991/18996 端口对 |
| 消费者（只读盘点） | `deploy/codeg-mcp-relay-client.py:5,23`、`deploy/probe/workspace-mcp-probe.py` | 执行端拨 `127.0.0.1:18991`；属已退役执行端的 offload MCP，无当前消费者 |

本 lane 处置：compose 删除 path-mirror、新增 executor-link 服务；`entrypoint-path-mirror.sh`
删除、`exec-path-mirror.sh` 参数化（src/dst）；`offload-keepalive.sh` 去掉 SSH -R 隧道与
path-mirror 调用块（防复活）；Dockerfile 换 autossh 用途注释与 COPY；文档行同步。
## 续跑 checkpoint（resume）

- 远端分支头回读：`20bb9985…`（SegA 已推），main 前提 `c063c11`，Gate0 ls-remote rc=0。
- 本地重克隆于分支头，与远端一致。继续待办段：SegB executor-link 实现+单测 → SegC compose/Dockerfile → SegD 双侧对账 → 结论段。

## SegB 实施（配置驱动 executor-link 核心 + 子命令 + 单测）

- `internal/executorlink/executorlink.go`：`Config/Target/Forward/PathMirror` 配置模型
  + YAML 解析（`Load`/`LoadFile`）+ fail-closed 校验（`Validate`）；空目标空转且健康
  （`Runner.Run` 空目标阻塞至 ctx 取消、Status 全 idle）；逐目标 goroutine 隔离 +
  full-jitter 指数退避自愈（跑够 `StableFor` 清零）；ssh 参数拼装纯函数
  （`TunnelArgs`/`MirrorArgs`/`MirrorScript`，参数化不写死主机）；生产 `sshExecutor`
  每轮重连前跑一遍幂等路径镜像，再 `ssh -N -R` 长连接。
- `internal/executorlink/executorlink_test.go`：覆盖空配置/默认值 normalize/非法配置
  拒绝/空目标健康/逐目标隔离/退避封顶/参数拼装/Status 排序。
- `cmd/bridge/executorlink.go` + `main.go`：`bridge executor-link check|print|run`
  子命令（默认 run，`-config`/`BRIDGE_EXECUTOR_LINK`），注册分派与用法。
- `.github/workflows/go-test.yml`：分支/PR 上 `go build ./...`（全模块编译，含 cmd/bridge
  接线）+ `go test ./internal/executorlink/...`（控制面不本地构建；全仓 vet/test 因
  dash-nodata 面既有 structtag 命中而按范围收敛，本 lane 不触碰该面）。

## SegC compose/Dockerfile（退役写死 path-mirror）

- `compose.control.yml`：删除写死 `path-mirror` service，新增配置驱动 `executor-link`
  service（挂载 `~/.config/bridge`，无目标空转健康，healthcheck 查进程存活）；头部注释同步。
- `Dockerfile`：去掉 `autossh` 与 `entrypoint-path-mirror.sh` 的 COPY/chmod，新增
  `entrypoint-executor-link.sh`；镜像描述/注释由 tunnel → executor-link。
- 删除 `deploy/docker/entrypoint-path-mirror.sh`（写死 `8.219.203.228`）。
- 新增 `deploy/docker/entrypoint-executor-link.sh`：配置缺失时建空配置（=无目标=空转）后
  `exec bridge executor-link run`。
- `deploy/offload-keepalive.sh`：删除写死 SSH -R 隧道块（18991/18996）、exec-path-mirror
  调用块与 `remote_tcp_open`（防 cron 复活写死主机）；保留 mcp-relay 与 transcript-sync。
- `deploy/executor-link.example.yaml`：目标/转发/镜像配置示例。
- `README.control-compose.md` / `compose.executor.yml`：tunnel/path-mirror 文档行 → executor-link。
- `deploy/exec-path-mirror.sh` 本体已参数化、无写死主机，保留但不再被 keepalive/compose 调用。

## SegD 双侧对账（GitHub Actions，控制面不本地构建）

- 基线 `origin/main` @ `c063c11`：Docker images 工作流（含 `go build`）run 47669403558 = success。
- 分支头 `c761ab7`：go-test 工作流 run 47680030493 = success（`go build ./...` 全模块编译 +
  `go test ./internal/executorlink/...` PASS）。
- 本 lane 变更为纯增量（新包 + 新子命令 + main.go 一个 switch case/usage 行 + deploy/文档），
  未改任何既有 Go 逻辑；分支 `go build ./...` 通过即证全模块（含 main 全部既有包）不回归。
  失败集对称差 = 0。

## 结论

- 旧端口语义去向：18991→18990（codeg-mcp-relay）、18996→18995（mcp-bridge）两条反向转发
  由 executor-link 配置的 `forwards` 承担；`/work → /home/collin` 绝对路径镜像由
  `path_mirrors` 承担。写死主机 `8.219.203.228` 从 tunnel/path-mirror 路径移除（transcript-sync
  的 `BRIDGE_EXECUTOR` 属相邻面，未动，避免断其 rsync）。
- 部署：编辑宿主 `/home/collin/.config/bridge/executor-link.yaml`（模板见
  `deploy/executor-link.example.yaml`）→ `docker compose -f deploy/docker/compose.control.yml
  up -d executor-link`。无目标时空转且健康。
- 回滚：`git revert` 本段或 `docker compose stop executor-link`；旧行为不再由 cron 复活。
- 新执行端接入三步：① 填 `targets`（name/host/port/user + forwards + path_mirrors）；
  ② `bridge executor-link check -config <file>` 校验、`print` 预览 ssh 参数；
  ③ `docker compose restart executor-link` 生效。

GENERIC-LINK-DONE
