# relay STREAM-DROP 根因同口径复测（20261220）

- Marker：`RELAY-STREAMDROP-ROOTCAUSE-DONE`
- 分支：`fix/relay-streamdrop-rootcause-20261220`（base = `origin/beta` @ `13eb23e42c4fc2939f3b360a9bc5f1573e56cfd5`；本报告提交后的头以 `git ls-remote` 回读为准，文件内不自引用）
- 目标仓/合入目标：`bridge` / `beta`
- 结论：**PASS（无代码改动，报告-only）**。5801/6359/6368 三支的语义都已在 beta 落地或被更强实现取代；无冲突源码需要再合。失败验收在旧基线上复现，当前 beta 全部通过；真 `relay`+`serve` 冒烟通过。

## 0. Gate0 / 隔离 / clone

| 项 | 实测 |
|---|---|
| 主机名 | `4200640a3a51`（非控制面 `hcss-ecs-47d5`） |
| `/work` | 存在（`WORK_DIR=present`） |
| 磁盘 | `overlay 108G 12G 97G 11% /` |
| git rewrite/credential | `credential.helper !cred-git-helper`；`github.com`/`git@github.com:` 与 `cnb.cool` 均 rewrite 到 `code.stickland.top` broker URL。无需手工补 rewrite |
| 隔离目录 | `/work/bridge-lane-relay-streamdrop-rootcause-20261220-20261220-041902-38227`（独立 clone，未用共享 checkout） |
| 会话临时目录 | `/tmp/lane-relay-streamdrop-rootcause-20261220/` |

clone 前先查 `git config --get-regexp 'insteadOf|credential'`，rewrite 已存在，直接用 broker URL 隔离 clone；未匿名直连 GitHub 私仓。

## 1. 三支 ls-remote / 祖先核对

`origin/beta=13eb23e`，`origin/main=426434b`（本日实测）。仓内没有 lane 号到分支名的注册表，5801 无法唯一解析；下面把它两种可能对应支都核到，交并结论一致：**都不需要再合入**。

| 任务号 | 远端 ref | 头 | 与 beta 关系 | 判定 |
|---|---|---|---|---|
| 5801 候选 A | `fix/relay-closefin-retest-20261218` | `03e48da` | 非祖先；unique=1；behind=677；mb=`3cc0ea3`；merge-tree rc=0 | 唯一提交是 close_fin 复测报告，结论 UNKNOWN（“线上版本与 4h 复测 UNKNOWN/未执行”）。本报告在 beta 上重测并取代该结论；无代码可合 |
| 5801 候选 B | `fix/relay-streamdrop-rootcause-20261216` | ref **MISSING**；报告链 tip `8e7523a` | `8e7523a` 已是 beta/main 祖先 | no-op |
| 6359 | `fix/relay-detach-backend-stream-20261219` | `2886565` | 非祖先；unique=1；behind=386；mb=`7d80b3e`；merge-tree **rc=1**，`CONFLICT (content) internal/relay/relay.go` | 语义冲突；beta 的实现更强，跳过，不强解（见 §2） |
| 6368 | `fix/relay-detach-semantic-20261219` | ref **MISSING**；`f00aee2` | `f00aee2`/`434bc7a`/`f70b834` 均为 beta/main 祖先 | no-op（经批量 merge 已入） |

补充：`fix/relay-stream-drop-20261218b` @`e3ddf66` 也是非祖先报告支（behind=424，mb=`78d64cf`），本次未见需要合入的代码；`fix/relay-closefin-retest-20261218` 见上。

## 2. 语义冲突择优（6359）

- beta 已有 `c1f9349 fix(relay): drain backend-removed tunnels instead of closing active stream`，且 `998020e test(relay): guard multi-stream backend-removed drain; settle 6359 superseded`（`998020e` 在 beta，main 仅缺这一测试提交，生产代码无差）。
- 把 6359 的源测试文件贴到 beta 树上跑：`go test ./internal/relay -run '^TestDetachBackendDrainsInFlightStream$' -count=1 -v` → `SOURCE_TEST_ON_BETA_RC=0`，`--- PASS`。
- `merge-tree` 预演在 `internal/relay/relay.go` 冲突；6359 是单流旧实现，beta 是 drain + 多流并发回归。**择优保留 beta，不 cherry-pick 6359**。本支基于 beta，即已集成更优语义。
- 6368 的所有报告提交已是 beta/main 祖先，无冲突。

## 3. 先失败验收（复现 DROP 计数 / close_fin 口径）

### 3.1 正常完成不应计 DROP

在 `557f825^`（=`0037a68`，FIN 修复前）建 detached worktree，只贴入同一验收测试、不改旧生产代码：

```
go test ./internal/relay -run '^TestAcceptNormalCompletionNoStreamDrop$' -count=1 -v
```

基线 rc=1：

```
zz_rootcause_accept_test.go:18: 正常请求完成不应计 STREAM-DROP，实际 1
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:54492 class=remote-rst err=<nil>
--- FAIL: TestAcceptNormalCompletionNoStreamDrop (0.31s)
FAIL	github.com/stickland1101/bridge/internal/relay	0.320s
```

