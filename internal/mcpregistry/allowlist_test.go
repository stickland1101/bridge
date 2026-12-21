package mcpregistry

import (
	"errors"
	"strings"
	"testing"
)

func testPolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := NewPolicy(
		Endpoint{
			Name:            "colab",
			URL:             "https://colab-123.internal/a2a",
			AllowedTools:    []string{"read_file", "git_status"},
			AllowedPrefixes: []string{"search_"},
			AllowedBackends: []string{"claude", "codex"},
			AllowedRuntimes: []string{"colab"},
			Auth:            AuthRef{Scheme: "bearer", SecretRef: "a2a/colab-token", Header: "Authorization"},
		},
		Endpoint{
			Name:          "local-admin",
			AllowedTools:  []string{"deploy_prod", "read_file"},
			AllowHostOnly: true,
		},
	)
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	return p
}

func TestAllowNormalTool(t *testing.T) {
	p := testPolicy(t)
	ok, err := p.Allow("colab", "claude", "colab", "read_file")
	if !ok || err != nil {
		t.Fatalf("normal tool denied: ok=%v err=%v", ok, err)
	}
	ok, err = p.Allow("colab", "claude", "colab", "search_web")
	if !ok || err != nil {
		t.Fatalf("prefix-allowed tool denied: ok=%v err=%v", ok, err)
	}
	// URL 也可作为端点别名。
	ok, err = p.Allow("https://colab-123.internal/a2a", "codex", "colab", "git_status")
	if !ok || err != nil {
		t.Fatalf("URL alias denied: ok=%v err=%v", ok, err)
	}
}

func TestAllowDeniesHostOnlyTools(t *testing.T) {
	p := testPolicy(t)
	for _, tool := range []string{"deploy_prod", "delete_secret", "issue_credential", "get-api-key", "rotate_api_key"} {
		ok, err := p.Allow("colab", "claude", "colab", tool)
		if ok || err == nil {
			t.Fatalf("%s should be denied, got ok=%v err=%v", tool, ok, err)
		}
		var de *DeniedError
		if !errors.As(err, &de) {
			t.Fatalf("%s: error is not *DeniedError: %T", tool, err)
		}
		if de.ToolName != tool || de.Reason != ReasonHostOnly {
			t.Fatalf("%s: unexpected denial: %+v", tool, de)
		}
		if !strings.Contains(err.Error(), tool) || !strings.Contains(err.Error(), "host-only") {
			t.Fatalf("%s: error text not explicit: %q", tool, err.Error())
		}
	}
}

func TestHostOnlyDeniedEvenIfListed(t *testing.T) {
	p, err := NewPolicy(Endpoint{Name: "colab", AllowedTools: []string{"deploy_prod"}})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	ok, err := p.Allow("colab", "claude", "colab", "deploy_prod")
	if ok || err == nil {
		t.Fatalf("host-only tool must stay denied without AllowHostOnly: ok=%v err=%v", ok, err)
	}
	var de *DeniedError
	if !errors.As(err, &de) || de.Reason != ReasonHostOnly {
		t.Fatalf("unexpected denial: %v", err)
	}
}

func TestAllowHostOnlyEndpointCanOptIn(t *testing.T) {
	p := testPolicy(t)
	ok, err := p.Allow("local-admin", "claude", "colab", "deploy_prod")
	if !ok || err != nil {
		t.Fatalf("opted-in endpoint should allow deploy_prod: ok=%v err=%v", ok, err)
	}
}

func TestAllowWhitelistSemantics(t *testing.T) {
	p := testPolicy(t)
	ok, err := p.Allow("colab", "claude", "colab", "write_file")
	if ok || err == nil {
		t.Fatalf("unlisted tool should be denied: ok=%v err=%v", ok, err)
	}
	var de *DeniedError
	if !errors.As(err, &de) || de.Reason != ReasonNotAllowed || de.ToolName != "write_file" {
		t.Fatalf("unexpected denial: %v", err)
	}
	if !strings.Contains(err.Error(), "write_file") || !strings.Contains(err.Error(), "allow-list") {
		t.Fatalf("error text not explicit: %q", err.Error())
	}
}

func TestAllowUnknownEndpointAndScopes(t *testing.T) {
	p := testPolicy(t)

	ok, err := p.Allow("nope", "claude", "colab", "read_file")
	var de *DeniedError
	if ok || !errors.As(err, &de) || de.Reason != ReasonUnknownEndpoint {
		t.Fatalf("unknown endpoint: ok=%v err=%v", ok, err)
	}

	ok, err = p.Allow("colab", "gptload", "colab", "read_file")
	if ok || !errors.As(err, &de) || de.Reason != ReasonBackendNotAllowed {
		t.Fatalf("backend scope: ok=%v err=%v", ok, err)
	}

	ok, err = p.Allow("colab", "claude", "local", "read_file")
	if ok || !errors.As(err, &de) || de.Reason != ReasonRuntimeNotAllowed {
		t.Fatalf("runtime scope: ok=%v err=%v", ok, err)
	}
}

func TestAuthRefLookup(t *testing.T) {
	p := testPolicy(t)
	auth, ok := p.AuthFor("colab")
	if !ok || auth.Scheme != "bearer" || auth.SecretRef != "a2a/colab-token" || auth.Header != "Authorization" {
		t.Fatalf("AuthFor = %+v ok=%v", auth, ok)
	}
	if _, ok := p.AuthFor("missing"); ok {
		t.Fatal("AuthFor missing endpoint returned ok")
	}
	eps := p.Endpoints()
	if len(eps) != 2 || eps[0].Name != "colab" || eps[1].Name != "local-admin" {
		t.Fatalf("Endpoints = %+v", eps)
	}
}

func TestIsHostOnlyTool(t *testing.T) {
	hostOnly := []string{"deploy", "Deploy_Prod", "read_secret", "SECRETS", "credential_store", "api-key", "get_api_key", "rotate-apikey", "private_key"}
	for _, name := range hostOnly {
		if !IsHostOnlyTool(name) {
			t.Errorf("%q should be host-only", name)
		}
	}
	normal := []string{"read_file", "write_file", "git_status", "search_web", "deployment_status_docs"}
	for _, name := range normal {
		if name == "deployment_status_docs" {
			// 子串规则会命中 deploy，说明规则是保守的，文档已写明。
			if !IsHostOnlyTool(name) {
				t.Errorf("%q contains deploy and should be treated as host-only", name)
			}
			continue
		}
		if IsHostOnlyTool(name) {
			t.Errorf("%q should not be host-only", name)
		}
	}
}

func TestNewPolicyValidation(t *testing.T) {
	if _, err := NewPolicy(Endpoint{Name: ""}); err == nil {
		t.Fatal("expected error for empty endpoint name")
	}
	if _, err := NewPolicy(Endpoint{Name: "a"}, Endpoint{Name: "a"}); err == nil {
		t.Fatal("expected error for duplicate endpoint name")
	}
	if _, err := NewPolicy(Endpoint{Name: "a", URL: "u"}, Endpoint{Name: "b", URL: "u"}); err == nil {
		t.Fatal("expected error for duplicate endpoint URL")
	}
}
