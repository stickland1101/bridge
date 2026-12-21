# 证据索引：executor-import-verify-20261214

报告：`docs/executor-import-verify-20261214.md`。这里只放**去敏后**的请求/响应快照与源文件副本（无凭据：dash Basic 口令只在 /tmp 下的 0600 文件里，从未写进这些 JSON）。

| 文件 | 内容 |
| --- | --- |
| `source-skill-SKILL.md` | 导入源副本：`https://raw.githubusercontent.com/anthropics/skills/main/skills/pdf/SKILL.md`（sha256 `d1c7caf5…b4ee`） |
| `source-mcp-server.json` | 导入源副本：`https://raw.githubusercontent.com/microsoft/playwright-mcp/main/server.json`（sha256 `c462973d…2f59`） |
| `03_import_skill.json` | 真实 skill 导入：请求 + 200 响应（`imported`） |
| `04_import_mcp.json` | 真实 mcp 导入：请求 + 200 响应（`imported`） |
| `06_import_negatives.json` | 负例（secret frontmatter / 回环 / 私网 / userinfo / 真实源缺 version） |
| `06b_import_negative_secret_json.json` | 负例：server.json 里凭据命名字段带值 |
| `07_duplicate-skill.json` / `07_duplicate-mcp.json` | 重名导入被拒 |
| `09_required_and_toggle_checks.json` | 勾选/取消勾选、pi 必需项锁回与自动补回 |
| `10_import_git_repo_multi_candidate.json` | 仓库 URL 导入（`anthropics/skills`）实际导入了 `template/SKILL.md` 的 200 响应 |
| `11_cleanup_repo_url_import.json` | 取消该误选单元的保存结果 |
| `12_auto_detect_negatives.json` | `kind=auto` 的识别 + 拒绝（skill / mcp 各一） |
| `13_import_before_save.json` | 全新目录先导入 → 409 且零写 |
| `14_final_state.json` | 终态：文件清单（大小/sha256/权限）+ profile 单元状态 |

未提交的大件：`ui_page.html`（220K，可由 dash 重新下发）、dash 二进制、Go 工具链、`executor-config/` 运行时目录树（内容已在 14 与报告中给出）。全部留在 `/tmp/lane-executor-import-verify/`。
