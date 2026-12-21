// P0-3 多租约准入 + 在途预留（2026-11-29）。
//
// 背景：准入只评估 proxy 探活采样到的一个租约（colabAdmission 只算传入的
// Candidate），池里其它租约（尤其是 role=active 的 colab-d）根本不在候选集
// 里；30 秒健康缓存 + 无在途预留导致 burst 全挤同一台（P0-2：6 路探针全落
// colab-b，colab-d 0 路，尽管 d 更健康、剩余时间更长）。
//
// 本文件实现 K8s filter→score→bind + Envoy P2C 防聚集 + Netflix 在途预留的
// 最小版（只取模式与算法，不装本体）：
//   - ColabAdmissionForPool：对全部候选租约各算一份准入（复用 colabAdmission
//     的全部门限），按 free_sessions/(1+load_per_cpu) 打分取最优；全部不
//     合格才拒绝。
//   - 在途预留：选中租约后记一笔 +1（60 秒 TTL，文件持久化，见下）；打分与
//     槽位门限都扣掉在途数，burst 不再全挤同一台。
//
// ROOTFIX-L3FIX2（2026-12-02）：预留是「一次派发一笔」而不是「一个后端行
// 一笔」——一次 Choose 内池准入只评估/预留一次（见 preflight 的池决策缓存），
// 且 acp-remote 在绑定成功/失败/换端/迁移后都显式交还（见
// ColabAdmissionForPoolReserved 的注释）。之前一次派发可以在 7 行 colab 上
// 各记一笔、且从不释放，只靠 TTL 兜底，重试速率一高就把槽位门限饱和。
//
// 为什么预留要落文件而不是放内存：调用方（acp-remote / bridge exec）都是一
// 次性进程，每次派发都是新进程；内存计数器跨进程看不见，防不了 herd。
// 文件用 updateJSON 的 flock + 原子重命名，多个一次性进程并发写是安全的；
// TTL 到期自动失效，进程崩溃也不泄漏（最多 60 秒的保守低估）。
package sched

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// InflightTTL 是在途预留的有效期：覆盖一次 Initialize（最长 60 秒超时），
// 到期自动失效；绑定成功后调用方也可显式释放（ReleaseColabInflight）。
const InflightTTL = 60 * time.Second

// —— 在途预留（文件持久化，colab-inflight.json，与 colab-lease.json 同目录）——

// inflightReservation 是一笔在途预留：到期时间 + 该笔声明的 est_mb（MEM-1）。
type inflightReservation struct {
	Expires int64 `json:"expires"`
	EstMB   int64 `json:"est_mb,omitempty"`
	// ID 把预留绑定到一张票据/一次 dispatch：终结时按 ID 精确释放，不会
	// 误放别人的预留。旧文件没有该字段（空串），仍按 TTL 过期处理。
	ID string `json:"id,omitempty"`
	// BaseSessions 是预留时 health 报的活跃会话数基线。health 涨到基线
	// 之上说明这笔预留已经被 health 反映，计数时折掉，避免与 health 的
	// 活跃会话双重扣减；health 没反映时它照常占位。指针区分「基线就是 0」
	// 与「旧条目没有基线」。
	BaseSessions *int64 `json:"base_sessions,omitempty"`
}

// inflightEntry 是一台租约的在途预留：每条预留各有自己的到期时间（一次派发
// 一条）。计数 = 未过期的条数。
//
// MEM-1 双读双写兼容：v2（version=2）写 Reservations（每笔带 est_mb）并继续
// 双写 Expires（只含到期时间），老版本二进制只读 Expires 计数不受影响；读 v1
// 文件（只有 Expires）时由 reservationsOf 合成 est_mb=0 的条目，计数不变、
// MB 合计为 0（安全方向）；更老的 count+expires_at 格式两者皆空，按 0 条处理。
type inflightEntry struct {
	Expires      []int64               `json:"expires"` // 双写：v1 兼容计数
	Reservations []inflightReservation `json:"reservations,omitempty"`
}

// inflightFileVersion 是当前写入的格式版本；读时接受 0/1/2（双读见 reservationsOf）。
const inflightFileVersion = 2

type inflightFile struct {
	Version      int                      `json:"version"`
	Reservations map[string]inflightEntry `json:"reservations"`
	// LastSelected 记录各后端最近一次被池准入选中的时间（unix 秒），与预留
	// 共用同一份文件与同一把 flock 事务。同一进程/并发进程在释放预留后的
	// 短窗口内再次 Choose 时，刚被选过的租约打折，避免会话反复落回同一台
	// （POOL-COLLAPSE-COLABH F2P-3）。窗口外的旧条目读取与写入时清理。
	LastSelected map[string]int64 `json:"last_selected,omitempty"`
}

// reservationsOf 双读一条预留清单：v2 有 Reservations 直接用；v1 只有 Expires
// 时合成 est_mb=0 的条目（计数口径与老版本一致）。
func (e inflightEntry) reservationsOf() []inflightReservation {
	if len(e.Reservations) > 0 {
		return e.Reservations
	}
	out := make([]inflightReservation, 0, len(e.Expires))
	for _, ts := range e.Expires {
		out = append(out, inflightReservation{Expires: ts})
	}
	return out
}

// inflightPath 由租约文件位置推导；租约状态未启用时返回 ""（预留关闭）。
func (s *ColabRuntimeState) inflightPath() string {
	if s == nil || s.LeasePath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.LeasePath), "colab-inflight.json")
}

// InflightCounts 返回各后端未过期的在途预留数。文件缺失/损坏按空处理。
func (s *ColabRuntimeState) InflightCounts(now time.Time) map[string]int {
	out := map[string]int{}
	p := s.inflightPath()
	if p == "" {
		return out
	}
	var f inflightFile
	if readJSON(p, &f) != nil {
		return out
	}
	for name, e := range f.Reservations {
		if n := countUnexpiredRes(e.reservationsOf(), now.Unix()); n > 0 {
			out[name] = n
		}
	}
	return out
}

// InflightReservedMB 返回各后端未过期在途预留的 est_mb 合计（MEM-1 投影准入用）。
// 文件缺失/损坏按空处理；v1 旧格式没有 est_mb，合计为 0。
func (s *ColabRuntimeState) InflightReservedMB(now time.Time) map[string]int64 {
	out := map[string]int64{}
	p := s.inflightPath()
	if p == "" {
		return out
	}
	var f inflightFile
	if readJSON(p, &f) != nil {
		return out
	}
	for name, e := range f.Reservations {
		var sum int64
		for _, r := range e.reservationsOf() {
			if r.Expires > now.Unix() {
				sum += r.EstMB
			}
		}
		if sum > 0 {
			out[name] = sum
		}
	}
	return out
}

