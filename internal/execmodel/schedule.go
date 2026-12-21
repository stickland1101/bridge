package execmodel

import (
	"math/rand"
	"time"
)

// NextDelay 返回下一次推送的间隔：interval ± jitter%，并夹到 [100ms, MaxInterval]。
// rng 为 nil 时用全局随机源；测试注入固定种子即可复现边界。
func (c Config) NextDelay(rng *rand.Rand) time.Duration {
	cfg := c.Normalized()
	base := time.Duration(cfg.IntervalMS) * time.Millisecond
	if cfg.JitterPct <= 0 {
		return base
	}
	span := float64(cfg.JitterPct) / 100
	draw := func() float64 {
		if rng != nil {
			return rng.Float64()
		}
		return rand.Float64()
	}
	// uniform(-span, +span)
	factor := 1 + (draw()*2-1)*span
	d := time.Duration(float64(base) * factor)
	if d < 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	if max := time.Duration(MaxInterval) * time.Millisecond; d > max {
		d = max
	}
	return d
}
