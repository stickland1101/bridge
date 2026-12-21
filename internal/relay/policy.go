package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 本文件把 gugu 的沙箱防线借成 relay 包内的三个小对象：声明白名单、
// staged 凭据指纹、按工具单项收权 + 在飞 lane 原地降级。它们只是策略
// 原语，没有新审批层、没有新服务，也不改变 relay 的转发架构。

var (
	// ErrSandboxDenied 表示声明白名单拒绝；错误里带具体缺哪条声明。
	ErrSandboxDenied = errors.New("sandbox-denied")
	// ErrCredentialMismatch 表示 staged 凭据指纹/来源与同意的不一致。
	ErrCredentialMismatch = errors.New("credential-fingerprint-mismatch")
)

// Declaration 是 lane 的沙箱边界声明。Source 必须写清声明来源（任务书、
// 规则文件或配置路径），Tools/Domains 是“明确允许”的全集：没写进来的
// 一律拒绝，不能静默跳过。
type Declaration struct {
	Source  string
	Tools   []string
	Domains []string
}

// SandboxFailure 是可定位的拒绝原因：Source + Field + Value 能直接指出
// 是哪条声明缺了。
type SandboxFailure struct {
	Code   string // tool-not-declared | domain-not-declared | declaration-missing
	Field  string // tools[] | domains[] | declaration.source
	Value  string
	Source string
	Reason string
}

func (f SandboxFailure) Error() string {
	return fmt.Sprintf("sandbox-denied code=%s field=%s value=%s declaration=%s reason=%s",
		f.Code, f.Field, f.Value, f.Source, f.Reason)
}

func (f SandboxFailure) Is(target error) bool { return target == ErrSandboxDenied }

