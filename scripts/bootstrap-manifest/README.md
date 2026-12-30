# bootstrap-manifest (relay-multi-2)

一 manifest 同步 executor/skills/mcp: 版本 pin(禁latest)+sha256+内容寻址增量 blob
+staging 校验后原子切 current.json 指针+保留上一版回滚。密钥永不进 manifest
(密钥字段/带凭据 url/mcp 明文拒绝, 只许 cred:// 引用)。

四端入口: win 单 exe 内嵌本逻辑 / linux curl 拉 bootstrap / colab 首格 /
Actions cache key=manifest_hash。relay 只传 manifest+缺失 blob。

    python3 manifest_sync.py validate|plan|apply|rollback|smoke \
      --manifest m.json --root ~/.bridge-bootstrap [--blob-dir blobs] [--platform linux-x64]

change_kind=infra, 必需类 集成/验收/回归, 测 test_manifest_sync.py (S1-S6)。
