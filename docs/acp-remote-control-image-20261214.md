# ACP-REMOTE-CONTROL-IMAGE: 用控制面镜像分发 acp-remote

Date: 2026-12-14
Branch: `fix/acp-remote-control-image-20261214`
Marker: `ACP-REMOTE-IMAGE-DONE`
Baseline: `main` = `1872bed`, `beta` = `0fa9b20`（派发时 `git ls-remote` 实测）

本文是**发布/回滚 runbook**：control 镜像现在自带 `acp-remote`，从镜像里提取
二进制、打 tarball、更新 codeg 的 `pi-remote` spec，全在这里。命令里没有、也
不要填任何真实凭据值。

## 0. 为什么需要这个改动（生产实证）

- `codeg` 的 `pi-remote` 用的 `acp-remote` 是 **0.1.28**（2026-12-07 构建，
  平时由 `/data/acp-binaries` 下的 tarball 分发）。
- 该二进制的 `strings` 里**没有** `BRIDGE_CRED_DISPATCH`：Stage4 的 dispatch
  接线是在它之后才进的代码，所以它根本没有「按派发声明签发能力票并注入 lane
  env」这条路径。
- dispatch 侧注入的七个值因此到不了 lane：canary lane **4934** 的 env 里没有
  任何 `BRIDGE_CRED_*`（`env | grep '^BRIDGE_CRED_'` 为空）。4910 的 dispatch
  接线因此无法生效。
- 更麻烦的是**没有更新入口**：已部署的 relay / executor / control 三个镜像都
  不含 `acp-remote`，唯一能拿到的副本是 2026-12-07 那个 0.1.28 tarball。
  要从镜像更新二进制，得先让镜像里有它。

本改动只做一件事：**control 阶段构建并安装 `cmd/acp-remote` 到
`/usr/local/bin/acp-remote`**，位置与 `cred-key`/`cred-broker`/`cred-lease`
同层（同一个 `RUN chmod` / `test -x` / `--help` 冒烟块）。镜像本身仍然
**不接线**：不 ENV 任何 `BRIDGE_CRED_*`、不写 git config、不烘 tarball、不挂
分发目录。发布 tarball 和改 codeg spec 依旧是显式人工步骤。

`relay` / `executor` / `lane` / `a2a-server` 四个阶段的二进制集合**不变**：
`acp-remote` 只进 control。lane 上的 `acp-remote` 由 codeg 的 `acp-binaries`
缓存分发，从来不在镜像里（静态契约测试 `_NON_CONTROL_STAGES` 会盯着这一点）。

## 1. 契约（静态测试锁定的部分）

`deploy/test_dockerfile_control_cred_image.py`：

1. `build` 阶段用 `-s -w -X main.Version=${VERSION}` 编译 `./cmd/acp-remote`
   到 `/out/acp-remote`（`VERSION` 是 build arg，启动日志会打
   `[acp-remote] VERSION=<...> trace=<...>`，用来确认 codeg 缓存槽里实际
   运行的二进制版本）；
2. `control` 阶段 `COPY --from=build /out/acp-remote /usr/local/bin/acp-remote`，
   在同一个 `chmod 0755` 块里，构建期跑 `test -x` + `acp-remote --help`；
3. `cred-git-helper` 仍然**不在** control（lane-only）；
4. `acp-remote` 不在 relay/executor/lane/a2a-server 阶段；
5. 源码里 `BRIDGE_CRED_DISPATCH` 开关与七个 lane 值仍在
   （`cmd/acp-remote/cred_dispatch.go`、`internal/credbroker/dispatch.go`）。

运行时冒烟：`deploy/docker/smoke-test-control-cred.sh` 的第 1/8/9 步——
第 9 步直接对镜像里的 `/usr/local/bin/acp-remote` 跑
`grep -aq BRIDGE_CRED_DISPATCH`，再跑一次 `--help`。

## 2. 前置

所有命令在**控制面宿主**（`hcss-ecs-47d5`）上执行，用能跑 Docker 且拥有
`~/.local/share/bridge`、`~/.local/share/codeg` 的账号。**不要在租约/执行端
宿主上跑**。

```bash
export CONTROL_IMAGE=bridge-control:local
export DIST="$HOME/.local/share/bridge/acp-remote-dist"   # 分发包目录
export OLD_VER=0.1.28                                     # 当前线上版本
export NEW_VER=0.1.29                                     # 本次发布版本
export ARCHIVE_URL=http://127.0.0.1:18766/acp-remote.tar.gz
```

要求：

- `docker build` 能用仓库根的构建上下文（`go.mod`/`go.sum` 就在根）；
- `DIST` 里旧版本的 tarball 还在（回滚要用，见 §6）；没有就从
  `/data/acp-binaries` 先取一份放进 `$DIST/rollback-$OLD_VER/`；
