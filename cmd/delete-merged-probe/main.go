// Command delete-merged-probe prints the Delete-merged arming verdict
// from the process environment (caller for internal/deletemerged).
package main

import (
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/deletemerged"
)

func main() {
	r := deletemerged.Judge(deletemerged.Env{
		Gate:         os.Getenv("BRIDGE_CRED_BRANCH_DELETE_GATE"),
		True:         os.Getenv("BRIDGE_CRED_BRANCH_DELETE_TRUE"),
		DeleteMerged: os.Getenv("BRIDGE_CRED_DELETE_MERGED"),
	}, nil, 24)
	fmt.Printf("armed=%v reason=%s breaches=%v\n", r.Armed, r.Reason, r.Breaches)
	if !r.Armed {
		os.Exit(2)
	}
}
