package executor

// 本文件是 executors.json（`bridge executor apply` 的摘要文件）的对账清理。
//
// 背景（DASH-IDENTITY，2026-12-14）：该文件只有 `bridge executor apply`
// 一个写入端，而且没有定时器——12-09 18:36 之后再没人跑过 apply，于是：
//   - 12-10 已移除的 prized 条目一直留着，dash 按其中的 backend_url
//     （19021）探活，把复用了该端口的 kaggle-balsercamps-3 当成 prized 展示；
//   - 12-10 才接入的 kaggle-balsercamps{,-3,-4,-5} 五槽从未写入。
//
// 结论（见 reports/dash-backend-identity-20261214.md）：dash 不再把这个
// 摘要当卡片事实来源（改读 executors/ 策略目录 + backends.json +
// relay-status 三源合并），但摘要文件仍会被 CLI（ls/drift）读到，残留必须
// 由代码路径清理——不允许手删控制面文件。

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// PrunedEntry 是一条被对账删除的注册表条目（调用的面板侧据此记审计）。
type PrunedEntry struct {
	Name       string `json:"name"`
	PolicyPath string `json:"policy_path,omitempty"`
	Reason     string `json:"reason"`
}

// PruneState 对账清理 executors.json，返回被删除的条目（按名字升序）。
//
// 删除规则（任一命中即删）：
//   - policy_path 指向的策略文件已不存在（策略删了，摘要却还在）；
//   - keep != nil 且 keep(name) 为 false（调用方给出「executors/ 目录 ∪
//     backends.json」的保留集，摘要里多出来的条目就是残留）。
//
// policy_path 为空的老条目（apply 早期版本没写该字段）不按「缺失」处理：
// 空不等于文件没了，交回 keep 判定，避免把有效条目误删。
//
// 幂等：没有可删条目时一个字节都不写，可以每轮采集都跑。文件损坏时返回
// 错误且绝不改写——宁可暂时不清理，也不能把摘要清空。
func PruneState(path string, keep func(name string) bool, now time.Time) ([]PrunedEntry, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var st stateFile
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", path, err)
	}
	if len(st.Executors) == 0 {
		return nil, nil
	}
	var pruned []PrunedEntry
	for name, e := range st.Executors {
		pp := strings.TrimSpace(e.PolicyPath)
		reason := ""
		if pp != "" {
			if _, statErr := os.Stat(pp); statErr != nil {
				if os.IsNotExist(statErr) {
					reason = "policy_path 不存在: " + pp
				} else {
					reason = "policy_path 不可读: " + pp
				}
			}
		}
		if reason == "" && keep != nil && !keep(name) {
			reason = "不在 executors/ 目录与 backends.json 任一来源中"
		}
		if reason == "" {
			continue
		}
		delete(st.Executors, name)
		pruned = append(pruned, PrunedEntry{Name: name, PolicyPath: pp, Reason: reason})
	}
	if len(pruned) == 0 {
		return nil, nil
	}
	sort.Slice(pruned, func(i, j int) bool { return pruned[i].Name < pruned[j].Name })
	st.Version = stateVersion
	st.Updated = now.Unix()
	if err := writeJSONAtomic(path, st); err != nil {
		return nil, err
	}
	return pruned, nil
}
