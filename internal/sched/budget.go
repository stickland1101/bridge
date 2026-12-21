// 加权 MB 预算 + CPU 核预算（MEM-C-1）。
package sched

import (
	"fmt"
	"strings"
)

type WeightedDemand struct {
	MemMB    int64
	CPUCores float64
}

func (p Policy) WeightedDemand(agent, lane string, declaredMB int64) WeightedDemand {
	return WeightedDemand{MemMB: p.ProfileEstMB(agent, lane, declaredMB), CPUCores: p.CPUCores(agent, lane)}
}

const (
	BudgetRejectMem = "resource_pressure_mem"
	BudgetRejectCPU = "resource_pressure_cpu"
)

type WeightedBudgetResult struct {
	Allowed         bool
	Reason          string
	Message         string
	MemCostMB       int64
	MemAvailMB      int64
	MemReserveMB    int64
	MemProjectedMB  int64
	CPUCost         float64
	CPUAvailable    int
	CPUUsed         float64
	CPULimit        float64
	CPUProjected    float64
	FailOpen        bool
	FailOpenReasons []string
}

// liveWeightedCPU 从实时 /proc 扫描口径估算已落地会话占用的加权核数。
func (p Policy) liveWeightedCPU(usage LocalUsage) float64 {
	var total float64
	for agent, n := range usage.CLIByAgent {
		if n > 0 {
			total += float64(n) * p.CPUCores(agent, "")
		}
	}
	if usage.CLIByAgent == nil && usage.CLICount > 0 {
		total += float64(usage.CLICount) * p.CPUCores("", "")
	}
	if usage.AdapterCount > 0 {
		total += float64(usage.AdapterCount) * p.CPUCores("", "")
	}
	return total
}

// CheckWeightedBudget 检查一次准入是否越过加权 MB / CPU 核预算。
func (p Policy) CheckWeightedBudget(usage LocalUsage, reservedCPU float64, agent, lane string, declaredMB int64) WeightedBudgetResult {
	d := p.WeightedDemand(agent, lane, declaredMB)
	res := WeightedBudgetResult{
		Allowed: true, MemCostMB: d.MemMB, MemAvailMB: usage.MemAvailMB,
		MemReserveMB: p.Local.MemReserveMB, CPUCost: d.CPUCores, CPUAvailable: usage.CPU,
	}
	if usage.MemAvailMB <= 0 {
		res.FailOpen = true
		res.FailOpenReasons = append(res.FailOpenReasons, "mem_unknown")
		res.MemProjectedMB = -1
	} else {
		base := usage.MemAvailMB - p.Local.MemReserveMB
		res.MemProjectedMB = base - d.MemMB
		if res.MemProjectedMB < 0 {
			res.Allowed = false
			res.Reason = BudgetRejectMem
			res.Message = fmt.Sprintf("加权内存投影 %dMB（余量 %dMB − reserve %dMB − 本次 %dMB）< 0",
				res.MemProjectedMB, usage.MemAvailMB, p.Local.MemReserveMB, d.MemMB)
		}
	}
	if p.Local.CPUBudgetCores > 0 {
		res.CPULimit = p.Local.CPUBudgetCores
		res.CPUUsed = p.liveWeightedCPU(usage) + reservedCPU
		if usage.CPU <= 0 {
			res.FailOpen = true
			res.FailOpenReasons = append(res.FailOpenReasons, "cpu_unknown")
			res.CPUProjected = -1
		} else {
			res.CPUProjected = res.CPUUsed + d.CPUCores
			if res.CPUProjected > res.CPULimit {
				res.Allowed = false
				if res.Reason == "" {
					res.Reason = BudgetRejectCPU
					res.Message = fmt.Sprintf("加权 CPU 核投影 %.2f（已用 %.2f + 本次 %.2f）> 预算 %.2f",
						res.CPUProjected, res.CPUUsed, d.CPUCores, res.CPULimit)
				}
			}
		}
	} else {
		res.CPULimit = 0
		res.CPUProjected = -1
	}
	return res
}

func joinFailOpenReasons(reasons []string) string {
	if len(reasons) == 0 {
		return ""
	}
	return strings.Join(reasons, ",")
}
