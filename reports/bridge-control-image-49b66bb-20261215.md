# bridge-control 镜像未发布调查 2026-12-15

- Lane：`bridge-control-image-1146`
- 调查分支：`investigate/bridge-control-image-49b66bb-20261215`
- 基线：`main` = `49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`；`beta` = `9cb310473c41b60102b9423924cde16ff4ac36e3`（`ls-remote` 实测；未合入 main/beta）
- 修复分支：`fix/bridge-control-image-build-20261215` @ `2cd80f9d696f627d9841264b5c88af9d59705746`（仅 `.cnb.yml`，已推、未合入）
- 边界声明：未部署、未重启任何容器、未合 main/beta、未删分支、未改 CNB 控制台、未读取/回显任何凭据值；GHCR 状态均用匿名 registry API 只读查询；未做本地镜像构建。

## 1. 结论（先行）

- **不是**“矩阵/路径过滤/Dockerfile 漏了 control”：仓库内 CNB、GitHub Actions、Dockerfile、Makefile 都有 control 目标，且 49b66bb 的变更命中 `ifModify`，relay/executor 已用同一 `SHORT7=49b66bb` 发布，证明 main push 流水线确实跑了。
- **根因判定（高置信度，受无 CNB 构建日志限制）**：control 是 CNB main push 循环里唯一带 `--cache-to` 的目标，且该 registry cache 指向独立包 `ghcr.io/stickland1101/bridge:buildcache`。该 `bridge` 包匿名访问返回 `401 UNAUTHORIZED`（私有/未授权，无法匿名确认内容），而三个镜像包均公开且各自已有 `buildcache` tag，尤其 `ghcr.io/stickland1101/bridge-control:buildcache` 匿名读取 HTTP 200。control 在 buildx 的 registry cache 导出阶段因该缓存包权限/可用性失败（或该步超时/中断），且未完成镜像导出，因此 GHCR 只剩 relay/executor 的 `sha-49b66bb`，control 为 404、`latest` 停在 `sha-2f7a154`。
- **旁证与限制**：同一 `.cnb.yml` 与 Dockerfile 在 `2f7a154`（01:49:35Z）曾成功产出 control，说明 49b66bb 并非源码/Dockerfile 回归，更像是 01:49→03:21 之间缓存包权限/可用性或 runner 状态发生变化；精确失败行仍须 CNB 控制台日志确认（见 §6）。不排除 runner 在 executor 后被杀/取消或 control 阶段外部网络失败，但 control 与 relay/executor 的唯一配置差异就是写缓存到 `bridge:buildcache`。
- **最小修复（branch-only）**：把 `.cnb.yml` 中 5 处共享 registry cache 引用统一改为已公开可读且 GHCR_PAT 已实际可写的 `ghcr.io/stickland1101/bridge-control:buildcache`，消除对独立 `bridge:buildcache` 包的依赖，同时修复匿名 PR 流水线的 `--cache-from`。

## 2. 三镜像 GHCR manifest 复核（2026-12-15T04:09:14Z，匿名只读）

| 镜像 | tag | HTTP | OCI index digest | amd64 digest | created (UTC) | version label |
| --- | --- | --- | --- | --- | --- | --- |
| `bridge-relay` | `sha-49b66bb` | 200 | `sha256:876faed771341c2b5f6ab96aad4aac23bd7bce13708149512eab397fce470864` | `sha256:7a2e88b56cf4d47c7651165dcf61bf785c2bfa85c025b2e8b92153da33e8a823` | `2026-12-15T03:19:07.892622526Z` | `49b66bb` |
| `bridge-relay` | `latest` | 200 | 同上（同 digest） | 同上 | 同上 | 同上 |
| `bridge-executor` | `sha-49b66bb` | 200 | `sha256:8b5bb49b218214e4a6faba72363eab23da52823f4b4807da6f51ed71d839bab6` | `sha256:017dc8854204ab14b9f4fa697ee393816089533f0006b282af8815ec611a8af1` | `2026-12-15T03:21:03.625948253Z` | `49b66bb` |
| `bridge-executor` | `latest` | 200 | 同上（同 digest） | 同上 | 同上 | 同上 |
| `bridge-control` | `sha-49b66bb` | **404** | —（`MANIFEST_UNKNOWN`） | — | — | — |
| `bridge-control` | `latest` | 200 | `sha256:f6a0873f69712f07d2f3a84a02a3c0d61d14cca1f1348a4420ccc6e8b56fb96e` | `sha256:d9c9b946ccbfd747939297002e6fcc2c677bc12a0c2dc00fa9ddfc152405f7d7` | `2026-12-15T01:49:35.386210535Z` | `2f7a154` |