- 分发用的 loopback HTTP 服务端口就是 spec 里写死的 `18766`
  （`$ARCHIVE_URL`）。

## 3. 构建 control 镜像（不改任何服务）

```bash
cd ~/bridge                # 仓库工作副本，已含本分支
git log --oneline -1       # 应为本分支头
docker build --target control -t "$CONTROL_IMAGE" -f deploy/docker/Dockerfile .
```

构建期的 `--help` 冒烟会顺带证明二进制可执行；构建失败就是二进制/符号有问题，
不要继续。

跑运行时冒烟（可选但推荐，只创建临时容器）：

```bash
CONTROL_IMAGE="$CONTROL_IMAGE" bash deploy/docker/smoke-test-control-cred.sh
# 期望最后一行：CONTROL-CRED-SMOKE-OK: bridge-control:local
```

## 4. 从镜像提取 `/usr/local/bin/acp-remote` → tarball（备份旧版）

```bash
mkdir -p "$DIST/rollback-$OLD_VER"
# 4.1 先把线上旧包备份好（回滚 = 把它放回去 + 改回 sha256/version）
if [ -f "$DIST/acp-remote.tar.gz" ]; then
  cp -a "$DIST/acp-remote.tar.gz" "$DIST/rollback-$OLD_VER/acp-remote-$OLD_VER.tar.gz"
  sha256sum "$DIST/rollback-$OLD_VER/acp-remote-$OLD_VER.tar.gz" \
    | tee "$DIST/rollback-$OLD_VER/SHA256SUMS"
fi
# 已解开的旧二进制也留一份（方便 strings/回滚对比）
[ -f "$DIST/rollback-$OLD_VER/acp-remote" ] || \
  tar -xzf "$DIST/rollback-$OLD_VER/acp-remote-$OLD_VER.tar.gz" \
      -C "$DIST/rollback-$OLD_VER"  2>/dev/null || true

# 4.2 从新 control 镜像里提取二进制（不启动容器）
CTR="$(docker create --entrypoint /bin/true "$CONTROL_IMAGE")"
WORK="$(mktemp -d /tmp/acp-remote-dist.XXXXXX)"
docker cp "$CTR:/usr/local/bin/acp-remote" "$WORK/acp-remote"
docker rm "$CTR" >/dev/null
chmod 0755 "$WORK/acp-remote"
ls -l "$WORK/acp-remote"
sha256sum "$WORK/acp-remote"

# 4.3 提取物必须带 dispatch 接线，否则发布出去等于没修
strings "$WORK/acp-remote" | grep -q BRIDGE_CRED_DISPATCH \
  || { echo "FATAL: extracted acp-remote has no BRIDGE_CRED_DISPATCH"; exit 1; }
strings "$WORK/acp-remote" | grep -o 'BRIDGE_CRED_[A-Z_]*' | sort -u
"$WORK/acp-remote" --help >/dev/null   # 可执行性
```

期望 `strings` 至少列出：`BRIDGE_CRED_URL`、`BRIDGE_CRED_TOKEN`、
`BRIDGE_CRED_EXPIRES`、`BRIDGE_CRED_MAX_EXPIRES`、`BRIDGE_CRED_ID`、
`BRIDGE_CRED_LANE`、`BRIDGE_CRED_LEASE`，以及开关
`BRIDGE_CRED_DISPATCH` / `BRIDGE_CRED_DISPATCH_MODE`。

打包并落到分发目录（**保留版本化文件名**，回滚时按版本取）：

```bash
tar czf "$WORK/acp-remote.tar.gz" -C "$WORK" acp-remote
TARBALL_SHA="$(sha256sum "$WORK/acp-remote.tar.gz" | awk '{print $1}')"
echo "tarball sha256=$TARBALL_SHA" | tee "$WORK/SHA256SUMS"

install -m 0644 "$WORK/acp-remote.tar.gz" "$DIST/acp-remote-$NEW_VER.tar.gz"
cp -a "$DIST/acp-remote-$NEW_VER.tar.gz" "$DIST/acp-remote.tar.gz"   # spec 用的固定 URL
install -m 0755 "$WORK/acp-remote" "$DIST/acp-remote-$NEW_VER"
# 记下发布信息，回滚时照着改回去
printf 'version=%s\ntarball_sha256=%s\nbinary_sha256=%s\nsource=control-image\n' \
  "$NEW_VER" "$TARBALL_SHA" "$(sha256sum "$WORK/acp-remote" | awk '{print $1}')" \
  | tee "$DIST/acp-remote-$NEW_VER.RELEASE"
```

