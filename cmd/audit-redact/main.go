// Command audit-redact scrubs credential values from a JSONL audit log and
// emits a value-free rotation list.
//
// Default is a dry run: it prints a JSON report (fingerprints and line ranges
// only) and leaves the file untouched. -write replaces the file atomically
// with mode 0600. No credential value is ever printed.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/auditredact"
	"github.com/stickland1101/bridge/internal/session"
)

func main() {
	in := flag.String("in", "", "audit JSONL path (required)")
	write := flag.Bool("write", false, "atomically replace the input with the redacted version")
	reportPath := flag.String("report", "", "write the value-free JSON report here (default stdout)")
	rotationPath := flag.String("rotation", "", "write just the rotation recommendation list here")
	flag.Parse()
	if *in == "" {
		fmt.Fprintln(os.Stderr, "usage: audit-redact -in PATH [-write] [-report PATH] [-rotation PATH]")
		os.Exit(2)
	}
	rep, err := auditredact.ScrubFile(*in, *write)
	if err != nil {
		fmt.Fprintf(os.Stderr, "audit-redact: %v\n", err)
		os.Exit(1)
	}
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "audit-redact: marshal report: %v\n", err)
		os.Exit(1)
	}
	raw = []byte(session.Redact(string(raw)))
	raw = append(raw, '\n')
	if *reportPath != "" {
		if err := os.WriteFile(*reportPath, raw, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "audit-redact: write report: %v\n", err)
			os.Exit(1)
		}
	} else {
		_, _ = os.Stdout.Write(raw)
	}
	if *rotationPath != "" {
		rot, err := json.MarshalIndent(rep.Findings, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "audit-redact: marshal rotation: %v\n", err)
			os.Exit(1)
		}
		rot = append(rot, '\n')
		if err := os.WriteFile(*rotationPath, rot, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "audit-redact: write rotation: %v\n", err)
			os.Exit(1)
		}
	}
}
