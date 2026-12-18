# pi-acp dist 源头同步（6015 silent length 残留）

- 分支：`fix/pi-acp-dist-sync-20261218`（基线 `ade3cff`）
- 隔离工作树：`/work/bridge-lane-piacp-dist-sync-20261218`
- 标记：`PI-ACP-DIST-SYNC-DONE`（仅推送后落）
- 范围：只落源头同步机制与门禁，不部署、不重启、不声称回滚/重发。

## Gate0

- `hostname` = `f7bde5955077`；`/work` 可写；overlay 108G / 3% 使用。
- 凭据仅走 broker 重写，未回显；只推自己的 `fix/*` 分支。
- `/work/bridge` 共享树未改动；在隔离 clone 中工作（shallow `--depth=1 --filter=blob:none`，未做 full fetch）。

## 根因与证据

- 源头 dist：`deploy/docker/pi-acp-mcp-patched-dist.js`，122159 B，
  sha256 `63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06`，
  已含 `turnLength` → `"max_tokens"` 映射（如 `this.turnLength ? "max_tokens" : "end_turn"`，
  `msg?.stopReason === "length" || msg?.stopReason === "max_tokens"`，`max_tokens` 共 4 处）。
- 现网 bundle：`/work/pi-acp-pkg.cjs`，615756 B，
  sha256 `1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549`；
  `rg` 仅见 `literal("max_tokens")` / `"max_tokens"`，**无 `turnLength`、无 `stopReason === "length"`**，
  即旧 dist 生成的 bundle 缺 silent-length 映射，JS 层退化为普通 `end_turn`。
- `/work/.executor/*` 中的 `a353fd72d9fcefa7d20c3bfbe757c68c43015e2ae22b8c49bfbd80dffde959e8`
  经核对 = `executor_loader._unit_digest(pi-acp-pkg)`（unit 描述符规范化 sha256），
  不是第二份 stale 文件 pin；`.executor` 证据里的 `_unit_sha` 记录的是声明 pin。
- 断裂点不是缺补丁，而是 **dist 没有单一路径同步到所有消费者**：Dockerfile 只 grep 旧 MCP
  标记且注释写死旧 sha `5dfa177d`；bundle 构建未绑定 dist/产物 sha；五处消费者 pin
  （bridge artists/colab artifacts/executor manifest/modelscope 常量/sidecar）各写各的。

## 已实现机制（源头级，禁止一次性手工拷贝）

权威单源：`deploy/pi-acp-dist-sync.json`（version 1）记录：

1. `dist`：`deploy/docker/pi-acp-mcp-patched-dist.js` 的 sha256
   `63afc889...fc1a06`、必需标记（`mcp.json`/`--approve`/`turnLength`/`max_tokens`）、
   `min_max_tokens=4`。
2. `bundle`：由源头重建的 `pi-acp-pkg.cjs` 可复现 sha256
   `58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153`
   （613815 B），url + sidecar 名。
3. `docker_runtime`：Dockerfile、`ARG PI_ACP_PATCHED_DIST_SHA256`、`COPY` 源与容器路径。
4. `consumer_pins`（五件套，正好 5 项）：
   - bridge：`internal/artifact/agents.json`（`pi-acp-pkg`）
   - colab：`harness/artifacts-colab.json`（`pi-acp-pkg`）
   - colab：`harness/executor/manifests/artifacts/pi-acp-pkg.json`（顶层 + `health_check` + `artifact`）
   - colab：`harness/modelscope_lease.py`（`PI_ACP_PKG_SHA256`）
   - bridge-artifacts：`pi-acp-pkg.cjs.sha256`
5. `artifacts_bundle`：`pi-acp-pkg.cjs`（按 bundle sha 校验/安装）。

配套改动：

- `scripts/sync_pi_acp_dist.py`
  - `check`：校验源头 dist sha、标记、`max_tokens` 计数、Dockerfile ARG/COPY/`sha256sum -c`。
  - `check-consumers`：校验五件套 pin 与 artifacts bundle 全部等于 bundle sha。
  - `sync`：fail-closed 预检；按 manifest 重建/校验 bundle sha；原子安装
    `pi-acp-pkg.cjs` + `.sha256` 并更新五件套 pin，随后重查全部消费者。
  - 用法（需有相应仓库根的发布权限环境）：
    `python3 scripts/sync_pi_acp_dist.py sync --bridge-root <bridge> --colab-root <colab-lab> --artifacts-root <bridge-artifacts>`
- `scripts/build-pi-acp-pkg.sh`
  - 从 manifest 读取 pi-acp/esbuild 版本、dist sha、bundle sha；先 fail-closed 校验源 dist。
  - 固定 `esbuild@0.28.2`，并在临时工作目录内用相对路径构建，消除 mktemp 随机路径嵌入
    导致 bundle sha 漂移（连续两次构建逐字节一致）。
  - 写出前校验 bundle sha 必须等于 manifest；需要显式更新 manifest 才允许变更。
- `deploy/docker/Dockerfile`
  - 注释旧 sha `5dfa177d` 改为指向 manifest 的 `63afc889...`。
  - 新增 `ARG PI_ACP_PATCHED_DIST_SHA256=63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06`。
  - `COPY` 后增加 `sha256sum -c -` 及 `turnLength`/`max_tokens` grep 门禁。
