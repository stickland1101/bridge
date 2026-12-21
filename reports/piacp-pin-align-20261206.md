# bridge pi-acp settled pin 三处对齐修复（实施）

Status: **DONE**（分支面：两处 stale 登记已对齐至钉死值 a5d02238，双侧门禁对称差 0；
两仓 main 合入与部署按本 lane 禁令属后续 merge/部署 lane，见 §5 边界）
Scope: 分支-only `fix/piacp-pin-align-20261206`；禁写 main、禁部署、禁改启用门；
只改登记面，不重建 dist、不上传 artifacts bundle。
Lane: pin-align（前置 3662 合入后复验以 `PIACP-SETTLED-POSTMERGE-PARTIAL` 定性；
本次改对齐修复法，不复用其只读结论冒充修复）

- Destination remote（显式，未从租约文件推断）:
  `https://github.com/stickland1101/bridge.git`
- 背景报告: `verify/piacp-settled-postmerge-20261206 @1471061`
  `reports/piacp-settled-postmerge-20261206.md` §9.1/§4
- colab-lab 对照面（显式、只读，禁写其 main）:
  `https://github.com/stickland1101/colab-lab.git`

## 0. Gate0（本 lane 实测）

- `mkdir -p ~/.config/git`；从 `/work/credstage/.git-credentials` 复制到
  `~/.config/git/credentials` 并 `chmod 600`（`stat` 600）；
  `git config --global credential.helper store`、
  `credential.store ~/.config/git/credentials`。凭据值未打印、未落盘入报告。
- `timeout 60 git ls-remote https://github.com/stickland1101/bridge.git HEAD refs/heads/main`
  -> rc=0，main `7b4adb2c96f30f56a307c8b1153a6b79f3e8e33b`。
- `timeout 60 git ls-remote https://github.com/stickland1101/colab-lab.git HEAD refs/heads/main`
  -> rc=0，main `5f5372eb287f4116f7eb0561044ca5aa2b9c23a3`。
- 取仓：独占目录 `/work/piacp-pin-align-20261206`，
  `git clone --filter=tree:0 --sparse --branch main <显式 URL>` + sparse-checkout；
  worktree 宿主 hostname `fb4f7d79cbca`（执行端）。

## 1. 两哈希谱系与钉死结论（seg1）

- 谱系 A（stale 登记）: `c3834966465803081d543f184d1ed3aaf1fc11e6a767e29dda733a42f57f9602`
- 谱系 B（钉死值）: `a5d0223886245cfc848efdfd2057c275423e028fd4d13c914c00f6e19326630b`

**结论：B 是现行分发文件谱系，A 是被现行文件取代后未跟更新的 stale 登记。**
二选一钉死依据（构建/提交证据，本 lane 逐提交复算 blob sha256 与字节数）：

| 证据 | 内容 |
|---|---|
| bridge-artifacts `50f3b9f`（2026-11-25） | 首次引入 `pi-acp-pkg.cjs`（607679 bytes）+ sidecar；该时点文件 sha256 == sidecar == `c3834966…`，登记当时正确 |
| bridge `05b7497d`（2026-11-27） | `internal/artifact/agents.json` 首次登记 `c3834966…`（blame 唯此一提交，此后未再触碰该文件），与当时 artifacts 文件一致 |
| bridge-artifacts `04ac1cc`（2026-12-04，artifacts main 头） | 仅改 `pi-acp-pkg.cjs`（+27 行 settle fallback，608639 bytes）→ 文件 sha256 变为 `a5d02238…`，提交信息明记 `sha256 a5d02238… for pi 1.8.0 compatibility`；**该提交未改 sidecar**（stat 1 file changed），sidecar 停留在 `c3834966…` —— stale 化起点 |
| colab-lab `9a65f5d`（2026-12-04，同日） | `fix: pi-acp bundle settle fallback (agent_end idle guard) + sha256 pin update a5d02238`：`harness/artifacts-colab.json` 与 `harness/modelscope_lease.py` 两处由 `c3834966` 同步改为 `a5d02238` —— colab 侧已跟随现行文件对齐（main `5f5372e` 只读复核两文件同为 B） |
| 本 lane 新鲜复算 | artifacts raw 下载文件 sha256 == `a5d02238…`、608639 bytes，与本机 `/work/pi-acp-pkg.cjs` 逐字节 `cmp` 一致；sidecar raw 内容仍为 `c3834966…` |

