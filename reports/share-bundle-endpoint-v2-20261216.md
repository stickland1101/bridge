# share-bundle 后端端点 v2 审计与缺口补齐 — 结算报告

- lane：`lane-sharebundle1303`（branch suffix `-1303`）
- marker：`SHARE-BUNDLE-V2-1303-DONE`
- 分支：`fix/share-bundle-endpoint-v2-20261216`
- 基线：`origin/beta` @ `ce5feeb9791454457924d64f5d4bec24ac3eed78`
- 隔离 worktree：`/work/bridge-sharebundle1303-uniq`
- 会话临时目录：`/tmp/lane-lane-sharebundle1303`
- 本次提交：`d14a221`（仅补后端测试缺口）+ 本报告提交
- 范围：审计既有 share-bundle 后端契约/鉴权/错误码，仅补缺口；未部署、未重启、未改控制面配置、未直推 `main`/`beta`。

## 1. Gate0 与迁移重建

Gate0 正面核验通过：

- `hostname = 4d702de0cd6e`（12 位 hex；不以主机名单独证明沙箱）。
- `/work` 存在且可写（overlay）；`df -h /work` 可用空间约 **108G**（≥20G）。
- 仓远端 `origin = https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（`stickland1101/bridge`）。
- 凭据经 capability broker（`cred-git-helper` → `/usr/local/bin/bridge cred git-helper`）提供；未匿名克隆、未记录任何凭据值。
- 开工/重建仅使用 `git clone --filter=tree:0 --single-branch --branch beta` 与本地 `ls-remote`/单分支显式 refspec 口径；未使用 `--no-filter`、`--unshallow`、`--find-object` 或批量 blob 比对。

**迁移丢失重建**：上一回合后会话迁移，宿主从 `4e400f66033b` 变为 `4d702de0cd6e`，原 `/work/bridge`、隔离 worktree 与 `/tmp/lane-lane-sharebundle1303` 全部消失（`/work` 仅剩 `.cache/.colab-lab/.executor/pi-acp-pkg.cjs`）。已按上下文重新 clone `origin/beta` 并重建隔离 worktree 与临时目录，随后完成测试与提交；未改写/覆盖他人目录。

## 2. beta 现状：等价端点已存在

`origin/beta` 已包含 share-bundle 前后端实现，且以下提交均为基线 `ce5feeb` 的祖先（已用本地对象核验）：

- `6103caa`：新增 `/api/sessions/<id>/share-bundle` 下载与 `/api/share/<id>` 元数据端点、全宽分享页与 `downloadBlob`。
- `f3afadd`：硬化错误响应（404/500 只回静态文案、不回显请求 id/内部错误）并补 401/500/文件名注入测试。
- 合入：`9d8c7388`（merge `fix/share-bundle-backend-20261216` into beta）。
- 收尾核对：远端 `beta` 在本 lane 期间已前进到 `dc272ca1`（新增合并批次未改 `internal/dash/share_bundle.go`/`page.go`；`git merge-tree --write-tree` 对当前分支与最新 beta 返回无冲突树）。

逐项审计结果（当前与前端 `page.go` 的相对路径契约一致）：

| 契约点 | 现状 |
|---|---|
| `GET api/sessions/<id>/share-bundle` | `internal/dash/share_bundle.go` 返回 `share-bundle` JSON；`Content-Type: application/json; charset=utf-8`、`Content-Disposition: attachment; filename="share-bundle-<清洗后 id>.json"`、`Cache-Control: no-store`、`X-Content-Type-Options: nosniff`；支持反代前缀与尾斜杠。 |
| `GET api/share/<id>` | 返回 `{ok, share:{session_id, filename, bundle_url, content_type, session:{...}}}`，`bundle_url` 为相对路径并 `url.PathEscape`，前端可显示会话摘要并触发下载。 |
| 前端全宽分享页 + `downloadBlob` | `page.go` 已有 `section.view.share-full#share`、`#shareBox`、`data-share` / `data-share-download`、`openShare`、`downloadShareBundle`、`downloadBlob`（`URL.createObjectURL` / `<a download>` / 1s 后 `revokeObjectURL`）与 `shareFilenameFromHeader`（支持 `filename*=` / `filename=`）。 |
| 鉴权模型 | 两个端点挂在 `Collector.Handler` 的 mux 上，完整经过外层 `proxyAuth`（TrustProxy） / `authMiddleware`（AdminStore + `-auth` 回退） / `singleAuth` 链；未授权/错误密码 401；viewer 只读角色可下载，admin 同理；未额外打开公开分享入口。 |
| 错误码 | 未授权 401（外层，无会话内容/无下载头）；会话功能未启用（`SessionEventsPath==""`）两端口均 500 且 `{ok:false,error}` 静态 JSON；会话不存在/畸形路径 404 静态文案不回显 id；非 GET 405。 |
| 文件名安全 | `shareBundleFilename` 仅保留 `[A-Za-z0-9._-]`，其余替换 `-`、去除首尾 `.-`、空回退 `session`、超长截断至 80 字节并再次去尾，防 `Content-Disposition` 头注入/路径穿越。 |

