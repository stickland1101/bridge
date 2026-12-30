package credbroker

import "github.com/stickland1101/bridge/internal/brokermain"

// JudgeBrokerMainLand is the production caller for trunk gate #6: the broker
// land endpoint judges every main move through brokermain (session capability
// has no main; broker self-verifies GREEN+FF+allowlist before would-land).
func JudgeBrokerMainLand(req brokermain.Request) brokermain.Verdict {
	return brokermain.Judge(req)
}
