package main

// bridge enroll 是设备侧的一次性注册入口：
//
//	BRIDGE_ENROLL_CODE=... BRIDGE_ENROLL_SERVER=https://... bridge enroll
//
// 它只拿注册码兑换（不需要管理员凭据），把控制面返回的 token 以 0600 写入
// ~/.config/bridge/<name>.token，生成 env/托管脚本并启动 serve。注册码在
// 控制面兑换一次即失效；重跑只有在控制面明确回答 already_enrolled 且本机
// 已有 token 时才继续（不重复建策略、不顶掉已有会话）。
//
// 与 cred-broker 的边界：注册码是设备 enrollment 凭据，只换设备长期 token；
// lane 的临时凭据仍由 cred-broker 按 lane 发放，两者不混用。

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/executor"
)

type enrollRedeemResponse struct {
	OK            bool     `json:"ok"`
	Error         string   `json:"error"`
	Already       bool     `json:"already_enrolled"`
	Name          string   `json:"name"`
	Provider      string   `json:"provider"`
	Profile       string   `json:"profile"`
	Agents        []string `json:"agents"`
	Roots         []string `json:"roots"`
	MaxConcurrent int      `json:"max_concurrent"`
	Token         string   `json:"token"`
	TokenFile     string   `json:"token_file"`
	RegisterPath  string   `json:"register_path"`
	ConnectURL    string   `json:"connect_url"`
	BackendURL    string   `json:"backend_url"`
	Server        string   `json:"server"`
	RelayHost     string   `json:"relay_host"`
}

