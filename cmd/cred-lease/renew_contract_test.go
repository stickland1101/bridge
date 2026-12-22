package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

func TestRunRenewEmitsIDAndOnlyRotatedToken(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	env := map[string]string{credbroker.EnvLeaseBootstrap: "on"}

	// Rotated token: id is adopted and token is emitted on protocol stdout.
	socket := newFakeWatchSocket(t, now, now.Add(2*time.Hour), now.Add(4*time.Hour), "cbt_rotated_fixture")
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{
		"renew", "-lease", "lease-cli", "-lane", "lane-cli",
		"-token", "cbt_old_fixture", "-ttl-s", "60", "-socket", socket,
	}, envFunc(env), &out, &errb)
	if code != 0 {
		t.Fatalf("renew code=%d stderr=%s", code, errb.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["id"] != "cap-watch" {
		t.Fatalf("id=%v, want cap-watch", got["id"])
	}
	if got["token"] != "cbt_rotated_fixture" {
		t.Fatalf("rotated token not propagated")
	}

	// Stable token: no token field in the summary.
	socket2 := newFakeWatchSocket(t, now, now.Add(2*time.Hour), now.Add(4*time.Hour), "")
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{
		"renew", "-lease", "lease-cli", "-lane", "lane-cli",
		"-token", "cbt_old_fixture", "-ttl-s", "60", "-socket", socket2,
	}, envFunc(env), &out, &errb)
	if code != 0 {
		t.Fatalf("renew code=%d stderr=%s", code, errb.String())
	}
	if strings.Contains(out.String(), "token") || strings.Contains(out.String(), "cbt_") {
		t.Fatalf("stable renew summary leaked token field: %s", out.String())
	}
}
