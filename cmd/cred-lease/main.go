// Command cred-lease is the standalone lease-bootstrap credential helper.
//
// The implementation lives in internal/credtools so that `bridge cred-lease`
// runs byte-identical code on a lane that only ever receives the single
// `bridge` binary. Keep this file thin: behaviour changes go in credtools.
package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/stickland1101/bridge/internal/credtools"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run is the testable entry point (main_test.go keeps using it).
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return credtools.RunLease(ctx, args, getenv, stdout, stderr)
}

// writeEnvFile / writeSecretFile stay as thin shims for main_test.go, which
// exercises the 0600 atomic-write contract directly.
func writeEnvFile(path string, env []string) error { return credtools.WriteEnvFile(path, env) }

func writeSecretFile(path, token string) error { return credtools.WriteSecretFile(path, token) }

// Env name aliases: main_test.go references them in the old package-local
// spelling; credtools owns the values now.
const (
	envToken          = credtools.EnvToken
	envLeaseSpec      = credtools.EnvLeaseSpec
	envLeaseEnvFile   = credtools.EnvLeaseEnvFile
	envLeaseTokenOut  = credtools.EnvLeaseTokenOut
	envBrokerURL      = credtools.EnvBrokerURL
	envCapabilityOnly = credtools.EnvCapabilityOnly
)
