package sched

import (
	"strings"
	"testing"
	"time"
)

func TestClassifyCheckoutOriginFailure(t *testing.T) {
	cases := []struct {
		name       string
		rc         int
		refs       int
		configured string
		effective  string
		stderr     string
		wantKind   string
		wantLabel  string
		wantRaw    string
	}{
		{
			name: "dns", rc: 128,
			configured: "https://code.example/stickland1101/newapi.git",
			effective:  "https://code.example/v1/cred/v1/git/git/github/stickland1101/newapi.git",
			stderr:     "fatal: unable to access 'https://code.example/x': Could not resolve host: code.example",
			wantKind:   OriginFailureDNS, wantLabel: "DNS 解析失败", wantRaw: "Could not resolve host",
		},
		{
			name: "403", rc: 128,
			configured: "https://code.example/stickland1101/newapi.git",
			effective:  "https://code.example/v1/cred/v1/git/git/github/stickland1101/newapi.git",
			stderr:     "fatal: unable to access 'https://code.example/x': The requested URL returned error: 403",
			wantKind:   "http-403", wantLabel: "HTTP 403", wantRaw: "returned error: 403",
		},
		{
			name: "404", rc: 128,
			configured: "https://code.example/stickland1101/newapi.git",
			effective:  "https://code.example/v1/cred/v1/git/git/github/stickland1101/newapi.git",
			stderr:     "fatal: unable to access 'https://code.example/x': The requested URL returned error: 404",
			wantKind:   "http-404", wantLabel: "HTTP 404", wantRaw: "returned error: 404",
		},
		{
			name: "404 git repository not found", rc: 128,
			configured: "http://127.0.0.1:18404/org/nope.git",
			effective:  "http://127.0.0.1:18404/org/nope.git",
			stderr:     "fatal: repository 'http://127.0.0.1:18404/org/nope.git/' not found",
			wantKind:   "http-404", wantLabel: "HTTP 404", wantRaw: "not found",
		},
		{
			name: "missing capability credentials", rc: 128,
			configured: "https://github.com/stickland1101/newapi.git",
			effective:  "https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git",
			stderr:     "fatal: could not read Username for 'https://code.stickland.top': terminal prompts disabled",
			wantKind:   OriginFailureAuth, wantLabel: "缺凭据", wantRaw: "could not read Username",
		},
		{
			name: "repo-not-allowed", rc: 128,
			configured: "https://github.com/stickland1101/newapi.git",
			effective:  "https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git",
			stderr:     "fatal: unable to access 'https://code.stickland.top/x': The requested URL returned error: 403 repo-not-allowed",
			wantKind:   OriginFailureRepoNotAllowed, wantLabel: "repo-not-allowed", wantRaw: "repo-not-allowed",
		},
		{
			name: "no insteadOf", rc: 128,
			configured: "https://code.example/stickland1101/newapi.git",
			effective:  "https://code.example/stickland1101/newapi.git",
			stderr:     "fatal: could not read Username for 'https://code.example': terminal prompts disabled",
			wantKind:   OriginFailureNoInsteadOf, wantLabel: "insteadOf", wantRaw: "could not read Username",
		},
		{
			name: "empty", rc: 0, refs: 0,
			configured: "https://code.example/stickland1101/newapi.git",
			effective:  "https://code.example/v1/cred/v1/git/git/github/stickland1101/newapi.git",
			wantKind:   OriginFailureEmpty, wantLabel: "空载", wantRaw: "0 refs",
		},
		{
			name: "ready", rc: 0, refs: 3,
			configured: "https://code.example/stickland1101/newapi.git",
			effective:  "https://code.example/v1/cred/v1/git/git/github/stickland1101/newapi.git",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, detail := ClassifyCheckoutOriginFailure(tc.rc, tc.refs, tc.configured, tc.effective, tc.stderr)
			if kind != tc.wantKind {
				t.Fatalf("kind=%q want %q detail=%q", kind, tc.wantKind, detail)
			}
			if tc.wantKind == "" {
				if detail != "" {
					t.Fatalf("reachable detail should be empty: %q", detail)
				}
				return
			}
			if !strings.Contains(detail, tc.wantRaw) {
				t.Fatalf("detail lost original %q: %q", tc.wantRaw, detail)
			}
			p := CheckoutProbe{
				Exists: true, GitDir: true, HeadOK: true,
				Origin:            "https://code.example/stickland1101/newapi.git",
				OriginFailureKind: kind, Detail: detail,
			}
			reason := p.NotReadyReason()
			if !strings.Contains(reason, "不可达") ||
				!strings.Contains(reason, tc.wantLabel) ||
				!strings.Contains(reason, tc.wantRaw) {
				t.Fatalf("NotReadyReason not classifiable: %q", reason)
			}
		})
	}
}

