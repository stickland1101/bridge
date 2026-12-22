package dash

// 本文件是服务器执行端卡片的「身份合成」层（DASH-IDENTITY B/C/D/E）。
//
// 事实来源从「executors.json（apply 摘要）+ relay-status」改成三源合并：
//
//	executors/ 策略目录   配置事实：kind/provider/roots/sessions/端口
//	backends.json         派发事实：后端名与 URL（调度器实际用的那份）
//	relay-status.json     运行事实：group/成员/后端监听地址
//
// 为什么废弃 executors.json 作为卡片来源：它只由 `bridge executor apply`
// 写，而且没有任何定时器（12-09 之后就没再写过），必然越放越旧；把它和
// 上面三个「有进程持续写/有人持续维护」的来源并列，等于每次都要先怀疑
// 数据是不是假的。清理仍然保留（internal/executor.PruneState），只是面板
// 不再依赖它，避免出现「修写入端 + 又要跟手改 backends.json 打架」的双写。
//
// 展示层三条纪律：
//  1. 同一 backend_url 只出一张卡，名字取执行端自报的 health.name（真实
//     注册名）；其余名字进 aliases，只展示，不参与排障判定，也不影响调度。
//  2. health.name 与卡片名不一致 = 端口已被别的执行端复用：绝不按旧名显示
//     在线，标 identity_mismatch + degraded。
//  3. kind/副标题缺失时按「能取到哪个用哪个」回填，并区分 not_reported 与
//     not_applicable；真的什么都没有才留空（前端显示 unknown）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/stickland1101/bridge/internal/backendname"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/executor"
)

// 元数据缺口原因：前端据此区分「等上报」与「本来就没有」，
// 不再把两者都画成 unknown。
const (
	MetaNotReported    = "not_reported"
	MetaNotApplicable  = "not_applicable"
	metaFieldRuntimeID = "runtime_id"
	metaFieldHost      = "host"
	metaFieldKind      = "runtime_kind"
	metaFieldAccount   = "account"
)

// MetaGap 是卡片上一个仍未知/不适用的展示字段。
type MetaGap struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// policyCard 是策略文件里与展示相关的只读子集。
//
// 刻意不调用 executor.LoadDir/Load：那里会做 Validate（要求 token 文件可读、
// 30 字符以上）。一份策略的密钥掉了不该让整页服务器卡消失——面板是排障
// 界面，必须降级而不是空白。因此这里只解析 JSON，坏文件跳过并留下名字。
type policyCard struct {
	Name        string
	Kind        string
	Provider    string
	Region      string
	Size        string
	Roots       []string
	MaxSessions int
	LeaseFile   string
	BackendPort int
	RelayPort   int
	ProxyPort   int
	Priority    int
	Path        string
	ModUnix     int64
}

type policyCardFile struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Provider string   `json:"provider"`
	Region   string   `json:"region"`
	Size     string   `json:"size"`
	Roots    []string `json:"roots"`
	Sessions struct {
		Max int `json:"max"`
	} `json:"sessions"`
	Listen struct {
		Backend int `json:"backend"`
		Relay   int `json:"relay"`
	} `json:"listen"`
	LeaseFile string `json:"lease_file"`
	ProxyPort int    `json:"proxy_port"`
	Priority  int    `json:"priority"`
}

// loadPolicyCards 读取 executors/ 目录下的策略摘要（只读、容错），
// 同时返回目录里最新的 mtime（新鲜度展示用）。
func loadPolicyCards(dir string) (map[string]*policyCard, int64) {
	out := map[string]*policyCard{}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return out, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, 0
	}
	var newest int64
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		// 与 executor.LoadDir 一致：只认 *.json；`.bak.*`/`.disabled-*` 之类的
		// 备份/禁用文件不是策略，不能合成卡片（prized.json.bak 就是这种情况）。
		if !strings.HasSuffix(name, ".json") || strings.Contains(name, ".bak") {
			continue
		}
		path := filepath.Join(dir, name)
		raw, err := os.ReadFile(path)
		if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
			continue
		}
		var f policyCardFile
		if err := json.Unmarshal(raw, &f); err != nil {
			continue
		}
		n := strings.TrimSpace(f.Name)
		if n == "" {
			n = strings.TrimSuffix(name, ".json")
		}
		pc := &policyCard{
			Name:        n,
			Kind:        strings.ToLower(strings.TrimSpace(f.Kind)),
			Provider:    strings.ToLower(strings.TrimSpace(f.Provider)),
			Region:      strings.TrimSpace(f.Region),
			Size:        strings.TrimSpace(f.Size),
			Roots:       append([]string{}, f.Roots...),
			MaxSessions: f.Sessions.Max,
			LeaseFile:   strings.TrimSpace(f.LeaseFile),
			BackendPort: f.Listen.Backend,
			RelayPort:   f.Listen.Relay,
			ProxyPort:   f.ProxyPort,
			Priority:    f.Priority,
			Path:        path,
		}
		if st, err := ent.Info(); err == nil {
			pc.ModUnix = st.ModTime().Unix()
			if pc.ModUnix > newest {
				newest = pc.ModUnix
			}
		}
		out[n] = pc
	}
	return out, newest
}

