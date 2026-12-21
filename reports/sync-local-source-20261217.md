# workspace sync 本地源修复 + 派发全链预检 — 2026-12-17

- Lane/分支：`fix/sync-local-source-20261217`
- Marker：`SYNC-LOCAL-SOURCE-DONE`
- 基线：`main` @ `19cf82c84d5b242940a3f75e0b2d36cf53cc85c0`（已 `ls-remote` 核对）
- 修复提交：`513d489`（`cmd/acp-remote/main.go` 修复，`cmd/acp-remote/workspace_local_source_test.go` 回归）
- 隔离工作区：`/tmp/lane-synclocal-16393/bridge`（会话迁移后从已推送分支恢复；未改共享 `/work/bridge`）
- 状态：**只推分支；未合 main、未部署、未重启、未改生产配置**

## Gate0

- `hostname` = `dac188da4bb3`（非 `hcss-ecs-47d5`）；`/work` 存在
- `df -h /work`：overlay 108G，可用 106G（≥20G）
- 克隆沿用原 `HOME` credential helper（`!cred-git-helper`），未匿名访问 GitHub，
  未读取/回显 token；配置 `url.https://code.stickland.top/...insteadOf` 后拉取分支。
  （会话迁移前原始隔离目录已随旧容器消失；分支推送后在新隔离目录恢复。）

## 死因与修复

现网 canary 5787（trace `2b2e477c`，backend `colab` -> 最终 `colab-i`，5 次同因）：
`sync_failed: archive: 扫描工作区 /work/bridge: stat /work/bridge: no such file or directory`。

时序：codeg 进程参数 `-cwd /tmp -sync-max-mb 0 -backend colab ...` → repo-binding
修好后 `session/new.params.cwd=/work/bridge`（执行端租约拼写）→ 预同步入口因
`-cwd /tmp` 被 unsafe-root 跳过 → 但 checkout 就绪门把 session cwd `/work/bridge`
同时当成本地修复源与远端目标；`repairCheckout` 直接对控制面 `/work/bridge`
`BuildWorkspaceManifest`/push，控制面本地源实际是 `/home/collin/bridge` →
`stat /work/bridge: ENOENT`，并被上层归类 `sync_failed` 反复换端重试。

最小修复（选择 skip 非权威源，不用控制面镜像盲推覆盖租约）：

1. `resolveWorkspaceSyncSource`（`cmd/acp-remote/main.go:479`）复用既有
   `pathrewrite` reverse / forward（同一 `path_map`）：`/work/bridge` 反向映射为
   `/home/collin/bridge` 仅用于诊断日志；标记 `DeclaredRemote=true`，明确它是
   租约拼写而非本地权威源。
2. `workspaceSyncSourceSkipReason`（`:514`）对远端拼写、本地源缺失/不可读/非目录、
   unsafe-root 返回结构化原因；`logWorkspaceSyncSkip` 打
   `WORKSPACE-SYNC-SKIP stage=... reason=... local=... remote=... declared_remote=...`。
3. `pushWorkspaceNowFrom`（`:3214`）入口再次防御：local 缺失/非目录/unsafe-root
   直接 skip 返回 nil；不会调用远端 PushDirStream，更不会把控制面镜像推过去。
4. checkout 门 `checkoutGateTargets`（`:3429`）返回解析后的 source；
   `repairCheckout`（`:3476`）在本地源不可用时返回 `skipped=true`，
   `ensureCheckoutReady`（`:3500`）记 `DISPATCH-CHECKOUT-ALLOW-SKIP` 并放行，
   不隔离健康租约、不杀 spawn；正常本地源仍沿用探测/修复/隔离逻辑。
5. 预同步 `maybePushWorkspace`（`:3154`）和显式 `pushWorkspaceNow`（`:3202`）同样
   解析 source 并跳过不可用源；`migrate.go` 迁移路径未改。

租约 checkout 归属：执行端 provisioning / credential clone 那一跳拥有 `/work/bridge`
（`.git` 与工作树）；控制面 `/home/collin/bridge` 只是镜像/控制面副本，当
session cwd 已是执行端拼写时没有权威性。归档本身硬排除 `.git`（`SkipDirs`），
但跳过策略保证不会用陈旧/partial 控制面镜像覆盖租约工作树或重写 manifest。
Gate0 环境观察到的 `/home/collin/bridge` 仅是指向 `/work/bridge` 且只有 `.pi`
的链接/占位，也说明不能把它当完整 checkout 推送。

## sync 语义与 `-sync-max-mb 0` 结论

- `-sync` 默认 `push-if-manifest-mismatch`；`-sync-if-missing` 默认 true。
  `maybePushWorkspace` 在 `runTargets` 内、checkout 门和 capability 签发前执行；
  默认仅当远端缺失/为空或 manifest 与本地不一致才推；`-sync push` 强制推；
  `-sync none` 不推（但 checkout 修复门仍按需重推）。