func cmdEnroll(args []string) {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	server := fs.String("server", envOr("BRIDGE_ENROLL_SERVER", ""), "控制面地址，如 https://code.stickland.top")
	code := fs.String("code", envOr("BRIDGE_ENROLL_CODE", ""), "一次性注册码（也可用 BRIDGE_ENROLL_CODE）")
	profile := fs.String("profile", "", "覆盖 bootstrap profile（默认用注册码绑定的值）")
	tokenFile := fs.String("token-file", "", "token 落盘路径（默认 ~/.config/bridge/<name>.token）")
	start := fs.Bool("start", true, "兑换后安装并启动 serve")
	force := fs.Bool("force", false, "本机 token 与注册码返回不同时覆盖（先备份 .bak）")
	fs.Parse(args)

	if strings.TrimSpace(*server) == "" || strings.TrimSpace(*code) == "" {
		fmt.Fprintln(os.Stderr, "用法: BRIDGE_ENROLL_CODE=... BRIDGE_ENROLL_SERVER=https://... bridge enroll [-profile P] [-start=false]")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, status, err := redeemEnrollCode(ctx, *server, *code)
	if err != nil {
		fmt.Fprintf(os.Stderr, "兑换失败：%v\n", err)
		os.Exit(1)
	}
	if !res.OK {
		if res.Already && res.Name != "" {
			fmt.Fprintf(os.Stderr, "控制面回答：%s（设备 %s 已注册）。\n", res.Error, res.Name)
			// 已注册且本机有 token：按本地元数据恢复连接参数，跳过一次兑换。
			res = loadEnrollMeta(res.Name, res)
			tf := *tokenFile
			if tf == "" {
				tf = res.TokenFile
			}
			if tf == "" {
				tf = filepath.Join(bridgeConfigDir(), res.Name+".token")
			}
			raw, rerr := os.ReadFile(tf)
			if rerr != nil || strings.TrimSpace(string(raw)) == "" {
				fmt.Fprintln(os.Stderr, "本机没有该设备的 token；请让管理员删除后重新生成注册码。")
				os.Exit(3)
			}
			res.Token = strings.TrimSpace(string(raw))
			res.TokenFile = tf
			if res.ConnectURL == "" || res.Name == "" {
				fmt.Fprintln(os.Stderr, "本机缺少注册元数据，无法恢复 serve 参数；请让管理员删除后重新生成注册码。")
				os.Exit(3)
			}
			if *start && alreadyRunning(res) {
				fmt.Println("设备已注册且 serve 已在运行，未做任何改动。")
				return
			}
			fmt.Println("设备已注册；使用本机已有 token 继续。")
		} else {
			fmt.Fprintf(os.Stderr, "兑换失败（HTTP %d）：%s\n", status, res.Error)
			os.Exit(1)
		}
	}
	if res.Name == "" || res.Token == "" {
		fmt.Fprintln(os.Stderr, "控制面响应缺少 name/token，拒绝继续")
		os.Exit(1)
	}
	if *profile != "" && *profile != res.Profile {
		fmt.Fprintf(os.Stderr, "注意：注册码绑定 profile=%s，忽略 -profile=%s\n", res.Profile, *profile)
	}
	tf := *tokenFile
	if tf == "" {
		tf = res.TokenFile
	}
	if tf == "" {
		tf = filepath.Join(bridgeConfigDir(), res.Name+".token")
	}
	if err := writeEnrollToken(tf, res.Token, *force); err != nil {
		fmt.Fprintf(os.Stderr, "写 token 失败：%v\n", err)
		os.Exit(1)
	}
	fmt.Printf("已兑换 %s（provider=%s profile=%s）\n", res.Name, res.Provider, res.Profile)
	fmt.Printf("token 已写入 %s（0600）\n", tf)
	meta := map[string]any{
		"name": res.Name, "provider": res.Provider, "profile": res.Profile,
		"agents": res.Agents, "roots": res.Roots, "max_concurrent": res.MaxConcurrent,
		"register_path": res.RegisterPath, "connect_url": res.ConnectURL,
		"backend_url": res.BackendURL, "server": res.Server, "token_file": tf,
	}
	if err := writeEnrollMeta(res.Name, meta); err != nil {
		fmt.Fprintf(os.Stderr, "写本地元数据失败（不阻断）：%v\n", err)
	}
	if !*start {
		fmt.Println("已跳过启动（-start=false）")
		return
	}
	if err := startEnrolledServe(res, tf, *force); err != nil {
		fmt.Fprintf(os.Stderr, "启动 serve 失败：%v\n", err)
		os.Exit(1)
	}
	fmt.Printf("serve 已启动；控制面卡片会在刷新周期内出现。\n")
}

func redeemEnrollCode(ctx context.Context, server, code string) (enrollRedeemResponse, int, error) {
	var out enrollRedeemResponse
	body, _ := json.Marshal(map[string]string{"code": strings.TrimSpace(code)})
	u := strings.TrimRight(server, "/") + "/api/device/enroll"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return out, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, resp.StatusCode, fmt.Errorf("控制面返回非 JSON（HTTP %d）", resp.StatusCode)
	}
	return out, resp.StatusCode, nil
}

