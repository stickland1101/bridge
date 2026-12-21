package enroll

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestStoreHashOnlySingleUseAndRejections(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/codes.json"
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	st.SetNow(func() time.Time { return now })
	plain, rec, err := st.Create(Params{Name: "edge-01", Provider: "edge", Profile: ProfileDocker}, 10*time.Minute, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "brg1_") || rec.Hash == "" || rec.Hash == plain {
		t.Fatalf("码/哈希不符合预期: %q %+v", plain, rec)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), plain) {
		t.Fatal("磁盘文件不得包含明文注册码")
	}
	if mode, _ := FileMode(path); mode != 0o600 {
		t.Fatalf("注册码文件权限 = %o，期望 600", mode)
	}
	got, err := st.Claim(plain, "1.2.3.4")
	if err != nil || got.Name != "edge-01" {
		t.Fatalf("首次兑换应成功: %+v %v", got, err)
	}
	if _, err := st.Claim(plain, "1.2.3.4"); err != ErrUsed {
		t.Fatalf("二次兑换应返回 ErrUsed，得到 %v", err)
	}
	if len(st.List()) != 1 || st.List()[0].Hash != "" {
		t.Fatalf("List 必须脱敏: %+v", st.List())
	}

	// 过期 / 撤销 / 错码统一 ErrRejected。
	exp, expRec, _ := st.Create(Params{Name: "edge-02"}, time.Minute, "admin")
	now = now.Add(2 * time.Minute)
	if _, err := st.Claim(exp, ""); err != ErrRejected {
		t.Fatalf("过期码应拒绝: %v", err)
	}
	rev, revRec, _ := st.Create(Params{Name: "edge-03"}, time.Minute, "admin")
	if err := st.Revoke(revRec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Claim(rev, ""); err != ErrRejected {
		t.Fatalf("撤销码应拒绝: %v", err)
	}
	if _, err := st.Claim("brg1_deadbeef", ""); err != ErrRejected {
		t.Fatalf("错码应拒绝: %v", err)
	}
	_ = expRec
}

func TestValidateParamsRejectsInjection(t *testing.T) {
	bad := []Params{
		{Name: "UPPER"},
		{Name: "../etc"},
		{Name: "ok", Provider: "bad provider"},
		{Name: "ok", Provider: "prized"},
		{Name: "ok", Profile: "shell"},
		{Name: "ok", Agents: []string{"bash"}},
		{Name: "ok", Roots: []string{"/work/../etc"}},
		{Name: "ok", Roots: []string{"relative"}},
	}
	for _, p := range bad {
		if _, err := ValidateParams(p); err == nil {
			t.Fatalf("应拒绝: %+v", p)
		}
	}
	got, err := ValidateParams(Params{Name: "edge-1", Agents: []string{"codex", "pi"}, Roots: []string{"/work"}})
	if err != nil || strings.Join(got.Agents, ",") != "codex,pi" || got.Profile != ProfileVMSystemd || got.MaxConcurrent != 0 {
		t.Fatalf("默认值不对: %+v %v", got, err)
	}
}

func TestValidateParamsRootsFlexMount(t *testing.T) {
	// 自定义挂载：清洗去重后落码。
	got, err := ValidateParams(Params{Name: "edge-1", Roots: []string{"/data/", "/data", "/mnt/big"}})
	if err != nil {
		t.Fatalf("自定义 roots 应被接受: %v", err)
	}
	if strings.Join(got.Roots, ",") != "/data,/mnt/big" {
		t.Fatalf("roots 应清洗去重: %v", got.Roots)
	}
	// 危险根在兑换前（生成码阶段）就拒绝。
	for _, roots := range [][]string{{"/"}, {"/etc"}, {"/etc/ssl"}, {"relative"}} {
		if _, err := ValidateParams(Params{Name: "edge-1", Roots: roots}); err == nil {
			t.Fatalf("应拒绝 roots=%q", roots)
		}
	}
	if _, err := ValidateParams(Params{Name: "win-1", Profile: ProfileWindows, Roots: []string{`C:\`}}); err == nil {
		t.Fatal("盘符根应拒绝")
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(2, 2)
	now := time.Unix(1_800_000_000, 0)
	l.SetNow(func() time.Time { return now })
	if !l.Allow("a") || !l.Allow("a") || l.Allow("a") {
		t.Fatal("burst 用完后应拒绝")
	}
	now = now.Add(time.Minute)
	if !l.Allow("a") {
		t.Fatal("一分钟后应回填")
	}
	if !l.Allow("b") {
		t.Fatal("不同 key 独立")
	}
}

// profile=windows 是原生 Windows 云桌面（LANE-4841 契约）：必须被注册码存储接受，
// 且默认 provider/roots 要落到 Windows 语义（register-windows + C:\ 绝对路径），
// 否则生成的命令与策略会指向 POSIX 路径。
func TestValidateParamsWindowsProfile(t *testing.T) {
	got, err := ValidateParams(Params{Name: "win-desk-1", Profile: ProfileWindows})
	if err != nil {
		t.Fatalf("windows profile 应被接受: %v", err)
	}
	if got.Profile != ProfileWindows || got.Provider != defaultWindowsProvider {
		t.Fatalf("windows profile 应默认 provider=windows: %+v", got)
	}
	if strings.Join(got.Roots, ",") != `C:\work,C:\Windows\Temp` {
		t.Fatalf("windows 默认 roots 不对: %+v", got.Roots)
	}

	// 显式 provider/roots 不被覆盖（盘符与 UNC 都接受）。
	got, err = ValidateParams(Params{
		Name: "win-desk-2", Profile: ProfileWindows, Provider: "edge",
		Roots: []string{`D:\work`, `\\nas\share`, `D:\work`},
	})
	if err != nil {
		t.Fatalf("显式 windows roots 应被接受: %v", err)
	}
	if got.Provider != "edge" || strings.Join(got.Roots, ",") != `D:\work,\\nas\share` {
		t.Fatalf("显式值被改写或未去重: %+v", got)
	}

	bad := []Params{
		{Name: "win-bad-1", Profile: ProfileWindows, Roots: []string{"/work"}},
		{Name: "win-bad-2", Profile: ProfileWindows, Roots: []string{`C:work`}},
		{Name: "win-bad-3", Profile: ProfileWindows, Roots: []string{`C:\work\..\Windows`}},
		{Name: "win-bad-4", Profile: ProfileWindows, Roots: []string{"C:\\work\nBRIDGE_TOKEN=x"}},
		{Name: "lin-bad-1", Roots: []string{`C:\work`}},
		{Name: "bad-profile", Profile: "wsl2"},
		{Name: "bad-profile-2", Profile: "Windows"},
	}
	for _, p := range bad {
		if _, err := ValidateParams(p); err == nil {
			t.Fatalf("应拒绝: %+v", p)
		}
	}
	if _, err := ValidateParams(Params{Name: "bad-profile", Profile: "wsl2"}); err == nil ||
		!strings.Contains(err.Error(), ProfileWindows) {
		t.Fatalf("非法 profile 的错误文案应列出 windows: %v", err)
	}
}