func normTool(s string) string   { return strings.ToLower(strings.TrimSpace(s)) }
func normDomain(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// CheckTool 校验工具是否在声明白名单里。声明源为空也显式失败。
func (d Declaration) CheckTool(tool string) error {
	name := normTool(tool)
	if strings.TrimSpace(d.Source) == "" {
		return SandboxFailure{
			Code: "declaration-missing", Field: "declaration.source", Value: name,
			Reason: "lane declaration source is empty",
		}
	}
	for _, t := range d.Tools {
		if normTool(t) == name {
			return nil
		}
	}
	return SandboxFailure{
		Code: "tool-not-declared", Field: "tools[]", Value: name, Source: d.Source,
		Reason: fmt.Sprintf("tool %q is not declared in tools[]", name),
	}
}

// CheckDomain 校验 URL 主机是否可访。支持 example.com 精确匹配与
// *.example.com 后缀匹配；没有声明 domains[] 时任何 URL 都不放行。
func (d Declaration) CheckDomain(raw string) error {
	if !strings.Contains(raw, "://") {
		return nil // 不是 URL，不属于域名面
	}
	if strings.TrimSpace(d.Source) == "" {
		return SandboxFailure{
			Code: "declaration-missing", Field: "declaration.source", Value: raw,
			Reason: "lane declaration source is empty",
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return SandboxFailure{
			Code: "domain-not-declared", Field: "domains[]", Value: raw, Source: d.Source,
			Reason: "URL cannot be parsed",
		}
	}
	host := normDomain(u.Hostname())
	if host == "" {
		return SandboxFailure{
			Code: "domain-not-declared", Field: "domains[]", Value: raw, Source: d.Source,
			Reason: "URL has no host",
		}
	}
	for _, want := range d.Domains {
		want = normDomain(want)
		if strings.HasPrefix(want, "*.") {
			suffix := strings.TrimPrefix(want, "*.")
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				return nil
			}
			continue
		}
		if host == want {
			return nil
		}
	}
	return SandboxFailure{
		Code: "domain-not-declared", Field: "domains[]", Value: host, Source: d.Source,
		Reason: fmt.Sprintf("host %q is not declared in domains[]", host),
	}
}

// CheckArguments 递归检查工具参数里出现的 URL；未声明域名一律显式报错。
func (d Declaration) CheckArguments(v any) error {
	switch x := v.(type) {
	case string:
		return d.CheckDomain(x)
	case map[string]any:
		for _, item := range x {
			if err := d.CheckArguments(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range x {
			if err := d.CheckArguments(item); err != nil {
				return err
			}
		}
	}
	return nil
}

// CredentialFingerprint 是“同意过的指纹 vs 装进去的指纹”对账用的快照。
// Source 是声明的来源路径，SHA256 是文件字节的 SHA-256 hex（不记录明文）。
// Repo/Branch/ExpiresAt 是作用域与寿命（LANE-GITCRED-HYGIENE-20261214 / Step2）：
// 声明必须落到“单仓（可选单分支）+ 到期时间”，否则指纹对上了也只是“同一份
// 未授权的凭据”。三者都缺省时退化为旧的“只比指纹/来源”行为，保持兼容。
type CredentialFingerprint struct {
	Source    string `json:"source"`
	SHA256    string `json:"sha256"`
	Repo      string `json:"repo,omitempty"`
	Branch    string `json:"branch,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// ErrCredentialScope 表示凭据落在声明的仓/分支之外。
var ErrCredentialScope = errors.New("credential-scope-mismatch")

// FingerprintFile 只读地算 staged 凭据指纹。
func FingerprintFile(path string) (CredentialFingerprint, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CredentialFingerprint{}, err
	}
	sum := sha256.Sum256(raw)
	return CredentialFingerprint{Source: filepath.Clean(path), SHA256: hex.EncodeToString(sum[:])}, nil
}

// CredentialMismatch 描述指纹或被换源的具体差异（只回显哈希，不回显凭据）。
type CredentialMismatch struct {
	DeclaredSource string
	ActualSource   string
	DeclaredSHA256 string
	ActualSHA256   string
	Reason         string
}

func (m CredentialMismatch) Error() string {
	return fmt.Sprintf("%s declared_source=%s actual_source=%s declared_sha256=%s actual_sha256=%s reason=%s",
		ErrCredentialMismatch, m.DeclaredSource, m.ActualSource,
		m.DeclaredSHA256, m.ActualSHA256, m.Reason)
}

func (m CredentialMismatch) Is(target error) bool { return target == ErrCredentialMismatch }

// VerifyStagedCredential 在使用 staged 凭据前核对指纹与来源；换了内容或
// 换了路径都拒用，返回的错误可直接对账。
func VerifyStagedCredential(path string, expected CredentialFingerprint) error {
	actual, err := FingerprintFile(path)
	if err != nil {
		return CredentialMismatch{
			DeclaredSource: expected.Source, DeclaredSHA256: expected.SHA256,
			Reason: fmt.Sprintf("cannot read staged credential: %v", err),
		}
	}
	wantSource := filepath.Clean(expected.Source)
	if expected.SHA256 == "" || wantSource == "." {
		return CredentialMismatch{ActualSource: actual.Source, ActualSHA256: actual.SHA256,
			Reason: "declared credential fingerprint/source is empty"}
	}
	if actual.SHA256 != expected.SHA256 || actual.Source != wantSource {
		return CredentialMismatch{
			DeclaredSource: wantSource, ActualSource: actual.Source,
			DeclaredSHA256: expected.SHA256, ActualSHA256: actual.SHA256,
			Reason: "staged credential changed since approval",
		}
	}
	return verifyCredentialScope(expected, time.Now())
}

// verifyCredentialScope 是对账的第二步：指纹对上之后再看“这份凭据被允许
// 用到哪、还能用到什么时候”。声明带 Repo 就必须显式核对，声明带
// ExpiresAt 就必须未过期；声明缺字段时保持旧行为（只看指纹）。
func verifyCredentialScope(expected CredentialFingerprint, now time.Time) error {
	if expected.Repo != "" {
		repo := strings.TrimSpace(expected.Repo)
		parts := strings.Split(repo, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return CredentialMismatch{DeclaredSource: expected.Source,
				DeclaredSHA256: expected.SHA256,
				Reason:         "declared repo scope must be owner/name"}
		}
	}
	if expected.ExpiresAt != "" {
		exp, err := time.Parse(time.RFC3339, strings.TrimSpace(expected.ExpiresAt))
		if err != nil {
			return CredentialMismatch{DeclaredSource: expected.Source,
				DeclaredSHA256: expected.SHA256,
				Reason:         "cannot parse declared expires_at: " + err.Error()}
		}
		if !now.Before(exp) {
			return CredentialMismatch{DeclaredSource: expected.Source,
				DeclaredSHA256: expected.SHA256,
				Reason:         "declared credential expired at " + exp.UTC().Format(time.RFC3339)}
		}
	}
	return nil
}

// CheckCredentialRepo 供“这次要动的仓/分支”与声明作用域对账；空声明=不限制。
func CheckCredentialRepo(expected CredentialFingerprint, repo, branch string) error {
	want := strings.TrimSpace(expected.Repo)
	if want == "" {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(repo), want) {
		return fmt.Errorf("%w declared=%s actual=%s", ErrCredentialScope, want, repo)
	}
	wantBranch := strings.TrimSpace(expected.Branch)
	if branch != "" && wantBranch != "" && wantBranch != "*" && branch != wantBranch {
		return fmt.Errorf("%w declared_branch=%s actual_branch=%s",
			ErrCredentialScope, wantBranch, branch)
	}
	return nil
}

// CredentialGuard 把验指纹绑定到“使用”动作：验证失败时不返回可用凭据。
type CredentialGuard struct {
	mu       sync.RWMutex
	expected CredentialFingerprint
	verified bool
}

func NewCredentialGuard(expected CredentialFingerprint) *CredentialGuard {
	return &CredentialGuard{expected: expected}
}

// Use 在指纹对上时才标记可用；任何换包都直接拒绝。
func (g *CredentialGuard) Use(path string) error {
	if err := VerifyStagedCredential(path, g.expected); err != nil {
		return err
	}
	g.mu.Lock()
	g.verified = true
	g.mu.Unlock()
	return nil
}

// Verified 报告是否至少成功核对过一次。
func (g *CredentialGuard) Verified() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.verified
}

// LaneBlocked 是在飞 lane 被收权后的状态；记录本身不删。
const LaneBlocked = "BLOCKED"

// LaneState 是一条在飞 lane 的会话记录。Downgrade 只改 status/reason，
// SessionID/Tool/LaneID 原样保留。
type LaneState struct {
	LaneID          string `json:"lane_id"`
	SessionID       string `json:"session_id"`
	Tool            string `json:"tool"`
	Status          string `json:"status"` // ACTIVE | BLOCKED
	Reason          string `json:"reason,omitempty"`
	AtMS            int64  `json:"at_ms"`
	RecordPreserved bool   `json:"record_preserved"`
}

// LaneRegistry 保存 relay 已知的 lane。没有新调度器，只是 relay 包内
// 的一张表，收权时原地降级。
type LaneRegistry struct {
	mu    sync.RWMutex
	lanes map[string]*LaneState
}

func NewLaneRegistry() *LaneRegistry {
	return &LaneRegistry{lanes: make(map[string]*LaneState)}
}

// Open 登记一条在飞 lane；已 BLOCKED 的 lane 不允许靠重新注册绕过收权。
func (r *LaneRegistry) Open(laneID, sessionID, tool string) error {
	if strings.TrimSpace(laneID) == "" || strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("%w: lane_id/session_id required", ErrSandboxDenied)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.lanes[laneID]; ok && old.Status == LaneBlocked {
		return fmt.Errorf("%w: lane %s is %s (%s)", ErrSandboxDenied, laneID, LaneBlocked, old.Reason)
	}
	r.lanes[laneID] = &LaneState{
		LaneID: laneID, SessionID: sessionID, Tool: tool,
		Status: "ACTIVE", AtMS: time.Now().UnixMilli(), RecordPreserved: true,
	}
	return nil
}

// Get 返回 lane 的当前记录（拷贝）；记录不存在时 ok=false。
func (r *LaneRegistry) Get(laneID string) (LaneState, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	st, ok := r.lanes[laneID]
	if !ok {
		return LaneState{}, false
	}
	return *st, true
}

// Downgrade 把单条 lane 原地降级为 BLOCKED，写清原因，不删记录。
func (r *LaneRegistry) Downgrade(laneID, reason string) (LaneState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.lanes[laneID]
	if !ok {
		return LaneState{}, fmt.Errorf("%w: lane %s not registered", ErrSandboxDenied, laneID)
	}
	st.Status = LaneBlocked
	st.Reason = reason
	st.AtMS = time.Now().UnixMilli()
	st.RecordPreserved = true
	return *st, nil
}

// DowngradeUsing 把所有正在用某工具的在飞 lane 原地降级，返回被降级的
// lane（顺序按 lane_id 排序，便于日志对账）。
func (r *LaneRegistry) DowngradeUsing(tool, reason string) []LaneState {
	name := normTool(tool)
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]LaneState, 0)
	for _, st := range r.lanes {
		if st.Status == LaneBlocked || normTool(st.Tool) != name {
			continue
		}
		st.Status = LaneBlocked
		st.Reason = fmt.Sprintf("tool %q revoked: %s", name, reason)
		st.AtMS = time.Now().UnixMilli()
		st.RecordPreserved = true
		out = append(out, *st)
	}
	sortLanes(out)
	return out
}

func sortLanes(v []LaneState) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j].LaneID < v[j-1].LaneID; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// ToolGrant 是单个工具的开关状态。Revoke 只改这一项，不影响其他工具。
type ToolGrant struct {
	Name        string
	Allowed     bool
	Reason      string
	Declaration string
	AtMS        int64
}

// ToolPolicy 是 relay 的 blocked-tools 单项开关表 + lane 降级入口。
type ToolPolicy struct {
	mu          sync.RWMutex
	grants      map[string]ToolGrant
	declaration Declaration
	lanes       *LaneRegistry
}

// NewToolPolicy 按声明生成初始白名单：声明里的工具 allowed，其余没有条目，
// Check 时会报“缺哪条声明”。
func NewToolPolicy(d Declaration, lanes *LaneRegistry) *ToolPolicy {
	if lanes == nil {
		lanes = NewLaneRegistry()
	}
	p := &ToolPolicy{
		grants:      make(map[string]ToolGrant),
		declaration: d, lanes: lanes,
	}
	for _, tool := range d.Tools {
		name := normTool(tool)
		if name == "" {
			continue
		}
		p.grants[name] = ToolGrant{
			Name: name, Allowed: true, Declaration: d.Source, AtMS: time.Now().UnixMilli(),
		}
	}
	return p
}

// Lanes 返回这条策略绑定的 lane 表。
func (p *ToolPolicy) Lanes() *LaneRegistry { return p.lanes }

// Check 校验一次工具调用：工具未在声明里、或已被单项收回，都显式报错。
func (p *ToolPolicy) Check(tool string) error {
	if err := p.declaration.CheckTool(tool); err != nil {
		return err
	}
	name := normTool(tool)
	p.mu.RLock()
	g, ok := p.grants[name]
	p.mu.RUnlock()
	if ok && g.Allowed {
		return nil
	}
	reason := "tool revoked"
	if ok && g.Reason != "" {
		reason = g.Reason
	}
	return SandboxFailure{
		Code: "tool-blocked", Field: "tools[]", Value: name, Source: p.declaration.Source,
		Reason: fmt.Sprintf("%s: %s", reason, tool),
	}
}

// SetTool 只改一个工具的开关。收回时同步把在飞 lane 原地降级。
func (p *ToolPolicy) SetTool(tool string, enabled bool, reason string) []LaneState {
	name := normTool(tool)
	p.mu.Lock()
	p.grants[name] = ToolGrant{
		Name: name, Allowed: enabled, Reason: reason,
		Declaration: p.declaration.Source, AtMS: time.Now().UnixMilli(),
	}
	p.mu.Unlock()
	if enabled {
		return nil
	}
	return p.lanes.DowngradeUsing(name, reason)
}

// Revoke 收回单项工具权限，返回被降级的 lane 列表。
func (p *ToolPolicy) Revoke(tool, reason string) []LaneState {
	return p.SetTool(tool, false, reason)
}

// Restore 恢复单项工具权限；其他工具始终不受影响。
func (p *ToolPolicy) Restore(tool string) {
	p.SetTool(tool, true, "")
}

// GrantView 是当前单项开关的快照。
func (p *ToolPolicy) GrantView(tool string) (ToolGrant, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	g, ok := p.grants[normTool(tool)]
	return g, ok
}
