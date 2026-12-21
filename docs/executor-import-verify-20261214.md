# 执行端安装控制：真实 skill / mcp URL 导入实跑验证（2026-12-14）

- lane：`executor-import-verify-20261214`
- 分支：`investigate/executor-import-verify-20261214`（从 `beta` 切出，base `dc18bb8`）
- marker：`EXECUTOR-IMPORT-VERIFY-DONE`
- 结论：**主链路 PASS（真实公网 skill / mcp 各导入成功，落盘与引用正确，备份与负例符合设计）**；本次只在隔离目录里跑，未合入、未部署、未重启、未写生产运行时配置。
- 证据：`docs/executor-import-verify-20261214-evidence/`（去敏后的请求/响应 JSON、源文件副本、终态清单；索引见该目录 README）
- 代码改动：**无**（本轮未发现导入代码 bug；两处非 bug 的发现见「发现与建议」，其中仓库级导入的选择语义属于产品决策，未擅自改）。

## 1. Gate0（先过门，再零写）

| 检查 | 结果 |
| --- | --- |
| `hostname` | `02c53e55f5db`（≠ `hcss-ecs-47d5`）✅ |
| `ls -ld /work` | `drwxr-xr-x 21 root root 4096` 存在 ✅ |
| `pwd` | `/work/bridge` |
| `df -h /work` | overlay 108G，可用 **94G**（≥20G）✅ |

隔离边界：

- 仓库：`/work/bridge-executor-import-verify`（新 clone，staged 凭据只经 `credential.helper=store --file=<staged path>` 引用，未读其内容）
- 运行时配置目录：`BRIDGE_EXECUTOR_CONFIG_DIR=/tmp/lane-executor-import-verify/executor-config/`（**全新空目录**，模拟生产首次使用）
- `HOME=/tmp/lane-executor-import-verify/home`（dash 的 state/audit/backends 等默认路径全部落在 /tmp，未碰 `~/.config/colab-lab/executor/`）
- 临时文件全部在 `/tmp/lane-executor-import-verify/`（含 dash 二进制、证据 JSON、源文件副本、Go 工具链）

## 2. 构建与启动

租约机器没有预装 Go，从官方分发下载 `go1.27.5.linux-amd64.tar.gz`（sha256 `174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91`）解到 /tmp。

```
go build -trimpath -o /tmp/lane-executor-import-verify/bridge ./cmd/bridge
```

启动（真实 dash 二进制，真实 HTTP API）：

```
HOME=/tmp/lane-executor-import-verify/home \
BRIDGE_EXECUTOR_CONFIG_DIR=/tmp/lane-executor-import-verify/executor-config \
bridge dash -listen 127.0.0.1:18765 -auth-file <0600 本地生成 user:pass> \
  -config /tmp/.../backends.json -state /tmp/.../state.json -audit-file /tmp/.../audit.jsonl \
  -interval 30 -procs 0
```

- 认证：本地生成的 Basic 口令（写入 /tmp 下 0600 文件，非任何既有凭据）；写接口带 `X-Bridge-Dash: 1`，与页面 `postDash()` 一致。
- 请求体全部按页面 `execPayload()`（`internal/dash/page.go`）的结构构造：整份 `profiles`，每单元带 `key/manifest|dir/present/enabled`，带 `expected` 版本号做并发保护。
- 第二个实例（`:18766`，另一份空配置目录）只用于「首次使用先导入」的 409 验证。

复现入口（证据 JSON 原始文件在同一脚本生成）：

```
GET  /api/executor/config            # 读模型
POST /api/executor/config            # 保存 profile / 勾选
POST /api/executor/import            # {kind,url,profile}
```

## 3. 导入的真实源（已核实可达，记录确切 URL 与 sha256）

两个源都是公开仓库的**单文件直链**，实测 `HTTP/2 200`：

| 单元 | URL | 字节 | sha256 | 响应头要点 |
| --- | --- | --- | --- | --- |
| skill（Anthropic 官方 skills 仓） | `https://raw.githubusercontent.com/anthropics/skills/main/skills/pdf/SKILL.md` | 8058 | `d1c7caf5f35eb7d37877dd7fc33a095037be2b34fb5d2f7f4d43bde3165bb4ee` | `content-type: text/plain`，`etag: "18a549d0…9c07"`，`date: 2026-12-14 11:07:17Z` |
| mcp（Microsoft Playwright MCP） | `https://raw.githubusercontent.com/microsoft/playwright-mcp/main/server.json` | 497 | `c462973dea58c1897c5810053867511f0b6f62c947d893a3dc14f99a2a6a2f59` | `content-type: text/plain`，`etag: "818cc9b4…8e1f"`，`date: 2026-12-14 11:07:17Z` |

