package main

import (
	"testing"
	"time"
)

// 真退避：注册成功就清零会让“接上即断”变成 1s 紧循环。
// 短命隧道必须抬到 shortLiveMinDelay，活过 stableAfter 才允许回到 baseDelay。
func TestBackoffAfterSession(t *testing.T) {
	cases := []struct {
		name      string
		delay     time.Duration
		uptime    time.Duration
		want      time.Duration
		wantReset bool
	}{
		{name: "第一次就断：抬到下限", delay: time.Second, uptime: 2 * time.Second, want: 5 * time.Second},
		{name: "继续短命：从当前退避继续涨", delay: 10 * time.Second, uptime: time.Second, want: 10 * time.Second},
		{name: "长命才清零", delay: 20 * time.Second, uptime: stableAfter + time.Second, want: 20 * time.Second, wantReset: true},
		{name: "边界恰好 30s 算连稳", delay: time.Second, uptime: stableAfter, want: time.Second, wantReset: true},
		{name: "显式更大的 base 不被下调", delay: 30 * time.Second, uptime: time.Second, want: 30 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reset := backoffAfterSession(tc.delay, tc.uptime)
			if got != tc.want || reset != tc.wantReset {
				t.Fatalf("backoffAfterSession(%s,%s)=%s,%v，期望 %s,%v",
					tc.delay, tc.uptime, got, reset, tc.want, tc.wantReset)
			}
		})
	}
}
