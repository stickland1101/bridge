# Path selfcheck timer wiring + 三仓 scope403 取证（2026-12-18）

- 分支：`fix/path-selfcheck-timer-20261218`（基于 `fix/path-selfcheck-probe-v2-20261218@0977211`）
- 隔离 clone：`/work/bridge-lane-selfcheck-timer-20261218-c1ed`
- marker：`PATH-SELFCHECK-TIMER-DONE`
- 范围：PLAN 行 96 系统性 G 后续；只做 (1) 三仓 403 根因取证（同族不重复修）、(2) timer/service 一键安装+回滚与安装验收脚本、(3) 续新分支交付。**未在本路真装生产 timer**。

## Gate0

- 主机名 `285ef896a879`（12 位 hex；非 `hcss-ecs-47d5`，不单独作为沙箱证明）。
- `/work` 为 git 仓 `bridge`（以及 `newapi` / `colab-lab` / `one-agent`），`df -h /work` 总 108G、可用 >100G（>20G 门槛）。
- `/work/bridge` origin 经 broker rewrite 指向 `code.stickland.top`；未在共享 checkout 写入。
- 从远端 `fix/path-selfcheck-probe-v2-20261218@0977211` 隔离 clone 后 `git switch -c fix/path-selfcheck-timer-20261218`。
- 会话专属临时目录：`/tmp/lane-selfcheck-timer-20261218`。

## 一、三仓 scope403 根因（只取证，不重复修）

**结论**：不是 broker 不可达、不是 rewrite/helper 配置错误；当前执行器 capability 的 exact repo 绑定只有 `stickland1101/bridge.git`，因此 broker 对另外三仓按 exact-repo 授权 fail-closed 返回 `403 repo-not-allowed`。与既有 `reports/cred-multirepo-v3-0433.md` 第 46-49 行记录的线上四仓回测现象同族；本路不改 `internal/credbroker` / `cmd/acp-remote` / 调度代码，需主会话补发三仓 exact-repo capability/lease 与逐仓 token 映射后复测。

证据 1：`GET https://code.stickland.top/v1/cred/v1/capability/self`（只保留脱敏字段）

```json
{
  "http_status": 200,
  "body": {
    "backend": "pi-remote",
    "kind": "git",
    "repo": "stickland1101/bridge.git",
    "grants": [
      {
        "entry": "git/github",
        "grant_type": "merge",
        "merge_ref": "refs/heads/beta",
        "ops": ["fetch", "push"],
        "ref_allow": ["refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/beta", "refs/heads/crawl/*"],
        "ref_deny": null
      }
    ],
    "merge_refs": ["refs/heads/beta"],
    "status": "active",
    "expires_at": "2026-12-18T14:29:09Z",
    "max_expires_at": "2026-12-18T19:44:09Z"
  }
}
```

无明文 token/密钥；输出中 token 只保留长度（见下 probe `spawn_evidence.evidence.lengths`）。

证据 2：对三仓走 broker git 路径，broker 拒绝原文（脱敏）

```json
[
  {
    "repo": "colab-lab.git",
    "http_status": 403,
    "body": "{\"code\":\"repo-not-allowed\",\"entry\":\"git/github\",\"hint\":\"capability is bound to a different repository\",\"op\":\"fetch\",\"scope\":\"stickland1101/colab-lab.git\"}\n"
  },
  {
    "repo": "one-agent.git",
    "http_status": 403,
    "body": "{\"code\":\"repo-not-allowed\",\"entry\":\"git/github\",\"hint\":\"capability is bound to a different repository\",\"op\":\"fetch\",\"scope\":\"stickland1101/one-agent.git\"}\n"
  },
  {
    "repo": "newapi.git",
    "http_status": 403,
    "body": "{\"code\":\"repo-not-allowed\",\"entry\":\"git/github\",\"hint\":\"capability is bound to a different repository\",\"op\":\"fetch\",\"scope\":\"stickland1101/newapi.git\"}\n"
  }
]
```

