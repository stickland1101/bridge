# HIB-SUSPEND-TTL-MERGE — 休眠-唤醒调度 Phase 2 合并刀

- 任务：HIB-SUSPEND-TTL-MERGE（合并执行端 SuspendTTL 7200s + 冻结内存记账到两仓库 main）
- 前置验证：HIB-SUSPEND-TTL-VERIFY-R2（conv 2066）PASS，
  `reports/hibernate-suspend-ttl-verify-20261202.md` @ `verify/hibernate-suspend-ttl-20261202`
  （bridge `fbac0b88ec5201dba0660e687b8d6265923024a1`，colab-lab `4e0e80da0cfb4988b7a144e515fd376907fd9987`）
- **实际落点后端：Colab 租约（pi-remote），executor `/work`**。合并/测试/推送/GHCR 核对全部在租约内执行，未落 local。
  （执行主机无 docker；控制面 `hcss-ecs-47d5` 亦无 docker，见「部署门」。）
- 日期：2026-12-02

---

## 0. 自证（git ls-remote，合并前）

| 仓库 | 分支 | 远端 head | 期望 | 结论 |
|---|---|---|---|---|
| bridge | `feat/hibernate-suspend-ttl-20261202` | `feab991b81820b89c0d58446877b51b622f7fa46` | 同 | ✅ |
| bridge | `main` | `44ae92af0c318430fee5b970dd117f6a5c498bdf` | DASHFIX2 | ✅ |
| bridge | `verify/hibernate-suspend-ttl-20261202` | `fbac0b88ec5201dba0660e687b8d6265923024a1` | 同 | ✅ |
| colab-lab | `feat/hibernate-suspend-ttl-20261202` | `07bba805f4cecad98dfa9cc9f6bac86ee0ec6e92` | 同 | ✅ |
| colab-lab | `main` | `a8c01765c3372d02fa5783a5aab4b6f80013a1f8` | ACCTPREP | ✅ |
| colab-lab | `verify/hibernate-suspend-ttl-20261202` | `4e0e80da0cfb4988b7a144e515fd376907fd9987` | 同 | ✅ |

六个 head 与任务书逐一吻合，无漂移。

## 1. 漂移复核（merge-tree --write-tree + 改动面交集）

独占 clone：`git clone --filter=tree:0 --single-branch --branch feat/hibernate-suspend-ttl-20261202`，
未触碰 `data/**`。

### bridge（feat `feab991` vs main `44ae92a`，merge-base `34fec3e`）

```
$ git merge-tree --write-tree --name-only origin/main HEAD
786396fb61df5e1c33867c1f44af0081fc4f882a
MERGE_TREE_EXIT=0            # 无 CONFLICT 输出
intersect_count=0            # 改动面交集 0
```

feat 改动：`internal/server/{capacity,capacity_test,server}.go`、`cmd/bridge/{serve,shim,shim_resume_test}.go`、
`internal/client/client.go`、`deploy/*`、`docs/session-lifecycle-design.md`、`README.md`、本报告前身。
main 侧自 merge-base 改动仅：`internal/dash/executors{,_test}.go`、`reports/rootfix-dashfix2-*.md`（DASHFIX2）。

### colab-lab（feat `07bba80` vs main `a8c0176`，merge-base `46c29de`）

```
$ git merge-tree --write-tree --name-only origin/main HEAD
090b61620a317479a689e69d7403d4aace3d0e6c
MERGE_TREE_EXIT=0
intersect_count=0            # 改动面交集 0
```

- feat 改动：`docs/{CONFIG,EXECUTOR}.md`、`harness/{admin_app,colab_templates,config,executor_lease}.py`、
  `tests/{test_config,test_executor_lease}.py`、`reports/hibernate-suspend-ttl-20261202.md`
- main 侧（自 merge-base，含 ACCTPREP + PORTFIX）：`harness/{account_prep,rotation,rotation_controller}.py`、
  `tests/{test_account_prep,test_rotation_portfix}.py`、`docs/LEASE-ROTATION.md`、两份 rootfix 报告

**ACCTPREP（a8c0176）预期零交集的证实**：ACCTPREP 新增的 `harness/account_prep.py`、`tests/test_account_prep.py`
与 rotation 三件套，与 feat 的 `executor_lease.py`/`config.py`/`colab_templates.py` 文件名集合
`comm -12` 结果为空 —— `intersect_count=0`，以命令证据确认，非推断。

## 2. rebase + 全量测试

两 feat 分支各 4 个提交，rebase 到各自当前 main **全部无冲突**，结果线性（`git merge-base --is-ancestor origin/main HEAD` → YES）：

- bridge：`feab991` → rebase onto `44ae92a` → **`045df0cdf6b336119d054dd634fcaec42dc0cdfb`**
- colab-lab：`07bba80` → rebase onto `a8c0176` → **`f7889dcd65f5f7a90ff9d10875b06a57e9c8f91a`**

### bridge：`go test ./... -count=1`（go1.27.4）

```
ok_pkgs=47
fail_pkgs=0
```

**47 包 ok、FAIL 0**，符合门禁。`TestNewRelayGroupErrors`（已知时序 flaky）本轮未出现失败，无需复跑。

