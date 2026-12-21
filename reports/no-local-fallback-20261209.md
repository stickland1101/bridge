# acp-remote 禁止本地回退（2026-12-09）

## 1. 根因与证据

mcp-relay workspace 过滤部署后（2b0fedb 车），conv4203 QP attempt6
仍 BLOCKED：ACP terminal tool_call 原文落租约（05739eaf69cf、/work
可见、exit 0），但 pi bash 内联渲染在 codeg kata 沙箱失败（无 /work），
agent 采信沙箱结果判 BLOCKED。pi 进程本体在沙箱 = acp-remote 本地
回退（remote unavailable 时 adapter 在 codeg 沙箱运行）。conv4202
复验 lane 同刻绑定租约成功——回退逐会话随机（车后会话 SUSPENDED
竞态）。

## 2. 修复

spec 渲染统一追加 `-no-local-fallback`（rewriteArgs 保证 + antigravity
外壳）：无可用租约时走延迟绑定排队/显式失败，不再沙箱运行 adapter。
沙箱本地回退对所有租约 agent 都是错误落点（probe agent 尤其危险：
会产出假租约证据）。

## 3. 测试

TestRewriteArgsAddsNoLocalFallback PASS（追加 + 不重复）；go vet PASS。
双侧对账见合并记录。

## 4. 后续

合并→GHCR 车→注册表 7 agent spec 重存（args 带新 flag，回读核验）→
诊断复跑（须绑定租约或排队，永不沙箱）→QP attempt7。

## 5. 合并对账（2026-12-09）

租约双侧：main go test rc0；branch go test rc0；失败集对称差 0。