即：A 只对应已被取代的 607679-byte 旧文件（2026-12-04 前），此后无任何
现行文件/构建以 A 为 sha；两处 stale 登记（bridge `agents.json` +
bridge-artifacts sidecar）都是 Dec4 文件更新时漏跟的登记面。钉死值 = B。
本 lane 只改登记面：不重建 dist（`deploy/docker/pi-acp-mcp-patched-dist.js` 在
`7b4adb2` 与本分支逐字节相同、未触碰）、不上传新 bundle（artifacts 仓
`pi-acp-pkg.cjs` blob `c7a56da3…` 与其 main 相同，未推任何 bundle 字节）、
不写任何仓 main、不部署、不改启用门。

## 2. 改动文件（只登记面）

| 仓 / 分支 | 文件 | 改动 |
|---|---|---|
| bridge `fix/piacp-pin-align-20261206` | `internal/artifact/agents.json` | `pi-acp-pkg.sha256`: `c3834966…` → `a5d02238…`（1 行，json 校验 rc=0） |
| bridge-artifacts `fix/piacp-pin-align-20261206`（`bbfd87e`，自其 main `04ac1cc`） | `pi-acp-pkg.cjs.sha256`（sidecar） | `c3834966…` → `a5d02238…`（1 行；`sha256sum -c` 对仓内 bundle 文件 rc=0 `OK`；bundle blob 与 main 同为 `c7a56da3…`，字节未动） |
| bridge（分支-only CI 资产） | `.github/workflows/piacp-pin-align-gate.yml` | 新增双侧门禁 workflow（不进 main 的既有惯例；触发路径含 agents.json） |
| bridge | `reports/piacp-pin-align-20261206.md` | 本报告 |
| colab-lab | 无 | 只读对照，未写（其 main `5f5372e` 两文件本已为 `a5d02238…`，终稿只读复核不变） |

`git diff 7b4adb2..HEAD --stat`（bridge 分支）仅上述 3 文件
（agents.json 2 行、workflow +105、报告），`internal/relay/**` 与 dist 文件 diff 为 0 行。

三处终态回读（各 fix 分支头 / colab main 头，全部 `a5d02238…`）：
bridge `agents.json` @`6f6361b2`、artifacts sidecar @`bbfd87e`、
colab `harness/artifacts-colab.json` + `harness/modelscope_lease.py` @`5f5372e`（未动）、
artifacts 实际文件 raw sha256 == `a5d02238…`（608639 bytes，与 `/work/pi-acp-pkg.cjs` `cmp` 一致）。

## 3. 定向测试与双侧失败集（Actions run2 定稿，run1 flake 明记）

- 门禁面：GitHub Actions `piacp-pin-align-gate`（Go 门禁只走 Actions；执行端无 go
  工具链、控制面未编译、未打包 Docker、未重建 bundle/dist）。
  base = main `7b4adb2`，head = 本 fix 分支（agents.json 已对齐的提交）。
- run1（`47593355277` @ seg1 `2ffa8e11`）：base 全绿（47 包 / 1827 pass / 4 skip / 0 fail）；
  head 唯一失败 `internal/relay.TestRelayDisconnectLogsLiveStreams`（`relay_test.go:889`
  3s 等待窗内 RELAY-STREAM-DROP 计数 1<2，`--- FAIL (3.01s)`）→ 包 46 pass/1 fail、
  用例 1826 pass/1 fail，对称差 1。定性：relay 代码与 base 逐字节相同（diff 0 行），
  该用例为既有登记在案的时序 flaky（main 树 `reports/mem-merge-20261206.md` §同名失败
  隔离重跑 PASS、另见 rootfix-l3fix5 / relay-groups-fix 等报告同名记录），与 pin 登记改动无关。
