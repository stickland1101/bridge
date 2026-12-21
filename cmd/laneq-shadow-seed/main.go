package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/laneqshadow"
)

func main() {
	root := flag.String("root", "", "shadow owner root; state is created below <root>/state/laneq-shadow")
	plan := flag.String("plan", "", "PLAN markdown path (pending '- [ ]' items become candidates)")
	candidateLedger := flag.String("ledger", "", "candidate dispatch-ledger JSONL path (dispatch_id/ticket_id rows)")
	min := flag.Int("min", laneqshadow.DefaultSeedMin, "minimum ready standby tickets required")
	max := flag.Int("max", 0, "maximum candidates to enqueue (0 = min)")
	workDir := flag.String("workdir", "", "ticket working directory (default current directory)")
	agent := flag.String("agent", "pi", "ticket agent type")
	ttl := flag.Duration("ttl", laneqshadow.DefaultSeedTTL, "standby ticket TTL")
	priority := flag.Int("priority", 100, "highest seed priority (descending)")
	jsonOut := flag.Bool("json", false, "print result JSON")
	flag.Parse()
	if flag.NArg() != 0 || *root == "" {
		fmt.Fprintln(os.Stderr, "用法: laneq-shadow-seed -root DIR [-plan PLAN.md] [-ledger candidates.jsonl] [-min 6] [-max N] [-workdir DIR] [-agent pi] [-ttl 6h] [-priority 100] [-json]")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := laneqshadow.Seed(ctx, laneqshadow.SeedOptions{
		Root:                *root,
		PlanPath:            *plan,
		CandidateLedgerPath: *candidateLedger,
		Min:                 *min,
		Max:                 *max,
		WorkDir:             *workDir,
		AgentType:           *agent,
		TTL:                 *ttl,
		PriorityBase:        *priority,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "laneq-shadow-seed: %v\n", err)
		os.Exit(1)
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}
	fmt.Printf("SEED_OK root=%s state=%s\n", res.Root, res.StateDir)
	fmt.Printf("paths queue=%s dispatch_ledger=%s\n", res.QueuePath, res.DispatchLedgerPath)
	fmt.Printf("candidates=%d enqueued=%d deduped=%d ready=%d\n", res.Candidates, res.Enqueued, res.Deduped, res.Ready)
	for _, id := range res.TicketIDs {
		fmt.Printf("ticket: %s\n", id)
	}
}
