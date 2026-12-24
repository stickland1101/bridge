COLAB-BUILD-PROBE-DONE

# Colab 租约编译环境真机 probe 报告

- 分支: `feat/colab-build-probe-20261224`
- 生成时间 (UTC): 2026-12-24
- 任务: S0 Colab 租约编译环境真机 probe（仅调查+试编译，不改生产代码）

## 1. 落点记录

- hostname: `c15914a627cb`
- backend 类型线索: `/content` 存在，含 `sample_data/` (Colab 样例数据集) 与 `/content/.config/gce`；env `NODE_OPTIONS=--max-old-space-size=4096`；判定为 **Google Colab runtime**（非 Kaggle / temp / unicom）。
- OS: Ubuntu 24.04.5 LTS (Noble)
- arch: x86_64
- CPU: 4 核，Intel(R) Xeon(R) CPU @ 2.20GHz
- 内存: 总 31Gi，可用约 29Gi（probe 期间峰值已用约 2.1Gi，最低可用约 29.3Gi，见干扰观测）
- 磁盘: overlay 8.0T，已用 5.6T，可用 2.5T（挂载 `/` 与 `/tmp` 同一 overlay）

## 2. 工具链 probe

| 工具 | 路径 | 版本 |
|---|---|---|
| gcc | /usr/bin/gcc | gcc 13.3.0 |
| g++ | /usr/bin/g++ | g++ 13.3.0 |
| clang | null | null |
| cmake | /usr/local/bin/cmake | 3.31.10 |
| make | /usr/bin/make | GNU Make 4.3 |
| ninja | /usr/local/bin/ninja | 1.13.2 |
| nvcc | null | null |
| go | /usr/local/bin/go | go1.27.5 linux/amd64 |
| node | /usr/local/bin/node | v22.23.4 |
| npm | /usr/local/bin/npm | 10.8.2 |
| pnpm | null | null |
| cargo | null | null |
| rustc | null | null |
| python3 | /usr/bin/python3 | 3.13.18 |
| git | /usr/bin/git | 2.43.0 |
| gh | /usr/bin/gh | 2.103.2 (2026-10-23)，未登录 |
| docker | null | null |
| buildah | null | null |
| podman | null | null |
| crane | null（probe 前）/ 已临时安装 v0.22.1 | 0.22.1 |
| zstd | null | null |

- Docker daemon: 假（`docker` 命令不存在，`docker info` rc=127）。本环境无 daemon；走 crane 无 daemon 叠层可行，`docker build` 不可用。

## 3. 网络

- `https://api.github.com` -> 200
- `https://github.com` -> 200
- `https://ghcr.io/v2/` -> 401（可达，需鉴权；符合 registry 预期）
- 直连 `git ls-remote https://github.com/stickland1101/bridge.git HEAD` 成功（HEAD=1be0cdc51962547e1eaf71ac527500502528066e）

## 4. 试编译 (Go)

- 最小程序: `/tmp/probe-go/main.go`，输出 `probe-ok [...]`
- 命令:

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /tmp/probe-go/probe-bin main.go
```

- 结果: rc=0，耗时 0.307s，产物 1.5M，ELF 64-bit LSB executable, x86-64, statically linked, stripped
- 运行:

```sh
/tmp/probe-go/probe-bin hello world
```

- 原始输出: `probe-ok [/tmp/probe-go/probe-bin hello world]`，run_rc=0

## 5. 试打包 (crane 无 daemon)

- crane 版本 pin: `v0.22.1`，来源 `github.com/google/go-containerregistry` release `go-containerregistry_Linux_x86_64.tar.gz`
- tarball sha256: `0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0`（与官方 checksums.txt 一致）
- rootfs 层: `/tmp/probe-image/layer.tar`（含 `/usr/local/bin/probe-bin`）
- append 命令:

```sh
crane append --oci-empty-base --new_layer /tmp/probe-image/layer.tar --new_tag probe:latest -o /tmp/probe-image/image.tar
```

- append: rc=0，耗时 0.099s
- image.tar sha256: `f6686ff730a45fa933210902cc4ff2a57854b08dc5862ed299966d58a9211c76`
- size: 750K
- validate 命令:

```sh
crane validate --tarball /tmp/probe-image/image.tar
```

- 原始输出: `PASS: /tmp/probe-image/image.tar`，rc=0，耗时 0.130s

## 6. Capability grant 范围（release/packages）

- broker data plane: `https://code.stickland.top/v1/cred`；查询 `GET /v1/capability/self`（token 未打印/未写盘）
- capability id: `c897a5f06896`，kind=git，repo=`stickland1101/bridge.git`，lease=`lease-cred-prod-20261214`
- grants:
  1. `git/github` ops=[fetch,push]，ref_allow=[refs/heads/fix/*, refs/heads/feat/*, refs/heads/beta, refs/heads/crawl/*]，merge_ref=refs/heads/beta（grant_type=merge）
  2. `git/bridge-cred-direct` ops=[fetch]（grant_type=standard）
- direct mint (`/v1/git/mint`) 仅支持 fetch/push -> GitHub App installation token，permissions 仅 `contents` read/write + `metadata` read。
- 结论: **当前 capability 不能 mint release/packages 权限**。无 api/* entry、无 GitHub Releases/Packages 相关 host/ops grant；direct mint 不支持 release/packages。这是 S2 的输入缺口：需要新增 grant 类型/entry（例如 api/github，hosts 包含 api.github.com，ops 覆盖 releases/packages）或扩展 direct mint 以支持 release/packages。

## 7. 干扰观测

- probe 期间同机 load1 峰值: 2.3（采样 1s）
- 内存: 峰值已用约 2.1Gi；最低可用约 29.3Gi（总量 31Gi，空闲充足）
- 编译/打包极快，对同机负载影响可忽略；主要瓶颈在网络与磁盘 I/O（本环境磁盘充足）。

## 8. 新问题

- 无 `zstd` 二进制：镜像层压缩/解压或 bundle 需改用 Python 或额外安装 zstd。
- 无 Docker daemon / buildah / podman：无法 `docker build`，但 crane 无 daemon 路径已验证可行。
- `gh` CLI 未登录：不阻塞 capability 通道，但若需 gh 操作需单独认证。
- capability 缺少 release/packages mint 能力（见 §6），是 S2 主要缺口。
- crane append 需要 `--new_tag`；空 base 需 `--oci-empty-base`（操作细节，已验证）。

## 9. 冒烟命令与结果原文

```sh
$ CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /tmp/probe-go/probe-bin main.go
# rc=0, elapsed=0.307s
$ /tmp/probe-go/probe-bin hello world
probe-ok [/tmp/probe-go/probe-bin hello world]
# run_rc=0

$ crane validate --tarball /tmp/probe-image/image.tar
PASS: /tmp/probe-image/image.tar
# rc=0, elapsed=0.130s
```
