package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/artifact"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// cmdArtifacts 管理执行端上的外部工件（ACP adapter/CLI、符号链接）。
//
//	bridge artifacts list                      # 显示清单（不联网）
//	bridge artifacts ensure [-backend colab]   # 幂等安装/校验
//	bridge artifacts gc     [-backend colab]   # 清理未引用缓存与过期临时文件
//	bridge artifacts override-exit -source-sha256 HEX [-apply] [-json]  # override 退出判定（默认 dry-run，本地）
//
// 这是对 docs/acp-remote-pilot.md 里手工 curl/tar/ln 的产品化：清单带
// sha256，缓存按内容寻址，重复执行只做 stat/hash，不会再拉一遍 215MB。
func cmdArtifacts(args []string) {
	const usage = "用法: bridge artifacts list|ensure|gc|override-exit [-backend colab] [-manifest PATH] [-cwd DIR] [-timeout N] [-ttl 168h] [-json] [-v]"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	sub := args[0]
	if sub == "override-exit" {
		// 本地判定，不选 backend、不联网，须在 chooseArtifactBackend 前分流。
		cmdArtifactsOverrideExit(args[1:])
		return
	}
	fs := flag.NewFlagSet("artifacts "+sub, flag.ExitOnError)
	manifestPath := fs.String("manifest", "", "工件清单路径（默认 ~/.config/bridge/artifacts.json，缺省用内置清单）")
	backend := fs.String("backend", "colab", "目标后端名（空=按预检选择）")
	cfgPath := fs.String("config", "", "后端配置文件")
	cwd := fs.String("cwd", "/tmp", "远端工作目录")
	timeout := fs.Duration("timeout", 15*time.Minute, "远端执行超时")
	ttl := fs.Duration("ttl", 7*24*time.Hour, "gc 保留未引用缓存的时长")
	jsonOut := fs.Bool("json", false, "机器可读输出")
	verbose := fs.Bool("v", false, "打印安装过程")
	fallback := fs.Bool("fallback", false, "指定后端不可用时改选其它远端")
	fs.Parse(args[1:])

	m, src, err := artifact.LoadOrDefault(*manifestPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge artifacts: %v\n", err)
		os.Exit(1)
	}

	if sub == "list" {
		printArtifactList(m, src, *jsonOut)
		return
	}
	if sub != "ensure" && sub != "gc" {
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n%s\n", sub, usage)
		os.Exit(2)
	}

	target, why, err := chooseArtifactBackend(*cfgPath, *backend, *fallback)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge artifacts: %v\n", err)
		os.Exit(1)
	}
	if *verbose {
		fmt.Fprintf(os.Stderr, "[artifacts] backend=%s reason=%s manifest=%s\n",
			target.Backend.Name, target.Reason, src)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout+30*time.Second)
	defer cancel()
	c := client.New(target.Backend)
	logf := func(string, ...any) {}
	if *verbose {
		logf = func(format string, a ...any) {
			fmt.Fprintf(os.Stderr, "[artifacts] "+format+"\n", a...)
		}
	}
	opts := artifact.EnsureOptions{Cwd: *cwd, Timeout: *timeout, Logf: logf}
	var res artifact.Result
	if sub == "ensure" {
		res, err = artifact.Ensure(ctx, c, m, opts)
	} else {
		res, err = artifact.GC(ctx, c, m, *ttl, opts)
	}
	if err != nil {
		if !*jsonOut {
			fmt.Fprintf(os.Stderr, "bridge artifacts %s: %v\n", sub, err)
			if why != "" {
				fmt.Fprintf(os.Stderr, "预检: %s\n", why)
			}
		}
		os.Exit(1)
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}
	for _, st := range res.Steps {
		switch st.State {
		case "ok":
			fmt.Printf("ok        %-20s %s\n", st.Name, st.Path)
		case "installed":
			fmt.Printf("installed %-20s %s\n", st.Name, st.Path)
		case "link":
			fmt.Printf("link      %s\n", strings.TrimSpace(st.Path+" "+st.Detail))
		case "removed":
			fmt.Printf("removed   %-20s %s\n", st.Name, st.Path)
		case "kept":
			fmt.Printf("kept      %-20s %s\n", st.Name, st.Path)
		case "warning":
			fmt.Printf("warning   %s\n", st.Detail)
		}
	}
	fmt.Printf("%s 完成：backend=%s manifest=%s\n", sub, target.Backend.Name, src)
}

func printArtifactList(m *artifact.Manifest, src string, jsonOut bool) {
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(struct {
			Source   string             `json:"source"`
			Manifest *artifact.Manifest `json:"manifest"`
		}{src, m})
		return
	}
	fmt.Printf("manifest: %s\n", src)
	fmt.Printf("cache:    %s\n", m.CacheDir)
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tKIND\tDEST\tSHA256\tPROVIDES")
	for _, s := range m.Artifacts {
		dest := s.Dest
		if dest == "" {
			dest = s.Prefix
		}
		sha := s.SHA256
		if len(sha) >= 12 {
			sha = sha[:12]
		} else if sha == "" {
			sha = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.Name, s.Kind, dest, sha,
			strings.Join(s.Provides, ","))
	}
	w.Flush()
	for _, l := range m.Links {
		fmt.Printf("link:     %s -> %s\n", l.Path, l.Target)
	}
	for _, p := range m.Require {
		fmt.Printf("require:  %s\n", p)
	}
}

// chooseArtifactBackend 用与 exec/acp-remote 相同的预检选端：健康、槽位、
// 内存/负载、Colab 租约临期/排空/冷却。Want 为空时按优先级选第一个。
func chooseArtifactBackend(cfgPath, want string, fallback bool) (preflight.Target, string, error) {
	rt := mustRouter(cfgPath)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	policy := loadExecPolicy()
	mgr := sched.NewManager(policy, sched.OpenStore(""))
	opts := preflight.Options{Want: want, NeedSession: false, RemoteOnly: true}
	plan, err := preflight.Choose(ctx, rt, mgr, opts)
	if err != nil {
		return preflight.Target{}, "", err
	}
	if plan.OK() {
		return plan.Target, plan.Target.Reason, nil
	}
	rejected := plan.RejectedText()
	if want != "" && fallback {
		opts.Want = ""
		alt, aerr := preflight.Choose(ctx, rt, mgr, opts)
		if aerr == nil && alt.OK() {
			return alt.Target, fmt.Sprintf("%s 不可用（%s），回退 %s",
				want, plan.Rejected[want], alt.Target.Backend.Name), nil
		}
	}
	if want != "" {
		return preflight.Target{}, rejected,
			fmt.Errorf("%s 未通过预检：%s", want, plan.Rejected[want])
	}
	return preflight.Target{}, rejected, fmt.Errorf("没有可用的远端后端：%s", rejected)
}
