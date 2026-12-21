# a2a-server 收尾 B1–B3 实施报告（2026-11-28）

- 实施员：bridge a2a-server 收尾 B 组（remote / qoder-cn-remote）
- 分支：`closeout-a2a-server-20261128`（本组新建；远端此前无此分支）
- 基线：远端 bridge main `de2fc632ee9eb7f6716b59b49f217d4e507bfea6`（= origin/main，动手前 `git ls-remote` 核实）
- 本批代码提交：`f4792d7`（`a2a-server: deploy Dockerfile stage, compose service, key-file flag`）
- 本报告提交：`33821aa`（`docs(reports): closeout B1-B3 report for a2a-server`）
- 推送后远端头：`33821aa350d076e45a32746cdeb6f8e3e4b134a4`（`git ls-remote origin closeout-a2a-server-20261128` 核实，与本地 HEAD 一致；其上即代码批 `f4792d7`）
- 选定端口：**compose 服务 18993**，**live 冒烟 18997**（均避开已占 3080/8765/8767/18771/18880/18881/18990/18995/19001/19002；本机 `ss -tln` 核实两端口 FREE）
- 未部署：未 `docker compose up`、未重启任何线上服务；合入与部署由协调员做。

## 实际落点（重要）

本会话的原生 shell 与 MCP 控制面是**同一宿主 hcss-ecs-47d5 上的两个隔离容器**，无共享挂载、无共享网络：

- **执行器（实际落点）**：container `052d8d0855fc`、eth0 `172.28.0.12`、`HOME=/tmp`；具备 git / go 1.27.4 / 网络（github 可达）。**真仓库在此**：`/work/a2a-server-checkout`（origin = `github.com/stickland1101/bridge`）。
- **控制面**：Alpine 3.22 容器（`workspace_control_bash` 可达）；`HOME=/home/collin`；**真实签名 key 文件在此**：`/home/collin/.local/state/bridge/a2a-file-store-signing.key`（65B，0600）。控制面**无 git / go / docker CLI，无 docker socket**。
- 协调员预置的 worktree 内容只出现在控制面 `/tmp/closeout-a2a-server-20261128`（其 `.git` 指向的 gitdir 不在任一可达 host），执行器同路径为空。因此本组在**执行器**的同一路径、从基线 `de2fc63` 新建了真实 git worktree 与分支：

  ```
  git worktree add -b closeout-a2a-server-20261128 /tmp/closeout-a2a-server-20261128 de2fc63
  # HEAD=de2fc632ee9eb7f6716b59b49f217d4e507bfea6  branch=closeout-a2a-server-20261128  clean
  ```

- **codeg-mcp（MCP 控制面通道）在实施中约 11:45 断开**，此后 `workspace_bash` / `workspace_control_bash` / `workspace_read` 等全部返回 `MCP server 'codeg-mcp' is not connected`，控制面不再可达。这直接影响 B3 的「控制面真实 key live 验证 / 控制面 `~/.local/bin` 安装」（见 B3 BLOCKED）。

## B1 Dockerfile —— DONE（文件改动）/ 构建验证 BLOCKED

改动（`deploy/docker/Dockerfile`）：

1. **build 阶段**新增静态构建 `./cmd/a2a-server` → `/out/a2a-server`：
   ```
   RUN CGO_ENABLED=0 GOOS=linux go build \
           -trimpath -ldflags "-s -w" \
           -o /out/a2a-server ./cmd/a2a-server
   ```
   已核实 `cmd/a2a-server` **没有 `main.Version` 符号**（见 `main.go` 变量表），故**只加 `-s -w`、不加 `-X main.Version`**，否则构建报 `-X main.Version: not a string variable`。
2. **新增最终阶段 `a2a-server`**（仿 relay）：`FROM alpine:3.22`、`adduser -u/-g 10001`、`USER bridge`、`COPY /out/a2a-server → /usr/local/bin/a2a-server`、`EXPOSE 18993`、`HEALTHCHECK CMD curl -fsS http://127.0.0.1:18993/healthz || exit 1`、`ENTRYPOINT ["/usr/local/bin/entrypoint-a2a-server.sh"]`。
3. **control 阶段**新增 `COPY --from=build /out/a2a-server` 与 `COPY deploy/docker/entrypoint-a2a-server.sh`，并在 `chmod 0755` 列表加入两者；`EXPOSE` 追加 `18993`。

