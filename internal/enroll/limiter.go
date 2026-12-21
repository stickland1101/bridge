package enroll

import (
	"sync"
	"time"
)

// Limiter 是对兑换接口的按来源限速（令牌桶）。默认每分钟 10 次、突发 5 次。
// 目的不是替代 nginx 限速，而是防止单个来源在应用层刷码/枚举。
type Limiter struct {
	mu    sync.Mutex
	rate  float64 // 每秒补充的令牌
	burst float64
	m     map[string]*bucket
	now   func() time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
	seen   time.Time
}

func NewLimiter(perMinute, burst int) *Limiter {
	if perMinute <= 0 {
		perMinute = 10
	}
	if burst <= 0 {
		burst = 5
	}
	return &Limiter{rate: float64(perMinute) / 60, burst: float64(burst), m: map[string]*bucket{}, now: time.Now}
}

func (l *Limiter) SetNow(fn func() time.Time) { l.now = fn }

// Allow 消耗一个令牌；key 通常是来源 IP。空 key 共享一个桶。
func (l *Limiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.m[key]
	if b == nil {
		if len(l.m) > 4096 {
			cutoff := now.Add(-10 * time.Minute)
			for k, v := range l.m {
				if v.seen.Before(cutoff) {
					delete(l.m, k)
				}
			}
		}
		b = &bucket{tokens: l.burst, last: now}
		l.m[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	b.seen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
