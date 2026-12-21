# DASH-POOLS-EXT JS 修复（D1 / 2026-12-05）

## 目标与边界

本 lane 仅修复 `internal/dash/page.go` 内嵌 JavaScript 的 D1 语法/函数边界缺陷，分支-only；不合入 `main`、不部署、不本地打包 Docker，不修改三池数据采集、启用门语义或 floor 计数口径。

- 远端：`https://github.com/stickland1101/bridge.git`
- 修复分支：`fix/dash-pools-ext-js-20261205`
- 基线：`main` @ `4da252d37d6d231b983ad59d9df3c27e75c91d3c`
- 起点：`feat/dash-pools-ext-20261204` @ `62fb9a63079d937bddb5665950a17c5588109aa3`
- 独立复验：`verify/dash-pools-ext-20261205` @ `6c96a4b65eb593ea4d9ffb9a5acf636a022dfc40`
- 代码检查点：`ccc3e22da1a897c48993ee991c0e340f966f2ec5`

## Gate0

- 已将 `/work/credstage/.git-credentials` 复制到 `~/.config/git/credentials` 与 `~/.git-credentials`，两处权限均为 `600`；凭据内容未打印、未写入报告。
- 使用显式远端 `https://github.com/stickland1101/bridge.git` 执行 `git ls-remote`，返回码为 `0`。
- 核对结果：`main=4da252d37d6d231b983ad59d9df3c27e75c91d3c`、`feat/dash-pools-ext-20261204=62fb9a63079d937bddb5665950a17c5588109aa3`、`verify/dash-pools-ext-20261205=6c96a4b65eb593ea4d9ffb9a5acf636a022dfc40`。
- 工作树从远端修复分支克隆，起点确认是骨架提交 `066b21834d1256390a0da209bf0f9eccb36dbfba`。

## D1 根因

独立复验报告确认第二个内嵌 `<script>` 块存在唯一阻断缺陷：`threePoolFloor.innerHTML=renderFloorSeg(...)` 位于 `renderThreePool` 的闭合括号之后，随后又有一个多余闭合；生成页面脚本因此在 `node --check` 中报 `SyntaxError: Unexpected token 'function'`。这同时使 floor 段赋值落在函数外，无法使用 `renderThreePool` 的 `tp` 参数。

## 修复与回归测试

修复只移动函数边界：将 floor 段赋值放回 `renderThreePool` 末尾，并删除原来位于函数外的多余闭合。三池数据采集、启用门判断和 floor 计数表达式未改变。

新增 `internal/dash/page_script_test.go` hermetic 回归测试。测试从 `Page` 提取全部 `<script>` 块，检查字符串、注释、正则字面量和括号/方括号/花括号边界，并断言 `threePoolFloor.innerHTML=` 位于 `renderThreePool` 函数体内。

修复前证据：在基线 `066b218` 工作树注入同一测试后，命令

```text
go test ./internal/dash -run '^TestPageScriptsAreBalancedAndFloorRendersInsideThreePool$' -count=1 -v
```

返回码 `1`，失败为：`script 2 delimiters invalid: mismatched } at 95190, opened ( at 1`。修复后同一测试返回码 `0`。

## node --check 证据

从修复后的 `internal/dash/page.go` 页面内容提取出 `2` 个 `<script>` 块，分别执行 `/usr/local/bin/node --check`，两个块均返回码 `0`，合计失败 `0`。

## Go 验证

工具链使用从 `go.dev` 下载的官方 `go1.27.4`，安装目录为 `/tmp/go1274`；验证时 `PATH` 将其置前并设置 `GOTOOLCHAIN=local`。

- `go vet ./internal/dash/...`：返回码 `0`。
- `go test ./internal/dash ./internal/sched -count=1`：返回码 `0`；2 个包通过。
- 修复分支 `ccc3e22` 的 `go test ./... -count=1`：返回码 `0`；51 个包通过，失败集为空。
- 独立 `main@4da252d37d6d231b983ad59d9df3c27e75c91d3c` worktree 的 `go test ./... -count=1`：返回码 `0`；51 个包通过，失败集为空。
- 双侧失败集对账：对称差为空。

首轮并行全量运行曾受测试时序影响分别出现 relay/server 单项失败；随后用相同命令重跑，修复分支与 main 均全绿。首轮结果不作为最终裁决依据，也未修改业务代码以规避该时序现象。

## 推送与最终状态

修复和回归测试已提交为 `ccc3e22da1a897c48993ee991c0e340f966f2ec5` 并推送到 `fix/dash-pools-ext-js-20261205`。最终报告随独立报告提交推送；收尾时再次使用显式远端核对该分支头，应为报告提交的最新提交。工作树保持干净。

DASH-POOLS-EXT-JS-FIX-DONE
