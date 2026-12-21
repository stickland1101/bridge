# 现网形态门调研 / 任务书模板（Live-Shape Gate）

- 状态：active（2026-12-18）
- 适用任务：需要把“现网形态门”落成可执行证据的调研/修改类 lane 任务书
- 不适用：纯概念讨论、没有现网调用方/原文证据的设想稿
- 维护者/来源：`docs/executor-guides/live-shape-gate-template.md`；校验脚本
  `scripts/validate-live-shape-gate-template.py`
- 派前校验：keeper 在派发前必须真跑
  `python3 scripts/validate-live-shape-gate-template.py <任务书.md>`，rc0 才可派发。

> 使用方式：复制本文件作为调研/任务书正文，替换 `<...>` 占位符，但不得删除任何
> 必填段、表头或必填项。任何未知值不得裸写：必须紧跟标注，格式为
> `UNKNOWN[已标注: 原因=...; 证据/补测=...; 负责人=...]`；校验脚本遇到未标注的
> 该字面量即非零退出并逐条报缺项。单机制边界：只新增模板与校验件，不改派发/cred
> 生产逻辑。

## 1. 目标与边界

- 目标：让实现前先拿到现网调用方形态、原文证据与可复现失败，再按迁移序落地。
- 边界：本任务只改 `<允许修改路径>`；不改派发/credential broker 生产逻辑；不部署、
  不重启生产、不直推 `main`/`beta`、不删他人分支。
- 目标分支：`<fix-branch>`（基于 `beta` @ `<base-sha>`）；只推本分支，合入目标 `beta`。

## 2. Gate0（正面核验落点）

```bash
hostname
test -d /work && test -d /work/<目标仓> && test -d /work/<目标仓>/.git
df -h /work
git config --get-regexp 'url\..*\.insteadof'
git config --get credential.helper
# 只核键名存在性，绝不 echo/落盘凭据值：
env | grep -o '^BRIDGE_CRED_[A-Za-z0-9_]*' | sort
```

要求（任一失败即零写入并 `lane_notify(kind="blocked", ...)`，写明现象/证据/影响/建议）：

- 12 位 hex hostname 不能单独证明沙箱：必须正面核验 `/work/<目标仓>` 存在且
  `.git` 齐全。
- `df -h /work` 可用空间 `< 20G` 时拒绝开工。
- 必须确认 GitHub（`github.com`）到 broker（`code.stickland.top`）的 `insteadOf`
  rewrite 与 `credential.helper` 存在；缺失时先手动补 rewrite 再继续隔离克隆，
  禁止匿名直连 `github.com` 克隆私仓。
- 凭据只检查 `BRIDGE_CRED_*` 键存在性，凭据值永不回显、永不落盘。

## 3. 隔离目录与克隆配方

```bash
STAMP=$(date -u +%Y%m%d-%H%M)
ISO=/work/<目标仓>-<branch-short>-$STAMP          # 唯一后缀（分支名 + 日期时分）
SESS=/tmp/lane-<branch-short>                    # 会话专属临时目录
mkdir -p "$SESS"
git config --global --get-regexp 'url\..*\.insteadof'
git config --global --get credential.helper
# 只核 BRIDGE_CRED_* 键存在性，绝不回显/落盘凭据值：
env | grep -o '^BRIDGE_CRED_[A-Za-z0-9_]*' | sort
# 缺失 rewrite 时手动补齐（私有仓禁止匿名直连 github.com）：
git config --global \
  url."https://code.stickland.top/v1/cred/v1/git/git/github/".insteadOf \
  "https://github.com/"
git clone --single-branch --branch beta \
  https://code.stickland.top/v1/cred/v1/git/git/github/<owner>/<repo>.git "$ISO"
cd "$ISO" && git switch -c <fix-branch>
```

- 必须使用唯一后缀的隔离目录/会话目录，禁止共用他人或控制面的 checkout。
- 上下文纪律：禁止全量读取 `reports/`、大文件或整仓；用 `rg` 定位 + 小段 `sed`；
  30 分钟内推送 checkpoint 分支；结论尽早落盘。
- 只推本分支；不直推 `main`；不删他人分支。

## 4. 假设表

