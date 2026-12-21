# MERGE-BRIDGE-EL-DONE — merge 批 el：ek/dash/relay/cred-delete → beta

- Lane: `fix/merge-bridge-batch-el-20261221`
- Marker: `MERGE-BRIDGE-EL-DONE`
- 隔离目录: `/work/bridge-merge-batch-el-20261221`（从 `/work/bridge` 复制；主 checkout 未改动）
- 会话临时目录: `/tmp/merge-batch-el-20261221/`
- 目标: `beta`（未直推 `main`）

## Gate0

- 本沙箱主机名 `ead4ceedcc9d`（12 位 hex，不是控制面主机名 `hcss-ecs-47d5`；仅凭 hex 不证明沙箱）。
- 正面核对：`/work` 存在；`/work/bridge` 是 git checkout（`git rev-parse --show-toplevel=/work/bridge`）。
- `df -h /work`：overlay 108G，可用 107G（> 20G）。
- `url.*.insteadOf` broker rewrite 与 `credential.helper=!cred-git-helper` 均已配置，remote 可达。
- 说明：本会话期间经历网关错误/会话迁移，隔离目录在迁移后按磁盘现状重建；远端分支状态未受影响。

## 逐支核头与祖先判断（合并前 ls-remote）

| 任务号 | 源支 | 远端头 | 相对 beta(c4f502e) | 处理 |
|---|---|---|---|---|
| 7244 | `fix/merge-bridge-batch-ek-20261221` | `223f047d` | 已祖先 | no-op，入清理清单 |
| 7230 | `fix/dash-provider-envelope-20261221` | `fce66100` | 非祖先 | 合入 beta |
| 7233 | `fix/relay-register-reject-20261221` | `527c565a` | 非祖先 | 合入 beta |
| 7247 | `fix/cred-delete-backtest-20261221` | `c4f502ec`（== beta 头） | 已祖先 | no-op，入清理清单 |

- 冲突：无。两支持均干净合入。
- beta 合并结果：`c4f502e` → `eab4980`（dash merge）→ `edb5ab2`（relay merge）。
  - `eab4980` parents=`c4f502e fce6610`
  - `edb5ab2` parents=`eab4980 527c565`

## beta 推送（只推一次）

```
$ git push origin beta:beta
   c4f502e..edb5ab2  beta -> beta
PUSH_RC=0

$ git ls-remote --heads origin beta
edb5ab2fdee1e313acfbd36887ae7a279f3dba65	refs/heads/beta
```

## 相关 go test（beta 头 edb5ab2）

```
$ go test ./internal/dash ./internal/relay -count=1
ok  	github.com/stickland1101/bridge/internal/dash	13.430s
ok  	github.com/stickland1101/bridge/internal/relay	2.726s
rc=0
```

## 冒烟

模块 `dash`：真构建并启动 `bridge dash`，真调 `GET /api/state?full=1`。

```
$ bash scripts/acceptance-dash-envelope-beta-verify-20261219.sh
GET /api/state name=missing curl_rc=0 http_status=200
smoke A assertions rc=0 (missing pools flagged no_data/data_source_missing)
GET /api/state name=live curl_rc=0 http_status=200
smoke B assertions rc=0 (live=3 colab=1 local=2; transcript +1 overlap=1; reconcile event-only=2)
ACCEPTANCE OK
rc=0
```

模块 `dash` 新鲜度专项：真启动 dash，colab 新鲜 + kaggle 过期 3601s，真调 API。

```
$ bash /tmp/merge-batch-el-20261221/dash-stale-smoke.sh
GET /api/state curl_rc=0 http_status=200
STALE_SMOKE_ASSERT rc=0
provider_status: status=stale observed=true age_s=3602 detail="providers=colab,kaggle backends=2 stale=kaggle"
provider_status.kaggle: status=stale age_s=3602 detail="... stale age_s=3602（新鲜窗口 300s）"
provider_status.colab: status=ok age_s=62
rc=0
```

模块 `relay`：真启动 relay HTTP/WS 端点并由 WS 客户端走 REGISTER 握手（拒绝重试/限频/计数）。

```
$ go test ./internal/relay -run 'TestLeaseRejectRetriesAreSuppressedAndCounted|TestIdentityRejectRetriesAreSuppressedAndCounted|TestLeaseIDWhitespaceIsNotAnIdentityMismatch' -count=1 -v
--- PASS: TestLeaseRejectRetriesAreSuppressedAndCounted (0.01s)
--- PASS: TestIdentityRejectRetriesAreSuppressedAndCounted (0.01s)
--- PASS: TestLeaseIDWhitespaceIsNotAnIdentityMismatch (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/relay	0.031s
rc=0
```

判定：相关 go test PASS；dash 冒烟 PASS；relay 冒烟 PASS；整体 PASS。

## 源支删除尝试

| 源支 | 结果 |
|---|---|
| `fix/merge-bridge-batch-ek-20261221` | 已删除（`git push origin --delete` rc=0） |
| `fix/dash-provider-envelope-20261221` | 已删除（rc=0） |
| `fix/relay-register-reject-20261221` | 已删除（rc=0） |
| `fix/cred-delete-backtest-20261221` | 已删除（rc=0） |

无 403，未重试。

## 新问题

无。

MERGE-BRIDGE-EL-DONE
