package channelhealth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/errclass"
)

// ProbeOptions injects clock, credential lookup and HTTP plumbing for tests.
type ProbeOptions struct {
	Now       func() time.Time
	Lookup    func(string) (string, bool)
	Client    *http.Client
	Timeout   time.Duration
	InboxRoot string
	LaneID    string
	Branch    string
	Commit    string
	Trace     string
}

func (o ProbeOptions) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func (o ProbeOptions) lookup() func(string) (string, bool) {
	if o.Lookup != nil {
		return o.Lookup
	}
	return os.LookupEnv
}

// ProbeChannelResult is one channel's probe outcome in ProbeReport. It never
// contains credential values or raw upstream response bodies.
type ProbeChannelResult struct {
	Channel             string         `json:"channel"`
	Classification      Classification `json:"classification"`
	State               CircuitState   `json:"state"`
	HTTPStatus          int            `json:"http_status,omitempty"`
	Code                string         `json:"code,omitempty"`
	Stage               string         `json:"stage,omitempty"`
	DurationMS          int64          `json:"duration_ms,omitempty"`
	Requests            int            `json:"requests"`
	Skipped             bool           `json:"skipped,omitempty"`
	CooldownUntilMS     int64          `json:"cooldown_until_ms,omitempty"`
	CooldownUntil       string         `json:"cooldown_until,omitempty"`
	ConsecutiveFailures int            `json:"consecutive_failures,omitempty"`
	ObservedPass        bool           `json:"observed_pass"`
	Quota               int            `json:"quota"`
	EventPath           string         `json:"event_path,omitempty"`
}

// ProbeReport is the JSON output of `bridge channel-health probe`.
type ProbeReport struct {
	GeneratedAt   string               `json:"generated_at"`
	GeneratedAtMS int64                `json:"generated_at_ms"`
	StatePath     string               `json:"state_path"`
	Results       []ProbeChannelResult `json:"results"`
	Warnings      []string             `json:"warnings,omitempty"`
	Errors        []string             `json:"errors,omitempty"`
}

