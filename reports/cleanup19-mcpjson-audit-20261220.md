# cleanup19 分支 `.pi/mcp.json` 敏感配置审计

- 日期：2026-12-20
- 仓库：bridge
- 审计对象：6752 cleanup19 分支 `fix/branch-cleanup-batch19-20261220`
- 结论：**BLOCK（不可合 beta，须剔除重做）**

## 分支头与祖先关系

| 项 | 结果 |
|---|---|
| 分支头 | `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3` |
| 提交说明 | `chore: branch cleanup batch 19 completed`（2026-12-19 16:22:16 +0000） |
| `ls-remote` 复核 | `039a4a7d878c3c7d57182c7f5cd9becfc1ebf1b3 refs/heads/fix/branch-cleanup-batch19-20261220`（一致） |
| merge-base（main/beta） | `2b21921e62af49029c4ce01a5cce5ebbc43187b4` |
| 相对 main | 分支领先 1，落后 58 |
| 相对 beta | 分支领先 1，落后 55 |
| 与 beta 合并树检查 | 无文本冲突（`merge-tree` rc=0），但内容层面不可合 |

该分支只在 merge-base 之上增加 1 个提交，祖先关系清楚；问题不在冲突，而在新增文件内容。

## 文件清单（脱敏）

相对 merge-base 的变更文件仅 1 个：

- `A .pi/mcp.json`（22 行，645 字节）

该文件在全部 ref 的历史中只出现在本分支的这一个提交里，main/beta 均无。

## 文件结构与疑似凭据（只报键名，值永不回显）

- 顶层键：`mcpServers`
- 服务键：`codeg-mcp`
- 服务内键：`command`、`exposure`、`args`；**无 `env` 块**
- `args` 中出现的参数键名：`--parent-connection-id`、`--socket-path`、`--token`、`--parent-pid`、`--features`、`--custom-agents`
- **疑似凭据：是。** `--token` 后紧跟一个 36 字符 UUID 形态的值（值已脱敏，未回显、未落盘到本报告）。
- 其余观察：`--parent-connection-id` 后也是 UUID 形态值（连接标识符）；`--socket-path` 为本机绝对路径；未发现 `env`、URL userinfo、已知密钥前缀（如 `ghp_`、`sk-`、`AKIA` 等）。
- 本审计**未使用、未验证**该 token 是否仍然有效，也从未回显其值。

## 判定（三态）

**BLOCK**：该分支不可合入 beta，须剔除重做。

理由：

1. `args` 含 `--token` 及疑似有效的凭据值，一旦合入 beta 即造成凭据入库。
2. 即使去掉 token，该文件仍是本机运行时配置（绝对 socket 路径、parent pid、连接 id 等），不具备入库价值，且会随机器变化。
3. 该分支相对 merge-base 只带这一个文件，剔除后分支无剩余有效内容，应直接废弃并重做 clean-up。

建议处置：

- 删除 `.pi/mcp.json` 后重做 cleanup19；不要以“删文件再合”的方式复用该分支头。
- 若该 token 曾真实有效，应视为已泄露并轮换。
- 在 `.gitignore` 中忽略 `.pi/mcp.json`，防止再次误提交。

**未清理前不得合 beta。**

## 新问题

- `.pi/mcp.json` 当前未被 `.gitignore` 忽略（`git check-ignore` 无命中），本机运行时配置含 token 时存在误提交风险；建议补充忽略规则。另在共享 checkout 中曾见同名未跟踪文件（仅记录现象，未读取其内容）。

## 冒烟

纯文档/报告，无冒烟。

## 验收对照

- [x] 报告含分支头
- [x] 文件清单脱敏
- [x] 判定三态（BLOCK）
- [x] `ls-remote` 复核本分支头一致