源内容要点：skill frontmatter `name: pdf` + 非空 `description`；mcp `name: io.github.microsoft/playwright-mcp`、`version: 0.0.87`、`packages[0].identifier: @playwright/mcp`、`transport.type: stdio`。两者都没有凭据字段、没有 userinfo URL。

## 4. 主链路逐步结果

### 4.1 首次打开（全新空目录）

`GET /api/executor/config` → `200`，`configured=false`，`config_dir=/tmp/lane-executor-import-verify/executor-config`，`version="absent"`，`default_profile=default`，5 个内置 profile，catalog 8 项内置单元，目录内**零文件**（只读快照，不落盘）。

### 4.2 首次保存（生成运行时配置）

`POST /api/executor/config`（按页面 payload 全量回送）→ `200`，`configured=true`，`version=1797246430850943013-3282-5395584`。

落盘：`executor-config/executor.yaml`（0600，3282B）+ `executor.yaml.lock`（0600，0B）。首次创建无前序文件，**不产生 .bak**（符合 `backupFileKeep` 只在覆盖前备份的语义）。

### 4.3 导入真实 skill

```
POST /api/executor/import {"kind":"skills","url":"…/skills/pdf/SKILL.md","profile":"default"}
→ 200 {"imported":{"ok":true,"kind":"skills","name":"pdf",
        "path":"<cfg>/manifests/skills/pdf/SKILL.md","manifest":"skills/pdf","profile":"default"}, "view":{…}}
```

校验（落盘后独立复核）：

- `manifests/skills/pdf/SKILL.md` sha256 = `d1c7caf5…b4ee`，与源**逐字节一致**（skill 走原始字节写入，`marshaledImportBody` 对 skills 直接返回 raw）。
- `executor.yaml` 的 `profiles.default.skills` 新增 `{"dir":"skills/pdf","enabled":true}`。
- 生成备份 `executor.yaml.bak-20261214-110724`。

### 4.4 导入真实 mcp

```
POST /api/executor/import {"kind":"mcp","url":"…/playwright-mcp/main/server.json","profile":"default"}
→ 200 {"imported":{"ok":true,"kind":"mcp","name":"io.github.microsoft/playwright-mcp",
        "path":"<cfg>/manifests/mcp/io.github.microsoft-playwright-mcp/server.json",
        "manifest":"mcp/io.github.microsoft-playwright-mcp/server.json","profile":"default"}, "view":{…}}
```

- 文件名由 `executorMCPDirName` 规整：`io.github.microsoft/playwright-mcp` → `io.github.microsoft-playwright-mcp`（`/`→`-`，非法字符剔除，长度上限 120）。
- 落盘 sha256 `aba3079c…f564`，497B；与源**语义一致**（`json.load` 深度相等，键集相同）。字节不同是因为 mcp 走 `json.MarshalIndent(…,2)` 规范化 + 末尾换行——这是设计行为，已在报告中记录以免误判为内容漂移。
- `executor.yaml` 的 `profiles.default.mcp` 新增 `{"enabled":true,"manifest":"mcp/io.github.microsoft-playwright-mcp/server.json"}`。
- 生成备份 `executor.yaml.bak-20261214-110736`。

### 4.5 导入后读模型（默认启用 + overlay 来源）

`GET /api/executor/config` → `200`，`errors` 为空：

- `default.mcp`：新增单元 `enabled=true`、`source=overlay`、`name=io.github.microsoft/playwright-mcp`（另两个内置 mcp 为 `enabled=false`）。
- `default.skills`：新增 `skills/pdf` `enabled=true`、`source=overlay`。
- `catalog` 里出现 `mcp/io.github.microsoft-playwright-mcp/server.json`（`source=overlay`、`available=true`）；`skills/pdf` 与内置 `skills/executor-probe` 并存。

即「overlay manifests/ 落盘 + executor.yaml 引用新增单元且默认启用」三项均成立。

### 4.6 备份策略

连续写入后目录里始终只保留 **5** 个 `executor.yaml.bak-*`（`executorBackupKeep=5`），同一秒内的多次写用 `-1/-2/-3` 后缀区分、不互相覆盖；备份文件权限同为 0600。

