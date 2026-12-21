// Package enroll 实现一次性设备注册码：管理员生成短 TTL 的单次码，
// 设备用它在控制面完成 onboard（策略/token/backends）等价动作。
//
// 纪律：
//   - 磁盘只存 SHA-256 哈希（文件 0600），明文码只在生成响应里出现一次；
//   - 单次：兑换成功即标记 used，二次兑换拒绝；
//   - 过期/撤销一律拒绝，错误文案不区分设备是否存在；
//   - 兑换失败可 Release 回收，允许设备修正网络后重试同一个码。
package enroll

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/executor"
)

const (
	ProfileVMSystemd      = "vm-systemd"
	ProfileDocker         = "docker"
	ProfileKernelBlocking = "kernel-blocking"
	// ProfileWindows 是原生 Windows 云桌面（无 WSL2/Docker）：serve 以
	// bridge.exe + 计划任务常驻，注册路径由 provider=windows 推导为
	// /v1/tunnel/register-windows（与 LANE-4841 的 Windows serve 契约一致）。
	ProfileWindows = "windows"

	// defaultWindowsProvider：profile=windows 且未显式给 provider 时回落，
	// 保证生成的策略/命令走 /v1/tunnel/register-windows 而不是 register-<name>。
	defaultWindowsProvider = "windows"

	defaultTTL = 15 * time.Minute
	maxTTL     = 60 * time.Minute
)

// Params 是注册码绑定的设备接入参数（不含 token）。
type Params struct {
	Name          string   `json:"name"`
	Provider      string   `json:"provider"`
	Profile       string   `json:"profile"`
	Agents        []string `json:"agents,omitempty"`
	MaxConcurrent int      `json:"max_concurrent,omitempty"`
	Roots         []string `json:"roots,omitempty"`
}

// Code 是一条注册码的持久化记录。Hash 只落盘，List 输出时清空。
type Code struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Provider      string   `json:"provider"`
	Profile       string   `json:"profile"`
	Agents        []string `json:"agents,omitempty"`
	MaxConcurrent int      `json:"max_concurrent,omitempty"`
	Roots         []string `json:"roots,omitempty"`
	Hash          string   `json:"hash"`
	CreatedAt     int64    `json:"created_at"`
	ExpiresAt     int64    `json:"expires_at"`
	UsedAt        int64    `json:"used_at,omitempty"`
	RevokedAt     int64    `json:"revoked_at,omitempty"`
	CreatedBy     string   `json:"created_by,omitempty"`
	UsedRemote    string   `json:"used_remote,omitempty"`
}

func (c Code) Params() Params {
	return Params{Name: c.Name, Provider: c.Provider, Profile: c.Profile,
		Agents: append([]string(nil), c.Agents...), MaxConcurrent: c.MaxConcurrent,
		Roots: append([]string(nil), c.Roots...)}
}

func (c Code) state(now time.Time) string {
	switch {
	case c.RevokedAt > 0:
		return "revoked"
	case c.UsedAt > 0:
		return "used"
	case c.ExpiresAt > 0 && now.Unix() >= c.ExpiresAt:
		return "expired"
	}
	return "fresh"
}

// Store 是注册码存储（内存 + 哈希文件）。
type Store struct {
	path string

	mu    sync.Mutex
	codes map[string]Code // id -> code
	now   func() time.Time
}

type storeFile struct {
	Codes []Code `json:"codes"`
}

// Open loads the store and repairs legacy file permissions.
func Open(path string) (*Store, error) { return open(path, true) }

// OpenPassive loads the store without changing permissions. Explicit
// mutations still persist with private permissions, as with Open.
func OpenPassive(path string) (*Store, error) { return open(path, false) }

func open(path string, repairPermissions bool) (*Store, error) {
	s := &Store{path: path, codes: map[string]Code{}, now: time.Now}
	if path == "" {
		return s, fmt.Errorf("注册码存储路径为空")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, err
	}
	if repairPermissions {
		_ = os.Chmod(path, 0o600)
	}
	var f storeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("解析注册码文件: %w", err)
	}
	for _, c := range f.Codes {
		if c.ID != "" && c.Hash != "" {
			s.codes[c.ID] = c
		}
	}
	return s, nil
}

func (s *Store) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// SetNow 供测试注入时钟。
func (s *Store) SetNow(fn func() time.Time) { s.now = fn }

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "enr_" + hex.EncodeToString(b[:]), nil
}