**构建验证 BLOCKED**：执行器与控制面均无 docker：

```
$ docker version
/bin/bash: line 1: docker: command not found
$ ls -la /var/run/docker.sock /run/docker.sock
ls: cannot access '/var/run/docker.sock': No such file or directory
ls: cannot access '/run/docker.sock': No such file or directory
```

（控制面侧同样 `docker: command not found`，且 `find / -name docker` 无结果；控制面本身是 docker 容器，但 CLI/socket 未暴露给会话。）

替代校验（不依赖 docker）：Dockerfile 结构与既有 relay/executor/control 阶段一致；build 命令已在执行器以同一 `CGO_ENABLED=0 -trimpath -ldflags "-s -w"` 实跑成功（见 B3），证明 `./cmd/a2a-server` 可静态构建。**`docker build --target a2a-server` / `--target control` 须由协调员在有 docker 的 host 上补跑。**

## B2 compose + entrypoint + key-file flag —— DONE

### B2.1 `cmd/a2a-server`：`-file-store-signing-key-file`（DONE）

- 新增 flag `-file-store-signing-key-file`：从文件读 key、`strings.TrimSpace` 去空白/换行；文件不可读或去空白后为空 → 报错退出；与 `-file-store-signing-key` 互斥（同时给 → 报错）。**key 值不进 argv、不进日志、不进错误信息**（错误只带文件路径）。
- 抽成可测 helper `resolveSigningKey(inline, filePath)`；`main` 先解析 key 再 `openStores`。
- 保留既有设计：两者都未给 → 空 key → `openStores` 生成 32 字节临时随机 key 并 `slog.Warn`（重启失效）。

### B2.2 `deploy/docker/entrypoint-a2a-server.sh`（DONE，0755）

- 优先透传 compose `command` 参数；未给时按 `A2A_*` 环境变量构造默认参数（addr/backend/runtime/store 目录等）。
- key 逻辑：key 文件（默认 `/home/bridge/.local/state/bridge/a2a-file-store-signing.key`，经 state volume 可见）可读 → 追加 `-file-store-signing-key-file <路径>`（**只传路径，值不进 ps**）；不可读 → 打显著 WARNING 并退回临时随机 key。`sh -n` 语法检查通过。

### B2.3 `deploy/docker/compose.control.yml`：新增 `a2a-server` service（DONE）

- 复用 `x-control-image`（`bridge-control:local`），`container_name: bridge-a2a-server`，`network_mode: host`，`user: "1000:1000"`（继承 x-control-image），`restart: unless-stopped`（继承），`logging` 复用默认（继承 `*default-logging`），`read_only`/`cap_drop:ALL`/`no-new-privileges`（继承）。
- `entrypoint: ["/usr/local/bin/entrypoint-a2a-server.sh"]`；`command`：
  `-addr 127.0.0.1:18993 -backend claude -runtime-kind control -runtime-id control-1 -task-store-dir /home/bridge/.local/state/bridge/a2a/taskstore -file-store-dir /home/bridge/.local/state/bridge/a2a/filestore`
- `volumes`：`/home/collin/.config/bridge:/home/bridge/.config/bridge:ro`（config，ro）+ `/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge:rw`（state，rw，与其他 service 一致）；`tmpfs: /tmp`；`pids_limit: 256`；`stop_grace_period: 15s`。
- `healthcheck`：`["CMD","curl","-fsS","http://127.0.0.1:18993/healthz"]`（interval 15s / timeout 3s / retries 3 / start_period 5s）。control 镜像已含 curl。
- **key 路径映射已核实**：宿主 `/home/collin/.local/state/bridge/a2a-file-store-signing.key` → 容器 `/home/bridge/.local/state/bridge/a2a-file-store-signing.key`（state volume 同路径挂载）；compose 文件**不含任何 key 值**。
- YAML 解析校验（python yaml）：`services` 含 `a2a-server`，其余 service 不变。
- store 目录无需预建：`NewFileTaskStore` 与 `NewFileStore` 均 `MkdirAll` 各自目录（state volume 父目录已存在）。

### B2 签名 key 行为（按设计保留，报告写明）

