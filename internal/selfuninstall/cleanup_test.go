package selfuninstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanupRemovesRegistrationStateAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	tokenFile := filepath.Join(cfgDir, "win-desk.token")
	envPath := filepath.Join(cfgDir, "win-desk.env")
	metaPath := filepath.Join(cfgDir, "enroll", "win-desk.json")
	token := "token-0123456789abcdefghij"
	writeFile(t, tokenFile, token+"\n")
	writeFile(t, envPath, "BRIDGE_TOKEN_FILE="+tokenFile+"\nBRIDGE_TOKEN="+token+"\n")
	writeFile(t, metaPath, `{"name":"win-desk","token_file":"`+tokenFile+`"}`+"\n")

	opts := Options{
		Name: "win-desk", Token: token, TokenFile: tokenFile, ConfigDir: cfgDir,
		Logf: func(string, ...any) {},
	}
	if err := Cleanup(opts); err != nil {
		t.Fatalf("first cleanup: %v", err)
	}
	for _, p := range []string{tokenFile, envPath, metaPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed, stat err=%v", p, err)
		}
	}
	// Duplicate logout/cleanup must be a no-op, not an error.
	if err := Cleanup(opts); err != nil {
		t.Fatalf("second cleanup should be idempotent: %v", err)
	}
}

func TestCleanupKeepsNewerEnrollment(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	tokenFile := filepath.Join(cfgDir, "win-desk.token")
	envPath := filepath.Join(cfgDir, "win-desk.env")
	metaPath := filepath.Join(cfgDir, "enroll", "win-desk.json")
	newToken := "new-token-0123456789abcdef"
	oldToken := "old-token-0123456789abcdef"
	writeFile(t, tokenFile, newToken+"\n")
	writeFile(t, envPath, "BRIDGE_TOKEN="+newToken+"\n")
	writeFile(t, metaPath, `{"name":"win-desk","token_file":"`+tokenFile+`"}`+"\n")

	err := Cleanup(Options{
		Name: "win-desk", Token: oldToken, TokenFile: tokenFile, ConfigDir: cfgDir,
		Logf: func(string, ...any) {},
	})
	if !errors.Is(err, ErrSuperseded) {
		t.Fatalf("Cleanup error = %v, want ErrSuperseded", err)
	}
	for _, p := range []string{tokenFile, envPath, metaPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s must be left alone after a newer enrollment: %v", p, err)
		}
	}
}

func TestCleanupLeavesAnotherTokensEnv(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "win-desk.token")
	envPath := filepath.Join(dir, "win-desk.env")
	token := "token-0123456789abcdefghij"
	newToken := "new-token-0123456789abcdef"
	writeFile(t, tokenFile, token+"\n")
	writeFile(t, envPath, "BRIDGE_TOKEN="+newToken+"\n")
	if err := Cleanup(Options{Name: "win-desk", Token: token, TokenFile: tokenFile, ConfigDir: dir, Logf: func(string, ...any) {}}); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Fatalf("matching token file should be removed, err=%v", err)
	}
	if _, err := os.Stat(envPath); err != nil {
		t.Fatalf("env file for another token must stay: %v", err)
	}
}

func TestCleanupMissingFilesIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	opts := Options{
		Name: "win-desk", Token: "token-0123456789abcdefghij",
		TokenFile: filepath.Join(dir, "missing.token"),
		ConfigDir: filepath.Join(dir, "config"),
		Logf:      func(string, ...any) {},
	}
	for i := 0; i < 2; i++ {
		if err := Cleanup(opts); err != nil {
			t.Fatalf("cleanup %d with all files missing: %v", i+1, err)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeInstallMetaPowerShellBOM(t *testing.T) {
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"name":"win-desk","install_dir":"C:\\ProgramData\\bridge","task_name":"bridge-serve"}`)...)
	meta, err := decodeInstallMeta(raw)
	if err != nil {
		t.Fatalf("PowerShell 5.1 install.json has UTF-8 BOM: %v", err)
	}
	if meta.Name != "win-desk" || meta.TaskName != "bridge-serve" || meta.InstallDir == "" {
		t.Fatalf("decoded meta = %+v", meta)
	}
}

// Windows 自卸载必须保留 serve.log（且不递归删除安装目录）：
// 日志是删卡后确认“不再重连”和排查问题的唯一现场。
func TestDeferredCleanupPreservesLogAndDirectory(t *testing.T) {
	installDir := `C:\ProgramData\bridge`
	exe := `C:\ProgramData\bridge\bridge.exe`
	files := deferredDeleteFiles(exe, installDir)
	wantBases := []string{"bridge.exe", "serve.cmd", "install.json", "bridge.token"}
	if len(files) != len(wantBases) {
		t.Fatalf("deferred files = %v, want %v", files, wantBases)
	}
	if files[0] != exe {
		t.Fatalf("deferred files[0] = %q, want %q", files[0], exe)
	}
	base := func(p string) string {
		return p[strings.LastIndexAny(p, `\/`)+1:]
	}
	for i, want := range wantBases {
		if base(files[i]) != want {
			t.Fatalf("deferred files[%d] = %q, want basename %q", i, files[i], want)
		}
	}
	for _, f := range files {
		if base(f) == preservedLogFile {
			t.Fatalf("deferred cleanup must preserve %s, got %v", preservedLogFile, files)
		}
	}
	script := deferredCleanupScript(exe, installDir, "bridge-serve")
	for _, must := range []string{
		"Start-Sleep -Seconds 3",
		`Unregister-ScheduledTask -TaskName 'bridge-serve'`,
		`C:\ProgramData\bridge`,
		"serve.cmd",
		"install.json",
		"bridge.token",
		"bridge.exe",
		"Get-Service -Name 'bridge-serve'",
		"sc.exe stop 'bridge-serve'",
		"sc.exe delete 'bridge-serve'",
	} {
		if !strings.Contains(script, must) {
			t.Fatalf("cleanup script missing %q:\n%s", must, script)
		}
	}
	if strings.Contains(script, preservedLogFile) {
		t.Fatalf("cleanup script must not mention/delete %s:\n%s", preservedLogFile, script)
	}
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "Remove-Item") && strings.Contains(line, `'C:\ProgramData\bridge'`) {
			t.Fatalf("cleanup script must not recursively remove install dir:\n%s", script)
		}
	}
}

func TestDeferredCleanupQuotesSingleQuotes(t *testing.T) {
	dir := `C:\Users\O'Brien\bridge`
	script := deferredCleanupScript(`C:\Users\O'Brien\bridge\bridge.exe`, dir, `bridge's`)
	if !strings.Contains(script, `C:\Users\O''Brien\bridge`) {
		t.Fatalf("single quotes in paths must be doubled:\n%s", script)
	}
	if !strings.Contains(script, `-TaskName 'bridge''s'`) {
		t.Fatalf("single quotes in task name must be doubled:\n%s", script)
	}
}
