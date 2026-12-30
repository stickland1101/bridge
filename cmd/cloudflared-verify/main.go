// Command cloudflared-verify judges the 37 cloudflared checks plus the
// gptload migration budget (先算后拉) from JSON on stdin. Exit 1 when not OK,
// 2 on malformed input. Missing fields stay nil and fail as budget_missing.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/cloudflaredverify"
)

type input struct {
	Checks []struct {
		Name string `json:"name"`
		OK   *bool  `json:"ok"`
	} `json:"checks"`
	Budget struct {
		DailyCapBytes  *int64 `json:"daily_cap_bytes"`
		UsedTodayBytes *int64 `json:"used_today_bytes"`
		EstimateBytes  *int64 `json:"estimate_bytes"`
		DiskFreeBytes  *int64 `json:"disk_free_bytes"`
		DiskTotalBytes *int64 `json:"disk_total_bytes"`
		DiskNeedBytes  *int64 `json:"disk_need_bytes"`
		SingleWriter   bool   `json:"single_writer"`
		WriterID       string `json:"writer_id"`
	} `json:"budget"`
}

func main() {
	var in input
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		fmt.Fprintln(os.Stderr, "decode:", err)
		os.Exit(2)
	}
	checks := make([]cloudflaredverify.Check, len(in.Checks))
	for i, c := range in.Checks {
		checks[i] = cloudflaredverify.Check{Name: c.Name, OK: c.OK}
	}
	b := in.Budget
	bud := cloudflaredverify.Budget{
		DailyCapBytes: b.DailyCapBytes, UsedTodayBytes: b.UsedTodayBytes,
		EstimateBytes: b.EstimateBytes, DiskFreeBytes: b.DiskFreeBytes,
		DiskTotalBytes: b.DiskTotalBytes, DiskNeedBytes: b.DiskNeedBytes,
		SingleWriter: b.SingleWriter, WriterID: b.WriterID,
	}
	r := cloudflaredverify.Judge(checks, bud)
	fmt.Fprintln(os.Stderr, cloudflaredverify.AuditLine(time.Now(), checks, bud))
	_ = json.NewEncoder(os.Stdout).Encode(r)
	if !r.OK {
		os.Exit(1)
	}
}
