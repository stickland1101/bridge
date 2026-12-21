package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/deployorder"
)

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

func parseVerdict(s string) (deployorder.Verdict, error) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "PASS":
		return deployorder.PASS, nil
	case "FAIL":
		return deployorder.FAIL, nil
	case "UNKNOWN":
		return deployorder.UNKNOWN, nil
	default:
		return "", fmt.Errorf("invalid verdict %q (want PASS|FAIL|UNKNOWN)", s)
	}
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("deploy-order", flag.ContinueOnError)
	fs.SetOutput(stderr)
	manifestPath := fs.String("manifest", "", "deploy manifest JSON (version=1 schema)")
	statePath := fs.String("state", "", "state journal path")
	dryRun := fs.Bool("dry-run", false, "print plan without backend mutation or state write")
	escape := fs.Bool("escape-hatch", false, "explicit emergency bypass of acceptance gates")
	escapeReason := fs.String("escape-reason", "", "mandatory audit reason for --escape-hatch")
	pre := fs.String("mock-pre", "PASS", "mock pre acceptance verdict PASS|FAIL|UNKNOWN")
	post := fs.String("mock-post", "PASS", "mock post acceptance verdict PASS|FAIL|UNKNOWN")
	asJSON := fs.Bool("json", false, "emit JSON result")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*manifestPath) == "" {
		fmt.Fprintln(stderr, "deploy-order: --manifest is required")
		return 2
	}
	if !*dryRun && strings.TrimSpace(*statePath) == "" {
		fmt.Fprintln(stderr, "deploy-order: --state is required unless --dry-run")
		return 2
	}
	preV, err := parseVerdict(*pre)
	if err != nil {
		fmt.Fprintln(stderr, "deploy-order:", err)
		return 2
	}
	postV, err := parseVerdict(*post)
	if err != nil {
		fmt.Fprintln(stderr, "deploy-order:", err)
		return 2
	}
	m, err := deployorder.ReadManifest(*manifestPath)
	if err != nil {
		fmt.Fprintln(stderr, "deploy-order: manifest:", err)
		return 1
	}
	mb := deployorder.NewMockBackend(preV, postV)
	res, err := deployorder.Run(m, mb, deployorder.Options{
		StatePath:    *statePath,
		DryRun:       *dryRun,
		EscapeHatch:  *escape,
		EscapeReason: *escapeReason,
	})
	if err != nil {
		fmt.Fprintln(stderr, "deploy-order:", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
	} else {
		tag := "DEPLOY_ORDER"
		if res.DryRun {
			tag = "DEPLOY_ORDER_DRY_RUN"
		}
		fmt.Fprintf(stdout, "%s status=%s phase=%s release_id=%s escaped=%t\n",
			tag, res.Status, res.Phase, res.ReleaseID, res.Escaped)
		for _, step := range res.Steps {
			fmt.Fprintln(stdout, "STEP "+step)
		}
		for _, op := range mb.Ops {
			fmt.Fprintln(stdout, "BACKEND_OP "+op)
		}
	}
	switch res.Status {
	case deployorder.PASS, deployorder.DRY_RUN, deployorder.ESCAPED:
		return 0
	case deployorder.FAIL:
		return 1
	case deployorder.UNKNOWN:
		return 2
	default:
		return 1
	}
}
