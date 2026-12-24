# Storage/Image Prune — 2026-12-24

## 结论
- 镜像保留：`deploy/image-retention.py` 默认保留 `live + 1` 回滚版；apply 前会先探测并删除引用旧镜像的 exited 容器，再 `docker image rm`，避免 exited 容器挡回收。
- acp-remote 同步：备份改为硬链接（失败回退 copy），manifest 仍记录旧/新 sha256/大小与备份路径，回滚继续走镜像 tag + 缓存恢复。
- Dockerfile：将 `acp-bun`（claude-agent-acp）拆成 VERSION-free 共享阶段，executor/control 通过 `COPY --from=acpbun` 复用，避免大层被 VERSION/COPY 顺序污染每版 unique。

## 变更文件
- `deploy/image-retention.py`
- `deploy/sync-acp-remote-from-image.py`
- `deploy/docker/Dockerfile`
- `deploy/test_dockerfile_stage_graph.py`
- `deploy/test_image_retention.py`
- `deploy/test_deploy_agent.py`

## 测试 rc
- `python3 deploy/test_image_retention.py` rc=0
- `python3 deploy/test_acp_remote_sync.py` rc=0
- `python3 deploy/test_dockerfile_stage_graph.py` rc=0
- `python3 deploy/test_deploy_agent.py` rc=0

## 冒烟
- image-retention dry-run: rc=0，`would-delete image=sha256:old1 ... candidates=1`
- image-retention apply (fake docker): rc=0，先 `deleted container=oldcid` 再 `deleted image=sha256:old1`，live 容器未动
- acp sync: 9 tests rc=0，无新增 `.bak` 文件（备份为硬链接/ dated 目录）
- Dockerfile stage graph: 5 tests rc=0

## 新问题 / 备注
- `distributor` 大改不在本路；本路仅确认 acp-bun 大层可通过 VERSION-free 共享阶段复用。
- 旧的 `bridge-control` 镜像若仍被 104 个 exited 容器引用，首次 apply 会逐个 `docker rm` exited 容器；耗时与容器数相关。
- 保留策略已从 live+2 调整为 live+1；如需更保守回滚，可通过 `--keep-rollbacks` 覆盖。
