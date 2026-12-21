# 回测 action 化 digest 缓存一期（2026-12-16）

分支：`fix/backtest-digest-cache-20261216`　标记：`BACKTEST-DIGEST-CACHE-1333-DONE`
基线：`origin/beta@faf48f5eab15dfba517d26efcf10fd9574d11d06`
隔离 worktree：`/work/bridge-lane-btdigest1333-uniq`　会话目录：`/tmp/lane-btdigest1333`

## 1. Gate0 与隔离

- `/work` 存在；仓库 origin 为 `code.stickland.top/.../github/stickland1101/bridge.git`，含 `stickland1101/bridge`。
- 主机名 `1b7f55cfdcf2`（12 位 hex，正常；非 `hcss-ecs-47d5`）。
- `df /work` 可用 106G（>= 20G）。
- 凭据经既有 `BRIDGE_CRED_*` + `cred-git-helper` 能力代理获取；仓库以 `--filter=tree:0` 部分克隆，默认只抓 `beta`。
- 结论：**Gate0 PASS**。
- 说明：本轮中途遇到会话迁移，容器内 `/work/bridge` 被重置；已用能力代理重新建立 `tree:0` 部分克隆及隔离 worktree 后再落盘（磁盘上此前无代码残留）。

## 2. 改动范围

仅新增：

- `internal/backtest/action_cache.go`：回测 action 输入 digest、缓存读写、并发合并/加锁、容量上限与 LRU 淘汰。
- `internal/backtest/action_cache_test.go`：命中、失效矩阵、损坏/篡改、执行失败、并发、两实例跨进程模拟、按条目/字节淘汰、打开时收缩与临时文件清理测试。
- 本报告。

未修改任何部署配置、CLI 入口或 `go.mod` 依赖；只复用既有标准库与 `internal/fslock`。

## 3. 缓存键构成（输入 digest）

`ActionInput` 六个字段全部进入规范化输入，再计算 SHA-256（64 位小写 hex）：

```
canonical = {
  "schema_version": "backtest-action-input/v1",
  "action":         <action 名，如 backtest.check / backtest.gate / backtest.post>,
  "code_tree":      <代码树 digest/标识>,
  "params":         <规范化 JSON 参数>,
  "data_version":   <数据版本>,
  "env_fingerprint":<环境指纹>
}
digest = sha256(canonical_json).hex
```

规则：

- `action` / `code_tree` / `data_version` / `env_fingerprint` 必须非空（去首尾空白后校验），缺失直接 fail-closed 报错。
- `params` 接受任意合法 JSON；空值按 `{}`；使用 `json.Decoder.UseNumber` 保真数字，再经 `json.Marshal` 得到 key 排序、无多余空白的规范 JSON。因此对象 key 顺序和空白不影响 digest，但参数值/新增 key/类型变化会改变 digest。
- `schema_version` 固定参与计算；未来改 schema 会自然全量失效。
- 缓存文件路径：`<cache_dir>/<digest>.json`；默认目录优先级：
  `BRIDGE_BACKTEST_CACHE_DIR` > `BRIDGE_STATE_DIR/backtest-action-cache` >
  `~/.local/state/bridge/backtest-action-cache`（无 HOME 时 `/tmp/bridge-backtest-action-cache`）。

## 4. 命中/未命中语义

- **命中**：读取 `<digest>.json`，校验条目版本、`digest`/`source_digest`、`result` 为合法 JSON、根据条目 `input` 重算 digest 与请求一致且规范化输入完全一致；通过后刷新文件 mtime（LRU），返回：
  - `digest = <输入 digest>`
  - `source_digest = <同一 digest>`（明确标注来源缓存 digest）
  - `cache_hit = true`
  - `result = 缓存结果`
  - 不调用执行器。
- **未命中**：在逐 key 分片文件锁内二次查缓存仍无，则执行 `ActionExecutor`：
  - 执行器返回 error 或结果不是合法 JSON：不写缓存，返回错误。
  - 成功：写临时文件（0600，fsync）→ 设置 mtime → 原子 rename 到 `<digest>.json` → 触发淘汰；返回 `cache_hit=false`、`source_digest=<digest>`、`cached=true`。
  - 单条目序列化后大于 `MaxBytes`：不落盘，仍返回执行结果，`cached=false`。
- 同进程同 digest 并发未命中：in-flight 合并，只有一个 goroutine 真正执行；其余等待并复用结果，标记 `cache_hit=true`。
- 不同进程/不同 Cache 实例同 digest：`fslock` 分片锁串行化并二次查缓存，保证只有一个执行；最多 256 个分片锁文件（digest 前 2 位），避免 inode 无界增长。

## 5. 失效矩阵

