# Prized canonical sync — prized 注册入口

任务：bridge 仓库 canonical 同步 prized 注册入口（分支-only，不写 main；合入由监督串行队列执行，本 lane 禁止向 main 推送/合并）。
完成标记：PRIZED-CANONICAL-SYNC-DONE

## 实际落点
- executor hostname：5608afaded70
- 派发执行端：pi-remote（本执行端）
- 初始 pwd：/work/bridge
- 克隆目录绝对路径：/tmp/bridge-prized-canonical-sync-20261206
- 克隆 pwd：/tmp/bridge-prized-canonical-sync-20261206
- 显式远端：https://github.com/stickland1101/bridge.git（未从租约文件推断远端）

## Gate0
- `mkdir -p ~/.config/git`：已执行。
- `cp /work/credstage/.config/git/credentials ~/.config/git/credentials`：rc=1，`cannot stat '/work/credstage/.config/git/credentials': No such file or directory`；`/work/credstage/.config/git/` 不存在（ls rc=2）。
- 既有凭据可达：`~/.config/git/credentials` 预先存在（397 bytes），`chmod 600 ~/.config/git/credentials` rc=0，权限 `-rw-------`。报告不写入任何凭据内容。
- `git ls-remote https://github.com/stickland1101/bridge.git`：rc=0；`refs/heads/main` = 067535629177905b5d0bd825dbadff720d260dc2。

## 分支骨架
- 分支名：ops/prized-canonical-sync-20261206（基于 origin/main 067535629177905b5d0bd825dbadff720d260dc2 创建）
- 克隆 rc=0，checkout -b rc=0。
- 骨架提交 SHA：07338e6dfdec29656f01d01f3f0d3a9eac45e649
- 骨架 push rc=0；`git ls-remote https://github.com/stickland1101/bridge.git refs/heads/ops/prized-canonical-sync-20261206` = 07338e6dfdec29656f01d01f3f0d3a9eac45e649，与本地 HEAD 一致（ls-remote rc=0）。

## 功能改动摘要
只加 location 与校验串；未整文件覆盖，未改 listen 段，未改原 register 块。

### 1) deploy/watchdog/canonical/code.stickland.top
每个既有 `location = /v1/tunnel/register` 块闭合 `}` 后插入原文：
```
    # prized: prized 注册入口（onboard 生成，proxy_pass 重写到 relay 默认路径）
    location = /v1/tunnel/register-prized {
        proxy_pass http://127.0.0.1:18883/v1/tunnel/register;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        proxy_buffering off;
    }
```

### 2) deploy/watchdog/config-guard.sh（校验 2）
原文：
```
   || ! "$GREP_BIN" -q '/v1/tunnel/register' "$NGINX_CONF"; then
```
改为同型追加子句，保持原 shell 结构/引号/变量：
```
   || ! "$GREP_BIN" -q '/v1/tunnel/register' "$NGINX_CONF" \
   || ! "$GREP_BIN" -q '/v1/tunnel/register-prized' "$NGINX_CONF"; then
```
`bash -n deploy/watchdog/config-guard.sh` rc=0。

## grep -c 自检与计数口径解释
- 改前：`grep -c register-kaggle deploy/watchdog/canonical/code.stickland.top` = 0；`grep -rn register-kaggle deploy/` 无命中；`grep -c register-prized ...code.stickland.top` = 0；既有 `location = /v1/tunnel/register {` 计数 = 2（80 与 443 两 server 块）。
- 改后 canonical：`grep -c register-prized` = 2；`grep -c register-kaggle` = 0；`grep -c 'location = /v1/tunnel/register {'` = 2。
- 口径解释：origin/main 上不存在 register-kaggle location 块（与任务模板假设不同），故 prized 计数与 register-kaggle 计数（0）必然不相等；同型既有块为两处 `/v1/tunnel/register`（80+443，见 internal/executor/onboard.go CanonicalSyncChecklist「80 与 443 入口都要」），逐块在其后插入后 prized=2 与既有 register 块数=2 相等。若按字面 kaggle=0 则应插入 0 处，与「prized 入口 + guard register-prized ≥1」要求冲突，故采用同型块口径并在此说明。
- 改后 guard：`grep -c register-prized deploy/watchdog/config-guard.sh` = 1（≥1）。

## git diff --stat（相对 origin/main）
```
 deploy/watchdog/canonical/code.stickland.top | 22 +++++++
 deploy/watchdog/config-guard.sh              |  3 +-
 reports/prized-canonical-sync-20261206.md    | 85 ++++++++++++++++++++++++++++
 3 files changed, 109 insertions(+), 1 deletion(-)
```
仅含上述两文件 + reports/prized-canonical-sync-20261206.md；diff 无 listen 段改动行、无其他文件。

## 提交与远端核对
- 骨架 SHA：07338e6dfdec29656f01d01f3f0d3a9eac45e649
- 本报告首次完整版提交 SHA：6ab4fb55b714ef62e29659a967fe249e1d039e72（推送后 ls-remote rc=0，与本地 HEAD 一致）
- 最终分支头 SHA：本补充确认提交所在的头；首次完整版头 6ab4fb55b714ef62e29659a967fe249e1d039e72 已核对一致，本补充提交推送后以最终 ls-remote 为准（最终 SHA 见最终返回）
- ls-remote 核对命令：`git ls-remote https://github.com/stickland1101/bridge.git refs/heads/ops/prized-canonical-sync-20261206`
- ls-remote 核对输出（骨架）：07338e6dfdec29656f01d01f3f0d3a9eac45e649	refs/heads/ops/prized-canonical-sync-20261206
- 禁止合并到 main，禁止推送 main：本 lane 未执行任何 main 推送/合并。

## 补充确认（首次完整版推送后）
- 首次完整版提交 SHA：6ab4fb55b714ef62e29659a967fe249e1d039e72
- 推送后 ls-remote 输出：6ab4fb55b714ef62e29659a967fe249e1d039e72	refs/heads/ops/prized-canonical-sync-20261206（rc=0，与本地 HEAD 一致）
- 本补充提交推送后将再次执行同一 ls-remote 核对，远端头 == 本地 HEAD，以最终 ls-remote 为准。

PRIZED-CANONICAL-SYNC-DONE
