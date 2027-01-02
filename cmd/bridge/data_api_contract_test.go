package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestDataAPIContractCaller(t *testing.T) {
	var buf bytes.Buffer
	rc := runDataAPIContract([]string{"../../contracts/data-api/fixtures.json"}, &buf)
	if rc != 0 || !strings.Contains(buf.String(), "data_api_contract_ok=true cases=8") {
		t.Fatalf("rc=%d out=%s", rc, buf.String())
	}
}
