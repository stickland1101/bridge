package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/backtest"
)

// cmdBacktest exposes the read-only candidate-tree planner skeleton.
//
//	bridge backtest plan -config plan.json [-changed a.go,b.go] [-requests]
//
// It never enqueues or mutates the lane queue; -requests only renders the
// lanequeue.EnqueueRequest list that a caller could submit.
func cmdBacktest(args []string) {
	fs := flag.NewFlagSet("backtest", flag.ExitOnError)
	configPath := fs.String("config", "", "plan input JSON 路径（- 表示 stdin）")
	changed := fs.String("changed", "", "追加的变更路径（逗号分隔，仓库相对路径）")
	changedFile := fs.String("changed-file", "", "追加的变更路径文件（每行一条）")
	requests := fs.Bool("requests", false, "同时输出 lanequeue enqueue 请求（只渲染，不入队）")
	dispatchPrefix := fs.String("dispatch-prefix", "", "requests: dispatch_id 前缀（默认 bt-<digest12>）")
	agentType := fs.String("agent", "", "requests: 缺省 agent 类型")
	workingDir := fs.String("dir", "", "requests: 工作目录（生成请求时必填）")
	promptRefPrefix := fs.String("prompt-ref-prefix", "", "requests: 候选未设 prompt_ref 时的前缀")
	ttl := fs.Duration("ttl", 0, "requests: 票据 TTL（0 表示队列默认）")

	flagArgs, rest := splitFlags(args, "requests")
	if err := fs.Parse(flagArgs); err != nil {
		os.Exit(2)
	}
	sub := "plan"
	if len(rest) > 0 {
		sub = rest[0]
		rest = rest[1:]
	}
	switch sub {
	case "plan":
		if len(rest) > 0 {
			fmt.Fprintln(os.Stderr, "用法: bridge backtest plan -config FILE [-changed a,b] [-requests ...]")
			os.Exit(2)
		}
		if err := runBacktestPlan(*configPath, *changed, *changedFile, *dispatchPrefix, *agentType,
			*workingDir, *promptRefPrefix, *ttl, *requests, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "bridge backtest plan: %v\n", err)
			os.Exit(1)
		}
	case "help", "-h", "--help":
		backtestUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "未知 backtest 子命令 %q\n", sub)
		backtestUsage(os.Stderr)
		os.Exit(2)
	}
}

func backtestUsage(w io.Writer) {
	fmt.Fprint(w, `用法: bridge backtest plan -config FILE [flags]

读取候选目录 JSON（{"changed_paths":[...],"candidates":[...]}），按变更路径选择
候选并补齐依赖闭包，输出规范候选树与 sha256 digest。

flags:
  -changed a.go,b.go       追加变更路径（逗号分隔）
  -changed-file FILE       追加变更路径（每行一条）
  -requests                额外渲染 lanequeue enqueue 请求（只渲染，不入队）
  -dispatch-prefix P       dispatch_id 前缀（默认 bt-<digest12>）
  -agent TYPE              -requests 时的缺省 agent 类型
  -dir DIR                 -requests 时必填的工作目录
  -prompt-ref-prefix P     候选无 prompt_ref 时使用 P+candidate_id
  -ttl 45m                 请求 TTL（0 表示使用队列默认）
`)
}

func runBacktestPlan(configPath, changedRaw, changedFile, dispatchPrefix, agentType,
	workingDir, promptRefPrefix string, ttl time.Duration, requests bool, out io.Writer) error {
	var data []byte
	var err error
	if strings.TrimSpace(configPath) == "" || configPath == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(configPath)
	}
	if err != nil {
		return fmt.Errorf("读取配置: %w", err)
	}
	input, err := decodePlanInput(data)
	if err != nil {
		return err
	}
	for _, item := range strings.Split(changedRaw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			input.ChangedPaths = append(input.ChangedPaths, item)
		}
	}
	if strings.TrimSpace(changedFile) != "" {
		raw, err := os.ReadFile(changedFile)
		if err != nil {
			return fmt.Errorf("读取 -changed-file: %w", err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				input.ChangedPaths = append(input.ChangedPaths, line)
			}
		}
	}
	tree, err := backtest.BuildTree(input)
	if err != nil {
		return err
	}
	payload := map[string]any{"ok": true, "tree": tree}
	if requests {
		reqs, err := tree.EnqueueRequests(backtest.EnqueueOptions{
			DispatchPrefix: dispatchPrefix, AgentType: agentType, WorkingDir: workingDir,
			PromptRefPrefix: promptRefPrefix, TTL: ttl,
		})
		if err != nil {
			return err
		}
		payload["requests"] = reqs
	}
	writeJSON(out, payload)
	return nil
}

func decodePlanInput(data []byte) (backtest.PlanInput, error) {
	var in backtest.PlanInput
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return backtest.PlanInput{}, fmt.Errorf("解析配置: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return backtest.PlanInput{}, fmt.Errorf("解析配置: 只允许一个 JSON 对象")
	}
	return in, nil
}