func newCode() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "brg1_" + hex.EncodeToString(b[:]), nil
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(code)))
	return hex.EncodeToString(sum[:])
}

// ValidateParams 校验名字/provider/profile/agents/并发。名字与 provider
// 先做 Sanitize 等价约束再要求逐字一致，拒绝“静默改写”式注入。
func ValidateParams(p Params) (Params, error) {
	rawName := strings.TrimSpace(p.Name)
	rawProvider := strings.TrimSpace(p.Provider)
	rawProfile := strings.TrimSpace(p.Profile)
	if rawName != strings.ToLower(rawName) || rawProvider != strings.ToLower(rawProvider) || rawProfile != strings.ToLower(rawProfile) {
		return p, fmt.Errorf("设备名/provider/profile 只允许小写（拒绝静默改写）")
	}
	p.Name, p.Provider, p.Profile = rawName, rawProvider, rawProfile
	if !nameRe.MatchString(p.Name) {
		return p, fmt.Errorf("设备名非法：只允许小写字母、数字、- 和 _，最长 32")
	}
	if p.Provider != "" && !providerRe.MatchString(p.Provider) {
		return p, fmt.Errorf("provider 非法：只允许小写字母开头、字母/数字/-/_，最长 32")
	}
	// prized 的 register-prized 在 nginx 固定转发到 18883（租约/colab 组），
	// enrollment 写入常驻组 18880 会产生永远注册不上的命令。
	if p.Provider == "prized" {
		return p, fmt.Errorf("provider=prized 保留给租约组（18883），请换一个 provider 名")
	}
	if p.Profile == "" {
		p.Profile = ProfileVMSystemd
	}
	switch p.Profile {
	case ProfileVMSystemd, ProfileDocker, ProfileKernelBlocking, ProfileWindows:
	default:
		return p, fmt.Errorf("profile 不支持：%s（vm-systemd、docker、kernel-blocking、windows）", p.Profile)
	}
	if p.Profile == ProfileWindows && p.Provider == "" {
		p.Provider = defaultWindowsProvider
	}
	if p.MaxConcurrent < 0 {
		p.MaxConcurrent = 0
	}
	// agents 只允许已知类别（与 executor 默认清单一致），避免把任意字符串
	// 带进策略/命令。
	known := map[string]bool{"pi": true, "claude": true, "qoder": true, "codex": true}
	if len(p.Agents) == 0 {
		p.Agents = []string{"pi", "claude", "codex"}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(p.Agents))
	for _, a := range p.Agents {
		a = strings.ToLower(strings.TrimSpace(a))
		if !known[a] {
			return p, fmt.Errorf("agent %q 不支持", a)
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	sort.Strings(out)
	p.Agents = out
	for _, r := range p.Roots {
		r = strings.TrimSpace(r)
		if r == "" || strings.Contains(r, "..") || strings.ContainsAny(r, "\x00\r\n") {
			return p, fmt.Errorf("root %q 非法（必须是绝对路径且不含 ..）", r)
		}
		if p.Profile == ProfileWindows {
			// Windows 设备没有 "/" 根：接受 C:\dir、\\server\share 两种绝对路径。
			if !isWindowsAbsPath(r) {
				return p, fmt.Errorf("root %q 非法（profile=windows 只接受 C:\\... 或 \\\\server\\share 形式的绝对路径）", r)
			}
		} else if !strings.HasPrefix(r, "/") {
			return p, fmt.Errorf("root %q 非法（必须是绝对路径且不含 ..）", r)
		}
	}
	// 清洗/去重/危险根与策略面共用同一口径（executor.NormalizeRoots）：
	// 注册时就拒绝将来写不进策略的 roots，避免兑换时才失败。
	roots, err := executor.NormalizeRoots(p.Roots)
	if err != nil {
		return p, err
	}
	if len(roots) == 0 {
		if p.Profile == ProfileWindows {
			// 与 LANE-4841 install-bridge.ps1 的默认 roots 一致；child-home
			// 由 serve 侧取 <first-root>\.home。
			roots = []string{`C:\work`, `C:\Windows\Temp`}
		} else {
			roots = []string{"/work", "/tmp"}
		}
	}
	p.Roots = roots
	return p, nil
}

// isWindowsAbsPath 判断是否 Windows 绝对路径（盘符或 UNC），不收相对路径。
func isWindowsAbsPath(p string) bool {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0]
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	}
	return strings.HasPrefix(p, `\\`)
}