func TestSanitizeOriginDetailRedactsUserinfo(t *testing.T) {
	got := SanitizeOriginDetail("fatal: unable to access 'https://user:secret@code.example/r.git': error 403")
	if strings.Contains(got, "user") || strings.Contains(got, "secret") {
		t.Fatalf("userinfo leaked: %q", got)
	}
	if !strings.Contains(got, "https://<redacted>@code.example/r.git") ||
		!strings.Contains(got, "error 403") {
		t.Fatalf("detail lost diagnostic text: %q", got)
	}
}

func TestOriginProbeIndeterminateOnlyAllowsUnknownClasses(t *testing.T) {
	cases := []struct {
		kind  string
		allow bool
	}{
		{OriginFailureAuth, true},
		{OriginFailureNoInsteadOf, true},
		{OriginFailureRepoNotAllowed, true},
		{OriginFailureUnknown, true},
		{"http-401", true},
		{"http-403", true},
		{OriginFailureDNS, false},
		{"http-404", false},
		{OriginFailureEmpty, false},
		{OriginFailureTimeout, false},
		{OriginFailureExec, false},
	}
	for _, tc := range cases {
		p := CheckoutProbe{
			Exists: true, GitDir: true, HeadOK: true,
			Origin:            "https://github.com/stickland1101/newapi.git",
			OriginFailureKind: tc.kind, Detail: "probe failure detail",
		}
		if got := p.OriginIndeterminate(); got != tc.allow {
			t.Fatalf("kind=%s OriginIndeterminate=%v want %v", tc.kind, got, tc.allow)
		}
		reason := p.ConfirmedDamageReason()
		if tc.allow && reason != "" {
			t.Fatalf("kind=%s UNKNOWN 不得判为 confirmed damage: %q", tc.kind, reason)
		}
		if !tc.allow && reason == "" {
			t.Fatalf("kind=%s 真失败仍应判为 confirmed damage", tc.kind)
		}
	}
}

func TestLegacyUnknownOriginQuarantineDoesNotBlock(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := newCheckoutTestState(t)
	unknownReasons := []string{
		"origin 不可达（缺凭据）: fatal: could not read Username for 'https://code.stickland.top': terminal prompts disabled",
		"origin 不可达（缺 insteadOf 改写）: fatal: could not read Username for 'https://code.example': terminal prompts disabled",
		"origin 不可达（仓库未授权（repo-not-allowed））: 403 repo-not-allowed",
		"origin 不可达（HTTP 403）: returned error: 403",
	}
	for i, reason := range unknownReasons {
		st.Health["colab-a"] = ColabHealth{
			CheckoutQuarantined: true, CheckoutPath: "/work/newapi", CheckoutReason: reason,
			CheckoutSince: now.Unix(), UpdatedAt: now.Unix(),
		}
		if _, blocked := ActiveCheckoutQuarantine(st.Health["colab-a"], "", "/work/newapi", now); blocked {
			t.Fatalf("legacy UNKNOWN reason[%d] 不应继续阻塞: %s", i, reason)
		}
	}
	st.Health["colab-a"] = ColabHealth{
		CheckoutQuarantined: true, CheckoutPath: "/work/newapi",
		CheckoutReason: "origin 不可达（DNS 解析失败）: Could not resolve host: code.stickland.top",
		CheckoutSince:  now.Unix(), UpdatedAt: now.Unix(),
	}
	if _, blocked := ActiveCheckoutQuarantine(st.Health["colab-a"], "", "/work/newapi", now); !blocked {
		t.Fatalf("DNS 隔离仍必须阻塞")
	}
}

func TestCheckoutProbeExecutionFailureIsIndeterminate(t *testing.T) {
	p := CheckoutProbe{ProbeIndeterminate: true, Detail: "探测执行失败: connection refused"}
	if !p.OriginIndeterminate() || p.NotReadyReason() != "探测执行失败: connection refused" {
		t.Fatalf("probe execution failure must be UNKNOWN, got indeterminate=%v reason=%q", p.OriginIndeterminate(), p.NotReadyReason())
	}
	if got := p.ConfirmedDamageReason(); got != "" {
		t.Fatalf("probe execution failure must not be confirmed damage, got %q", got)
	}
}
