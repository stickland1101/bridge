package domainpoint

import (
	"strings"
	"testing"
)

func ip(v int) *int    { return &v }
func bp(v bool) *bool  { return &v }
func snap(domain string) Snapshot {
	return Snapshot{
		Domain:         domain,
		DNSAnswers:     []string{"104.21.35.221", "172.67.180.60"},
		Proxied:        true,
		TunnelOrigin:   "http://localhost:8767",
		OriginServerID: "new244",
		HTTPStatus:     ip(200),
		TLSValid:       bp(true),
	}
}
func good() Evidence {
	var first, second []Snapshot
	for _, d := range Domains {
		first = append(first, snap(d))
		second = append(second, snap(d))
	}
	return Evidence{TargetIP: TargetIP, ExpectedServerID: "new244", First: first, Second: second}
}
func hasFailure(r Result, substr string) bool {
	for _, f := range r.Failures {
		if strings.Contains(f, substr) {
			return true
		}
	}
	return false
}

// S1
func TestPassDualSnapshot(t *testing.T) {
	r := Judge(good())
	if !r.OK || r.Verdict != "pass" || len(r.Failures) != 0 {
		t.Fatalf("want pass, got %+v", r)
	}
	if TargetIP != "8.221.108.244" {
		t.Fatalf("target %s", TargetIP)
	}
	want := []string{"load.stickland.top", "colab.stickland.top", "code.stickland.top"}
	if len(Domains) != 3 {
		t.Fatalf("domains %v", Domains)
	}
	for i, d := range want {
		if Domains[i] != d {
			t.Fatalf("domain[%d]=%s want %s", i, Domains[i], d)
		}
	}
}

// S2, S3, S10
func TestTargetAndServerID(t *testing.T) {
	e := good()
	e.TargetIP = ""
	if r := Judge(e); r.OK || !hasFailure(r, "unknown:target") {
		t.Fatalf("empty target %+v", r)
	}
	e = good()
	e.TargetIP = "47.84.244.34"
	if r := Judge(e); r.OK || !hasFailure(r, "target_mismatch") {
		t.Fatalf("wrong target %+v", r)
	}
	e = good()
	e.ExpectedServerID = ""
	if r := Judge(e); r.OK || !hasFailure(r, "unknown:server_id") {
		t.Fatalf("empty server id %+v", r)
	}
	e = good()
	e.First[0].OriginServerID = "huawei"
	e.Second[0].OriginServerID = "huawei"
	if r := Judge(e); r.OK || !hasFailure(r, "server_id_mismatch:load.stickland.top") {
		t.Fatalf("server mismatch %+v", r)
	}
	e = good()
	e.First[1].OriginServerID = ""
	e.Second[1].OriginServerID = ""
	if r := Judge(e); r.OK || !hasFailure(r, "unknown:server_id:colab.stickland.top") {
		t.Fatalf("server unknown %+v", r)
	}
}

// S4
func TestDomainSet(t *testing.T) {
	e := good()
	e.First = e.First[:2]
	if r := Judge(e); r.OK || !hasFailure(r, "missing_domain:code.stickland.top") {
		t.Fatalf("missing %+v", r)
	}
	e = good()
	e.Second = nil
	if r := Judge(e); r.OK || !hasFailure(r, "missing_domain:load.stickland.top") {
		t.Fatalf("empty second %+v", r)
	}
	e = good()
	e.First = append(e.First, snap("load.stickland.top"))
	if r := Judge(e); r.OK || !hasFailure(r, "duplicate_domain:load.stickland.top") {
		t.Fatalf("dup %+v", r)
	}
	e = good()
	e.Second[0].Domain = "evil.stickland.top"
	if r := Judge(e); r.OK || !hasFailure(r, "extra_domain:evil.stickland.top") {
		t.Fatalf("extra %+v", r)
	}
	e = good()
	e.First[0].Domain = ""
	if r := Judge(e); r.OK || !hasFailure(r, "unknown:domain") {
		t.Fatalf("empty domain %+v", r)
	}
}

// S5
func TestDNS(t *testing.T) {
	mut := func(f func(*Snapshot)) Evidence {
		e := good()
		f(&e.First[0])
		f(&e.Second[0])
		return e
	}
	if r := Judge(mut(func(s *Snapshot) { s.DNSAnswers = nil })); r.OK || !hasFailure(r, "unknown:dns:load.stickland.top") {
		t.Fatalf("empty dns %+v", r)
	}
	if r := Judge(mut(func(s *Snapshot) { s.DNSAnswers = []string{"47.84.244.34"} })); r.OK || !hasFailure(r, "forbidden_origin:load.stickland.top") {
		t.Fatalf("forbidden dns %+v", r)
	}
	// unproxied: exactly target passes
	e := mut(func(s *Snapshot) { s.Proxied = false; s.DNSAnswers = []string{TargetIP} })
	if r := Judge(e); !r.OK {
		t.Fatalf("unproxied target %+v", r)
	}
	if r := Judge(mut(func(s *Snapshot) { s.Proxied = false; s.DNSAnswers = []string{"1.2.3.4"} })); r.OK || !hasFailure(r, "dns_not_target:load.stickland.top") {
		t.Fatalf("unproxied wrong %+v", r)
	}
	if r := Judge(mut(func(s *Snapshot) {
		s.Proxied = false
		s.DNSAnswers = []string{TargetIP, "1.2.3.4"}
	})); r.OK || !hasFailure(r, "dns_not_target:load.stickland.top") {
		t.Fatalf("unproxied extra %+v", r)
	}
	if r := Judge(mut(func(s *Snapshot) { s.DNSAnswers = []string{""} })); r.OK || !hasFailure(r, "unknown:dns:load.stickland.top") {
		t.Fatalf("blank dns %+v", r)
	}
}

