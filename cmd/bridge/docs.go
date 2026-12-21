package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/docbundle"
)

// cmdDocs 生成 execution-path 文档的租约可见 bundle。
//
//	bridge docs bundle [-dir docs/executor-guides] [-out DIR] [-prefix PATH] [-json]
//
// 不带 -out 时只打印 manifest（便于 keeper 在渲染 bootstrap 前先核对）；
// 带 -out 时把 Markdown 文件按 logicalPath 复制到目标目录，并在根目录写
// manifest.json。后者正是 staging bundle 可直接消费的形状。
func cmdDocs(args []string) {
	const usage = "用法: bridge docs bundle [-dir DIR] [-out DIR] [-prefix PATH] [-json]"
	if len(args) == 0 || args[0] != "bundle" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	fs := flag.NewFlagSet("docs bundle", flag.ExitOnError)
	dir := fs.String("dir", docbundle.DefaultPrefix, "executor guides 源目录")
	out := fs.String("out", "", "输出目录（空=只打印 manifest）")
	prefix := fs.String("prefix", docbundle.DefaultPrefix, "manifest 逻辑前缀")
	jsonOut := fs.Bool("json", false, "打印完整 manifest JSON")
	fs.Parse(args[1:])

	m, err := docbundle.Build(*dir, docbundle.Options{Prefix: *prefix})
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge docs bundle: %v\n", err)
		os.Exit(1)
	}
	if *out != "" {
		if err := docbundle.WriteDir(*dir, *out, m); err != nil {
			fmt.Fprintf(os.Stderr, "bridge docs bundle: %v\n", err)
			os.Exit(1)
		}
	}
	if *jsonOut || *out == "" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(m); err != nil {
			fmt.Fprintf(os.Stderr, "bridge docs bundle: %v\n", err)
			os.Exit(1)
		}
		return
	}
	fmt.Printf("docs bundle: %d files -> %s\n", len(m.Files), *out)
	fmt.Printf("manifest: %s/%s\n", *out, docbundle.ManifestFile)
	for _, f := range m.Files {
		fmt.Printf("  %s (%d bytes, %s)\n", f.LogicalPath, f.Size, f.SHA256[:12])
	}
}
