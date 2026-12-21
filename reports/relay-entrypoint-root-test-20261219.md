# relay entrypoint root 权限测试环境假设修正（20261219）

Lane 分支：`fix/relay-entrypoint-root-test-20261219`
基于：`beta` @ `10e13dc45aada5a1ec64e3e854b7bfae65d623bb`
Marker：`RELAY-ENTRYPOINT-ROOT-TEST-DONE`

## 问题与复现

6040 报告 `TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable` 在 root
环境失败，怀疑是测试环境假设。该测试的前提是“策略目录对实际执行入口脚本的
uid 不可读”；但 root 会绕过 `chmod 000`，所以测试在 root 下必须降权到镜像
uid 10001。若容器是 root 但缺少 `CAP_SETUID`/`CAP_SETGID`（受限容器常见），
降权不可能，旧代码会在临时目录探测处直接失败：

1. root 下权限位不拦（真实 uid 对比）：

```text
--- root reads chmod000 (permission bits do not block root):
{"version":2}
--- uid10001 reads chmod000:
cat: .../executors/colab.json: Permission denied
uid10001_rc=1
```

2. 去掉 setuid/setgid capability 后复现 6040 形态（修复前）：

```text
capsh --drop=cap_setuid,cap_setgid -- -c "go test ./cmd/bridge -run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -count=1 -v"
--- FAIL: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.00s)
    --- FAIL: .../dir-permission
    --- FAIL: .../default-file-permission-after-relay-match
    --- FAIL: .../default-parent-permission
    relay_rebuild_deploy_test.go:246: no temp base traversable by uid 10001 (TMPDIR=/tmp/.pi/agent/sessions/tmp, fallbacks=/tmp,/var/tmp)
FAIL
```

根因：测试把“无法降权”误判成“所有临时目录都不可遍历”，并 fatal；随后即使
继续，root 也能读 `chmod 000` fixture，测试断言会建立在假前提上。

## 变更

仅改测试：`cmd/bridge/relay_rebuild_deploy_test.go`（无生产代码变更，
fail-loud 语义不弱化）。

- 新增 `relayCanDropToImageUser`：以真实子进程尝试切换到镜像 uid，判断当前
  容器是否真的允许降权，而不是靠 `euid == 0` 推断。
- `relayTestTempDir`：没有可被镜像 uid 遍历的临时根时不再 fatal；记录日志并
  保留原 TMPDIR，让不降权的 relay 测试继续运行。
- `TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable`：root 且无法降权时
  `t.Skipf`（明确说明 root 会绕过 `chmod 000`）；临时根不可被镜像 uid 遍历时
  同样跳过。非 root 路径不变，仍直接依赖 `chmod 000`。

## 验收

### 1. 目标测试

默认 root 环境：

```text
go test ./cmd/bridge -run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -count=1 -v
--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.03s)
    --- PASS: .../dir-permission (0.01s)
    --- PASS: .../default-file-permission-after-relay-match (0.01s)
    --- PASS: .../default-parent-permission (0.01s)
```

私有 TMPDIR（0755 以下不可被 10001 遍历时回退 /tmp）：

```text
TMPDIR=/tmp/lane-relay-entrypoint-root-test-20261219/private-tmp go test ./cmd/bridge -run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -count=1 -v
relay_rebuild_deploy_test.go:...: TMPDIR .../private-tmp is not traversable by uid 10001; using /tmp
--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.03s)
```

无 setuid/setgid capability（修复后）：

```text
capsh --drop=cap_setuid,cap_setgid -- -c "go test ./cmd/bridge -run '^TestRelayEntrypoint(FailsLoudWhenPolicyDirUnreadable|FailsLoudWhenExplicitPolicyDirMissing|ReadableMergedPolicyStartsAll)$' -count=1 -v"
--- SKIP: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.00s)
    relay_rebuild_deploy_test.go:202: cannot switch to uid 10001 (missing setuid/setgid capability); root reads chmod 000 fixtures
--- PASS: TestRelayEntrypointFailsLoudWhenExplicitPolicyDirMissing (0.01s)
--- PASS: TestRelayEntrypointReadableMergedPolicyStartsAll (0.01s)
```

非 root（uid 65534，预编译测试二进制）：

```text
setpriv --reuid=65534 --regid=65534 --clear-groups env TMPDIR=/tmp bridge.test -test.run '^TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable$' -test.v
--- PASS: TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable (0.03s)
    --- PASS: .../dir-permission (0.01s)
    --- PASS: .../default-file-permission-after-relay-match (0.01s)
    --- PASS: .../default-parent-permission (0.01s)
```

### 2. relay 包测试

```text
go test ./cmd/bridge ./internal/relay -count=1
ok  github.com/stickland1101/bridge/cmd/bridge    41.747s
ok  github.com/stickland1101/bridge/internal/relay 2.938s
```

### 3. 真二进制冒烟

构建真实二进制并以镜像 uid 10001 运行真实 entrypoint。策略中的
`token_file` 指向本地测试文件，未输出密钥内容。

可读策略目录 + 真实 relay 启动（等价探活）：

```text
go build -o .../smoke/bin/bridge ./cmd/bridge
setpriv --reuid=10001 --regid=10001 --clear-groups env ... sh deploy/docker/entrypoint-relay.sh
entrypoint_pid_alive=yes backend_port_47601_connect=yes relay_port_49935_connect=yes
2026-12-18T20:21:51Z relay-entrypoint: using policies in .../smoke/executors, starting executor relay -all
2026/12/18 20:21:51 relay[49935] relay backend colab -> 127.0.0.1:47601（热加载）
2026/12/18 20:21:51 relay[49935] 初始同步: +[colab] -[]
2026/12/18 20:21:51 relay[49935] group 就绪 listen=127.0.0.1:49935 backends=[colab] enabled=true
```

不可读策略目录（0700 root）启动必须 fail loud：

```text
setpriv --reuid=10001 --regid=10001 --clear-groups env ... sh deploy/docker/entrypoint-relay.sh
entrypoint_fail_rc=1
2026-12-18T20:21:58Z relay-entrypoint: ERROR: strategy executors directory is unreadable（policy_dir=.../smoke/fail/executors uid=10001）；拒绝静默降级为单后端。合并部署请保持 user 1000:1000（compose.control.yml 已固定）

setpriv --reuid=10001 --regid=10001 --clear-groups env ... sh deploy/docker/healthcheck-relay.sh
healthcheck_fail_rc=1
relay healthcheck: ERROR: policy dir unreadable: .../smoke/fail/executors (uid=10001)
```

## 新问题

无。6040 的原始日志未在本容器提供；本次复现的是等价的“root 但无降权能力”
环境失败，并已改为可解释的 skip，不再误报。若 6040 是其他形态，需要附原始
输出再核对。

RELAY-ENTRYPOINT-ROOT-TEST-DONE
