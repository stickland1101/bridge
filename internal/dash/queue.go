package dash

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/stickland1101/bridge/internal/sysprobe"
)

// QueueItem 是 heavy-queue 里的一个等待/运行条目。
type QueueItem struct {
	PID      int    `json:"pid"`
	Cmd      string `json:"cmd"`
	ElapsedS int64  `json:"elapsed_s"`
}

// QueueState 是串行闸门（heavy-queue）的只读视图。
//
// heavy-queue 是既有服务（:8899 背后的 heavy_queue.py），它用 queue_rules.conf
// 决定"哪些命令要排队"，并把状态写到 queue_state.json。面板只读这个文件，
// 不参与决策：调度归它，展示归我，两边不互相绑死。
type QueueState struct {
	Available bool `json:"available"`
	// Missing 表示状态文件不存在（ENOENT），用于区分"这台机器没部署 heavy-queue"
	// 与"文件在但读不了/解析不了"。前者前端直接隐藏卡片，后者继续报错。
	Missing       bool        `json:"missing,omitempty"`
	Path          string      `json:"path"`
	Enabled       bool        `json:"enabled"`
	MaxConcurrent int         `json:"max_concurrent"`
	Running       []QueueItem `json:"running"`
	Queued        []QueueItem `json:"queued"`
	RunningN      int         `json:"running_n"`
	QueuedN       int         `json:"queued_n"`
	TS            string      `json:"ts"`
	Err           string      `json:"err"`
}

// queueFile 对应 heavy_queue.py 写出的 queue_state.json。
type queueFile struct {
	TS            string          `json:"ts"`
	Enabled       bool            `json:"enabled"`
	MaxConcurrent int             `json:"max_concurrent"`
	Running       json.RawMessage `json:"running"`
	Queued        json.RawMessage `json:"queued"`
	Counts        struct {
		Running int `json:"running"`
		Queued  int `json:"queued"`
	} `json:"counts"`
}

// queueEntry 兼容 heavy_queue.py 的字段（pid/cmd/since）。
// since 是进程的 starttime（开机以来的 tick 数），不是时间戳。
type queueEntry struct {
	PID   int    `json:"pid"`
	Cmd   string `json:"cmd"`
	Since int64  `json:"since"`
}

// readQueue 读取闸门状态。path 为空时返回"未配置"，不当作错误。
func readQueue(path string) QueueState {
	q := QueueState{Path: path, Running: []QueueItem{}, Queued: []QueueItem{}}
	if path == "" {
		q.Err = "未配置 -queue-state"
		return q
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		q.Err = err.Error()
		// 只有"文件不存在"才当作未部署；权限、IO、目录等错误仍需在面板上报出来，
		// 否则真正的配置错误会被静默吞掉。
		q.Missing = errors.Is(err, fs.ErrNotExist)
		return q
	}
	var f queueFile
	if err := json.Unmarshal(raw, &f); err != nil {
		q.Err = "解析 queue_state.json 失败: " + err.Error()
		return q
	}
	q.Available = true
	q.Enabled = f.Enabled
	q.MaxConcurrent = f.MaxConcurrent
	q.TS = f.TS
	q.Running = parseQueueList(f.Running)
	q.Queued = parseQueueList(f.Queued)
	q.RunningN = len(q.Running)
	q.QueuedN = len(q.Queued)
	if f.Counts.Running > q.RunningN {
		q.RunningN = f.Counts.Running
	}
	if f.Counts.Queued > q.QueuedN {
		q.QueuedN = f.Counts.Queued
	}
	return q
}

// parseQueueList 解析条目数组。
//
// 两个必须做的处理：
//  1. 脱敏 —— 排队的命令里经常带 github_pat / API key（实测就有），
//     面板会把命令渲染进浏览器，不能原样透出；
//  2. 截断 —— 有的命令带了整段 heredoc，直接塞进页面会把布局撑爆。
func parseQueueList(raw json.RawMessage) []QueueItem {
	out := []QueueItem{}
	if len(raw) == 0 || string(raw) == "null" {
		return out
	}
	var ents []queueEntry
	if err := json.Unmarshal(raw, &ents); err != nil {
		return out
	}
	up := uptimeSeconds()
	for _, e := range ents {
		var elapsed int64
		if e.Since > 0 && up > 0 {
			// since 是 starttime（开机以来 100Hz tick），与 uptime 同一时间基准
			if v := int64(up) - e.Since/100; v > 0 {
				elapsed = v
			}
		}
		out = append(out, QueueItem{
			PID:      e.PID,
			Cmd:      clip(sysprobe.SanitizeCmd(strings.Join(strings.Fields(e.Cmd), " ")), 120),
			ElapsedS: elapsed,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ElapsedS > out[j].ElapsedS })
	return out
}

func uptimeSeconds() float64 {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(raw))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

// clip 按 rune 截断，避免把多字节字符切成半个。
func clip(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