补充：三次复核（03:55/04:07/04:09）control `sha-49b66bb` 均 404；04:07 时 `latest` 仍为 `sha-2f7a154` 同一 digest。镜像 tag 列表无裸 `49b66bb`（GHA 格式），只有 `sha-49b66bb`（CNB 格式），与“本次由 CNB 发布”一致（GHA 见 §3）。

缓存包只读探针（同一时刻）：

| 包 | `token?scope=repository:stickland1101/<pkg>:pull` | `manifests/buildcache` |
| --- | --- | --- |
| `ghcr.io/stickland1101/bridge` | **401 UNAUTHORIZED** | 无法匿名读取 |
| `ghcr.io/stickland1101/bridge-control` | 200 | 200，digest `sha256:68e5c4367cc5bb0cd4e6d0b7e05590056e1d982c0bf73344e0e1dc46f63b2688` |
| `ghcr.io/stickland1101/bridge-relay` | 200 | 200（`buildcache` tag 存在） |
| `ghcr.io/stickland1101/bridge-executor` | 200 | 200（`buildcache` tag 存在） |
| 对照不存在包 `bridge-nonexistent-xyz` | 403 DENIED | — |

## 3. 构建配置证据（文件 + 行）

### 3.1 `.cnb.yml`（49b66bb 基线）

- `19-92`：`main.push` 的 `docker-images-main-push`。
- `30-36`：`ifModify` = `deploy/**`、`cmd/**`、`internal/**`、`go.mod`、`go.sum`、`.cnb.yml`。`2f7a154..49b66bb` 变更含 `internal/**`，故 main push 会触发；relay/executor 已产出也实证触发成功。
- `41-47`：lock key `docker-${CNB_EVENT}-${CNB_BRANCH}`，`cancel-in-progress: true`；同分支 main push 若重叠可取消前序，但当前 main 头仍为 49b66bb，未见后续 main 头。
- `52`：`set -eu`；`56`：`docker login ghcr.io`。
- `57-88`：循环 `for target in relay executor control`；每个 target 独立 `if docker buildx build ...; then ... else FAILED_TARGETS=...; fi`，单个失败不会跳过后续 target；`89-91` 汇总失败后 `exit 1`。
- `63-66`：**唯一 control 专属差异**：`case "$target" in control) CACHE_TO="--cache-to type=registry,ref=ghcr.io/stickland1101/bridge:buildcache,mode=max" ;; esac`。
- `72-82`：全部 target 用 `--cache-from "type=registry,ref=ghcr.io/stickland1101/bridge:buildcache"`、`--target "$target"`、`--tag ${IMAGE}:latest`、`--tag ${IMAGE}:sha-${SHORT7}`、`--push`。
- `143-200`：PR build-only 同样 `for target in relay executor control`，`172-189` 不登录、不 push，但 `--cache-from` 仍读私有/受限的 `bridge:buildcache`。
- `224-278`：`v*` tag_push 同样三 target + 同缓存 ref；`252-265` 再次出现 control 专属 `--cache-to bridge:buildcache`。

### 3.2 `.github/workflows/docker.yml`（49b66bb 基线）

- `24-36`：push 到 `main` 和 `v*` tag；PR 才带 paths 过滤。main push 无路径过滤。
- `38-44`：`permissions: contents: read / packages: write`；concurrency `docker-${{ github.ref }}`、`cancel-in-progress: true`。
- `46-53`：matrix `target: [relay, executor, lane, control]`，`fail-fast: false`，明确包含 control（lane 也构建）。
- `67-75`：metadata tags：`latest`（default branch）+ `type=sha,prefix=,format=short`（裸 7 位 SHA，非 `sha-` 前缀）+ semver。
- `88-101`：`push: ${{ event != pull_request && target != 'lane' }}`，cache 用 `type=gha`（不依赖 GHCR cache 包）。
- 本次 GHCR tag 列表没有裸 `49b66bb`，且匿名 `api.github.com/repos/stickland1101/bridge/actions/runs` 因私有仓库 404；结合前序 `reports/bridge-control-ghcr-retrigger-20261210.md` 记录的近期 main 头 `total_count: 0` / runner 秒失败，本次实际发布路径是 CNB，不是 GHA。