## 5. 负例（真实请求，记录实际返回）

| 负例 | 请求 | HTTP | 实际返回 |
| --- | --- | --- | --- |
| secret 字段 manifest（skill frontmatter） | `kind=skills`，URL 为真实公网 https 文本（httpbin base64 直出该测试文本） | 400 | `SKILL.md frontmatter.api_key 不允许出现凭据字段` |
| secret 字段 manifest（server.json 内嵌） | `kind=mcp`，`packages[0].env.PLACEHOLDER_API_KEY` | 400 | `manifest.packages[0].env.PLACEHOLDER_API_KEY 不允许出现凭据字段` |
| 回环地址 | `https://127.0.0.1:18765/api/executor/config` | 400 | `导入地址指向非公网 IP：127.0.0.1` |
| 私网地址 | `https://10.1.2.3/server.json` | 400 | `导入地址指向非公网 IP：10.1.2.3` |
| userinfo 地址（凭据铁律） | `https://user:placeholder@example.com/SKILL.md` | 400 | `导入地址禁止携带 userinfo（用户名/口令）` |
| 重名导入（skill） | 再导入同一 `…/skills/pdf/SKILL.md` | 400 | `overlay 中已存在同名单元（skills/pdf），不覆盖；如需更新请先手工删除旧文件` |
| 重名导入（mcp） | 再导入同一 `…/playwright-mcp/main/server.json` | 400 | `overlay 中已存在同名单元（mcp/io.github.microsoft-playwright-mcp/server.json），不覆盖；如需更新请先手工删除旧文件` |
| 类型自动识别（kind=auto） | 上面两个 secret 测试文本，不带 kind | 400 | 分别命中 `SKILL.md frontmatter.api_key …` 与 `manifest.packages[0].env.PLACEHOLDER_API_KEY …` → 说明 auto 正确识别成 skills/mcp 后才进校验 |
| 首次使用先导入 | 空配置目录、未保存过 profile | 409 | `运行时配置尚未创建：请先在执行端安装页保存 profile，再导入单元`（目录保持为空，零写） |

说明：secret 负例的「源」用真实公网 https 服务（`https://httpbin.org/base64/<b64>`）直出测试文本，**不是**手写 overlay 文件冒充导入——请求仍然走 `POST /api/executor/import` 的真实拉取+校验路径；文本里只有明显的占位值，不含任何凭据。测试文本与确切 URL 留在 `/tmp/lane-executor-import-verify/negatives/`。

一次「未按预期被拒」的排查（记录在案）：最初的 server.json 负例把凭据名写在 `environmentVariables[].name`、值写在 `value` 里，接口返回 200（导入成功）。定位结果：`assertNoCredentials` 按**字段名**匹配（`token|api_key|secret|…`，布尔与空值豁免），`name`/`value` 这类通用字段名不触发——这是与 colab-lab loader 对齐的既有约定，不是回归；改用凭据命名的字段（`env.PLACEHOLDER_API_KEY`）后如实返回 400。该次误导入的单元已用保存 API 取消引用并删除 overlay 目录，最终状态只剩两个目标单元（见 4.5/7）。

## 6. 勾选变更实测

| 用例 | 请求（default profile 的 agents） | HTTP | 结果 |
| --- | --- | --- | --- |
| 勾选 claude | `{"manifest":"agents/claude.json","present":true,"enabled":true}` | 200 | `executor.yaml` → `[pi enabled=true, claude enabled=true]`；view `claude present=true enabled=true` |
| 取消勾选 claude | `{"manifest":"agents/claude.json","present":true,"enabled":false}` | 200 | `executor.yaml` → `[pi true, claude **enabled=false**]`；view `claude present=true enabled=false`（显式停用，不删除条目） |
| 取消勾选 pi（必需项） | `{"manifest":"agents/pi.json","enabled":false}` | 200 | **被锁回**：view `pi enabled=true required=true`，`executor.yaml` `pi enabled=true`（`buildExecutorUnits` 先 `enabled = in.Enabled \|\| required`，再补齐必需单元） |
| 从 payload 里整条删掉 pi | 每个 profile 的 `agents[]` 都不含 `agents/pi.json` | 200 | **自动补回**：`executor.yaml` 末尾追加 `{"manifest":"agents/pi.json","enabled":true}` |