// policyURL 返回策略声明的本机后端地址：colab 走 proxy_port（热轮转的稳定
// 入口），其余走 listen.backend。端口为 0 时返回空串。
func (p *policyCard) policyURL() string {
	if p == nil {
		return ""
	}
	port := p.BackendPort
	if p.ProxyPort > 0 {
		port = p.ProxyPort
	}
	if port <= 0 {
		return ""
	}
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

// serverSource 是一台服务器执行端的合成输入。
type serverSource struct {
	name       string
	url        string
	kind       string // 配置 kind（策略优先，其次 backends.json）
	roots      []string
	maxSession int
	priority   int
	policy     *policyCard
	inBackends bool
	inRelay    bool
	updated    int64
}

// residentKind 报告配置是否明确声明了常驻型（空 kind 的 legacy 策略按契约
// 也是 resident，见 executor.Policy.IsResidentRuntime）。
func (s *serverSource) residentKind() bool {
	switch s.kind {
	case executor.KindPlain, executor.KindResident:
		return true
	}
	return false
}

// serverGroupKey 是「一台执行端一张卡」的分组键：URL 是运行事实，优先；
// 没有 URL 时退回 canonical 身份，避免 agent / unicom-win / unicom 各算一张。
func serverGroupKey(name, url string) string {
	if u := strings.TrimSpace(url); u != "" {
		return u
	}
	return "\x00" + backendname.Canonical(name)
}

// canonicalName 在同一 backend_url 的多个注册名里挑一个「代表名」：
// 策略里有名字（配置事实）优先，其次 backends.json（派发事实），再其次
// relay 成员；同级按字典序，保证每轮结果稳定（不会因 map 顺序抖动）。
func canonicalName(srcs map[string]*serverSource, names []string) string {
	best := ""
	bestRank := 1 << 30
	for _, n := range names {
		s := srcs[n]
		rank := 3
		if s != nil {
			switch {
			case s.policy != nil:
				rank = 0
			case s.inBackends:
				rank = 1
			case s.inRelay:
				rank = 2
			}
		}
		// 同一来源层内优先 canonical 拼写；legacy 别名只做兼容读取。
		if backendname.IsAlias(n) {
			rank++
		}
		if rank < bestRank || (rank == bestRank && (best == "" || n < best)) {
			best, bestRank = n, rank
		}
	}
	return best
}

// resolveRuntimeKind 回填卡片运行时类型（E）。返回 (kind, gapReason)：
// gapReason 非空表示前端应显示「未上报/不适用」而不是 unknown。
func resolveRuntimeKind(src *serverSource, h client.Health) (string, string) {
	if k := normalizeRuntimeKind(h.RuntimeKind); k != "" {
		return k, ""
	}
	if src != nil {
		if k := normalizeRuntimeKind(src.kind); k != "" {
			return k, ""
		}
		// 空 kind 的策略/后端点按契约就是常驻型（legacy agent），不是未知。
		if src.policy != nil || src.inBackends {
			return executor.KindResident, MetaNotReported
		}
	}
	return "", MetaNotReported
}

// normalizeRuntimeKind 统一运行时类型写法；空串保持空串。
func normalizeRuntimeKind(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "plain" {
		return executor.KindResident
	}
	return k
}

// applyServerMeta 把身份/运行时元数据贴到卡片上，并记录缺口原因（E）。
//
// 缺口按「卡片最终有没有值」算，不只看本次 health：探活分级下有些轮次不
// 真发包，沿用上轮值的一轮不能凭空冒出一条“未上报”。
func applyServerMeta(card *Backend, src *serverSource, h client.Health) {
	if card == nil {
		return
	}
	card.MetaUnknown = nil
	kind, kindGap := resolveRuntimeKind(src, h)
	if kind == "" {
		kind = normalizeRuntimeKind(card.RuntimeKind) // 上轮已回填过就沿用
	}
	card.RuntimeKind = kind
	if kind == "" {
		card.MetaUnknown = append(card.MetaUnknown, MetaGap{Field: metaFieldKind, Reason: kindGap})
	}

	if h.Host != "" {
		card.Host = h.Host
	}
	if card.Host == "" {
		card.MetaUnknown = append(card.MetaUnknown, MetaGap{Field: metaFieldHost, Reason: MetaNotReported})
	}
	if h.RuntimeID != "" {
		card.RuntimeID = h.RuntimeID
	}
	if card.RuntimeID == "" {
		// 常驻设备没有租约实例 id 这个概念：明确「不适用」，别画成未知。
		reason := MetaNotReported
		if kind != "" && !isLeasedKind(kind) {
			reason = MetaNotApplicable
		}
		card.MetaUnknown = append(card.MetaUnknown, MetaGap{Field: metaFieldRuntimeID, Reason: reason})
	}
	if card.Account == "" {
		// /v1/health 不上报账号：常驻设备本来没有账号，租约型要去租约卡看。
		reason := MetaNotReported
		if kind != "" && !isLeasedKind(kind) {
			reason = MetaNotApplicable
		}
		card.MetaUnknown = append(card.MetaUnknown, MetaGap{Field: metaFieldAccount, Reason: reason})
	}
	if src != nil {
		if card.Region == "" {
			card.Region = src.policy.regionOr("")
		}
		if card.Size == "" && src.policy != nil {
			card.Size = src.policy.Size
		}
		if card.ProviderKind == "" && src.policy != nil {
			card.ProviderKind = src.policy.Provider
		}
	}
	sortMetaGaps(card.MetaUnknown)
}

// regionOr 取策略 region（policy 可能为 nil）。
func (p *policyCard) regionOr(fallback string) string {
	if p == nil || p.Region == "" {
		return fallback
	}
	return p.Region
}

// providerOr 取策略 provider（policy 可能为 nil）。
func (p *policyCard) providerOr(fallback string) string {
	if p == nil || p.Provider == "" {
		return fallback
	}
	return p.Provider
}

// isLeasedKind 报告该运行时是否带租约（kaggle/colab/modelscope/leased）。
func isLeasedKind(kind string) bool {
	switch kind {
	case executor.KindColab, executor.KindKaggle, executor.KindModelScope, executor.KindLeased:
		return true
	}
	return false
}

func sortMetaGaps(gaps []MetaGap) {
	sort.Slice(gaps, func(i, j int) bool { return gaps[i].Field < gaps[j].Field })
}

// identityVerdict 判定「端口上应答的执行端」与「卡片名」是否同一台（D）。
//
// 返回 mismatch=true 时卡片不得以旧名显示在线：端口已被复用，旧名只剩
// 历史意义。healthName 为空（执行端不上报）不算不匹配——那是「未上报」，
// 已经由 MetaUnknown 表达，不能因为字段缺失就整卡降级。
func identityVerdict(cardName string, h client.Health, ok bool) (healthName string, mismatch bool) {
	if !ok {
		return "", false
	}
	healthName = strings.TrimSpace(h.Name)
	if healthName == "" {
		return "", false
	}
	if backendname.Equal(healthName, cardName) {
		return healthName, false
	}
	return healthName, true
}

// applyIdentityMismatch 把不匹配状态落实到卡片：撤销在线、给出可读原因。
// 判定与展示分开，方便单测只测判定。
func applyIdentityMismatch(card *Backend, healthName string) {
	card.HealthName = healthName
	card.IdentityMismatch = true
	card.Online = false
	card.OnlineSource = ""
	card.ProbeOK = false
	// 探活本身成功（端口有人应答），但这台卡片的设备并不在线：
	// OK 保持 false，让主徽标显示离线，另外用 degraded + state 说明原因。
	card.OK = false
	card.Degraded = true
	card.State = "identity_mismatch"
	card.StateText = "端口上的执行端自报 " + healthName + "，不是 " + card.Name +
		"（该名字已无对应执行端，端口可能被复用）"
	card.Err = card.StateText
	card.Serviceable = false
	card.FreeSessions = 0
}
