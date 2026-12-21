# MERGE-BRIDGE-EM-DONE（pi-acp-dist-pin2 + dash-provider-envelope 合 beta；ek 已合 no-op）

- repo：`bridge`；目标支：`beta`
- lane 支：`fix/merge-bridge-batch-em-20261221`
- marker：`MERGE-BRIDGE-EM-DONE`

## 1. Gate0 与环境

- hostname `2211e8101c33`（12 位 hex，按规则不单独判沙箱）；`/work` 存在；根盘可用 ~107G（>20G）。Gate0 通过。
- 隔离 clone：`/work/lane-em-20261221-1797796364-9219`（唯一后缀）。会话迁移两次导致 `/tmp` 隔离目录丢失，已从先推的 checkpoint `3d60cae7` 恢复，未重做合并。
- clone 走 broker `insteadOf` rewrite（GitHub -> code.stickland.top），未匿名访问私仓，未直推 `main`。

## 2. 源支核验（逐支 ls-remote + 祖先/独有 + 冒烟节）

| 源支 | ls-remote | 相对 beta 祖先/独有 | 冒烟节 | 决定 |
|---|---|---|---|---|
| `fix/pi-acp-dist-pin2-20261221` | 存在 `7e6f1108` | 非祖先；1 独有（基线 `223f047d`） | 报告 §7：真 ACP initialize PASS + 跨语言 CLI | **合并** |
| `fix/dash-provider-envelope-20261221` | 存在 `fce66100` | 非祖先；1 独有（当时落后 21） | 报告「冒烟」：真 `bridge dash` + HTTP | **合并** |
| `fix/merge-bridge-batch-ek-20261221` | 存在 `223f047d` | **已是 beta 祖先**；0 独有 | ek 报告有冒烟；7244 报告未在仓库/收件箱找到 | **no-op**（无合入动作） |

## 3. 合并

- 起点 beta `c4f502ec`；合并期间 beta 前进到 `edb5ab2f`（他 lane 已把 dash 支 `eab49802` 合入，并合入 relay 修复）。已再合 `origin/beta`，无冲突。
- merge 提交：`ef9fb100`（pi-acp-dist-pin2）、`3d60cae7`（dash-provider-envelope）、`554b1f5d`（合入新 beta）。
- 无冲突，无因冲突跳过；ek 支无可合内容。

## 4. 冒烟（模块 + 确切命令 + 结果原文脱敏）

| 模块 | 确切命令 | 结果 |
|---|---|---|
| pi-acp dist | `python3 scripts/sync_pi_acp_dist.py smoke` | rc=0；两种布局真 initialize 往返：npm 布局 `version=0.0.35`、bundle `version=0.0.0`；`PASS initialize smoke (production package layout + built bundle)` |
| deploymanifest | `go test ./internal/deploymanifest ./cmd/deploy-manifest -count=1 -timeout 600s` | `ok ... internal/deploymanifest 0.510s`；cmd 无测试文件；RC=0 |
| deploymanifest（Python 参考） | `python3 -m unittest deploy/test_deploy_manifest.py` | `Ran 16 tests ... OK`；RC=0 |
| dash / 相关包 | `go test ./internal/dash ./internal/dashcollect ./internal/bridgedb ./internal/supplyread ./internal/keepersnap ./internal/relay ./cmd/bridge -count=1 -timeout 600s` | 全部 `ok`（dash 39.2s、cmd/bridge 62.7s）；RC=0 |
| dash 真二进制 | `bash /work/lane-em-smoke-dash.sh`（真构建并启动 `bridge dash`，`GET /api/state?full=1`） | 见下 |

dash 冒烟结果原文（脱敏节选）：

```
== smoke stale
{"source":"provider_status","status":"stale","observed":true,"age_s":3603,"detail":"providers=colab,kaggle backends=2 stale=kaggle"}
{"source":"provider_status.colab","status":"ok","observed":true,"age_s":63,...}
{"source":"provider_status.kaggle","status":"stale","observed":true,"age_s":3603,...}
== smoke missing
{"source":"provider_status","status":"no_data","observed":true,"age_s":65,"detail":"providers=colab backends=1 missing=kaggle"}
{"source":"provider_status.kaggle","status":"no_data","observed":false,...}
== smoke unrelated
{"source":"provider_status","status":"no_data","observed":false,"detail":"providers=acme backends=1（无期望池） missing=colab,kaggle"}
{"source":"provider_status.acme","status":"ok","observed":true,"age_s":17,...}
SMOKE_SECTION_DONE
```

**冒烟判定：PASS**（不是纯单测：pi-acp 是真 ACP initialize，dash 是真二进制 + 真 HTTP；单测表仅作补充）。

## 5. 推送与 beta 头

- beta 只 push 一次：`edb5ab2f..554b1f5d`，RC=0；`ls-remote` 自核 beta = `554b1f5d1347518a547a88dc6674b6a2831f76dc`。
- 本报告提交只在 lane 支，不再推 beta（避免二次推送）。

## 6. 源支删除尝试

| 源支 | 结果 |
|---|---|
| `fix/pi-acp-dist-pin2-20261221` | 已删除，RC=0 |
| `fix/dash-provider-envelope-20261221` | `remote ref does not exist`（已被他 lane 删除），RC=1，非 403 |
| `fix/merge-bridge-batch-ek-20261221` | `remote ref does not exist`（已删除），RC=1，非 403 |

无 403 清单。

## 7. 新问题

- **7244 报告缺失**：仓库搜索与 lane 收件箱均未找到 7244 报告；ek 支已是 beta 祖先，未做合入。报告归属 **UNKNOWN**，不影响本次合并。
- **会话迁移**：两次迁移导致 `/tmp` 隔离目录丢失；靠 checkpoint `3d60cae7` 恢复，最终产物在 `/work` 持久目录。非代码问题。
- **继承的外部阻塞（非本轮新增，源报告已披露）**：`bridge-artifacts` 写权限 403、五个 consumer pin 未同步、五件套运行时 pin 缺证据（见 `reports/pi-acp-dist-pin2-20261221.md` §4/§8）。
- 无新增代码阻塞。

## 8. 结算

- beta 新头：`554b1f5d1347518a547a88dc6674b6a2831f76dc`（push 后 ls-remote 自核）。
- 相关包 go test：PASS；模块冒烟：PASS。
- marker：`MERGE-BRIDGE-EM-DONE`。
