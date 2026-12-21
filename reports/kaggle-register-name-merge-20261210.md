# Kaggle 注册名修复 — 合入报告 (REGNAME)

lane: bridge 合入 lane (串行 main 写者, 本轮唯一); 只合入, 不部署/不重启。
远端(显式): https://github.com/stickland1101/bridge.git
hostname: dca504b7430a
pwd(开工时): /tmp
前提 main: 98f5300328de6df67472597246f27cc35f6f8922
候选: fix/kaggle-register-name-20261210 @cba00988427c78c8f6176de9073650f432b43f61
合入分支: merge/kaggle-register-name-20261210
报告: reports/kaggle-register-name-merge-20261210.md (分块, 每块<=40行)

## Gate0 (先于一切代码, 不过不开工)
- `mkdir -p ~/.config/git`; 拷贝 credstage 凭据
  `/work/credstage/.git-credentials` -> `~/.config/git/credentials`; `chmod 600`。
- `git config --global credential.helper "store --file=$HOME/.config/git/credentials"`。
- `ls -l ~/.config/git/credentials`:
  `-rw------- 1 root root 397 ... /tmp/.config/git/credentials` (内容不录)。
- `git ls-remote https://github.com/stickland1101/bridge.git` rc=0, 关键行:
  `98f5300328de... HEAD` / `refs/heads/main`
  `cba00988427c... refs/heads/fix/kaggle-register-name-20261210`
- 远端只认上述显式 URL, 未从任何租约文件推断远端。
- 克隆: `git clone <URL> bridge` rc=0; `origin` fetch/push 均为该 URL。
- 工具链: 本容器无 go, 装 Go 1.27.4 到 /tmp/gosdk,
  `go version go1.27.4 linux/amd64` rc=0 (与 go.mod 1.27 一致)。
Gate0 结论: PASS

## M1 本地 merge 候选到 main (ort)
- merge-base(main,candidate)=`497bc7e94f3311f416ff59ab4d14075acf8b9f6c`
- main_is_ancestor_of_candidate=no; candidate_is_ancestor_of_main=no (分叉)
- main..candidate 仅 2 commits:
  `3e2026c fix(relay): per-lease Backend==name binding, legacy...`
  `cba0098 test(relay): per-lease unique-name deterministic tests...`
- candidate..main 仅 reports/ci retrigger 5 commits (98f5300 止)。
- 命令: `git checkout -b merge/kaggle-register-name-20261210 origin/main`
  `git merge --no-ff -s ort -m "merge: fix/... @cba0098 into main (REGNAME)"`
  `origin/fix/kaggle-register-name-20261210`
- `merge_rc=0`; stdout:
```
Merge made by the 'ort' strategy.
 cmd/bridge/relaygroups.go             |   7 +-
 internal/relay/relay.go               | 113 +++++++++++++++++++--
 internal/relay/relay_perlease_test.go | 185 ++++++++++++++++++++++++++++++++++
 3 files changed, 291 insertions(+), 14 deletions(-)
```
- 冲突面 0 (`git diff --name-only --diff-filter=U` 空); reports 文件未删。
- merge 头 `2574ca04d8a110c990aa4d0c6b5420e015426a9a`
  双亲 `98f5300328de... cba00988427c...` (rev-list --parents 原文)。
- 合入树定向: `go test ./internal/relay -run 'TestPerLeaseSlotNamesCoexistNoReplace|TestPerLeaseBindingRejectsCrossSlot|TestDynamicLeaseBackedSlotNameAccepted|TestLegacySharedNamesStillAccepted' -count=1 -v`
  结果 4/4 PASS, `targeted4_rc=0`, `ok .../internal/relay 0.033s`。
M1 结论: PASS

## M2 双边全量 (premise main vs merged, 顺序单跑)
- worktree: premise detached @98f5300328de..., merged detached @2574ca04...
- 方法: 单个 detached 脚本顺序跑 (不并行双侧), 写 log+.rc, 回合内轮询
  `bilateral.done` 至完成, 无后台任务遗留 (`ps` 无 run-bilateral/go test)。
- 每侧逐字: `go vet ./...`; `go test ./... -count=1`
  环境 `PATH=/tmp/gosdk/bin:$PATH`, BRIDGE_AGENT unset, go1.27.4。
- 时间: start 2026-12-09T20:13:49Z, done 2026-12-09T20:19:14Z。
- rc 原文:
```
premise-vet.rc=0
premise-test.rc=0
merged-vet.rc=0
merged-test.rc=0
```
- premise-vet.log 11 行 (仅 go downloading), merged-vet.log 0 行。
- test ok 计数: premise `ok=48 notest=4`; merged `ok=48 notest=4`
  (含新增 internal/relay 包, 两侧同包数: 新测试在 relay 包内)。
- merged relay 行: `ok github.com/stickland1101/bridge/internal/relay 0.315s`
- premise relay 行: `ok github.com/stickland1101/bridge/internal/relay 0.231s`
M2 结论: 双边全绿 (vet 0/0, test 0/0)

## M2b 失败集 symdiff 与分类
- 提取: `grep -E "^(--- FAIL:|    --- FAIL:|FAIL github\\.com/)" <log>`
  premise 原始失败集: 空 (none); merged 原始失败集: 空 (none)。
- 原始 `comm -3 premise-fails.sorted merged-fails.sorted` 输出: 空, rc=0。
- 原始 `diff -u premise merged` 输出: 空, diff_rc=0。
- 归一化(去 duration 再 sort -u): 两侧均 0 行;
  `comm -3` 空, `diff -u` 空 (norm_diff_rc=0)。
- 即 raw 与 normalized symdiff 均为空, 且双边全绿满足放行条件。
- script-error 分类 grep
  `build failed|[build failed]|panic:|signal: killed|cannot find|undefined:|syntax error`
  四日志 (premise/merged × vet/test) 均 0 命中 -> script-error=0。
- test-failure: 两侧均 0 条 `--- FAIL` -> test-failure=0。
- 无 flake 隔离复跑必要 (无红可证伪); 未改断言/无 Skip/无 sleep/retry 注入;
  每侧全量单次运行 (`-count=1`), 顺序跑避免端口/资源干扰。
M2b 结论: PASS (symdiff 空, 全绿, script-error 0 / test-failure 0)

## M3 推 main 前复核
- 本 chunk push 后 merge 头即待推 main 头 (见下一 chunk 提交号链)。
- 推前将再次 `git ls-remote ... refs/heads/main` 核仍为 98f5300,
  未移动才 FF; 若已移动则停推重做 merge (本报告下一 chunk 记录原文)。