// ProbeAll runs one probe pass across all configured channels and updates the
// state file atomically. Open channels inside cooldown are skipped; an open
// channel whose cooldown elapsed transitions to half_open and gets exactly one
// probe (the state lock is held across the pass, preventing duplicate
// half-open probes from concurrent callers).
func ProbeAll(cfg *Config, statePath string, opts ProbeOptions) (ProbeReport, error) {
	if cfg == nil {
		return ProbeReport{}, fmt.Errorf("nil channel-health config")
	}
	if statePath == "" {
		statePath = cfg.EffectiveStatePath()
	}
	now := opts.now()
	rep := ProbeReport{
		GeneratedAt:   now.Format(time.RFC3339Nano),
		GeneratedAtMS: nowMS(now),
		StatePath:     statePath,
	}
	lookup := opts.lookup()
	laneID := opts.LaneID
	if laneID == "" {
		laneID = cfg.LaneID
	}
	if laneID == "" {
		laneID = DefaultLaneID
	}
	inboxRoot := opts.InboxRoot
	if inboxRoot == "" {
		inboxRoot = cfg.InboxRoot
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = time.Duration(cfg.ProbeTimeoutS) * time.Second
	}
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}

	err := withStateLock(statePath, func() error {
		st, err := LoadState(statePath)
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
			return err
		}
		dirty := false
		now := opts.now()
		nowMs := nowMS(now)
		for i := range cfg.Channels {
			ch := cfg.Channels[i]
			result := ProbeChannelResult{Channel: ch.ID, State: CircuitNoData, Requests: 0}
			if IsForbiddenChannel(ch) {
				token, _ := forbiddenChannelToken(ch)
				result.Classification = ClassForbidden
				result.Code = "forbidden_model"
				result.Stage = "policy"
				result.Skipped = true
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("channel %s forbidden identifier %s skipped; never probed", ch.ID, token))
				rep.Results = append(rep.Results, result)
				continue
			}
			hash := ChannelConfigHash(ch, lookup)
			cst := st.Channels[ch.ID]
			prevState := CircuitClosed
			if cst != nil {
				prevState = cst.State
				if prevState == "" {
					prevState = CircuitClosed
				}
			}
			// Config change expires a long auth_disabled open state.
			if cst != nil && cst.ConfigHash != "" && cst.ConfigHash != hash &&
				cst.State == CircuitOpen && cst.Classification == ClassAuthDisabled {
				old := cst.State
				cst.State = CircuitHalfOpen
				cst.CooldownUntilMS = 0
				cst.ConsecutiveFailures = 0
				cst.ObservedPass = false
				cst.Quota = 0
				cst.LastTransitionAtMS = nowMs
				evPath, evErr := WriteTransitionEvent(inboxRoot, laneID, transitionEventFor(cfg, laneID, opts, now, ch.ID, ClassAuthDisabled, old, CircuitHalfOpen, 0, "config_changed"))
				if evErr != nil {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("channel %s inbox event failed: %v", ch.ID, evErr))
				} else if evPath != "" {
					cst.LastEventPath = evPath
				}
				dirty = true
				prevState = CircuitHalfOpen
				result.EventPath = evPath
			}
			if cst != nil && cst.State == CircuitOpen && cst.CooldownUntilMS > nowMs {
				result.State = CircuitOpen
				result.Classification = cst.Classification
				result.Code = "cooldown_active"
				result.Skipped = true
				result.CooldownUntilMS = cst.CooldownUntilMS
				result.CooldownUntil = msToISO(cst.CooldownUntilMS)
				result.ConsecutiveFailures = cst.ConsecutiveFailures
				result.ObservedPass = cst.ObservedPass
				result.Quota = cst.Quota
				rep.Results = append(rep.Results, result)
				continue
			}
			if cst != nil && cst.State == CircuitOpen && cst.CooldownUntilMS <= nowMs {
				old := cst.State
				cst.State = CircuitHalfOpen
				cst.CooldownUntilMS = 0
				cst.LastTransitionAtMS = nowMs
				evPath, evErr := WriteTransitionEvent(inboxRoot, laneID, transitionEventFor(cfg, laneID, opts, now, ch.ID, cst.Classification, old, CircuitHalfOpen, 0, "cooldown_elapsed"))
				if evErr != nil {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("channel %s inbox event failed: %v", ch.ID, evErr))
				} else if evPath != "" {
					cst.LastEventPath = evPath
				}
				dirty = true
				prevState = CircuitHalfOpen
				result.EventPath = evPath
			}
			if cst == nil {
				cst = &ChannelState{ID: ch.ID, State: CircuitClosed, ConfigHash: hash}
				st.Channels[ch.ID] = cst
				prevState = CircuitClosed
				dirty = true
			}
			rc, rerr := ResolveChannel(ch, lookup)
			if rerr != nil {
				// Missing/unbound credential or binding is no_data, not an
				// upstream failure; do not trip the breaker.
				if RequiresObservation(ch) && (cst.ObservedPass || cst.Quota != 0) {
					cst.ObservedPass = false
					cst.Quota = 0
					dirty = true
				}
				result.State = cst.State
				if result.State == "" {
					result.State = CircuitNoData
				}
				result.Classification = ClassNoData
				result.Code = "binding_unresolved: " + rerr.Error()
				result.Stage = "resolve"
				result.CooldownUntilMS = cst.CooldownUntilMS
				result.CooldownUntil = msToISO(cst.CooldownUntilMS)
				result.ConsecutiveFailures = cst.ConsecutiveFailures
				result.ObservedPass = false
				result.Quota = 0
				rep.Results = append(rep.Results, result)
				continue
			}
			outcome := runProbe(context.Background(), rc, timeout, opts.Client)
			result.Classification = outcome.Classification
			result.HTTPStatus = outcome.HTTPStatus
			result.Code = outcome.Code
			result.Stage = outcome.Stage
			result.DurationMS = outcome.DurationMS
			result.Requests = outcome.Requests
			fromState := prevState
			if cst.State == CircuitHalfOpen {
				fromState = CircuitHalfOpen
			}
			if outcome.Classification == ClassOK {
				wasState := fromState
				failures := cst.ConsecutiveFailures
				lastEvent := cst.LastEventPath
				*cst = ChannelState{
					ID:                  ch.ID,
					State:               CircuitClosed,
					Classification:      ClassOK,
					ConsecutiveFailures: 0,
					LastProbeAtMS:       nowMs,
					LastOKAtMS:          nowMs,
					ConfigHash:          hash,
					ObservedPass:        true,
					Quota:               1,
					LastTransitionAtMS:  cst.LastTransitionAtMS,
					LastEventPath:       lastEvent,
				}
				if wasState != CircuitClosed || failures > 0 {
					evPath, evErr := WriteTransitionEvent(inboxRoot, laneID, transitionEventFor(cfg, laneID, opts, now, ch.ID, ClassOK, wasState, CircuitClosed, 0, "probe_ok"))
					if evErr != nil {
						rep.Warnings = append(rep.Warnings, fmt.Sprintf("channel %s inbox event failed: %v", ch.ID, evErr))
					} else if evPath != "" {
						cst.LastEventPath = evPath
						result.EventPath = evPath
					}
				}
				result.State = CircuitClosed
				result.CooldownUntilMS = 0
				result.CooldownUntil = ""
				result.ConsecutiveFailures = 0
				result.ObservedPass = true
				result.Quota = 1
			} else if !outcome.CountsBreaker() {
				// 400-class request error: record it but never increment or open
				// the breaker, and keep the channel's observation state.
				*cst = ChannelState{
					ID:                  ch.ID,
					State:               cst.State,
					Classification:      outcome.Classification,
					ConsecutiveFailures: cst.ConsecutiveFailures,
					LastProbeAtMS:       nowMs,
					LastOKAtMS:          cst.LastOKAtMS,
					CooldownUntilMS:     cst.CooldownUntilMS,
					LastError:           outcome.Code,
					ConfigHash:          hash,
					ObservedPass:        cst.ObservedPass,
					Quota:               cst.Quota,
					LastTransitionAtMS:  cst.LastTransitionAtMS,
					LastEventPath:       cst.LastEventPath,
				}
				result.State = cst.State
				result.CooldownUntilMS = cst.CooldownUntilMS
				result.CooldownUntil = msToISO(cst.CooldownUntilMS)
				result.ConsecutiveFailures = cst.ConsecutiveFailures
				result.ObservedPass = cst.ObservedPass
				result.Quota = cst.Quota
			} else {
				failures := cst.ConsecutiveFailures + 1
				threshold := outcome.ErrClass.TransferAfter
				if threshold <= 0 {
					threshold = failureThreshold(outcome.Classification)
				}
				if outcome.Classification != ClassAuthDisabled && failures < threshold && fromState != CircuitHalfOpen {
					// Single transient: only count; stay closed, no transfer.
					*cst = ChannelState{
						ID:                  ch.ID,
						State:               CircuitClosed,
						Classification:      outcome.Classification,
						ConsecutiveFailures: failures,
						LastProbeAtMS:       nowMs,
						LastOKAtMS:          cst.LastOKAtMS,
						LastError:           outcome.Code,
						ConfigHash:          hash,
						ObservedPass:        false,
						Quota:               0,
						LastTransitionAtMS:  cst.LastTransitionAtMS,
						LastEventPath:       cst.LastEventPath,
					}
					result.State = CircuitClosed
					result.CooldownUntilMS = 0
					result.CooldownUntil = ""
					result.ConsecutiveFailures = failures
					result.ObservedPass = false
					result.Quota = 0
				} else {
					var cooldown time.Duration
					if outcome.Classification == ClassAuthDisabled {
						sec := cfg.AuthCooldownS
						if sec <= 0 {
							sec = int64(DefaultAuthCooldown / time.Second)
						}
						cooldown = time.Duration(sec) * time.Second
					} else {
						base := time.Duration(cfg.ShortCooldownS) * time.Second
						max := time.Duration(cfg.MaxCooldownS) * time.Second
						cooldown = shortCooldown(base, max, failures)
					}
					until := nowMs + cooldown.Milliseconds()
					wasState := fromState
					lastEvent := cst.LastEventPath
					*cst = ChannelState{
						ID:                  ch.ID,
						State:               CircuitOpen,
						Classification:      outcome.Classification,
						ConsecutiveFailures: failures,
						LastProbeAtMS:       nowMs,
						LastOKAtMS:          cst.LastOKAtMS,
						CooldownUntilMS:     until,
						LastError:           outcome.Code,
						ConfigHash:          hash,
						ObservedPass:        false,
						Quota:               0,
						LastTransitionAtMS:  nowMs,
						LastEventPath:       lastEvent,
					}
					evPath, evErr := WriteTransitionEvent(inboxRoot, laneID, transitionEventFor(cfg, laneID, opts, now, ch.ID, outcome.Classification, wasState, CircuitOpen, until, "probe_failed"))
					if evErr != nil {
						rep.Warnings = append(rep.Warnings, fmt.Sprintf("channel %s inbox event failed: %v", ch.ID, evErr))
					} else if evPath != "" {
						cst.LastEventPath = evPath
						result.EventPath = evPath
					}
					result.State = CircuitOpen
					result.CooldownUntilMS = until
					result.CooldownUntil = msToISO(until)
					result.ConsecutiveFailures = failures
					result.ObservedPass = false
					result.Quota = 0
				}
			}
			dirty = true
			rep.Results = append(rep.Results, result)
		}
		if dirty {
			st.UpdatedAt = nowMs
			if err := SaveState(statePath, st); err != nil {
				rep.Errors = append(rep.Errors, err.Error())
				return err
			}
		}
		return nil
	})
	return rep, err
}

