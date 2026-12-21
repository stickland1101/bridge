package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/credtools"
)

// cmdCred is the single-binary credential plane.
//
// Why it lives in bridge and not only in the two standalone commands: a leased
// lane (Colab/Kaggle) is provisioned with exactly one artifact, the `bridge`
// binary. The docker lane image ships /usr/local/bin/cred-git-helper and
// /usr/local/bin/cred-lease, but a leased lane is not that image, so it had
// neither binary, no BRIDGE_CRED_* and git still pointed at a staged PAT — and
// nothing failed loudly. See docs/cred-dispatch-lane-env-20261214.md.
//
//	bridge cred git-helper get|store|erase   git credential helper protocol
//	bridge cred lease  bootstrap|watch|renew|end   lease capability client
//	bridge cred doctor [-json]               lane self-check (exit code)
//	bridge cred install [-dir DIR]           shims under the historical names;
//	                                         helper+insteadOf config (env URL or default)
//
// Output contracts are unchanged from the standalone binaries: the helper
// prints only credential lines, the lease client prints only its JSON summary.
func cmdCred(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, credUsage)
		os.Exit(2)
	}
	switch args[0] {
	case "git-helper":
		os.Exit(credtools.RunGitHelper(args[1:], os.Getenv, os.Stdin, os.Stdout))
	case "lease":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		os.Exit(credtools.RunLease(ctx, args[1:], os.Getenv, os.Stdout, os.Stderr))
	case "doctor":
		os.Exit(credtools.RunDoctor(args[1:], Version, os.Getenv, os.Stdout, os.Stderr))
	case "install":
		os.Exit(credtools.RunInstall(args[1:], os.Stdout, os.Stderr))
	case "refresh-lane":
		os.Exit(credgate.RunRefreshLane(args[1:], Version, nil, os.Stdout, os.Stderr))
	case "help", "-h", "--help":
		fmt.Print(credUsage)
	default:
		fmt.Fprintf(os.Stderr, "unknown cred command: %s\n\n", args[0])
		fmt.Fprint(os.Stderr, credUsage)
		os.Exit(2)
	}
}

const credUsage = `usage: bridge cred <command>

  git-helper [get|store|erase]   git credential helper; reads BRIDGE_CRED_TOKEN
                                 A cbt_ token is broker-only: returned only for the
                                 BRIDGE_CRED_URL host, never for github.com.
                                 GitHub remotes reach the broker as
                                 <BRIDGE_CRED_URL>/v1/git/git/github/<owner>/<repo>.git
                                 (refresh-lane installs it as an insteadOf rewrite).
                                 (equivalent to the cred-git-helper binary)
  lease bootstrap|watch|renew|end  lease capability client
                                 (equivalent to the cred-lease binary)
  doctor [-json] [-strict] [-capability-only] [-no-broker] [-require-version V]
                                 lane self-check: seven BRIDGE_CRED_* keys,
                                 helper+lease tools, git credential.helper,
                                 leftover staged PAT, build version, broker
  install [-dir /usr/local/bin] [-force]
                                 write cred-git-helper / cred-lease shims that
                                 exec this binary; also install credential.helper
                                 and broker insteadOf rewrite in the global
                                 gitconfig (BRIDGE_CRED_URL or canonical default)
  refresh-lane [-json] [-bridge-path P] [-install-dir D] [-staged-dir S]
                                 spawn/dispatch refresh: shims, staged-PAT scrub,
                                 gitconfig helper rewrite, optional atomic binary
                                 update (never restarts a serving lane)

The helpers exist so a lane that only receives the single bridge binary still
has the whole credential plane. They print no credential value except the git
credential lines themselves.
`
