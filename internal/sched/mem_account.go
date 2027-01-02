package sched

import (
	"strings"

	"github.com/stickland1101/bridge/internal/kit"
)

// memAccount 是一次准入使用的内存口径。Known=false 表示 UNKNOWN：
// 缺失、过期或既没有 cgroup 硬限也没有可信的 meminfo。调用方必须保守放行，
// 不能把 UNKNOWN 当成 0 去拒绝。
type memAccount struct {
	TotalMB int64
	AvailMB int64
	UsedMB  int64
	// Source: cgroup | meminfo | stale | unknown
	Source string
	Known  bool
}

// candidateMemAccount 决定用哪套内存数字做准入：
//  1. 帧过期（MemStale）→ UNKNOWN（旧值不可用于拒绝）；
//  2. cgroup 读到了且 memory.high/max 有实测硬限 → total=硬限、
//     used=working(anon+kernel)、avail=硬限-working；
//  3. 否则退回执行端自报的 meminfo total/avail（旧行为）；
//  4. 都没有 → UNKNOWN。
//
// 这里不引入任何新的估算帽：cgroup 的值是内核实测，meminfo 是旧口径。
func candidateMemAccount(c Candidate) memAccount {
	if c.MemStale {
		return memAccount{Source: "stale"}
	}
	if c.CgroupKnown {
		limit := c.MemHighMB
		if limit <= 0 {
			limit = c.MemMaxMB
		}
		if limit > 0 {
			avail := limit - c.MemWorkingMB
			if avail < 0 {
				avail = 0
			}
			return memAccount{
				TotalMB: limit, AvailMB: avail, UsedMB: c.MemWorkingMB,
				Source: "cgroup", Known: true,
			}
		}
	}
	if c.MemTotalMB > 0 && c.MemAvailMB > 0 {
		return memAccount{
			TotalMB: c.MemTotalMB, AvailMB: c.MemAvailMB,
			UsedMB: c.MemTotalMB - c.MemAvailMB,
			Source: "meminfo", Known: true,
		}
	}
	return memAccount{Source: "unknown"}
}

// candidateIdentityKey 是去重身份：instance_id + boot_id 必须都已知才算
// 同一台。任一缺失就返回空（UNKNOWN 不等于同一台，宁可不合并）。
func candidateIdentityKey(c Candidate) string {
	inst := strings.TrimSpace(c.InstanceID)
	boot := strings.TrimSpace(c.BootID)
	if inst == "" || boot == "" {
		return ""
	}
	return "instance=" + inst + "|boot=" + boot
}

// DedupeCandidates 按 instance_id+boot_id 合并别名重复台。backend 名只是
// 别名，不参与身份判断。保留规则确定性：优先内存口径更可信的一行，其次
// 总内存更大，最后名字字典序更小；被合并的名字进 Aliases。
func DedupeCandidates(cands []Candidate) []Candidate {
	out := make([]Candidate, 0, len(cands))
	index := make(map[string]int, len(cands))
	for _, c := range cands {
		key := candidateIdentityKey(c)
		if key == "" {
			out = append(out, c)
			continue
		}
		if i, ok := index[key]; ok {
			out[i] = mergeSameMachine(out[i], c)
			continue
		}
		index[key] = len(out)
		out = append(out, c)
	}
	return out
}

func mergeSameMachine(keep, dup Candidate) Candidate {
	if candidateMemRank(dup) > candidateMemRank(keep) ||
		(candidateMemRank(dup) == candidateMemRank(keep) && dup.Name < keep.Name) {
		keep, dup = dup, keep
	}
	keep.Aliases = appendAliasIfNew(keep.Aliases, keep.Name, dup.Name)
	for _, a := range dup.Aliases {
		keep.Aliases = appendAliasIfNew(keep.Aliases, keep.Name, a)
	}
	return keep
}

// appendAliasIfNew appends alias unless it is the keeper's own name or
// already present (kit.ContainsString, exact match).
func appendAliasIfNew(aliases []string, keepName, alias string) []string {
	if alias != keepName && !kit.ContainsString(aliases, alias) {
		return append(aliases, alias)
	}
	return aliases
}

// candidateMemRank 越大表示内存口径越可信：cgroup 硬限 > 普通数字 > 未知。
func candidateMemRank(c Candidate) int {
	acct := candidateMemAccount(c)
	switch {
	case acct.Known && acct.Source == "cgroup":
		return 3
	case acct.Known:
		return 2
	case acct.Source == "stale":
		return 0
	default:
		return 1
	}
}

// CgroupTrusted 判断执行端上报的 cgroup 数字是否可信。readable 非 nil 时
// 以显式标志为准（新执行端）；旧执行端只有真报了非零数字才可信。
func CgroupTrusted(readable *bool, workingMB, highMB, maxMB int64) bool {
	if readable != nil {
		return *readable
	}
	return workingMB > 0 || highMB > 0 || maxMB > 0
}

// inflightForAliases 把同一台机器所有 backend 别名的在途会话数合计：
// 去重后只保留一个名字，但别名名下真实派发的会话不能丢。
func inflightForAliases(m map[string]int, c Candidate) int {
	if m == nil {
		return 0
	}
	n := m[c.Name]
	for _, a := range c.Aliases {
		n += m[a]
	}
	return n
}

// reservedForAliases 同上，合计在途 MB 预留。
func reservedForAliases(m map[string]int64, c Candidate) int64 {
	if m == nil {
		return 0
	}
	n := m[c.Name]
	for _, a := range c.Aliases {
		n += m[a]
	}
	return n
}