- **生产（推荐）**：用文件 key（`-file-store-signing-key-file`，各控制面进程同一 key）。**进程重启后签名 URL 仍有效。**
- **无 key**：`cmd` 生成临时随机 key + 日志告警。**重启后旧签名 URL 全部失效。**

## B3 宿主二进制 + live 验证 —— 部分 DONE / 控制面真实 key 验证 BLOCKED

### B3.1 构建 / 安装 / 离线单测 / 推送 —— DONE（执行器）

- 静态构建（linux/amd64，CGO 关，与 Dockerfile 同参数）：
  ```
  $ CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o a2a-server ./cmd/a2a-server
  $ file a2a-server-static
  ELF 64-bit LSB executable, x86-64, statically linked, stripped   (8,507,552 bytes)
  ```
- 安装：`~/.local/bin/a2a-server`（执行器 `HOME=/tmp` → `/tmp/.local/bin/a2a-server`；此前不存在，故未备份）。`a2a-server -h` 已显示 `-file-store-signing-key` 与 `-file-store-signing-key-file`。
- 离线单测全绿：
  ```
  $ export PATH=$HOME/.local/go/bin:$PATH
  $ go vet ./cmd/a2a-server/... ./internal/a2aserver/... ./internal/a2a/...        # VET_EXIT=0
  $ go test -count=1 ./cmd/a2a-server/... ./internal/a2aserver/... ./internal/a2a/...
  ok  github.com/stickland1101/bridge/cmd/a2a-server   0.041s
  ok  github.com/stickland1101/bridge/internal/a2aserver 0.227s
  ok  github.com/stickland1101/bridge/internal/a2a      0.756s
  $ go build ./...                                                                  # BUILD_ALL_OK
  ```
  `cmd/a2a-server` 共 10 用例全 PASS（新增 6 个：Inline / EmptyStaysEmpty / FromFileTrimsWhitespace / FileMissingErrors / FileEmptyErrors / BothSetErrors）。
- 提交并 push：`f4792d7`；`git ls-remote origin closeout-a2a-server-20261128` = `f4792d7…`，与本地一致，无 force。

### B3.2 live 冒烟 —— DONE（执行器，真实 `-file-store-signing-key-file` 机制）

> 因控制面不可达（MCP 断开），本次 live 冒烟在**执行器**上、端口 **18997**、使用 `a2a-test-*` 临时目录与**一次性测试 key 文件**（0600，值不打印）跑通，用同一 `-file-store-signing-key-file` 代码路径。控制面真实 key 的对应验证见 B3.3 BLOCKED。

脚本要点：`objects/<hash[:2]>/<hash>` 落一个测试对象；签名用 Python 按 `HMAC-SHA256(key, hash + "\n" + expires)` 现算（key 直接由文件读取，不外显）。输出原文：

```
== server.log (first lines) ==
2026/11/28 11:47:29 INFO a2a-server listening addr=127.0.0.1:18997 endpoint=http://127.0.0.1:18997 backend=claude runtime=control-1 kind=control acp_runner=unwired

== TEST 1: GET /healthz ==
ok
HTTP=200

== TEST 2: GET /.well-known/agent-card.json ==
HTTP=200
name= claude-code @ control-1

== TEST 3: unsigned GET /files/<hash> ==
hash=ec4714a9e366050e020bd81450ab1bd23050a89fd016ef5a1d0dba2e196db180
HTTP=403

== TEST 4: signed GET /files/<hash>?expires=&sig= ==
HTTP=200
downloaded bytes=68 payload bytes=68
BYTES=MATCH

== process still up? ==
PID 132434 alive
```

四项结论：`/healthz` 200；`/.well-known/agent-card.json` 200（card name=claude-code @ control-1）；未签名 `/files/<hash>` 403；签名 URL 200 且字节逐字节一致。测后进程已杀、测试目录（含临时 key）已删，未污染生产目录。

### B3.3 控制面真实 key live + `~/.local/bin` 安装 —— BLOCKED

