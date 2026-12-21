# bridge 干净 merge 批 AR → beta 结算报告（2026-12-19）

- Lane: `fix/merge-bridge-batch-ar-20261219`
- Marker: `MERGE-BRIDGE-BATCH-AR-DONE`
- 仓库: `bridge`，隔离 worktree `/work/bridge-merge-ar-0433`（会话 `/tmp/lane-merge-bridge-batch-ar-0433`）
- 基线: `origin/beta` @ `386e417`（Merge fix/deploy-spawn-loss-20261219）
- 只合 beta，未提升 main。

## 1. Gate0（正面核验）

- `/work` 存在；`/work/bridge` 为 git 仓，remote origin 指向 broker。
- `url.*.insteadOf` 指向 `https://code.stickland.top/v1/cred/v1/git/git/github/`（另含 cnb 两项）。
- credential helper: `!cred-git-helper`。
- 磁盘: overlay 108G，可用 107G（≥20G）。
- hostname 为容器 ID（12-hex），按规则不以它单独判定沙箱；以上正面核验通过。

## 2. 候选逐支核验（祖先/独有/ls-remote/冒烟节）

| 候选 | 远端头（ls-remote） | 合并前祖先？ | 独有提交 | 冒烟节 | 处置 |
|---|---|---|---|---|---|
| 6313 `fix/relay-entrypoint-root-test-20261219` | `70f0a591cf1d8fd5e19fafc0205eb2e717e02c59` | 否（beta 前 9 / 独有 1） | `70f0a59` | 有：`reports/relay-entrypoint-root-test-20261219.md` §3 真二进制冒烟（entrypoint pid/端口探活、不可读目录 fail-loud） | 合并 |
| 6135 `fix/pi-acp-initialize-smoke-20261218` | 远端 ref 已不存在；本地对象 `5afbbb5` | 是（`merge-base --is-ancestor 5afbbb5 origin/beta` rc=0） | 0（已含于 beta） | 有：`reports/pi-acp-initialize-smoke-20261218.md`（beta 内） | no-op，入清理清单 |
| 6149 `cred-install-rewrite` | `fix/cred-install-rewrite-20261218` = `d0f032158c15bbd77d0ae9bdceec2e5a6fa88b08`（另有 `-rebased-beta` = `63ce06c`） | 否（beta 前 311 / 独有 2） | `2d66905`、`d0f0321` | 有：`reports/cred-install-rewrite-20261218.md` §8 真二进制 install/doctor/refresh-lane | 合并 `d0f0321` |

说明：6149 远端存在两个同源 ref。该支结算报告 §10 明确交付分支为
`fix/cred-install-rewrite-20261218`（头 `2d66905`，报告提交 `d0f0321`），故以
ls-remote 核实的 `d0f0321` 为合入头；`-rebased-beta`（`63ce06c`）为辅助 ref，
含额外 2 个非本刀提交，未合入。

## 3. 合并结果（隔离 worktree，未强解冲突）

- 6313: 干净合并 → `8d2b503`（Merge fix/relay-entrypoint-root-test-20261219）。
- 6135: 已祖先，no-op。
- 6149: 干净合并（ort 自动合并 `internal/credtools/{install,doctor,credtools_test}.go`）→ `fe63d8c`（Merge fix/cred-install-rewrite-20261218）。
- 合后确认三个候选头均为 HEAD 祖先（rc=0）。

## 4. 合后目标头构建/关键包测试

```text
go build ./...                                          rc=0
go test ./cmd/bridge ./internal/credtools ./internal/credgate -count=1
ok  github.com/stickland1101/bridge/cmd/bridge      38.851s
ok  github.com/stickland1101/bridge/internal/credtools  3.221s
ok  github.com/stickland1101/bridge/internal/credgate   0.152s
rc=0
```

## 5. 冒烟（真实二进制/真实入口，非 unit/build/vet）

### 5.1 relay entrypoint（受影响：`cmd/bridge` relay + `deploy/docker/entrypoint-relay.sh`）

