EFFECT-CHAIN-PREFLIGHT-DONE

# 生效链预检探针（fix/effect-chain-preflight-20261224）

- 分支：`fix/effect-chain-preflight-20261224`（仅推本支；不推 main、不合 beta、不部署、不改现网 flag）
- 基线：`main@1802d1142b730596da76ff8fe59705e065b84f99`（ls-remote 复核）
- Gate0：`hostname=667071cb5826`（非 `hcss-ecs-47d5`），`/work` 存在；overlay 可用 2.5T（>20G）；未 BLOCKED
- 仓库绑定：origin fetch=`https://github.com/stickland1101/bridge.git`（direct），pushurl=`https://code.stickland.top/.../bridge.git`（broker）；`git ls-remote origin beta main` 复核 beta=`b3e188cdee023ddb464f1ec80e4521012031fd0c`、main=`1802d1142b730596da76ff8fe59705e065b84f99`
- 执行端落点：executor=`kaggle-balsercamps`，hostname=`667071cb5826`（如实记录；未伪造华为/临时执行端）
- 控制面策略：只读 probe；未构建现网、未改 flag、未部署、未启动常驻进程
- 负责人/截止：lane新派 / 2026-12-24 17:30 CST

## 探针命令与 rc（原文）

```
$ hostname
667071cb5826
rc=0

$ /usr/local/bin/bridge version
bridge 260b97b
rc=0

$ env | grep -E 'BRIDGE_RELAY_ZSTD|BRIDGE_PUSH_SHADOW|BRIDGE_WORKSPACE_PUSH_MODE|BRIDGE_WORKSPACE_PUSH_INCREMENTAL|BRIDGE_COLAB'
(none)
rc=1

$ cat /proc/1552/cmdline | tr '\0' ' '
/usr/local/bin/bridge serve -connect wss://code.stickland.top/v1/tunnel/register-kaggle -name kaggle-balsercamps -roots /work,/tmp,/kaggle/working -max-jobs 2 -max-sessions 2 -session-idle 45m -session-mem-mb 0 -timeout 1h -session-detach-grace 90s -session-suspend-ttl 2h -env-passthrough BRIDGE_CRED_DIRECT_FETCH
rc=0

$ find / -path /proc -prune -o -type d -name 'workspace-push-manifests' -print
(none)
rc=0

$ find / -path /proc -prune -o -iname '*colab*status*' -print
/work/colab-lab/tests/test_colab_provider_status_20261216.py
rc=0

$ git ls-remote origin main beta
b3e188cdee023ddb464f1ec80e4521012031fd0c  refs/heads/beta
1802d1142b730596da76ff8fe59705e065b84f99  refs/heads/main
rc=0
```

## 三值真行（FAIL/UNKNOWN 先红）

- `zstd=UNKNOWN` — register 值：执行端二进制声明 `relayzstd.Version=1`（capability 已具备），但本执行端无 control-plane relay register 证据/日志；frames 计数：`frames_in/frames_out/zstd_frames_*` 无本地 relay 实例可读，UNKNOWN。卡面：控制面 flag / 真行（relay mode 未从本执行端可观测）。
- `push=FAIL` — manifest 表/行：本执行端 `workspace-push-manifests` 目录 0 个、manifest 文件 0 行；executor env 实读：`BRIDGE_RELAY_ZSTD`/`BRIDGE_PUSH_SHADOW`/`BRIDGE_WORKSPACE_PUSH_MODE`/`BRIDGE_WORKSPACE_PUSH_INCREMENTAL` 均未设置（shell env 无；进程 cmdline 仅显式 passthrough `BRIDGE_CRED_DIRECT_FETCH`，代码层 `appendUniqueEnv` 会追加 push mode/shadow，但 flag 值仍缺省/未启用）。卡面：控制面 flag / 真行（manifest 0 行）。
- `colab=UNKNOWN` — active 真数：未在本执行端发现 colab status 文件（仅找到测试文件，不算运行事实）；状态文件：无。卡面：真行 / 控制面。

结论：三项中 `push=FAIL`、`zstd=UNKNOWN`、`colab=UNKNOWN`，满足 fail-first（现形态不报 PASS）。

## 缺面点名（不猜）

| 面 | zstd | push | colab |
|---|---|---|---|
| 控制面 flag | 未从本执行端可观测（relay mode 未知） | `BRIDGE_PUSH_SHADOW` 未在 env 实读到 | n/a |
| 执行端二进制 | `bridge 260b97b`，声明 zstd capability version 1 | `bridge 260b97b` | `bridge 260b97b` |
| env passthrough | n/a（relay 侧） | 代码 `appendUniqueEnv` 追加 push mode/shadow，但 flag 值缺省 | n/a |
| capability | 二进制具备 v1 | 二进制具备 push manifest 路径 | n/a |
| 真行 | frames 计数无本地 relay，UNKNOWN | manifest 0 行，FAIL | 无 status 文件，UNKNOWN |

## 冒烟节

- `go build ./...`：rc=0
- `go vet ./...`：rc=0
- `go test ./cmd/acp-remote -run '^TestWorkspacePushSmokeModes$' -count=1`：rc=0（ok, 0.059s）
- PASS_TO_PASS：复用既有 `TestWorkspacePushSmokeModes`（on/shadow/off/shadow-flag）；未复制粘贴新实现。

## 登记面清单（registry/env/双写/shadow 出口）

- registry：未新增 registry 行/DB schema/表/列；本支只新增只读 probe 与报告，无 writer/reader 对账需求。
- env：只读 BRIDGE_RELAY_ZSTD / BRIDGE_PUSH_SHADOW / BRIDGE_WORKSPACE_PUSH_MODE / BRIDGE_WORKSPACE_PUSH_INCREMENTAL；未改默认值，未新增 env。
- 双写：未新增写出口；push manifest 继续沿用既有本地 sidecar（on：本地+远端；shadow：仅本地 `phase=shadow`）。
- shadow 出口：复用既有 push-shadow 退出条件与拆旧日期 2026-12-28（见 `reports/push-shadow-wire-r3-20261224.md`）；本支不新增切流/拆旧。
- 无明写无+理由：无新增表/状态/切流，因本支仅预检探针，避免撞在飞 8531 zstd 接线面。

## 全流程节

- 资源：无新增常驻进程/端口/goroutine/缓存；probe 为一次性命令。
- 生命周期：命令执行完即结束；无后台任务。
- 容量/熔断：未改默认值（0=不限）；未引入估算帽。
- 观察窗口：至 2026-12-24 17:30 CST；UNKNOWN 不报 PASS。

## 新问题节

1. 本执行端无法直接读取 control-plane relay register/frames 与 colab status 文件，因此 zstd/colab 为 UNKNOWN；需控制面或具备权限的 successor 读取 relay-status/frames 与 colab 状态文件后补三值。
2. `lane_notify` 在本租约内不可用（`which lane_notify` 为空），因此未发 lane 通知；主会话可代发。
3. successor：lane新派（或主会话）/ 截止 2026-12-24 17:30 CST，补齐 zstd register 值+frames、push manifest 表/行、colab active 真数+状态文件三值并回写本报告。
