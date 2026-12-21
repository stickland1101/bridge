# Windows exe 打包（剥离目录/单元/勾选）

- 仓库：`github.com/stickland1101/bridge`
- 分支：`fix/executor-exe-unit-20261214`
- 剥离基线：`9ad19bb`（4909 已结算的 exe 单元实现）
- beta 现场：开工时 `159addb`，收尾 `ls-remote` 已前进到 `401a005`（cred-ingress 合入；`4907` 仍是祖先）
- 范围：只推本分支；未合 beta/main，未部署

## 1. 为什么剥离

用户 19:15 纠正：exe 只是打包形式，不在执行端加目录 / 单元 / 勾选项。
4909 的 exe 单元（catalog + 内置 `windows` profile + manifest + 勾选测试）
不合口径，因此在同一分支上剥离，只保留 **Windows exe 构建产物 + SHA-256
校验和**，注册命令继续使用该 exe（4907 已合入 beta 的 PowerShell tab /
install-bridge.ps1 契约不变）。

## 2. 剥离清单（相对 9ad19bb）

| 文件 | 处置 |
| --- | --- |
| `internal/dash/executor_install.go` | 还原为 beta 版本：删除 `artifacts/bridge-windows-amd64.json` catalog 项与内置 `windows` profile |
| `internal/dash/executor_exe_unit_test.go` | 删除：目录/单元/勾选/save/安装器契约测试 |
| `deploy/executor/manifests/artifacts/bridge-windows-amd64.json` | 删除：exe 执行端单元 manifest |
| `docs/executor-exe-windows.md` | 删除：一等执行端单元文档 |
| `docs/windows-serve.md` | 删除“执行端目录：exe 作为一等单元…可勾选”段落；保留构建/SHA256SUMS/CI 口径 |
| `.github/workflows/windows-build.yml` | 注释不再引用已删文档 |
| `reports/executor-exe-unit-20261214.md` | 改写为本剥离报告 |

## 3. 保留内容（exe 打包）

| 文件 | 保留改动 |
| --- | --- |
| `scripts/build-windows.sh` | `ARCHES`；每个 exe 的 `.exe.sha256` sidecar + 聚合 `SHA256SUMS` |
| `Makefile` | `windows-dist` 支持 `WINDOWS_ARCHES` |
| `.github/workflows/windows-build.yml` | main push 只出 amd64、`VERSION=7 位短 SHA`；tag/手动出 amd64+arm64；`sha256sum -c SHA256SUMS`；只上传 artifact，不建 release |
| `.cnb.yml` | `windows-exe-main-push` 与手动触发：构建 amd64 + vet + 校验 + `oras push` 到仓库内网 CNB OCI 制品 |
| `deploy/windows/install-bridge.ps1` | 仅保留资产来源 env 扩展（`BRIDGE_ENROLL_NAME` / `BRIDGE_RELEASE_BASE` / `BRIDGE_DOWNLOAD_URL`），供内网镜像真机验收；注册命令仍走 4907 的 exe 下载 + SHA-256 校验 |
| `docs/windows-serve.md` §9 | 构建产物 / `SHA256SUMS` / CI 口径 |

注册命令未改语义：dash 的 Windows (PowerShell) tab → `install-bridge.ps1` →
下载 `bridge-windows-amd64.exe` 并校验 SHA-256（不匹配即中止）→ 兑换 → 计划任务。

## 4. 回测（Linux 交叉编译，go1.27.5）

隔离目录：`/work/bridge-exe-strip-executor-exe-strip-20261214/repo`；
工具链/缓存：`/tmp/lane-executor-exe-strip-20261214/`。

| 项 | 命令 | 结果 |
| --- | --- | --- |
| Windows amd64 编译 | `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` | exit 0 |
| Windows amd64 vet | `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...` | exit 0 |
| amd64 产物构建 | `ARCHES=amd64 VERSION=$(git rev-parse --short=7 HEAD) bash scripts/build-windows.sh` | exit 0，13M exe + sidecar + SHA256SUMS |
| 校验和自检 | `cd dist/windows && sha256sum -c SHA256SUMS` | `bridge-windows-amd64.exe: OK` |
| 全量单测 | `go test -count=1 ./...` | **56 ok / 0 FAIL** |

产物（`VERSION=9ad19bb`）：

```
sha256(bridge-windows-amd64.exe) = 63a95079bfafa872c0ecae4d8a5889ab87d239d7f44e6db759946e72b7b6015a
dist/windows/bridge-windows-amd64.exe.sha256 = 同值（首字段）
```

## 5. 与 beta 的集成注意

`401a005` 上做只读三方试合并（`git merge-tree`）时，`deploy/windows/install-bridge.ps1`
有 1 处内容冲突：本分支（基于 `4a01bff`）和 beta（`e9fe2c5`）都在同一位置新增了
`$env:BRIDGE_ENROLL_CODE` / `$env:BRIDGE_ENROLL_SERVER` 回落，本分支额外多 3 行
资产来源 env。解法：取本分支版本（是 beta 版本的超集），或在 rebase 时把这段
去重后保留 3 行扩展。`docs/windows-serve.md` 自动合并。

本 lane 未做 rebase（会改写已推提交，需 force push），按规则不强推；分支头是
`9ad19bb` 的线性后继，直接非 force 推送。

## 6. 回滚

不合入即无影响；合入后 `git revert <merge>`。构建链仅影响 CI 制品
（workflow artifact / 内网 CNB OCI），不写线上配置、不发布会。
