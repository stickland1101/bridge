package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/channelhealth"
)

type channelHealthProbeOutput struct {
	OK bool `json:"ok"`
	channelhealth.ProbeReport
}

type channelHealthStatusOutput struct {
	OK bool `json:"ok"`
	channelhealth.Status
}

type channelHealthDecideOutput struct {
	OK bool `json:"ok"`
	channelhealth.Decision
}

func channelHealthConfigPath(flagPath string) string {
	if strings.TrimSpace(flagPath) != "" {
		return strings.TrimSpace(flagPath)
	}
	return strings.TrimSpace(os.Getenv("BRIDGE_CHANNEL_HEALTH_CONFIG"))
}

func channelHealthLoad(jsonOut bool, configPath string) *channelhealth.Config {
	cfg, warnings, err := channelhealth.LoadConfig(configPath)
	if err != nil {
		if jsonOut {
			out := struct {
				OK       bool     `json:"ok"`
				Warnings []string `json:"warnings,omitempty"`
				Errors   []string `json:"errors"`
			}{OK: false, Warnings: warnings, Errors: []string{err.Error()}}
			writeChannelHealthJSON(os.Stdout, out)
		} else {
			for _, w := range warnings {
				fmt.Fprintln(os.Stderr, "warning:", w)
			}
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		os.Exit(1)
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	return cfg
}

func writeChannelHealthJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func cmdChannelHealth(args []string) {
	sub := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "probe":
		cmdChannelHealthProbe(rest)
	case "status":
		cmdChannelHealthStatus(rest)
	case "decide":
		cmdChannelHealthDecide(rest)
	case "shadow":
		cmdChannelHealthShadow(rest)
	case "help", "-h", "--help":
		fmt.Println("usage: bridge channel-health <status|probe|decide|shadow> [flags]")
		fmt.Println("  status [-config FILE] [-state FILE] [-inbox-root DIR] [-json=true|false]")
		fmt.Println("  probe  [-config FILE] [-state FILE] [-inbox-root DIR] [-lane-id ID] [-timeout 20s] [-json]")
		fmt.Println("  decide [-config FILE] [-state FILE] -kind p0|normal|volume [-json]")
		fmt.Println("  shadow [-config FILE] [-state FILE] -kind p0|normal|volume [-log FILE] [-json]")
	default:
		fmt.Fprintf(os.Stderr, "unknown channel-health subcommand %q\n", sub)
		os.Exit(2)
	}
}

func cmdChannelHealthStatus(args []string) {
	fs := flag.NewFlagSet("channel-health status", flag.ContinueOnError)
	configPath := fs.String("config", "", "channel-health config JSON (default BRIDGE_CHANNEL_HEALTH_CONFIG or built-in defaults)")
	statePath := fs.String("state", "", "state file path override")
	inboxRoot := fs.String("inbox-root", "", "inbox root override (state transitions)")
	laneID := fs.String("lane-id", "", "lane id override (state transitions)")
	jsonOut := fs.Bool("json", true, "output JSON (default true)")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	cfg := channelHealthLoad(*jsonOut, channelHealthConfigPath(*configPath))
	if strings.TrimSpace(*statePath) != "" {
		cfg.StatePath = strings.TrimSpace(*statePath)
	}
	if strings.TrimSpace(*inboxRoot) != "" {
		cfg.InboxRoot = strings.TrimSpace(*inboxRoot)
	}
	if strings.TrimSpace(*laneID) != "" {
		cfg.LaneID = strings.TrimSpace(*laneID)
	}
	st, err := channelhealth.BuildStatus(cfg, cfg.EffectiveStatePath(), channelhealth.StatusOptions{})
	ok := err == nil && len(st.Errors) == 0
	if *jsonOut {
		writeChannelHealthJSON(os.Stdout, channelHealthStatusOutput{OK: ok, Status: st})
	} else {
		fmt.Printf("state_path=%s missing=%v generated_at=%s freshness_ttl_s=%d\n", st.StatePath, st.StateMissing, st.GeneratedAt, st.FreshnessTTLS)
		u := st.UsagePolicy
		fmt.Printf("usage_primary=%s stable_model=%s stable_model_ref=%s inflight=%d-%d hard_cap=%d\n",
			u.Primary, u.StableModel, u.StableModelRef, u.StableModelInFlightMin, u.StableModelInFlightMax, u.StableModelHardCap)
		for _, ch := range st.Channels {
			fmt.Printf("%-12s state=%-9s healthy=%-5v classification=%-14s fresh=%-5v age_s=%d cooldown_until=%s\n",
				ch.ID, ch.State, ch.Healthy, ch.Classification, ch.Fresh, ch.AgeS, ch.CooldownUntil)
		}
	}
	if !ok {
		os.Exit(1)
	}
}

func cmdChannelHealthProbe(args []string) {
	fs := flag.NewFlagSet("channel-health probe", flag.ContinueOnError)
	configPath := fs.String("config", "", "channel-health config JSON")
	statePath := fs.String("state", "", "state file path override")
	inboxRoot := fs.String("inbox-root", "", "inbox root override")
	laneID := fs.String("lane-id", "", "lane id override")
	timeout := fs.Duration("timeout", 0, "per-request probe timeout override")
	branch := fs.String("branch", "", "branch recorded in transition events")
	commit := fs.String("commit", "", "commit recorded in transition events")
	trace := fs.String("trace", "", "trace id recorded in transition events")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	cfg := channelHealthLoad(*jsonOut, channelHealthConfigPath(*configPath))
	if strings.TrimSpace(*statePath) != "" {
		cfg.StatePath = strings.TrimSpace(*statePath)
	}
	if strings.TrimSpace(*inboxRoot) != "" {
		cfg.InboxRoot = strings.TrimSpace(*inboxRoot)
	}
	if strings.TrimSpace(*laneID) != "" {
		cfg.LaneID = strings.TrimSpace(*laneID)
	}
	opts := channelhealth.ProbeOptions{
		Timeout:   *timeout,
		InboxRoot: cfg.InboxRoot,
		LaneID:    cfg.LaneID,
		Branch:    *branch,
		Commit:    *commit,
		Trace:     *trace,
	}
	rep, err := channelhealth.ProbeAll(cfg, cfg.EffectiveStatePath(), opts)
	ok := err == nil && len(rep.Errors) == 0
	if *jsonOut {
		writeChannelHealthJSON(os.Stdout, channelHealthProbeOutput{OK: ok, ProbeReport: rep})
	} else {
		for _, r := range rep.Results {
			fmt.Printf("%-12s state=%-9s classification=%-14s http=%d code=%s requests=%d skipped=%v cooldown_until=%s event=%s\n",
				r.Channel, r.State, r.Classification, r.HTTPStatus, r.Code, r.Requests, r.Skipped, r.CooldownUntil, r.EventPath)
		}
		for _, w := range rep.Warnings {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
		for _, e := range rep.Errors {
			fmt.Fprintln(os.Stderr, "error:", e)
		}
	}
	if !ok {
		os.Exit(1)
	}
}

func cmdChannelHealthDecide(args []string) {
	fs := flag.NewFlagSet("channel-health decide", flag.ContinueOnError)
	configPath := fs.String("config", "", "channel-health config JSON")
	statePath := fs.String("state", "", "state file path override")
	kind := fs.String("kind", "", "task class: p0|normal|volume (alias -class)")
	classAlias := fs.String("class", "", "task class alias for -kind")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	cfg := channelHealthLoad(*jsonOut, channelHealthConfigPath(*configPath))
	if strings.TrimSpace(*statePath) != "" {
		cfg.StatePath = strings.TrimSpace(*statePath)
	}
	k := strings.TrimSpace(*kind)
	if k == "" {
		k = strings.TrimSpace(*classAlias)
	}
	class := channelhealth.TaskClass(strings.ToLower(k))
	st, lerr := channelhealth.LoadState(cfg.EffectiveStatePath())
	var reportErrs []string
	if lerr != nil {
		reportErrs = append(reportErrs, lerr.Error())
	}
	dec := channelhealth.Decide(cfg, st, class, time.Now().UTC(), os.LookupEnv)
	// Unknown class is a usage error, but still prints a structured decision.
	ok := lerr == nil && (class == channelhealth.TaskP0 || class == channelhealth.TaskNormal || class == channelhealth.TaskVolume)
	if *jsonOut {
		out := channelHealthDecideOutput{OK: ok, Decision: dec}
		writeChannelHealthJSON(os.Stdout, out)
	} else {
		fmt.Printf("class=%s action=%s channel=%s state=%s reason=%s alert=%v degraded=%v stable_model=%s binding=%s inflight=%d-%d hard_cap=%d\n",
			dec.Class, dec.Action, dec.Channel, dec.ChannelState, dec.Reason, dec.Alert, dec.Degraded,
			dec.StableModel, dec.StableModelBinding, dec.UsagePolicy.StableModelInFlightMin,
			dec.UsagePolicy.StableModelInFlightMax, dec.UsagePolicy.StableModelHardCap)
		for _, a := range dec.Alerts {
			fmt.Fprintln(os.Stderr, "alert:", a)
		}
		for _, e := range reportErrs {
			fmt.Fprintln(os.Stderr, "error:", e)
		}
	}
	if !ok {
		os.Exit(1)
	}
}

func cmdChannelHealthShadow(args []string) {
	fs := flag.NewFlagSet("channel-health shadow", flag.ContinueOnError)
	configPath := fs.String("config", "", "channel-health config JSON")
	statePath := fs.String("state", "", "state file path override")
	kind := fs.String("kind", "", "task class: p0|normal|volume (alias -class)")
	classAlias := fs.String("class", "", "task class alias for -kind")
	logPath := fs.String("log", "", "append the shadow decision as one JSON line to this file")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	cfg := channelHealthLoad(*jsonOut, channelHealthConfigPath(*configPath))
	if strings.TrimSpace(*statePath) != "" {
		cfg.StatePath = strings.TrimSpace(*statePath)
	}
	k := strings.TrimSpace(*kind)
	if k == "" {
		k = strings.TrimSpace(*classAlias)
	}
	class := channelhealth.TaskClass(strings.ToLower(k))
	st, lerr := channelhealth.LoadState(cfg.EffectiveStatePath())
	var reportErrs []string
	if lerr != nil {
		reportErrs = append(reportErrs, lerr.Error())
	}
	dec := channelhealth.BuildShadowDecision(cfg, st, class, time.Now().UTC(), os.LookupEnv)
	ok := lerr == nil && (class == channelhealth.TaskP0 || class == channelhealth.TaskNormal || class == channelhealth.TaskVolume)
	if strings.TrimSpace(*logPath) != "" {
		if err := channelhealth.AppendShadowDecisionLog(*logPath, dec); err != nil {
			reportErrs = append(reportErrs, err.Error())
			ok = false
		}
	}
	if *jsonOut {
		out := struct {
			OK bool `json:"ok"`
			channelhealth.ShadowDecision
		}{OK: ok, ShadowDecision: dec}
		writeChannelHealthJSON(os.Stdout, out)
	} else {
		fmt.Printf("class=%s shadow=%v applied=%v selected=%s stable_binding=%s\n",
			dec.Class, dec.Shadow, dec.Applied, dec.Selected, dec.StableModelBinding)
		for _, m := range dec.Members {
			fmt.Printf("member %-12s present=%-5v state=%-9s classification=%-14s failures=%d transfer_after=%d healthy=%-5v reason=%s\n",
				m.ID, m.Present, m.State, m.Classification, m.ConsecutiveFailures,
				m.TransferAfter, m.Healthy, m.Reason)
		}
		for _, tr := range dec.Transfers {
			fmt.Printf("transfer %s -> %s classification=%s would_transfer=%v reason=%s\n",
				tr.From, tr.To, tr.FromClassification, tr.WouldTransfer, tr.Reason)
		}
		for _, e := range reportErrs {
			fmt.Fprintln(os.Stderr, "error:", e)
		}
	}
	if !ok {
		os.Exit(1)
	}
}
