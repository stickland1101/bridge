# bridge-relay 重建参数固化（2026-12-17）

- 分支：`fix/relay-rebuild-user-persist-20261217`；基于 `beta` 的 `b08e75954056f0d5abab6d0f83a8d301ac17295e`。
- 范围：executor 容器 `7509c6287fdd`，隔离工作目录 `/tmp/lane-RELAY-USER-0123-DONE/bridge`。只改仓库和推特性分支；未部署、未重启服务、未修改控制面。

## 根因和改动

旧 relay 镜像的 UID 10001 无法读取宿主 UID 1000 拥有的 `0700` 策略目录。以前入口把访问失败当作无策略，于是起了单后端、丢了策略组，导致 dispatch 失败。基线已修正镜像 UID，但控制面重建路径还未加载宿主运行环境文件。

| 仓库入口 | 固化行为 |
| --- | --- |
| `deploy/relay-spec-guard.py` + `deploy/watchdog/canonical/relay-rebuild-spec.json` | `plan`、`rebuild`、`guard` 自愈和带确认的 `manual-plan` 共用 `--user 1000:1000 --env-file /home/collin/.config/bridge/relay.env`。规格拒绝缺失/偏离值；文件不存在或不可读时，实际重建在 `docker rm` 前失败。 |
| `deploy/docker/run-control-docker.sh` | 实际 relay `docker run` 同时传两项参数，停止旧服务前检查 env 文件。 |
| `deploy/docker/compose.control.yml` / `run-control-compose.sh` | `relay` 服务固定 `user: "1000:1000"` 和宿主 `env_file`；`control.env` 仍单独用于 Compose 插值。停止旧服务前检查两份文件。 |
| `deploy/docker/entrypoint-relay.sh` / `healthcheck-relay.sh` | 控制面固定容器内 `RELAY_POLICY_DIR=/home/bridge/.config/bridge/executors`。明确配置即要求合并模式；不可读目录/父目录或不可读策略文件在启动时报路径和 UID，不回退。真正缺失的默认目录仍允许独立 relay；`compose.relay.yml` 仍使用它自己的 `relay.env`，不用于控制面重建。 |

不修改现有各入口的健康端口集合。`docker inspect` 不记录 env-file 路径，因此通过实际 argv 防回归，而非从 `inspect` 猜测。部署文档更新于 `docs/docker-deploy.md` 和 `deploy/docker/README.control-compose.md`。

## Executor 验证

| 命令（在仓库根目录执行，`TMPDIR` 位于本 lane 并允许测试 UID 遍历） | 结果 |
| --- | --- |
| `python3 deploy/relay-spec-guard.py plan \| grep -F -- '--user 1000:1000 --env-file /home/collin/.config/bridge/relay.env'` | 命中 `DOCKER-RUN`；不访问宿主 env 文件、不启动容器。 |
| `git grep -n -E -- 'user: "1000:1000"\|/home/collin/.config/bridge/relay.env\|--user 1000:1000\|--env-file' -- deploy/docker/compose.control.yml deploy/docker/compose.relay.yml deploy/docker/run-control-docker.sh deploy/docker/run-control-compose.sh deploy/watchdog/canonical/relay-rebuild-spec.json deploy/relay-spec-guard.py` | 命中 control Compose relay 的实际 UID 和宿主 `env_file`、shell relay 的实际 `docker run` 参数、canonical spec 和 guard argv。 |
| `python3 deploy/relay-spec-guard-regress.py` | `REGRESSION-OK`，42 条 PASS；fake Docker/curl 覆盖错误/缺失规格、缺文件先于 `rm` 报错、显式重建和自愈 argv，无环境值落盘、无漂移不重建及健康端口集合。 |
| `go test -p=2 -count=1 -v ./cmd/bridge -run 'TestRelayDeploy\|TestRelayEntrypoint\|TestValidatePolicyDirStartup'` | 8 项通过。非特权 UID 10001 触发 `0700` 目录/父目录拒绝；首个匹配策略之后的不可读文件也阻止启动。验证显式缺失、空目录不回退、可读策略合并及真正缺失默认目录的独立模式。另覆盖 shell 语法校验。 |
| `python3 deploy/test_container_memory_limits.py && python3 deploy/test_mcp_relay_override_persist.py` | 9 + 39 项通过。 |
| `GOOS=windows GOARCH=amd64 go list -f '{{range .TestGoFiles}}{{println .}}{{end}}' ./cmd/bridge` | 文件集合保留可移植静态与 Go 校验用例，不选入 `syscall.Credential` Linux 测试。 |
| `git diff --check` | 无输出。 |

本轮只做静态和 fixture 验证，没有读取生产 env、没有使用生产 Docker，也没有运行实际重建。推送的 SHA 由 closeout 中的 broker `git ls-remote` 回执确认。

## 新问题

- `make_snapshot` 此前原样保存 `docker inspect`；加载 relay env 文件后，`Config.Env` 可能让报告包含密钥。本次在落盘前移除 `Env`，回归确认 fixture 密钥不出现。后续请勿上传原始 `docker inspect` 或真实 `relay.env`。
- 原 Linux 权限用例在 Windows 也编译 `syscall.Credential`（仓内已有 `undefined` 回测），并写死旧 lane 临时路径。已拆出可移植检查，Linux 权限夹具从 `TMPDIR` 取路径；root executor 应提供对测试 UID 可遍历的隔离 `TMPDIR`。

RELAY-USER-0123-DONE