- 推送内容是本地目录经 `archive.TarGz` 流式打包并上传到 `remoteCwd`；固定排除
  `.git`、`node_modules`、缓存/构建目录、`.dev.vars/.secrets`、systemd-private 等
  （`SkipDirs` + `.gitignore`）；manifest 随后写回并回读校验。
- `-sync-max-mb` 默认 64；**`0` = 不限大小上限，不是禁用同步**：
  `pushWorkspaceNowFrom` 只在 `syncMaxMB > 0` 时比较并令 `max=bytes`；
  `0` 时 `max=0` 传入 `PushDirStream`，客户端 `maxBytes<=0` 关闭压缩包大小限制，
  manifest 不一致仍会推。`migrate.go:forcePushWorkspace` 同样只在 `>0` 时限制。
  现网 `-sync-max-mb 0` 不是未推送原因；真正死点是错误地把 `/work/bridge` 当本地源。
- 控制面本地 `bridge` 体量/partial-clone 风险：无法从执行端可靠确认生产控制面
  完整 checkout 大小/新旧；本环境观察只含 `.pi`，且路径镜像可能陈旧。因此按
  约束不推；若未来确认某本地路径才是权威源，才应在推送前要求完整 clone、
  排除/上限保护，并配合 5784 的 over-limit 降级；本次 skip 方案不依赖 5784。

## 派发全链预检（session/new -> sync -> capability -> adapter -> cred -> insteadOf -> checkout）

| 跳 | 位置 | 假设 | `-cwd /tmp` + session cwd `/work/bridge` |
|---|---|---|---|
| 1 pre-sync | `main.go:3154` `maybePushWorkspace`；`:3214` push | 同步源应是控制面权威本地目录；`/tmp` 不是工作区；manifest mismatch 才推 | `-cwd /tmp` 仍 unsafe-root skip；不会把 `/work/bridge` 当本地源。若 `localCwd` 本身配成远端拼写，reverse 标记非权威后 skip。 |
| 2 capability 签发 | `cred_dispatch.go:561` `issueDispatchCredentialHandle`；`:488` spec；`cred_repo_binding.go:95` `selectDispatchRepo` | 多仓必须由 session cwd git origin 或精确 folder map 绑定；未知仓拒绝，不回退 declaration；capability-only 还要 health CredHelper/CredLease/版本 | session `/work/bridge` 需命中 folder map（模板同时列 `/home/collin/...` 与 `/work/...`）；命中则签发精确 repo，`-cwd /tmp` 不干扰。若部署只配控制面拼写会明确 `capability_unavailable`（配置风险，见下）。 |
| 3 adapter 启动前 checkout 门 | `main.go:3429/3476/3500` `checkoutGateTargets/repairCheckout/ensureCheckoutReady` | 探针目标为远端 checkout；只有确认损坏才隔离；修复只能从权威本地源推 | 探针 `/work/bridge`；旧代码把 `/work/bridge` 当本地源导致 `stat ENOENT`。修复后按 reverse 映射诊断并判非权威，skip 修复、不隔离、返回 nil，允许 adapter 继续启动。 |
| 4 凭证注入 / adapter argv | `main.go:4238` `envPairsForSessionTmp`；`:4194` `buildArgv`；`cred_dispatch.go:561` | 敏感 env 写远端 0600 `/tmp/.acp-env/acp-<trace>.env`，argv 用 `/bin/sh -c` source 后 exec adapter，不经 argv 泄漏；adapter 启动后清理 env 文件 | 不依赖本地 cwd；`-cwd /tmp` 与 session `/work/bridge` 不破坏该跳。 |
| 5 `insteadOf` / helper | `cred_refresh.go:177` `refreshLaneForDispatch`；`internal/credtools/githelper.go:252` `InstallBrokerRemoteRewrite` | 租约凭据面安装 `cred-git-helper` 与 broker URL 的 `insteadOf https://github.com/`；capability-only 要求健康面/版本匹配 | 在租约侧/远程执行，不依赖控制面 `-cwd /tmp` 或 session 路径；session `/work/bridge` 的 checkout 由租约 cred clone 填充。 |
| 6 checkout 归属 / 迁移 | `main.go:3500`；`migrate.go:1179` `forcePushWorkspace` | 全新远端 cwd 由 provisioning/cred clone/空工作区允许策略处理；迁移需显式清理再推 | `/work/bridge` 属于租约 checkout，由 provisioning/cred clone 负责；同因不重复重试。迁移分支仍用 `cfg.localCwd`（生产 `/tmp` 会按既有 unsafe-root 跳过，未被本次改坏）。 |

旧形态检查：
- **空 session cwd**：多仓 `dispatchCwdGate`（`dispatch_cwd_gate.go:73/150`）本地应答
  initialize 等 `session/new` 送 cwd；超时仍显式拒绝签发，不猜仓/不回退 declaration。
  空 cwd 时 checkout 门回退 `cfg.localCwd=/tmp`，unsafe-root skip（既有测试覆盖）。
- **单仓声明 / pinned**：`selectDispatchRepo` 保留 declaration fallback/token map
  选择；sync 仍先解析本地源，远端拼写不因单仓而盲推。