// LastSelected 返回最近被池选择过的后端时间表（只含轮转窗口内的条目）。
// 文件缺失/损坏按空处理。
func (s *ColabRuntimeState) LastSelected(now time.Time) map[string]int64 {
	out := map[string]int64{}
	p := s.inflightPath()
	if p == "" {
		return out
	}
	var f inflightFile
	if readJSON(p, &f) != nil {
		return out
	}
	cutoff := now.Unix() - leaseRecentPickWindowS
	for name, ts := range f.LastSelected {
		if ts > cutoff {
			out[name] = ts
		}
	}
	return out
}

// recordPoolPick 在非原子准入路径上记录一次选择（与预留写同一份文件，
// 单独的 flock 事务）。写失败不影响准入，只损失一次轮转提示。
func (s *ColabRuntimeState) recordPoolPick(backend string, now time.Time) error {
	p := s.inflightPath()
	if p == "" || backend == "" {
		return nil
	}
	cutoff := now.Unix() - leaseRecentPickWindowS
	err := updateJSON(p, &inflightFile{Version: inflightFileVersion, Reservations: map[string]inflightEntry{}},
		func(v any) error {
			f := v.(*inflightFile)
			f.Version = inflightFileVersion
			if f.Reservations == nil {
				f.Reservations = map[string]inflightEntry{}
			}
			if f.LastSelected == nil {
				f.LastSelected = map[string]int64{}
			}
			for name, ts := range f.LastSelected {
				if ts <= cutoff {
					delete(f.LastSelected, name)
				}
			}
			f.LastSelected[backend] = now.Unix()
			return nil
		})
	if err == errNoWrite {
		return nil
	}
	return err
}

// leaseRecentPickWindowS 是轮转惩罚窗口（秒）：刚被选中的租约在窗口内
// 再次参与排序时乘 leaseRecentPickPenalty，让并发的顺序派发摊到不同租约。
const leaseRecentPickWindowS = int64(300)

// leaseRecentPickPenalty 是刚被选中租约的得分折扣。
const leaseRecentPickPenalty = 0.9

// applyRecentPickPenalty 对窗口内刚被选中的租约打折（不改变准入阈值）。
func applyRecentPickPenalty(score float64, name string, recent map[string]int64, nowUnix int64) float64 {
	if len(recent) == 0 {
		return score
	}
	if ts, ok := recent[name]; ok && ts > nowUnix-leaseRecentPickWindowS {
		return score * leaseRecentPickPenalty
	}
	return score
}

// countUnexpiredRes 数出未过期的预留条数（每条预留独立到期，不过期的不算）。
func countUnexpiredRes(rs []inflightReservation, nowUnix int64) int {
	n := 0
	for _, r := range rs {
		if r.Expires > nowUnix {
			n++
		}
	}
	return n
}

// pruneExpiredRes 去掉已过期的预留条目（保留各自 est_mb），返回剩余清单。
func pruneExpiredRes(rs []inflightReservation, nowUnix int64) []inflightReservation {
	out := rs[:0]
	for _, r := range rs {
		if r.Expires > nowUnix {
			out = append(out, r)
		}
	}
	return out
}

// unexpiredRes 是 pruneExpiredRes 的非破坏性版本（只读路径用，不改入参）。
func unexpiredRes(rs []inflightReservation, nowUnix int64) []inflightReservation {
	out := make([]inflightReservation, 0, len(rs))
	for _, r := range rs {
		if r.Expires > nowUnix {
			out = append(out, r)
		}
	}
	return out
}

// effectiveInflightRes 把一笔预留清单折算成「还应占位」的条数：
// liveSessions 是 health 当前的活跃会话数，带基线的预留里被 health 反映的
// 部分不再重复计数；没有基线的旧条目无法判断，保守全计（宁可少派不超派）。
func effectiveInflightRes(rs []inflightReservation, liveSessions int64) int {
	noBase := 0
	withBase := 0
	var minBase int64
	hasBase := false
	for _, r := range rs {
		if r.BaseSessions == nil {
			noBase++
			continue
		}
		withBase++
		if !hasBase || *r.BaseSessions < minBase {
			minBase = *r.BaseSessions
			hasBase = true
		}
	}
	out := noBase + withBase
	if hasBase {
		reflected := liveSessions - minBase
		if reflected > 0 {
			if reflected > int64(withBase) {
				reflected = int64(withBase)
			}
			out -= int(reflected)
		}
	}
	return out
}

// ReserveInflight 给某后端记一笔在途 +1（est_mb=0），TTL 内有效。
// 写失败时返回错误，调用方应忽略（预留是尽力而为的防聚集提示，不应阻塞准入）。
func (s *ColabRuntimeState) ReserveInflight(backend string, ttl time.Duration, now time.Time) error {
	return s.ReserveInflightMB(backend, ttl, now, 0)
}

// ReserveInflightMB 给某后端记一笔在途预留（含 est_mb，MEM-1 投影准入用），
// TTL 内有效；与会话数预留同文件同生命周期同路径，双写 v1 计数（Expires）
// 与 v2 清单（Reservations）。写失败时返回错误，调用方应忽略。
func (s *ColabRuntimeState) ReserveInflightMB(backend string, ttl time.Duration, now time.Time, estMB int64) error {
	p := s.inflightPath()
	if p == "" || backend == "" {
		return nil
	}
	if ttl <= 0 {
		ttl = InflightTTL
	}
	return updateJSON(p, &inflightFile{Version: inflightFileVersion, Reservations: map[string]inflightEntry{}},
		func(v any) error {
			f := v.(*inflightFile)
			f.Version = inflightFileVersion
			if f.Reservations == nil {
				f.Reservations = map[string]inflightEntry{}
			}
			// 顺手清掉过期条目，避免文件无限增长（双读后统一按清单清）。
			for name, e := range f.Reservations {
				rs := pruneExpiredRes(e.reservationsOf(), now.Unix())
				if len(rs) == 0 {
					delete(f.Reservations, name)
				} else {
					e.Reservations = rs
					e.Expires = expiresOf(rs)
					f.Reservations[name] = e
				}
			}
			// 每条预留独立到期：新派发只追加一条，不刷新已有条目的 TTL，
			// 计数 = 过去 60 秒内的派发数，不会越积越多。
			e := f.Reservations[backend]
			rs := append(e.reservationsOf(), inflightReservation{Expires: now.Add(ttl).Unix(), EstMB: estMB})
			e.Reservations = rs
			e.Expires = expiresOf(rs)
			f.Reservations[backend] = e
			return nil
		})
}

