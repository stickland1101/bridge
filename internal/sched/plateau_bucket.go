// 唤醒令牌桶 + 在途预留的持久化状态。
//
// 令牌桶必须跨进程共享：acp-remote / bridge 的每次派发都是新进程，内存里
// 的计数器看不见彼此。状态落在 sched-admission.json，用 updateJSON 的
// flock + 原子重命名串行化。
//
// 同一个文件里还存“在途预留”（刚准入、进程还没出现在 /proc 的派发）。
// 账本的在途成本 = 实时 adapter 成本 + 未过期预留；没有预留的话，同一瞬间
// 的多个派发会各自扫到空账本、同时放行，正好绕开平台期门。准入的
// “读预留 + 判门 + 写预留/扣令牌”必须在一次 flock 内完成。
//
// 文件损坏/写失败按“放行”处理（避免 I/O 故障把全部工作卡死），但会记日志。
package sched

import (
	"fmt"
	"sync/atomic"
	"time"
)

// reservationTTL 覆盖“准入成功 → adapter 出现在 /proc”的窗口。取校准
// 间隔的 2 倍（默认 30s），比进程启动慢很多的异常情况由实时扫描兜底。
// 不设预留条数自设帽：过期/落地由 pruneReservations 处理，避免丢弃真实在途成本。
var reservationSeq atomic.Uint64

type reservation struct {
	ID        string `json:"id,omitempty"`
	Kind      string `json:"kind"`
	CostMB    int64  `json:"cost_mb"`
	CreatedMS int64  `json:"created_ms"`
	ExpiresMS int64  `json:"expires_ms"`
	// BaseAdapters 是写入预留时实时扫描到的 adapter 数。之后 /proc 里每
	// 多出一个 adapter，就按 FIFO 抵消一条最老的预留，避免“进程已可见 +
	// 预留未过期”被重复计费。
	BaseAdapters int     `json:"base_adapters,omitempty"`
	Plateau      bool    `json:"plateau,omitempty"`
	CPUCost      float64 `json:"cpu_cost,omitempty"`
}

type ledgerFile struct {
	Version         int           `json:"version"`
	Tokens          float64       `json:"tokens"`
	TokensUpdatedMS int64         `json:"tokens_updated_ms"`
	Reservations    []reservation `json:"reservations,omitempty"`
}

type tokenConsume struct {
	ok     bool
	tokens float64
	wait   time.Duration
}

func (l *AdmissionLedger) reservationTTL() time.Duration {
	ttl := l.currentPolicy().calibrateEvery() * 2
	if ttl < 10*time.Second {
		ttl = 10 * time.Second
	}
	return ttl
}

// refillTokens 把上次状态按经过时间补充到桶深上限。
func refillTokens(tokens float64, updatedMS int64, burst int, rate time.Duration, now time.Time) float64 {
	if burst <= 0 || rate <= 0 {
		return 0
	}
	if updatedMS <= 0 {
		return float64(burst)
	}
	elapsed := now.Sub(time.UnixMilli(updatedMS))
	if elapsed < 0 {
		elapsed = 0
	}
	if rate <= 0 {
		return float64(burst)
	}
	tokens += elapsed.Seconds() / rate.Seconds()
	if tokens > float64(burst) {
		tokens = float64(burst)
	}
	if tokens < 0 {
		tokens = 0
	}
	return tokens
}