> `sha256` 进 spec 的是 **tarball** 的 sha256（codeg 校验下载到的 archive），
> 不是二进制本身的。

开/确认分发服务（目录要指到 `$DIST`）：

```bash
ss -ltnp 2>/dev/null | grep -q ':18766 ' || \
  nohup python3 -m http.server 18766 --bind 127.0.0.1 --directory "$DIST" \
    >/tmp/acp-remote-http.log 2>&1 &
curl -fsS -o /dev/null -w '%{http_code}\n' "$ARCHIVE_URL"   # 期望 200
```

## 5. 更新 codeg 的 `pi-remote` spec（version + sha256）

codeg 注册表在 `codeg.db` 的 `custom_agent` 表，热更新走官方 API；服务 token
在 `/etc/systemd/system/codeg.service` 的 `CODEG_TOKEN`（**只从文件读，不要贴到
终端历史**）。`acp_save_custom_agent` 只在 `:3080` 可用（`:44313` 会 404）。

```bash
cd ~/bridge
TOKEN="$(sed -n 's/^Environment=CODEG_TOKEN=//p' /etc/systemd/system/codeg.service | tr -d '"')"
API=http://127.0.0.1:3080/api

# 5.1 备份当前 spec（回滚的权威来源）
curl -fsS -X POST "$API/acp_list_custom_agents" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{}' > "$DIST/pi-remote.spec.before-$NEW_VER.json"
python3 - "$DIST/pi-remote.spec.before-$NEW_VER.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
rows = d.get("data", d)
agents = rows["agents"] if isinstance(rows, dict) else rows
row = next(r for r in agents if r["registryId"] == "pi-remote")
print(json.dumps(row, ensure_ascii=False, indent=2))
PY
```

拿到 `pi-remote` 那一行后，**只改两处**再整体回存（其它字段——`archive`、
`cmd`、`args`、`env`、`supportsMcp`——逐字保持原样；`args` 里的
`-adapter`/`-env`/`-set` 不许动）：

```diff
- "version": "0.1.28",
+ "version": "0.1.29",
  ...
- "sha256": "<旧 tarball sha256>"
+ "sha256": "<步骤 4 的 $TARBALL_SHA>"
```

用脚本改并回存（避免手抄 JSON 出错）：

```bash
python3 - "$DIST/pi-remote.spec.before-$NEW_VER.json" "$NEW_VER" "$TARBALL_SHA" \
  > "$DIST/pi-remote.spec.$NEW_VER.json" <<'PY'
import json, sys
src, ver, sha = sys.argv[1], sys.argv[2], sys.argv[3]
d = json.load(open(src))
rows = d.get("data", d)
agents = rows["agents"] if isinstance(rows, dict) else rows
row = next(r for r in agents if r["registryId"] == "pi-remote")
row["version"] = ver
for platform in row["spec"]["binary"].values():
    platform["sha256"] = sha
print(json.dumps({"params": row}, ensure_ascii=False))
PY

curl -fsS -X POST "$API/acp_save_custom_agent" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  --data-binary @"$DIST/pi-remote.spec.$NEW_VER.json" >/dev/null && echo SAVED

# 5.2 核对 codeg 真的存了新的 version/sha256
curl -fsS -X POST "$API/acp_list_custom_agents" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{}' \
  | python3 -c 'import json,sys; d=json.load(sys.stdin); r=d.get("data",d); \
a=r["agents"] if isinstance(r,dict) else r; \
p=[x for x in a if x["registryId"]=="pi-remote"][0]; \
print(p["version"], p["spec"]["binary"]["linux-x86_64"]["sha256"])'
# 期望：<NEW_VER> <$TARBALL_SHA>

# 5.3 预取二进制，让新会话立刻可用（version 变了 → 新的缓存目录）
curl -fsS -X POST "$API/acp_download_agent_binary" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "{\"agentType\":\"custom:pi-remote\",\"version\":\"$NEW_VER\",\"taskId\":\"$(cat /proc/sys/kernel/random/uuid)\"}"

CACHED="$HOME/.local/share/codeg/acp-binaries/pi-remote/$NEW_VER/linux-x86_64/acp-remote"
strings "$CACHED" | grep -q BRIDGE_CRED_DISPATCH \
  || { echo "FATAL: cached binary still lacks BRIDGE_CRED_DISPATCH"; exit 1; }
ls -l "$CACHED"
```

`version` 必须 bump：codeg 的缓存路径含版本号，不 bump 会继续用旧的 0.1.28 目录。

## 6. 验证：新派 lane 的 env 七值