// expiresOf 从预留清单提炼 v1 双写用的到期时间列表。
func expiresOf(rs []inflightReservation) []int64 {
	out := make([]int64, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Expires)
	}
	return out
}

// ReleaseInflight 给某后端减一笔在途（绑定成功/失败后调用；TTL 会兜底）。
// MEM-1：释放与会话数预留同路径——去掉最早到期的那条预留，其 est_mb
// 随之释放（L3FIX2 释放点一并释放 MB）。
func (s *ColabRuntimeState) ReleaseInflight(backend string) error {
	p := s.inflightPath()
	if p == "" || backend == "" {
		return nil
	}
	return updateJSON(p, &inflightFile{Version: inflightFileVersion, Reservations: map[string]inflightEntry{}},
		func(v any) error {
			f := v.(*inflightFile)
			f.Version = inflightFileVersion
			e, ok := f.Reservations[backend]
			if !ok {
				return errNoWrite
			}
			// 去掉一条（最早到期的那条，即最先记下的那笔预留），est_mb 一并去掉。
			rs := pruneExpiredRes(e.reservationsOf(), time.Now().Unix())
			if len(rs) == 0 {
				return errNoWrite
			}
			rs = rs[1:]
			if len(rs) == 0 {
				delete(f.Reservations, backend)
			} else {
				e.Reservations = rs
				e.Expires = expiresOf(rs)
				f.Reservations[backend] = e
			}
			return nil
		})
}

// ReserveInflightFor 追加一条按 id 绑定的在途预留（ttl 内有效），并记录
// 预留时 health 的活跃会话数 baseSessions：health 反映这笔会话后，
// InflightCountsAt 会把它折掉（不双重扣减）；health 没反映时它照常占位
// （不超派）。id 为空等价于 ReserveInflightMB。
func (s *ColabRuntimeState) ReserveInflightFor(backend, id string, ttl time.Duration, now time.Time, estMB, baseSessions int64) error {
	p := s.inflightPath()
	if p == "" || backend == "" {
		return nil
	}
	if ttl <= 0 {
		ttl = InflightTTL
	}
	base := baseSessions
	return updateJSON(p, &inflightFile{Version: inflightFileVersion, Reservations: map[string]inflightEntry{}},
		func(v any) error {
			f := v.(*inflightFile)
			f.Version = inflightFileVersion
			if f.Reservations == nil {
				f.Reservations = map[string]inflightEntry{}
			}
			pruneInflightLocked(f, now.Unix())
			e := f.Reservations[backend]
			r := inflightReservation{Expires: now.Add(ttl).Unix(), EstMB: estMB, ID: id}
			if id != "" {
				r.BaseSessions = &base
			}
			rs := append(e.reservationsOf(), r)
			e.Reservations = rs
			e.Expires = expiresOf(rs)
			f.Reservations[backend] = e
			return nil
		})
}

// ReleaseInflightFor 按 id 释放一笔预留（id 为空时退回最早的 FIFO 释放）。
// 幂等：该 id 已经不在（已释放/已过期）时返回 false, nil，不报错。
func (s *ColabRuntimeState) ReleaseInflightFor(backend, id string, now time.Time) (bool, error) {
	p := s.inflightPath()
	if p == "" || backend == "" {
		return false, nil
	}
	released := false
	err := updateJSON(p, &inflightFile{Version: inflightFileVersion, Reservations: map[string]inflightEntry{}},
		func(v any) error {
			f := v.(*inflightFile)
			f.Version = inflightFileVersion
			e, ok := f.Reservations[backend]
			if !ok {
				return errNoWrite
			}
			rs := pruneExpiredRes(e.reservationsOf(), now.Unix())
			idx := -1
			if id == "" {
				if len(rs) > 0 {
					idx = 0
				}
			} else {
				for i, r := range rs {
					if r.ID == id {
						idx = i
						break
					}
				}
			}
			if idx < 0 {
				return errNoWrite
			}
			rs = append(rs[:idx], rs[idx+1:]...)
			released = true
			if len(rs) == 0 {
				delete(f.Reservations, backend)
			} else {
				e.Reservations = rs
				e.Expires = expiresOf(rs)
				f.Reservations[backend] = e
			}
			return nil
		})
	return released, err
}

// InflightIDs 返回各后端未过期预留的 id（旧的无 id 预留跳过）。终结释放用。
func (s *ColabRuntimeState) InflightIDs(now time.Time) map[string][]string {
	out := map[string][]string{}
	p := s.inflightPath()
	if p == "" {
		return out
	}
	var f inflightFile
	if readJSON(p, &f) != nil {
		return out
	}
	for name, e := range f.Reservations {
		for _, r := range e.reservationsOf() {
			if r.Expires > now.Unix() && r.ID != "" {
				out[name] = append(out[name], r.ID)
			}
		}
	}
	return out
}

// InflightCountsAt 返回某后端未过期预留的有效条数：health 已反映的会话不再
// 重复扣减（见 effectiveInflightRes）。文件缺失/损坏按 0 处理。
func (s *ColabRuntimeState) InflightCountsAt(backend string, now time.Time, liveSessions int64) int {
	p := s.inflightPath()
	if p == "" || backend == "" {
		return 0
	}
	var f inflightFile
	if readJSON(p, &f) != nil {
		return 0
	}
	e, ok := f.Reservations[backend]
	if !ok {
		return 0
	}
	return effectiveInflightRes(unexpiredRes(e.reservationsOf(), now.Unix()), liveSessions)
}

// pruneInflightLocked 清掉已过期条目，避免文件无限增长（调用方持文件锁）。
func pruneInflightLocked(f *inflightFile, nowUnix int64) {
	for name, e := range f.Reservations {
		rs := pruneExpiredRes(e.reservationsOf(), nowUnix)
		if len(rs) == 0 {
			delete(f.Reservations, name)
		} else {
			e.Reservations = rs
			e.Expires = expiresOf(rs)
			f.Reservations[name] = e
		}
	}
}