| 输入变化 | digest | 行为 | 单测覆盖 |
|---|---|---|---|
| `action` 改变 | 改变 | 未命中，重新执行并写新条目 | `TestActionCacheInvalidationMatrix` |
| 代码树 `code_tree` 改变 | 改变 | 未命中重跑 | 同上 |
| 参数值改变 / 新增参数 key | 改变 | 未命中重跑 | 同上 |
| `data_version` 改变 | 改变 | 未命中重跑 | 同上 |
| 环境指纹 `env_fingerprint` 改变 | 改变 | 未命中重跑 | 同上 |
| `params` 仅 key 顺序/空白不同 | 不变 | 命中复用 | `TestActionInputDigestCanonicalAndRequiredFields` / `TestActionCacheHit...` |
| schema 版本改变 | 改变 | 全量失效（固定参与 canonical） | 设计保证 |
| 缓存 JSON 损坏 / 截断 | — | 按未命中处理，执行后覆盖修复 | `TestActionCacheCorruptOrTamperedEntryIsMiss` |
| 条目 `input` 被篡改与 digest 不匹配 | — | 按未命中处理并覆盖修复 | 同上 |
| 执行器报错 / 返回非法 JSON | — | 不写缓存 | `TestActionCacheExecutorErrorOrInvalidResultNotCached` |
| 原输入仍在缓存中 | 不变 | 仍可命中旧条目（未被误删） | `TestActionCacheInvalidationMatrix` 末尾 |

任一参与计算的输入变化都会改变 digest，因此不存在“旧结果被错误复用”的路径。

## 6. 并发写安全与容量淘汰

- 进程内：`ActionCache.mu` 保护 in-flight 表；同 digest 合并，不同 digest 并行执行。
- 跨进程：`fslock` 排他锁；写条目/淘汰用全局 `.cache.lock`，action 执行用 `locks/<digest[:2]>.lock` 分片锁（持锁期间二次查缓存）。
- 原子写：同目录临时文件 + fsync + `Chtimes` + rename；读方不会看到半截 JSON。持有全局锁时清理 `.tmp-*` 崩溃遗留文件，避免临时文件绕过容量统计。
- 损坏条目按 miss 处理而非报错拖垮回测；文件权限目录 0700、条目/锁 0600。
- 容量：`MaxEntries` 默认 512、`MaxBytes` 默认 64 MiB；`OpenActionCache` 时若已有目录超限立即收敛。
- 淘汰：按文件 mtime 做 LRU（最旧优先）；命中时刷新 mtime；刚写入的条目保护不删；逐个删除直到条目数与总字节数都达标。测试覆盖按条目淘汰、按字节淘汰、命中刷新 LRU、单条目过大不落盘、打开时收缩。

## 7. 测试与回测结果

执行命令（基线 `origin/beta@faf48f5`）：

```text
go test -count=1 ./internal/backtest ./internal/fslock ./internal/lanequeue
ok  github.com/stickland1101/bridge/internal/backtest   0.839s
ok  github.com/stickland1101/bridge/internal/fslock      0.053s
ok  github.com/stickland1101/bridge/internal/lanequeue   1.576s

go test -race -count=1 ./internal/backtest
ok  github.com/stickland1101/bridge/internal/backtest   2.183s

go test -cover -count=1 ./internal/backtest
ok  github.com/stickland1101/bridge/internal/backtest   0.715s  coverage: 75.9% of statements

go vet ./internal/backtest   # exit 0
```

- 相关包全绿；`-race` 通过。
- 回测：缓存命中/失效/并发/淘汰相关单测已重跑通过；本分支未改动部署配置，也未执行线上部署。
- 部署后线上命中率复验：**待提升后**（需后续将 `ActionCache.Run` 接入实际回测 action 执行路径并部署，再观测命中率与缓存占用）。

## 8. 新问题（已结算/非阻塞）

1. **基线 beta 尚无 `internal/backtest` / `internal/envsep` 骨架**：当前 `origin/beta` 只有 lanequeue/artifact 等；此前调查的 `fix/backtest-check-gate-post-20261216`（`internal/backtest/types.go` 等）与 `fix/backtest-env-separation-v3-20261216`（`internal/envsep`）仍在未合入分支。本分支以独立包 `internal/backtest` 落地缓存，API 全部用 `Action*` 命名以降低后续合并冲突；后续接入时把 candidate tree digest 填入 `CodeTree`、envsep 指纹填入 `EnvFingerprint` 即可。结算：一期自包含可用，合入后按此对接。
2. **任务背景标识未在仓内定位**：`oss-lbl-terms-ephemeral-sandbox` 与 `PLAN P1/P2` 未找到对应仓内文档（此前已查树/分支列表/提交信息）。结算：按任务正文 + 现有 beta 约定实现，不阻塞。
3. **会话迁移导致 `/work/bridge` 重建**：已用 capability helper 重新做 `tree:0` 部分克隆，未匿名克隆、未全量懒取；磁盘上无本轮已写代码丢失。结算：继续在原定分支/worktree 完成。
4. **一期范围边界**：缓存只存成功 JSON 结果、按输入 digest 失效（无 TTL/手动清理 CLI）；命中率与真实 action 集成需后续阶段。结算：作为二期候选，不阻塞本期验收。

`BACKTEST-DIGEST-CACHE-1333-DONE`
