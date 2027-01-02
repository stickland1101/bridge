package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/stickland1101/bridge/internal/dataapicontract"
)

func cmdDataAPIContract(args []string) { os.Exit(runDataAPIContract(args, os.Stdout)) }

func runDataAPIContract(args []string, stdout io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stdout, "data_api_contract_ok=false error=usage")
		return 2
	}
	raw, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintf(stdout, "data_api_contract_ok=false error=%q\n", err.Error())
		return 2
	}
	var cases []dataapicontract.Case
	if err := json.Unmarshal(raw, &cases); err != nil {
		fmt.Fprintf(stdout, "data_api_contract_ok=false error=%q\n", err.Error())
		return 2
	}
	for _, c := range cases {
		r := dataapicontract.Validate(c)
		fmt.Fprintf(stdout, "case=%s status=%d code=%s applied=%d\n", c.Name, r.Status, r.Code, r.Applied)
	}
	fmt.Fprintf(stdout, "data_api_contract_ok=true cases=%d\n", len(cases))
	return 0
}