var (
	nameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	providerRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// Create 生成一条注册码并立即落盘（只存哈希）。ttl<=0 用 15min。
func (s *Store) Create(p Params, ttl time.Duration, createdBy string) (string, Code, error) {
	p, err := ValidateParams(p)
	if err != nil {
		return "", Code{}, err
	}
	if ttl <= 0 {
		ttl = defaultTTL
	}
	if ttl > maxTTL {
		ttl = maxTTL
	}
	plain, err := newCode()
	if err != nil {
		return "", Code{}, err
	}
	id, err := newID()
	if err != nil {
		return "", Code{}, err
	}
	now := s.nowTime()
	c := Code{
		ID: id, Name: p.Name, Provider: p.Provider, Profile: p.Profile,
		Agents: append([]string(nil), p.Agents...), MaxConcurrent: p.MaxConcurrent,
		Roots: append([]string(nil), p.Roots...),
		Hash:  hashCode(plain), CreatedAt: now.Unix(), ExpiresAt: now.Add(ttl).Unix(),
		CreatedBy: createdBy,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// 顺手清理过期超过一天且未使用的码，避免文件无限增长。
	for k, old := range s.codes {
		if old.UsedAt == 0 && old.RevokedAt == 0 && old.ExpiresAt > 0 && now.Unix()-old.ExpiresAt > 86400 {
			delete(s.codes, k)
		}
	}
	s.codes[c.ID] = c
	if err := s.saveLocked(); err != nil {
		delete(s.codes, c.ID)
		return "", Code{}, err
	}
	return plain, c, nil
}

// Claim 原子校验并占用一个注册码。成功返回绑定参数；任何失败都返回同一个
// 对外文案（ErrRejected），避免枚举设备/码状态。已使用的码单独返回
// ErrUsed，供设备重跑时提示“已注册”。
func (s *Store) Claim(plain, remote string) (Code, error) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return Code{}, ErrRejected
	}
	h := hashCode(plain)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowTime()
	var found *Code
	for id, c := range s.codes {
		if c.Hash == h {
			cc := c
			found = &cc
			_ = id
			break
		}
	}
	if found == nil || found.state(now) != "fresh" {
		if found != nil && found.state(now) == "used" {
			return *found, ErrUsed
		}
		return Code{}, ErrRejected
	}
	found.UsedAt = now.Unix()
	found.UsedRemote = remote
	s.codes[found.ID] = *found
	if err := s.saveLocked(); err != nil {
		found.UsedAt = 0
		found.UsedRemote = ""
		s.codes[found.ID] = *found
		return Code{}, err
	}
	return *found, nil
}

// ErrRejected 是过期/撤销/不存在/格式错误的统一错误。
var ErrRejected = fmt.Errorf("注册码无效、已过期或已撤销")

// ErrUsed 表示注册码已被兑换（设备重跑命令时用来提示已注册）。
var ErrUsed = fmt.Errorf("注册码已使用")

// Release 在兑换后落盘失败时回收注册码，允许同一码重试。
func (s *Store) Release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.codes[id]
	if !ok || c.RevokedAt > 0 {
		return
	}
	c.UsedAt = 0
	c.UsedRemote = ""
	s.codes[id] = c
	_ = s.saveLocked()
}

// Revoke 撤销一条注册码。
func (s *Store) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.codes[id]
	if !ok {
		return fmt.Errorf("注册码不存在")
	}
	if c.RevokedAt == 0 {
		c.RevokedAt = s.nowTime().Unix()
		s.codes[id] = c
		if err := s.saveLocked(); err != nil {
			return err
		}
	}
	return nil
}

// List 返回脱敏列表（不含 Hash），按创建时间倒序。
func (s *Store) List() []Code {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Code, 0, len(s.codes))
	for _, c := range s.codes {
		c.Hash = ""
		c.UsedRemote = ""
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt == out[j].CreatedAt {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

// State 返回给 UI 的状态（fresh/used/expired/revoked）。
func (s *Store) State(c Code) string { return c.state(s.nowTime()) }

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f := storeFile{Codes: make([]Code, 0, len(s.codes))}
	for _, c := range s.codes {
		f.Codes = append(f.Codes, c)
	}
	sort.Slice(f.Codes, func(i, j int) bool { return f.Codes[i].CreatedAt < f.Codes[j].CreatedAt })
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// FileMode 供测试断言磁盘权限。
func FileMode(path string) (os.FileMode, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return st.Mode().Perm(), nil
}