- run2（`47593830862`，配方逐字未改，仅推 workflow 注释再触发）：双侧全 success。
  本 lane 由双侧 `gotest.json` artifact（base `15964016618` / head `15963409472`）逐名复算：

| 侧 | ref | 包 OK | 包 FAIL | 用例 pass | 用例 fail | skip | 总数 | 结论 |
|---|---|---|---|---|---|---|---|---|
| base | `7b4adb2` | 47 | 0 | 1827 | 0 | 4 | 1831 | GATE_GREEN |
| head | fix 分支 `6f6361b2`（agents.json 对齐面同 run1 `2ffa8e11`） | 47 | 0 | 1827 | 0 | 4 | 1831 | GATE_GREEN |

- 逐名集合复算：包 pass 集对称差 **0**（47=47）、包 fail 集对称差 **0**（0=0）、
  test pass 集对称差 **0**（1827=1827）、test fail 集对称差 **0**（0=0）、skip 集对称差 **0**（4=4）；
  失败并集 ∅。
- 定向测试（同 workflow 定向步，双侧一致）：`internal/artifact` 9 pass / 0 fail、
  `internal/agents` 56 pass / 0 fail（由两侧 gotest.json 逐名计数；定向步日志两侧均 `ok`）。

## 4. 推送回读（逐段）

| 段 | 提交 | 内容 | 回读 |
|---|---|---|---|
| seg0 骨架 | `8a8cdf2` | Gate0 + 两谱系待钉死 | `ls-remote` = `8a8cdf22…` 一致；main 仍 `7b4adb2` |
| seg1 钉死+对齐 | `2ffa8e11` | §1 谱系证据、`agents.json` c383→a5、双侧门禁 workflow | `ls-remote` = `2ffa8e11…` 一致；触发 run1 `47593355277`（relay flake，见 §3） |
| rerun | `6f6361b2` | workflow 注释（配方未改）再触发 | `ls-remote` = `6f6361b2…` 一致；run2 `47593830862` 双侧 success、对称差 0 |
| artifacts sidecar | `bbfd87e`（bridge-artifacts 仓 `fix/piacp-pin-align-20261206`） | sidecar c383→a5（bundle blob 不变） | `ls-remote` (artifacts) = `bbfd87e…` 一致；其 main 仍 `04ac1cc` |
| 终稿 | 本提交（docs-only） | §2–§5 + 定性 DONE | push 后以 `ls-remote refs/heads/fix/piacp-pin-align-20261206` 回读核对（见 lane 收尾行） |

## 5. 边界与落点

- 未写任何仓 main：bridge main 保持 `7b4adb2`、bridge-artifacts main 保持 `04ac1cc`、
  colab-lab main 保持 `5f5372e`（终稿 `ls-remote` 复核）。
- 未部署、未改启用门、未重建 dist、未上传/替换 bundle 文件；控制面未编译 Go、未本地打包。
- 后续 merge lane 须将两仓 fix 分支**同步**合入各自 main（合入前 live sidecar 与
  bridge main 内的 agents.json 仍登记旧 `c3834966…`，与现行文件不一致的预存状态
  在合入前不因本分支面改变，合入后才生效）；合入后按 3662 §9.2-4/8 做部署磁盘校验与 ≥30min/≥50 turns
  长观察（本 lane 按禁部署不执行、不虚报）。
- 落点：执行端容器 `fb4f7d79cbca` 独占目录 `/work/piacp-pin-align-20261206`
  （bridge，tree:0+sparse）、`/work/piacp-pin-align-artifacts-20261206`（artifacts 只读核+分支面）、
  `/work/piacp-pin-align-colab-20261206`（colab 只读对照）。

PIACP-PIN-ALIGN-DONE