func writeEnrollToken(path, token string, force bool) error {
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("token 为空")
	}
	if raw, err := os.ReadFile(path); err == nil {
		old := strings.TrimSpace(string(raw))
		if old == token {
			return os.Chmod(path, 0o600)
		}
		if !force {
			return fmt.Errorf("%s 已存在且内容不同；确认要覆盖请加 -force（会备份 .bak）", path)
		}
		_ = os.WriteFile(path+".bak", raw, 0o600)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.TrimSpace(token)+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeEnrollMeta(name string, meta map[string]any) error {
	dir := filepath.Join(bridgeConfigDir(), "enroll")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// loadEnrollMeta 用首次兑换时落盘的元数据恢复连接参数（供 already_enrolled 重跑）。
func loadEnrollMeta(name string, base enrollRedeemResponse) enrollRedeemResponse {
	path := filepath.Join(bridgeConfigDir(), "enroll", name+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return base
	}
	var m enrollRedeemResponse
	if json.Unmarshal(raw, &m) != nil {
		return base
	}
	if m.Name == "" {
		m.Name = name
	}
	return m
}

// alreadyRunning 判断同名 serve 是否已在跑；在跑时绝不重建容器/重启服务，
// 避免重跑注册命令顶掉现有会话。
func alreadyRunning(res enrollRedeemResponse) bool {
	switch res.Profile {
	case executor.BootstrapDocker:
		return dockerRunning("bridge-" + res.Name)
	case executor.BootstrapKernelBlocking:
		raw, err := os.ReadFile(filepath.Join(bridgeConfigDir(), res.Name+".pid"))
		if err != nil {
			return false
		}
		pid := strings.TrimSpace(string(raw))
		if pid == "" {
			return false
		}
		p, err := os.FindProcess(atoiSafe(pid))
		return err == nil && p.Signal(syscall.Signal(0)) == nil
	default:
		return runQuiet("systemctl", "is-active", "--quiet", "bridge-"+res.Name) == nil
	}
}

func atoiSafe(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func bridgeConfigDir() string {
	if d := strings.TrimSpace(os.Getenv("BRIDGE_CONFIG_DIR")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "/root"
	}
	return filepath.Join(home, ".config", "bridge")
}

func startEnrolledServe(res enrollRedeemResponse, tokenFile string, force bool) error {
	cfgDir := bridgeConfigDir()
	envPath := filepath.Join(cfgDir, res.Name+".env")
	env := "BRIDGE_TOKEN_FILE=" + tokenFile + "\nBRIDGE_TOKEN=" + res.Token + "\n"
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(envPath, []byte(env), 0o600); err != nil {
		return err
	}
	_ = os.Chmod(envPath, 0o600)
	sel := res.Profile
	if sel == "" {
		sel = executor.BootstrapVMSystemd
	}
	// Docker tab：enroll 本身就跑在容器里，不能再调用宿主 docker/systemd；
	// 直接以 serve 替换当前进程，让容器成为长期运行单元。
	if os.Getenv("BRIDGE_ENROLL_IN_CONTAINER") == "1" {
		sel = executor.BootstrapDocker
	}
	switch sel {
	case executor.BootstrapDocker:
		return startEnrollDocker(res, envPath, force)
	case executor.BootstrapKernelBlocking:
		return startEnrollBlocking(res, envPath, force)
	default:
		return startEnrollSystemd(res, envPath, force)
	}
}

func enrollServeArgs(res enrollRedeemResponse) []string {
	maxJobs := res.MaxConcurrent
	roots := defaultRootsFlag()
	if len(res.Roots) > 0 {
		roots = strings.Join(res.Roots, ",")
	}
	// Windows 的 child-home 必须在某个 root 下（默认 C:\work\.home）；
	// Unix 保持既有 /work/.home，避免改变已部署 Linux 执行端的行为。
	childHome := "/work/.home"
	if runtime.GOOS == "windows" {
		childHome = defaultChildHomeFlag()
		if len(res.Roots) > 0 {
			childHome = filepath.Join(res.Roots[0], ".home")
		}
	}
	return []string{
		"serve", "-connect", res.ConnectURL, "-name", res.Name,
		"-roots", roots, "-max-jobs", fmt.Sprint(maxJobs),
		"-max-sessions", fmt.Sprint(maxJobs), "-session-idle", "45m",
		"-reconnect-delay", "1s", "-watchdog-timeout", "3m",
		"-child-home", childHome, "-token-env", "BRIDGE_TOKEN",
	}
}

func startEnrollSystemd(res enrollRedeemResponse, envPath string, force bool) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("vm-systemd profile 需要 root（用 sudo 运行）")
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = "/usr/local/bin/bridge"
	}
	unit := fmt.Sprintf(`[Unit]
Description=Bridge Executor (%s)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
UMask=0077
WorkingDirectory=/work
EnvironmentFile=%s
ExecStart=%s %s
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
`, res.Name, envPath, exe, strings.Join(enrollServeArgs(res), " "))
	path := "/etc/systemd/system/bridge-" + res.Name + ".service"
	if err := os.WriteFile(path, []byte(unit), 0o600); err != nil {
		return err
	}
	if err := runQuiet("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if runQuiet("systemctl", "is-active", "--quiet", "bridge-"+res.Name+".service") == nil {
		if !force {
			return fmt.Errorf("同名 serve 已在运行；确认要替换请加 -force")
		}
		// 新注册码替换旧设备时必须重启，否则旧进程仍用旧 token。
		return runQuiet("systemctl", "restart", "bridge-"+res.Name+".service")
	}
	return runQuiet("systemctl", "enable", "--now", "bridge-"+res.Name+".service")
}

func startEnrollBlocking(res enrollRedeemResponse, envPath string, force bool) error {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = "bridge"
	}
	script := fmt.Sprintf(`#!/bin/sh
# 由 bridge enroll 生成；无 systemd 时以前台阻塞 + 自拉方式运行。
set -a
. %s
set +a
while true; do
  %s %s
  sleep 3
done
`, envPath, exe, strings.Join(enrollServeArgs(res), " "))
	path := filepath.Join(bridgeConfigDir(), res.Name+"-runner.sh")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		return err
	}
	pidPath := filepath.Join(bridgeConfigDir(), res.Name+".pid")
	if old := atoiSafe(strings.TrimSpace(readFileQuiet(pidPath))); old > 0 {
		if p, err := os.FindProcess(old); err == nil && p.Signal(syscall.Signal(0)) == nil {
			if !force {
				return fmt.Errorf("同名 serve 已在运行（pid %d）；确认要替换请加 -force", old)
			}
			_ = p.Signal(syscall.SIGTERM)
		}
	}
	logPath := filepath.Join(bridgeConfigDir(), res.Name+".log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command("/bin/sh", path)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = os.WriteFile(pidPath, []byte(fmt.Sprint(cmd.Process.Pid)+"\n"), 0o600)
	return nil
}