// RenewInflight 续期某后端的一笔在途预留：条数不变，只把到期时间往后推。
//
// 为什么需要（ROOTFIX-L3FIX5）：预留的 TTL（60s）是按「一次 Initialize」
// 估的，但一次派发在绑定前还要下工件、推工作区、传 env 文件，实测可以远超
// 60s。TTL 一过，别的派发就看不到这笔在途数——burst 又全挤回同一台（L5R3
// 的 5 个探针全落 colab-e 就是这么来的）。
//
// 实现上不引入预留 ID：同租约的多笔预留互相等价，续期 = 追加一条
// now+ttl、丢掉最早到期的那条，净条数不变（不会越续越多），也不会把别人
// 的预留提前作废。
//
// 返回 false 表示该租约上已经没有这笔预留（过期被清理/已被交还），调用方
// 应重新记账（ReserveInflight）而不是凭空续期。
func (s *ColabRuntimeState) RenewInflight(backend string, ttl time.Duration, now time.Time) (bool, error) {
	p := s.inflightPath()
	if p == "" || backend == "" {
		return false, nil
	}
	if ttl <= 0 {
		ttl = InflightTTL
	}
	renewed := false
	err := updateJSON(p, &inflightFile{Version: inflightFileVersion, Reservations: map[string]inflightEntry{}},
		func(v any) error {
			f := v.(*inflightFile)
			f.Version = inflightFileVersion
			if f.Reservations == nil {
				f.Reservations = map[string]inflightEntry{}
			}
			for name, e := range f.Reservations {
				rs := pruneExpiredRes(e.reservationsOf(), now.Unix())
				if len(rs) == 0 {
					delete(f.Reservations, name)
				} else {
					e.Reservations = rs
					e.Expires = expiresOf(rs)
					f.Reservations[name] = e
				}
			}
			e, ok := f.Reservations[backend]
			rs := e.reservationsOf()
			if !ok || len(rs) == 0 {
				return errNoWrite
			}
			// 条数不变：丢最早到期的一条（保留其 est_mb/ID/基线），追加本次续期的那条。
			kept := rs[0]
			rs = append(rs[1:], inflightReservation{Expires: now.Add(ttl).Unix(), EstMB: kept.EstMB, ID: kept.ID, BaseSessions: kept.BaseSessions})
			e.Reservations = rs
			e.Expires = expiresOf(rs)
			f.Reservations[backend] = e
			renewed = true
			return nil
		})
	return renewed, err
}

// ReleaseColabInflight 是 Manager 上的便捷方法（供调用方在绑定结束后清预留）。
func (m *Manager) ReleaseColabInflight(backend string) {
	if m == nil || m.Colab == nil || backend == "" {
		return
	}
	_ = m.Colab.ReleaseInflight(backend)
}

// RenewColabInflight 是 Manager 上的续期便捷方法（见 RenewInflight）。
func (m *Manager) RenewColabInflight(backend string, now time.Time) bool {
	if m == nil || m.Colab == nil || backend == "" {
		return false
	}
	ok, err := m.Colab.RenewInflight(backend, InflightTTL, now)
	return err == nil && ok
}

// —— 多租约准入 ——

// LiveLeasesForPool 返回 colab 租约文件里能接新会话的租约（旧入口）。
func (s *ColabRuntimeState) LiveLeasesForPool(now time.Time) []ColabLease {
	return s.LiveLeasesForPoolKind(LeaseKindColab, now)
}

// LiveLeasesForPoolKind 返回某类别租约文件里能接新会话的租约：状态
// active/starting、未过期、未 degraded、未 draining。角色不限（active / warm /
// pool 都是服务新会话的角色；role 为空的旧记录也算）。按后端名排序，决策
// 可复现。注意：排空/冷却/槽位/内存/负载等细门限不在这里判，留给
// colabAdmission 按每台的实时健康逐台算。
func (s *ColabRuntimeState) LiveLeasesForPoolKind(kind string, now time.Time) []ColabLease {
	if s == nil {
		return nil
	}
	nowUnix := now.Unix()
	var out []ColabLease
	for _, l := range s.leasesOfKind(kind) {
		if !LeaseLive(l, nowUnix) {
			continue
		}
		out = append(out, l)
	}
	// 决策要可复现：同分租约按名字定序（调用方不再依赖 map 迭代顺序）。
	sort.Slice(out, func(i, j int) bool { return out[i].Backend < out[j].Backend })
	return out
}

// ColabAdmissionForPool 对全部候选租约逐台准入并取最优（P0-3）。
//
// 每台都用 colabAdmission 的全部既有门限（租约/排空/冷却/槽位/内存/负载，
// 阈值不变）；在途预留数从 free 里扣掉；打分按 free_sessions/(1+load_per_cpu)
// （K8s LeastAllocated 的等价物：倾向空闲节点、分散负载）；只有全部不合
// 格才拒绝。选中后记一笔在途预留（60 秒 TTL）。
//
// 调用方（preflight）负责把每台的实时健康探好、装进 Candidate；这里只做
// 决策，不发网络请求。
//
// 返回值不带预留句柄：需要显式释放的调用方（acp-remote 的派发热路径）用
// ColabAdmissionForPoolReserved，否则预留只能靠 60 秒 TTL 过期。
func (m *Manager) ColabAdmissionForPool(cands []Candidate, now time.Time, sessionSlots bool) ColabAdmission {
	adm, _ := m.ColabAdmissionForPoolReserved(cands, now, sessionSlots)
	return adm
}

// ColabAdmissionForPoolReserved 与 ColabAdmissionForPool 相同，但额外返回
// 本决策占用的那笔在途预留对应的后端名（ROOTFIX-L3FIX2）。
//
// 预留的生命周期必须与「一次派发」对齐：调用方拿到 inflight 后，无论绑定
// 成功、失败、取消还是改选别的租约，都要调用 ReleaseColabInflight(inflight)
// 交还这笔预留——绑定成功后会话由执行端健康里的 sessions 计数，预留的使命
// 已经结束；绑定失败则本来就该归还。改动前没有任何调用方释放，失败的
// 重试尝试在同一个 60 秒窗口里不断记账，把 sessions+inflight 抬过
// max_sessions，池准入整池被拒（2026-12-02 事故）。
//
// inflight 为空表示本次决策没有记账（拒绝、预留关闭或写失败）：预留是
// 尽力而为的防聚集提示，写失败不阻塞准入。
func (m *Manager) ColabAdmissionForPoolReserved(cands []Candidate, now time.Time, sessionSlots bool) (ColabAdmission, string) {
	return m.ColabAdmissionForPoolReservedPinMem(cands, now, sessionSlots, nil, "", 0, 0)
}

