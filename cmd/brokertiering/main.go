// Smoke caller only (not production wiring): JSON in -> Assess JSON out,
// same field names as broker_tiering.py smoke and the red-test evidence.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/brokertiering"
)

func main() {
	var in struct {
		Baseline   *int64 `json:"s0_baseline_bytes_60m"`
		Current    *int64 `json:"broker_bytes_60m_current"`
		S1         bool   `json:"s1_tiering_enabled"`
		S2         bool   `json:"s2_mirror_enabled"`
		S3Decision string `json:"s3_decision"`
		S3Applied  bool   `json:"s3_applied"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	out, _ := json.Marshal(brokertiering.Assess(in.Baseline, in.Current, in.S1, in.S2, in.S3Decision, in.S3Applied))
	fmt.Println(string(out))
}