func startEnrollDocker(res enrollRedeemResponse, envPath string, force bool) error {
	if os.Getenv("BRIDGE_ENROLL_IN_CONTAINER") == "1" {
		exe, err := os.Executable()
		if err != nil || exe == "" {
			exe = "/usr/local/bin/bridge"
		}
		env := append(os.Environ(), "BRIDGE_TOKEN_FILE="+res.TokenFile, "BRIDGE_TOKEN="+res.Token)
		return syscall.Exec(exe, append([]string{exe}, enrollServeArgs(res)...), env)
	}
	image := envOr("BRIDGE_ENROLL_DOCKER_IMAGE", "bridge-executor:latest")
	name := "bridge-" + res.Name
	// 已在跑且没有 -force：绝不顶掉现有会话；同码重跑会在此之前
	// 被 alreadyRunning 拦住，只有新注册码/显式 -force 才会重建。
	if dockerRunning(name) {
		if !force {
			return fmt.Errorf("容器 %s 已在运行；确认要替换请加 -force", name)
		}
	} else if runQuiet("docker", "inspect", name) == nil {
		// 停止的旧容器没有会话，可以安全重建以加载新 token。
		_ = runQuiet("docker", "rm", "-f", name)
	}
	if force || runQuiet("docker", "inspect", name) != nil {
		_ = runQuiet("docker", "rm", "-f", name)
	}
	args := []string{"run", "-d", "--name", name, "--restart", "unless-stopped", "--network", "host",
		"--env-file", envPath, "-v", "/work:/work", image}
	args = append(args, enrollServeArgs(res)...)
	if err := runQuiet("docker", args...); err != nil {
		return fmt.Errorf("%v（镜像 %s 不存在时请先 docker build/tag，或设 BRIDGE_ENROLL_DOCKER_IMAGE）", err, image)
	}
	return nil
}

func readFileQuiet(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}

// dockerRunning 只看 State.Running 的输出，避免容器存在但已停止时误判“在跑”。
func dockerRunning(name string) bool {
	out, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", name).Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func runQuiet(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %v: %s", name, args, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