// S6
func TestTunnelOrigin(t *testing.T) {
	mut := func(origin string) Evidence {
		e := good()
		e.First[2].TunnelOrigin = origin
		e.Second[2].TunnelOrigin = origin
		return e
	}
	for _, okOrigin := range []string{"http://8.221.108.244:8767", "https://127.0.0.1:8443", "http://localhost", "8.221.108.244:9000", "localhost:8767"} {
		if r := Judge(mut(okOrigin)); !r.OK {
			t.Fatalf("origin %s want pass %+v", okOrigin, r)
		}
	}
	if r := Judge(mut("")); r.OK || !hasFailure(r, "unknown:origin:code.stickland.top") {
		t.Fatalf("empty origin %+v", r)
	}
	if r := Judge(mut("http://47.84.244.34:8767")); r.OK || !hasFailure(r, "forbidden_origin:code.stickland.top") {
		t.Fatalf("forbidden origin %+v", r)
	}
	if r := Judge(mut("http://188.239.22.114:8767")); r.OK || !hasFailure(r, "origin_not_target:code.stickland.top") {
		t.Fatalf("other origin %+v", r)
	}
	if r := Judge(mut("http://localhost.evil.com:8767")); r.OK || !hasFailure(r, "origin_not_target:code.stickland.top") {
		t.Fatalf("lookalike origin %+v", r)
	}
}

// S7, S8
func TestHTTPAndTLS(t *testing.T) {
	for _, tc := range []struct {
		status *int
		ok     bool
	}{{ip(199), false}, {ip(200), true}, {ip(302), true}, {ip(399), true}, {ip(400), false}, {ip(502), false}, {nil, false}} {
		e := good()
		e.First[0].HTTPStatus = tc.status
		e.Second[0].HTTPStatus = tc.status
		if r := Judge(e); r.OK != tc.ok {
			t.Fatalf("status %v ok=%v want %v %+v", tc.status, r.OK, tc.ok, r)
		}
	}
	e := good()
	e.First[0].HTTPStatus = nil
	e.Second[0].HTTPStatus = nil
	if r := Judge(e); !hasFailure(r, "unknown:http:load.stickland.top") {
		t.Fatalf("http unknown %+v", r)
	}
	e = good()
	e.First[0].TLSValid = nil
	e.Second[0].TLSValid = nil
	if r := Judge(e); r.OK || !hasFailure(r, "unknown:tls:load.stickland.top") {
		t.Fatalf("tls unknown %+v", r)
	}
	e = good()
	e.First[0].TLSValid = bp(false)
	e.Second[0].TLSValid = bp(false)
	if r := Judge(e); r.OK || !hasFailure(r, "tls_invalid:load.stickland.top") {
		t.Fatalf("tls invalid %+v", r)
	}
}

// S9
func TestDualSnapshotConsistency(t *testing.T) {
	e := good()
	e.Second[0].DNSAnswers = []string{"172.67.180.60", "104.21.35.221"}
	if r := Judge(e); !r.OK {
		t.Fatalf("dns order %+v", r)
	}
	e = good()
	e.Second[0].DNSAnswers = []string{"104.21.35.221"}
	if r := Judge(e); r.OK || !hasFailure(r, "snapshot_drift:load.stickland.top") {
		t.Fatalf("dns drift %+v", r)
	}
	e = good()
	e.Second[1].TunnelOrigin = "http://127.0.0.1:8767"
	if r := Judge(e); r.OK || !hasFailure(r, "snapshot_drift:colab.stickland.top") {
		t.Fatalf("origin drift %+v", r)
	}
	e = good()
	e.Second[2].OriginServerID = "other"
	if r := Judge(e); r.OK || !hasFailure(r, "snapshot_drift:code.stickland.top") {
		t.Fatalf("server drift %+v", r)
	}
	e = good()
	e.Second[0].Proxied = false
	if r := Judge(e); r.OK || !hasFailure(r, "snapshot_drift:load.stickland.top") {
		t.Fatalf("proxied drift %+v", r)
	}
}

// S10: zero evidence never passes; failures sorted+unique
func TestZeroEvidence(t *testing.T) {
	r := Judge(Evidence{})
	if r.OK || r.Verdict != "fail" || len(r.Failures) == 0 {
		t.Fatalf("zero %+v", r)
	}
	for i := 1; i < len(r.Failures); i++ {
		if r.Failures[i-1] >= r.Failures[i] {
			t.Fatalf("failures not sorted unique %v", r.Failures)
		}
	}
}