证据 3：probe 真跑四仓输出中，`ls_remote` 对三仓记录 `git ls-remote rc=128: HTTP 403 (repo scope not granted to this capability)`，`scope_not_granted: true`，判定 `UNKNOWN`（非 PASS、非 FAIL），`bridge` 正常 PASS。逐仓证据见下方验收输出。

## 二、本轮交付

1. `deploy/path-selfcheck-timer.sh`（可执行，一键安装/回滚/状态）
   - `install`：校验 repo 内 `deploy/path-selfcheck.py` 与 service/timer；把 service 模板里的 `%h/bridge/deploy/path-selfcheck.py` 渲染为当前 checkout 实际路径（默认脚本父仓库，可 `--repo-root`）；先跑 `systemd-analyze verify` 验证渲染后的 staged units；备份已有 unit；缺失 env 时生成 0600 无密钥注释模板 `/etc/bridge/path-selfcheck.env`（已有 env **绝不覆盖**）；`systemctl daemon-reload` + `enable --now bridge-path-selfcheck.timer`，并核查 `is-enabled`/`is-active`，失败自动回滚。
   - `rollback`：`disable --now` timer、`stop` service、恢复安装前 unit 备份（若原不存在则删除）、清理 `timers.target.wants` 链接、`daemon-reload`；仅当 env 文件是本脚本创建且仍与模板逐字节一致时删除，否则保留用户内容。
   - 支持 `--scope system|user`（user scope 自动加 `systemctl --user`）、`--unit-dir` / `--env-file` / `--state-dir`、`--dry-run`；测试可用 `--destdir` + `SYSTEMCTL=...`。不读取/不打印任何 secret 值。
   - manifest 与备份默认位于 `/var/lib/bridge/path-selfcheck-timer`（user scope 为 `~/.local/state/bridge/path-selfcheck-timer`）。

2. `deploy/path-selfcheck-timer-accept.sh`（可执行，安装验收）
   - `--sandbox`（默认）：`systemd-analyze verify` repo units；在临时 `--destdir` 内用 fake `systemctl` 完整演练 clean install → 校验渲染 ExecStart/0600 env/systemctl 调用 → rollback 清理；再演练已有 unit/env 的备份保留与恢复。不触碰 `/etc/systemd/system`、`/etc/bridge` 或真实 `systemctl`。
   - `--installed`：只读验收真实已安装 unit/env 权限、`systemd-analyze verify` 已安装 units、timer `is-enabled`/`is-active`。
   - `--live-probe`（可配 `--expect-probe-pass`）：真跑一次 `deploy/path-selfcheck.py` 并打印脱敏 JSON，FAIL(rc=1) 判失败；当前 scope 未齐时 rc=2 UNKNOWN 仅作为非 PASS 观察。

3. `deploy/systemd/bridge-path-selfcheck.service`：仅补安装/回滚/验收注释，不改变执行参数。
4. `deploy/test_path_selfcheck.py`：新增 `test_timer_installer_and_acceptance_delivered`（脚本存在/可执行/语法/help/install dry-run + sandbox 验收通过）。

主会话使用（真装/回滚由主会话执行）：

```bash
# 安装（system scope 需要 root）
sudo bash deploy/path-selfcheck-timer.sh install
# 按 /etc/bridge/path-selfcheck.env 内注释补 7 个 BRIDGE_CRED_* 及可选
# GIT_CONFIG_GLOBAL / HOME / notify hooks 后重启 timer（或直接等下次触发）
sudo systemctl restart bridge-path-selfcheck.timer
# 安装验收（只读）
bash deploy/path-selfcheck-timer-accept.sh --installed
# 四仓 scope 补齐后加 --live-probe --expect-probe-pass
bash deploy/path-selfcheck-timer-accept.sh --installed --live-probe --expect-probe-pass
# 回滚
sudo bash deploy/path-selfcheck-timer.sh rollback
```

## 三、验收与冒烟

### 1. probe 真跑四仓（脱敏输出原文）

命令：

```bash
./deploy/path-selfcheck-timer-accept.sh --sandbox --live-probe
```