UI 侧同样是锁定的（服务端下发的页面脚本，`internal/dash/page.go:3397-3406`）：

```js
if(u.required) tags+='<span class="exec-tag required">必需 · 锁定</span>';
… '<input class="chk" type="checkbox" data-exec-sec="'+sec+'" data-exec-idx="'+i+'"'+
   (u.enabled?' checked':'')+(u.required?' disabled':'')+'>'
```

即：必需单元渲染成 `disabled` 复选框 + 「必需 · 锁定」标签；API 侧无论传什么都强制 `enabled=true`（不报错，也不接受取消）。两条路径都有证据。

## 7. 最终落盘清单（导入后状态）

`executor-config/`（全部 0600）：

| 文件 | 字节 | sha256（前 16） | 说明 |
| --- | --- | --- | --- |
| `executor.yaml` | 3587 | `232727b137c2062e` | 运行时配置，含两个导入单元（见下） |
| `executor.yaml.bak-*`（5 个，保留上限） | 3586–3676 | — | 同秒写入用 `-1/-2/-3` 后缀区分，最老的自动淘汰 |
| `executor.yaml.lock` | 0 | — | 写锁文件 |
| `manifests/skills/pdf/SKILL.md` | 8058 | `d1c7caf5f35eb7d3` | 与源逐字节一致 |
| `manifests/mcp/io.github.microsoft-playwright-mcp/server.json` | 497 | `aba3079cdc4f9c4e` | 与源 JSON 语义一致（缩进规范化） |

`executor.yaml` 的 `profiles.default` 相关条目：

```json
"mcp":    [{"enabled": true, "manifest": "mcp/io.github.microsoft-playwright-mcp/server.json"}],
"skills": [{"dir": "skills/pdf", "enabled": true}]
```

（`agents` 为 `pi enabled=true` + `claude enabled=false`，是本轮勾选实测的终态；其余内置 profile 未被改动，仍与内置快照一致。）

越界检查：`/root/.config`、`/home/*/.config/colab-lab*`、`/work/.colab-lab` 均无新增/改动——生产运行时配置目录全程未被触碰。

## 8. 发现与建议

### 8.1 源侧问题（不是导入代码 bug）

`https://raw.githubusercontent.com/modelcontextprotocol/servers/main/src/filesystem/server.json`（官方 servers 仓库里最常见的 filesystem 清单）**没有 `version` 字段**，导入返回：

```
400 MCP server.json 缺少 version
```

核对官方 schema（`https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json`，`definitions.ServerDetail.required = [name, description, version]`）：`version` 是必填项，仓库里这些文件是「发布前形态」，版本由发布流水线补齐。因此这是**源文件不完整**，不是校验过严；`validateImportedMCPManifest`（`executor_install_import.go:792-805`）的行为正确。

实操建议：给使用者的「可导入 mcp 源」清单里放带 `version` 的文件，例如

- `https://raw.githubusercontent.com/microsoft/playwright-mcp/main/server.json`（`version: 0.0.87`，本轮已实跑通过）
- `https://raw.githubusercontent.com/mendableai/firecrawl-mcp-server/main/server.json`（`version: 3.43.1`，已核实可达、通过同规则校验）
- `https://raw.githubusercontent.com/cloudflare/mcp-server-cloudflare/main/server.json`（`version: 1.0.0`）

（`modelcontextprotocol/servers` 的 7 个 `src/*/server.json` 全都缺 `version`，整仓不可直接单文件导入。）

### 8.2 仓库级导入会静默选中「模板」单元（行为缺口，P3）

`POST /api/executor/import {"kind":"auto","url":"https://github.com/anthropics/skills"}` 返回 **200 成功**，但导入的是仓库里的 `template/SKILL.md`（`name: template-skill`，「Replace with description of the skill…」的占位模板），而该仓库真正的 17 个 skill 都在 `skills/*/SKILL.md`（两层）。

原因：`fetchGitRepoManifest`（`executor_install_import.go:582-660`）只认根目录和**一层**子目录的候选，`template/SKILL.md` 恰好是唯一符合深度的候选，于是「唯一候选 → 直接导入」，不会提示仓库里还有别的清单。

影响：把常见的仓库地址（本仓上一轮报告里也用这个仓库举例）粘进去，会得到一个占位模板 skill 并显示「导入成功」。本轮已用保存 API 取消引用并删除该 overlay 目录，未留在最终状态。