```bash
go build -o $SESS/bin/bridge ./cmd/bridge
RELAY_TOKEN=0123456789abcdef0123456789abcdef \
RELAY_BACKENDS=colab=127.0.0.1:47601 RELAY_LISTEN=127.0.0.1:49935 \
BRIDGE_BIN=$SESS/bin/bridge timeout 8 sh deploy/docker/entrypoint-relay.sh
```

原始结果（脱敏）：

```text
backend_port_47601_connect=yes
relay_port_49935_connect=yes
2026-12-18T20:52:24Z relay-entrypoint: starting listen=127.0.0.1:49935 backends=1 max_conns=default token_len=32
2026/12/18 20:52:24 relay backend colab -> 127.0.0.1:47601
2026/12/18 20:52:24 relay register listening on 127.0.0.1:49935
entrypoint_rc=124   # timeout 8s 主动结束，端口已真实监听并 connect 成功
```

### 5.2 cred install（受影响：`cmd/bridge` + `internal/credtools`）

```bash
env -i HOME=$SESS/home-install PATH=$SESS/bin:/usr/local/bin:/usr/bin:/bin \
  $SESS/bin/bridge cred install -dir $SESS/bin-install
```

原始结果（脱敏）：`rc=0`，stdout 含 `installed .../cred-git-helper`、
`installed .../cred-lease`、`CRED-INSTALL-OK dir=... bridge=...`。
随后隔离 HOME 内：`credential.helper = !cred-git-helper`；
github insteadOf 两项指向 `https://code.stickland.top/v1/cred/v1/git/git/github/`；
`git ls-remote --get-url https://github.com/stickland1101/bridge.git` =
`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。

### 5.3 cred doctor（受影响：`internal/credtools`）

```bash
env -i HOME=$SESS/home-install PATH=$SESS/bin-install:/usr/local/bin:/usr/bin:/bin \
  $SESS/bin/bridge cred doctor -capability-only -no-broker
```

原始结果（脱敏）：`rc=0`，`mode=bootstrap (ready=true)`；
`helpers`/`gitconfig`/`broker-remote`/`staged-pat`/`static-token-env`/`version` 均 `[ok]`。

### 5.4 cred refresh-lane（受影响：`internal/credgate`）

```bash
env -i HOME=$SESS/home-install PATH=$SESS/bin-install:$SESS/bin:/usr/local/bin:/usr/bin:/bin \
  $SESS/bin/bridge cred refresh-lane -json -bridge-path $SESS/bin/bridge \
  -install-dir $SESS/bin-install -staged-dir $SESS/staged-refresh
```

原始结果（脱敏）：`rc=0`，`"result":"ok"`、`"shims_ok":true`、
`"gitconfig_ok":true`、`"git_remote_rewrite":1`、`"git_remote_rewrite_ok":true`、
`"git_rewrite_proof":"sha256:b28cec2d4393cd9e686b32252dc7f9c55f1cec9b783caee9c02144f95e269ddd"`。

## 6. 源支删除尝试（403 清单，不重试不绕）

| 源支 | 结果 |
|---|---|
| `fix/relay-entrypoint-root-test-20261219` | `git push origin --delete` → HTTP 403（curl 22），rc=1 |
| `fix/cred-install-rewrite-20261218` | `git push origin --delete` → HTTP 403（curl 22），rc=1 |
| `fix/pi-acp-initialize-smoke-20261218` | 远端 ref 已不存在，无需删除（清理清单） |

## 7. beta / main

- beta 为快进合入本批；main 未动、未提升。
- 合批后 `origin/main...HEAD` 计数 main-only=1 / beta-only=1712（main 不领先本批）。

## 8. 新问题

无。

## 9. 交付核头

- 合批代码头（报告前）：`fe63d8c40e7d263dfc47ef184448254fc94babb5`
- beta 新头 = 本报告提交；push 后以
  `git ls-remote origin refs/heads/beta` 自核（结果见最终 lane_notify）。

`MERGE-BRIDGE-BATCH-AR-DONE`
