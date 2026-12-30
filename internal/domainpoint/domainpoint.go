// Package domainpoint judges whether load/colab/code.stickland.top point
// at the new distributor 8.221.108.244 (domains-to-temp244). Evidence is
// collected out of band (DNS + tunnel ingress + HTTP/TLS probe, dual
// snapshot); missing evidence is UNKNOWN and never passes.
package domainpoint

import (
	"net"
	"sort"
	"strings"
)

// TargetIP is the only acceptable origin server.
const TargetIP = "8.221.108.244"

// Domains are the three hostnames that must point at TargetIP.
var Domains = []string{"load.stickland.top", "colab.stickland.top", "code.stickland.top"}

// ForbiddenOrigins are decommissioned distributors that must not appear.
var ForbiddenOrigins = []string{"47.84.244.34"}

// Snapshot is one observation of one domain.
type Snapshot struct {
	Domain         string   `json:"domain"`
	DNSAnswers     []string `json:"dns_answers"`
	Proxied        bool     `json:"proxied"`
	TunnelOrigin   string   `json:"tunnel_origin"`
	OriginServerID string   `json:"origin_server_id"`
	HTTPStatus     *int     `json:"http_status"`
	TLSValid       *bool    `json:"tls_valid"`
}

// Evidence is the dual-snapshot bundle Judge evaluates.
type Evidence struct {
	TargetIP         string     `json:"target_ip"`
	ExpectedServerID string     `json:"expected_server_id"`
	First            []Snapshot `json:"first"`
	Second           []Snapshot `json:"second"`
}

// Result is the verdict: pass only when Failures is empty.
type Result struct {
	OK       bool     `json:"ok"`
	Verdict  string   `json:"verdict"`
	Failures []string `json:"failures"`
}

func originHost(origin string) string {
	s := strings.TrimSpace(origin)
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return h
	}
	return s
}

func isForbidden(host string) bool {
	for _, f := range ForbiddenOrigins {
		if host == f {
			return true
		}
	}
	return false
}

// allowedOrigin: target itself, or loopback when cloudflared runs on the
// new server and ingress points at a local service (server id still binds).
func allowedOrigin(host string) bool {
	return host == TargetIP || host == "localhost" || host == "127.0.0.1"
}

func checkSnapshot(s Snapshot, expectedServerID string, fail func(string)) {
	d := s.Domain
	answers := make([]string, 0, len(s.DNSAnswers))
	for _, a := range s.DNSAnswers {
		if strings.TrimSpace(a) != "" {
			answers = append(answers, strings.TrimSpace(a))
		}
	}
	if len(answers) == 0 {
		fail("unknown:dns:" + d)
	}
	for _, a := range answers {
		if isForbidden(a) {
			fail("forbidden_origin:" + d)
		}
	}
	if !s.Proxied && len(answers) > 0 && (len(answers) != 1 || answers[0] != TargetIP) {
		fail("dns_not_target:" + d)
	}
	host := originHost(s.TunnelOrigin)
	switch {
	case strings.TrimSpace(s.TunnelOrigin) == "":
		fail("unknown:origin:" + d)
	case isForbidden(host):
		fail("forbidden_origin:" + d)
	case !allowedOrigin(host):
		fail("origin_not_target:" + d)
	}
	switch {
	case s.OriginServerID == "":
		fail("unknown:server_id:" + d)
	case expectedServerID != "" && s.OriginServerID != expectedServerID:
		fail("server_id_mismatch:" + d)
	}
	switch {
	case s.HTTPStatus == nil:
		fail("unknown:http:" + d)
	case *s.HTTPStatus < 200 || *s.HTTPStatus >= 400:
		fail("http_status:" + d)
	}
	switch {
	case s.TLSValid == nil:
		fail("unknown:tls:" + d)
	case !*s.TLSValid:
		fail("tls_invalid:" + d)
	}
}

func indexSnapshots(snaps []Snapshot, fail func(string)) map[string]Snapshot {
	out := make(map[string]Snapshot, len(snaps))
	known := make(map[string]bool, len(Domains))
	for _, d := range Domains {
		known[d] = true
	}
	for _, s := range snaps {
		switch {
		case s.Domain == "":
			fail("unknown:domain")
		case !known[s.Domain]:
			fail("extra_domain:" + s.Domain)
		case out[s.Domain].Domain != "":
			fail("duplicate_domain:" + s.Domain)
		default:
			out[s.Domain] = s
		}
	}
	for _, d := range Domains {
		if _, ok := out[d]; !ok {
			fail("missing_domain:" + d)
		}
	}
	return out
}

func sameDNS(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, x := range a {
		counts[x]++
	}
	for _, x := range b {
		counts[x]--
		if counts[x] < 0 {
			return false
		}
	}
	return true
}

// Judge evaluates the full evidence bundle fail-closed.
func Judge(e Evidence) Result {
	set := map[string]bool{}
	fail := func(f string) { set[f] = true }
	switch {
	case e.TargetIP == "":
		fail("unknown:target")
	case e.TargetIP != TargetIP:
		fail("target_mismatch")
	}
	if e.ExpectedServerID == "" {
		fail("unknown:server_id")
	}
	first := indexSnapshots(e.First, fail)
	second := indexSnapshots(e.Second, fail)
	for _, snaps := range []map[string]Snapshot{first, second} {
		for _, d := range Domains {
			if s, ok := snaps[d]; ok {
				checkSnapshot(s, e.ExpectedServerID, fail)
			}
		}
	}
	for _, d := range Domains {
		a, okA := first[d]
		b, okB := second[d]
		if okA && okB && (!sameDNS(a.DNSAnswers, b.DNSAnswers) ||
			a.TunnelOrigin != b.TunnelOrigin ||
			a.OriginServerID != b.OriginServerID ||
			a.Proxied != b.Proxied) {
			fail("snapshot_drift:" + d)
		}
	}
	failures := make([]string, 0, len(set))
	for f := range set {
		failures = append(failures, f)
	}
	sort.Strings(failures)
	verdict := "pass"
	if len(failures) > 0 {
		verdict = "fail"
	}
	return Result{OK: len(failures) == 0, Verdict: verdict, Failures: failures}
}
