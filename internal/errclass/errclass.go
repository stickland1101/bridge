// Package errclass is the single classification point for API failures
// observed by bridge. It turns an HTTP status, transport error or model name
// into a stable class plus the policy flags consumed by breaker/failover code,
// so callers do not re-implement status-code or substring rules.
package errclass

import (
	"net/http"
	"strings"
)

// Class is the normalized error class. It is intentionally small and shared
// across the probe, dispatch and model-binding layers.
type Class string

const (
	ClassOK         Class = "ok"
	ClassAuth       Class = "auth"
	ClassRateLimit  Class = "rate_limit"
	ClassUpstream   Class = "upstream"
	ClassTimeout    Class = "timeout"
	ClassBadRequest Class = "bad_request"
	ClassMalformed  Class = "malformed"
	ClassNoData     Class = "no_data"
	ClassForbidden  Class = "forbidden"
)

// Kind is the failure category used for operator-facing decisions.
type Kind string

const (
	KindTransient   Kind = "transient"   // retry or transfer after a threshold
	KindPermanent   Kind = "permanent"   // credential/request determinism
	KindEnvironment Kind = "environment" // local binding/config/network setup
	KindCodeRed     Kind = "code_red"    // protocol/code defect, alert
)

// DeadModel1214 is the complete canonical dead model family. Matching is on
// this full token, never on a bare "1214" version substring.
const DeadModel1214 = "deepseek-v4.1-flash-1214"

// Info is the classification result and the policy derived from it.
type Info struct {
	Class      Class  `json:"class"`
	Kind       Kind   `json:"kind"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Code       string `json:"code,omitempty"`
	// TransferAfter is the number of consecutive failures needed to open the
	// breaker / move to the next channel. Zero means never transfer.
	TransferAfter int `json:"transfer_after"`
	// CountBreaker reports whether this failure increments the breaker count.
	CountBreaker bool `json:"count_breaker"`
	// MaxAttempts bounds in-place retries before the failure is counted.
	// 1 means no retry; only 504 gets a bounded retry.
	MaxAttempts int  `json:"max_attempts"`
	Alert       bool `json:"alert,omitempty"`
}

// Retryable reports whether the caller may retry in place before counting.
func (i Info) Retryable() bool { return i.MaxAttempts > 1 }

// HTTP classifies a non-streaming HTTP response. body is only used for
// short error-code hints; it is never persisted.
func HTTP(status int, body string) Info {
	info := Info{HTTPStatus: status, MaxAttempts: 1}
	lower := strings.ToLower(body)

	// 400 is a caller/request error: it must never trip the channel breaker,
	// even if an upstream embeds an auth-looking code in the body.
	if status == http.StatusBadRequest {
		info.Class, info.Kind, info.Code = ClassBadRequest, KindPermanent, "bad_request"
		return info
	}
	if status >= 200 && status < 300 {
		info.Class = ClassOK
		return info
	}

	authHint := strings.Contains(lower, "api_key_disabled") || strings.Contains(lower, "payment_required")
	switch {
	case status == http.StatusUnauthorized || status == http.StatusPaymentRequired ||
		status == http.StatusForbidden || authHint:
		info.Class, info.Kind = ClassAuth, KindPermanent
		info.TransferAfter, info.CountBreaker = 1, true
		switch status {
		case http.StatusPaymentRequired:
			info.Code = "PAYMENT_REQUIRED"
		case http.StatusUnauthorized, http.StatusForbidden:
			info.Code = httpCode(status)
		}
	case status == http.StatusRequestTimeout:
		info.Class, info.Kind = ClassTimeout, KindTransient
		info.TransferAfter, info.CountBreaker = 2, true
	case status == http.StatusTooManyRequests:
		info.Class, info.Kind = ClassRateLimit, KindTransient
		info.TransferAfter, info.CountBreaker = 2, true
	case status == http.StatusGatewayTimeout:
		// 504 is the one class that gets an in-place bounded retry before it
		// is counted as a breaker failure.
		info.Class, info.Kind = ClassTimeout, KindTransient
		info.TransferAfter, info.CountBreaker, info.MaxAttempts = 2, true, 3
	case status >= 500:
		info.Class, info.Kind = ClassUpstream, KindTransient
		info.TransferAfter, info.CountBreaker = 2, true
	default:
		info.Class, info.Kind = ClassMalformed, KindCodeRed
		info.TransferAfter, info.CountBreaker, info.Alert = 2, true, true
	}
	if info.Code == "" {
		info.Code = httpCode(status)
	}
	return info
}

// Transport classifies a failed request that never produced a response.
func Transport(timeout bool) Info {
	if timeout {
		return Info{Class: ClassTimeout, Kind: KindTransient, Code: "timeout", TransferAfter: 2, CountBreaker: true, MaxAttempts: 1}
	}
	return Info{Class: ClassUpstream, Kind: KindTransient, Code: "network_error", TransferAfter: 2, CountBreaker: true, MaxAttempts: 1}
}

// NoData classifies an unresolved local binding or missing probe state: it is
// an environment problem, not an upstream failure, so it never trips the
// breaker.
func NoData(code string) Info {
	return Info{Class: ClassNoData, Kind: KindEnvironment, Code: code, MaxAttempts: 1}
}

// Malformed classifies a local request/config defect.
func Malformed(code string) Info {
	return Info{Class: ClassMalformed, Kind: KindCodeRed, Code: code, TransferAfter: 2, CountBreaker: true, MaxAttempts: 1, Alert: true}
}

// Forbidden classifies a policy-refused channel. It is skipped, not probed.
func Forbidden(code string) Info {
	return Info{Class: ClassForbidden, Kind: KindPermanent, Code: code, MaxAttempts: 1}
}

func httpCode(status int) string {
	return "http_" + itoa(status)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// MatchDeadModel1214 reports whether name belongs to the complete dead
// deepseek-v4.1-flash-1214 family. Case and '_' separators are normalized, and
// the family must be token-delimited so "-preview" is still dead while
// "wanai-1214" or "deepseek-v4.1-flash-12140" are not false-killed.
func MatchDeadModel1214(name string) (string, bool) {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.ReplaceAll(n, "_", "-")
	if n == "" {
		return "", false
	}
	family := DeadModel1214
	for start := 0; start < len(n); {
		i := strings.Index(n[start:], family)
		if i < 0 {
			return "", false
		}
		i += start
		beforeOK := i == 0 || isModelBoundary(n[i-1])
		after := i + len(family)
		afterOK := after == len(n) || isModelBoundary(n[after])
		if beforeOK && afterOK {
			return family, true
		}
		start = i + 1
	}
	return "", false
}

func isModelBoundary(b byte) bool {
	switch b {
	case '/', ':', '@', ',', ' ', '-', '.', '\\':
		return true
	}
	return false
}
