package redkind

import (
	"flag"
	"fmt"
	"io"
)

// Exit codes for the keeper freeze gate.
const (
	ExitFreezable = 0 // assertion red, safe to freeze
	ExitClassified = 1 // compile/env/green, not freezable
	ExitUnknown = 2 // unknown kind or bad args, never freeze
)

func exitCode(r Result) int {
	switch {
	case r.Freezable:
		return ExitFreezable
	case r.Kind == "unknown":
		return ExitUnknown
	default:
		return ExitClassified
	}
}

// RunCLI is the production caller entry: reads test output from stdin,
// classifies it, prints one machine line for keeper freeze gate / true-row probe.
func RunCLI(args []string, stdin io.Reader, stdout io.Writer) int {
	fs := flag.NewFlagSet("redkind", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rc := fs.Int("rc", 1, "exit code of the red test run")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(stdout, "redkind kind=unknown freezable=false reason=bad-args")
		return ExitUnknown
	}
	out, _ := io.ReadAll(stdin)
	r := Classify(string(out), *rc)
	fmt.Fprintf(stdout, "redkind kind=%s freezable=%v reason=%q\n", r.Kind, r.Freezable, r.Reason)
	return exitCode(r)
}
