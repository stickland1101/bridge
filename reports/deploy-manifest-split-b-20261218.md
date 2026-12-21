# DEPLOY-MANIFEST-SPLIT-B：drift 比对

- 分支：`feat/deploy-manifest-split-b-20261218`
- Marker：`MANIFEST-SPLIT-B-DONE`
- 基线：`origin/feat/deploy-manifest-split-a-20261218` = `2f8c712`（堆叠在 split-a 上；本路不改 split-a 文件）
- 范围：PLAN §1/§4 系统性 C，独立 manifest drift 比对脚本 + 测试；合批时再接线。

## Gate0

- `hostname` = `6a682423e62f`（不满足 `hcss-ecs-47d5`；12 位 hex 不作为沙箱依据）。
- `/work` 存在；`git config --global --get-regexp insteadOf` 存在 GitHub→broker rewrite，
  credential helper 为 `!cred-git-helper`。
- `/work/bridge` 无 `.git`，按配方用 broker rewrite 克隆到隔离目录
  `/work/bridge-manifest-b-0033`，未触碰共享 `/work/bridge`。
- `df -h /work`：106G 可用（> 20G）。
- 会话目录：`/tmp/lane-manifest-b-0033/`。
- 会话迁移说明：上一轮网关错误迁移后旧隔离目录不存在；中断前仅完成 Gate0/克隆与只读调研，
  未写代码或报告，本轮按磁盘现状重新克隆后继续。

## 改动

- `deploy/manifest_compare.py`（新增，可执行，Python 3 标准库，未改 `deploy/deploy-manifest.py` 等 split-a 文件）：
  - CLI：`manifest_compare.py CURRENT_JSON KNOWN_GOOD_JSON`，输出 JSON diff 摘要。
  - 逐项三态：固定五件套（`bridge_image`/`acp_remote`/`lease_bin`/`local_bin`/`colab_harness`）
    比对 tag/version 与 sha256；配置键按 key 名比对 `source`/`hash`。
  - 缺失/读不到：manifest 文件缺失、不可读、非法 JSON、缺 `components`/组件、
    缺 `config`/`config.keys`、缺字段、值为空/`UNKNOWN`/非法 sha256 均判 `UNKNOWN`，不判 `PASS`。
  - 已知不一致判 `FAIL`：组件版本或 sha256 drift、配置 source/hash drift；
    current 多出 baseline 没有的配置键判 `FAIL`（unexpected key drift）。
  - 退出码：全 PASS=0；含 FAIL=1（FAIL 优先）；否则含 UNKNOWN=2。
  - diff 摘要仅输出白名单非密字段（组件版本/tag、sha256、配置键名/source/hash、release id），
    不输出原始 manifest，凭据值永不输出。
- `deploy/test_manifest_compare.py`（新增，12 个用例）：相同 PASS/exit 0、组件与配置 drift
  FAIL/exit 1、缺组件/UNKNOWN 值/缺文件/非法 JSON/缺配置键/缺 config 节 UNKNOWN/exit 2、
  extra config key drift、FAIL 优先、凭据值不入 stdout/stderr/report。
- `reports/deploy-manifest-split-b-20261218.md`（本报告）。

## FAIL_TO_PASS（实现前失败原文，已脱敏）

先写测试、尚未新增 `deploy/manifest_compare.py` 时运行：

```text
$ python3 -m unittest deploy/test_manifest_compare.py -v
Traceback (most recent call last):
  File "<frozen runpy>", line 203, in _run_module_as_main
  File "<frozen runpy>", line 88, in _run_code
  File "/usr/lib/python3.13/unittest/__main__.py", line 18, in <module>
    main(module=None)
  File "/usr/lib/python3.13/unittest/main.py", line 112, in __init__
    self.parseArgs(argv)
  File "/usr/lib/python3.13/unittest/main.py", line 142, in parseArgs
    self.createTests()
  File "/usr/lib/python3.13/unittest/main.py", line 153, in createTests
    self.test = self.testLoader.loadTestsFromNames(self.testNames,
                ~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~^^^^^^^^^^^^^^^^
                                                   self.module)
                                                   ^^^^^^^^^^^^
  File "/usr/lib/python3.13/unittest/loader.py", line 214, in loadTestsFromNames
    suites = [self.loadTestsFromName(name, module) for name in names]
              ~~~~~~~~~~~~~~~~~~~~~~^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^
  File "/usr/lib/python3.13/unittest/loader.py", line 141, in loadTestsFromName
    module = __import__(module_name)
  File ".../deploy/test_manifest_compare.py", line 16, in <module>
    SPEC.loader.exec_module(MC)
  File "<frozen importlib._bootstrap_external>", line 1023, in exec_module
  File "<frozen importlib._bootstrap_external>", line 1160, in get_code
  File "<frozen importlib._bootstrap_external>", line 1218, in get_data
FileNotFoundError: [Errno 2] No such file or directory: '.../deploy/manifest_compare.py'
EXIT=1
```

对应缺陷形态：没有 drift 比对器，无法区分 identical PASS、故意 drift FAIL、缺失 UNKNOWN；
实现后三类场景分别验收为 0/1/2 退出码且缺失绝不 PASS。

## 修后 PASS 与相关测试

```text
$ python3 -m py_compile deploy/manifest_compare.py deploy/test_manifest_compare.py
EXIT=0

$ python3 -m unittest deploy/test_manifest_compare.py -v
test_component_drift_is_fail_exit_one ... ok
test_config_hash_drift_is_fail_exit_one ... ok
test_credential_values_are_never_emitted ... ok
test_fail_dominates_unknown_exit_one ... ok
test_identical_manifests_are_pass_exit_zero ... ok
test_malformed_manifest_json_is_unknown_exit_two ... ok
test_missing_component_is_unknown_exit_two_not_pass ... ok
test_missing_config_key_in_current_is_unknown_exit_two ... ok
test_missing_config_section_is_unknown_not_pass ... ok
test_missing_manifest_file_is_unknown_exit_two ... ok
test_unexpected_config_key_in_current_is_fail_exit_one ... ok
test_unknown_component_value_is_unknown_exit_two ... ok
----------------------------------------------------------------------
Ran 12 tests in 5.401s
OK
EXIT=0
```

PASS_TO_PASS（split-a 相关测试，未改动其文件）：

```text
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
Ran 10 tests in 12.824s
OK
EXIT=0
```

CLI 联调（用 split-a 生成器产出真实 manifest 后喂给本比对器）：

```text
identical: exit=0 PASS {'PASS': 6, 'FAIL': 0, 'UNKNOWN': 0}
component drift: exit=1 FAIL {'PASS': 5, 'FAIL': 1, 'UNKNOWN': 0}
missing version sidecar: exit=2 UNKNOWN {'PASS': 4, 'FAIL': 0, 'UNKNOWN': 1}
```

## 新问题

无。
