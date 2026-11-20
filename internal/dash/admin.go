package dash

// 管理员与审计：配置文件驱动的多账号 Basic 认证 + 角色门禁 + 写操作留痕。
//
// 设计取舍：
//   - 零新增依赖：密码用 SHA256(salt+password)，盐由 crypto/rand 生成。
//   - 向后兼容：admins.json 不存在时回退到旧的 -auth user:pass（该用户视为 admin），
//     现有部署不改动也能继续工作。
//   - 最小权限：viewer 只读，所有写接口 403；越权同样记审计。

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	RoleAdmin  = "admin"
	RoleViewer = "viewer"
)

// AdminUser 是一个管理员账号（不含明文密码）。
type AdminUser struct {
	User string `json:"user"`
	Role string `json:"role"`
	Salt string `json:"salt"`
	Hash string `json:"hash"`
}

// adminFile 是 admins.json 的磁盘格式。
type adminFile struct {
	Users []AdminUser `json:"users"`
}

// AuditEntry 是一条审计记录。
type AuditEntry struct {
	TS     int64  `json:"ts"`
	User   string `json:"user"`
	Action string `json:"action"`
	Target string `json:"target"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	Remote string `json:"remote,omitempty"`
}

// Principal 是认证后的主体，注入到请求上下文。
type Principal struct {
	User string
	Role string
}

func (p *Principal) IsAdmin() bool { return p != nil && p.Role == RoleAdmin }

type principalKey struct{}

// AdminStore 管理账号、密码校验与审计写入。
type AdminStore struct {
	path         string // admins.json
	auditPath    string // audit.jsonl
	fallbackUser string // admins.json 不存在时的单账号（来自 -auth user:pass）
	fallbackPass string

	mu   sync.RWMutex
	file adminFile
}

// NewAdminStore 加载账号文件。path 为空表示禁用多账号（仅 fallback）。
// fallbackUser/fallbackPass 来自 -auth，作为账号文件缺失时的兼容账号（视为 admin）。
func NewAdminStore(path, auditPath, fallbackUser, fallbackPass string) (*AdminStore, error) {
	s := &AdminStore{path: path, auditPath: auditPath, fallbackUser: fallbackUser, fallbackPass: fallbackPass}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// 文件不存在：回退到单账号行为。
			return s, nil
		}
		return nil, fmt.Errorf("读账号文件: %w", err)
	}
	var f adminFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("解析账号文件: %w", err)
	}
	s.file = f
	return s, nil
}

// Enabled 是否启用了多账号文件。
func (s *AdminStore) Enabled() bool { return s != nil && s.path != "" && len(s.file.Users) > 0 }

// Authenticate 校验账号密码，返回主体；失败返回 nil。
func (s *AdminStore) Authenticate(user, pass string) *Principal {
	if s == nil {
		return nil
	}
	if s.Enabled() {
		s.mu.RLock()
		defer s.mu.RUnlock()
		for _, u := range s.file.Users {
			if subtle.ConstantTimeCompare([]byte(u.User), []byte(user)) != 1 {
				continue
			}
			if hashPassword(u.Salt, pass) == u.Hash {
				return &Principal{User: u.User, Role: u.Role}
			}
		}
		return nil
	}
	// 回退单账号：与旧 -auth user:pass 行为一致，该用户视为 admin。
	if s.fallbackUser != "" &&
		subtle.ConstantTimeCompare([]byte(s.fallbackUser), []byte(user)) == 1 &&
		subtle.ConstantTimeCompare([]byte(s.fallbackPass), []byte(pass)) == 1 {
		return &Principal{User: user, Role: RoleAdmin}
	}
	return nil
}

func hashPassword(salt, pass string) string {
	sum := sha256.Sum256([]byte(salt + pass))
	return hex.EncodeToString(sum[:])
}

func newSalt() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// RoleOf 返回指定用户的角色；不存在返回空串。
func (s *AdminStore) RoleOf(user string) string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.file.Users {
		if u.User == user {
			return u.Role
		}
	}
	return ""
}

// ListUsers 返回账号列表（脱敏，不含 hash/salt）。
func (s *AdminStore) ListUsers() []map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]map[string]string, 0, len(s.file.Users))
	for _, u := range s.file.Users {
		out = append(out, map[string]string{"user": u.User, "role": u.Role})
	}
	return out
}

// UpsertUser 新增或更新账号（role 为空时保持原角色/默认 viewer）。
func (s *AdminStore) UpsertUser(user, pass, role string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("未启用账号文件（请用 -admin-file 指定）")
	}
	if user == "" {
		return fmt.Errorf("用户名不能为空")
	}
	if role != RoleAdmin && role != RoleViewer {
		role = RoleViewer
	}
	salt, err := newSalt()
	if err != nil {
		return err
	}
	nu := AdminUser{User: user, Role: role, Salt: salt, Hash: hashPassword(salt, pass)}

	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for i, u := range s.file.Users {
		if u.User == user {
			// 保留角色（若未显式指定则沿用），更新密码与盐。
			if role == RoleViewer && u.Role == RoleAdmin && pass == "" {
				nu.Role = u.Role
			}
			s.file.Users[i] = nu
			found = true
			break
		}
	}
	if !found {
		s.file.Users = append(s.file.Users, nu)
	}
	return s.saveLocked()
}

// DelUser 删除账号。
func (s *AdminStore) DelUser(user string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("未启用账号文件")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.file.Users[:0]
	for _, u := range s.file.Users {
		if u.User != user {
			out = append(out, u)
		}
	}
	s.file.Users = out
	return s.saveLocked()
}

// SetRole 修改角色。
func (s *AdminStore) SetRole(user, role string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("未启用账号文件")
	}
	if role != RoleAdmin && role != RoleViewer {
		return fmt.Errorf("非法角色")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, u := range s.file.Users {
		if u.User == user {
			s.file.Users[i].Role = role
			return s.saveLocked()
		}
	}
	return fmt.Errorf("用户不存在: %s", user)
}

// saveLocked 原子写回账号文件（调用方持写锁）。
func (s *AdminStore) saveLocked() error {
	b, err := json.MarshalIndent(s.file, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Audit 追加一条审计记录（append-only）。
func (s *AdminStore) Audit(p *Principal, action, target string, ok bool, reason, remote string) {
	if s == nil || s.auditPath == "" {
		return
	}
	user := "anonymous"
	if p != nil {
		user = p.User
	}
	e := AuditEntry{
		TS: time.Now().Unix(), User: user, Action: action, Target: target,
		OK: ok, Reason: reason, Remote: remote,
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.auditPath), 0o700)
	f, err := os.OpenFile(s.auditPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b = append(b, '\n')
	_, _ = f.Write(b)
}

// RecentAudit 读取最近 n 条审计（返回时按时间正序）。
func (s *AdminStore) RecentAudit(n int) []AuditEntry {
	if s == nil || s.auditPath == "" {
		return []AuditEntry{}
	}
	if n <= 0 {
		n = 50
	}
	lines, err := readTailLines(s.auditPath, n)
	if err != nil {
		return []AuditEntry{}
	}
	out := make([]AuditEntry, 0, len(lines))
	for _, ln := range lines {
		var e AuditEntry
		if json.Unmarshal([]byte(ln), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}
