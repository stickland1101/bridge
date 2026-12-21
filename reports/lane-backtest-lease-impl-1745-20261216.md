# Lane/回测/租约关系模型一期结算报告

- Lane: `lane-backtestmodel1745`
- 分支: `fix/lane-backtest-lease-impl-20261216`
- 合入目标: `beta`
- Marker: `LANE-BACKTEST-LEASE-IMPL-1745-DONE`
- 日期: 2026-12-16

## Gate0

- hostname `d7f0ad630c75`（12 位 hex，不单独作为沙箱证明）
- `/work` 存在且可写：`touch /work/.write-test-*` 成功
- `df -h /work`：overlay 108G，108G avail，1% used（≥20G）
- 结论：PASS，未触发 BLOCKED。

## 实施范围

在 `beta` 头 `1977153` 基础上，实现**API 只读面**（不做关系模型落库）：

- `internal/backtest/relations.go`：lane / backtest / lease 关系快照、关系边、
  诊断、依赖环与逐任务就绪判定。
- `internal/backtest/relations_test.go`：覆盖正常路径、租约过期/释放、代际不一致、
  依赖失败/未知、隐式阶段屏障、阶段倒置与依赖环、缺失引用、确定性排序、
  防御性拷贝、默认值归一化、结构性错误、NowMS 覆盖与 TaskKind 语义。
- `docs/backtest-lane-lease-relations-20261216.md`：一期范围、模型、就绪规则、
  API 用法与非目标。

范围选择依据：仓内对齐文档把关系模型落库/字段扩展留给后续阶段，并建议在队列
schema 下一版本统一设计；因此一期只做只读投影，不改 schema、不改状态机、不领取
或续期租约。

## 测试

命令：

```bash
go test ./internal/backtest ./internal/lanequeue ./internal/sched -count=1
```

结果：

```text
ok  github.com/stickland1101/bridge/internal/backtest  0.865s
ok  github.com/stickland1101/bridge/internal/lanequeue  2.608s
ok  github.com/stickland1101/bridge/internal/sched      3.798s
```

另执行 `go build ./...` 通过。

## 分支

- 实现头（已推远端）：`728634f`（`37b64fe` 的既有实现 + 合并 `beta`）
- 远端核对：`git ls-remote --heads origin fix/lane-backtest-lease-impl-20261216`
  → `728634fa1e11aafbedc93c9ac90fc5d4cc88613b`
- 未推送 `main`，未部署/重启/改控制面配置。

## 新问题

5475 关系模型设计文档未在 `beta` 仓内找到（`internal/backtest/types.go` 与
`docs/backtest-env-separation-v3-20261216.md` 仅把它作为对齐点引用）。
本期按已有对齐点选择只读 API 面，不阻塞交付；建议后续把 5475 设计文档入库，
以便落库/调度二期有明确的字段与状态迁移依据。