建议（未擅自改，属产品语义决策）：`fetchGitRepoManifest` 在「浅层唯一候选」命中时，再统计全仓其它候选，若存在则在 `imported` 里回一条 `note`（并让页面 `execNotice` 显示）：「仓库内还有 N 个其它清单，本次只导入 `<rel>`；要导目标 skill 请用目录内 `SKILL.md` 直链」。这样既不改既有导入语义，又能挡住 8.2 这种静默误选。

### 8.3 凭据拦截是按字段名的启发式（残余风险，已知约定）

`assertNoCredentials`（`executor_install_import.go:40-80`）只看**字段名**是否命中 `token|password|secret|api_key|credential|authorization|private_key…`，值为布尔或空则豁免。因此：

- `"env": {"PLACEHOLDER_API_KEY": "…"}` 会被拒 ✅
- `"environmentVariables": [{"name": "PLACEHOLDER_API_KEY", "value": "…", "isSecret": true}]` 不会被拒（字段名是 `name`/`value`，`isSecret` 是布尔被豁免）——这与 colab-lab loader 的既有规则一致（真实世界里 Firecrawl 之类清单就是这种形态，含 `Authorization` 头声明但**不带值**，能正常导入是合理的）。

剩余风险：若某公开清单把真令牌塞进 `value` 这类通用字段，导入不会拦。缓解建议：在导入结果里对 `isSecret:true` / 凭据名 env **给出提示**（不阻断），并在 overlay 落盘后做一次「值里出现明显令牌前缀（`ghp_`/`sk-`/`AKIA`…）」的告警。本轮不改（会改变现有契约的行为面）。

### 8.4 真实 skill 单文件导入只带清单（已知范围，非新 bug）

`manifests/skills/pdf/SKILL.md` 里引用了 `REFERENCE.md`、`FORMS.md`、`scripts/`，单文件导入只落 `SKILL.md`，租约里的 skill 内容会不完整。这与上一轮 `reports/bridge-executor-ui-20261214.md:214-215` 记录的范围一致（「只拉取清单文件本身」「git 导入只认清单文件」），不是本轮引入的回归。建议后续做「目录/仓库级 skill 打包导入（限 manifest 同目录的引用文件）」，属于新能力。

## 9. 未覆盖（明确边界）

- colab-lab 4791 侧「overlay 优先、镜像兜底」的 manifest 根解析是否已按契约读取 `<config-dir>/manifests/`——本 lane 未验证（属 4791 侧，另一未闭环项由 lane 4889 处理，不重复）。
- 新租约生效、npm/tar 实际安装、MCP 进程拉起：不在本 lane 范围（导入只负责清单落盘与 profile 引用）。
- 生产控制面 `~/.config/colab-lab/executor/` 与容器部署：本轮**未触碰**。
- 并发/多实例写入竞态：只做了单实例顺序验证（写锁与 `expected` 版本冲突路径由既有单测覆盖）。

## 10. 回归

```
go test ./internal/dash/   → ok   github.com/stickland1101/bridge/internal/dash   11.942s
```

（分支无代码改动，此行确认 base `dc18bb8` 在该包上的基线为绿，报告里的 API 行为即当前 beta 行为。）

## 11. 结论

1. 真实公网 skill（Anthropic `skills/pdf`）与 mcp（Microsoft `playwright-mcp`）两个地址，经 **UI 的导入 API** 全部导入成功：overlay 下 `manifests/skills/pdf/SKILL.md`（逐字节一致）与 `manifests/mcp/io.github.microsoft-playwright-mcp/server.json`（JSON 语义一致）落盘，`executor.yaml` 对应 profile 新增引用且 `enabled=true`，`executor.yaml.bak-*` 备份生成、保留上限 5。
2. 负例全部按设计拒绝：secret 字段 manifest、回环/私网 IP、userinfo、重名导入、auto 识别；首次使用「先导入后保存」返回 409 且零写。
3. 勾选语义正确：取消勾选写成 `enabled=false`；`pi` / `pi-acp-pkg` 必需项 UI 置灰 + API 强制锁回 `enabled=true`（含整条删除也会补回）。
4. 未发现导入代码 bug，故本分支不含代码修复；发现项 8.1（源侧缺 `version`）、8.2（仓库级导入静默选模板，P3 建议）、8.3（凭据名启发式的残余风险）、8.4（skill 单文件范围）均需 owner 决策或另开 lane。

`EXECUTOR-IMPORT-VERIFY-DONE`
