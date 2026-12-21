package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminStoreAuthAndRoles(t *testing.T) {
	dir := t.TempDir()
	af := filepath.Join(dir, "admins.json")
	st, err := NewAdminStore(af, filepath.Join(dir, "audit.jsonl"), "olduser", "oldpass")
	if err != nil {
		t.Fatal(err)
	}
	// 文件不存在：回退单账号。
	if st.Enabled() {
		t.Fatal("文件不存在时不应启用多账号")
	}
	if p := st.Authenticate("olduser", "oldpass"); p == nil || !p.IsAdmin() {
		t.Fatal("回退单账号应认证为 admin")
	}
	if st.Authenticate("olduser", "wrong") != nil {
		t.Fatal("错误密码应拒绝")
	}

	// 写入两个账号。
	if err := st.UpsertUser("alice", "pw1", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertUser("bob", "pw2", RoleViewer); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled() {
		t.Fatal("写入后应启用多账号")
	}
	p := st.Authenticate("alice", "pw1")
	if p == nil || p.Role != RoleAdmin || !p.IsAdmin() {
		t.Fatalf("alice 应为 admin, got %+v", p)
	}
	p = st.Authenticate("bob", "pw2")
	if p == nil || p.Role != RoleViewer || p.IsAdmin() {
		t.Fatalf("bob 应为 viewer, got %+v", p)
	}
	if st.Authenticate("bob", "wrong") != nil {
		t.Fatal("bob 错误密码应拒绝")
	}
	// 多账号启用后，旧的单账号应失效。
	if st.Authenticate("olduser", "oldpass") != nil {
		t.Fatal("多账号启用后回退账号应失效")
	}

	// 密码不应明文落盘。
	b, _ := os.ReadFile(af)
	if strings.Contains(string(b), "pw1") || strings.Contains(string(b), "pw2") {
		t.Fatal("密码明文出现在账号文件")
	}
}

func TestAdminStoreMutations(t *testing.T) {
	dir := t.TempDir()
	af := filepath.Join(dir, "admins.json")
	st, _ := NewAdminStore(af, "", "", "")
	_ = st.UpsertUser("a", "p", RoleViewer)
	_ = st.UpsertUser("b", "p", RoleViewer)
	if err := st.SetRole("a", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if p := st.Authenticate("a", "p"); p == nil || !p.IsAdmin() {
		t.Fatal("SetRole 未生效")
	}
	if err := st.DelUser("b"); err != nil {
		t.Fatal(err)
	}
	if st.Authenticate("b", "p") != nil {
		t.Fatal("DelUser 未生效")
	}
	// passwd 改密码：role 为空时只改密码，不能把 admin 降成 viewer。
	if err := st.UpsertUser("a", "newp", ""); err != nil {
		t.Fatal(err)
	}
	if st.Authenticate("a", "p") != nil {
		t.Fatal("旧密码应失效")
	}
	if p := st.Authenticate("a", "newp"); p == nil || !p.IsAdmin() {
		t.Fatalf("改密码后 admin 角色丢失: %+v", p)
	}
}

func TestAdminStoreReloadsChangedFile(t *testing.T) {
	dir := t.TempDir()
	af := filepath.Join(dir, "admins.json")
	st, err := NewAdminStore(af, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled() {
		t.Fatal("文件不存在时不应启用")
	}
	salt, _ := newSalt()
	f := adminFile{Users: []AdminUser{{User: "ops", Role: RoleViewer, Salt: salt, Hash: hashPassword(salt, "pw")}}}
	b, _ := json.Marshal(f)
	if err := os.WriteFile(af, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if p := st.Authenticate("ops", "pw"); p == nil || p.Role != RoleViewer {
		t.Fatalf("新增账号未被热加载: %+v", p)
	}

	// 外部把角色改成 admin，下一次请求应生效。
	f.Users[0].Role = RoleAdmin
	b, _ = json.Marshal(f)
	if err := os.WriteFile(af, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if p := st.Authenticate("ops", "pw"); p == nil || !p.IsAdmin() {
		t.Fatalf("角色变更未被热加载: %+v", p)
	}
}

func TestAuditAppendAndRead(t *testing.T) {
	dir := t.TempDir()
	ap := filepath.Join(dir, "audit.jsonl")
	st, _ := NewAdminStore(filepath.Join(dir, "admins.json"), ap, "", "")
	p := &Principal{User: "admin", Role: RoleAdmin}
	st.Audit(p, "kill", "agent#123", true, "", "127.0.0.1:1")
	st.Audit(p, "admin.users", "add:bob", false, "denied", "127.0.0.1:2")
	entries := st.RecentAudit(10)
	if len(entries) != 2 {
		t.Fatalf("应有 2 条审计, got %d", len(entries))
	}
	if entries[0].Action != "kill" || !entries[0].OK {
		t.Fatalf("第一条审计异常: %+v", entries[0])
	}
	if entries[1].Action != "admin.users" || entries[1].OK || entries[1].Reason != "denied" {
		t.Fatalf("第二条审计异常: %+v", entries[1])
	}
	// 文件权限 0600。
	fi, _ := os.Stat(ap)
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("审计文件权限过宽: %v", fi.Mode().Perm())
	}
}

func TestReadTailLines(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "x.log")
	content := ""
	for i := 0; i < 100; i++ {
		content += "line" + string(rune('a'+i%26)) + "\n"
	}
	_ = os.WriteFile(f, []byte(content), 0o600)
	lines, err := readTailLines(f, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 5 {
		t.Fatalf("应返回 5 行, got %d: %v", len(lines), lines)
	}
	if lines[4] != "linex" && !strings.HasPrefix(lines[4], "line") {
		t.Fatalf("末行异常: %q", lines[4])
	}
	if lines[0] == lines[4] {
		t.Fatal("行不应重复")
	}
	// 超过文件行数。
	all, _ := readTailLines(f, 1000)
	if len(all) != 100 {
		t.Fatalf("应返回全部 100 行, got %d", len(all))
	}
}

func TestLogStoreWhitelist(t *testing.T) {
	dir := t.TempDir()
	lf := filepath.Join(dir, "logsources.json")
	logf := filepath.Join(dir, "app.log")
	_ = os.WriteFile(logf, []byte("hello\nworld\n"), 0o600)
	st, err := NewLogStore(lf, dir)
	if err != nil {
		t.Fatal(err)
	}
	// 手动加一个源（默认源不指向我们的测试文件）。
	if err := st.Add("app", logf); err != nil {
		t.Fatal(err)
	}
	lines, err := st.Read("app", 10)
	if err != nil || len(lines) != 2 || lines[0] != "hello" {
		t.Fatalf("读日志异常: lines=%v err=%v", lines, err)
	}
	// 白名单外的名字应拒绝。
	if _, err := st.Read("secret", 10); err == nil {
		t.Fatal("未知日志源应拒绝")
	}
	// 配置应落盘且可解析。
	b, _ := os.ReadFile(lf)
	var parsed logSourcesFile
	if json.Unmarshal(b, &parsed) != nil || len(parsed.Sources) == 0 {
		t.Fatal("日志源配置未正确落盘")
	}
}