// pruneReservations 原地删除过期预留，并按实时 adapter 增长抵消已落地的
// 预留，返回剩余预留的成本合计与数量。liveAdapters 是本次 /proc 扫描到的
// adapter 总数；为 0（扫描失败）时只做过期清理，不抵消。
func pruneReservations(f *ledgerFile, now time.Time, liveAdapters int) (totalMB int64, plateauN, totalN int) {
	nowMS := now.UnixMilli()
	keep := f.Reservations[:0]
	for _, r := range f.Reservations {
		if r.ExpiresMS > 0 && nowMS >= r.ExpiresMS {
			continue
		}
		if r.CostMB <= 0 {
			continue
		}
		keep = append(keep, r)
	}
	f.Reservations = keep

	// 预留按创建顺序追加。最老预留的 BaseAdapters 是“这些预留入账时已有
	// 的 adapter 数”；之后的增长只应抵消最老的若干条。抵消后把剩余预留
	// 的 BaseAdapters 抬到当前值，防止同一段增长被重复抵扣。
	if len(f.Reservations) > 0 && liveAdapters > 0 {
		base := f.Reservations[0].BaseAdapters
		if base < 0 {
			base = 0
		}
		if appeared := liveAdapters - base; appeared > 0 {
			if appeared > len(f.Reservations) {
				appeared = len(f.Reservations)
			}
			f.Reservations = f.Reservations[appeared:]
			for i := range f.Reservations {
				if f.Reservations[i].BaseAdapters < liveAdapters {
					f.Reservations[i].BaseAdapters = liveAdapters
				}
			}
		}
	}

	for _, r := range f.Reservations {
		totalMB += r.CostMB
		if r.Plateau {
			plateauN++
		}
	}
	return totalMB, plateauN, len(f.Reservations)
}

// mutateState 在进程内互斥或跨进程 flock 下修改状态文件。
func (l *AdmissionLedger) mutateState(fn func(*ledgerFile)) error {
	if l.Path == "" {
		l.stateMu.Lock()
		defer l.stateMu.Unlock()
		if !l.memLoaded {
			l.memState = ledgerFile{Version: 1}
			l.memLoaded = true
		}
		fn(&l.memState)
		return nil
	}
	return updateJSON(l.Path, &ledgerFile{Version: 1}, func(v any) error {
		fn(v.(*ledgerFile))
		return nil
	})
}

// readState 读取状态副本；文件不存在/损坏时返回空状态（等同满桶、无预留）。
func (l *AdmissionLedger) readState() ledgerFile {
	if l.Path == "" {
		l.stateMu.Lock()
		defer l.stateMu.Unlock()
		if !l.memLoaded {
			return ledgerFile{Version: 1}
		}
		f := l.memState
		f.Reservations = append([]reservation(nil), f.Reservations...)
		return f
	}
	var f ledgerFile
	if err := readJSON(l.Path, &f); err != nil {
		return ledgerFile{Version: 1}
	}
	return f
}

// reserveAndConsume 在锁内判断在途门限，并为本次准入写预留（唤醒同时扣
// 令牌）。返回拒绝原因 / 本次之前的在途合计 / 本次之前的平台期数。
func (l *AdmissionLedger) reserveAndConsume(req AdmitRequest, liveMB int64, livePlateau, liveAdapters int,
	baseMB, costMB int64, now time.Time) (reason, msg string, ledgerMB int64, plateauN, adapterN int, tok tokenConsume, resID string) {
	reason, msg, ledgerMB, plateauN, adapterN, tok, resID, _ = l.reserveAndConsumeUsage(
		req, LocalUsage{}, liveMB, livePlateau, liveAdapters, baseMB, costMB, now)
	return
}

