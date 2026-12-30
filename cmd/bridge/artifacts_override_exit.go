package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/artifact"
)

// runArtifactOverrideExit 是 plan-df391f85 的生产 caller：把
// internal/artifact 的 JudgeOverrideExit/RemoveOverrideIfReady 接到
// `bridge artifacts override-exit`。默认 dry-run 只判定不碰文件；
// apply=true 且判定 ready 时才备份删除 override 并跑 ensureVerify，
// 验证失败由 RemoveOverrideIfReady 回滚。keep/unknown 一律不动。
func runArtifactOverrideExit(path, sourceSHA string, apply bool, ensureVerify func() error) (artifact.OverrideExitVerdict, error) {
	embedded, err := artifact.DefaultAgents()
	if err != nil {
		return unknownOverrideExitVerdict("load embedded manifest: " + err.Error()), err
	}
	if apply {
		return artifact.RemoveOverrideIfReady(path, embedded, sourceSHA, ensureVerify)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return artifact.JudgeOverrideExit(embedded, nil, sourceSHA), nil
		}
		return unknownOverrideExitVerdict("read override: " + err.Error()), err
	}
	var override artifact.Manifest
	if err := json.Unmarshal(raw, &override); err != nil {
		return unknownOverrideExitVerdict("parse override: " + err.Error()), err
	}
	return artifact.JudgeOverrideExit(embedded, &override, sourceSHA), nil
}

// unknownOverrideExitVerdict 是所有本地失败的统一出口：状态 unknown、
// CanDelete=false，调用方永不在证据缺失时删 override。
func unknownOverrideExitVerdict(reason string) artifact.OverrideExitVerdict {
	return artifact.OverrideExitVerdict{
		State:   artifact.OverrideUnknown,
		Reasons: []string{reason},
	}
}

type overrideExitOptions struct {
	ManifestPath string
	SourceSHA    string
	Apply        bool
	JSON         bool
}

func parseOverrideExitArgs(args []string) (overrideExitOptions, error) {
	fs := flag.NewFlagSet("artifacts override-exit", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	manifestPath := fs.String("manifest", "", "override 清单路径（默认 DefaultManifestPath）")
	sourceSHA := fs.String("source-sha256", "", "源仓当前发布的 pi-acp-pkg sha256（必填）")
	apply := fs.Bool("apply", false, "判定 ready 时备份删除 override（默认 dry-run）")
	jsonOut := fs.Bool("json", false, "机器可读输出")
	if err := fs.Parse(args); err != nil {
		return overrideExitOptions{}, err
	}
	opts := overrideExitOptions{
		ManifestPath: *manifestPath,
		SourceSHA:    strings.TrimSpace(*sourceSHA),
		Apply:        *apply,
		JSON:         *jsonOut,
	}
	if opts.SourceSHA == "" {
		return opts, fmt.Errorf("-source-sha256 必填（源仓当前 pi-acp-pkg sha256，未知源永不删 override）")
	}
	if opts.ManifestPath == "" {
		opts.ManifestPath = artifact.DefaultManifestPath()
	}
	return opts, nil
}

func formatOverrideExitVerdict(v artifact.OverrideExitVerdict, apply, jsonOut bool) (string, error) {
	if jsonOut {
		raw, err := json.MarshalIndent(v, "", "  ")
		return string(raw), err
	}
	return fmt.Sprintf("override-exit state=%s can_delete=%v apply=%v backup=%s reasons=%s",
		v.State, v.CanDelete, apply, v.BackupPath, strings.Join(v.Reasons, "; ")), nil
}

// verifyEmbeddedOverrideArtifact 是 apply 后的 ensureVerify：重载 embedded
// agents 清单（pi-acp-pkg 在 agents.json，colab.json 无此 spec）并核
// pi-acp-pkg spec 存在且带 sha，证明删 override 后仍有清单可用。
func verifyEmbeddedOverrideArtifact() error {
	embedded, err := artifact.DefaultAgents()
	if err != nil {
		return err
	}
	return verifyOverrideArtifactSpec(embedded)
}

func verifyOverrideArtifactSpec(m *artifact.Manifest) error {
	if m != nil {
		for _, s := range m.Artifacts {
			if s.Name == artifact.OverrideArtifactName && s.SHA256 != "" {
				return nil
			}
		}
	}
	return fmt.Errorf("embedded manifest missing %s spec with sha256", artifact.OverrideArtifactName)
}

// cmdArtifactsOverrideExit 处理 `bridge artifacts override-exit
// -source-sha256 HEX [-apply] [-manifest PATH] [-json]`。本地判定，
// 不选 backend、不联网；默认 dry-run。
func cmdArtifactsOverrideExit(args []string) {
	os.Exit(runOverrideExitCLI(args, os.Stdout, os.Stderr))
}

func runOverrideExitCLI(args []string, stdout, stderr io.Writer) int {
	opts, err := parseOverrideExitArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "用法: bridge artifacts override-exit -source-sha256 HEX [-apply] [-manifest PATH] [-json]\n%v\n", err)
		return 2
	}
	v, err := runArtifactOverrideExit(opts.ManifestPath, opts.SourceSHA, opts.Apply, verifyEmbeddedOverrideArtifact)
	out, ferr := formatOverrideExitVerdict(v, opts.Apply, opts.JSON)
	if ferr == nil {
		fmt.Fprintln(stdout, out)
	}
	if err != nil {
		fmt.Fprintf(stderr, "bridge artifacts override-exit: %v\n", err)
		return 1
	}
	return 0
}
