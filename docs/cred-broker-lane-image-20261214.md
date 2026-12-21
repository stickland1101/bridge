# cred-broker lane 镜像：打包 cred-lease + cred-git-helper

Date: 2026-12-14
Branch: `fix/cred-broker-lane-image-20261214`（只推分支，不合 beta/main）
Marker: `CRED-BROKER-LANE-IMAGE-DONE`
Baseline: `beta` @ `1c65721`（本 lane 从 beta 拉分支）
Trigger: 4864 relay-tokenfile 结算——lane 镜像缺 `cred-lease` 与 `cred-git-helper`，
未落地前条目迁移只能 host build，不能走生产镜像。

**本 lane 不部署、不推镜像、不碰生产 staged PAT、不读任何真实凭据值。**
改动默认关闭、零回归：镜像里只多两个二进制，不写 git config、不设
`credential.helper`、不烘任何凭据文件。

---

## 1. 改动文件

| 文件 | 改动 |
| --- | --- |
| `deploy/docker/Dockerfile` | `build` 阶段多编 `./cmd/cred-lease`、`./cmd/cred-git-helper` 到 `/out/`；`executor` 阶段 COPY 到 `/usr/local/bin/` 并 chmod 0755 + 构建期冒烟；新增 `lane` 目标 `FROM executor AS lane`，构建期断言两个二进制在位、开关关时 `disabled`、开关开时打印 usage、无票不输出 |
| `deploy/test_dockerfile_lane_image.py` | 新增静态核查（不依赖 Docker daemon）：build 阶段编译两包且不带 `-X main.Version`；executor 阶段 COPY+chmod；`lane` 目标以 `executor` 为基座继承；无 `ENV` 凭据开关/无 `git config`/无 `.git-credentials` |
| `deploy/docker/smoke-test-lane.sh` | 新增镜像运行冒烟：两二进制可执行、`cred-lease` 默认 disabled、`--help` usage、`cred-git-helper` 无票不输出 / 占位票输出 username+password、镜像内无凭据文件、记录镜像与二进制体积 |
| `Makefile` | 新增 `docker-lane`、`docker-smoke-lane`、`test-lane-image`（并加入 `.PHONY`） |
| `.github/workflows/docker.yml` | 矩阵加 `lane` target，**只构建校验不推送**（发布 lane 镜像是部署动作） |
| `docs/cred-broker-lane-image-20261214.md` | 本报告 |

二进制来源（核查结论）：两个命令都是本仓 Go 包，没有 `main.Version` 符号
（`grep Version cmd/cred-lease/main.go cmd/cred-git-helper/main.go` 空命中），
因此与 `cmd/a2a-server` 同一约定：`-trimpath -ldflags "-s -w"`，**不能**加
`-X main.Version`（加了会直接链接失败）。镜像内路径沿用现有约定
`/usr/local/bin/<name>`，与 `bridge`/`entrypoint`/`healthcheck` 同级。

`lane` 目标刻意 `FROM executor AS lane`：二进制清单只有一份（executor 阶段），
lane 仅是稳定可引用的 target 名 + 构建期断言，避免两份清单一前一后漂移。

---

## 2. 默认关闭 / 零回归

| 面 | 默认 | 证据 |
| --- | --- | --- |
| `cred-lease` | `BRIDGE_CRED_LEASE_BOOTSTRAP` 关 → 打印 `disabled` 并 exit 0，不碰 socket/文件/broker | 本机实测（见 §3.2） |
| `cred-lease` capability-only 冲突 | `BRIDGE_CRED_CAPABILITY_ONLY=on` 且 bootstrap 关 → exit 2 拒绝静态 PAT | 既有 `cmd/cred-lease` 测试，未改 |
| `cred-git-helper` | 无 `BRIDGE_CRED_TOKEN` → 对 `get` 不输出（降级为“无凭据”），不落盘 | 本机实测 + 镜像 RUN 断言 |
| 镜像 | 不 `git config`、不 `ENV BRIDGE_CRED_*`、不烘 `.git-credentials` | `deploy/test_dockerfile_lane_image.py` 三个断言 |

`executor` 镜像唯一变化是多两个 `/usr/local/bin` 文件（各 7.1MB / 1.5MB，见 §3.3），
无 `ENTRYPOINT`/`CMD`/`USER`/`WORKDIR`/`ENV` 变化。

---

## 3. 验证证据

环境：租约宿主（`hostname` 12 位 hex，`/work` 107G 可用，staged 凭据
`/work/gitcred-stage/.git-credentials` 在位 → Gate0 通过）。隔离目录
`/work/bridge-cred-image-a377c08ac09f-083548`，临时目录 `/tmp/lane-cred-image/`。
宿主没有 Go 与 Docker（`docker`/`go` 均 command not found），Go 1.27.5 装在
`/tmp/lane-cred-image/go`，`GOCACHE`/`GOMODCACHE` 均在 `/tmp`，未污染仓与宿主。

### 3.1 Go 构建 / vet / 测试

