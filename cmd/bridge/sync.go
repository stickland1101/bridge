package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathmap"
)

// cmdSync 用 tar 搬运目录。
//
// 刻意只做"显式调用"，不做周期后台循环：
// 上一版每 60 秒 rsync 整个 75M 目录，直接把小服务器磁盘 IO 打满、codeg 卡死。
// 现在改成显式触发，单次单向后即结束。
func cmdSync(args []string) {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	cfgPath := fs.String("config", "", "后端配置文件")
	backend := fs.String("backend", "", "强制指定后端")
	to := fs.String("to", "", "push 时的远端目标路径（默认按 path_map 推导）")
	from := fs.String("from", "", "pull 时的远端源路径（默认按 path_map 推导）")
	// Go 的 flag 遇到第一个位置参数就停止解析，而 sync 的自然写法是
	// "sync push <dir> -to /remote"，所以先把标志提到前面再解析。
	flagArgs, rest := splitFlags(args)
	fs.Parse(flagArgs)
	if len(rest) < 2 {
		fmt.Fprintln(os.Stderr, "用法: bridge sync push|pull <local-dir> [-to REMOTE | -from REMOTE]")
		os.Exit(2)
	}
	mode, local := rest[0], filepath.Clean(rest[1])

	rt := mustRouter(*cfgPath)
	conf := rt.Config()

	var remote string
	switch mode {
	case "push":
		st, err := os.Stat(local)
		if err != nil || !st.IsDir() {
			fmt.Fprintf(os.Stderr, "待推送目录不可用: %s\n", local)
			os.Exit(2)
		}
		remote = *to
		if remote == "" {
			remote = pathmap.Map(local, conf.PathMap)
		}
	case "pull":
		// 拉取是"恢复"语义，本地目录不存在是正常的，直接创建。
		if err := os.MkdirAll(local, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "无法创建目标目录: %v\n", err)
			os.Exit(2)
		}
		remote = *from
		if remote == "" {
			remote = pathmap.Map(local, conf.PathMap)
		}
	default:
		fmt.Fprintf(os.Stderr, "未知模式 %q，应为 push 或 pull\n", mode)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	b := pickRemoteBackend(rt, ctx, *backend)
	c := client.New(b)

	if mode == "push" {
		n, err := c.PushDir(ctx, local, remote)
		if err != nil {
			fmt.Fprintf(os.Stderr, "push 失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("push 完成: %s -> %s:%s (%s, 压缩后)\n", local, b.Name, remote, human(n))
		return
	}
	n, err := c.PullDir(ctx, remote, local)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pull 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("pull 完成: %s:%s -> %s (%d 个文件)\n", b.Name, remote, local, n)
}

// splitFlags 把 "-k v" / "-k=v" 与位置参数分离，支持标志出现在任意位置。
// 仅适用于全字符串标志（本命令即是）。
// splitFlags 把参数分成“flag 区”和“位置参数区”，供不接受位置参数在前面的
// 子命令使用。boolFlags 里的名字是布尔 flag：它们不消费后面的 token，
// 这样 `why -resume sid:x` 不会把 sid 吞成 -resume 的值。
func splitFlags(args []string, boolFlags ...string) (flags, rest []string) {
	isBool := func(a string) bool {
		name := strings.TrimLeft(a, "-")
		if i := strings.IndexByte(name, '='); i >= 0 {
			name = name[:i]
		}
		for _, b := range boolFlags {
			if name == b {
				return true
			}
		}
		return false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			// 下一个 token 也是 flag、或当前是布尔 flag 时不当作值：否则
			// 会把位置参数/后面的 -config 吞掉。需要以 '-' 开头的值请用
			// -flag=value。
			if !strings.Contains(a, "=") && !isBool(a) && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		rest = append(rest, a)
	}
	return
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