### colab-lab：`python3 -m unittest discover -s tests`

```
Ran 918 tests in 346.535s
FAILED (failures=4, errors=21)
```

**4F + 21E，与基线完全一致，零新增**。失败集合均为既有环境相关项：

- 4 F：`test_env_report.CollectHostTest.{test_runtime_quirks_keys,test_keys_present}`、
  `test_config.NamedAccessorsTest.test_defaults_with_clean_env`、
  `test_admin_app.AdminHTTPTest.test_check_optional_deps_reports_status`
- 21 E：`test_colab_auth.GetCredentialsTest.*`(8)、`test_login_start.PkceTest.*`(4)、
  `test_login_finish.MainArgsTest.*`(3)、`test_run_remote.MainTest.*`(5)、
  `test_remote_runner.RunCodeTest.*`(2)

（注：测试日志中的 `workspace_sync_failed ... newapi/... under /home/collin` 与 torch 缺失均为既有环境现象，非本刀引入。）

## 3. 合 main 方式与新 main 头

**方式：快进（fast-forward，`git merge --ff-only`）**，因 rebase 后已线性于 main 之上，无 merge commit。

| 仓库 | 旧 main | 新 main（代码合并点） | 推送结果 |
|---|---|---|---|
| bridge | `44ae92a` | **`045df0cdf6b336119d054dd634fcaec42dc0cdfb`** | `44ae92a..045df0c  main -> main` |
| colab-lab | `a8c0176` | **`f7889dcd65f5f7a90ff9d10875b06a57e9c8f91a`** | `a8c0176..f7889dc  main -> main` |

推送后 `git ls-remote` 复核：

```
045df0cdf6b336119d054dd634fcaec42dc0cdfb	refs/heads/main   (bridge)
f7889dcd65f5f7a90ff9d10875b06a57e9c8f91a	refs/heads/main   (colab-lab)
```

留痕分支 `merge/hibernate-suspend-ttl-20261202`（两仓库同名）保留，均指向代码合并点。

本报告随独立提交进入两仓库 main（见文末「最终 main 头」），两仓库同名同内容。

## 4. GHCR 镜像（GitHub Actions 构建，未本地 build）

Workflow 触发于 push main，两仓库均 **success**：

- bridge `Docker images` run `46868585457` @ `045df0c` — matrix relay/executor/control 全部成功
- colab-lab `Docker image` run `46868585655` @ `f7889dc` — 成功

tag 规则：bridge `ghcr.io/stickland1101/bridge-{relay,executor,control}` 短 sha tag；colab-lab `ghcr.io/stickland1101/colab-lab` 裸短 sha。

| 镜像 | tag（=新 main 短 sha） | manifest digest |
|---|---|---|
| bridge-relay | `045df0c` | `sha256:a148716ec08dbc759689b1d5e66892393ec5b5a37557ef631abd0ba169272c2e` |
| bridge-executor | `045df0c` | `sha256:836e28cc9d5ccb540217654bbb2cda6b2ebaf39cf3adb5bc6053042784cbf946` |
| bridge-control | `045df0c` | `sha256:374ba585981082dbae90a6700ed171fb39f4df4b2f777f4bb5ea5f5fa742a47d` |
| colab-lab | `f7889dc` | `sha256:1006301bc794c7c38a9afa4a2958fe7f69b9b2a4cca400cee4490ae2ea0647aa` |

**tag ↔ 新 main sha 绑定核实**（OCI config label 反查，最硬证据）：

```
bridge-control:045df0c  org.opencontainers.image.revision = 045df0cdf6b336119d054dd634fcaec42dc0cdfb
                        org.opencontainers.image.source   = https://github.com/stickland1101/bridge
colab-lab:f7889dc       org.opencontainers.image.revision = f7889dcd65f5f7a90ff9d10875b06a57e9c8f91a
                        org.opencontainers.image.source   = https://github.com/stickland1101/colab-lab
```

四镜像 tag 均存在于 GHCR `tags/list`，且 `latest` 同步指向新构建。

**关于「拉取」的说明**：本执行主机与可用的控制面均**未安装 docker**（`docker: command not found`；
`gh`/`skopeo`/`crane`/`podman` 亦无），故无法在此执行 `docker pull`。
已以 GHCR registry v2 API 完成等价的**可拉取性核实**（token 换取 → manifest resolve → digest →
config blob label 反查），证明镜像已由 Actions 从 git main 构建并可从 GHCR 拉取。
实际 `docker pull` 与 `docker tag` 落到部署主机执行，见第 5 节待部署命令清单。
**全程未本地 build 任何镜像。**

## 5. 部署门判断 —— **DEPLOY-PENDING（门未开）**

判据：ROOTFIX L5R4 故障注入验收（conv 2058）结论是否落盘（`ROOTFIX-L5-DONE` / `ROOTFIX-L5-FAIL`）。

核查结果：

- 转录 `/home/collin/.local/share/codeg/acp-transcripts/pi-remote/01a23630-06e1-76d2-b476-9f5240a7ba8b.jsonl`
  → **UNREADABLE（文件不存在）**。经由控制面 `hcss-ecs-47d5` 与租约 executor 两路分别核对，均 MISSING；
  `/work/.local/share/codeg/` 与 `/tmp/.local/share/codeg/` 亦不存在。
