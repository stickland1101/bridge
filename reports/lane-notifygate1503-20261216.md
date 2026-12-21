# lane_notify done 门 + 幂等补写（lane-notifygate1503）

分支：`fix/lane-notify-done-gate-20261216`　基线：`origin/beta` @ `6e16ead`（派发时 `a7e1e60`，开工时 `ls-remote` 复核已前进，以现场为准）

LANE-NOTIFY-DONE-GATE-DONE

## 背景

`lane_notify kind=done` 本应在「分支已推 origin + marker」后才写，但多路结算
（laneqmvp / relaydrop / brokeranc 等）`turn_end` 后均已推分支却无 done inbox
事件，keeper 只能靠转录 + `ls-remote` 对账。

## 审计结论（beta 实现）

写入端 `deploy/codeg-mcp-workspace.py:lane_notify()` 只校验 `kind/lane_id/
external_id/seq`，对 `done` 的 `branch/commit/marker` **零校验**——空字段 done
照样落盘。读者 `deploy/lane_inbox.py:classify()` 只判 `branch/commit` 非空，
不查 `marker`、不查 commit 格式。且补写无按 commit 的去重键：无 seq 重发
done 会新增文件，结算侧想幂等补写只能自律带 seq/external_id（而 turn_end 时
这两者恰恰最可能不可靠）。

## 改动

1. **写时拒写（writer）** `deploy/codeg-mcp-workspace.py`
   - 新增 `validate_done_fields(branch, commit, marker)`：`branch`/`marker`
     非空（branch 无空白/控制字符、不以 `-` 开头）；`commit` 必须形似已推
     head——7–40 位 hex（大小写不敏感，落盘归一为小写）。**只做格式校验，
     不做网络 ls-remote**，不阻塞写入。
   - `kind=done` 且校验不过 ⇒ 写盘前直接拒写（`isError`），错误文本点名
     缺/坏字段，并给出补写调用形；一字不落（含不建 lane 目录）。
   - 工具描述/schema 同步注明 done 门。
2. **幂等补写去重（writer）**：锁内扫描既有事件，同 lane 已有同 `commit`
   的 `done`（大小写不敏感、与 external_id/seq 无关）⇒ 复用该文件原地
   覆盖，返回 `dedup=true` + `dedup_reason="same lane+commit done already
   recorded"`，不新增文件、不占限流配额。不同 commit 仍是新 done。
3. **读时同口径降级（reader）** `deploy/lane_inbox.py`
   - 新增同口径 `validate_done_fields()`（与 writer 逐字同规则）；
     `classify()` 对存量/手工 done 文件缺 `branch`/`commit`/`marker` 或
     commit 格式不对 ⇒ `unknown`，`reason` 点名坏字段。tasks.jsonl 的
     `blocked` 降级不变。
4. **结算侧补写接口** `deploy/lane_inbox.py --backfill-done`
   - 工具不可用（turn_end）时控制面直写：同一套校验、命名、锁、原子写与
     同 lane 同 commit 去重（重复补写返回原 seq/path、`dedup=true`）。
   - 例：`python3 deploy/lane_inbox.py --backfill-done --lane <id>
     --done-branch <已推分支> --done-commit <已推 head sha>
     --done-marker <marker> [--summary/--external-id/--trace]`
     （`--commit` 已被 keeper 游标占用，故补写参数带 `done-` 前缀。）
     成功 exit 0 JSON；缺字段/坏 commit ⇒ `{"ok":false,"error":"done
     requires ..."}`、exit 2、一字不落。
   - 亦可直接重调 `lane_notify(kind=done, ...)`（见下「补写路径」）。
5. **文档** `docs/lane-notify-inbox.md`：§3 去重键加 `(lane, done, commit)`，
   §5 写时/读时门，新增 §5.1 结算侧补写路径（两条路径 + keeper 仍须
   `ls-remote` 核 head 的提醒）。

### 给结算侧的补写路径（摘要，详见 docs §5.1）

```text
# 路径 A（首选）：lane_notify(kind="done", lane_id=..., branch="<已推分支>",
#   commit="<ls-remote 核到的 head sha>", marker="...", summary="...",
#   external_id="<可选>", trace="<可选>")   # seq 可省略，同 lane 同 commit 自动去重
# 路径 B（工具不可用）：python3 deploy/lane_inbox.py --backfill-done --lane ...
# 两条路重复执行均幂等；分支未推前不要补写（格式门拦不住「形似未推」的 sha）。
```

## 测试

`python3 deploy/test_lane_notify_inbox.py` —— **19 tests OK**，新增覆盖：

- `test_done_missing_fields_rejected_no_write`：缺 branch / 缺 marker /
  缺 commit / commit 太短 / 非 hex / 41 位超长等逐项拒写、可读错误点名字段、
  无文件落盘；非 done（start）不受此门影响。
