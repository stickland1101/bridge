package dash

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/lanequeue"
)

// 数据源聚合信封（DASH-DATA-ENVELOPE P0）。
//
// 四规则在这里落地：
//   - 缺失 ≠ 0：每个期望数据源都必须有显式 status；缺失是 no_data，读/解析
//     失败是 error，只有真正观测到才是 ok。调用方不得把缺失源的数值字段
//     当成可信的 0。
//   - 数字带新鲜度与口径：观测到的源带 updated_at/age_s（秒）与 scope；
//     年龄未知时 age_s 省略而不是伪造 0。
//   - 期望清单独立于观测：核心源清单是常量，未配置/缺失也照样输出信封；
//     可选源是否 expected 只由 Config 决定，不取决于文件是否碰巧存在。
//   - 去重靠实例 UUID 不靠 name：provider-status/概览去重均优先 instance_id。
const (
	DataSourceStatusOK     = "ok"
	DataSourceStatusNoData = "no_data"
	DataSourceStatusError  = "error"
	// DataSourceStatusStale 表示已观测到数据源，但其 updated_at 超过新鲜窗口：
	// 数值是最后已知值，不得当作当前可信值，前端显示 Stale 而不是可信数字。
	DataSourceStatusStale = "stale"
)

// DataSourceEnvelope 是单个数据源的聚合信封。
type DataSourceEnvelope struct {
	Source    string `json:"source"`
	Label     string `json:"label,omitempty"`
	Expected  bool   `json:"expected"`
	Observed  bool   `json:"observed"`
	Status    string `json:"status"` // ok | no_data | error | stale
	UpdatedAt int64  `json:"updated_at,omitempty"`
	AgeS      *int64 `json:"age_s,omitempty"`
	Error     string `json:"error,omitempty"`
	Scope     string `json:"scope"`
	Detail    string `json:"detail,omitempty"`
}

// dataSourceAge 计算数据年龄（秒）。时间戳缺失/为未来值时返回 nil 或 0：
//   - updatedAt <= 0 或 now <= 0：未知，返回 nil（不是 0）；
//   - updatedAt > now：时钟偏差，钳到 0。
func dataSourceAge(now, updatedAt int64) *int64 {
	if now <= 0 || updatedAt <= 0 {
		return nil
	}
	age := now - updatedAt
	if age < 0 {
		age = 0
	}
	return &age
}

func newDataSourceEnvelope(source, label, scope string, expected, observed bool,
	updatedAt, now int64, err error, detail string) DataSourceEnvelope {
	env := DataSourceEnvelope{
		Source:   source,
		Label:    label,
		Expected: expected,
		Observed: observed,
		Scope:    scope,
		Detail:   detail,
	}
	if updatedAt > 0 {
		env.UpdatedAt = updatedAt
		env.AgeS = dataSourceAge(now, updatedAt)
	}
	if err != nil {
		env.Status = DataSourceStatusError
		env.Error = err.Error()
		return env
	}
	if !observed {
		env.Status = DataSourceStatusNoData
		return env
	}
	env.Status = DataSourceStatusOK
	return env
}

func fileUpdatedAt(path string) int64 {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.ModTime().Unix()
}

func latestUpdated(paths ...string) int64 {
	var max int64
	for _, p := range paths {
		if ts := fileUpdatedAt(p); ts > max {
			max = ts
		}
	}
	return max
}

func copyDataSources(in []DataSourceEnvelope) []DataSourceEnvelope {
	if in == nil {
		return nil
	}
	out := make([]DataSourceEnvelope, len(in))
	for i := range in {
		out[i] = in[i]
		if in[i].AgeS != nil {
			v := *in[i].AgeS
			out[i].AgeS = &v
		}
	}
	return out
}