包装脚本内实际执行 `python3 deploy/path-selfcheck.py --timeout 20`，退出码 `probe_rc=2`（UNKNOWN，非 FAIL），包装验收 `accept_verdict=PASS`、rc=0。脱敏原文：

```json
{
  "checks": {
    "cred_helper": {
      "detail": "credential.helper configured and executable: !cred-git-helper",
      "evidence": {
        "configured_helpers": 1,
        "gitconfig": "/tmp/.gitconfig",
        "resolved": ["/usr/local/bin/cred-git-helper"]
      },
      "status": "PASS"
    },
    "git_rewrite": {
      "detail": "url.<broker>.insteadOf -> https://github.com/ present in gitconfig",
      "evidence": {
        "expected_broker_prefix": "https://code.stickland.top/v1/cred/v1/git/git/github/",
        "gitconfig": "/tmp/.gitconfig",
        "github_http_rewrites": 1,
        "rewrite_bases": ["https://code.stickland.top/v1/cred/v1/git/git/github/"]
      },
      "status": "PASS"
    },
    "lane_notify": {
      "detail": "lane_notify availability not inspectable by standalone shell probe (MCP tool registry is session-scoped); pass --lane-notify-cmd or PATH_SELFCHECK_LANE_NOTIFY_CMD to check. UNKNOWN != PASS",
      "evidence": {"probe_configured": false},
      "status": "UNKNOWN"
    },
    "ls_remote": {
      "detail": "4 repos: bridge=PASS refs=264; colab-lab=UNKNOWN scope/http=403; one-agent=UNKNOWN scope/http=403; newapi=UNKNOWN scope/http=403",
      "evidence": {
        "fail_count": 0,
        "pass_count": 1,
        "repo_count": 4,
        "repos": [
          {"detail": "git ls-remote --heads read 264 refs (read-only)", "rc": 0, "ref_count": 264, "repo": "https://github.com/stickland1101/bridge.git", "sample_ref": "refs/heads/beta", "status": "PASS"},
          {"detail": "git ls-remote rc=128: HTTP 403 (repo scope not granted to this capability)", "http_status": 403, "rc": 128, "repo": "https://github.com/stickland1101/colab-lab.git", "scope_not_granted": true, "status": "UNKNOWN"},
          {"detail": "git ls-remote rc=128: HTTP 403 (repo scope not granted to this capability)", "http_status": 403, "rc": 128, "repo": "https://github.com/stickland1101/one-agent.git", "scope_not_granted": true, "status": "UNKNOWN"},
          {"detail": "git ls-remote rc=128: HTTP 403 (repo scope not granted to this capability)", "http_status": 403, "rc": 128, "repo": "https://github.com/stickland1101/newapi.git", "scope_not_granted": true, "status": "UNKNOWN"}
        ],
        "unknown_count": 3
      },
      "status": "UNKNOWN"
    },
    "spawn_evidence": {
      "detail": "external dispatch ledger missing (/tmp/.local/state/bridge/dispatches.jsonl); env alone is not spawn evidence",
      "evidence": {
        "dispatch": {"ledger": "/tmp/.local/state/bridge/dispatches.jsonl", "ledger_exists": false, "reason": "ledger_missing"},
        "keys_present": 7,
        "keys_required": 7,
        "lengths": {
          "BRIDGE_CRED_EXPIRES": 20,
          "BRIDGE_CRED_ID": 12,
          "BRIDGE_CRED_LANE": 8,
          "BRIDGE_CRED_LEASE": 24,
          "BRIDGE_CRED_MAX_EXPIRES": 20,
          "BRIDGE_CRED_TOKEN": 47,
          "BRIDGE_CRED_URL": 34
        },
        "max_remaining_s": 21969,
        "missing_names": [],
        "remaining_s": 3069,
        "token_len": 47
      },
      "status": "UNKNOWN"
    },
    "transcript_growth": {
      "detail": "transcript root absent (/tmp/.local/share/codeg/acp-transcripts); growth not observable",
      "evidence": {"root": "/tmp/.local/share/codeg/acp-transcripts", "state": "/tmp/.local/state/bridge/path-selfcheck-transcript.json"},
      "status": "UNKNOWN"
    }
  },
  "classification": "unknown",
  "classification_detail": "git path unknown: spawn_evidence,ls_remote",
  "gitconfig": "/tmp/.gitconfig",
  "host": "285ef896a879",
  "model_503": false,
  "overall": "UNKNOWN",
  "path_classification": "unknown",
  "repo": "4 repos",
  "repos": [
    "https://github.com/stickland1101/bridge.git",
    "https://github.com/stickland1101/colab-lab.git",
    "https://github.com/stickland1101/one-agent.git",
    "https://github.com/stickland1101/newapi.git"
  ],
  "schema": "path-selfcheck/v2",
  "timestamp": "2026-12-18T13:38:04Z"
}
```

