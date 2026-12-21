// bridge config check：把 deploy/watchdog/config-guard.sh 的断言搬进二进制。
//
// 原来靠 shell+grep 巡检两件"错一次就全网失联"的配置：
//  1. relay 的注册地址必须绑回环——静态模式看 RELAY_LISTEN，多 group
//     模式看 RELAY_POLICY_DIR（策略里的 RelayListen 固定 127.0.0.1）；
//  2. nginx 站点必须同时有 443 监听与 /v1/tunnel/register 入口——缺一个，
//     所有执行端都注册不上，而 codeg 只会表现为"claude 起不来"。
//
// 搬进 Go 的理由不是"少一个脚本"，而是这两条断言现在能被表驱动单测覆盖，
// 且能输出机器可读结果（-json），交给 systemd timer 与 dash 复用。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"

	"github.com/stickland1101/bridge/internal/config"
	"path/filepath"
)

const (
	defaultRelayEnv  = "/etc/bridge/relay.env"
	defaultNginxConf = "/etc/nginx/sites-available/code.stickland.top"
	defaultCanonDir  = "/opt/canonical"
)

// relayEnvDrift / nginxDrift 是 internal/config 对应断言的薄 wrapper：
// 断言逻辑收敛进 internal/config，`bridge config check` 与单测共用同一份
// 实现，行为不变（旧单测仍调这两个名字）。
func relayEnvDrift(content string) string { return config.CheckRelayEnv(content) }
func nginxDrift(content string) string    { return config.CheckNginx(content) }

// configCheck 是一条断言的执行结果。
type configCheck struct {
	Kind     string `json:"kind"` // relay | nginx
	Name     string `json:"name"`
	File     string `json:"file"`
	OK       bool   `json:"ok"`
	Drift    string `json:"drift,omitempty"`
	Restored bool   `json:"restored,omitempty"`
	Note     string `json:"note,omitempty"`
}

