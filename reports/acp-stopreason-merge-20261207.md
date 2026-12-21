# ACP stopReason 合法性守卫合入报告（merge lane, 20261207）

- 分支：merge/acp-stopreason-valid-20261207
- 前提 main：d1508f9ccda3bf7cbddbb1de77a3d056f79c0b97
- 候选：fix/acp-stopreason-valid-20261206 @ b7aca3b3d362e198a5748708b784da3a54748c2b
- 复验：verify/acp-stopreason-valid-20261207 @ 3be9bfc128dffdca0c3008b23c98fdad50bfd71a（PASS，不复做语义审计）

## Gate0 凭据自证

- 凭据自 /work/credstage/.git-credentials 复制到 ~/.config/git/credentials 与 ~/.git-credentials（600），credential.helper=store；未打印任何密钥。
- GIT_TERMINAL_PROMPT=0 git ls-remote 三头 rc=0：
  - main = d1508f9ccda3bf7cbddbb1de77a3d056f79c0b97（== 前提，无漂移）
  - fix/acp-stopreason-valid-20261206 = b7aca3b3d362e198a5748708b784da3a54748c2b
  - verify/acp-stopreason-valid-20261207 = 3be9bfc128dffdca0c3008b23c98fdad50bfd71a
- Go 1.27.0 已就位（无需安装）。Gate0 PASS。

## S1 祖先与差异审计

- merge-base(main, cand) = d1508f9ccda3bf7cbddbb1de77a3d056f79c0b97（= main 头，无分叉，可 fast-forward 语义合入）
- 候选领先 main 提交：7508e6e, 647801f, 76b5ba0, b6fe7d9, 926c91d, f34b6bb, d89e515(merge main), b7aca3b
- name-only 差异（main...cand）共 13 文件：
  - 守卫代码：internal/sessionclient/turnretry.go
  - 测试：internal/sessionclient/stopreason_guard_test.go(新增), turnretry_test.go, settlegrace_test.go, tests/test_piacp_retry_settled.py, tests/piacp_acp_client.py, tests/fixtures/piacp-retry/{empty_180,error_cancel_180,terminal_error_180}.json
  - bundle dist：deploy/docker/pi-acp-mcp-patched-dist.js
  - 三 pin：internal/artifact/agents.json（仅 2 行：sha256→1477fc85…、required false→true）
  - 报告：reports/acp-stopreason-valid-20261206.md, reports/stopreason-seg1-inventory-20261206.md
- 无 deploy 启用门/compose/probe/spec 语义改动（deploy 下仅 dist 文件）；无密钥/token/nonce 明文（扫描命中仅 stopReason 字面量 max_tokens）。
- 结论：差异范围符合预期，S1 PASS。

## S2 合入与三 pin 核对

- 合入方式：git merge --no-ff origin/fix/acp-stopreason-valid-20261206
- 合入提交：644e4188566789690799742d16e1a6704fcc7345
- 双亲：71758834a17b487c2c5303c0cc51458af54ecc58（merge 分支检查点）+ b7aca3b3d362e198a5748708b784da3a54748c2b（候选）
- 无冲突（merge-base == main 头）。
- 三 pin 核对：
  - internal/artifact/agents.json：sha256=1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549，required=true ✓
  - bridge-artifacts pi-acp-pkg.cjs 重算 sha256=1477fc85…f549 ✓；pi-acp-pkg.cjs.sha256 文件内容一致 ✓；artifacts main @ e6a9113（repin 1477fc85）✓
  - colab-lab 只读核对：harness/artifacts-colab.json 与 harness/modelscope_lease.py 均为 1477fc85…（未改动 colab-lab）✓
- 结论：三 pin 一致，S2 PASS。

## S3 双侧对账

- 基线树：/work/merge-base-main @ d1508f9ccda3bf7cbddbb1de77a3d056f79c0b97
- 合入树：/work/merge-acp-20261207 @ 644e4188566789690799742d16e1a6704fcc7345
- 基线：go vet ./... rc=0；go test ./... rc=0；包数 52（48 有测试包全 ok，4 包无测试文件）；失败集 ∅
- 合入：go vet ./... rc=0；go test ./... rc=0；包数 52（48 有测试包全 ok，4 包无测试文件）；失败集 ∅
- 失败集对称差 = ∅（0），包集合对称差 = ∅（0）。
- 结论：双侧对称差 0，S3 PASS（未收窄 gate）。

## S3 定向三守卫测试

- go test ./internal/sessionclient -run 'TestGuardStopReasonLineTable|TestTurnRetryWriterGuardForwardsLegal|TestTurnRetryWriterGuardRewritesHeldOnFlush' -count=1 -v → 3/3 PASS，rc=0
- 同上 -race -count=3 → ok，rc=0
- 结论：定向测试全绿。

## S4 推 main 与 Actions/GHCR 登记

- 推 main：git push origin HEAD:main（非 force），d1508f9..ea7a653
- 回读：refs/heads/main = ea7a653fc90d13ab77eb2a01f54ad8dca4074224（== 本地合入头）
- GitHub Actions：Docker images workflow run 47710400910，branch=main，head_sha=ea7a653，event=push，status=in_progress（created 2026-12-06T22:29:29Z）
- GHCR：bridge-control/bridge-relay :ea7a653 尚未出现（manifest 404；对照 :d1508f9 为 200，查询方法有效）。仅登记，不部署、不重启、不改启用门/probe/spec。

## S5 合入后下一步

- 监督 GHCR 车：等 Docker images run 47710400910 完成、:ea7a653 镜像就绪并核 rev 标签后拉取/部署（本 lane 不部署）。
- 0.1.27 发布车：镜像就绪后发布。
- 重试注入 step6：发布后注入重试场景复验。
- transcript-sync 排其后，注意 PyYAML 依赖提醒。