### 2. timer unit `systemd-analyze verify` 冒烟

- 模块：`deploy/systemd/bridge-path-selfcheck.service` + `deploy/systemd/bridge-path-selfcheck.timer`
- 命令：`systemd-analyze verify deploy/systemd/bridge-path-selfcheck.service deploy/systemd/bridge-path-selfcheck.timer`
- 结果：rc=0，stdout 0 字节、stderr 0 字节（无警告）。

### 3. 安装/回滚 sandbox 验收

命令：`./deploy/path-selfcheck-timer-accept.sh --sandbox`
结果：rc=0，8 项全 PASS（`accept_verdict=PASS`）：

```json
{"accept":"unit-verify","result":"PASS","detail":"systemd-analyze verify rc=0, no warnings (service+timer)"}
{"accept":"sandbox-install-files","result":"PASS","detail":"rendered service path + timer fields installed under temp destdir"}
{"accept":"sandbox-env-template","result":"PASS","detail":"0600 env template created"}
{"accept":"sandbox-install-systemctl","result":"PASS","detail":"daemon-reload and enable --now timer invoked"}
{"accept":"sandbox-rollback-clean","result":"PASS","detail":"units and unchanged env template removed"}
{"accept":"sandbox-rollback-systemctl","result":"PASS","detail":"disable --now and stop invoked"}
{"accept":"sandbox-preserve-existing","result":"PASS","detail":"existing unit backed up; existing env not overwritten"}
{"accept":"sandbox-restore-existing","result":"PASS","detail":"previous unit restored and existing env kept"}
{"accept_verdict":"PASS","pass":8,"fail":0,"mode":"sandbox"}
```

另外手工演练 user scope install+rollback（临时 destdir + fake systemctl）：install rc=0、rollback rc=0，日志含 `--user daemon-reload`、`--user enable --now ...`、`--user disable --now ...`、`--user stop ...`。

### 4. 单元测试

命令：`python3 deploy/test_path_selfcheck.py`
结果：rc=0，`Ran 20 tests ... OK`（含新增 installer/acceptance 测试；测试中 `SYSTEMD_ANALYZE=/bin/true` 避免依赖宿主机 systemd，本报告第 2 节另用真实 `systemd-analyze verify` 冒烟）。

## 四、新问题

无新增阻塞问题。备注：仓内未定位到 PLAN 行 96/行 11 原文文件，本路按任务正文与 `reports/cred-multirepo-v3-0433.md` 同族记录取证；三仓 403 属已知 capability exact-repo 绑定/待主会话补发范围，不计本轮新问题。

## 五、边界

- 未真装生产 timer / 未启用生产 service；仅 sandbox 临时目录演练，主会话按上文命令安装与验收。
- 未改 broker / capability / dispatcher 代码，不重复修三仓 403；仅取证。
- 未改共享 `/work/bridge` checkout；会话在隔离 clone 与 `/tmp/lane-selfcheck-timer-20261218` 内完成。
- 仅推自己的 `fix/path-selfcheck-timer-20261218` 分支，禁直推 `main`/`beta`；未输出 token/密钥明文。
