package harnessadapter

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// Built-in demo adapter names stamped into the unified stream.
const (
	NativeEchoName = "native-echo"
	ACPEchoName    = "acp-echo"
)

// RunCLI exit codes.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

// echoAdapter is the built-in demo adapter used by RunCLI: it
// echoes the prompt as one text event plus a done event, or
// fails before emitting when fail is set (native-failure drill).
type echoAdapter struct {
	name string
	fail bool
}

func (a echoAdapter) Name() string { return a.name }

func (a echoAdapter) Run(ctx context.Context, req Request, emit func(Event)) error {
	if a.fail {
		return errors.New(a.name + ": simulated failure")
	}
	emit(Event{Kind: KindText, Text: req.Prompt})
	emit(Event{Kind: KindDone})
	return nil
}

func parseCLIFlags(args []string) (nativeFail bool, err error) {
	fs := flag.NewFlagSet("harnessadapter", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fail := fs.Bool("native-fail", false, "simulate native adapter failure")
	if err := fs.Parse(args); err != nil {
		return false, err
	}
	return *fail, nil
}

func readPrompt(stdin io.Reader) (string, error) {
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// formatEvent renders one unified-stream line:
// "harnessadapter/<source> <kind>[: <text>]".
func formatEvent(e Event) string {
	if e.Text == "" {
		return fmt.Sprintf("harnessadapter/%s %s", e.Source, e.Kind)
	}
	return fmt.Sprintf("harnessadapter/%s %s: %s", e.Source, e.Kind, e.Text)
}

// RunCLI is the harnessadapter command entry: it reads the prompt
// from stdin, runs native-echo first with acp-echo as fallback
// (Selector semantics), and prints the unified event stream to
// stdout. -native-fail simulates a native adapter failure so the
// ACP fallback path is exercised. Exit codes: 0 success, 1
// adapter/read failure, 2 usage error (unknown flag, empty prompt).
func RunCLI(args []string, stdin io.Reader, stdout io.Writer) int {
	nativeFail, err := parseCLIFlags(args)
	if err != nil {
		fmt.Fprintln(stdout, "harnessadapter: usage error")
		return exitUsage
	}
	prompt, err := readPrompt(stdin)
	if err != nil {
		fmt.Fprintln(stdout, "harnessadapter: read stdin:", err)
		return exitFail
	}
	if prompt == "" {
		fmt.Fprintln(stdout, "harnessadapter: empty prompt")
		return exitUsage
	}
	sel := Selector{
		Native: echoAdapter{name: NativeEchoName, fail: nativeFail},
		ACP:    echoAdapter{name: ACPEchoName},
	}
	_, err = sel.Run(context.Background(), Request{Prompt: prompt}, func(e Event) {
		fmt.Fprintln(stdout, formatEvent(e))
	})
	if err != nil {
		fmt.Fprintln(stdout, "harnessadapter:", err)
		return exitFail
	}
	return exitOK
}
