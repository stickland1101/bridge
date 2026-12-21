# 预合并核查：manifest-schema 与 cred-healthz（2026-12-19）

- 任务分支：`fix/manifest-healthz-premerge-verify-20261219`
- 仓库/隔离目录：`bridge`，`/work/bridge-manifest-0748`（从 broker URL fresh clone，未使用共享 checkout）
- Marker：`MANIFEST-HEALTHZ-PREMERGE-DONE`
- 性质：**纯核查/报告，无代码改动**。未删除任何分支，未推 `main`/`beta`，只推本任务分支。
- 结论：两支均为 **已取代供删**（already superseded）。无一支需要 DS 语义重做。

## 1. Gate0

- `hostname` = `b28bc286a7ab`（12 位 hex）。按规则这**不能单独证明沙箱**，以下是正面条件：
  - `/work` 存在；`/work/bridge` 是 git 工作树。
  - `/work/bridge` 的 `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
  - insteadOf 原文存在并指向 broker：
    - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`
    - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:`
    - 另有 `cnb` 同形 rewrite。
  - 磁盘：`/` 可用约 **106G**（> 20G 下限）。
- 隔离：工作目录 `/work/bridge-manifest-0748` 带唯一后缀；会话临时目录 `/tmp/bridge-manifest-0748.GoySB0`（`mktemp -d`），未复用他人 checkout。
- clone 使用 broker URL，未匿名直连 `github.com` 私仓；本次未使用任何真实凭据值，报告不含凭据。

## 2. 基线与方法

- **所核 beta 基线头：`95b494cc158822791b099e09eadf4b9b0e362818`**（`origin/beta`，最终复核时）。
- clone 时 `origin/beta` 为 `787e1d663da106ff8042f3d829f510b43ef7fb5d`；核查期间远端 beta 前进到 `95b494c`。`787e1d6` 是 `95b494c` 的祖先，且 `787e1d6..95b494c` 对本次相关路径（manifest 验收脚本/`internal/deploymanifest`、healthz/doctor/dash）**无差异**；为避免歧义，最终所有祖先、merge-tree、验收 fixture、真服务冒烟和测试均在 `95b494c` 上重跑。
- 逐支执行：
  1. `git merge-base --is-ancestor <head> origin/beta`；
  2. `git rev-list --count origin/beta..<head>`（独有提交数）；
  3. `git merge-tree --write-tree origin/beta <head>`（git 2.43.0 的冲突预判），并与 `origin/beta^{tree}` 比较。
- 未使用 `--no-filter`/`--unshallow`/`--find-object` 做全量比对。

## 3. 逐支核查

| 分支/提供头 | 与 beta 关系 | 独有提交 | merge-tree 预判 | 结论 |
| --- | --- | --- | --- | --- |
| `fix/deploy-manifest-unknown-20261218` @ `e6af281671d3167a6c65c20dca1f54a0178ff50c` | ancestor rc=0；落后 180 | **0** | `6f23586e6b6bb2d702ac6c5cb022b0814188bc37` == beta tree，干净 no-op | **已取代供删** |
| `fix/cred-broker-healthz-20261218` @ `02618568cddf3a5ef2684ed2ab63b9161b4d11dc` | ancestor rc=0；落后 259 | **0** | `6f23586e6b6bb2d702ac6c5cb022b0814188bc37` == beta tree，干净 no-op | **已取代供删**（分支 ref 已不在远端） |

实时 ref 证据（`git ls-remote`）：

```text
95b494cc158822791b099e09eadf4b9b0e362818	refs/heads/beta
e6af281671d3167a6c65c20dca1f54a0178ff50c	refs/heads/fix/deploy-manifest-unknown-20261218
# refs/heads/fix/cred-broker-healthz-20261218 无输出（已被删除）
```

### 3.1 manifest-schema（6189）

- 现 beta 已包含该支全部内容：`git diff e6af281 95b494c -- scripts/acceptance-deploy-manifest-unknown.sh internal/deploymanifest` 为空。
- “拒 UNKNOWN 与三态门冲突”的语义已在 beta 落地为：schema 接受 `UNKNOWN`，precheck 以 `PASS=0 / FAIL=1 / UNKNOWN=2` 停车，不把 UNKNOWN 判 PASS 或 FAIL。
- 真跑 UNKNOWN 三态验收 fixture（非仅 unit）：

```text
$ TMPDIR=$S/tmp GOCACHE=$S/gocache bash scripts/acceptance-deploy-manifest-unknown.sh
VALIDATE_PASS_RC=0
PRECHECK_PASS_RC=0
VALIDATE_UNKNOWN_RC=0
PRECHECK_UNKNOWN_RC=2
PRECHECK_FAIL_RC=1
PASS: schema accepts UNKNOWN; precheck tri-state PASS=0 FAIL=1 UNKNOWN=2 parks UNKNOWN
rc=0
```

### 3.2 cred-healthz（6191）

- 该支提交已在 beta：包括 `e30d841 fix(cred): require JSON broker healthz and route bare /healthz to broker` 与 `0261856 docs(report): re-verify CRED-BROKER-HEALTHZ on current beta`。
- 分支 ref 已不存在；`0261856` 是当前 beta 的祖先，merge-tree 为 beta 自身，无需再合。
- 现 beta 的 healthz/doctor 逻辑与测试仍保留：`internal/credbroker/healthz_test.go`、`internal/dash/healthz_test.go` 与 `0261856` 相比无差异；`credtools_test.go` 仅多 3 行测试隔离（`GIT_CONFIG_GLOBAL=os.DevNull`），非语义回退。
- SPA 200 误导 doctor 的反向断言（HTML 200 不得判健康）由现有 `TestDoctorBrokerRejectsSPA200` 等覆盖，并在本次真实 broker/dash 服务冒烟中正向验证 JSON 不被 SPA 替代。

## 4. 相关测试与冒烟

### 4.1 Go 测试（基线 `95b494c`）

```text
$ GOCACHE=$S/gocache go test -count=1 ./cmd/deploy-manifest ./internal/deploymanifest ./internal/credbroker ./internal/credtools ./internal/dash
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.153s
ok  	github.com/stickland1101/bridge/internal/credbroker	92.192s
ok  	github.com/stickland1101/bridge/internal/credtools	5.257s
ok  	github.com/stickland1101/bridge/internal/dash	19.655s
rc=0
```

### 4.2 真服务冒烟（模块/确切命令/结果原文脱敏 rc）

构建：

```text
$ GOCACHE=$S/gocache go build -o $S/bin/cred-broker ./cmd/cred-broker   # rc=0
$ GOCACHE=$S/gocache go build -o $S/bin/bridge ./cmd/bridge             # rc=0
```

| 模块 | 确切命令（要点） | 原始结果（脱敏） |
| --- | --- | --- |
| `cmd/cred-broker` + `internal/credbroker`（真启动数据/管理面） | `HOME=$W/home $S/bin/cred-broker -config $W/config.json -state-dir $W/state`；config 0600：`{"data_addr":"127.0.0.1:<ephemeral>","admin_socket":"$W/admin.sock","state_dir":"$W/state","entries":[]}`；随后 `curl -D hdr -o body -w '%{http_code}' http://127.0.0.1:<port>/healthz`、`.../v1/cred/healthz`、`curl --unix-socket $W/admin.sock ... http://localhost/healthz` | `broker_healthz_http=200 broker_v1cred_healthz_http=200 broker_admin_healthz_http=200`；三处均 `Content-Type: application/json`，body=`{"ok":true}`（无 HTML）。日志：`cred-broker: data plane on 127.0.0.1:... (entries=0)`、`admin plane on unix:.../admin.sock (0600)`。 |
| `cmd/bridge` + `internal/dash`（真启动 dash） | `HOME=$W/dashhome $S/bin/bridge dash -listen 127.0.0.1:<port> -interval 1 -history 5 -config $W/backends.json -agents=false ...`（其余路径 flag 置空，`backends.json={"backends":[]}`）；随后 `curl` `/healthz`、`/healthz/`、`/dash/healthz`、`/dash/healthz/` 与 `/` | `dash_healthz_http=200 dash_healthz_slash_http=200 dash_prefixed_http=200 dash_prefixed_slash_http=200 dash_root_http=200`；四个 healthz 路径均为 `application/json` + `{"ok":true}`；`/` 仍为 SPA HTML（`<!doctype html>`）。**healthz 未被 SPA catch-all 接管。** |
| `cmd/bridge` + `internal/credtools`（doctor 输出绑定本 repo/本 broker） | `cd /work/bridge-manifest-0748 && HOME=$W/doctorhome PATH=$S/bin:$PATH BRIDGE_CRED_URL=http://127.0.0.1:<broker-port> $S/bin/bridge cred doctor -json`；`$W/doctorhome/.gitconfig` 含 `credential.helper = !$S/bin/bridge cred git-helper` 与 `[url "http://127.0.0.1:<broker-port>/v1/git/git/github/"] insteadOf = https://github.com/` | `doctor_rc=0 doctor_mode=full broker_ok=True broker_detail='healthz HTTP 200 JSON ok=true' broker_remote_ok=True broker_remote_detail='url.<broker>/v1/git/git/github/insteadOf -> https://github.com/ present' broker_url_host=127.0.0.1:<broker-port>`。broker 明细来自真实 JSON healthz，remote 明细绑定本次 broker URL，非其他 checkout 的全局状态。 |

冒烟脚本整体 `SMOKE_RC=0`；所有端口均为本会话临时端口，未连接生产服务。

## 5. 新问题

无。

已知限制（非本 lane 新引入）：`fix/deploy-manifest-unknown-20261218` 仍在远端，按规则本 lane 不删除分支；如需清理应由删除工具对实时 beta 再做祖先门，403 时只记录不重试。

## 6. 推送与状态

- 只推本任务分支 `fix/manifest-healthz-premerge-verify-20261219`；未推 `main`/`beta`，未 force，未删除分支。
- 本结算为**已结算待合**（merge 后才算完成）。

`MANIFEST-HEALTHZ-PREMERGE-DONE`