```
go build ./...                                                   -> exit 0
go vet ./internal/credbroker/ ./cmd/cred-lease/ ./cmd/cred-git-helper/  -> exit 0
go test -count=1 ./internal/credbroker/ ./cmd/cred-lease/         -> ok (17.1s / 0.07s)
./cmd/cred-git-helper                                             -> [no test files]
```

基线对比：改动前后同一组命令均绿，新增失败 = 0。

### 3.2 二进制行为（在本机构建产物上直接跑）

```
$ ./cred-lease --help                       # 默认（开关关）
cred-lease: disabled (BRIDGE_CRED_LEASE_BOOTSTRAP is off)        exit 0
$ BRIDGE_CRED_LEASE_BOOTSTRAP=on ./cred-lease --help
usage: cred-lease <bootstrap|watch|renew|end> [flags] ...         exit 0
$ ./cred-lease bogus                        # 开关关时仍然完全惰性
cred-lease: disabled (...)                                        exit 0
$ printf '' | ./cred-git-helper get         # 无票
(空输出, 0 字节)                                                  exit 0
$ printf 'protocol=https\n\n' | BRIDGE_CRED_TOKEN=cbt_placeholder_not_a_secret ./cred-git-helper get
username=x-access-token
password=cbt_placeholder_not_a_secret                             exit 0
$ file cred-lease cred-git-helper
ELF 64-bit LSB executable, statically linked, stripped (x2)
```

`cbt_placeholder_not_a_secret` 是明显占位票，不是任何真实凭据。

### 3.3 体积

| 项 | 值 |
| --- | --- |
| `cred-lease` | 7,098,528 B ≈ 6.8 MiB |
| `cred-git-helper` | 1,536,160 B ≈ 1.5 MiB |
| 合计 | 8.3 MiB |

### 3.4 镜像定义静态核查

```
python3 deploy/test_dockerfile_lane_image.py  -> 6 tests OK
python3 deploy/test_dockerfile_install.py     -> 2 tests OK（既有回归，未破）
make -n docker-lane docker-smoke-lane test-lane-image -> 展开正确
python3 yaml.safe_load(.github/workflows/docker.yml) -> OK
bash -n deploy/docker/smoke-test-lane.sh      -> OK
```

变异校验（防“空通过”）：把 `deploy/docker/Dockerfile` 换回基线后跑同一测试，
**4 个断言失败**（缺 lane 目标、build 阶段没编两包、executor 没 COPY/chmod），
换回改动版后 6 个全过。

`lane` 阶段那条构建期 `RUN` 已在本机按逐字命令复跑（把两二进制临时装到
`/usr/local/bin` 后执行，随后删除）：`usage:` / `disabled` / 无票空输出三项断言
全部通过 —— 逻辑证明该 RUN 在 Alpine `sh` 下成立。

### 3.5 未做（能力/边界）

- **未实建镜像**：租约宿主没有 Docker daemon（`docker: command not found`），
  无法 `docker build --target lane`。按任务口径走“静态核查 + 本机二进制实证”。
  镜像运行冒烟脚本 `make docker-smoke-lane` 留给有 Docker 的机器/CI。
- 未推镜像、未部署、未改 relay 相关文件（`cmd/bridge`、`internal/relay`、
  `entrypoint-*.sh`、`compose.*.yml` 均未触碰）、未读任何凭据内容。

---

## 4. 后续部署步骤（人工，不属本 lane）

1. 合入 beta/main 后，在**有 Docker 的构建机**（不是控制面 hcss-ecs-47d5）：
   `make docker-lane DOCKER_VERSION=<ver>`，再 `make docker-smoke-lane DOCKER_VERSION=<ver>`，
   确认输出 `LANE-SMOKE-OK` 并记录体积。
2. 需要发布才推：`docker tag bridge-lane:<ver> ghcr.io/stickland1101/bridge-lane:<ver>`
   + `docker push`（CI 目前对 `lane` 只构建不推送；启用推送是单独一次部署决定）。
3. 钉版本：把 Kaggle/Colab 引导脚本的镜像从 `bridge-executor:<old>` 换成
   `bridge-lane:<ver>`（或继续用 executor，两者内容一致，lane 只是稳定名字）。
4. 接线（才算真正切到能力票，需与 4864 条目迁移一起做）：
   - 租约宿主跑 `cred-lease watch -spec … -broker-url … -env-out …`，
     `BRIDGE_CRED_LEASE_BOOTSTRAP=on`，并把 0600 env 文件导出进 lane；
   - lane 侧 `git config --global credential.helper '!cred-git-helper'`；
   - 死亡钩子 `BRIDGE_CRED_LEASE_END=on`（Stage7b 已有）；
   - 删除镜像/引导里的静态 PAT（`docs/cred-broker-stage8` 的 capability-only 清单）。
5. 回滚：镜像 tag 回退到旧 executor；两个二进制在旧镜像里不存在，行为不变。

CRED-BROKER-LANE-IMAGE-DONE
