package errclass

import (
	"net/http"
	"testing"
)

// TestHTTPClassificationFixtures is the table-driven acceptance fixture for
// the API error split. The 401/402 -> transfer after one, 429/503 -> two,
// 504 -> bounded retry, and 400 -> never trips the breaker rows are the
// contract; everything else is characterization of the existing classes.
func TestHTTPClassificationFixtures(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		class    Class
		kind     Kind
		transfer int
		count    bool
		attempts int
		alert    bool
	}{
		{name: "200_ok", status: http.StatusOK, class: ClassOK, attempts: 1},
		{name: "400_bad_request_no_breaker", status: http.StatusBadRequest, class: ClassBadRequest, kind: KindPermanent, attempts: 1},
		{name: "400_wins_over_auth_body_hint", status: http.StatusBadRequest, body: `{"error":{"code":"api_key_disabled"}}`, class: ClassBadRequest, kind: KindPermanent, attempts: 1},
		{name: "401_one_transfer", status: http.StatusUnauthorized, class: ClassAuth, kind: KindPermanent, transfer: 1, count: true, attempts: 1},
		{name: "402_one_transfer", status: http.StatusPaymentRequired, class: ClassAuth, kind: KindPermanent, transfer: 1, count: true, attempts: 1},
		{name: "403_auth_characterization", status: http.StatusForbidden, class: ClassAuth, kind: KindPermanent, transfer: 1, count: true, attempts: 1},
		{name: "408_timeout", status: http.StatusRequestTimeout, class: ClassTimeout, kind: KindTransient, transfer: 2, count: true, attempts: 1},
		{name: "429_two_transfers", status: http.StatusTooManyRequests, class: ClassRateLimit, kind: KindTransient, transfer: 2, count: true, attempts: 1},
		{name: "500_upstream", status: http.StatusInternalServerError, class: ClassUpstream, kind: KindTransient, transfer: 2, count: true, attempts: 1},
		{name: "502_upstream", status: http.StatusBadGateway, class: ClassUpstream, kind: KindTransient, transfer: 2, count: true, attempts: 1},
		{name: "503_two_transfers", status: http.StatusServiceUnavailable, class: ClassUpstream, kind: KindTransient, transfer: 2, count: true, attempts: 1},
		{name: "504_bounded_retry", status: http.StatusGatewayTimeout, class: ClassTimeout, kind: KindTransient, transfer: 2, count: true, attempts: 3},
		{name: "unknown_4xx_code_red", status: http.StatusTeapot, class: ClassMalformed, kind: KindCodeRed, transfer: 2, count: true, attempts: 1, alert: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := HTTP(tc.status, tc.body)
			if got.Class != tc.class || got.Kind != tc.kind || got.TransferAfter != tc.transfer ||
				got.CountBreaker != tc.count || got.MaxAttempts != tc.attempts || got.Alert != tc.alert {
				t.Fatalf("HTTP(%d, %q) = %+v, want class=%s kind=%s transfer=%d count=%v attempts=%d alert=%v",
					tc.status, tc.body, got, tc.class, tc.kind, tc.transfer, tc.count, tc.attempts, tc.alert)
			}
		})
	}
}

func TestTransportClassificationFixtures(t *testing.T) {
	if got := Transport(true); got.Class != ClassTimeout || got.Kind != KindTransient || !got.CountBreaker || got.TransferAfter != 2 {
		t.Fatalf("timeout transport = %+v", got)
	}
	if got := Transport(false); got.Class != ClassUpstream || got.Kind != KindTransient || !got.CountBreaker || got.TransferAfter != 2 {
		t.Fatalf("network transport = %+v", got)
	}
	if got := NoData("binding_unresolved"); got.Class != ClassNoData || got.Kind != KindEnvironment || got.CountBreaker || got.TransferAfter != 0 {
		t.Fatalf("no_data = %+v", got)
	}
}

// TestDeadModel1214UsesFullFamilyName pins the anti-false-kill criterion:
// only the complete deepseek-v4.1-flash-1214 family is dead. A bare "1214"
// version token (wanai-1214) must stay usable.
func TestDeadModel1214UsesFullFamilyName(t *testing.T) {
	banned := []string{
		"deepseek-v4.1-flash-1214",
		"DEEPSEEK_V4.1_FLASH_1214",
		"gptload/deepseek-v4.1-flash-1214",
		"deepseek-v4.1-flash-1214-preview",
		"provider/deepseek-v4.1-flash-1214:free",
	}
	for _, name := range banned {
		if token, ok := MatchDeadModel1214(name); !ok || token != DeadModel1214 {
			t.Fatalf("MatchDeadModel1214(%q) = %q,%v want %q,true", name, token, ok, DeadModel1214)
		}
	}
	allowed := []string{
		"deepseek-v4.1-flash",
		"wanai-1214",
		"wanai/wanai-1214",
		"wanai/deepseek-v4.1-flash",
		"my-1214-model",
		"deepseek-v4.1-flash-12140",
		"openrouter/free",
	}
	for _, name := range allowed {
		if token, ok := MatchDeadModel1214(name); ok {
			t.Fatalf("MatchDeadModel1214(%q) = %q,true want allowed", name, token)
		}
	}
}