func transitionEventFor(cfg *Config, laneID string, opts ProbeOptions, now time.Time, channel string, class Classification, from, to CircuitState, cooldownUntilMS int64, reason string) TransitionEvent {
	summary := fmt.Sprintf("channel=%s %s->%s classification=%s", channel, from, to, class)
	if cooldownUntilMS > 0 {
		summary += " cooldown_until=" + msToISO(cooldownUntilMS)
	}
	if reason != "" {
		summary += " reason=" + reason
	}
	ts := now.UTC()
	return TransitionEvent{
		LaneID:          laneID,
		ExternalID:      laneID,
		Summary:         summary,
		Trace:           opts.Trace,
		Branch:          opts.Branch,
		Commit:          opts.Commit,
		TS:              ts.Format("2006-01-02T15:04:05Z"),
		TSCompact:       ts.Format("20060102T150405Z"),
		Channel:         channel,
		Classification:  string(class),
		FromState:       string(from),
		ToState:         string(to),
		CooldownUntil:   msToISO(cooldownUntilMS),
		CooldownUntilMS: cooldownUntilMS,
		Reason:          reason,
	}
}

// RequiresObservation reports whether a channel needs observation PASS/quota
// before entering a transfer chain (TEMP_MODEL placeholder semantics).
func RequiresObservation(ch Channel) bool {
	return ch.ID == TempModelID || ch.Placeholder
}

