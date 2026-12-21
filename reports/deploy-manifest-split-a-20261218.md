# DEPLOY-MANIFEST-SPLIT-A：部署 manifest 生成器骨架

- 分支：`feat/deploy-manifest-split-a-20261218`
- Marker：`DEPLOY-MANIFEST-SPLIT-A-DONE`
- 基线：`main` = `4c29f40`
- 范围：PLAN §1 拆小路 A，仅 manifest 生成脚本骨架 + 测试；未做部署编排/回滚执行（B/C）。

## Gate0

- `hostname` = `6a682423e62f`（12 位 hex 不作为通过依据）。
- `/work` 存在；工作区映射显示 control_host=`hcss-ecs-47d5`，当前为 executor 侧 `/work/bridge`，非控制面。
- `df -h /work`：107G 可用（> 20G）。
- 隔离 clone：`/tmp/lane-7817-deploy-manifest-split-a/repo`，会话 `TMPDIR` 指向该 lane 的 `tmp/`。

## 改动

- `deploy/deploy-manifest.py`（新增，可执行，Python 3 标准库）：
  - 采集五件套版本/sha256，字段沿用 version=1 manifest 形状：
    `bridge_image`（tag）、`acp_remote`（version）、`lease_bin`（version）、
    `local_bin`（version）、`colab_harness`（tag）。
  - 支持 `--observe-dir` 观测夹具（与既有 schema 测试夹具同名文件/`.version`），
    也支持本机默认采集：docker image inspect、codeg `acp-binaries/pi-remote/<ver>/linux-x86_64/acp-remote`、
    租约卷路径、`~/.local/bin/bridge`、colab harness；缺失/不可读/无版本时写 `UNKNOWN`。
  - 配置只输出键名清单（`name`/`source`/`hash`），不输出凭据值；支持
    `--config-env-file`（按 `KEY=` 提取键名，hash 为文件内容 sha256）与 `--config-key`
    （`env:NAME` 值 hash；缺失值 hash=UNKNOWN）。
  - `known_good` 字段：默认 `null`，`--known-good ID` 写指针；`rollback` 默认 `{}`。
  - 输出 JSON：`--out FILE` 原子写或 stdout；缺件时仍生成 manifest，值标 `UNKNOWN`
    且 `overall_status()` 为 `UNKNOWN`，不会误报 `PASS`。
- `deploy/test_deploy_manifest.py`（新增，10 个用例）：缺件 UNKNOWN、全缺、缺 `.version`、
  五件齐全版本/sha、凭据值不入 JSON/stdout/stderr、配置源缺失 UNKNOWN、
  known_good 默认/显式、本机 local_bin/acp_remote 采集、租约卷目录确定性 hash、stdout JSON。
- `reports/deploy-manifest-split-a-20261218.md`（本报告）。

## FAIL_TO_PASS（修前失败原文，已脱敏）

在尚未新增 `deploy/deploy-manifest.py` 时运行：

```text
$ python3 -m unittest deploy/test_deploy_manifest.py
Traceback (most recent call last):
  File "<frozen runpy>", line 203, in _run_module_as_main
    return _run_code(code, main_globals, None, run_globals)
  ...
  File ".../deploy/test_deploy_manifest.py", line 16, in <module>
    SPEC.loader.exec_module(DM)
  ...
FileNotFoundError: [Errno 2] No such file or directory: '.../deploy/deploy-manifest.py'
EXIT=1
```

对应缺陷形态：缺件场景旧形态没有 manifest 生成脚本/没有生成 manifest，无法区分
UNKNOWN 与齐全；修复后缺件仍生成 manifest 且全部缺失项标 `UNKNOWN`，不误报齐全。

## 修后 PASS 与相关测试

```text
$ python3 -m py_compile deploy/deploy-manifest.py deploy/test_deploy_manifest.py
EXIT=0

$ python3 -m unittest deploy/test_deploy_manifest.py -v
test_all_five_components_present_collect_version_and_sha ... ok
test_all_missing_emits_manifest_with_unknowns ... ok
test_cli_stdout_json_without_out_file ... ok
test_config_keys_only_never_emit_secret_values ... ok
test_known_good_defaults_to_null ... ok
test_lease_volume_directory_hashes_deterministically ... ok
test_live_collect_local_bin_and_acp_remote ... ok
test_missing_components_are_unknown_not_pass ... ok
test_present_artifact_missing_version_is_unknown ... ok
test_unknown_config_source_hash_is_unknown_not_pass ... ok
----------------------------------------------------------------------
Ran 10 tests in 0.535s

OK
EXIT=0
```

## 新问题

- 跨分支契约观察（不阻塞本分支）：并行分支 `origin/feat/deploy-manifest-schema-20261217`
  的 `internal/deploymanifest/manifest.go` 要求 `sha256` 为 64 位 hex 且 tag/version 非空，
  而拆小路 A 按任务要求对缺件输出 `UNKNOWN`（`deploy/deploy-manifest.py`）。
  现象/证据：该分支 `validateComponent` 用 `sha256Re` 拒绝 `UNKNOWN`；
  影响：后续合流 schema/precheck/编排（B/C）时需明确“不完整 manifest 允许 UNKNOWN
  并可被 precheck 判 UNKNOWN”，否则缺件 manifest 会被 validate 直接拒绝。
