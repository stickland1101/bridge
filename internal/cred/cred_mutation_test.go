package cred

import (
	"testing"
	"time"
)

func TestAuthorizeMutationBoundaries(t *testing.T) {
	now := time.Unix(1000, 0)
	base := Capability{Ref: "cred://cloud/x", Scopes: []string{"a", "git:read"}, Expires: now.Add(time.Hour)}
	if !Authorize(base, "git:read", now) {
		t.Fatal("second scope must match")
	}
	if !Authorize(base, "git:read", base.Expires.Add(-time.Nanosecond)) {
		t.Fatal("just before expiry must allow")
	}
	if Authorize(base, "git:read", base.Expires) {
		t.Fatal("at expiry must deny")
	}
	c := base
	c.Scopes = nil
	if Authorize(c, "git:read", now) {
		t.Fatal("no scopes must deny")
	}
	c = base
	c.Ref = "cred:/x"
	if Authorize(c, "git:read", now) {
		t.Fatal("single slash ref must deny")
	}
	c = base
	c.Ref = "xcred://cloud/x"
	if Authorize(c, "git:read", now) {
		t.Fatal("prefixed ref must deny")
	}
	c = base
	c.Ref = "cred://"
	if !Authorize(c, "a", now) {
		t.Fatal("bare cred:// prefix with scope must allow")
	}
	c = base
	c.Scopes = []string{""}
	if !Authorize(c, "", now) {
		t.Fatal("empty scope exact match must allow")
	}
	if Authorize(base, "", now) {
		t.Fatal("empty scope not in list must deny")
	}
}
