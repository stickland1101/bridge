package credgate

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
)

// RunRefreshLane implements `bridge cred refresh-lane`. Output is a
// secret-free Audit JSON (or a concise text line). Exit code 0 = ok.
func RunRefreshLane(args []string, runningVersion string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cred refresh-lane", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bridgePath := fs.String("bridge-path", "", "bridge binary path")
	installDir := fs.String("install-dir", "", "shim install dir")
	stagedDir := fs.String("staged-dir", "", "legacy staged PAT dir to scrub")
	required := fs.String("required-version", "", "required on-disk bridge version")
	brokerURL := fs.String("broker-url", "", "broker base URL (BRIDGE_CRED_URL form) for GitHub->broker git remote rewrite; default: env")
	url := fs.String("url", "", "bridge updater URL")
	sha := fs.String("sha256", "", "bridge updater sha256")
	jsonOut := fs.Bool("json", false, "emit JSON audit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	cfg := Config{
		Enabled:         true,
		BridgeVersion:   runningVersion,
		BridgePath:      *bridgePath,
		InstallDir:      *installDir,
		RequiredVersion: *required,
		BridgeURL:       *url,
		BridgeSHA256:    *sha,
		BrokerURL:       *brokerURL,
	}
	if *stagedDir != "" {
		cfg.StagedDirs = []string{*stagedDir}
	}
	g := New(cfg, Deps{Getenv: getenv, Logf: func(string, ...any) {}})
	audit, err := g.RefreshLocal(context.Background())
	if *jsonOut {
		_ = json.NewEncoder(stdout).Encode(audit)
	} else {
		fmt.Fprintf(stdout, "CRED-REFRESH-LANE result=%s action=%s old=%s disk=%s required=%s git_remote_rewrite=%d err=%s\n",
			audit.Result, audit.RefreshAction, audit.OldRunningVersion, audit.DiskVersion,
			audit.RequiredVersion, audit.GitRemoteRewrite, audit.ErrorClass)
	}
	if err != nil {
		return 1
	}
	return 0
}
