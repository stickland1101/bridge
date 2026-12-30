package cred

import (
	"testing"
	"time"
)

func TestAuthorize(t *testing.T) {
	now := time.Unix(100, 0)
	c := Capability{Ref: "cred://cloud/x", Scopes: []string{"git:read"}, Expires: now.Add(time.Hour)}
	if !Authorize(c, "git:read", now) {
		t.Fatal("should allow")
	}
	if Authorize(c, "git:write", now) {
		t.Fatal("scope")
	}
	if Authorize(c, "git:read", now.Add(2*time.Hour)) {
		t.Fatal("expired")
	}
	bad := c
	bad.Ref = "ghp_plaintext"
	if Authorize(bad, "git:read", now) {
		t.Fatal("plaintext ref")
	}
}