结论：**未发现需改生产代码的契约/鉴权/错误码缺口**，因此按任务“beta 已有等价端点则只补缺口并说明”只补测试覆盖缺口。

## 3. 本次补丁（仅测试，`d14a221`）

在 `internal/dash/share_bundle_test.go` 新增 3 个回归测试（+137 行，不改生产逻辑）：

1. `TestShareBundleProxyAuth401NoLeak`：补齐原测试未覆盖的 `TrustProxy`/`proxyAuth` 链——回环无用户、非回环伪造 `X-Forwarded-User` 均 401 且不泄露 `agent-b`/事件/session 字段与下载头；账号文件中不存在的转发用户 403；已登记 viewer 经回环转发可 200 读取两端点。
2. `TestShareMetadataMethodAndCacheContract`：`POST /api/share/s1` 405；带 `/dash` 前缀的元数据 GET 200 且为 JSON + `Cache-Control: no-store`、无下载头；`/api/sessions/share-bundle` 空 id 畸形路径 404 且不回显 `share-bundle`。
3. `TestShareBundleRouteFilenameSanitized`：真实路由 + 含引号会话 ID（URL 转义）下载 200，`Content-Disposition` 文件名为 `share-bundle-a-b.json`；元数据 `filename` 同步清洗且 `bundle_url` 保留 `%22` 路径转义。

## 4. 验证结果（实测）

| 检查 | 结果 |
|---|---|
| `go test ./internal/dash -run 'TestShare\|TestPageHasShareBundleUI' -count=1 -v` | **PASS**（12 个测试全过，含新增 3 项；`ok ... 0.194s`） |
| `go test ./internal/dash -count=1` | **PASS**（`ok ... 11.835s`） |
| `go test ./... -count=1` | **PASS**（全部列出的包 `ok` / 无测试文件 `?`；exit 0；日志 `/tmp/lane-lane-sharebundle1303/go-test-all.log`） |
| `git diff --check` | PASS（无空白/冲突标记） |

## 5. 浏览器回测口径（全宽分享页 + downloadBlob）

沙箱内无 Chromium/Chrome 二进制（仅 node/python），未在此做真实浏览器点击回放；以下为部署/浏览器侧验收口径，按此执行即可覆盖前端契约：

1. 准备含至少一条会话事件（`START`/`ROUTE`/`END`，带 `backend`/`cwd`）的 `SessionEventsPath` 与 dash 凭据，登录面板进入“会话”页。
2. **未授权基线**：无 Basic 凭据或用错误密码请求 `/api/share/<id>` 与 `/api/sessions/<id>/share-bundle`，应为 401，页面 toast 显示下载失败，不产生文件。
3. **全宽分享页**：点击会话卡片「分享」（`data-share`），确认 `#share` 由 hidden 切为可见且具有 `view share-full`（`width:100%`，不被卡片网格限宽）；`#shareBox` 显示状态/后端/cwd/事件数/文件名与 `bundle_url`，无 JS 异常。
4. **downloadBlob**：点击「下载分享 bundle」（`data-share-download`），Network 中请求为相对路径 `api/sessions/<encodeURIComponent(id)>/share-bundle`，200 且 `Content-Type: application/json; charset=utf-8`、`Cache-Control: no-store`、`Content-Disposition: attachment; filename="share-bundle-<id>.json"`；浏览器触发一次下载，文件名取自响应头（`shareFilenameFromHeader`），下载内容可解析为 `{ok:true,kind:"share-bundle",version:1,session,events}`；`URL.createObjectURL` 在约 1s 后被 `revokeObjectURL`，无残留 blob。
5. **错误态**：禁用会话功能时两端点 500 静态 `{ok:false,error}`，页面显示错误 toast；不存在/畸形 id 404 不回显 id；含引号/特殊字符的 id 下载文件名清洗为 `[A-Za-z0-9._-]`，不出现拆头字符。
6. **反代前缀**：在 `/dash/` 前缀下打开面板，相对路径 `api/share/...` 与 `api/sessions/.../share-bundle` 仍命中，页面与下载正常。

## 6. 新问题

1. **会话迁移丢失工作区/worktree**：迁移后 `/work/bridge` 与 `/work/bridge-sharebundle1303-uniq`、`/tmp/lane-lane-sharebundle1303` 均消失（旧主机 `4e400f66033b` → 新主机 `4d702de0cd6e`）。本次已按上下文重建并完成验证；影响是迁移 lane 需额外 clone/重建，未推内容有丢失风险。建议迁移保留 `/work` 下 repo/worktree 或按 `docs/lease-migration-work-1808-audit.md` 显式 preserve 声明。
2. **本沙箱无 `lane_notify` MCP 工具**：`/usr/local/bin/codeg-mcp` 不存在，当前工具面仅 bash/read/edit/write，无法发送迁移 milestone/start/done 事件；已通过分支提交 + 本报告 marker 落盘，请协调员按分支/commit/report 核验收口。
