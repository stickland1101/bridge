# broker investigate/* ref_allow — 拒在哪一层、最小放行面与回归证据 (20261216)

Lane: `lane-brokerinv1118` · Branch: `fix/broker-investigate-ref-allow-20261216`
Marker: `BROKER-INVESTIGATE-REF-ALLOW-1118-DONE`
基线: `beta` @ `d1bb7c8`（隔离 worktree `/work/bridge-brokerinv1118`）
Gate0: `/work` 正面存在、`/` 可用 106G，通过。

## 结论

1. **代码默认路径已放行 `investigate/*`**（846a556，已是 beta 祖先；当前
   基线再核实 `git merge-base --is-ancestor 846a556 beta` exit 0）。
   两个默认同步点当前仍在：
   - `internal/credbroker/capability.go:865` `DefaultGrants`：
     `ref_allow = fix/*, feat/*, investigate/*`，`ref_deny` 仍含
     main/master/beta，`force/delete=false`；
   - `internal/credbroker/keystore.go:480` `normalizePolicy`：git entry
     policy 的默认 `refs` 与上者一致，**仅在 `refs` 为空时填充**。
2. **线上 executor-cred 被拒的原因不在代码默认值，而在显式 entry 天花板。**
   该 entry 显式 `refs = fix/*, feat/*, beta, main, crawl/*`（无
   investigate），`normalizePolicy` 不会放宽显式 `refs`，因此：
   - 声明形状层（`LeaseSpec.Validate`）**不拒** `investigate/*`：它是合法的
     单段前缀；
   - **拒在签发/mint 层**：`LeaseIssuer.checkKeyGrants`
     (`leasebootstrap.go:374-387`) / `Server.checkKeyGrant`
     (`server.go:90-105`) → `KeyStore.CheckGrant` (`keystore.go:868-873`)
     逐条 `patternCovered(entry.Policy.Refs, pat)`，declaration 的
     `refs/heads/investigate/*` 超出 entry 天花板 → `Denial` code
     `scope-exceeded`（"ref pattern is wider than the keystore entry
     policy"）→ HTTP 403，token 不签发（fail closed，审计写 deny 行，
     `detail` 以 `keystore policy:` 开头）。
   - **推送层**是第二道：对已签发的 lease，若 grant 的 `ref_allow` 未含
     investigate，`capability.Authorize` (`capability.go:604`) 以
     `scope-exceeded`（"ref is outside ref_allow"）403，上游 ref 不动。
     所以入口放宽后，**旧 lease 仍会被拒**，需重新派发。
3. **本分支不改任何策略代码。** 对显式 entry 在代码里放宽 = 绕过 operator
   写的天花板，属安全回退，明确不做。最小修复面是数据/部署：
   entry policy `refs` 追加 `refs/heads/investigate/*`，declaration 的
   `ref_allow` 显式列出 `investigate/*`（`cmd/acp-remote/cred_dispatch.go`
   原样透传声明，不会从 entry 派生）。`deploy/cred-lease.spec.example.json`
   两个 grant 模板已含 investigate（bbb399e），可直接对照。

## 本分支变更（仅测试 + 本报告）

新增 `internal/credbroker/refallow_investigate_mint_test.go`，走真实
mint 路径（`LeaseIssuer.Bootstrap` → `checkKeyGrants` → `CheckGrant`），
不重复 846a556/bbb399e 已钉死的默认值与 relay E2E：

- `TestInvestigateLeaseMintRefusedByExplicitEntryCeiling`
  live 形状 entry（fix/feat/beta/main/crawl）：investigate 声明
  **形状校验通过**、mint 被 `scope-exceeded` 拒（scope 精确为
  `refs/heads/investigate/*`）、403 映射、无 token、store 零签发、审计
  deny 行 code/detail 正确；对照 fix/* 声明可 mint，但该 token 推
  investigate 在推送层 `scope-exceeded`（两层区分）。
- `TestInvestigateLeaseMintAllowedWithWidenedEntry`
  entry 仅追加 `refs/heads/investigate/*` 后同一声明可 mint：
  investigate 平铺/嵌套均放行；fix 仍放行；merge 目标 beta 仍放行；
  **main/master 直推仍 `protected-ref` 403**；跨仓 investigate
  `repo-not-allowed` 403；裸 `refs/heads/investigate` `scope-exceeded`。
- `TestInvestigateMergeGrantMainAndWildcardRepoStillRefused`
  `allow_integration`/`merge_ref` 指向 main 仍被拒（`allowedMergeRef` 只认
  beta/crawl，main 永不入 merge grant）；merge grant 的 repo 仍须精确绑定，
  `stickland1101/*.git` 通配被拒且不可 mint（"exact repo binding"）。

未改：`RefDeny`、protected refs、force/delete、repo 绑定/通配规则、
`capability.go` / `keystore.go` / `leasebootstrap.go` 任何策略代码。

## 测试结果

```text
go vet ./internal/credbroker/                                        # PASS
go test ./internal/credbroker/ -run 'TestInvestigateLeaseMint|TestInvestigateMergeGrant' -count=1 -v
  --- PASS: TestInvestigateLeaseMintRefusedByExplicitEntryCeiling
  --- PASS: TestInvestigateLeaseMintAllowedWithWidenedEntry (8 subtests)
  --- PASS: TestInvestigateMergeGrantMainAndWildcardRepoStillRefused
go test ./internal/credbroker/ -count=1                              # ok 39.359s
go test ./cmd/cred-lease/ -count=1                                   # ok
python3 deploy/test_cred_ingress_config.py                           # Ran 5 tests ... OK
```

`cmd/acp-remote`：首次整包运行 FAIL（未捕获具体用例，日志为
workspace-sync manifest 相关），立即重跑 `ok 82.150s`；本分支未触碰该包，
判为既有 flake，见“新问题”。

## 线上闭环（部署后由主会话执行，本分支不可代替）

1. 部署含 846a556（默认放行）的 beta 到 broker；
2. 把 `refs/heads/investigate/*` 加入 executor-cred entry policy 的 `refs`；
3. 在 dispatch declaration 的 `ref_allow` 显式加入
   `refs/heads/investigate/*`（`allow_integration` 仍只绑 beta/crawl，
   main 不加入）；
4. 用新 lane 以 probe 分支 `investigate/*` 实测 push（create + FF update），
   核对审计 code 不再是 `scope-exceeded` 且上游 ref 落地，才算线上闭环。
   旧 lease/旧 token 不在其列，必须重新签发。

## 新问题

- `cmd/acp-remote` 整包测试 flake：一次 FAIL、紧接一次 ok，线索为
  workspace-sync manifest 用例的临时目录/非普通文件日志；与本分支无关，
  建议后续 lane 单独定位（未在本 lane 改代码）。