// ColabAdmissionForPoolReservedPin 是带 PIN-1 pin 的非原子准入入口。
func (m *Manager) ColabAdmissionForPoolReservedPin(cands []Candidate, now time.Time, sessionSlots bool,
	pin *PinLease, pinMode string, pinAffinity float64) (ColabAdmission, string) {
	return m.ColabAdmissionForPoolReservedPinMem(cands, now, sessionSlots, pin, pinMode, pinAffinity, 0)
}

// ColabAdmissionForPoolReservedMB 与 ColabAdmissionForPoolReserved 相同，但额外
// 带 est_mb（MEM-1）：投影准入门用它，选中的预留也按 est_mb 记账。
func (m *Manager) ColabAdmissionForPoolReservedMB(cands []Candidate, now time.Time, sessionSlots bool, estMB int64) (ColabAdmission, string) {
	return m.ColabAdmissionForPoolReservedPinMem(cands, now, sessionSlots, nil, "", 0, estMB)
}

// ColabAdmissionForPoolReservedPinMem 是 PIN+MEM 并集的非原子准入核心：
// pin 语义（strict 过滤/prefer 亲和/代次）与 MEM-1 投影准入同时生效，
// 选中的预留按 estMB 以 v2 清单记账（双写 v1 Expires）。
func (m *Manager) ColabAdmissionForPoolReservedPinMem(cands []Candidate, now time.Time, sessionSlots bool,
	pin *PinLease, pinMode string, pinAffinity float64, estMB int64) (ColabAdmission, string) {
	// 与原子 claim 同一道门：两系列 admission 的候选集口径必须一致。
	cands = probePassedCandidates(cands)
	label := poolLabel(cands)
	if m == nil {
		return ColabAdmission{Admitted: false, Reason: label + " pool: scheduler not initialized", Code: WaitReasonLeaseUnknown}, ""
	}
	if len(cands) == 0 {
		return ColabAdmission{Admitted: false, Reason: label + " pool: no lease candidates", Code: WaitReasonLeaseUnknown}, ""
	}
	var inflight map[string]int
	var reservedMB map[string]int64
	var recent map[string]int64
	if m.Colab != nil {
		inflight = m.Colab.InflightCounts(now)
		reservedMB = m.Colab.InflightReservedMB(now)
		recent = m.Colab.LastSelected(now)
	}
	res := m.poolDecidePinMemRecent(cands, inflight, reservedMB, estMB, now, sessionSlots, pin, pinMode, pinAffinity, recent)
	if len(res.admitted) == 0 {
		return res.rejection(len(cands)), ""
	}
	best := res.admitted[0]
	reserved := ""
	if m.Colab != nil {
		// 尽力而为：写失败也不阻塞准入（防聚集降级为无预留）。只有真写进去
		// 的那一笔才算“持有”，交还时不会误扣别人的预留。
		if err := m.Colab.ReserveInflightMB(best.cand.Name, InflightTTL, now, estMB); err == nil {
			reserved = best.cand.Name
		}
		_ = m.Colab.recordPoolPick(best.cand.Name, now)
	}
	adm := best.adm
	adm.Reason = poolBestReason(adm.Reason, len(res.admitted), best.score)
	if res.pinNote != "" {
		adm.Reason = res.pinNote + "；" + adm.Reason
	}
	return adm, reserved
}

// ColabAdmissionForPoolClaim 是对并发 burst 真正安全的准入：读在途、打分、
// 记预留三步在同一把文件锁里完成（ROOTFIX-L3FIX5）。
//
// 为什么必须原子：ColabAdmissionForPoolReserved 是「先读 InflightCounts、
// 再决策、最后写 ReserveInflight」三步。N 个一次性进程（codeg 一次批量派
// N 条会话就是 N 个 acp-remote）同时进来时，每个都读到 0 在途，于是每个
// 都算出同一台最优——预留只对“串行”派发生效。L5R3 的 5 个探针全落 colab-e
// （DIST {"colab-e":5}）就是这种 herd：所有进程都在同一瞬间看见空闲池。
//
// 这里把决策放进 updateJSON 的临界区（flock + 原子重命名）：并发派发被
// 文件锁串行化，后到的一定能看到前面刚记下的在途数，打分因此递减，N 条
// 会话自然摊到多台租约上。
//
// 与 ColabAdmissionForPoolReserved 的契约一致：返回的 inflight 句柄必须由
// 调用方在绑定结束时交还（ReleaseColabInflight），写失败时句柄为空。
func (m *Manager) ColabAdmissionForPoolClaim(cands []Candidate, now time.Time, sessionSlots bool) (ColabAdmission, string) {
	return m.ColabAdmissionForPoolClaimPinMem(cands, now, sessionSlots, nil, "", 0, 0)
}

// ColabAdmissionForPoolClaimPin 是带 PIN-1 pin 的原子 claim 入口：pin 非空且
// 合法时 strict 过滤候选 / prefer 加亲和奖励（语义见 poolDecidePinMem），其余
// 与 ColabAdmissionForPoolClaim 逐字一致（同一把文件锁内读在途+打分+记预留）。
func (m *Manager) ColabAdmissionForPoolClaimPin(cands []Candidate, now time.Time, sessionSlots bool,
	pin *PinLease, pinMode string, pinAffinity float64) (ColabAdmission, string) {
	return m.ColabAdmissionForPoolClaimPinMem(cands, now, sessionSlots, pin, pinMode, pinAffinity, 0)
}

// ColabAdmissionForPoolClaimMB 是带 est_mb 的原子 claim（MEM-1）：读在途计数与
// MB 预留合计、投影准入打分、记一笔带 est_mb 的预留，同一把文件锁完成。
func (m *Manager) ColabAdmissionForPoolClaimMB(cands []Candidate, now time.Time, sessionSlots bool, estMB int64) (ColabAdmission, string) {
	return m.ColabAdmissionForPoolClaimPinMem(cands, now, sessionSlots, nil, "", 0, estMB)
}