- **同名路径**：`resolveWorkspaceSyncSource` 仅通过现有 `path_map` reverse 判定远端
  拼写；若部署没有 `/home/collin -> /work` 映射且控制面恰好也存在同名
  `/work/bridge`，会被当本地路径（架构前提需保持 path_map）。当前 `workspace_info`
  已报 `path_map /home/collin -> /work`。
- **`file:line`**：见上表；相关测试 `cmd/acp-remote/workspace_local_source_test.go:21/42/65/116/148`。

## 测试

已通过（`fix/sync-local-source-20261217` `513d489`）：

- `go test ./cmd/acp-remote -count=1`：PASS（80.359s，含全部既有 + 新回归）
- `go test ./cmd/acp-remote -run 'TestResolveWorkspaceSyncSource|TestMaybePushWorkspaceSkipsMissing|TestSpawnShape|TestCheckoutGateSkipsMissing|TestSyncMaxMBZero' -count=1`：PASS
- `go test ./internal/archive ./internal/pathrewrite ./internal/sched ./internal/client ./internal/credtools -count=1`：全部 PASS

新增回归覆盖：
- 现网形态 `-cwd /tmp` + session cwd `/work/bridge` + 陈旧控制面镜像 + 远端损坏探针：
  pre-sync/checkout 均不 push、不 stat 本地 `/work/bridge`、不 quarantine、不 fail spawn；
  探针仍指向 `/work/bridge`。
- 本地源缺失：skip+结构化日志、不触发远端 Stat/Push/exec。
- reverse 映射核对 `/work/bridge -> <control>/bridge` 且 reason=`remote-spelled-non-authoritative`。
- `-sync-max-mb 0` 解析保持 0，manifest 不一致仍推送，锁定 0=不限/不禁用语义。
- 未做大重构的说明：现有 `dispatch_cwd_gate_test.go` 已有 fake broker/lease/adapter
  的 initialize -> session/new -> capability -> adapter 启动集成测试；新增回归走同一
  runner 的 sync/checkout/cred 边界，未复制整套 broker 集成夹具。

## 与 5784（`fix/acp-sync-limit-20261217@94cdcfb`）关系

- 已检查该分支：单提交 `94cdcfb`，9 文件 +528/-67，基线 `3ffb0a7`（早于 main
  合并 #24），新增 `defaultSyncMaxMB=512`、over-limit 降级/诊断及 archive/client/tasklog。
- 重叠面：`cmd/acp-remote/main.go` 的同步判定/限制错误路径（`maybePushWorkspace`、
  push 限制）、`workspace_manifest_test.go`/新增 `workspace_sync_limit_test.go`、
  `internal/archive/tar.go`、`internal/client/client.go`。
- 本次不合并 5784：本修复选择「远端拼写/缺失源 skip」，无需 over-limit 降级即可
  阻止 5787。建议合并顺序：先合本分支（已在 main #24 后），再 rebase 5784 到
  更新后的 main，解决 `cmd/acp-remote/main.go` 同一函数区冲突并让降级逻辑复用
  解析后的 `src.Local/src.Remote` 入口；5784 保持独立审阅/验证。

## 部署同步清单

- 必需：部署本分支构建的 `acp-remote` 二进制；无需改 codeg spawn 参数
  （`-cwd /tmp -sync-max-mb 0 ...` 可保持不变）。
- 配置核对：`BRIDGE_CRED_FOLDER_REPO_MAP` 必须覆盖实际 `session/new.params.cwd`
  拼写（模板已列 `/home/collin/{bridge,...}` 与 `/work/{bridge,...}` 两组）；
  若生产只配一组且 session 送 `/work/<repo>`，会按硬约束拒绝签发。
- 无需改：codeg agent spec、`codeg_sessions.py`、control-plane sync 配置。
- 部署后验证：新派发 folder74（bridge）确认日志有
  `WORKSPACE-SYNC-SKIP ... remote-spelled-non-authoritative` 或
  `DISPATCH-CHECKOUT-ALLOW-SKIP`，且不再出现 `sync_failed stat /work/bridge`；
  租约 `/work/bridge` 工作树/`.git` 未被控制面镜像覆盖；`capability_only` 仍签发精确仓。
- 恢复提醒：本次会话迁移导致原 `/tmp` 隔离目录消失，分支已从远端恢复；无数据丢失。

## 新问题 / 风险

- 部署配置若只写控制面拼写 folder map，session 为 `/work/...` 时 repo-binding 仍会
  明确拒绝（非本次 sync 回归）；建议部署前核对实际 env（模板已双拼写）。
- 未确认生产控制面 `/home/collin/bridge` 实际体量/完整度（本容器观察仅占位），
  但当前方案不依赖其作为权威源；若未来改变策略需先做完整性与大目录降级。
- 本次最终 `lane_notify` 在 pi 会话工具集/执行端无 `codeg-mcp` 可执行文件或
  `lane_notify` 工具，无法调用；已推送分支并落盘本结算文件，待控制面用
  `SYNC-LOCAL-SOURCE-DONE` 标记收取。