- `test_done_valid_full_sha_lands_and_classifies_done`：合法 40 位 sha
  done 落盘，读者判 `done`，payload 字段齐。
- `test_done_same_lane_same_commit_deduped`：无 seq、换 external_id 重发
  同 commit ⇒ `dedup=true` 同 seq 单文件；大写 sha 同一 commit；不同
  commit 为新 done。
- `test_backfill_done_interface_idempotent_and_validated`：`write_done`
  缺字段抛可读 `ValueError` 且不建目录；合法补写落盘判 done；重复补写
  `dedup`；CLI 坏 commit exit 2 无新增。
- `test_reader_downgrades_legacy_done_bad_marker_or_commit`：存量文件缺
  marker / 坏 commit ⇒ `unknown` 且 reason 点名字段。

同时修正两处旧用例与新门冲突：限流用例改用合法 done 字段（否则会先撞
done 门）；篡改用例改为断言 writer 拒写 + 手工存量文件被读者降级。

相关回归（均通过）：

- `python3 deploy/test_codeg_mcp_workspace_socket.py`（28 tests OK）
- `python3 deploy/test_mcp_relay_override_persist.py`（17 tests OK，
  含 repo 聚合器含 lane_notify 的静态校验）
- `go test ./cmd/acp-remote/ -run 'LaneNotify|RewriteSessionLoad|RunTakeover' -count=1`（OK；本次未改 Go，仅确认 lane_notify 提供方相关测试无回归）
- CLI 冒烟：临时 inbox 下 backfill 首写 `dedup=false`、重写（大写 sha）
  `dedup=true` 同文件、坏 commit exit 2，扫描判 `done`。

## 复核补充（第二会话，2026-12-16T07:29Z）

本 lane 存在同任务重复派发：另一 pi 会话（07:23:42 启动）与本会话
（07:24:07 启动）被分配同一 `lane_id`、同一隔离目录
`/tmp/lane-lane-notifygate1503/repo`、同一 fix 分支，且先行者已完成实现、
推送 `4dfa26c` 并写 `done`（inbox seq 5）。本会话发现时共享仓文件正被
对方修改（07:25 本会话未编辑时 `git status` 已现修改），遂未写共享仓，
转入会话唯一克隆 `/tmp/lane-lane-notifygate1503/repo-afa3/clone` 独立
复核：不 force 覆盖对方 head、不重复实现，在其 head 上快进补记本节。

独立复核结果（在其 head `4dfa26c` 上重跑，非引用先行者结论）：

- `python3 deploy/test_lane_notify_inbox.py`：19 tests OK（含新增的
  缺字段拒写/合法落盘/同 commit 去重/补写接口/存量降级）。
- `python3 deploy/test_codeg_mcp_workspace_socket.py`：28 tests OK；
  `python3 deploy/test_mcp_relay_override_persist.py`：17 tests OK。
- `go test ./cmd/acp-remote/ -run 'LaneNotify|RewriteSessionLoad|RunTakeover' -count=1` OK；
  `go build ./...` exit 0（本次未改 Go）。
- CLI 冒烟（临时 inbox）：`--backfill-done` 首写 `dedup=false`、同 commit
  （大写 sha）重写 `dedup=true` 同 seq、坏 commit exit 2 且不落盘，
  扫描判 `done`，仅一份 done 文件。

## 新问题

1. **同 lane 重复派发并发同仓（已协调处理，无未决阻塞）**：现象见上
   「复核补充」；影响是共享 worktree 编辑/提交/push 竞态，后到会话若
   force-push 会覆盖先到 head。证据：本会话 `lane_notify milestone`
   seq 4（marker `LANE-NOTIFY-DONE-GATE-DUPSESSION`）已上报；两会话
   `start` seq 1/2 先后抵达。建议 executor 段：派发侧为同 lane 重派
   生成会话唯一子目录（如 `repo-<session 后缀>`，任务书示例路径不足
   以隔离重复派发），后续会话 push 前必须 `ls-remote` 核分支 head，
   已被先到会话推送时基于该 head 快进补缺、禁止 force。
2. 存量观察（非本次引入、不阻塞）：docs §9 的 acp-remote marker tap
   仍未实现，即「lane 忘了调工具」时仍靠本补写路径兜底；自动 tap 需
   先有可信 lane 身份来源，留作单独 lane，本 lane 不越界。

## 边界

只动 bridge 仓的 `deploy/{codeg-mcp-workspace.py,lane_inbox.py,
test_lane_notify_inbox.py}`、`docs/lane-notify-inbox.md` 与本报告
（第二会话补充提交仅改本报告）；
未碰 colab-lab、未直推 main、未部署/重启/改配置。合入 beta 并重建
mcp-relay/control 后由 keeper/supervisor 回测（旧控制面容器在回测前
仍是无 done 门的 writer，补写 CLI 在控制面 repo 更新后即可用）。