### 3.3 `deploy/docker/Dockerfile`（49b66bb 基线）

- `4-8`：注释列 targets `relay executor a2a-server control lane`。
- `23-69`：`build` 阶段统一编译 `/out/bridge`、`a2a-server`、`cred-lease`、`cred-git-helper`、`cred-key`、`cred-broker`、`acp-remote`（VERSION 注入仅给 `bridge`）。
- `72-94` relay、`97-219` executor、`228-237` lane、`248-271` a2a-server、`293-374` control 全部存在。
- `305-325`：control COPY `bridge`/`a2a-server`/`cred-key`/`cred-broker`/`cred-lease`/`acp-remote`；`334` COPY executor 的 `/opt/bridge/acp-bun`。
- `353-370`：control 构建期冒烟：`test -x` + `cred-key/cred-broker/cred-lease/acp-remote --help`。静态检查未发现 COPY 源缺失；`deploy/test_dockerfile_control_cred_image.py` 8 tests OK、`deploy/test_dockerfile_install.py` 2 tests OK。
- `2f7a154..49b66bb` diff 仅 12 个文件（`internal/agents/{config,config_test,driver_codex}.go`、`internal/config/{config,config_test}.go`、`cmd/acp-remote/cred_canary_empty_grants_test.go`、`internal/credgate/canary_gate_test.go`、`internal/relay/{fencing,relay,relay_fence_noise_test}.go`、`reports/relay-fence-noise-20261215.md`、`scripts/cred-canary-gate.sh`），未触 Dockerfile、工作流、`.cnb.yml`；不会只破坏 control 阶段构建（relay/executor 已用同一 build 阶段成功）。

### 3.4 对照历史

- `reports/bridge-control-ghcr-retrigger-20261210.md`：038d515 时旧 `.cnb.yml` 用 `set -eu`，relay 成功后 executor 失败即中止，control 未构建，属 relay-only partial publish。
- 之后 `7a8f6c1`（12-11）改为“单 target 失败继续跑其余、汇总后失败”。本次 49b66bb 已表现为 relay+executor 双成功、仅 control 缺失，说明循环容错生效，卡点收敛到 control 自身的构建/推送（control 唯一专属配置即 `--cache-to bridge:buildcache`）或 control 阶段被中断。

## 4. 根因判定细化

1. **静态配置无缺失**：CNB/GHA 矩阵与路径过滤、Dockerfile target 均含 control；49b66bb 的 `internal/**` 改动命中 `ifModify`；relay/executor 同 SHA 产物证明流水线执行。
2. **control 独有的外部依赖异常**：control 独有 `--cache-to` 写 `ghcr.io/stickland1101/bridge:buildcache`。该包匿名 401（私有/受限），不同于其它镜像包公开 200；`bridge-control:buildcache` 已存在且匿名 200。若 buildx 的 registry cache 导出失败或无法完成镜像导出，即导致 control 无 manifest。
3. **为何 2f7a154 曾成功**：2f7a154（01:39 提交，01:49 推送 control）使用完全相同的 `.cnb.yml` 缓存 ref 与 Dockerfile 成功；说明该缓存包在 01:49 时可写/可用，之后到 03:21 之间发生了权限、凭据 scope、包状态或 runner 侧变化（仓库内无法看到 CNB secret/控制台状态）。因此本报告把“control 构建/推送阶段失败”列为确定事实，把“失败直接原因 = `bridge:buildcache` 缓存导出”列为高置信度但需 CNB 日志最终坐实；若日志显示是 runner 被杀/取消或外部网络，应同时在 CNB 控制台重跑/调 runner。
4. 已排除：control 不在 matrix、`ifModify` 漏 `internal/**`、Dockerfile 缺 control target、本次源码变更破坏 control 专属冒烟（静态测试通过且同 build 阶段被 relay/executor 使用）。

