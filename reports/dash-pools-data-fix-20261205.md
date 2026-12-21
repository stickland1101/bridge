# Bridge Dash 三池页面数据修复

日期：2026-12-05
分支：`fix/dash-pools-data-20261205`
远端：`https://github.com/stickland1101/bridge.git`

## 缺陷与修复

- 启用门现在输出 `open`、`closed`、`unknown` 三态。策略文件存在但缺少 `floor.include_leased_pools` 时按默认 `false` 显示关闭，并注明“依据默认值 false”；文件缺失或不可读显示未知。
- 三池 24h 指标从 `sessions.jsonl` 按会话 ID 聚合，按 Colab、Kaggle、ModelScope 国内和 ModelScope 国际分组，计算有效运行分钟、完成率、启动延迟 p95 和中断损失；没有事件样本时兼容回退 `lease-params.json`。
- S(H) 与 RUL 少于 5 个样本时隐藏数值并显示 `样本不足（N）`，样本达到门槛才显示真实值。
- stopped、lost、terminated 租约不再生成执行端卡；过期租约保留并标记“已过期/不可服务”，排空和降级状态分别显示原因。
- agent 注册态 `unloaded` 显示“已停用（未加载）”，没有状态上报显示“未知（未上报）”。ModelScope/relay 的保护性 REGISTER 拒绝保留原因为排障依据；代理状态缺失继续明确显示“代理状态未上报”。

## 提交与远端

- `14a970b`：报告检查点，已推送并回读。
- `a77e540`：sessions.jsonl 指标、样本门槛与页面数据，已推送并回读。
- `1414a7f`：启用门三态和缺失键依据文案，已推送并回读。
- `a82c585`：执行端生命周期语义定向测试，已推送并回读。

最终远端 ref：`9b1ab383531ea7a504b8b99855b069b83ca3268d`

## 验证

- `/tmp/go1.27/bin/go test ./internal/dash -count=1`：通过。
- `/tmp/go1.27/bin/go test ./internal/sched -count=1`：通过。
- `/tmp/go1.27/bin/go test ./... -count=1`：全部通过。
- `/tmp/go1.27/bin/go vet ./...`：通过，无输出。
- `/tmp/go1.27/bin/go test -race ./internal/dash -count=1`：通过。
- `main` 与当前分支的 `go test ./internal/dash -count=1` 均通过，失败集差异为零。
- 390px 截图证据：[dash-pools-390px.png](evidence/dash-pools-390px.png)，实际尺寸 `390 x 1200`，由 Playwright Chromium 生成；页面可见启用门关闭语义与依据文案。
- 工作树在最终提交后应保持干净，分支未合入 `main`。

DASH-POOLS-DATA-FIX-DONE
turn_end: 2026-12-05T06:24:00Z
