package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

// 2026-12-19 P0 现网验收：checkout origin 探测发生在派发 capability 签发
// 之前（只带 GIT_TERMINAL_PROMPT=0，无 lane BRIDGE_CRED_* 能力票）。因此
// 缺凭据 / 缺 insteadOf / 403 repo-not-allowed 属于 UNKNOWN（不能证实租约
// 损坏），不得隔离后端、不得挡派发；真正 clone 仍由 lane 的 capability
// 门校验。DNS/404/真不可达才隔离，就绪仓放行。
func TestCheckoutGateOriginProbeUnknownDoesNotQuarantine(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	baseProbe := "exists=1\ngitdir=1\nhead=1\norigin=https://github.com/stickland1101/newapi.git\n"
	cases := []struct {
		name      string
		probeOut  string
		originOut string
	}{
		{
			name: "missing capability credentials",
			originOut: "probe_rc=128\nrefs=0\n" +
				"effective=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git\n" +
				"err=fatal: could not read Username for 'https://code.stickland.top': terminal prompts disabled\n",
		},
		{
			name:     "missing insteadOf rewrite",
			probeOut: "exists=1\ngitdir=1\nhead=1\norigin=https://code.stickland.top/stickland1101/newapi.git\n",
			originOut: "probe_rc=128\nrefs=0\n" +
				"effective=https://code.stickland.top/stickland1101/newapi.git\n" +
				"err=fatal: could not read Username for 'https://code.stickland.top': terminal prompts disabled\n",
		},
		{
			name: "403 repo-not-allowed",
			originOut: "probe_rc=128\nrefs=0\n" +
				"effective=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git\n" +
				"err=fatal: unable to access 'https://code.stickland.top/x': The requested URL returned error: 403 repo-not-allowed\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote := "/work/newapi"
			st := checkoutGateState(t)
			probeOut := tc.probeOut
			if probeOut == "" {
				probeOut = baseProbe
			}
			fc := &checkoutGateClient{probeOut: probeOut, originOut: tc.originOut}
			r, logs := checkoutGateLogRunner(t, local, remote, st)
			if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
				t.Fatalf("UNKNOWN origin 探测应放行派发，got %v", err)
			}
			if fc.pushed != 0 {
				t.Fatalf("UNKNOWN origin 探测不应触发重推，pushed=%d", fc.pushed)
			}
			st.Reload()
			if h := st.Health["colab-a"]; h.CheckoutQuarantined {
				t.Fatalf("UNKNOWN origin 探测不得隔离后端：%+v", h)
			}
			if !strings.Contains(strings.Join(*logs, "\n"), "DISPATCH-CHECKOUT-ALLOW-UNKNOWN") {
				t.Fatalf("UNKNOWN 放行应留审计日志：%v", *logs)
			}
		})
	}
}

// 现网遗留隔离（ACTIVE，未到 TTL）若 reason 属预探测 UNKNOWN，不得继续
// 阻塞准入/放置；门复探为 UNKNOWN 后清掉旧记录并放行。
func TestCheckoutGateLegacyIndeterminateQuarantineDoesNotBlock(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/newapi"
	st := checkoutGateState(t)
	now := time.Now()
	seedCheckoutGateHealth(t, st, "colab-a", sched.ColabHealth{
		CheckoutQuarantined: true, CheckoutPath: remote,
		CheckoutReason: "origin 不可达（缺凭据）: fatal: could not read Username for 'https://code.stickland.top': terminal prompts disabled",
		CheckoutSince:  now.Unix(), CheckoutUntil: now.Add(sched.DefaultCheckoutQuarantineTTL).Unix(),
		CheckoutCheckedAt: now.Unix(), UpdatedAt: now.Unix(),
	})
	fc := &checkoutGateClient{
		probeOut: "exists=1\ngitdir=1\nhead=1\norigin=https://github.com/stickland1101/newapi.git\n",
		originOut: "probe_rc=128\nrefs=0\n" +
			"effective=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git\n" +
			"err=fatal: could not read Username for 'https://code.stickland.top': terminal prompts disabled\n",
	}
	r, logs := checkoutGateLogRunner(t, local, remote, st)
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("旧 UNKNOWN 隔离不应继续阻塞派发，got %v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("UNKNOWN 复探不得重推，pushed=%d", fc.pushed)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined || len(h.CheckoutQuarantines) != 0 {
		t.Fatalf("UNKNOWN 复探应清旧隔离记录：%+v", h)
	}
	if !strings.Contains(strings.Join(*logs, "\n"), "DISPATCH-CHECKOUT-ALLOW-UNKNOWN") {
		t.Fatalf("应留 UNKNOWN 放行日志：%v", *logs)
	}
}

// PASS_TO_PASS：DNS 与 404 仍是真不可达，必须继续隔离。
func TestCheckoutGateOriginProbeHardFailuresStillQuarantine(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	baseProbe := "exists=1\ngitdir=1\nhead=1\norigin=https://github.com/stickland1101/newapi.git\n"
	cases := []struct {
		name      string
		stderr    string
		wantClass string
	}{
		{
			name:      "dns",
			stderr:    "fatal: unable to access 'https://code.stickland.top/x': Could not resolve host: code.stickland.top\n",
			wantClass: "DNS 解析失败",
		},
		{
			name:      "404",
			stderr:    "fatal: unable to access 'https://code.stickland.top/x': The requested URL returned error: 404\n",
			wantClass: "HTTP 404",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote := "/work/newapi"
			st := checkoutGateState(t)
			fc := &checkoutGateClient{
				probeOut: baseProbe,
				originOut: "probe_rc=128\nrefs=0\n" +
					"effective=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git\n" +
					"err=" + tc.stderr,
			}
			r := checkoutGateRunner(t, local, remote, st)
			err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote)
			if !errors.Is(err, errCheckoutQuarantined) {
				t.Fatalf("真不可达应继续隔离，got %v", err)
			}
			st.Reload()
			if h := st.Health["colab-a"]; !h.CheckoutQuarantined || !strings.Contains(h.CheckoutReason, tc.wantClass) {
				t.Fatalf("隔离原因应保留分型 %q：%+v", tc.wantClass, h)
			}
		})
	}
}

// PASS_TO_PASS：就绪仓正常放行。
func TestCheckoutGateOriginProbeReadyStillAllows(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/newapi"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{
		probeOut: "exists=1\ngitdir=1\nhead=1\norigin=https://github.com/stickland1101/newapi.git\n",
		originOut: "probe_rc=0\nrefs=3\n" +
			"effective=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git\n",
	}
	r := checkoutGateRunner(t, local, remote, st)
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("就绪仓应放行：%v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("就绪仓不应重推，pushed=%d", fc.pushed)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("就绪仓不得隔离：%+v", h)
	}
}
