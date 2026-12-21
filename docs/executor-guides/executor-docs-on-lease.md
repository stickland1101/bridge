# 示例：lane 在租约上读取 executor 文档

- 状态：active（2026-12-16）
- 适用任务：任何需要先读执行路径再动手的 bridge lane
- 不适用：需要 Muse 私有任务书全文的场景（本目录不搬运私有内容）

## 1. 目标

在一台新租约上，用仓库内文档或 `bridge docs bundle` 的 staging 输出，确认
执行路径文档可见、内容完整、manifest 与文件一致。

## 2. Gate0（正面核验落点）

```bash
hostname
test -d /work && df -h /work
test -r /work/.executor/state.json
sed -n '1,80p' /work/.executor/state.json
bridge cred doctor -capability-only
```

只有 `/work` 存在、磁盘余量达标、executor 状态可读且凭据面 ready 时才继续。
12 位 hex hostname 本身不是沙箱证明；失败时零写入并上报 blocked。

## 3. 从仓库直接读

```bash
cd /work/<lane>/repo
git rev-parse --abbrev-ref HEAD
ls docs/executor-guides/
sed -n '1,160p' docs/executor-guides/README.md
```

这是最常用的路径：只要 lane 能 clone `bridge`，文档就随仓库可见，不依赖
Muse workspace 或控制面共享目录。

## 4. 生成 staging bundle

新租约还没有 checkout，或 keeper 需要把文档投送到 bootstrap staging 时：

```bash
bridge docs bundle \
  -dir docs/executor-guides \
  -out /tmp/lane-<id>/executor-docs-stage \
  -json > /tmp/lane-<id>/executor-docs-manifest.json
```

验证清单里确实有文档路径：

```bash
python3 - <<'PY'
import json
m = json.load(open('/tmp/lane-<id>/executor-docs-manifest.json'))
paths = [f['logicalPath'] for f in m['files']]
assert 'docs/executor-guides/README.md' in paths, paths
print(m['hash'], len(paths))
PY
```

租约侧可读证据：

```bash
cat /tmp/lane-<id>/executor-docs-stage/docs/executor-guides/README.md
cat /tmp/lane-<id>/executor-docs-stage/manifest.json
```

`-out` 会在复制时重新核对每个文件的 sha256；源文件在扫描后变化会直接失败，
因此“manifest 有路径”与“租约读到的内容”不会静默漂移。

## 5. 验收

| 项 | 命令 | 期望 |
| --- | --- | --- |
| manifest 含路径 | 上面的 Python 断言 | 退出 0，列出 README |
| 文件可读 | `cat .../README.md` | 非空，标题为 Executor 执行路径指南 |
| 清单自校验 | `bridge docs bundle ... -json` | `hash` 为 64 位 hex |
| 源文件漂移 | 修改源后再执行 `-out` | 非零退出，不写过期 bundle |

## 6. 失败与交接

- `bridge docs bundle` 失败：先检查 `-dir` 是否在当前仓库、是否有 `.md` 文件，
  再上报 blocked；不要手工伪造 manifest。
- keeper 要把本目录纳入 bootstrap staging 时，按
  `docs/executor-guides/README.md` 的“Keeper 侧接入”执行；本仓库不改
  colab-lab 的 staging 代码。
