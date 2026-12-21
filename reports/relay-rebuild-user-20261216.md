# relay 重建 user 1000:1000 持久化 + executors 不可读 fail-loud

Lane: `lane-relayuser0900`
Branch: `fix/relay-rebuild-user-20261216`
Marker: `RELAY-REBUILD-USER-0900-DONE`
Baseline: `beta` @ `f8607c239a766ecbda765b0547366aa4c2efb828`
（克隆时 beta 已从任务书写入的 `86a7669d` 前进到 `f8607c2`；两提交间只新增
`reports/merge-bridge-beta4-0900-20261216.md`，本任务涉及的 10 个文件未变。
推送代码时 beta 仍为 `f8607c2`。）

## 结论

已把「relay 必须以宿主 `collin` 的 uid/gid 1000:1000 运行」固化到镜像默认、
compose 与部署脚本，并把 `executors` 策略目录不可读从「静默降级为单后端」改成
启动/健康检查 fail-loud。只改代码、测试与部署文件，未重建或重启任何生产容器。

2026-12-16 事故链路为：镜像 relay 阶段默认 `USER bridge`（uid 10001）→ 宿主
`~/.config/bridge/executors` 为 `0700 collin:collin` → 入口里的
`grep -rq ... 2>/dev/null` 把权限错误吞掉 → 不进入 `executor relay -all` 合并
模式 → 退化为单后端，18881/19002-19005 派发全灭。本次修复同时堵住镜像默认
uid、部署参数遗漏和入口静默降级三个入口。

## 变更

| 文件 | 变更 |
|---|---|
| `deploy/docker/Dockerfile` | relay 阶段改为 `addgroup -g 1000 collin` / `adduser -D -u 1000 ... collin`，`ENV HOME=/home/bridge`，`USER 1000:1000`；executor/lane/a2a-server 的 10001 与 control 的 collin 不变。 |
| `deploy/docker/compose.relay.yml` | 显式 `user: "1000:1000"`、`environment.HOME=/home/bridge`，保留 `env_file: - relay.env`；更新事故说明。 |
| `deploy/docker/compose.control.yml` | relay 服务再次显式固定 `user: "1000:1000"`（anchor 已有，冗余防回退）。 |
| `deploy/docker/entrypoint-relay.sh` | 合并探测前先验证策略目录/文件可读；目录存在但不可读、策略文件不可读、显式 `RELAY_POLICY_DIR` 缺失或非目录均直接 `die`。错误信息含 `拒绝静默降级为单后端` 与当前 `uid=`；新增 `BRIDGE_BIN` 供测试替换。 |
| `deploy/docker/healthcheck-relay.sh` | 策略目录存在但不可读、显式配置缺失/非目录时直接判不健康并输出 `policy dir unreadable ... (uid=...)`；真正缺省且不存在的目录仍视为独立单后端合法状态。 |
| `cmd/bridge/relay.go` | `-policy-dir` 启动时执行 `validatePolicyDirStartup`：`os.Stat`、必须为目录、`executor.LoadDir` 必须成功；失败 `log.Fatalf("policy-dir=%q：%v（拒绝静默降级启动）")`。运行期热加载坏文件仍保留旧后端（不中断在线服务），启动阶段不再静默。 |
| `deploy/docker/run-control-compose.sh` | 强制 `ENV_FILE=deploy/docker/control.env`（缺失 exit 2，提示从 example 复制并 chmod 600），构建/compose `up`/`ps` 全部传 `--env-file`；镜像名与版本从 env 文件读取。 |
| `deploy/docker/README.control-compose.md`、`docs/docker-deploy.md` | 记录事故、uid 约束、env-file 上线步骤与 fail-loud 行为。 |
| `cmd/bridge/relay_rebuild_deploy_test.go` | 新增回归：静态断言 compose/镜像/脚本固化；入口脚本在策略目录/文件不可读（以 nobody 65534 模拟外来 uid）时非零退出且不调用 bridge；显式缺失目录 fail-loud；可读合并策略仍 `executor relay -all`；缺省目录不存在仍允许单后端；`validatePolicyDirStartup` 拒绝坏路径。 |

## Fail-loud 判定

- 镜像/compose/脚本都没漏 `user 1000:1000` 时：relay 能读策略目录，走
  `executor relay -all`，重建无需命令行 `--user` 也能派发。