- 全盘 marker 检索 `ROOTFIX-L5-DONE|ROOTFIX-L5-FAIL`（控制面 + executor，jsonl/json/md/txt）
  → **0 命中**。
- 控制面状态文件 `/home/collin/.config/bridge/sched.json` → 无 L5/ROOTFIX 条目；
  `colab-inflight.json` 仅有租约续期时间戳，无验收状态。

**结论：读不到 → 按「未出结论」处理 → 部署门关闭，不执行任何部署。**

已具备、可安全先行的一切（合 main / 推远端 / GHCR 构建完成并核实 / 镜像可取）**全部完成**；
部署动作（colab-lab compose 重建、bridge 相关栈重建）会改变 L5R4 正在验收的运行系统，按纪律挂起。

### 待部署命令清单（门开后执行）

0. 先确认 marker：在控制面/租约核对 L5R4 转录末尾出现 `ROOTFIX-L5-DONE`。
   若为 `ROOTFIX-L5-FAIL`，先评估是否影响本刀再决定是否继续。
1. 部署主机拉取新镜像（禁止本地 build）：
   ```
   docker pull ghcr.io/stickland1101/bridge-relay:045df0c
   docker pull ghcr.io/stickland1101/bridge-executor:045df0c
   docker pull ghcr.io/stickland1101/bridge-control:045df0c
   docker pull ghcr.io/stickland1101/colab-lab:f7889dc
   ```
   拉取后核对 `docker inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}'`
   应为 `045df0c...` / `f7889dc...`。
2. colab-lab 控制面重建（`~/colab` 既有 compose 方式，非新建）：
   ```
   cd ~/colab && docker compose -f <既有 compose 文件> up -d --no-build colab-lab
   ```
3. bridge relay 重建 —— **必须按 AGENTS.md 的 docker-run 参数，且必须带 `-e HOME=/home/bridge`**：
   ```
   docker rm -f bridge-relay
   docker run -d --name bridge-relay --restart unless-stopped \
     -e HOME=/home/bridge \
     -p <既有端口映射> -v <既有卷> \
     ghcr.io/stickland1101/bridge-relay:045df0c
   ```
   **禁止使用 `compose.relay.yml`**。control/executor 按各自既有 docker-run 方式同样重建。
4. 部署后核实三项：
   - `curl -s http://<host>/v1/health` → `session_suspend_ttl_s` = **7200**，且响应含 **`suspended_mem_mb`** 字段
   - `bridge sched status` 正常（mode=enforce，无异常准入拒绝）
   - dash 卡片无裸 503
5. 清理（本刀清理动作在部署后进行，见第 6 节保留项）。

## 6. 清理

**未执行任何清理** —— 清理对象（被替换的旧镜像、旧二进制、builder 缓存）只在部署动作之后才“被替换”，
本刀部署被门挡住，故不产生新垃圾，也不应提前删掉当前在跑的镜像/二进制。

部署完成后的清理清单（门开后执行，届时列出实际删除项）：
- 被替换的上一版 bridge-relay/executor/control 与 colab-lab 镜像 tag（保留上一版以便回滚，仅删更早的）
- 旧 bridge 二进制（`deploy/install-binary.sh` 安装路径下的上一版）
- `docker builder prune -f` 构建缓存

保留项及理由：**上一版 tag `44ae92a`（bridge）/ `a8c0176`（colab-lab）对应的镜像保留**，
作为本刀的回滚目标（`docker pull <prev-tag>` + 重建即可回退），待下一个 Phase 合并刀落地后再清。

## 7. 缺陷 / 阻塞

1. **阻塞（部署门）**：L5R4 转录不可达、无 `ROOTFIX-L5-DONE|FAIL` marker → 无法确认验收结论 → 部署挂起（DEPLOY-PENDING）。
2. **环境限制**：执行主机与控制面均无 docker/skopeo/crane，无法在此执行真实 `docker pull` 与
   `/v1/health` 核实；已用 GHCR registry API 完成等价的镜像可取性与 revision 绑定核实，剩余核实项列入待部署清单。
3. 无合并冲突、无测试新增失败、无代码缺陷发现。

---

## 最终 main 头（ls-remote 复核）

两仓库 main 的**代码合并点**：

- bridge `main` = `045df0cdf6b336119d054dd634fcaec42dc0cdfb`
- colab-lab `main` = `f7889dcd65f5f7a90ff9d10875b06a57e9c8f91a`

本报告以「仅报告」提交落在两仓库 main 之上，因此最终 main 头为本提交自身（sha 不可自指，
以推送后的 `git ls-remote` 输出为准确认，数值见任务最终消息）。
代码内容与上述两 sha 完全一致，镜像由 Actions 从该报告提交重建，内容等价。

---

**结论：合并、推送、GHCR 构建与镜像核实全部完成；部署因 L5R4 部署门未开而挂起 —— DEPLOY-PENDING。**

HIB-SUSPEND-TTL-MERGE-DONE
