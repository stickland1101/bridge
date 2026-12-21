# Live-shape gate 模板与校验脚本 — 2026-12-18

- Branch: `fix/live-shape-gate-template-20261218`
- Base: `beta` @ `b726996451434e8a772c2defd4bcbaa8b1db556e`
- Status: **DONE** — marker `LIVE-SHAPE-GATE-TEMPLATE-DONE`
- 分支@头（收尾自核）：实现/测试提交 `047dad70e968f9808259be869809ca0f6486f841`；
  本报告提交推送后以 `git ls-remote` + `lane_notify(kind="done", commit=...)` 记录最终头。

Goal: 把 PLAN §4 现网形态门落成仓内可执行件：调研/任务书模板 + 派前校验脚本。
单机制，不改派发/cred 生产逻辑。

## What changed

- `docs/executor-guides/live-shape-gate-template.md`：现网形态门调研/任务书模板，
  包含 Gate0、隔离/克隆配方、假设表（假设/probe 命令/结果）、不变式清单、现网原文包
  清单（调用方脚本/argv/env 键名/HOME/cwd/gitconfig/binary version/sha256）、调用方
  环境表、失败模式表、迁移序表、FAIL_TO_PASS、PASS_TO_PASS、验收与冒烟、收尾与结算、
  新问题节。
- `scripts/validate-live-shape-gate-template.py`：校验脚本。缺任一必填段、必填项或
  出现未标注的 `UNKNOWN` 字面量即 rc=1 并逐条报缺项；齐全 rc=0。允许的标注形态为
  `UNKNOWN[已标注: 原因=...; 证据/补测=...; 负责人=...]`。
- `tests/test_live_shape_gate_template.py`：模板/脚本回归测试（逐段删除必报错、原文包
  逐项缺失报错、未标注 UNKNOWN 逐个报错、标注后允许、CLI 正负向）。
- `Makefile`：新增 `test-live-shape-gate`。
- `docs/executor-guides/README.md`：目录表、写作规则、bundle 文件树登记新模板。
- `internal/docbundle/docbundle_test.go`：回归锚点新增新模板路径，验证文档 bundle
  消费者真实打包到该模板。

## Gate0 与隔离

- hostname `cb81f242833d`（12 位 hex 不单独作为沙箱证明）。
- 正面核验：`/work/bridge` 存在且 `.git` 齐全；`df -Pk /work` 可用
  `109809864 KB`（约 104.7G）≥ 20G。
- rewrite/helper：`git config --get-regexp 'url\..*\.insteadof'` 命中
  `code.stickland.top` <- `github.com`；`credential.helper=!cred-git-helper`。
- `BRIDGE_CRED_*` 只核键名存在性，未回显/落盘任何凭据值。
- 隔离目录：`/work/bridge-live-shape-gate-template-20261218-1257`；
  会话目录：`/tmp/lane-live-shape-gate-template-20261218`；基于 `beta` 隔离 clone。

## FAIL_TO_PASS（先失败后转绿）

1. 用例：模板/校验件尚不存在时先跑回归测试。
   命令：`python3 tests/test_live_shape_gate_template.py`
   修复前失败原文（脱敏，rc=1）：

```text
Traceback (most recent call last):
  File "/work/bridge-live-shape-gate-template-20261218-1257/tests/test_live_shape_gate_template.py", line 20, in <module>
    _spec.loader.exec_module(validator)
...
FileNotFoundError: [Errno 2] No such file or directory: '/work/bridge-live-shape-gate-template-20261218-1257/scripts/validate-live-shape-gate-template.py'
rc=1
```

   修复后结果：`python3 tests/test_live_shape_gate_template.py` 8 tests OK，rc=0。

2. 用例：缺任一必填段 / 含未标注 UNKNOWN 必须非零退出并逐条报缺项。
   修复后结果：见下方「冒烟」第 1 节，正/负向均符合预期（rc=0 / rc=1）。

## PASS_TO_PASS（不弄断清单，均真跑）

```text
$ make test-wip-checkpoint
PASS: docs/executor-guides/wip-checkpoint-template.md: WIP checkpoint template valid
Ran 7 tests in 0.200s
OK
rc=0

$ go test ./internal/docbundle -run TestRepositoryGuideBundle -count=1 -v
=== RUN   TestRepositoryGuideBundle
--- PASS: TestRepositoryGuideBundle (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/docbundle	0.004s
rc=0
```

## 冒烟

1. 模块 `scripts/validate-live-shape-gate-template.py`（脚本真跑一轮，keeper 派前
   校验路径）：
   - 命令：`python3 scripts/validate-live-shape-gate-template.py docs/executor-guides/live-shape-gate-template.md`
     结果原文：`PASS: docs/executor-guides/live-shape-gate-template.md: live-shape gate template valid`，rc=0。
   - 命令：复制模板后在末尾注入 `| A9 | \`probe\` | UNKNOWN |` 再跑同脚本
     结果原文：`FAIL: /tmp/lane-live-shape-gate-template-20261218/final.bfkAXZ/task.md: UNKNOWN without annotation at line 157: | A9 | \`probe\` | UNKNOWN |`，rc=1。
   - 命令：不完整文件（仅 `# missing`）再跑同脚本
     结果原文：输出 14 行 `missing required section: ...`（逐条列出全部必填段），rc=1。
   - 命令：`make test-live-shape-gate`
     结果原文：脚本 PASS + `Ran 8 tests in 0.327s` / `OK`，rc=0。

2. 模块 `docs/executor-guides/live-shape-gate-template.md` + `docs/executor-guides/README.md`
   （纯文档，无服务可启动）：无服务冒烟；替代证据为上面的校验脚本真跑 rc0/rc1，
   以及下方 docbundle 消费者真实打包读取到新模板路径。

3. 模块 `internal/docbundle/docbundle_test.go`（库以调用方形态加载）：
   - 命令：`go test ./internal/docbundle -run TestRepositoryGuideBundle -count=1 -v`
   - 结果原文：`=== RUN   TestRepositoryGuideBundle` / `--- PASS: TestRepositoryGuideBundle (0.00s)` / `PASS` / `ok  	github.com/stickland1101/bridge/internal/docbundle	0.004s`，rc=0。
   - 说明：`Build` 真实扫描 `docs/executor-guides/` 并断言 manifest 含
     `docs/executor-guides/live-shape-gate-template.md`。

## 新问题

无。

LIVE-SHAPE-GATE-TEMPLATE-DONE
