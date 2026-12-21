# relay entrypoint 权限失败测试：root/chmod000 形态修正（20261218）

Lane 分支：`fix/relay-entrypoint-perm-root-20261218`
基于：`beta` @ `1353794fc7933b917f748bc4d3bcb988ea1e74e2`
Marker：`RELAY-ENTRYPOINT-PERM-ROOT-DONE`

## 问题与复现（FAIL_TO_PASS）

`TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable` 的 3 个子用例在 root
沙箱中报 `sh: cannot open .../entrypoint-relay.sh: Permission denied`，根因是
测试权限假设：会话 `TMPDIR` 是不可被镜像 uid 10001 遍历的私有目录，且 test
fixture 用 `euid` 分支切换 chmod 形态。

1. root 下 `chmod 000` 仍可读的原始假设复现（真实 uid 对比）：

```text
root reads chmod000 policy: {"version":2}
cat: /tmp/lane-oot-20261218/chmod000-repro/executors/colab.json: Permission denied
uid10001 chmod000 denied (rc=1)
```

2. 修复前基线（`f72d802^` = `ac03908`）在私有 `TMPDIR` 下真跑：

```text
TMPDIR=/tmp/.pi-test-0700 go test ./cmd/bridge -run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -count=1 -v
--- FAIL: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.01s)
    --- FAIL: .../dir-permission
    --- FAIL: .../default-file-permission-after-relay-match
    --- FAIL: .../default-parent-permission
sh: 0: cannot open /tmp/.pi-test-0700/relaytest-.../entrypoint-relay.sh: Permission denied
```

当前 `beta` 已含 `f72d802`（TMPDIR 回退）；本次进一步把 fixture 统一为
root 下也真正不可读的形态，并加前置断言防止测试退化成 no-op。

## 变更

仅改测试：`cmd/bridge/relay_rebuild_deploy_test.go`（无生产代码变更，fail-loud 不弱化）。

- 3 个不可读 fixture 统一 `chmod 000`；root 运行仍降权到镜像 uid 10001，
  避免 root 绕过 `000` 权限造成假通过/假失败。
- 新增 `relayPolicyReadableByEffectiveUser` 前置探针：以实际执行入口脚本的
  effective uid 真跑目录/JSON 可读性探测，若 fixture 仍可读直接失败，确保
  用例真触发生产 fail-loud。
- 临时根目录回退候选扩展为 `/tmp`、`/var/tmp`，探针设置 `Dir=/`
  避免私有 cwd 干扰；共享 uid/gid 常量。

## 验收

### 1. 目标测试真跑（root 默认 TMPDIR / 私有 TMPDIR / 非 root）

```text
GOCACHE=/tmp/lane-oot-20261218/gocache go test ./cmd/bridge -run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -count=1 -v
--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.07s)
    --- PASS: .../dir-permission (0.02s)
    --- PASS: .../default-file-permission-after-relay-match (0.02s)
    --- PASS: .../default-parent-permission (0.03s)

GOCACHE=/tmp/lane-oot-20261218/gocache TMPDIR=/tmp/.pi-test-0700 go test ./cmd/bridge -run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -count=1 -v
relay_rebuild_deploy_test.go:246: TMPDIR /tmp/.pi-test-0700 is not traversable by uid 10001; using /tmp
--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.05s)

setpriv --reuid=65534 --regid=65534 --clear-groups ... /tmp/lane-oot-20261218/bridge.test -test.run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -test.v
--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.04s)
```

### 2. relay 包全测

```text
GOCACHE=/tmp/lane-oot-20261218/gocache go test ./cmd/bridge ./internal/relay -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	42.427s
ok  	github.com/stickland1101/bridge/internal/relay	2.328s
```

### 3. 冒烟（真实 entrypoint + 真实 bridge 二进制）

修改模块：`cmd/bridge` 测试（只改测试）；冒烟验证真实
`deploy/docker/entrypoint-relay.sh` 启动与 fail-loud 路径。

构建真实二进制：

```text
GOCACHE=/tmp/lane-oot-20261218/gocache go build -o /tmp/lane-oot-20261218/bridge-smoke ./cmd/bridge
```

以镜像 uid 10001 真实启动 entrypoint（可读策略目录，真实 relay 监听）：

```text
setpriv --reuid=10001 --regid=10001 --clear-groups sh -c '
  HOME=/tmp/lane-oot-20261218/smoke/state \
  BRIDGE_BIN=/tmp/lane-oot-20261218/bridge-smoke \
  RELAY_POLICY_DIR=/tmp/lane-oot-20261218/smoke/executors \
  RELAY_CONTROL=/tmp/lane-oot-20261218/smoke/state/relay-control.json \
  RELAY_STATUS=/tmp/lane-oot-20261218/smoke/state/relay-status.json \
  sh /work/bridge-lane-oot-20261218/deploy/docker/entrypoint-relay.sh & ...'
```

结果原文（脱敏 token_len）：

```text
entrypoint_pid_alive=yes
backend_port_50237_connect=ok
relay_port_50945_connect=ok
2026-12-18T14:40:43Z relay-entrypoint: using policies in /tmp/lane-oot-20261218/smoke/executors, starting executor relay -all
2026/12/18 14:40:43 relay[50945] relay backend smoke -> 127.0.0.1:50237（热加载）
2026/12/18 14:40:43 relay[50945] 初始同步: +[smoke] -[]
2026/12/18 14:40:43 relay[50945] group 就绪 listen=127.0.0.1:50945 backends=[smoke] enabled=true
```

真实 fail-loud（策略目录 0700 root，以 uid 10001 运行 entrypoint 与 healthcheck）：

```text
setpriv --reuid=10001 --regid=10001 --clear-groups sh -c '... sh deploy/docker/entrypoint-relay.sh ...'
entrypoint_fail_rc=1
2026-12-18T14:41:15Z relay-entrypoint: ERROR: strategy executors directory is unreadable（policy_dir=/tmp/lane-oot-20261218/smoke-fail/executors uid=10001）；拒绝静默降级为单后端。合并部署请保持 user 1000:1000（compose.control.yml 已固定）

setpriv --reuid=10001 --regid=10001 --clear-groups sh -c '... sh deploy/docker/healthcheck-relay.sh ...'
healthcheck_fail_rc=1
relay healthcheck: ERROR: policy dir unreadable: /tmp/lane-oot-20261218/smoke-fail/executors (uid=10001)
```

## 新问题

无。6040 的 root 权限假设已通过统一 chmod 000 + root 降权 + 不可读前置探针覆盖；
未改生产 fail-loud 逻辑，未发现新增问题。

RELAY-ENTRYPOINT-PERM-ROOT-DONE
