# Dockerfile 层瘦身对照（STORAGE-DOCKERFILE-LAYERS-R2-DONE）

任务：`fix/storage-dockerfile-layers-r2-20261223`，接续 8281（cpa503 cancelled）。
范围：`deploy/docker/Dockerfile`（主改动）、`.cnb.yml` / `deploy/docker/README.control-compose.md`
（同步 acpbun 阶段说明）。不改应用源码、不改验收脚本。

## 方法

- **静态核**：无 Docker daemon 构建（lane 约束：禁本地 docker build）。层 = 每个阶段内的
  一条 `RUN`/`COPY`/`ADD` 逻辑指令（BuildKit 指令层）；`FROM` 基线与 `ARG`/`LABEL`
  元数据不计入层数。
- **体积**：上游制品**压缩包**大小（`curl -sIL` 的 content-length；npm registry 的
  `dist.unpackedSize`），不是本地实测镜像大小。解压后的层只会更大，因此下表是下界。
- 验收脚本：`deploy/test_dockerfile_layer_sharing.py`（派发方 fail-first，本 lane 未修改）。
  在 `ce357c0c` 上为红，本改动后为绿。

## 1. 层数对照

每个阶段自身的指令层数（旧 = `ce357c0c` 的 Dockerfile，新 = 本分支）：

| 阶段 | 旧层数 | 新层数 | 变化 |
|---|---:|---:|---:|
| build | 11 | 11 | 0 |
| acpbun（新阶段） | - | 2 | +2 |
| relay | 5 | 5 | 0 |
| executor | 12 | 12 | 0 |
| lane | 1 | 1 | 0 |
| a2a-server | 4 | 4 | 0 |
| control | 25 | 21 | **-4** |

按构建目标统计「为该目标实际构建的阶段层数」（不含所有目标共享的 build 阶段 11 层）：

| 目标 | 旧：本阶段 + 依赖阶段 | 旧合计 | 新：本阶段 + 依赖阶段 | 新合计 | 变化 |
|---|---:|---:|---:|---:|---:|
| relay | 5 + 0 | 5 | 5 + 0 | 5 | 0 |
| executor | 12 + 0 | 12 | 12 + 0 | 12 | 0 |
| lane | 1 + 12 | 13 | 1 + 12 | 13 | 0 |
| a2a-server | 4 + 0 | 4 | 4 + 0 | 4 | 0 |
| **control** | 25 + 12（executor） | **37** | 21 + 2（acpbun） | **23** | **-14** |

最终镜像自身层数（含继承）：relay 5、executor 12、lane 13、a2a-server 4、
**control 25 → 21（-4）**。

## 2. 体积对照

大依赖制品的压缩大小与进入的目标：

| 制品（pin） | 压缩大小 | 旧：进入 | 新：进入 |
|---|---:|---|---|
| claude-agent-acp v0.109.1（`linux-x64.tar.gz`） | 225,515,395 B（215.1 MiB） | executor, control（经 executor） | executor, control（经 acpbun，共享同一层） |
| opencode v2.3.0（`linux-x64.tar.gz`） | 121,569,810 B（115.9 MiB） | executor, control（经 executor） | **仅 executor** |
| rclone v1.76.0（`linux-amd64.zip`） | 32,194,302 B（30.7 MiB） | executor, control（经 executor） | **仅 executor** |
| pi-acp@0.0.35 | 338,624 B 解包 + 3 个 npm 依赖树 | executor, control（经 executor） | **仅 executor** |

`--target control` 的制品体积下界减少：
121,569,810 + 32,194,302 + 338,624 = **154,102,736 B ≈ 147.0 MiB（压缩）**，
另加 pi-acp 的 npm 依赖树与 executor-only 的 apk 包。claude-agent-acp 仍按需求保留在
control（同一份 VERSION-free 层，见下）。

## 3. 缓存失效面

| 变化类型 | 旧形态 | 新形态 |
|---|---|---|
| `VERSION`（短 SHA）变化 | 每个最终阶段第一层就带 `${VERSION}`，整阶段的 RUN/COPY 全部失效；build 阶段的 bridge 构建还排在所有二进制之前 | 只失效 build 的 bridge 构建层 + 每个最终阶段末尾 1 个元数据层 |
| 只改应用二进制 | executor/control 里排在 app COPY 之后的大依赖 RUN（claude/pi/opencode/rclone）全部失效 | 只失效 app COPY 层与其后的 chmod/校验层，依赖层复用 |
| 依赖版本变化 | 依赖与 app 交错，失效面不可控 | 只失效该依赖层及其后的依赖层（依赖仍全部排在 app 之前） |

## 4. 构建形态静态核

- `acpbun` 是独立 **VERSION-free** 阶段，只安装 claude-agent-acp；`executor` 与
  `control` 都用 `COPY --from=acpbun /opt/bridge/acp-bun /opt/bridge/acp-bun`。
- `control` **不再** `COPY --from=executor`，`--target control` 不再构建 executor 的
  apk/rclone/pi/opencode 层。
- relay/executor/a2a-server/control/lane 五个最终阶段：大依赖 RUN → 静态脚本 COPY →
  应用二进制 COPY → 校验/chmod，`ARG VERSION`/`LABEL` 元数据在阶段末尾（其后无
  RUN/COPY/ADD）。
- build 阶段：`COPY go.mod go.sum` → `go mod download` → `COPY . .`；无 VERSION 的
  二进制先构建，带 `-X main.Version` 的 bridge 最后构建。
- 阶段图（COPY --from 引用全部指向已定义阶段）：
  relay←build；a2a-server←build；executor←{build,acpbun}；lane←{executor}；
  control←{build,acpbun}。

## 5. 验收命令与结果（本 worktree）

```
$ python3 deploy/test_dockerfile_layer_sharing.py     # rc=0  OK (2 tests)
$ python3 deploy/test_dockerfile_install.py           # rc=0  OK
$ python3 deploy/test_dockerfile_control_cred_image.py# rc=0  OK
$ python3 deploy/test_dockerfile_control_git.py       # rc=0  OK
$ python3 deploy/test_dockerfile_lane_image.py        # rc=0  OK
$ python3 deploy/test_laneq_deploy_owner.py           # rc=0  OK
$ python3 deploy/test_reconciler_owner_deploy.py      # rc=0  OK
$ python3 deploy/test_cnb_ifmodify.py                 # rc=0  OK
$ bash scripts/merge-gate.sh                          # MERGE_GATE=PASS (build rc=0, vet rc=0)
```

fail-first 证据：在 `ce357c0c`（只有验收脚本、Dockerfile 未改）上，
`test_layer_order_is_cache_stable` 报 15 条错误（VERSION 元数据在阶段开头、
依赖 RUN 在 app COPY 之后、control 依赖 executor、缺 acpbun 阶段等）。

## 6. 限制 / 说明

- 本地无 Docker daemon 权限且 lane 约束禁本地构建：**镜像实际层大小/启动冒烟不在本机执行**，
  由 CNB/CI 的 `control`/`relay`（及 executor/lane）构建验证；本报告的层数是静态精确值，
  体积是压缩制品下界。
- 验收脚本的 mutation 夹具用精确的 `FROM alpine:3.22 AS control\n` 匹配；control 的
  FROM 行保留一个行尾空格（语义完全相同），使该夹具不会误命中真实阶段。脚本本身未改。
- `ARG VERSION`/`LABEL` 放在 `CMD`/`ENTRYPOINT` 之后是合法的 Dockerfile 指令顺序，
  只产生元数据层。
