package proto

// SessionInfo 是执行端一条会话的生命周期快照（GET /v1/sessions 的一行）。
//
// 不含恢复令牌：列表只用于观察与管理，凭它接不回任何会话。
type SessionInfo struct {
	ID        string `json:"id"`
	State     string `json:"state"` // QUEUED | ACTIVE | SUSPENDED | EXITED
	Resumable bool   `json:"resumable"`
	PID       int    `json:"pid,omitempty"`
	Cwd       string `json:"cwd"`
	Cmd       string `json:"cmd,omitempty"` // 已脱敏、已截断
	CreatedAt int64  `json:"created_at"`    // unix 秒；排队中的会话是入队时间
	AgeS      int64  `json:"age_s"`

	Attached   bool  `json:"attached"`
	Frozen     bool  `json:"frozen,omitempty"`       // 已 SIGSTOP 冻结（等重连，不占槽位）
	Attaches   int   `json:"attaches"`               // 累计接入次数；>1 说明重连过
	DetachedS  int64 `json:"detached_s,omitempty"`   // SUSPENDED 已持续多久
	GraceLeftS int64 `json:"grace_left_s,omitempty"` // 距离被回收还剩多久

	OutSeq   uint64 `json:"out_seq"`   // 已产生的输出帧数
	OutAcked uint64 `json:"out_acked"` // 客户端已确认到的帧
	OutBytes int    `json:"out_bytes"` // 输出环当前占用
	StdinOff uint64 `json:"stdin_off"` // 已收下的 stdin 字节数

	ExitCode *int `json:"exit_code,omitempty"` // EXITED 时给出
	QueuePos int  `json:"queue_pos,omitempty"` // QUEUED 时的排队位置

	// 最近一次应用层心跳携带的工具状态（7414 帧扩展）。旧客户端不发时为空。
	CurrentTool   string `json:"current_tool,omitempty"`
	ToolCallID    string `json:"tool_call_id,omitempty"`
	ToolElapsedMS int64  `json:"tool_elapsed_ms,omitempty"`
	WaitingToken  string `json:"waiting_token,omitempty"`
	HeartbeatAt   int64  `json:"heartbeat_at,omitempty"` // unix ms
}

// Sessions 是 GET /v1/sessions 的响应。
type Sessions struct {
	OK      bool          `json:"ok"`
	Name    string        `json:"name"`
	Host    string        `json:"host"`
	TS      int64         `json:"ts"`
	Max     int           `json:"max"`     // 会话槽位上限
	Running int           `json:"running"` // 已占槽位（ACTIVE + SUSPENDED）
	Queued  int           `json:"queued"`
	GraceS  int           `json:"grace_s"` // detach 宽限期；0 表示断开即回收
	List    []SessionInfo `json:"list"`
	ErrText string        `json:"-"`
}
