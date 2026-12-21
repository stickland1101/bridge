package execmodel

import "time"

// State 是执行端心跳的判活状态。
//
// 语义（期 1 shadow，只记不切 routing）：
//
//	UNKNOWN  没有足够信息：旧执行端从未上报、或帧已 stale（>3x 间隔）。
//	         兼容期绝不因为 UNKNOWN 判死或断开现网。
//	HEALTHY  最近一帧在新鲜窗口内，且从 SUSPECT/DEAD 恢复时已持续健康。
//	SUSPECT  丢帧（错过预期帧）但还没 stale：建议停止新派发，仅记录。
//	DEAD     隧道断开或确定性死亡信号；恢复必须持续健康，不因一帧复活。
type State string

const (
	StateUnknown State = "UNKNOWN"
	StateHealthy State = "HEALTHY"
	StateSuspect State = "SUSPECT"
	StateDead    State = "DEAD"
)

// ValidState 报告 s 是否是合法状态（DB CHECK 与线格式共用）。
func ValidState(s State) bool {
	switch s {
	case StateUnknown, StateHealthy, StateSuspect, StateDead:
		return true
	}
	return false
}

// Record 是一台执行端的状态机快照；也是状态表的一行（除去画像字段）。
// 时间都是 Unix 毫秒。
type Record struct {
	State              State
	Reason             string
	LastSeq            uint64
	LastFrameAtMS      int64
	ConsecutiveHealthy int
	HealthySinceMS     int64
	UpdatedAtMS        int64
}

// Input 是一次状态推进的输入。
type Input struct {
	Now        time.Time
	Config     Config
	Frame      *Frame // nil 表示本次没有新帧（时间推进）
	TunnelDown bool   // 隧道断/确定性死亡信号
	// HasTelemetry 表示这台执行端曾经上报过遥测（内存或持久化均可）。
	// false 时只能是 UNKNOWN：旧执行端不上报，兼容期不判死。
	HasTelemetry bool
}

// Evaluate 推进一台执行端的状态机。纯函数：同样的 prev+in 得到同样的结果，
// 便于单测与回放。滞回规则：
//
//   - 无遥测史：UNKNOWN（旧执行端兼容，TunnelDown 也不判死）。
//   - 有遥测史 + TunnelDown：DEAD，立即生效。
//   - 丢帧：年龄 > suspectAfter 进入 SUSPECT（建议停新派发）。
//   - 年龄 > staleAfter 进入 UNKNOWN（stale=3x 间隔）。
//   - 已 DEAD 且没有新帧：保持 DEAD，不被 stale 洗成 UNKNOWN。
//   - 恢复：从 SUSPECT/DEAD/UNKNOWN 收到帧后先留在 SUSPECT（recovering），
//     必须连续健康帧且跨度 >= recoverAfter 才回 HEALTHY；单帧不复活。
func Evaluate(prev Record, in Input) Record {
	cfg := in.Config.Normalized()
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMS := now.UnixMilli()
	rec := prev
	rec.UpdatedAtMS = nowMS
	if !ValidState(rec.State) {
		rec.State = StateUnknown
	}

	if in.Frame != nil {
		f := in.Frame.Normalize()
		// 迟到/重复帧不推进状态，也不刷新新鲜度。
		if f.Seq > 0 && rec.LastSeq > 0 && f.Seq <= rec.LastSeq {
			return rec
		}
		if f.Seq > 0 {
			rec.LastSeq = f.Seq
		}
		rec.LastFrameAtMS = nowMS
		if rec.State == StateHealthy {
			rec.ConsecutiveHealthy++
			return rec
		}
		// 从非健康状态恢复：第一帧只建立“持续健康”的起点。
		if rec.ConsecutiveHealthy == 0 {
			rec.HealthySinceMS = nowMS
		}
		rec.ConsecutiveHealthy++
		if rec.ConsecutiveHealthy >= 2 && rec.HealthySinceMS > 0 &&
			nowMS-rec.HealthySinceMS >= cfg.RecoverAfterMS {
			rec.State = StateHealthy
			rec.Reason = "recovered"
			return rec
		}
		rec.State = StateSuspect
		rec.Reason = "recovering"
		return rec
	}

	if !in.HasTelemetry && rec.LastFrameAtMS <= 0 {
		rec.State = StateUnknown
		rec.Reason = "no_telemetry"
		rec.ConsecutiveHealthy = 0
		return rec
	}
	if in.TunnelDown {
		rec.State = StateDead
		rec.Reason = "tunnel_down"
		rec.ConsecutiveHealthy = 0
		rec.HealthySinceMS = 0
		return rec
	}
	if rec.State == StateDead {
		// 滞回：没有新帧不降级，等持续健康帧来恢复。
		rec.Reason = "dead_held"
		return rec
	}
	if rec.LastFrameAtMS <= 0 {
		rec.State = StateUnknown
		rec.Reason = "no_frame_yet"
		rec.ConsecutiveHealthy = 0
		return rec
	}
	age := nowMS - rec.LastFrameAtMS
	if age < 0 {
		age = 0
	}
	switch {
	case age > cfg.StaleAfterMS:
		rec.State = StateUnknown
		rec.Reason = "stale"
		rec.ConsecutiveHealthy = 0
		rec.HealthySinceMS = 0
	case age > cfg.SuspectAfterMS:
		rec.State = StateSuspect
		rec.Reason = "missed_frames"
		rec.ConsecutiveHealthy = 0
		rec.HealthySinceMS = 0
	default:
		if rec.State != StateHealthy {
			// 还在恢复窗口内但帧没到：保持 SUSPECT，不因时间流逝假装健康。
			rec.State = StateSuspect
			rec.Reason = "recovering"
		}
	}
	return rec
}

// SuggestsStopNewDispatch 是 shadow 期的“建议”语义：SUSPECT/DEAD 时建议
// 暂停新派发，但本包不执行任何动作，routing 读侧也不切换。
func (r Record) SuggestsStopNewDispatch() bool {
	return r.State == StateSuspect || r.State == StateDead
}