// fileSourceEnvelope 统一处理“文件型数据源”：不存在=no_data，其它 stat/读取
// 错误=error，读取成功=ok；age 来自文件 mtime 或调用方给的业务时间戳。
func fileSourceEnvelope(source, label, scope, path string, expected bool, now int64,
	readErr string, observed bool, updatedAt int64, detail string) DataSourceEnvelope {
	path = strings.TrimSpace(path)
	if !expected && path == "" {
		return newDataSourceEnvelope(source, label, scope, false, false,
			0, now, nil, detail)
	}
	if expected && path != "" {
		if _, err := os.Stat(path); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return newDataSourceEnvelope(source, label, scope, expected, false,
					0, now, nil, "文件不存在: "+path)
			}
			return newDataSourceEnvelope(source, label, scope, expected, false,
				0, now, fmt.Errorf("文件不可读: %w", err), path)
		}
	}
	if readErr != "" {
		return newDataSourceEnvelope(source, label, scope, expected, observed,
			updatedAt, now, errors.New(readErr), detail)
	}
	if updatedAt <= 0 && path != "" {
		updatedAt = fileUpdatedAt(path)
	}
	return newDataSourceEnvelope(source, label, scope, expected, observed,
		updatedAt, now, nil, detail)
}

// buildDataSources 生成本轮采集的完整数据源信封清单。核心源固定输出，
// 可选源按 Config 是否配置决定 expected；provider-status 与 three_pool 的
// 每个实际源再各出一条明细信封。
func (c *Collector) buildDataSources(out *Snapshot, schedState *SchedState, relay *RelayState,
	providers []ProviderStatus, threePool *ThreePoolState, probeCount int, now int64,
	db *unifiedDashSources) []DataSourceEnvelope {

	envs := make([]DataSourceEnvelope, 0, 32)
	appendEnv := func(env DataSourceEnvelope) {
		envs = append(envs, env)
	}
	domainEnvelope := func(source, label, scope string, d *unifiedDomainObs, rows int) DataSourceEnvelope {
		updated := d.updatedAt
		detail := d.detail
		if detail == "" {
			if d.err == nil && !d.observed {
				detail = "未观测"
			} else {
				detail = fmt.Sprintf("rows=%d", rows)
			}
		}
		if d.err != nil {
			return newDataSourceEnvelope(source, label, scope, d.enabled, false, updated, now, d.err, detail)
		}
		return newDataSourceEnvelope(source, label, scope, d.enabled, d.observed, updated, now, nil, detail)
	}
	upsertEnv := func(env DataSourceEnvelope) {
		for i := range envs {
			if envs[i].Source == env.Source {
				envs[i] = env
				return
			}
		}
		envs = append(envs, env)
	}
	unifiedComponents := db != nil && db.active && db.components.enabled
	unifiedLeases := db != nil && db.active && db.leases.enabled
	unifiedSessions := db != nil && db.active && (db.sessions.enabled || db.events.enabled)
	unifiedLane := db != nil && db.active && db.laneQueue.enabled

	// 1. router 探活（backends.json + 动态卡）或 unified components 快照。
	if unifiedComponents {
		env := domainEnvelope("backends_probe", "后端组件",
			"bridge.db backends 表（components 快照）；缺失/未播种=No Data，不按 0",
			&db.components, len(out.Backends))
		env.Detail = fmt.Sprintf("unified rows=%d", len(out.Backends))
		if !db.components.observed {
			env.Detail = "unified 未观测"
		}
		appendEnv(env)
		appendEnv(domainEnvelope("components", "组件清单",
			"bridge.db backends 表只读快照（legacy backends.json 仍为权威写入方）",
			&db.components, len(out.Backends)))
	} else {
		appendEnv(newDataSourceEnvelope(
			"backends_probe", "后端探活",
			"router /v1/health 探活 + 本地画像；失败卡片不计入容量与会话，标 error/不完整而非 0",
			true, true, now, now, nil,
			fmt.Sprintf("本轮生成 %d 张卡（含动态租约/执行端/provider 卡）", probeCount),
		))
	}

	// 2. provider-status discovery 聚合源。
	// 期望池固定为 colab/kaggle（与概览 providerSourceChecked 同口径）：
	// 任一期望池缺失时聚合信封必须降级为 no_data，并为缺失池输出显式
	// provider_status.<pool> 条目；池过期时聚合与条目显式 stale；不能因为
	// 另一个池新鲜就报 ok。年龄取最旧期望池，未知时间戳不伪造 now。
	{
		requiredPools := []string{OverviewPoolColab, OverviewPoolKaggle}
		missingPools := make([]string, 0, len(requiredPools))
		stalePools := make([]string, 0, len(requiredPools))
		staleSet := make(map[string]bool, len(requiredPools))
		poolUpdated := make(map[string]int64, len(requiredPools))
		poolFound := make(map[string]bool, len(requiredPools))
		for _, pool := range requiredPools {
			updated, found := poolProviderStatusUpdatedAt(pool, providers)
			poolUpdated[pool], poolFound[pool] = updated, found
			if !found {
				missingPools = append(missingPools, pool)
				continue
			}
			if updated > 0 {
				if age := dataSourceAge(now, updated); age != nil && *age > int64(providerStatusStaleAfter.Seconds()) {
					stalePools = append(stalePools, pool)
					staleSet[pool] = true
				}
			}
		}
		// observed 与新鲜度只认期望池：无关 provider 文件不能把双缺池
		// 聚合成“已观测且新鲜”。年龄取已观测期望池里最旧（最差）的一个；
		// 任一池时间戳未知时整体年龄保持未知（省略 age_s）。
		observed := false
		for _, pool := range requiredPools {
			if poolFound[pool] {
				observed = true
				break
			}
		}
		updated := int64(0)
		freshnessKnown := observed
		for _, pool := range requiredPools {
			if !poolFound[pool] {
				continue
			}
			ts := poolUpdated[pool]
			if ts <= 0 {
				freshnessKnown = false
				break
			}
			if updated == 0 || ts < updated {
				updated = ts
			}
		}
		if !freshnessKnown {
			updated = 0
		}
		detail := "未发现 provider-status/*.json"
		if len(providers) > 0 {
			names := make([]string, 0, len(providers))
			backends := 0
			for _, st := range providers {
				names = append(names, st.Provider)
				backends += len(st.Backends)
			}
			detail = fmt.Sprintf("providers=%s backends=%d", strings.Join(names, ","), backends)
			if !observed {
				detail += "（无期望池）"
			}
		} else {
			detail += "（目录: " + strings.Join(c.providerStatusDirsOf(), ", ") + "）"
		}
		if len(missingPools) > 0 {
			detail += " missing=" + strings.Join(missingPools, ",")
		}
		if len(stalePools) > 0 {
			detail += " stale=" + strings.Join(stalePools, ",")
		}
		if observed && updated == 0 {
			detail += " updated=unknown"
		}
		aggEnv := newDataSourceEnvelope(
			"provider_status", "provider 状态发现",
			"provider-status/<provider>.json 冻结契约：backends 是当前态、events 是历史流；期望池 colab/kaggle 齐全且新鲜才算 ok，任一缺失=No Data、过期=Stale，不按 0",
			true, observed, updated, now, nil, detail,
		)
		switch {
		case len(missingPools) > 0:
			aggEnv.Status = DataSourceStatusNoData
		case len(stalePools) > 0:
			aggEnv.Status = DataSourceStatusStale
		}
		appendEnv(aggEnv)
		canonicalEmitted := make(map[string]bool, len(requiredPools))
		for _, st := range providers {
			updated := st.UpdatedAt
			if updated <= 0 {
				updated = fileUpdatedAt(st.Path)
			}
			key := strings.ToLower(st.Provider)
			if key == OverviewPoolColab || key == OverviewPoolKaggle {
				canonicalEmitted[key] = true
			}
			env := newDataSourceEnvelope(
				"provider_status."+key,
				"provider:"+st.Provider,
				"provider-status 单 provider 当前态（backends 去重按 instance_id，events 为历史不参与当前态）",
				true, true, updated, now, nil,
				fmt.Sprintf("kind=%s backends=%d events=%d path=%s",
					st.Kind, len(st.Backends), len(st.Events), st.Path),
			)
			if staleSet[key] {
				env.Status = DataSourceStatusStale
				if age := dataSourceAge(now, updated); age != nil {
					env.Detail += fmt.Sprintf(" stale age_s=%d（新鲜窗口 %ds）", *age, int64(providerStatusStaleAfter.Seconds()))
				}
			}
			appendEnv(env)
		}
		// 期望池固定输出规范条目：即使池是通过其它 provider 文件的 backend
		// 归属命中（聚合 ok），也不能只有 provider_status.kaggle 而没有
		// provider_status.colab。缺失池维持 no_data。
		for _, pool := range requiredPools {
			if canonicalEmitted[pool] {
				continue
			}
			if poolFound[pool] {
				updated := poolUpdated[pool]
				env := newDataSourceEnvelope(
					"provider_status."+pool,
					"provider:"+pool,
					"provider-status 单 provider 当前态（backends 去重按 instance_id，events 为历史不参与当前态）",
					true, true, updated, now, nil,
					fmt.Sprintf("provider-status 池 %s 经 provider/文件/backend 归属观测（缺失=No Data，不按 0）", pool),
				)
				if staleSet[pool] {
					env.Status = DataSourceStatusStale
					if age := dataSourceAge(now, updated); age != nil {
						env.Detail += fmt.Sprintf(" stale age_s=%d（新鲜窗口 %ds）", *age, int64(providerStatusStaleAfter.Seconds()))
					}
				}
				appendEnv(env)
				continue
			}
			appendEnv(newDataSourceEnvelope(
				"provider_status."+pool,
				"provider:"+pool,
				"provider-status 单 provider 当前态（backends 去重按 instance_id，events 为历史不参与当前态）",
				true, false, 0, now, nil,
				fmt.Sprintf("provider-status/%s.json 不存在（缺失=No Data，不按 0；目录: %s）",
					pool, strings.Join(c.providerStatusDirsOf(), ", ")),
			))
		}
	}

	// 3. Pure event registry status must not be replaced by the overview's
	// transcript union or by a second stat of the path after collection.
	if unifiedSessions {
		updated := db.sessions.updatedAt
		if db.events.updatedAt > updated {
			updated = db.events.updatedAt
		}
		observed := (db.sessions.enabled && db.sessions.observed) || (db.events.enabled && db.events.observed)
		detail := fmt.Sprintf("source=bridge.db sessions=%d events=%d", len(db.sessionRows), len(db.sessionEvs))
		if !observed {
			detail = "source=bridge.db 未观测"
		}
		if db.sessions.err != nil || db.events.err != nil {
			err := db.sessions.err
			if err == nil {
				err = db.events.err
			}
			upsertEnv(newDataSourceEnvelope("session_registry", "会话注册表",
				"bridge.db sessions/events 表只读快照", true, false, updated, now, err, detail))
		} else {
			upsertEnv(newDataSourceEnvelope("session_registry", "会话注册表",
				"bridge.db sessions/events 表只读快照", true, observed, updated, now, nil, detail))
		}
		if db.sessions.enabled {
			appendEnv(domainEnvelope("sessions", "会话生命周期",
				"bridge.db sessions 表只读快照；未观测=No Data，不按 0",
				&db.sessions, len(db.sessionRows)))
		}
		if db.events.enabled {
			env := domainEnvelope("events", "会话事件",
				"bridge.db events 表只读快照；未观测=No Data，不按 0",
				&db.events, len(db.sessionEvs))
			appendEnv(env)
		}
	} else if out.SessionReconcile != nil {
		src := reconcileSourceByKey(out.SessionReconcile.Sources, "session_registry")
		appendEnv(DataSourceEnvelope{
			Source: src.Key, Label: src.Label, Scope: src.Scope,
			Expected: strings.TrimSpace(c.cfg.SessionEventsPath) != "",
			Observed: src.Count != nil, Status: src.Status,
			UpdatedAt: src.UpdatedAt, AgeS: src.AgeS, Error: src.Error, Detail: src.Detail,
		})
	}
	if out.ExecQueueOn {
		appendEnv(DataSourceEnvelope{
			Source: "exec_queue", Label: "执行队列",
			Scope:    "legacy taskqueue: committed tickets before scheduler reaping",
			Expected: true, Observed: out.ExecQueueStatus == DataSourceStatusOK,
			Status: out.ExecQueueStatus, Error: out.ExecQueueErr,
		})
	}

	// 3b. 磁盘转录增长（codeg acp-transcripts）：缺失/不可读显式 No Data/Error，
	// 归档 .jsonl.gz 只计 archive_skipped，永不作为 live。
	{
		tr := out.SessionTranscripts
		observed := tr != nil && tr.Known
		var err error
		updated := int64(0)
		detail := "未扫描转录"
		scope := "codeg acp-transcripts 磁盘转录（递归 .jsonl；按会话 UUID/文件名去重；mtime 新鲜且尾部非 turn_end/仅 usage_update；.jsonl.gz 归档永不计数）"
		if tr != nil {
			updated = tr.UpdatedAt
			if tr.Scope != "" {
				scope = tr.Scope
			}
			if tr.Detail != "" {
				detail = tr.Detail
			}
			if tr.Status == DataSourceStatusError {
				err = errors.New(tr.Error)
			}
		}
		appendEnv(newDataSourceEnvelope(
			"session_transcripts", "会话转录增长", scope,
			true, observed, updated, now, err, detail,
		))
	}

	// 4. 调度快照。
	{
		expected := strings.TrimSpace(c.cfg.SchedPolicyPath) != "" || strings.TrimSpace(c.cfg.LeasesPath) != "" || unifiedLeases
		observed := schedState != nil
		updated := latestUpdated(c.cfg.SchedPolicyPath, c.cfg.LeasesPath)
		if unifiedLeases {
			observed = db.leases.err == nil && db.leases.observed
			updated = db.leases.updatedAt
		}
		if observed && updated == 0 {
			updated = now
		}
		detail := "未配置调度策略/租约文件"
		if observed {
			detail = fmt.Sprintf("leases_status=%s local_cli=%d max_local_cli=%d",
				schedState.LeasesStatus, schedState.LocalCLI, schedState.MaxLocalCLI)
			if schedState.LeasesStatus == DataSourceStatusOK {
				detail += fmt.Sprintf(" leases=%d", len(schedState.Leases))
			}
			if unifiedLeases {
				detail += " source=bridge.db"
			}
		} else if unifiedLeases && db.leases.err != nil {
			detail = "bridge.db 租约读取失败"
		} else if expected {
			detail = "调度状态不可用"
		}
		var schedErr error
		if unifiedLeases && db.leases.err != nil {
			schedErr = db.leases.err
		}
		appendEnv(newDataSourceEnvelope(
			"sched", "调度", "sched 策略 + 租约 + 本地水位只读快照",
			expected, observed, updated, now, schedErr, detail,
		))
		if unifiedLeases {
			appendEnv(domainEnvelope("leases", "租约",
				"bridge.db leases 表只读快照；未观测=No Data，不按 0",
				&db.leases, len(db.schedLeases)))
		}

		// 4b. 本地进程/adapter 扫描源：dash 以 pid:host 读宿主 /proc，
		// 不能把“扫描失败/未接通”伪装成真实的 local_adapters=0。
		scope := "全机 /proc（面板宿主口径）"
		adaptersStatus := ""
		adaptersErr := ""
		adaptersN := 0
		if schedState != nil {
			if schedState.AdaptersScope != "" {
				scope = schedState.AdaptersScope
			}
			adaptersStatus = schedState.AdaptersStatus
			adaptersErr = schedState.AdaptersErr
			adaptersN = schedState.LocalAdapters
		}
		adaptersDetail := fmt.Sprintf("status=%s adapters=%d scope=%s",
			adaptersStatus, adaptersN, scope)
		if adaptersErr != "" {
			adaptersDetail += " err=" + adaptersErr
		}
		var adaptersObserved bool
		var adaptersErrObj error
		switch adaptersStatus {
		case "ok", "degraded":
			adaptersObserved = true
			if adaptersStatus == "degraded" {
				if adaptersErr == "" {
					adaptersErr = "进程扫描降级"
				}
				adaptersErrObj = errors.New(adaptersErr)
			}
		case "error":
			if adaptersErr == "" {
				adaptersErr = "进程扫描失败"
			}
			adaptersErrObj = errors.New(adaptersErr)
		case "no_data":
			adaptersDetail += "（数据源未接通/无数据）"
			if adaptersErr != "" {
				adaptersDetail += ": " + adaptersErr
			}
		default:
			if schedState == nil {
				adaptersStatus = "no_data"
				adaptersDetail = "调度状态不可用"
			}
		}
		appendEnv(newDataSourceEnvelope(
			"sched_adapters", "调度进程/adapter 扫描", scope,
			true, adaptersObserved, now, now, adaptersErrObj, adaptersDetail,
		))
	}

	// 5. relay。
	{
		expected := c.cfg.RelayControlPath != "" || c.cfg.RelayStatusPath != "" || c.cfg.BridgeDBSocket != "" || c.cfg.BridgeDBPath != ""
		observed := relay != nil && relay.Observed
		var err error
		updated := int64(0)
		detail := "未配置 relay 控制/状态文件"
		if relay != nil {
			updated = relay.Updated
			detail = fmt.Sprintf("source=%s observed=%t stale=%t", relay.Source, observed, relay.Stale)
			if relay.Error != "" {
				err = errors.New(relay.Error)
			} else if expected && !observed {
				detail = "relay 状态尚未上报"
			}
			if relay.Fallback != "" {
				detail += "; fallback=" + relay.Fallback
			}
		}
		env := newDataSourceEnvelope(
			"relay", "Relay", "relay 控制文件（期望）与状态文件（实际）合并视图；缺失/过期显式标记",
			expected, observed, updated, now, err, detail,
		)
		if env.Status == DataSourceStatusOK && relay.Stale {
			env.Status = DataSourceStatusStale
		}
		appendEnv(env)
	}

	// 5b. codeg 连接源（三源对账之一）。不可用/未配置=no_data，报错=error，
	// 不把缺失的连接列表当成 0 条连接。
	{
		cg := out.CodegConnections
		observed := cg != nil && cg.Known
		var err error
		updated := int64(0)
		detail := "未采集 codeg 连接源"
		scope := "codeg /api/acp_list_connections（按连接 UUID 去重，不混入转录）；与 registry/relay 只对账不相加"
		if cg != nil {
			updated = cg.UpdatedAt
			if cg.Scope != "" {
				scope = cg.Scope
			}
			if cg.Detail != "" {
				detail = cg.Detail
			}
			if cg.Status == DataSourceStatusError {
				err = errors.New(cg.Error)
			}
		}
		appendEnv(newDataSourceEnvelope(
			"codeg_connections", "Codeg 连接", scope,
			true, observed, updated, now, err, detail,
		))
	}

	// 6. 三池供给（+ 每源明细信封）。
	{
		observed := threePool != nil && (len(threePool.Sources) > 0 || len(threePool.Residents) > 0)
		var err error
		var updated int64
		detail := "三池供给源为空"
		if threePool != nil {
			for _, src := range append(append([]SupplySource{}, threePool.Sources...), threePool.Residents...) {
				ts := src.Updated
				if ts <= 0 {
					ts = fileUpdatedAt(src.Path)
				}
				if ts > updated {
					updated = ts
				}
			}
			if updated == 0 && observed && !threePool.Stale {
				updated = now
			}
			detail = fmt.Sprintf("sources=%d residents=%d leases=%d stale=%t",
				len(threePool.Sources), len(threePool.Residents), len(threePool.Leases), threePool.Stale)
			if threePool.Error != "" {
				err = errors.New(threePool.Error)
			}
		}
		appendEnv(newDataSourceEnvelope(
			"three_pool", "三池供给", "leased/resident 供给源状态文件只读观测；missing/empty=No Data，invalid=Error",
			true, observed, updated, now, err, detail,
		))
		if threePool != nil {
			all := make([]SupplySource, 0, len(threePool.Sources)+len(threePool.Residents))
			all = append(all, threePool.Sources...)
			all = append(all, threePool.Residents...)
			for _, src := range all {
				state := strings.ToLower(strings.TrimSpace(src.State))
				obs := state == "observed"
				upd := src.Updated
				if upd <= 0 {
					upd = fileUpdatedAt(src.Path)
				}
				if upd == 0 && obs && !threePool.Stale {
					upd = now
				}
				var srcErr error
				if state == "invalid" {
					msg := src.Error
					if msg == "" {
						msg = "供给源格式无效"
					}
					srcErr = errors.New(msg)
				} else if state != "missing" && state != "empty" && src.Error != "" {
					srcErr = errors.New(src.Error)
				}
				label := src.Name
				if label == "" {
					label = src.Key
				}
				appendEnv(newDataSourceEnvelope(
					"three_pool."+src.Key, label,
					"three_pool SupplySource（租约/状态文件只读观测）",
					true, obs, upd, now, srcErr,
					fmt.Sprintf("state=%s total=%d serviceable=%d path=%s",
						src.State, src.Total, src.Serviceable, src.Path),
				))
			}
		}
	}

	// 7. heavy-queue。
	{
		expected := strings.TrimSpace(c.cfg.QueuePath) != ""
		observed := out.Queue.Available
		readErr := out.Queue.Err
		if out.Queue.Missing {
			readErr = ""
		}
		appendEnv(fileSourceEnvelope(
			"queue", "任务队列", "heavy-queue 状态文件只读视图；缺失=No Data，解析/IO 错误=Error",
			c.cfg.QueuePath, expected, now, readErr, observed, 0,
			fmt.Sprintf("running=%d queued=%d", out.Queue.RunningN, out.Queue.QueuedN),
		))
	}

	// 8. task 历史。
	{
		expected := strings.TrimSpace(c.cfg.TasksPath) != ""
		observed := expected && out.TasksErr == ""
		appendEnv(fileSourceEnvelope(
			"tasks", "任务历史", "tasklog JSONL 最近 N 条只读视图",
			c.cfg.TasksPath, expected, now, out.TasksErr, observed, 0,
			fmt.Sprintf("records=%d", len(out.Tasks)),
		))
	}

	// 9. exec FIFO 队列。
	{
		expected := c.cfg.ExecQueuePath != ""
		observed := out.ExecQueueStatus == DataSourceStatusOK
		var err error
		var updated int64
		detail := "执行队列没有已发布快照"
		if observed {
			updated = fileUpdatedAt(c.cfg.ExecQueuePath)
			detail = fmt.Sprintf("tickets=%d", len(out.ExecQueue))
		} else if out.ExecQueueErr != "" {
			err = errors.New(out.ExecQueueErr)
		}
		appendEnv(newDataSourceEnvelope("exec_queue", "执行队列", "taskqueue 票据文件只读快照", expected, observed, updated, now, err, detail))
	}

	// 10. 分支指标统一 DB 快照。未观测=No Data，metrics 不合成 0。
	if db != nil && db.active && db.branchMetrics.enabled {
		appendEnv(domainEnvelope("branch_metrics", "分支指标",
			"bridge.db branch_metrics 表只读快照（git ref 计数）；未观测=No Data，不按 0",
			&db.branchMetrics, len(db.branchMetricRows)))
	}

	// 11. lane 持久队列。缺失是已观测到的空态（no_data，不是 0），
	// 保留路径标注供接口/页面区分“未初始化”和“没有票据”。
	if unifiedLane {
		appendEnv(domainEnvelope("lane_queue", "Lane 队列",
			"bridge.db lane_queue 表只读视图（legacy mirror 兼容）；未观测=No Data",
			&db.laneQueue, laneQueueLen(out.LaneQueue)))
	} else {
		view := out.LaneQueue
		observed := view != nil && !view.Missing
		var err error
		var updated int64
		detail := "lane 队列尚未观测"
		if view != nil && view.Missing {
			missingPath := strings.TrimSpace(view.Path)
			if missingPath == "" {
				missingPath = strings.TrimSpace(c.cfg.LaneQueuePath)
			}
			detail = "lane 队列尚未初始化（文件不存在）"
			if missingPath != "" {
				detail += ": " + missingPath
			}
		} else if observed {
			updated = fileUpdatedAt(view.Path)
			detail = fmt.Sprintf("tickets=%d", view.Stats.Total)
		} else if out.LaneQueueErr != "" {
			err = errors.New(out.LaneQueueErr)
		}
		appendEnv(newDataSourceEnvelope("lane_queue", "Lane 队列", "lanequeue SQLite 兼容视图", out.LaneQueueOn, observed, updated, now, err, detail))
	}

	return envs
}

func laneQueueLen(v *lanequeue.View) int {
	if v == nil {
		return 0
	}
	return len(v.Tickets)
}