`acp-remote` 是控制面侧的 shim（`-backend colab` 等），它在把 0600 env 文件
上传给 lane 之前注入能力票。所以验证点有两个：控制面侧进程是新的，lane 侧 env
里出现七个键。

```bash
# (a) 控制面：正在跑/将被拉起的 shim 来自新版本目录
ls -l ~/.local/share/codeg/acp-binaries/pi-remote/$NEW_VER/linux-x86_64/acp-remote

# (b) 派一个新的 pi-remote lane（不要复用旧会话），在 lane 里只看键名
#     —— 绝不打印 token 值
env | sed -n 's/^\(BRIDGE_CRED_[A-Z_]*\)=.*/\1/p' | sort
```

判定标准（**七个键，缺一即失败**）：

```
BRIDGE_CRED_EXPIRES
BRIDGE_CRED_ID
BRIDGE_CRED_LANE
BRIDGE_CRED_LEASE
BRIDGE_CRED_MAX_EXPIRES
BRIDGE_CRED_TOKEN
BRIDGE_CRED_URL
```

对照 2026-12-14 的失败现场：canary lane 4934 的同一命令输出为空，这就是
0.1.28 没有 dispatch 路径的直接证据。`BRIDGE_CRED_LEASE` 只在 lease 模式
（`BRIDGE_CRED_DISPATCH_MODE=lease`）出现；用 `issue` 模式时是六个键 + 传输层
的 lease 绑定，属正常，记下实测模式即可。

控制面侧 dispatch 的开关（例如 `BRIDGE_CRED_DISPATCH=on`、
`BRIDGE_CRED_ADMIN_SOCKET=...`）由部署配置提供，**不在镜像里**；本改动不碰它。

## 7. 回滚

回滚是「分发端 + spec」两步，同样不需要重启 codeg/bridge（热装载）。

```bash
# 7.1 把旧 tarball 放回固定 URL
cp -a "$DIST/rollback-$OLD_VER/acp-remote-$OLD_VER.tar.gz" "$DIST/acp-remote.tar.gz"
OLD_SHA="$(cut -d' ' -f1 "$DIST/rollback-$OLD_VER/SHA256SUMS" 2>/dev/null || true)"
[ -n "$OLD_SHA" ] || OLD_SHA="$(sha256sum "$DIST/rollback-$OLD_VER/acp-remote-$OLD_VER.tar.gz" | awk '{print $1}')"

# 7.2 用备份的 spec 改回 version/sha256 再存
python3 - "$DIST/pi-remote.spec.before-$NEW_VER.json" "$OLD_VER" "$OLD_SHA" \
  > "$DIST/pi-remote.spec.rollback.json" <<'PY'
import json, sys
src, ver, sha = sys.argv[1], sys.argv[2], sys.argv[3]
d = json.load(open(src))
rows = d.get("data", d)
agents = rows["agents"] if isinstance(rows, dict) else rows
row = next(r for r in agents if r["registryId"] == "pi-remote")
row["version"] = ver
for platform in row["spec"]["binary"].values():
    platform["sha256"] = sha
print(json.dumps({"params": row}, ensure_ascii=False))
PY
curl -fsS -X POST "$API/acp_save_custom_agent" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  --data-binary @"$DIST/pi-remote.spec.rollback.json" >/dev/null && echo ROLLED-BACK

# 7.3 清掉新版本的缓存目录，避免回滚后又被旧路径命中
rm -rf "$HOME/.local/share/codeg/acp-binaries/pi-remote/$NEW_VER"
# 7.4 核对
curl -fsS -X POST "$API/acp_list_custom_agents" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{}' \
  | python3 -c 'import json,sys;d=json.load(sys.stdin);r=d.get("data",d);\
a=r["agents"] if isinstance(r,dict) else r;\
p=[x for x in a if x["registryId"]=="pi-remote"][0];print(p["version"],p["spec"]["binary"]["linux-x86_64"]["sha256"])'
```

回滚后的已知状态是 §0 的阻塞现场：lane env 里**没有** `BRIDGE_CRED_*`，
dispatch 接线不生效。也就是说回滚只恢复「不坏的旧行为」，不恢复 dispatch。

镜像层面的回滚：control 镜像里多一个 `acp-remote` 不影响任何服务
（没有服务以它为入口），沿用上一版 control 镜像即可；已提取的 tarball 不会被
镜像反向覆盖。

## 8. 本 lane 的回测数字

见分支头提交信息与 `ACP-REMOTE-IMAGE-DONE` marker 报告：
`go build ./...`、`go test ./cmd/acp-remote ./internal/credbroker`、
`python3 deploy/test_dockerfile_control_cred_image.py`，以及与 beta 基线的
失败集合对比（新增失败 0）。
