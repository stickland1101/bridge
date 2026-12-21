package relayctl

// 本文件是 relay-control.json 的对账清理（DASH-IDENTITY-A）。
//
// 控制文件是「期望状态」，relay 只会读，因此删掉的 group 在 relay 侧只是
// 回到默认（启用）——但残留的控制项会误导面板与运维：12-09 为 prized 建的
// 18883 group 一直留在文件里，而 relay-status 早已没有这个 group。
// 清理条件必须是「域已经不存在」+「记录超龄」两条同时成立：只按其中一条会
// 删掉「刚写完控制项、relay 还没来得及回报」的合法条目。

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// PrunedGroup 是一条被清理的 group 控制项。
type PrunedGroup struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// PruneStale 删除「relay 已不再上报 + 记录超龄」的 group 控制项。
// live 为 nil 表示拿不到 relay 视界（relay-status 缺失/过期）：此时一个都
// 不删——「没上报」不等于「已不存在」。没有可删条目不写文件。
func PruneStale(path string, live func(id string) bool, maxAge time.Duration, now time.Time) ([]PrunedGroup, error) {
	if strings.TrimSpace(path) == "" || live == nil {
		return nil, nil
	}
	ctl, err := LoadControl(path)
	if err != nil {
		return nil, err
	}
	var stale []PrunedGroup
	for id, g := range ctl.Groups {
		if live(id) {
			continue
		}
		updated := g.Updated
		if updated <= 0 {
			// 没时间戳的控制项（手写/旧版本）：不猜，留给人工。
			continue
		}
		age := now.Sub(time.Unix(updated, 0))
		if maxAge > 0 && age <= maxAge {
			continue
		}
		stale = append(stale, PrunedGroup{
			ID:     id,
			Reason: fmt.Sprintf("relay-status 已无该 group，控制项停留 %s", age.Round(time.Minute)),
		})
	}
	if len(stale) == 0 {
		return nil, nil
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].ID < stale[j].ID })
	drop := make(map[string]bool, len(stale))
	for _, s := range stale {
		drop[s.ID] = true
	}
	err = UpdateControl(path, func(f *ControlFile) error {
		for id := range drop {
			delete(f.Groups, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stale, nil
}
