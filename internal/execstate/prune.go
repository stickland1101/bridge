package execstate

// 本文件是 executor-dead.json 的对账清理（DASH-IDENTITY-A）。
//
// relay 只会往里写死亡标记、从不删除：执行端换名/下线后旧标记永远留着，
// 面板与运维脚本把「12-10 prized 已死」当成当前事实。清理规则：
//   - 名字已不在任何来源（executors/ 策略目录、backends.json、relay 成员）；
//   - 或者标记本身超龄（超过 StaleAfter，所有消费者早已忽略它，留着只是噪音）。
//
// 写入必须与 relay 的 updateDead 共用 path+".lock"（withLock），否则面板的
// 清理会和 relay 的标记写入互相覆盖。

import (
	"sort"
	"strings"
	"time"
)

// PrunedMark 是一条被清理的死亡标记。
type PrunedMark struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// PruneStale 删除失效的死亡标记，返回被删条目（按名字升序）。
//
// keep 为 nil 表示「不按名字判残留」（调用方拿不到可信来源时只按年龄清理）。
// maxAge<=0 时用 StaleAfter。没有可删条目时不写文件（幂等）。
func PruneStale(path string, keep func(name string) bool, maxAge time.Duration, now time.Time) ([]PrunedMark, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	if maxAge <= 0 {
		maxAge = StaleAfter
	}
	var pruned []PrunedMark
	err := withLock(path, func() error {
		f, err := loadDeadFile(path)
		if err != nil {
			return err
		}
		for name, m := range f.Executors {
			reason := ""
			if keep != nil && !keep(name) {
				reason = "执行端已不在 executors/ 目录、backends.json 或 relay 成员中"
			} else if m.DeadAtUnix > 0 && now.Sub(time.Unix(m.DeadAtUnix, 0)) > maxAge {
				reason = "死亡标记超过 " + maxAge.String() + "，消费者已忽略"
			}
			if reason == "" {
				continue
			}
			delete(f.Executors, name)
			pruned = append(pruned, PrunedMark{Name: name, Reason: reason})
		}
		if len(pruned) == 0 {
			return nil
		}
		sort.Slice(pruned, func(i, j int) bool { return pruned[i].Name < pruned[j].Name })
		return writeDeadFile(path, f)
	})
	if err != nil {
		return nil, err
	}
	return pruned, nil
}