// failureThreshold returns the consecutive failure count needed to open/transfer.
// 401/402-class auth failures need one confirmation; 429/503 and other transient
// failures need two consecutive probes; a success clears the count.
func failureThreshold(c Classification) int {
	switch c {
	case ClassAuthDisabled:
		return 1
	case ClassBadRequest:
		return 0 // never trips the breaker
	default:
		return 2
	}
}

// ProbeOutcome is the internal normalized result of the chat+tool probe pair.
type ProbeOutcome struct {
	Classification Classification
	HTTPStatus     int
	Code           string
	Stage          string
	DurationMS     int64
	Requests       int
	ErrClass       errclass.Info
}

// CountsBreaker reports whether this outcome increments the breaker counter.
// Legacy outcomes built without ErrClass keep the old counting behavior.
func (o ProbeOutcome) CountsBreaker() bool {
	if o.ErrClass.Class == "" {
		return true
	}
	return o.ErrClass.CountBreaker
}

func classificationFromErrClass(c errclass.Class) Classification {
	switch c {
	case errclass.ClassOK:
		return ClassOK
	case errclass.ClassAuth:
		return ClassAuthDisabled
	case errclass.ClassRateLimit:
		return ClassRateLimited
	case errclass.ClassUpstream:
		return ClassUpstreamDown
	case errclass.ClassTimeout:
		return ClassTimeout
	case errclass.ClassBadRequest:
		return ClassBadRequest
	case errclass.ClassNoData:
		return ClassNoData
	case errclass.ClassForbidden:
		return ClassForbidden
	default:
		return ClassMalformed
	}
}