## 5. 最小修复与静态验证

- 分支：`fix/bridge-control-image-build-20261215`
- 提交：`2cd80f9d696f627d9841264b5c88af9d59705746`（仅改 `.cnb.yml`，基于 `49b66bb`，未合入）
- 改动：5 处 `ghcr.io/stickland1101/bridge:buildcache` → `ghcr.io/stickland1101/bridge-control:buildcache`（main push `--cache-from`/control `--cache-to`、PR `--cache-from`、v* tag push `--cache-from`/control `--cache-to`），并更新相邻注释。
- 选择理由：`bridge-control` 是既有公开包（匿名 token/manifest 200），且 GHCR_PAT 在同循环已用它推送 control 镜像，写权限随 control `--push` 已被依赖；同时 PR 无需登录即可读该公共 cache。缓存 tag 固定为 `:buildcache`，不覆盖 `latest`/`sha-*`。
- 静态验证（在修复分支执行）：
  - YAML 解析 + 断言：无旧 `bridge:buildcache` 引用；恰好 5 处 `bridge-control:buildcache`；main push targets 为 `relay,executor,control`；`ifModify` 含 `internal/**`。
  - 全部 27 段 shell script `bash -n` 通过。
  - `python3 deploy/test_dockerfile_control_cred_image.py` → 8 tests OK；`python3 deploy/test_dockerfile_install.py` → 2 tests OK。
  - 假 docker 模拟 main push 脚本：三 target 均被调用；control 失败时前序成功、循环仍记录 `FAILED_TARGETS` 并最终 rc=1；control 参数含新 `--cache-to type=registry,ref=ghcr.io/stickland1101/bridge-control:buildcache,mode=max`，relay/executor 无 `--cache-to`。
- 推送核实：`ls-remote` 返回
  `2cd80f9d696f627d9841264b5c88af9d59705746 refs/heads/fix/bridge-control-image-build-20261215`（rc=0），main/beta 未改变。

## 6. 需人工/CNB 控制台操作清单（lane 未执行）

1. 查 CNB 控制台 `bridge` 仓库 main@`49b66bb` 的 `docker-images-main-push` 构建日志，定位脚本 `docker buildx build --target control` 段落（`.cnb.yml:72-82`）失败尾部；重点确认是否 `ghcr.io/stickland1101/bridge:buildcache` 401/403/denied、cache export timeout、runner cancel 或外部网络失败。
2. 核对 CNB secrets 中 `GHCR_PAT` 对 `ghcr.io/stickland1101/bridge` 与 `bridge-control` 的权限；若确认为 `bridge` 包权限/存在性问题，现有修复分支已解除该依赖，无需改平台凭据。
3. 评审并合入 `fix/bridge-control-image-build-20261215`（`2cd80f9…`）到 main 后，由 CNB 对**新 main 头**重跑 main push。该分支仅比 49b66bb 多 `.cnb.yml` 一行级缓存 ref 改动，代码树与 49b66bb 等价；随后核对 `bridge-control:sha-<新头短 SHA>`、`bridge-control:latest` 与 relay/executor 同轮产物 digest，并确认 `bridge-control` latest 的 version label 已离开 `2f7a154`。
4. 若 CNB 日志证明是 runner 取消/超时而非缓存包，除上述缓存修复外还应在 CNB 控制台检查 lock/runner 并重跑流水线；仓库内无法读取 CNB 构建日志。
5. 镜像齐备后按既有部署车道部署 control/relay/executor（本 lane 不部署、不重启、不改生产容器）。

## 7. 交付物速查

- 调查分支：`investigate/bridge-control-image-49b66bb-20261215`（本报告）
- 修复分支头：`fix/bridge-control-image-build-20261215` = `2cd80f9d696f627d9841264b5c88af9d59705746`
- 三镜像复核：relay/executor `sha-49b66bb` 与 latest 同 digest 200；control `sha-49b66bb` 404、latest=`sha-2f7a154` 200
- 根因：control 专属 registry cache-to 指向不可匿名读/权限受限的 `ghcr.io/stickland1101/bridge:buildcache`，control 构建/推送阶段失败或中断；精确日志尾部待 CNB 控制台核实

BRIDGE-CONTROL-IMAGE-1146-DONE
