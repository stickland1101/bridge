# Executor-Link 第6步 FAIL 缺陷修复报告 (D1-FIX)

- Lane: `fix/executor-link-d1-knownfields-20261207`（分支-only，只修不合）
- 候选分支: `feat/generic-executor-link-20261206` @ `22b284384720fc60d1a971ac717ba0c1fb484ae2`
- 复验报告来源: `verify/generic-executor-link-20261207` @ `53835e5` → `reports/executor-link-step6-20261207.md`（判定 FAIL，缺陷 D1）
- 基线 main（ls-remote 实测）: `c514ff821ee56661005d5dcfdfa4b270be7e2c7f`
- 工作树（租约）: `/work/bridge-executorlink-d1fix-20261207`（全新 clone）
- 远端（显式，未从租约推断）: `https://github.com/stickland1101/bridge.git`
- 落点 backend: pi-remote / provider `gptload` / model `baidu/ernie-5.5-flash-preview:free` / hostname `544bb8063315`
- Go 版本: `go1.27.4 linux/amd64`（官方 tarball，sha256 与 go.dev 公布值一致）
- scratch: 仅本工作树 `.d1scratch/`（未提交）

## Gate0（v3）

1. 凭据就位（不读内容、不打印）：
   - `cp /work/credstage/.git-credentials ~/.git-credentials` 与 `~/.config/git/credentials`，均 `chmod 600`（397B/0600）
   - `git config --global credential.helper store`；user.email/name 填 lane 标识
2. 自证 ls-remote（`GIT_TERMINAL_PROMPT=0`）：
   ```
   c514ff821ee56661005d5dcfdfa4b270be7e2c7f  HEAD
   22b284384720fc60d1a971ac717ba0c1fb484ae2  refs/heads/feat/generic-executor-link-20261206
   c514ff821ee56661005d5dcfdfa4b270be7e2c7f  refs/heads/main
   rc=0
   ```
   - 候选头 == `22b2843` ✓；main 实头 == `c514ff8`（与监督侧一致）✓
3. Go 工具链：系统无 go；`/usr/local/go/bin/go` 不存在；从 `https://go.dev/dl/go1.27.4.linux-amd64.tar.gz` 下载（sha256 `7226736c…24840` 与官方 JSON 一致），解压到 `/usr/local`，`go version` → `go1.27.4 linux/amd64` ✓
4. 骨架空提交推 `fix/executor-link-d1-knownfields-20261207`（从候选头切出）：`0090bbc` push rc=0 ✓（push 通路自证）

Gate0 结论：PASS。

## D1 根因与修复

根因（与复验报告一致）：`internal/executorlink.Load`（executorlink.go:169）用 `yaml.NewDecoder(r).Decode` 未设 `KnownFields(true)`，yaml.v3 默认忽略未知字段，导致含未知字段（如 `bogus_field`）的配置 `check` 静默 rc=0。

修复（仅一处生产代码，2 行）：

```go
dec := yaml.NewDecoder(r)
// 严格模式：未知字段必须报错（fail-closed），不得静默忽略。
dec.KnownFields(true)
if err := dec.Decode(&c); err != nil { ... }
```

- 空输入仍走 `io.EOF` 分支 → 空目标合法（不回归）。
- 既有合法配置样例（`deploy/executor-link.example.yaml`、测试内合法 YAML）仅使用结构体已声明字段（version/targets/name/host/port/user/forwards{remote_port,local_port}/path_mirrors{src,dst}），**无冲突**，无需放宽。

补测试（`internal/executorlink/executorlink_test.go`）：
- `TestLoadRejectsUnknownFields`：顶层 / 目标 / 转发 / 镜像四类未知字段均须 `Load` 返回错误，且错误信息包含字段名。
- `TestLoadValidStillPassesUnderStrict`：含全部已知字段的合法配置在严格模式下仍通过。
- 既有 executorlink 测试全部保留并通过。

## D2 处置

