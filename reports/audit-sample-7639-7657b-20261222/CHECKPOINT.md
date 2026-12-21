# 独立抽核 checkpoint — 样本 7639 / 7640 / 7643 / 7647 / 7649 / 7654 / 7655 / 7657

- 分支：`fix/audit-sample-7639-7657b-20261222`
- 基线：`main` / `origin/main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- 目标 marker：`AUDIT-SAMPLE-7639-7657B-DONE`
- 状态：IN_PROGRESS（只推本支；未合并 beta/main；未部署；背压/canary UNKNOWN）
- 时间：2026-12-21 17:05 UTC（checkpoint 1 早推）

## Gate0（已实际执行）

- 主机名 `ba6b8d04279a` ≠ 控制面 `hcss-ecs-47d5`；12 位 hex 不单独当沙箱证明。
- `/work` 存在且 `/work/bridge` 为 git 仓；`bridge`/`okx`/`newapi`/`colab-lab`/`one-agent` 均为 git 仓。
- bridge origin 经 `insteadOf` 指向 broker `code.stickland.top`；GitHub/CNB→broker rewrite 4 条存在。
- `df -h /work`：108G 总量，106G 可用。
- 跨仓访问：默认 shell 对 okx/newapi 403；仅在子 shell 加载 `/tmp/.colab-lab/cred-broker/lane-<repo>.env`（不打印/不抄写值）后 ls-remote/fetch 成功。

## 抽核范围（8 路）

|#|lane|仓|远端头|基线|
|---|---|---|---|---|
|7639|validate-ck|okx|`fix/okx-validate-ck-20261221` @ `dfa7faa`|okx `8a00167`|
|7640|audit-7621-7632|bridge|`fix/audit-sample-7621-7632-20261221` @ `35aa0c0`|bridge `6e16c99`|
|7643|complete139|okx|`fix/okx-complete139-20261221` @ `7c162d4`|okx `8a00167`|
|7647|audit-7613-7637|bridge|`fix/audit-sample-7613-7637-20261221` @ `69936f3`|bridge `6e16c99`|
|7649|complete140|okx|`fix/okx-complete140-20261221` @ `524dd30`|okx `8a00167`|
|7654|crawl36|okx|`fix/okx-crawl36-20261221` @ `6326558`|okx `8a00167` / crawl35 `6aeb12e`|
|7655|audit-7638-7641|bridge|`fix/audit-sample-7638-7641-20261221` @ `51731fe`|bridge `6e16c99`|
|7657|merge-newapi-next3|newapi|`fix/merge-newapi-next3-20261222` @ `55afc23`|newapi `1df6165`（beta 已 FF `be666b5`）|

## 初步核查

- bridge 三路：ls-remote 头一致、unique=3/2/2、祖先 rc=0、marker 存在、diff 全在 reports/。
- okx 四路：ls-remote 头一致、unique 26/3/2/5、diff 真解；7639 marker 在根、7643/7649 marker 文件存在；**7654 整树无独立 `OKX-CRAWL36-DONE` 文件，且 verify.log 记的是旧头 `beee1e3`/unique=4，最终远端为 `6326558`/unique=5**。
- newapi 7657：远端头 `55afc23` 对基线 `1df6165` unique=6；beta 实测 `be666b5`（FF 自 `1df6165`）、gap90 已入 beta；报告内 marker 存在；报告自报缺独立 PLAN 文件。

## 新问题 / 债务（滚动）

- 7654：缺独立 marker 文件 + verify.log 自核头/计数陈旧（疑似退回项，待终判）。
- 7639：欠账写入 `TODO.md` 而非独立 `PLAN.md`（待终判）。
- 7643：结算命令含 `...` 省略且 `smoke.py` 未入仓（待终判）。
- 7657：报告自报缺独立 PLAN 文件（欠账）。

## 交付

- 仅 push `fix/audit-sample-7639-7657b-20261222`；最终报告含 marker `AUDIT-SAMPLE-7639-7657B-DONE`、逐路结论、新问题节、全流程节。