// ColabAdmissionForPoolClaimPinMem 是 PIN+MEM 并集的原子 claim 核心：同一把
// 文件锁内读在途计数与 MB 合计、做 pin 过滤/亲和与 MEM 投影打分、记一笔带
// estMB 的 v2 预留。pin 落点/代次语义与 MEM 投影门同时生效，互不回退。
func (m *Manager) ColabAdmissionForPoolClaimPinMem(cands []Candidate, now time.Time, sessionSlots bool,
	pin *PinLease, pinMode string, pinAffinity float64, estMB int64) (ColabAdmission, string) {
	// 候选集只含探活通过的后端：离线租约在 dash 置灰可见，但不排队等它上线。
	cands = probePassedCandidates(cands)
	if m == nil || m.Colab == nil {
		return m.ColabAdmissionForPoolReservedPinMem(cands, now, sessionSlots, pin, pinMode, pinAffinity, estMB)
	}
	p := m.Colab.inflightPath()
	if p == "" {
		// 租约状态未启用（无租约文件）：预留本来就关闭了，退回非原子路径。
		return m.ColabAdmissionForPoolReservedPinMem(cands, now, sessionSlots, pin, pinMode, pinAffinity, estMB)
	}
	if len(cands) == 0 {
		return ColabAdmission{Admitted: false, Reason: poolLabel(cands) + " pool: no lease candidates", Code: WaitReasonLeaseUnknown}, ""
	}
	var adm ColabAdmission
	reserved := ""
	err := updateJSON(p, &inflightFile{Version: inflightFileVersion, Reservations: map[string]inflightEntry{}},
		func(v any) error {
			f := v.(*inflightFile)
			f.Version = inflightFileVersion
			if f.Reservations == nil {
				f.Reservations = map[string]inflightEntry{}
			}
			if f.LastSelected == nil {
				f.LastSelected = map[string]int64{}
			}
			pickCutoff := now.Unix() - leaseRecentPickWindowS
			for name, ts := range f.LastSelected {
				if ts <= pickCutoff {
					delete(f.LastSelected, name)
				}
			}
			// 顺手清过期条目，让「看见的在途」与真实持有对齐。
			counts := make(map[string]int, len(f.Reservations))
			reservedMB := make(map[string]int64, len(f.Reservations))
			for name, e := range f.Reservations {
				rs := pruneExpiredRes(e.reservationsOf(), now.Unix())
				if len(rs) == 0 {
					delete(f.Reservations, name)
					continue
				}
				var sum int64
				for _, r := range rs {
					sum += r.EstMB
				}
				e.Reservations = rs
				e.Expires = expiresOf(rs)
				f.Reservations[name] = e
				counts[name] = len(rs)
				reservedMB[name] = sum
			}
			res := m.poolDecidePinMemRecent(cands, counts, reservedMB, estMB, now, sessionSlots, pin, pinMode, pinAffinity, f.LastSelected)
			if len(res.admitted) == 0 {
				adm = res.rejection(len(cands))
				// 拒绝不记账（没有中标租约，也就没有要交还的东西）。
				return errNoWrite
			}
			best := res.admitted[0]
			e := f.Reservations[best.cand.Name]
			rs := append(e.reservationsOf(), inflightReservation{Expires: now.Add(InflightTTL).Unix(), EstMB: estMB})
			e.Reservations = rs
			e.Expires = expiresOf(rs)
			f.Reservations[best.cand.Name] = e
			adm = best.adm
			adm.Reason = poolBestReason(adm.Reason, len(res.admitted), best.score)
			if res.pinNote != "" {
				adm.Reason = res.pinNote + "；" + adm.Reason
			}
			reserved = best.cand.Name
			f.LastSelected[best.cand.Name] = now.Unix()
			return nil
		})
	if err != nil {
		// 文件锁/IO 失败：退回非原子决策（防聚集降级），不阻塞派发。
		return m.ColabAdmissionForPoolReservedPinMem(cands, now, sessionSlots, pin, pinMode, pinAffinity, estMB)
	}
	return adm, reserved
}

// poolScored 是一台通过准入的候选租约及其得分。
//
// cost 是广义成本派发的分项（影子模式）；默认关时 Score==OldScore，
// 排序仍走 poolScore，行为与现行逐字一致。
type poolScored struct {
	adm   ColabAdmission
	cand  Candidate
	score float64
	cost  CostBreakdown
}

// poolOutcome 是一次池决策的结果（通过者已排序，或全部被拒的明细）。
type poolOutcome struct {
	label             string
	admitted          []poolScored
	rejects           []string
	rejectCode        string
	cooldowns         map[string]int64
	overflowState     string
	overflowFailures  int
	overflowThreshold int
	overflowEvidence  string
	// pinNote 是 PIN-1 pin 判定记录（strict 过滤/代次失效/prefer 降级/probe
	// 观测），由调用方打日志；不参与准入与排序。
	pinNote string
}

// poolLabel 返回这组池候选的类别名（colab/kaggle/modelscope），用于拒绝文案。
// 空候选集默认 colab（保持旧文案）。
func poolLabel(cands []Candidate) string {
	for _, c := range cands {
		if k := c.LeaseKind(); k != "" {
			return k
		}
	}
	return LeaseKindColab
}

// rejection 把全部被拒的明细拼成一条准入结论。
func (o poolOutcome) rejection(n int) ColabAdmission {
	code := o.rejectCode
	if code == "" {
		code = WaitReasonLeaseUnknown
	}
	label := o.label
	if label == "" {
		label = LeaseKindColab
	}
	reason := fmt.Sprintf("%s pool: all %d leases rejected: %s", label, n, strings.Join(o.rejects, "; "))
	if o.pinNote != "" {
		reason = o.pinNote + "；" + reason
	}
	return ColabAdmission{
		Admitted:          false,
		Reason:            reason,
		Code:              code,
		PoolCooldowns:     o.cooldowns,
		OverflowState:     o.overflowState,
		OverflowFailures:  o.overflowFailures,
		OverflowThreshold: o.overflowThreshold,
		OverflowEvidence:  o.overflowEvidence,
	}
}

// poolDecide 是无 pin 的旧入口（行为与改动前逐字一致）。
func (m *Manager) poolDecide(cands []Candidate, inflight map[string]int, now time.Time, sessionSlots bool) poolOutcome {
	return m.poolDecidePinMem(cands, inflight, nil, 0, now, sessionSlots, nil, "", 0)
}