- 测试：
  - `python3 scripts/test_pi_acp_dist_sync.py` → `PASS test_pi_acp_dist_sync (5 scenarios)`
    （真实 repo 源头门禁、sync 五件套、sync 后 check-consumers、篡改 pin fail-closed、源 dist 漂移 fail-closed）。
  - `go test ./internal/artifact/...` → `ok github.com/stickland1101/bridge/internal/artifact 0.330s`
    （`TestPiACPDistSyncManifest` 校验 manifest 五件套 + dist sha + 标记 + Dockerfile 门禁）。

## 实测（verbatim）

命令与结果（最终可复现 bundle）：

```text
$ python3 scripts/sync_pi_acp_dist.py check
PASS source: dist_sha256=63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06 max_tokens=4 five_pins=5
rc=0

$ bash scripts/build-pi-acp-pkg.sh /tmp/lane-piacp-dist-sync-20261218/final
...
    bundle sha256: 58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153
==> done
-rwxr-xr-x 1 root root 613815 Dec 18 09:01 /tmp/lane-piacp-dist-sync-20261218/final/pi-acp-pkg.cjs
58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153  pi-acp-pkg.cjs
rc=0

$ sha256sum <repo>/deploy/docker/pi-acp-mcp-patched-dist.js \
    /tmp/lane-piacp-dist-sync-20261218/rawdist/index.js \
    /tmp/lane-piacp-dist-sync-20261218/final/pi-acp-pkg.cjs \
    /work/pi-acp-pkg.cjs
63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06  <repo>/deploy/docker/pi-acp-mcp-patched-dist.js
63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06  /tmp/lane-piacp-dist-sync-20261218/rawdist/index.js
58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153  /tmp/lane-piacp-dist-sync-20261218/final/pi-acp-pkg.cjs
1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549  /work/pi-acp-pkg.cjs
```

真实 ACP `initialize`（启动最终 bundle，stdio 输入
`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}`）：

```text
rc=0
stderr_bytes=0
stdout:
{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"pi-acp","title":"pi ACP adapter","version":"0.0.0"},"authMethods":[{"id":"pi_terminal_login","name":"Launch pi in the terminal","description":"Start pi in an interactive terminal to configure API keys or login","type":"terminal","args":["--terminal-login"],"env":{}}],"agentCapabilities":{"loadSession":true,"mcpCapabilities":{"http":false,"sse":false},"promptCapabilities":{"image":true,"audio":false,"embeddedContext":false},"sessionCapabilities":{"list":{},"delete":{}}}}}
```

原始 patched dist 作为 ESM 直接 import（缺依赖，如实记录；bundle 自包含）：

```text
$ cd /tmp/lane-piacp-dist-sync-20261218/rawdist && node --input-type=module -e "import('./index.js').catch(e => { console.error(e.stack || String(e)); process.exit(1); })"
rc=1
Error [ERR_MODULE_NOT_FOUND]: Cannot find package '@agentclientprotocol/sdk' imported from /tmp/lane-piacp-dist-sync-20261218/rawdist/index.js
```

`node --check /tmp/.../final/pi-acp-pkg.cjs` rc=0；最终 bundle 内可见：
`15325: const reason = this.cancelRequested ? "cancelled" : this.turnEmpty ? "empty" : this.turnLength ? "max_tokens" : "end_turn";`
`15694: this.turnLength = msg?.role === "assistant" && (msg?.stopReason === "length" || msg?.stopReason === "max_tokens");`

## 新问题 / 未完成项

- **bridge-artifacts 发布通道 403（阻塞实际 repin）**：
  `git ls-remote https://github.com/stickland1101/bridge-artifacts.git` 经 broker 重写后
  返回 `fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge-artifacts.git/': The requested URL returned error: 403`，rc=128；
  colab-lab 远端同报 403。因此本 lane 未上传新 bundle `58ab67b0...`，也**未把现网五件套
  从 `1477fc85...` 改指新 sha**（否则下载 URL 仍为旧字节，会造成 pin 与内容不一致）。
  需由具备 bridge-artifacts 与 colab-lab 写权限的发布环境执行：
  1) 将 `58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153` 的 bundle
     发布到 bridge-artifacts `pi-acp-pkg.cjs`（并更新 `.sha256`）；
  2) 在 bridge + colab-lab 分别合入对应 pin 变更（或直接运行 `scripts/sync_pi_acp_dist.py sync`）；
  3) 部署时 Dockerfile 重新构建会把 dist sha 门禁带入镜像，`/work/pi-acp-pkg.cjs` 更新为
     新 bundle 后 6015 silent-length 残留才会真正消失。
- 本容器无 `/opt/bridge` / 未执行部署，`/work/pi-acp-pkg.cjs` 仍为旧 `1477fc85...`；
  未做任何回滚/重发/重启动作，也未声称已部署。
- 原始 dist 不是自包含 ESM，直接运行需要其 `node_modules`（缺 `@agentclientprotocol/sdk`），
  消费者应使用构建出的单文件 bundle；已如实记录 rc=1。
