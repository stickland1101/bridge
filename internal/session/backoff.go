package session

import (
	"math"
	"math/rand"
	"time"
)

// Backoff 实现 full-jitter 指数退避（AWS 推荐）。
//
// 第 n 次（从 0 计）等待时间 = random(0, min(cap, base * factor^n))。
// full-jitter 相比固定退避能显著降低多个 client 同时重连的惊群。
type Backoff struct {
	base    time.Duration
	cap     time.Duration
	factor  float64
	attempt int
	rng     *rand.Rand
}

// NewBackoff 构造退避器。base<=0 用 500ms，cap<=0 用 30s，factor<=1 用 2。
// seed 用于可复现的测试；生产传 time.Now().UnixNano()。
func NewBackoff(base, cap time.Duration, factor float64, seed int64) *Backoff {
	if base <= 0 {
		base = 500 * time.Millisecond
	}
	if cap <= 0 {
		cap = 30 * time.Second
	}
	if factor <= 1 {
		factor = 2
	}
	return &Backoff{base: base, cap: cap, factor: factor, rng: rand.New(rand.NewSource(seed))}
}

// Next 返回下一次等待时长并推进 attempt。
func (b *Backoff) Next() time.Duration {
	bound := float64(b.base) * math.Pow(b.factor, float64(b.attempt))
	if bound > float64(b.cap) || math.IsInf(bound, 1) {
		bound = float64(b.cap)
	}
	b.attempt++
	if bound <= 0 {
		return 0
	}
	return time.Duration(b.rng.Int63n(int64(bound)))
}

// Attempt 返回已调用 Next 的次数。
func (b *Backoff) Attempt() int { return b.attempt }

// Reset 重置 attempt（重连成功后调用）。
func (b *Backoff) Reset() { b.attempt = 0 }