// poolDecidePin 对候选逐台准入并按分数降序排序（PIN-1 pin 感知版）。纯函数：
// 不发网络请求、不写文件，在途数由调用方传入。
//
// pin 非空且合法时：
//   - strict：候选集先按 pin 过滤（backend/runtime_id/代次三者命中才留下），
//     未命中的候选记入 rejects 并带 pin 原因码；硬门（colabAdmission 全部门限）
//     照常——门不过的 pin 目标同样进 rejects，整池被拒时拒绝原因与码都带 pin；
//   - prefer：候选全留，命中 pin 的候选由 PinAffinityOf 算出亲和奖励写进
//     Candidate.PinAffinity（成本项，见 costdispatch）；代次不符时奖励为 0，
//     pin 失效降级为普通池选（pinNote 记录降级原因，由调用方打日志）；
//   - probe：只在 pinNote 记录判定，不过滤、不加奖励。
func (m *Manager) poolDecidePin(cands []Candidate, inflight map[string]int, now time.Time,
	sessionSlots bool, pin *PinLease, pinMode string, pinAffinity float64) poolOutcome {
	return m.poolDecidePinMem(cands, inflight, nil, 0, now, sessionSlots, pin, pinMode, pinAffinity)
}

// poolDecideMem 是带 MEM-1 投影准入的版本：reservedMB 是各后端在途预留的
// est_mb 合计，estMB 是本次会话的画像 est；每台候选在内存门上额外做
// 「已用 + 预留合计 + 本次 est」的投影判定。
func (m *Manager) poolDecideMem(cands []Candidate, inflight map[string]int, reservedMB map[string]int64, estMB int64, now time.Time, sessionSlots bool) poolOutcome {
	return m.poolDecidePinMem(cands, inflight, reservedMB, estMB, now, sessionSlots, nil, "", 0)
}

// poolDecidePinMem 是 PIN+MEM 并集的纯函数决策核心：pin strict 过滤/
// prefer 亲和（代次校验不回退）之后，每台候选再过 MEM-1 投影准入门
// （colabAdmissionMem，est/reserved 为 0 时不触发，与旧行为一致）。
func (m *Manager) poolDecidePinMem(cands []Candidate, inflight map[string]int, reservedMB map[string]int64, estMB int64, now time.Time,
	sessionSlots bool, pin *PinLease, pinMode string, pinAffinity float64) poolOutcome {
	return m.poolDecidePinMemRecent(cands, inflight, reservedMB, estMB, now, sessionSlots, pin, pinMode, pinAffinity, nil)
}

// poolDecidePinMemRecent 在 poolDecidePinMem 之上接收最近选择时间表 recent
// （unix 秒），对窗口内刚被选中的租约应用轮转折扣。纯函数，不写文件。
func (m *Manager) poolDecidePinMemRecent(cands []Candidate, inflight map[string]int, reservedMB map[string]int64, estMB int64, now time.Time,
	sessionSlots bool, pin *PinLease, pinMode string, pinAffinity float64, recent map[string]int64) poolOutcome {
	// 别名重复台（colab/colab-e、kaggle 三名两台）只按 instance+boot 算一次，
	// 否则同一台机器的内存在候选集里被算两遍。
	cands = DedupeCandidates(cands)
	out := poolOutcome{label: poolLabel(cands)}
	// pinCode 是 strict 候选过滤（pin 面）产生的原因码，与逐台硬门的候选级
	// 原因码（out.rejectCode）分开收集，只在没有任何候选级码时才回退使用。
	// 否则「候选集里先过滤掉一台非 pin 租约」就会把 pin_mismatch 钉成主因，
	// 遮蔽 pin 目标真正的硬门码——直调 poolDecidePinMem（未经
	// FilterLeasesForPinStrict 预过滤的多候选池）时 MEM 投影压力码
	// resource_pressure_mem 被遮蔽就是这么来的（D1）。这与 decide.go 的
	// waitReasonPriority 一致：pin 码只是候选过滤的附加因，优先级垫底。
	pinCode := ""
	if pin != nil && pin.Valid() {
		switch pinMode {
		case PinModeStrict:
			kept := make([]Candidate, 0, 1)
			for _, c := range cands {
				l := m.pinLeaseOf(c)
				if ok, why := pinLeaseMatch(*pin, l); ok {
					kept = append(kept, c)
					continue
				} else {
					code := WaitReasonPinMismatch
					if strings.Contains(why, "generation") {
						code = WaitReasonPinGeneration
					}
					out.rejects = append(out.rejects, fmt.Sprintf("%s: pin 过滤未命中（%s）", c.Name, why))
					// 代次不符比单纯不命中更具体：同批多个未命中时取代次码。
					if code == WaitReasonPinGeneration || pinCode == "" {
						pinCode = code
					}
				}
			}
			cands = kept
			if len(cands) == 0 {
				out.pinNote = fmt.Sprintf("strict pin %s：候选集全部被过滤（代次/租约不符）", pin.String())
				out.rejectCode = pinCode
				return out
			}
			out.pinNote = fmt.Sprintf("strict pin %s：候选集缩为 %d 台", pin.String(), len(cands))
		case PinModePrefer:
			for i := range cands {
				l := m.pinLeaseOf(cands[i])
				if bonus, ok := PinAffinityOf(l, *pin, pinAffinity); ok {
					cands[i].PinAffinity = bonus
				} else if _, why := pinLeaseMatch(*pin, l); why != "" {
					out.pinNote = fmt.Sprintf("prefer pin %s 失效（%s），降级普通池选", pin.String(), why)
				}
			}
		case PinModeProbe:
			hit := 0
			for _, c := range cands {
				if ok, _ := pinLeaseMatch(*pin, m.pinLeaseOf(c)); ok {
					hit++
				}
			}
			out.pinNote = fmt.Sprintf("probe pin %s：命中 %d/%d 台（仅观测）", pin.String(), hit, len(cands))
		}
	}
	for _, c := range cands {
		n := inflightForAliases(inflight, c)
		// 在途数折进 Sessions：槽位门限（colabAdmission 内）与打分都按
		// “已用 + 在途”算，burst 里后到的派发自动避开刚被占的租约。
		adj := c
		adj.Sessions = c.Sessions + int64(n)
		rmb := reservedForAliases(reservedMB, c)
		adm := m.colabAdmissionMem(adj, now, sessionSlots, estMB, rmb)
		if adm.OverflowState != "" && adm.OverflowState != OverflowStateNone {
			if out.overflowState == "" || OverflowStateRank(adm.OverflowState) > OverflowStateRank(out.overflowState) ||
				(adm.OverflowState == out.overflowState && adm.OverflowFailures > out.overflowFailures) {
				out.overflowState = adm.OverflowState
				out.overflowFailures = adm.OverflowFailures
				out.overflowThreshold = adm.OverflowThreshold
				out.overflowEvidence = adm.OverflowEvidence
			}
		}
		if !adm.Admitted {
			out.rejects = append(out.rejects, fmt.Sprintf("%s: %s", c.Name, adm.Reason))
			if adm.CooldownUntil > 0 {
				if out.cooldowns == nil {
					out.cooldowns = make(map[string]int64)
				}
				out.cooldowns[adm.Lease.Backend] = adm.CooldownUntil
			}
			if out.rejectCode == "" && adm.Code != "" {
				out.rejectCode = adm.Code
			}
			continue
		}
		ps := poolScored{adm: adm, cand: c, score: poolScore(c, n)}
		if m.costDispatchEnabled() {
			// 广义成本开启时亲和奖励作为新成本项在 costScore 内计入
			// （CostBreakdown.PinAffinityBonus，H2 公式本体其它项不动）。
			ps.cost = costScore(c, n, now)
			ps.score = ps.cost.Score
		} else if c.PinAffinity > 0 {
			// 影子关时仍走现行 poolScore 口径，亲和奖励直接叠加在分数上，
			// 保证 prefer 模式在影子关时也生效（量级同样可配、默认保守）。
			ps.score += c.PinAffinity
		}
		ps.score = applyRecentPickPenalty(ps.score, c.Name, recent, now.Unix())
		out.admitted = append(out.admitted, ps)
	}
	sort.SliceStable(out.admitted, func(i, j int) bool {
		ri, rj := OverflowStateRank(out.admitted[i].adm.OverflowState), OverflowStateRank(out.admitted[j].adm.OverflowState)
		if ri != rj {
			return ri < rj
		}
		if out.admitted[i].score != out.admitted[j].score {
			return out.admitted[i].score > out.admitted[j].score
		}
		if out.admitted[i].adm.RemainingS != out.admitted[j].adm.RemainingS {
			return out.admitted[i].adm.RemainingS > out.admitted[j].adm.RemainingS
		}
		return out.admitted[i].cand.Name < out.admitted[j].cand.Name
	})
	// 候选级硬门码优先；只有它们全都不出码（例如整池只剩 pin 过滤这一层）
	// 时才回退到 pin 面的码，避免 pin_mismatch 遮蔽 MEM/租约等硬门原因。
	if out.rejectCode == "" {
		out.rejectCode = pinCode
	}
	return out
}

