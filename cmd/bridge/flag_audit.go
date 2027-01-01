package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/flagaudit"
	"github.com/stickland1101/bridge/internal/harnessadapter"
	"github.com/stickland1101/bridge/internal/policy"
)

// seedKnobs: gate-dated knobs from bridge-tdd-3 audit (shadow gate
// 2027-01-03, mode register 2027-01-10). Full 582 import is successor.
func seedKnobs() flagaudit.Registry {
	var knobs []flagaudit.Knob
	for _, g := range []struct {
		verdict  flagaudit.Verdict
		exit     string
		deadline string
		names    []string
	}{
		{flagaudit.DeleteCandidate, "promote-or-delete at gate", "2027-01-03",
			[]string{"INTAKE_SHADOW", "TRANSITION_SHADOW", "BRIDGE_PUSH_SHADOW",
				"BRIDGE_TEMP_KEY_GATE_SHADOW", "BRIDGE_IBX_SHADOW"}},
		{flagaudit.RegisterFlag, "register then cleaned", "2027-01-10",
			[]string{"BRIDGE_PIN_MODE", "BRIDGE_TASK_CLAIM_MODE",
				"BRIDGE_WORKSPACE_PUSH_MODE", "BRIDGE_CHECKPOINT_PUSH_MODE",
				"TRANSITION_MODE", "BRIDGE_LANE_SINK_MODE"}},
	} {
		for _, n := range g.names {
			knobs = append(knobs, flagaudit.Knob{Name: n, Verdict: g.verdict,
				Owner: "flag-owner", Exit: g.exit, Deadline: g.deadline})
		}
	}
	return flagaudit.Registry{Knobs: knobs}
}

// flagAuditReport is the production caller for flagaudit+policy:
// env values are read only through the policy table (decouple-6).
func flagAuditReport(env map[string]string, date string) (string, error) {
	reg := seedKnobs()
	if err := reg.Validate(); err != nil {
		return "", err
	}
	mode, err := policy.New(env).Mode("BRIDGE_PIN_MODE", "off",
		[]string{"off", "shadow", "on"})
	if err != nil {
		return "", err
	}
	deletable := 0
	for _, k := range reg.Knobs {
		if k.DeletableOn(date) {
			deletable++
		}
	}
	counts := reg.Counts()
	parts := make([]string, 0, len(counts))
	for v, n := range counts {
		parts = append(parts, fmt.Sprintf("%s=%d", v, n))
	}
	sort.Strings(parts)
	return fmt.Sprintf("flag-audit date=%s mode=%s deletable=%d %s",
		date, mode, deletable, strings.Join(parts, " ")), nil
}

type echoAdapter struct{ name string }

func (e echoAdapter) Name() string { return e.name }
func (e echoAdapter) Run(_ context.Context, req harnessadapter.Request,
	emit func(harnessadapter.Event)) error {
	emit(harnessadapter.Event{Kind: harnessadapter.KindText, Text: req.Prompt})
	emit(harnessadapter.Event{Kind: harnessadapter.KindDone})
	return nil
}

// harnessProbe is the production caller for harnessadapter (reuse-2):
// native first, ACP fallback only, unified source-stamped events.
func harnessProbe(prompt string) (string, []harnessadapter.Event, error) {
	var events []harnessadapter.Event
	sel := harnessadapter.Selector{
		Native: echoAdapter{"native-echo"}, ACP: echoAdapter{"acp-echo"}}
	used, err := sel.Run(context.Background(),
		harnessadapter.Request{Prompt: prompt},
		func(e harnessadapter.Event) { events = append(events, e) })
	return used, events, err
}

func cmdFlagAudit(args []string) {
	// Least privilege: read only the knob this caller needs through
	// the policy table; never copy the whole environment (cred names).
	env := policy.EnvSnapshot("BRIDGE_PIN_MODE")
	out, err := flagAuditReport(env, time.Now().Format("2006-01-02"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "flag-audit:", err)
		os.Exit(1)
	}
	fmt.Println(out)
	if len(args) > 0 && args[0] == "verdict-probe" {
		fmt.Println(verdictProbeReport())
	}
	if len(args) > 0 && args[0] == "spawn-probe" {
		fmt.Println(spawnProbeReport())
	}
	if len(args) > 0 && args[0] == "event-dispatch" {
		fmt.Println(eventDispatchProbeReport())
	}
	if len(args) > 0 && args[0] == "lanequeue-probe" {
		fmt.Println(lanequeueProbeReport("", ""))
	}
	if len(args) > 0 && args[0] == "lanelledger-probe" {
		fmt.Println(lanelledgerProbeReport(""))
	}
	if len(args) > 0 && args[0] == "dispatch-lanes-probe" {
		fmt.Println(dispatchLanesProbeReport("", ""))
	}
	if len(args) > 0 && args[0] == "shadow-exit-probe" {
		fmt.Println(shadowExitProbeReport(time.Now()))
	}
	if len(args) > 0 && args[0] == "redkind-probe" {
		fmt.Println(redkindProbeReport())
	}
	if len(args) > 0 && args[0] == "flaky-probe" {
		fmt.Println(flakyProbeReport())
	}
	if len(args) > 0 && args[0] == "harness-probe" {
		used, events, err := harnessProbe("ping")
		if err != nil {
			fmt.Fprintln(os.Stderr, "harness-probe:", err)
			os.Exit(1)
		}
		source := ""
		if len(events) > 0 {
			source = events[0].Source
		}
		fmt.Printf("harness-probe used=%s events=%d source=%s\n",
			used, len(events), source)
	}
}