func runProbe(ctx context.Context, rc ResolvedChannel, timeout time.Duration, client *http.Client) ProbeOutcome {
	start := time.Now()
	chat := doProbeRequestBounded(ctx, rc, false, timeout, client)
	chat.DurationMS = time.Since(start).Milliseconds()
	if chat.Classification != ClassOK {
		return chat
	}
	startTool := time.Now()
	tool := doProbeRequestBounded(ctx, rc, true, timeout, client)
	tool.DurationMS = time.Since(startTool).Milliseconds()
	tool.Requests = chat.Requests + tool.Requests
	if tool.Classification != ClassOK {
		return tool
	}
	tool.DurationMS = time.Since(start).Milliseconds()
	return tool
}

// doProbeRequestBounded retries only the classes that carry a bounded retry
// budget (504 gateway timeout), never auth/rate-limit/net-timeout classes.
func doProbeRequestBounded(ctx context.Context, rc ResolvedChannel, tool bool, timeout time.Duration, client *http.Client) ProbeOutcome {
	out := doProbeRequest(ctx, rc, tool, timeout, client)
	max := out.ErrClass.MaxAttempts
	if max < 1 {
		max = 1
	}
	attempts := 1
	for out.HTTPStatus == http.StatusGatewayTimeout && attempts < max {
		next := doProbeRequest(ctx, rc, tool, timeout, client)
		attempts++
		next.Requests += out.Requests
		next.DurationMS += out.DurationMS
		out = next
	}
	return out
}

func endpointURL(base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return "", fmt.Errorf("empty base_url")
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid base_url")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("unsupported base_url scheme")
	}
	if u.User != nil {
		return "", fmt.Errorf("base_url must not contain userinfo")
	}
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base, nil
	}
	return base + "/chat/completions", nil
}

var probeToolSpec = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name":        "bridge_health_probe",
		"description": "Health probe tool. Call with ping=ok.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ping": map[string]any{"type": "string", "description": "Literal ok"},
			},
			"required":             []string{"ping"},
			"additionalProperties": false,
		},
	},
}

func buildRequestBody(model string, tool bool) ([]byte, error) {
	if !tool {
		body := map[string]any{
			"model":    model,
			"stream":   false,
			"messages": []map[string]string{{"role": "user", "content": "Reply with OK."}},
		}
		return json.Marshal(body)
	}
	body := map[string]any{
		"model":  model,
		"stream": false,
		"messages": []map[string]string{{
			"role":    "user",
			"content": "Call bridge_health_probe with {\"ping\":\"ok\"}. Do not answer in text.",
		}},
		"tools":       []any{probeToolSpec},
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "bridge_health_probe"}},
	}
	return json.Marshal(body)
}

