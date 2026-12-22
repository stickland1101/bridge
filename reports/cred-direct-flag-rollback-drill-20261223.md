# 结算：cred direct-fetch flag 关/开/失败自动回滚演练门（结算待合）

- Lane：`fix/cred-direct-flag-rollback-drill-20261223`
- 隔离目录：`/work/bridge-credrollback`（会话专属 `/tmp` 子目录：`/tmp/credrollback-2d5ac45c`）
- 基线：`origin/main` @ `493e724629e2f02c3265e2dbcece36e639317e60`（PR #68；本 lane 期间远端 main 已由 12e81210 前进）
- marker：`CRED-DIRECT-FLAG-ROLLBACK-DRILL-DONE`
- 结论：**三态演练门 fail-first 脚本 + 真二进制定向冒烟已通过（20/20 checks，rc=0）；未启用生产 flag、未改生产配置、未打印 token；真实生产回滚演练仍未做，本结算为已结算待合（合并后才算完成）。**

## 0. Gate0 / 会话迁移说明

- 会话中途发生网关错误迁移（控制面快照时间 2026-12-22T20:17:19Z）；旧租约的 `/work/bridge-credrollback` 与临时构建在迁移后消失。按“磁盘现状为准”在新租约宿主 `6e0505822068` 重新执行 Gate0/隔离 clone，未复用任何其它会话 checkout。
- Gate0 正面条件复核：`/work/bridge` 是 git 仓（HEAD `12e81210`）；remote 指向 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp insteadOf` 存在 GitHub/CNB -> broker rewrite；`df -h /work` 可用约 104G（>=20G）。
- 隔离 clone 由 broker URL `--filter=blob:none` 重新创建于 `/work/bridge-credrollback`；`git branch --show-current` = `fix/cred-direct-flag-rollback-drill-20261223`；基线为当时远端 latest main `493e7246`。旧分支从未推送，因此无远端覆盖。

## 1. 交付物

| 文件 | 作用 |
|---|---|
| `scripts/cred-direct-flag-rollback-drill-20261223.py` | fail-first 三态演练门：在隔离临时目录真实构建/启动仓库 `cred-broker`/`cred-key`/`cred-git-helper`/`credtools.RunInstall` 驱动，loopback 假 GitHub API，断言 flag 关 / 开 / 直连失败自动回滚 + broker 兜底；输出脱敏 JSONL `gate_check`/`gate_verdict` |
| `scripts/test-cred-direct-flag-rollback-drill-20261223.py` | fail-first 结构测试：好/坏 gitconfig 三态校验（陈旧 direct key、GitHub 仍走 broker、缺 rollback insteadOf 均拒绝）与 secret 脱敏 |
| `scripts/cred-direct-flag-rollback-drill-20261223/installer/main.go` | 仅演练用的极薄入口，调用真实 `credtools.RunInstall`，避免为门禁编译整颗 bridge |
| `reports/cred-direct-flag-rollback-drill-20261223.smoke.log` | 本次真跑原始 JSONL 输出（无 token/key 明文） |
| `reports/cred-direct-flag-rollback-drill-20261223.md` | 本结算 |

## 2. 三态门禁断言（20/20 PASS）

| 状态 | 断言 | 结果证据 |
|---|---|---|
| OFF（默认关） | `direct_fetch=false` 时直连路由 404；真实 `RunInstall` 写 legacy `url.<broker>.insteadOf`（https+ssh）；`git ls-remote --get-url` 解析回 broker；helper 对 broker host 路径返回 capability；上游 direct mint=0 | `flag.off.direct_route_absent` `http=404`；`flag.off.legacy_rewrite` PASS；`flag.off.broker_fallback` PASS；`flag.off.no_direct_mint mints=0` |
| ON（开） | `direct_fetch=true` 时直连路由已挂载（未认证 401 `token-missing`）；真实 `RunInstall` 写 direct 契约：fetch 留 `github.com`、push `pushInsteadOf` 指 broker、host helper `!cred-git-helper --direct`、`useHttpPath=true`、CNB rewrite 保留；真实 `cred-git-helper --direct` 换取 repo-scoped token；audit 有 `direct-fetch.mint` 且无 secret/key 泄漏 | `flag.on.direct_route_mounted` PASS；`flag.on.direct_rewrite` PASS；`flag.on.direct_mint` `helper_rc=0 username=x-access-token distinct_token=True upstream_mints=1 narrowed_repo_id=True jwt_bearer=True`；`flag.on.audit_no_secret` PASS |
| 失败自动回滚 + broker 兜底 | 注入上游 mint 502 后 helper fail-closed（rc=1、stdout 空、stderr 空）；回滚路径自动将 lane flag 置 0 + 重跑真实 installer，并将 broker 切回 `direct_fetch=false` 重启；回滚后直连路由 404、legacy insteadOf 恢复、fetch URL 解析回 broker、broker fallback helper 返回 capability、上游 mint 数不变 | `flag.rollback.direct_failure_fail_closed` PASS；`flag.rollback.direct_route_absent` PASS；`flag.rollback.legacy_rewrite_restored` PASS；`flag.rollback.broker_fallback` PASS；`rollback_auto` 事件 `steps=lane_flag_off,broker_direct_fetch_false`、`direct_route_http=404` |

最终 verdict：`{"event": "gate_verdict", "result": "PASS", "checks": 20, "failed": 0, "flag_off": "true", "flag_on": "true", "auto_rollback": "true", "production_flag_enabled": "false", "production_config_changed": "false"}`。

## 3. 冒烟（模块 / 确切命令 / 结果原文，已脱敏）

| 模块 | 确切命令 | 结果原文 |
|---|---|---|
| 真二进制三态演练门（真启动 broker、真 `cred-key` 临时密钥、真 `RunInstall`、真 `cred-git-helper`，仅 fake GitHub 为 loopback） | `python3 scripts/cred-direct-flag-rollback-drill-20261223.py --tmp-root /tmp/credrollback-2d5ac45c` | `gate_verdict result=PASS checks=20 failed=0 flag_off=true flag_on=true auto_rollback=true`；`DRILL_RC=0` |
| 三态 gitconfig 结构 fail-first 测试 + 脱敏 | `python3 scripts/test-cred-direct-flag-rollback-drill-20261223.py` | `TEST_PASS failfirst_gitconfig_states=off/on/rollback tampered_rejected=true token_redaction=true`；`TEST_RC=0` |
| helper / direct-fetch 单测 | `go test ./internal/credtools -run 'DirectFetch\|DirectHelper' -count=1` | `ok github.com/stickland1101/bridge/internal/credtools 0.913s`；`CREDTOOLS_RC=0` |
| credgate direct-fetch 远程安装测试 | `go test ./internal/credgate -run 'DirectFetch' -count=1` | `ok github.com/stickland1101/bridge/internal/credgate 0.199s`；`CREDGATE_RC=0` |
| 语法 | `python3 -m py_compile scripts/cred-direct-flag-rollback-drill-20261223.py scripts/test-cred-direct-flag-rollback-drill-20261223.py` | `PY_COMPILE_RC=0` |
| 空白错误 | `git diff --check` | `DIFF_CHECK_RC=0` |

这是真实启动/真实调用关键路径：`cred-broker` 真进程、unix admin socket 真签发 capability、HTTP 直连路由真挂载/卸载、`credtools.RunInstall` 真写隔离 gitconfig、独立 `cred-git-helper` 真执行；不是只跑 unit/build。未触碰生产 broker/生产配置/生产密钥条目。

## 4. 登记面清单

| 面 | 本次改动 | 证据/理由 | 缺项处理 |
|---|---|---|---|
| registry | 无 | 只新增演练脚本/测试/报告；未改变 flag 上线状态，未改 `docs/lifecycle-registry.md`；现有 rollback 契约仍在 `docs/cred-direct-fetch-canary-20261222.md` | 真实生产演练仍为待办，不臆造 PASS |
| env | 无新增 | 复用既有 `BRIDGE_CRED_DIRECT_FETCH`、`BRIDGE_CRED_URL`、`BRIDGE_CRED_TOKEN`；子进程启动前显式清除继承的 `BRIDGE_CRED_*`，只在隔离临时配置中设置 flag 0/1 | 不把演练 flag 写入生产 env |
| 双写面 | 无 | 不写生产 DB/config/audit/state；只写会话临时目录下的隔离 key/state/audit/gitconfig，运行后清理 | 发现生产路径写入应中止（本门无生产写路径） |
| 冲突面 | 仅本 lane 新路径 | 仅新增 `scripts/cred-direct-flag-rollback-drill-20261223*`、`scripts/cred-direct-flag-rollback-drill-20261223/installer/main.go`、`reports/cred-direct-flag-rollback-drill-20261223*`；与已侦察 sibling lane（canary-gate/scripts、push-rulesets/internal/credtools、single-window-gate/scripts、pipeline-deploy-drill、disk-retention-gate/telemetry）无路径重叠 | 不 push/不合并其它分支；远端 main 前进时只记录并基于最新 main rebase/重跑 |
| schema | 无 | 无 DB 迁移、无 schema 变更 | schema 不匹配按测试 FAIL 处理，不在生产探测 |

## 5. 新问题

1. **回滚后 gitconfig 残留 direct-only 键（低危卫生/漂移）**：真实 `RunInstall` flag 关回滚会恢复 legacy `insteadOf`，但不会清除 flag 开时写入的 `url.<broker>.pushInsteadOf`、`credential.https://github.com.helper = !cred-git-helper --direct`、`useHttpPath=true`。现场证据：调试保留的隔离配置在 rollback 安装后仍同时含 `pushInsteadOf` 与 host helper。影响：当前 fetch 因 legacy insteadOf 先重写到 broker host，host-scoped `--direct` 不会命中，broker 兜底仍 PASS；但配置脏读/后续再开 flag 时需注意。建议后续在 `InstallBrokerRemoteRewrite` flag-off 清理这些 direct-only 键并加单测。
2. **“自动回滚”当前是演练/门禁驱动的回滚路径，不是 broker/helper 内置自愈**：直接上游 502 时 helper fail-closed（rc=1、无输出，见 `flag.rollback.direct_failure_fail_closed`），不会在 helper 内自动降级到 broker relay；回滚由演练门/运维按文档步骤执行（lane flag 0 + 重跑 install、broker `direct_fetch=false` 重启、直连路由 404、broker 兜底恢复）。影响：生产真实回滚仍依赖 canary gate 的 caller-provided rollback command/运维动作；建议保持 rollback command 常备，后续再评估 watchdog 自动化。

## 6. 边界与交接

- 未启用生产 `BRIDGE_CRED_DIRECT_FETCH` / `direct_fetch`，未修改生产配置/nft 规则，未打印任何 capability/installation token 或私钥。
- 只推本 lane 分支 `fix/cred-direct-flag-rollback-drill-20261223`，未 push/merge `main`/`beta`，未删分支；分支头以推送后 `git ls-remote origin refs/heads/fix/cred-direct-flag-rollback-drill-20261223` 自核为准。
- 真实生产 canary/rollback 演练仍未执行；本 lane 交付的是隔离环境可复现的 fail-first 门禁与演练能力，不替代生产 canary。
- marker：`CRED-DIRECT-FLAG-ROLLBACK-DRILL-DONE`（分支已推并自核后才发 done；合并前状态为已结算待合）。