| 假设 | probe 命令 | 结果 |
| --- | --- | --- |
| A1: `<现网调用方假设>` | `<可复制 probe 命令>` | `<结果原文（脱敏，含 rc/状态码）>` |
| A2: `<环境/配置假设>` | `<可复制 probe 命令>` | `<结果原文（脱敏，含 rc/状态码）>` |

## 5. 不变式清单

- [ ] INV-1: `<不可破坏的不变式，例如现网调用方 argv/env/cwd 形态不变>`
- [ ] INV-2: `<单机制边界，例如不改派发/cred 生产逻辑>`
- [ ] INV-3: `<凭据只出现键名，不出现值/指纹>`

## 6. 现网原文包清单

| 项 | 现网原文 / 证据 |
| --- | --- |
| 调用方脚本 | `<调用方脚本路径/调用原文>` |
| argv | `<原始 argv（脱敏）>` |
| env 键名 | `<仅 env 键名清单，不含值>` |
| HOME | `<原值>` |
| cwd | `<原值>` |
| gitconfig | `<相关 gitconfig 原文（脱敏）>` |
| binary version | `<二进制 version 输出原文>` |
| 二进制 sha256 | `<二进制 sha256 原文>` |

## 7. 调用方环境表

| 调用方 | 环境（OS/用户/HOME/cwd/凭据/版本） | 证据 |
| --- | --- | --- |
| `<脚本/服务/库调用方>` | `<OS/用户/HOME/cwd/凭据来源/版本原文>` | `<原文路径或命令输出>` |

## 8. 失败模式表

| 失败模式 | 触发条件 | 现象/错误原文（脱敏，含 rc） | 影响 | 防线/验收 |
| --- | --- | --- | --- | --- |
| `<失败模式>` | `<触发条件>` | `<错误原文（脱敏，含 rc/状态码）>` | `<影响面>` | `<防线与验收命令>` |

## 9. 迁移序表

| 顺序 | 步骤/变更 | 前置条件 | 校验/回滚 |
| --- | --- | --- | --- |
| 1 | `<步骤>` | `<前置条件>` | `<校验命令/回滚>` |
| 2 | `<步骤>` | `<前置条件>` | `<校验命令/回滚>` |

## 10. FAIL_TO_PASS（先写现网先失败，修后转绿）

| 用例 | 命令 | 修复前失败原文（脱敏，含 rc/状态码） | 修复后结果 |
| --- | --- | --- | --- |
| `<用例>` | `<可复制命令>` | `<失败原文（脱敏，含 rc/状态码）>` | `<PASS/转绿>` |

- 必须先真跑并记录失败原文，再修改实现；修复后同一命令必须转绿，未标注未知值不算 PASS。

## 11. PASS_TO_PASS（不弄断清单）

| 用例 | 命令 | 真跑结果（含 rc） |
| --- | --- | --- |
| `<既有用例>` | `<可复制命令>` | `<PASS 原文（脱敏，含 rc）>` |

- 逐条列出不弄断项并真跑；结果写原文（脱敏，含 rc/状态码）。

## 12. 验收与冒烟

- 冒烟：每个修改模块至少真跑一遍最接近现网的最小关键路径（服务真启动探活/CLI
  真执行/接口真调用/UI 真打开关键页/脚本真跑一轮/库以调用方形态加载）；仅
  unit/build/vet/typecheck 不算。
- 结算必须附「冒烟」节：模块 + 确切命令 + 结果原文（脱敏，含 rc/状态码）；跑不了
  写清原因 + 替代证据 + 待谁补；纯文档注明无冒烟。
- 配置改动须验消费者真加载。
- 校验脚本：`python3 scripts/validate-live-shape-gate-template.py <任务书.md>`；
  缺任一必填段或含未标注未知字面量即非零退出并逐条报缺项，齐全 rc0。

## 13. 收尾与结算报告

- 只推 `<fix-branch>`；合入目标 `beta`；不直推 `main`；不删他人分支；30 分钟内
  推送 checkpoint 分支。
- 发现新问题立即 `lane_notify(kind="blocked"|"milestone", ...)`，内容包含
  现象/证据/影响/建议 executor 段。
- 结算报告必须包含：分支@头（`git ls-remote origin refs/heads/<fix-branch>` 自核）、
  marker、测试、冒烟、新问题；`lane_notify(kind="done", ...)` 只在分支已推 +
  marker 后调用。

### 新问题

<无则写“无”；有则列出现象/证据/影响/建议 executor。>