func doProbeRequest(parent context.Context, rc ResolvedChannel, tool bool, timeout time.Duration, client *http.Client) ProbeOutcome {
	stage := "chat"
	if tool {
		stage = "tool"
	}
	out := ProbeOutcome{Stage: stage}
	ep, err := endpointURL(rc.BaseURL)
	if err != nil {
		out.ErrClass = errclass.Malformed("invalid_base_url")
		out.Classification = classificationFromErrClass(out.ErrClass.Class)
		out.Code = out.ErrClass.Code
		return out
	}
	payload, err := buildRequestBody(rc.Model, tool)
	if err != nil {
		out.ErrClass = errclass.Malformed("request_encode_error")
		out.Classification = classificationFromErrClass(out.ErrClass.Class)
		out.Code = out.ErrClass.Code
		return out
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, bytes.NewReader(payload))
	if err != nil {
		out.ErrClass = errclass.Malformed("request_build_error")
		out.Classification = classificationFromErrClass(out.ErrClass.Class)
		out.Code = out.ErrClass.Code
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+rc.APIKey)
	req.Header.Set("User-Agent", rc.UserAgent)
	if rc.SessionHeader != "" && rc.SessionID != "" {
		req.Header.Set(rc.SessionHeader, rc.SessionID)
	}
	if client == nil {
		client = &http.Client{}
	}
	out.Requests = 1
	resp, err := client.Do(req)
	if err != nil {
		out.ErrClass = errclass.Transport(isTimeoutErr(err))
		out.Classification = classificationFromErrClass(out.ErrClass.Class)
		out.Code = out.ErrClass.Code
		return out
	}
	defer resp.Body.Close()
	out.HTTPStatus = resp.StatusCode
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		out.ErrClass = errclass.Transport(isTimeoutErr(readErr))
		out.Classification = classificationFromErrClass(out.ErrClass.Class)
		out.Code = out.ErrClass.Code
		if isTimeoutErr(readErr) {
			out.Code = "timeout_read"
		} else {
			out.Code = "response_read_error"
		}
		return out
	}
	info := errclass.HTTP(resp.StatusCode, string(body))
	out.ErrClass = info
	if resp.StatusCode != http.StatusOK {
		out.Classification = classificationFromErrClass(info.Class)
		code := extractErrorCode(body)
		if code == "" {
			code = info.Code
		}
		out.Code = code
		return out
	}
	if tool {
		if ok, code := validateToolResponse(body); !ok {
			out.ErrClass = errclass.Malformed(code)
			out.Classification = classificationFromErrClass(out.ErrClass.Class)
			out.Code = code
			return out
		}
	} else {
		if ok, code := validateChatResponse(body); !ok {
			out.ErrClass = errclass.Malformed(code)
			out.Classification = classificationFromErrClass(out.ErrClass.Class)
			out.Code = code
			return out
		}
	}
	out.Classification = ClassOK
	out.Code = ""
	return out
}

func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		return true
	}
	return os.IsTimeout(err)
}

// sanitizeCode keeps only short diagnostic tokens extracted from error.code.
func sanitizeCode(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '-' || r == '.' || r == ':' {
			continue
		}
		return ""
	}
	return s
}

func extractErrorCode(body []byte) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return ""
	}
	if raw, ok := obj["error"]; ok {
		var nested struct {
			Code string `json:"code"`
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &nested) == nil {
			if c := sanitizeCode(nested.Code); c != "" {
				return c
			}
			if t := sanitizeCode(nested.Type); t != "" {
				return t
			}
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if c := sanitizeCode(s); c != "" {
				return c
			}
		}
	}
	if raw, ok := obj["code"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if c := sanitizeCode(s); c != "" {
				return c
			}
		}
	}
	return ""
}

func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				b.WriteString(p.Text)
			}
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

func validateChatResponse(body []byte) (bool, string) {
	var r struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return false, "malformed_json"
	}
	if len(r.Choices) == 0 {
		return false, "missing_choices"
	}
	m := r.Choices[0].Message
	if m.Role != "" && m.Role != "assistant" {
		return false, "unexpected_role"
	}
	if contentText(m.Content) == "" {
		return false, "missing_message_content"
	}
	return true, ""
}

func validateToolResponse(body []byte) (bool, string) {
	var r struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role      string `json:"role"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return false, "malformed_json"
	}
	if len(r.Choices) == 0 {
		return false, "missing_choices"
	}
	m := r.Choices[0].Message
	if m.Role != "" && m.Role != "assistant" {
		return false, "unexpected_role"
	}
	if len(m.ToolCalls) == 0 {
		return false, "missing_tool_calls"
	}
	tc := m.ToolCalls[0]
	if tc.Type != "function" {
		return false, "unexpected_tool_call_type"
	}
	if tc.Function.Name != "bridge_health_probe" {
		return false, "unexpected_tool_name"
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil || args == nil {
		return false, "invalid_tool_arguments"
	}
	if v, ok := args["ping"].(string); !ok || strings.TrimSpace(v) == "" {
		return false, "missing_tool_ping_argument"
	}
	return true, ""
}