**原因**：实施中 **codeg-mcp（MCP 控制面通道）断开**，`workspace_control_bash` 等一律返回 `MCP server 'codeg-mcp' is not connected`；执行器与控制面为隔离容器，无共享挂载、无共享网络（已实测：执行器监听 `172.28.0.12:18998`，控制面 curl 超时；`/work` 与 `/home/collin` 内容不同）。故**无法把 linux/amd64 二进制送到控制面、无法在控制面用真实 key 文件起进程、无法安装到控制面 `~/.local/bin/a2a-server`**。

**已具备、待协调员补跑的条件**：
- 二进制在分支内可由任意有 go 的 host 构建（B3.1 命令），或 `docker build --target control` 后从镜像取 `/usr/local/bin/a2a-server`。
- 真实 key 文件已在控制面就位：`/home/collin/.local/state/bridge/a2a-file-store-signing.key`（0600）。
- 控制面真实 key 复验命令（不读 key 值）：
  ```
  ~/.local/bin/a2a-server -addr 127.0.0.1:18997 -backend claude -runtime-kind control \
    -runtime-id control-1 \
    -task-store-dir ~/.local/state/bridge/a2a/a2a-test-taskstore \
    -file-store-dir ~/.local/state/bridge/a2a/a2a-test-filestore \
    -file-store-signing-key-file ~/.local/state/bridge/a2a-file-store-signing.key
  ```
  预期同 B3.2 四项（healthz 200 / agent-card 200 / 未签名 403 / 签名 200 字节一致）。

## 遗留项

1. **docker build 未跑**：本环境无 docker（CLI/socket 皆无）。协调员需在有 docker 的 host 上验证 `docker build --target a2a-server` 与 `--target control`（基础镜像需联网拉取 `golang:1.27-alpine` / `alpine:3.22`）。
2. **控制面真实 key live 与 `~/.local/bin/a2a-server` 安装**：因 MCP 断开 BLOCKED；命令与条件见 B3.3，待通道恢复或协调员在做部署的 host 上补跑。
3. **端口 18993 的宿主占用**：执行器侧已核 FREE，但控制面侧（线上 host）因通道断开未用 `ss -tln` 亲验；已知占用列表中不含 18993，部署前请协调员在宿主再核一次。
4. **未部署**：`bridge-a2a-server` 由协调员合入后 `docker compose -f deploy/docker/compose.control.yml up -d a2a-server` 启用（本组按指示未启动）。
5. **沿用既有遗留**（合入报告 §6，不属本组范围）：真实 ACPRunner 仍为 `unwiredRunner` 占位；Snapshotter 具体实现缺失等。

## 变更清单（本批 `f4792d7`）

- `cmd/a2a-server/main.go`：`-file-store-signing-key-file` flag + `resolveSigningKey` helper。
- `cmd/a2a-server/main_test.go`：6 个 `resolveSigningKey` 测试。
- `deploy/docker/Dockerfile`：a2a-server build 行 + `a2a-server` 最终阶段 + control 阶段 COPY/chmod/EXPOSE。
- `deploy/docker/compose.control.yml`：新增 `a2a-server` service（127.0.0.1:18993）。
- `deploy/docker/entrypoint-a2a-server.sh`：新增（0755）。
- `reports/closeout-a2a-server-20261128.md`：本报告。

## 协调员核实补记（2026-11-28 20:03–20:06，控制面实测）

- 分支基线：merge-base(origin/main, 本分支) = de2fc63；分支 3 提交 f4792d7/33821aa/87df775（87df775 仅改报告头行）。
- go vet + go test -count=1（cmd/a2a-server、internal/a2aserver、internal/a2a）全绿；go build ./... 通过。
- docker build --target a2a-server（镜像 b3f03ec0d）与 --target control（镜像 7e5cabac8）均 exit 0；docker compose config --quiet 通过。
- 宿主二进制已安装 ~/.local/bin/a2a-server（8,507,552 B，静态）；真实 key live 冒烟（端口 18997）：healthz 200、agent-card 200（claude-code @ control-1）、未签名 /files/ 403、签名 URL 200 且 51 字节逐字节一致。
- 独立镜像试跑发现并已在 Dockerfile 注释：挂载 state volume 时须 --user 1000:1000，否则 uid 10001 建 a2a/ 子目录报 permission denied 退出；加该 flag 后 healthz/card 均 200、entrypoint 正常读到 key 文件（只记路径不记值）。
- 本补记随协调员 fix 提交入分支；合入与部署见总协调员总表。