同一测试在当前 beta 树 rc=0：

```
--- PASS: TestAcceptNormalCompletionNoStreamDrop (0.32s)
PASS
ok  	github.com/stickland1101/bridge/internal/relay	0.341s
```

说明：正常请求完成曾被当成 RST 记 1 条 drop；`557f825`（FIN）与 `78d730d`（按 close_fin 能力分类 RST）已在 beta/main 修复。当前 close_fin 分类定向测试通过：legacy-rst → `class=remote-rst err=<nil>`（兼容限频），fin-peer-rst → 真异常 `remote-reset`（逐条可见）。

### 3.2 后端移除必须 drain，不能杀在途流

`scripts/relay-stream-drop-root2-repro.sh --baseline 7d80b3e`（脚本内层 go test）rc=0（脚本语义：基线失败已确认）：

```
relay_backend_removed_drain_test.go:95: part2 应恰出现 1 次（0），剩余 ""
    RELAY-STREAM-DROP backend=agent remote=127.0.0.1:37272 class=tunnel-closed err=tunnel: closed
--- FAIL: TestBackendRemovedDrainsActiveTunnel (0.04s)
FAIL	github.com/stickland1101/bridge/internal/relay	0.096s
BASELINE_FAIL_CONFIRMED rev=7d80b3e (expected: 在途流被 tunnel-closed/backend-removed 切断)
```

当前 beta 同一脚本 rc=0：

```
--- PASS: TestBackendRemovedDrainsActiveTunnel (0.04s)
PASS
ok  	github.com/stickland1101/bridge/internal/relay	0.089s
ACCEPTANCE_PASS ^TestBackendRemovedDrainsActiveTunnel$
```

## 4. 测试

| 命令 | rc | 结果 |
|---|---|---|
| `go test ./internal/relay -count=1 -timeout 10m` | 0 | `ok github.com/stickland1101/bridge/internal/relay 6.516s`（go1.27.5 linux/amd64） |
| `go test ./internal/relay -run '^(TestCloseFINPeerNormalCloseIsNotDropAndExposed\|TestCloseFINAwareResetClassification\|TestDialAdvertisesCloseFINAndNormalRequestsNoDrop\|TestStreamDropClassMapping\|TestStreamDropClassForPeerFINCapability\|TestBackendRemovedDrainsActiveTunnel\|TestDetachBackendDrainsAllInFlightStreams)$' -count=1 -v` | 0 | 7 个顶层测试全 PASS，`ok ... 0.574s` |

本 lane **无生产代码/测试改动**，故无“修改模块”冒烟；仍按要求做了真 relay/serve 冒烟（§5）。

## 5. 真 relay + serve 冒烟

脚本：`scripts/relay-stream-drop-root2-smoke.sh`（复制到会话目录，仅把 `ROOT` 指到本隔离 clone、`TMP` 指到会话临时目录；真实启动 `bridge relay` 与 `bridge serve`，在途请求时从 backends.json 删后端）。

```
bash /tmp/lane-relay-streamdrop-rootcause-20261220/smoke.sh
SMOKE_RC=0
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
```

保留日志的复跑（rc=0）原文要点：

```
REGISTER OK name=health remote=127.0.0.1:50428 mux=v2 close_fin=true
REGISTER OK name=agent remote=127.0.0.1:50438 mux=v2 close_fin=true
BACKEND-REMOVED name=agent remote=127.0.0.1:50438 old_streams=1 action=drain
REGISTER-RETIRE name=agent old_remote=127.0.0.1:50438 streams=0（旧隧道已排空，关闭）
```

在途请求与后端移除窗口内 **0 条** `RELAY-STREAM-DROP`（脚本第 214 行 grep 通过）。进程退出窗口另有 1 条 health 保活流的 `class=tunnel-closed`，与 `DISCONNECT-CLASS ... kind=planned reason="planned: relay closed tunnel (relay-close)"` 成对，是 `Server.Close` 强制收流的预期行为（进程退出、统计归零），不判为回归。

## 6. 新问题

- 无阻塞性新问题。
- 观察（非缺陷）：relay 进程退出时仍会把在途保活流记 1 条 `tunnel-closed` STREAM-DROP；若外部在退出瞬间抓取计数，会看到这 1 条。当前设计如此，且与 planned disconnect 分类一致，本 lane 不改。
- 5801 的 lane 号无法从仓内元数据唯一映射到分支；本报告用候选并集核对（§1），不影响“无需合入”的结论。

## 7. 合入/删除结算

- 本支只推 `fix/relay-streamdrop-rootcause-20261220`，不直推 main/beta。
- 无源码需要合入 beta；6359 冲突支跳过，6368/5801 候选均为 no-op 或报告-only。
- 未删除他 lane 的源支（非本 lane 所有）；6359/5801 候选 A 仍在远端，6368/rootcause-20261216 ref 已由上游删除。
