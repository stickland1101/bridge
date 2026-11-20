package main

// bridge admin — 管理 dash 的管理员账号与审计（纯文件操作，无需运行中的服务）。
//
//   bridge admin list
//   bridge admin add <user> <admin|viewer> [-pass XXX | 环境变量 BRIDGE_ADMIN_PASS]
//   bridge admin passwd <user>
//   bridge admin del <user>
//   bridge admin audit [-n 50]

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stickland1101/bridge/internal/dash"
)

func defaultAdminFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "admins.json"
	}
	return filepath.Join(dir, "bridge", "admins.json")
}

func defaultAuditFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "audit.jsonl"
	}
	return filepath.Join(dir, "bridge", "audit.jsonl")
}

func cmdAdmin(args []string) {
	if len(args) == 0 {
		adminUsage()
		os.Exit(2)
	}
	sub := args[0]
	rest := args[1:]

	fs := flag.NewFlagSet("admin", flag.ExitOnError)
	adminFile := fs.String("admin-file", defaultAdminFile(), "账号文件路径")
	auditFile := fs.String("audit-file", defaultAuditFile(), "审计文件路径")
	pass := fs.String("pass", "", "新密码（留空则从 BRIDGE_ADMIN_PASS 或 stdin 读取）")
	n := fs.Int("n", 50, "审计条数")

	// 允许 flag 出现在位置参数之后（如：admin add root admin -pass xxx）。
	// Go flag 遇到首个位置参数就停止，故先把 flag token 提前。
	rest = reorderFlags(rest)
	fs.Parse(rest)
	pos := fs.Args()

	// 打开或新建账号库。
	store, err := dash.NewAdminStore(*adminFile, *auditFile, "", "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开账号库失败: %v\n", err)
		os.Exit(1)
	}

	switch sub {
	case "list":
		if !store.Enabled() {
			fmt.Println("（尚未创建账号，先用 add 添加一个 admin）")
			return
		}
		users := store.ListUsers()
		fmt.Printf("%-16s  %s\n", "用户", "角色")
		for _, u := range users {
			fmt.Printf("%-16s  %s\n", u["user"], u["role"])
		}

	case "add", "passwd":
		if len(pos) < 1 {
			fmt.Fprintf(os.Stderr, "用法: bridge admin %s <user> [admin|viewer]\n", sub)
			os.Exit(2)
		}
		user := pos[0]
		role := "viewer"
		if sub == "add" && len(pos) >= 2 {
			role = pos[1]
		}
		pw := resolvePass(*pass, sub == "passwd")
		if pw == "" {
			fmt.Fprintln(os.Stderr, "密码不能为空")
			os.Exit(2)
		}
		if err := store.UpsertUser(user, pw, role); err != nil {
			fmt.Fprintf(os.Stderr, "保存失败: %v\n", err)
			os.Exit(1)
		}
		store.Audit(&dash.Principal{User: currentUser(), Role: dash.RoleAdmin}, "cli.admin."+sub, user, true, "", "")
		fmt.Printf("已写入账号 %s（角色 %s）\n", user, role)
		if sub == "add" && role == dash.RoleAdmin {
			fmt.Println("提示：这是管理员账号，请妥善保管密码。")
		}

	case "del":
		if len(pos) < 1 {
			fmt.Fprintln(os.Stderr, "用法: bridge admin del <user>")
			os.Exit(2)
		}
		if err := store.DelUser(pos[0]); err != nil {
			fmt.Fprintf(os.Stderr, "删除失败: %v\n", err)
			os.Exit(1)
		}
		store.Audit(&dash.Principal{User: currentUser(), Role: dash.RoleAdmin}, "cli.admin.del", pos[0], true, "", "")
		fmt.Println("已删除", pos[0])

	case "audit":
		entries := store.RecentAudit(*n)
		if len(entries) == 0 {
			fmt.Println("（暂无审计记录）")
			return
		}
		for _, e := range entries {
			status := "OK"
			if !e.OK {
				status = "FAIL"
			}
			fmt.Printf("%d  %-10s %-20s %-24s %s %s\n",
				e.TS, e.User, e.Action, e.Target, status, e.Reason)
		}

	default:
		adminUsage()
		os.Exit(2)
	}
}

// reorderFlags 把 flag token 提到位置参数前面，兼容 `admin add user role -pass X` 的写法。
// 只处理本命令已知的 flag，未知 token 一律当作位置参数（保持原顺序）。
func reorderFlags(args []string) []string {
	known := map[string]bool{
		"-admin-file": true, "-audit-file": true, "-pass": true, "-n": true,
		"--admin-file": true, "--audit-file": true, "--pass": true, "--n": true,
	}
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		name := a
		if k := strings.IndexByte(a, '='); k >= 0 {
			name = a[:k]
		}
		if known[name] {
			flags = append(flags, a)
			// 非 = 形式且不是布尔 flag，吞掉下一个值。
			if strings.IndexByte(a, '=') < 0 && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

// resolvePass 从 flag / 环境变量 / stdin 读取密码。
func resolvePass(flagPass string, confirm bool) string {
	if flagPass != "" {
		return flagPass
	}
	if env := os.Getenv("BRIDGE_ADMIN_PASS"); env != "" {
		return env
	}
	fmt.Fprint(os.Stderr, "密码: ")
	r := bufio.NewReader(os.Stdin)
	line, _ := r.ReadString('\n')
	pw := strings.TrimRight(line, "\r\n")
	if confirm {
		fmt.Fprint(os.Stderr, "确认: ")
		line2, _ := r.ReadString('\n')
		if pw != strings.TrimRight(line2, "\r\n") {
			fmt.Fprintln(os.Stderr, "两次输入不一致")
			return ""
		}
	}
	return pw
}

func currentUser() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "cli"
}

func adminUsage() {
	fmt.Fprintf(os.Stderr, `bridge admin — 管理面板管理员账号

用法:
  bridge admin list
  bridge admin add <user> <admin|viewer> [-pass PASS]
  bridge admin passwd <user> [-pass PASS]
  bridge admin del <user>
  bridge admin audit [-n 50]

密码来源优先级: -pass > 环境变量 BRIDGE_ADMIN_PASS > stdin 交互输入
`)
}
