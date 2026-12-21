# canonical relay 组规格欠采样修复（lane 4692 附带观察）

- 分支：`fix/bridge-canonical-relay-groups-20261213`，基于 beta `e310024`（派发时核实；main 未动 `c09a476`）。
- 隔离工作树：`/work/bridge-canonical-groups`（executor 沙箱 `b34b05a7d6b7`，控制面主机 `hcss-ecs-47d5` 未触碰）。
- 范围：只改仓内 canonical 规格 / 守卫 / 回归测试 / 文档；不改路由、注册策略、live 配置与运行时状态。

## 1. 复现（守卫对 live 三组欠采样）

2026-12-13 实况：`bridge-relay` 单进程托管 18880(agent) + 18881(colab) + 18882(kaggle/leased 组 B)。
修复前 canonical 规格只期待 `18881`，守卫白名单只有 `18881` / `18880,18881` 两种精确值：

```console
$ python3 deploy/relay-spec-guard.py plan --spec /tmp/lane-canonical-groups/repro/three-group-spec.json
SPEC-REJECT: canonical spec invariants violated
  DIFF env.RELAY_HEALTH_PORTS: want=['18880,18881', '18881'] got='18880,18881,18882'
  DIFF probes.health_urls: want='<needs a pinned RELAY_HEALTH_PORTS set>' got=[...18880..., ...18881..., ...18882...]
rc=1
```

即 `RELAY_HEALTH_PORTS=18880,18881,18882` 无法被表达；更严重的是 `guard`/`check` 会把三组
实况判成 drift，然后按欠采样规格自愈重建，把 agent/kaggle 两组打掉。18882 在 canonical
目录里此前**零命中**（`grep -rn 18882 deploy/watchdog deploy/relay-spec-guard*.py` 无结果），
仅有 `internal/executor/policy.go:88 DefaultLeasedRelayPort = 18882` 与
`reports/leased-runtime-20261203.md` 证明它是合法的 leased 组 B。

判定：**欠采样，不是有意设计**。文档里没有任何“live 允许与 canonical 不一致”的说明；
相反 `docs/relay-groups.md`、`run-control-docker.sh`、`reports/relay-spec-guard-20261211.md`
对端口集合的表述互相矛盾（18881 / 18880,18881），且都不含 18882。

## 2. 改动（最小对齐，不放宽门控）

| 文件 | 改动 |
| --- | --- |
| `deploy/watchdog/canonical/relay-rebuild-spec.json` | `env.RELAY_HEALTH_PORTS=18880,18881,18882`；`probes.health_urls` 三端口逐项对应；notes 更新为实况与合法子集规则 |
| `deploy/relay-spec-guard.py` | 用 `RELAY_GROUP_NAMES{18880:agent,18881:colab,18882:kaggle}` + `parse_port_set()` 取代两值白名单；强制升序、无重复/空白、必须含基线 `18881`、未知端口拒绝；`health_urls` 由端口派生并逐项比对；探针改为逐组各一次 |
| `deploy/relay-spec-guard-regress.py` | 默认 good state 改三组；新增 4 个合法子集接受用例、7 个拒绝用例、18881-only 容器被判 drift 并自愈为三组的用例 |
| `docs/relay-groups.md` | 第 1 节补 18882 说明；第 6 节改为三组实况 + 守卫接受的 4 种子集与拒绝条件 |
| `deploy/docker/healthcheck-relay.sh` | 仅注释：端口示例补 `18880,18881,18882` |

接受的合法集合（必须含 colab 18881）：`18881`、`18880,18881`、`18881,18882`、`18880,18881,18882`。
仍然拒绝：缺 18881、未知端口、重复、乱序、`health_urls` 少探/多探/错位、compose 路径、root 用户、缺 HOME。

## 3. 回测

```console
$ python3 -m py_compile deploy/relay-spec-guard.py deploy/relay-spec-guard-regress.py   # OK
$ bash -n deploy/relay-spec-guard-regress.sh deploy/docker/healthcheck-relay.sh        # OK
$ python3 deploy/relay-spec-guard.py plan                                             # SPEC-OK + DOCKER-RUN 三组
$ python3 deploy/relay-spec-guard-regress.py                                          # REGRESSION-OK (rc=0)
```

回归覆盖（全部 PASS）：11 个坏规格注入（含 `missing_colab_18881`、`unknown_port`、
`duplicate_port`、`unsorted_ports`、`url_swap_18880_18881`）、drift 自愈、无 drift 不重建、
18881-only 容器判 drift 并重建为三组、三组各探一次、4 个合法子集接受且只探自己的端口、
manual-bypass 标记、双侧对账 baseline-only 差异。

无 Go 变更，未跑 Go 工具链。

## 4. 范围外观察（未改）

- `deploy/docker/compose.control.yml:80` 仍为 `RELAY_HEALTH_PORTS: "18881"`，
  `deploy/docker/run-control-docker.sh:62` 仍为 `18880,18881`：都是替代部署路径，
  不在 canonical 重建入口上，且都落在守卫接受的合法子集内。
- live nginx `/v1/agents` 404 属运行时 `/etc`，归主会话，本 lane 未碰。

## 5. 合入后回测清单

- supervisor 提升 beta→main 后，`python3 deploy/relay-spec-guard-regress.py` 仍全绿。
- 控制面 `python3 deploy/relay-spec-guard.py check` 对 live 三组返回 `CHECK-OK`（不再误判 drift）。
- live `RELAY_HEALTH_PORTS` 与 canonical 三组一致；如某组按子集临时停用，规格与
  `health_urls` 同步改到同一子集。