func cmdConfig(args []string) {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(os.Stderr, "用法: bridge config check [-restore] [-json] [-relay-env P] [-nginx-conf P] [-canonical DIR]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("config check", flag.ExitOnError)
	relayEnv := fs.String("relay-env", defaultRelayEnv, "relay 的环境文件")
	nginxConf := fs.String("nginx-conf", defaultNginxConf, "nginx 站点配置")
	canonDir := fs.String("canonical", defaultCanonDir, "黄金副本目录（-restore 时从这里恢复）")
	restore := fs.Bool("restore", false, "出现漂移时从黄金副本恢复（默认只报告）")
	maintFlag := fs.String("maint-flag", "/run/codeg-maintenance", "维护标志文件存在时直接跳过（改配置中，别来抢）")
	restartUnit := fs.String("restart-unit", "bridge-relay", "relay.env 被恢复后要重启的 unit（空=不重启）")
	reload := fs.Bool("reload", false, "nginx 恢复后校验语法并 reload（仅 -restore 时生效）")
	asJSON := fs.Bool("json", false, "输出 JSON")
	fs.Parse(args[1:])

	// 维护窗口内跳过：此时配置正在被有意修改，恢复只会和操作者打架。
	if *maintFlag != "" {
		if _, err := os.Stat(*maintFlag); err == nil {
			fmt.Printf("SKIP     %s 存在，维护中\n", *maintFlag)
			return
		}
	}

	checks := []configCheck{
		checkOne("relay", "relay.env 绑定回环", *relayEnv, *canonDir, "relay.env", *restore, relayEnvDrift),
		// 站点文件的黄金副本历史上固定叫 code.stickland.top；先用目标同名，
		// 找不到再退回这个名字——两边都能覆盖，迁移域名时不必改代码。
		checkOne("nginx", "nginx 443 隧道入口", *nginxConf, *canonDir, filepath.Base(*nginxConf), *restore, nginxDrift),
	}

	// 环境变量集中校验（internal/config）：非法 env 值 fail-closed，
	// 在这里与文件漂移用同一格式报告。
	if _, err := config.LoadFromEnv(); err != nil {
		checks = append(checks, configCheck{Kind: "env", Name: "环境变量校验", File: "(environment)", Drift: err.Error()})
	} else {
		checks = append(checks, configCheck{Kind: "env", Name: "环境变量校验", File: "(environment)", OK: true})
	}

	failed := 0
	nginxRestored := false
	relayRestored := false
	for _, c := range checks {
		if !c.OK {
			failed++
		}
		switch {
		case c.Restored && c.Kind == "nginx":
			nginxRestored = true
		case c.Restored && c.Kind == "relay":
			relayRestored = true
		}
	}

	if nginxRestored && *reload {
		if out, err := exec.Command("nginx", "-t").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "nginx -t 失败，跳过 reload: %v\n%s", err, out)
		} else if out, err := exec.Command("systemctl", "reload", "nginx").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "systemctl reload nginx 失败: %v\n%s", err, out)
		}
	}

	if *asJSON {
		b, _ := json.MarshalIndent(map[string]any{"ok": failed == 0, "checks": checks}, "", "  ")
		fmt.Println(string(b))
	} else {
		for _, c := range checks {
			switch {
			case c.Restored:
				fmt.Printf("RESTORED %s (%s)：%s\n", c.Name, c.File, c.Drift)
			case c.OK:
				fmt.Printf("OK       %s (%s)\n", c.Name, c.File)
			default:
				fmt.Printf("DRIFT    %s (%s)：%s%s\n", c.Name, c.File, c.Drift, c.Note)
			}
		}
	}
	// 修复动作放在输出之后：先让日志按"发现了什么"的顺序说话，
	// 再报告"做了什么"——否则 journal 里 RESTART 会跑到 RESTORED 前面。
	if nginxRestored && *reload {
		if out, err := exec.Command("nginx", "-t").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "nginx -t 失败，跳过 reload: %v\n%s", err, out)
		} else if out, err := exec.Command("systemctl", "reload", "nginx").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "systemctl reload nginx 失败: %v\n%s", err, out)
		} else {
			fmt.Println("RELOAD   nginx（语法校验通过）")
		}
	}
	// 恢复 relay.env 后必须重启 relay：配置文件换了，进程还绑在旧地址上，
	// 等于"看起来修好了、实际仍然失联"。这一步老脚本有，搬过来时不能丢。
	if relayRestored && *restartUnit != "" {
		if out, err := exec.Command("systemctl", "restart", *restartUnit).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "systemctl restart %s 失败: %v\n%s", *restartUnit, err, out)
		} else {
			fmt.Printf("RESTART  %s（relay.env 已换，进程需按新配置重绑）\n", *restartUnit)
		}
	}

	if failed > 0 {
		os.Exit(1)
	}
}

// resolveCanonical 在黄金副本目录里找一个可用副本：优先与目标同名的，
// 其次回退到历史上固定的 code.stickland.top（nginx 站点）。
func resolveCanonical(dir, name string) string {
	first := filepath.Join(dir, name)
	if _, err := os.Stat(first); err == nil {
		return first
	}
	if legacy := filepath.Join(dir, "code.stickland.top"); legacy != first {
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return first // 都不存在：返回首选路径，报错信息里给出它就是最贴切的
}

// checkOne 读文件 → 断言 →（可选）从黄金副本恢复 → 重新断言。
// 恢复后仍不合规就保留漂移状态：不能因为"我 cp 过了"就当作修好。
func checkOne(kind, name, file, canonDir, canonName string, restore bool, drift func(string) string) configCheck {
	canonical := resolveCanonical(canonDir, canonName)
	c := configCheck{Kind: kind, Name: name, File: file}
	raw, err := os.ReadFile(file)
	if err != nil {
		c.Drift = "读取失败: " + err.Error()
	} else if d := drift(string(raw)); d != "" {
		c.Drift = d
	} else {
		c.OK = true
		return c
	}
	if !restore {
		c.Note = "（用 -restore 从 " + canonical + " 恢复）"
		return c
	}
	if _, err := os.Stat(canonical); err != nil {
		c.Note = "（黄金副本不存在: " + canonical + "）"
		return c
	}
	want, err := os.ReadFile(canonical)
	if err != nil {
		c.Note = "（读取黄金副本失败: " + err.Error() + "）"
		return c
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(file); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(file, want, mode); err != nil {
		c.Note = "（写回失败: " + err.Error() + "）"
		return c
	}
	if d := drift(string(want)); d != "" {
		c.Note = "（恢复后仍不合规: " + d + "）"
		return c
	}
	c.OK = true
	c.Restored = true
	return c
}
