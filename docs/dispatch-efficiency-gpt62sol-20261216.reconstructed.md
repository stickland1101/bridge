# dispatch-efficiency 调研报告（重建件）

> **状态：不完整重建。** 原始 5645 bundle/patch 已随执行端 `/tmp` 丢失，codeg 会话转录
> 又因 broker 通道 ENOENT 不可读。本文件只记录能从 lane inbox 摘要确认的内容；
> 10 个开源方案的逐项细节无法恢复，不在此编造。
>
> 原始 lane: `dispatch-efficiency-gpt62sol-20261216`
> 原始目标分支（未创建）: `investigate/dispatch-efficiency-gpt62sol-20261216`
> 原始 patch（已丢失）:
> `/tmp/dispatch-efficiency-gpt62sol-20261216.uBNQvB/dispatch-efficiency-gpt62sol-20261216.patch`

## 可确认的结论

来自控制面 `/home/collin/.local/state/bridge/lane-inbox/dispatch-efficiency-gpt62sol-20261216/`
的 blocked seq 1/2：

- 报告已完成，覆盖 **10 个开源方案**。
- 修订版加入了以下主题：
  1. hook 防抖 / 中转；
  2. PLAN 归属；
  3. 路由设置竞态；
  4. capability 放置；
  5. 第二次部署背压。
- 单文件 patch 已通过 `git apply --check`。
- 该 lane 未推分支：`git clone`/push 经 `cred-git-helper` 时被拒绝认证，没有远端写入。
- 摘要明确要求"重新签发可读 beta、可推目标分支的单仓 capability"。

## 已知的阻塞链

1. 该 lane 的 capability 只允许 `fix/*, feat/*, beta, crawl/*`，目标
   `investigate/*` 不在 `ref_allow`。
2. keystore entry 天花板同样不含 `investigate/*`，mint 层会 `scope-exceeded`。
3. 旧 lease 快照不会因 renew 自动加宽，必须重新签发/派发。
4. 5645 的 patch 只存在于旧执行端 `/tmp`，迁移后不可找回。

## 明确缺口

- 10 个开源方案的名称、逐项对比、推荐排序与代码引用；
- 每个主题的具体改动建议、风险与测试；
- 原始 patch 的完整 diff。

## 恢复路径

1. 控制面恢复 codeg broker 通道后，用 `get_session_info(5645, max_messages=...)`
   读取转录，按原始 patch 重新生成完整报告；
2. 或从 codeg 任务附件/会话数据库中导出原始 patch；
3. 在线上 entry 与 declaration 放宽并重新派发后，把完整报告推到
   `investigate/dispatch-efficiency-gpt62sol-20261216`。

在此之前，本文件是该报告唯一可核实的远端副本（`fix/dispatch-efficiency-gpt62sol-20261216`）。