`deploy/offload-keepalive.sh` 在 -R 退役后已无任何 ssh 调用，`ensure_known_hosts 8.219.203.228 22` 成为无对应连接的死 pin。确认全仓 `.sh` 无其他 `8.219.203.228` 引用、`ensure_known_hosts` 在该脚本内无其他调用后，删除整块 host-key pinning 脚手架（注释 + `SCRIPT_DIR`/`source ssh-known-hosts.sh` + `pin_host_key` 函数 + 调用，共 17 行）。

- `bash -n deploy/offload-keepalive.sh` → rc=0 ✓
- 未动 `compose.control.yml`（transcript-sync 默认 IP 属另一 lane，明确不在本 lane 范围）。

## 复现前后证据（真跑二进制）

配置 `.d1scratch/bad3.yaml`：
```yaml
version: 1
targets:
  - name: x
    host: 127.0.0.1
    bogus_field: 123
```

修复前（候选头代码，`bridge-prefix`）：
```
$ bridge executor-link check -config .d1scratch/bad3.yaml
配置 .d1scratch/bad3.yaml 合法（1 个目标）
  - x  127.0.0.1:22  forwards=0 mirrors=0
check rc=0        # 复现：静默接受
```

修复后（`bridge-postfix`）：
```
$ bridge executor-link check -config .d1scratch/bad3.yaml
读取链路配置失败: executorlink: 解析配置: yaml: unmarshal errors:
  line 5: field bogus_field not found in type executorlink.Target
check rc=1        # 修复：报错且指明未知字段 bogus_field
```

合法配置（`deploy/executor-link.example.yaml`）：
```
修复前: 配置 ... 合法（1 个目标）  rc=0
修复后: 配置 ... 合法（1 个目标）  rc=0   # 不回归
```

空目标 run（`.d1scratch/empty.yaml`，`timeout 5`）：
```
修复前: executor-link: 无目标，空转（健康）…  rc=124
修复后: executor-link: 无目标，空转（健康）…  rc=124   # 空转健康不回归
```

## 定向验证

```
$ go test ./internal/executorlink/...   → ok  rc=0
$ go test ./cmd/bridge/...               → ok  rc=0
$ go build ./...                         → rc=0（无输出）
$ go vet ./internal/executorlink/...     → rc=0（无告警）
```

## 双侧对账（同环境 `go test ./...`）

| 侧 | 提交 | 包数(ok) | FAIL | no-test-files | 总包行 | EXIT |
|---|---|---|---|---|---|---|
| 基线（修复前） | `22b2843` | 48 | 0 | 4 | 52 | 0 |
| 修复后 | `e6a4980` | 48 | 0 | 4 | 52 | 0 |

- 两侧 `grep -E '^(FAIL|--- FAIL|panic)'` 均空；失败集 = {} 双侧。
- 对称差 |{} Δ {}| = **0** ✓（无单侧失败，无需 flake 隔离重跑）。
- 日志：`.d1scratch/base-test.log`、`.d1scratch/fix-test.log`。

## 文件清单分类（相对候选头 22b2843）

| 文件 | 分类 | 说明 |
|---|---|---|
| `internal/executorlink/executorlink.go` | 生产代码（D1） | `Load` 增加 `dec.KnownFields(true)`（+2 行） |
| `internal/executorlink/executorlink_test.go` | 测试（D1） | 未知字段被拒 + 合法配置仍通过（+58 行） |
| `deploy/offload-keepalive.sh` | 部署脚本（D2） | 删除死 host-key pin 脚手架（-17 行） |
| `reports/executor-link-d1-fix-20261207.md` | 文档（本报告） | 本文件 |

- 未改 sched/probe/spec/启用门；未改候选既有逻辑（除 D1/D2）；未合 main；未部署/重启；未本地打包 Docker。
- `git diff --stat 22b2843..HEAD`（不含本报告）：3 文件，+60 / -17。

## 结论

D1 阻断缺陷已修复：严格解码生效，未知字段 fail-closed（check rc=1 且指明字段），合法配置与空目标空转均不回归；D2 死 pin 已清理且语法通过；定向全过、双侧对账对称差 0。分支-only，未合 main。

EXECUTOR-LINK-D1-FIX-DONE