- 即使拉到旧镜像或漏掉 `--user`：只要策略目录存在但当前 uid 不可读，入口立即
  非零退出；若入口放行，healthcheck 也会失败；`cmd/bridge relay -policy-dir`
  同样在启动前 `log.Fatalf`。不会再有「进程活着但只剩单后端」的静默降级。
- 真正不存在默认策略目录的独立单后端部署保持兼容：只有显式
  `RELAY_POLICY_DIR` 设置但缺失、存在但不可读、或路径非目录才失败。

## 验证

环境无 docker/compose，未做镜像构建或 `docker compose config`；任务也明确禁止
实际重建生产容器。以下均为本地代码/静态验证。

静态检查（结果：无输出即通过；`static-ok`）：

```text
gofmt -l cmd/bridge/relay.go cmd/bridge/relay_rebuild_deploy_test.go
sh -n deploy/docker/entrypoint-relay.sh
sh -n deploy/docker/healthcheck-relay.sh
bash -n deploy/docker/run-control-compose.sh
bash -n deploy/docker/run-control-docker.sh
git diff --check
# static-ok
```

新增 fail-loud 回归测试：

```text
go test ./cmd/bridge -run 'TestRelayDeployPinsUserAndEnvFile|TestRelayDeployScriptsSyntax|TestRelayEntrypoint|TestValidatePolicyDirStartup' -count=1 -v
--- PASS: TestRelayDeployPinsUserAndEnvFile (0.00s)
--- PASS: TestRelayDeployScriptsSyntax (0.07s)
--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.10s)
    --- PASS: .../dir-permission (0.03s)
    --- PASS: .../file-permission (0.04s)
    --- PASS: .../parent-permission (0.04s)
--- PASS: TestRelayEntrypointFailsLoudWhenExplicitPolicyDirMissing (0.04s)
--- PASS: TestRelayEntrypointReadableMergedPolicyStartsAll (0.04s)
--- PASS: TestRelayEntrypointMissingDefaultPolicyDirAllowsStandalone (0.02s)
--- PASS: TestValidatePolicyDirStartupRejectsBadPaths (0.00s)
ok  	github.com/stickland1101/bridge/cmd/bridge	0.438s
```

相关包全量测试：

```text
go test ./cmd/bridge ./internal/executor ./cmd/a2a-server -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	27.438s
ok  	github.com/stickland1101/bridge/internal/executor	0.173s
ok  	github.com/stickland1101/bridge/cmd/a2a-server	0.554s
real	0m39.802s
```

代码提交与推送：

```text
git commit -m 'fix(relay): pin uid 1000 and fail loud on unreadable policy dir'
71be5bd6558e8f0a24aa2df5455b8d0d6979f853

git push origin HEAD:refs/heads/fix/relay-rebuild-user-20261216
 * [new branch]      HEAD -> fix/relay-rebuild-user-20261216

git ls-remote origin refs/heads/fix/relay-rebuild-user-20261216
71be5bd6558e8f0a24aa2df5455b8d0d6979f853	refs/heads/fix/relay-rebuild-user-20261216
```

只推任务分支，未推 beta/main，未部署、未重启、未改生产配置。

## 重建后回测口径

1. 不带 `--user` 重建 relay 镜像与 compose 服务，确认容器内 `id` 为
   `uid=1000 gid=1000`（或至少能读 `/home/bridge/.config/bridge/executors`）。
2. 确认 relay 仍以 `executor relay -all -dir ...` 启动，18881 与 19002-19005
   全部监听；派发测试会话能生成转录。
3. 故意把策略目录改成当前 uid 不可读：入口应立刻退出并打印
   `拒绝静默降级为单后端`，或 healthcheck 报 `policy dir unreadable`；不得出现
   「容器 Up 但只剩单后端」。
4. 独立单后端部署在默认策略目录不存在时仍应正常启动（本次已有回归测试）。

## 环境与基线备注

本会话在 01:33Z 左右发生一次 transport/会话迁移，隔离目录
`/tmp/lane-relayuser0900` 被清空；随后从本会话 JSONL 的写入/编辑记录恢复全部
改动，重新以当前 beta `f8607c2` 为基线应用并重跑上述测试。期间 beta 仅在
`86a7669d..f8607c2` 增加了合并报告，本任务文件无变化；无生产影响，也不是代码
回归。

## 新问题

无。

RELAY-REBUILD-USER-0900-DONE
