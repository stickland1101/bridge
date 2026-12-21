# acp-remote 同步错目录：`-cwd` 导致 Colab 溢出会话跑在空工作区

日期：2026-11-24。记录一次只改配置、不改代码的根治，以及验证过程。

## 症状

2026-11-24 16:41 派发的 7 个 newapi 并行会话里，F/G/H/MAIN 因执行端 agent 后端满了，
经 `-fallback` 溢出到 Colab。G（GAP-022 Passkey）报告：Colab 上的 `/work/newapi`
只有一个 `.claude/settings.local.json`，没有 `src/`、`tests/`、`reports/`；
`/home/collin` 为空；`/tmp/upstream-new-api` 不存在；`:8787` curl 返回 000。
F/H/MAIN 随后被 300 秒 idle sweep 断开。

宿主机挂载本身没问题：控制面 `/home/collin/newapi` 与执行端 `/work/newapi`
都完整，执行端 `:8787` 是 200。问题只在 Colab 溢出的会话上。

## 根因

`acp-remote` 的 sync-if-missing 同步的是 spec 里 `-cwd` 指定的目录，而不是
codeg `acp_connect` 传的会话 workingDir：

- `custom-agent-claude-remote.json` 的 args 里有 `-cwd /home/collin/bridge`。
- `loadAcpConfig`（`cmd/acp-remote/main.go`）以 `-cwd` 为 localCwd，
  经 path_map 映成 remoteCwd `/work/bridge`；`runTargets` 里的
  `maybePushWorkspace` 只推这个目录。
- `/work/bridge` 在 Colab 上早已存在，所以推了等于没推；而 Claude 会话真正的
  cwd `/work/newapi` 在 Colab 上自当天 11:58 CST 起就只有 `.claude/`（早先一次
  E 溢出留下的），从未被推送过。
- 代码注释自己写着这个缺口（`ensureRemoteDir` 上方）：“-cwd 同步只覆盖 -cwd
  那个目录；codeg -w 指的全新工作区从未被推送”。`session/new` 钩子只做了
  mkdir，没做推。
- 架构上“启动前推会话目录”是不可能的：`session/new` 的 cwd 要等 adapter 在
  远端跑起来、Initialize 应答后 codeg 才发，而推的动作发生在那之前。
  唯一插入点是 `sessionNewHook`，那是备选方案 A，未采用（见下）。

## 修复：删掉 spec 里的 `-cwd`（方案 B，零代码改动）

codeg 启动 adapter 子进程时，会把进程 cwd 设成会话 workingDir。证据是
codeg v0.48.0（与部署版同版）`src-tauri/src/acp/connection.rs`：

- `acp_connect` 的 `working_dir` 经 `spawn_agent_connection` 传进
  `build_agent(..., &launch_cwd, ...)`；
- 尾部 `if cwd.is_dir() { agent.with_current_dir(cwd) }`，注释写明
  “Run the agent subprocess in the session's working directory rather than
  codeg's own process cwd … process cwd == session cwd”。

因此删掉 `-cwd` 后，`loadAcpConfig` 回落到 `os.Getwd()`，也就是会话目录
（`/home/collin/newapi` → `/work/newapi`），现成的 `maybePushWorkspace`
（推失败走 `handleStepError` 换后端或 fatal，自带 fail-fast）会在远端缺
目录时推会话代码。

改动位置（配置，不在 git 里）：

- 文件：`/home/collin/.local/state/bridge/custom-agent-claude-remote.json`
- 备份：同目录 `custom-agent-claude-remote.json.bak-nocwd-20261124`
- 改动：args 里删掉 `"-cwd", "/home/collin/bridge"` 两项，其余不动；
  用 `POST /api/acp_save_custom_agent` 保存（200），再用
  `acp_list_custom_agents` 核实 codeg 存的 args 已无 `-cwd`。

`pi-remote` 的 spec 同样写死 `-cwd /home/collin/bridge`，同病，须分开验证，
本次没动。

## 验证

测试会话 `c9f2ccbe`（external `8db5f227`），`workingDir=/home/collin/newapi`：

- 建出来时 agent 正满，落在 Colab——正好是原来会出问题的路径。
- `tasks.jsonl` 里该 trace 的 `cwd=/work/newapi`，`backend=colab`。
- `bypassPermissions` 生效；echo 测试 `PLANB_TEST_OK` 在 transcript 里出现 6 次；
  agent 自己 `pwd` 出 `/work/newapi`，`ls` 列出完整目录。
- 事后 `bridge exec -backend colab` 核实 `/work/newapi` 已有
  `DESIGN.md`、`package.json`、`reports/`、`src/`、`tests/` 全量文件，
  `upstream-gap-queue.md`、`iteration-g-passkey.md`、`src/index.js` 都在。
- 测试会话已 `acp_disconnect`；未建临时 spec。

## 已知限制

- 推的源是控制面的 `/home/collin/newapi`，它比执行端旧一点；Colab 拿到的是
  旧副本（对 GAP-022 够用）。
- `:8787` 只在执行端本机，Colab 会话跑不了指定的 970/970 回测；迁移任务仍应
  钉在 agent，同步修复只是让溢出不再静默跑空目录。
- `/tmp/upstream-new-api` 在执行端原本不存在（任务书说有是错的）；已另行补齐：
  宿主机 `/tmp/upstream-new-api` 与 executor 容器内同路径各一份，均是
  QuantumNous/new-api @ `185e1e5`（完整 SHA
  `185e1e51a0110b09098f466cebbdf4633cea2855`，2026-11-22）。
  注意宿主机 `/tmp` 没有挂进 executor 容器，容器内那份是 `docker cp` 拷进去的，
  容器重建会丢，届时从宿主机那份再拷。
- `TarGz` 的 `SkipDirs` 含 `node_modules`/`.git`，同步口径约 51.9MB，
  当时未超旧 `-sync-max-mb` 默认 64MB（新默认 0=不限，显式正数才限制）。
