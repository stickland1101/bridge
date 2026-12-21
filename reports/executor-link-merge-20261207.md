# executor-link 合入报告（merge lane）20261207

- 角色：executor-link 合入 lane，唯一 main 写者
- 远端（显式）：`https://github.com/stickland1101/bridge.git`
- 工作克隆：`/work/bridge/lane-el-20261207/repo`（独立克隆，不触碰他人 lane 工作区）
- Go：go1.27.4 linux/amd64（`/usr/local/go/bin`，go.mod 要求 `go 1.27`，无需安装）

## 0. Gate0

| 项 | 结果 |
| --- | --- |
| `/work/credstage/.git-credentials` | 在位，`stat` = 397B / 0600（只 stat，未读取/未打印内容） |
| 凭据安装 | 复制到 `~/.config/git/credentials` 与 `~/.git-credentials`（均 600），`credential.helper=store` |
| `GIT_TERMINAL_PROMPT=0 git ls-remote` | rc=0（自证连通） |
| 远端三头核对 | main `c514ff821ee56661005d5dcfdfa4b270be7e2c7f`；fix/executor-link-d1-knownfields-20261207 `c23f7914b27b909ab5a6f0d3633b9f74d80e16ae`；feat/generic-executor-link-20261206 `22b284384720fc60d1a971ac717ba0c1fb484ae2` —— 与前提一致，main 未漂移 |
| 附加回读 | verify/executor-link-d1-20261207 `64764ffb7c62e8349e16789f5b2b95d94d8b3624`（与第 6 步复验一致） |
| Go 工具链 | go1.27.4 可用（无需装包） |

## 1. 合入拓扑

```
main@c514ff8 ──┐
               ├── merge/executor-link-20261207
21a94cd (空骨架)┘        │
                          └── 9ba8e9e  Merge fix/executor-link-d1-knownfields-20261207
                               ├── 父1 21a94cd（tree == main@c514ff8 tree 68a0f5b）
                               └── 父2 c23f791（candidate 头）
```

- 骨架提交 `21a94cd`：`chore(merge): open merge skeleton`，空提交自 main 切，推送成功即写权限自证。
- 合入提交 `9ba8e9e`：`git merge --no-ff --no-commit`，双亲保留（`git rev-list --parents -1` = `9ba8e9e 21a94cd c23f791`）。
- **冲突：0**。自动合并干净，无任何冲突需要解决（未做人工解冲突，也未改一行候选代码）。
- 唯一提示性 grep 命中（`reports/dash-nodata-fields-fix-20261206.md` 里的 `<<<<<<<` 字样）为 main 上既有的历史报告文本，`git diff main..merge` 未触及该文件，非本刀产物。
- merge-base = `c063c1146364ed04a368efcddcfcaa2f25e9ed0a`；main 在 merge-base 之后有 10 个提交（dash producers / dash vet structtag），候选侧 15 个提交。
- 合并后相对 main 的变更面（16 文件，+1505/-130）：`internal/executorlink/*`、`cmd/bridge/executorlink.go`、`cmd/bridge/main.go`、`deploy/executor-link.example.yaml`、`deploy/offload-keepalive.sh`、`deploy/docker/*`（含删除 `entrypoint-path-mirror.sh`）、`.github/workflows/go-test.yml`、4 份 reports。

## 2. 完整门（未收窄）

| 门 | 合并前（main 内容，HEAD 21a94cd，tree 68a0f5b） | 合并后（HEAD 9ba8e9e，tree 237ff9d） |
| --- | --- | --- |
| `go vet ./...` | rc=0 | rc=0 |
| `go test ./...` | rc=0，47 ok / 4 无测试文件 / 0 FAIL | rc=0，48 ok / 4 无测试文件 / 0 FAIL |
| 包集合 | 51 个包 | 52 个包 |

证据：`reports/pre-vet.log`、`reports/pre-full-test.log`、`reports/post-vet.log`、`reports/post-full-test.log`（lane 目录）。

### 2.1 双侧对账

- 失败集：pre ∅，post ∅ → **对称差 = 0**。
- 逐包结果对比：pre 的 51 个包在 post 中全部 OK，无任何 OK→FAIL 或 FAIL→OK 翻转。
- 包集合对称差 = `{github.com/stickland1101/bridge/internal/executorlink}`（候选新增包，预期内，非回归）。
- 因此无需隔离配对复跑证伪 flake；本刀未使用 sleep / retry / `t.Skip` / 放宽断言。
- 备注：`internal/server` 的 `TestSnapshotSessionTreeIncludesSelfGroupedDescendant` 历史上为环境型 flake（第 6 步 V3 已隔离配对 200 次取证），本刀双侧各 1 次全量均通过，未触发。

## 3. D1 复核（合并头二进制，快速）

二进制：`go build ./cmd/bridge` → `bin/bridge-merge`；配置取自 `/work/bridge/cfg/*.yaml`。

| 用例 | 期望 | 实测 |
| --- | --- | --- |
| 顶层未知字段 `unknown-top` | rc=1 且点名 | rc=1，`line 2: field bogus_field not found in type executorlink.Config` |
| 目标未知字段 `unknown-target` | rc=1 且点名 | rc=1，`line 5: field bogus_target_field not found in type executorlink.Target` |
| forward 未知字段 `unknown-forward` | rc=1 且点名 | rc=1，`line 8: field bogus_forward_field not found in type executorlink.Forward` |
| mirror 未知字段 `unknown-mirror` | rc=1 且点名 | rc=1，`line 8: field bogus_mirror_field not found in type executorlink.PathMirror` |
| 合法配置 `valid` | rc=0 | rc=0，`合法（1 个目标）exec-a 10.0.0.5:2222 forwards=1 mirrors=1` |
| 空配置 `empty`（check） | rc=0 | rc=0，`无目标（服务将空转且健康）` |
| 空配置 `empty`（run, timeout 5） | rc=124 空转健康 | rc=124，stderr 打印 `executor-link: 无目标，空转（健康）` |

落点复核：`internal/executorlink/executorlink.go:173` `dec.KnownFields(true)`（严格模式 fail-closed，EOF 视为合法空配置）。

证据：`reports/d1-recheck.log`。

辅助静态门：`bash -n` 全仓 76 个 `.sh` → 0 语法失败。

## 4. 边界（明确不在本刀处理）

- `transcript-sync` 侧仍默认写死旧执行端 `8.219.203.228`：`deploy/claude-transcript-sync.py:37`、`deploy/docker/control.env.example:13-14`、`deploy/docker/compose.control.yml:292`、`deploy/codeg-mcp-relay.py:156`。属**合入后跟进项**，本刀不动。
- 本刀只做合入 + 全量门 + 对账 + D1 快速复核，不做 transcript-sync 去硬编码、不改 live 部署。
- 候选已完成的清理（退役 tunnel/path-mirror 写死、`offload-keepalive.sh` 去 host-key pin）随合入进入 main，无额外动作。

## 5. 远端状态

- `merge/executor-link-20261207` = `9ba8e9e0d4cdfc8e6c5a876877238c8ea305ffbf`（含本报告）。
- 对账全绿后 main 快进到 `0fb6249`（= 合入头 `9ba8e9e` + 本报告提交，无 force-push），远端回读 main 头一致。

EXECUTOR-LINK-MERGE-DONE