func (l *AdmissionLedger) reserveAndConsumeUsage(req AdmitRequest, usage LocalUsage, liveMB int64, livePlateau, liveAdapters int,
	baseMB, costMB int64, now time.Time) (reason, msg string, ledgerMB int64, plateauN, adapterN int, tok tokenConsume, resID string, br WeightedBudgetResult) {
	bpol := l.budgetPolicy()
	p := l.currentPolicy()
	burst := p.wakeBurst()
	rate := p.wakeRate()
	gate := p.gateMB()
	ledgerMB, plateauN, adapterN = liveMB, livePlateau, liveAdapters
	err := l.mutateState(func(f *ledgerFile) {
		if f.Version == 0 {
			f.Version = 1
		}
		resMB, resPlateau, resN := pruneReservations(f, now, liveAdapters)
		ledgerMB = liveMB + resMB
		plateauN = livePlateau + resPlateau
		adapterN = liveAdapters + resN
		var resCPU float64
		for _, r := range f.Reservations {
			resCPU += r.CPUCost
		}
		if bpol.Local.CPUBudgetCores > 0 {
			br = bpol.CheckWeightedBudget(usage, resCPU, req.Agent, req.Lane, costMB)
			if !br.Allowed && br.Reason == BudgetRejectCPU {
				reason = AdmitReasonCPUBudget
				msg = br.Message
				return
			}
		}
		if baseMB-(liveMB+resMB)-costMB < gate {
			reason = AdmitReasonPlateauBudget
			msg = fmt.Sprintf("投影可用 %dMB（在途 %dMB）− 本次 %dMB < 门 %dMB",
				baseMB-(liveMB+resMB), liveMB+resMB, costMB, gate)
			return
		}
		if req.Kind == AdmissionKindWake && burst > 0 && rate > 0 {
			tokens := refillTokens(f.Tokens, f.TokensUpdatedMS, burst, rate, now)
			if tokens < 1 {
				reason = AdmitReasonTokenBucket
				msg = fmt.Sprintf("唤醒令牌桶空（余量 %.2f，每 %s 补 1 个，桶深 %d）",
					tokens, rate, burst)
				tok = tokenConsume{ok: false, tokens: tokens,
					wait: time.Duration((1 - tokens) * float64(rate))}
				if tok.wait < 0 {
					tok.wait = 0
				}
				// 即使没消费也写回补充结果，避免重复计算同一段时间。
				f.Tokens = tokens
				f.TokensUpdatedMS = now.UnixMilli()
				return
			}
			f.Tokens = tokens - 1
			f.TokensUpdatedMS = now.UnixMilli()
			tok = tokenConsume{ok: true, tokens: f.Tokens}
		}
		id := fmt.Sprintf("%d-%d", now.UnixNano(), reservationSeq.Add(1))
		f.Reservations = append(f.Reservations, reservation{
			ID: id, Kind: req.Kind, CostMB: costMB, CPUCost: req.CPUCost,
			CreatedMS: now.UnixMilli(), ExpiresMS: now.Add(l.reservationTTL()).UnixMilli(),
			BaseAdapters: liveAdapters,
			Plateau:      p.plateauMB() > 0 && costMB >= p.plateauMB(),
		})
		resID = id
		tok.ok = true
	})
	if err != nil {
		l.logger().Warn("sched admission state unavailable, failing open",
			"event", "sched_admission_state", "path", l.Path, "err", err.Error())
		l.logger().Warn("sched admission fail-open",
			"event", "sched_admission_fail_open", "reason", "state_unavailable",
			"kind", req.Kind, "id", req.ID, "path", l.Path, "err", err.Error())
		return "", "", liveMB, livePlateau, liveAdapters, tokenConsume{ok: true, tokens: float64(burst)}, "", WeightedBudgetResult{FailOpen: true, FailOpenReasons: []string{"state_unavailable"}}
	}
	if reason != "" {
		return reason, msg, ledgerMB, plateauN, adapterN, tok, "", br
	}
	return "", "", ledgerMB, plateauN, adapterN, tok, resID, br
}

// ReleaseReservation 删除一条在途预留。Decide 在“准入通过、但最终决定排队/
// 失败”时调用，避免幽灵预留占着账本 30s。
func (l *AdmissionLedger) ReleaseReservation(id string) {
	if id == "" {
		return
	}
	err := l.mutateState(func(f *ledgerFile) {
		for i, r := range f.Reservations {
			if r.ID == id {
				f.Reservations = append(f.Reservations[:i], f.Reservations[i+1:]...)
				return
			}
		}
	})
	if err != nil {
		l.logger().Warn("sched admission reservation release failed",
			"event", "sched_admission_reservation", "id", id, "err", err.Error())
	}
}

// bucketStatus 只读地返回当前令牌余量（含按时间补充），不消费。
func (l *AdmissionLedger) bucketStatus(now time.Time) float64 {
	f := l.readState()
	p := l.currentPolicy()
	return refillTokens(f.Tokens, f.TokensUpdatedMS, p.wakeBurst(), p.wakeRate(), now)
}

// reservationStatus 只读地返回未过期预留的成本合计 / 数量。
func (l *AdmissionLedger) reservationStatus(now time.Time, liveAdapters int) (int64, int, int) {
	f := l.readState()
	return pruneReservations(&f, now, liveAdapters)
}
