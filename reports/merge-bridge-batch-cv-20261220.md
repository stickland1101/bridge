# MERGE-BRIDGE-CV: batch CV 6837 / 6838 / 6839 / 6847 -> beta

- lane 支：`fix/merge-bridge-batch-cv-20261220`
- 目标：`beta`，合并前 `2ad9ed70b22a77f801f674aba8fe9bbbcc5a9781`，合并后 `037e28517844debd1d2406481b05e7c604b6737d`
- 隔离目录：`/work/bridge-cv-20261220-214119-160935`；会话临时目录：`/tmp/cv-20261220-214119-160935`
- 性质：merge lane；只向 `beta` push 一次，源支删除 4 支

## 0. Gate0

| 检查 | 结果 | 判定 |
|---|---|---|
| `hostname` | `ef216e68a7f1`（12 位 hex） | 不能单独证明沙箱 |
| `/work/bridge` 是 git 工作树 | `git rev-parse --show-toplevel` -> `/work/bridge` | PASS |
| remote | `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` | 走 broker |
| `insteadOf` | `https://github.com/`、`git@github.com:` -> broker | PASS |
| `df -h /work` | `overlay 108G 5.3G 103G 5% /` | 103G >= 20G，PASS |

## 1. 逐支核对（ls-remote 头在合并前复核，未漂移）

| 目标 | 支 / 头 | 祖先/独有 | 冒烟节查收 | 冲突预判 | 处置 |
|---|---|---|---|---|---|
| 6837 zombie6245 审计 | `fix/zombie6245-supersede-audit-20261220` `b27bae1` | 非 beta 祖先；beta..支 1 个提交 | 纯报告，报告注明无冒烟 | 仅新增报告，beta 侧无同名文件 | 合入 `12ef912` |
| 6838 disk 跟进 | `fix/disk-rootcause-followup-20261220` `829bd38` | 非 beta 祖先；1 个提交 | PASS（§2 复跑） | 5 文件，beta 侧无同名改动 | 合入 `0ccb349` |
| 6839 merge-bridge-CT | `fix/merge-bridge-batch-ct-20261220` `7af0d2b` | 非 beta 祖先；1 个提交 | PASS（报告含 dash 真启动/HTTP/包测试） | 仅新增报告 | 合入 `b44d31b` |
| 6847 relay-detach 语义重开 | `fix/relay-detach-semantic-reopen-20261220` `b382ccc` | 非 beta 祖先；2 个提交 | PASS（报告含 relay 真进程冒烟） | 仅新增报告 | 合入 `037e285` |

- 无已祖先 no-op 支；清理清单：无。
- 无冲突支；4 次 merge 均干净完成，未强解任何冲突。
- 6839 报告内容沿用其结论：6494 ByPool 已在前序 beta；6816 支非 beta 祖先（未删）；6820 无仓库内映射，记 UNKNOWN。

## 2. 合并后目标头验证（`037e285`）

构建：

```
$ go build ./...
BUILD_RC=0
```

关键包测试：

```
$ go test ./internal/relay ./internal/tunnel ./internal/dash
ok  github.com/stickland1101/bridge/internal/relay   4.391s
ok  github.com/stickland1101/bridge/internal/tunnel  5.480s
ok  github.com/stickland1101/bridge/internal/dash   25.850s
TEST_RC=0
```

## 3. 冒烟

模块：`deploy/image-retention.py`（6838 新增定时接线的实际执行体）。

```
# 1) 离线 inventory，真实调用 main()（fixture 在会话 tmp）
$ python3 deploy/image-retention.py --inventory /tmp/cv-20261220-214119-160935/image-inventory.json
keep-unmanaged image=sha256:other repo=nginx
keep-live image=sha256:live repo=bridge-control created_ts=1797552000.0
keep-rollback image=sha256:r1 repo=bridge-control created_ts=1797465600.0
keep-rollback image=sha256:r2 repo=bridge-control created_ts=1797379200.0
would-delete image=sha256:old1 repo=bridge-control created_ts=1797292800.0
would-delete image=sha256:old2 repo=bridge-control created_ts=1797206400.0
summary mode=dry-run disabled=false managed_groups=1 kept_live=1 kept_rollbacks=2 kept_tied=0 candidates=2 deleted=0 skipped_groups=0 unmanaged=1 keep_rollbacks=2 inventory=/tmp/cv-20261220-214119-160935/image-inventory.json
rc=0

# 2) 与 service ExecStart 相同的无参调用（本沙箱无 docker，验证 fail-safe）
$ python3 deploy/image-retention.py
skip-all source=docker reason=docker-image-ls-failed:[Errno 2] No such file or directory: 'docker'
summary mode=dry-run disabled=false managed_groups=0 kept_live=0 kept_rollbacks=0 candidates=0 deleted=0 skipped_groups=0 inventory=docker error=docker-image-ls-failed:[Errno 2] No such file or directory: 'docker'
rc=0

# 3) 回归单测
$ python3 deploy/test_image_retention.py
Ran 5 tests in 3.896s
OK
rc=0

# 4) 静态单元校验（附加，不计入冒烟）
$ systemd-analyze verify deploy/systemd/bridge-image-retention.service deploy/systemd/bridge-image-retention.timer
rc=0
```

断言：live 与 r1/r2 保留，old1/old2 仅 `would-delete`；无 docker 时零删除且 rc=0。
三态判定：**PASS**。

## 4. beta push

仅一次：

```
$ git push origin HEAD:beta
   2ad9ed7..037e285  HEAD -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta
037e28517844debd1d2406481b05e7c604b6737d  refs/heads/beta
```

## 5. 源支删除

| 源支 | 尝试 | 结果 |
|---|---|---|
| `fix/zombie6245-supersede-audit-20261220` | `git push origin --delete` | `[deleted]`，rc=0 |
| `fix/disk-rootcause-followup-20261220` | 同上 | `[deleted]`，rc=0 |
| `fix/merge-bridge-batch-ct-20261220` | 同上 | `[deleted]`，rc=0 |
| `fix/relay-detach-semantic-reopen-20261220` | 同上 | `[deleted]`，rc=0 |

无 403；`ls-remote` 复核 4 支均已不存在。

## 6. 新问题

无。

MERGE-BRIDGE-CV-DONE
