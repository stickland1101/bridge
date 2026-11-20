package proto

// SysInfo 是执行端的主机画像，由 GET /v1/sysinfo 返回。
//
// 放在 proto 而不是各自包里，是因为 server 要产出、client 要消费、
// cmd 还要为 local 后端自己拼一份——三处共用同一份定义，字段才不会漂移。
//
// 为什么执行端要吐这些：分流之后重活都跑在远端，"本机监控面板"看不到远端，
// 而 OOM（退出码 137）恰恰发生在远端容器里。把这几个数拉回控制面，
// 选路前就能判断这台机器还能不能接活。
type SysInfo struct {
	OK        bool    `json:"ok"`
	Name      string  `json:"name"`
	Host      string  `json:"host"`
	UptimeS   int64   `json:"uptime_s"`
	Load1     float64 `json:"load1"`
	Load5     float64 `json:"load5"`
	Load15    float64 `json:"load15"`
	CPU       int     `json:"cpu"`
	MemTotalM int64   `json:"mem_total_mb"`
	MemAvailM int64   `json:"mem_avail_mb"`
	MemUsedP  float64 `json:"mem_used_pct"`
	SwapTotal int64   `json:"swap_total_mb"`
	SwapUsedM int64   `json:"swap_used_mb"`
	DiskPath  string  `json:"disk_path"`
	DiskTotal int64   `json:"disk_total_mb"`
	DiskUsed  int64   `json:"disk_used_mb"`
	DiskUsedP float64 `json:"disk_used_pct"`

	// 会话 HOME 所在分区（容器里是 /tmp 这个 tmpfs）。
	// pi 的会话文件、认证文件、编译缓存都写在这里：写满会 ENOSPC，pi 直接
	// 以 code=1 退出，控制面只看到「空回复」。所以选路前必须能看见这块盘。
	HomePath  string  `json:"home_path"`
	HomeTotal int64   `json:"home_total_mb"`
	HomeUsed  int64   `json:"home_used_mb"`
	HomeFree  int64   `json:"home_free_mb"`
	HomeUsedP float64 `json:"home_used_pct"`
	Procs     int     `json:"procs"`

	// —— 以下为面板需要的扩展画像（HostPanel 的"资源趋势/内存详情/磁盘与网络"）——
	CPUPct      float64 `json:"cpu_pct"` // 全部核平均使用率，按两次采样差值算
	MemUsedM    int64   `json:"mem_used_mb"`
	MemBuffersM int64   `json:"mem_buffers_mb"`
	MemCachedM  int64   `json:"mem_cached_mb"`
	NetRxBps    int64   `json:"net_rx_bps"` // 累计非 loopback 网卡速率（字节/秒）
	NetTxBps    int64   `json:"net_tx_bps"`
	ZramTotalM  int64   `json:"zram_total_mb"`
	ZramUsedM   int64   `json:"zram_used_mb"`
	Kernel      string  `json:"kernel"`
	OS          string  `json:"os"`
	CPUModel    string  `json:"cpu_model"`

	// ErrText 只在客户端侧有意义（拉取失败的原因），不参与序列化。
	ErrText string `json:"-"`
}

// Proc 是一个进程快照行（面板"进程"表）。
//
// Cmd 在产出前已做脱敏：token/secret/password/pat 之类的值会被替换成 ***，
// 因为这张表会进浏览器、也会进日志。
type Proc struct {
	PID    int     `json:"pid"`
	PPID   int     `json:"ppid"`
	User   string  `json:"user"`
	CPUPct float64 `json:"cpu"`
	RSSM   int64   `json:"rss_mb"`
	ETimes int64   `json:"etimes"` // 已运行秒数
	Cmd    string  `json:"cmd"`
	Agent  bool    `json:"agent"` // 识别为 Agent/AI 编码助手进程
}

// Procs 是 GET /v1/procs 的响应。
type Procs struct {
	OK      bool   `json:"ok"`
	Name    string `json:"name"`
	Host    string `json:"host"`
	TS      int64  `json:"ts"`
	Total   int    `json:"total"` // 进程总数（未截断）
	List    []Proc `json:"list"`
	ErrText string `json:"-"`
}
