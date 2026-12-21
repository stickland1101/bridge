# Bridge beta 合批 54

- Lane：`fix/merge-bridge-batch54-20261217`；trace：`2ebf13df`。
- 四个候选已在 `beta` 的历史中，本批无需新合并。此 lane 仅增加结算文档，不更新 `main` 或 `beta`。

## Gate0 与远端基线

- `hostname; pwd; ls /work`：`7509c6287fdd`、`/work/bridge`、`/work` 可读。由 `/work/.executor` 租约证据、容器标记、overlay 挂载及 workspace 映射确认是执行端，不是控制面 `hcss-ecs-47d5`；`df -BG /tmp /work` 可用 107 GiB。
- `/work/bridge` 无 `.git`。在本 lane 的隔离 `HOME` 复用执行端已有的 `cred-git-helper`，手动设置 GitHub → `https://code.stickland.top/v1/cred/v1/git/git/github/` 的 `insteadOf`。先经 broker `git ls-remote --refs` 核头，再用 `--single-branch --branch beta --filter=tree:0 --no-checkout` 克隆到 `/tmp/lane-MERGE-BRIDGE54-0123-DONE/bridge`。`main` 和每个源支分别以显式单分支 refspec、`--filter=tree:0` 抓取。本地头与预检结果一致。
- `GET /v1/cred/v1/capability/self` 返回 HTTP 200：租约生效，绑定 `stickland1101/bridge.git`，集成目标 `refs/heads/beta`。本批不使用该集成写权限。

| Broker `ls-remote` ref | 推送前实测 SHA | 预期 |
|---|---|---|
| `refs/heads/main` | `7f20da88e3a464d7844797afa1e0182325c73a38` | `7f20da8` |
| `refs/heads/beta` | `b08e75954056f0d5abab6d0f83a8d301ac17295e` | `b08e759` |

`git merge-base --is-ancestor <main> <beta>` 返回 0；`git rev-list --left-right --count <main>...<beta>` 为 `0 3`。`beta` 含批 53 的 Pi 修复合并 `c984ebc`，其源头 `4cf3d65` 亦通过祖先检查。

## 源支核对

下表按要求顺序列出 `git ls-remote --refs origin <源 refs>` 的推送前实测头。各 SHA 均匹配预期，且 `git merge-base --is-ancestor <源 SHA> <beta SHA>` 和对 `main` 的同一检查均返回 0。

| 源分支 | 实测 SHA | 合并结果 |
|---|---|---|
| `fix/cnb-cred-broker-20261216` | `d5b273a1f13f4def8658bc920178736cf1871da9` | 已是 `beta` 祖先，跳过 |
| `fix/dash-sched-admission-ledger-20261216` | `1f6ab1852570d5cf73eb45c4f9e9d33dc44de427` | 已是 `beta` 祖先，跳过 |
| `fix/lane-queue-db-missing-20261216` | `11f87dd3767b1aab0ac31a527b912d1fdeca3bff` | 已是 `beta` 祖先，跳过 |
| `fix/capability-grant-self-20261215` | `9afd6b36df8aa6d05066dba693a940ce884402c2` | 已是 `beta` 祖先，跳过 |

无缺失分支，无合并冲突；未合入在飞支（capmint、checkout-gate、cred-multirepo、flake、mcp-relay、dash-session、dash-execq、insteadof、acp-sync）或受保护支。

## 实跑验收

代码头 `b08e75954056f0d5abab6d0f83a8d301ac17295e`，Go `1.27.5 linux/amd64`。结算提交仅加本 Markdown，未改测试过的代码。

```sh
go build ./...
GOMAXPROCS=2 go test -p 2 -timeout=4m -count=1 \
  ./cmd/bridge ./cmd/cred-broker ./cmd/audit-redact \
  ./internal/auditredact ./internal/credtools ./internal/credgate ./internal/credbroker \
  ./internal/dash ./internal/lanequeue ./internal/sched ./internal/sysprobe
```

- Build：exit 0。
- 测试重跑：exit 0。`cmd/bridge` 31.810s、`auditredact` 0.015s、`credtools` 0.120s、`credgate` 0.016s、`credbroker` 60.643s、`dash` 16.438s、`lanequeue` 4.475s、`sched` 4.591s、`sysprobe` 0.017s。`cmd/cred-broker`、`cmd/audit-redact` 无测试文件。
- 测试进程不继承租约凭据；重跑时隔离测试 Git 配置并允许 `file`/loopback HTTP fixture，不更改远端 Git 操作的 HTTPS-only 配置。执行端日志：`/tmp/lane-MERGE-BRIDGE54-0123-DONE/logs/{go-build,go-test-fixtures,cleanup.ancestry}.log`。

## 发布和清理核验

- 此提交记录推送前证据。发布前再次精确核对表中六个 ref 和 lane ref（应尚不存在），重复祖先验证。Broker 的 receive-pack 广告确认支持 `atomic` 和 `delete-refs`。
- 只计划一次原子 `git push`：创建本 lane 报告分支，同时仅删除上表四个已合源 ref；以各 ref 的完整期望 SHA 加租约，lane ref 预期不存在。没有 `main`、`beta`、备份或在飞 ref 的写入 refspec。
- 最终发布和删除结果以推送后的独立 `git ls-remote --refs` 及结算回执为准，核本 lane SHA、`main`/`beta` 不变、四个源 ref 均消失。未部署、重启或修改控制面文件或配置。

## 新问题

1. 空 checkout 没有 rewrite；试用 `/git/...` 返回 `info/refs not valid`，未取得远端头。已通过隔离 `HOME` 使用正确的 `/v1/cred/v1/git/git/github/` 路由恢复；建议派单附上规范 broker URL 或预置同等 rewrite。已报 executor milestone。
2. 首轮 `internal/credbroker` 回测继承远端 `GIT_ALLOW_PROTOCOL=https`，本地 Git fixture 报 `HTTP 502 / cannot read upstream refs`。本地 `file://` 探针验证是协议限制（仅 HTTPS 时退出 128，允许 `file` 时退出 0）。隔离测试 Git 配置后全部通过，可在 executor 将这两类 Git 环境分隔。已报 executor milestone；无遗留测试故障。

MERGE-BRIDGE54-0123-DONE
