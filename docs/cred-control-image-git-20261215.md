# 正式 control 镜像含 git 核查（CRED-CONTROL-IMAGE-1838，2026-12-15）

## 结论

| 对象 | control 阶段含 git？ | 证据 |
|---|---|---|
| `beta` @ `a8cdb58`（本分支基线） | **是** | Dockerfile control 阶段 `apk add ... bash git python3 ...`（包名 token `git`）+ 构建期冒烟 `git --version`（stage 末尾 RUN 链）。由 `0adf5ce` `fix(cnb): control image installs git; publish control first` 引入，经 `dba1e13` 合入 beta。 |
| `main` @ `6e3c366`（当前正式发布源） | **否** | control 阶段 apk 行为 `bash python3 ...`（无 `git` token、无 `git --version` 冒烟）。`build` 阶段与 `executor` 阶段有 git，但不进入 control 运行时镜像——整文件 grep 会误判。 |
| 运行中的 broker | 过渡镜像 `bridge-control-git:sha-37f345c-git` | `37f345c`（ancestry2）本身的 control 阶段无 git，故手工装 git；正式镜像须等 beta→main 提升后由流水线构建。 |

`main` 是 beta 的祖先（落后 25 个提交，含 ancestry2/promisor 与 `0adf5ce`），
提升可快进，但**提升与部署不在本分支范围**（由 supervisor/主会话执行）。

## 流水线与 tag 口径（两条发布线，同一 Dockerfile）

- **GHA** `.github/workflows/docker.yml`：push 到 `main` / `v*` tag 构建并推
  GHCR（PR 只构建不推）；matrix `[relay, executor, lane, control]`（lane 只构建
  不推）；tag 为 `latest`（默认分支）、`sha-<short>`、`semver`；镜像名
  `ghcr.io/stickland1101/bridge-<target>`。
- **CNB** `.cnb.yml`：`main` push（`ifModify` 限 `deploy/**`、`cmd/**`、
  `internal/**`、`go.mod/sum`、`.cnb.yml`）/ `v*` tag_push 构建并推 GHCR（PR 只
  构建不推）；循环顺序 `control relay executor`（control 优先落袋）、单 target
  失败不阻断其余；tag 为 `latest`、`sha-<7 位 SHORT7>`，tag 触发另加版本 tag。
- **两条线都不由 `beta` push 触发发布**：beta 合入只是进候选，提升到 main
  （或打 `v*` tag）才是正式镜像的构建/发布触发点。
- `deploy/docker/compose.control.yml` 的 `x-control-image` 以
  `BRIDGE_CONTROL_IMAGE`（默认 `bridge-control:local`）共用同一镜像构建
  control target，含 profile 内的 `cred-broker` 服务。

## 本分支补的回归校验（Dockerfile 本身在 beta 上已正确，未改）

- 新增 `deploy/test_dockerfile_control_git.py`（静态、无需 Docker daemon）：
  按阶段断言 control 阶段 apk 包含 `git` token 且构建期冒烟 `git --version`；
  断言 GHA/CNB 两条流水线都以同一 Dockerfile 构建并推送 control（含
  latest/sha tag 与触发条件计数）；断言 compose 共用 control target。
  变异测试证明：删 control 的 git token / 冒烟、把 GHA matrix 或 CNB 循环
  里的 control 去掉，都会被检出。补此测试前，删 git 后现有
  `test_dockerfile_control_cred_image.py` 8 个测试仍全绿（已实测变异）。
- `deploy/docker/smoke-test-control-cred.sh` 新增第 10 步：对已构建镜像执行
  `git --version`（运行时对应断言）。

运行：`python3 deploy/test_dockerfile_control_git.py`

## 提升后切回 GHCR 的确切命令要点（本文档只写要点，不在本分支执行）

```bash
# 1) 提升（supervisor/merge lane）：main 是 beta 祖先，可快进到 beta 头；
#    合并提交时以合并后的 main 头短 SHA 为准
git push <origin> <beta-head>:main            # 或走 merge lane 的合并流程推 main

# 2) 等 GHA docker.yml 与/或 CNB main-push 流水线完成，核 GHCR 新 tag
SHORT7=<main 头前 7 位>
docker pull ghcr.io/stickland1101/bridge-control:sha-${SHORT7}
docker run --rm --entrypoint git ghcr.io/stickland1101/bridge-control:sha-${SHORT7} --version
#    ^^^ 必须先看到 git 版本号，再切流；latest 亦可 pull 复核

# 3) 控制面切镜像（compose 共用 x-control-image，改环境变量即可）
export BRIDGE_CONTROL_IMAGE=ghcr.io/stickland1101/bridge-control:sha-${SHORT7}
docker compose -f deploy/docker/compose.control.yml pull
docker compose -f deploy/docker/compose.control.yml --profile cred-broker up -d cred-broker
docker compose -f deploy/docker/compose.control.yml exec cred-broker git --version
curl -fsS http://127.0.0.1:18996/healthz   # broker 数据面健康，经 broker 做一次 push 金丝雀

# 4) 金丝雀通过后才删过渡镜像（先确认无容器引用）
docker ps -a --filter ancestor=bridge-control-git:sha-37f345c-git   # 应为空
docker image rm bridge-control-git:sha-37f345c-git
```