// poolBestReason 给中标结论补上池视图（台数、得分），便于日志排障。
func poolBestReason(reason string, n int, score float64) string {
	return fmt.Sprintf("%s（pool 最优：%d 台通过，score=%.2f）", reason, n, score)
}

// poolScore 按 free_sessions/(1+load_per_cpu) 打分：空闲越多、负载越低，
// 分越高。inflight 是该租约的在途预留数，从 free 里扣掉。
//
// 没有会话容量信号（MaxSessions/FreeSessions 均为 0）时不能直接按负载排：
// 那样在途预留就完全不参与决策，一批同时到达的派发会全落负载最低的那台
// （L5R3 的 DIST {"colab-e":5}）。这里把在途数乘进分母，保底让「刚被占的
// 租约」分数下降，burst 因此能摊开。
// leasePreference 是池排序的轻度在用加权：已有会话（Sessions>0）的租约
// ×1.05，其余一律 ×1.0。
//
// POOL-COLLAPSE-COLABH（F2P-2）修复：旧实现还给老租约 ×1.15（年龄≥900s）、
// 给空闲新租约 ×0.8，叠加后一台老忙租约（×1.15×1.05）比一台更多空闲槽位的
// 新租约高 1.51x，所有会话持续塌到 colab-h。年龄不代表当前可服务性，且会
// 让新上线租约永远拿不到会话；租约年龄与空闲新租约都不得再调整得分。
// 该系数只影响候选排序，准入阈值（colabPoolPolicy）完全不变。
func leasePreference(c Candidate, now int64) float64 {
	kind := c.Kind
	if kind == "" {
		kind = c.RuntimeKind
	}
	if kind != LeaseKindColab {
		return 1.0
	}
	if c.Sessions > 0 {
		return 1.05
	}
	return 1.0
}

func poolScore(c Candidate, inflight int) float64 {
	return poolScoreAt(c, inflight, time.Now().Unix())
}

func poolScoreAt(c Candidate, inflight int, now int64) float64 {
	var free int64 = -1
	if c.MaxSessions > 0 {
		free = int64(c.MaxSessions) - c.Sessions - int64(inflight)
	} else if c.FreeSessions > 0 {
		free = int64(c.FreeSessions) - int64(inflight)
	}
	loadPerCPU := 0.0
	if c.CPU > 0 {
		loadPerCPU = c.Load1 / float64(c.CPU)
	}
	var score float64
	if free < 0 {
		// 无容量信号：仍把在途数乘进分母，让 burst 里后到的派发避开刚被
		// 占的租约（否则预留对打分完全不起作用）。
		score = 1.0 / ((1.0 + loadPerCPU) * (1.0 + float64(inflight)))
	} else {
		score = float64(free) / (1.0 + loadPerCPU)
	}
	return score * leasePreference(c, now)
}

// pinLeaseOf 由候选反查其租约元数据（PIN-1 代次校验用）：优先从租约状态里
// 按 kind+名字+runtime_id 取完整租约（含 generation）；查不到时退回用候选
// 自带字段拼一条（generation 为 0，走 EffectiveGeneration 回退）。
func (m *Manager) pinLeaseOf(c Candidate) ColabLease {
	kind := c.LeaseKind()
	if m != nil && m.Colab != nil && kind != "" {
		if l, ok := m.Colab.LeaseForKind(kind, c.Name, c.RuntimeID); ok {
			return l
		}
	}
	return ColabLease{
		Backend:     c.Name,
		Kind:        kind,
		ID:          c.RuntimeID,
		Status:      c.LeaseStatus,
		ExpiresAt:   c.LeaseExpiresAt,
		Accelerator: c.Accelerator,
	}
}
