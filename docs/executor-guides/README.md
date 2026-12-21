# Executor 执行路径指南（租约可见文档）

状态：2026-12-16 建立。目标读者是**在临时租约上执行任务的 lane**，不是控制面
主会话。这里放“一条任务怎么在 executor/租约上跑完”的可复用路径，而不是 Muse
workspace 里的计划草稿或任务书全文。

## 为什么需要这个目录

`executor-*.md` 一类 PLAN 文档原先只存在于 Muse workspace。租约上的 lane 只能
看到自己 clone 的仓库（或 bootstrap 显式 staging 的文件），因此同一份执行路径
在 5232/5234/5236 三次任务里都不可见，任务书只能反复内嵌 recap。结果是：

- 每个任务书都要复制粘贴先决条件、隔离规则和验收口径；
- 文档一改，旧任务书就过期，lane 却无法读源文档；
- 租约迁移/重派后，执行路径的知识随会话丢失。

本目录把**可公开进私仓**的执行路径模板与示例放进仓库。只要 lane 能 clone
`bridge`，就能在租约上直接读；尚未 clone 的新租约由 keeper 用
`bridge docs bundle` 生成 staging payload（见下）。

> 边界：这里只建通道和模板，**不搬运 Muse 私有内容**。不要把任务书全文、
> 个人上下文、凭据、内网地址或未去敏日志复制进来。需要保密的材料留在原处，
> 在文档里写“引用/由 keeper 提供”，而不是贴内容。

## 目录约定

| 文件 | 用途 |
| --- | --- |
| `README.md` | 本说明：可见性边界、写作规则、bundle 消费方式 |
| `execution-path-template.md` | 新执行路径指南的模板（复制后填写） |
| `wip-checkpoint-template.md` | 修改类任务书模板：≤15min checkpoint 推 WIP 分支/等价持久化 + 迁移恢复步骤（校验见 `scripts/validate-wip-checkpoint-template.py`） |
| `live-shape-gate-template.md` | 现网形态门调研/任务书模板：假设表、不变式、现网原文包、调用方环境/失败模式/迁移序三表、FAIL_TO_PASS/PASS_TO_PASS、冒烟与结算（校验见 `scripts/validate-live-shape-gate-template.py`） |
| `executor-docs-on-lease.md` | 示例：lane 在租约上读取/打包本目录 |

文件名遵循 `executor-<主题>.md`；模板本身固定叫
`execution-path-template.md`。所有文件必须是可以进私仓的 Markdown。

## 写作规则

1. **先写边界**：适用任务、不适用任务、前置条件；不要假设 lane 能看到 Muse
   会话或控制面文件系统。
2. **Gate0 要可正面验证**：不要只写“hostname 是 12 位 hex 就安全”。至少同时
   检查 `/work`、磁盘余量、executor 状态/任务环境，并说明失败时零写入 +
   `lane_notify(blocked)`。
3. **隔离路径写全**：clone 目录、会话临时目录、凭据来源（capability broker /
   helper）和“禁匿名克隆私仓”的约束。隔离 worktree 要写 **WIP checkpoint**
   约定：小步提交并推自己的分支，或至少显式声明 `BRIDGE_PRESERVE_DIRS`。
4. **步骤可复制**：命令用代码块；分支、基线、验收命令写具体值；不要写
   “按需处理”这类不可验收的句子。
5. **验收与回滚**：相关测试、可复现证据、推送后 `ls-remote` 核头、失败时的
   回滚/上报路径。
6. **不写秘密**：token、cookie、私钥、个人邮箱、内网 IP、未去敏日志一律不
   进本目录。示例用 `<placeholder>` 或环境变量名。
7. **现网形态门先有证据**：调研/修改任务书必须用
   `live-shape-gate-template.md`，填齐假设表、不变式、现网原文包清单、调用方环境/
   失败模式/迁移序三表与 FAIL_TO_PASS/PASS_TO_PASS，并在派发前跑校验脚本。

## 租约上怎么读

有仓库 checkout 时（最常见）：

```bash
cd /work/<lane>/repo
sed -n '1,160p' docs/executor-guides/README.md
ls docs/executor-guides/
```

新租约还没有 checkout，或 bootstrap 需要把文档一起投送时，用单二进制生成
bundle：

```bash
bridge docs bundle \
  -dir docs/executor-guides \
  -out /work/<lane>/executor-docs-stage \
  -json
```

输出目录形状：

```text
executor-docs-stage/
├── manifest.json
└── docs/executor-guides/
    ├── README.md
    ├── execution-path-template.md
    ├── live-shape-gate-template.md
    ├── wip-checkpoint-template.md
    └── executor-docs-on-lease.md
```

`manifest.json` 只含仓库相对路径（`docs/executor-guides/...`）、sha256 和
大小，不含绝对路径或文件内容：

```json
{
  "version": 1,
  "prefix": "docs/executor-guides",
  "files": [
    {
      "logicalPath": "docs/executor-guides/README.md",
      "sha256": "<64-hex>",
      "size": 1234
    }
  ],
  "hash": "<64-hex>"
}
```

`-out` 会把源文件重新 hash 后复制；如果 `Build` 之后源文件被改过，命令失败，
不会发布“manifest 与内容不一致”的 staging。只打印 manifest 时省略 `-out`。

## Keeper 侧接入（后续）

当前分支只交付 bridge 侧机制与文档。colab-lab 的
`harness/staging_bundle.py` 仍只下发 `okx_hygiene.py`；把本目录纳入 bootstrap
需要 keeper 侧另开分支，建议二选一：

- 在渲染 bootstrap 前运行 `bridge docs bundle -dir ... -out ...`，把输出目录
  压进 staging；
- 或把本目录加入 `staged_harness_modules`/对应的 docs 源清单，复用现有
  `stage_harness_modules` 的 base64 + sha256 自检。

无论哪种，都要在租约侧留下 `manifest.json` 可读、`docs/executor-guides/`
可 `cat` 的证据；详细交接见 `reports/executor-docs-visibility-20261216.md`。
